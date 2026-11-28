package collector

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jbmay/token-ledger/internal/protocol"
)

var (
	codexKeySessionMeta    = []byte(`"session_meta"`)
	codexKeyTurnContext    = []byte(`"turn_context"`)
	codexKeyTUR            = []byte(`"token_usage_record"`)
	codexKeyTokenCount     = []byte(`"token_count"`)
	codexKeyThreadSettings = []byte(`"thread_settings_applied"`)

	uuidSuffixRE = regexp.MustCompile(`([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`)
)

type codexUsageBlock struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
	TotalTokens           int64 `json:"total_tokens"`
}

type codexEnvelope struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexSessionMetaPayload struct {
	ID             string `json:"id"`
	ParentThreadID string `json:"parent_thread_id"`
	ForkedFromID   string `json:"forked_from_id"`
	CWD            string `json:"cwd"`
}

type codexTurnContextPayload struct {
	Model string `json:"model"`
	CWD   string `json:"cwd"`
}

type codexTURPayload struct {
	ThreadID   string           `json:"thread_id"`
	SessionID  string           `json:"session_id"`
	ResponseID string           `json:"response_id"`
	TurnID     string           `json:"turn_id"`
	Model      string           `json:"model"`
	Usage      *codexUsageBlock `json:"usage"`
}

type codexEventMsgPayload struct {
	Type           string `json:"type"`
	ThreadSettings *struct {
		Model string `json:"model"`
	} `json:"thread_settings"`
	Info *struct {
		TotalTokenUsage *codexUsageBlock `json:"total_token_usage"`
		LastTokenUsage  *codexUsageBlock `json:"last_token_usage"`
	} `json:"info"`
}

// CodexRolloutTarget identifies a single Codex rollout-*.jsonl file.
type CodexRolloutTarget struct {
	RelPath string
	Path    string
	Size    int64
	ModTime time.Time
}

// DiscoverCodexRollouts walks <codexDataDir>/sessions for rollout-*.jsonl files.
// When sinceUnix > 0, files whose mtime is older than (sinceUnix - 2s) and whose
// size matches the stored cursor are skipped cleanly.
func DiscoverCodexRollouts(codexDataDir string, sinceUnix int64, known map[string]CodexFileState) ([]CodexRolloutTarget, error) {
	sessionsDir := filepath.Join(codexDataDir, "sessions")
	if _, err := os.Stat(sessionsDir); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}

	var cutoff time.Time
	if sinceUnix > 0 {
		cutoff = time.Unix(sinceUnix-2, 0).UTC()
	}

	var out []CodexRolloutTarget
	err := filepath.WalkDir(sessionsDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".jsonl") || !strings.HasPrefix(name, "rollout-") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(sessionsDir, path)
		if err != nil {
			rel = name
		}
		rel = filepath.ToSlash(rel)

		if !cutoff.IsZero() {
			if prev, ok := known[rel]; ok && prev.Offset == info.Size() && info.ModTime().UTC().Before(cutoff) {
				return nil
			}
		}

		out = append(out, CodexRolloutTarget{
			RelPath: rel,
			Path:    path,
			Size:    info.Size(),
			ModTime: info.ModTime().UTC(),
		})
		return nil
	})
	return out, err
}

