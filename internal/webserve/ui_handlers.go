package webserve

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/theme"
)

const (
	cookieLayout  = "au_layout"
	cookieAccount = "au_account"
	cookieFilter  = "au_filter"
	cookieView    = "au_view"
	cookieExpand  = "au_expanded"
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
	if r.URL.Query().Has("view") {
		s.setUICookie(w, cookieView, strings.TrimSpace(r.URL.Query().Get("view")))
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
	view := readUICookie(r, cookieView)
	if account != "" && q.Has("account") {
		view = "detail"
	}
	in := pageInput{
		Layout:        s.resolveLayout(r),
		Filter:        s.resolveFilter(r),
		Account:       account,
		Expand:        strings.TrimSpace(q.Get("expand")),
		Expanded:      readUICookie(r, cookieExpand),
		Dir:           strings.TrimSpace(q.Get("dir")),
		MobileView:    view,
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
	s.renderAppEnv(w, r, env, "Theme: "+env.ThemeTokens.Name, "")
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
	s.renderAppEnv(w, r, env, "Showing "+env.UsageMode+" quota", "")
}

func (s *Server) handleViewAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireUIAction(w, r) {
		return
	}
	_ = r.ParseForm()
	view := "roster"
	if strings.EqualFold(strings.TrimSpace(r.FormValue("view")), "detail") {
		view = "detail"
	}
	s.setUICookie(w, cookieView, view)
	s.renderAppEnv(w, r, s.envelopeOrError(), "", view)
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

	s.renderAppEnv(w, r, s.envelopeOrError(), "Provider order saved", "")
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
		Layout:        s.resolveLayout(r),
		Filter:        s.resolveFilter(r),
		Account:       readUICookie(r, cookieAccount),
		Expanded:      readUICookie(r, cookieExpand),
		MobileView:    readUICookie(r, cookieView),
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

func (s *Server) renderAppEnv(w http.ResponseWriter, r *http.Request, env Envelope, toast, viewOverride string) {
	s.renderAppEnvLayout(w, r, env, toast, viewOverride, s.resolveLayout(r))
}

func (s *Server) renderAppEnvLayout(w http.ResponseWriter, r *http.Request, env Envelope, toast, viewOverride, layout string) {
	in := pageInput{
		Layout:        layout,
		Filter:        s.resolveFilter(r),
		Account:       readUICookie(r, cookieAccount),
		Expanded:      readUICookie(r, cookieExpand),
		MobileView:    core.FirstNonEmpty(viewOverride, readUICookie(r, cookieView)),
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
	s.setUICookie(w, cookieLayout, model.Layout.ID)
	s.setUICookie(w, cookieAccount, selected)
	s.setUICookie(w, cookieExpand, model.ExpandedKey)
	s.setUICookie(w, cookieFilter, model.Filter)
	s.setUICookie(w, cookieView, model.MobileView)
}

// resolveLayout picks the layout: explicit query, stored choice, then the
// listening port's historical default.
func (s *Server) resolveLayout(r *http.Request) string {
	if q := strings.TrimSpace(r.URL.Query().Get("layout")); q != "" {
		return layoutFor(q).ID
	}
	if c := readUICookie(r, cookieLayout); c != "" {
		return layoutFor(c).ID
	}
	if _, port, err := net.SplitHostPort(r.Host); err == nil {
		if l := layoutFromPort(port); l != "" {
			return l
		}
	}
	return layoutList[0].ID
}

// handleLayoutAction switches layout: layout=next, prev, or a layout ID.
func (s *Server) handleLayoutAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireUIAction(w, r) {
		return
	}
	current := s.resolveLayout(r)
	target := strings.TrimSpace(r.FormValue("layout"))
	var id string
	switch target {
	case "", "next":
		id = cycleLayout(current, 1)
	case "prev":
		id = cycleLayout(current, -1)
	default:
		id = layoutFor(target).ID
	}
	s.renderAppEnvLayout(w, r, s.envelopeOrError(), "Layout: "+layoutFor(id).Label, "", id)
}

// handleInspect renders one account's full detail for the card layouts' modal.
func (s *Server) handleInspect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.checkAuth(w, r) {
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("account"))
	env := s.envelopeOrError()
	for _, a := range env.Views {
		if a.Key == key || a.AccountID == key {
			s.setUICookie(w, cookieAccount, a.AccountID)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			if err := executeTemplate(w, "inspect", a); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
			return
		}
	}
	http.Error(w, "account not found", http.StatusNotFound)
}
