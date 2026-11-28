package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jbmay/token-ledger/internal/auth"
	"github.com/jbmay/token-ledger/internal/protocol"
	"github.com/jbmay/token-ledger/internal/store"
)

func setupTestServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	authMgr, err := auth.NewManager(auth.Config{
		AdminUsername:    "admin",
		AdminPassword:    "test-pass-123",
		CookieSecureMode: "false",
	}, nil)
	if err != nil {
		t.Fatalf("auth.NewManager: %v", err)
	}
	return New(st, authMgr), st
}

func TestAuthBoundariesAndEndToEndFlow(t *testing.T) {
	srv, _ := setupTestServer(t)

	// 1. Health & readiness work without auth.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/readyz status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Dashboard requires UI login.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/api/dashboard", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated dashboard, got %d", rec.Code)
	}

	// 3. Login with admin password.
	rec = httptest.NewRecorder()
	loginReq := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"username":"admin","password":"test-pass-123"}`))
	srv.ServeHTTP(rec, loginReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", rec.Code, rec.Body.String())
	}
	var sessCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			sessCookie = c
		}
	}
	if sessCookie == nil {
		t.Fatal("expected session cookie on login")
	}

	// 4. Mutation without CSRF header/origin is rejected.
	rec = httptest.NewRecorder()
	badPost := httptest.NewRequest("POST", "/api/tokens", strings.NewReader(`{"name":"host1"}`))
	badPost.AddCookie(sessCookie)
	srv.ServeHTTP(rec, badPost)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing CSRF header, got %d", rec.Code)
	}

	// 5. Create write-only ingest token with CSRF header.
	rec = httptest.NewRecorder()
	createTokReq := httptest.NewRequest("POST", "/api/tokens", strings.NewReader(`{"name":"workstation","harness":"agy-cli"}`))
	createTokReq.AddCookie(sessCookie)
	createTokReq.Header.Set("X-Requested-With", "fetch")
	srv.ServeHTTP(rec, createTokReq)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create token failed: %d %s", rec.Code, rec.Body.String())
	}
	var tokResp struct {
		Secret string         `json:"secret"`
		Token  store.APIToken `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tokResp); err != nil || tokResp.Secret == "" {
		t.Fatalf("parse create token resp: %v %s", err, rec.Body.String())
	}

	// 6. Ingest token MUST NOT be able to read dashboard endpoints.
	rec = httptest.NewRecorder()
	abuseReq := httptest.NewRequest("GET", "/api/dashboard", nil)
	abuseReq.Header.Set("Authorization", "Bearer "+tokResp.Secret)
	srv.ServeHTTP(rec, abuseReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when ingest token hits /api/dashboard, got %d", rec.Code)
	}

	// 7. Ingest batch succeeds for matching harness and rejects wrong harness / unknown fields.
	now := time.Now().UTC().Truncate(time.Second)
	batch := protocol.BatchRequest{
		Events: []protocol.UsageEvent{
			{
				Harness:         "agy-cli",
				HostID:          "nixos-box",
				SessionID:       "sess-abc",
				StepID:          "1",
				Timestamp:       now.Add(-time.Hour),
				Model:           "gemini-4-neon-xhigh",
				Project:         "token-ledger",
				InputTokens:     1_000_000,
				CacheReadTokens: 0,
				OutputTokens:    100_000,
			},
			{
				Harness:         "agy-cli",
				HostID:          "nixos-box",
				SessionID:       "sess-abc",
				StepID:          "2",
				Timestamp:       now.Add(-30 * time.Minute),
				Model:           "brand-new-unpriced-model",
				Project:         "token-ledger",
				InputTokens:     5000,
				OutputTokens:    1000,
			},
		},
	}
	body, _ := json.Marshal(batch)
	rec = httptest.NewRecorder()
	ingestReq := httptest.NewRequest("POST", "/api/v1/usage/batch", bytes.NewReader(body))
	ingestReq.Header.Set("Authorization", "Bearer "+tokResp.Secret)
	srv.ServeHTTP(rec, ingestReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest failed: %d %s", rec.Code, rec.Body.String())
	}

	// Reject unknown JSON field (e.g., someone tries to leak prompt text).
	rec = httptest.NewRecorder()
	leakReq := httptest.NewRequest("POST", "/api/v1/usage/batch", strings.NewReader(`{"events":[{"harness":"agy-cli","host_id":"x","session_id":"s","step_id":"1","timestamp":"2026-11-26T00:00:00Z","model":"m","input_tokens":1,"prompt":"secret"}]}`))
	leakReq.Header.Set("Authorization", "Bearer "+tokResp.Secret)
	srv.ServeHTTP(rec, leakReq)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown JSON field, got %d", rec.Code)
	}

	// 8. Query dashboard & verify KPIs + unpriced model warning.
	rec = httptest.NewRecorder()
	dashReq := httptest.NewRequest("GET", "/api/dashboard?all_time=true", nil)
	dashReq.AddCookie(sessCookie)
	srv.ServeHTTP(rec, dashReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard failed: %d %s", rec.Code, rec.Body.String())
	}
	var dash struct {
		KPIs           dashboardKPIs       `json:"kpis"`
		UnpricedModels []unpricedModelInfo `json:"unpriced_models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dash); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}
	if dash.KPIs.TotalSteps != 2 || dash.KPIs.PricedSteps != 1 || dash.KPIs.UnpricedSteps != 1 {
		t.Fatalf("unexpected KPI step counts: %+v", dash.KPIs)
	}
	// gemini-4-neon-xhigh: 1M input @ $3 + 0.1M output @ $15 = $4.50
	if dash.KPIs.DirectAPIUSD < 4.49 || dash.KPIs.DirectAPIUSD > 4.51 {
		t.Fatalf("expected DirectAPIUSD ~4.50, got %v", dash.KPIs.DirectAPIUSD)
	}
	if len(dash.UnpricedModels) != 1 || dash.UnpricedModels[0].Model != "brand-new-unpriced-model" {
		t.Fatalf("expected unpriced model warning, got %+v", dash.UnpricedModels)
	}

	// 9. CSV export works and sets attachment header.
	rec = httptest.NewRecorder()
	expReq := httptest.NewRequest("GET", "/api/export?all_time=true&format=csv", nil)
	expReq.AddCookie(sessCookie)
	srv.ServeHTTP(rec, expReq)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("export csv failed: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), "gemini-4-neon-xhigh") {
		t.Fatalf("expected model in CSV export: %s", rec.Body.String())
	}

	// 10. A token scoped to the "agy" family accepts agy-cli & agy-desktop and rejects codex-cli.
	rec = httptest.NewRecorder()
	createAgyTokReq := httptest.NewRequest("POST", "/api/tokens", strings.NewReader(`{"name":"win-agy","harness":"agy"}`))
	createAgyTokReq.Header.Set("Content-Type", "application/json")
	createAgyTokReq.Header.Set("X-Requested-With", "fetch")
	createAgyTokReq.AddCookie(sessCookie)
	srv.ServeHTTP(rec, createAgyTokReq)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create agy-scoped token failed: %d %s", rec.Code, rec.Body.String())
	}
	var agyTokResp struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &agyTokResp); err != nil {
		t.Fatalf("decode agy token: %v", err)
	}

	agyBatch, _ := json.Marshal(protocol.BatchRequest{
		Events: []protocol.UsageEvent{
			{
				Harness:     "agy-cli",
				HostID:      "win-host",
				SessionID:   "s-agy-cli",
				StepID:      "1",
				Timestamp:   now,
				Model:       "gemini-4-neon-xhigh",
				InputTokens: 50,
			},
			{
				Harness:     "agy-desktop",
				HostID:      "win-host",
				SessionID:   "s-agy-desk",
				StepID:      "1",
				Timestamp:   now,
				Model:       "gemini-4-proton-xhigh",
				InputTokens: 75,
			},
		},
	})
	rec = httptest.NewRecorder()
	agyReq := httptest.NewRequest("POST", "/api/v1/usage/batch", bytes.NewReader(agyBatch))
	agyReq.Header.Set("Authorization", "Bearer "+agyTokResp.Secret)
	srv.ServeHTTP(rec, agyReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("agy-scoped token should accept agy-cli and agy-desktop, got %d %s", rec.Code, rec.Body.String())
	}

	codexWithAgyTok, _ := json.Marshal(protocol.BatchRequest{
		Events: []protocol.UsageEvent{{
			Harness:     "codex-cli",
			HostID:      "win-host",
			SessionID:   "s-codex",
			StepID:      "1",
			Timestamp:   now,
			Model:       "gpt-6.2-sol",
			InputTokens: 20,
		}},
	})
	rec = httptest.NewRecorder()
	denyCodexReq := httptest.NewRequest("POST", "/api/v1/usage/batch", bytes.NewReader(codexWithAgyTok))
	denyCodexReq.Header.Set("Authorization", "Bearer "+agyTokResp.Secret)
	srv.ServeHTTP(rec, denyCodexReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for codex-cli using agy-scoped token, got %d %s", rec.Code, rec.Body.String())
	}
}
