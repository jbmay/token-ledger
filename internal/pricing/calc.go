// Package pricing implements effective-dated USD model rate resolution and
// billing-cycle subscription ROI math.
package pricing

import (
	"math"
	"sort"
	"strings"
	"time"
)

const (
	DefaultProfileID = "direct-api"
	UnitUSDPer1M     = "usd_per_1m"
)

// ModelRate represents an effective-dated USD per 1M token rate rule.
type ModelRate struct {
	ID             string    `json:"id"`
	ProfileID      string    `json:"profile_id,omitempty"`
	ModelPattern   string    `json:"model_pattern"`
	EffectiveFrom  time.Time `json:"effective_from"`
	Unit           string    `json:"unit,omitempty"`
	InputRate      float64   `json:"input_rate"`
	CacheReadRate  float64   `json:"cache_read_rate"`
	CacheWriteRate float64   `json:"cache_write_rate"`
	OutputRate     float64   `json:"output_rate"`
	Notes          string    `json:"notes,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// Subscription represents a recurring monthly plan to compare consumption against.
type Subscription struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	Harness         string    `json:"harness,omitempty"`
	MonthlyCostUSD  float64   `json:"monthly_cost_usd"`
	BillingCycleDay int       `json:"billing_cycle_day"`
	StartedAt       string    `json:"started_at"`          // YYYY-MM-DD
	EndedAt         string    `json:"ended_at,omitempty"`  // YYYY-MM-DD or ""
	Notes           string    `json:"notes,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// TokenUsage captures the numeric counts needed to price an invocation or aggregate.
type TokenUsage struct {
	Model            string
	OccurredAt       time.Time
	InputTokens      int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	OutputTokens     int64
}

// CostResult holds the evaluated USD cost and matched rule metadata for a usage record.
type CostResult struct {
	USD       float64
	Matched   bool
	RateID    string
	RuleMatch string
}

// Engine evaluates token usage against effective-dated USD rate cards.
type Engine struct {
	exact     map[string][]ModelRate // model -> sorted descending by EffectiveFrom
	wildcards []wildcardGroup        // sorted longest prefix first
}

type wildcardGroup struct {
	prefix string
	rates  []ModelRate // sorted descending by EffectiveFrom
}

// NewEngine compiles rate rules for fast model/date lookups.
func NewEngine(rates []ModelRate) *Engine {
	e := &Engine{
		exact: make(map[string][]ModelRate),
	}
	wildMap := make(map[string][]ModelRate)
	for _, r := range rates {
		pat := strings.ToLower(strings.TrimSpace(r.ModelPattern))
		if pat == "" {
			continue
		}
		r.ModelPattern = pat
		if strings.HasSuffix(pat, "*") {
			prefix := strings.TrimSuffix(pat, "*")
			wildMap[prefix] = append(wildMap[prefix], r)
		} else {
			e.exact[pat] = append(e.exact[pat], r)
		}
	}
	sortDesc := func(rs []ModelRate) {
		sort.Slice(rs, func(i, j int) bool {
			return rs[i].EffectiveFrom.After(rs[j].EffectiveFrom)
		})
	}
	for k, rs := range e.exact {
		sortDesc(rs)
		e.exact[k] = rs
	}
	for prefix, rs := range wildMap {
		sortDesc(rs)
		e.wildcards = append(e.wildcards, wildcardGroup{prefix: prefix, rates: rs})
	}
	sort.Slice(e.wildcards, func(i, j int) bool {
		if len(e.wildcards[i].prefix) != len(e.wildcards[j].prefix) {
			return len(e.wildcards[i].prefix) > len(e.wildcards[j].prefix)
		}
		return e.wildcards[i].prefix < e.wildcards[j].prefix
	})
	return e
}

// ResolveRate finds the effective ModelRate for model at timestamp at.
// Exact matches take precedence over longest-prefix wildcard matches.
func (e *Engine) ResolveRate(model string, at time.Time) (ModelRate, bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return ModelRate{}, false
	}
	if rs, ok := e.exact[m]; ok {
		if r, found := pickEffective(rs, at); found {
			return r, true
		}
	}
	for _, wg := range e.wildcards {
		if strings.HasPrefix(m, wg.prefix) {
			if r, found := pickEffective(wg.rates, at); found {
				return r, true
			}
		}
	}
	return ModelRate{}, false
}

