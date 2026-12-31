package codex

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// loginHome sets up a signed-in Codex home and a codex command running script.
func loginHome(t *testing.T, config, script string) string {
	t.Helper()
	bin, home := t.TempDir(), t.TempDir()
	for path, body := range map[string]string{
		filepath.Join(bin, "codex"):        "#!/bin/sh\n" + script + "\n",
		filepath.Join(home, "auth.json"):   "old",
		filepath.Join(home, "config.toml"): config,
	} {
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":/bin:/usr/bin")
	t.Setenv("CODEX_HOME", home)
	return home
}

func checkHome(t *testing.T, home, wantAuth string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(home, "auth.json"))
	if err != nil || string(raw) != wantAuth {
		t.Errorf("auth.json = %q (%v), want %q", raw, err, wantAuth)
	}
	if left, _ := filepath.Glob(filepath.Join(home, ".agentbar-login-*")); len(left) > 0 {
		t.Errorf("temporary login left behind: %v", left)
	}
}

func TestLoginReplacesAuthOnSuccess(t *testing.T) {
	home := loginHome(t, "", `test -f "$CODEX_HOME/config.toml" && printf new > "$CODEX_HOME/auth.json"`)
	if err := Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkHome(t, home, "new")
}

func TestLoginKeepsOldAuthWhenAbandoned(t *testing.T) {
	// Codex drops the login in its home before opening the browser.
	home := loginHome(t, "", `rm -f "$CODEX_HOME/auth.json"; exit 1`)
	if err := Login(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	checkHome(t, home, "old")
}

func TestLoginUsesRealHomeForKeyring(t *testing.T) {
	home := loginHome(t, "cli_auth_credentials_store = \"keyring\"\n", `printf direct > "$CODEX_HOME/auth.json"`)
	if err := Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkHome(t, home, "direct")
}
