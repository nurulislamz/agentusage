// Package tui is the terminal dashboard.
package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/view"
)

// Model is the Bubble Tea model of the dashboard.
type Model struct {
	read           func() (config.Config, []core.UsageSnapshot)
	poll           func(string)
	reauth         func(string) tea.Cmd
	cfg            config.Config
	all, accounts  []view.Account
	providerFilter string
	selected       string
	btnIdx         int
	confirm        string
	showHidden     bool
	filter         string
	filtering      bool
	polling        int
	toast          string
	toastUntil     time.Time
	width, height  int
}

type (
	tickMsg       struct{}
	polledMsg     struct{}
	ReauthDoneMsg struct { // ReauthDoneMsg reports an interactive sign-in result.
		AccountID string
		Err       error
	}
	providerTab struct {
		id, name, short, code string
		count                 int
		dot                   string
		dotStyle              lipgloss.Style
	}
	accountBlock struct {
		providerID, providerName string
		account                  view.Account
		lines                    []string
		actionLines              []string // rendered full-width beneath columns when selected
	}
)

var (
	dimStyle       = lipgloss.NewStyle().Faint(true)
	boldStyle      = lipgloss.NewStyle().Bold(true)
	accentStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	borderStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	btnOnStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true).Reverse(true)
	dangerStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	dangerBtnStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true).Reverse(true)
	authBadgeStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("5")).Bold(true)
	errStyles      = map[view.Tone]lipgloss.Style{
		view.ToneWarn: lipgloss.NewStyle().Foreground(lipgloss.Color("3")),
		view.ToneCrit: lipgloss.NewStyle().Foreground(lipgloss.Color("1")),
	}
	toneStyles = map[view.Tone]lipgloss.Style{
		view.ToneOK:   lipgloss.NewStyle().Foreground(lipgloss.Color("2")).Bold(true),
		view.ToneWarn: lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true),
		view.ToneCrit: lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true),
		view.ToneDim:  lipgloss.NewStyle().Foreground(lipgloss.Color("8")),
	}
	shortNames = map[string][2]string{
		"antigravity":  {"AGY", "AGY"},
		"claude_code":  {"Claude", "CC"},
		"codex":        {"Codex", "CDX"},
		"cursor":       {"Cursor", "CUR"},
		"command_code": {"CmdCode", "CMD"},
	}
)

// New returns the dashboard.
func New(cfg config.Config, read func() (config.Config, []core.UsageSnapshot), poll func(string), reauth func(string) tea.Cmd) Model {
	m := Model{read: read, poll: poll, reauth: reauth, cfg: cfg}
	m.reload()
	return m
}

func (m Model) Init() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *Model) reload() {
	mode := m.cfg.Dashboard.UsageMode
	cfg, snaps := m.read()
	cfg.Dashboard.UsageMode = mode
	m.cfg = cfg
	m.all = slices.DeleteFunc(view.AllAccounts(cfg, snaps), func(a view.Account) bool {
		return !m.showHidden && cfg.Hidden(a.AccountID)
	})
	if m.providerFilter != "" && !slices.ContainsFunc(m.all, func(a view.Account) bool { return a.ProviderID == m.providerFilter }) {
		m.providerFilter = ""
	}
	m.refilter()
}

func (m *Model) refilter() {
	base := m.all
	if m.providerFilter != "" {
		base = slices.DeleteFunc(slices.Clone(m.all), func(a view.Account) bool { return a.ProviderID != m.providerFilter })
	}
	m.accounts = view.Filter(base, m.filter)
	m.move(0)
}

func (m Model) tabs() []providerTab {
	var out []providerTab
	for _, a := range m.all {
		if i := slices.IndexFunc(out, func(t providerTab) bool { return t.id == a.ProviderID }); i >= 0 {
			out[i].count++
			continue
		}
		sn := shortNames[a.ProviderID]
		name := cleanProvider(a.ProviderName)
		short, code := cmp.Or(sn[0], name), cmp.Or(sn[1], strings.ToUpper(trunc(name, 3)))
		dot, ds := groupDot(m.providerAccounts(a.ProviderID))
		out = append(out, providerTab{id: a.ProviderID, name: name, short: short, code: code, count: 1, dot: dot, dotStyle: ds})
	}
	return out
}

func (m Model) providerAccounts(id string) (out []view.Account) {
	for _, a := range m.all {
		if a.ProviderID == id {
			out = append(out, a)
		}
	}
	return out
}

func (m Model) providerCount(id string) (n int) {
	for _, a := range m.all {
		if a.ProviderID == id {
			n++
		}
	}
	return n
}

func (m *Model) move(delta int) {
	prev, i := m.selected, slices.IndexFunc(m.accounts, func(a view.Account) bool { return a.AccountID == m.selected })
	if m.selected = ""; len(m.accounts) > 0 {
		m.selected = m.accounts[min(max(max(i, 0)+delta, 0), len(m.accounts)-1)].AccountID
	}
	if m.selected != prev {
		m.btnIdx, m.confirm = 0, ""
	}
	if a, ok := m.selectedAcct(); ok {
		m.btnIdx = min(max(m.btnIdx, 0), len(m.buttons(a))-1)
	}
}

