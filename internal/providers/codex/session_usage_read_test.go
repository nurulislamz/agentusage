package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindLastTokenCountDoesNotScanLargeHistoricalPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-large-prefix.jsonl")
	largeHistoricalLine := `{"type":"response_item","payload":{"type":"function_call_output","output":"` + strings.Repeat("x", maxScannerBufferSize) + `"}}` + "\n"
	latest := `{"timestamp":"2026-07-17T10:00:02Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":25,"window_minutes":300}}}}` + "\n"
	if err := os.WriteFile(path, []byte(largeHistoricalLine+latest), 0o644); err != nil {
		t.Fatalf("write session: %v", err)
	}

	payload, err := findLastTokenCount(path)
	if err != nil {
		t.Fatalf("findLastTokenCount() error: %v", err)
	}
	if payload == nil || payload.RateLimits == nil || payload.RateLimits.Primary == nil {
		t.Fatal("findLastTokenCount() returned no rate limits")
	}
	if got := payload.RateLimits.Primary.UsedPercent; got != 25 {
		t.Fatalf("used_percent = %v, want 25", got)
	}
}
