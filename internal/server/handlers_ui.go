package server

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jbmay/token-ledger/internal/pricing"
	"github.com/jbmay/token-ledger/internal/store"
)

type dashboardKPIs struct {
	TotalSteps               int64   `json:"total_steps"`
	InputTokens              int64   `json:"input_tokens"`
	CacheReadTokens          int64   `json:"cache_read_tokens"`
	CacheWriteTokens         int64   `json:"cache_write_tokens"`
	OutputTokens             int64   `json:"output_tokens"`
	ThinkingTokens           int64   `json:"thinking_tokens"`
	TotalTokens              int64   `json:"total_tokens"`
	ActiveUSD                float64 `json:"active_usd"`
	ActiveCredits            float64 `json:"active_credits"`
	CoveredActiveUSD         float64 `json:"covered_active_usd"`
	UncoveredActiveUSD       float64 `json:"uncovered_active_usd"`
	CoveredSteps             int64   `json:"covered_steps"`
	UncoveredSteps           int64   `json:"uncovered_steps"`
	DirectAPIUSD             float64 `json:"direct_api_usd"`
	CreditConsumptionUSD     float64 `json:"credit_consumption_usd"`
	CreditConsumptionCredits float64 `json:"credit_consumption_credits"`
	SubscriptionCostUSD      float64 `json:"subscription_cost_usd"`
	ActiveSubscriptionsCount int     `json:"active_subscriptions_count"`
	NetSavingsUSD            float64 `json:"net_savings_usd"`
	ROIMultiplier            float64 `json:"roi_multiplier"`
	PricedSteps              int64   `json:"priced_steps"`
	UnpricedSteps            int64   `json:"unpriced_steps"`
}

type breakdownRow struct {
	Key              string  `json:"key"`
	Steps            int64   `json:"steps"`
	InputTokens      int64   `json:"input_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	ThinkingTokens   int64   `json:"thinking_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	ActiveUSD        float64 `json:"active_usd"`
	ActiveCredits    float64 `json:"active_credits"`
	DirectAPIUSD     float64 `json:"direct_api_usd"`
	CreditUSD        float64 `json:"credit_usd"`
	Priced           bool    `json:"priced"`
	Covered          bool    `json:"covered"`
}

type timeBucket struct {
	Bucket           string  `json:"bucket"`
	Steps            int64   `json:"steps"`
	InputTokens      int64   `json:"input_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	ThinkingTokens   int64   `json:"thinking_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	ActiveUSD        float64 `json:"active_usd"`
	DirectAPIUSD     float64 `json:"direct_api_usd"`
	CreditUSD        float64 `json:"credit_usd"`
}

type unpricedModelInfo struct {
	Model           string    `json:"model"`
	Steps           int64     `json:"steps"`
	InputTokens     int64     `json:"input_tokens"`
	CacheReadTokens int64     `json:"cache_read_tokens"`
	OutputTokens    int64     `json:"output_tokens"`
	TotalTokens     int64     `json:"total_tokens"`
	LastSeen        time.Time `json:"last_seen"`
}

