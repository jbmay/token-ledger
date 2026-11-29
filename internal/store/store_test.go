package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/jbmay/token-ledger/internal/pricing"
	"github.com/jbmay/token-ledger/internal/protocol"
)

func TestSQLiteStoreEndToEnd(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open sqlite: %v", err)
	}
	defer func() { _ = st.Close() }()

	// Seeded USD model rate cards exist.
	rates, err := st.ListModelRates(ctx)
	if err != nil {
		t.Fatalf("ListModelRates: %v", err)
	}
	if len(rates) < 10 {
		t.Fatalf("expected seeded model rates, got %d", len(rates))
	}
	for _, rt := range rates {
		if rt.Unit != pricing.UnitUSDPer1M || rt.ProfileID != pricing.DefaultProfileID {
			t.Fatalf("unexpected non-USD seeded rate: %+v", rt)
		}
	}

	// API token creation, auth, revocation.
	tok, secret, err := st.CreateAPIToken(ctx, "nixos-laptop", "agy-cli", "nixos")
	if err != nil {
		t.Fatalf("CreateAPIToken: %v", err)
	}
	authTok, err := st.AuthenticateAPIToken(ctx, secret)
	if err != nil || authTok.ID != tok.ID {
		t.Fatalf("AuthenticateAPIToken failed: %v %+v", err, authTok)
	}

	// Idempotent batch upsert.
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	events := []protocol.UsageEvent{
		{
			Harness:         "agy-cli",
			HostID:          "nixos",
			SessionID:       "sess-1",
			StepID:          "1",
			StepType:        "PLANNER_RESPONSE",
			Timestamp:       t0,
			Model:           "gemini-4-neon-xhigh",
			Project:         "token-ledger",
			InputTokens:     10000,
			CacheReadTokens: 2000,
			OutputTokens:    500,
		},
		{
			Harness:         "agy-cli",
			HostID:          "nixos",
			SessionID:       "sess-1",
			StepID:          "2",
			StepType:        "CHECKPOINT",
			Timestamp:       t0.Add(time.Minute),
			Model:           "gemini-4-neon-xhigh",
			Project:         "token-ledger",
			InputTokens:     5000,
			CacheReadTokens: 50000,
			OutputTokens:    1200,
		},
	}
	n, err := st.UpsertUsageBatch(ctx, tok.ID, events)
	if err != nil || n != 2 {
		t.Fatalf("UpsertUsageBatch: n=%d err=%v", n, err)
	}
	// Re-sending same (harness, session_id, step_id) updates in place without duplicating.
	events[0].OutputTokens = 650
	if _, err := st.UpsertUsageBatch(ctx, tok.ID, events[:1]); err != nil {
		t.Fatalf("second UpsertUsageBatch: %v", err)
	}

	rows, err := st.QueryUsage(ctx, UsageFilter{From: t0.Add(-time.Hour), To: t0.Add(time.Hour)})
	if err != nil {
		t.Fatalf("QueryUsage: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 deduplicated rows, got %d", len(rows))
	}
	if rows[0].OutputTokens != 650 {
		t.Fatalf("expected updated output_tokens 650, got %d", rows[0].OutputTokens)
	}

	// Revoked token no longer authenticates.
	if err := st.RevokeAPIToken(ctx, tok.ID); err != nil {
		t.Fatalf("RevokeAPIToken: %v", err)
	}
	if _, err := st.AuthenticateAPIToken(ctx, secret); err == nil {
		t.Fatal("expected revoked token to fail auth")
	}

	// Subscriptions CRUD.
	sub, err := st.UpsertSubscription(ctx, pricing.Subscription{
		Name:            "AI Ultra",
		Harness:         "agy-cli",
		MonthlyCostUSD:  249.99,
		BillingCycleDay: 15,
		StartedAt:       "2026-01-01",
	})
	if err != nil {
		t.Fatalf("UpsertSubscription: %v", err)
	}
	subs, err := st.ListSubscriptions(ctx)
	if err != nil || len(subs) != 1 || subs[0].ID != sub.ID {
		t.Fatalf("ListSubscriptions: %v %+v", err, subs)
	}

	// Sessions create/lookup/delete.
	cookie, sess, err := st.CreateSession(ctx, "admin", "password", time.Hour)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	gotSess, err := st.LookupSession(ctx, cookie)
	if err != nil || gotSess.Subject != sess.Subject {
		t.Fatalf("LookupSession: %v %+v", err, gotSess)
	}
	if err := st.DeleteSession(ctx, cookie); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := st.LookupSession(ctx, cookie); err == nil {
		t.Fatal("expected deleted session to fail lookup")
	}
}

func TestMigrationV2RemovesCreditProfilesAndRates(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	rawDB, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	for _, stmt := range append([]string{
		`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`,
	}, migrations[0].sqlite...) {
		if _, err := rawDB.ExecContext(ctx, stmt); err != nil {
			_ = rawDB.Close()
			t.Fatalf("apply legacy v1 schema: %v", err)
		}
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (1, '2026-11-26T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO pricing_profiles (id, name, kind, description, dollars_per_credit, markup_percent, is_default, created_at, updated_at) VALUES
		('direct-api', 'Direct API', 'direct_api', '', 0, 0, 1, '2026-11-26T00:00:00Z', '2026-11-26T00:00:00Z'),
		('credit-consumption', 'Credit Consumption', 'credit_consumption', '', 0.01, 0, 0, '2026-11-26T00:00:00Z', '2026-11-26T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO model_rates (id, profile_id, model_pattern, effective_from, unit, input_rate, cache_read_rate, cache_write_rate, output_rate, notes, created_at, updated_at) VALUES
		('r-usd', 'direct-api', 'custom-usd-model', '2025-01-01T00:00:00Z', 'usd_per_1m', 2.5, 0.25, 0, 10.0, 'keep me', '2026-11-26T00:00:00Z', '2026-11-26T00:00:00Z'),
		('r-cr', 'credit-consumption', 'custom-usd-model', '2025-01-01T00:00:00Z', 'credits_per_1m', 250, 25, 0, 1000, 'drop me', '2026-11-26T00:00:00Z', '2026-11-26T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	_ = rawDB.Close()

	st, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	defer func() { _ = st.Close() }()

	rates, err := st.ListModelRates(ctx)
	if err != nil {
		t.Fatalf("ListModelRates: %v", err)
	}
	if len(rates) != 1 || rates[0].ID != "r-usd" || rates[0].InputRate != 2.5 {
		t.Fatalf("expected only r-usd preserved after v2 migration, got %+v", rates)
	}
}
