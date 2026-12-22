package version

import (
	"strconv"
	"strings"
)

// IsRelease reports whether value is a stable vMAJOR.MINOR.PATCH version.
func IsRelease(value string) bool {
	_, _, _, ok := parseRelease(strings.TrimSpace(value))
	return ok
}

// CompareRelease compares two stable release versions. Both must already be
// canonical vMAJOR.MINOR.PATCH strings.
func CompareRelease(a, b string) int {
	amaj, amin, apatch, aok := parseRelease(a)
	bmaj, bmin, bpatch, bok := parseRelease(b)
	if !aok || !bok {
		return 0
	}
	switch {
	case amaj != bmaj:
		return cmpInt(amaj, bmaj)
	case amin != bmin:
		return cmpInt(amin, bmin)
	default:
		return cmpInt(apatch, bpatch)
	}
}

func parseRelease(value string) (major, minor, patch int, ok bool) {
	if !strings.HasPrefix(value, "v") {
		return 0, 0, 0, false
	}
	rest := value[1:]
	if rest == "" || strings.ContainsAny(rest, "-+") {
		return 0, 0, 0, false
	}
	parts := strings.Split(rest, ".")
	if len(parts) != 3 {
		return 0, 0, 0, false
	}
	nums := [3]int{}
	for i, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return 0, 0, 0, false
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return 0, 0, 0, false
		}
		nums[i] = n
	}
	return nums[0], nums[1], nums[2], true
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}
