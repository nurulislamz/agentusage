package view

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

func formatUSD(v float64) string {
	switch {
	case math.Abs(v) >= 1000:
		return "$" + formatNumber(v)
	case math.Abs(v) >= 0.01 || v == 0:
		return fmt.Sprintf("$%.2f", v)
	default:
		return fmt.Sprintf("$%.4f", v)
	}
}

func formatTokens(v float64) string { return formatNumber(v) + " tok" }

func formatCount(v float64, unit string) string {
	if v == 1 && strings.HasSuffix(unit, "s") && unit != "req" {
		unit = strings.TrimSuffix(unit, "s")
	}
	return formatNumber(v) + " " + unit
}

// formatNumber renders a count compactly: 950, 12.3k, 4.5M.
func formatNumber(v float64) string {
	a := math.Abs(v)
	switch {
	case a >= 1e9:
		return trimZero(fmt.Sprintf("%.1f", v/1e9)) + "B"
	case a >= 1e6:
		return trimZero(fmt.Sprintf("%.1f", v/1e6)) + "M"
	case a >= 1e3:
		return trimZero(fmt.Sprintf("%.1f", v/1e3)) + "k"
	case a == math.Trunc(a):
		return strconv.FormatFloat(v, 'f', 0, 64)
	default:
		return trimZero(fmt.Sprintf("%.2f", v))
	}
}

func formatPercent(p float64) string {
	if p >= 10 || p == math.Trunc(p) {
		return strconv.FormatFloat(math.Round(p), 'f', 0, 64)
	}
	return trimZero(fmt.Sprintf("%.1f", p))
}

func trimZero(s string) string {
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

func unitSuffix(unit string) string {
	switch unit {
	case "", "count":
		return ""
	}
	return " " + unit
}

func countWithUnit(v float64, unit string) string {
	if unit == "" || unit == "count" {
		return formatNumber(v)
	}
	return formatCount(v, unit)
}

// formatDuration renders a countdown with its two largest units: 9d 4h, 1h 4m.
func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	default:
		return fmt.Sprintf("%dm", mins)
	}
}

// modelName shows a metric-key model ID in its usual dashed form.
func modelName(name string) string {
	n := strings.ReplaceAll(strings.TrimSpace(name), "_", "-")
	switch strings.ToLower(n) {
	case "unattributed":
		return "Unattributed"
	case "default":
		return "default (auto)"
	}
	return n
}

var nameAcronyms = map[string]string{
	"cli": "CLI", "ide": "IDE", "api": "API", "mcp": "MCP", "ai": "AI",
	"css": "CSS", "html": "HTML", "sql": "SQL", "json": "JSON", "yaml": "YAML", "toml": "TOML", "php": "PHP", "xml": "XML",
}

// titleName turns a snake_case identifier into "Title Case".
func titleName(name string) string {
	parts := strings.FieldsFunc(strings.TrimSpace(name), func(r rune) bool { return r == '_' || r == '-' || r == ' ' })
	for i, p := range parts {
		if a, ok := nameAcronyms[strings.ToLower(p)]; ok {
			parts[i] = a
		} else if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	if len(parts) == 0 {
		return "Unknown"
	}
	return strings.Join(parts, " ")
}
