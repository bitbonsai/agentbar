package claude

import (
	"testing"
	"time"
)

const subscriptionScreen = `Claude Code v2.1.330
Claude Max with high effort · Claude Max plan
/Users/you/project
❯ /usage
Settings  Status   Config   Usage   Stats
Plan usage limits
Current session
███░░░░░░░ 42% used
Resets in 2h 15m
Current week (all models)
█░░░░░░░░░ 12.5% used
Resets Monday at 9:00 AM
←/→ to switch · Esc to close
`

const apiBillingScreen = `Claude Code v2.1.330
Opus 5.5 with medium effort · API Usage Billing
/tmp/scratch
Settings  Status   Config   Usage   Stats
Session
Estimated cost: $0.0000
Total duration (API): 0s
Usage: 0 input, 0 output, 0 cache read, 0 cache write
←/→ to switch · Esc to close
`

func TestParseSubscriptionScreen(t *testing.T) {
	p := Parse(subscriptionScreen)
	if p.ID != "claude" || p.Name != "Claude Code" {
		t.Fatalf("identity = %q/%q", p.ID, p.Name)
	}
	if p.Account != "Claude Max plan" {
		t.Errorf("account = %q, want Claude Max plan", p.Account)
	}
	if len(p.Groups) != 1 || len(p.Groups[0].Windows) != 2 {
		t.Fatalf("groups = %+v", p.Groups)
	}
	session, week := p.Groups[0].Windows[0], p.Groups[0].Windows[1]
	if session.ID != "five_hour" || session.Label != "5h" || session.WindowMinutes != 300 {
		t.Errorf("session window = %+v", session)
	}
	if session.RemainingPct != 58 {
		t.Errorf("session remaining = %v, want 58", session.RemainingPct)
	}
	if session.ResetsInMinutes == nil || *session.ResetsInMinutes != 135 {
		t.Errorf("session resets = %v, want 135", session.ResetsInMinutes)
	}
	if week.ID != "weekly" || week.RemainingPct != 87.5 {
		t.Errorf("week window = %+v", week)
	}
	if week.StatusText != "Resets Monday at 9:00 AM" {
		t.Errorf("week status = %q", week.StatusText)
	}
}

func TestParseStripsANSI(t *testing.T) {
	raw := "\x1b[2J\x1b[1;1HCurrent session\r\n\x1b[32m███ 30% used\x1b[0m\r\nResets in 45m\r\n"
	p := Parse(raw)
	if len(p.Groups) != 1 || len(p.Groups[0].Windows) != 1 {
		t.Fatalf("groups = %+v", p.Groups)
	}
	w := p.Groups[0].Windows[0]
	if w.RemainingPct != 70 || w.ResetsInMinutes == nil || *w.ResetsInMinutes != 45 {
		t.Errorf("window = %+v", w)
	}
}

func TestParseAPIBillingHasNoQuota(t *testing.T) {
	p := Parse(apiBillingScreen)
	if p.Status != "ok" {
		t.Errorf("status = %q, want ok", p.Status)
	}
	if len(p.Groups) != 0 {
		t.Errorf("groups = %+v, want none", p.Groups)
	}
	if p.Account != "API Usage Billing" {
		t.Errorf("account = %q", p.Account)
	}
}

func TestParseSignedOut(t *testing.T) {
	raw := "Please run /login to continue\n"
	if !isSignedOut(raw) {
		t.Fatal("expected signed-out text to be detected")
	}
	if isSignedOut(subscriptionScreen) {
		t.Fatal("subscription screen must not look signed out")
	}
}

func TestSpecForIgnoresSessionMetadata(t *testing.T) {
	for _, line := range []string{
		"Session ID: 598d7a9d",
		"Session name: my session",
		"Sessions: 2.4k",
	} {
		if _, ok := specFor(line); ok {
			t.Errorf("%q must not be a quota label", line)
		}
	}
	for line, want := range map[string]string{
		"Current session":           "five_hour",
		"Current week (all models)": "weekly",
		"Weekly":                    "weekly",
		"Monthly":                   "monthly",
		"5-hour limit":              "five_hour",
	} {
		spec, ok := specFor(line)
		if !ok || spec.id != want {
			t.Errorf("%q -> %+v/%v, want %s", line, spec, ok, want)
		}
	}
}

