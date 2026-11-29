package store

import (
	"context"
	"fmt"
	"time"
)

type migration struct {
	version  int
	sqlite   []string
	postgres []string
}

var migrations = []migration{
	{
		version: 1,
		sqlite: []string{
			`CREATE TABLE IF NOT EXISTS api_tokens (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				harness TEXT NOT NULL DEFAULT '',
				host_hint TEXT NOT NULL DEFAULT '',
				token_prefix TEXT NOT NULL,
				token_hash TEXT NOT NULL UNIQUE,
				created_at TEXT NOT NULL,
				last_used_at TEXT,
				revoked_at TEXT,
				event_count INTEGER NOT NULL DEFAULT 0
			)`,
			`CREATE TABLE IF NOT EXISTS usage_events (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				harness TEXT NOT NULL,
				host_id TEXT NOT NULL,
				session_id TEXT NOT NULL,
				step_id TEXT NOT NULL,
				step_type TEXT NOT NULL DEFAULT 'PLANNER_RESPONSE',
				occurred_at TEXT NOT NULL,
				model TEXT NOT NULL,
				project TEXT NOT NULL DEFAULT '',
				input_tokens INTEGER NOT NULL DEFAULT 0,
				cache_read_tokens INTEGER NOT NULL DEFAULT 0,
				cache_write_tokens INTEGER NOT NULL DEFAULT 0,
				output_tokens INTEGER NOT NULL DEFAULT 0,
				thinking_tokens INTEGER NOT NULL DEFAULT 0,
				token_id TEXT NOT NULL DEFAULT '',
				ingested_at TEXT NOT NULL,
				UNIQUE (harness, session_id, step_id)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_usage_events_occurred ON usage_events (occurred_at)`,
			`CREATE INDEX IF NOT EXISTS idx_usage_events_model_occ ON usage_events (model, occurred_at)`,
			`CREATE INDEX IF NOT EXISTS idx_usage_events_harness_occ ON usage_events (harness, occurred_at)`,
			`CREATE INDEX IF NOT EXISTS idx_usage_events_host_occ ON usage_events (host_id, occurred_at)`,
			`CREATE TABLE IF NOT EXISTS pricing_profiles (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				kind TEXT NOT NULL,
				description TEXT NOT NULL DEFAULT '',
				dollars_per_credit REAL NOT NULL DEFAULT 0,
				markup_percent REAL NOT NULL DEFAULT 0,
				is_default INTEGER NOT NULL DEFAULT 0,
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS model_rates (
				id TEXT PRIMARY KEY,
				profile_id TEXT NOT NULL REFERENCES pricing_profiles(id) ON DELETE CASCADE,
				model_pattern TEXT NOT NULL,
				effective_from TEXT NOT NULL,
				unit TEXT NOT NULL DEFAULT 'usd_per_1m',
				input_rate REAL NOT NULL DEFAULT 0,
				cache_read_rate REAL NOT NULL DEFAULT 0,
				cache_write_rate REAL NOT NULL DEFAULT 0,
				output_rate REAL NOT NULL DEFAULT 0,
				notes TEXT NOT NULL DEFAULT '',
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_model_rates_profile_pat ON model_rates (profile_id, model_pattern, effective_from)`,
			`CREATE TABLE IF NOT EXISTS subscriptions (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				harness TEXT NOT NULL DEFAULT '',
				monthly_cost_usd REAL NOT NULL,
				billing_cycle_day INTEGER NOT NULL DEFAULT 1,
				started_at TEXT NOT NULL,
				ended_at TEXT NOT NULL DEFAULT '',
				notes TEXT NOT NULL DEFAULT '',
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS sessions (
				token_hash TEXT PRIMARY KEY,
				subject TEXT NOT NULL,
				auth_method TEXT NOT NULL,
				created_at TEXT NOT NULL,
				expires_at TEXT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions (expires_at)`,
		},
		postgres: []string{
			`CREATE TABLE IF NOT EXISTS api_tokens (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				harness TEXT NOT NULL DEFAULT '',
				host_hint TEXT NOT NULL DEFAULT '',
				token_prefix TEXT NOT NULL,
				token_hash TEXT NOT NULL UNIQUE,
				created_at TIMESTAMPTZ NOT NULL,
				last_used_at TIMESTAMPTZ,
				revoked_at TIMESTAMPTZ,
				event_count BIGINT NOT NULL DEFAULT 0
			)`,
			`CREATE TABLE IF NOT EXISTS usage_events (
				id BIGSERIAL PRIMARY KEY,
				harness TEXT NOT NULL,
				host_id TEXT NOT NULL,
				session_id TEXT NOT NULL,
				step_id TEXT NOT NULL,
				step_type TEXT NOT NULL DEFAULT 'PLANNER_RESPONSE',
				occurred_at TIMESTAMPTZ NOT NULL,
				model TEXT NOT NULL,
				project TEXT NOT NULL DEFAULT '',
				input_tokens BIGINT NOT NULL DEFAULT 0,
				cache_read_tokens BIGINT NOT NULL DEFAULT 0,
				cache_write_tokens BIGINT NOT NULL DEFAULT 0,
				output_tokens BIGINT NOT NULL DEFAULT 0,
				thinking_tokens BIGINT NOT NULL DEFAULT 0,
				token_id TEXT NOT NULL DEFAULT '',
				ingested_at TIMESTAMPTZ NOT NULL,
				UNIQUE (harness, session_id, step_id)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_usage_events_occurred ON usage_events (occurred_at)`,
			`CREATE INDEX IF NOT EXISTS idx_usage_events_model_occ ON usage_events (model, occurred_at)`,
			`CREATE INDEX IF NOT EXISTS idx_usage_events_harness_occ ON usage_events (harness, occurred_at)`,
			`CREATE INDEX IF NOT EXISTS idx_usage_events_host_occ ON usage_events (host_id, occurred_at)`,
			`CREATE TABLE IF NOT EXISTS pricing_profiles (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				kind TEXT NOT NULL,
				description TEXT NOT NULL DEFAULT '',
				dollars_per_credit DOUBLE PRECISION NOT NULL DEFAULT 0,
				markup_percent DOUBLE PRECISION NOT NULL DEFAULT 0,
				is_default BOOLEAN NOT NULL DEFAULT FALSE,
				created_at TIMESTAMPTZ NOT NULL,
				updated_at TIMESTAMPTZ NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS model_rates (
				id TEXT PRIMARY KEY,
				profile_id TEXT NOT NULL REFERENCES pricing_profiles(id) ON DELETE CASCADE,
				model_pattern TEXT NOT NULL,
				effective_from TIMESTAMPTZ NOT NULL,
				unit TEXT NOT NULL DEFAULT 'usd_per_1m',
				input_rate DOUBLE PRECISION NOT NULL DEFAULT 0,
				cache_read_rate DOUBLE PRECISION NOT NULL DEFAULT 0,
				cache_write_rate DOUBLE PRECISION NOT NULL DEFAULT 0,
				output_rate DOUBLE PRECISION NOT NULL DEFAULT 0,
				notes TEXT NOT NULL DEFAULT '',
				created_at TIMESTAMPTZ NOT NULL,
				updated_at TIMESTAMPTZ NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_model_rates_profile_pat ON model_rates (profile_id, model_pattern, effective_from)`,
			`CREATE TABLE IF NOT EXISTS subscriptions (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				harness TEXT NOT NULL DEFAULT '',
				monthly_cost_usd DOUBLE PRECISION NOT NULL,
				billing_cycle_day INTEGER NOT NULL DEFAULT 1,
				started_at TEXT NOT NULL,
				ended_at TEXT NOT NULL DEFAULT '',
				notes TEXT NOT NULL DEFAULT '',
				created_at TIMESTAMPTZ NOT NULL,
				updated_at TIMESTAMPTZ NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS sessions (
				token_hash TEXT PRIMARY KEY,
				subject TEXT NOT NULL,
				auth_method TEXT NOT NULL,
				created_at TIMESTAMPTZ NOT NULL,
				expires_at TIMESTAMPTZ NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions (expires_at)`,
		},
	},
	{
		version: 2,
		sqlite: []string{
			`DELETE FROM model_rates WHERE profile_id = 'credit-consumption' OR unit = 'credits_per_1m'`,
			`DELETE FROM pricing_profiles WHERE id = 'credit-consumption' OR kind = 'credit_consumption'`,
			`UPDATE pricing_profiles SET name = 'USD Rate Cards', kind = 'usd', description = 'Effective-dated USD per 1M token rate cards.', dollars_per_credit = 0, markup_percent = 0, is_default = 1 WHERE id = 'direct-api'`,
			`UPDATE model_rates SET unit = 'usd_per_1m' WHERE unit <> 'usd_per_1m'`,
		},
		postgres: []string{
			`DELETE FROM model_rates WHERE profile_id = 'credit-consumption' OR unit = 'credits_per_1m'`,
			`DELETE FROM pricing_profiles WHERE id = 'credit-consumption' OR kind = 'credit_consumption'`,
			`UPDATE pricing_profiles SET name = 'USD Rate Cards', kind = 'usd', description = 'Effective-dated USD per 1M token rate cards.', dollars_per_credit = 0, markup_percent = 0, is_default = TRUE WHERE id = 'direct-api'`,
			`UPDATE model_rates SET unit = 'usd_per_1m' WHERE unit <> 'usd_per_1m'`,
		},
	},
}

func (s *Store) migrate(ctx context.Context) error {
	createMeta := `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`
	if s.dialect == DialectPostgres {
		createMeta = `CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL
		)`
	}
	if _, err := s.db.ExecContext(ctx, createMeta); err != nil {
		return fmt.Errorf("ensure schema_migrations: %w", err)
	}

	for _, m := range migrations {
		var exists int
		err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`), m.version).Scan(&exists)
		if err != nil {
			return fmt.Errorf("check migration %d: %w", m.version, err)
		}
		if exists > 0 {
			continue
		}

		stmts := m.sqlite
		if s.dialect == DialectPostgres {
			stmts = m.postgres
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %d: %w", m.version, err)
		}
		for _, stmt := range stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("apply migration %d (%s): %w", m.version, stmt[:min(48, len(stmt))], err)
			}
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`), m.version, s.dbTime(time.Now().UTC())); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
	}
	return nil
}
