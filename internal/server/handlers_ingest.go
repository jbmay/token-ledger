package server

import (
	"net/http"
	"time"

	"github.com/jbmay/token-ledger/internal/protocol"
	"github.com/jbmay/token-ledger/internal/store"
)

func (s *Server) handleCollectorPing(w http.ResponseWriter, r *http.Request) {
	tok, _ := r.Context().Value(ctxKeyAPIToken).(store.APIToken)
	writeJSON(w, http.StatusOK, protocol.PingResponse{
		OK:        true,
		TokenName: tok.Name,
	})
}

func (s *Server) handleUsageBatch(w http.ResponseWriter, r *http.Request) {
	tok, _ := r.Context().Value(ctxKeyAPIToken).(store.APIToken)

	var req protocol.BatchRequest
	if err := decodeStrictJSON(w, r, protocol.MaxBatchBodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid batch payload: "+err.Error())
		return
	}
	if err := req.Validate(time.Now().UTC()); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// If token is scoped to a specific harness (or the "agy" Antigravity family), enforce it.
	if tok.Harness != "" {
		for _, ev := range req.Events {
			if !harnessAllowedByToken(tok.Harness, ev.Harness) {
				writeError(w, http.StatusForbidden, "API token is restricted to harness "+tok.Harness)
				return
			}
		}
	}

	upserted, err := s.store.UpsertUsageBatch(r.Context(), tok.ID, req.Events)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to store usage batch")
		return
	}
	writeJSON(w, http.StatusOK, protocol.BatchResponse{
		Accepted: len(req.Events),
		Upserted: upserted,
	})
}

func harnessAllowedByToken(tokenHarness, eventHarness string) bool {
	if tokenHarness == "" || tokenHarness == eventHarness {
		return true
	}
	if tokenHarness == "agy" {
		switch eventHarness {
		case "agy-cli", "agy-desktop", "agy-ide":
			return true
		}
	}
	return false
}
