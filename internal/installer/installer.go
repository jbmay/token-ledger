// Package installer implements single-binary installation, plugin staging,
// local setup wizard UI, and clean uninstallation for token-ledger-collector.
package installer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/jbmay/token-ledger/internal/collector"
)

// Paths holds all resolved filesystem locations managed by the installer.
type Paths struct {
	InstallDir string `json:"install_dir"`
	BinaryPath string `json:"binary_path"`
	PluginDir  string `json:"plugin_dir"`
	ConfigPath string `json:"config_path"`
	StateDir   string `json:"state_dir"`
}

// Options configures install/uninstall execution with injectable OS hooks for testing.
type Options struct {
	Version             string
	ExecutablePath      string
	Paths               Paths
	PluginFS            fs.FS
	IsInPath            func(dir string) bool
	AddToPath           func(dir string) (bool, error)
	RemoveFromPath      func(dir string) (bool, error)
	RegisterUninstall   func(version, installDir, binaryPath string) error
	UnregisterUninstall func() error
	ScheduleSelfDelete  func(binaryPath, installDir string) error
}

// ExistingConfigSummary exposes non-secret fields from an existing collector config.json.
type ExistingConfigSummary struct {
	ServerURL         string `json:"server_url"`
	HostID            string `json:"host_id"`
	Harness           string `json:"harness"`
	CACertFile        string `json:"ca_cert_file,omitempty"`
	SendProjectName   bool   `json:"send_project_name"`
	AllowInsecureHTTP bool   `json:"allow_insecure_http"`
	HasAPIKey         bool   `json:"has_api_key"`
	APIKeyFile        string `json:"api_key_file,omitempty"`
}

// Status describes the current machine installation state for the wizard UI.
type Status struct {
	Version         string                 `json:"version"`
	OS              string                 `json:"os"`
	Arch            string                 `json:"arch"`
	Hostname        string                 `json:"hostname"`
	Paths           Paths                  `json:"paths"`
	BinaryInstalled bool                   `json:"binary_installed"`
	PluginInstalled bool                   `json:"plugin_installed"`
	InPath          bool                   `json:"in_path"`
	ConfigExists    bool                   `json:"config_exists"`
	ExistingConfig  *ExistingConfigSummary `json:"existing_config,omitempty"`
}

// InstallRequest describes the user's choices from the setup wizard or CLI.
type InstallRequest struct {
	ServerURL         string `json:"server_url"`
	APIKey            string `json:"api_key"`
	HostID            string `json:"host_id"`
	Harness           string `json:"harness"`
	CACertFile        string `json:"ca_cert_file"`
	SendProjectName   *bool  `json:"send_project_name"`
	AllowInsecureHTTP bool   `json:"allow_insecure_http"`
	RunBackfill       *bool  `json:"run_backfill"`
	SkipConfig        bool   `json:"skip_config"`
	KeepExistingKey   bool   `json:"keep_existing_key"`
}

// StepResult reports the outcome of a single install or uninstall step.
type StepResult struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok", "skipped", "error"
	Detail string `json:"detail"`
}

// InstallResult summarizes everything installed or updated.
type InstallResult struct {
	OK           bool                   `json:"ok"`
	Steps        []StepResult           `json:"steps"`
	Paths        Paths                  `json:"paths"`
	TokenName    string                 `json:"token_name,omitempty"`
	Backfill     *collector.SyncResult  `json:"backfill,omitempty"`
	BackfillWarn string                 `json:"backfill_warning,omitempty"`
	InPathNow    bool                   `json:"in_path_now"`
	NeedsRestart bool                   `json:"needs_restart"`
}

// UninstallRequest controls whether saved config/state should also be removed.
type UninstallRequest struct {
	PurgeConfig bool `json:"purge_config"`
}

// UninstallResult summarizes what was removed during uninstall.
type UninstallResult struct {
	OK                bool         `json:"ok"`
	Steps             []StepResult `json:"steps"`
	PendingSelfDelete bool         `json:"pending_self_delete"`
}

