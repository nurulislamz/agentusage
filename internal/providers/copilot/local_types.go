package copilot

type quotaSnapshotEntry struct {
	EntitlementRequests int     `json:"entitlementRequests"`
	UsedRequests        int     `json:"usedRequests"`
	RemainingPercentage float64 `json:"remainingPercentage"`
	ResetDate           string  `json:"resetDate"`
}

type assistantUsageData struct {
	QuotaSnapshots map[string]quotaSnapshotEntry `json:"quotaSnapshots"`
}
