package core

// DashboardWidget says which of a provider's metrics the dashboards show.
type DashboardWidget struct {
	// GaugePriority lists the quota metrics to show, in display order.
	GaugePriority []string
	// MetricLabelOverrides maps metric keys to display names.
	MetricLabelOverrides map[string]string
}

// IsZero reports whether the widget was left unset.
func (w DashboardWidget) IsZero() bool {
	return len(w.GaugePriority) == 0 && len(w.MetricLabelOverrides) == 0
}

// DefaultDashboardWidget is used by providers that don't define their own.
func DefaultDashboardWidget() DashboardWidget {
	return DashboardWidget{
		GaugePriority: []string{"spend_limit", "plan_spend", "credits", "credit_balance"},
		MetricLabelOverrides: map[string]string{
			"plan_percent_used":    "Plan Used",
			"plan_total_spend_usd": "Total Plan Spend",
			"spend_limit":          "Spend Limit",
			"individual_spend":     "Individual Spend",
		},
	}
}
