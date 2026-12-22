// Package tui is the terminal dashboard: one list of accounts with their quota
// bars and resets, rendered from the same view model (internal/view) as the web
// dashboard.
package tui

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/theme"
	"github.com/nurulislamz/agentusage/internal/view"
)

// SnapshotsMsg delivers a fresh frame of snapshots.
type SnapshotsMsg struct {
	Snapshots map[string]core.UsageSnapshot
	RequestID uint64
}

// RefreshRequest scopes a manual refresh. An empty AccountID refreshes every
// account.
type RefreshRequest struct {
	AccountID string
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
	cfg       config.Config
	opts      view.Options
	onRefresh func(RefreshRequest) uint64

	snaps    map[string]core.UsageSnapshot
	all      []view.Account
	accounts []view.Account // after filter
	selected string         // account key

	filter    string
	filtering bool

	daemon     DaemonStatusMsg
	update     *AppUpdateMsg
	updatedAt  time.Time
	refreshing bool
	toast      string
	toastUntil time.Time

	width, height int
}

// NewModel builds the dashboard for cfg.
func NewModel(cfg config.Config) Model {
	return Model{
		cfg:    cfg,
		opts:   view.OptionsFromConfig(cfg),
		snaps:  map[string]core.UsageSnapshot{},
		daemon: DaemonStatusMsg{Status: DaemonConnecting},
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
	m.onRefresh(RefreshRequest{AccountID: accountID})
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
	for _, id := range slices.Sorted(maps.Keys(m.snaps)) {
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
	}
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
	m.selected = m.accounts[max(0, min(i, len(m.accounts)-1))].Key
}

const (
	maxListWidth  = 110 // keeps bars readable on wide terminals
	maxLabelWidth = 24
)

type styles struct {
	bg                     string
	text, sub, dim, accent lipgloss.Style
	bold, heading, brand   lipgloss.Style
	tone                   map[view.Tone]lipgloss.Style
	track                  lipgloss.Style
	selected               lipgloss.Style
}

func newStyles(t theme.Theme) styles {
	c := func(hex string) lipgloss.Style { return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)) }
	return styles{
		bg:       t.Base,
		text:     c(t.Text),
		sub:      c(t.Subtext),
		dim:      c(t.Dim),
		accent:   c(t.Accent),
		bold:     c(t.Text).Bold(true),
		heading:  c(t.Subtext).Bold(true),
		brand:    c(t.Accent).Bold(true),
		track:    c(t.Surface1),
		selected: c(t.Accent).Bold(true),
		tone: map[view.Tone]lipgloss.Style{
			view.ToneOK:   c(t.Green),
			view.ToneWarn: c(t.Yellow),
			view.ToneCrit: c(t.Red),
			view.ToneDim:  c(t.Dim),
		},
	}
}

func (s styles) toned(t view.Tone) lipgloss.Style {
	if st, ok := s.tone[t]; ok {
		return st
	}
	return s.text
}

func (m Model) bodyHeight() int { return max(1, m.height-2) }

func (m Model) View() string {
	if m.width == 0 || m.height == 0 {
		return ""
	}
	st := newStyles(theme.ActiveTheme())
	header := m.headerView(st)
	footer := m.footerView(st)

	var body string
	if len(m.accounts) == 0 {
		body = m.emptyView(st)
	} else {
		body = m.listView(st, min(m.width, maxListWidth))
	}
	body = lipgloss.NewStyle().Height(m.bodyHeight()).MaxHeight(m.bodyHeight()).Render(body)
	return paint(st.bg, m.width, header+"\n"+body+"\n"+footer)
}

func (m Model) headerView(st styles) string {
	left := " " + st.brand.Render("agent") + st.bold.Render("Usage")
	if m.refreshing {
		left += st.dim.Render("  refreshing…")
	}
	var right string
	switch m.daemon.Status {
	case DaemonRunning:
		right = st.tone[view.ToneOK].Render("●") + st.dim.Render(" daemon")
	case DaemonConnecting, DaemonStarting:
		right = st.tone[view.ToneWarn].Render("●") + st.dim.Render(" daemon "+string(m.daemon.Status))
	default:
		right = st.tone[view.ToneCrit].Render("●") + st.dim.Render(" "+core.FirstNonEmpty(m.daemon.Message, "daemon "+string(m.daemon.Status)))
	}
	if !m.updatedAt.IsZero() {
		right += st.dim.Render(" · updated " + ago(m.updatedAt))
	}
	if m.update != nil {
		right = st.accent.Render("update "+m.update.LatestVersion+" available") + st.dim.Render(" · ") + right
	}
	return spread(left, right+" ", m.width)
}

