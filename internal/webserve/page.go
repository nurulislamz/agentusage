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
	Rollup       view.Tone // worst tone in the group
	RollupLabel  string    // ALL OK | WARNING | ATTENTION
}

type rosterItem struct {
	view.Account
	Active bool
}

func buildPage(env Envelope, in pageInput) pageModel {
	m := pageModel{
		Env:            env,
		Filter:         strings.TrimSpace(in.Filter),
		UsedMode:       env.UsageMode == config.UsageModeUsed,
		RefreshSeconds: env.RefreshIntervalSeconds,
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
		if n := len(m.Groups); n == 0 || m.Groups[n-1].ProviderID != a.ProviderID {
			m.Groups = append(m.Groups, rosterGroup{ProviderID: a.ProviderID, ProviderName: a.ProviderName})
		}
		g := &m.Groups[len(m.Groups)-1]
		g.Items = append(g.Items, item)
	}

	for i := range m.Groups {
		m.Groups[i].Rollup, m.Groups[i].RollupLabel = rollup(m.Groups[i].Items)
	}
	m.FleetNote = fleetNote(accounts)
	m.EmptyTitle = "No usage data yet"
	m.EmptyHint = "Start the agentUsage daemon (agentusage daemon install) or configure provider credentials."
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

func rollup(items []rosterItem) (view.Tone, string) {
	worst := view.ToneOK
	for _, it := range items {
		switch it.Tone {
		case view.ToneCrit:
			return view.ToneCrit, "ATTENTION"
		case view.ToneWarn:
			worst = view.ToneWarn
		}
	}
	if worst == view.ToneWarn {
		return worst, "WARNING"
	}
	return view.ToneOK, "ALL OK"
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
	"band":      band,
	"bandTitle": bandTitle,
	"pools":     pools,
	"themeVars": themeVarsCSS,
}

// band is the short time-band pill for a gauge: "5h", "7d", "30d", or "Quota".
func band(g view.Gauge) string {
	if g.Window != "" {
		return g.Window
	}
	l := strings.ToLower(g.Label)
	switch {
	case strings.Contains(l, "5h"), strings.Contains(l, "5-hour"), strings.Contains(l, "five hour"):
		return "5h"
	case strings.Contains(l, "week"), strings.Contains(l, "7d"):
		return "7d"
	case strings.Contains(l, "month"), strings.Contains(l, "30d"):
		return "30d"
	case strings.Contains(l, "daily"), strings.Contains(l, "24h"):
		return "24h"
	}
	return "Quota"
}

var bandWordsRe = regexp.MustCompile(`(?i)\(\s*(5h|weekly|7d|30d|monthly)?\s*(limit)?\s*\)|\b(5h|5-hour|five hour|weekly|7d|30d|monthly|daily|limit|remaining)\b`)

// bandTitle is the gauge label without the window words the pill shows,
// e.g. "Gemini (5h Limit)" → "Gemini", "Weekly Quota" → "Quota".
func bandTitle(g view.Gauge) string {
	t := strings.Join(strings.Fields(bandWordsRe.ReplaceAllString(g.Label, " ")), " ")
	t = strings.Trim(t, " -·()")
	if t == "" {
		return g.Label
	}
	return t
}

// gaugePool is one quota pool (e.g. "Gemini") with its windows side by side.
type gaugePool struct {
	Title  string
	Gauges []view.Gauge
}

// pools groups gauges that share a name once the window words are removed,
// so "Gemini (5h Limit)" and "Gemini (Weekly)" share a row. Order is kept.
func pools(gauges []view.Gauge) []gaugePool {
	var out []gaugePool
	idx := map[string]int{}
	for _, g := range gauges {
		t := bandTitle(g)
		if i, ok := idx[t]; ok {
			out[i].Gauges = append(out[i].Gauges, g)
			continue
		}
		idx[t] = len(out)
		out = append(out, gaugePool{Title: t, Gauges: []view.Gauge{g}})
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
