// Package tui is the terminal dashboard.
package tui

import (
	"cmp"
	"fmt"
	"math"
	"slices"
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

// Model is the Bubble Tea model of the dashboard.
type Model struct {
	read func() (config.Config, []core.UsageSnapshot)
	poll func(accountID string)

	theme     theme.Theme
	usageMode string
	all       []view.Account
	accounts  []view.Account // those that match the filter
	selected  string         // account ID, empty without accounts

	filter     string
	filtering  bool // the user is typing it
	polling    int  // manual refreshes under way
	toast      string
	toastUntil time.Time

	width, height int
}

type (
	tickMsg   struct{}
	polledMsg struct{}
)

// New returns the dashboard. It shows what read returns, every second. poll
// fetches one account, or all without an ID, and returns when that is done.
func New(cfg config.Config, read func() (config.Config, []core.UsageSnapshot), poll func(accountID string)) Model {
	m := Model{read: read, poll: poll, theme: theme.Get(cfg.Theme), usageMode: cfg.Dashboard.UsageMode}
	m.reload()
	return m
}

func (m Model) Init() tea.Cmd { return tick() }

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

// reload shows the latest readings. The usage mode stays what was chosen here,
// even if saving it failed.
func (m *Model) reload() {
	cfg, snaps := m.read()
	cfg.Dashboard.UsageMode = m.usageMode
	m.all = view.Accounts(cfg, snaps)
	m.applyFilter()
}

func (m *Model) applyFilter() {
	m.accounts = view.Filter(m.all, m.filter)
	m.move(0)
}

// move selects the account that is delta rows from the selected one, or the
// first when that one is gone.
func (m *Model) move(delta int) {
	i := slices.IndexFunc(m.accounts, func(a view.Account) bool { return a.AccountID == m.selected })
	m.selected = ""
	if n := len(m.accounts); n > 0 {
		m.selected = m.accounts[min(max(max(i, 0)+delta, 0), n-1)].AccountID
	}
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tickMsg:
		m.reload()
		return m, tick()
	case polledMsg:
		m.polling--
		m.reload()
	case tea.KeyMsg:
		if m.filtering {
			return m.updateFilter(msg)
		}
		return m.updateKey(msg)
	}
	return m, nil
}

func (m Model) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch key := msg.String(); key {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "j", "down":
		m.move(1)
	case "k", "up":
		m.move(-1)
	case "g", "home":
		m.move(-len(m.accounts))
	case "G", "end":
		m.move(len(m.accounts))
	case "r", "R":
		id := m.selected
		if key == "R" {
			id = ""
		} else if id == "" {
			return m, nil
		}
		m.polling++
		m.flash("refreshing " + cmp.Or(id, "all accounts") + "…")
		return m, func() tea.Msg {
			m.poll(id)
			return polledMsg{}
		}
	case "u":
		mode := config.UsageModeUsed
		if m.usageMode == mode {
			mode = config.UsageModeRemaining
		}
		m.usageMode = mode
		m.reload()
		m.save("showing "+mode+" quota", func(cfg *config.Config) { cfg.Dashboard.UsageMode = mode })
	case "t", "T":
		m.theme = theme.Next(m.theme.Name, map[string]int{"t": 1, "T": -1}[key])
		m.save("theme: "+m.theme.Name, func(cfg *config.Config) { cfg.Theme = m.theme.Name })
	case "/":
		m.filtering = true
	case "esc":
		m.filter = ""
		m.applyFilter()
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
	}
	m.applyFilter()
	return m, nil
}

func (m *Model) save(done string, change func(*config.Config)) {
	if err := config.Modify(change); err != nil {
		done += " (not saved: " + err.Error() + ")"
	}
	m.flash(done)
}

func (m *Model) flash(text string) {
	m.toast, m.toastUntil = text, time.Now().Add(3*time.Second)
}

func fg(hex, text string) string {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render(text)
}

func bold(hex, text string) string {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Bold(true).Render(text)
}

func (m Model) toned(tone view.Tone, text string) string {
	return fg(map[view.Tone]string{
		view.ToneOK: m.theme.Green, view.ToneWarn: m.theme.Yellow, view.ToneCrit: m.theme.Red, view.ToneDim: m.theme.Dim,
	}[tone], text)
}

func (m Model) View() string {
	if m.width == 0 || m.height == 0 {
		return ""
	}
	height := max(1, m.height-2)
	body := lipgloss.NewStyle().Height(height).MaxHeight(height).Render(m.body(min(m.width, 110), height))
	return paint(m.theme.Base, m.width, m.header()+"\n"+body+"\n"+m.footer())
}

func (m Model) header() string {
	left, right := " "+bold(m.theme.Accent, "agent")+bold(m.theme.Text, "Usage"), ""
	if m.polling > 0 {
		left += fg(m.theme.Dim, "  refreshing…")
	}
	if len(m.all) > 0 {
		newest := slices.MaxFunc(m.all, func(a, b view.Account) int { return a.UpdatedAt.Compare(b.UpdatedAt) })
		if ago := newest.UpdatedAgo(); ago != "" {
			right = fg(m.theme.Dim, "updated "+ago) + " "
		}
	}
	return spread(left, right, m.width)
}

