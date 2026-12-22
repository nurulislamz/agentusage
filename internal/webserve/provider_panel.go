package webserve

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/view"
)

// ProviderPanelRow is one account row in the providers dropdown.
type ProviderPanelRow struct {
	AccountID   string
	Status      core.Status
	StatusBadge string
	Tone        view.Tone
	Enabled     bool
	// NeedsKey: AUTH_REQUIRED on an API-key provider; the row offers a key box.
	NeedsKey bool
	// CanSignIn: the row offers a browser sign-in (Cursor accounts).
	CanSignIn bool
}

// ProviderPanelGroup groups dropdown rows under their provider.
type ProviderPanelGroup struct {
	ProviderID   string
	ProviderName string
	Rows         []ProviderPanelRow
	// SignInNote, when set, offers a browser sign-in and says why.
	SignInNote string

	shown float64 // share of rows visible on the dashboard
}

// panelProviders maps every known account — configured, detected, or only seen
// in a snapshot — to its provider. Accounts hidden from the dashboard count.
func (s *Server) panelProviders(env Envelope) map[string]string {
	cfg := s.collector.cfg.Load()
	out := map[string]string{}
	add := func(id, provider string) {
		if id != "" && out[id] == "" {
			out[id] = provider
		}
	}
	for _, acct := range core.MergeAccounts(cfg.Accounts, cfg.AutoDetectedAccounts) {
		add(acct.ID, acct.Provider)
	}
	for _, snap := range env.Snapshots {
		add(snap.AccountID, snap.ProviderID)
	}
	for _, p := range cfg.Dashboard.Providers {
		add(p.AccountID, "other")
	}
	return out
}

// providerPanelGroups lists the accounts for the dropdown that shows, hides
// and removes them. order holds provider IDs the user dragged to the front.
func (s *Server) providerPanelGroups(env Envelope, order []string) []*ProviderPanelGroup {
	hidden := map[string]bool{}
	for _, p := range s.collector.cfg.Load().Dashboard.Providers {
		hidden[p.AccountID] = !p.Enabled
	}
	status := map[string]view.Account{}
	for _, snap := range env.Snapshots {
		status[snap.AccountID] = view.Build(snap, view.Options{})
	}
	keyed := apiKeyProviders()
	groups := map[string]*ProviderPanelGroup{}
	var out []*ProviderPanelGroup
	for id, pid := range s.panelProviders(env) {
		g := groups[pid]
		if g == nil {
			g = &ProviderPanelGroup{ProviderID: pid, ProviderName: view.ProviderName(pid)}
			if pid == "claude_code" {
				g.SignInNote = claudeSignInNote(env)
			}
			groups[pid] = g
			out = append(out, g)
		}
		acct := status[id]
		g.Rows = append(g.Rows, ProviderPanelRow{
			AccountID: id, Status: acct.Status, StatusBadge: acct.Badge, Tone: acct.Tone,
			Enabled:   !hidden[id],
			NeedsKey:  acct.Status == core.StatusAuth && keyed[pid],
			CanSignIn: pid == "cursor",
		})
	}
	for _, g := range out {
		visible := 0
		for _, row := range g.Rows {
			if row.Enabled {
				visible++
			}
		}
		g.shown = float64(visible) / float64(len(g.Rows))
		slices.SortFunc(g.Rows, func(a, b ProviderPanelRow) int {
			if a.Enabled != b.Enabled {
				if a.Enabled {
					return -1
				}
				return 1
			}
			return cmp.Compare(a.AccountID, b.AccountID)
		})
	}
	rank := func(g *ProviderPanelGroup) int {
		if i := slices.Index(order, g.ProviderID); i >= 0 {
			return i
		}
		return len(order)
	}
	slices.SortFunc(out, func(a, b *ProviderPanelGroup) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(b.shown, a.shown),
			cmp.Compare(a.ProviderName, b.ProviderName), cmp.Compare(a.ProviderID, b.ProviderID))
	})
	return out
}

// persist saves a settings change to disk (not in demo mode) and applies it to
// the running dashboard.
func (s *Server) persist(save func() error, change func(*config.Config)) error {
	if !s.collector.demo {
		if err := save(); err != nil {
			return err
		}
	}
	s.collector.update(change)
	return nil
}

// setAccountVisibility hides or shows one account (dashboard.providers[].enabled).
func (s *Server) setAccountVisibility(id string, visible bool) error {
	list := slices.Clone(s.collector.cfg.Load().Dashboard.Providers)
	i := slices.IndexFunc(list, func(p config.DashboardProviderConfig) bool { return p.AccountID == id })
	if i < 0 {
		i, list = len(list), append(list, config.DashboardProviderConfig{AccountID: id})
	}
	list[i].Enabled = visible
	return s.persist(
		func() error { return config.SaveDashboardProviders(list) },
		func(cfg *config.Config) { cfg.Dashboard.Providers = list })
}

// deleteAccount removes an account from settings and credentials. A disabled
// dashboard entry stays so a re-detected box is hidden until restored.
func (s *Server) deleteAccount(id string) error {
	drop := func(accounts []core.AccountConfig) []core.AccountConfig {
		return slices.DeleteFunc(slices.Clone(accounts), func(a core.AccountConfig) bool { return a.ID == id })
	}
	change := func(cfg *config.Config) {
		cfg.Accounts, cfg.AutoDetectedAccounts = drop(cfg.Accounts), drop(cfg.AutoDetectedAccounts)
		list := slices.DeleteFunc(slices.Clone(cfg.Dashboard.Providers), func(p config.DashboardProviderConfig) bool { return p.AccountID == id })
		cfg.Dashboard.Providers = append(list, config.DashboardProviderConfig{AccountID: id})
	}
	return s.persist(func() error {
		cfg := *s.collector.cfg.Load()
		change(&cfg)
		if err := config.Save(cfg); err != nil {
			return err
		}
		_ = config.DeleteCredential(id) // the account is gone from settings either way
		return nil
	}, change)
}

// splitOrder parses a pipe-separated provider order, dropping repeats.
func splitOrder(raw string) (ids []string) {
	for id := range strings.SplitSeq(raw, "|") {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}