func (m Model) footerView(st styles) string {
	if m.filtering {
		return " " + st.accent.Render("/") + st.text.Render(m.filter) + st.accent.Render("▏") + st.dim.Render("   enter apply · esc clear")
	}
	if m.toast != "" && time.Now().Before(m.toastUntil) {
		return " " + st.accent.Render(m.toast)
	}
	keys := [][2]string{{"j/k", "move"}, {"r/R", "refresh"}, {"u", "used/left"}, {"t", "theme"}, {"/", "filter"}, {"q", "quit"}}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, st.sub.Render(k[0])+" "+st.dim.Render(k[1]))
	}
	left := " " + strings.Join(parts, st.dim.Render(" · "))
	right := ""
	if m.filter != "" {
		right = st.accent.Render("filter: "+m.filter) + " "
	} else if n := len(m.accounts); n > 0 {
		right = st.dim.Render(fmt.Sprintf("%d accounts ", n))
	}
	return spread(left, right, m.width)
}

func (m Model) emptyView(st styles) string {
	lines := []string{"", "  " + st.bold.Render("No usage data yet")}
	switch {
	case m.filter != "":
		lines[1] = "  " + st.bold.Render("No accounts match “"+m.filter+"”") + st.dim.Render("  (esc to clear)")
	case m.daemon.Status == DaemonNotInstalled || m.daemon.Status == DaemonError || m.daemon.Status == DaemonOutdated:
		lines = append(lines, "  "+st.dim.Render(core.FirstNonEmpty(m.daemon.Message, string(m.daemon.Status))))
		if m.daemon.InstallHint != "" {
			lines = append(lines, "  "+st.accent.Render(m.daemon.InstallHint))
		}
	default:
		lines = append(lines, "  "+st.dim.Render("Waiting for the agentUsage daemon…"))
	}
	return strings.Join(lines, "\n")
}

// listView renders every account with its quota bars, grouped by provider and
// scrolled so the selected account stays visible.
func (m Model) listView(st styles, w int) string {
	var lines []string
	selStart, selEnd := 0, 0
	prev := ""
	for _, a := range m.accounts {
		if a.ProviderID != prev {
			if prev != "" {
				lines = append(lines, "")
			}
			lines = append(lines, " "+st.heading.Render(strings.ToUpper(trunc(a.ProviderName, w-2))))
			prev = a.ProviderID
		}
		active := a.Key == m.selected
		if active {
			selStart = len(lines)
		}
		lines = append(lines, accountLines(st, a, w, active)...)
		if active {
			selEnd = len(lines)
		}
	}
	h := m.bodyHeight()
	start := 0
	if selEnd > h {
		start = min(selStart, selEnd-h)
	}
	end := min(len(lines), start+h)
	return lipgloss.NewStyle().Width(w).Render(strings.Join(lines[start:end], "\n"))
}

// accountLines draws one account: name and badge, one line per quota window,
// then other resets and any error.
func accountLines(st styles, a view.Account, w int, active bool) []string {
	marker, name := "  ", st.bold
	if active {
		marker, name = st.selected.Render("▌ "), st.selected
	}
	head := marker + name.Render(trunc(a.AccountID, w-6-lipgloss.Width(a.Badge)))
	meta := a.Plan
	if a.Balance != "" {
		meta = strings.TrimPrefix(meta+" · "+a.Balance+" left", " · ")
	}
	if meta != "" {
		head += "  " + st.dim.Render(meta)
	}
	lines := []string{spread(head, st.toned(a.Tone).Render(a.Badge)+" ", w)}

	inner := max(10, w-5)
	onGauge := map[string]bool{}
	for _, g := range a.Gauges {
		onGauge[g.Label] = true
		lines = append(lines, "    "+gaugeLine(st, g, inner))
	}
	var other []view.Reset
	for _, r := range a.Resets {
		if !onGauge[r.Title] {
			other = append(other, r)
		}
	}
	if len(other) > 0 {
		lines = append(lines, "    "+trunc(resetLine(st, other), inner))
	}
	if a.Error != "" {
		for _, l := range strings.Split(wrap(a.Error, inner), "\n") {
			lines = append(lines, "    "+st.sub.Render(l))
		}
	}
	return lines
}

