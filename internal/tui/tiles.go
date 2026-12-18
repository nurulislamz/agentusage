package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/nurulislamz/agentusage/internal/core"
)

const (
	tileMinWidth            = 30
	tileMinHeight           = 7 // minimum content lines inside a tile
	tileGapH                = 2 // horizontal gap between tiles
	tileGapV                = 1 // vertical gap between tile rows
	tilePadH                = 1 // horizontal padding inside tile
	tileBorderV             = 2 // top + bottom border lines
	tileBorderH             = 2 // left + right border chars
	tileMaxColumns          = 3
	tileMinMultiColumnWidth = 62
	tableLabelMaxLenWide    = 26
	tableLabelMaxLenNarrow  = 24
)

func tableLabelMaxLen(innerW int) int {
	if innerW < 60 {
		return tableLabelMaxLenNarrow
	}
	return tableLabelMaxLenWide
}

func (m Model) renderTile(snap core.UsageSnapshot, selected, modelMixExpanded bool, tileW, tileContentH, bodyOffset int) string {
	innerW := tileW - 2*tilePadH
	if innerW < 10 {
		innerW = 10
	}
	widget := dashboardWidget(snap.ProviderID)
	di := computeDisplayInfo(snap, widget, m.resolveHideCosts(snap), m.usageMode)
	provColor := ProviderColor(snap.ProviderID)
	accentSep := lipgloss.NewStyle().Foreground(provColor).Render(strings.Repeat("━", innerW))
	dimSep := surface1Style.Render(strings.Repeat("─", innerW))

	icon := StatusIcon(snap.Status)
	iconStr := lipgloss.NewStyle().Foreground(StatusColor(snap.Status)).Render(icon)
	nameStyle := tileNameStyle
	if selected {
		nameStyle = tileNameSelectedStyle
	}
	badge := SnapshotStatusBadge(snap)
	rightPart := badge
	if m.refreshing {
		frame := m.animFrame % len(SpinnerFrames)
		rightPart = lipgloss.NewStyle().Foreground(colorAccent).Render(SpinnerFrames[frame]) + " " + badge
	}
	rightW := lipgloss.Width(rightPart)

	act := ResolveRecentActivity(snap, m.viewNow())
	name := snap.AccountID
	maxName := innerW - rightW - 4
	if act.ActiveRecently {
		maxName -= 2
	}
	if maxName < 5 {
		maxName = 5
	}
	if len(name) > maxName {
		name = name[:maxName-1] + "…"
	}
	nameRendered := nameStyle.Render(name)
	if act.ActiveRecently {
		nameRendered += " " + RenderActivityDot()
	}
	hdrLeft := fmt.Sprintf("%s %s", iconStr, nameRendered)
	gap := innerW - lipgloss.Width(hdrLeft) - rightW
	if gap < 1 {
		gap = 1
	}
	hdrLine1 := hdrLeft + strings.Repeat(" ", gap) + rightPart

	header := []string{hdrLine1, accentSep}

	var timeStr string
	if m.refreshing {
		timeStr = lipgloss.NewStyle().Foreground(colorAccent).Bold(true).Render("Fetching...")
	} else {
		age := time.Since(snap.Timestamp)
		if age > 60*time.Second {
			timeStr = formatDuration(age) + " ago"
		} else if !snap.Timestamp.IsZero() {
			timeStr = snap.Timestamp.Format("15:04:05")
		}
	}
	footerLine := tileTimestampStyle.Render(timeStr)
	footer := []string{dimSep, footerLine}

	bodyBudget := -1
	if tileContentH > 0 {
		bodyBudget = tileContentH - len(header) - len(footer)
		if bodyBudget < 0 {
			bodyBudget = 0
		}
	}

	renderWithBody := func(body []string) string {
		if bodyBudget >= 0 {
			for len(body) < bodyBudget {
				body = append(body, "")
			}
		}

		all := make([]string, 0, len(header)+len(body)+len(footer))
		all = append(all, header...)
		all = append(all, body...)
		all = append(all, footer...)

		content := strings.Join(all, "\n")

		border := tileBorderStyle.Width(tileW)
		if selected {
			border = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(provColor).
				Padding(0, tilePadH).
				Width(tileW)
		}
		return border.Render(content)
	}

	if m.tileShouldRenderLoading(snap) {
		return renderWithBody(m.buildTileLoadingBody(innerW, bodyBudget, snap))
	}
	fullBody := m.cachedTileBodyLines(snap, widget, di, innerW, modelMixExpanded)

	if bodyBudget < 0 {
		return renderWithBody(fullBody)
	}

	maxOffset := len(fullBody) - bodyBudget
	if maxOffset < 0 {
		maxOffset = 0
	}
	offset := clamp(bodyOffset, 0, maxOffset)

	body := fullBody
	if offset > 0 && offset < len(fullBody) {
		body = fullBody[offset:]
	}
	if bodyBudget >= 0 && len(body) > bodyBudget {
		body = body[:bodyBudget]
	}

	if bodyBudget > 0 && len(fullBody) > bodyBudget && len(body) > 0 {
		bodyCopy := append([]string(nil), body...)
		if offset > 0 {
			bodyCopy[0] = dimStyle.Render("  ▲ more above")
		}
		if bar := renderVerticalScrollBarLine(innerW, offset, bodyBudget, len(fullBody)); bar != "" {
			bodyCopy[len(bodyCopy)-1] = bar
		} else if offset+bodyBudget < len(fullBody) {
			bodyCopy[len(bodyCopy)-1] = dimStyle.Render("  ▼ more below")
		}
		body = bodyCopy
	}

	return renderWithBody(body)
}

