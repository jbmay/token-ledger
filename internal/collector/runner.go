package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/jbmay/token-ledger/internal/protocol"
)

// SyncOptions controls incremental sync vs full historical backfill.
type SyncOptions struct {
	ConfigPath string
	StateDir   string
	Harness    string // "all", "agy", "agy-cli", "agy-desktop", "agy-ide", or "codex-cli"
	Backfill   bool
	DryRun     bool
	BatchSize  int
}

// SyncResult reports what a sync/backfill pass discovered and uploaded.
type SyncResult struct {
	FilesScanned   int
	EventsFound    int
	EventsUploaded int
	ByHarness      map[string]int
	Warnings       []string
}

// HookPayload mirrors the subset of fields agy or Codex hooks pass via stdin
// (or via argv[1] for Codex `notify` commands).
type HookPayload struct {
	ConversationID string   `json:"conversationId"`
	SessionID      string   `json:"session_id"`
	ThreadID       string   `json:"thread-id"`
	TranscriptPath string   `json:"transcriptPath"`
	WorkspacePaths []string `json:"workspacePaths"`
	CWD            string   `json:"cwd"`
}

// RunHook implements the synchronous Stop/SubagentStop hook entrypoint for both
// agy (CLI, Desktop, IDE) and Codex:
// 1. Parses stdin JSON (or optional argJSON for Codex `notify`) to capture optional repo basename;
// 2. Immediately writes "{}\n" to stdout so the harness continues in <5ms;
// 3. Spawns a detached background `sync` subprocess so network I/O never blocks the harness.
func RunHook(stdin io.Reader, stdout io.Writer, configPath, stateDir, harness, argJSON string) error {
	var raw []byte
	if strings.TrimSpace(argJSON) != "" {
		raw = []byte(argJSON)
	} else {
		raw, _ = io.ReadAll(io.LimitReader(stdin, 256<<10))
	}
	var hp HookPayload
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &hp)
	}

	normHarness := NormalizeHarness(harness)
	if normHarness == HarnessAll || normHarness == HarnessAgyGroup {
		if detected := DetectAgyHarnessFromPath(hp.TranscriptPath); detected != "" {
			normHarness = detected
		} else if normHarness == HarnessAll {
			if strings.TrimSpace(hp.ThreadID) != "" || strings.TrimSpace(hp.SessionID) != "" {
				normHarness = HarnessCodex
			} else {
				normHarness = HarnessAgyGroup
			}
		}
	}

	if stateDir == "" {
		stateDir, _ = DefaultStateDir()
	}
	if stateDir != "" && (IsAgyHarness(normHarness) || normHarness == HarnessAgyGroup) && strings.TrimSpace(hp.ConversationID) != "" {
		projSource := hp.CWD
		if len(hp.WorkspacePaths) > 0 && strings.TrimSpace(hp.WorkspacePaths[0]) != "" {
			projSource = hp.WorkspacePaths[0]
		}
		if proj := protocol.SanitizeProjectName(projSource); proj != "" {
			_ = recordSessionProject(stateDir, strings.TrimSpace(hp.ConversationID), proj)
		}
	}

	// Always return valid empty JSON immediately to the harness.
	_, _ = io.WriteString(stdout, "{}\n")

	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	args := []string{"sync", "--quiet", "--harness", normHarness}
	if configPath != "" {
		args = append(args, "--config", configPath)
	}
	if stateDir != "" {
		args = append(args, "--state-dir", stateDir)
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	configureDetachedProcess(cmd)
	_ = cmd.Start()
	return nil
}

func recordSessionProject(stateDir, sessionID, project string) error {
	unlock, err := acquireLock(stateDir)
	if err != nil {
		return err
	}
	defer unlock()
	st, err := LoadState(stateDir)
	if err != nil {
		return err
	}
	if st.SessionProject[sessionID] == project {
		return nil
	}
	st.SessionProject[sessionID] = project
	return SaveState(stateDir, st)
}

func resolveTargetHarnesses(cfg Config, requested string) []string {
	req := strings.TrimSpace(requested)
	if req == "" {
		req = cfg.Harness
	}
	norm := NormalizeHarness(req)
	switch {
	case IsAgyHarness(norm) || norm == HarnessCodex:
		return []string{norm}
	case norm == HarnessAgyGroup:
		var out []string
		for _, h := range AllAgyHarnesses() {
			if harnessEnabled(cfg, h) {
				out = append(out, h)
			}
		}
		return out
	default:
		var out []string
		for _, h := range AllAgyHarnesses() {
			if harnessEnabled(cfg, h) {
				out = append(out, h)
			}
		}
		if harnessEnabled(cfg, HarnessCodex) {
			out = append(out, HarnessCodex)
		}
		return out
	}
}