func parseTimeParam(raw string, endExclusiveDate bool) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if len(raw) == 10 {
		t, err := time.Parse("2006-01-02", raw)
		if err != nil {
			return time.Time{}, err
		}
		if endExclusiveDate {
			t = t.AddDate(0, 0, 1)
		}
		return t.UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

func parseUsageFilter(r *http.Request) (store.UsageFilter, string, error) {
	q := r.URL.Query()
	now := time.Now().UTC()

	from, err := parseTimeParam(q.Get("from"), false)
	if err != nil {
		return store.UsageFilter{}, "", fmt.Errorf("invalid from parameter: %w", err)
	}
	to, err := parseTimeParam(q.Get("to"), true)
	if err != nil {
		return store.UsageFilter{}, "", fmt.Errorf("invalid to parameter: %w", err)
	}
	if from.IsZero() && to.IsZero() && q.Get("all_time") != "true" {
		// Default to last 30 days.
		to = time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
		from = to.AddDate(0, 0, -30)
	}

	gran := strings.ToLower(strings.TrimSpace(q.Get("granularity")))
	if gran != "week" && gran != "month" {
		gran = "day"
	}

	return store.UsageFilter{
		From:    from,
		To:      to,
		Harness: q.Get("harness"),
		HostID:  q.Get("host_id"),
		Model:   q.Get("model"),
		Project: q.Get("project"),
	}, gran, nil
}

func (s *Server) loadPricingEngines(r *http.Request, requestedProfileID string) (
	profiles []pricing.Profile,
	activeProfile pricing.Profile,
	activeEng *pricing.Engine,
	directEng *pricing.Engine,
	creditEng *pricing.Engine,
	err error,
) {
	ctx := r.Context()
	profiles, err = s.store.ListProfiles(ctx)
	if err != nil {
		return
	}
	allRates, err := s.store.ListModelRates(ctx, "")
	if err != nil {
		return
	}
	ratesByProfile := make(map[string][]pricing.ModelRate, len(profiles))
	for _, rt := range allRates {
		ratesByProfile[rt.ProfileID] = append(ratesByProfile[rt.ProfileID], rt)
	}

	var directProf, creditProf *pricing.Profile
	reqID := strings.TrimSpace(requestedProfileID)
	for i := range profiles {
		p := profiles[i]
		if reqID != "" && p.ID == reqID {
			activeProfile = p
		}
		if activeProfile.ID == "" && p.IsDefault {
			activeProfile = p
		}
		if directProf == nil && p.Kind == pricing.ProfileKindDirectAPI {
			cp := p
			directProf = &cp
		}
		if creditProf == nil && p.Kind == pricing.ProfileKindCreditConsumption {
			cp := p
			creditProf = &cp
		}
	}
	if activeProfile.ID == "" && len(profiles) > 0 {
		activeProfile = profiles[0]
	}

	if activeProfile.ID != "" {
		activeEng = pricing.NewEngine(activeProfile, ratesByProfile[activeProfile.ID])
	}
	if directProf != nil {
		directEng = pricing.NewEngine(*directProf, ratesByProfile[directProf.ID])
	}
	if creditProf != nil {
		creditEng = pricing.NewEngine(*creditProf, ratesByProfile[creditProf.ID])
	}
	return
}

func bucketKey(t time.Time, gran string) string {
	u := t.UTC()
	switch gran {
	case "month":
		return u.Format("2006-01")
	case "week":
		// ISO week start (Monday).
		wd := int(u.Weekday())
		if wd == 0 {
			wd = 7
		}
		mon := u.AddDate(0, 0, -(wd - 1))
		return mon.Format("2006-01-02")
	default:
		return u.Format("2006-01-02")
	}
}

func roundMoney(v float64) float64 {
	return math.Round(v*1000000) / 1000000
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	filter, gran, err := parseUsageFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	profiles, activeProfile, activeEng, directEng, creditEng, err := s.loadPricingEngines(r, r.URL.Query().Get("profile_id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load pricing profiles")
		return
	}
	records, err := s.store.QueryUsage(ctx, filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to query usage")
		return
	}
	subs, err := s.store.ListSubscriptions(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load subscriptions")
		return
	}
	filterOpts, err := s.store.GetFilterOptions(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load filters")
		return
	}

	var kpis dashboardKPIs
	byModel := make(map[string]*breakdownRow)
	byHarness := make(map[string]*breakdownRow)
	byHost := make(map[string]*breakdownRow)
	byProject := make(map[string]*breakdownRow)
	buckets := make(map[string]*timeBucket)
	unpriced := make(map[string]*unpricedModelInfo)

	addBreakdown := func(m map[string]*breakdownRow, key string, rec store.UsageRecord, actRes, dirRes, crRes pricing.CostResult) {
		if key == "" {
			key = "(none)"
		}
		row, ok := m[key]
		if !ok {
			row = &breakdownRow{Key: key, Priced: actRes.Matched}
			m[key] = row
		}
		row.Steps++
		row.InputTokens += rec.InputTokens
		row.CacheReadTokens += rec.CacheReadTokens
		row.CacheWriteTokens += rec.CacheWriteTokens
		row.OutputTokens += rec.OutputTokens
		row.ThinkingTokens += rec.ThinkingTokens
		row.TotalTokens += rec.InputTokens + rec.CacheReadTokens + rec.CacheWriteTokens + rec.OutputTokens
		row.ActiveUSD += actRes.USD
		row.ActiveCredits += actRes.Credits
		row.DirectAPIUSD += dirRes.USD
		row.CreditUSD += crRes.USD
		if actRes.Matched {
			row.Priced = true
		}
	}

	var minOcc, maxOcc time.Time
	for _, rec := range records {
		if minOcc.IsZero() || rec.OccurredAt.Before(minOcc) {
			minOcc = rec.OccurredAt
		}
		if maxOcc.IsZero() || rec.OccurredAt.After(maxOcc) {
			maxOcc = rec.OccurredAt
		}
		usage := pricing.TokenUsage{
			Model:            rec.Model,
			OccurredAt:       rec.OccurredAt,
			InputTokens:      rec.InputTokens,
			CacheReadTokens:  rec.CacheReadTokens,
			CacheWriteTokens: rec.CacheWriteTokens,
			OutputTokens:     rec.OutputTokens,
		}
		var actRes, dirRes, crRes pricing.CostResult
		if activeEng != nil {
			actRes = activeEng.Evaluate(usage)
		}
		if directEng != nil {
			dirRes = directEng.Evaluate(usage)
		}
		if creditEng != nil {
			crRes = creditEng.Evaluate(usage)
		}

		totalTok := rec.InputTokens + rec.CacheReadTokens + rec.CacheWriteTokens + rec.OutputTokens
		kpis.TotalSteps++
		kpis.InputTokens += rec.InputTokens
		kpis.CacheReadTokens += rec.CacheReadTokens
		kpis.CacheWriteTokens += rec.CacheWriteTokens
		kpis.OutputTokens += rec.OutputTokens
		kpis.ThinkingTokens += rec.ThinkingTokens
		kpis.TotalTokens += totalTok
		kpis.ActiveUSD += actRes.USD
		kpis.ActiveCredits += actRes.Credits
		kpis.DirectAPIUSD += dirRes.USD
		kpis.CreditConsumptionUSD += crRes.USD
		kpis.CreditConsumptionCredits += crRes.Credits

		covered := pricing.SubscriptionsCoverEvent(subs, rec.Harness, rec.OccurredAt)
		if covered {
			kpis.CoveredSteps++
			kpis.CoveredActiveUSD += actRes.USD
		} else {
			kpis.UncoveredSteps++
			kpis.UncoveredActiveUSD += actRes.USD
		}

		if actRes.Matched {
			kpis.PricedSteps++
		} else {
			kpis.UnpricedSteps++
			if m := strings.TrimSpace(rec.Model); m != "" && !strings.EqualFold(m, "unknown") {
				u, ok := unpriced[m]
				if !ok {
					u = &unpricedModelInfo{Model: m, LastSeen: rec.OccurredAt}
					unpriced[m] = u
				}
				u.Steps++
				u.InputTokens += rec.InputTokens
				u.CacheReadTokens += rec.CacheReadTokens
				u.OutputTokens += rec.OutputTokens
				u.TotalTokens += totalTok
				if rec.OccurredAt.After(u.LastSeen) {
					u.LastSeen = rec.OccurredAt
				}
			}
		}

		addBreakdown(byModel, rec.Model, rec, actRes, dirRes, crRes)
		addBreakdown(byHarness, rec.Harness, rec, actRes, dirRes, crRes)
		if covered {
			hKey := rec.Harness
			if hKey == "" {
				hKey = "(none)"
			}
			if row := byHarness[hKey]; row != nil {
				row.Covered = true
			}
		}
		addBreakdown(byHost, rec.HostID, rec, actRes, dirRes, crRes)
		addBreakdown(byProject, rec.Project, rec, actRes, dirRes, crRes)

		bk := bucketKey(rec.OccurredAt, gran)
		tb, ok := buckets[bk]
		if !ok {
			tb = &timeBucket{Bucket: bk}
			buckets[bk] = tb
		}
		tb.Steps++
		tb.InputTokens += rec.InputTokens
		tb.CacheReadTokens += rec.CacheReadTokens
		tb.CacheWriteTokens += rec.CacheWriteTokens
		tb.OutputTokens += rec.OutputTokens
		tb.ThinkingTokens += rec.ThinkingTokens
		tb.TotalTokens += totalTok
		tb.ActiveUSD += actRes.USD
		tb.DirectAPIUSD += dirRes.USD
		tb.CreditUSD += crRes.USD
	}

	// Determine effective window for subscription cost comparison.
	effFrom, effTo := filter.From, filter.To
	if effFrom.IsZero() {
		effFrom = minOcc
	}
	if effTo.IsZero() {
		if !maxOcc.IsZero() {
			effTo = maxOcc.Add(24 * time.Hour)
		} else {
			effTo = time.Now().UTC()
		}
	}
	if !effFrom.IsZero() && effTo.After(effFrom) {
		kpis.SubscriptionCostUSD = pricing.SubscriptionCostInRange(subs, effFrom, effTo, filter.Harness)
		kpis.ActiveSubscriptionsCount = pricing.ActiveSubscriptionsCountInRange(subs, effFrom, effTo, filter.Harness)
	}
	kpis.ActiveUSD = roundMoney(kpis.ActiveUSD)
	kpis.ActiveCredits = roundMoney(kpis.ActiveCredits)
	kpis.CoveredActiveUSD = roundMoney(kpis.CoveredActiveUSD)
	kpis.UncoveredActiveUSD = roundMoney(kpis.UncoveredActiveUSD)
	kpis.DirectAPIUSD = roundMoney(kpis.DirectAPIUSD)
	kpis.CreditConsumptionUSD = roundMoney(kpis.CreditConsumptionUSD)
	kpis.CreditConsumptionCredits = roundMoney(kpis.CreditConsumptionCredits)
	if kpis.SubscriptionCostUSD > 0 {
		kpis.NetSavingsUSD = roundMoney(kpis.CoveredActiveUSD - kpis.SubscriptionCostUSD)
		kpis.ROIMultiplier = math.Round((kpis.CoveredActiveUSD/kpis.SubscriptionCostUSD)*100) / 100
	} else {
		kpis.NetSavingsUSD = 0
		kpis.ROIMultiplier = 0
	}

	sortBreakdown := func(m map[string]*breakdownRow) []breakdownRow {
		out := make([]breakdownRow, 0, len(m))
		for _, v := range m {
			v.ActiveUSD = roundMoney(v.ActiveUSD)
			v.ActiveCredits = roundMoney(v.ActiveCredits)
			v.DirectAPIUSD = roundMoney(v.DirectAPIUSD)
			v.CreditUSD = roundMoney(v.CreditUSD)
			out = append(out, *v)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].ActiveUSD != out[j].ActiveUSD {
				return out[i].ActiveUSD > out[j].ActiveUSD
			}
			if out[i].TotalTokens != out[j].TotalTokens {
				return out[i].TotalTokens > out[j].TotalTokens
			}
			return out[i].Key < out[j].Key
		})
		return out
	}

	// Zero-fill daily buckets for ranges <= 90 days for smooth charts.
	if gran == "day" && !filter.From.IsZero() && !filter.To.IsZero() {
		days := int(filter.To.Sub(filter.From).Hours() / 24)
		if days > 0 && days <= 90 {
			for d := 0; d < days; d++ {
				bk := filter.From.AddDate(0, 0, d).UTC().Format("2006-01-02")
				if _, ok := buckets[bk]; !ok {
					buckets[bk] = &timeBucket{Bucket: bk}
				}
			}
		}
	}

	ts := make([]timeBucket, 0, len(buckets))
	for _, b := range buckets {
		b.ActiveUSD = roundMoney(b.ActiveUSD)
		b.DirectAPIUSD = roundMoney(b.DirectAPIUSD)
		b.CreditUSD = roundMoney(b.CreditUSD)
		ts = append(ts, *b)
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i].Bucket < ts[j].Bucket })

	unpricedList := make([]unpricedModelInfo, 0, len(unpriced))
	for _, u := range unpriced {
		unpricedList = append(unpricedList, *u)
	}
	sort.Slice(unpricedList, func(i, j int) bool {
		if unpricedList[i].TotalTokens != unpricedList[j].TotalTokens {
			return unpricedList[i].TotalTokens > unpricedList[j].TotalTokens
		}
		return unpricedList[i].Model < unpricedList[j].Model
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"range": map[string]any{
			"from":        effFrom,
			"to":          effTo,
			"granularity": gran,
		},
		"active_profile":  activeProfile,
		"profiles":        profiles,
		"kpis":            kpis,
		"by_model":        sortBreakdown(byModel),
		"by_harness":      sortBreakdown(byHarness),
		"by_host":         sortBreakdown(byHost),
		"by_project":      sortBreakdown(byProject),
		"timeseries":      ts,
		"unpriced_models": unpricedList,
		"filters":         filterOpts,
		"subscriptions":   subs,
	})
}