func (m Model) selectedAcct() (view.Account, bool) {
	if i := slices.IndexFunc(m.accounts, func(a view.Account) bool { return a.AccountID == m.selected }); i >= 0 {
		return m.accounts[i], true
	}
	return view.Account{}, false
}

func (m Model) buttons(a view.Account) []string {
	if m.confirm == a.AccountID {
		return []string{"confirm", "cancel"}
	}
	btns := []string{"refresh"}
	if _, ok := providers.Get(a.ProviderID); ok {
		btns = append(btns, "re-auth")
	}
	vis := "hide"
	if m.cfg.Hidden(a.AccountID) {
		vis = "show"
	}
	return append(btns, vis, "delete")
}

func (m Model) btnLabel(act string, compact bool) string {
	if m.confirm != "" && act == "confirm" {
		return "delete"
	}
	if compact {
		if short := map[string]string{"re-auth": "auth", "delete": "del"}[act]; short != "" {
			return short
		}
	}
	return act
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tickMsg:
		m.reload()
		return m, m.Init()
	case polledMsg:
		m.polling--
		m.reload()
	case ReauthDoneMsg:
		if msg.Err != nil {
			m.flash("re-auth failed for " + msg.AccountID + ": " + msg.Err.Error())
			return m, nil
		}
		m.flash("re-auth done for " + msg.AccountID + "; refreshing…")
		return m, m.startPoll(msg.AccountID)
	case tea.MouseMsg:
		return m.updateMouse(msg)
	case tea.KeyMsg:
		if m.filtering {
			return m.updateFilter(msg)
		}
		return m.updateKey(msg)
	}
	return m, nil
}

func (m Model) frame() (mg string, boxW int) {
	if m.width < 52 {
		return "", m.width
	}
	boxW = min(m.width-4, 100)
	return strings.Repeat(" ", max(0, (m.width-boxW)/2)), boxW
}

func (m Model) tabLabel(t providerTab, tier int) string {
	switch tier {
	case 0:
		return fmt.Sprintf("%s (%d)", t.name, t.count)
	case 1:
		return fmt.Sprintf("%s %d", t.short, t.count)
	default:
		return fmt.Sprintf("%s %d", t.code, t.count)
	}
}

func (m Model) tabAllLabel(tier int) string {
	if tier == 0 {
		return fmt.Sprintf("All (%d)", len(m.all))
	}
	return fmt.Sprintf("All %d", len(m.all))
}

func (m Model) tabTier(boxW int, tabs []providerTab) int {
	for tier := range 3 {
		_, _, fits := m.buildTabBar(boxW, tabs, tier)
		if fits {
			return tier
		}
	}
	return 2
}

func (m Model) buildTabBar(boxW int, tabs []providerTab, tier int) (string, [][2]string, bool) {
	sep := "   "
	if tier == 1 {
		sep = "  "
	} else if tier == 2 {
		sep = " "
	}
	render := func(key, dot string, ds lipgloss.Style, label string, active bool) string {
		prefix := ""
		if key != "" && tier < 2 {
			prefix = dimStyle.Render(key + " ")
		}
		if dot != "" && tier == 0 {
			prefix += ds.Render(dot) + " "
		}
		if active {
			return prefix + btnOnStyle.Render(" "+label+" ")
		}
		return prefix + " " + dimStyle.Render(label) + " "
	}
	var parts []string
	var targets [][2]string
	allLbl := m.tabAllLabel(tier)
	parts = append(parts, render("0", "", dimStyle, allLbl, m.providerFilter == ""))
	targets = append(targets, [2]string{allLbl, ""})
	for i, t := range tabs {
		key := ""
		if i < 9 {
			key = fmt.Sprintf("%d", i+1)
		}
		lbl := m.tabLabel(t, tier)
		parts = append(parts, render(key, t.dot, t.dotStyle, lbl, m.providerFilter == t.id))
		targets = append(targets, [2]string{lbl, t.id})
	}
	joined := strings.Join(parts, sep)
	if lipgloss.Width(joined) <= boxW {
		return joined, targets, true
	}
	// If even the compact tier overflows (many providers), emit an explicit +N cue.
	used, kept := lipgloss.Width(parts[0]), parts[:1]
	for i := 1; i < len(parts); i++ {
		rem := len(parts) - i - 1
		more := ""
		if rem > 0 {
			more = fmt.Sprintf(" +%d", rem)
		}
		if used+len(sep)+lipgloss.Width(parts[i])+len(more) <= boxW {
			kept = append(kept, parts[i])
			used += len(sep) + lipgloss.Width(parts[i])
		} else {
			kept = append(kept, dimStyle.Render(fmt.Sprintf("+%d", len(parts)-i)))
			break
		}
	}
	return strings.Join(kept, sep), targets, false
}

