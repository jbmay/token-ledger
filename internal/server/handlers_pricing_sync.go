package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jbmay/token-ledger/internal/pricing"
)

// CatalogSyncRequest controls which public catalogs and profiles are synced.
type CatalogSyncRequest struct {
	Sources   []string `json:"sources"`
	ProfileID string   `json:"profile_id"` // empty or "all" targets all profiles
	Scope     string   `json:"scope"`      // "used" (default), "major", or "all"
	Mode      string   `json:"mode"`       // "add_missing" (default) or "update_changed"
	DryRun    bool     `json:"dry_run"`
}

// CatalogSyncPreviewItem describes a single planned or applied rate change.
type CatalogSyncPreviewItem struct {
	Action         string  `json:"action"`
	ProfileID      string  `json:"profile_id"`
	ProfileName    string  `json:"profile_name"`
	Source         string  `json:"source"`
	ModelPattern   string  `json:"model_pattern"`
	EffectiveFrom  string  `json:"effective_from"`
	Unit           string  `json:"unit"`
	InputRate      float64 `json:"input_rate"`
	CacheReadRate  float64 `json:"cache_read_rate"`
	CacheWriteRate float64 `json:"cache_write_rate"`
	OutputRate     float64 `json:"output_rate"`
	Notes          string  `json:"notes,omitempty"`
}

// CatalogSyncResponse reports counts, warnings, and a preview list from SyncCatalog.
type CatalogSyncResponse struct {
	OK              bool                     `json:"ok"`
	DryRun          bool                     `json:"dry_run"`
	Sources         []string                 `json:"sources"`
	FetchedEntries  int                      `json:"fetched_entries"`
	Added           int                      `json:"added"`
	Updated         int                      `json:"updated"`
	Unchanged       int                      `json:"unchanged"`
	UnmatchedModels []string                 `json:"unmatched_models"`
	SourceErrors    []string                 `json:"source_errors"`
	Items           []CatalogSyncPreviewItem `json:"items"`
}

func (s *Server) handleListCatalogSources(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"sources": pricing.BuiltinCatalogSources(),
	})
}