// DefaultPaths computes the default install, plugin, config, and state paths for the current user.
func DefaultPaths() (Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, err
	}
	installDir, err := DefaultInstallDir()
	if err != nil {
		return Paths{}, err
	}
	cfgPath, err := collector.DefaultConfigPath()
	if err != nil {
		return Paths{}, err
	}
	stateDir, err := collector.DefaultStateDir()
	if err != nil {
		return Paths{}, err
	}
	return Paths{
		InstallDir: installDir,
		BinaryPath: filepath.Join(installDir, BinaryName()),
		PluginDir:  filepath.Join(home, ".gemini", "config", "plugins", "agy-usage-tracker"),
		ConfigPath: cfgPath,
		StateDir:   stateDir,
	}, nil
}

func normalizeOptions(opts Options) (Options, error) {
	if opts.Paths.InstallDir == "" || opts.Paths.BinaryPath == "" || opts.Paths.PluginDir == "" || opts.Paths.ConfigPath == "" || opts.Paths.StateDir == "" {
		def, err := DefaultPaths()
		if err != nil {
			return opts, err
		}
		if opts.Paths.InstallDir == "" {
			opts.Paths.InstallDir = def.InstallDir
		}
		if opts.Paths.BinaryPath == "" {
			opts.Paths.BinaryPath = filepath.Join(opts.Paths.InstallDir, BinaryName())
		}
		if opts.Paths.PluginDir == "" {
			opts.Paths.PluginDir = def.PluginDir
		}
		if opts.Paths.ConfigPath == "" {
			opts.Paths.ConfigPath = def.ConfigPath
		}
		if opts.Paths.StateDir == "" {
			opts.Paths.StateDir = def.StateDir
		}
	}
	if opts.ExecutablePath == "" {
		if exe, err := os.Executable(); err == nil {
			opts.ExecutablePath = exe
		}
	}
	if opts.IsInPath == nil {
		opts.IsInPath = IsDirInUserPath
	}
	if opts.AddToPath == nil {
		opts.AddToPath = AddDirToUserPath
	}
	if opts.RemoveFromPath == nil {
		opts.RemoveFromPath = RemoveDirFromUserPath
	}
	if opts.RegisterUninstall == nil {
		opts.RegisterUninstall = RegisterUninstaller
	}
	if opts.UnregisterUninstall == nil {
		opts.UnregisterUninstall = UnregisterUninstaller
	}
	if opts.ScheduleSelfDelete == nil {
		opts.ScheduleSelfDelete = ScheduleSelfDelete
	}
	if strings.TrimSpace(opts.Version) == "" {
		opts.Version = "dev"
	}
	return opts, nil
}

// PathContainsDir checks if dir is listed in pathEnv.
func PathContainsDir(pathEnv, dir string, caseInsensitive bool) bool {
	target := normalizePathEntry(dir, caseInsensitive)
	if target == "" {
		return false
	}
	sep := os.PathListSeparator
	if caseInsensitive {
		sep = ';'
	}
	for _, seg := range strings.FieldsFunc(pathEnv, func(r rune) bool { return r == sep }) {
		if normalizePathEntry(seg, caseInsensitive) == target {
			return true
		}
	}
	return false
}

// UpdatePathList adds or removes dir from a separator-delimited PATH string.
func UpdatePathList(pathEnv, dir string, sep rune, caseInsensitive, add bool) (string, bool) {
	target := normalizePathEntry(dir, caseInsensitive)
	if target == "" {
		return pathEnv, false
	}
	rawParts := strings.Split(pathEnv, string(sep))
	cleanParts := make([]string, 0, len(rawParts))
	found := false
	for _, p := range rawParts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		if normalizePathEntry(trimmed, caseInsensitive) == target {
			found = true
			if add {
				cleanParts = append(cleanParts, trimmed)
			}
			continue
		}
		cleanParts = append(cleanParts, trimmed)
	}
	if add {
		if found {
			return pathEnv, false
		}
		updated := append([]string{strings.TrimSpace(dir)}, cleanParts...)
		return strings.Join(updated, string(sep)), true
	}
	if !found {
		return pathEnv, false
	}
	return strings.Join(cleanParts, string(sep)), true
}