func (m Model) updateMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Action != tea.MouseActionPress || m.filtering {
		return m, nil
	}
	if d := map[tea.MouseButton]int{tea.MouseButtonWheelUp: -1, tea.MouseButtonWheelDown: 1}[msg.Button]; d != 0 {
		m.move(d)
		return m, nil
	}
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	if msg.Button != tea.MouseButtonLeft || msg.Y < 0 || msg.Y >= len(lines)-2 {
		return m, nil
	}
	mg, boxW := m.frame()
	tabs := m.tabs()
	if len(tabs) > 1 && msg.Y == 2 {
		line := lines[2]
		_, targets, _ := m.buildTabBar(boxW, tabs, m.tabTier(boxW, tabs))
		for _, tg := range targets {
			if x := strings.Index(line, tg[0]); x >= 0 && msg.X >= x && msg.X < x+lipgloss.Width(tg[0]) {
				m.providerFilter = tg[1]
				m.refilter()
				return m, nil
			}
		}
		return m, nil
	}
	if msg.Y < 3 {
		return m, nil
	}
	line, ok := strings.CutPrefix(lines[msg.Y], mg+"│ ")
	if !ok {
		return m, nil
	}
	off, compact := len(mg)+2, boxW < 52
	if a, has := m.selectedAcct(); has && strings.Contains(line, "[") {
		for _, act := range m.buttons(a) {
			tok := "[" + m.btnLabel(act, compact) + "]"
			if x := strings.Index(line, tok); x >= 0 && msg.X >= x+off && msg.X < x+off+len(tok) {
				return m.run(act, a.AccountID)
			}
		}
	}
	if trimmed := strings.TrimPrefix(strings.TrimPrefix(line, "▸ "), "  "); trimmed != "" && !strings.HasPrefix(line, "    ") {
		if f := strings.Fields(trimmed); len(f) > 0 {
			tok := f[0]
			for _, a := range m.accounts {
				disp := displayID(a, m.providerCount(a.ProviderID) > 1)
				if a.AccountID == tok || disp == tok || strings.HasSuffix(tok, "…") && (strings.HasPrefix(a.AccountID, strings.TrimSuffix(tok, "…")) || strings.HasPrefix(disp, strings.TrimSuffix(tok, "…"))) {
					m.selected, m.btnIdx, m.confirm = a.AccountID, 0, ""
					break
				}
			}
		}
	}
	return m, nil
}

func (m Model) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key == "ctrl+c" || key == "q" {
		return m, tea.Quit
	}
	if m.confirm != "" && (key == "y" || key == "n" || key == "esc") {
		return m.run(map[bool]string{true: "confirm", false: "cancel"}[key == "y"], m.confirm)
	}
	if key == "0" && m.providerFilter != "" {
		m.providerFilter = ""
		m.refilter()
		return m, nil
	}
	if len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
		if tabs := m.tabs(); int(key[0]-'1') < len(tabs) {
			id := tabs[key[0]-'1'].id
			if m.providerFilter == id {
				m.providerFilter = ""
			} else {
				m.providerFilter = id
			}
			m.refilter()
			return m, nil
		}
	}
	a, has := m.selectedAcct()
	if act := map[string]string{"r": "refresh", "a": "re-auth", "d": "delete"}[key]; has && act != "" {
		return m.run(act, a.AccountID)
	}
	switch key {
	case "j", "down":
		m.move(1)
	case "k", "up":
		m.move(-1)
	case "g", "home":
		m.move(-len(m.accounts))
	case "G", "end":
		m.move(len(m.accounts))
	case "tab", "right", "l", "shift+tab", "left", "h":
		if has {
			n := len(m.buttons(a))
			m.btnIdx = (m.btnIdx + map[bool]int{true: -1, false: 1}[key == "shift+tab" || key == "left" || key == "h"] + n) % n
		}
	case "enter":
		if has {
			return m.run(m.buttons(a)[m.btnIdx], a.AccountID)
		}
	case "R":
		return m.run("refresh", "")
	case "s":
		if has {
			return m.run(map[bool]string{true: "show", false: "hide"}[m.cfg.Hidden(a.AccountID)], a.AccountID)
		}
	case "H":
		m.showHidden = !m.showHidden
		m.reload()
		m.flash(map[bool]string{true: "showing hidden accounts", false: "hiding hidden accounts"}[m.showHidden])
	case "u":
		m.cfg.Dashboard.UsageMode = map[bool]string{true: config.UsageModeRemaining, false: config.UsageModeUsed}[m.cfg.Dashboard.UsageMode == config.UsageModeUsed]
		m.save("showing "+m.cfg.Dashboard.UsageMode+" quota", func(c *config.Config) { c.Dashboard.UsageMode = m.cfg.Dashboard.UsageMode })
	case "/":
		m.confirm, m.filtering = "", true
	case "esc":
		m.filter, m.providerFilter = "", ""
		m.refilter()
	}
	return m, nil
}

func (m Model) run(act, id string) (tea.Model, tea.Cmd) {
	switch act {
	case "refresh":
		m.flash("refreshing " + cmp.Or(id, "all accounts") + "…")
		return m, m.startPoll(id)
	case "re-auth":
		if a, ok := m.selectedAcct(); ok && m.reauth != nil {
			if _, known := providers.Get(a.ProviderID); known {
				return m, m.reauth(id)
			}
		}
		m.flash("re-auth unavailable for " + id)
	case "hide", "show":
		if m.save(act+" "+id, func(c *config.Config) { c.SetAccountVisibility(id, act == "show") }) && act == "show" {
			return m, m.startPoll(id)
		}
	case "delete":
		m.confirm, m.btnIdx = id, 1
	case "confirm":
		m.confirm, m.btnIdx = "", 0
		if m.save("deleted "+id+" (local files kept)", func(c *config.Config) { c.RemoveAccount(id) }) {
			_ = config.DeleteOAuthToken(id)
		}
	case "cancel":
		m.confirm, m.btnIdx = "", 0
	}
	return m, nil
}

