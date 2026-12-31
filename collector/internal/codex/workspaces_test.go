package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeCodex puts a scripted app server on PATH and returns its request log.
func fakeCodex(t *testing.T, switchReply string) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "requests.log")
	script := `#!/bin/sh
while IFS= read -r line; do
  echo "$line" >> "` + log + `"
  case "$line" in
    *'"initialize"'*) echo '{"id":1,"result":{}}' ;;
    *accountSession/list*)
      echo '{"method":"account/updated","params":{}}'
      echo '{"id":2,"result":{"activeSessionId":"s1","sessions":[{"sessionId":"s1","selectedWorkspaceAccountId":"team","workspaces":[{"accountId":"team","name":"Acme","kind":"workspace","canAccessWithSession":true},{"accountId":"me","name":null,"kind":"personal"},{"accountId":"sso","name":"Needs SSO","canAccessWithSession":false},{"accountId":"old","name":"Gone","isDeactivated":true}]}]}}' ;;
    *accountSession/switch*) echo '` + switchReply + `' ;;
  esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	return log
}

func TestWorkspacesListsUsableOnes(t *testing.T) {
	fakeCodex(t, "")
	got, err := Workspaces(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "Acme" || !got[0].Active || got[1].Name != "Personal" || got[1].Active {
		t.Fatalf("workspaces = %+v", got)
	}
}

func TestSwitchWorkspace(t *testing.T) {
	log := fakeCodex(t, `{"id":3,"result":{"sessions":[]}}`)
	if err := SwitchWorkspace(context.Background(), "me"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"accountId":"me","sessionId":"s1"`) {
		t.Fatalf("switch request missing ids:\n%s", raw)
	}
}

func TestSwitchWorkspaceReportsError(t *testing.T) {
	fakeCodex(t, `{"id":3,"error":{"code":-32600,"message":"The selected workspace is unavailable"}}`)
	err := SwitchWorkspace(context.Background(), "me")
	if err == nil || err.Error() != "The selected workspace is unavailable" {
		t.Fatalf("err = %v", err)
	}
}
