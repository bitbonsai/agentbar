package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"
)

// loginTimeout ends abandoned sign-ins, so codex login does not wait forever.
const loginTimeout = 15 * time.Minute

// otherStoreRe matches configs that keep the login somewhere other than auth.json.
var otherStoreRe = regexp.MustCompile(`(?m)^\s*cli_auth_credentials_store\s*=\s*["'](?:keyring|auto|ephemeral)["']`)

// Login signs in through the browser and replaces the current login only once
// that succeeds. Plain `codex login` signs the old account out first, so
// closing the browser would leave the user signed out.
func Login(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	bin, err := findBinary()
	if err != nil {
		return err
	}
	home, err := codexHome()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	config := filepath.Join(home, "config.toml")
	raw, configErr := os.ReadFile(config)
	if otherStoreRe.Match(raw) {
		return runLogin(ctx, bin, home)
	}

	// Inside the real home, so the final rename is atomic. MkdirTemp uses 0700.
	tmp, err := os.MkdirTemp(home, ".agentbar-login-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if configErr == nil {
		if err := os.Symlink(config, filepath.Join(tmp, "config.toml")); err != nil {
			return err
		}
	}
	if err := runLogin(ctx, bin, tmp); err != nil {
		return err
	}
	return os.Rename(filepath.Join(tmp, "auth.json"), filepath.Join(home, "auth.json"))
}

func runLogin(ctx context.Context, bin, home string) error {
	cmd := exec.CommandContext(ctx, bin, "login")
	cmd.Env = append(os.Environ(), "CODEX_HOME="+home)
	err := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.New("sign-in was not finished in time")
	}
	if err != nil {
		return fmt.Errorf("codex login did not finish: %w", err)
	}
	return nil
}
