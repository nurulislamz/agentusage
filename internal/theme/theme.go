// Package theme holds the colour palettes shared by the terminal and web
// dashboards: a bundled catalog plus user themes loaded from disk.
package theme

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// AGENTUSAGE_THEME_DIR can point to one or more additional theme directories
// (colon-separated).
const themeDirEnvVar = "AGENTUSAGE_THEME_DIR"

//go:embed bundled_themes/*.json
var bundledThemesFS embed.FS

// Color is a hex colour such as "#1E2235".
type Color = string

// Theme is one named palette.
//
// External themes can be defined as JSON files with matching snake_case fields,
// for example: {"name":"My Theme","base":"#111111",...}.
type Theme struct {
	Name string `json:"name"`

	Base     Color `json:"base"`
	Mantle   Color `json:"mantle"`
	Surface0 Color `json:"surface0"`
	Surface1 Color `json:"surface1"`
	Surface2 Color `json:"surface2"`

	Text    Color `json:"text"`
	Subtext Color `json:"subtext"`
	Dim     Color `json:"dim"`

	Accent Color `json:"accent"`
	Green  Color `json:"green"`
	Yellow Color `json:"yellow"`
	Red    Color `json:"red"`
}

// themeMu guards the catalog and the active index.
var (
	themeMu        sync.RWMutex
	themes         []Theme
	activeThemeIdx int
)

func init() {
	themes = loadDefaultThemes()
	activeThemeIdx = 0
}

// defaultTheme is the single hardcoded fallback theme — a custom deep-space
// palette with vibrant accent colors designed for high contrast and readability.
func defaultTheme() Theme {
	return Theme{
		Name: "Deep Space",
		Base: "#0C0E16", Mantle: "#080A11",
		Surface0: "#161928", Surface1: "#1E2235", Surface2: "#2A2F47",
		Text: "#E4E6F0", Subtext: "#B0B4C8", Dim: "#727899",
		Accent: "#7EB8F7", Green: "#59D4A0", Yellow: "#F0C75E", Red: "#F06A7A",
	}
}

// loadDefaultThemes returns the default theme plus all bundled JSON themes.
func loadDefaultThemes() []Theme {
	loaded, _ := loadThemesFromFS(bundledThemesFS, "bundled_themes", "bundled_themes")
	return append([]Theme{defaultTheme()}, loaded...)
}

func (t *Theme) colorFields() []struct {
	name string
	val  *Color
} {
	return []struct {
		name string
		val  *Color
	}{
		{"base", &t.Base}, {"mantle", &t.Mantle},
		{"surface0", &t.Surface0}, {"surface1", &t.Surface1}, {"surface2", &t.Surface2},
		{"text", &t.Text}, {"subtext", &t.Subtext}, {"dim", &t.Dim},
		{"accent", &t.Accent}, {"green", &t.Green}, {"yellow", &t.Yellow}, {"red", &t.Red},
	}
}

func normalizeTheme(in Theme) Theme {
	in.Name = strings.TrimSpace(in.Name)
	for _, f := range in.colorFields() {
		*f.val = strings.TrimSpace(*f.val)
	}
	return in
}

func (t Theme) validate() error {
	if strings.TrimSpace(t.Name) == "" {
		return fmt.Errorf("missing required field: name")
	}
	var missing []string
	for _, f := range t.colorFields() {
		if strings.TrimSpace(*f.val) == "" {
			missing = append(missing, f.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required color fields: %s", strings.Join(missing, ", "))
	}
	return nil
}

func themeSearchDirs(configDir string) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		clean := filepath.Clean(path)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}

	if strings.TrimSpace(configDir) != "" {
		add(filepath.Join(configDir, "themes"))
	}
	if env := strings.TrimSpace(os.Getenv(themeDirEnvVar)); env != "" {
		for _, part := range strings.Split(env, string(os.PathListSeparator)) {
			add(part)
		}
	}
	return out
}

