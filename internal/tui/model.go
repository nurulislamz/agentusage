// Package tui is the terminal dashboard: an account list on the left and the
// selected account's detail on the right, rendered from the same view model
// (internal/view) as the web dashboard.
package tui

import (
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/theme"
	"github.com/nurulislamz/agentusage/internal/view"
)

// SnapshotsMsg delivers a fresh frame of snapshots.
type SnapshotsMsg struct {
	Snapshots  map[string]core.UsageSnapshot
	TimeWindow core.TimeWindow
	RequestID  uint64
}

// RefreshRequest scopes a manual refresh. An empty AccountID refreshes every
// account.
type RefreshRequest struct {
	TimeWindow core.TimeWindow
	AccountID  string
}

type DaemonStatus string

const (
	DaemonConnecting   DaemonStatus = "connecting"
	DaemonNotInstalled DaemonStatus = "not_installed"
	DaemonStarting     DaemonStatus = "starting"
	DaemonRunning      DaemonStatus = "running"
	DaemonOutdated     DaemonStatus = "outdated"
	DaemonError        DaemonStatus = "error"
)

// DaemonStatusMsg reports the telemetry daemon's state.
type DaemonStatusMsg struct {
	Status      DaemonStatus
	Message     string
	InstallHint string
}

// AppUpdateMsg announces a newer agentusage release.
type AppUpdateMsg struct {
	CurrentVersion string
	LatestVersion  string
	UpgradeHint    string
}

type tickMsg time.Time

// Model is the Bubble Tea model for the terminal dashboard.
type Model struct {
	cfg        config.Config
	opts       view.Options
	timeWindow core.TimeWindow
	onRefresh  func(RefreshRequest) uint64

	snaps    map[string]core.UsageSnapshot
	all      []view.Account
	accounts []view.Account // after filter
	selected string         // account key

	filter    string
	filtering bool
	showInfo  bool

	daemon     DaemonStatusMsg
	update     *AppUpdateMsg
	updatedAt  time.Time
	refreshing bool
	toast      string
	toastUntil time.Time

	width, height int
	detail        viewport.Model
}

// NewModel builds the dashboard for cfg.
func NewModel(cfg config.Config, timeWindow core.TimeWindow) Model {
	return Model{
		cfg:        cfg,
		opts:       view.OptionsFromConfig(cfg),
		timeWindow: timeWindow,
		snaps:      map[string]core.UsageSnapshot{},
		daemon:     DaemonStatusMsg{Status: DaemonConnecting},
		detail:     viewport.New(0, 0),
	}
}

// SetOnRefresh wires the r/R keys to a refresh callback.
func (m *Model) SetOnRefresh(fn func(RefreshRequest) uint64) { m.onRefresh = fn }

func (m Model) Init() tea.Cmd { return tick() }

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.syncDetail(false)
	case tickMsg:
		return m, tick() // re-render "updated Xs ago" and expire toasts
	case SnapshotsMsg:
		if msg.Snapshots != nil {
			m.snaps = msg.Snapshots
		}
		m.updatedAt = time.Now()
		m.refreshing = false
		m.rebuild()
	case DaemonStatusMsg:
		m.daemon = msg
	case AppUpdateMsg:
		m.update = &msg
	case tea.MouseMsg:
		var cmd tea.Cmd
		m.detail, cmd = m.detail.Update(msg)
		return m, cmd
	case tea.KeyMsg:
		if m.filtering {
			return m.updateFilter(msg)
		}
		return m.updateKey(msg)
	}
	return m, nil
}