func pickEffective(sortedDesc []ModelRate, at time.Time) (ModelRate, bool) {
	if len(sortedDesc) == 0 {
		return ModelRate{}, false
	}
	atUTC := at.UTC()
	for _, r := range sortedDesc {
		if !r.EffectiveFrom.UTC().After(atUTC) {
			return r, true
		}
	}
	// If an historical event predates all configured effective dates, fall back
	// to the earliest configured rate so older backfilled usage still prices cleanly.
	return sortedDesc[len(sortedDesc)-1], true
}

// Evaluate computes the USD cost of a single usage step.
func (e *Engine) Evaluate(u TokenUsage) CostResult {
	rate, ok := e.ResolveRate(u.Model, u.OccurredAt)
	if !ok {
		return CostResult{}
	}
	usd := (float64(u.InputTokens)*rate.InputRate +
		float64(u.CacheReadTokens)*rate.CacheReadRate +
		float64(u.CacheWriteTokens)*rate.CacheWriteRate +
		float64(u.OutputTokens)*rate.OutputRate) / 1_000_000.0

	return CostResult{
		USD:       usd,
		Matched:   true,
		RateID:    rate.ID,
		RuleMatch: rate.ModelPattern,
	}
}

// BillingCycleWindow returns the [start, end) UTC window containing ref for a
// monthly billing cycle anchored on billingDay (1..28).
func BillingCycleWindow(ref time.Time, billingDay int) (time.Time, time.Time) {
	if billingDay < 1 {
		billingDay = 1
	}
	if billingDay > 28 {
		billingDay = 28
	}
	u := ref.UTC()
	y, m, d := u.Date()
	start := time.Date(y, m, billingDay, 0, 0, 0, 0, time.UTC)
	if d < billingDay {
		start = start.AddDate(0, -1, 0)
	}
	end := start.AddDate(0, 1, 0)
	return start, end
}

// HarnessMatchesScope checks whether a recorded event harness matches a configured
// subscription or filter scope. Empty or "all" scopes match every harness; comma-separated
// scopes match any listed entry; and the "agy" family matches agy-cli, agy-desktop, and agy-ide.
func HarnessMatchesScope(scope, harness string) bool {
	sc := strings.ToLower(strings.TrimSpace(scope))
	h := strings.ToLower(strings.TrimSpace(harness))
	if sc == "" || sc == "all" {
		return true
	}
	if h == "" {
		return false
	}
	for _, rawPart := range strings.Split(sc, ",") {
		part := strings.TrimSpace(rawPart)
		if part == "" {
			continue
		}
		if part == "all" || part == h {
			return true
		}
		if part == "agy" && (h == "agy" || h == "agy-cli" || h == "agy-desktop" || h == "agy-ide") {
			return true
		}
	}
	return false
}

// SubscriptionCoversEvent reports whether sub actively covers an invocation for (harness, at).
func SubscriptionCoversEvent(sub Subscription, harness string, at time.Time) bool {
	if sub.MonthlyCostUSD <= 0 {
		return false
	}
	if !HarnessMatchesScope(sub.Harness, harness) {
		return false
	}
	subStart, err := time.Parse("2006-01-02", strings.TrimSpace(sub.StartedAt))
	if err != nil {
		return false
	}
	atUTC := at.UTC()
	if atUTC.Before(subStart.UTC()) {
		return false
	}
	if strings.TrimSpace(sub.EndedAt) != "" {
		parsed, err := time.Parse("2006-01-02", strings.TrimSpace(sub.EndedAt))
		if err != nil {
			return false
		}
		// EndedAt is inclusive of that calendar date.
		subEnd := parsed.UTC().AddDate(0, 0, 1)
		if !atUTC.Before(subEnd) {
			return false
		}
	}
	return true
}

