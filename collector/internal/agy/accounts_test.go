package agy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"agentbar/collector/internal/schema"
)

type fakeStore map[string]string

func (f fakeStore) get(s, a string) (string, error) {
	if v, ok := f[s+"/"+a]; ok {
		return v, nil
	}
	return "", errors.New("missing")
}
func (f fakeStore) set(s, a, v string) error { f[s+"/"+a] = v; return nil }
func (f fakeStore) remove(s, a string) error { delete(f, s+"/"+a); return nil }

const liveKey = liveService + "/" + liveAccount

func loginJSON(email, token string) string {
	return `{"token":{"refresh_token":"` + token + `"},"id_token_email":"` + email + `","tier_display_name":"Ultra"}`
}

func setup(t *testing.T) fakeStore {
	t.Helper()
	store := fakeStore{}
	old := keychain
	keychain = store
	t.Cleanup(func() { keychain = old })
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	return store
}

func mustLogin(t *testing.T, email, token string) login {
	t.Helper()
	l, err := parseLogin([]byte(loginJSON(email, token)))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestSwitchAccountKeepsNewestCopyOfOldLogin(t *testing.T) {
	store := setup(t)
	if err := save(mustLogin(t, "a@example.com", "stale")); err != nil {
		t.Fatal(err)
	}
	b := mustLogin(t, "b@example.com", "b")
	if err := save(b); err != nil {
		t.Fatal(err)
	}
	fresh := mustLogin(t, "a@example.com", "fresh")
	store[liveKey] = fresh.value

	if err := SwitchAccount("b@example.com"); err != nil {
		t.Fatal(err)
	}
	if store[liveKey] != b.value {
		t.Error("agy's login was not replaced")
	}
	if store[savedService+"/a@example.com"] != fresh.value {
		t.Error("the renewed login was not saved before switching")
	}
}

func TestSwitchAccountUnknownLeavesLoginAlone(t *testing.T) {
	store := setup(t)
	store[liveKey] = mustLogin(t, "a@example.com", "a").value
	before := store[liveKey]
	if err := SwitchAccount("nobody@example.com"); err == nil || store[liveKey] != before {
		t.Fatalf("err = %v, login changed = %v", err, store[liveKey] != before)
	}
}

func fakeAgy(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/bin:/usr/bin")
}

func TestAddAccountSavesBothAndKeepsCurrent(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	store := setup(t)
	live := mustLogin(t, "a@example.com", "a").value
	store[liveKey] = live
	fakeAgy(t, `mkdir -p "$HOME/.gemini/x"; echo '{}' > "$HOME/.gemini/settings.json"; echo '`+loginJSON("b@example.com", "b")+`' > "$HOME/.gemini/x/token"`)

	if err := AddAccount(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store[liveKey] != live {
		t.Error("adding an account changed the current login")
	}
	p := schema.Provider{Account: "a@example.com"}
	describe(&p)
	if p.Account != "Ultra · a@example.com" || len(p.Accounts) != 2 || !p.Accounts[0].Active || p.Accounts[1].ID != "b@example.com" {
		t.Errorf("provider = %+v", p)
	}
	if err := RemoveAccount("b@example.com"); err != nil || len(loadIndex()) != 1 {
		t.Errorf("remove: %v, index %v", err, loadIndex())
	}
}

func TestAddAccountCancelled(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	store := setup(t)
	store[liveKey] = mustLogin(t, "a@example.com", "a").value
	fakeAgy(t, "exit 1")
	if err := AddAccount(context.Background()); err == nil || len(store) != 1 || len(loadIndex()) != 0 {
		t.Errorf("err = %v, store has %d items", err, len(store))
	}
}
