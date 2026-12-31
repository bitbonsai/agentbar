package agy

import (
	"os"
	"strings"
	"testing"
)

// TestSecurityCLI uses a throwaway item in the real Keychain, on request only.
func TestSecurityCLI(t *testing.T) {
	if os.Getenv("AGENTBAR_TEST_KEYCHAIN") == "" {
		t.Skip("set AGENTBAR_TEST_KEYCHAIN=1 to use the real Keychain")
	}
	const service, account = "AgentBar selftest", "test@example.com"
	k := securityCLI{}
	for _, want := range []string{valuePrefix + strings.Repeat("QUJD+/==", 110), valuePrefix + "second"} {
		if err := k.set(service, account, want); err != nil {
			t.Fatal(err)
		}
		if got, err := k.get(service, account); err != nil || got != want {
			t.Fatalf("read back %d bytes, err %v", len(got), err)
		}
	}
	if err := k.remove(service, account); err != nil {
		t.Fatal(err)
	}
	if _, err := k.get(service, account); err == nil {
		t.Error("item still there after remove")
	}
}
