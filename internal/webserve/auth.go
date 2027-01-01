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
	"path/filepath"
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

// login is a started sign-in: a Claude one, or a tool's own command.
type login struct {
	started time.Time
	prompt  loginPrompt
	claude  *providers.ClaudeLogin

	stdin  io.Writer          // nil unless the command takes a pasted code
	cancel context.CancelFunc // ends the command
	plans  chan []string      // the plans to choose from, when there are several
	done   chan struct{}      // closed when the command has finished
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

// loginCommand is how one account signs in.
type loginCommand struct {
	name  string
	args  []string
	env   []string
	link  string       // what the sign-in link starts with
	paste bool         // it reads a pasted code from stdin
	code  bool         // it prints a one-time code to enter on the page
	save  func() error // runs after it succeeds
	clean func()       // runs at the end
}

// loginCommandFor points the tool at the account's own profile, so a box signs
// in without touching the others. The old login must stay until the new one
// succeeds.
func loginCommandFor(acct core.AccountConfig) (loginCommand, error) {
	unclear := badRequest("can't tell which profile folder " + acct.ID + " uses")
	home, inHome := strings.CutSuffix(filepath.Clean(acct.ConfigDir), map[string]string{"antigravity": "/.gemini/antigravity-cli", "cursor": "/.cursor"}[acct.Provider])
	if !filepath.IsAbs(acct.ConfigDir) || !inHome {
		return loginCommand{}, unclear
	}
	switch acct.Provider {
	case "antigravity":
		// agy defaults to the process-global OS keyring. HOME alone does not
		// isolate a box: a successful Re-Auth would overwrite the host/sibling
		// Gemini keyring slot. Force the same file store Fetch reads.
		return loginCommand{name: "agy", args: []string{"login", "--no-browser"},
			env: []string{"HOME=" + home, "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=true"},
			link: "https://accounts.google.com/", paste: true}, nil
	case "cursor":
		// Prefer Cursor's own install folder: other tools (Grok) also install
		// themselves as "agent" and "cursor-agent".
		name, userHome := "cursor-agent", os.Getenv("HOME")
		if found, _ := filepath.Glob(filepath.Join(userHome, ".local/share/cursor-agent/versions/*/cursor-agent")); len(found) > 0 {
			name = slices.Max(found) // versions start with their date
		}
		return loginCommand{name: name, args: []string{"login"}, link: "https://cursor.com/",
			env: []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home + "/.config", "AGENT_CLI_CREDENTIAL_STORE=file", "NO_OPEN_BROWSER=1"}}, nil
	}
	// Codex deletes auth.json as soon as a login starts, so it signs in to a
	// scratch folder, and the result is copied over once that worked.
	tmp, err := os.MkdirTemp(acct.ConfigDir, ".reauth-")
	return loginCommand{
		name: "codex", args: []string{"login", "--device-auth", "-c", `cli_auth_credentials_store="file"`},
		env: []string{"CODEX_HOME=" + tmp}, link: "https://auth.openai.com/", code: true,
		save: func() error {
			data, err := os.ReadFile(filepath.Join(tmp, "auth.json"))
			if err != nil {
				return err
			}
			return core.WriteFileAtomic(filepath.Join(acct.ConfigDir, "auth.json"), data)
		},
		clean: func() { _ = os.RemoveAll(tmp) },
	}, err
}

var (
	ansiRe      = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	loginURLRe  = regexp.MustCompile(`https://[^\s"'<>]+`)
	loginCodeRe = regexp.MustCompile(`^[A-Z0-9]{4}-[A-Z0-9]{4,6}$`)
	planRe      = regexp.MustCompile(`^\d+\. (.+)$`)
	// agy's plan question, which ends without a newline.
	planPromptRe = regexp.MustCompile(`\(1-\d+, or q to cancel\): ?$`)
)

// startLogin runs the command and returns once it has printed its link. It
// keeps running until the user approves, it fails, or loginTTL passes.
func startLogin(spec loginCommand) (*login, error) {
	ctx, cancel := context.WithTimeout(context.Background(), loginTTL)
	l := &login{started: time.Now(), cancel: cancel, plans: make(chan []string, 1), done: make(chan struct{})}
	ready := make(chan error, 1) // nil when the prompt is complete, or why it won't be
	go func() {
		defer close(l.done)
		defer cancel()
		if spec.clean != nil {
			defer spec.clean()
		}
		if l.err = l.run(ctx, spec, ready); l.err == nil && spec.save != nil {
			l.err = spec.save()
		} else if ctx.Err() != nil {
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
func (l *login) run(ctx context.Context, spec loginCommand, ready chan<- error) error {
	cmd := exec.CommandContext(ctx, cmp.Or(providers.FindBinary(spec.name), spec.name), spec.args...)
	cmd.Env = append(append(os.Environ(), "NO_COLOR=1"), spec.env...)
	// Its own process group, killed as a whole.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = cmd.Stdout
	if spec.paste {
		l.stdin, _ = cmd.StdinPipe()
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	prompt, sent, last := loginPrompt{Paste: spec.paste}, false, ""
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
		if spec.paste && planPromptRe.MatchString(line) {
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
		if link := loginURLRe.FindString(line); prompt.URL == "" && strings.HasPrefix(link, spec.link) {
			prompt.URL = link
		}
		if spec.code && loginCodeRe.MatchString(line) {
			prompt.Code = line
		}
		if !sent && prompt.URL != "" && (prompt.Code != "" || !spec.code) {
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
	if accounts[i].Provider == "claude_code" {
		l = &login{started: time.Now(), claude: providers.NewClaudeLogin()}
		l.prompt = loginPrompt{URL: l.claude.URL, Paste: true}
	} else {
		spec, err := loginCommandFor(accounts[i])
		if err != nil {
			return err
		}
		if l, err = startLogin(spec); err != nil {
			return err
		}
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
