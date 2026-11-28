package store

import (
	"context"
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

	// Seeded pricing profiles exist.
	profiles, err := st.ListProfiles(ctx)
	if err != nil {
		t.Fatalf("ListProfiles: %v", err)
	}
	if len(profiles) < 2 {
		t.Fatalf("expected >= 2 seeded profiles, got %d", len(profiles))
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
