package collector

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jbmay/token-ledger/internal/protocol"
)

// DetectAgyHarnessFromPath infers the concrete Antigravity product harness
// ("agy-cli", "agy-desktop", or "agy-ide") from a transcript or workspace path.
// Both POSIX forward slashes and Windows backslashes are supported.
func DetectAgyHarnessFromPath(path string) string {
	norm := strings.ToLower(strings.TrimSpace(path))
	if norm == "" {
		return ""
	}
	// Replace both '\' and '/' cleanly so Windows backslash paths detected on
	// Windows or cross-tested on Linux match identically.
	norm = strings.ReplaceAll(norm, `\`, "/")
	norm = "/" + strings.Trim(norm, "/") + "/"
	switch {
	case strings.Contains(norm, "/antigravity-cli/"):
		return HarnessAgy
	case strings.Contains(norm, "/antigravity-ide/"):
		return HarnessAgyIDE
	case strings.Contains(norm, "/antigravity/"):
		return HarnessAgyDesktop
	default:
		return ""
	}
}

// transcriptLine extracts ONLY metadata & numeric token counts from agy's
// transcript.jsonl, ignoring content, thinking text, and tool call arguments.
type transcriptLine struct {
	StepIndex        *int64 `json:"step_index"`
	Type             string `json:"type"`
	Status           string `json:"status"`
	CreatedAt        string `json:"created_at"`
	Model            string `json:"model"`
	InputTokens      int64  `json:"input_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	ThinkingTokens   int64  `json:"thinking_tokens"`
}

// ParseTranscriptFile parses an agy transcript.jsonl file and returns strictly
// sanitized UsageEvents. Lines of arbitrary size are supported via bufio.Reader.
// CHECKPOINT (compaction) entries that omit "model" inherit the most recent
// PLANNER_RESPONSE model in the same conversation (or first observed model).
func ParseTranscriptFile(
	transcriptPath string,
	sessionID string,
	cfg Config,
	projectName string,
	minStepExclusive int64,
) ([]protocol.UsageEvent, int64, error) {
	f, err := os.Open(transcriptPath)
	if err != nil {
		return nil, minStepExclusive, err
	}
	defer func() { _ = f.Close() }()

	type rawStep struct {
		stepIdx   int64
		stepType  string
		ts        time.Time
		model     string
		inTok     int64
		cacheRead int64
		cacheWr   int64
		outTok    int64
		thinkTok  int64
	}

	var (
		reader     = bufio.NewReaderSize(f, 64*1024)
		parsed     []rawStep
		lastModel  string
		firstModel string
		lineNum    int64
	)

	for {
		lineBytes, readErr := reader.ReadBytes('\n')
		if len(lineBytes) > 0 {
			trimmed := bytes.TrimSpace(lineBytes)
			if len(trimmed) > 0 {
				var entry transcriptLine
				if err := json.Unmarshal(trimmed, &entry); err == nil {
					m := strings.ToLower(strings.TrimSpace(entry.Model))
					if m != "" {
						lastModel = m
						if firstModel == "" {
							firstModel = m
						}
					}
					if entry.InputTokens > 0 || entry.CacheReadTokens > 0 || entry.CacheWriteTokens > 0 || entry.OutputTokens > 0 || entry.ThinkingTokens > 0 {
						idx := lineNum
						if entry.StepIndex != nil {
							idx = *entry.StepIndex
						}
						ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(entry.CreatedAt))
						if err != nil {
							ts, err = time.Parse(time.RFC3339, strings.TrimSpace(entry.CreatedAt))
						}
						if err != nil {
							// Fall back to file mtime if a line lacks a valid created_at.
							if st, stErr := f.Stat(); stErr == nil {
								ts = st.ModTime().UTC()
							} else {
								ts = time.Now().UTC()
							}
						}
						effectiveModel := m
						if effectiveModel == "" {
							effectiveModel = lastModel
						}
						parsed = append(parsed, rawStep{
							stepIdx:   idx,
							stepType:  strings.ToUpper(strings.TrimSpace(entry.Type)),
							ts:        ts.UTC(),
							model:     effectiveModel,
							inTok:     entry.InputTokens,
							cacheRead: entry.CacheReadTokens,
							cacheWr:   entry.CacheWriteTokens,
							outTok:    entry.OutputTokens,
							thinkTok:  entry.ThinkingTokens,
						})
					}
				}
			}
			lineNum++
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, minStepExclusive, readErr
		}
	}

	safeProject := ""
	if cfg.SendProjectName {
		safeProject = protocol.SanitizeProjectName(projectName)
	}

	maxStep := minStepExclusive
	now := time.Now().UTC()
	var events []protocol.UsageEvent
	for _, rs := range parsed {
		if rs.stepIdx <= minStepExclusive {
			continue
		}
		model := rs.model
		if model == "" {
			model = firstModel
		}
		if model == "" {
			model = "unknown"
		}
		ev := protocol.UsageEvent{
			Harness:          cfg.Harness,
			HostID:           cfg.HostID,
			SessionID:        sessionID,
			StepID:           strconv.FormatInt(rs.stepIdx, 10),
			StepType:         rs.stepType,
			Timestamp:        rs.ts,
			Model:            model,
			Project:          safeProject,
			InputTokens:      rs.inTok,
			CacheReadTokens:  rs.cacheRead,
			CacheWriteTokens: rs.cacheWr,
			OutputTokens:     rs.outTok,
			ThinkingTokens:   rs.thinkTok,
		}
		if err := ev.NormalizeAndValidate(now); err != nil {
			continue
		}
		events = append(events, ev)
		if rs.stepIdx > maxStep {
			maxStep = rs.stepIdx
		}
	}
	return events, maxStep, nil
}

// TranscriptTarget identifies one agy conversation transcript on disk.
type TranscriptTarget struct {
	SessionID string
	Path      string
	ModTime   time.Time
}

// DiscoverTranscripts finds all transcript.jsonl (or fallback transcript_full.jsonl)
// files under <agyDir>/brain.
// When sinceUnix > 0, only files modified at or after (sinceUnix - 2s) are returned
// (the 2-second grace buffer guards against filesystem timestamp granularity).
func DiscoverTranscripts(agyDataDir string, sinceUnix int64) ([]TranscriptTarget, error) {
	brainDir := filepath.Join(agyDataDir, "brain")
	entries, err := os.ReadDir(brainDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var cutoff time.Time
	if sinceUnix > 0 {
		cutoff = time.Unix(sinceUnix-2, 0).UTC()
	}

	var out []TranscriptTarget
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		sessionID := entry.Name()
		logsDir := filepath.Join(brainDir, sessionID, ".system_generated", "logs")
		var tp string
		var st os.FileInfo
		for _, name := range []string{"transcript.jsonl", "transcript_full.jsonl"} {
			candidate := filepath.Join(logsDir, name)
			info, statErr := os.Stat(candidate)
			if statErr == nil && !info.IsDir() {
				tp = candidate
				st = info
				break
			}
		}
		if tp == "" {
			continue
		}
		if !cutoff.IsZero() && st.ModTime().UTC().Before(cutoff) {
			continue
		}
		out = append(out, TranscriptTarget{
			SessionID: sessionID,
			Path:      tp,
			ModTime:   st.ModTime().UTC(),
		})
	}
	return out, nil
}
