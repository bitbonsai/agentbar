package codex

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"agentbar/collector/internal/schema"
)

func TestBuildWeeklyPrimary(t *testing.T) {
	now := time.Now()
	reset := now.Add(72 * time.Hour).Unix()
	rl := &rateLimits{
		Primary:  &limitWindow{UsedPercent: 89, WindowMinutes: 10080, ResetsAt: reset},
		PlanType: "plus",
	}
	p := Build(rl, now)

	if p.ID != "codex" || p.Name != "Codex" || p.Account != "Plus" {
		t.Fatalf("provider = %+v", p)
	}
	if len(p.Groups) != 1 || len(p.Groups[0].Windows) != 1 {
		t.Fatalf("groups = %+v", p.Groups)
	}
	w := p.Groups[0].Windows[0]
	if w.ID != "weekly" || w.Label != "Weekly" || w.WindowMinutes != 10080 {
		t.Errorf("window = %s/%s/%dm", w.ID, w.Label, w.WindowMinutes)
	}
	if w.RemainingPct != 11 {
		t.Errorf("remaining = %v, want 11", w.RemainingPct)
	}
	if w.ResetsInMinutes == nil || *w.ResetsInMinutes < 71*60 || *w.ResetsInMinutes > 73*60 {
		t.Errorf("resets = %v, want ~4320", w.ResetsInMinutes)
	}
}

func TestBuildPrimaryFiveHourAndSecondaryWeekly(t *testing.T) {
	now := time.Now()
	rl := &rateLimits{
		Primary:   &limitWindow{UsedPercent: 40, WindowMinutes: 300, ResetsAt: now.Add(2 * time.Hour).Unix()},
		Secondary: &limitWindow{UsedPercent: 20, WindowMinutes: 10080, ResetsAt: now.Add(100 * time.Hour).Unix()},
	}
	p := Build(rl, now)
	ws := p.Groups[0].Windows
	if len(ws) != 2 {
		t.Fatalf("got %d windows", len(ws))
	}
	if ws[0].ID != "five_hour" || ws[0].Label != "5h" || ws[0].RemainingPct != 60 {
		t.Errorf("primary = %+v", ws[0])
	}
	if ws[1].ID != "weekly" || ws[1].RemainingPct != 80 {
		t.Errorf("secondary = %+v", ws[1])
	}
}

func TestBuildPassedResetRefillsQuota(t *testing.T) {
	now := time.Now()
	rl := &rateLimits{
		Primary: &limitWindow{UsedPercent: 95, WindowMinutes: 300, ResetsAt: now.Add(-time.Hour).Unix()},
	}
	w := Build(rl, now).Groups[0].Windows[0]
	if w.RemainingPct != 100 || w.ResetsInMinutes != nil || w.StatusText != "Quota available" {
		t.Errorf("window = %+v, want full quota", w)
	}
}

func TestBuildDefaultsMissingWindowMinutes(t *testing.T) {
	now := time.Now()
	rl := &rateLimits{
		Primary:   &limitWindow{UsedPercent: 10, ResetsAt: now.Add(time.Hour).Unix()},
		Secondary: &limitWindow{UsedPercent: 10, ResetsAt: now.Add(time.Hour).Unix()},
	}
	ws := Build(rl, now).Groups[0].Windows
	if len(ws) != 2 || ws[0].ID != "five_hour" || ws[1].ID != "weekly" {
		t.Fatalf("windows = %+v", ws)
	}
}

func TestFileRateLimitsReadsNewestTail(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour).Unix()
	lines := []string{
		`{"type":"session_meta","payload":{"id":"abc"}}`,
		`{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":10,"window_minutes":300,"resets_at":1}}}}`,
		`{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":25,"window_minutes":300,"resets_at":` + strconv.FormatInt(reset, 10) + `}}}}`,
	}
	path := writeFixture(t, lines)
	rl, err := fileRateLimits(path)
	if err != nil {
		t.Fatalf("fileRateLimits: %v", err)
	}
	if rl == nil || rl.Primary == nil || rl.Primary.UsedPercent != 25 {
		t.Fatalf("rate limits = %+v, want the latest 25%%", rl)
	}
}

