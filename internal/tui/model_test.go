package tui

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

type source struct {
	cfg              config.Config
	snaps            []core.UsageSnapshot
	polled, reauthed []string
}

func (s *source) add(provider, id string, left float64) *core.UsageSnapshot {
	snap := core.NewUsageSnapshot(provider, id)
	snap.Status = core.StatusOK
	snap.SetQuota("usage_five_hour", "5h", left, time.Now().Add(90*time.Minute+time.Second))
	snap.SetQuota("usage_seven_day_sonnet", "7d-sonnet", left, time.Time{})
	s.snaps = append(s.snaps, snap)
	return &s.snaps[len(s.snaps)-1]
}

func start(t *testing.T) (Model, *source) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	s := &source{cfg: config.DefaultConfig()}
	s.add("claude_code", "claude-a", 70)
	s.add("claude_code", "claude-b", 4)
	read := func() (config.Config, []core.UsageSnapshot) {
		if fresh, err := config.Load(); err == nil {
			s.cfg = fresh
		}
		return s.cfg, s.snaps
	}
	m := New(s.cfg, read, func(id string) { s.polled = append(s.polled, id) }, func(id string) tea.Cmd {
		s.reauthed = append(s.reauthed, id)
		return func() tea.Msg { return ReauthDoneMsg{AccountID: id} }
	})
	return send(m, tea.WindowSizeMsg{Width: 120, Height: 40}), s
}

func send(m Model, msgs ...tea.Msg) Model {
	for _, msg := range msgs {
		next, _ := m.Update(msg)
		m = next.(Model)
	}
	return m
}

func press(m Model, keys ...string) Model {
	special := map[string]tea.KeyType{"enter": tea.KeyEnter, "esc": tea.KeyEsc, "down": tea.KeyDown, "up": tea.KeyUp,
		"left": tea.KeyLeft, "right": tea.KeyRight, "tab": tea.KeyTab, "shift+tab": tea.KeyShiftTab,
		"home": tea.KeyHome, "end": tea.KeyEnd, "back": tea.KeyBackspace, "space": tea.KeySpace}
	for _, k := range keys {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		if kind, ok := special[k]; ok {
			msg = tea.KeyMsg{Type: kind}
		}
		m = send(m, msg)
	}
	return m
}

func plain(m Model) string { return ansi.Strip(m.View()) }

func click(t *testing.T, m Model, target string) (Model, tea.Cmd) {
	t.Helper()
	for y, line := range strings.Split(plain(m), "\n") {
		if x := strings.Index(line, target); x >= 0 {
			next, cmd := m.Update(tea.MouseMsg{X: x + len(target)/2, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
			return next.(Model), cmd
		}
	}
	t.Fatalf("missing %q in:\n%s", target, plain(m))
	return m, nil
}

func TestNavigationAndPlainList(t *testing.T) {
	m, s := start(t)
	s.snaps[0].Resets["other_limit"], s.snaps[0].Metrics["other_limit"] = time.Now().Add(30*time.Minute+time.Second), core.Metric{Window: "7d"}
	out := plain(send(m, tickMsg{}))
	for _, want := range []string{"agentUsage · 2 accounts · left", "updated 0s ago", "● CLAUDE CODE", "ATTENTION", "ACCOUNT", "STATUS", "QUOTAS", "UPDATED",
		"▸ claude-a", "● OK", "5h", "70%", "resets 1h 30m", "Sonnet 7d", "7d", "  claude-b", "● CRIT", "[refresh]", "[re-auth]", "[hide]", "[delete]", "╰─"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, bad := range []string{"━", "▌", "CLAUDE CODE CLI", "5h          resets"} {
		if strings.Contains(out, bad) {
			t.Errorf("unexpected %q in:\n%s", bad, out)
		}
	}
	// Note: when both accounts are under the same provider, displayID strips "claude-code-"/"claude-";
	// here "claude-a" stays "claude-a" because provider ID is "claude_code" (prefix "claude-code-" / "claude_code-").
	s.add("codex", "codex-c", 50)
	m = send(m, tickMsg{})
	if !strings.Contains(plain(m), "All (3)") || !strings.Contains(plain(m), "Codex (1)") {
		t.Fatalf("missing provider tabs:\n%s", plain(m))
	}
	if m = press(m, "2"); len(m.accounts) != 1 || m.selected != "codex-c" {
		t.Fatalf("provider tab '2' failed: %d accounts, selected=%q", len(m.accounts), m.selected)
	}
	if m = press(m, "0"); len(m.accounts) != 3 {
		t.Fatalf("provider tab '0' failed: %d accounts", len(m.accounts))
	}
	m = press(m, "g")
	for _, step := range [][2]string{{"k", "claude-a"}, {"j", "claude-b"}, {"down", "codex-c"}, {"up", "claude-b"}, {"g", "claude-a"}, {"G", "codex-c"}} {
		if m = press(m, step[0]); m.selected != step[1] {
			t.Fatalf("after %s: %q, want %q", step[0], m.selected, step[1])
		}
	}
	s.snaps = s.snaps[:2]
	if m = send(m, tickMsg{}); m.selected != "claude-a" {
		t.Errorf("selected %q after account removed", m.selected)
	}
	for _, msg := range []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune("q")}, {Type: tea.KeyCtrlC}} {
		if _, cmd := m.Update(msg); cmd == nil {
			t.Fatalf("%s doesn't quit", msg)
		} else if _, quit := cmd().(tea.QuitMsg); !quit {
			t.Fatalf("%s doesn't quit", msg)
		}
	}
	s.snaps = nil
	if !strings.Contains(plain(send(m, tickMsg{})), "No accounts to show") {
		t.Errorf("missing empty message:\n%s", plain(m))
	}
}

func TestButtonsMouseAndActions(t *testing.T) {
	m, s := start(t)
	_ = config.Modify(func(c *config.Config) {
		c.Accounts = []core.AccountConfig{{ID: "claude-a", Provider: "claude_code"}, {ID: "claude-b", Provider: "claude_code"}}
	})
	_ = config.SaveOAuthToken("claude-b", config.OAuthToken{AccessToken: "secret"})
	m = press(m, "l")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	next, cmd = send(next.(Model), cmd()).Update(ReauthDoneMsg{AccountID: "claude-a"})
	m = send(next.(Model), cmd())
	if strings.Join(s.reauthed, ",") != "claude-a" || strings.Join(s.polled, ",") != "claude-a" {
		t.Errorf("reauthed=%v polled=%v", s.reauthed, s.polled)
	}
	if m = press(m, "h"); m.btnIdx != 0 {
		t.Fatalf("expected h to move button focus left: btnIdx=%d\n%s", m.btnIdx, plain(m))
	}
	if next, cmd = m.Update(ReauthDoneMsg{AccountID: "claude-a", Err: errors.New("boom")}); cmd != nil || !strings.Contains(plain(next.(Model)), "boom") {
		t.Errorf("failed re-auth:\n%s", plain(next.(Model)))
	}
	m, _ = click(t, m, "claude-b")
	m, cmd = click(t, m, "[refresh]")
	m = send(m, cmd(), tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})
	if m.selected != "claude-a" || s.polled[len(s.polled)-1] != "claude-b" {
		t.Errorf("mouse: selected=%q polled=%v", m.selected, s.polled)
	}
	if m = press(m, "s"); strings.Contains(plain(m), "▸ claude-a") || !strings.Contains(plain(m), "▸ claude-b") {
		t.Fatalf("hide failed:\n%s", plain(m))
	}
	m, _ = click(t, press(m, "H"), "claude-a")
	m, cmd = click(t, m, "[show]")
	m = send(m, cmd())
	m, _ = click(t, m, "claude-b")
	if m = press(m, "d"); !strings.Contains(plain(m), "Delete claude-b?") || m.btnIdx != 1 {
		t.Fatalf("missing confirm:\n%s", plain(m))
	}
	if m = press(m, "enter"); m.confirm != "" || len(m.accounts) != 2 {
		t.Fatalf("cancel failed: confirm=%q accounts=%d", m.confirm, len(m.accounts))
	}
	if m = press(m, "d", "y"); !strings.Contains(plain(m), "● CRIT") || !strings.Contains(plain(m), "hidden") || strings.Contains(plain(press(m, "H")), "claude-b") {
		t.Fatalf("delete/hide mismatch:\n%s", plain(m))
	}
	cfg, _ := config.Load()
	creds, _ := config.LoadCredentials()
	if !cfg.Hidden("claude-b") || len(cfg.Accounts) != 1 || creds.OAuth["claude-b"].AccessToken != "" {
		t.Errorf("after delete: hidden=%v accounts=%+v oauth=%+v", cfg.Hidden("claude-b"), cfg.Accounts, creds.OAuth)
	}
}

