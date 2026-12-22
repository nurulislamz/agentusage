package webserve

import (
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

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

func (s *Server) cookiePath() string {
	if s.basePath == "" || s.basePath == "/" {
		return "/"
	}
	return strings.TrimRight(s.basePath, "/")
}

func (s *Server) setUICookie(w http.ResponseWriter, name, value string) {
	maxAge := 365 * 24 * 3600
	if value == "" {
		maxAge = -1
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    url.QueryEscape(value),
		Path:     s.cookiePath(),
		MaxAge:   maxAge,
		SameSite: http.SameSiteLaxMode,
		HttpOnly: true,
	})
}

func readUICookie(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil || c.Value == "" {
		return ""
	}
	if v, err := url.QueryUnescape(c.Value); err == nil {
		return v
	}
	return c.Value
}

// resolveFilter resolves the filter: an explicit q parameter wins (including an
// empty value that clears the filter), otherwise the stored choice.
func (s *Server) resolveFilter(r *http.Request) string {
	if r.URL.Query().Has("q") {
		return strings.TrimSpace(r.URL.Query().Get("q"))
	}
	return strings.TrimSpace(readUICookie(r, cookieFilter))
}

func (s *Server) handleShell(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		return
	}
	active := theme.ActiveTheme()
	themeSlugValue := themeSlug(active.Name)
	themeColor := core.FirstNonEmpty(active.Base, "#0C0E16")
	filter := s.resolveFilter(r)
	if r.URL.Query().Has("q") {
		s.setUICookie(w, cookieFilter, filter)
	}
	if r.URL.Query().Has("account") {
		s.setUICookie(w, cookieAccount, strings.TrimSpace(r.URL.Query().Get("account")))
	}
	data := shellData{
		Filter:     filter,
		ThemeSlug:  themeSlugValue,
		ThemeColor: themeColor,
	}
	if err := executeTemplate(w, "shell", data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (s *Server) handleAppFragment(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.checkAuth(w, r) {
		return
	}
	q := r.URL.Query()
	account := strings.TrimSpace(q.Get("account"))
	if account == "" {
		account = readUICookie(r, cookieAccount)
	}
	in := pageInput{
		Filter:        s.resolveFilter(r),
		Account:       account,
		Dir:           strings.TrimSpace(q.Get("dir")),
		ProviderOrder: s.resolveProviderOrder(r),
		Toast:         strings.TrimSpace(q.Get("toast")),
	}
	focus := strings.TrimSpace(q.Get("focus"))
	if focus == "" {
		focus = strings.TrimSpace(q.Get("account_id"))
	}
	if focus == "" {
		focus = strings.TrimSpace(q.Get("account"))
	}
	s.renderApp(w, r, in, q.Get("refresh") == "1", focus)
}

func (s *Server) handleThemeAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireUIAction(w, r) {
		return
	}
	_ = r.ParseForm()
	theme := strings.TrimSpace(r.PostFormValue("theme"))
	if theme == "" {
		theme = strings.TrimSpace(r.FormValue("theme"))
	}
	dir := strings.TrimSpace(r.PostFormValue("direction"))
	if dir == "" {
		dir = strings.TrimSpace(r.FormValue("direction"))
	}
	backward := strings.EqualFold(dir, "backward") || strings.EqualFold(dir, "prev") ||
		r.FormValue("backward") == "true" || r.FormValue("backward") == "1" ||
		r.FormValue("prev") == "true" || r.FormValue("prev") == "1"
	env, err := s.applyTheme(theme, backward)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.renderAppEnv(w, r, env, "Theme: "+env.ThemeTokens.Name)
}

func (s *Server) handleUsageModeAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireUIAction(w, r) {
		return
	}
	_ = r.ParseForm()
	mode := strings.TrimSpace(r.PostFormValue("usage_mode"))
	if mode == "" {
		mode = strings.TrimSpace(r.FormValue("usage_mode"))
	}
	env, err := s.applyUsageMode(mode)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.renderAppEnv(w, r, env, "Showing "+env.UsageMode+" quota")
}

