package store

import (
	"context"
	"time"

	"github.com/jbmay/token-ledger/internal/pricing"
)

type seedRateDef struct {
	pattern   string
	effective time.Time
	input     float64
	cacheRead float64
	cacheWr   float64
	output    float64
	notes     string
}

// SeedDefaultPricing inserts default "Direct API" and "Credit Consumption"
// pricing profiles and starter model rate cards when the database has no
// pricing profiles yet.
func (s *Store) SeedDefaultPricing(ctx context.Context) error {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pricing_profiles`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}

	now := time.Now().UTC()
	baseEff := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	dec2026 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	jan2027 := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	directProfile := pricing.Profile{
		ID:               "direct-api",
		Name:             "Direct API",
		Kind:             pricing.ProfileKindDirectAPI,
		Description:      "Pay-as-you-go provider API token rates (USD per 1M tokens).",
		DollarsPerCredit: 0,
		MarkupPercent:    0,
		IsDefault:        true,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	creditProfile := pricing.Profile{
		ID:               "credit-consumption",
		Name:             "Credit Consumption",
		Kind:             pricing.ProfileKindCreditConsumption,
		Description:      "Consumption-with-credits valuation ($0.01/credit default; adjust $/credit, markup %, or per-model credit rates to match your plan).",
		DollarsPerCredit: 0.01,
		MarkupPercent:    0,
		IsDefault:        false,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	if _, err := s.UpsertProfile(ctx, directProfile); err != nil {
		return err
	}
	if _, err := s.UpsertProfile(ctx, creditProfile); err != nil {
		return err
	}

	defaults := []seedRateDef{
		// Gemini 4 & Orchestrators
		{"gemini-4-neon*", baseEff, 3.00, 0.15, 0, 15.00, "Gemini 4 Neon family"},
		{"gemini-pro-orchestrator-neon*", baseEff, 3.00, 0.15, 0, 15.00, "Orchestrator (Neon)"},
		{"gemini-neon*", baseEff, 3.00, 0.15, 0, 15.00, "Gemini Neon family"},
		{"gemini-4-hydrogen*", baseEff, 1.50, 0.075, 0, 7.50, "Gemini 4 Hydrogen family"},
		{"gemini-flash-worker-agy*", baseEff, 1.50, 0.075, 0, 7.50, "Orchestrator Worker (Hydrogen)"},
		{"gemini-hydrogen*", baseEff, 1.50, 0.075, 0, 7.50, "Gemini Hydrogen family"},
		{"gemini-4-carbon*", baseEff, 2.00, 0.10, 0, 10.00, "Gemini 4 Carbon intro rate"},
		{"gemini-4-carbon*", dec2026, 4.00, 0.20, 0, 20.00, "Gemini 4 Carbon standard rate"},
		{"gemini-4-argon*", baseEff, 2.00, 0.10, 0, 10.00, "Gemini 4 Argon intro rate"},
		{"gemini-4-argon*", dec2026, 4.00, 0.20, 0, 20.00, "Gemini 4 Argon standard rate"},
		{"gemini-pro-orchestrator", baseEff, 2.00, 0.10, 0, 10.00, "Orchestrator (Carbon) intro"},
		{"gemini-pro-orchestrator", dec2026, 4.00, 0.20, 0, 20.00, "Orchestrator (Carbon) standard"},
		{"gemini-4-helix*", baseEff, 0.30, 0.015, 0, 2.50, "Gemini 4 Helix family"},

		// Gemini 3.x & 2.5
		{"gemini-3.8-flash*", baseEff, 0.75, 0.075, 0, 3.75, "Gemini 3.8 Flash intro"},
		{"gemini-3.8-flash*", jan2027, 1.50, 0.15, 0, 7.50, "Gemini 3.8 Flash standard"},
		{"gemini-3.7-flash*", baseEff, 0.75, 0.075, 0, 3.75, "Gemini 3.7 Flash intro"},
		{"gemini-3.7-flash*", jan2027, 1.50, 0.15, 0, 7.50, "Gemini 3.7 Flash standard"},
		{"gemini-3.5-flash*", baseEff, 1.50, 0.15, 0, 9.00, "Gemini 3.5 Flash"},
		{"gemini-3.1-pro*", baseEff, 2.00, 0.20, 0, 12.00, "Gemini 3.1 Pro"},
		{"gemini-3-flash*", baseEff, 0.50, 0.05, 0, 3.00, "Gemini 3 Flash"},
		{"gemini-2.5-pro*", baseEff, 1.25, 0.125, 0, 10.00, "Gemini 2.5 Pro"},
		{"gemini-2.5-flash-lite*", baseEff, 0.10, 0.01, 0, 0.40, "Gemini 2.5 Flash Lite"},
		{"gemini-2.5-flash*", baseEff, 0.30, 0.03, 0, 2.50, "Gemini 2.5 Flash"},

		// Claude families
		{"claude-fable-5-2*", baseEff, 8.00, 0.20, 10.00, 40.00, "Claude Fable 5.2"},
		{"claude-opus-5-5*", baseEff, 4.00, 0.20, 5.00, 20.00, "Claude Opus 5.5"},
		{"claude-opus-5*", baseEff, 5.00, 0.50, 6.25, 25.00, "Claude Opus 5"},
		{"claude-opus-4*", baseEff, 5.00, 0.50, 6.25, 25.00, "Claude Opus 4.x"},
		{"claude-sonnet-5-5*", baseEff, 2.00, 0.10, 2.50, 10.00, "Claude Sonnet 5.5"},
		{"claude-sonnet-4*", baseEff, 3.00, 0.30, 3.75, 15.00, "Claude Sonnet 4.x"},
		{"claude-haiku-5-5*", baseEff, 0.10, 0.01, 0.125, 0.50, "Claude Haiku 5.5"},
		{"claude-haiku-4*", baseEff, 1.00, 0.10, 1.25, 5.00, "Claude Haiku 4.x"},

		// OpenAI / GPT & Codex families
		{"gpt-6-astra*", baseEff, 10.00, 1.00, 0, 50.00, "GPT-6 Astra"},
		{"gpt-6.2-sol*", baseEff, 2.00, 0.10, 0, 10.00, "GPT-6.2 Sol (editable default)"},
		{"gpt-6.1-sol*", baseEff, 2.00, 0.10, 0, 10.00, "GPT-6.1 Sol"},
		{"gpt-6.1-terra*", baseEff, 1.00, 0.05, 0, 5.00, "GPT-6.1 Terra"},
		{"gpt-6-sol*", baseEff, 2.00, 0.20, 0, 10.00, "GPT-6 Sol"},
		{"gpt-6-luna*", baseEff, 0.10, 0.01, 0, 0.50, "GPT-6 Luna"},
		{"gpt-5.6-sol*", baseEff, 4.00, 0.40, 0, 20.00, "GPT-5.6 Sol"},
		{"gpt-5.6-terra*", baseEff, 2.00, 0.20, 0, 12.00, "GPT-5.6 Terra"},
		{"gpt-5.6-luna*", baseEff, 0.20, 0.02, 0, 1.20, "GPT-5.6 Luna"},
		{"gpt-5.4-mini*", baseEff, 0.75, 0.075, 0, 4.50, "GPT-5.4 Mini"},
		{"gpt-5.4-nano*", baseEff, 0.20, 0.02, 0, 1.25, "GPT-5.4 Nano"},
		{"gpt-5.4*", baseEff, 2.50, 0.25, 0, 15.00, "GPT-5.4"},
		{"gpt-5.3-codex*", baseEff, 1.75, 0.175, 0, 14.00, "GPT-5.3 Codex"},
		{"gpt-5.2*", baseEff, 1.75, 0.175, 0, 14.00, "GPT-5.2"},
		{"gpt-5-mini*", baseEff, 0.25, 0.025, 0, 2.00, "GPT-5 Mini"},
		{"gpt-5*", baseEff, 1.25, 0.125, 0, 10.00, "GPT-5"},
		{"codex-auto-review*", baseEff, 1.50, 0.15, 0, 6.00, "Codex Auto Review (editable default)"},
		{"o3*", baseEff, 2.00, 0.50, 0, 8.00, "OpenAI o3"},
		{"o4-mini*", baseEff, 1.10, 0.275, 0, 4.40, "OpenAI o4-mini"},
	}

	for _, d := range defaults {
		if _, err := s.UpsertModelRate(ctx, pricing.ModelRate{
			ProfileID:      directProfile.ID,
			ModelPattern:   d.pattern,
			EffectiveFrom:  d.effective,
			Unit:           pricing.UnitUSDPer1M,
			InputRate:      d.input,
			CacheReadRate:  d.cacheRead,
			CacheWriteRate: d.cacheWr,
			OutputRate:     d.output,
			Notes:          d.notes,
		}); err != nil {
			return err
		}
		// Seed equivalent credit rates at 100 credits = $1 ($0.01/credit) so credit
		// valuation works immediately and can be tuned per-model or via $/credit.
		if _, err := s.UpsertModelRate(ctx, pricing.ModelRate{
			ProfileID:      creditProfile.ID,
			ModelPattern:   d.pattern,
			EffectiveFrom:  d.effective,
			Unit:           pricing.UnitCreditsPer1M,
			InputRate:      d.input * 100,
			CacheReadRate:  d.cacheRead * 100,
			CacheWriteRate: d.cacheWr * 100,
			OutputRate:     d.output * 100,
			Notes:          d.notes,
		}); err != nil {
			return err
		}
	}
	return nil
}
