package tui

import (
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
	"github.com/nurulislamz/agentusage/internal/theme"
)

// source is what the dashboard under test reads and polls.
type source struct {
	cfg    config.Config
	snaps  []core.UsageSnapshot
	polled []string
}

func (s *source) add(provider, id string, left float64) *core.UsageSnapshot {
	snap := core.NewUsageSnapshot(provider, id)
	snap.Status = core.StatusOK
	snap.SetQuota("usage_five_hour", "5h", left, time.Now().Add(90*time.Minute+time.Second))
	snap.SetQuota("usage_seven_day_sonnet", "7d-sonnet", left, time.Time{})
	s.snaps = append(s.snaps, snap)
	return &s.snaps[len(s.snaps)-1]
}

// start returns a dashboard of 120×40 with two accounts, and keeps settings
// out of the real home folder.
func start(t *testing.T) (Model, *source) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	s := &source{cfg: config.DefaultConfig()}
	s.add("claude_code", "claude-a", 70)
	s.add("claude_code", "claude-b", 4)
	m := New(s.cfg, func() (config.Config, []core.UsageSnapshot) { return s.cfg, s.snaps }, func(id string) { s.polled = append(s.polled, id) })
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
	special := map[string]tea.KeyType{"enter": tea.KeyEnter, "esc": tea.KeyEsc, "down": tea.KeyDown, "up": tea.KeyUp, "home": tea.KeyHome, "end": tea.KeyEnd, "back": tea.KeyBackspace, "space": tea.KeySpace}
	for _, key := range keys {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
		if kind, ok := special[key]; ok {
			msg = tea.KeyMsg{Type: kind}
		}
		m = send(m, msg)
	}
	return m
}

func plain(m Model) string { return ansi.Strip(m.View()) }

func TestNavigation(t *testing.T) {
	m, s := start(t)
	s.add("codex", "codex-c", 50)
	m = send(m, tickMsg{})
	for _, step := range []struct{ key, want string }{
		{"k", "claude-a"}, {"j", "claude-b"}, {"down", "codex-c"}, {"j", "codex-c"}, {"up", "claude-b"},
		{"g", "claude-a"}, {"G", "codex-c"}, {"home", "claude-a"}, {"end", "codex-c"},
	} {
		if m = press(m, step.key); m.selected != step.want {
			t.Fatalf("after %s: %q, want %q", step.key, m.selected, step.want)
		}
	}
	s.snaps = s.snaps[:2] // the selected account is gone
	if m = send(m, tickMsg{}); m.selected != "claude-a" {
		t.Errorf("selected %q after the account was removed", m.selected)
	}
	for _, msg := range []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune("q")}, {Type: tea.KeyCtrlC}} {
		if _, cmd := m.Update(msg); cmd == nil {
			t.Errorf("%s doesn't quit", msg)
		} else if _, quit := cmd().(tea.QuitMsg); !quit {
			t.Errorf("%s doesn't quit", msg)
		}
	}
}

func TestShowsEveryAccount(t *testing.T) {
	m, s := start(t)
	s.snaps[0].SetAttribute("plan_type", "pro")
	s.snaps[0].Resets["other_limit"] = time.Now().Add(30*time.Minute + time.Second)
	s.snaps[0].Metrics["other_limit"] = core.Metric{Window: "7d"}
	s.snaps[1].Timestamp = time.Now().Add(-time.Hour)
	out := plain(send(m, tickMsg{}))
	for _, want := range []string{"agentUsage", "updated 0 seconds ago", "CLAUDE CODE CLI", "▌ claude-a  Pro", "  claude-b", "Usage 5h", "Sonnet Usage 7d",
		"70% left", "↻ 1h 30m", "7d ↻ 30m", "4% left", "LOW", "2 accounts"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "5h ↻") {
		t.Errorf("the reset of a gauge is listed again:\n%s", out)
	}
	s.cfg.Dashboard.Providers = []config.DashboardProviderConfig{{AccountID: "claude-a"}} // hidden in the web dashboard
	if out = plain(send(m, tickMsg{})); strings.Contains(out, "claude-a") || !strings.Contains(out, "updated 1 hour ago") {
		t.Errorf("claude-a should be gone:\n%s", out)
	}
	s.snaps = nil
	if out = plain(send(m, tickMsg{})); !strings.Contains(out, "No accounts to show") {
		t.Errorf("no accounts:\n%s", out)
	}
}

