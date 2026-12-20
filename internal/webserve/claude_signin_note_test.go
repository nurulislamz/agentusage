package webserve

import (
	"strings"
	"testing"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestClaudeSignInNote(t *testing.T) {
	old := hasClaudeSignIn
	defer func() { hasClaudeSignIn = old }()

	live := core.NewUsageSnapshot("claude_code", "acct")
	live.Metrics["usage_five_hour"] = core.Metric{Used: core.Float64Ptr(10)}
	dead := core.NewUsageSnapshot("claude_code", "acct")

	for _, tc := range []struct {
		name   string
		snap   core.UsageSnapshot
		signed bool
		want   string
	}{
		{"live with own sign-in", live, true, ""},
		{"live on borrowed login", live, false, "Claude Code's login"},
		{"quota unavailable", dead, true, "quota unavailable"},
	} {
		hasClaudeSignIn = func() bool { return tc.signed }
		got := claudeSignInNote(Envelope{Snapshots: []core.UsageSnapshot{tc.snap}})
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: note = %q, want %q", tc.name, got, tc.want)
		}
	}
}
