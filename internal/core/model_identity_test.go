package core

import "testing"

func TestNormalizeCanonicalModel_ClaudeLineage(t *testing.T) {
	cfg := DefaultModelNormalizationConfig()
	got := normalizeCanonicalModel("cursor", "claude-4.6-opus-high-thinking", cfg)

	if got.LineageID != "anthropic/claude-opus-4.6" {
		t.Fatalf("lineage = %q, want anthropic/claude-opus-4.6", got.LineageID)
	}
	if got.Canonical != "anthropic/claude-opus-4.6" {
		t.Fatalf("canonical = %q, want anthropic/claude-opus-4.6", got.Canonical)
	}
	if got.Confidence < 0.9 {
		t.Fatalf("confidence = %.2f, want >= 0.9", got.Confidence)
	}
}

func TestNormalizeCanonicalModel_OverrideWins(t *testing.T) {
	cfg := DefaultModelNormalizationConfig()
	cfg.Overrides = []ModelNormalizationOverride{
		{
			Provider:         "cursor",
			RawModelID:       "claude-4.6-opus-high-thinking",
			CanonicalLineage: "anthropic/claude-opus-4.6",
			CanonicalRelease: "anthropic/claude-opus-4.6@20260219",
			CanonicalModel:   "anthropic/claude-opus-4.6",
		},
	}

	got := normalizeCanonicalModel("cursor", "claude-4.6-opus-high-thinking", cfg)
	if got.LineageID != "anthropic/claude-opus-4.6" {
		t.Fatalf("lineage = %q", got.LineageID)
	}
	if got.ReleaseID != "anthropic/claude-opus-4.6@20260219" {
		t.Fatalf("release = %q", got.ReleaseID)
	}
	if got.Confidence != 1 {
		t.Fatalf("confidence = %.2f, want 1", got.Confidence)
	}
	if got.Reason != "override" {
		t.Fatalf("reason = %q, want override", got.Reason)
	}
	if got.Canonical != "anthropic/claude-opus-4.6" {
		t.Fatalf("canonical = %q, want anthropic/claude-opus-4.6", got.Canonical)
	}
}
