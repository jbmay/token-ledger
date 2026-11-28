// Package collector implements the outbound-only usage collector for agy
// (CLI, Desktop, IDE) and OpenAI Codex CLI.
package collector

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jbmay/token-ledger/internal/protocol"
)

const (
	HarnessAll        = "all"
	HarnessAgyGroup   = "agy"
	HarnessAgy        = "agy-cli"
	HarnessAgyDesktop = "agy-desktop"
	HarnessAgyIDE     = "agy-ide"
	HarnessCodex      = "codex-cli"
)

// HarnessOverride allows optional per-harness scoped write-only API tokens.
type HarnessOverride struct {
	Enabled    *bool  `json:"enabled,omitempty"`
	APIKey     string `json:"api_key,omitempty"`
	APIKeyFile string `json:"api_key_file,omitempty"`
}

// Config holds local host configuration for token-ledger-collector.
type Config struct {
	ServerURL         string                     `json:"server_url"`
	APIKey            string                     `json:"api_key,omitempty"`
	APIKeyFile        string                     `json:"api_key_file,omitempty"`
	HostID            string                     `json:"host_id,omitempty"`
	Harness           string                     `json:"harness,omitempty"`
	SendProjectName   bool                       `json:"send_project_name"`
	CACertFile        string                     `json:"ca_cert_file,omitempty"`
	AllowInsecureHTTP bool                       `json:"allow_insecure_http,omitempty"`
	AgyDataDir        string                     `json:"agy_data_dir,omitempty"`
	AgyDesktopDataDir string                     `json:"agy_desktop_data_dir,omitempty"`
	AgyIDEDataDir     string                     `json:"agy_ide_data_dir,omitempty"`
	CodexDataDir      string                     `json:"codex_data_dir,omitempty"`
	Harnesses         map[string]HarnessOverride `json:"harnesses,omitempty"`
}

// CodexFileState tracks incremental byte-offset parsing state for one Codex
// rollout-*.jsonl file so large multi-hundred-MB rollouts never need re-scanning.
type CodexFileState struct {
	Offset         int64  `json:"offset"`
	Size           int64  `json:"size"`
	ModUnix        int64  `json:"mod_unix"`
	SessionID      string `json:"session_id,omitempty"`
	ParentThreadID string `json:"parent_thread_id,omitempty"`
	Model          string `json:"model,omitempty"`
	Project        string `json:"project,omitempty"`
	HasTUR         bool   `json:"has_tur,omitempty"`
	LastTCSig      string `json:"last_tc_sig,omitempty"`
	Seq            int64  `json:"seq,omitempty"`
}

// State persists incremental sync watermarks across harnesses.
type State struct {
	LastSyncUnix       int64                     `json:"last_sync_unix"`
	AgyProductLastSync map[string]int64          `json:"agy_product_last_sync,omitempty"`
	SessionStepMax     map[string]int64          `json:"session_step_max"`
	SessionProject     map[string]string         `json:"session_project,omitempty"`
	CodexLastSyncUnix  int64                     `json:"codex_last_sync_unix,omitempty"`
	CodexFiles         map[string]CodexFileState `json:"codex_files,omitempty"`
}

// DefaultConfigPath returns the per-user configuration file path:
//   - TOKEN_LEDGER_CONFIG if set
//   - $XDG_CONFIG_HOME/token-ledger/config.json if XDG_CONFIG_HOME is set
//   - On Windows: %APPDATA%\token-ledger\config.json (via os.UserConfigDir)
//   - On Unix: ~/.config/token-ledger/config.json
func DefaultConfigPath() (string, error) {
	if p := strings.TrimSpace(os.Getenv("TOKEN_LEDGER_CONFIG")); p != "" {
		return expandHome(p), nil
	}
	if base := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); base != "" {
		return filepath.Join(expandHome(base), "token-ledger", "config.json"), nil
	}
	if runtime.GOOS == "windows" {
		if base, err := os.UserConfigDir(); err == nil && strings.TrimSpace(base) != "" {
			return filepath.Join(base, "token-ledger", "config.json"), nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "token-ledger", "config.json"), nil
}