func (m Model) footer() string {
	if m.filtering {
		return " " + fg(m.theme.Accent, "/") + fg(m.theme.Text, m.filter) + fg(m.theme.Accent, "▏") + fg(m.theme.Dim, "   enter apply · esc clear")
	}
	if time.Now().Before(m.toastUntil) {
		return trunc(" "+fg(m.theme.Accent, m.toast), m.width)
	}
	var keys []string
	for _, k := range [][2]string{{"j/k", "move"}, {"r/R", "refresh"}, {"u", "used/left"}, {"t", "theme"}, {"/", "filter"}, {"q", "quit"}} {
		keys = append(keys, fg(m.theme.Subtext, k[0])+" "+fg(m.theme.Dim, k[1]))
	}
	right := ""
	if m.filter != "" {
		right = fg(m.theme.Accent, "filter: "+m.filter) + " "
	} else if n := len(m.accounts); n > 0 {
		right = fg(m.theme.Dim, fmt.Sprintf("%d accounts ", n))
	}
	return spread(" "+strings.Join(keys, fg(m.theme.Dim, " · ")), right, m.width)
}

// body lists the accounts by provider, scrolled so that the selected one is
// visible.
func (m Model) body(w, h int) string {
	if len(m.accounts) == 0 && m.filter != "" {
		return "\n  " + bold(m.theme.Text, "No accounts match “"+m.filter+"”") + fg(m.theme.Dim, "  (esc to clear)")
	} else if len(m.accounts) == 0 {
		return "\n  " + bold(m.theme.Text, "No accounts to show") + "\n  " +
			fg(m.theme.Dim, "Sign in to Claude Code, Codex, Cursor or Antigravity first.")
	}
	var lines []string
	start, end := 0, 0 // of the selected account
	for i, a := range m.accounts {
		if i > 0 && a.ProviderID != m.accounts[i-1].ProviderID {
			lines = append(lines, "")
		}
		if i == 0 || a.ProviderID != m.accounts[i-1].ProviderID {
			lines = append(lines, " "+bold(m.theme.Subtext, strings.ToUpper(trunc(a.ProviderName, w-2))))
		}
		if a.AccountID == m.selected {
			start = len(lines)
		}
		lines = append(lines, m.accountLines(a, w)...)
		if a.AccountID == m.selected {
			end = len(lines)
		}
	}
	first := max(0, min(start, end-h))
	return strings.Join(lines[first:min(len(lines), first+h)], "\n")
}

// accountLines draws one account: its name and badge, a line per gauge, the
// resets that belong to no gauge, and the error.
func (m Model) accountLines(a view.Account, w int) []string {
	name := trunc(a.AccountID, w-6-lipgloss.Width(a.Badge))
	head := "  " + bold(m.theme.Text, name)
	if a.AccountID == m.selected {
		head = bold(m.theme.Accent, "▌ "+name)
	}
	if a.Plan != "" {
		head += "  " + fg(m.theme.Dim, a.Plan)
	}
	lines, inner := []string{spread(head, m.toned(a.Tone, a.Badge)+" ", w)}, max(10, w-5)
	for _, g := range a.Gauges {
		lines = append(lines, "    "+m.gaugeLine(g, inner))
	}
	var others []string
	for _, r := range a.Resets {
		if slices.ContainsFunc(a.Gauges, func(g view.Gauge) bool { return g.Label == r.Title }) {
			continue
		}
		if r.Urgent {
			others = append(others, m.toned(view.ToneWarn, r.Label+" ↻ "+r.In))
		} else {
			others = append(others, fg(m.theme.Subtext, r.Label)+fg(m.theme.Dim, " ↻ "+r.In))
		}
	}
	if len(others) > 0 {
		lines = append(lines, "    "+trunc(strings.Join(others, fg(m.theme.Dim, "  ·  ")), inner))
	}
	if a.Error != "" {
		for line := range strings.SplitSeq(ansi.Wrap(a.Error, inner, " "), "\n") {
			lines = append(lines, "    "+fg(m.theme.Subtext, line))
		}
	}
	return lines
}

// gaugeLine is "Usage 5h ━━━━━ 62% left ↻ 1h 58m", in columns.
func (m Model) gaugeLine(g view.Gauge, w int) string {
	const captionWidth, resetWidth = 10, 10
	labelWidth := min(24, w/3)
	line := pad(fg(m.theme.Text, trunc(g.Label, labelWidth)), labelWidth) + " "
	if bar := w - labelWidth - captionWidth - resetWidth - 3; bar >= 4 {
		n := int(math.Round(g.Percent / 100 * float64(bar)))
		line += m.toned(g.Tone, strings.Repeat("━", n)) + fg(m.theme.Surface1, strings.Repeat("━", bar-n)) + " "
	}
	line += pad(m.toned(g.Tone, g.Caption), captionWidth)
	if g.ResetIn != "" {
		line += " " + fg(m.theme.Dim, "↻ "+g.ResetIn)
	}
	return line
}

func pad(s string, w int) string { return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s))) }

func trunc(s string, w int) string { return ansi.Truncate(s, max(1, w), "…") }

// spread places left and right at the edges of width w.
func spread(left, right string, w int) string {
	room := w - lipgloss.Width(right)
	if lipgloss.Width(left) >= room {
		left = trunc(left, room-1)
	}
	return pad(left, room) + right
}

// paint fills the screen with the theme's background, on truecolor terminals.
// Every reset would bring back the terminal's own, so it is set again after each.
func paint(base string, width int, s string) string {
	var r, g, b uint8
	if _, err := fmt.Sscanf(base, "#%02x%02x%02x", &r, &g, &b); err != nil || lipgloss.ColorProfile() != termenv.TrueColor {
		return s
	}
	bg := fmt.Sprintf("\x1b[48;2;%d;%d;%dm", r, g, b)
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = bg + strings.ReplaceAll(pad(line, width), "\x1b[0m", "\x1b[0m"+bg) + "\x1b[0m"
	}
	return strings.Join(lines, "\n")
}
