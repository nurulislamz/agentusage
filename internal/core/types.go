package core

import (
	"maps"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Status string

const (
	StatusOK          Status = "OK"
	StatusNearLimit   Status = "NEAR_LIMIT"
	StatusLimited     Status = "LIMITED"
	StatusAuth        Status = "AUTH_REQUIRED"
	StatusUnsupported Status = "UNSUPPORTED"
	StatusError       Status = "ERROR"
	StatusUnknown     Status = "UNKNOWN"
)

type Metric struct {
	Limit     *float64 `json:"limit,omitempty"`
	Remaining *float64 `json:"remaining,omitempty"`
	Used      *float64 `json:"used,omitempty"`
	Unit      string   `json:"unit"`   // "requests", "tokens", "USD", "credits"
	Window    string   `json:"window"` // "1m", "1d", "month", "rolling-5h", etc.
}

// Percent returns the remaining percentage (0–100) or -1 if unknown.
// For used percentage, use MetricUsedPercent which is context-aware.
func (m Metric) Percent() float64 {
	if m.Limit != nil && m.Remaining != nil && *m.Limit > 0 {
		return (*m.Remaining / *m.Limit) * 100
	}
	if m.Limit != nil && m.Used != nil && *m.Limit > 0 {
		return ((*m.Limit - *m.Used) / *m.Limit) * 100
	}
	return -1
}

type UsageSnapshot struct {
	ProviderID  string               `json:"provider_id"`
	AccountID   string               `json:"account_id"`
	Timestamp   time.Time            `json:"timestamp"`
	Status      Status               `json:"status"`
	Metrics     map[string]Metric    `json:"metrics"`               // keys like "rpm", "tpm", "rpd"
	Resets      map[string]time.Time `json:"resets,omitempty"`      // e.g. "rpm_reset"
	Attributes  map[string]string    `json:"attributes,omitempty"`  // normalized provider/account metadata
	Diagnostics map[string]string    `json:"diagnostics,omitempty"` // non-fatal errors, warnings, probe/debug notes
	Raw         map[string]string    `json:"raw,omitempty"`         // provider metadata/debug bag (not for primary quota analytics)
	Message     string               `json:"message,omitempty"`     // human-readable summary
}

// DiagnosticQuotaAsOf is the Diagnostics key a provider sets (RFC 3339) when
// it reuses saved quota numbers because the live fetch failed. Its value is
// when those numbers were really fetched, unlike Timestamp, which is the poll.
const DiagnosticQuotaAsOf = "quota_as_of"

func NewUsageSnapshot(providerID, accountID string) UsageSnapshot {
	return UsageSnapshot{
		ProviderID:  providerID,
		AccountID:   accountID,
		Timestamp:   time.Now(),
		Metrics:     make(map[string]Metric),
		Resets:      make(map[string]time.Time),
		Attributes:  make(map[string]string),
		Diagnostics: make(map[string]string),
		Raw:         make(map[string]string),
	}
}

func NewAuthSnapshot(providerID, accountID, message string) UsageSnapshot {
	snap := NewUsageSnapshot(providerID, accountID)
	snap.Status = StatusAuth
	snap.Message = message
	return snap
}

func MergeAccounts(manual, autoDetected []AccountConfig) []AccountConfig {
	combined := append(manual, autoDetected...)
	if len(combined) == 0 {
		return combined
	}
	seen := make(map[string]struct{}, len(combined))
	out := make([]AccountConfig, 0, len(combined))
	for _, acct := range combined {
		if _, ok := seen[acct.ID]; ok {
			continue
		}
		seen[acct.ID] = struct{}{}
		out = append(out, acct)
	}
	return out
}

func (s *UsageSnapshot) EnsureMaps() {
	if s.Metrics == nil {
		s.Metrics = make(map[string]Metric)
	}
	if s.Resets == nil {
		s.Resets = make(map[string]time.Time)
	}
	if s.Attributes == nil {
		s.Attributes = make(map[string]string)
	}
	if s.Diagnostics == nil {
		s.Diagnostics = make(map[string]string)
	}
	if s.Raw == nil {
		s.Raw = make(map[string]string)
	}
}

func (s *UsageSnapshot) SetAttribute(key, value string) {
	if key == "" || value == "" {
		return
	}
	s.EnsureMaps()
	s.Attributes[key] = value
}

func (s *UsageSnapshot) SetDiagnostic(key, value string) {
	if key == "" || value == "" {
		return
	}
	s.EnsureMaps()
	s.Diagnostics[key] = value
}

// DeepClone returns a deep copy of the snapshot with all map and pointer
// fields fully independent from the original.
func (s UsageSnapshot) DeepClone() UsageSnapshot {
	clone := s
	clone.Metrics = deepCloneMetrics(s.Metrics)
	clone.Resets = maps.Clone(s.Resets)
	clone.Attributes = maps.Clone(s.Attributes)
	clone.Diagnostics = maps.Clone(s.Diagnostics)
	clone.Raw = maps.Clone(s.Raw)

	return clone
}

// DeepCloneSnapshots returns a deep copy of a snapshot map where each
// snapshot is independently deep-cloned.
func DeepCloneSnapshots(m map[string]UsageSnapshot) map[string]UsageSnapshot {
	if m == nil {
		return nil
	}
	out := make(map[string]UsageSnapshot, len(m))
	for k, v := range m {
		out[k] = v.DeepClone()
	}
	return out
}

func deepCloneMetrics(m map[string]Metric) map[string]Metric {
	if m == nil {
		return nil
	}
	out := make(map[string]Metric, len(m))
	for k, v := range m {
		out[k] = Metric{
			Limit:     cloneFloat64Ptr(v.Limit),
			Remaining: cloneFloat64Ptr(v.Remaining),
			Used:      cloneFloat64Ptr(v.Used),
			Unit:      v.Unit,
			Window:    v.Window,
		}
	}
	return out
}

func cloneFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func Float64Ptr(v float64) *float64 {
	return &v
}

func MetricUsedPercent(key string, m Metric) float64 {
	if m.Unit == "%" && m.Used != nil {
		return *m.Used
	}
	if m.Unit == "%" && m.Remaining != nil {
		return 100 - *m.Remaining
	}
	if m.Limit != nil && m.Remaining != nil && *m.Limit > 0 {
		return (*m.Limit - *m.Remaining) / *m.Limit * 100
	}
	if m.Limit != nil && m.Used != nil && *m.Limit > 0 {
		return *m.Used / *m.Limit * 100
	}
	return -1
}

var prettifyKeyOverrides = map[string]string{
	"plan_percent_used":    "Plan Used",
	"plan_total_spend_usd": "Total Plan Spend",
	"spend_limit":          "Spend Limit",
	"individual_spend":     "Individual Spend",
	"context_window":       "Context Window",
}

func MetricLabel(widget DashboardWidget, key string) string {
	if widget.MetricLabelOverrides != nil {
		if label, ok := widget.MetricLabelOverrides[key]; ok && label != "" {
			return NormalizeMetricLabel(label)
		}
	}
	return NormalizeMetricLabel(PrettifyMetricKey(key))
}

func NormalizeMetricLabel(label string) string {
	label = strings.TrimSpace(label)
	if label == "" {
		return label
	}

	replacements := []struct {
		old string
		new string
	}{
		{"5h Block", "Usage 5h"},
		{"5-Hour Usage", "Usage 5h"},
		{"5h Usage", "Usage 5h"},
		{"7-Day Usage", "Usage 7d"},
		{"7d Usage", "Usage 7d"},
	}
	for _, repl := range replacements {
		label = strings.ReplaceAll(label, repl.old, repl.new)
	}
	return label
}

func PrettifyMetricKey(key string) string {
	if label, ok := prettifyKeyOverrides[key]; ok {
		return label
	}
	parts := strings.Split(key, "_")
	for i, p := range parts {
		if len(p) > 0 {
			r, size := utf8.DecodeRuneInString(p)
			parts[i] = string(unicode.ToUpper(r)) + p[size:]
		}
	}
	result := strings.Join(parts, " ")
	for _, pair := range [][2]string{
		{"Usd", "USD"}, {"Rpm", "RPM"}, {"Tpm", "TPM"},
		{"Rpd", "RPD"}, {"Tpd", "TPD"}, {"Api", "API"},
	} {
		result = strings.ReplaceAll(result, pair[0], pair[1])
	}
	return result
}

const QuotaNearLimitPercent = 15.0

// EffectiveStatus returns the status that should be shown for a snapshot.
// Explicit provider status (such as OK, LIMITED, AUTH) is preserved.
// When telemetry has quota metrics but no persisted status, infer health
// from the tightest quota bucket.
func EffectiveStatus(snap UsageSnapshot) Status {
	if snap.Status != "" && snap.Status != StatusUnknown {
		return snap.Status
	}
	if status, ok := InferStatusFromQuotaMetrics(snap); ok {
		return status
	}
	return snap.Status
}

func isQuotaOrLimitMetric(key string, met Metric) bool {
	k := strings.ToLower(key)
	if strings.Contains(k, "success_rate") || strings.Contains(k, "hit_ratio") ||
		strings.Contains(k, "percentage_tracked") || strings.Contains(k, "ai_code_percentage") {
		return false
	}
	if strings.HasPrefix(k, "quota") || strings.HasPrefix(k, "rate_limit") ||
		strings.HasPrefix(k, "plan_") || strings.HasPrefix(k, "cursor_plan") {
		return true
	}
	if k == "rpm" || k == "tpm" || k == "rpd" || k == "tpd" {
		return true
	}
	if strings.Contains(k, "subscription") || strings.Contains(k, "credits") ||
		strings.Contains(k, "budget") || strings.Contains(k, "limit") {
		return true
	}
	if strings.Contains(k, "usage") && (strings.Contains(k, "weekly") || strings.Contains(k, "monthly") ||
		strings.Contains(k, "five_hour") || strings.Contains(k, "5h") || strings.Contains(k, "rolling")) {
		return true
	}
	if met.Window != "" && (met.Remaining != nil || (met.Limit != nil && *met.Limit > 0)) {
		return true
	}
	return false
}

func InferStatusFromQuotaMetrics(snap UsageSnapshot) (Status, bool) {
	worst := -1.0
	found := false
	for key, met := range snap.Metrics {
		if !isQuotaOrLimitMetric(key, met) {
			continue
		}
		rem := -1.0
		if met.Remaining != nil {
			if met.Limit != nil && *met.Limit > 0 {
				rem = (*met.Remaining / *met.Limit) * 100
			} else {
				rem = *met.Remaining
			}
		} else if met.Used != nil {
			if met.Limit != nil && *met.Limit > 0 {
				rem = (1.0 - (*met.Used / *met.Limit)) * 100
			} else if met.Unit == "%" || met.Unit == "percent" {
				rem = 100 - *met.Used
			}
		} else if pct := met.Percent(); pct >= 0 {
			rem = pct
		}
		if rem < 0 {
			rem = 0
		}
		if rem > 100 {
			rem = 100
		}
		if !found || rem < worst {
			worst = rem
			found = true
		}
	}
	if !found {
		return "", false
	}
	if worst <= 0.5 {
		return StatusLimited, true
	}
	if worst < QuotaNearLimitPercent {
		return StatusNearLimit, true
	}
	return StatusOK, true
}

// ResolveHideCosts decides whether to suppress monetary metrics for a
// snapshot.
//
// Resolution order (most specific wins):
//  1. perAccount (DashboardProviderConfig.HideCosts) if non-nil
//  2. global (DashboardConfig.HideCosts) if non-nil
//  3. plan-aware auto policy derived from snapshot signals
//
// Returns true if costs should be hidden.
func ResolveHideCosts(snap UsageSnapshot, perAccount *bool, global *bool) bool {
	if perAccount != nil {
		return *perAccount
	}
	if global != nil {
		return *global
	}
	return autoHideCosts(snap)
}

// autoHideCosts implements the plan-aware default policy.
//
// Subscription / fixed-rate plans hide cost figures because the API-derived
// dollar amounts are not actually billed to the user; pay-as-you-go and BYOK
// accounts show costs.
func autoHideCosts(snap UsageSnapshot) bool {
	if snap.Raw == nil {
		return false
	}
	switch snap.ProviderID {
	case "claude_code":
		// Costs stay visible even on Pro/Max: the card labels them as
		// API-equivalent estimates, which is the useful "value used" signal
		// for a flat-rate plan. Users can opt out with hide_costs.
		return false
	case "codex":
		plan := strings.ToLower(strings.TrimSpace(snap.Raw["plan_type"]))
		switch plan {
		case "plus", "pro", "team", "enterprise":
			return true
		}
		return false
	case "copilot":
		plan := strings.ToLower(strings.TrimSpace(snap.Raw["copilot_plan"]))
		switch plan {
		case "individual", "business", "enterprise":
			return true
		}
		return false
	case "zai":
		plan := strings.ToLower(strings.TrimSpace(snap.Raw["plan_type"]))
		return strings.Contains(plan, "glm_coding_plan")
	}
	return false
}