func TestLatestRateLimitsSkipsBrokenNewestFile(t *testing.T) {
	dir := t.TempDir()
	older := filepath.Join(dir, "old.jsonl")
	if err := os.WriteFile(older, []byte(`{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":30,"window_minutes":300,"resets_at":99}}}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	newer := filepath.Join(dir, "new.jsonl")
	if err := os.WriteFile(newer, []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(newer, future, future); err != nil {
		t.Fatal(err)
	}
	rl, err := latestRateLimits(context.Background(), dir)
	if err != nil {
		t.Fatalf("latestRateLimits: %v", err)
	}
	if rl.Primary == nil || rl.Primary.UsedPercent != 30 {
		t.Fatalf("rate limits = %+v", rl)
	}
}

func TestFinalizeAddsPace(t *testing.T) {
	now := time.Now()
	rl := &rateLimits{Primary: &limitWindow{UsedPercent: 50, WindowMinutes: 300, ResetsAt: now.Add(150 * time.Minute).Unix()}}
	snap := schema.NewSnapshot()
	snap.Providers = append(snap.Providers, Build(rl, now))
	snap.Finalize()
	w := snap.Providers[0].Groups[0].Windows[0]
	if w.PaceRemainingPct == nil || *w.PaceRemainingPct < 49 || *w.PaceRemainingPct > 51 {
		t.Errorf("pace = %v, want ~50", w.PaceRemainingPct)
	}
}

func writeFixture(t *testing.T, lines []string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	body := ""
	for _, line := range lines {
		body += line + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFetchUsageMapsWhamResponse(t *testing.T) {
	now := time.Now()
	reset := now.Add(6*24*time.Hour + 15*time.Hour).Unix()

	var gotAuth, gotAccount string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAccount = r.Header.Get("ChatGPT-Account-Id")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"plan_type": "plus",
			"rate_limit": {
				"primary_window": {
					"used_percent": 25,
					"limit_window_seconds": 604800,
					"reset_after_seconds": 575145,
					"reset_at": ` + strconv.FormatInt(reset, 10) + `
				},
				"secondary_window": null
			}
		}`))
	}))
	defer srv.Close()

	authPath := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"tok-123","account_id":"acct-456"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	rl, err := fetchUsage(context.Background(), authPath, srv.URL, now)
	if err != nil {
		t.Fatalf("fetchUsage: %v", err)
	}
	if gotAuth != "Bearer tok-123" {
		t.Errorf("Authorization = %q, want Bearer tok-123", gotAuth)
	}
	if gotAccount != "acct-456" {
		t.Errorf("ChatGPT-Account-Id = %q, want acct-456", gotAccount)
	}

	p := Build(rl, now)
	if p.Account != "Plus" || len(p.Groups) != 1 || len(p.Groups[0].Windows) != 1 {
		t.Fatalf("provider = %+v", p)
	}
	w := p.Groups[0].Windows[0]
	if w.ID != "weekly" || w.RemainingPct != 75 || w.WindowMinutes != 10080 {
		t.Errorf("window = %+v, want weekly 75%% remaining", w)
	}
}