func (s *Server) handleSyncCatalog(w http.ResponseWriter, r *http.Request) {
	var req CatalogSyncRequest
	if err := decodeStrictJSON(w, r, 64<<10, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid catalog sync payload: "+err.Error())
		return
	}
	resp, err := s.SyncCatalog(r.Context(), req)
	if err != nil {
		var statusErr *httpStatusError
		if errAsStatus(err, &statusErr) {
			writeError(w, statusErr.code, statusErr.msg)
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type httpStatusError struct {
	code int
	msg  string
}

func (e *httpStatusError) Error() string { return e.msg }

func errAsStatus(err error, dst **httpStatusError) bool {
	if se, ok := err.(*httpStatusError); ok {
		*dst = se
		return true
	}
	return false
}

// SyncCatalog fetches configured built-in pricing catalogs, builds plans for the target
// profile(s), and either returns a dry-run preview or persists changes into the store.
func (s *Server) SyncCatalog(ctx context.Context, req CatalogSyncRequest) (CatalogSyncResponse, error) {
	sourceIDs := normalizeRequestedSources(req.Sources)
	for _, id := range sourceIDs {
		if _, ok := pricing.CatalogSourceByID(id); !ok {
			return CatalogSyncResponse{}, &httpStatusError{
				code: http.StatusBadRequest,
				msg:  fmt.Sprintf("unknown catalog source %q", id),
			}
		}
	}

	profiles, err := s.store.ListProfiles(ctx)
	if err != nil {
		return CatalogSyncResponse{}, fmt.Errorf("list profiles: %w", err)
	}
	var targets []pricing.Profile
	reqProf := strings.TrimSpace(req.ProfileID)
	if reqProf == "" || strings.EqualFold(reqProf, "all") {
		targets = profiles
	} else {
		for _, p := range profiles {
			if p.ID == reqProf {
				targets = append(targets, p)
				break
			}
		}
		if len(targets) == 0 {
			return CatalogSyncResponse{}, &httpStatusError{
				code: http.StatusBadRequest,
				msg:  fmt.Sprintf("pricing profile %q not found", reqProf),
			}
		}
	}

	var allEntries []pricing.CatalogEntry
	var sourceErrors []string
	succeededSources := 0
	for _, id := range sourceIDs {
		override := ""
		if s.catalogURLOverride != nil {
			override = s.catalogURLOverride[id]
		}
		entries, fetchErr := pricing.FetchAndParseCatalog(ctx, s.catalogHTTPClient, id, override)
		if fetchErr != nil {
			sourceErrors = append(sourceErrors, fetchErr.Error())
			continue
		}
		succeededSources++
		allEntries = append(allEntries, entries...)
	}
	if succeededSources == 0 {
		return CatalogSyncResponse{}, &httpStatusError{
			code: http.StatusBadGateway,
			msg:  "all requested catalog sources failed: " + strings.Join(sourceErrors, "; "),
		}
	}

	filterOpts, err := s.store.GetFilterOptions(ctx)
	if err != nil {
		return CatalogSyncResponse{}, fmt.Errorf("load observed models: %w", err)
	}
	allRates, err := s.store.ListModelRates(ctx, "")
	if err != nil {
		return CatalogSyncResponse{}, fmt.Errorf("list model rates: %w", err)
	}
	ratesByProfile := make(map[string][]pricing.ModelRate, len(profiles))
	for _, rt := range allRates {
		ratesByProfile[rt.ProfileID] = append(ratesByProfile[rt.ProfileID], rt)
	}

	now := time.Now().UTC()
	resp := CatalogSyncResponse{
		OK:              true,
		DryRun:          req.DryRun,
		Sources:         sourceIDs,
		FetchedEntries:  len(allEntries),
		UnmatchedModels: []string{},
		SourceErrors:    sourceErrors,
		Items:           []CatalogSyncPreviewItem{},
	}

	unmatchedSet := make(map[string]bool)
	const maxPreviewItems = 500

	for _, prof := range targets {
		plan := pricing.BuildCatalogSyncPlan(
			prof,
			ratesByProfile[prof.ID],
			filterOpts.Models,
			allEntries,
			pricing.CatalogSyncOptions{
				Scope: req.Scope,
				Mode:  req.Mode,
				Now:   now,
			},
		)
		resp.Unchanged += plan.UnchangedCount
		for _, m := range plan.UnmatchedModels {
			if !unmatchedSet[m] {
				unmatchedSet[m] = true
				resp.UnmatchedModels = append(resp.UnmatchedModels, m)
			}
		}
		for _, act := range plan.Actions {
			if !req.DryRun {
				if _, err := s.store.UpsertModelRate(ctx, act.Rate); err != nil {
					return CatalogSyncResponse{}, fmt.Errorf("save rate %s: %w", act.Rate.ModelPattern, err)
				}
			}
			if act.Action == "update" {
				resp.Updated++
			} else {
				resp.Added++
			}
			if len(resp.Items) < maxPreviewItems {
				resp.Items = append(resp.Items, CatalogSyncPreviewItem{
					Action:         act.Action,
					ProfileID:      act.ProfileID,
					ProfileName:    act.ProfileName,
					Source:         act.Source,
					ModelPattern:   act.Rate.ModelPattern,
					EffectiveFrom:  act.Rate.EffectiveFrom.UTC().Format("2006-01-02"),
					Unit:           act.Rate.Unit,
					InputRate:      act.Rate.InputRate,
					CacheReadRate:  act.Rate.CacheReadRate,
					CacheWriteRate: act.Rate.CacheWriteRate,
					OutputRate:     act.Rate.OutputRate,
					Notes:          act.Rate.Notes,
				})
			}
		}
	}

	return resp, nil
}

func normalizeRequestedSources(requested []string) []string {
	if len(requested) == 0 {
		var defaults []string
		for _, s := range pricing.BuiltinCatalogSources() {
			if s.DefaultSelected {
				defaults = append(defaults, s.ID)
			}
		}
		return defaults
	}
	seen := make(map[string]bool, len(requested))
	var out []string
	for _, r := range requested {
		id := strings.ToLower(strings.TrimSpace(r))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}
