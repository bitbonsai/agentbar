// agentbar-collector gathers AI quota usage into a normalized JSON snapshot
// and renders it for Waybar.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"agentbar/collector/internal/agy"
	"agentbar/collector/internal/cache"
	"agentbar/collector/internal/claude"
	"agentbar/collector/internal/codex"
	"agentbar/collector/internal/history"
	"agentbar/collector/internal/opencodego"
	"agentbar/collector/internal/schema"
	"agentbar/collector/internal/waybar"
)

func main() {
	var (
		asJSON    = flag.Bool("json", true, "print normalized JSON")
		asWaybar  = flag.Bool("waybar", false, "print Waybar module JSON")
		refresh   = flag.Bool("refresh", false, "ignore the cache and query agy")
		cacheTTL  = flag.Duration("cache-ttl", cache.DefaultTTL, "cache freshness window")
		timeout   = flag.Duration("timeout", 0, "per-provider query timeout (0 = provider default)")
		parseFile = flag.String("parse-file", "", "parse a saved agy screen dump instead of running agy")
		dbPath    = flag.String("db", "", "SQLite history path (default: per-user data dir)")
		noHistory = flag.Bool("no-history", false, "do not record usage history to SQLite")
		pastUsage = flag.Duration("history", 0, "print SQLite samples from the last duration as JSON, then exit")
		only      = flag.String("only", "", "with -refresh, re-read just this provider id and keep the rest from the cache")
		agyAdd    = flag.Bool("agy-add", false, "sign in to another Antigravity account in the browser and save it, then exit")
		agyUse    = flag.String("agy-switch", "", "make this saved account Antigravity's login, then exit")
		agyRemove = flag.String("agy-remove", "", "delete the saved login of this Antigravity account, then exit")
		loginCdx  = flag.Bool("codex-login", false, "sign in to Codex in the browser, then exit")
		useCodex  = flag.String("codex-switch", "", "switch Codex to this workspace id, then exit")
	)
	flag.Parse()

	// Stop a browser sign-in and clean up when AgentBar ends this process.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	var action func() error
	switch {
	case *loginCdx:
		action = func() error { return codex.Login(ctx) }
	case *useCodex != "":
		action = func() error { return codex.SwitchWorkspace(ctx, *useCodex) }
	case *agyAdd:
		action = func() error { return agy.AddAccount(ctx) }
	case *agyUse != "":
		action = func() error { return agy.SwitchAccount(*agyUse) }
	case *agyRemove != "":
		action = func() error { return agy.RemoveAccount(*agyRemove) }
	}
	if action != nil {
		err := action()
		stop()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	stop()

	path := *dbPath
	if path == "" {
		if p, pErr := history.DefaultPath(); pErr == nil {
			path = p
		} else {
			fmt.Fprintln(os.Stderr, "agentbar: resolve history path:", pErr)
		}
	}

	if *pastUsage > 0 {
		if err := printHistory(path, *pastUsage); err != nil {
			fmt.Fprintln(os.Stderr, "agentbar: read history:", err)
			os.Exit(1)
		}
		return
	}

	var (
		snap  *schema.Snapshot
		err   error
		fresh bool
	)
	switch {
	case *parseFile != "":
		snap, err = snapshotFromFile(*parseFile)
	case *refresh && *only != "":
		if snap = refreshOne(*only, *timeout); snap == nil {
			snap, fresh, err = collect(*refresh, *cacheTTL, *timeout)
		}
	default:
		snap, fresh, err = collect(*refresh, *cacheTTL, *timeout)
	}
	if err != nil && snap == nil {
		s := schema.NewSnapshot()
		s.Providers = append(s.Providers, schema.Provider{
			ID: "agentbar", Name: "Agents",
			Status: schema.StatusError, Error: err.Error(),
			Groups: []schema.ModelGroup{},
		})
		snap = &s
	}

	// Recording is best-effort: stdout stays pure JSON either way.
	if fresh && !*noHistory && path != "" {
		recordHistory(path, *snap)
	}

	if *asWaybar {
		out, mErr := json.Marshal(waybar.Format(snap))
		if mErr != nil {
			fmt.Fprintln(os.Stderr, "agentbar: encode waybar output:", mErr)
			os.Exit(1)
		}
		fmt.Println(string(out))
		return
	}
	if !*asJSON {
		fmt.Fprintln(os.Stderr, "agentbar: nothing to print (pass --json or --waybar)")
		os.Exit(2)
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if mErr := enc.Encode(snap); mErr != nil {
		fmt.Fprintln(os.Stderr, "agentbar: encode json:", mErr)
		os.Exit(1)
	}
}

// source is one provider collector plus the check that decides whether this
// machine has the tool or data directory at all.
type source struct {
	id        string
	name      string
	available bool
	collect   func(ctx context.Context, timeout time.Duration) (schema.Provider, error)
}

// sources returns the collectors in stable display order. Providers whose CLI
// or data directory is missing are skipped so the HUD stays uncluttered.
func sources() []source {
	out := make([]source, 0, 4)

	_, agyErr := agy.FindBinary()
	out = append(out, source{
		id: "antigravity", name: "Antigravity",
		available: agyErr == nil,
		collect:   agy.Collect,
	})

	_, ocErr := opencodego.FindBinary()
	out = append(out, source{
		id: "opencode", name: "OpenCode Go",
		available: ocErr == nil || os.Getenv("OPENCODE_GO_API_KEY") != "",
		collect:   opencodego.Collect,
	})

	_, claudeErr := claude.FindBinary()
	out = append(out, source{
		id: "claude", name: "Claude Code",
		available: claudeErr == nil,
		collect:   claude.Collect,
	})

	out = append(out, source{
		id: "codex", name: "Codex",
		available: codex.Available(),
		collect:   codex.Collect,
	})

	return out
}

// overallBudget bounds a whole refresh: the slowest provider (Claude Code's
// PTY) plus slack, so a wedged CLI cannot block the menubar forever.
const overallBudget = 90 * time.Second

func collect(refresh bool, ttl, timeout time.Duration) (snap *schema.Snapshot, fresh bool, err error) {
	c, cacheErr := cache.New(ttl)
	if cacheErr == nil && !refresh {
		if cached, ok := c.Load(); ok {
			return cached, false, nil
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), overallBudget)
	defer cancel()

	list := make([]source, 0, 4)
	for _, s := range sources() {
		if s.available {
			list = append(list, s)
		}
	}
	if len(list) == 0 {
		return nil, false, errors.New("no supported agent CLIs found")
	}

	providers := make([]schema.Provider, len(list))
	errs := make([]error, len(list))
	var wg sync.WaitGroup
	for i, src := range list {
		wg.Add(1)
		go func(i int, src source) {
			defer wg.Done()
			providers[i], errs[i] = src.collect(ctx, timeout)
		}(i, src)
	}
	wg.Wait()

	s := schema.NewSnapshot()
	s.Providers = append(s.Providers, providers...)
	s.Finalize()

	anyOK := false
	for _, p := range providers {
		if p.Status == schema.StatusOK {
			anyOK = true
		}
	}

	// Keep the last good snapshot when every provider fails transiently.
	if !anyOK && cacheErr == nil {
		if stale, ok := c.LoadAny(); ok && hasOK(stale) {
			return stale, false, firstError(errs)
		}
	}
	if cacheErr == nil && anyOK {
		_ = c.Save(&s)
	}
	return &s, true, firstError(errs)
}

// refreshOne re-reads one provider into the cached snapshot. It returns nil when
// there is no cached snapshot with that provider to update.
func refreshOne(id string, timeout time.Duration) *schema.Snapshot {
	c, err := cache.New(0)
	if err != nil {
		return nil
	}
	snap, ok := c.LoadAny()
	if !ok {
		return nil
	}
	for _, src := range sources() {
		for i := range snap.Providers {
			if src.id != id || !src.available || snap.Providers[i].ID != id {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), overallBudget)
			defer cancel()
			snap.Providers[i], _ = src.collect(ctx, timeout)
			snap.Finalize()
			_ = c.Save(snap)
			return snap
		}
	}
	return nil
}

func hasOK(snap *schema.Snapshot) bool {
	for _, p := range snap.Providers {
		if p.Status == schema.StatusOK {
			return true
		}
	}
	return false
}

func firstError(errs []error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// recordHistory appends the snapshot to SQLite, warning on stderr on failure.
func recordHistory(path string, snap schema.Snapshot) {
	store, err := history.Open(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "agentbar: open history:", err)
		return
	}
	defer func() { _ = store.Close() }()
	if _, err := store.Record(snap); err != nil {
		fmt.Fprintln(os.Stderr, "agentbar: record history:", err)
	}
}

// printHistory dumps recent samples as JSON for CLI inspection.
func printHistory(path string, since time.Duration) error {
	store, err := history.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	samples, err := store.QueryRecent(since, "")
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(samples)
}

func snapshotFromFile(path string) (*schema.Snapshot, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	p := agy.Parse(string(raw))
	snap := schema.NewSnapshot()
	snap.Providers = append(snap.Providers, p)
	snap.Finalize()
	if p.Status == schema.StatusError {
		return &snap, fmt.Errorf("%s", p.Error)
	}
	return &snap, nil
}
