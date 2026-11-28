package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jbmay/token-ledger/internal/protocol"
)

// UsageRecord is a persisted invocation row returned for analytics or export.
type UsageRecord struct {
	Harness          string    `json:"harness"`
	HostID           string    `json:"host_id"`
	SessionID        string    `json:"session_id"`
	StepID           string    `json:"step_id"`
	StepType         string    `json:"step_type"`
	OccurredAt       time.Time `json:"occurred_at"`
	Model            string    `json:"model"`
	Project          string    `json:"project,omitempty"`
	InputTokens      int64     `json:"input_tokens"`
	CacheReadTokens  int64     `json:"cache_read_tokens"`
	CacheWriteTokens int64     `json:"cache_write_tokens"`
	OutputTokens     int64     `json:"output_tokens"`
	ThinkingTokens   int64     `json:"thinking_tokens"`
}

// UsageFilter scopes analytics or export queries.
type UsageFilter struct {
	From    time.Time
	To      time.Time
	Harness string
	HostID  string
	Model   string
	Project string
}

// FilterOptions holds distinct filter dropdown values currently in the DB.
type FilterOptions struct {
	Harnesses []string `json:"harnesses"`
	Hosts     []string `json:"hosts"`
	Models    []string `json:"models"`
	Projects  []string `json:"projects"`
}

// UpsertUsageBatch idempotently upserts a batch of validated UsageEvents and
// increments the ingest API token's usage counters in a single transaction.
func (s *Store) UpsertUsageBatch(ctx context.Context, tokenID string, events []protocol.UsageEvent) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	stmtSQL := s.rebind(`INSERT INTO usage_events (
		harness, host_id, session_id, step_id, step_type, occurred_at,
		model, project, input_tokens, cache_read_tokens, cache_write_tokens,
		output_tokens, thinking_tokens, token_id, ingested_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT (harness, session_id, step_id) DO UPDATE SET
		host_id = excluded.host_id,
		step_type = excluded.step_type,
		occurred_at = excluded.occurred_at,
		model = excluded.model,
		project = CASE WHEN excluded.project <> '' THEN excluded.project ELSE usage_events.project END,
		input_tokens = excluded.input_tokens,
		cache_read_tokens = excluded.cache_read_tokens,
		cache_write_tokens = excluded.cache_write_tokens,
		output_tokens = excluded.output_tokens,
		thinking_tokens = excluded.thinking_tokens,
		ingested_at = excluded.ingested_at`)

	stmt, err := tx.PrepareContext(ctx, stmtSQL)
	if err != nil {
		return 0, fmt.Errorf("prepare usage upsert: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	now := time.Now().UTC()
	ingestedVal := s.dbTime(now)
	upserted := 0
	for _, ev := range events {
		if _, err := stmt.ExecContext(
			ctx,
			ev.Harness,
			ev.HostID,
			ev.SessionID,
			ev.StepID,
			ev.StepType,
			s.dbTime(ev.Timestamp),
			ev.Model,
			ev.Project,
			ev.InputTokens,
			ev.CacheReadTokens,
			ev.CacheWriteTokens,
			ev.OutputTokens,
			ev.ThinkingTokens,
			tokenID,
			ingestedVal,
		); err != nil {
			return 0, fmt.Errorf("upsert usage event %s/%s: %w", ev.SessionID, ev.StepID, err)
		}
		upserted++
	}

	if tokenID != "" {
		if _, err := tx.ExecContext(
			ctx,
			s.rebind(`UPDATE api_tokens SET last_used_at = ?, event_count = event_count + ? WHERE id = ?`),
			ingestedVal,
			upserted,
			tokenID,
		); err != nil {
			return 0, fmt.Errorf("update token stats: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return upserted, nil
}

// QueryUsage returns matching UsageRecord rows ordered chronologically.
func (s *Store) QueryUsage(ctx context.Context, f UsageFilter) ([]UsageRecord, error) {
	var conds []string
	var args []any

	if !f.From.IsZero() {
		conds = append(conds, "occurred_at >= ?")
		args = append(args, s.dbTime(f.From))
	}
	if !f.To.IsZero() {
		conds = append(conds, "occurred_at < ?")
		args = append(args, s.dbTime(f.To))
	}
	if v := strings.ToLower(strings.TrimSpace(f.Harness)); v != "" {
		if v == "agy" {
			conds = append(conds, "harness IN (?, ?, ?)")
			args = append(args, "agy-cli", "agy-desktop", "agy-ide")
		} else {
			conds = append(conds, "harness = ?")
			args = append(args, v)
		}
	}
	if v := strings.TrimSpace(f.HostID); v != "" {
		conds = append(conds, "host_id = ?")
		args = append(args, v)
	}
	if v := strings.ToLower(strings.TrimSpace(f.Model)); v != "" {
		conds = append(conds, "model = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.Project); v != "" {
		conds = append(conds, "project = ?")
		args = append(args, v)
	}

	query := `SELECT harness, host_id, session_id, step_id, step_type, occurred_at,
		model, project, input_tokens, cache_read_tokens, cache_write_tokens,
		output_tokens, thinking_tokens
		FROM usage_events`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY occurred_at ASC, id ASC"

	rows, err := s.db.QueryContext(ctx, s.rebind(query), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []UsageRecord
	for rows.Next() {
		var rec UsageRecord
		var rawOcc any
		if err := rows.Scan(
			&rec.Harness,
			&rec.HostID,
			&rec.SessionID,
			&rec.StepID,
			&rec.StepType,
			&rawOcc,
			&rec.Model,
			&rec.Project,
			&rec.InputTokens,
			&rec.CacheReadTokens,
			&rec.CacheWriteTokens,
			&rec.OutputTokens,
			&rec.ThinkingTokens,
		); err != nil {
			return nil, err
		}
		t, err := scanTime(rawOcc)
		if err != nil {
			return nil, err
		}
		rec.OccurredAt = t
		out = append(out, rec)
	}
	return out, rows.Err()
}

// GetFilterOptions returns distinct harnesses, hosts, models, and projects recorded so far.
func (s *Store) GetFilterOptions(ctx context.Context) (FilterOptions, error) {
	var opts FilterOptions
	load := func(col string) ([]string, error) {
		rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`SELECT DISTINCT %s FROM usage_events WHERE %s <> '' ORDER BY %s ASC`, col, col, col))
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var list []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		if list == nil {
			list = []string{}
		}
		return list, rows.Err()
	}
	var err error
	if opts.Harnesses, err = load("harness"); err != nil {
		return opts, err
	}
	if opts.Hosts, err = load("host_id"); err != nil {
		return opts, err
	}
	if opts.Models, err = load("model"); err != nil {
		return opts, err
	}
	if opts.Projects, err = load("project"); err != nil {
		return opts, err
	}
	return opts, nil
}
