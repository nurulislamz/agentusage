package webserve

import (
	"bytes"
	"cmp"
	"embed"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/theme"
	"github.com/nurulislamz/agentusage/internal/view"
)

const (
	cookieAccount = "au_account"
	cookieFilter  = "au_filter"
	// cookieProviderOrder stores the drag-ordered provider ids, pipe-separated.
	cookieProviderOrder = "au_provider_order"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

var pageTemplates = template.Must(template.New("agentusage").Funcs(template.FuncMap{
	"pct":       func(v float64) string { return strconv.FormatFloat(math.Max(0, math.Min(100, v)), 'f', 1, 64) },
	"band":      band,
	"bandTitle": bandTitle,
	"pools":     pools,
	"themeVars": themeVarsCSS,
}).ParseFS(templateFS, "templates/*.tmpl"))

// render buffers the page first so a template error never leaves a
// half-written response.
func render(w http.ResponseWriter, name string, data any) error {
	var buf bytes.Buffer
	if err := pageTemplates.ExecuteTemplate(&buf, name, data); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
	return nil
}

func (s *Server) setUICookie(w http.ResponseWriter, name, value string) {
	maxAge := 365 * 24 * 3600
	if value == "" {
		maxAge = -1
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    url.QueryEscape(value),
		Path:     cmp.Or(s.basePath, "/"),
		MaxAge:   maxAge,
		SameSite: http.SameSiteLaxMode,
		HttpOnly: true,
	})
}

func readUICookie(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	v, err := url.QueryUnescape(c.Value)
	if err != nil {
		v = c.Value
	}
	return strings.TrimSpace(v)
}

// pageInput is the per-request UI state (cookies and query parameters).
type pageInput struct {
	Filter        string
	Account       string // selected account key or ID
	Dir           string // "next" / "prev" keyboard navigation
	ProviderOrder []string
	Toast         string
}

// input reads the UI state. A q parameter wins over the stored filter, even
// when it is empty (that clears the filter).
func (s *Server) input(r *http.Request, toast string) pageInput {
	in := pageInput{
		Filter:        readUICookie(r, cookieFilter),
		Account:       readUICookie(r, cookieAccount),
		ProviderOrder: splitOrder(readUICookie(r, cookieProviderOrder)),
		Toast:         toast,
	}
	if r.URL.Query().Has("q") {
		in.Filter = param(r, "q")
	}
	if len(in.ProviderOrder) == 0 {
		in.ProviderOrder = s.collector.cfg.Load().Dashboard.ProviderOrder
	}
	return in
}

func (s *Server) handleShell(w http.ResponseWriter, r *http.Request) error {
	active, filter := theme.ActiveTheme(), s.input(r, "").Filter
	if r.URL.Query().Has("q") {
		s.setUICookie(w, cookieFilter, filter)
	}
	if r.URL.Query().Has("account") {
		s.setUICookie(w, cookieAccount, param(r, "account"))
	}
	return render(w, "shell", map[string]string{
		"Filter":     filter,
		"ThemeSlug":  themeSlug(active.Name),
		"ThemeColor": core.FirstNonEmpty(active.Base, "#0C0E16"),
	})
}

func (s *Server) handleAppFragment(w http.ResponseWriter, r *http.Request) error {
	refresh := param(r, "refresh") == "1"
	focus := cmp.Or(param(r, "focus"), param(r, "account_id"))
	toast := param(r, "toast")
	if toast == "" && refresh {
		if focus != "" {
			toast = "Refreshed " + focus
		} else {
			toast = "Refreshed all accounts"
		}
	}
	in := s.input(r, toast)
	in.Account = cmp.Or(param(r, "account"), in.Account)
	in.Dir = param(r, "dir")
	env, err := s.collector.envelopeRefresh(refresh, cmp.Or(focus, param(r, "account")))
	if err != nil {
		env = Envelope{Error: err.Error()}
	}
	return s.writeApp(w, env, in)
}

func (s *Server) handleProvidersFragment(w http.ResponseWriter, r *http.Request) error {
	return s.writePanel(w, r, "providers", s.envelopeOrError())
}