// ParseCodexRollout incrementally parses a Codex rollout-*.jsonl file from
// prev.Offset (or byte 0 if fullScan is true or the file shrank), skipping
// non-telemetry lines at byte level before JSON decoding.
//
// In OpenAI/Codex usage records, input_tokens INCLUDES cached_input_tokens
// (verified: input_tokens + output_tokens == total_tokens). We subtract cached
// tokens from input_tokens so cached tokens are priced solely at cache_read_rate
// and never double-billed at full uncached input rates.
func ParseCodexRollout(
	rolloutPath string,
	cfg Config,
	prev CodexFileState,
	fullScan bool,
) ([]protocol.UsageEvent, CodexFileState, error) {
	f, err := os.Open(rolloutPath)
	if err != nil {
		return nil, prev, err
	}
	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil {
		return nil, prev, err
	}
	fileSize := st.Size()

	cur := prev
	if fullScan || cur.Offset < 0 || cur.Offset > fileSize {
		cur = CodexFileState{}
	}
	if cur.Offset == fileSize && !fullScan {
		cur.Size = fileSize
		cur.ModUnix = st.ModTime().UTC().Unix()
		return nil, cur, nil
	}

	if cur.Offset > 0 {
		if _, err := f.Seek(cur.Offset, io.SeekStart); err != nil {
			return nil, prev, err
		}
	}

	if cur.SessionID == "" {
		cur.SessionID = fallbackCodexSessionID(rolloutPath)
	}

	reader := bufio.NewReaderSize(f, 128*1024)
	bytesConsumed := cur.Offset

	var (
		turEvents  []protocol.UsageEvent
		tcEvents   []protocol.UsageEvent
		firstModel = cur.Model
		now        = time.Now().UTC()
		fileMTime  = st.ModTime().UTC()
	)

	recordModel := func(m string) {
		m = strings.ToLower(strings.TrimSpace(m))
		if m == "" {
			return
		}
		cur.Model = m
		if firstModel == "" {
			firstModel = m
		}
	}

	buildEvent := func(tsRaw, sessionID, stepID, stepType, modelOverride string, u *codexUsageBlock) (protocol.UsageEvent, bool) {
		if u == nil {
			return protocol.UsageEvent{}, false
		}
		if u.InputTokens <= 0 && u.CachedInputTokens <= 0 && u.CacheWriteInputTokens <= 0 && u.OutputTokens <= 0 && u.ReasoningOutputTokens <= 0 {
			return protocol.UsageEvent{}, false
		}
		sid := strings.TrimSpace(sessionID)
		if sid == "" {
			sid = cur.SessionID
		}
		model := strings.ToLower(strings.TrimSpace(modelOverride))
		if model == "" {
			model = cur.Model
		}
		if model == "" {
			model = "unknown"
		}
		ts := parseCodexTime(tsRaw, fileMTime)

		// OpenAI/Codex input_tokens includes cached_input_tokens (and cache_write if present).
		uncachedIn := u.InputTokens - u.CachedInputTokens - u.CacheWriteInputTokens
		if uncachedIn < 0 {
			uncachedIn = 0
		}

		proj := ""
		if cfg.SendProjectName {
			proj = cur.Project
		}

		ev := protocol.UsageEvent{
			Harness:          HarnessCodex,
			HostID:           cfg.HostID,
			SessionID:        sid,
			StepID:           stepID,
			StepType:         stepType,
			Timestamp:        ts,
			Model:            model,
			Project:          proj,
			InputTokens:      uncachedIn,
			CacheReadTokens:  u.CachedInputTokens,
			CacheWriteTokens: u.CacheWriteInputTokens,
			OutputTokens:     u.OutputTokens,
			ThinkingTokens:   u.ReasoningOutputTokens,
		}
		if err := ev.NormalizeAndValidate(now); err != nil {
			return protocol.UsageEvent{}, false
		}
		return ev, true
	}

	for {
		lineBytes, readErr := reader.ReadBytes('\n')
		if len(lineBytes) > 0 {
			// Do not advance past a partial trailing line being written concurrently.
			if errors.Is(readErr, io.EOF) && lineBytes[len(lineBytes)-1] != '\n' {
				break
			}
			bytesConsumed += int64(len(lineBytes))

			// Fast byte-level pre-filter: skip response_item, tool outputs, diffs, etc.
			isRelevant := bytes.Contains(lineBytes, codexKeyTUR) ||
				bytes.Contains(lineBytes, codexKeyTokenCount) ||
				bytes.Contains(lineBytes, codexKeyTurnContext) ||
				bytes.Contains(lineBytes, codexKeyThreadSettings) ||
				bytes.Contains(lineBytes, codexKeySessionMeta)
			if isRelevant {
				trimmed := bytes.TrimSpace(lineBytes)
				var env codexEnvelope
				if err := json.Unmarshal(trimmed, &env); err == nil {
					switch env.Type {
					case "session_meta":
						var sm codexSessionMetaPayload
						if err := json.Unmarshal(env.Payload, &sm); err == nil {
							if s := strings.TrimSpace(sm.ID); s != "" {
								cur.SessionID = s
							}
							if p := strings.TrimSpace(sm.ParentThreadID); p != "" {
								cur.ParentThreadID = p
							} else if f := strings.TrimSpace(sm.ForkedFromID); f != "" && cur.ParentThreadID == "" {
								cur.ParentThreadID = f
							}
							if p := protocol.SanitizeProjectName(sm.CWD); p != "" {
								cur.Project = p
							}
						}
					case "turn_context":
						var tc codexTurnContextPayload
						if err := json.Unmarshal(env.Payload, &tc); err == nil {
							recordModel(tc.Model)
							if p := protocol.SanitizeProjectName(tc.CWD); p != "" {
								cur.Project = p
							}
						}
					case "token_usage_record":
						var tur codexTURPayload
						if err := json.Unmarshal(env.Payload, &tur); err == nil && tur.Usage != nil {
							cur.HasTUR = true
							cur.Seq++
							if tur.Model != "" {
								recordModel(tur.Model)
							}
							sid := strings.TrimSpace(tur.ThreadID)
							if sid == "" {
								sid = cur.SessionID
							}
							stepID := strings.TrimSpace(tur.ResponseID)
							if stepID == "" {
								stepID = fmt.Sprintf("tur-%d", cur.Seq)
							}
							if ev, ok := buildEvent(env.Timestamp, sid, stepID, "MODEL_RESPONSE", tur.Model, tur.Usage); ok {
								turEvents = append(turEvents, ev)
							}
						}
					case "event_msg":
						var em codexEventMsgPayload
						if err := json.Unmarshal(env.Payload, &em); err == nil {
							if em.Type == "thread_settings_applied" && em.ThreadSettings != nil {
								recordModel(em.ThreadSettings.Model)
							} else if em.Type == "token_count" && !cur.HasTUR && em.Info != nil && em.Info.LastTokenUsage != nil {
								sig := tokenUsageSig(em.Info.TotalTokenUsage)
								if sig != "" && sig == cur.LastTCSig {
									break
								}
								cur.LastTCSig = sig
								cur.Seq++
								stepID := fmt.Sprintf("tc-%d", cur.Seq)
								if ev, ok := buildEvent(env.Timestamp, cur.SessionID, stepID, "MODEL_RESPONSE", "", em.Info.LastTokenUsage); ok {
									tcEvents = append(tcEvents, ev)
								}
							}
						}
					}
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, prev, readErr
		}
	}

	cur.Offset = bytesConsumed
	cur.Size = fileSize
	cur.ModUnix = fileMTime.Unix()

	chosen := tcEvents
	if cur.HasTUR {
		chosen = turEvents
	}
	// Backfill any early steps recorded before the first turn_context / thread_settings_applied line.
	if firstModel != "" {
		for i := range chosen {
			if chosen[i].Model == "unknown" {
				chosen[i].Model = firstModel
			}
		}
	}
	return chosen, cur, nil
}

func tokenUsageSig(u *codexUsageBlock) string {
	if u == nil {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d:%d:%d",
		u.InputTokens, u.CachedInputTokens, u.CacheWriteInputTokens, u.OutputTokens, u.TotalTokens)
}

func parseCodexTime(raw string, fallback time.Time) time.Time {
	s := strings.TrimSpace(raw)
	if s != "" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC()
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC()
		}
	}
	return fallback.UTC()
}

func fallbackCodexSessionID(path string) string {
	base := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if m := uuidSuffixRE.FindString(base); m != "" {
		return strings.ToLower(m)
	}
	return strings.TrimPrefix(base, "rollout-")
}
