package webserve

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
)

// loginTTL is how long a started sign-in can be completed.
const loginTTL = 15 * time.Minute

// Variables so tests can do without the providers' servers.
var (
	startWebLogin = providers.StartWebLogin
	waitWebLogin  = func(ctx context.Context, l providers.WebLogin) error { return l.Wait(ctx) }
)

// login is a started sign-in: a Claude one, a web one, or agy's own command.
type login struct {
	started time.Time
	prompt  loginPrompt
	claude  *providers.ClaudeLogin

	stdin  io.Writer          // nil unless it takes a pasted code
	cancel context.CancelFunc // ends the command or the wait
	plans  chan []string      // the plans to choose from, when there are several
	done   chan struct{}      // closed when it has finished
	err    error              // set before done closes
}

func (l *login) stop() {
	if l.cancel != nil {
		l.cancel()
		<-l.done
	}
}

// loginPrompt tells the user how to approve a sign-in.
type loginPrompt struct {
	URL   string `json:"url"`
	Code  string `json:"code,omitempty"` // to enter on the page
	Paste bool   `json:"paste"`          // the page shows a code to paste back
}

var (
	ansiRe     = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	loginURLRe = regexp.MustCompile(`https://[^\s"'<>]+`)
	planRe     = regexp.MustCompile(`^\d+\. (.+)$`)
	// agy's plan question, which ends without a newline.
	planPromptRe = regexp.MustCompile(`\(1-\d+, or q to cancel\): ?$`)
)

// waitForLogin waits in the background until the user approves l, it fails, or
// loginTTL passes.
func waitForLogin(l providers.WebLogin) *login {
	ctx, cancel := context.WithTimeout(context.Background(), loginTTL)
	started := &login{started: time.Now(), cancel: cancel, prompt: loginPrompt{URL: l.URL, Code: l.Code}, done: make(chan struct{})}
	go func() {
		defer close(started.done)
		defer cancel()
		if started.err = waitWebLogin(ctx, l); ctx.Err() != nil {
			started.err = errors.New("sign-in expired or was replaced")
		}
	}()
	return started
}

// startLogin runs the command and returns once it has printed its link. It
// keeps running until the user approves, it fails, or loginTTL passes.
func startLogin(spec providers.LoginCommand) (*login, error) {
	ctx, cancel := context.WithTimeout(context.Background(), loginTTL)
	l := &login{started: time.Now(), cancel: cancel, plans: make(chan []string, 1), done: make(chan struct{})}
	ready := make(chan error, 1) // nil when the prompt is complete, or why it won't be
	go func() {
		defer close(l.done)
		defer cancel()
		if l.err = l.run(ctx, spec, ready); ctx.Err() != nil {
			l.err = errors.New("sign-in expired or was replaced")
		}
		select {
		case ready <- cmp.Or(l.err, errors.New("no output")):
		default:
		}
	}()
	select {
	case err := <-ready:
		if err != nil {
			return nil, statusError{http.StatusBadGateway, "sign-in stopped without a link: " + err.Error()}
		}
		return l, nil
	case <-time.After(30 * time.Second):
		cancel()
		return nil, statusError{http.StatusGatewayTimeout, "timed out waiting for the sign-in link"}
	}
}

