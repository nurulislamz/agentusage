package tui

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/theme"
	"github.com/nurulislamz/agentusage/internal/view"
)

const narrowWidth = 72 // below this only the detail pane is shown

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

func (m Model) listWidth() int {
	if m.width < narrowWidth {
		return 0
	}
	return max(28, min(40, m.width/3))
}

func (m Model) detailSize() (int, int) {
	lw := m.listWidth()
	if lw == 0 {
		return max(10, m.width-2), m.bodyHeight()
	}
	return max(10, m.width-lw-4), m.bodyHeight()
}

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
		detail := lipgloss.NewStyle().PaddingLeft(1).Render(m.detail.View())
		if lw := m.listWidth(); lw > 0 {
			sep := st.track.Render(strings.Repeat("│\n", m.bodyHeight()-1) + "│")
			body = lipgloss.JoinHorizontal(lipgloss.Top, m.listView(st, lw), " ", sep, detail)
		} else {
			body = detail
		}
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
	keys := [][2]string{{"j/k", "move"}, {"r/R", "refresh"}, {"u", "used/left"}, {"t", "theme"}, {"/", "filter"}, {"i", "details"}, {"q", "quit"}}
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
		lines = append(lines, "  "+st.dim.Render("Waiting for the telemetry daemon…"))
	}
	return strings.Join(lines, "\n")
}

// listView renders the account roster, grouped by provider, scrolled so the
// selection stays visible.
func (m Model) listView(st styles, w int) string {
	var lines []string
	selLine := 0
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
			selLine = len(lines)
		}
		marker, name := "  ", st.text.Render(trunc(a.AccountID, w-6-lipgloss.Width(a.Badge)))
		if active {
			marker, name = st.selected.Render("▌ "), st.selected.Render(trunc(a.AccountID, w-6-lipgloss.Width(a.Badge)))
		}
		lines = append(lines, spread(marker+name, st.toned(a.Tone).Render(a.Badge), w))
		next := ""
		if r := a.NextReset(); r != nil {
			next = resetChip(st, *r)
		}
		sub := spread(st.dim.Render(trunc(a.Summary, w-6-lipgloss.Width(next))), next, w-3)
		if g, ok := a.Tightest(); ok {
			lines = append(lines, "  "+bar(st, g.Percent, g.Tone, w-4))
		}
		lines = append(lines, "  "+sub)
	}
	h := m.bodyHeight()
	start := 0
	if selLine >= h-3 {
		start = min(selLine-h/2, max(0, len(lines)-h))
	}
	end := min(len(lines), start+h)
	return lipgloss.NewStyle().Width(w).Render(strings.Join(lines[start:end], "\n"))
}

// renderAccount draws one account's detail at width w.
func renderAccount(st styles, a view.Account, w int, showInfo bool) string {
	var b []string
	title := st.bold.Render(a.AccountID)
	meta := a.ProviderName
	if a.Plan != "" {
		meta += " · " + a.Plan
	}
	b = append(b, spread(title+"  "+st.dim.Render(trunc(meta, w-lipgloss.Width(a.AccountID)-lipgloss.Width(a.Badge)-6)), st.toned(a.Tone).Render(a.Badge), w))
	if line := resetLine(st, a.Resets); line != "" {
		b = append(b, line)
	}
	if a.Message != "" {
		b = append(b, st.sub.Render(wrap(a.Message, w)))
	}

	if len(a.Gauges) > 0 {
		b = append(b, "", st.heading.Render("QUOTA"))
		for _, g := range a.Gauges {
			right := st.toned(g.Tone).Render(g.Caption)
			if g.ResetIn != "" {
				right += st.dim.Render(" · " + g.ResetIn)
			}
			b = append(b, spread(st.text.Render(g.Label), right, w))
			b = append(b, bar(st, g.Percent, g.Tone, w))
		}
	}

	if t := a.Trend; t != nil && len(t.Points) > 1 {
		b = append(b, "", st.heading.Render(strings.ToUpper(t.Label))+st.dim.Render(" · "+t.Total))
		b = append(b, st.accent.Render(sparkline(t.Points, w)))
	}

	for _, sec := range a.Sections {
		b = append(b, "", st.heading.Render(strings.ToUpper(sec.Title)))
		for _, r := range sec.Rows {
			b = append(b, row(st, r, w))
		}
	}

	if len(a.Info) > 0 {
		if showInfo {
			b = append(b, "", st.heading.Render("DETAILS")+st.dim.Render("  (i to hide)"))
			for _, r := range a.Info {
				label := st.sub.Render(trunc(r.Label, w/3))
				b = append(b, label+" "+st.text.Render(wrapIndent(r.Value, w-lipgloss.Width(label)-1, lipgloss.Width(label)+1)))
			}
		} else {
			b = append(b, "", st.dim.Render(fmt.Sprintf("%d more details · press i", len(a.Info))))
		}
	}
	return strings.Join(b, "\n")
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

// row renders "label ··· [share] value note" on one line.
func row(st styles, r view.Row, w int) string {
	value := st.toned(r.Tone).Render(r.Value)
	if r.Tone == "" {
		value = st.text.Render(r.Value)
	}
	if r.Note != "" {
		value += " " + st.dim.Render(r.Note)
	}
	if r.Share > 0 && w >= 50 {
		value = shareBar(st, r.Share, 8) + " " + value
	}
	label := st.sub.Render(trunc(r.Label, max(8, w-lipgloss.Width(value)-2)))
	return spread(label, value, w)
}

func bar(st styles, pct float64, tone view.Tone, w int) string {
	if w <= 0 {
		return ""
	}
	n := int(math.Round(math.Max(0, math.Min(100, pct)) / 100 * float64(w)))
	return st.toned(tone).Render(strings.Repeat("━", n)) + st.track.Render(strings.Repeat("━", w-n))
}

func shareBar(st styles, share float64, w int) string {
	n := int(math.Round(math.Max(0, math.Min(1, share)) * float64(w)))
	return st.accent.Render(strings.Repeat("■", n)) + st.track.Render(strings.Repeat("■", w-n))
}

var sparkRunes = []rune("▁▂▃▄▅▆▇█")

func sparkline(points []core.TimePoint, w int) string {
	if len(points) > w {
		points = points[len(points)-w:]
	}
	maxV := 0.0
	for _, p := range points {
		maxV = math.Max(maxV, p.Value)
	}
	var b strings.Builder
	for _, p := range points {
		i := 0
		if maxV > 0 {
			i = int(math.Round(p.Value / maxV * float64(len(sparkRunes)-1)))
		}
		b.WriteRune(sparkRunes[i])
	}
	return b.String()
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

func wrapIndent(s string, w, indent int) string {
	return strings.ReplaceAll(wrap(s, w), "\n", "\n"+strings.Repeat(" ", indent))
}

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
