// Package codex reads Codex rate limits from OpenAI's live usage endpoint
// using the local Codex CLI credentials (~/.codex/auth.json), falling back to
// local session logs (~/.codex/sessions) if the network or auth is unavailable.
package codex

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"agentbar/collector/internal/schema"
)

// DefaultTimeout bounds the live usage request and fallback session scan.
const DefaultTimeout = 6 * time.Second

// DefaultUsageURL is the Codex usage endpoint backing `codex` CLI accounts.
const DefaultUsageURL = "https://chatgpt.com/backend-api/wham/usage"

const (
	// maxTailBytes bounds how much of a session file we parse. The newest
	// token_count event is always near the end.
	maxTailBytes = 512 * 1024
	// maxFiles bounds the scan when a machine has years of sessions.
	maxFiles = 40
	// maxFallbackSessionAge prevents day-old session logs from masquerading
	// as live quota when the Codex usage API fails.
	maxFallbackSessionAge = 15 * time.Minute
)

var errNotSignedIn = errors.New("codex is not signed in")

// codexHome returns $CODEX_HOME if set, otherwise ~/.codex.
func codexHome() (string, error) {
	if env := strings.TrimSpace(os.Getenv("CODEX_HOME")); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

// AuthPath returns ~/.codex/auth.json (or $CODEX_HOME/auth.json).
func AuthPath() (string, error) {
	dir, err := codexHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "auth.json"), nil
}

// SessionsDir returns ~/.codex/sessions (or $CODEX_HOME/sessions).
func SessionsDir() (string, error) {
	dir, err := codexHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "sessions"), nil
}

// Available reports whether Codex credentials or session logs exist on this machine.
func Available() bool {
	if p, err := AuthPath(); err == nil {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return true
		}
	}
	dir, err := SessionsDir()
	if err != nil {
		return false
	}
	st, err := os.Stat(dir)
	return err == nil && st.IsDir()
}

type rateLimits struct {
	LimitID   string       `json:"limit_id"`
	Primary   *limitWindow `json:"primary"`
	Secondary *limitWindow `json:"secondary"`
	PlanType  string       `json:"plan_type"`
	Credits   *credits     `json:"credits"`
}

type credits struct {
	HasCredits bool `json:"has_credits"`
	Unlimited  bool `json:"unlimited"`
	// Balance is a string, a number, or null when the account hides it.
	Balance json.RawMessage `json:"balance"`
}

type limitWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int     `json:"window_minutes"`
	ResetsAt      int64   `json:"resets_at"`
}

type entry struct {
	Type    string `json:"type"`
	Payload *struct {
		Type       string      `json:"type"`
		RateLimits *rateLimits `json:"rate_limits"`
	} `json:"payload"`
	RateLimits *rateLimits `json:"rate_limits"`
}

type authFile struct {
	Tokens *struct {
		AccessToken string `json:"access_token"`
		AccountID   string `json:"account_id"`
		IDToken     string `json:"id_token"`
	} `json:"tokens"`
}

type whamUsage struct {
	PlanType  string   `json:"plan_type"`
	Credits   *credits `json:"credits"`
	RateLimit *struct {
		Allowed         *bool       `json:"allowed"`
		LimitReached    bool        `json:"limit_reached"`
		PrimaryWindow   *whamWindow `json:"primary_window"`
		SecondaryWindow *whamWindow `json:"secondary_window"`
	} `json:"rate_limit"`
}

type whamWindow struct {
	UsedPercent        float64 `json:"used_percent"`
	LimitWindowSeconds int     `json:"limit_window_seconds"`
	ResetAfterSeconds  int     `json:"reset_after_seconds"`
	ResetAt            int64   `json:"reset_at"`
}

func usageURL() string {
	if env := strings.TrimSpace(os.Getenv("AGENTBAR_CODEX_USAGE_URL")); env != "" {
		return env
	}
	return DefaultUsageURL
}

// Collect reads quota, then the workspaces the login can switch between. The
// list is best effort: older Codex versions cannot provide it.
func Collect(ctx context.Context, timeout time.Duration) (schema.Provider, error) {
	accounts := make(chan []schema.AccountOption, 1)
	go func() {
		list, _ := Workspaces(ctx)
		accounts <- list
	}()
	p, err := collectUsage(ctx, timeout)
	if p.Status == schema.StatusOK {
		p.Accounts = <-accounts
	}
	return p, err
}

