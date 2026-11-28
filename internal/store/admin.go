package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jbmay/token-ledger/internal/pricing"
)

// APIToken represents a scoped write-only ingest credential (hash never serialized).
type APIToken struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Harness     string     `json:"harness,omitempty"`
	HostHint    string     `json:"host_hint,omitempty"`
	TokenPrefix string     `json:"token_prefix"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	EventCount  int64      `json:"event_count"`
}

// Session represents an authenticated Web UI session.
type Session struct {
	TokenHash  string
	Subject    string
	AuthMethod string
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

// HashToken returns hex(sha256(secret)).
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// CreateAPIToken mints a new write-only ingest token and returns both the
// metadata record and the plaintext secret (shown once).
func (s *Store) CreateAPIToken(ctx context.Context, name, harness, hostHint string) (APIToken, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return APIToken{}, "", errors.New("token name is required")
	}
	var rawBytes [32]byte
	if _, err := rand.Read(rawBytes[:]); err != nil {
		return APIToken{}, "", err
	}
	plaintext := "tl_live_" + base64.RawURLEncoding.EncodeToString(rawBytes[:])
	prefix := plaintext[:16]
	hash := HashToken(plaintext)
	now := time.Now().UTC()

	tok := APIToken{
		ID:          newID(),
		Name:        name,
		Harness:     strings.ToLower(strings.TrimSpace(harness)),
		HostHint:    strings.TrimSpace(hostHint),
		TokenPrefix: prefix,
		CreatedAt:   now,
	}

	_, err := s.db.ExecContext(
		ctx,
		s.rebind(`INSERT INTO api_tokens (id, name, harness, host_hint, token_prefix, token_hash, created_at, event_count)
			VALUES (?, ?, ?, ?, ?, ?, ?, 0)`),
		tok.ID, tok.Name, tok.Harness, tok.HostHint, tok.TokenPrefix, hash, s.dbTime(now),
	)
	if err != nil {
		return APIToken{}, "", err
	}
	return tok, plaintext, nil
}

// AuthenticateAPIToken verifies a bearer ingest token and returns its metadata
// if active (not revoked).
func (s *Store) AuthenticateAPIToken(ctx context.Context, rawToken string) (APIToken, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return APIToken{}, ErrNotFound
	}
	hash := HashToken(rawToken)
	var tok APIToken
	var rawCreated, rawLast, rawRevoked any
	err := s.db.QueryRowContext(
		ctx,
		s.rebind(`SELECT id, name, harness, host_hint, token_prefix, created_at, last_used_at, revoked_at, event_count
			FROM api_tokens WHERE token_hash = ?`),
		hash,
	).Scan(&tok.ID, &tok.Name, &tok.Harness, &tok.HostHint, &tok.TokenPrefix, &rawCreated, &rawLast, &rawRevoked, &tok.EventCount)
	if errors.Is(err, sql.ErrNoRows) {
		return APIToken{}, ErrNotFound
	}
	if err != nil {
		return APIToken{}, err
	}
	if tok.CreatedAt, err = scanTime(rawCreated); err != nil {
		return APIToken{}, err
	}
	if rawLast != nil {
		if t, err := scanTime(rawLast); err == nil && !t.IsZero() {
			tok.LastUsedAt = &t
		}
	}
	if rawRevoked != nil {
		if t, err := scanTime(rawRevoked); err == nil && !t.IsZero() {
			tok.RevokedAt = &t
			return APIToken{}, ErrNotFound
		}
	}
	return tok, nil
}

// ListAPITokens lists all ingest tokens (newest first).
func (s *Store) ListAPITokens(ctx context.Context) ([]APIToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, harness, host_hint, token_prefix, created_at, last_used_at, revoked_at, event_count
		FROM api_tokens ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := []APIToken{}
	for rows.Next() {
		var tok APIToken
		var rawCreated, rawLast, rawRevoked any
		if err := rows.Scan(&tok.ID, &tok.Name, &tok.Harness, &tok.HostHint, &tok.TokenPrefix, &rawCreated, &rawLast, &rawRevoked, &tok.EventCount); err != nil {
			return nil, err
		}
		if tok.CreatedAt, err = scanTime(rawCreated); err != nil {
			return nil, err
		}
		if rawLast != nil {
			if t, err := scanTime(rawLast); err == nil && !t.IsZero() {
				tok.LastUsedAt = &t
			}
		}
		if rawRevoked != nil {
			if t, err := scanTime(rawRevoked); err == nil && !t.IsZero() {
				tok.RevokedAt = &t
			}
		}
		out = append(out, tok)
	}
	return out, rows.Err()
}

// RevokeAPIToken marks an ingest token as revoked immediately.
func (s *Store) RevokeAPIToken(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(
		ctx,
		s.rebind(`UPDATE api_tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`),
		s.dbTime(time.Now().UTC()),
		strings.TrimSpace(id),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteAPIToken permanently removes a token row.
func (s *Store) DeleteAPIToken(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM api_tokens WHERE id = ?`), strings.TrimSpace(id))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Pricing Profiles ---

