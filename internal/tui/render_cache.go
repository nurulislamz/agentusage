package tui

type detailRenderCacheEntry struct {
}

func (m *Model) invalidateTileBodyCache() {
	m.tileBodyCache = make(map[string][]string)
}

func (m *Model) invalidateDetailCache() {
	m.detailCache = detailRenderCacheEntry{}
}

func (m *Model) invalidateRenderCaches() {
	m.invalidateTileBodyCache()
	m.invalidateAnalyticsCache()
	m.invalidateDetailCache()
}