// collectUsage queries OpenAI's live Codex usage endpoint using ~/.codex/auth.json
// and falls back to local session logs when credentials or the network fail.
func collectUsage(ctx context.Context, timeout time.Duration) (schema.Provider, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	now := time.Now()
	var apiErr error
	if authPath, err := AuthPath(); err == nil {
		if rl, err := fetchUsage(ctx, authPath, usageURL(), now); err == nil {
			p := Build(rl, now)
			p.Account = schema.AccountLabel(p.Account, authEmail(authPath))
			return p, nil
		} else {
			apiErr = err
		}
	}

	dir, err := SessionsDir()
	if err != nil {
		if apiErr != nil {
			return errorProvider(apiErr), apiErr
		}
		return errorProvider(err), err
	}

	var minSessionMod time.Time
	if apiErr != nil {
		minSessionMod = now.Add(-maxFallbackSessionAge)
	}
	rl, err := latestRateLimitsSince(ctx, dir, minSessionMod)
	if err != nil {
		if apiErr != nil {
			return errorProvider(apiErr), apiErr
		}
		return errorProvider(err), err
	}
	return Build(rl, now), nil
}

func readAuth(path string) (accessToken, accountID string, err error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", errNotSignedIn
	}
	if err != nil {
		return "", "", err
	}
	var a authFile
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", "", err
	}
	if a.Tokens == nil || strings.TrimSpace(a.Tokens.AccessToken) == "" {
		return "", "", errors.New("codex auth.json has no access token")
	}
	return strings.TrimSpace(a.Tokens.AccessToken), strings.TrimSpace(a.Tokens.AccountID), nil
}

// authEmail returns the signed-in email from the local id_token, or "". The
// token is only read for display, so its signature is not checked.
func authEmail(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var a authFile
	if err := json.Unmarshal(raw, &a); err != nil || a.Tokens == nil {
		return ""
	}
	parts := strings.Split(a.Tokens.IDToken, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	return strings.TrimSpace(claims.Email)
}

func fetchUsage(ctx context.Context, authPath, endpoint string, now time.Time) (*rateLimits, error) {
	token, accountID, err := readAuth(authPath)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "codex-cli")
	if accountID != "" {
		req.Header.Set("ChatGPT-Account-Id", accountID)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		if rl, err := parseUsageResponse(body, now); err == nil {
			return rl, nil
		}
		return nil, fmt.Errorf("codex usage API returned HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("codex usage API returned HTTP %d", resp.StatusCode)
	}
	return parseUsageResponse(body, now)
}

func parseUsageResponse(body []byte, now time.Time) (*rateLimits, error) {
	var u whamUsage
	if err := json.Unmarshal(body, &u); err != nil {
		return nil, err
	}
	if u.RateLimit == nil {
		return nil, errors.New("codex usage response missing rate_limit")
	}
	rl := &rateLimits{
		LimitID:   "codex",
		PlanType:  u.PlanType,
		Credits:   u.Credits,
		Primary:   toLimitWindow(u.RateLimit.PrimaryWindow, now),
		Secondary: toLimitWindow(u.RateLimit.SecondaryWindow, now),
	}
	exhausted := u.RateLimit.LimitReached || (u.RateLimit.Allowed != nil && !*u.RateLimit.Allowed)
	if exhausted {
		if rl.Primary == nil && rl.Secondary == nil {
			rl.Primary = &limitWindow{
				UsedPercent:   100,
				WindowMinutes: schema.WeeklyWindowMinutes,
			}
		} else if rl.Primary != nil && rl.Secondary == nil && rl.Primary.UsedPercent < 100 {
			rl.Primary.UsedPercent = 100
		}
	}
	if rl.Primary == nil && rl.Secondary == nil {
		return nil, errors.New("codex usage response has no rate limit windows")
	}
	return rl, nil
}

func toLimitWindow(w *whamWindow, now time.Time) *limitWindow {
	if w == nil {
		return nil
	}
	resetsAt := w.ResetAt
	if resetsAt <= 0 && w.ResetAfterSeconds > 0 {
		resetsAt = now.Add(time.Duration(w.ResetAfterSeconds) * time.Second).Unix()
	}
	return &limitWindow{
		UsedPercent:   w.UsedPercent,
		WindowMinutes: w.LimitWindowSeconds / 60,
		ResetsAt:      resetsAt,
	}
}

func latestRateLimits(ctx context.Context, dir string) (*rateLimits, error) {
	return latestRateLimitsSince(ctx, dir, time.Time{})
}

func latestRateLimitsSince(ctx context.Context, dir string, minMod time.Time) (*rateLimits, error) {
	files, err := sessionFiles(dir, minMod)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("no codex session files found")
	}
	for _, path := range files {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		rl, err := fileRateLimits(path)
		if err != nil || rl == nil {
			continue
		}
		return rl, nil
	}
	return nil, errors.New("no rate limits in recent codex sessions")
}

// sessionFiles returns .jsonl paths newest first, capped at maxFiles.
func sessionFiles(root string, minMod time.Time) ([]string, error) {
	type file struct {
		path string
		mod  time.Time
	}
	var files []file
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		if !minMod.IsZero() && info.ModTime().Before(minMod) {
			return nil
		}
		files = append(files, file{path, info.ModTime()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.After(files[j].mod) })
	if len(files) > maxFiles {
		files = files[:maxFiles]
	}
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.path
	}
	return paths, nil
}