func (s *Store) ListProfiles(ctx context.Context) ([]pricing.Profile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, kind, description, dollars_per_credit, markup_percent, is_default, created_at, updated_at
		FROM pricing_profiles ORDER BY is_default DESC, name ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []pricing.Profile{}
	for rows.Next() {
		var p pricing.Profile
		var rawC, rawU any
		if err := rows.Scan(&p.ID, &p.Name, &p.Kind, &p.Description, &p.DollarsPerCredit, &p.MarkupPercent, &p.IsDefault, &rawC, &rawU); err != nil {
			return nil, err
		}
		if p.CreatedAt, err = scanTime(rawC); err != nil {
			return nil, err
		}
		if p.UpdatedAt, err = scanTime(rawU); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) UpsertProfile(ctx context.Context, p pricing.Profile) (pricing.Profile, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return p, errors.New("profile name is required")
	}
	if p.ID == "" {
		p.ID = newID()
	}
	if p.Kind != pricing.ProfileKindCreditConsumption {
		p.Kind = pricing.ProfileKindDirectAPI
	}
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	p.UpdatedAt = now

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer func() { _ = tx.Rollback() }()

	if p.IsDefault {
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE pricing_profiles SET is_default = ? WHERE id <> ?`), false, p.ID); err != nil {
			return p, err
		}
	}

	_, err = tx.ExecContext(
		ctx,
		s.rebind(`INSERT INTO pricing_profiles (id, name, kind, description, dollars_per_credit, markup_percent, is_default, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET
				name = excluded.name,
				kind = excluded.kind,
				description = excluded.description,
				dollars_per_credit = excluded.dollars_per_credit,
				markup_percent = excluded.markup_percent,
				is_default = excluded.is_default,
				updated_at = excluded.updated_at`),
		p.ID, p.Name, p.Kind, p.Description, p.DollarsPerCredit, p.MarkupPercent, p.IsDefault, s.dbTime(p.CreatedAt), s.dbTime(p.UpdatedAt),
	)
	if err != nil {
		return p, err
	}
	if err := tx.Commit(); err != nil {
		return p, err
	}
	return p, nil
}

func (s *Store) DeleteProfile(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM pricing_profiles WHERE id = ?`), strings.TrimSpace(id))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Model Rates ---

func (s *Store) ListModelRates(ctx context.Context, profileID string) ([]pricing.ModelRate, error) {
	query := `SELECT id, profile_id, model_pattern, effective_from, unit, input_rate, cache_read_rate, cache_write_rate, output_rate, notes, created_at, updated_at
		FROM model_rates`
	var args []any
	if strings.TrimSpace(profileID) != "" {
		query += ` WHERE profile_id = ?`
		args = append(args, strings.TrimSpace(profileID))
	}
	query += ` ORDER BY model_pattern ASC, effective_from DESC`

	rows, err := s.db.QueryContext(ctx, s.rebind(query), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := []pricing.ModelRate{}
	for rows.Next() {
		var r pricing.ModelRate
		var rawEff, rawC, rawU any
		if err := rows.Scan(&r.ID, &r.ProfileID, &r.ModelPattern, &rawEff, &r.Unit, &r.InputRate, &r.CacheReadRate, &r.CacheWriteRate, &r.OutputRate, &r.Notes, &rawC, &rawU); err != nil {
			return nil, err
		}
		if r.EffectiveFrom, err = scanTime(rawEff); err != nil {
			return nil, err
		}
		if r.CreatedAt, err = scanTime(rawC); err != nil {
			return nil, err
		}
		if r.UpdatedAt, err = scanTime(rawU); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) UpsertModelRate(ctx context.Context, r pricing.ModelRate) (pricing.ModelRate, error) {
	r.ProfileID = strings.TrimSpace(r.ProfileID)
	r.ModelPattern = strings.ToLower(strings.TrimSpace(r.ModelPattern))
	if r.ProfileID == "" {
		return r, errors.New("profile_id is required")
	}
	if r.ModelPattern == "" {
		return r, errors.New("model_pattern is required")
	}
	if r.Unit != pricing.UnitCreditsPer1M {
		r.Unit = pricing.UnitUSDPer1M
	}
	if r.InputRate < 0 || r.CacheReadRate < 0 || r.CacheWriteRate < 0 || r.OutputRate < 0 {
		return r, errors.New("rates must be non-negative")
	}
	now := time.Now().UTC()
	if r.EffectiveFrom.IsZero() {
		r.EffectiveFrom = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	} else {
		r.EffectiveFrom = r.EffectiveFrom.UTC()
	}
	if r.ID == "" {
		r.ID = newID()
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	r.UpdatedAt = now

	_, err := s.db.ExecContext(
		ctx,
		s.rebind(`INSERT INTO model_rates (
			id, profile_id, model_pattern, effective_from, unit,
			input_rate, cache_read_rate, cache_write_rate, output_rate, notes, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			profile_id = excluded.profile_id,
			model_pattern = excluded.model_pattern,
			effective_from = excluded.effective_from,
			unit = excluded.unit,
			input_rate = excluded.input_rate,
			cache_read_rate = excluded.cache_read_rate,
			cache_write_rate = excluded.cache_write_rate,
			output_rate = excluded.output_rate,
			notes = excluded.notes,
			updated_at = excluded.updated_at`),
		r.ID, r.ProfileID, r.ModelPattern, s.dbTime(r.EffectiveFrom), r.Unit,
		r.InputRate, r.CacheReadRate, r.CacheWriteRate, r.OutputRate, r.Notes,
		s.dbTime(r.CreatedAt), s.dbTime(r.UpdatedAt),
	)
	return r, err
}

func (s *Store) DeleteModelRate(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM model_rates WHERE id = ?`), strings.TrimSpace(id))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Subscriptions ---

func (s *Store) ListSubscriptions(ctx context.Context) ([]pricing.Subscription, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, harness, monthly_cost_usd, billing_cycle_day, started_at, ended_at, notes, created_at, updated_at
		FROM subscriptions ORDER BY started_at DESC, name ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []pricing.Subscription{}
	for rows.Next() {
		var sub pricing.Subscription
		var rawC, rawU any
		if err := rows.Scan(&sub.ID, &sub.Name, &sub.Harness, &sub.MonthlyCostUSD, &sub.BillingCycleDay, &sub.StartedAt, &sub.EndedAt, &sub.Notes, &rawC, &rawU); err != nil {
			return nil, err
		}
		if sub.CreatedAt, err = scanTime(rawC); err != nil {
			return nil, err
		}
		if sub.UpdatedAt, err = scanTime(rawU); err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

func (s *Store) UpsertSubscription(ctx context.Context, sub pricing.Subscription) (pricing.Subscription, error) {
	sub.Name = strings.TrimSpace(sub.Name)
	sub.Harness = strings.ToLower(strings.TrimSpace(sub.Harness))
	sub.StartedAt = strings.TrimSpace(sub.StartedAt)
	sub.EndedAt = strings.TrimSpace(sub.EndedAt)
	if sub.Name == "" {
		return sub, errors.New("subscription name is required")
	}
	if sub.MonthlyCostUSD < 0 {
		return sub, errors.New("monthly_cost_usd must be non-negative")
	}
	if sub.BillingCycleDay < 1 || sub.BillingCycleDay > 28 {
		sub.BillingCycleDay = 1
	}
	if _, err := time.Parse("2006-01-02", sub.StartedAt); err != nil {
		return sub, fmt.Errorf("invalid started_at date (expected YYYY-MM-DD): %w", err)
	}
	if sub.EndedAt != "" {
		if _, err := time.Parse("2006-01-02", sub.EndedAt); err != nil {
			return sub, fmt.Errorf("invalid ended_at date (expected YYYY-MM-DD): %w", err)
		}
	}
	now := time.Now().UTC()
	if sub.ID == "" {
		sub.ID = newID()
	}
	if sub.CreatedAt.IsZero() {
		sub.CreatedAt = now
	}
	sub.UpdatedAt = now

	_, err := s.db.ExecContext(
		ctx,
		s.rebind(`INSERT INTO subscriptions (
			id, name, harness, monthly_cost_usd, billing_cycle_day, started_at, ended_at, notes, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			name = excluded.name,
			harness = excluded.harness,
			monthly_cost_usd = excluded.monthly_cost_usd,
			billing_cycle_day = excluded.billing_cycle_day,
			started_at = excluded.started_at,
			ended_at = excluded.ended_at,
			notes = excluded.notes,
			updated_at = excluded.updated_at`),
		sub.ID, sub.Name, sub.Harness, sub.MonthlyCostUSD, sub.BillingCycleDay,
		sub.StartedAt, sub.EndedAt, sub.Notes, s.dbTime(sub.CreatedAt), s.dbTime(sub.UpdatedAt),
	)
	return sub, err
}

func (s *Store) DeleteSubscription(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM subscriptions WHERE id = ?`), strings.TrimSpace(id))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Sessions ---

func (s *Store) CreateSession(ctx context.Context, subject, authMethod string, ttl time.Duration) (string, Session, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", Session{}, err
	}
	cookieVal := base64.RawURLEncoding.EncodeToString(raw[:])
	now := time.Now().UTC()
	sess := Session{
		TokenHash:  HashToken(cookieVal),
		Subject:    subject,
		AuthMethod: authMethod,
		CreatedAt:  now,
		ExpiresAt:  now.Add(ttl),
	}
	_, err := s.db.ExecContext(
		ctx,
		s.rebind(`INSERT INTO sessions (token_hash, subject, auth_method, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`),
		sess.TokenHash, sess.Subject, sess.AuthMethod, s.dbTime(sess.CreatedAt), s.dbTime(sess.ExpiresAt),
	)
	if err != nil {
		return "", Session{}, err
	}
	// Opportunistically prune expired sessions.
	_, _ = s.db.ExecContext(ctx, s.rebind(`DELETE FROM sessions WHERE expires_at < ?`), s.dbTime(now))
	return cookieVal, sess, nil
}

func (s *Store) LookupSession(ctx context.Context, cookieVal string) (Session, error) {
	cookieVal = strings.TrimSpace(cookieVal)
	if cookieVal == "" {
		return Session{}, ErrNotFound
	}
	var sess Session
	var rawC, rawE any
	err := s.db.QueryRowContext(
		ctx,
		s.rebind(`SELECT token_hash, subject, auth_method, created_at, expires_at FROM sessions WHERE token_hash = ?`),
		HashToken(cookieVal),
	).Scan(&sess.TokenHash, &sess.Subject, &sess.AuthMethod, &rawC, &rawE)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, err
	}
	if sess.CreatedAt, err = scanTime(rawC); err != nil {
		return Session{}, err
	}
	if sess.ExpiresAt, err = scanTime(rawE); err != nil {
		return Session{}, err
	}
	if time.Now().UTC().After(sess.ExpiresAt) {
		_ = s.DeleteSession(ctx, cookieVal)
		return Session{}, ErrNotFound
	}
	return sess, nil
}

func (s *Store) DeleteSession(ctx context.Context, cookieVal string) error {
	if strings.TrimSpace(cookieVal) == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM sessions WHERE token_hash = ?`), HashToken(cookieVal))
	return err
}