func loadThemesFromFS(fsys fs.FS, dir, labelDir string) ([]Theme, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read theme dir %s: %w", labelDir, err)
	}

	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name()) < strings.ToLower(entries[j].Name())
	})

	loaded := make([]Theme, 0, len(entries))
	var errs []error
	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".json") {
			continue
		}

		fsPath := entry.Name()
		if dir != "." {
			fsPath = dir + "/" + entry.Name()
		}
		labelPath := filepath.Join(labelDir, entry.Name())

		data, readErr := fs.ReadFile(fsys, fsPath)
		if readErr != nil {
			errs = append(errs, fmt.Errorf("read %s: %w", labelPath, readErr))
			continue
		}

		var t Theme
		if unmarshalErr := json.Unmarshal(data, &t); unmarshalErr != nil {
			errs = append(errs, fmt.Errorf("parse %s: %w", labelPath, unmarshalErr))
			continue
		}

		t = normalizeTheme(t)
		if validateErr := t.validate(); validateErr != nil {
			errs = append(errs, fmt.Errorf("validate %s: %w", labelPath, validateErr))
			continue
		}
		loaded = append(loaded, t)
	}

	return loaded, errors.Join(errs...)
}

func mergeThemes(base, extra []Theme) []Theme {
	if len(extra) == 0 {
		return base
	}
	merged := append([]Theme(nil), base...)
	indexByName := make(map[string]int, len(merged))
	for i, t := range merged {
		indexByName[strings.ToLower(strings.TrimSpace(t.Name))] = i
	}
	for _, t := range extra {
		k := strings.ToLower(strings.TrimSpace(t.Name))
		if i, ok := indexByName[k]; ok {
			merged[i] = t
			continue
		}
		indexByName[k] = len(merged)
		merged = append(merged, t)
	}
	return merged
}

func setActiveThemeByNameLocked(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || len(themes) == 0 {
		return false
	}
	for i, t := range themes {
		if t.Name == name {
			activeThemeIdx = i
			return true
		}
	}
	needle := strings.ToLower(name)
	for i, t := range themes {
		if strings.ToLower(t.Name) == needle {
			activeThemeIdx = i
			return true
		}
	}
	return false
}

// LoadThemes reloads the theme catalog from the default theme, bundled themes,
// plus external theme files from <configDir>/themes and AGENTUSAGE_THEME_DIR.
func LoadThemes(configDir string) error {
	themeMu.Lock()
	defer themeMu.Unlock()

	currentName := ""
	if len(themes) > 0 && activeThemeIdx >= 0 && activeThemeIdx < len(themes) {
		currentName = themes[activeThemeIdx].Name
	}

	nextThemes := loadDefaultThemes()
	var errs []error
	for _, dir := range themeSearchDirs(configDir) {
		loaded, err := loadThemesFromFS(os.DirFS(dir), ".", dir)
		if err != nil {
			errs = append(errs, err)
		}
		nextThemes = mergeThemes(nextThemes, loaded)
	}

	themes = nextThemes
	if !setActiveThemeByNameLocked(currentName) {
		activeThemeIdx = 0
	}

	return errors.Join(errs...)
}

func AvailableThemeNames() []string {
	themeMu.RLock()
	defer themeMu.RUnlock()

	out := make([]string, len(themes))
	for i, t := range themes {
		out[i] = t.Name
	}
	return out
}

func ActiveTheme() Theme {
	themeMu.RLock()
	defer themeMu.RUnlock()
	if len(themes) == 0 {
		return Theme{Name: "Theme"}
	}
	if activeThemeIdx < 0 || activeThemeIdx >= len(themes) {
		return themes[0]
	}
	return themes[activeThemeIdx]
}

func cycleTheme(delta int) string {
	themeMu.Lock()
	defer themeMu.Unlock()

	if len(themes) == 0 {
		return ""
	}
	activeThemeIdx = (activeThemeIdx + delta + len(themes)) % len(themes)
	return themes[activeThemeIdx].Name
}

func CycleTheme() string         { return cycleTheme(1) }
func CycleThemeBackward() string { return cycleTheme(-1) }

func SetThemeByName(name string) bool {
	themeMu.Lock()
	defer themeMu.Unlock()
	return setActiveThemeByNameLocked(name)
}