// Captured from Claude Code 2.1.358 on a Pro account.
const proScreen = `Claude Code v2.1.358
Opus 5.6 with medium effort · Claude Pro
You've got mail · a letter from the Claude Code team ·  /letter  to open
Current session · 2x
0% used
Resets 2:50pm (Europe/Amsterdam) · 2h 20m of 5h
Current week (all models) · Up to 2x
0% used
Resets Dec 26 at 9am (Europe/Amsterdam) · day 6 of 7
←/→ to switch · esc to closeFast mode draws from usage credits, even if your plan has usage left.
`

func TestParseAbsoluteResets(t *testing.T) {
	now := time.Date(2026, 12, 24, 11, 10, 0, 0, time.UTC)
	p := parseAt(proScreen, now)
	if p.Account != "Claude Pro" {
		t.Errorf("account = %q, want Claude Pro", p.Account)
	}
	if len(p.Groups) != 1 || len(p.Groups[0].Windows) != 2 {
		t.Fatalf("groups = %+v", p.Groups)
	}
	for i, want := range []int{160, 44*60 + 50} {
		if got := p.Groups[0].Windows[i].ResetsInMinutes; got == nil || *got != want {
			t.Errorf("window %d resets = %v, want %d", i, got, want)
		}
	}
	if got := accountFrom("←/→ to switch · esc to closeFast mode draws from usage credits, even if your plan has usage left."); got != "" {
		t.Errorf("footer parsed as account %q", got)
	}
}

func TestParseResetAt(t *testing.T) {
	now := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	for line, want := range map[string]int{
		"Resets 1am (UTC)":                120,
		"Resets 01:30 (UTC)":              150,
		"Resets 10:59pm (UTC)":            0, // just passed, not tomorrow
		"Resets Jan 2 at 9am (UTC)":       34 * 60,
		"Resets Jan 2, 2027 at 9am (UTC)": 34 * 60,
		"Resets Monday at 9:00 AM":        -1,
		"Resets in 2h 15m":                -1,
	} {
		got := parseResetAt(line, now, 300)
		if want < 0 {
			if got != nil {
				t.Errorf("%q = %d, want nil", line, *got)
			}
		} else if got == nil || *got != want {
			t.Errorf("%q = %v, want %d", line, got, want)
		}
	}
}

// Captured from a Pro account: the 5h rows repaint without their label after
// the weekly block, and the weekly reset date carries a year.
const repaintScreen = `Opus 5.6 with medium effort · Claude Pro
Current session · 2x
12% used
Resets 4:20pm (Europe/Amsterdam) · 2h 5m of 5h
Current week (all models) · 2x
39% used
Resets Jan 2, 2027 at 9am (Europe/Amsterdam) · day 3 of 7
←/→ to switch · esc to close13% used
Resets 4:20pm (Europe/Amsterdam) · 2h 5m of 5h
`

func TestParsePartialRepaintKeepsWeeklyReset(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 24, 0, 0, time.UTC)
	p := parseAt(repaintScreen, now)
	if len(p.Groups) != 1 || len(p.Groups[0].Windows) != 2 {
		t.Fatalf("groups = %+v", p.Groups)
	}
	for i, want := range []int{176, 4*24*60 + 19*60 + 36} {
		if got := p.Groups[0].Windows[i].ResetsInMinutes; got == nil || *got != want {
			t.Errorf("window %d resets = %v, want %d", i, got, want)
		}
	}
}

func TestParseAuthEmail(t *testing.T) {
	if got := parseAuthEmail([]byte(`{"loggedIn":true,"email":"me@example.com"}`)); got != "me@example.com" {
		t.Errorf("email = %q", got)
	}
	if got := parseAuthEmail([]byte("Not logged in")); got != "" {
		t.Errorf("non-JSON output gave %q, want empty", got)
	}
}
