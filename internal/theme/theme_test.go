package theme

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func addTheme(t *testing.T, dir, file, name, accent string) {
	t.Helper()
	text := `{"name":"` + name + `","base":"#111111","mantle":"#161616","surface0":"#232323","surface1":"#303030","surface2":"#424242",` +
		`"text":"#E8E8E8","subtext":"#BDBDBD","dim":"#7F7F7F","accent":"` + accent + `","green":"#ABABAB","yellow":"#9A9A9A","red":"#878787"}`
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBundledThemes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	themes, seen := All(), map[string]bool{}
	if len(themes) != 23 || themes[0].Name != "Deep Space" {
		t.Fatalf("%d themes, the first is %q", len(themes), themes[0].Name)
	}
	colour := regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
	for _, th := range themes {
		name := strings.ToLower(th.Name)
		if name == "" || seen[name] || regexp.MustCompile(`claude|opencode|cursor|copilot|gemini`).MatchString(name) {
			t.Errorf("bad or repeated name %q", th.Name)
		}
		seen[name] = true
		for _, c := range []string{th.Base, th.Mantle, th.Surface0, th.Surface1, th.Surface2, th.Text, th.Subtext, th.Dim, th.Accent, th.Green, th.Yellow, th.Red} {
			if !colour.MatchString(c) {
				t.Errorf("%s has the colour %q", th.Name, c)
			}
		}
	}
	for _, name := range []string{"gruvbox", "catppuccin mocha", "dracula", "nord", "grayscale"} {
		if !seen[name] {
			t.Errorf("no %s", name)
		}
	}
}

func TestUserThemes(t *testing.T) {
	home, extra := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENTUSAGE_THEME_DIR", "/nowhere: "+extra+" ")
	dir := filepath.Join(home, ".config", "agentusage", "themes")
	addTheme(t, dir, "mine.json", "Mine", " #FAFAFA ")
	addTheme(t, dir, "gruvbox.json", "GRUVBOX", "#FFFFFF")
	addTheme(t, dir, "no-accent.json", "No Accent", " ")
	addTheme(t, dir, "broken.json", `"`, "")
	addTheme(t, dir, "notes.txt", "Notes", "#FFFFFF")
	addTheme(t, extra, "extra.json", "Extra", "#F0F0F0")

	if n := len(All()); n != 25 {
		t.Errorf("%d themes, want the 23 bundled ones plus Mine and Extra", n)
	}
	for name, accent := range map[string]string{"mine": "#FAFAFA", "Gruvbox": "#FFFFFF", " Extra ": "#F0F0F0"} {
		if got := Get(name); got.Accent != accent {
			t.Errorf("Get(%q) = %+v, want accent %s", name, got, accent)
		}
	}
	for _, name := range []string{"No Accent", "Notes", ""} {
		if got := Get(name); got.Name != "Deep Space" {
			t.Errorf("Get(%q) = %q, want the first theme", name, got.Name)
		}
	}
}

func TestNextWrapsAround(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	themes := All()
	first, second, last := themes[0].Name, themes[1].Name, themes[len(themes)-1].Name
	for _, step := range []struct {
		from  string
		delta int
		want  string
	}{{first, 1, second}, {second, -1, first}, {first, -1, last}, {last, 1, first}} {
		if got := Next(step.from, step.delta).Name; got != step.want {
			t.Errorf("Next(%s, %d) = %s, want %s", step.from, step.delta, got, step.want)
		}
	}
}