// handleProviderOrderAction stores the drag-reordered provider ids.
func (s *Server) handleProviderOrderAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireUIAction(w, r) {
		return
	}
	_ = r.ParseForm()
	raw := strings.TrimSpace(r.FormValue("order"))
	ids := make([]string, 0, 8)
	seen := map[string]bool{}
	for _, id := range strings.Split(raw, "|") {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "empty order"})
		return
	}
	s.setUICookie(w, cookieProviderOrder, strings.Join(ids, "|"))

	if !s.collector.demo {
		_ = config.SaveDashboardProviderOrder(ids)
	}
	if s.collector != nil {
		if s.collector.opts.Config == nil {
			cfg := config.DefaultConfig()
			s.collector.opts.Config = &cfg
		}
		s.collector.opts.Config.Dashboard.ProviderOrder = ids
	}

	if r.FormValue("silent") == "1" || r.Header.Get("HX-Target") == "none" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "order": ids})
		return
	}

	s.renderAppEnv(w, r, s.envelopeOrError(), "Provider order saved")
}

// resolveProviderOrder returns the stored provider-id order, if any.
func (s *Server) resolveProviderOrder(r *http.Request) string {
	if c := strings.TrimSpace(readUICookie(r, cookieProviderOrder)); c != "" {
		return c
	}
	if s != nil && s.collector != nil && s.collector.opts.Config != nil {
		if len(s.collector.opts.Config.Dashboard.ProviderOrder) > 0 {
			return strings.Join(s.collector.opts.Config.Dashboard.ProviderOrder, "|")
		}
	}
	if cfg, err := config.Load(); err == nil && len(cfg.Dashboard.ProviderOrder) > 0 {
		return strings.Join(cfg.Dashboard.ProviderOrder, "|")
	}
	return ""
}

func (s *Server) requireUIAction(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return false
	}
	if !s.checkAuth(w, r) {
		return false
	}
	if !isAllowedOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request forbidden"})
		return false
	}
	return true
}

func (s *Server) envelopeOrError() Envelope {
	env, err := s.collector.envelope()
	if err != nil {
		return Envelope{Error: err.Error()}
	}
	return env
}

// applyTheme cycles or sets the active theme, persists the choice, and returns
// a freshly projected envelope. Shared by the JSON and htmx entry points.
func (s *Server) applyTheme(target string, backward bool) (Envelope, error) {
	targetTheme := strings.TrimSpace(target)
	if targetTheme == "" {
		if backward {
			targetTheme = theme.CycleThemeBackward()
		} else {
			targetTheme = theme.CycleTheme()
		}
	} else {
		if !theme.SetThemeByName(targetTheme) {
			cleaned := strings.ReplaceAll(targetTheme, "-", " ")
			if !theme.SetThemeByName(cleaned) {
				for _, name := range theme.AvailableThemeNames() {
					slug := strings.ToLower(strings.ReplaceAll(name, " ", "-"))
					if strings.EqualFold(slug, targetTheme) || strings.EqualFold(name, targetTheme) {
						theme.SetThemeByName(name)
						break
					}
				}
			}
		}
	}
	if activeName := theme.ActiveTheme().Name; activeName != "" {
		targetTheme = activeName
	}
	if !s.collector.demo {
		if err := config.SaveTheme(targetTheme); err != nil {
			return Envelope{}, err
		}
	}
	s.collector.setTheme(targetTheme)
	return s.collector.envelope()
}

// applyUsageMode toggles or sets the usage mode, persists it, and returns a
// freshly projected envelope.
func (s *Server) applyUsageMode(requested string) (Envelope, error) {
	mode := normalizeUsageMode(requested)
	if strings.TrimSpace(requested) == "" {
		current := s.collector.opts.UsageMode
		if current == "" && s.collector.opts.Config != nil {
			current = s.collector.opts.Config.Dashboard.UsageMode
		}
		if normalizeUsageMode(current) == config.UsageModeUsed {
			mode = config.UsageModeRemaining
		} else {
			mode = config.UsageModeUsed
		}
	}
	if !s.collector.demo {
		if err := config.SaveDashboardUsageMode(mode); err != nil {
			return Envelope{}, err
		}
	}
	s.collector.setUsageMode(mode)
	return s.collector.envelope()
}

