package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/testutil"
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
	testutil.Home(t)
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

// shows checks that the screen has each text, or doesn't after "!".
func shows(t *testing.T, m Model, texts ...string) {
	t.Helper()
	testutil.Contains(t, plain(m), texts...)
}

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
	shows(t, send(m, tickMsg{}), "agentUsage · 2 accounts · left", "updated 0s ago", "● CLAUDE CODE", "ATTENTION", "ACCOUNT", "STATUS", "QUOTAS", "UPDATED",
		"▸ claude-a", "● OK", "5h", "70%", "resets 1h 30m", "Sonnet 7d", "7d", "  claude-b", "● CRIT", "[refresh]", "[re-auth]", "[hide]", "[delete]", "╰─",
		"!━", "!▌", "!CLAUDE CODE CLI", "!5h          resets")
	// Note: when both accounts are under the same provider, displayID strips "claude-code-"/"claude-";
	// here "claude-a" stays "claude-a" because provider ID is "claude_code" (prefix "claude-code-" / "claude_code-").
	s.add("codex", "codex-c", 50)
	m = send(m, tickMsg{})
	shows(t, m, "All (3)", "Codex (1)")
	for _, step := range []struct {
		key, selected string
		accounts      int
	}{
		{"2", "codex-c", 1}, {"0", "codex-c", 3}, {"g", "claude-a", 3}, {"k", "claude-a", 3}, {"j", "claude-b", 3},
		{"down", "codex-c", 3}, {"up", "claude-b", 3}, {"g", "claude-a", 3}, {"G", "codex-c", 3},
	} {
		if m = press(m, step.key); m.selected != step.selected || len(m.accounts) != step.accounts {
			t.Fatalf("after %s: %q of %d accounts, want %+v", step.key, m.selected, len(m.accounts), step)
		}
	}
	s.snaps = s.snaps[:2]
	if m = send(m, tickMsg{}); m.selected != "claude-a" {
		t.Errorf("selected %q after account removed", m.selected)
	}
	for _, msg := range []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune("q")}, {Type: tea.KeyCtrlC}} {
		_, cmd := m.Update(msg)
		if cmd == nil || cmd() != (tea.QuitMsg{}) {
			t.Fatalf("%s doesn't quit", msg)
		}
	}
	s.snaps = nil
	shows(t, send(m, tickMsg{}), "No accounts to show")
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
	if next, cmd = m.Update(ReauthDoneMsg{AccountID: "claude-a", Err: errors.New("boom")}); cmd != nil {
		t.Error("polled after a failed re-auth")
	}
	shows(t, next.(Model), "boom")
	m, _ = click(t, m, "claude-b")
	m, cmd = click(t, m, "[refresh]")
	m = send(m, cmd(), tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})
	if m.selected != "claude-a" || s.polled[len(s.polled)-1] != "claude-b" {
		t.Errorf("mouse: selected=%q polled=%v", m.selected, s.polled)
	}
	m = press(m, "s")
	shows(t, m, "!▸ claude-a", "▸ claude-b")
	m, _ = click(t, press(m, "H"), "claude-a")
	m, cmd = click(t, m, "[show]")
	m = send(m, cmd())
	m, _ = click(t, m, "claude-b")
	m = press(m, "d")
	shows(t, m, "Delete claude-b?")
	if cancel := m.btnIdx; cancel != 1 {
		t.Fatalf("button %d has the focus, want cancel", cancel)
	}
	if m = press(m, "enter"); m.confirm != "" || len(m.accounts) != 2 {
		t.Fatalf("cancel failed: confirm=%q accounts=%d", m.confirm, len(m.accounts))
	}
	m = press(m, "d", "y")
	shows(t, m, "● CRIT", "hidden")
	shows(t, press(m, "H"), "!claude-b")
	cfg, _ := config.Load()
	creds, _ := config.LoadCredentials()
	if !cfg.Hidden("claude-b") || len(cfg.Accounts) != 1 || creds.OAuth["claude-b"].AccessToken != "" {
		t.Errorf("after delete: hidden=%v accounts=%+v oauth=%+v", cfg.Hidden("claude-b"), cfg.Accounts, creds.OAuth)
	}
}

func TestFilterRefreshModeAndFit(t *testing.T) {
	m, s := start(t)
	m = press(m, "/", "b", "x", "back")
	if shows(t, press(m, "enter"), "filter: b"); len(m.accounts) != 1 || m.selected != "claude-b" {
		t.Fatalf("filter:\n%s", plain(m))
	}
	if m = press(m, "esc"); len(m.accounts) != 2 {
		t.Errorf("clear:\n%s", plain(m))
	}
	shows(t, press(m, "/", "q", "enter"), "No accounts match")
	m = press(m, "/", "q", "esc")
	for _, key := range []string{"r", "R"} {
		next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
		s.snaps[0].SetQuota("usage_five_hour", "5h", 33, time.Time{})
		m = send(next.(Model), cmd())
		shows(t, m, "33%")
	}
	m = press(m, "u")
	shows(t, m, "· used", "67%")
	testutil.Write(t, "{", config.Path())
	shows(t, send(press(m, "u"), tickMsg{}), "33%", "not saved")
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
	testutil.Contains(t, m.View(), "!48;2;", "\x1b[1;32m● OK\x1b[0m", "\x1b[1;31m● CRIT\x1b[0m", "\x1b[1;31m● ERROR\x1b[0m") // no painted background
}