func TestFilterRefreshModeAndFit(t *testing.T) {
	m, s := start(t)
	m = press(m, "/", "b", "x", "back")
	if len(m.accounts) != 1 || m.selected != "claude-b" || !strings.Contains(plain(press(m, "enter")), "filter: b") {
		t.Fatalf("filter:\n%s", plain(m))
	}
	if m = press(m, "esc"); len(m.accounts) != 2 || !strings.Contains(plain(press(m, "/", "q", "enter")), "No accounts match") {
		t.Errorf("clear / no match:\n%s", plain(m))
	}
	m = press(m, "/", "q", "esc")
	for _, key := range []string{"r", "R"} {
		next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
		s.snaps[0].SetQuota("usage_five_hour", "5h", 33, time.Time{})
		if m = send(next.(Model), cmd()); !strings.Contains(plain(m), "33%") {
			t.Errorf("after %s:\n%s", key, plain(m))
		}
	}
	if m = press(m, "u"); !strings.Contains(plain(m), "· used") || !strings.Contains(plain(m), "67%") {
		t.Errorf("used mode:\n%s", plain(m))
	}
	_ = os.WriteFile(config.Path(), []byte("{"), 0o600)
	if out := plain(send(press(m, "u"), tickMsg{})); !strings.Contains(out, "33%") || !strings.Contains(out, "not saved") {
		t.Errorf("unsaved mode:\n%s", out)
	}
	bad := s.add("claude_code", "claude-with-a-very-long-name-that-does-not-fit", 50)
	bad.Status, bad.Message = core.StatusError, "token expired "+strings.Repeat("x ", 60)
	for _, w := range []int{40, 80, 200} {
		m = send(m, tickMsg{}, tea.WindowSizeMsg{Width: w, Height: 24})
		for _, line := range strings.Split(plain(m), "\n") {
			if ansi.StringWidth(line) > w {
				t.Errorf("width %d overflow: %q", w, line)
			}
		}
	}
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(termenv.Ascii)
	raw := m.View()
	if strings.Contains(raw, "48;2;") {
		t.Errorf("unexpected truecolor background paint:\n%q", raw)
	}
	for _, want := range []string{"\x1b[1;32m● OK\x1b[0m", "\x1b[1;31m● CRIT\x1b[0m", "\x1b[1;31m● ERROR\x1b[0m"} {
		if !strings.Contains(raw, want) {
			t.Errorf("missing styled badge %q in:\n%q", want, raw)
		}
	}
}
