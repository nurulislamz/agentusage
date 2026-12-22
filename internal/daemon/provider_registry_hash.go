package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
)

// ProviderRegistryHash returns a stable fingerprint for the set of registered providers.
func ProviderRegistryHash() string {
	all := providers.AllProviders()
	if len(all) == 0 {
		return ""
	}

	rawIDs := make([]string, 0, len(all))
	for _, provider := range all {
		id := strings.TrimSpace(provider.ID())
		if id == "" {
			id = strings.TrimSpace(provider.Spec().ID)
		}
		rawIDs = append(rawIDs, id)
	}
	ids := core.SortedCompactStrings(rawIDs)
	if len(ids) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	return hex.EncodeToString(sum[:])
}
