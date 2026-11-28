package pricing

import (
	"testing"
	"time"
)

func TestParsePublicCatalogFormats(t *testing.T) {
	modelsDevJSON := []byte(`{
		"azure": {
			"models": {
				"gpt-5.4": { "id": "gpt-5.4", "name": "Azure GPT-5.4", "cost": { "input": 9.9, "output": 99.0 } }
			}
		},
		"openai": {
			"models": {
				"gpt-5.4": { "id": "gpt-5.4", "name": "GPT-5.4", "cost": { "input": 2.5, "output": 15.0, "cache_read": 0.25 } }
			}
		},
		"anthropic": {
			"models": {
				"claude-opus-4-6": { "id": "claude-opus-4-6", "name": "Claude Opus 4.6", "cost": { "input": 5.0, "output": 25.0, "cache_read": 0.5, "cache_write": 6.25 } }
			}
		}
	}`)
	mdEntries, err := ParseModelsDevCatalog(modelsDevJSON)
	if err != nil {
		t.Fatalf("ParseModelsDevCatalog: %v", err)
	}
	if len(mdEntries) != 2 {
		t.Fatalf("expected 2 models.dev entries, got %d", len(mdEntries))
	}
	for _, e := range mdEntries {
		if e.ModelPattern == "gpt-5.4" && (e.Provider != "openai" || !almostEqual(e.InputRate, 2.5, 1e-6)) {
			t.Fatalf("expected first-party openai rate to beat azure, got %+v", e)
		}
		if e.ModelPattern == "claude-opus-4-6" && !almostEqual(e.CacheWriteRate, 6.25, 1e-6) {
			t.Fatalf("expected cache_write 6.25, got %+v", e)
		}
	}

	agyJSON := []byte(`{
		"catalogVersion": "2026.11.25.1",
		"pricing": {
			"gemini-4-carbon-high": {
				"input": 2.0, "cache": 0.1, "output": 10.0, "family": "Gemini",
				"phases": [
					{ "until": "2026-12-01T00:00:00Z", "input": 2.0, "cache": 0.1, "output": 10.0 },
					{ "from": "2026-12-01T00:00:00Z", "input": 4.0, "cache": 0.2, "output": 20.0 }
				]
			}
		}
	}`)
	agyEntries, err := ParseAntigravityCatalog(agyJSON)
	if err != nil {
		t.Fatalf("ParseAntigravityCatalog: %v", err)
	}
	if len(agyEntries) != 2 || !agyEntries[0].HasExplicitDate || !almostEqual(agyEntries[1].InputRate, 4.0, 1e-6) {
		t.Fatalf("unexpected antigravity phased entries: %+v", agyEntries)
	}

	litellmJSON := []byte(`{
		"sample_spec": { "input_cost_per_token": 1 },
		"dall-e-3": { "mode": "image_generation", "input_cost_per_token": 0.001 },
		"gemini/gemini-2.5-pro": { "mode": "chat", "litellm_provider": "gemini", "input_cost_per_token": 0.00000125, "output_cost_per_token": 0.00001, "cache_read_input_token_cost": 1.25e-7 }
	}`)
	liteEntries, err := ParseLiteLLMCatalog(litellmJSON)
	if err != nil {
		t.Fatalf("ParseLiteLLMCatalog: %v", err)
	}
	if len(liteEntries) != 1 || liteEntries[0].ModelPattern != "gemini-2.5-pro" || !almostEqual(liteEntries[0].InputRate, 1.25, 1e-6) {
		t.Fatalf("unexpected litellm entries: %+v", liteEntries)
	}

	orJSON := []byte(`{
		"data": [
			{ "id": "openai/gpt-5:free", "pricing": { "prompt": "0", "completion": "0" } },
			{ "id": "openrouter/auto", "pricing": { "prompt": "-1", "completion": "-1" } },
			{ "id": "anthropic/claude-sonnet-4", "name": "Claude Sonnet 4", "pricing": { "prompt": "0.000003", "completion": "0.000015", "input_cache_read": "0.0000003", "input_cache_write": "0.00000375" } }
		]
	}`)
	orEntries, err := ParseOpenRouterCatalog(orJSON)
	if err != nil {
		t.Fatalf("ParseOpenRouterCatalog: %v", err)
	}
	if len(orEntries) != 1 || orEntries[0].ModelPattern != "claude-sonnet-4" || !almostEqual(orEntries[0].OutputRate, 15.0, 1e-6) {
		t.Fatalf("unexpected openrouter entries: %+v", orEntries)
	}
}

