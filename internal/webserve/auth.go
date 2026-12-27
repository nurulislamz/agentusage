package webserve

import (
	"bufio"
	"cmp"
	"context"
	"errors"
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

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/daemon"
	"github.com/nurulislamz/agentusage/internal/detect"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/providers/claude_code"
)

const (
	// loginTTL bounds how long a started sign-in can be completed.
	loginTTL = 15 * time.Minute
	// loginLinkWait bounds how long a CLI may take to print its link.
	loginLinkWait = 30 * time.Second
	// loginPollWait is how long one finish request waits for the CLI before
	// answering "pending"; it must stay below the server's WriteTimeout.
	loginPollWait = 25 * time.Second
)

// hasClaudeSignIn is a variable so tests don't read the real credentials.
var hasClaudeSignIn = claude_code.HasAgentSignIn

// claudeSignInNote says why to sign in to Claude, or "" when there's no need.
func claudeSignInNote(env Envelope) string {
	for _, snap := range env.Snapshots {
		if _, live := snap.Metrics["usage_five_hour"]; live && snap.ProviderID == "claude_code" && !strings.Contains(snap.Message, "login claude") {
			if hasClaudeSignIn() {
				return ""
			}
			return "Using Claude Code's login, which stops updating when it expires"
		}
	}
	return "Live 5h/7d quota unavailable — sign in to Claude"
}

// apiKeyProviders returns provider IDs that authenticate with a pasted API key.
func apiKeyProviders() map[string]bool {
	out := make(map[string]bool)
	for _, p := range providers.AllProviders() {
		out[p.ID()] = p.Spec().APIKey
	}
	return out
}

// handleAuthKey stores a pasted API key for an account the panel lists. The
// key is written to credentials.json (0600) and never echoed back.
func (s *Server) handleAuthKey(w http.ResponseWriter, r *http.Request) error {
	id, key := param(r, "account_id"), strings.TrimSpace(r.PostFormValue("key"))
	if id == "" || key == "" {
		return badRequest("account and key are required")
	}
	if !apiKeyProviders()[s.panelProviders(s.envelopeOrError())[id]] {
		return badRequest("account does not take an API key")
	}
	if err := config.SaveCredential(id, key); err != nil {
		return err
	}
	return writeJSON(w, map[string]string{"status": "saved"})
}

// reauthProviders are the providers with a browser sign-in.
var reauthProviders = []string{"antigravity", "claude_code", "codex", "cursor"}

var (
	loginURLRe  = regexp.MustCompile(`https://[^\s"'<>\x1b]+`)
	loginCodeRe = regexp.MustCompile(`^\s*([A-Z0-9]{4}-[A-Z0-9]{4,6})\s*$`)
	planRe      = regexp.MustCompile(`^\s*\d+\. (.+)$`)
	// agy's plan question, which ends without a newline.
	planPromptRe = regexp.MustCompile(`\(1-\d+, or q to cancel\): ?$`)
	ansiRe       = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
)

// cliLogin is how one account signs in through its provider's own CLI.
type cliLogin struct {
	bin   string
	args  []string
	env   []string
	link  string       // prefix the sign-in link must have
	paste bool         // the CLI reads a pasted code from stdin
	code  bool         // the CLI prints a one-time code to enter on the page
	save  func() error // runs after the CLI succeeds
	clean func()       // always runs at the end
}

