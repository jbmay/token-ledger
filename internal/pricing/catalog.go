package pricing

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	CatalogSourceModelsDev   = "models.dev"
	CatalogSourceAntigravity = "antigravity"
	CatalogSourceLiteLLM     = "litellm"
	CatalogSourceOpenRouter  = "openrouter"

	maxCatalogDownloadBytes = 30 << 20 // 30 MiB cap for remote JSON catalogs
)

var baselineEffectiveDate = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

// CatalogSource describes a built-in public pricing catalog source.
type CatalogSource struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	URL             string `json:"url"`
	Description     string `json:"description"`
	DefaultSelected bool   `json:"default_selected"`
}

// BuiltinCatalogSources returns the supported public model pricing catalog sources.
func BuiltinCatalogSources() []CatalogSource {
	return []CatalogSource{
		{
			ID:              CatalogSourceModelsDev,
			Name:            "models.dev",
			URL:             "https://models.dev/api.json",
			Description:     "OpenAI, Anthropic, Google & community model rates (USD per 1M tokens)",
			DefaultSelected: true,
		},
		{
			ID:              CatalogSourceAntigravity,
			Name:            "Antigravity Usage Monitor",
			URL:             "https://raw.githubusercontent.com/yuhuan-dev/antigravity-usage-monitor/main/pricing-catalog.json",
			Description:     "Antigravity-specific Gemini/Claude/Orchestrator slugs and effective-dated phases",
			DefaultSelected: true,
		},
		{
			ID:              CatalogSourceLiteLLM,
			Name:            "LiteLLM Pricing Catalog",
			URL:             "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json",
			Description:     "Broad LiteLLM community reference JSON (chat/responses models)",
			DefaultSelected: false,
		},
		{
			ID:              CatalogSourceOpenRouter,
			Name:            "OpenRouter Models API",
			URL:             "https://openrouter.ai/api/v1/models",
			Description:     "OpenRouter live model catalog & prompt caching rates",
			DefaultSelected: false,
		},
	}
}

// CatalogSourceByID returns the metadata for a built-in catalog source ID.
func CatalogSourceByID(id string) (CatalogSource, bool) {
	norm := strings.ToLower(strings.TrimSpace(id))
	for _, s := range BuiltinCatalogSources() {
		if s.ID == norm {
			return s, true
		}
	}
	return CatalogSource{}, false
}

// CatalogEntry represents one normalized pricing rule extracted from a public catalog.
type CatalogEntry struct {
	ModelPattern    string
	Aliases         []string
	Provider        string
	DisplayName     string
	EffectiveFrom   time.Time
	HasExplicitDate bool
	InputRate       float64 // USD per 1M tokens
	CacheReadRate   float64 // USD per 1M tokens
	CacheWriteRate  float64 // USD per 1M tokens
	OutputRate      float64 // USD per 1M tokens
	Source          string
	Notes           string
}

func roundRate6(v float64) float64 {
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*1_000_000) / 1_000_000
}

func roundRate4(v float64) float64 {
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10_000) / 10_000
}

func unprefixedSlug(raw string) (provider, slug string) {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if idx := strings.LastIndex(clean, "/"); idx >= 0 {
		p := strings.TrimSpace(clean[:idx])
		if slash := strings.Index(p, "/"); slash >= 0 {
			p = p[:slash]
		}
		return p, strings.TrimSpace(clean[idx+1:])
	}
	return "", clean
}

func providerPriority(p string) int {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "openai":
		return 1
	case "anthropic":
		return 2
	case "google", "gemini":
		return 3
	case "google-vertex", "vertex_ai-language-models":
		return 4
	case "google-vertex-anthropic":
		return 5
	default:
		return 10
	}
}

func isMajorProvider(p string) bool {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "openai", "anthropic", "google", "gemini", "antigravity", "claude", "gpt":
		return true
	default:
		return false
	}
}