// DefaultStateDir returns the per-user state directory:
//   - TOKEN_LEDGER_STATE_DIR if set
//   - $XDG_STATE_HOME/token-ledger if XDG_STATE_HOME is set
//   - On Windows: %LOCALAPPDATA%\token-ledger\state
//   - On Unix: ~/.local/state/token-ledger
func DefaultStateDir() (string, error) {
	if p := strings.TrimSpace(os.Getenv("TOKEN_LEDGER_STATE_DIR")); p != "" {
		return expandHome(p), nil
	}
	if base := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); base != "" {
		return filepath.Join(expandHome(base), "token-ledger"), nil
	}
	if runtime.GOOS == "windows" {
		if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); base != "" {
			return filepath.Join(base, "token-ledger", "state"), nil
		}
		if base, err := os.UserCacheDir(); err == nil && strings.TrimSpace(base) != "" {
			return filepath.Join(base, "token-ledger", "state"), nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "token-ledger"), nil
}

// IsAgyHarness reports whether h is one of the concrete Antigravity product harnesses.
func IsAgyHarness(h string) bool {
	switch h {
	case HarnessAgy, HarnessAgyDesktop, HarnessAgyIDE:
		return true
	default:
		return false
	}
}

// AllAgyHarnesses returns the canonical Antigravity product harness names in scan order.
func AllAgyHarnesses() []string {
	return []string{HarnessAgy, HarnessAgyDesktop, HarnessAgyIDE}
}

// AgyDataDirFor returns the configured transcript root directory for a concrete Antigravity harness.
func (c Config) AgyDataDirFor(harness string) string {
	switch NormalizeHarness(harness) {
	case HarnessAgy:
		return c.AgyDataDir
	case HarnessAgyDesktop:
		return c.AgyDesktopDataDir
	case HarnessAgyIDE:
		return c.AgyIDEDataDir
	default:
		return ""
	}
}

