package webserve

import (
	"strings"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/theme"
	"github.com/nurulislamz/agentusage/internal/view"
)

// buildViews builds the dashboard panels and the active theme palette.
func buildViews(opts Options, snaps []core.UsageSnapshot) ([]view.Account, ThemeTokens) {
	cfg := configOrDefault(opts)
	if name := strings.TrimSpace(core.FirstNonEmpty(opts.Theme, cfg.Theme)); name != "" {
		theme.SetThemeByName(name)
	}
	vo := view.OptionsFromConfig(cfg)
	if opts.Now != nil {
		vo.Now = opts.Now()
	}
	return view.BuildAll(view.Visible(cfg, snaps), vo), themeTokens(theme.ActiveTheme())
}

func themeTokens(t theme.Theme) ThemeTokens {
	return ThemeTokens{
		Name: t.Name, Icon: t.Icon,
		Base: t.Base, Mantle: t.Mantle,
		Surface0: t.Surface0, Surface1: t.Surface1, Surface2: t.Surface2,
		Text: t.Text, Subtext: t.Subtext, Dim: t.Dim,
		Accent: t.Accent, Blue: t.Blue, Sapphire: t.Sapphire,
		Green: t.Green, Yellow: t.Yellow, Red: t.Red, Peach: t.Peach,
		Teal: t.Teal, Lavender: t.Lavender, Mauve: t.Mauve,
	}
}

func configOrDefault(opts Options) config.Config {
	if opts.Config != nil {
		return *opts.Config
	}
	cfg := config.DefaultConfig()
	if opts.TimeWindow != "" {
		cfg.Data.TimeWindow = opts.TimeWindow
	}
	if opts.Theme != "" {
		cfg.Theme = opts.Theme
	}
	if opts.UsageMode != "" {
		cfg.Dashboard.UsageMode = opts.UsageMode
	}
	if opts.WarnThreshold > 0 {
		cfg.UI.WarnThreshold = opts.WarnThreshold
	}
	if opts.CritThreshold > 0 {
		cfg.UI.CritThreshold = opts.CritThreshold
	}
	if opts.RefreshSeconds > 0 {
		cfg.UI.RefreshIntervalSeconds = opts.RefreshSeconds
	}
	return cfg
}
