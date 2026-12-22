package version

import (
	"strings"

	"golang.org/x/mod/semver"
)

var (
	Version    = "dev"
	CommitHash = "unknown"
	BuildDate  = "unknown"
)

func String() string {
	return Version + " (" + CommitHash + ") built " + BuildDate
}

// IsRelease reports whether value is a stable vMAJOR.MINOR.PATCH version:
// no shorthand (v1.2), prerelease (-rc1) or build (+meta) suffix.
func IsRelease(value string) bool {
	v := strings.TrimSpace(value)
	return semver.IsValid(v) && semver.Canonical(v) == v && semver.Prerelease(v) == ""
}