// newCLILogin points the provider's CLI at the account's own profile, so a box
// signs in without touching the others. The CLI runs directly, not through the
// box scripts, and must leave the old login alone until the new one succeeds.
func newCLILogin(acct core.AccountConfig) (cliLogin, error) {
	dir := acct.Path("config_dir", "")
	profile := func(elem ...string) (string, error) {
		home, ok := strings.CutSuffix(filepath.Clean(dir), string(filepath.Separator)+filepath.Join(elem...))
		if !ok || !filepath.IsAbs(home) {
			return "", badRequest("can't tell which profile folder " + acct.ID + " uses")
		}
		return home, nil
	}
	switch acct.Provider {
	case "antigravity":
		home, err := profile(".gemini", "antigravity-cli")
		return cliLogin{
			bin: detect.FindBinary("agy"), args: []string{"login", "--no-browser"},
			env: []string{"HOME=" + home}, link: "https://accounts.google.com/", paste: true,
		}, err
	case "cursor":
		home, err := profile(".cursor")
		return cliLogin{
			bin: cursorBinary(), args: []string{"login"},
			env: []string{"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
				"AGENT_CLI_CREDENTIAL_STORE=file", "NO_OPEN_BROWSER=1"},
			link: "https://cursor.com/",
		}, err
	case "codex":
		if !filepath.IsAbs(dir) {
			return cliLogin{}, badRequest("can't tell which profile folder " + acct.ID + " uses")
		}
		// codex deletes auth.json as soon as a login starts, so sign in to a
		// scratch folder and copy the result over once it worked.
		tmp, err := os.MkdirTemp(dir, ".reauth-")
		if err != nil {
			return cliLogin{}, err
		}
		return cliLogin{
			bin:  cmp.Or(detect.FindBinary("codex"), acct.Binary),
			args: []string{"login", "--device-auth", "-c", `cli_auth_credentials_store="file"`},
			env:  []string{"CODEX_HOME=" + tmp}, link: "https://auth.openai.com/", code: true,
			save: func() error {
				data, err := os.ReadFile(filepath.Join(tmp, "auth.json"))
				if err != nil {
					return err
				}
				return core.WriteFileAtomic(filepath.Join(dir, "auth.json"), data)
			},
			clean: func() { _ = os.RemoveAll(tmp) },
		}, nil
	}
	return cliLogin{}, badRequest(acct.ID + " has no browser sign-in")
}

// cursorBinary prefers Cursor's own install folder: other tools (Grok) also
// install themselves as "agent" and "cursor-agent".
func cursorBinary() string {
	home, _ := os.UserHomeDir()
	found, _ := filepath.Glob(filepath.Join(home, ".local", "share", "cursor-agent", "versions", "*", "cursor-agent"))
	if len(found) > 0 {
		return slices.Max(found) // versions start with their date
	}
	return detect.FindBinary("cursor-agent")
}

// pendingLogin is a started sign-in: a Claude one waiting for its code, or a
// running CLI.
type pendingLogin struct {
	claude  *claude_code.ClaudeLogin
	started time.Time

	stdin  io.WriteCloser // nil unless the CLI takes a pasted code
	cancel context.CancelFunc
	plans  chan []string // the plans to choose from, when there are several
	done   chan struct{} // closed when the CLI has finished
	err    error         // set before done closes
}

// loginPrompt is what the user needs to approve a sign-in.
type loginPrompt struct {
	URL   string `json:"url"`
	Code  string `json:"code,omitempty"` // to enter on the page
	Paste bool   `json:"paste"`          // the page shows a code to paste back
}