// fileRateLimits reads the file tail and returns the newest rate limits.
func fileRateLimits(path string) (*rateLimits, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	offset := st.Size() - maxTailBytes
	skipFirst := false
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, err
		}
		skipFirst = true
	}

	var lines []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if skipFirst && len(lines) > 0 {
		lines = lines[1:] // partial line from the seek offset
	}

	for i := len(lines) - 1; i >= 0; i-- {
		if !strings.Contains(lines[i], `"rate_limits"`) {
			continue
		}
		var e entry
		if err := json.Unmarshal([]byte(lines[i]), &e); err != nil {
			continue
		}
		if e.Payload != nil && e.Payload.RateLimits != nil {
			return e.Payload.RateLimits, nil
		}
		if e.RateLimits != nil {
			return e.RateLimits, nil
		}
	}
	return nil, nil
}

// Build maps rate limits into a provider. Primary/secondary are labeled by
// their real window length: this machine reports the weekly quota as primary.
func Build(rl *rateLimits, now time.Time) schema.Provider {
	p := schema.Provider{
		ID:      "codex",
		Name:    "Codex",
		Account: planLabel(rl.PlanType),
		Status:  schema.StatusOK,
		Groups:  []schema.ModelGroup{},
	}
	if rl == nil {
		p.Status = schema.StatusError
		p.Error = "no codex rate limits"
		return p
	}

	p.Credits = creditsLabel(rl.Credits)

	group := schema.ModelGroup{ID: "codex", Name: "Codex"}
	seen := map[string]bool{}
	for _, w := range []struct {
		limit    *limitWindow
		fallback string
	}{
		{rl.Primary, "five_hour"},
		{rl.Secondary, "weekly"},
	} {
		if w.limit == nil {
			continue
		}
		id, label, minutes := windowSpec(w.limit.WindowMinutes, w.fallback)
		if seen[id] {
			continue
		}
		seen[id] = true
		group.Windows = append(group.Windows, buildWindow(w.limit, id, label, minutes, now))
	}
	if len(group.Windows) == 0 {
		p.Status = schema.StatusError
		p.Error = "codex rate limits have no windows"
		return p
	}
	p.Groups = append(p.Groups, group)
	return p
}

func windowSpec(minutes int, fallback string) (id, label string, windowMinutes int) {
	switch {
	case minutes <= 0:
		if fallback == "weekly" {
			return "weekly", "Weekly", schema.WeeklyWindowMinutes
		}
		return "five_hour", "5h", schema.FiveHourWindowMinutes
	case minutes <= 6*60:
		return "five_hour", "5h", minutes
	case minutes >= 14*24*60:
		return "monthly", "Monthly", minutes
	default:
		return "weekly", "Weekly", minutes
	}
}

func buildWindow(l *limitWindow, id, label string, minutes int, now time.Time) schema.QuotaWindow {
	w := schema.QuotaWindow{
		ID:            id,
		Label:         label,
		RawLabel:      label,
		RemainingPct:  clamp(100 - l.UsedPercent),
		UsedPct:       clamp(l.UsedPercent),
		WindowMinutes: minutes,
	}
	if l.ResetsAt > 0 {
		mins := int(time.Unix(l.ResetsAt, 0).Sub(now).Minutes())
		if mins <= 0 {
			w.RemainingPct = 100
			w.StatusText = "Quota available"
		} else {
			w.ResetsInMinutes = &mins
		}
	}
	return w
}

func clamp(p float64) float64 {
	if p < 0 {
		return 0
	}
	if p > 100 {
		return 100
	}
	return p
}

func creditsLabel(c *credits) string {
	switch {
	case c == nil:
		return ""
	case c.Unlimited:
		return "Unlimited"
	case !c.HasCredits:
		return ""
	}
	balance, err := strconv.ParseFloat(strings.Trim(string(c.Balance), `"`), 64)
	if err != nil {
		return "Available"
	}
	return strconv.FormatFloat(math.Round(balance*100)/100, 'f', -1, 64)
}

func planLabel(plan string) string {
	switch strings.ToLower(plan) {
	case "":
		return ""
	case "plus":
		return "Plus"
	case "pro":
		return "Pro"
	case "team":
		return "Team"
	case "self_serve_business_prolite":
		return "Business Premium" // the name Codex itself shows
	case "self_serve_business_usage_based":
		return "Business"
	case "free":
		return "Free"
	default:
		return strings.ToUpper(plan[:1]) + strings.ReplaceAll(plan[1:], "_", " ")
	}
}

func errorProvider(err error) schema.Provider {
	status := schema.StatusError
	if errors.Is(err, errNotSignedIn) {
		status = schema.StatusNotSignedIn
	}
	return schema.Provider{
		ID:     "codex",
		Name:   "Codex",
		Status: status,
		Error:  err.Error(),
		Groups: []schema.ModelGroup{},
	}
}
