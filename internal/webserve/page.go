package webserve

import (
	"fmt"
	"html/template"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/view"
)

// pageInput is the per-request UI state (cookies and query parameters).
type pageInput struct {
	Filter        string
	Account       string // selected account key or ID
	Dir           string // "next" / "prev" keyboard navigation
	MobileView    string // "roster" or "detail" on narrow screens
	ProviderOrder string // pipe-separated provider IDs
	Toast         string
	Auth          bool
	Now           time.Time
}

// pageModel is everything the "app" template renders.
type pageModel struct {
	Env            Envelope
	Groups         []rosterGroup
	Selected       *view.Account
	Count          int
	Filter         string
	Filtered       bool
	HasData        bool
	UsedMode       bool
	UsageModeLabel string
	RefreshSeconds int
	MobileView     string
	FleetNote      string
	StatusText     string
	StatusToast    bool
	EmptyTitle     string
	EmptyHint      string
	EmptyError     string
}

type rosterGroup struct {
	ProviderID   string
	ProviderName string
	Items        []rosterItem
}

type rosterItem struct {
	view.Account
	Active   bool
	Tightest *view.Gauge
}

func buildPage(env Envelope, in pageInput) pageModel {
	m := pageModel{
		Env:            env,
		Filter:         strings.TrimSpace(in.Filter),
		UsedMode:       env.UsageMode == config.UsageModeUsed,
		RefreshSeconds: env.RefreshIntervalSeconds,
		MobileView:     in.MobileView,
		StatusText:     in.Toast,
		StatusToast:    in.Toast != "",
	}
	if m.RefreshSeconds <= 0 {
		m.RefreshSeconds = 30
	}
	m.UsageModeLabel = "remaining"
	if m.UsedMode {
		m.UsageModeLabel = "used"
	}
	if m.MobileView != "detail" {
		m.MobileView = "roster"
	}

	accounts := filterAccounts(env.Views, m.Filter)
	m.Filtered = m.Filter != ""
	m.Count = len(accounts)
	m.HasData = len(accounts) > 0
	accounts = view.OrderByProvider(accounts, strings.Split(in.ProviderOrder, "|"))

	sel := selectIndex(accounts, in.Account, in.Dir)
	if sel >= 0 {
		a := accounts[sel]
		m.Selected = &a
	}
	for i, a := range accounts {
		item := rosterItem{Account: a, Active: i == sel}
		if g, ok := a.Tightest(); ok {
			item.Tightest = &g
		}
		if n := len(m.Groups); n == 0 || m.Groups[n-1].ProviderID != a.ProviderID {
			m.Groups = append(m.Groups, rosterGroup{ProviderID: a.ProviderID, ProviderName: a.ProviderName})
		}
		g := &m.Groups[len(m.Groups)-1]
		g.Items = append(g.Items, item)
	}

	m.FleetNote = fleetNote(accounts)
	m.EmptyTitle = "No usage data yet"
	m.EmptyHint = "Start the telemetry daemon (agentusage daemon install) or configure provider credentials."
	m.EmptyError = env.Error
	return m
}

func filterAccounts(all []view.Account, filter string) []view.Account {
	q := strings.ToLower(strings.TrimSpace(filter))
	if q == "" {
		return all
	}
	var out []view.Account
	for _, a := range all {
		hay := strings.ToLower(a.AccountID + " " + a.ProviderID + " " + a.ProviderName + " " + a.Badge)
		if strings.Contains(hay, q) {
			out = append(out, a)
		}
	}
	return out
}

func selectIndex(accounts []view.Account, account, dir string) int {
	if len(accounts) == 0 {
		return -1
	}
	idx := 0
	account = strings.TrimSpace(account)
	for i, a := range accounts {
		if account != "" && (a.Key == account || a.AccountID == account) {
			idx = i
			break
		}
	}
	switch dir {
	case "next":
		idx = (idx + 1) % len(accounts)
	case "prev":
		idx = (idx - 1 + len(accounts)) % len(accounts)
	}
	return idx
}