func normalizePathEntry(s string, caseInsensitive bool) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, `"`)
	s = strings.TrimRight(s, `/\`)
	if caseInsensitive {
		s = strings.ToLower(s)
	}
	return s
}

func sameFilePath(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	if infoA, errA := os.Stat(a); errA == nil {
		if infoB, errB := os.Stat(b); errB == nil && os.SameFile(infoA, infoB) {
			return true
		}
	}
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil {
		absA = filepath.Clean(a)
	}
	if errB != nil {
		absB = filepath.Clean(b)
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(absA, absB)
	}
	return absA == absB
}

// CopyBinary installs srcExe to destExe via atomic temp write + safe replacement.
func CopyBinary(srcExe, destExe string) (bool, error) {
	if strings.TrimSpace(srcExe) == "" {
		return false, errors.New("could not determine source executable path")
	}
	if sameFilePath(srcExe, destExe) {
		return false, nil
	}
	destDir := filepath.Dir(destExe)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return false, fmt.Errorf("create install dir %s: %w", destDir, err)
	}

	in, err := os.Open(srcExe)
	if err != nil {
		return false, fmt.Errorf("open current executable: %w", err)
	}
	defer func() { _ = in.Close() }()

	tmp := destExe + ".tmp"
	_ = os.Remove(tmp)
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return false, fmt.Errorf("create staging binary %s: %w", tmp, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return false, fmt.Errorf("copy binary bytes: %w", err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return false, fmt.Errorf("flush staging binary: %w", err)
	}
	_ = os.Chmod(tmp, 0o755)

	if err := os.Rename(tmp, destExe); err == nil {
		return true, nil
	} else {
		// On Windows, overwriting a running or locked binary may succeed via moving the old
		// binary out of the way first.
		oldPath := destExe + ".old"
		_ = os.Remove(oldPath)
		if renameOldErr := os.Rename(destExe, oldPath); renameOldErr == nil {
			if retryErr := os.Rename(tmp, destExe); retryErr == nil {
				_ = os.Remove(oldPath)
				return true, nil
			} else {
				_ = os.Rename(oldPath, destExe)
				_ = os.Remove(tmp)
				return false, fmt.Errorf("replace binary %s: %w", destExe, retryErr)
			}
		}
		_ = os.Remove(tmp)
		return false, fmt.Errorf("install binary to %s: %w", destExe, err)
	}
}

// InstallPluginFiles writes all embedded plugin files into destDir.
func InstallPluginFiles(pluginFS fs.FS, destDir string) ([]string, error) {
	if pluginFS == nil {
		return nil, errors.New("embedded plugin filesystem is not configured")
	}
	if strings.TrimSpace(destDir) == "" {
		return nil, errors.New("destination plugin directory is required")
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, fmt.Errorf("create plugin dir %s: %w", destDir, err)
	}

	var written []string
	err := fs.WalkDir(pluginFS, ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(destDir, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := fs.ReadFile(pluginFS, rel)
		if err != nil {
			return fmt.Errorf("read embedded %s: %w", rel, err)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		tmp := target + ".tmp"
		if err := os.WriteFile(tmp, data, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", target, err)
		}
		if err := os.Rename(tmp, target); err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("commit %s: %w", target, err)
		}
		written = append(written, rel)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(written)
	return written, nil
}

func readRawConfig(path string) (collector.Config, bool) {
	var cfg collector.Config
	raw, err := os.ReadFile(path)
	if err != nil {
		return cfg, false
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return collector.Config{}, true
	}
	return cfg, true
}

// InspectStatus checks current install, plugin, PATH, and config state without leaking secrets.
func InspectStatus(opts Options) Status {
	opts, _ = normalizeOptions(opts)
	host, _ := os.Hostname()

	st := Status{
		Version:  opts.Version,
		OS:       runtime.GOOS,
		Arch:     runtime.GOARCH,
		Hostname: host,
		Paths:    opts.Paths,
		InPath:   opts.IsInPath(opts.Paths.InstallDir),
	}

	if info, err := os.Stat(opts.Paths.BinaryPath); err == nil && !info.IsDir() {
		st.BinaryInstalled = true
	}
	if info, err := os.Stat(filepath.Join(opts.Paths.PluginDir, "plugin.json")); err == nil && !info.IsDir() {
		if hInfo, err := os.Stat(filepath.Join(opts.Paths.PluginDir, "hooks.json")); err == nil && !hInfo.IsDir() {
			st.PluginInstalled = true
		}
	}

	if cfg, exists := readRawConfig(opts.Paths.ConfigPath); exists {
		st.ConfigExists = true
		st.ExistingConfig = &ExistingConfigSummary{
			ServerURL:         cfg.ServerURL,
			HostID:            cfg.HostID,
			Harness:           cfg.Harness,
			CACertFile:        cfg.CACertFile,
			SendProjectName:   cfg.SendProjectName,
			AllowInsecureHTTP: cfg.AllowInsecureHTTP,
			HasAPIKey:         strings.TrimSpace(cfg.APIKey) != "" || strings.TrimSpace(cfg.APIKeyFile) != "",
			APIKeyFile:        cfg.APIKeyFile,
		}
	}
	return st
}

func resolveConfigForInstall(opts Options, req InstallRequest) (collector.Config, error) {
	existing, hasExisting := readRawConfig(opts.Paths.ConfigPath)
	cfg := existing

	rawURL := strings.TrimRight(strings.TrimSpace(req.ServerURL), "/")
	if rawURL == "" {
		return cfg, errors.New("Server URL is required (e.g. https://usage.example.com)")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return cfg, fmt.Errorf("invalid Server URL %q", rawURL)
	}
	if parsed.Scheme == "http" && !req.AllowInsecureHTTP {
		return cfg, errors.New("refusing plain http:// Server URL; use https:// or enable Allow insecure http://")
	}

	cfg.ServerURL = rawURL
	cfg.AllowInsecureHTTP = req.AllowInsecureHTTP
	cfg.CACertFile = strings.TrimSpace(req.CACertFile)

	sendProj := true
	if req.SendProjectName != nil {
		sendProj = *req.SendProjectName
	}
	cfg.SendProjectName = sendProj

	hostID := strings.TrimSpace(req.HostID)
	if hostID == "" {
		hostID, _ = os.Hostname()
	}
	if hostID == "" {
		hostID = "unknown-host"
	}
	cfg.HostID = hostID

	harness := strings.TrimSpace(req.Harness)
	if harness == "" {
		harness = collector.HarnessAgyGroup
	}
	cfg.Harness = collector.NormalizeHarness(harness)

	apiKey := strings.TrimSpace(req.APIKey)
	switch {
	case apiKey != "":
		cfg.APIKey = apiKey
		cfg.APIKeyFile = ""
	case req.KeepExistingKey && hasExisting && strings.TrimSpace(existing.APIKey) != "":
		cfg.APIKey = strings.TrimSpace(existing.APIKey)
	case req.KeepExistingKey && hasExisting && strings.TrimSpace(existing.APIKeyFile) != "":
		cfg.APIKey = ""
		cfg.APIKeyFile = existing.APIKeyFile
	default:
		return cfg, errors.New("API Key is required (mint one under API Tokens in the Token Ledger Web UI)")
	}

	return cfg, nil
}

// TestConnection validates req and pings GET /api/v1/collector/ping without writing config.json.
func TestConnection(ctx context.Context, opts Options, req InstallRequest) (string, collector.Config, error) {
	opts, err := normalizeOptions(opts)
	if err != nil {
		return "", collector.Config{}, err
	}
	cfg, err := resolveConfigForInstall(opts, req)
	if err != nil {
		return "", cfg, err
	}
	evalCfg := cfg
	if evalCfg.APIKey == "" && strings.TrimSpace(evalCfg.APIKeyFile) != "" {
		raw, err := os.ReadFile(evalCfg.APIKeyFile)
		if err != nil {
			return "", cfg, fmt.Errorf("read api_key_file %s: %w", evalCfg.APIKeyFile, err)
		}
		evalCfg.APIKey = strings.TrimSpace(string(raw))
	}
	client, err := collector.NewClient(evalCfg)
	if err != nil {
		return "", cfg, err
	}
	ping, err := client.Ping(ctx)
	if err != nil {
		return "", cfg, err
	}
	return ping.TokenName, cfg, nil
}

// RunInstall installs the collector binary, PATH entry, embedded agy plugin,
// Windows uninstaller registration, and optional server config + historical backfill.
func RunInstall(ctx context.Context, opts Options, req InstallRequest) (*InstallResult, error) {
	opts, err := normalizeOptions(opts)
	if err != nil {
		return nil, err
	}
	res := &InstallResult{
		Paths:        opts.Paths,
		NeedsRestart: runtime.GOOS == "windows",
	}

	var resolvedCfg collector.Config
	if !req.SkipConfig {
		tokName, cfg, err := TestConnection(ctx, opts, req)
		if err != nil {
			return res, err
		}
		resolvedCfg = cfg
		res.TokenName = tokName
		res.Steps = append(res.Steps, StepResult{
			Name:   "Verify server connection",
			Status: "ok",
			Detail: fmt.Sprintf("Authenticated to %s as token %q", cfg.ServerURL, tokName),
		})
	} else {
		res.Steps = append(res.Steps, StepResult{
			Name:   "Verify server connection",
			Status: "skipped",
			Detail: "Skipped per setup choice; run `token-ledger-collector init` later",
		})
	}

	copied, err := CopyBinary(opts.ExecutablePath, opts.Paths.BinaryPath)
	if err != nil {
		return res, err
	}
	if copied {
		res.Steps = append(res.Steps, StepResult{
			Name:   "Install collector binary",
			Status: "ok",
			Detail: opts.Paths.BinaryPath,
		})
	} else {
		res.Steps = append(res.Steps, StepResult{
			Name:   "Install collector binary",
			Status: "ok",
			Detail: fmt.Sprintf("Already running from %s", opts.Paths.BinaryPath),
		})
	}

	addedPath, err := opts.AddToPath(opts.Paths.InstallDir)
	if err != nil {
		return res, err
	}
	res.InPathNow = opts.IsInPath(opts.Paths.InstallDir)
	switch {
	case addedPath:
		res.Steps = append(res.Steps, StepResult{
			Name:   "Update User PATH",
			Status: "ok",
			Detail: fmt.Sprintf("Added %s to User PATH", opts.Paths.InstallDir),
		})
	case res.InPathNow:
		res.Steps = append(res.Steps, StepResult{
			Name:   "Update User PATH",
			Status: "ok",
			Detail: fmt.Sprintf("%s is already on PATH", opts.Paths.InstallDir),
		})
	default:
		res.Steps = append(res.Steps, StepResult{
			Name:   "Update User PATH",
			Status: "skipped",
			Detail: fmt.Sprintf("Add %s to your shell PATH if not already included", opts.Paths.InstallDir),
		})
	}

	files, err := InstallPluginFiles(opts.PluginFS, opts.Paths.PluginDir)
	if err != nil {
		return res, err
	}
	res.Steps = append(res.Steps, StepResult{
		Name:   "Install agy-usage-tracker plugin",
		Status: "ok",
		Detail: fmt.Sprintf("Installed %d file(s) to %s", len(files), opts.Paths.PluginDir),
	})

	if err := opts.RegisterUninstall(opts.Version, opts.Paths.InstallDir, opts.Paths.BinaryPath); err != nil {
		return res, err
	}
	if runtime.GOOS == "windows" {
		res.Steps = append(res.Steps, StepResult{
			Name:   "Register Windows Installed Apps entry",
			Status: "ok",
			Detail: "Added Token Ledger Collector to per-user Apps & Features",
		})
	}

	if !req.SkipConfig {
		if err := collector.SaveConfig(opts.Paths.ConfigPath, resolvedCfg); err != nil {
			return res, fmt.Errorf("save config: %w", err)
		}
		res.Steps = append(res.Steps, StepResult{
			Name:   "Save host configuration",
			Status: "ok",
			Detail: fmt.Sprintf("%s (harness=%s)", opts.Paths.ConfigPath, resolvedCfg.Harness),
		})

		doBackfill := true
		if req.RunBackfill != nil {
			doBackfill = *req.RunBackfill
		}
		if doBackfill {
			syncRes, syncErr := collector.Sync(ctx, collector.SyncOptions{
				ConfigPath: opts.Paths.ConfigPath,
				StateDir:   opts.Paths.StateDir,
				Harness:    resolvedCfg.Harness,
				Backfill:   true,
				BatchSize:  500,
			})
			res.Backfill = &syncRes
			if syncErr != nil {
				res.BackfillWarn = syncErr.Error()
				res.Steps = append(res.Steps, StepResult{
					Name:   "Historical backfill",
					Status: "error",
					Detail: fmt.Sprintf("Installed successfully, but backfill failed: %v", syncErr),
				})
			} else {
				res.Steps = append(res.Steps, StepResult{
					Name:   "Historical backfill",
					Status: "ok",
					Detail: fmt.Sprintf("Scanned %d file(s), uploaded %d event(s)", syncRes.FilesScanned, syncRes.EventsUploaded),
				})
			}
		} else {
			res.Steps = append(res.Steps, StepResult{
				Name:   "Historical backfill",
				Status: "skipped",
				Detail: "Skipped per setup choice; run `token-ledger-collector backfill` anytime",
			})
		}
	}

	res.OK = true
	return res, nil
}

// RunUninstall removes the Antigravity plugin, PATH entry, Windows Uninstall key,
// installed binary (marking PendingSelfDelete when running from BinaryPath), and optionally config/state.
func RunUninstall(opts Options, req UninstallRequest) (*UninstallResult, error) {
	opts, err := normalizeOptions(opts)
	if err != nil {
		return nil, err
	}
	res := &UninstallResult{}

	if _, err := os.Stat(opts.Paths.PluginDir); err == nil {
		if err := os.RemoveAll(opts.Paths.PluginDir); err != nil {
			return res, fmt.Errorf("remove plugin dir %s: %w", opts.Paths.PluginDir, err)
		}
		res.Steps = append(res.Steps, StepResult{
			Name:   "Remove agy-usage-tracker plugin",
			Status: "ok",
			Detail: fmt.Sprintf("Removed %s", opts.Paths.PluginDir),
		})
	} else {
		res.Steps = append(res.Steps, StepResult{
			Name:   "Remove agy-usage-tracker plugin",
			Status: "skipped",
			Detail: "Plugin directory was not present",
		})
	}

	removedPath, err := opts.RemoveFromPath(opts.Paths.InstallDir)
	if err != nil {
		return res, err
	}
	if removedPath {
		res.Steps = append(res.Steps, StepResult{
			Name:   "Clean User PATH",
			Status: "ok",
			Detail: fmt.Sprintf("Removed %s from User PATH", opts.Paths.InstallDir),
		})
	} else {
		res.Steps = append(res.Steps, StepResult{
			Name:   "Clean User PATH",
			Status: "skipped",
			Detail: "Install directory was not present in User PATH",
		})
	}

	if err := opts.UnregisterUninstall(); err != nil {
		return res, err
	}
	if runtime.GOOS == "windows" {
		res.Steps = append(res.Steps, StepResult{
			Name:   "Unregister Windows Installed Apps entry",
			Status: "ok",
			Detail: "Removed Apps & Features entry",
		})
	}

	if req.PurgeConfig {
		if err := os.Remove(opts.Paths.ConfigPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return res, fmt.Errorf("remove config %s: %w", opts.Paths.ConfigPath, err)
		}
		_ = os.Remove(filepath.Dir(opts.Paths.ConfigPath)) // remove parent dir only if empty
		if err := os.RemoveAll(opts.Paths.StateDir); err != nil {
			return res, fmt.Errorf("remove state dir %s: %w", opts.Paths.StateDir, err)
		}
		res.Steps = append(res.Steps, StepResult{
			Name:   "Remove config & sync state",
			Status: "ok",
			Detail: fmt.Sprintf("Deleted %s and %s", opts.Paths.ConfigPath, opts.Paths.StateDir),
		})
	} else {
		res.Steps = append(res.Steps, StepResult{
			Name:   "Preserve config & sync state",
			Status: "skipped",
			Detail: fmt.Sprintf("Kept %s", opts.Paths.ConfigPath),
		})
	}

	if _, err := os.Stat(opts.Paths.BinaryPath); err == nil {
		if sameFilePath(opts.ExecutablePath, opts.Paths.BinaryPath) {
			res.PendingSelfDelete = true
			res.Steps = append(res.Steps, StepResult{
				Name:   "Remove collector binary",
				Status: "ok",
				Detail: fmt.Sprintf("Scheduled removal of %s on exit", opts.Paths.BinaryPath),
			})
		} else {
			if err := os.Remove(opts.Paths.BinaryPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return res, fmt.Errorf("remove binary %s: %w", opts.Paths.BinaryPath, err)
			}
			_ = os.Remove(opts.Paths.InstallDir) // remove install dir if now empty
			res.Steps = append(res.Steps, StepResult{
				Name:   "Remove collector binary",
				Status: "ok",
				Detail: fmt.Sprintf("Deleted %s", opts.Paths.BinaryPath),
			})
		}
	} else {
		res.Steps = append(res.Steps, StepResult{
			Name:   "Remove collector binary",
			Status: "skipped",
			Detail: "Collector binary was not present",
		})
	}

	res.OK = true
	return res, nil
}