func csvSafe(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	default:
		return s
	}
}

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	filter, _, err := parseUsageFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, activeProfile, activeEng, directEng, creditEng, err := s.loadPricingEngines(r, r.URL.Query().Get("profile_id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load pricing")
		return
	}
	records, err := s.store.QueryUsage(ctx, filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to query usage")
		return
	}

	type exportRow struct {
		store.UsageRecord
		ActiveProfileID          string  `json:"active_profile_id"`
		ActiveUSD                float64 `json:"active_usd"`
		ActiveCredits            float64 `json:"active_credits"`
		DirectAPIUSD             float64 `json:"direct_api_usd"`
		CreditConsumptionUSD     float64 `json:"credit_consumption_usd"`
		CreditConsumptionCredits float64 `json:"credit_consumption_credits"`
		Priced                   bool    `json:"priced"`
	}

	out := make([]exportRow, 0, len(records))
	for _, rec := range records {
		u := pricing.TokenUsage{
			Model:            rec.Model,
			OccurredAt:       rec.OccurredAt,
			InputTokens:      rec.InputTokens,
			CacheReadTokens:  rec.CacheReadTokens,
			CacheWriteTokens: rec.CacheWriteTokens,
			OutputTokens:     rec.OutputTokens,
		}
		var actRes, dirRes, crRes pricing.CostResult
		if activeEng != nil {
			actRes = activeEng.Evaluate(u)
		}
		if directEng != nil {
			dirRes = directEng.Evaluate(u)
		}
		if creditEng != nil {
			crRes = creditEng.Evaluate(u)
		}
		out = append(out, exportRow{
			UsageRecord:              rec,
			ActiveProfileID:          activeProfile.ID,
			ActiveUSD:                roundMoney(actRes.USD),
			ActiveCredits:            roundMoney(actRes.Credits),
			DirectAPIUSD:             roundMoney(dirRes.USD),
			CreditConsumptionUSD:     roundMoney(crRes.USD),
			CreditConsumptionCredits: roundMoney(crRes.Credits),
			Priced:                   actRes.Matched,
		})
	}

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	stamp := time.Now().UTC().Format("2006-01-02")
	if format == "json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="token-ledger-usage-%s.json"`, stamp))
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"exported_at": time.Now().UTC(),
			"profile_id":  activeProfile.ID,
			"count":       len(out),
			"rows":        out,
		})
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="token-ledger-usage-%s.csv"`, stamp))
	w.Header().Set("Cache-Control", "no-store")
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{
		"occurred_at", "harness", "host_id", "project", "session_id", "step_id", "step_type",
		"model", "input_tokens", "cache_read_tokens", "cache_write_tokens", "output_tokens",
		"thinking_tokens", "direct_api_usd", "credit_consumption_usd", "credit_consumption_credits",
		"active_profile_usd", "priced",
	})
	for _, row := range out {
		_ = cw.Write([]string{
			row.OccurredAt.Format(time.RFC3339),
			csvSafe(row.Harness),
			csvSafe(row.HostID),
			csvSafe(row.Project),
			csvSafe(row.SessionID),
			csvSafe(row.StepID),
			csvSafe(row.StepType),
			csvSafe(row.Model),
			strconv.FormatInt(row.InputTokens, 10),
			strconv.FormatInt(row.CacheReadTokens, 10),
			strconv.FormatInt(row.CacheWriteTokens, 10),
			strconv.FormatInt(row.OutputTokens, 10),
			strconv.FormatInt(row.ThinkingTokens, 10),
			strconv.FormatFloat(row.DirectAPIUSD, 'f', 6, 64),
			strconv.FormatFloat(row.CreditConsumptionUSD, 'f', 6, 64),
			strconv.FormatFloat(row.CreditConsumptionCredits, 'f', 4, 64),
			strconv.FormatFloat(row.ActiveUSD, 'f', 6, 64),
			strconv.FormatBool(row.Priced),
		})
	}
	cw.Flush()
}

// --- Pricing Profile & Rate Admin Handlers ---

func (s *Server) handleListProfiles(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListProfiles(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list profiles")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profiles": list})
}

func (s *Server) handleUpsertProfile(w http.ResponseWriter, r *http.Request) {
	var p pricing.Profile
	if err := decodeStrictJSON(w, r, 64<<10, &p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid profile payload: "+err.Error())
		return
	}
	saved, err := s.store.UpsertProfile(r.Context(), p)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteProfile(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "profile not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to delete profile")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListRates(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListModelRates(r.Context(), r.URL.Query().Get("profile_id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list model rates")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rates": list})
}

func (s *Server) handleUpsertRate(w http.ResponseWriter, r *http.Request) {
	var rt pricing.ModelRate
	if err := decodeStrictJSON(w, r, 64<<10, &rt); err != nil {
		writeError(w, http.StatusBadRequest, "invalid model rate payload: "+err.Error())
		return
	}
	saved, err := s.store.UpsertModelRate(r.Context(), rt)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleDeleteRate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteModelRate(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "rate not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to delete rate")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type pricingBackupPayload struct {
	SchemaVersion int                 `json:"schema_version"`
	ExportedAt    time.Time           `json:"exported_at"`
	Profiles      []pricing.Profile   `json:"profiles"`
	Rates         []pricing.ModelRate `json:"rates"`
}

func (s *Server) handleExportPricing(w http.ResponseWriter, r *http.Request) {
	profiles, err := s.store.ListProfiles(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to export profiles")
		return
	}
	rates, err := s.store.ListModelRates(r.Context(), "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to export rates")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="token-ledger-pricing-%s.json"`, time.Now().UTC().Format("2006-01-02")))
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(pricingBackupPayload{
		SchemaVersion: 1,
		ExportedAt:    time.Now().UTC(),
		Profiles:      profiles,
		Rates:         rates,
	})
}