// gaugeLine is "label ━━━━━ 62% left ↻ 1h 58m" in fixed columns.
func gaugeLine(st styles, g view.Gauge, w int) string {
	const captionWidth, resetWidth = 10, 10
	labelWidth := min(maxLabelWidth, w/3)
	reset := ""
	if g.ResetIn != "" {
		reset = "↻ " + g.ResetIn
	}
	barWidth := w - labelWidth - captionWidth - resetWidth - 3
	line := pad(st.text.Render(trunc(g.Label, labelWidth)), labelWidth) + " "
	if barWidth >= 4 {
		line += bar(st, g.Percent, g.Tone, barWidth) + " "
	}
	return line + pad(st.toned(g.Tone).Render(g.Caption), captionWidth) + " " + st.dim.Render(reset)
}

func pad(s string, w int) string {
	return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s)))
}

// resetChip renders "5h ↻ 1h 58m", warning-coloured when under an hour.
func resetChip(st styles, r view.Reset) string {
	if r.Urgent {
		return st.tone[view.ToneWarn].Render(r.Label + " ↻ " + r.In)
	}
	return st.sub.Render(r.Label) + st.dim.Render(" ↻ "+r.In)
}

func resetLine(st styles, resets []view.Reset) string {
	parts := make([]string, 0, len(resets))
	for _, r := range resets {
		parts = append(parts, resetChip(st, r))
	}
	return strings.Join(parts, st.dim.Render("  ·  "))
}

func bar(st styles, pct float64, tone view.Tone, w int) string {
	if w <= 0 {
		return ""
	}
	n := int(math.Round(math.Max(0, math.Min(100, pct)) / 100 * float64(w)))
	return st.toned(tone).Render(strings.Repeat("━", n)) + st.track.Render(strings.Repeat("━", w-n))
}

// spread places left and right at the edges of width w.
func spread(left, right string, w int) string {
	gap := w - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		return ansi.Truncate(left, max(0, w-lipgloss.Width(right)-1), "…") + " " + right
	}
	return left + strings.Repeat(" ", gap) + right
}

func trunc(s string, w int) string { return ansi.Truncate(s, max(1, w), "…") }

func wrap(s string, w int) string { return ansi.Wrap(s, max(10, w), " ") }

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < 5*time.Second:
		return "just now"
	case d < time.Minute:
		return strconv.Itoa(int(d.Seconds())) + "s ago"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m ago"
	default:
		return strconv.Itoa(int(d.Hours())) + "h ago"
	}
}

// paint fills the screen with the theme background. Every lipgloss reset
// would otherwise drop back to the terminal's own background, so the
// background sequence is re-applied after each reset. Only on truecolor
// terminals; elsewhere the terminal background is kept.
func paint(bgHex string, width int, s string) string {
	if lipgloss.ColorProfile() != termenv.TrueColor {
		return s
	}
	v, err := strconv.ParseUint(strings.TrimPrefix(bgHex, "#"), 16, 32)
	if err != nil || len(strings.TrimPrefix(bgHex, "#")) != 6 {
		return s
	}
	bg := fmt.Sprintf("\x1b[48;2;%d;%d;%dm", v>>16&0xff, v>>8&0xff, v&0xff)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if pad := width - lipgloss.Width(l); pad > 0 {
			l += strings.Repeat(" ", pad)
		}
		lines[i] = bg + strings.ReplaceAll(l, "\x1b[0m", "\x1b[0m"+bg) + "\x1b[0m"
	}
	return strings.Join(lines, "\n")
}