// writePanel renders the providers/boxes dropdown list.
func (s *Server) writePanel(w http.ResponseWriter, r *http.Request, name string, env Envelope) error {
	return render(w, name, map[string]any{"Groups": s.providerPanelGroups(env, s.input(r, "").ProviderOrder)})
}

// writeApp renders the dashboard and remembers the state it resolved to.
func (s *Server) writeApp(w http.ResponseWriter, env Envelope, in pageInput) error {
	model := buildPage(env, in)
	selected := ""
	if model.Selected != nil {
		selected = model.Selected.AccountID
	}
	s.setUICookie(w, cookieAccount, selected)
	s.setUICookie(w, cookieFilter, model.Filter)
	return render(w, "app", model)
}

func (s *Server) envelopeOrError() Envelope {
	env, err := s.collector.envelope()
	if err != nil {
		return Envelope{Error: err.Error()}
	}
	return env
}

func (s *Server) handleThemeAction(w http.ResponseWriter, r *http.Request) error {
	env, err := s.applyTheme(param(r, "theme"), wantsBackward(r))
	if err != nil {
		return err
	}
	return s.writeApp(w, env, s.input(r, "Theme: "+env.ThemeTokens.Name))
}

func (s *Server) handleUsageModeAction(w http.ResponseWriter, r *http.Request) error {
	env, err := s.applyUsageMode(param(r, "usage_mode"))
	if err != nil {
		return err
	}
	return s.writeApp(w, env, s.input(r, "Showing "+env.UsageMode+" quota"))
}

// handleProviderOrderAction stores the drag-reordered provider ids.
func (s *Server) handleProviderOrderAction(w http.ResponseWriter, r *http.Request) error {
	ids := splitOrder(param(r, "order"))
	if len(ids) == 0 {
		return badRequest("empty order")
	}
	s.setUICookie(w, cookieProviderOrder, strings.Join(ids, "|"))
	if err := s.persist(
		func() error { return config.SaveDashboardProviderOrder(ids) },
		func(cfg *config.Config) { cfg.Dashboard.ProviderOrder = ids },
	); err != nil {
		return err
	}
	if param(r, "silent") == "1" {
		return writeJSON(w, map[string]any{"status": "ok", "order": ids})
	}
	in := s.input(r, "Provider order saved")
	in.ProviderOrder = ids
	return s.writeApp(w, s.envelopeOrError(), in)
}

// handleProviderAction hides, shows, or removes one account and re-renders the
// dashboard plus an out-of-band refresh of the open dropdown.
func (s *Server) handleProviderAction(w http.ResponseWriter, r *http.Request) error {
	op, id := strings.ToLower(param(r, "op")), param(r, "account_id")
	if id == "" {
		return badRequest("account_id is required")
	}
	var err error
	var toast string
	switch op {
	case "hide":
		toast, err = "Hidden: "+id, s.setAccountVisibility(id, false)
	case "show":
		toast, err = "Visible: "+id, s.setAccountVisibility(id, true)
	case "delete", "remove":
		toast, err = "Removed: "+id, s.deleteAccount(id)
	default:
		return badRequest("unknown op " + op)
	}
	if err != nil {
		return err
	}

	has := func(env Envelope) bool {
		return slices.ContainsFunc(env.Snapshots, func(snap core.UsageSnapshot) bool { return snap.AccountID == id })
	}
	env := s.envelopeOrError()
	if op == "show" && !has(env) {
		// Hidden accounts aren't collected, so fetch this one now instead of
		// leaving it missing until the next poll.
		if fresh, err := s.collector.envelopeRefresh(true, id); err == nil {
			env = fresh
		}
		if !has(env) {
			toast += " — waiting for its first update"
		}
	}
	if err := s.writeApp(w, env, s.input(r, toast)); err != nil {
		return err
	}
	return s.writePanel(w, r, "providers-oob", env)
}

// applyTheme sets the named theme (or cycles when target is empty), saves the
// choice, and returns the re-rendered envelope.
func (s *Server) applyTheme(target string, backward bool) (Envelope, error) {
	switch target = strings.TrimSpace(target); {
	case target != "":
		for _, name := range theme.AvailableThemeNames() {
			if themeSlug(name) == themeSlug(target) {
				theme.SetThemeByName(name)
			}
		}
	case backward:
		theme.CycleThemeBackward()
	default:
		theme.CycleTheme()
	}
	name := theme.ActiveTheme().Name
	if err := s.persist(
		func() error { return config.SaveTheme(name) },
		func(cfg *config.Config) { cfg.Theme = name },
	); err != nil {
		return Envelope{}, err
	}
	return s.collector.envelope()
}

