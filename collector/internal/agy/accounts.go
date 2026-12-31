package agy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"agentbar/collector/internal/schema"
)

// agy keeps one Google login, in one macOS Keychain item. AgentBar keeps a copy
// per account in Keychain items of its own and puts the chosen one in agy's.
// Only emails and plan names are written to disk.

const (
	liveService  = "gemini"
	liveAccount  = "antigravity-unified"
	savedService = "AgentBar Antigravity login"
	valuePrefix  = "go-keyring-base64:" // how agy encodes its item

	addTimeout = 15 * time.Minute
	keyTimeout = 5 * time.Second
	maxLogin   = 64 * 1024
)

var emailRe = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+$`)

// keychain is swapped out in tests.
var keychain secretStore = securityCLI{}

type secretStore interface {
	get(service, account string) (string, error)
	set(service, account, value string) error
	remove(service, account string) error
}

type login struct {
	Token struct {
		RefreshToken string `json:"refresh_token"`
	} `json:"token"`
	Email string `json:"id_token_email"`
	Plan  string `json:"tier_display_name"`
	value string // the Keychain encoding
}

type savedAccount struct {
	Email string `json:"email"`
	Plan  string `json:"plan"`
}

func parseLogin(raw []byte) (login, error) {
	var l login
	if err := json.Unmarshal(raw, &l); err != nil || l.Token.RefreshToken == "" {
		return login{}, errors.New("agy stores its login in a format AgentBar does not know")
	}
	l.value = valuePrefix + base64.StdEncoding.EncodeToString(raw)
	return l, nil
}

func decodeLogin(value string) (login, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, valuePrefix))
	if err != nil || !strings.HasPrefix(value, valuePrefix) {
		return login{}, errors.New("agy stores its login in a format AgentBar does not know")
	}
	return parseLogin(raw)
}

func liveLogin() (login, error) {
	value, err := keychain.get(liveService, liveAccount)
	if err != nil {
		return login{}, err
	}
	return decodeLogin(value)
}

// describe adds the plan and the saved accounts to a collected provider.
func describe(p *schema.Provider) {
	if runtime.GOOS != "darwin" {
		return
	}
	live, err := liveLogin()
	if err != nil {
		return
	}
	email := p.Account
	if email == "" {
		email = live.Email
	}
	if email == live.Email {
		p.Account = schema.AccountLabel(live.Plan, email)
	}
	saved := loadIndex()
	if len(saved) == 0 {
		return
	}
	found := false
	for _, a := range saved {
		found = found || a.Email == email
		p.Accounts = append(p.Accounts, schema.AccountOption{ID: a.Email, Name: a.Email, Active: a.Email == email})
	}
	if !found {
		p.Accounts = append(p.Accounts, schema.AccountOption{ID: email, Name: email, Active: true})
	}
}

// SwitchAccount makes a saved account agy's login.
func SwitchAccount(email string) error {
	value, err := keychain.get(savedService, email)
	if err != nil {
		return fmt.Errorf("no saved login for %s", email)
	}
	target, err := decodeLogin(value)
	if err != nil {
		return err
	}
	// agy renews its login over time, so keep the newest copy before replacing it.
	if live, err := liveLogin(); err == nil {
		if live.Email == target.Email {
			return nil
		}
		if err := save(live); err != nil {
			return fmt.Errorf("could not save the current login: %w", err)
		}
	}
	return keychain.set(liveService, liveAccount, target.value)
}

// AddAccount signs in to another account in the browser and saves it. The
// sign-in runs in a temporary home, so agy's current login stays in use.
func AddAccount(ctx context.Context) error {
	if runtime.GOOS != "darwin" {
		return errors.New("saved Antigravity accounts need the macOS Keychain")
	}
	ctx, cancel := context.WithTimeout(ctx, addTimeout)
	defer cancel()
	bin, err := FindBinary()
	if err != nil {
		return err
	}
	home, err := os.MkdirTemp("", "agentbar-agy-login-") // mode 0700
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(home) }()

	cmd := exec.CommandContext(ctx, bin, "login")
	cmd.Env = append(childEnv(), "HOME="+home, "ANTIGRAVITY_GEMINI_DIR="+filepath.Join(home, ".gemini"),
		"AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1")
	cmd.Dir = home
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errors.New("sign-in was not finished in time")
		}
		return fmt.Errorf("agy login did not finish: %w", err)
	}
	added, err := findLogin(home)
	if err != nil {
		return err
	}
	live, liveErr := liveLogin()
	if liveErr == nil {
		if err := save(live); err != nil {
			return err
		}
	}
	if err := save(added); err != nil {
		return err
	}
	if liveErr != nil || live.Email == added.Email {
		return keychain.set(liveService, liveAccount, added.value)
	}
	return nil
}

// RemoveAccount deletes AgentBar's saved copy. agy's own login is untouched.
func RemoveAccount(email string) error {
	if err := keychain.remove(savedService, email); err != nil {
		return err
	}
	var keep []savedAccount
	for _, a := range loadIndex() {
		if a.Email != email {
			keep = append(keep, a)
		}
	}
	return writeIndex(keep)
}

// findLogin looks for the login agy wrote; its file name is not documented.
func findLogin(home string) (login, error) {
	var found login
	err := filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if info, err := d.Info(); err != nil || info.Size() > maxLogin {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		l, err := parseLogin(bytes.TrimSpace(raw))
		if err != nil {
			l, err = decodeLogin(strings.TrimSpace(string(raw)))
		}
		if err == nil && emailRe.MatchString(l.Email) {
			found = l
			return fs.SkipAll
		}
		return nil
	})
	if err == nil && found.value == "" {
		err = errors.New("signed in, but AgentBar could not find the new login to save")
	}
	return found, err
}

func save(l login) error {
	if !emailRe.MatchString(l.Email) {
		return errors.New("the login has no usable email")
	}
	if err := keychain.set(savedService, l.Email, l.value); err != nil {
		return err
	}
	accounts := []savedAccount{{Email: l.Email, Plan: l.Plan}}
	for _, a := range loadIndex() {
		if a.Email != l.Email {
			accounts = append(accounts, a)
		}
	}
	return writeIndex(accounts)
}

func indexPath() (string, error) {
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "agentbar", "antigravity-accounts.json"), err
}

func loadIndex() []savedAccount {
	path, err := indexPath()
	if err != nil {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []savedAccount
	_ = json.Unmarshal(raw, &out)
	return out
}

func writeIndex(accounts []savedAccount) error {
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].Email < accounts[j].Email })
	path, err := indexPath()
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(accounts, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}

// securityCLI uses /usr/bin/security, as agy does, so macOS does not ask again.
type securityCLI struct{}

func (securityCLI) get(service, account string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), keyTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-s", service, "-a", account, "-w").Output()
	if err != nil {
		return "", errors.New("not found in the Keychain")
	}
	return strings.TrimSpace(string(out)), nil
}

// set passes the value on stdin, because arguments are visible to other processes.
func (s securityCLI) set(service, account, value string) error {
	line := fmt.Sprintf("add-generic-password -U -s '%s' -a '%s' -w '%s'\n", service, account, value)
	if len(line) > 4096 || strings.ContainsAny(service+account+value, "'\n") {
		return errors.New("the login is too large for the Keychain")
	}
	ctx, cancel := context.WithTimeout(context.Background(), keyTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "-i")
	cmd.Stdin = strings.NewReader(line)
	if err := cmd.Run(); err != nil {
		return errors.New("could not write to the Keychain")
	}
	// security -i can exit 0 after a failed command, so read the value back.
	if got, err := s.get(service, account); err != nil || got != value {
		return errors.New("could not write to the Keychain")
	}
	return nil
}

func (securityCLI) remove(service, account string) error {
	ctx, cancel := context.WithTimeout(context.Background(), keyTimeout)
	defer cancel()
	if err := exec.CommandContext(ctx, "/usr/bin/security", "delete-generic-password", "-s", service, "-a", account).Run(); err != nil {
		return errors.New("could not remove the login from the Keychain")
	}
	return nil
}
