package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/version"
)

func (s *Service) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":                 "ok",
		"daemon_version":         strings.TrimSpace(version.Version),
		"api_version":            APIVersion,
		"provider_registry_hash": ProviderRegistryHash(),
	})
}

func (s *Service) handlePoll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	wait := r.URL.Query().Get("wait") == "1"
	force := r.URL.Query().Get("force") == "1"
	accountID := strings.TrimSpace(r.URL.Query().Get("account_id"))
	if wait {
		s.pollProvidersTargeted(r.Context(), accountID, true, force)
		writeJSON(w, http.StatusOK, map[string]any{"status": "polled"})
		return
	}
	s.RequestPoll()
	writeJSON(w, http.StatusOK, map[string]any{"status": "kicked"})
}

func (s *Service) handleReadModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req ReadModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("decode read-model request: %v", err))
		return
	}

	if len(req.Accounts) == 0 {
		configReq, configErr := buildReadModelRequestFromConfigFunc()
		if configErr != nil || len(configReq.Accounts) == 0 {
			writeJSON(w, http.StatusOK, ReadModelResponse{Snapshots: map[string]core.UsageSnapshot{}})
			return
		}
		configReq.Refresh = req.Refresh
		req = configReq
	}

	snapshots := s.computeReadModel(req)
	writeJSON(w, http.StatusOK, ReadModelResponse{Snapshots: snapshots})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