func TestFilter(t *testing.T) {
	m, _ := start(t)
	m = press(m, "/", "b", "x", "back")
	if out := plain(m); len(m.accounts) != 1 || m.selected != "claude-b" || !strings.Contains(out, "/b") {
		t.Fatalf("selected %q while typing:\n%s", m.selected, out)
	}
	m = press(m, "enter")
	if out := plain(m); !strings.Contains(out, "filter: b") || strings.Contains(out, "claude-a") {
		t.Errorf("filtered:\n%s", out)
	}
	if m = press(m, "esc"); len(m.accounts) != 2 || m.selected != "claude-b" {
		t.Errorf("esc keeps %d accounts, selected %q", len(m.accounts), m.selected)
	}
	if out := plain(press(m, "/", "q", "enter")); !strings.Contains(out, "No accounts match “q”") {
		t.Errorf("no match:\n%s", out)
	}
	if m = press(m, "/", "q", "esc"); m.filter != "" || m.filtering {
		t.Errorf("esc while typing leaves %q", m.filter)
	}
}

func TestRefresh(t *testing.T) {
	m, s := start(t)
	for _, key := range []string{"r", "R"} {
		next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
		if m = next.(Model); !strings.Contains(plain(m), "Usage  refreshing…") {
			t.Errorf("%s isn't shown:\n%s", key, plain(m))
		}
		s.snaps[0].SetQuota("usage_five_hour", "5h", 33, time.Time{})
		m = send(m, cmd())
		if out := plain(m); strings.Contains(out, "Usage  refreshing…") || !strings.Contains(out, "33% left") {
			t.Errorf("after %s:\n%s", key, out)
		}
	}
	if strings.Join(s.polled, ",") != "claude-a," {
		t.Errorf("polled %q, want claude-a and then all", s.polled)
	}
	s.snaps = nil
	if _, cmd := send(m, tickMsg{}).Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")}); cmd != nil {
		t.Error("r polls without an account")
	}
}

func TestSettingsAreSaved(t *testing.T) {
	m, _ := start(t)
	m = press(m, "u")
	if out := plain(m); !strings.Contains(out, "30% used") || !strings.Contains(out, "showing used quota") {
		t.Errorf("used mode:\n%s", out)
	}
	m = press(m, "t")
	next := theme.Next("Gruvbox", 1).Name
	cfg, err := config.Load()
	if err != nil || cfg.Theme != next || cfg.Dashboard.UsageMode != config.UsageModeUsed || !strings.Contains(plain(m), "theme: "+next) {
		t.Errorf("saved %q, %q: %v", cfg.Theme, cfg.Dashboard.UsageMode, err)
	}
	m = press(m, "T", "u")
	if cfg, _ = config.Load(); cfg.Theme != "Gruvbox" || cfg.Dashboard.UsageMode != config.UsageModeRemaining {
		t.Errorf("saved %q, %q after switching back", cfg.Theme, cfg.Dashboard.UsageMode)
	}
	// What can't be saved still works here.
	if err := os.WriteFile(config.Path(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	m = send(press(m, "u"), tickMsg{})
	if out := plain(m); !strings.Contains(out, "30% used") || !strings.Contains(out, "not saved") {
		t.Errorf("unsaved mode:\n%s", out)
	}
}

func TestFitsTheScreen(t *testing.T) {
	m, s := start(t)
	bad := s.add("claude_code", "claude-with-a-very-long-name-that-does-not-fit", 50)
	bad.Status, bad.Message = core.StatusError, "token expired "+strings.Repeat("x ", 60)
	bad.SetAttribute("plan_type", "some plan with a long name")
	for _, w := range []int{40, 80, 200} {
		m = send(m, tickMsg{}, tea.WindowSizeMsg{Width: w, Height: 24})
		out := plain(m)
		if !strings.Contains(out, "token expired") || !strings.Contains(out, "ERROR") {
			t.Errorf("width %d: no error:\n%s", w, out)
		}
		lines := strings.Split(out, "\n")
		if len(lines) != 24 {
			t.Errorf("width %d: %d lines", w, len(lines))
		}
		for _, line := range lines {
			if n := ansi.StringWidth(line); n > w {
				t.Errorf("width %d: %d wide: %q", w, n, line)
			}
		}
	}
	for _, id := range strings.Split("defghij", "") {
		s.add("claude_code", "acct-"+id, 10)
	}
	m = send(m, tickMsg{}, tea.WindowSizeMsg{Width: 80, Height: 10})
	for _, key := range []string{"G", "g"} {
		if m = press(m, key); !strings.Contains(plain(m), m.selected) {
			t.Errorf("%s is scrolled off the screen:\n%s", m.selected, plain(m))
		}
	}
}

func TestPaintsTheBackground(t *testing.T) {
	m, _ := start(t)
	if strings.Contains(m.View(), "48;2;") {
		t.Error("painted without truecolor")
	}
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(termenv.Ascii)
	const background, reset = "\x1b[48;2;40;40;40m", "\x1b[0m"
	for _, line := range strings.Split(m.View(), "\n") {
		text := strings.TrimSuffix(line, reset)
		if !strings.HasPrefix(line, background) || ansi.StringWidth(line) != 120 || strings.Contains(strings.ReplaceAll(text, reset+background, ""), reset) {
			t.Fatalf("line isn't painted from edge to edge: %q", line)
		}
	}
}