func (m *Model) save(ok string, fn func(*config.Config)) bool {
	err := config.Modify(fn)
	if err != nil {
		m.flash(ok + " (not saved: " + err.Error() + ")")
	} else {
		m.flash(ok)
	}
	m.reload()
	return err == nil
}

func (m *Model) startPoll(id string) tea.Cmd {
	m.polling++
	return func() tea.Msg { m.poll(id); return polledMsg{} }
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
	m.refilter()
	return m, nil
}

func (m *Model) flash(text string) { m.toast, m.toastUntil = text, time.Now().Add(4*time.Second) }

func badgeFor(a view.Account) (label string, st lipgloss.Style, sev string) {
	if a.Status == core.StatusAuth {
		return "◇ SIGN IN", authBadgeStyle, "auth"
	}
	if a.Status == core.StatusLimited || strings.Contains(a.Badge, "LIMIT") {
		return "● " + a.Badge, toneStyles[view.ToneCrit], "limit"
	}
	crit := a.Tone == view.ToneCrit || slices.ContainsFunc(a.Gauges, func(g view.Gauge) bool { return g.Tone == view.ToneCrit })
	if a.Badge == "LOW" && crit {
		return "● CRIT", toneStyles[view.ToneCrit], "crit"
	}
	dot := "● "
	if a.Tone == view.ToneDim {
		dot = "○ "
	}
	if a.Tone == view.ToneCrit {
		sev = "crit"
	} else if a.Tone == view.ToneWarn {
		sev = "low"
	}
	return dot + a.Badge, toneStyles[a.Tone], sev
}

func groupDot(items []view.Account) (string, lipgloss.Style) {
	hasAuth, hasCrit, hasLow := false, false, false
	for _, a := range items {
		switch _, _, sev := badgeFor(a); sev {
		case "auth":
			hasAuth = true
		case "crit", "limit":
			hasCrit = true
		case "low":
			hasLow = true
		}
	}
	switch {
	case hasCrit:
		return "●", toneStyles[view.ToneCrit]
	case hasAuth:
		return "◇", authBadgeStyle
	case hasLow:
		return "●", toneStyles[view.ToneWarn]
	default:
		return "●", toneStyles[view.ToneOK]
	}
}

func groupStatus(items []view.Account) (string, lipgloss.Style) {
	hasAuth, hasCrit, hasLow := false, false, false
	for _, a := range items {
		switch _, _, sev := badgeFor(a); sev {
		case "auth":
			hasAuth = true
		case "crit", "limit":
			hasCrit = true
		case "low":
			hasLow = true
		}
	}
	switch {
	case hasCrit, hasAuth:
		return "ATTENTION", toneStyles[view.ToneCrit]
	case hasLow:
		return "WARNING", toneStyles[view.ToneWarn]
	default:
		return "ALL OK", toneStyles[view.ToneOK]
	}
}

func shortAgo(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	age := max(0, time.Since(t))
	switch {
	case age >= 24*time.Hour:
		return fmt.Sprintf("%dd ago", int(age.Hours())/24)
	case age >= time.Hour:
		return fmt.Sprintf("%dh ago", int(age.Hours()))
	case age >= time.Minute:
		return fmt.Sprintf("%dm ago", int(age.Minutes()))
	default:
		return fmt.Sprintf("%ds ago", int(age.Seconds()))
	}
}

func (m Model) View() string {
	if m.width == 0 || m.height == 0 {
		return ""
	}
	mg, boxW := m.frame()
	tabs := m.tabs()
	showTabs := len(tabs) > 1
	topRows := 2 // header + blank
	if showTabs {
		topRows = 4 // header + blank + tab bar + blank
	}
	h := max(1, m.height-topRows-2) // blank + footer
	body, above, below := m.body(mg, boxW, h)
	for len(body) < h {
		body = append(body, "")
	}
	out := []string{trunc(m.header(mg, boxW, above, below), m.width)}
	if showTabs {
		bar, _, _ := m.buildTabBar(boxW, tabs, m.tabTier(boxW, tabs))
		out = append(out, "", mg+trunc(bar, boxW))
	}
	out = append(out, "")
	out = append(out, body[:min(len(body), h)]...)
	out = append(out, "", m.footer(mg, boxW))
	if len(out) > m.height {
		out = out[:m.height]
	}
	return strings.Join(out, "\n")
}