func fleetNote(accounts []view.Account) string {
	if len(accounts) == 0 {
		return ""
	}
	limited := 0
	for _, a := range accounts {
		if a.Tone == view.ToneCrit {
			limited++
		}
	}
	note := fmt.Sprintf("%d accounts", len(accounts))
	if limited > 0 {
		note += fmt.Sprintf(" · %d need attention", limited)
	}
	return note
}

// --- template helpers -------------------------------------------------------

var templateFuncs = template.FuncMap{
	"pct":       func(v float64) string { return strconv.FormatFloat(math.Max(0, math.Min(100, v)), 'f', 1, 64) },
	"sharePct":  func(v float64) string { return strconv.FormatFloat(math.Max(0, math.Min(1, v))*100, 'f', 1, 64) },
	"spark":     sparkline,
	"themeVars": themeVarsCSS,
	"ago":       ago,
	"initials":  initials,
}

// sparkline renders points as an inline SVG polyline.
func sparkline(points []core.TimePoint) template.HTML {
	if len(points) < 2 {
		return ""
	}
	const w, h = 240.0, 40.0
	maxV := 0.0
	for _, p := range points {
		maxV = math.Max(maxV, p.Value)
	}
	if maxV <= 0 {
		return ""
	}
	var b strings.Builder
	step := w / float64(len(points)-1)
	for i, p := range points {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%.1f,%.1f", float64(i)*step, h-2-(p.Value/maxV)*(h-4))
	}
	return template.HTML(fmt.Sprintf(
		`<svg class="spark" viewBox="0 0 %.0f %.0f" preserveAspectRatio="none" aria-hidden="true"><polyline points="%s"/></svg>`,
		w, h, b.String()))
}

func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return t.Local().Format("Jan 2 15:04")
	}
}

func initials(name string) string {
	fields := strings.FieldsFunc(name, func(r rune) bool { return r == ' ' || r == '-' || r == '_' })
	out := ""
	for _, f := range fields {
		out += strings.ToUpper(f[:1])
		if len(out) == 2 {
			break
		}
	}
	return out
}

// themeVarsCSS maps the active palette onto the stylesheet's CSS variables.
func themeVarsCSS(t ThemeTokens) template.CSS {
	if strings.TrimSpace(t.Base) == "" {
		return ""
	}
	mode := "dark"
	if isLightColor(t.Base) {
		mode = "light"
	}
	pairs := [][2]string{
		{"--bg", t.Base}, {"--bg-2", t.Mantle},
		{"--surface", t.Surface0}, {"--border", t.Surface1}, {"--border-2", t.Surface2},
		{"--fg", t.Text}, {"--fg-2", t.Subtext}, {"--dim", core.FirstNonEmpty(t.Dim, t.Subtext)},
		{"--accent", t.Accent}, {"--ok", t.Green}, {"--warn", t.Yellow}, {"--crit", t.Red},
	}
	var b strings.Builder
	b.WriteString(":root{color-scheme:" + mode + ";")
	for _, p := range pairs {
		if p[1] != "" {
			b.WriteString(p[0] + ":" + p[1] + ";")
		}
	}
	b.WriteString("}")
	return template.CSS(b.String())
}

var hexColorRe = regexp.MustCompile(`^#?([0-9a-fA-F]{6})$`)

func isLightColor(hex string) bool {
	m := hexColorRe.FindStringSubmatch(strings.TrimSpace(hex))
	if m == nil {
		return false
	}
	v, _ := strconv.ParseUint(m[1], 16, 32)
	r, g, b := float64(v>>16&0xff), float64(v>>8&0xff), float64(v&0xff)
	return 0.2126*r+0.7152*g+0.0722*b > 140
}

func themeSlug(name string) string {
	return strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(name), "-"), "-")
}
