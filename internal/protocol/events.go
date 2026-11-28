// Package protocol defines the shared wire contract between token-ledger
// collectors and the centralized ingestion server.
package protocol

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	// MaxBatchEvents caps the number of usage events accepted in one POST.
	MaxBatchEvents = 1000
	// MaxBatchBodyBytes caps raw HTTP request size for ingestion batches (2 MiB).
	MaxBatchBodyBytes = 2 << 20
)

var (
	identRE   = regexp.MustCompile(`^[A-Za-z0-9._:@/-]{1,128}$`)
	modelRE   = regexp.MustCompile(`^[A-Za-z0-9._:/+-]{1,128}$`)
	projectRE = regexp.MustCompile(`^[A-Za-z0-9._ -]{1,96}$`)
)

// UsageEvent represents a single billable model invocation step.
// Only numeric token counters and short sanitized identifiers are permitted.
type UsageEvent struct {
	Harness          string    `json:"harness"`
	HostID           string    `json:"host_id"`
	SessionID        string    `json:"session_id"`
	StepID           string    `json:"step_id"`
	StepType         string    `json:"step_type,omitempty"`
	Timestamp        time.Time `json:"timestamp"`
	Model            string    `json:"model"`
	Project          string    `json:"project,omitempty"`
	InputTokens      int64     `json:"input_tokens"`
	CacheReadTokens  int64     `json:"cache_read_tokens"`
	CacheWriteTokens int64     `json:"cache_write_tokens,omitempty"`
	OutputTokens     int64     `json:"output_tokens"`
	ThinkingTokens   int64     `json:"thinking_tokens,omitempty"`
}

// BatchRequest is the payload sent to POST /api/v1/usage/batch.
type BatchRequest struct {
	Events []UsageEvent `json:"events"`
}

// BatchResponse summarizes an ingestion batch result.
type BatchResponse struct {
	Accepted int `json:"accepted"`
	Upserted int `json:"upserted"`
}

// PingResponse is returned by GET /api/v1/collector/ping for connectivity checks.
type PingResponse struct {
	OK        bool   `json:"ok"`
	TokenName string `json:"token_name"`
}

// NormalizeAndValidate enforces strict field shapes, strips whitespace,
// rejects full filesystem paths or oversized metadata, and validates counts.
func (e *UsageEvent) NormalizeAndValidate(now time.Time) error {
	e.Harness = strings.ToLower(strings.TrimSpace(e.Harness))
	e.HostID = strings.TrimSpace(e.HostID)
	e.SessionID = strings.TrimSpace(e.SessionID)
	e.StepID = strings.TrimSpace(e.StepID)
	e.StepType = strings.ToUpper(strings.TrimSpace(e.StepType))
	e.Model = strings.ToLower(strings.TrimSpace(e.Model))
	e.Project = SanitizeProjectName(e.Project)

	if !identRE.MatchString(e.Harness) {
		return fmt.Errorf("invalid harness %q", e.Harness)
	}
	if !identRE.MatchString(e.HostID) {
		return fmt.Errorf("invalid host_id %q", e.HostID)
	}
	if !identRE.MatchString(e.SessionID) {
		return fmt.Errorf("invalid session_id %q", e.SessionID)
	}
	if !identRE.MatchString(e.StepID) {
		return fmt.Errorf("invalid step_id %q", e.StepID)
	}
	if e.StepType != "" && !identRE.MatchString(e.StepType) {
		return fmt.Errorf("invalid step_type %q", e.StepType)
	}
	if e.StepType == "" {
		e.StepType = "PLANNER_RESPONSE"
	}
	if !modelRE.MatchString(e.Model) {
		return fmt.Errorf("invalid model %q", e.Model)
	}
	if e.Project != "" && !projectRE.MatchString(e.Project) {
		return fmt.Errorf("invalid project %q", e.Project)
	}
	if e.Timestamp.IsZero() {
		return errors.New("timestamp is required")
	}
	e.Timestamp = e.Timestamp.UTC()
	if !now.IsZero() && e.Timestamp.After(now.Add(24*time.Hour)) {
		return fmt.Errorf("timestamp %s is too far in the future", e.Timestamp.Format(time.RFC3339))
	}
	if e.Timestamp.Year() < 2020 {
		return fmt.Errorf("timestamp %s is before 2020", e.Timestamp.Format(time.RFC3339))
	}
	if e.InputTokens < 0 || e.CacheReadTokens < 0 || e.CacheWriteTokens < 0 || e.OutputTokens < 0 || e.ThinkingTokens < 0 {
		return errors.New("token counts must be non-negative")
	}
	if e.InputTokens == 0 && e.CacheReadTokens == 0 && e.CacheWriteTokens == 0 && e.OutputTokens == 0 && e.ThinkingTokens == 0 {
		return errors.New("at least one token counter must be positive")
	}
	const maxSingleStepTokens = 100_000_000
	if e.InputTokens > maxSingleStepTokens || e.CacheReadTokens > maxSingleStepTokens ||
		e.CacheWriteTokens > maxSingleStepTokens || e.OutputTokens > maxSingleStepTokens ||
		e.ThinkingTokens > maxSingleStepTokens {
		return errors.New("token count exceeds sanity limit")
	}
	return nil
}

// Validate checks a batch request and normalizes every event in-place.
func (b *BatchRequest) Validate(now time.Time) error {
	if len(b.Events) == 0 {
		return errors.New("events must not be empty")
	}
	if len(b.Events) > MaxBatchEvents {
		return fmt.Errorf("batch exceeds maximum of %d events", MaxBatchEvents)
	}
	for i := range b.Events {
		if err := b.Events[i].NormalizeAndValidate(now); err != nil {
			return fmt.Errorf("event[%d]: %w", i, err)
		}
	}
	return nil
}

// SanitizeProjectName reduces any path-like input to a safe repo folder basename
// and strips control characters or path separators so full paths are never stored.
func SanitizeProjectName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Strip file:// URI prefix if present.
	s = strings.TrimPrefix(s, "file://")
	// Normalize backslashes and take only the final non-empty path segment.
	s = strings.ReplaceAll(s, "\\", "/")
	s = strings.TrimRight(s, "/")
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = s[idx+1:]
	}
	s = strings.TrimSpace(s)
	if s == "" || s == "." || s == ".." {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == '-' || r == ' ' {
			b.WriteRune(r)
		}
		if b.Len() >= 96 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}