// ParseModelsDevCatalog decodes models.dev/api.json into normalized USD/1M CatalogEntries.
func ParseModelsDevCatalog(data []byte) ([]CatalogEntry, error) {
	var root map[string]struct {
		Models map[string]struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Cost *struct {
				Input      float64 `json:"input"`
				Output     float64 `json:"output"`
				CacheRead  float64 `json:"cache_read"`
				CacheWrite float64 `json:"cache_write"`
			} `json:"cost"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("parse models.dev catalog: %w", err)
	}

	type scoredEntry struct {
		prio  int
		entry CatalogEntry
	}

	providers := make([]string, 0, len(root))
	for p := range root {
		providers = append(providers, p)
	}
	sort.Slice(providers, func(i, j int) bool {
		pi, pj := providerPriority(providers[i]), providerPriority(providers[j])
		if pi != pj {
			return pi < pj
		}
		return providers[i] < providers[j]
	})

	bySlug := make(map[string]scoredEntry)
	for _, provKey := range providers {
		provNorm := strings.ToLower(strings.TrimSpace(provKey))
		models := root[provKey].Models
		if len(models) == 0 {
			continue
		}
		modelKeys := make([]string, 0, len(models))
		for mk := range models {
			modelKeys = append(modelKeys, mk)
		}
		sort.Strings(modelKeys)

		for _, mk := range modelKeys {
			m := models[mk]
			if m.Cost == nil {
				continue
			}
			inR := roundRate6(m.Cost.Input)
			outR := roundRate6(m.Cost.Output)
			if inR <= 0 && outR <= 0 {
				continue
			}
			rawID := strings.ToLower(strings.TrimSpace(m.ID))
			if rawID == "" {
				rawID = strings.ToLower(strings.TrimSpace(mk))
			}
			_, slug := unprefixedSlug(rawID)
			if slug == "" {
				continue
			}
			aliases := []string{slug}
			if rawID != slug {
				aliases = append(aliases, rawID)
			}
			if provNorm != "" {
				aliases = append(aliases, provNorm+"/"+slug)
			}
			ce := CatalogEntry{
				ModelPattern:   slug,
				Aliases:        dedupeStrings(aliases),
				Provider:       provNorm,
				DisplayName:    strings.TrimSpace(m.Name),
				EffectiveFrom:  baselineEffectiveDate,
				InputRate:      inR,
				CacheReadRate:  roundRate6(m.Cost.CacheRead),
				CacheWriteRate: roundRate6(m.Cost.CacheWrite),
				OutputRate:     outR,
				Source:         CatalogSourceModelsDev,
				Notes:          fmt.Sprintf("models.dev (%s)", provNorm),
			}
			prio := providerPriority(provNorm)
			if prev, exists := bySlug[slug]; !exists || prio < prev.prio {
				bySlug[slug] = scoredEntry{prio: prio, entry: ce}
			}
		}
	}

	out := make([]CatalogEntry, 0, len(bySlug))
	keys := make([]string, 0, len(bySlug))
	for k := range bySlug {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, bySlug[k].entry)
	}
	return out, nil
}

// ParseAntigravityCatalog decodes antigravity-usage-monitor's pricing-catalog.json,
// preserving effective-dated phases when present.
func ParseAntigravityCatalog(data []byte) ([]CatalogEntry, error) {
	var root struct {
		CatalogVersion string `json:"catalogVersion"`
		Pricing        map[string]struct {
			Input  float64 `json:"input"`
			Cache  float64 `json:"cache"`
			Output float64 `json:"output"`
			Family string  `json:"family"`
			Short  string  `json:"short"`
			Phases []struct {
				From   string  `json:"from"`
				Until  string  `json:"until"`
				Input  float64 `json:"input"`
				Cache  float64 `json:"cache"`
				Output float64 `json:"output"`
			} `json:"phases"`
		} `json:"pricing"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("parse antigravity catalog: %w", err)
	}

	keys := make([]string, 0, len(root.Pricing))
	for k := range root.Pricing {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	notePrefix := "antigravity catalog"
	if ver := strings.TrimSpace(root.CatalogVersion); ver != "" {
		notePrefix = "antigravity catalog " + ver
	}

	var out []CatalogEntry
	for _, k := range keys {
		slug := strings.ToLower(strings.TrimSpace(k))
		if slug == "" {
			continue
		}
		item := root.Pricing[k]
		prov := strings.ToLower(strings.TrimSpace(item.Family))
		if prov == "" {
			prov = "antigravity"
		}
		if len(item.Phases) > 0 {
			for _, ph := range item.Phases {
				inR := roundRate6(ph.Input)
				outR := roundRate6(ph.Output)
				if inR <= 0 && outR <= 0 {
					continue
				}
				eff := baselineEffectiveDate
				if fromRaw := strings.TrimSpace(ph.From); fromRaw != "" {
					parsed, err := time.Parse(time.RFC3339Nano, fromRaw)
					if err != nil {
						parsed, err = time.Parse(time.RFC3339, fromRaw)
					}
					if err == nil {
						eff = parsed.UTC()
					}
				}
				out = append(out, CatalogEntry{
					ModelPattern:    slug,
					Aliases:         []string{slug},
					Provider:        prov,
					DisplayName:     strings.TrimSpace(item.Short),
					EffectiveFrom:   eff,
					HasExplicitDate: true,
					InputRate:       inR,
					CacheReadRate:   roundRate6(ph.Cache),
					OutputRate:      outR,
					Source:          CatalogSourceAntigravity,
					Notes:           notePrefix,
				})
			}
			continue
		}

		inR := roundRate6(item.Input)
		outR := roundRate6(item.Output)
		if inR <= 0 && outR <= 0 {
			continue
		}
		out = append(out, CatalogEntry{
			ModelPattern:  slug,
			Aliases:       []string{slug},
			Provider:      prov,
			DisplayName:   strings.TrimSpace(item.Short),
			EffectiveFrom: baselineEffectiveDate,
			InputRate:     inR,
			CacheReadRate: roundRate6(item.Cache),
			OutputRate:    outR,
			Source:        CatalogSourceAntigravity,
			Notes:         notePrefix,
		})
	}
	return out, nil
}

// ParseLiteLLMCatalog decodes LiteLLM's model_prices_and_context_window.json
// and scales per-token USD prices into USD per 1M tokens.
func ParseLiteLLMCatalog(data []byte) ([]CatalogEntry, error) {
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawMap); err != nil {
		return nil, fmt.Errorf("parse litellm catalog: %w", err)
	}

	type litellmItem struct {
		Mode                    string  `json:"mode"`
		Provider                string  `json:"litellm_provider"`
		InputCostPerToken       float64 `json:"input_cost_per_token"`
		OutputCostPerToken      float64 `json:"output_cost_per_token"`
		CacheReadInputTokenCost float64 `json:"cache_read_input_token_cost"`
		CacheCreationTokenCost  float64 `json:"cache_creation_input_token_cost"`
	}

	type scoredEntry struct {
		prio  int
		entry CatalogEntry
	}

	keys := make([]string, 0, len(rawMap))
	for k := range rawMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	bySlug := make(map[string]scoredEntry)
	for _, k := range keys {
		if k == "sample_spec" {
			continue
		}
		var item litellmItem
		if err := json.Unmarshal(rawMap[k], &item); err != nil {
			continue
		}
		mode := strings.ToLower(strings.TrimSpace(item.Mode))
		if mode != "" && mode != "chat" && mode != "responses" && mode != "completion" {
			continue
		}
		inR := roundRate6(item.InputCostPerToken * 1_000_000)
		outR := roundRate6(item.OutputCostPerToken * 1_000_000)
		if inR <= 0 && outR <= 0 {
			continue
		}
		rawLower := strings.ToLower(strings.TrimSpace(k))
		prefixProv, slug := unprefixedSlug(rawLower)
		if slug == "" {
			continue
		}
		prov := strings.ToLower(strings.TrimSpace(item.Provider))
		if prov == "" {
			prov = prefixProv
		}
		aliases := []string{slug}
		if rawLower != slug {
			aliases = append(aliases, rawLower)
		}
		ce := CatalogEntry{
			ModelPattern:   slug,
			Aliases:        dedupeStrings(aliases),
			Provider:       prov,
			EffectiveFrom:  baselineEffectiveDate,
			InputRate:      inR,
			CacheReadRate:  roundRate6(item.CacheReadInputTokenCost * 1_000_000),
			CacheWriteRate: roundRate6(item.CacheCreationTokenCost * 1_000_000),
			OutputRate:     outR,
			Source:         CatalogSourceLiteLLM,
			Notes:          fmt.Sprintf("litellm (%s)", prov),
		}
		prio := providerPriority(prov)
		if prefixProv == "" {
			// Direct unprefixed entry is slightly more authoritative than a prefixed duplicate.
			prio--
		}
		if prev, exists := bySlug[slug]; !exists || prio < prev.prio {
			bySlug[slug] = scoredEntry{prio: prio, entry: ce}
		}
	}

	outKeys := make([]string, 0, len(bySlug))
	for k := range bySlug {
		outKeys = append(outKeys, k)
	}
	sort.Strings(outKeys)
	out := make([]CatalogEntry, 0, len(outKeys))
	for _, k := range outKeys {
		out = append(out, bySlug[k].entry)
	}
	return out, nil
}

