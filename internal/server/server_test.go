package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jbmay/token-ledger/internal/auth"
	"github.com/jbmay/token-ledger/internal/pricing"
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

func TestSubscriptionScopedROIExcludesUncoveredUsage(t *testing.T) {
	srv, st := setupTestServer(t)
	ctx := context.Background()

	// Seed a Google Pro $20/mo subscription scoped strictly to "agy".
	_, err := st.UpsertSubscription(ctx, pricing.Subscription{
		Name:            "Google Pro",
		Harness:         "agy",
		MonthlyCostUSD:  20,
		BillingCycleDay: 1,
		StartedAt:       "2026-11-01",
	})
	if err != nil {
		t.Fatalf("UpsertSubscription: %v", err)
	}

	_, tokSecret, err := st.CreateAPIToken(ctx, "host-all", "", "ws")
	if err != nil {
		t.Fatalf("CreateAPIToken: %v", err)
	}
	now := time.Now().UTC().Add(-time.Hour)
	// Record 1 agy-cli event (~$3 input + $15 output for gemini-4-neon* = $18, wait use 1M input + 2M output = $33)
	// and 1 consumption codex-cli event (gpt-5.4 = $2.50/1M in + $15/1M out => 10M output = $150).
	_, err = st.UpsertUsageBatch(ctx, "tok-1", []protocol.UsageEvent{
		{
			Harness:      "agy-cli",
			HostID:       "ws",
			SessionID:    "agy-1",
			StepID:       "1",
			Timestamp:    now,
			Model:        "gemini-4-neon-xhigh",
			InputTokens:  1_000_000, // $3
			OutputTokens: 2_000_000, // $30 => $33 covered
		},
		{
			Harness:      "codex-cli",
			HostID:       "ws",
			SessionID:    "codex-1",
			StepID:       "1",
			Timestamp:    now,
			Model:        "gpt-5.4",
			OutputTokens: 10_000_000, // $150 uncovered consumption
		},
	})
	if err != nil {
		t.Fatalf("UpsertUsageBatch: %v", err)
	}
	_ = tokSecret

	// Log in for dashboard requests.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"username":"admin","password":"test-pass-123"}`)))
	var sessCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			sessCookie = c
		}
	}

	// Query dashboard across ALL harnesses in November 2026: ActiveUSD = $183, but ROI uses ONLY $33 covered agy usage!
	rec = httptest.NewRecorder()
	dashReq := httptest.NewRequest("GET", "/api/dashboard?from=2026-11-01&to=2026-11-30", nil)
	dashReq.AddCookie(sessCookie)
	srv.ServeHTTP(rec, dashReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard failed: %d %s", rec.Code, rec.Body.String())
	}
	var dash struct {
		KPIs      dashboardKPIs  `json:"kpis"`
		ByHarness []breakdownRow `json:"by_harness"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dash); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}
	if dash.KPIs.CoveredActiveUSD < 32.99 || dash.KPIs.CoveredActiveUSD > 33.01 {
		t.Fatalf("expected CoveredActiveUSD ~33.00, got %v", dash.KPIs.CoveredActiveUSD)
	}
	if dash.KPIs.UncoveredActiveUSD < 149.99 || dash.KPIs.UncoveredActiveUSD > 150.01 {
		t.Fatalf("expected UncoveredActiveUSD ~150.00, got %v", dash.KPIs.UncoveredActiveUSD)
	}
	if dash.KPIs.SubscriptionCostUSD != 20 {
		t.Fatalf("expected SubscriptionCostUSD=20, got %v", dash.KPIs.SubscriptionCostUSD)
	}
	// NetSavings must be 33 - 20 = +13 (NOT 183 - 20 = +163!).
	if dash.KPIs.NetSavingsUSD < 12.99 || dash.KPIs.NetSavingsUSD > 13.01 {
		t.Fatalf("expected NetSavingsUSD ~13.00 (excluding codex consumption), got %v", dash.KPIs.NetSavingsUSD)
	}

	// Filtering strictly by codex-cli shows $0 subscription spend and 0 ROI.
	rec = httptest.NewRecorder()
	codexDash := httptest.NewRequest("GET", "/api/dashboard?from=2026-11-01&to=2026-11-30&harness=codex-cli", nil)
	codexDash.AddCookie(sessCookie)
	srv.ServeHTTP(rec, codexDash)
	var codexRes struct {
		KPIs dashboardKPIs `json:"kpis"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &codexRes)
	if codexRes.KPIs.SubscriptionCostUSD != 0 || codexRes.KPIs.NetSavingsUSD != 0 || codexRes.KPIs.ROIMultiplier != 0 {
		t.Fatalf("expected 0 subscription/ROI on uncovered codex-cli filter, got %+v", codexRes.KPIs)
	}
}

