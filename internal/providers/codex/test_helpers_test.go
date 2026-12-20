package codex

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestMain(m *testing.M) {
	fetchCodexRateLimitsRPC = func(_ context.Context, _ core.AccountConfig, _ string) (codexCLIRateLimitsResult, error) {
		return codexCLIRateLimitsResult{}, errors.New("cli rate limits disabled in tests")
	}
	os.Exit(m.Run())
}