func TestBuildCatalogSyncPlanMergeAndCreditScaling(t *testing.T) {
	directProf := Profile{ID: "direct-api", Name: "Direct API", Kind: ProfileKindDirectAPI}
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	existing := []ModelRate{
		{
			ID:            "existing-gpt",
			ProfileID:     "direct-api",
			ModelPattern:  "gpt-5*",
			EffectiveFrom: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
			Unit:          UnitUSDPer1M,
			InputRate:     1.0,
			OutputRate:    8.0,
		},
	}
	entries := []CatalogEntry{
		{
			ModelPattern:  "claude-opus-4-6",
			Aliases:       []string{"claude-opus-4-6", "anthropic/claude-opus-4-6"},
			Provider:      "anthropic",
			EffectiveFrom: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
			InputRate:     5.0,
			CacheReadRate: 0.5,
			OutputRate:    25.0,
			Source:        CatalogSourceModelsDev,
		},
		{
			ModelPattern:  "gpt-5.4",
			Aliases:       []string{"gpt-5.4"},
			Provider:      "openai",
			EffectiveFrom: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
			InputRate:     2.5,
			CacheReadRate: 0.25,
			OutputRate:    15.0,
			Source:        CatalogSourceModelsDev,
		},
	}
	observed := []string{"claude-opus-4.6", "gpt-5.4-2026-03-01", "custom-internal-model"}

	// add_missing adds unpriced claude-opus-4.6, skips gpt-5.4 because gpt-5* already matches, and reports custom-internal-model unmatched.
	planAdd := BuildCatalogSyncPlan(directProf, existing, observed, entries, CatalogSyncOptions{
		Scope: "used",
		Mode:  "add_missing",
		Now:   now,
	})
	if len(planAdd.Actions) != 1 || planAdd.Actions[0].Action != "add" || planAdd.Actions[0].Rate.ModelPattern != "claude-opus-4.6" {
		t.Fatalf("unexpected add_missing plan: %+v", planAdd)
	}
	if planAdd.UnchangedCount != 1 || len(planAdd.UnmatchedModels) != 1 || planAdd.UnmatchedModels[0] != "custom-internal-model" {
		t.Fatalf("unexpected unmatched/unchanged counts: %+v", planAdd)
	}

	// update_changed adds a new effective date (today) for gpt-5.4-2026-03-01 instead of clobbering historical wildcard pricing.
	planUpd := BuildCatalogSyncPlan(directProf, existing, observed, entries, CatalogSyncOptions{
		Scope: "used",
		Mode:  "update_changed",
		Now:   now,
	})
	if len(planUpd.Actions) != 2 {
		t.Fatalf("expected 2 actions in update_changed, got %+v", planUpd.Actions)
	}
	if planUpd.Actions[1].Rate.ModelPattern != "gpt-5.4-2026-03-01" || planUpd.Actions[1].Rate.EffectiveFrom.Format("2006-01-02") != "2026-11-28" {
		t.Fatalf("expected today's effective date on updated model rule, got %+v", planUpd.Actions[1].Rate)
	}

	// Same-day exact update reuses existing Rate.ID so UpsertModelRate won't duplicate rows.
	sameDayExisting := append(existing, ModelRate{
		ID:            "exact-row-id",
		ProfileID:     "direct-api",
		ModelPattern:  "claude-opus-4.6",
		EffectiveFrom: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		Unit:          UnitUSDPer1M,
		InputRate:     4.0,
		OutputRate:    20.0,
	})
	planReuseID := BuildCatalogSyncPlan(directProf, sameDayExisting, []string{"claude-opus-4.6"}, entries, CatalogSyncOptions{
		Scope: "used",
		Mode:  "update_changed",
		Now:   now,
	})
	if len(planReuseID.Actions) != 1 || planReuseID.Actions[0].Action != "update" || planReuseID.Actions[0].Rate.ID != "exact-row-id" {
		t.Fatalf("expected existing Rate ID preserved on update, got %+v", planReuseID.Actions)
	}

	// Credit profile scales USD/1M into credits/1M using DollarsPerCredit.
	creditProf := Profile{ID: "credit-consumption", Kind: ProfileKindCreditConsumption, DollarsPerCredit: 0.01}
	creditPlan := BuildCatalogSyncPlan(creditProf, nil, []string{"claude-opus-4.6"}, entries, CatalogSyncOptions{Scope: "used", Now: now})
	if len(creditPlan.Actions) != 1 || creditPlan.Actions[0].Rate.Unit != UnitCreditsPer1M || !almostEqual(creditPlan.Actions[0].Rate.InputRate, 500, 1e-4) {
		t.Fatalf("expected credit-scaled rate 500 credits/1M, got %+v", creditPlan.Actions)
	}
}
