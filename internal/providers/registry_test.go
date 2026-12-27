package providers

import (
	"testing"
)

func TestAllProviders_HaveUniqueAndConsistentIDs(t *testing.T) {
	seen := make(map[string]bool)
	for _, p := range AllProviders() {
		id := p.ID()
		if id == "" {
			t.Fatalf("provider %T has empty ID", p)
		}
		if seen[id] {
			t.Fatalf("duplicate provider ID %q", id)
		}
		seen[id] = true

		spec := p.Spec()
		if spec.ID != "" && spec.ID != id {
			t.Fatalf("provider %q spec.ID = %q, want %q", id, spec.ID, id)
		}
	}
	for _, id := range []string{"antigravity", "claude_code", "codex", "cursor"} {
		if !seen[id] {
			t.Errorf("missing provider %q", id)
		}
	}
}
