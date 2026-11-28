package collector

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jbmay/token-ledger/internal/protocol"
)

func TestParseCodexRolloutModernTURAndIncrementalSeek(t *testing.T) {
	dir := t.TempDir()
	rp := filepath.Join(dir, "rollout-2026-11-26T19-00-00-00000000-0000-7000-8000-000000000001.jsonl")

	hugeDiff := "SECRET_CODE_DIFF_" + strings.Repeat("Z", 200*1024)
	lines := []string{
		`{"timestamp":"2026-11-26T19:00:00Z","type":"session_meta","payload":{"id":"00000000-0000-7000-8000-000000000001","cwd":"/home/alice/secret/work/sample-project"}}`,
		`{"timestamp":"2026-11-26T19:00:01Z","type":"turn_context","payload":{"model":"gpt-6.2-sol","cwd":"/home/alice/secret/work/sample-project"}}`,
		`{"timestamp":"2026-11-26T19:00:02Z","type":"response_item","payload":{"type":"message","content":"` + hugeDiff + `"}}`,
		// Both token_count and token_usage_record appear for the same turn — must NOT double-count!
		`{"timestamp":"2026-11-26T19:00:05Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":26559,"cached_input_tokens":24064,"cache_write_input_tokens":0,"output_tokens":84,"reasoning_output_tokens":25,"total_tokens":26643},"last_token_usage":{"input_tokens":26559,"cached_input_tokens":24064,"cache_write_input_tokens":0,"output_tokens":84,"reasoning_output_tokens":25,"total_tokens":26643}}}}`,
		`{"timestamp":"2026-11-26T19:00:05Z","type":"token_usage_record","payload":{"thread_id":"00000000-0000-7000-8000-000000000001","response_id":"resp_001","usage":{"input_tokens":26559,"cached_input_tokens":24064,"cache_write_input_tokens":0,"output_tokens":84,"reasoning_output_tokens":25,"total_tokens":26643}}}`,
	}
	if err := os.WriteFile(rp, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := Config{HostID: "nixos-box", SendProjectName: true}
	events, st1, err := ParseCodexRollout(rp, cfg, CodexFileState{}, false)
	if err != nil {
		t.Fatalf("ParseCodexRollout #1: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 deduplicated event, got %d", len(events))
	}
	ev := events[0]
	if ev.Harness != HarnessCodex || ev.Model != "gpt-6.2-sol" || ev.StepID != "resp_001" {
		t.Fatalf("unexpected event metadata: %+v", ev)
	}
	if ev.Project != "sample-project" {
		t.Fatalf("expected sanitized basename project 'sample-project', got %q", ev.Project)
	}
	// Verify cached_input_tokens (24064) subtracted from input_tokens (26559) => 2495 uncached!
	if ev.InputTokens != 2495 || ev.CacheReadTokens != 24064 || ev.OutputTokens != 84 || ev.ThinkingTokens != 25 {
		t.Fatalf("unexpected token math: %+v", ev)
	}
	// Verify privacy: no secret code diff or full path in serialized JSON.
	raw, _ := json.Marshal(events)
	if strings.Contains(string(raw), "SECRET_CODE_DIFF") || strings.Contains(string(raw), "/home/alice") {
		t.Fatal("privacy leak detected in Codex event payload")
	}

	// Append a model switch + second token_usage_record and parse incrementally via Seek.
	appendLines := []string{
		`{"timestamp":"2026-11-26T19:01:00Z","type":"turn_context","payload":{"model":"gpt-5.4","cwd":"/home/alice/secret/work/sample-project"}}`,
		`{"timestamp":"2026-11-26T19:01:05Z","type":"token_usage_record","payload":{"thread_id":"00000000-0000-7000-8000-000000000001","response_id":"resp_002","usage":{"input_tokens":5000,"cached_input_tokens":1000,"output_tokens":200,"reasoning_output_tokens":50,"total_tokens":5200}}}`,
	}
	f, err := os.OpenFile(rp, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(strings.Join(appendLines, "\n") + "\n")
	_ = f.Close()

	events2, st2, err := ParseCodexRollout(rp, cfg, st1, false)
	if err != nil {
		t.Fatalf("ParseCodexRollout #2: %v", err)
	}
	if len(events2) != 1 || events2[0].StepID != "resp_002" || events2[0].Model != "gpt-5.4" || events2[0].InputTokens != 4000 {
		t.Fatalf("unexpected incremental event: %+v", events2)
	}
	if st2.Offset <= st1.Offset {
		t.Fatalf("expected byte offset to advance: %d -> %d", st1.Offset, st2.Offset)
	}
}

func TestParseCodexRolloutLegacyTokenCountDeduplication(t *testing.T) {
	dir := t.TempDir()
	rp := filepath.Join(dir, "rollout-2026-04-01T10-00-00-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee.jsonl")

	lines := []string{
		`{"timestamp":"2026-04-01T10:00:00Z","type":"session_meta","payload":{"id":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee","cwd":"/tmp/legacy-proj"}}`,
		`{"timestamp":"2026-04-01T10:00:01Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		// Null info line should be skipped.
		`{"timestamp":"2026-04-01T10:00:02Z","type":"event_msg","payload":{"type":"token_count","info":null}}`,
		// First token_count.
		`{"timestamp":"2026-04-01T10:00:03Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"output_tokens":50,"total_tokens":1050},"last_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"output_tokens":50,"total_tokens":1050}}}}`,
		// Duplicate rate-limit emission with identical total_token_usage — must be deduplicated!
		`{"timestamp":"2026-04-01T10:00:04Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"output_tokens":50,"total_tokens":1050},"last_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"output_tokens":50,"total_tokens":1050}}}}`,
		// Second distinct step.
		`{"timestamp":"2026-04-01T10:00:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2500,"cached_input_tokens":1200,"output_tokens":150,"total_tokens":2650},"last_token_usage":{"input_tokens":1500,"cached_input_tokens":1000,"output_tokens":100,"total_tokens":1600}}}}`,
	}
	if err := os.WriteFile(rp, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	events, _, err := ParseCodexRollout(rp, Config{HostID: "h1", SendProjectName: true}, CodexFileState{}, false)
	if err != nil {
		t.Fatalf("ParseCodexRollout legacy: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 deduplicated legacy events, got %d: %+v", len(events), events)
	}
	if events[0].InputTokens != 800 || events[0].CacheReadTokens != 200 || events[1].InputTokens != 500 || events[1].CacheReadTokens != 1000 {
		t.Fatalf("unexpected legacy token math: %+v", events)
	}
}