func TestCollectPrefersLiveAPIOverStaleSessionLogs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)

	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"tokens":{"access_token":"tok-live"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sessionsDir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(sessionsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	reset := time.Now().Add(48 * time.Hour).Unix()
	stale := `{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"plan_type":"plus","primary":{"used_percent":4,"window_minutes":10080,"resets_at":` + strconv.FormatInt(reset, 10) + `}}}}` + "\n"
	if err := os.WriteFile(filepath.Join(sessionsDir, "stale.jsonl"), []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"plan_type": "plus",
			"rate_limit": {
				"primary_window": {
					"used_percent": 25,
					"limit_window_seconds": 604800,
					"reset_at": ` + strconv.FormatInt(reset, 10) + `
				}
			}
		}`))
	}))
	defer srv.Close()
	t.Setenv("AGENTBAR_CODEX_USAGE_URL", srv.URL)

	p, err := collectUsage(context.Background(), 2*time.Second)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if p.Status != schema.StatusOK || p.Groups[0].Windows[0].RemainingPct != 75 {
		t.Fatalf("provider = %+v, want 75%% remaining from live API", p)
	}
}

func TestCollectFallsBackToSessionLogsOnAPIError(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)

	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"tokens":{"access_token":"expired"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sessionsDir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(sessionsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	reset := time.Now().Add(48 * time.Hour).Unix()
	local := `{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"plan_type":"plus","primary":{"used_percent":12,"window_minutes":10080,"resets_at":` + strconv.FormatInt(reset, 10) + `}}}}` + "\n"
	if err := os.WriteFile(filepath.Join(sessionsDir, "local.jsonl"), []byte(local), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	t.Setenv("AGENTBAR_CODEX_USAGE_URL", srv.URL)

	p, err := collectUsage(context.Background(), 2*time.Second)
	if err != nil {
		t.Fatalf("Collect fallback: %v", err)
	}
	if p.Status != schema.StatusOK || p.Groups[0].Windows[0].RemainingPct != 88 {
		t.Fatalf("provider = %+v, want 88%% remaining from fallback session log", p)
	}
}

func TestParseUsageResponseUsesResetAfterSecondsFallback(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	rl, err := parseUsageResponse([]byte(`{
		"plan_type": "pro",
		"rate_limit": {
			"primary_window": {
				"used_percent": 10,
				"limit_window_seconds": 18000,
				"reset_after_seconds": 3600
			}
		}
	}`), now)
	if err != nil {
		t.Fatalf("parseUsageResponse: %v", err)
	}
	if rl.Primary.WindowMinutes != 300 || rl.Primary.ResetsAt != now.Unix()+3600 {
		t.Fatalf("primary = %+v", rl.Primary)
	}
}

func TestCollectRejectsStaleSessionLogWhenAPIFails(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)

	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"tokens":{"access_token":"tok"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sessionsDir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(sessionsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	reset := time.Now().Add(48 * time.Hour).Unix()
	stalePath := filepath.Join(sessionsDir, "stale.jsonl")
	stale := `{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"plan_type":"plus","primary":{"used_percent":4,"window_minutes":10080,"resets_at":` + strconv.FormatInt(reset, 10) + `}}}}` + "\n"
	if err := os.WriteFile(stalePath, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stalePath, old, old); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	t.Setenv("AGENTBAR_CODEX_USAGE_URL", srv.URL)

	p, err := collectUsage(context.Background(), 2*time.Second)
	if err == nil || p.Status != schema.StatusError {
		t.Fatalf("got status=%s err=%v, want error instead of stale 96%%", p.Status, err)
	}
}

func TestAccountLabelFromIDToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"me@example.com"}`))
	for _, tc := range []struct{ idToken, want string }{
		{"h." + claims + ".s", "Plus · me@example.com"},
		{"not-a-jwt", "Plus"},
		{"", "Plus"},
	} {
		if err := os.WriteFile(path, []byte(`{"tokens":{"id_token":"`+tc.idToken+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := schema.AccountLabel("Plus", authEmail(path)); got != tc.want {
			t.Errorf("id_token %q: got %q, want %q", tc.idToken, got, tc.want)
		}
	}
}

func TestPlanLabel(t *testing.T) {
	for plan, want := range map[string]string{
		"":                            "",
		"team":                        "Team",
		"self_serve_business_prolite": "Business Premium",
		"some_new_plan":               "Some new plan",
	} {
		if got := planLabel(plan); got != want {
			t.Errorf("planLabel(%q) = %q, want %q", plan, got, want)
		}
	}
}

func TestUsageResponseCredits(t *testing.T) {
	for credits, want := range map[string]string{
		`null`: "",
		`{"has_credits":false,"unlimited":false,"balance":"0"}`:      "",
		`{"has_credits":true,"unlimited":false,"balance":null}`:      "Available",
		`{"has_credits":true,"unlimited":false,"balance":"812.456"}`: "812.46",
		`{"has_credits":true,"unlimited":false,"balance":1000}`:      "1000",
		`{"has_credits":true,"unlimited":true,"balance":null}`:       "Unlimited",
	} {
		rl, err := parseUsageResponse([]byte(`{"plan_type":"team","credits":`+credits+`,"rate_limit":{"primary_window":{"used_percent":100,"limit_window_seconds":18000}}}`), time.Now())
		if err != nil {
			t.Fatalf("%s: %v", credits, err)
		}
		if got := Build(rl, time.Now()).Credits; got != want {
			t.Errorf("%s: credits = %q, want %q", credits, got, want)
		}
	}
}

func TestCollectReportsNotSignedInWithoutAuthFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}

	p, err := collectUsage(context.Background(), 2*time.Second)
	if err == nil || p.Status != schema.StatusNotSignedIn {
		t.Fatalf("got status=%s err=%v, want not_signed_in", p.Status, err)
	}
}

