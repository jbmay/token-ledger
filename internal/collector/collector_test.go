package collector

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jbmay/token-ledger/internal/protocol"
)

func TestParseTranscriptHugeLinesCheckpointAndPrivacy(t *testing.T) {
	dir := t.TempDir()
	tp := filepath.Join(dir, "transcript.jsonl")

	hugeSecretContent := "SUPER_SECRET_PROMPT_" + strings.Repeat("X", 200*1024)
	lines := []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-26T05:35:41Z","content":"` + hugeSecretContent + `"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-26T05:35:42Z","model":"gemini-4-neon-xhigh","input_tokens":10452,"cache_read_tokens":0,"output_tokens":566,"thinking":"PRIVATE_THINKING_BLOB"}`,
		`{"step_index":2,"source":"MODEL","type":"CHECKPOINT","status":"DONE","created_at":"2026-11-26T05:40:00Z","input_tokens":66017,"cache_read_tokens":492807,"output_tokens":8740,"content":"COMPACTION_SUMMARY_SECRET"}`,
	}
	if err := os.WriteFile(tp, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		Harness:         "agy-cli",
		HostID:          "nixos-box",
		SendProjectName: true,
	}
	events, maxStep, err := ParseTranscriptFile(tp, "sess-1", cfg, "/home/alice/secret/path/my-repo", -1)
	if err != nil {
		t.Fatalf("ParseTranscriptFile: %v", err)
	}
	if len(events) != 2 || maxStep != 2 {
		t.Fatalf("expected 2 events and maxStep=2, got len=%d max=%d", len(events), maxStep)
	}
	// Checkpoint inherits prior PLANNER_RESPONSE model.
	if events[1].Model != "gemini-4-neon-xhigh" || events[1].StepType != "CHECKPOINT" {
		t.Fatalf("expected CHECKPOINT to inherit model gemini-4-neon-xhigh, got %+v", events[1])
	}
	// Only repo basename is kept.
	if events[0].Project != "my-repo" {
		t.Fatalf("expected basename project 'my-repo', got %q", events[0].Project)
	}
	// Privacy check: serialized JSON contains zero prompt/thinking/full-path strings.
	raw, _ := json.Marshal(events)
	s := string(raw)
	for _, forbidden := range []string{"SUPER_SECRET_PROMPT", "PRIVATE_THINKING_BLOB", "COMPACTION_SUMMARY_SECRET", "/home/alice"} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("privacy leak: found %q in outbound payload", forbidden)
		}
	}
}

func TestSyncEndToEndWithCustomCAAndAPIKeyFile(t *testing.T) {
	var received []protocol.UsageEvent
	var authHeader string

	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		var batch protocol.BatchRequest
		if err := json.Unmarshal(body, &batch); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		received = append(received, batch.Events...)
		_ = json.NewEncoder(w).Encode(protocol.BatchResponse{
			Accepted: len(batch.Events),
			Upserted: len(batch.Events),
		})
	}))
	defer ts.Close()

	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_GEMINI_DIR", filepath.Join(tmp, "empty-gemini"))
	// Write test server's self-signed CA cert to PEM file.
	caFile := filepath.Join(tmp, "ca.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw})
	if err := os.WriteFile(caFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	// Write api_key_file (simulating sops-nix/agenix).
	keyFile := filepath.Join(tmp, "api.key")
	if err := os.WriteFile(keyFile, []byte("tl_live_testsecret123\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Create root + subagent agy transcripts.
	agyDir := filepath.Join(tmp, "antigravity-cli")
	for _, tc := range []struct {
		sid  string
		line string
	}{
		{"root-1", `{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T10:00:00Z","model":"gemini-4-neon-xhigh","input_tokens":1000,"cache_read_tokens":500,"output_tokens":200}`},
		{"sub-1", `{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T10:01:00Z","model":"gemini-4-hydrogen-xhigh","input_tokens":300,"cache_read_tokens":0,"output_tokens":80}`},
	} {
		logDir := filepath.Join(agyDir, "brain", tc.sid, ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(tc.line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cfgPath := filepath.Join(tmp, "config.json")
	stateDir := filepath.Join(tmp, "state")
	if err := SaveConfig(cfgPath, Config{
		ServerURL:         ts.URL,
		APIKeyFile:        keyFile,
		HostID:            "nixos-dev",
		Harness:           HarnessAgy,
		CACertFile:        caFile,
		AgyDataDir:        agyDir,
		AgyDesktopDataDir: filepath.Join(tmp, "empty-desktop"),
		AgyIDEDataDir:     filepath.Join(tmp, "empty-ide"),
		CodexDataDir:      filepath.Join(tmp, "empty-codex"),
		SendProjectName:   false,
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// First sync picks up both root and subagent sessions.
	res, err := Sync(context.Background(), SyncOptions{
		ConfigPath: cfgPath,
		StateDir:   stateDir,
	})
	if err != nil {
		t.Fatalf("Sync #1: %v", err)
	}
	if res.EventsUploaded != 2 || len(received) != 2 {
		t.Fatalf("expected 2 uploaded events, got res=%+v received=%d", res, len(received))
	}
	if authHeader != "Bearer tl_live_testsecret123" {
		t.Fatalf("unexpected auth header %q", authHeader)
	}

	// Second incremental sync uploads 0 duplicates.
	res2, err := Sync(context.Background(), SyncOptions{
		ConfigPath: cfgPath,
		StateDir:   stateDir,
	})
	if err != nil {
		t.Fatalf("Sync #2: %v", err)
	}
	if res2.EventsUploaded != 0 {
		t.Fatalf("expected 0 events on second incremental sync, got %d", res2.EventsUploaded)
	}

	// Full backfill re-sends all 2 events (idempotently upserted on server).
	res3, err := Sync(context.Background(), SyncOptions{
		ConfigPath: cfgPath,
		StateDir:   stateDir,
		Backfill:   true,
	})
	if err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	if res3.EventsUploaded != 2 {
		t.Fatalf("expected 2 events on backfill, got %d", res3.EventsUploaded)
	}
}

func TestDetectAgyHarnessFromPath(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{`/home/alice/.gemini/antigravity-cli/brain/s1/.system_generated/logs/transcript.jsonl`, HarnessAgy},
		{`/home/alice/.gemini/antigravity/brain/s1/.system_generated/logs/transcript.jsonl`, HarnessAgyDesktop},
		{`/home/alice/.gemini/antigravity-ide/brain/s1/.system_generated/logs/transcript.jsonl`, HarnessAgyIDE},
		{`C:\Users\alice\.gemini\antigravity\brain\s1\.system_generated\logs\transcript.jsonl`, HarnessAgyDesktop},
		{`C:\Users\alice\.gemini\antigravity-cli\brain\s1\.system_generated\logs\transcript.jsonl`, HarnessAgy},
		{`C:\Users\alice\.gemini\antigravity-ide\brain\s1\.system_generated\logs\transcript.jsonl`, HarnessAgyIDE},
		{`C:\Users\alice\.codex\sessions\rollout.jsonl`, ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := DetectAgyHarnessFromPath(tc.path); got != tc.want {
			t.Errorf("DetectAgyHarnessFromPath(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestSyncAgyDesktopAndIDEProducts(t *testing.T) {
	var seen []protocol.UsageEvent
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer agy-family-key" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var batch protocol.BatchRequest
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		seen = append(seen, batch.Events...)
		_ = json.NewEncoder(w).Encode(protocol.BatchResponse{
			Accepted: len(batch.Events),
			Upserted: len(batch.Events),
		})
	}))
	defer ts.Close()

	tmp := t.TempDir()
	geminiDir := filepath.Join(tmp, ".gemini")
	t.Setenv("ANTIGRAVITY_GEMINI_DIR", geminiDir)

	// CLI uses transcript.jsonl, Desktop uses transcript_full.jsonl fallback, IDE uses transcript.jsonl.
	fixtures := []struct {
		dir      string
		sid      string
		filename string
		model    string
	}{
		{"antigravity-cli", "sess-cli", "transcript.jsonl", "gemini-4-neon-xhigh"},
		{"antigravity", "sess-desk", "transcript_full.jsonl", "gemini-4-proton-xhigh"},
		{"antigravity-ide", "sess-ide", "transcript.jsonl", "claude-opus-4-6"},
	}
	for _, fx := range fixtures {
		logDir := filepath.Join(geminiDir, fx.dir, "brain", fx.sid, ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o700); err != nil {
			t.Fatal(err)
		}
		line := `{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T10:00:00Z","model":"` + fx.model + `","input_tokens":200,"output_tokens":40}` + "\n"
		if err := os.WriteFile(filepath.Join(logDir, fx.filename), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cfgPath := filepath.Join(tmp, "config.json")
	stateDir := filepath.Join(tmp, "state")
	if err := SaveConfig(cfgPath, Config{
		ServerURL:         ts.URL,
		APIKey:            "fallback-key",
		HostID:            "win-laptop",
		Harness:           HarnessAgyGroup,
		AllowInsecureHTTP: true,
		SendProjectName:   true,
		CodexDataDir:      filepath.Join(tmp, "empty-codex"),
		Harnesses: map[string]HarnessOverride{
			HarnessAgyGroup: {APIKey: "agy-family-key"},
		},
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// Simulate Windows Antigravity Desktop Stop hook recording repo basename.
	var hookOut strings.Builder
	hookIn := strings.NewReader(`{"conversationId":"sess-desk","transcriptPath":"C:\\Users\\alice\\.gemini\\antigravity\\brain\\sess-desk\\.system_generated\\logs\\transcript.jsonl","cwd":"C:\\Users\\alice\\src\\my-win-app"}`)
	if err := RunHook(hookIn, &hookOut, cfgPath, stateDir, HarnessAgyGroup, ""); err != nil {
		t.Fatalf("RunHook: %v", err)
	}
	if strings.TrimSpace(hookOut.String()) != "{}" {
		t.Fatalf("expected {} hook output, got %q", hookOut.String())
	}

	res, err := Sync(context.Background(), SyncOptions{
		ConfigPath: cfgPath,
		StateDir:   stateDir,
		Harness:    HarnessAgyGroup,
	})
	if err != nil {
		t.Fatalf("Sync agy group: %v", err)
	}
	if res.EventsUploaded != 3 ||
		res.ByHarness[HarnessAgy] != 1 ||
		res.ByHarness[HarnessAgyDesktop] != 1 ||
		res.ByHarness[HarnessAgyIDE] != 1 {
		t.Fatalf("unexpected sync result across agy products: %+v", res)
	}
	var deskProj string
	for _, ev := range seen {
		if ev.Harness == HarnessAgyDesktop {
			deskProj = ev.Project
		}
	}
	if deskProj != "my-win-app" {
		t.Fatalf("expected Windows desktop project basename my-win-app, got %q", deskProj)
	}
}
