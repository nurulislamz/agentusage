// Package theme has the colours of both dashboards.
package theme

import (
	_ "embed"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// Theme is one palette of "#RRGGBB" colours.
type Theme struct {
	Name     string `json:"name"`
	Base     string `json:"base"`
	Mantle   string `json:"mantle"`
	Surface0 string `json:"surface0"`
	Surface1 string `json:"surface1"`
	Surface2 string `json:"surface2"`
	Text     string `json:"text"`
	Subtext  string `json:"subtext"`
	Dim      string `json:"dim"`
	Accent   string `json:"accent"`
	Green    string `json:"green"`
	Yellow   string `json:"yellow"`
	Red      string `json:"red"`
}

//go:embed themes.json
var bundled []byte

// All returns the bundled themes, then the user's own: *.json files with the
// fields of Theme, in the themes folder next to the settings or a folder in
// AGENTUSAGE_THEME_DIR. One that has the name of another theme replaces it.
func All() []Theme {
	var themes []Theme
	_ = json.Unmarshal(bundled, &themes)
	for _, dir := range append([]string{filepath.Join(config.Dir(), "themes")}, filepath.SplitList(os.Getenv("AGENTUSAGE_THEME_DIR"))...) {
		files, _ := fs.Glob(os.DirFS(strings.TrimSpace(dir)), "*.json")
		for _, file := range files {
			t, err := load(filepath.Join(strings.TrimSpace(dir), file))
			if err != nil {
				core.Tracef("theme %s: %v", file, err)
			} else if i := index(themes, t.Name); i >= 0 {
				themes[i] = t
			} else {
				themes = append(themes, t)
			}
		}
	}
	return themes
}

func load(path string) (t Theme, err error) {
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &t)
	}
	for _, field := range []*string{&t.Name, &t.Base, &t.Mantle, &t.Surface0, &t.Surface1, &t.Surface2,
		&t.Text, &t.Subtext, &t.Dim, &t.Accent, &t.Green, &t.Yellow, &t.Red} {
		if *field = strings.TrimSpace(*field); *field == "" && err == nil {
			err = errors.New("a theme needs a name and all 12 colours")
		}
	}
	return t, err
}

func index(themes []Theme, name string) int {
	return slices.IndexFunc(themes, func(t Theme) bool { return strings.EqualFold(t.Name, strings.TrimSpace(name)) })
}

// Get returns the named theme, or the first when there is none.
func Get(name string) Theme { return Next(name, 0) }

// Next returns the theme that is delta places after the named one.
func Next(name string, delta int) Theme {
	themes := All()
	return themes[(max(index(themes, name), 0)+delta+len(themes))%len(themes)]
}