// startCLILogin runs the CLI and returns once it has printed its link. The CLI
// keeps running until the user approves, it fails, or loginTTL passes.
func startCLILogin(spec cliLogin) (*pendingLogin, loginPrompt, error) {
	ctx, cancel := context.WithTimeout(context.Background(), loginTTL)
	p := &pendingLogin{cancel: cancel, plans: make(chan []string, 1), done: make(chan struct{})}
	cmd := exec.CommandContext(ctx, spec.bin, spec.args...)
	cmd.Env = append(append(os.Environ(), "NO_COLOR=1"), spec.env...)
	// Own process group, killed as a whole on cancel.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	out, err := cmd.StdoutPipe()
	cmd.Stderr = cmd.Stdout
	if err == nil && spec.paste {
		p.stdin, err = cmd.StdinPipe()
	}
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		if spec.clean != nil {
			spec.clean()
		}
		return nil, loginPrompt{}, err
	}

	prompts := make(chan loginPrompt, 1)
	go func() {
		defer close(p.done)
		defer cancel()
		if spec.clean != nil {
			defer spec.clean()
		}
		prompt, sent, last := loginPrompt{Paste: spec.paste}, false, ""
		var plans []string
		sc := bufio.NewScanner(out)
		sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
			n, line, err := bufio.ScanLines(data, atEOF)
			if n == 0 && planPromptRe.Match(data) {
				return len(data), data, nil
			}
			return n, line, err
		})
		// Drain all output so the CLI never blocks on a full pipe.
		for sc.Scan() {
			line := strings.TrimSpace(ansiRe.ReplaceAllString(sc.Text(), ""))
			if p.stdin != nil && planPromptRe.MatchString(line) {
				if len(plans) == 1 {
					_, _ = io.WriteString(p.stdin, "1\n")
				} else {
					p.plans <- plans
				}
				continue
			}
			if m := planRe.FindStringSubmatch(line); m != nil {
				plans = append(plans, m[1])
			}
			last = cmp.Or(line, last)
			if u := loginURLRe.FindString(line); strings.HasPrefix(u, spec.link) {
				prompt.URL = cmp.Or(prompt.URL, u)
			}
			if m := loginCodeRe.FindStringSubmatch(line); spec.code && m != nil {
				prompt.Code = m[1]
			}
			if !sent && prompt.URL != "" && (prompt.Code != "" || !spec.code) {
				prompts <- prompt
				sent = true
			}
		}
		if p.err = cmd.Wait(); p.err == nil && spec.save != nil {
			p.err = spec.save()
		} else if ctx.Err() != nil {
			p.err = errors.New("sign-in expired or was replaced")
		} else if p.err != nil && last != "" {
			p.err = errors.New(strings.TrimPrefix(last, "Error: "))
		}
	}()

	select {
	case prompt := <-prompts:
		return p, prompt, nil
	case <-p.done:
		return nil, loginPrompt{}, statusError{http.StatusBadGateway, "sign-in stopped without a link: " + core.FirstNonEmpty(errText(p.err), "no output")}
	case <-time.After(loginLinkWait):
		cancel()
		return nil, loginPrompt{}, statusError{http.StatusGatewayTimeout, "timed out waiting for the sign-in link"}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// loginAccount finds an account with its profile folder. Those are detected at
// runtime rather than saved, so this resolves accounts as the daemon does.
func (s *Server) loginAccount(id string) (core.AccountConfig, error) {
	if s.collector.demo {
		return core.AccountConfig{}, badRequest("sign-in is off in demo mode")
	}
	cfg := *s.collector.cfg.Load()
	for _, acct := range daemon.ResolveAccounts(&cfg) {
		if acct.ID == id && slices.Contains(reauthProviders, acct.Provider) {
			return acct, nil
		}
	}
	return core.AccountConfig{}, badRequest("no browser sign-in for this account")
}

// handleAuthStart begins a sign-in for one account and returns what the user
// needs to approve it. Starting again replaces the account's earlier attempt.
func (s *Server) handleAuthStart(w http.ResponseWriter, r *http.Request) error {
	acct, err := s.loginAccount(param(r, "account_id"))
	if err != nil {
		return err
	}
	s.mu.Lock()
	old := s.logins[acct.ID]
	delete(s.logins, acct.ID)
	s.mu.Unlock()
	if old != nil && old.cancel != nil {
		old.cancel()
		<-old.done
	}

	var login *pendingLogin
	var prompt loginPrompt
	if acct.Provider == "claude_code" {
		claude := claude_code.NewClaudeLogin()
		login, prompt = &pendingLogin{claude: claude}, loginPrompt{URL: claude.AuthorizeURL, Paste: true}
	} else {
		spec, err := newCLILogin(acct)
		if err != nil {
			return err
		}
		if login, prompt, err = startCLILogin(spec); err != nil {
			return err
		}
	}
	login.started = time.Now()
	s.mu.Lock()
	s.logins[acct.ID] = login
	s.mu.Unlock()
	return writeJSON(w, prompt)
}

// handleAuthFinish passes on the pasted code, if any, and waits for the
// sign-in. It answers "pending" when the user hasn't approved yet; ask again.
// "choose" lists plans: pass the chosen one's number (from 1) as the next code.
func (s *Server) handleAuthFinish(w http.ResponseWriter, r *http.Request) error {
	code := strings.TrimSpace(r.PostFormValue("code"))
	if strings.ContainsAny(code, "\r\n") {
		return badRequest("the code must be a single line")
	}
	s.mu.Lock()
	login := s.logins[param(r, "account_id")]
	s.mu.Unlock()
	if login == nil || time.Since(login.started) > loginTTL {
		return badRequest("sign-in expired")
	}
	if login.claude != nil {
		if code == "" {
			return badRequest("paste the code shown after approving")
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if _, err := login.claude.Complete(ctx, code); err != nil {
			return statusError{http.StatusBadGateway, err.Error()}
		}
		return writeJSON(w, map[string]string{"status": "signed_in"})
	}
	if code != "" && login.stdin != nil {
		// A failed write means the CLI has exited; its error is reported below.
		_, _ = io.WriteString(login.stdin, code+"\n")
	}
	select {
	case <-login.done:
		if login.err != nil {
			return statusError{http.StatusBadGateway, login.err.Error()}
		}
		return writeJSON(w, map[string]string{"status": "signed_in"})
	case plans := <-login.plans:
		return writeJSON(w, map[string]any{"status": "choose", "plans": plans})
	case <-r.Context().Done():
		return nil
	case <-time.After(loginPollWait):
		return writeJSON(w, map[string]string{"status": "pending"})
	}
}
