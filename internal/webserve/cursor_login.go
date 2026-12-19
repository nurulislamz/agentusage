package webserve

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/cursor"
)

const (
	// cursorLoginURLWait bounds how long we wait for the CLI to print its link.
	cursorLoginURLWait = 30 * time.Second
	// cursorLoginTTL bounds how long the CLI keeps polling for approval.
	cursorLoginTTL = 10 * time.Minute
)

var (
	cursorLoginURLRe = regexp.MustCompile(`https://[^\s"'<>\x1b]+`)
	ansiRe           = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	// Single path segment only: reject ".", "..", and anything with separators.
	cursorBoxRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

// cursorLogins tracks the in-flight `agent login` per account, so a second
// click replaces the first instead of leaving two pollers running.
type cursorLogins struct {
	mu   sync.Mutex
	runs map[string]*cursorLoginRun
}

type cursorLoginRun struct{ cancel context.CancelFunc }

func (c *cursorLogins) replace(id string, run *cursorLoginRun) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runs == nil {
		c.runs = map[string]*cursorLoginRun{}
	}
	if prev := c.runs[id]; prev != nil {
		prev.cancel()
	}
	c.runs[id] = run
}

func (c *cursorLogins) done(id string, run *cursorLoginRun) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runs[id] == run { // a newer login may have replaced it
		delete(c.runs, id)
	}
}

// cursorAccount finds a configured Cursor account by ID.
func (s *Server) cursorAccount(id string) (core.AccountConfig, bool) {
	cfg := s.panelConfig()
	for _, acct := range core.MergeAccounts(cfg.Accounts, cfg.AutoDetectedAccounts) {
		if strings.TrimSpace(acct.ID) == id && strings.TrimSpace(acct.Provider) == "cursor" {
			return acct, true
		}
	}
	return core.AccountConfig{}, false
}

// resolveBin finds a CLI on PATH, falling back to ~/.local/bin (the detached
// server may run with a minimal PATH).
func resolveBin(name string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".local", "bin", name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", errors.New(name + " not found on PATH or in ~/.local/bin")
}

// handleCursorAuthStart runs the account's Cursor login command, returns the
// sign-in link it prints, and leaves the CLI polling until the user approves
// (it stores the new token itself).
func (s *Server) handleCursorAuthStart(w http.ResponseWriter, r *http.Request) {
	if !s.requireUIAction(w, r) {
		return
	}
	_ = r.ParseForm()
	id := strings.TrimSpace(r.PostFormValue("account_id"))
	acct, ok := s.cursorAccount(id)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "not a Cursor account"})
		return
	}
	args := cursor.LoginArgs(acct)
	if args[0] == "agent-box" {
		box := args[1]
		if box == "." || box == ".." || !cursorBoxRe.MatchString(box) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid box name"})
			return
		}
	}
	bin, err := resolveBin(args[0])
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), cursorLoginTTL)
	cmd := exec.CommandContext(ctx, bin, args[1:]...)
	cmd.Env = append(os.Environ(), "NO_OPEN_BROWSER=1", "NO_COLOR=1")
	ownProcessGroup(cmd)
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		cancel()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	run := &cursorLoginRun{cancel: cancel}
	s.cursorLogin.replace(id, run)

	urlCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		sent := false
		for sc.Scan() {
			if sent {
				continue // keep draining so the CLI never blocks on output
			}
			if u := cursorLoginURLRe.FindString(ansiRe.ReplaceAllString(sc.Text(), "")); u != "" {
				urlCh <- u
				sent = true
			}
		}
	}()
	go func() {
		_ = cmd.Wait()
		_ = pw.Close()
		cancel()
		s.cursorLogin.done(id, run)
	}()

	select {
	case u := <-urlCh:
		writeJSON(w, http.StatusOK, map[string]string{"url": u})
	case <-ctx.Done():
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "login command exited without printing a link"})
	case <-time.After(cursorLoginURLWait):
		cancel()
		writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "timed out waiting for the sign-in link"})
	}
}