// applyUsageMode sets the usage mode (or toggles it when requested is empty),
// saves it, and returns the re-rendered envelope.
func (s *Server) applyUsageMode(requested string) (Envelope, error) {
	mode := normalizeUsageMode(requested)
	if strings.TrimSpace(requested) == "" && s.collector.cfg.Load().Dashboard.UsageMode != config.UsageModeUsed {
		mode = config.UsageModeUsed
	}
	if err := s.persist(
		func() error { return config.SaveDashboardUsageMode(mode) },
		func(cfg *config.Config) { cfg.Dashboard.UsageMode = mode },
	); err != nil {
		return Envelope{}, err
	}
	return s.collector.envelope()
}

// pageModel is everything the "app" template renders.
type pageModel struct {
	Env            Envelope
	Groups         []rosterGroup
	Selected       *view.Account
	Filter         string
	Filtered       bool
	HasData        bool
	UsageModeLabel string
	RefreshSeconds int
	FleetNote      string
	StatusText     string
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
	accounts := view.OrderByProvider(filterAccounts(env.Views, in.Filter), in.ProviderOrder)
	m := pageModel{
		Env:            env,
		Filter:         in.Filter,
		Filtered:       in.Filter != "",
		HasData:        len(accounts) > 0,
		UsageModeLabel: normalizeUsageMode(env.UsageMode),
		RefreshSeconds: cmp.Or(env.RefreshIntervalSeconds, 30),
		StatusText:     in.Toast,
		EmptyTitle:     "No usage data yet",
		EmptyHint:      "Start the agentUsage daemon (agentusage daemon install) or configure provider credentials.",
		EmptyError:     env.Error,
	}
	sel, limited := selectIndex(accounts, in.Account, in.Dir), 0
	for i, a := range accounts {
		if i == sel {
			m.Selected = &a
		}
		if n := len(m.Groups); n == 0 || m.Groups[n-1].ProviderID != a.ProviderID {
			m.Groups = append(m.Groups, rosterGroup{ProviderID: a.ProviderID, ProviderName: a.ProviderName, Rollup: view.ToneOK, RollupLabel: "ALL OK"})
		}
		g := &m.Groups[len(m.Groups)-1]
		g.Items = append(g.Items, rosterItem{Account: a, Active: i == sel})
		switch {
		case a.Tone == view.ToneCrit:
			limited++
			g.Rollup, g.RollupLabel = view.ToneCrit, "ATTENTION"
		case a.Tone == view.ToneWarn && g.Rollup == view.ToneOK:
			g.Rollup, g.RollupLabel = view.ToneWarn, "WARNING"
		}
	}
	if m.HasData {
		m.FleetNote = fmt.Sprintf("%d accounts", len(accounts))
	}
	if limited > 0 {
		m.FleetNote += fmt.Sprintf(" · %d need attention", limited)
	}
	return m
}

func filterAccounts(all []view.Account, filter string) []view.Account {
	q := strings.ToLower(filter)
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
	n := len(accounts)
	if n == 0 {
		return -1
	}
	idx := max(0, slices.IndexFunc(accounts, func(a view.Account) bool {
		return account != "" && (a.Key == account || a.AccountID == account)
	}))
	switch dir {
	case "next":
		idx++
	case "prev":
		idx += n - 1
	}
	return idx % n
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
func themeVarsCSS(t theme.Theme) template.CSS {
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

// isLightColor reports whether a #rrggbb colour is bright.
func isLightColor(hex string) bool {
	v, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(hex), "#"), 16, 24)
	r, g, b := float64(v>>16&0xff), float64(v>>8&0xff), float64(v&0xff)
	return err == nil && 0.2126*r+0.7152*g+0.0722*b > 140
}

var nonSlugRe = regexp.MustCompile(`[^a-z0-9]+`)

func themeSlug(name string) string {
	return strings.Trim(nonSlugRe.ReplaceAllString(strings.ToLower(name), "-"), "-")
}