func TestParseCodexThreadSettingsAppliedBackfillsEarlyEvents(t *testing.T) {
	dir := t.TempDir()
	rp := filepath.Join(dir, "rollout-2026-09-03T00-14-53-00000000-0000-7000-8000-000000000002.jsonl")
	lines := []string{
		`{"timestamp":"2026-09-03T00:14:53Z","type":"session_meta","payload":{"id":"00000000-0000-7000-8000-000000000002","parent_thread_id":"parent-1","cwd":"/home/alice/work/proj"}}`,
		// Token count appears BEFORE thread_settings_applied!
		`{"timestamp":"2026-09-03T00:14:55Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":500,"output_tokens":50,"total_tokens":1050},"last_token_usage":{"input_tokens":1000,"cached_input_tokens":500,"output_tokens":50,"total_tokens":1050}}}}`,
		`{"timestamp":"2026-09-03T00:14:56Z","type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":{"model":"gpt-5.6-sol"}}}`,
	}
	if err := os.WriteFile(rp, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	events, st, err := ParseCodexRollout(rp, Config{HostID: "h1", SendProjectName: true}, CodexFileState{}, false)
	if err != nil {
		t.Fatalf("ParseCodexRollout: %v", err)
	}
	if len(events) != 1 || events[0].Model != "gpt-5.6-sol" || st.ParentThreadID != "parent-1" {
		t.Fatalf("expected backfilled model gpt-5.6-sol and parent_thread_id parent-1, got ev=%+v st=%+v", events, st)
	}
}

func TestSyncMultiHarnessWithPerHarnessTokenOverride(t *testing.T) {
	seenByToken := map[string][]string{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		var batch protocol.BatchRequest
		_ = json.Unmarshal(body, &batch)
		for _, ev := range batch.Events {
			seenByToken[tok] = append(seenByToken[tok], ev.Harness)
		}
		_ = json.NewEncoder(w).Encode(protocol.BatchResponse{Accepted: len(batch.Events), Upserted: len(batch.Events)})
	}))
	defer ts.Close()

	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_GEMINI_DIR", filepath.Join(tmp, "empty-gemini"))
	agyDir := filepath.Join(tmp, "agy")
	codexDir := filepath.Join(tmp, "codex")

	agyLog := filepath.Join(agyDir, "brain", "sess-a", ".system_generated", "logs")
	_ = os.MkdirAll(agyLog, 0o700)
	_ = os.WriteFile(filepath.Join(agyLog, "transcript.jsonl"), []byte(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T10:00:00Z","model":"gemini-4-neon-xhigh","input_tokens":100,"output_tokens":50}`+"\n"), 0o600)

	codexDay := filepath.Join(codexDir, "sessions", "2026", "11", "26")
	_ = os.MkdirAll(codexDay, 0o700)
	_ = os.WriteFile(filepath.Join(codexDay, "rollout-2026-11-26T10-00-00-11111111-2222-3333-4444-555555555555.jsonl"), []byte(
		`{"timestamp":"2026-11-26T10:00:00Z","type":"session_meta","payload":{"id":"11111111-2222-3333-4444-555555555555","cwd":"/tmp/demo"}}`+"\n"+
			`{"timestamp":"2026-11-26T10:00:01Z","type":"turn_context","payload":{"model":"gpt-6.2-sol"}}`+"\n"+
			`{"timestamp":"2026-11-26T10:00:02Z","type":"token_usage_record","payload":{"thread_id":"11111111-2222-3333-4444-555555555555","response_id":"resp_x","usage":{"input_tokens":500,"cached_input_tokens":100,"output_tokens":50,"total_tokens":550}}}`+"\n",
	), 0o600)

	cfgPath := filepath.Join(tmp, "config.json")
	stateDir := filepath.Join(tmp, "state")
	_ = SaveConfig(cfgPath, Config{
		ServerURL:         ts.URL,
		APIKey:            "shared-agy-key",
		HostID:            "host1",
		Harness:           HarnessAll,
		AllowInsecureHTTP: true,
		AgyDataDir:        agyDir,
		AgyDesktopDataDir: filepath.Join(tmp, "empty-agy-desktop"),
		AgyIDEDataDir:     filepath.Join(tmp, "empty-agy-ide"),
		CodexDataDir:      codexDir,
		Harnesses: map[string]HarnessOverride{
			HarnessCodex: {APIKey: "scoped-codex-key"},
		},
	})

	res, err := Sync(context.Background(), SyncOptions{ConfigPath: cfgPath, StateDir: stateDir})
	if err != nil {
		t.Fatalf("Sync multi-harness: %v", err)
	}
	if res.EventsUploaded != 2 || res.ByHarness[HarnessAgy] != 1 || res.ByHarness[HarnessCodex] != 1 {
		t.Fatalf("unexpected sync result: %+v", res)
	}
	if len(seenByToken["Bearer shared-agy-key"]) != 1 || seenByToken["Bearer shared-agy-key"][0] != HarnessAgy {
		t.Fatalf("unexpected agy auth routing: %+v", seenByToken)
	}
	if len(seenByToken["Bearer scoped-codex-key"]) != 1 || seenByToken["Bearer scoped-codex-key"][0] != HarnessCodex {
		t.Fatalf("unexpected codex auth routing: %+v", seenByToken)
	}
}
