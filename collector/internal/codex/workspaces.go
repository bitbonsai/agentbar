package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"time"

	"agentbar/collector/internal/schema"
)

// One ChatGPT login can hold several workspaces, such as Personal and a Team.
// Codex lists and switches them through its app server, which also owns the
// token exchange, so AgentBar never handles or stores those credentials.

const workspaceTimeout = 20 * time.Second

type accountSessions struct {
	ActiveSessionID string `json:"activeSessionId"`
	Sessions        []struct {
		SessionID  string `json:"sessionId"`
		SelectedID string `json:"selectedWorkspaceAccountId"`
		Workspaces []struct {
			AccountID     string `json:"accountId"`
			Name          string `json:"name"`
			Kind          string `json:"kind"`
			IsDeactivated bool   `json:"isDeactivated"`
			CanAccess     *bool  `json:"canAccessWithSession"`
		} `json:"workspaces"`
	} `json:"sessions"`
}

// options lists the active login's workspaces that need no new sign-in.
func (a accountSessions) options() []schema.AccountOption {
	var out []schema.AccountOption
	for _, s := range a.Sessions {
		if s.SessionID != a.ActiveSessionID {
			continue
		}
		for _, w := range s.Workspaces {
			if w.AccountID == "" || w.IsDeactivated || (w.CanAccess != nil && !*w.CanAccess) {
				continue
			}
			name := w.Name
			if name == "" {
				name = "Workspace"
				if w.Kind == "personal" {
					name = "Personal"
				}
			}
			out = append(out, schema.AccountOption{ID: w.AccountID, Name: name, Active: w.AccountID == s.SelectedID})
		}
	}
	// Codex puts the active one first; keep the menu order fixed instead.
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Workspaces lists the workspaces the current login can switch between.
func Workspaces(ctx context.Context) ([]schema.AccountOption, error) {
	ctx, cancel := context.WithTimeout(ctx, workspaceTimeout)
	defer cancel()
	s, err := startAppServer(ctx)
	if err != nil {
		return nil, err
	}
	defer s.close()
	sessions, err := s.sessions()
	return sessions.options(), err
}

// SwitchWorkspace makes accountID the active workspace for every new Codex run.
func SwitchWorkspace(ctx context.Context, accountID string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*workspaceTimeout)
	defer cancel()
	s, err := startAppServer(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	sessions, err := s.sessions()
	if err != nil {
		return err
	}
	return s.call("accountSession/switch", map[string]any{
		"sessionId": sessions.ActiveSessionID,
		"accountId": accountID,
	}, nil)
}

type appServer struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	out    *bufio.Reader
	nextID int
}

func startAppServer(ctx context.Context) (*appServer, error) {
	bin, err := findBinary()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, "app-server")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	s := &appServer{cmd: cmd, stdin: stdin, out: bufio.NewReader(stdout)}
	err = s.call("initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "agentbar", "title": "AgentBar", "version": "1"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}, nil)
	if err == nil {
		err = s.send(map[string]any{"method": "initialized"})
	}
	if err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *appServer) sessions() (accountSessions, error) {
	var out accountSessions
	err := s.call("accountSession/list", map[string]bool{"refreshWorkspaceMetadata": true}, &out)
	return out, err
}

func (s *appServer) send(msg map[string]any) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	_, err = s.stdin.Write(append(raw, '\n'))
	return err
}

// call sends one request and skips notifications until its reply arrives.
func (s *appServer) call(method string, params, result any) error {
	s.nextID++
	id := s.nextID
	if err := s.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	for {
		line, err := s.out.ReadBytes('\n')
		if err != nil {
			return fmt.Errorf("codex app-server closed during %s: %w", method, err)
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &msg) != nil || msg.Method != "" || string(msg.ID) != fmt.Sprint(id) {
			continue
		}
		if msg.Error != nil {
			return errors.New(msg.Error.Message)
		}
		if result == nil {
			return nil
		}
		return json.Unmarshal(msg.Result, result)
	}
}

// close ends stdin so the server can exit by itself, then stops it if it hangs.
func (s *appServer) close() {
	_ = s.stdin.Close()
	kill := time.AfterFunc(2*time.Second, func() { _ = s.cmd.Process.Kill() })
	defer kill.Stop()
	_, _ = io.Copy(io.Discard, s.out)
	_ = s.cmd.Wait()
}

func findBinary() (string, error) {
	if p, err := exec.LookPath("codex"); err == nil {
		return p, nil
	}
	candidates := []string{"/opt/homebrew/bin/codex", "/usr/local/bin/codex"}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append([]string{filepath.Join(home, ".local", "bin", "codex")}, candidates...)
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c, nil
		}
	}
	return "", errors.New("codex not found")
}
