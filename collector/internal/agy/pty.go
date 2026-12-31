// Package agy queries the Antigravity CLI (`agy usage --json`) and normalizes
// its quota output into the shared AgentBar schema.
package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"agentbar/collector/internal/schema"
)

const DefaultTimeout = 25 * time.Second

var (
	errNotSignedIn = errors.New("agy is not signed in")
	logEmailRe     = regexp.MustCompile(`(?:applyAuthResult:\s*email=|authenticated successfully as\s+)([^\s,]+)`)
)

// FindBinary returns the agy path from $PATH or standard install directories.
func FindBinary() (string, error) {
	if p, err := exec.LookPath("agy"); err == nil {
		return p, nil
	}
	candidates := []string{
		"/opt/homebrew/bin/agy",
		"/usr/local/bin/agy",
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append([]string{filepath.Join(home, ".local", "bin", "agy")}, candidates...)
	}
	for _, candidate := range candidates {
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate, nil
		}
	}
	return "", errors.New("agy not found in $PATH, ~/.local/bin, /opt/homebrew/bin, or /usr/local/bin")
}

// childEnv strips Agy/Gemini/Antigravity vars so a caller's API-key
// experiments don't change which account the CLI reports, and ensures common
// bin directories are on PATH when launched from a GUI app.
func childEnv() []string {
	out := make([]string, 0, len(os.Environ())+1)
	pathVal := ""
	for _, kv := range os.Environ() {
		key := kv
		val := ""
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
			val = kv[i+1:]
		}
		upper := strings.ToUpper(key)
		if strings.HasPrefix(upper, "GEMINI_") || strings.HasPrefix(upper, "AGY_") ||
			strings.HasPrefix(upper, "ANTIGRAVITY_") {
			continue
		}
		if key == "PATH" {
			pathVal = val
			continue
		}
		out = append(out, kv)
	}
	return append(out, "PATH="+augmentedPath(pathVal))
}

