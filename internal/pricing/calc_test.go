package pricing

import (
	"math"
	"testing"
	"time"
)

func almostEqual(a, b, eps float64) bool {
	return math.Abs(a-b) <= eps
}

func TestEngineEffectiveDateAndWildcardPrecedence(t *testing.T) {
	prof := Profile{
		ID:            "direct-api",
		Name:          "Direct API",
		Kind:          ProfileKindDirectAPI,
		MarkupPercent: 0,
	}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t1 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	rates := []ModelRate{
		{ID: "wild", ProfileID: prof.ID, ModelPattern: "gemini-4-carbon*", EffectiveFrom: t0, Unit: UnitUSDPer1M, InputRate: 2.0, CacheReadRate: 0.1, OutputRate: 10.0},
		{ID: "wild-v2", ProfileID: prof.ID, ModelPattern: "gemini-4-carbon*", EffectiveFrom: t1, Unit: UnitUSDPer1M, InputRate: 4.0, CacheReadRate: 0.2, OutputRate: 20.0},
		{ID: "exact", ProfileID: prof.ID, ModelPattern: "gemini-4-carbon-high", EffectiveFrom: t0, Unit: UnitUSDPer1M, InputRate: 3.0, CacheReadRate: 0.15, OutputRate: 15.0},
	}

	eng := NewEngine(prof, rates)

	// Exact match beats wildcard.
	resExact := eng.Evaluate(TokenUsage{
		Model:           "gemini-4-carbon-high",
		OccurredAt:      time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC),
		InputTokens:     1_000_000,
		CacheReadTokens: 1_000_000,
		OutputTokens:    1_000_000,
	})
	if !resExact.Matched || resExact.RateID != "exact" {
		t.Fatalf("expected exact rule, got %+v", resExact)
	}
	if !almostEqual(resExact.USD, 18.15, 1e-9) {
		t.Fatalf("expected 18.15, got %v", resExact.USD)
	}

	// Wildcard respects effective_from transitions.
	resBefore := eng.Evaluate(TokenUsage{
		Model:        "gemini-4-carbon-medium",
		OccurredAt:   time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC),
		InputTokens:  1_000_000,
		OutputTokens: 1_000_000,
	})
	if !almostEqual(resBefore.USD, 12.0, 1e-9) {
		t.Fatalf("before Dec 1 expected 12.0, got %v", resBefore.USD)
	}

	resAfter := eng.Evaluate(TokenUsage{
		Model:        "gemini-4-carbon-medium",
		OccurredAt:   time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		InputTokens:  1_000_000,
		OutputTokens: 1_000_000,
	})
	if !almostEqual(resAfter.USD, 24.0, 1e-9) {
		t.Fatalf("on Dec 1 expected 24.0, got %v", resAfter.USD)
	}
}

func TestEngineCreditProfileAndMarkup(t *testing.T) {
	prof := Profile{
		ID:               "credit-consumption",
		Kind:             ProfileKindCreditConsumption,
		DollarsPerCredit: 0.01, // $10 per 1,000 credits
		MarkupPercent:    20,   // +20%
	}
	rates := []ModelRate{
		{
			ID:            "c1",
			ProfileID:     prof.ID,
			ModelPattern:  "claude-opus-5-5*",
			EffectiveFrom: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
			Unit:          UnitCreditsPer1M,
			InputRate:     400,  // 400 credits / 1M = $4 base
			OutputRate:    2000, // 2000 credits / 1M = $20 base
		},
	}
	eng := NewEngine(prof, rates)
	res := eng.Evaluate(TokenUsage{
		Model:        "claude-opus-5-5-high",
		OccurredAt:   time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC),
		InputTokens:  500_000, // 200 credits = $2
		OutputTokens: 250_000, // 500 credits = $5
	})
	// Base = $7, +20% = $8.40, credits = 840
	if !almostEqual(res.USD, 8.40, 1e-9) || !almostEqual(res.Credits, 840, 1e-6) {
		t.Fatalf("expected $8.40 / 840 credits, got %+v", res)
	}
}

func TestBillingCycleAndSubscriptionProration(t *testing.T) {
	start, end := BillingCycleWindow(time.Date(2026, 11, 10, 15, 0, 0, 0, time.UTC), 15)
	if start != time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC) || end != time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC) {
		t.Fatalf("unexpected billing window: %s .. %s", start, end)
	}

	subs := []Subscription{
		{ID: "s1", Name: "AI Ultra", Harness: "agy-cli", MonthlyCostUSD: 250, BillingCycleDay: 15, StartedAt: "2026-01-01"},
	}
	// Exact billing cycle returns exact monthly cost.
	gotFull := SubscriptionCostInRange(subs, start, end, "agy-cli")
	if !almostEqual(gotFull, 250.0, 1e-6) {
		t.Fatalf("expected exact 250.0 for full cycle, got %v", gotFull)
	}
	// Half of a 30-day month (Nov 1..16 = 15 days / 30 days = 125).
	gotHalf := SubscriptionCostInRange(subs, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC), "")
	if !almostEqual(gotHalf, 125.0, 1e-6) {
		t.Fatalf("expected 125.0 for half November, got %v", gotHalf)
	}
}

func TestSubscriptionHarnessScopingAndCoverage(t *testing.T) {
	if !HarnessMatchesScope("agy", "agy-cli") || !HarnessMatchesScope("agy", "agy-desktop") || !HarnessMatchesScope("agy", "agy-ide") {
		t.Fatal("expected agy scope to match all Antigravity harnesses")
	}
	if HarnessMatchesScope("agy", "codex-cli") {
		t.Fatal("agy scope must not match codex-cli")
	}
	if !HarnessMatchesScope("agy-cli,codex-cli", "codex-cli") {
		t.Fatal("expected comma-separated scope to match codex-cli")
	}

	sub := Subscription{
		ID:              "google-pro",
		Name:            "Google Pro",
		Harness:         "agy",
		MonthlyCostUSD:  20,
		BillingCycleDay: 1,
		StartedAt:       "2026-11-01",
		EndedAt:         "2026-11-30",
	}
	if !SubscriptionCoversEvent(sub, "agy-cli", time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)) {
		t.Fatal("expected agy subscription to cover agy-cli event")
	}
	if !SubscriptionCoversEvent(sub, "agy-desktop", time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC)) {
		t.Fatal("expected ended_at date to be inclusive")
	}
	if SubscriptionCoversEvent(sub, "codex-cli", time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)) {
		t.Fatal("expected agy subscription NOT to cover codex-cli consumption event")
	}

	subs := []Subscription{sub}
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if got := SubscriptionCostInRange(subs, from, to, "agy-cli"); !almostEqual(got, 20.0, 1e-6) {
		t.Fatalf("expected agy subscription cost 20.0 when filtering agy-cli, got %v", got)
	}
	if got := SubscriptionCostInRange(subs, from, to, "codex-cli"); got != 0 {
		t.Fatalf("expected 0 subscription cost for codex-cli filter, got %v", got)
	}
	if cnt := ActiveSubscriptionsCountInRange(subs, from, to, "agy"); cnt != 1 {
		t.Fatalf("expected 1 active subscription for agy filter, got %d", cnt)
	}
	if cnt := ActiveSubscriptionsCountInRange(subs, from, to, "codex-cli"); cnt != 0 {
		t.Fatalf("expected 0 active subscriptions for codex-cli filter, got %d", cnt)
	}
}
