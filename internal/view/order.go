package view

import "strings"

// OrderByProvider groups accounts by provider. Providers named in order come
// first, in that order; the rest follow in first-seen order. Account order
// within a provider is kept.
func OrderByProvider(accounts []Account, order []string) []Account {
	rank := map[string]int{}
	for _, id := range order {
		if id = strings.TrimSpace(id); id != "" {
			if _, ok := rank[id]; !ok {
				rank[id] = len(rank)
			}
		}
	}
	var providers []string
	byProvider := map[string][]Account{}
	for _, a := range accounts {
		if _, ok := byProvider[a.ProviderID]; !ok {
			providers = append(providers, a.ProviderID)
		}
		byProvider[a.ProviderID] = append(byProvider[a.ProviderID], a)
	}
	before := func(a, b string) bool {
		ra, aok := rank[a]
		rb, bok := rank[b]
		if aok && bok {
			return ra < rb
		}
		return aok && !bok
	}
	for i := 1; i < len(providers); i++ { // stable insertion sort
		for j := i; j > 0 && before(providers[j], providers[j-1]); j-- {
			providers[j], providers[j-1] = providers[j-1], providers[j]
		}
	}
	out := make([]Account, 0, len(accounts))
	for _, p := range providers {
		out = append(out, byProvider[p]...)
	}
	return out
}
