package version

import "testing"

func TestIsRelease(t *testing.T) {
	for input, want := range map[string]bool{
		"v0.4.0":                   true,
		"  v1.2.3  ":               true,
		"v10.20.30":                true,
		"dev":                      false,
		"v0.4.0-11-g0aa98a4-dirty": false,
		"v1.2.3+build":             false,
		"v0.4":                     false,
		"v1":                       false,
		"0.4.0":                    false,
		"v01.2.3":                  false,
		"":                         false,
	} {
		if got := IsRelease(input); got != want {
			t.Errorf("IsRelease(%q) = %v, want %v", input, got, want)
		}
	}
}