func (s *Server) handleImportPricing(w http.ResponseWriter, r *http.Request) {
	var payload pricingBackupPayload
	if err := decodeStrictJSON(w, r, 2<<20, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "invalid pricing JSON: "+err.Error())
		return
	}
	importedProfiles := 0
	for _, p := range payload.Profiles {
		if _, err := s.store.UpsertProfile(r.Context(), p); err != nil {
			writeError(w, http.StatusBadRequest, "profile import error: "+err.Error())
			return
		}
		importedProfiles++
	}
	importedRates := 0
	for _, rt := range payload.Rates {
		if _, err := s.store.UpsertModelRate(r.Context(), rt); err != nil {
			writeError(w, http.StatusBadRequest, "rate import error: "+err.Error())
			return
		}
		importedRates++
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"imported_profiles": importedProfiles,
		"imported_rates":    importedRates,
	})
}

// --- Subscriptions Admin Handlers ---

func (s *Server) handleListSubscriptions(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListSubscriptions(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list subscriptions")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"subscriptions": list})
}

func (s *Server) handleUpsertSubscription(w http.ResponseWriter, r *http.Request) {
	var sub pricing.Subscription
	if err := decodeStrictJSON(w, r, 64<<10, &sub); err != nil {
		writeError(w, http.StatusBadRequest, "invalid subscription payload: "+err.Error())
		return
	}
	saved, err := s.store.UpsertSubscription(r.Context(), sub)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleDeleteSubscription(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteSubscription(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "subscription not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to delete subscription")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- API Token Admin Handlers ---

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListAPITokens(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list API tokens")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": list})
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		Harness  string `json:"harness"`
		HostHint string `json:"host_hint"`
	}
	if err := decodeStrictJSON(w, r, 16<<10, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid token payload: "+err.Error())
		return
	}
	tok, plaintext, err := s.store.CreateAPIToken(r.Context(), req.Name, req.Harness, req.HostHint)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":  tok,
		"secret": plaintext, // Returned once at creation time.
	})
}

func (s *Server) handleRevokeToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.RevokeAPIToken(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "token not found or already revoked")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to revoke token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteAPIToken(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "token not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to delete token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