// run reads the command's output until it ends. Its error is the last line.
func (l *login) run(ctx context.Context, spec providers.LoginCommand, ready chan<- error) error {
	cmd := exec.CommandContext(ctx, cmp.Or(providers.FindBinary(spec.Name), spec.Name), spec.Args...)
	cmd.Env = append(append(os.Environ(), "NO_COLOR=1"), spec.Env...)
	// Its own process group, killed as a whole.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = cmd.Stdout
	l.stdin, _ = cmd.StdinPipe()
	if err := cmd.Start(); err != nil {
		return err
	}
	prompt, sent, last := loginPrompt{Paste: true}, false, ""
	var plans []string
	lines := bufio.NewScanner(out)
	lines.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if n, line, err := bufio.ScanLines(data, atEOF); n > 0 || !planPromptRe.Match(data) {
			return n, line, err
		}
		return len(data), data, nil
	})
	for lines.Scan() { // to the end, so that it never blocks on a full pipe
		line := strings.TrimSpace(ansiRe.ReplaceAllString(lines.Text(), ""))
		if planPromptRe.MatchString(line) {
			if len(plans) == 1 {
				fmt.Fprintln(l.stdin, 1)
			} else {
				l.plans <- plans
			}
			continue
		}
		if m := planRe.FindStringSubmatch(line); m != nil {
			plans = append(plans, m[1])
		}
		if link := loginURLRe.FindString(line); prompt.URL == "" && strings.HasPrefix(link, spec.Link) {
			prompt.URL = link
		}
		if !sent && prompt.URL != "" {
			l.prompt, sent = prompt, true
			ready <- nil
		}
		last = cmp.Or(line, last)
	}
	err := cmd.Wait()
	if err != nil && last != "" {
		err = errors.New(strings.TrimPrefix(last, "Error: "))
	}
	return err
}

// handleAuthStart begins the sign-in of an account, in place of an earlier one.
func (s *Server) handleAuthStart(w http.ResponseWriter, r *http.Request) error {
	if s.Demo {
		return badRequest("sign-in is off in demo mode")
	}
	id := param(r, "account_id")
	accounts := providers.Accounts(s.settings())
	i := slices.IndexFunc(accounts, func(a core.AccountConfig) bool {
		_, known := providers.Get(a.Provider)
		return a.ID == id && known
	})
	if i < 0 {
		return badRequest("no browser sign-in for this account")
	}
	s.mu.Lock()
	old := s.logins[id]
	delete(s.logins, id)
	s.mu.Unlock()
	if old != nil {
		old.stop()
	}

	var l *login
	switch accounts[i].Provider {
	case "claude_code":
		l = &login{started: time.Now(), claude: providers.NewClaudeLogin()}
		l.prompt = loginPrompt{URL: l.claude.URL, Paste: true}
	case "antigravity":
		spec, err := providers.AntigravityLogin(accounts[i])
		if err != nil {
			return badRequest(err.Error())
		}
		if l, err = startLogin(spec); err != nil {
			return err
		}
	default:
		web, err := startWebLogin(r.Context(), accounts[i])
		if err != nil {
			return statusError{http.StatusBadGateway, err.Error()}
		}
		l = waitForLogin(web)
	}
	s.mu.Lock()
	s.logins[id] = l
	s.mu.Unlock()
	return writeJSON(w, l.prompt)
}

// handleAuthFinish passes on the pasted code, if any, and waits for the
// sign-in. It answers "pending" when the user hasn't approved yet; ask again.
// "choose" lists plans: the code to send next is the number of one, from 1.
func (s *Server) handleAuthFinish(w http.ResponseWriter, r *http.Request) error {
	code := param(r, "code")
	if strings.ContainsAny(code, "\r\n") {
		return badRequest("the code must be a single line")
	}
	s.mu.Lock()
	l := s.logins[param(r, "account_id")]
	s.mu.Unlock()
	if l == nil || time.Since(l.started) > loginTTL {
		return badRequest("sign-in expired")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second) // less than the server's WriteTimeout
	defer cancel()
	answer := map[string]any{"status": "signed_in"}
	if l.claude != nil {
		if code == "" {
			return badRequest("paste the code shown after approving")
		}
		if _, err := l.claude.Complete(ctx, code); err != nil {
			return statusError{http.StatusBadGateway, err.Error()}
		}
		return writeJSON(w, answer)
	}
	if code != "" && l.stdin != nil {
		fmt.Fprintln(l.stdin, code) // fails if the command has ended, which shows below
	}
	select {
	case <-l.done:
		if l.err != nil {
			return statusError{http.StatusBadGateway, l.err.Error()}
		}
	case plans := <-l.plans:
		answer["status"], answer["plans"] = "choose", plans
	case <-ctx.Done():
		answer["status"] = "pending"
	}
	return writeJSON(w, answer)
}