func (m Model) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "j", "down":
		m.move(1)
	case "k", "up":
		m.move(-1)
	case "g", "home":
		m.moveTo(0)
	case "G", "end":
		m.moveTo(len(m.accounts) - 1)
	case "pgdown", "ctrl+d", " ":
		m.detail.HalfPageDown()
	case "pgup", "ctrl+u":
		m.detail.HalfPageUp()
	case "J":
		m.detail.ScrollDown(1)
	case "K":
		m.detail.ScrollUp(1)
	case "r":
		if a, ok := m.current(); ok {
			m.refresh(a.AccountID)
		}
	case "R":
		m.refresh("")
	case "u":
		m.opts.UsedMode = !m.opts.UsedMode
		mode := config.UsageModeRemaining
		if m.opts.UsedMode {
			mode = config.UsageModeUsed
		}
		m.cfg.Dashboard.UsageMode = mode
		_ = config.SaveDashboardUsageMode(mode)
		m.flash("showing " + mode + " quota")
		m.rebuild()
	case "t", "T":
		if msg.String() == "t" {
			theme.CycleTheme()
		} else {
			theme.CycleThemeBackward()
		}
		name := theme.ThemeName()
		_ = config.SaveTheme(name)
		m.flash("theme: " + name)
		m.syncDetail(false)
	case "i":
		m.showInfo = !m.showInfo
		m.syncDetail(false)
	case "/":
		m.filtering = true
	case "esc":
		if m.filter != "" {
			m.filter = ""
			m.applyFilter()
		}
	}
	return m, nil
}

func (m Model) updateFilter(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		return m, tea.Quit
	case tea.KeyEsc:
		m.filter, m.filtering = "", false
	case tea.KeyEnter:
		m.filtering = false
	case tea.KeyBackspace:
		if r := []rune(m.filter); len(r) > 0 {
			m.filter = string(r[:len(r)-1])
		}
	case tea.KeyRunes, tea.KeySpace:
		m.filter += string(msg.Runes)
	default:
		return m, nil
	}
	m.applyFilter()
	return m, nil
}

func (m *Model) refresh(accountID string) {
	if m.onRefresh == nil {
		return
	}
	m.refreshing = true
	m.onRefresh(RefreshRequest{TimeWindow: m.timeWindow, AccountID: accountID})
	if accountID == "" {
		m.flash("refreshing all accounts…")
	} else {
		m.flash("refreshing " + accountID + "…")
	}
}

func (m *Model) flash(s string) {
	m.toast = s
	m.toastUntil = time.Now().Add(3 * time.Second)
}

// rebuild re-derives view models from the current snapshots and options.
func (m *Model) rebuild() {
	snaps := make([]core.UsageSnapshot, 0, len(m.snaps))
	for _, id := range core.SortedStringKeys(m.snaps) {
		snaps = append(snaps, m.snaps[id])
	}
	m.opts.Now = time.Now()
	m.all = view.OrderByProvider(view.BuildAll(view.Visible(m.cfg, snaps), m.opts), nil)
	m.applyFilter()
}

func (m *Model) applyFilter() {
	q := strings.ToLower(strings.TrimSpace(m.filter))
	m.accounts = m.all
	if q != "" {
		m.accounts = nil
		for _, a := range m.all {
			if strings.Contains(strings.ToLower(a.AccountID+" "+a.ProviderName+" "+a.ProviderID+" "+a.Badge), q) {
				m.accounts = append(m.accounts, a)
			}
		}
	}
	if _, ok := m.current(); !ok {
		m.selected = ""
		if len(m.accounts) > 0 {
			m.selected = m.accounts[0].Key
		}
		m.syncDetail(true)
		return
	}
	m.syncDetail(false)
}

func (m Model) index() int {
	for i, a := range m.accounts {
		if a.Key == m.selected {
			return i
		}
	}
	return -1
}

func (m Model) current() (view.Account, bool) {
	if i := m.index(); i >= 0 {
		return m.accounts[i], true
	}
	return view.Account{}, false
}

func (m *Model) move(delta int) { m.moveTo(m.index() + delta) }

func (m *Model) moveTo(i int) {
	if len(m.accounts) == 0 {
		return
	}
	i = max(0, min(i, len(m.accounts)-1))
	if m.accounts[i].Key != m.selected {
		m.selected = m.accounts[i].Key
		m.syncDetail(true)
	}
}

// syncDetail re-renders the detail pane into the viewport. top resets the
// scroll position (used when the selection changes).
func (m *Model) syncDetail(top bool) {
	w, h := m.detailSize()
	m.detail.Width, m.detail.Height = w, h
	content := ""
	if a, ok := m.current(); ok {
		content = renderAccount(newStyles(theme.ActiveTheme()), a, w, m.showInfo)
	}
	m.detail.SetContent(content)
	if top {
		m.detail.GotoTop()
	}
}