func (m Model) header(mg string, boxW, above, below int) string {
	sep := dimStyle.Render(" · ")
	mode := map[bool]string{true: "used", false: "left"}[m.cfg.Dashboard.UsageMode == config.UsageModeUsed]
	if len(m.accounts) == 0 && m.filter == "" && m.providerFilter == "" {
		return mg + trunc(boldStyle.Render("agentUsage")+sep+dimStyle.Render("no accounts"), boxW)
	}
	nAuth, nLimit, nCrit, nLow := 0, 0, 0, 0
	for _, a := range m.accounts {
		switch _, _, sev := badgeFor(a); sev {
		case "auth":
			nAuth++
		case "limit":
			nLimit++
		case "crit":
			nCrit++
		case "low":
			nLow++
		}
	}
	buildLeft := func(verbose, withStats bool) string {
		s := boldStyle.Render("agentUsage")
		cnt := fmt.Sprintf("%d", len(m.accounts))
		if m.filter != "" || len(m.accounts) != len(m.all) {
			cnt = fmt.Sprintf("%d/%d", len(m.accounts), len(m.all))
		} else if verbose {
			if len(m.accounts) == 1 {
				cnt = "1 account"
			} else {
				cnt += " accounts"
			}
		}
		s += sep + dimStyle.Render(cnt)
		if m.filter != "" && verbose {
			s += sep + accentStyle.Render("filtered")
		}
		s += sep + boldStyle.Render(mode)
		if withStats {
			if nAuth > 0 {
				s += sep + authBadgeStyle.Render(fmt.Sprintf("%d auth", nAuth))
			}
			if nLimit > 0 {
				s += sep + toneStyles[view.ToneCrit].Render(fmt.Sprintf("%d limit", nLimit))
			}
			if nCrit > 0 {
				s += sep + toneStyles[view.ToneCrit].Render(fmt.Sprintf("%d crit", nCrit))
			}
			if nLow > 0 {
				s += sep + toneStyles[view.ToneWarn].Render(fmt.Sprintf("%d low", nLow))
			}
		}
		if m.polling > 0 {
			s += sep + toneStyles[view.ToneWarn].Render("refreshing…")
		}
		return s
	}
	buildRight := func(withUpdated, withAgo bool) string {
		var parts, arrows []string
		if above > 0 {
			arrows = append(arrows, fmt.Sprintf("↑%d", above))
		}
		if below > 0 {
			arrows = append(arrows, fmt.Sprintf("↓%d", below))
		}
		if len(arrows) > 0 {
			parts = append(parts, accentStyle.Render(strings.Join(arrows, " ")))
		}
		if withAgo && len(m.all) > 0 {
			if ago := shortAgo(slices.MaxFunc(m.all, func(a, b view.Account) int { return a.UpdatedAt.Compare(b.UpdatedAt) }).UpdatedAt); ago != "" {
				if withUpdated {
					parts = append(parts, dimStyle.Render("updated "+ago))
				} else {
					parts = append(parts, dimStyle.Render(ago))
				}
			}
		}
		return strings.Join(parts, sep)
	}
	for _, c := range [][2]string{
		{buildLeft(true, true), buildRight(true, true)},
		{buildLeft(false, true), buildRight(true, true)},
		{buildLeft(false, true), buildRight(false, true)},
		{buildLeft(false, false), buildRight(false, true)},
	} {
		if c[1] != "" && lipgloss.Width(c[0])+2+lipgloss.Width(c[1]) <= boxW {
			return mg + spread(c[0], c[1], boxW)
		}
	}
	return mg + trunc(buildLeft(false, false), boxW)
}

func (m Model) footer(mg string, boxW int) string {
	joinKeys := func(items [][2]string) string {
		parts := make([]string, len(items))
		for i, k := range items {
			if k[1] == "" {
				parts[i] = k[0]
			} else {
				parts[i] = k[0] + " " + dimStyle.Render(k[1])
			}
		}
		return strings.Join(parts, dimStyle.Render(" · "))
	}
	switch {
	case m.filtering:
		return mg + trunc(accentStyle.Render("/")+m.filter+accentStyle.Render("_")+"   "+joinKeys([][2]string{{"enter", "done"}, {"esc", "clear"}}), boxW)
	case m.confirm != "":
		return mg + trunc(joinKeys([][2]string{{"h/l", "choose"}, {"enter", "select"}, {"y", "delete"}, {"esc", "cancel"}}), boxW)
	case time.Now().Before(m.toastUntil):
		return mg + trunc(accentStyle.Render(m.toast), boxW)
	case len(m.accounts) == 0 && m.filter == "":
		return mg + trunc(joinKeys([][2]string{{"R", "refresh"}, {"H", "hidden"}, {"q", "quit"}}), boxW)
	}
	sets := [][][2]string{
		{{"hjkl", ""}, {"enter", ""}, {"0-9", "tab"}, {"r", "refresh"}, {"a", "auth"}, {"s", "hide"}, {"d", "del"}, {"H", "hidden"}, {"u", "mode"}, {"/", "filter"}, {"q", "quit"}},
		{{"hjkl", ""}, {"enter", ""}, {"r", "refresh"}, {"a", "auth"}, {"s", "hide"}, {"d", "del"}, {"H", ""}, {"u", ""}, {"/", ""}, {"q", ""}},
		{{"hjkl", ""}, {"enter", ""}, {"r", ""}, {"a", ""}, {"s", ""}, {"d", ""}, {"H", ""}, {"u", ""}, {"/", ""}, {"q", ""}},
		{{"hjkl", ""}, {"ent", ""}, {"r", ""}, {"a", ""}, {"s", ""}, {"d", ""}, {"u", ""}, {"/", ""}, {"q", ""}},
	}
	bar := ""
	for _, s := range sets {
		if bar = joinKeys(s); lipgloss.Width(bar) <= boxW {
			break
		}
	}
	if m.filter != "" {
		f := accentStyle.Render("filter: " + m.filter)
		if lipgloss.Width(bar)+2+lipgloss.Width(f) <= boxW {
			return mg + spread(bar, f, boxW)
		}
		return mg + trunc(f, boxW)
	}
	if lipgloss.Width(bar) <= boxW {
		return mg + strings.Repeat(" ", max(0, (boxW-lipgloss.Width(bar))/2)) + bar
	}
	return mg + trunc(bar, boxW)
}

