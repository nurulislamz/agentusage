package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestService_FullIntegration(t *testing.T) {
	tempDir := t.TempDir()
	snapsPath := filepath.Join(tempDir, "snapshots.json")
	socketPath := filepath.Join(tempDir, "daemon.sock")

	cfg := Config{
		SocketPath:    socketPath,
		SnapshotsPath: snapsPath,
		PollInterval:  10 * time.Minute,
		Verbose:       true,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	svc, err := startService(ctx, cfg)
	if err != nil {
		t.Fatalf("startService error: %v", err)
	}
	defer svc.Close()

	usedVal := 12.50
	limitVal := 100.00
	snap := core.UsageSnapshot{
		ProviderID: "openrouter",
		AccountID:  "openrouter-main",
		Timestamp:  time.Now().UTC(),
		Status:     core.StatusOK,
		Metrics: map[string]core.Metric{
			"credits": {
				Used:   &usedVal,
				Limit:  &limitVal,
				Unit:   "USD",
				Window: "1d",
			},
		},
	}

	svc.storePollState("openrouter-main", snap)
	if err := svc.persistSnapshots(); err != nil {
		t.Fatalf("persistSnapshots error: %v", err)
	}

	// Health
	reqHealth := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	wHealth := httptest.NewRecorder()
	svc.handleHealth(wHealth, reqHealth)
	if wHealth.Code != http.StatusOK {
		t.Errorf("handleHealth code = %d", wHealth.Code)
	}

	// ReadModel POST
	rmReq := ReadModelRequest{
		Accounts: []ReadModelAccount{
			{AccountID: "openrouter-main", ProviderID: "openrouter"},
		},
	}
	rmBody, _ := json.Marshal(rmReq)
	reqRM := httptest.NewRequest(http.MethodPost, "/v1/read-model", bytes.NewReader(rmBody))
	wRM := httptest.NewRecorder()
	svc.handleReadModel(wRM, reqRM)
	if wRM.Code != http.StatusOK {
		t.Fatalf("handleReadModel code = %d, body: %s", wRM.Code, wRM.Body.String())
	}
	var rmResp ReadModelResponse
	if err := json.Unmarshal(wRM.Body.Bytes(), &rmResp); err != nil {
		t.Fatalf("decode read-model resp: %v", err)
	}
	if rmResp.Snapshots["openrouter-main"].Status != core.StatusOK {
		t.Errorf("expected openrouter-main ok, got %+v", rmResp.Snapshots["openrouter-main"])
	}

	// Poll POST (kick)
	reqPoll := httptest.NewRequest(http.MethodPost, "/v1/poll", nil)
	wPoll := httptest.NewRecorder()
	svc.handlePoll(wPoll, reqPoll)
	if wPoll.Code != http.StatusOK {
		t.Errorf("handlePoll code = %d", wPoll.Code)
	}

	cancel()
	time.Sleep(50 * time.Millisecond)
	_ = svc.Close()
}