func buildEmptyTileSectionLines(sectionID core.DashboardStandardSection, widget core.DashboardWidget) []string {
	heading, message := emptyTileSectionContent(sectionID, widget)
	if heading == "" || message == "" {
		return nil
	}
	return []string{
		subtextBoldStyle.Render(heading),
		dimStyle.Render("  " + message),
	}
}

func emptyTileSectionContent(sectionID core.DashboardStandardSection, widget core.DashboardWidget) (heading string, message string) {
	switch sectionID {
	case core.DashboardSectionTopUsageProgress:
		return "Usage", "No usage data for this time range"
	case core.DashboardSectionModelBurn:
		return "Model Burn", "No model data for this time range"
	case core.DashboardSectionClientBurn:
		heading = "Client Burn"
		if strings.TrimSpace(widget.ClientCompositionHeading) != "" {
			heading = strings.TrimSpace(widget.ClientCompositionHeading)
		}
		return heading, "No client data for this time range"
	case core.DashboardSectionProjectBreakdown:
		return "Project Breakdown", "No project data for this time range"
	case core.DashboardSectionDailyUsage:
		return "Daily Usage", "No daily usage data for this time range"
	case core.DashboardSectionProviderBurn:
		return "Provider Burn", "No provider data for this time range"
	case core.DashboardSectionUpstreamProviders:
		return "Hosting Providers", "No hosting provider data for this time range"
	case core.DashboardSectionOtherData:
		return "Other Data", "No additional data for this time range"
	default:
		return "", ""
	}
}

func (m Model) tileShouldRenderLoading(snap core.UsageSnapshot) bool {
	switch snap.Status {
	case core.StatusError, core.StatusAuth, core.StatusLimited:
		return false
	}
	if len(snap.Metrics) > 0 || len(snap.ModelUsage) > 0 || len(snap.DailySeries) > 0 || len(snap.Resets) > 0 {
		return false
	}
	return true
}

func (m Model) buildTileLoadingBody(innerW, bodyBudget int, snap core.UsageSnapshot) []string {
	center := func(line string) string {
		lineW := lipgloss.Width(line)
		if lineW >= innerW {
			return line
		}
		pad := (innerW - lineW) / 2
		if pad < 0 {
			pad = 0
		}
		return strings.Repeat(" ", pad) + line
	}

	lines := m.brandedLoaderLines(innerW, snap.Message, "Syncing telemetry...")
	for i := range lines {
		lines[i] = center(lines[i])
	}
	if bodyBudget > len(lines) {
		padTop := (bodyBudget - len(lines)) / 2
		if padTop > 0 {
			padded := make([]string, 0, len(lines)+padTop)
			for i := 0; i < padTop; i++ {
				padded = append(padded, "")
			}
			padded = append(padded, lines...)
			lines = padded
		}
	}

	if bodyBudget > 0 && len(lines) > bodyBudget {
		lines = lines[:bodyBudget]
	}
	return lines
}