func augmentedPath(existing string) string {
	extra := []string{"/opt/homebrew/bin", "/usr/local/bin"}
	if home, err := os.UserHomeDir(); err == nil {
		extra = append(extra, filepath.Join(home, ".local", "bin"))
	}
	parts := []string{}
	seen := map[string]bool{}
	for _, p := range filepath.SplitList(existing) {
		if p != "" && !seen[p] {
			seen[p] = true
			parts = append(parts, p)
		}
	}
	for _, p := range extra {
		if !seen[p] {
			seen[p] = true
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, string(os.PathListSeparator))
}

// RunUsage executes `agy usage --json` and returns the raw JSON output along
// with the authenticated account email (if reported in the invocation log).
func RunUsage(ctx context.Context, timeout time.Duration) ([]byte, string, error) {
	bin, err := FindBinary()
	if err != nil {
		return nil, "", err
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Passing a per-run --log-file lets us read the authenticated email without
	// colliding with other agy sessions' cli.log.
	args := []string{}
	var logPath string
	if f, err := os.CreateTemp("", "agentbar-agy-*.log"); err == nil {
		logPath = f.Name()
		_ = f.Close()
		defer os.Remove(logPath)
		args = append(args, "--log-file", logPath)
	}
	args = append(args, "usage", "--json")

	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Env = childEnv()

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err = cmd.Run()
	out := stdout.Bytes()
	if path := os.Getenv("AGENTBAR_RAW_DUMP"); path != "" && len(out) > 0 {
		_ = os.WriteFile(path, out, 0o600)
	}
	account := ""
	if logPath != "" {
		if logBytes, rerr := os.ReadFile(logPath); rerr == nil {
			account = parseAccountFromLog(string(logBytes))
		}
	}
	if err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return out, account, fmt.Errorf("agy usage timed out after %s", timeout)
		}
		combined := strings.ToLower(stderr.String() + "\n" + stdout.String())
		if strings.Contains(combined, "not signed in") || strings.Contains(combined, "not logged in") {
			return out, account, errNotSignedIn
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return out, account, fmt.Errorf("agy usage failed: %s", msg)
	}
	return out, account, nil
}

func parseAccountFromLog(logText string) string {
	matches := logEmailRe.FindAllStringSubmatch(logText, -1)
	if len(matches) == 0 {
		return ""
	}
	return strings.TrimSpace(matches[len(matches)-1][1])
}

// Collect runs `agy usage --json` and returns the normalized provider.
func Collect(ctx context.Context, timeout time.Duration) (schema.Provider, error) {
	raw, account, err := RunUsage(ctx, timeout)
	if err != nil {
		if errors.Is(err, errNotSignedIn) {
			return schema.Provider{
				ID: "antigravity", Name: "Antigravity",
				Status: schema.StatusNotSignedIn,
				Groups: []schema.ModelGroup{},
			}, errNotSignedIn
		}
		return schema.Provider{
			ID: "antigravity", Name: "Antigravity",
			Status: schema.StatusError, Error: err.Error(),
			Groups: []schema.ModelGroup{},
		}, err
	}
	p, parseErr := ParseJSON(raw, time.Now())
	if parseErr != nil {
		return schema.Provider{
			ID: "antigravity", Name: "Antigravity",
			Status: schema.StatusError, Error: parseErr.Error(),
			Groups: []schema.ModelGroup{},
		}, parseErr
	}
	if p.Account == "" && account != "" {
		p.Account = account
	}
	if p.Status == schema.StatusNotSignedIn {
		return p, errNotSignedIn
	}
	describe(&p)
	return p, nil
}

type usageEnvelope struct {
	Status  string `json:"status"`
	Error   string `json:"error"`
	Command struct {
		Name string `json:"name"`
		Data struct {
			Account string       `json:"account"`
			Groups  []usageGroup `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type usageGroup struct {
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Buckets     []usageBucket `json:"buckets"`
}

type usageBucket struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	Description       string  `json:"description"`
	Window            string  `json:"window"`
	RemainingFraction float64 `json:"remaining_fraction"`
	ResetTime         string  `json:"reset_time"`
	Disabled          bool    `json:"disabled"`
}

// ParseJSON turns `agy usage --json` output into a normalized provider.
func ParseJSON(data []byte, now time.Time) (schema.Provider, error) {
	p := schema.Provider{
		ID:     "antigravity",
		Name:   "Antigravity",
		Status: schema.StatusOK,
		Groups: []schema.ModelGroup{},
	}

	var env usageEnvelope
	if err := json.Unmarshal(bytes.TrimSpace(data), &env); err != nil {
		return p, fmt.Errorf("parse agy usage json: %w", err)
	}

	if env.Status != "" && !strings.EqualFold(env.Status, "SUCCESS") {
		lowerErr := strings.ToLower(env.Error)
		if strings.Contains(lowerErr, "not signed in") || strings.Contains(lowerErr, "not logged in") {
			p.Status = schema.StatusNotSignedIn
			return p, nil
		}
		msg := strings.TrimSpace(env.Error)
		if msg == "" {
			msg = fmt.Sprintf("agy usage returned status %s", env.Status)
		}
		p.Status = schema.StatusError
		p.Error = msg
		return p, nil
	}

	p.Account = strings.TrimSpace(env.Command.Data.Account)

	for _, g := range env.Command.Data.Groups {
		desc := strings.TrimSpace(g.Description)
		const descPrefix = "Models within this group:"
		if strings.HasPrefix(desc, descPrefix) {
			desc = strings.TrimSpace(desc[len(descPrefix):])
		}
		mg := schema.ModelGroup{
			ID:          slug(g.Name),
			Name:        displayName(g.Name),
			Description: desc,
		}
		for _, b := range g.Buckets {
			w := windowFromBucket(b)
			pct := math.Round(b.RemainingFraction*10000) / 100
			if pct < 0 {
				pct = 0
			} else if pct > 100 {
				pct = 100
			}
			w.RemainingPct = pct

			if b.Disabled {
				w.Disabled = true
				w.StatusText = "Paused"
			} else if rt := strings.TrimSpace(b.ResetTime); rt != "" {
				if parsed, err := time.Parse(time.RFC3339, rt); err == nil {
					mins := int(math.Round(parsed.Sub(now).Minutes()))
					if mins < 0 {
						mins = 0
					}
					w.ResetsInMinutes = &mins
					w.StatusText = "Resets in " + formatDurationMinutes(mins)
				}
			} else if pct >= 100 {
				w.StatusText = "Quota available"
			}
			mg.Windows = append(mg.Windows, *w)
		}
		if mg.ID != "" && len(mg.Windows) > 0 {
			p.Groups = append(p.Groups, mg)
		}
	}

	if len(p.Groups) == 0 {
		p.Status = schema.StatusError
		p.Error = "no quota groups found in agy usage output"
	}
	return p, nil
}

func windowFromBucket(b usageBucket) *schema.QuotaWindow {
	w := newWindow(b.Name)
	switch strings.ToLower(strings.TrimSpace(b.Window)) {
	case "weekly", "week":
		w.ID, w.Label, w.WindowMinutes = "weekly", "Weekly", schema.WeeklyWindowMinutes
	case "5h", "five_hour", "five hour", "5 hour":
		w.ID, w.Label, w.WindowMinutes = "five_hour", "5h", schema.FiveHourWindowMinutes
	}
	if w.RawLabel == "" {
		w.RawLabel = w.Label
	}
	return w
}

func formatDurationMinutes(mins int) string {
	if mins <= 0 {
		return "0m"
	}
	days := mins / (24 * 60)
	hours := (mins % (24 * 60)) / 60
	rem := mins % 60
	var parts []string
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%dd", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%dh", hours))
	}
	if rem > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%dm", rem))
	}
	return strings.Join(parts, " ")
}
