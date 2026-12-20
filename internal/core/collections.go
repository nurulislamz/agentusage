package core

import (
	"sort"
	"strings"

	"github.com/samber/lo"
)

func SortedCompactStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	compact := lo.FilterMap(values, func(value string, _ int) (string, bool) {
		trimmed := strings.TrimSpace(value)
		return trimmed, trimmed != ""
	})
	if len(compact) == 0 {
		return nil
	}
	result := lo.Uniq(compact)
	sort.Strings(result)
	return result
}

func SortedStringKeys[V any](values map[string]V) []string {
	if len(values) == 0 {
		return nil
	}
	keys := lo.Keys(values)
	sort.Strings(keys)
	return keys
}

// FirstNonEmpty returns the first non-blank string from values (trimmed).
func FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