func harnessEnabled(cfg Config, h string) bool {
	if ov, ok := cfg.Harnesses[h]; ok && ov.Enabled != nil {
		return *ov.Enabled
	}
	if IsAgyHarness(h) {
		if ov, ok := cfg.Harnesses[HarnessAgyGroup]; ok && ov.Enabled != nil {
			return *ov.Enabled
		}
	}
	return true
}

// Sync scans configured harness logs (agy-cli, agy-desktop, agy-ide, codex-cli, or groups),
// uploads new usage events in batches, and advances watermarks only after confirmation.
func Sync(ctx context.Context, opts SyncOptions) (SyncResult, error) {
	res := SyncResult{ByHarness: make(map[string]int)}
	cfg, warnings, err := LoadConfig(opts.ConfigPath)
	res.Warnings = warnings
	if err != nil {
		return res, err
	}
	stateDir := opts.StateDir
	if stateDir == "" {
		stateDir, err = DefaultStateDir()
		if err != nil {
			return res, err
		}
	}

	unlock, err := acquireLock(stateDir)
	if err != nil {
		return res, fmt.Errorf("acquire sync lock: %w", err)
	}
	defer unlock()

	state, err := LoadState(stateDir)
	if err != nil {
		return res, err
	}

	batchSize := opts.BatchSize
	if batchSize <= 0 || batchSize > protocol.MaxBatchEvents {
		batchSize = 200
	}

	targets := resolveTargetHarnesses(cfg, opts.Harness)
	for _, h := range targets {
		switch {
		case IsAgyHarness(h):
			if err := syncAgyProduct(ctx, cfg, h, &state, stateDir, opts, batchSize, &res); err != nil {
				return res, err
			}
		case h == HarnessCodex:
			if err := syncCodex(ctx, cfg, &state, stateDir, opts, batchSize, &res); err != nil {
				return res, err
			}
		default:
			return res, fmt.Errorf("unsupported harness %q (supported: all, agy, agy-cli, agy-desktop, agy-ide, codex-cli)", h)
		}
	}

	if !opts.DryRun {
		if err := SaveState(stateDir, state); err != nil {
			return res, err
		}
	}
	return res, nil
}

func clientForHarness(cfg Config, harness string) (*Client, error) {
	key, err := cfg.ResolveAPIKeyForHarness(harness)
	if err != nil {
		return nil, err
	}
	c := cfg
	c.APIKey = key
	return NewClient(c)
}

func syncAgyProduct(
	ctx context.Context,
	cfg Config,
	productHarness string,
	state *State,
	stateDir string,
	opts SyncOptions,
	batchSize int,
	res *SyncResult,
) error {
	dataDir := cfg.AgyDataDirFor(productHarness)
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}

	var sinceUnix int64
	if !opts.Backfill {
		sinceUnix = state.AgyProductLastSync[productHarness]
	}

	files, err := DiscoverTranscripts(dataDir, sinceUnix)
	if err != nil {
		return fmt.Errorf("discover %s transcripts: %w", productHarness, err)
	}
	res.FilesScanned += len(files)

	agyCfg := cfg
	agyCfg.Harness = productHarness

	var allEvents []protocol.UsageEvent
	pendingBySession := make(map[string]int64)
	for _, t := range files {
		minStep := int64(-1)
		if !opts.Backfill {
			if prev, ok := state.SessionStepMax[t.SessionID]; ok {
				minStep = prev
			}
		}
		proj := state.SessionProject[t.SessionID]
		events, newMax, err := ParseTranscriptFile(t.Path, t.SessionID, agyCfg, proj, minStep)
		if err != nil {
			continue
		}
		if len(events) > 0 {
			allEvents = append(allEvents, events...)
			if prev, ok := pendingBySession[t.SessionID]; !ok || newMax > prev {
				pendingBySession[t.SessionID] = newMax
			}
		}
	}
	res.EventsFound += len(allEvents)
	if len(allEvents) == 0 || opts.DryRun {
		if !opts.DryRun && len(allEvents) == 0 {
			now := time.Now().UTC().Unix()
			state.AgyProductLastSync[productHarness] = now
			if now > state.LastSyncUnix {
				state.LastSyncUnix = now
			}
		}
		return nil
	}

	client, err := clientForHarness(cfg, productHarness)
	if err != nil {
		return err
	}

	for start := 0; start < len(allEvents); start += batchSize {
		end := start + batchSize
		if end > len(allEvents) {
			end = len(allEvents)
		}
		chunk := allEvents[start:end]
		resp, err := client.SendBatch(ctx, chunk)
		if err != nil {
			_ = SaveState(stateDir, *state)
			return err
		}
		res.EventsUploaded += resp.Upserted
		res.ByHarness[productHarness] += resp.Upserted
		for _, ev := range chunk {
			var stepNum int64
			if _, scanErr := fmt.Sscanf(ev.StepID, "%d", &stepNum); scanErr == nil {
				if prev, ok := state.SessionStepMax[ev.SessionID]; !ok || stepNum > prev {
					state.SessionStepMax[ev.SessionID] = stepNum
				}
			}
		}
	}

	for sid, maxStep := range pendingBySession {
		if prev, ok := state.SessionStepMax[sid]; !ok || maxStep > prev {
			state.SessionStepMax[sid] = maxStep
		}
	}
	now := time.Now().UTC().Unix()
	state.AgyProductLastSync[productHarness] = now
	if now > state.LastSyncUnix {
		state.LastSyncUnix = now
	}
	return nil
}