func (m Model) body(mg string, boxW, h int) (out []string, above, below int) {
	inW := max(8, boxW-4)
	if len(m.accounts) == 0 {
		msg, hint := "No accounts to show", "Sign in to Claude Code, Codex, Cursor or Antigravity first."
		if m.filter != "" {
			msg, hint = "No accounts match “"+m.filter+"”", "Press esc to clear the filter."
		}
		bdr := borderStyle
		edge := func(s string) string { return mg + bdr.Render("│") + " " + pad(trunc(s, inW), inW) + " " + bdr.Render("│") }
		blank := mg + bdr.Render("│") + strings.Repeat(" ", max(0, boxW-2)) + bdr.Render("│")
		return []string{
			mg + bdr.Render("╭"+strings.Repeat("─", max(0, boxW-2))+"╮"),
			blank,
			edge(boldStyle.Render(msg)),
			edge(dimStyle.Render(hint)),
			blank,
			mg + bdr.Render("╰"+strings.Repeat("─", max(0, boxW-2))+"╯"),
		}, 0, 0
	}

	// Table layout above 88 cols (100+ terminals); stacked layout at 80/48/40 cols so nothing truncates.
	wide := boxW >= 88
	compact := boxW < 52
	acctCol, statCol, updCol := 0, 10, 7
	if wide {
		acctCol = 18
		for _, a := range m.accounts {
			disp := displayID(a, m.providerCount(a.ProviderID) > 1)
			w := lipgloss.Width(disp) + 2
			if a.Plan != "" {
				w += 2 + lipgloss.Width(a.Plan)
			}
			acctCol = max(acctCol, w)
		}
		acctCol = min(acctCol, 26)
	}
	quotaCol := inW
	if wide {
		quotaCol = max(24, inW-acctCol-statCol-updCol-6)
	}
	labelCol := 0
	for _, a := range m.accounts {
		for _, g := range a.Gauges {
			labelCol = max(labelCol, lipgloss.Width(g.ShortLabel()))
		}
		for _, r := range a.Resets {
			if !slices.ContainsFunc(a.Gauges, func(g view.Gauge) bool { return g.Label == r.Title }) {
				labelCol = max(labelCol, lipgloss.Width(r.Label))
			}
		}
	}
	if wide {
		labelCol = min(labelCol, max(10, quotaCol-18))
	} else if compact {
		labelCol = min(labelCol, max(14, inW-18))
	} else {
		labelCol = min(labelCol, max(8, inW-24))
	}

	blocks := make([]accountBlock, len(m.accounts))
	selIdx := 0
	for i, a := range m.accounts {
		if a.AccountID == m.selected {
			selIdx = i
		}
		sel := a.AccountID == m.selected
		var lines, actions []string
		if wide {
			lines = m.tableLines(a, acctCol, statCol, quotaCol, updCol, labelCol, m.providerCount(a.ProviderID) > 1)
			if sel {
				actions = m.actionLines(a, inW, false)
			}
		} else {
			lines = m.stackedLines(a, labelCol, inW, compact, m.providerCount(a.ProviderID) > 1)
			if sel {
				actions = m.actionLines(a, inW, compact)
			}
		}
		blocks[i] = accountBlock{providerID: a.ProviderID, providerName: a.ProviderName, account: a, lines: lines, actionLines: actions}
	}

	blockHeight := func(b accountBlock) int {
		n := len(b.lines)
		if len(b.actionLines) > 0 {
			n += 1 + len(b.actionLines) // blank line above action bar
		}
		return n
	}
	measure := func(lo, hi int) int {
		if lo > hi {
			return 0
		}
		rows := 0
		for i := lo; i <= hi; i++ {
			if i == lo || blocks[i].providerID != blocks[i-1].providerID {
				if i > lo {
					rows++ // blank gap between provider sections
				}
				rows += 2 // outside provider heading + top card border
				if wide && i == lo {
					rows++ // subtle column header row (no extra divider rule)
				}
			} else {
				rows++ // divider between accounts
			}
			rows += blockHeight(blocks[i])
			if i == hi || blocks[i].providerID != blocks[i+1].providerID {
				rows++ // bottom border
			}
		}
		return rows
	}

	lo, hi := selIdx, selIdx
	for {
		expanded := false
		if hi+1 < len(blocks) && measure(lo, hi+1) <= h {
			hi++
			expanded = true
		}
		if lo-1 >= 0 && measure(lo-1, hi) <= h {
			lo--
			expanded = true
		}
		if !expanded {
			break
		}
	}

	for i := lo; i <= hi; {
		pid, pname, j := blocks[i].providerID, blocks[i].providerName, i+1
		active := false
		var provAccts []view.Account
		for j <= hi && blocks[j].providerID == pid {
			j++
		}
		for k := i; k < j; k++ {
			provAccts = append(provAccts, blocks[k].account)
			active = active || blocks[k].account.AccountID == m.selected
		}
		bdr := borderStyle
		if active {
			bdr = accentStyle
		}
		edge := func(s string) string { return mg + bdr.Render("│") + " " + pad(trunc(s, inW), inW) + " " + bdr.Render("│") }
		// Internal dividers stay muted gray even on the active card so tables never look like a neon grid.
		divider := mg + bdr.Render("├") + borderStyle.Render(strings.Repeat("─", max(0, boxW-2))) + bdr.Render("┤")
		blank := mg + bdr.Render("│") + strings.Repeat(" ", max(0, boxW-2)) + bdr.Render("│")

		if len(out) > 0 {
			out = append(out, "")
		}
		// Status dot carries health semantics; provider name stays neutral bold (no brand/status color collision).
		totalProv := m.providerCount(pid)
		noun := "accounts"
		if totalProv == 1 {
			noun = "account"
		}
		dot, dotSt := groupDot(provAccts)
		stLabel, stStyle := groupStatus(provAccts)
		headL := dotSt.Render(dot) + " " + boldStyle.Render(strings.ToUpper(cleanProvider(pname))) + "  " + dimStyle.Render(fmt.Sprintf("%d %s", totalProv, noun))
		out = append(out, mg+spread(headL, stStyle.Render(stLabel), boxW))
		out = append(out, mg+bdr.Render("╭"+strings.Repeat("─", max(0, boxW-2))+"╮"))
		if wide && i == lo {
			hdr := pad(dimStyle.Render("  ACCOUNT"), acctCol) + "  " +
				pad(dimStyle.Render("STATUS"), statCol) + "  " +
				pad(dimStyle.Render("QUOTAS"), quotaCol) + "  " +
				padLeft(dimStyle.Render("UPDATED"), updCol)
			out = append(out, edge(hdr))
		}
		for k := i; k < j; k++ {
			if k > i {
				out = append(out, divider)
			}
			for _, ln := range blocks[k].lines {
				out = append(out, edge(ln))
			}
			if len(blocks[k].actionLines) > 0 {
				out = append(out, blank)
				for _, ln := range blocks[k].actionLines {
					out = append(out, edge(ln))
				}
			}
		}
		out = append(out, mg+bdr.Render("╰"+strings.Repeat("─", max(0, boxW-2))+"╯"))
		i = j
	}
	if len(out) > h {
		out = out[:h]
	}
	return out, lo, len(blocks) - 1 - hi
}

