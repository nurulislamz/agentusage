package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/theme"
)

func float64Ptr(v float64) *float64 { return &v }

func snap(provider, id string, usedPct float64) core.UsageSnapshot {
	s := core.NewUsageSnapshot(provider, id)
	s.Status = core.StatusOK
	s.Metrics = map[string]core.Metric{
		"usage_five_hour": {Used: float64Ptr(usedPct), Limit: float64Ptr(100), Unit: "%", Window: "rolling-5h"},
	}
	return s
}

func newTestModel(t *testing.T) Model {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // keep config saves out of the real config
	m := NewModel(config.DefaultConfig())
	var tm tea.Model = m
	tm, _ = tm.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	tm, _ = tm.Update(SnapshotsMsg{Snapshots: map[string]core.UsageSnapshot{
		"claude-a": snap("claude_code", "claude-a", 30),
		"claude-b": snap("claude_code", "claude-b", 96),
	}})
	return tm.(Model)
}

func press(m Model, keys ...string) Model {
	var tm tea.Model = m
	for _, k := range keys {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		tm, _ = tm.Update(msg)
	}
	return tm.(Model)
}

func plain(m Model) string { return ansi.Strip(m.View()) }

func TestNavigationMovesSelection(t *testing.T) {
	m := newTestModel(t)
	if a, _ := m.current(); a.AccountID != "claude-a" {
		t.Fatalf("initial selection = %q", a.AccountID)
	}
	m = press(m, "j")
	if a, _ := m.current(); a.AccountID != "claude-b" {
		t.Fatalf("after j = %q", a.AccountID)
	}
	m = press(m, "j", "k")
	if a, _ := m.current(); a.AccountID != "claude-a" {
		t.Fatalf("after j,k = %q", a.AccountID)
	}
}

func TestViewShowsEveryAccountsQuota(t *testing.T) {
	out := plain(press(newTestModel(t), "j"))
	for _, want := range []string{"CLAUDE CODE CLI", "claude-a", "claude-b", "Usage 5h", "70% left", "4% left", "LOW"} {
		if !strings.Contains(out, want) {
			t.Errorf("view missing %q:\n%s", want, out)
		}
	}
}

func TestFilterNarrowsAccounts(t *testing.T) {
	m := press(newTestModel(t), "/", "b", "enter")
	if len(m.accounts) != 1 || m.accounts[0].AccountID != "claude-b" {
		t.Fatalf("filtered = %+v", m.accounts)
	}
	m = press(m, "esc")
	if len(m.accounts) != 2 {
		t.Fatalf("esc should clear filter, got %d accounts", len(m.accounts))
	}
}

func TestUsageModeToggle(t *testing.T) {
	m := press(newTestModel(t), "u")
	if !strings.Contains(plain(m), "30% used") {
		t.Errorf("used mode not shown:\n%s", plain(m))
	}
}

func TestRefreshKeysCallBack(t *testing.T) {
	m := newTestModel(t)
	var got []RefreshRequest
	m.SetOnRefresh(func(r RefreshRequest) { got = append(got, r) })
	press(m, "r", "R")
	if len(got) != 2 || got[0].AccountID != "claude-a" || got[1].AccountID != "" {
		t.Fatalf("refresh requests = %+v", got)
	}
}

func TestThemeCycleSavesCleanName(t *testing.T) {
	m := newTestModel(t)
	press(m, "t")
	loaded, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if !theme.SetThemeByName(loaded.Theme) {
		t.Fatalf("saved theme %q cannot be loaded back by SetThemeByName", loaded.Theme)
	}
}

func TestRowShowsErrorAndFitsWidth(t *testing.T) {
	m := newTestModel(t)
	bad := snap("claude_code", "claude-c", 50)
	bad.Status = core.StatusError
	bad.Message = "token expired " + strings.Repeat("x ", 40)
	var tm tea.Model = m
	tm, _ = tm.Update(SnapshotsMsg{Snapshots: map[string]core.UsageSnapshot{"claude-c": bad}})
	for _, w := range []int{40, 80, 200} {
		tm, _ = tm.Update(tea.WindowSizeMsg{Width: w, Height: 20})
		out := plain(tm.(Model))
		if !strings.Contains(out, "token expired") || !strings.Contains(out, "ERROR") {
			t.Errorf("width %d: error not on the row:\n%s", w, out)
		}
		for _, l := range strings.Split(out, "\n")[1:] {
			if n := ansi.StringWidth(l); n > w && !strings.Contains(l, "j/k") {
				t.Errorf("width %d: line is %d wide: %q", w, n, l)
			}
		}
	}
}

func TestSelectionStaysVisibleWhenScrolling(t *testing.T) {
	m := newTestModel(t)
	snaps := map[string]core.UsageSnapshot{}
	for _, id := range strings.Split("abcdefghij", "") {
		snaps["acct-"+id] = snap("claude_code", "acct-"+id, 10)
	}
	var tm tea.Model = m
	tm, _ = tm.Update(SnapshotsMsg{Snapshots: snaps})
	tm, _ = tm.Update(tea.WindowSizeMsg{Width: 80, Height: 10})
	m = press(tm.(Model), "G")
	if out := plain(m); !strings.Contains(out, "acct-j") {
		t.Errorf("selected account scrolled off screen:\n%s", out)
	}
}