// NormalizeHarness normalizes harness aliases ("agy" -> group across all Antigravity products,
// "antigravity" -> "agy-desktop", "agy-cli" -> "agy-cli", "agy-ide" -> "agy-ide", "codex" -> "codex-cli").
func NormalizeHarness(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return HarnessAll
	case "agy":
		return HarnessAgyGroup
	case "agy-cli", "antigravity-cli":
		return HarnessAgy
	case "agy-desktop", "antigravity", "antigravity-desktop", "antigravity-app", "agy-app":
		return HarnessAgyDesktop
	case "agy-ide", "antigravity-ide":
		return HarnessAgyIDE
	case "codex", "codex-cli", "openai-codex":
		return HarnessCodex
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// ResolveAPIKeyForHarness resolves a harness-specific key override if present
// (checking exact harness first, then the "agy" group override for Antigravity products),
// falling back to the shared top-level APIKey.
func (c Config) ResolveAPIKeyForHarness(harness string) (string, error) {
	h := NormalizeHarness(harness)
	candidates := []string{h}
	if IsAgyHarness(h) {
		candidates = append(candidates, HarnessAgyGroup)
	}
	for _, keyName := range candidates {
		if ov, ok := c.Harnesses[keyName]; ok {
			if strings.TrimSpace(ov.APIKey) != "" {
				return strings.TrimSpace(ov.APIKey), nil
			}
			if strings.TrimSpace(ov.APIKeyFile) != "" {
				raw, err := os.ReadFile(expandHome(ov.APIKeyFile))
				if err != nil {
					return "", fmt.Errorf("read harness %s api_key_file: %w", keyName, err)
				}
				return strings.TrimSpace(string(raw)), nil
			}
		}
	}
	if strings.TrimSpace(c.APIKey) != "" {
		return strings.TrimSpace(c.APIKey), nil
	}
	if strings.TrimSpace(c.APIKeyFile) != "" {
		raw, err := os.ReadFile(expandHome(c.APIKeyFile))
		if err != nil {
			return "", fmt.Errorf("read api_key_file: %w", err)
		}
		return strings.TrimSpace(string(raw)), nil
	}
	return "", fmt.Errorf("no api_key configured for harness %s", h)
}

// LoadConfig reads config from path (if present), applies env overrides,
// resolves api_key_file, and enforces HTTPS unless explicitly opted into local HTTP.
func LoadConfig(path string) (Config, []string, error) {
	var cfg Config
	var warnings []string

	if path == "" {
		var err error
		path, err = DefaultConfigPath()
		if err != nil {
			return cfg, nil, err
		}
	}
	path = expandHome(path)

	if st, err := os.Stat(path); err == nil {
		if warn := checkConfigPermissions(path, st); warn != "" {
			warnings = append(warnings, warn)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return cfg, warnings, fmt.Errorf("read config %s: %w", path, err)
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return cfg, warnings, fmt.Errorf("parse config %s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return cfg, warnings, err
	}

	// Environment variable overrides.
	if v := firstEnv("TOKEN_LEDGER_URL", "TOKEN_TRACKER_URL"); v != "" {
		cfg.ServerURL = v
	}
	if v := firstEnv("TOKEN_LEDGER_API_KEY", "TOKEN_TRACKER_API_KEY"); v != "" {
		cfg.APIKey = v
	}
	if v := firstEnv("TOKEN_LEDGER_API_KEY_FILE", "TOKEN_TRACKER_API_KEY_FILE"); v != "" {
		cfg.APIKeyFile = v
	}
	if v := firstEnv("TOKEN_LEDGER_HOST_ID", "TOKEN_TRACKER_HOST_ID"); v != "" {
		cfg.HostID = v
	}
	if v := firstEnv("TOKEN_LEDGER_CA_CERT_FILE", "TOKEN_TRACKER_CA_CERT_FILE"); v != "" {
		cfg.CACertFile = v
	}
	if v := firstEnv("TOKEN_LEDGER_AGY_DIR"); v != "" {
		cfg.AgyDataDir = v
	}
	if v := firstEnv("TOKEN_LEDGER_AGY_DESKTOP_DIR"); v != "" {
		cfg.AgyDesktopDataDir = v
	}
	if v := firstEnv("TOKEN_LEDGER_AGY_IDE_DIR"); v != "" {
		cfg.AgyIDEDataDir = v
	}
	if v := firstEnv("TOKEN_LEDGER_CODEX_DIR", "CODEX_HOME"); v != "" {
		cfg.CodexDataDir = v
	}
	if v := firstEnv("TOKEN_LEDGER_SEND_PROJECT_NAME"); v != "" {
		cfg.SendProjectName = parseBool(v)
	}
	if v := firstEnv("TOKEN_LEDGER_ALLOW_INSECURE_HTTP"); v != "" {
		cfg.AllowInsecureHTTP = parseBool(v)
	}

	if cfg.APIKey == "" && strings.TrimSpace(cfg.APIKeyFile) != "" {
		keyPath := expandHome(cfg.APIKeyFile)
		raw, err := os.ReadFile(keyPath)
		if err != nil {
			return cfg, warnings, fmt.Errorf("read api_key_file %s: %w", keyPath, err)
		}
		cfg.APIKey = strings.TrimSpace(string(raw))
	}

	if cfg.HostID == "" {
		if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
			cfg.HostID = strings.TrimSpace(h)
		} else {
			cfg.HostID = "unknown-host"
		}
	}
	if cfg.Harness == "" {
		cfg.Harness = HarnessAll
	} else {
		cfg.Harness = NormalizeHarness(cfg.Harness)
	}

	home, _ := os.UserHomeDir()
	geminiBase := firstEnv("ANTIGRAVITY_GEMINI_DIR")
	if geminiBase == "" {
		geminiBase = filepath.Join(home, ".gemini")
	} else {
		geminiBase = expandHome(geminiBase)
	}

	if cfg.AgyDataDir == "" {
		cfg.AgyDataDir = filepath.Join(geminiBase, "antigravity-cli")
	} else {
		cfg.AgyDataDir = expandHome(cfg.AgyDataDir)
	}
	if cfg.AgyDesktopDataDir == "" {
		cfg.AgyDesktopDataDir = filepath.Join(geminiBase, "antigravity")
	} else {
		cfg.AgyDesktopDataDir = expandHome(cfg.AgyDesktopDataDir)
	}
	if cfg.AgyIDEDataDir == "" {
		cfg.AgyIDEDataDir = filepath.Join(geminiBase, "antigravity-ide")
	} else {
		cfg.AgyIDEDataDir = expandHome(cfg.AgyIDEDataDir)
	}
	if cfg.CodexDataDir == "" {
		cfg.CodexDataDir = filepath.Join(home, ".codex")
	} else {
		cfg.CodexDataDir = expandHome(cfg.CodexDataDir)
	}
	if cfg.CACertFile != "" {
		cfg.CACertFile = expandHome(cfg.CACertFile)
	}

	cfg.ServerURL = strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	if cfg.ServerURL == "" {
		return cfg, warnings, errors.New("server_url is required (run `token-ledger-collector init` or set TOKEN_LEDGER_URL)")
	}
	parsed, err := url.Parse(cfg.ServerURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return cfg, warnings, fmt.Errorf("invalid server_url %q", cfg.ServerURL)
	}
	if parsed.Scheme == "http" && !cfg.AllowInsecureHTTP {
		return cfg, warnings, errors.New("refusing plain HTTP server_url; use https:// (or set allow_insecure_http=true for local dev only)")
	}

	hasAnyKey := strings.TrimSpace(cfg.APIKey) != ""
	for _, ov := range cfg.Harnesses {
		if strings.TrimSpace(ov.APIKey) != "" || strings.TrimSpace(ov.APIKeyFile) != "" {
			hasAnyKey = true
			break
		}
	}
	if !hasAnyKey {
		return cfg, warnings, errors.New("api_key or api_key_file is required")
	}
	return cfg, warnings, nil
}

// SaveConfig writes cfg to path with strict 0700 directory / 0600 file permissions.
func SaveConfig(path string, cfg Config) error {
	if path == "" {
		var err error
		path, err = DefaultConfigPath()
		if err != nil {
			return err
		}
	}
	path = expandHome(path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadState reads watermark state from stateDir/state.json.
func LoadState(stateDir string) (State, error) {
	st := State{
		AgyProductLastSync: make(map[string]int64),
		SessionStepMax:     make(map[string]int64),
		SessionProject:     make(map[string]string),
		CodexFiles:         make(map[string]CodexFileState),
	}
	path := filepath.Join(stateDir, "state.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		// Recover cleanly from corrupt state; server upserts are idempotent.
		return State{
			AgyProductLastSync: make(map[string]int64),
			SessionStepMax:     make(map[string]int64),
			SessionProject:     make(map[string]string),
			CodexFiles:         make(map[string]CodexFileState),
		}, nil
	}
	if st.AgyProductLastSync == nil {
		st.AgyProductLastSync = make(map[string]int64)
	}
	if st.LastSyncUnix > 0 && st.AgyProductLastSync[HarnessAgy] == 0 {
		st.AgyProductLastSync[HarnessAgy] = st.LastSyncUnix
	}
	if st.SessionStepMax == nil {
		st.SessionStepMax = make(map[string]int64)
	}
	if st.SessionProject == nil {
		st.SessionProject = make(map[string]string)
	}
	if st.CodexFiles == nil {
		st.CodexFiles = make(map[string]CodexFileState)
	}
	return st, nil
}

// SaveState atomically persists state.json with 0600 permissions.
func SaveState(stateDir string, st State) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	if len(st.SessionProject) > 2000 {
		trimmed := make(map[string]string, 2000)
		for k, v := range st.SessionProject {
			if clean := protocol.SanitizeProjectName(v); clean != "" {
				trimmed[k] = clean
			}
			if len(trimmed) >= 2000 {
				break
			}
		}
		st.SessionProject = trimmed
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	path := filepath.Join(stateDir, "state.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func expandHome(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func parseBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