func (m Model) tableLines(a view.Account, acctCol, statCol, quotaCol, updCol, labelCol int, shortName bool) []string {
	sel, hidden := a.AccountID == m.selected, m.cfg.Hidden(a.AccountID)
	badgeText, badgeSt, _ := badgeFor(a)
	name := renderAccountName(a, sel, shortName, acctCol, true)
	col2 := []string{badgeSt.Render(badgeText)}
	if hidden {
		col2 = append(col2, dimStyle.Render("hidden"))
	}
	col3 := m.quotaLines(a, labelCol, quotaCol, false)
	upd := dimStyle.Render("—")
	if ago := shortAgo(a.UpdatedAt); ago != "" {
		upd = dimStyle.Render(ago)
	}
	n := max(1, len(col2), len(col3))
	lines := make([]string, n)
	for r := range n {
		c1, c2, c3, c4 := "", "", "", ""
		if r == 0 {
			c1, c4 = name, upd
		}
		if r < len(col2) {
			c2 = col2[r]
		}
		if r < len(col3) {
			c3 = col3[r]
		}
		lines[r] = pad(trunc(c1, acctCol), acctCol) + "  " +
			pad(trunc(c2, statCol), statCol) + "  " +
			pad(trunc(c3, quotaCol), quotaCol) + "  " +
			padLeft(c4, updCol)
	}
	return lines
}

func (m Model) stackedLines(a view.Account, labelCol, inW int, compact, shortName bool) []string {
	sel, hidden := a.AccountID == m.selected, m.cfg.Hidden(a.AccountID)
	badgeText, badgeSt, _ := badgeFor(a)
	badge := badgeSt.Render(badgeText)
	if hidden {
		badge += dimStyle.Render(" hidden")
	}
	name := renderAccountName(a, sel, shortName, max(8, inW-lipgloss.Width(badge)-2), !compact)
	lines := []string{spread(name, badge, inW)}
	for _, q := range m.quotaLines(a, labelCol, max(8, inW-2), compact) {
		lines = append(lines, "  "+q)
	}
	return lines
}