func TestCatalogSyncDryRunAndApply(t *testing.T) {
	srv, st := setupTestServer(t)
	ctx := context.Background()

	// Record usage with an initially unpriced model.
	_, err := st.UpsertUsageBatch(ctx, "tok-1", []protocol.UsageEvent{{
		Harness:      "codex-cli",
		HostID:       "ws",
		SessionID:    "s1",
		StepID:       "1",
		Timestamp:    time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC),
		Model:        "brand-new-model-x",
		InputTokens:  1_000_000,
		OutputTokens: 1_000_000,
	}})
	if err != nil {
		t.Fatalf("UpsertUsageBatch: %v", err)
	}

	// Spin up fake models.dev & antigravity endpoints.
	mockCatalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models.dev":
			_, _ = w.Write([]byte(`{"openai":{"models":{"brand-new-model-x":{"id":"brand-new-model-x","name":"Brand New Model X","cost":{"input":2.0,"output":8.0,"cache_read":0.2}}}}}`))
		case "/antigravity":
			_, _ = w.Write([]byte(`{"catalogVersion":"2026.11.28","pricing":{}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockCatalogSrv.Close()

	srv.catalogURLOverride = map[string]string{
		pricing.CatalogSourceModelsDev:   mockCatalogSrv.URL + "/models.dev",
		pricing.CatalogSourceAntigravity: mockCatalogSrv.URL + "/antigravity",
	}

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"username":"admin","password":"test-pass-123"}`)))
	var sessCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			sessCookie = c
		}
	}

	// Verify /api/pricing/catalog/sources returns built-in sources.
	rec = httptest.NewRecorder()
	srcReq := httptest.NewRequest("GET", "/api/pricing/catalog/sources", nil)
	srcReq.AddCookie(sessCookie)
	srv.ServeHTTP(rec, srcReq)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "models.dev") {
		t.Fatalf("catalog sources failed: %d %s", rec.Code, rec.Body.String())
	}

	// Dry-run sync previews adding brand-new-model-x to Direct API without persisting it.
	rec = httptest.NewRecorder()
	dryReq := httptest.NewRequest("POST", "/api/pricing/catalog/sync", strings.NewReader(`{"sources":["models.dev","antigravity"],"profile_id":"direct-api","scope":"used","mode":"add_missing","dry_run":true}`))
	dryReq.Header.Set("X-Requested-With", "fetch")
	dryReq.AddCookie(sessCookie)
	srv.ServeHTTP(rec, dryReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("dry-run sync failed: %d %s", rec.Code, rec.Body.String())
	}
	var dryResp CatalogSyncResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &dryResp)
	if !dryResp.DryRun || dryResp.Added != 1 {
		t.Fatalf("expected 1 preview addition, got %+v", dryResp)
	}

	// Apply sync persists rate and dashboard prices the event ($2 + $8 = $10).
	rec = httptest.NewRecorder()
	applyReq := httptest.NewRequest("POST", "/api/pricing/catalog/sync", strings.NewReader(`{"sources":["models.dev","antigravity"],"profile_id":"direct-api","scope":"used","mode":"add_missing","dry_run":false}`))
	applyReq.Header.Set("X-Requested-With", "fetch")
	applyReq.AddCookie(sessCookie)
	srv.ServeHTTP(rec, applyReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply sync failed: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	dashReq := httptest.NewRequest("GET", "/api/dashboard?all_time=true", nil)
	dashReq.AddCookie(sessCookie)
	srv.ServeHTTP(rec, dashReq)
	var dash struct {
		KPIs dashboardKPIs `json:"kpis"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &dash)
	if dash.KPIs.DirectAPIUSD < 9.99 || dash.KPIs.DirectAPIUSD > 10.01 || dash.KPIs.UnpricedSteps != 0 {
		t.Fatalf("expected DirectAPIUSD ~10.00 with 0 unpriced steps after catalog sync, got %+v", dash.KPIs)
	}
}

func TestDevReloadStaticAndSSE(t *testing.T) {
	// Default New() must not inject dev reload script or expose /__dev/reload.
	prodSrv, _ := setupTestServer(t)
	rec := httptest.NewRecorder()
	prodSrv.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "/__dev/reload.js") {
		t.Fatalf("default production server should not inject dev reload script: code=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	prodSrv.ServeHTTP(rec, httptest.NewRequest("GET", "/__dev/reload", nil))
	if rec.Body.String() != "" && strings.Contains(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatal("default production server must not serve SSE reload endpoint")
	}

	// Dev mode serves files live from disk, injects reload.js, and streams SSE events on edit.
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("<html><body><h1>Dev</h1></body></html>\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cssPath := filepath.Join(staticDir, "styles.css")
	if err := os.WriteFile(cssPath, []byte("body { color: red; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "dev.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	authMgr, err := auth.NewManager(auth.Config{AdminUsername: "admin", DisableUIAuth: true, CookieSecureMode: "false"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	stopCh := make(chan struct{})
	defer close(stopCh)
	devSrv := NewWithOptions(st, authMgr, Options{
		DevStaticDir: staticDir,
		ShutdownCh:   stopCh,
	})

	ts := httptest.NewServer(devSrv)
	defer ts.Close()

	// 1. Index injects reload script; styles.css serves live from disk.
	res, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	indexBody, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if !strings.Contains(string(indexBody), `<script src="/__dev/reload.js" defer></script>`) {
		t.Fatalf("expected injected dev reload script in index: %s", string(indexBody))
	}

	jsRes, err := http.Get(ts.URL + "/__dev/reload.js")
	if err != nil {
		t.Fatal(err)
	}
	_ = jsRes.Body.Close()
	if jsRes.StatusCode != http.StatusOK || !strings.Contains(jsRes.Header.Get("Content-Type"), "javascript") {
		t.Fatalf("unexpected /__dev/reload.js response: %d %s", jsRes.StatusCode, jsRes.Header.Get("Content-Type"))
	}

	// 2. Open SSE stream, expect initial boot event, then edit disk file and expect reload event.
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/__dev/reload", nil)
	sseRes, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sseRes.Body.Close() }()
	if !strings.Contains(sseRes.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", sseRes.Header.Get("Content-Type"))
	}

	linesCh := make(chan string, 32)
	go func() {
		sc := bufio.NewScanner(sseRes.Body)
		for sc.Scan() {
			linesCh <- sc.Text()
		}
		close(linesCh)
	}()

	waitForLine := func(want string) {
		t.Helper()
		timeout := time.After(3 * time.Second)
		for {
			select {
			case line, ok := <-linesCh:
				if !ok {
					t.Fatalf("SSE stream closed before receiving %q", want)
				}
				if line == want {
					return
				}
			case <-timeout:
				t.Fatalf("timed out waiting for SSE line %q", want)
			}
		}
	}

	waitForLine("event: boot")

	// Modify CSS on disk; poller must trigger event: reload and CSS endpoint must reflect new contents.
	if err := os.WriteFile(cssPath, []byte("body { color: green; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForLine("event: reload")

	cssRes, err := http.Get(ts.URL + "/styles.css")
	if err != nil {
		t.Fatal(err)
	}
	cssBody, _ := io.ReadAll(cssRes.Body)
	_ = cssRes.Body.Close()
	if !strings.Contains(string(cssBody), "color: green") {
		t.Fatalf("expected live disk CSS update, got %s", string(cssBody))
	}
}

func TestUnknownModelExcludedFromUnpricedModels(t *testing.T) {
	srv, st := setupTestServer(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	_, err := st.UpsertUsageBatch(ctx, "tok-1", []protocol.UsageEvent{
		{
			Harness:     "agy-cli",
			HostID:      "ws",
			SessionID:   "s1",
			StepID:      "1",
			Timestamp:   now.Add(-2 * time.Hour),
			Model:       "gemini-4-neon-xhigh",
			InputTokens: 1000,
		},
		{
			Harness:     "agy-cli",
			HostID:      "ws",
			SessionID:   "s1",
			StepID:      "2",
			Timestamp:   now.Add(-time.Hour),
			Model:       "unknown",
			InputTokens: 20000,
		},
		{
			Harness:     "agy-cli",
			HostID:      "ws",
			SessionID:   "s1",
			StepID:      "3",
			Timestamp:   now.Add(-30 * time.Minute),
			Model:       "Unknown",
			InputTokens: 4600,
		},
		{
			Harness:     "codex-cli",
			HostID:      "ws",
			SessionID:   "s2",
			StepID:      "1",
			Timestamp:   now.Add(-15 * time.Minute),
			Model:       "brand-new-model-y",
			InputTokens: 5000,
		},
	})
	if err != nil {
		t.Fatalf("UpsertUsageBatch: %v", err)
	}

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"username":"admin","password":"test-pass-123"}`)))
	var sessCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			sessCookie = c
		}
	}

	// Across all harnesses: "brand-new-model-y" is actionable unpriced, while "unknown"/"Unknown" are omitted.
	rec = httptest.NewRecorder()
	allReq := httptest.NewRequest("GET", "/api/dashboard?all_time=true", nil)
	allReq.AddCookie(sessCookie)
	srv.ServeHTTP(rec, allReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard failed: %d %s", rec.Code, rec.Body.String())
	}
	var allDash struct {
		KPIs           dashboardKPIs       `json:"kpis"`
		ByModel        []breakdownRow      `json:"by_model"`
		UnpricedModels []unpricedModelInfo `json:"unpriced_models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &allDash); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}
	if allDash.KPIs.TotalSteps != 4 || allDash.KPIs.PricedSteps != 1 || allDash.KPIs.UnpricedSteps != 3 {
		t.Fatalf("unexpected KPI step counts: %+v", allDash.KPIs)
	}
	if len(allDash.UnpricedModels) != 1 || allDash.UnpricedModels[0].Model != "brand-new-model-y" {
		t.Fatalf("expected only brand-new-model-y in unpriced_models, got %+v", allDash.UnpricedModels)
	}

	// Filtered to agy-cli only: only "unknown" models are unpriced, so unpriced_models must be empty
	// while token totals and by_model breakdown still report the unknown usage.
	rec = httptest.NewRecorder()
	agyReq := httptest.NewRequest("GET", "/api/dashboard?all_time=true&harness=agy-cli", nil)
	agyReq.AddCookie(sessCookie)
	srv.ServeHTTP(rec, agyReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("agy dashboard failed: %d %s", rec.Code, rec.Body.String())
	}
	var agyDash struct {
		KPIs           dashboardKPIs       `json:"kpis"`
		ByModel        []breakdownRow      `json:"by_model"`
		UnpricedModels []unpricedModelInfo `json:"unpriced_models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &agyDash); err != nil {
		t.Fatalf("decode agy dashboard: %v", err)
	}
	if agyDash.KPIs.UnpricedSteps != 2 || agyDash.KPIs.TotalTokens != 25600 {
		t.Fatalf("unexpected agy KPIs: %+v", agyDash.KPIs)
	}
	if len(agyDash.UnpricedModels) != 0 {
		t.Fatalf("expected no actionable unpriced models for unknown-only harness, got %+v", agyDash.UnpricedModels)
	}
	foundUnknown := false
	for _, row := range agyDash.ByModel {
		if strings.EqualFold(row.Key, "unknown") {
			foundUnknown = true
			break
		}
	}
	if !foundUnknown {
		t.Fatalf("expected unknown model to remain visible in by_model breakdown: %+v", agyDash.ByModel)
	}
}