// handleProvidersFragment renders the providers/boxes dropdown list.
func (s *Server) handleProvidersFragment(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.checkAuth(w, r) {
		return
	}
	env := s.envelopeOrError()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	data := providerPanelData{Groups: s.providerPanelGroups(env, s.resolveProviderOrder(r))}
	if err := executeTemplate(w, "providers", data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// handleProviderAction hides, shows, or removes one account and re-renders the
// dashboard plus an out-of-band refresh of the open dropdown.
func (s *Server) handleProviderAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireUIAction(w, r) {
		return
	}
	_ = r.ParseForm()
	op := strings.ToLower(strings.TrimSpace(r.PostFormValue("op")))
	if op == "" {
		op = strings.ToLower(strings.TrimSpace(r.FormValue("op")))
	}
	accountID := strings.TrimSpace(r.PostFormValue("account_id"))
	if accountID == "" {
		accountID = strings.TrimSpace(r.FormValue("account_id"))
	}
	if accountID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "account_id is required"})
		return
	}

	var err error
	toast := ""
	switch op {
	case "hide":
		err = s.setAccountVisibility(accountID, false)
		toast = "Hidden: " + accountID
	case "show":
		err = s.setAccountVisibility(accountID, true)
		toast = "Visible: " + accountID
	case "delete", "remove":
		err = s.deleteAccount(accountID)
		toast = "Removed: " + accountID
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown op " + op})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	env := s.envelopeOrError()
	if op == "show" && !hasSnapshot(env, accountID) {
		// Hidden accounts aren't collected, so fetch this one now instead of
		// leaving it missing until the next poll.
		if fresh, err := s.collector.envelopeRefresh(true, accountID); err == nil {
			env = fresh
		}
		if !hasSnapshot(env, accountID) {
			toast += " — waiting for its first update"
		}
	}
	in := pageInput{
		Filter:        s.resolveFilter(r),
		Account:       readUICookie(r, cookieAccount),
		ProviderOrder: s.resolveProviderOrder(r),
		Toast:         toast,
	}
	model := s.appModel(env, in)
	s.setAppCookies(w, model)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := executeTemplate(w, "app", model); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	data := providerPanelData{Groups: s.providerPanelGroups(env, s.resolveProviderOrder(r))}
	if err := executeTemplate(w, "providers-oob", data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func hasSnapshot(env Envelope, accountID string) bool {
	for _, snap := range env.Snapshots {
		if snap.AccountID == accountID {
			return true
		}
	}
	return false
}

func (s *Server) renderApp(w http.ResponseWriter, r *http.Request, in pageInput, refresh bool, focus string) {
	env, err := s.collector.envelopeRefresh(refresh, focus)
	if err != nil {
		env = Envelope{Error: err.Error()}
	}
	s.writeApp(w, env, in)
}

func (s *Server) renderAppEnv(w http.ResponseWriter, r *http.Request, env Envelope, toast string) {
	in := pageInput{
		Filter:        s.resolveFilter(r),
		Account:       readUICookie(r, cookieAccount),
		ProviderOrder: s.resolveProviderOrder(r),
		Toast:         toast,
	}
	s.writeApp(w, env, in)
}

func (s *Server) writeApp(w http.ResponseWriter, env Envelope, in pageInput) {
	model := s.appModel(env, in)
	s.setAppCookies(w, model)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := executeTemplate(w, "app", model); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// appModel builds the dashboard page model for one request.
func (s *Server) appModel(env Envelope, in pageInput) pageModel {
	in.Auth = s.AuthEnabled()
	if in.Now.IsZero() {
		in.Now = time.Now()
	}
	return buildPage(env, in)
}

// setAppCookies persists the dashboard UI state the request resolved to.
func (s *Server) setAppCookies(w http.ResponseWriter, model pageModel) {
	selected := ""
	if model.Selected != nil {
		selected = model.Selected.AccountID
	}
	s.setUICookie(w, cookieAccount, selected)
	s.setUICookie(w, cookieFilter, model.Filter)
}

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