func (m Model) quotaLines(a view.Account, labelCol, width int, compact bool) []string {
	var lines []string
	gap := "   "
	if compact {
		gap = "  "
	}
	for _, g := range a.Gauges {
		pct, _, _ := strings.Cut(g.Caption, " ")
		val := fmt.Sprintf("%4s", pct)
		if g.Tone == view.ToneWarn || g.Tone == view.ToneCrit {
			val = toneStyles[g.Tone].Render(val)
		} else {
			val = boldStyle.Render(val)
		}
		ln := pad(trunc(g.ShortLabel(), labelCol), labelCol) + gap + val
		if g.ResetIn != "" {
			rst := "resets " + g.ResetIn
			if compact {
				rst = g.ResetIn
			}
			ln += gap + dimStyle.Render(rst)
		}
		lines = append(lines, ln)
	}
	for _, r := range a.Resets {
		if !slices.ContainsFunc(a.Gauges, func(g view.Gauge) bool { return g.Label == r.Title }) {
			rst := "resets " + r.In
			if compact {
				rst = r.In
			}
			lines = append(lines, pad(trunc(r.Label, labelCol), labelCol)+gap+"    "+gap+dimStyle.Render(rst))
		}
	}
	if a.Error != "" {
		msg := strings.ReplaceAll(a.Error, " to reconnect this box", "")
		msg = strings.ReplaceAll(msg, "this box", "this account")
		if a.Status == core.StatusAuth && !strings.Contains(strings.ToLower(msg), "re-auth") {
			msg = strings.TrimSuffix(msg, ".") + " — press a to re-auth."
		}
		es, ok := errStyles[a.Tone]
		if !ok {
			es = dimStyle
		}
		for ln := range strings.SplitSeq(ansi.Wrap(msg, max(4, width), " "), "\n") {
			lines = append(lines, es.Render(ln))
		}
	}
	if len(lines) == 0 {
		lines = append(lines, dimStyle.Render("—"))
	}
	return lines
}

// actionLines renders the confirmation prompt and action buttons across the
// full card width so safety copy never truncates and buttons stay on one row.
func (m Model) actionLines(a view.Account, width int, compact bool) []string {
	var lines []string
	if m.confirm == a.AccountID {
		lines = append(lines, "  "+trunc(toneStyles[view.ToneWarn].Render("Delete "+a.AccountID+"?")+dimStyle.Render(" (local files kept)"), max(4, width-2)))
	}
	var btns []string
	for bi, act := range m.buttons(a) {
		tok := "[" + m.btnLabel(act, compact) + "]"
		switch {
		case bi == m.btnIdx && act == "confirm":
			btns = append(btns, dangerBtnStyle.Render(tok))
		case bi == m.btnIdx:
			btns = append(btns, btnOnStyle.Render(tok))
		case act == "delete" || act == "confirm":
			btns = append(btns, dangerStyle.Render(tok))
		default:
			btns = append(btns, tok)
		}
	}
	sep := "  "
	if compact {
		sep = " "
	}
	return append(lines, wrapLine(btns, max(4, width-2), sep, "  ")...)
}

func displayID(a view.Account, short bool) string {
	if !short {
		return a.AccountID
	}
	prefixes := []string{a.ProviderID + "-", strings.ReplaceAll(a.ProviderID, "_", "-") + "-"}
	if a.ProviderID == "antigravity" {
		prefixes = append(prefixes, "agy-")
	}
	for _, p := range prefixes {
		if rest, ok := strings.CutPrefix(a.AccountID, p); ok && rest != "" {
			return rest
		}
	}
	return a.AccountID
}

func renderAccountName(a view.Account, sel, short bool, maxW int, withPlan bool) string {
	marker := "  "
	if sel {
		marker = accentStyle.Render("▸ ")
	}
	plan := ""
	if withPlan && a.Plan != "" {
		plan = "  " + dimStyle.Render(a.Plan)
	}
	avail := max(4, maxW-2-lipgloss.Width(plan))
	if lipgloss.Width(displayID(a, short)) > avail && plan != "" {
		plan = ""
		avail = max(4, maxW-2)
	}
	name := trunc(displayID(a, short), avail)
	if sel {
		return marker + boldStyle.Render(name) + plan
	}
	return marker + name + plan
}

func cleanProvider(name string) string {
	return strings.TrimSuffix(strings.TrimSuffix(name, " CLI"), " IDE")
}

func wrapLine(items []string, width int, sep, indent string) (out []string) {
	cur := ""
	for _, it := range items {
		if it = trunc(it, width); cur == "" {
			cur = it
		} else if lipgloss.Width(cur)+len(sep)+lipgloss.Width(it) <= width {
			cur += sep + it
		} else {
			out, cur = append(out, indent+cur), it
		}
	}
	return append(out, indent+cur)
}

func pad(s string, w int) string     { return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s))) }
func padLeft(s string, w int) string { return strings.Repeat(" ", max(0, w-lipgloss.Width(s))) + s }
func trunc(s string, w int) string   { return ansi.Truncate(s, max(1, w), "…") }
func spread(l, r string, w int) string {
	room := w - lipgloss.Width(r)
	if lipgloss.Width(l) >= room {
		l = trunc(l, room-1)
	}
	return pad(l, room) + r
}