func syncCodex(
	ctx context.Context,
	cfg Config,
	state *State,
	stateDir string,
	opts SyncOptions,
	batchSize int,
	res *SyncResult,
) error {
	var sinceUnix int64
	if !opts.Backfill {
		sinceUnix = state.CodexLastSyncUnix
	}

	rollouts, err := DiscoverCodexRollouts(cfg.CodexDataDir, sinceUnix, state.CodexFiles)
	if err != nil {
		return fmt.Errorf("discover codex rollouts: %w", err)
	}
	res.FilesScanned += len(rollouts)
	if len(rollouts) == 0 {
		if !opts.DryRun {
			state.CodexLastSyncUnix = time.Now().UTC().Unix()
		}
		return nil
	}

	var client *Client
	if !opts.DryRun {
		client, err = clientForHarness(cfg, HarnessCodex)
		if err != nil {
			return err
		}
	}

	// Track known session_id -> model so forked/subagent threads that never emit
	// their own turn_context or thread_settings_applied inherit their parent's model.
	knownThreadModel := make(map[string]string, len(state.CodexFiles))
	for _, st := range state.CodexFiles {
		if st.SessionID != "" && st.Model != "" {
			knownThreadModel[st.SessionID] = st.Model
		}
	}

	// Stream rollout-by-rollout while coalescing small files into full HTTP batches
	// so large historical backfills (hundreds of rollouts) stay fast and memory-bounded.
	var (
		pendingEvents []protocol.UsageEvent
		pendingStates = make(map[string]CodexFileState)
	)
	flush := func() error {
		if len(pendingEvents) == 0 {
			return nil
		}
		// Resolve any deferred parent-thread models before uploading.
		for i := range pendingEvents {
			if pendingEvents[i].Model == "unknown" {
				if m := knownThreadModel[pendingEvents[i].SessionID]; m != "" {
					pendingEvents[i].Model = m
				}
			}
		}
		for start := 0; start < len(pendingEvents); start += batchSize {
			end := start + batchSize
			if end > len(pendingEvents) {
				end = len(pendingEvents)
			}
			resp, err := client.SendBatch(ctx, pendingEvents[start:end])
			if err != nil {
				_ = SaveState(stateDir, *state)
				return err
			}
			res.EventsUploaded += resp.Upserted
			res.ByHarness[HarnessCodex] += resp.Upserted
		}
		for rel, st := range pendingStates {
			state.CodexFiles[rel] = st
		}
		pendingEvents = pendingEvents[:0]
		clear(pendingStates)
		return nil
	}

	for _, rf := range rollouts {
		prev := state.CodexFiles[rf.RelPath]
		events, nextState, err := ParseCodexRollout(rf.Path, cfg, prev, opts.Backfill)
		if err != nil {
			continue
		}
		if nextState.Model == "" && nextState.ParentThreadID != "" {
			if pm := knownThreadModel[nextState.ParentThreadID]; pm != "" {
				nextState.Model = pm
				for i := range events {
					if events[i].Model == "unknown" {
						events[i].Model = pm
					}
				}
			}
		}
		if nextState.SessionID != "" && nextState.Model != "" {
			knownThreadModel[nextState.SessionID] = nextState.Model
		}
		res.EventsFound += len(events)
		if opts.DryRun {
			continue
		}
		pendingStates[rf.RelPath] = nextState
		pendingEvents = append(pendingEvents, events...)
		if len(pendingEvents) >= batchSize {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if !opts.DryRun {
		if err := flush(); err != nil {
			return err
		}
		// Persist any empty-event files whose cursors advanced.
		for rel, st := range pendingStates {
			state.CodexFiles[rel] = st
		}
		state.CodexLastSyncUnix = time.Now().UTC().Unix()
	}
	return nil
}