func TestFetchUsageParses429ExhaustedBody(t *testing.T) {
	now := time.Now()
	reset := now.Add(48 * time.Hour).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{
			"plan_type": "plus",
			"rate_limit": {
				"allowed": false,
				"limit_reached": true,
				"primary_window": {
					"used_percent": 100,
					"limit_window_seconds": 604800,
					"reset_at": ` + strconv.FormatInt(reset, 10) + `
				}
			}
		}`))
	}))
	defer srv.Close()

	authPath := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"tok"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	rl, err := fetchUsage(context.Background(), authPath, srv.URL, now)
	if err != nil {
		t.Fatalf("fetchUsage 429: %v", err)
	}
	w := Build(rl, now).Groups[0].Windows[0]
	if w.RemainingPct != 0 || w.UsedPct != 100 {
		t.Fatalf("window = %+v, want 0%% remaining", w)
	}
}

func TestParseUsageResponseLimitReachedWithoutWindows(t *testing.T) {
	now := time.Now()
	rl, err := parseUsageResponse([]byte(`{
		"plan_type": "plus",
		"rate_limit": {
			"allowed": false,
			"limit_reached": true,
			"primary_window": null,
			"secondary_window": null
		}
	}`), now)
	if err != nil {
		t.Fatalf("parseUsageResponse: %v", err)
	}
	w := Build(rl, now).Groups[0].Windows[0]
	if w.RemainingPct != 0 || w.UsedPct != 100 {
		t.Fatalf("window = %+v, want 0%% remaining", w)
	}
}

func TestParseUsageResponseObjectRateLimitReachedType(t *testing.T) {
	now := time.Now()
	pReset := now.Add(time.Hour).Unix()
	sReset := now.Add(6 * 24 * time.Hour).Unix()
	rl, err := parseUsageResponse([]byte(`{
		"plan_type": "plus",
		"rate_limit": {
			"allowed": false,
			"limit_reached": true,
			"primary_window": {
				"used_percent": 100,
				"limit_window_seconds": 18000,
				"reset_after_seconds": 3600,
				"reset_at": `+strconv.FormatInt(pReset, 10)+`
			},
			"secondary_window": {
				"used_percent": 42,
				"limit_window_seconds": 604800,
				"reset_after_seconds": 518400,
				"reset_at": `+strconv.FormatInt(sReset, 10)+`
			}
		},
		"rate_limit_reached_type": {
			"type": "rate_limit_reached",
			"details": "default"
		}
	}`), now)
	if err != nil {
		t.Fatalf("parseUsageResponse: %v", err)
	}
	ws := Build(rl, now).Groups[0].Windows
	if len(ws) != 2 {
		t.Fatalf("got %d windows, want 2", len(ws))
	}
	if ws[0].ID != "five_hour" || ws[0].RemainingPct != 0 {
		t.Errorf("primary = %+v, want five_hour 0%%", ws[0])
	}
	if ws[1].ID != "weekly" || ws[1].RemainingPct != 58 {
		t.Errorf("secondary = %+v, want weekly 58%%", ws[1])
	}
}
