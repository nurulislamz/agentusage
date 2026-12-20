package webserve

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// Hidden accounts aren't collected, so Show must fetch the account itself
// rather than redraw from a cache that can't contain it.
func TestShowFetchesHiddenAccountImmediately(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fetchErr error
	}{{"fetched", nil}, {"fetch fails", errors.New("daemon offline")}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Dashboard.Providers = []config.DashboardProviderConfig{{AccountID: "box-a", Enabled: true}, {AccountID: "box-b", Enabled: false}}
			srv := testServer(t, Options{Demo: true, Config: &cfg})
			srv.collector.snapshotFetch = func(_ context.Context, refresh bool, accountID string) ([]core.UsageSnapshot, string, error) {
				a := core.NewUsageSnapshot("antigravity", "box-a")
				a.Status = core.StatusOK
				if !refresh {
					return []core.UsageSnapshot{a}, "stub", nil
				}
				if accountID != "box-b" {
					t.Errorf("refreshed %q, want box-b", accountID)
				}
				b := core.NewUsageSnapshot("antigravity", "box-b")
				b.Status = core.StatusOK
				return []core.UsageSnapshot{a, b}, "stub", tc.fetchErr
			}
			if body := getHTML(t, srv, "/partial/app?layout=matrix").Body.String(); strings.Contains(body, ">box-b<") {
				t.Fatal("box-b should start hidden")
			}
			w := postForm(t, srv, "/actions/providers", "op=show&account_id=box-b")
			if w.Code != http.StatusOK {
				t.Fatalf("show status = %d", w.Code)
			}
			app, _, _ := strings.Cut(w.Body.String(), `id="providers-content"`)
			waiting := strings.Contains(app, "waiting for its first update")
			if tc.fetchErr == nil && (!strings.Contains(app, `matrix-app-title">box-b<`) && !strings.Contains(app, `class="name">box-b<`) || waiting) {
				t.Error("box-b missing from the dashboard right after Show")
			}
			if tc.fetchErr != nil && (!waiting || !strings.Contains(app, "box-a")) {
				t.Error("failed fetch should keep the other accounts and say it is waiting")
			}
		})
	}
}