// ParseOpenRouterCatalog decodes OpenRouter's GET /api/v1/models JSON response
// and scales string USD/token fields into USD per 1M tokens.
func ParseOpenRouterCatalog(data []byte) ([]CatalogEntry, error) {
	var root struct {
		Data []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Pricing struct {
				Prompt          string `json:"prompt"`
				Completion      string `json:"completion"`
				InputCacheRead  string `json:"input_cache_read"`
				InputCacheWrite string `json:"input_cache_write"`
			} `json:"pricing"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("parse openrouter catalog: %w", err)
	}

	type scoredEntry struct {
		prio  int
		entry CatalogEntry
	}
	bySlug := make(map[string]scoredEntry)
	for _, m := range root.Data {
		rawID := strings.ToLower(strings.TrimSpace(m.ID))
		if rawID == "" || strings.Contains(rawID, ":") {
			// Skip OpenRouter routing variants such as :free, :extended, :nitro.
			continue
		}
		inTok, errIn := strconv.ParseFloat(strings.TrimSpace(m.Pricing.Prompt), 64)
		outTok, errOut := strconv.ParseFloat(strings.TrimSpace(m.Pricing.Completion), 64)
		if errIn != nil && errOut != nil {
			continue
		}
		if inTok < 0 || outTok < 0 {
			// Skip OpenRouter dynamic/placeholder negative values (e.g. "-1").
			continue
		}
		inR := roundRate6(inTok * 1_000_000)
		outR := roundRate6(outTok * 1_000_000)
		if inR <= 0 && outR <= 0 {
			continue
		}
		var crTok, cwTok float64
		if v, err := strconv.ParseFloat(strings.TrimSpace(m.Pricing.InputCacheRead), 64); err == nil && v > 0 {
			crTok = v
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(m.Pricing.InputCacheWrite), 64); err == nil && v > 0 {
			cwTok = v
		}

		prov, slug := unprefixedSlug(rawID)
		if slug == "" {
			continue
		}
		aliases := []string{slug}
		if rawID != slug {
			aliases = append(aliases, rawID)
		}
		ce := CatalogEntry{
			ModelPattern:   slug,
			Aliases:        dedupeStrings(aliases),
			Provider:       prov,
			DisplayName:    strings.TrimSpace(m.Name),
			EffectiveFrom:  baselineEffectiveDate,
			InputRate:      inR,
			CacheReadRate:  roundRate6(crTok * 1_000_000),
			CacheWriteRate: roundRate6(cwTok * 1_000_000),
			OutputRate:     outR,
			Source:         CatalogSourceOpenRouter,
			Notes:          fmt.Sprintf("openrouter (%s)", rawID),
		}
		prio := providerPriority(prov)
		if prev, exists := bySlug[slug]; !exists || prio < prev.prio {
			bySlug[slug] = scoredEntry{prio: prio, entry: ce}
		}
	}

	outKeys := make([]string, 0, len(bySlug))
	for k := range bySlug {
		outKeys = append(outKeys, k)
	}
	sort.Strings(outKeys)
	out := make([]CatalogEntry, 0, len(outKeys))
	for _, k := range outKeys {
		out = append(out, bySlug[k].entry)
	}
	return out, nil
}

// FetchAndParseCatalog fetches and parses a built-in catalog source.
func FetchAndParseCatalog(ctx context.Context, client *http.Client, sourceID, urlOverride string) ([]CatalogEntry, error) {
	src, ok := CatalogSourceByID(sourceID)
	if !ok {
		return nil, fmt.Errorf("unknown catalog source %q", sourceID)
	}
	targetURL := src.URL
	if strings.TrimSpace(urlOverride) != "" {
		targetURL = strings.TrimSpace(urlOverride)
	}
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "token-ledger/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", src.ID, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: HTTP %d", src.ID, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogDownloadBytes))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", src.ID, err)
	}

	switch src.ID {
	case CatalogSourceModelsDev:
		return ParseModelsDevCatalog(body)
	case CatalogSourceAntigravity:
		return ParseAntigravityCatalog(body)
	case CatalogSourceLiteLLM:
		return ParseLiteLLMCatalog(body)
	case CatalogSourceOpenRouter:
		return ParseOpenRouterCatalog(body)
	default:
		return nil, fmt.Errorf("unsupported catalog source %q", src.ID)
	}
}

// CatalogSyncOptions controls catalog filtering and merge behavior.
type CatalogSyncOptions struct {
	Scope string // "used" (default), "major", or "all"
	Mode  string // "add_missing" (default) or "update_changed"
	Now   time.Time
}

// CatalogSyncAction represents a planned rate insertion or update.
type CatalogSyncAction struct {
	Action      string    // "add" or "update"
	ProfileID   string    `json:"profile_id"`
	ProfileName string    `json:"profile_name"`
	Source      string    `json:"source"`
	Rate        ModelRate `json:"rate"`
}

// CatalogSyncPlan summarizes planned changes against a single Profile.
type CatalogSyncPlan struct {
	Actions         []CatalogSyncAction
	UnchangedCount  int
	UnmatchedModels []string
}

func sepNorm(s string) string {
	r := strings.NewReplacer(".", "-", "_", "-")
	return r.Replace(strings.ToLower(strings.TrimSpace(s)))
}

func stripTrailingDateSuffix(s string) string {
	// Handles YYYY-MM-DD (11 chars "-2026-03-01") or YYYYMMDD (9 chars "-20260301").
	if n := len(s); n > 11 && s[n-11] == '-' {
		tail := s[n-10:]
		if tail[4] == '-' && tail[7] == '-' && allDigits(tail[0:4]) && allDigits(tail[5:7]) && allDigits(tail[8:10]) {
			return s[:n-11]
		}
	}
	if n := len(s); n > 9 && s[n-9] == '-' {
		tail := s[n-8:]
		if allDigits(tail) && strings.HasPrefix(tail, "20") {
			return s[:n-9]
		}
	}
	return s
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func matchObservedEntries(obs string, entries []CatalogEntry) []CatalogEntry {
	clean := strings.ToLower(strings.TrimSpace(obs))
	if clean == "" {
		return nil
	}
	norm := sepNorm(clean)
	stripped := stripTrailingDateSuffix(clean)
	strippedNorm := sepNorm(stripped)

	collectGroup := func(firstIdx int) []CatalogEntry {
		src := entries[firstIdx].Source
		pat := entries[firstIdx].ModelPattern
		var matched []CatalogEntry
		for _, e := range entries {
			if e.Source == src && e.ModelPattern == pat {
				cp := e
				cp.ModelPattern = clean
				matched = append(matched, cp)
			}
		}
		return matched
	}

	// Pass 1: exact match on model pattern or alias.
	for i, e := range entries {
		if e.ModelPattern == clean {
			return collectGroup(i)
		}
		for _, al := range e.Aliases {
			if al == clean {
				return collectGroup(i)
			}
		}
	}
	// Pass 2: dot/hyphen/underscore normalization (e.g. claude-opus-4-6 <-> claude-opus-4.6).
	for i, e := range entries {
		if sepNorm(e.ModelPattern) == norm {
			return collectGroup(i)
		}
		for _, al := range e.Aliases {
			if sepNorm(al) == norm {
				return collectGroup(i)
			}
		}
	}
	// Pass 3: trailing date suffix stripped (e.g. gpt-5.4-2026-03-01 -> gpt-5.4).
	if stripped != clean {
		for i, e := range entries {
			if e.ModelPattern == stripped || sepNorm(e.ModelPattern) == strippedNorm {
				return collectGroup(i)
			}
			for _, al := range e.Aliases {
				if al == stripped || sepNorm(al) == strippedNorm {
					return collectGroup(i)
				}
			}
		}
	}
	return nil
}

func convertEntryForProfile(p Profile, e CatalogEntry) (unit string, in, cr, cw, out float64) {
	if p.Kind == ProfileKindCreditConsumption && p.DollarsPerCredit > 0 {
		dpc := p.DollarsPerCredit
		return UnitCreditsPer1M,
			roundRate4(e.InputRate / dpc),
			roundRate4(e.CacheReadRate / dpc),
			roundRate4(e.CacheWriteRate / dpc),
			roundRate4(e.OutputRate / dpc)
	}
	return UnitUSDPer1M,
		roundRate6(e.InputRate),
		roundRate6(e.CacheReadRate),
		roundRate6(e.CacheWriteRate),
		roundRate6(e.OutputRate)
}

func ratesApproxEqual(r ModelRate, unit string, in, cr, cw, out float64) bool {
	if r.Unit != unit {
		return false
	}
	const eps = 1e-4
	return math.Abs(r.InputRate-in) <= eps &&
		math.Abs(r.CacheReadRate-cr) <= eps &&
		math.Abs(r.CacheWriteRate-cw) <= eps &&
		math.Abs(r.OutputRate-out) <= eps
}

// BuildCatalogSyncPlan resolves which catalog rates should be added or updated for one profile.
func BuildCatalogSyncPlan(
	profile Profile,
	existingRates []ModelRate,
	observedModels []string,
	entries []CatalogEntry,
	opts CatalogSyncOptions,
) CatalogSyncPlan {
	scope := strings.ToLower(strings.TrimSpace(opts.Scope))
	if scope != "major" && scope != "all" {
		scope = "used"
	}
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode != "update_changed" {
		mode = "add_missing"
	}
	now := opts.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	var candidates []CatalogEntry
	var unmatched []string

	switch scope {
	case "used":
		seenObs := make(map[string]bool)
		for _, raw := range observedModels {
			obs := strings.ToLower(strings.TrimSpace(raw))
			if obs == "" || obs == "unknown" || seenObs[obs] {
				continue
			}
			seenObs[obs] = true
			matched := matchObservedEntries(obs, entries)
			if len(matched) == 0 {
				unmatched = append(unmatched, obs)
				continue
			}
			candidates = append(candidates, matched...)
		}
	case "major":
		seen := make(map[string]bool)
		for _, e := range entries {
			if !isMajorProvider(e.Provider) && e.Source != CatalogSourceAntigravity {
				continue
			}
			eff := e.EffectiveFrom
			if eff.IsZero() {
				eff = baselineEffectiveDate
			}
			k := e.ModelPattern + "|" + eff.UTC().Format("2006-01-02")
			if seen[k] {
				continue
			}
			seen[k] = true
			candidates = append(candidates, e)
		}
	case "all":
		const maxAllEntries = 2000
		seen := make(map[string]bool)
		for _, e := range entries {
			eff := e.EffectiveFrom
			if eff.IsZero() {
				eff = baselineEffectiveDate
			}
			k := e.ModelPattern + "|" + eff.UTC().Format("2006-01-02")
			if seen[k] {
				continue
			}
			seen[k] = true
			candidates = append(candidates, e)
			if len(candidates) >= maxAllEntries {
				break
			}
		}
	}

	eng := NewEngine(profile, existingRates)
	existingByPatternDate := make(map[string]ModelRate, len(existingRates))
	for _, rt := range existingRates {
		k := strings.ToLower(strings.TrimSpace(rt.ModelPattern)) + "|" + rt.EffectiveFrom.UTC().Format("2006-01-02")
		existingByPatternDate[k] = rt
	}

	var plan CatalogSyncPlan
	plan.UnmatchedModels = unmatched

	for _, cand := range candidates {
		pat := strings.ToLower(strings.TrimSpace(cand.ModelPattern))
		if pat == "" {
			continue
		}
		eff := cand.EffectiveFrom.UTC()
		if eff.IsZero() {
			eff = baselineEffectiveDate
		}
		unit, inR, crR, cwR, outR := convertEntryForProfile(profile, cand)
		if inR <= 0 && outR <= 0 {
			continue
		}

		exactKey := pat + "|" + eff.Format("2006-01-02")
		if ex, ok := existingByPatternDate[exactKey]; ok {
			if ratesApproxEqual(ex, unit, inR, crR, cwR, outR) {
				plan.UnchangedCount++
				continue
			}
			if mode == "update_changed" {
				updated := ex
				updated.Unit = unit
				updated.InputRate = inR
				updated.CacheReadRate = crR
				updated.CacheWriteRate = cwR
				updated.OutputRate = outR
				updated.Notes = cand.Notes
				plan.Actions = append(plan.Actions, CatalogSyncAction{
					Action:      "update",
					ProfileID:   profile.ID,
					ProfileName: profile.Name,
					Source:      cand.Source,
					Rate:        updated,
				})
				existingByPatternDate[exactKey] = updated
			} else {
				plan.UnchangedCount++
			}
			continue
		}

		if cand.HasExplicitDate {
			newRate := ModelRate{
				ProfileID:      profile.ID,
				ModelPattern:   pat,
				EffectiveFrom:  eff,
				Unit:           unit,
				InputRate:      inR,
				CacheReadRate:  crR,
				CacheWriteRate: cwR,
				OutputRate:     outR,
				Notes:          cand.Notes,
			}
			plan.Actions = append(plan.Actions, CatalogSyncAction{
				Action:      "add",
				ProfileID:   profile.ID,
				ProfileName: profile.Name,
				Source:      cand.Source,
				Rate:        newRate,
			})
			existingByPatternDate[exactKey] = newRate
			continue
		}

		curRule, matched := eng.ResolveRate(pat, today)
		if !matched {
			newRate := ModelRate{
				ProfileID:      profile.ID,
				ModelPattern:   pat,
				EffectiveFrom:  baselineEffectiveDate,
				Unit:           unit,
				InputRate:      inR,
				CacheReadRate:  crR,
				CacheWriteRate: cwR,
				OutputRate:     outR,
				Notes:          cand.Notes,
			}
			plan.Actions = append(plan.Actions, CatalogSyncAction{
				Action:      "add",
				ProfileID:   profile.ID,
				ProfileName: profile.Name,
				Source:      cand.Source,
				Rate:        newRate,
			})
			existingByPatternDate[pat+"|"+baselineEffectiveDate.Format("2006-01-02")] = newRate
			continue
		}

		if ratesApproxEqual(curRule, unit, inR, crR, cwR, outR) {
			plan.UnchangedCount++
			continue
		}
		if mode != "update_changed" {
			plan.UnchangedCount++
			continue
		}

		todayKey := pat + "|" + today.Format("2006-01-02")
		if exToday, hasToday := existingByPatternDate[todayKey]; hasToday {
			if ratesApproxEqual(exToday, unit, inR, crR, cwR, outR) {
				plan.UnchangedCount++
				continue
			}
			updated := exToday
			updated.Unit = unit
			updated.InputRate = inR
			updated.CacheReadRate = crR
			updated.CacheWriteRate = cwR
			updated.OutputRate = outR
			updated.Notes = cand.Notes
			plan.Actions = append(plan.Actions, CatalogSyncAction{
				Action:      "update",
				ProfileID:   profile.ID,
				ProfileName: profile.Name,
				Source:      cand.Source,
				Rate:        updated,
			})
			existingByPatternDate[todayKey] = updated
		} else {
			newRate := ModelRate{
				ProfileID:      profile.ID,
				ModelPattern:   pat,
				EffectiveFrom:  today,
				Unit:           unit,
				InputRate:      inR,
				CacheReadRate:  crR,
				CacheWriteRate: cwR,
				OutputRate:     outR,
				Notes:          cand.Notes,
			}
			plan.Actions = append(plan.Actions, CatalogSyncAction{
				Action:      "add",
				ProfileID:   profile.ID,
				ProfileName: profile.Name,
				Source:      cand.Source,
				Rate:        newRate,
			})
			existingByPatternDate[todayKey] = newRate
		}
	}

	return plan
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
