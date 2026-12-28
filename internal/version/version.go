package version

import (
	"regexp"
	"strings"
)

var (
	Version    = "dev"
	CommitHash = "unknown"
	BuildDate  = "unknown"

	releaseRe = regexp.MustCompile(`^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)
)

func String() string {
	return Version + " (" + CommitHash + ") built " + BuildDate
}

// IsRelease reports whether value is a stable vMAJOR.MINOR.PATCH version:
// no shorthand (v1.2), prerelease (-rc1) or build (+meta) suffix.
func IsRelease(value string) bool {
	return releaseRe.MatchString(strings.TrimSpace(value))
}