// SubscriptionsCoverEvent reports whether any configured subscription covers (harness, at).
func SubscriptionsCoverEvent(subs []Subscription, harness string, at time.Time) bool {
	for _, s := range subs {
		if SubscriptionCoversEvent(s, harness, at) {
			return true
		}
	}
	return false
}

func subscriptionOverlapsRange(s Subscription, fromUTC, toUTC time.Time, hf string) (time.Time, time.Time, bool) {
	if s.MonthlyCostUSD <= 0 {
		return time.Time{}, time.Time{}, false
	}
	if hf != "" && !HarnessMatchesScope(s.Harness, hf) && !HarnessMatchesScope(hf, s.Harness) {
		return time.Time{}, time.Time{}, false
	}
	subStart, err := time.Parse("2006-01-02", strings.TrimSpace(s.StartedAt))
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	subStart = subStart.UTC()
	var subEnd time.Time
	hasEnd := false
	if strings.TrimSpace(s.EndedAt) != "" {
		if parsed, err := time.Parse("2006-01-02", strings.TrimSpace(s.EndedAt)); err == nil {
			// EndedAt is inclusive of that calendar date.
			subEnd = parsed.UTC().AddDate(0, 0, 1)
			hasEnd = true
		}
	}

	winStart := fromUTC
	if subStart.After(winStart) {
		winStart = subStart
	}
	winEnd := toUTC
	if hasEnd && subEnd.Before(winEnd) {
		winEnd = subEnd
	}
	if !winEnd.After(winStart) {
		return time.Time{}, time.Time{}, false
	}
	return winStart, winEnd, true
}

// ActiveSubscriptionsCountInRange counts subscriptions active during [from, to) UTC
// whose scope overlaps harnessFilter.
func ActiveSubscriptionsCountInRange(subs []Subscription, from, to time.Time, harnessFilter string) int {
	fromUTC := from.UTC()
	toUTC := to.UTC()
	if !toUTC.After(fromUTC) {
		return 0
	}
	hf := strings.ToLower(strings.TrimSpace(harnessFilter))
	count := 0
	for _, s := range subs {
		if _, _, ok := subscriptionOverlapsRange(s, fromUTC, toUTC, hf); ok {
			count++
		}
	}
	return count
}

// SubscriptionCostInRange calculates the total pro-rated subscription spend across
// [from, to) UTC for all subscriptions matching harnessFilter ("" matches all).
// When [from, to) matches a full calendar/billing month (same day-of-month, +1 month)
// and a subscription is active for the entire window, it returns the exact MonthlyCostUSD.
func SubscriptionCostInRange(subs []Subscription, from, to time.Time, harnessFilter string) float64 {
	fromUTC := from.UTC()
	toUTC := to.UTC()
	if !toUTC.After(fromUTC) {
		return 0
	}
	hf := strings.ToLower(strings.TrimSpace(harnessFilter))
	isExactBillingMonth := fromUTC.AddDate(0, 1, 0).Equal(toUTC)

	var total float64
	for _, s := range subs {
		winStart, winEnd, ok := subscriptionOverlapsRange(s, fromUTC, toUTC, hf)
		if !ok {
			continue
		}

		if isExactBillingMonth && winStart.Equal(fromUTC) && winEnd.Equal(toUTC) {
			total += s.MonthlyCostUSD
			continue
		}

		// Pro-rate accurately month by month.
		cur := winStart
		for cur.Before(winEnd) {
			y, m, _ := cur.Date()
			monthStart := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
			nextMonth := monthStart.AddDate(0, 1, 0)
			segEnd := winEnd
			if nextMonth.Before(segEnd) {
				segEnd = nextMonth
			}
			monthDur := nextMonth.Sub(monthStart).Seconds()
			segDur := segEnd.Sub(cur).Seconds()
			if monthDur > 0 && segDur > 0 {
				total += s.MonthlyCostUSD * (segDur / monthDur)
			}
			cur = segEnd
		}
	}
	return math.Round(total*10000) / 10000
}
