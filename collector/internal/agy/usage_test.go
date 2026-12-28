package agy

import (
	"testing"
	"time"

	"agentbar/collector/internal/schema"
)

const sampleUsageJSON = `{
  "conversation_id": "",
  "status": "SUCCESS",
  "command": {
    "name": "usage",
    "data": {
      "groups": [
        {
          "name": "Gemini Models",
          "description": "Models within this group: Gemini 4 Neon, Gemini 4 Carbon, Gemini 4 Hydrogen",
          "buckets": [
            {
              "id": "gemini-weekly",
              "name": "Weekly Limit Remaining",
              "window": "weekly",
              "remaining_fraction": 0.9619436860084534,
              "reset_time": "2026-12-17T04:06:41Z"
            },
            {
              "id": "gemini-5h",
              "name": "Five Hour Limit Remaining",
              "window": "5h",
              "remaining_fraction": 0.9696092009544373,
              "reset_time": "2026-12-10T14:06:41Z"
            }
          ]
        },
        {
          "name": "Claude and GPT models",
          "description": "Models within this group: Claude Opus 5.5, Claude Sonnet 5.5",
          "buckets": [
            {
              "id": "3p-weekly",
              "name": "Weekly Limit Remaining",
              "window": "weekly",
              "remaining_fraction": 1
            },
            {
              "id": "3p-5h",
              "name": "Five Hour Limit Remaining",
              "window": "5h",
              "remaining_fraction": 1
            }
          ]
        }
      ]
    }
  }
}`

func TestParseJSON(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 42, 41, 0, time.UTC)
	p, err := ParseJSON([]byte(sampleUsageJSON), now)
	if err != nil {
		t.Fatalf("ParseJSON error: %v", err)
	}
	if p.ID != "antigravity" || p.Name != "Antigravity" || p.Status != schema.StatusOK {
		t.Fatalf("unexpected header: %+v", p)
	}
	if len(p.Groups) != 2 {
		t.Fatalf("got %d groups, want 2", len(p.Groups))
	}

	g0 := p.Groups[0]
	if g0.ID != "gemini-models" || g0.Name != "Gemini Models" {
		t.Fatalf("unexpected group 0: %+v", g0)
	}
	if g0.Description != "Gemini 4 Neon, Gemini 4 Carbon, Gemini 4 Hydrogen" {
		t.Fatalf("unexpected description: %q", g0.Description)
	}
	if len(g0.Windows) != 2 {
		t.Fatalf("got %d windows in group 0, want 2", len(g0.Windows))
	}

	w0 := g0.Windows[0]
	if w0.ID != "weekly" || w0.Label != "Weekly" || w0.WindowMinutes != schema.WeeklyWindowMinutes {
		t.Fatalf("unexpected weekly window: %+v", w0)
	}
	if w0.RemainingPct != 96.19 {
		t.Fatalf("got remainingPct %v, want 96.19", w0.RemainingPct)
	}
	// 2026-12-17 04:06:41 - 2026-12-10 10:42:41 = 6d 17h 24m = 9684 minutes.
	if w0.ResetsInMinutes == nil || *w0.ResetsInMinutes != 9684 {
		t.Fatalf("got resetsInMinutes %v, want 9684", w0.ResetsInMinutes)
	}
	if w0.StatusText != "Resets in 6d 17h 24m" {
		t.Fatalf("got statusText %q, want %q", w0.StatusText, "Resets in 6d 17h 24m")
	}

	w1 := g0.Windows[1]
	if w1.ID != "five_hour" || w1.Label != "5h" || w1.WindowMinutes != schema.FiveHourWindowMinutes {
		t.Fatalf("unexpected 5h window: %+v", w1)
	}
	if w1.RemainingPct != 96.96 {
		t.Fatalf("got remainingPct %v, want 96.96", w1.RemainingPct)
	}
	// 2026-12-10 14:06:41 - 2026-12-10 10:42:41 = 3h 24m = 204 minutes.
	if w1.ResetsInMinutes == nil || *w1.ResetsInMinutes != 204 {
		t.Fatalf("got resetsInMinutes %v, want 204", w1.ResetsInMinutes)
	}

	g1 := p.Groups[1]
	if g1.ID != "claude-and-gpt-models" || g1.Name != "Claude & GPT" {
		t.Fatalf("unexpected group 1: %+v", g1)
	}
	if g1.Windows[0].RemainingPct != 100 || g1.Windows[0].ResetsInMinutes != nil || g1.Windows[0].StatusText != "Quota available" {
		t.Fatalf("unexpected full quota window: %+v", g1.Windows[0])
	}
}

func TestParseJSONNotSignedIn(t *testing.T) {
	p, err := ParseJSON([]byte(`{"status":"ERROR","error":"You are not signed in"}`), time.Now())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if p.Status != schema.StatusNotSignedIn {
		t.Fatalf("got status %q, want %q", p.Status, schema.StatusNotSignedIn)
	}
}

func TestParseAutoDetectsJSON(t *testing.T) {
	p := Parse(sampleUsageJSON)
	if p.Status != schema.StatusOK || len(p.Groups) != 2 {
		t.Fatalf("Parse did not auto-detect JSON: %+v", p)
	}
}

func TestParseAccountFromLog(t *testing.T) {
	log := `I1210 13:07:31.955583       1 server_oauth.go:303] applyAuthResult: email=wolff.whois@gmail.com, authMethod=consumer, quotaProject=
I1210 13:07:31.955598       1 server_oauth.go:316] OAuth: authenticated successfully as wolff.whois@gmail.com`
	if got := parseAccountFromLog(log); got != "wolff.whois@gmail.com" {
		t.Fatalf("got %q, want %q", got, "wolff.whois@gmail.com")
	}
	if got := parseAccountFromLog("no auth lines here"); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}

func TestParseJSONDisabledWindow(t *testing.T) {
	const raw = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{
	  "name":"Claude and GPT models","buckets":[
	    {"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0,"reset_time":"2026-12-29T19:44:59Z"},
	    {"id":"3p-5h","name":"Five Hour Limit Remaining","window":"5h","disabled":true,"remaining_fraction":1}]}]}}}`
	p, err := ParseJSON([]byte(raw), time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ParseJSON error: %v", err)
	}
	weekly, five := p.Groups[0].Windows[0], p.Groups[0].Windows[1]
	if weekly.Disabled || weekly.RemainingPct != 0 {
		t.Errorf("unexpected weekly window: %+v", weekly)
	}
	if !five.Disabled || five.StatusText != "Paused" || five.ResetsInMinutes != nil {
		t.Errorf("unexpected 5h window: %+v", five)
	}
}
