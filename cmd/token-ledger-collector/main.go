package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jbmay/token-ledger/internal/collector"
	"github.com/jbmay/token-ledger/internal/installer"
	"github.com/jbmay/token-ledger/plugins"
)

var version = "dev"

func shouldAutoLaunchSetup() bool {
	if installer.IsDoubleClickLaunch() {
		return true
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	base := strings.ToLower(filepath.Base(exe))
	return strings.Contains(base, "setup") || strings.Contains(base, "installer")
}

func main() {
	if len(os.Args) < 2 {
		if shouldAutoLaunchSetup() {
			runSetup(nil)
			return
		}
		usage()
		os.Exit(2)
	}
	sub := os.Args[1]
	args := os.Args[2:]

	switch sub {
	case "hook":
		runHook(args)
	case "sync":
		runSync(args, false)
	case "backfill":
		runSync(args, true)
	case "test":
		runTest(args)
	case "init":
		runInit(args)
	case "status":
		runStatus(args)
	case "setup":
		runSetup(args)
	case "install-plugin":
		runInstallPlugin(args)
	case "uninstall":
		runUninstall(args)
	case "version", "--version", "-v":
		fmt.Println(version)
	case "help", "--help", "-h":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", sub)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Print(`token-ledger-collector — outbound-only usage collector for agy & Codex CLI

Usage:
  token-ledger-collector setup           Launch interactive browser setup / uninstall wizard
  token-ledger-collector install-plugin  Stage the bundled agy-usage-tracker plugin into ~/.gemini/config/plugins
  token-ledger-collector uninstall       Remove installed plugin, binary, and PATH registration
  token-ledger-collector init            Configure server URL, API token (or api_key_file), and options
  token-ledger-collector test            Verify HTTPS connectivity and API token with the server
  token-ledger-collector backfill        Upload all historical transcripts/rollouts (idempotent)
  token-ledger-collector sync            Incrementally upload newly modified transcripts/rollouts
  token-ledger-collector hook            Synchronous Stop hook entrypoint (returns {} and syncs in background)
  token-ledger-collector status          Show local config paths and sync watermark summary
  token-ledger-collector version         Print binary version

Common flags:
  --harness all|agy|agy-cli|agy-desktop|agy-ide|codex-cli  Limit sync/backfill/hook to a specific harness or family
`)
}

func runHook(args []string) {
	fs := flag.NewFlagSet("hook", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to config.json")
	stateDir := fs.String("state-dir", "", "path to state directory")
	harness := fs.String("harness", "", "harness name (agy, agy-cli, agy-desktop, agy-ide, or codex-cli)")
	_ = fs.Parse(args)
	argJSON := ""
	if fs.NArg() > 0 {
		// Support Codex config.toml `notify` command passing JSON as positional argument.
		argJSON = fs.Arg(0)
	}
	_ = collector.RunHook(os.Stdin, os.Stdout, *cfgPath, *stateDir, *harness, argJSON)
}

func runSync(args []string, backfill bool) {
	name := "sync"
	if backfill {
		name = "backfill"
	}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	cfgPath := fs.String("config", "", "path to config.json")
	stateDir := fs.String("state-dir", "", "path to state directory")
	harness := fs.String("harness", "", "harness to sync: all, agy, agy-cli, agy-desktop, agy-ide, or codex-cli")
	dryRun := fs.Bool("dry-run", false, "parse logs without sending HTTP requests")
	quiet := fs.Bool("quiet", false, "suppress non-error output")
	defaultBatch := 200
	if backfill {
		defaultBatch = 500
	}
	batchSize := fs.Int("batch-size", defaultBatch, "events per HTTP batch")
	_ = fs.Parse(args)

	timeout := 2 * time.Minute
	if backfill {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	res, err := collector.Sync(ctx, collector.SyncOptions{
		ConfigPath: *cfgPath,
		StateDir:   *stateDir,
		Harness:    *harness,
		Backfill:   backfill,
		DryRun:     *dryRun,
		BatchSize:  *batchSize,
	})
	if !*quiet {
		for _, w := range res.Warnings {
			fmt.Fprintf(os.Stderr, "warning: %s\n", w)
		}
	}
	if err != nil {
		if !*quiet {
			fmt.Fprintf(os.Stderr, "%s failed: %v\n", name, err)
		}
		os.Exit(1)
	}
	if !*quiet {
		if *dryRun {
			fmt.Printf("dry-run: scanned %d file(s), found %d step event(s)\n", res.FilesScanned, res.EventsFound)
		} else {
			fmt.Printf("%s complete: scanned %d file(s), uploaded %d event(s)\n", name, res.FilesScanned, res.EventsUploaded)
			for h, n := range res.ByHarness {
				fmt.Printf("  - %s: %d event(s)\n", h, n)
			}
		}
	}
}

func runTest(args []string) {
	fs := flag.NewFlagSet("test", flag.ExitOnError)
	cfgPath := fs.String("config", "", "path to config.json")
	harness := fs.String("harness", "", "optional harness key override to test")
	_ = fs.Parse(args)

	cfg, warnings, err := collector.LoadConfig(*cfgPath)
	for _, w := range warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		os.Exit(1)
	}
	if strings.TrimSpace(*harness) != "" {
		k, err := cfg.ResolveAPIKeyForHarness(*harness)
		if err != nil {
			fmt.Fprintf(os.Stderr, "key error: %v\n", err)
			os.Exit(1)
		}
		cfg.APIKey = k
	}
	client, err := collector.NewClient(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "client error: %v\n", err)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ping, err := client.Ping(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "connection failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("OK: authenticated to %s as token %q (host_id=%q, harness=%q, send_project_name=%v)\n",
		cfg.ServerURL, ping.TokenName, cfg.HostID, cfg.Harness, cfg.SendProjectName)
}

func runInit(args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	cfgPath := fs.String("config", "", "path to write config.json (default XDG config path)")
	serverURL := fs.String("url", "", "central token-ledger server URL (https://...)")
	apiKey := fs.String("api-key", "", "write-only bearer API token")
	apiKeyFile := fs.String("api-key-file", "", "path to secret file containing the API token (e.g. sops-nix/agenix)")
	hostID := fs.String("host-id", "", "host identifier (defaults to system hostname)")
	harness := fs.String("harness", "all", "default harness scope (all, agy, agy-cli, agy-desktop, agy-ide, codex-cli)")
	caCert := fs.String("ca-cert", "", "optional custom CA certificate PEM file")
	sendProject := fs.Bool("send-project-name", true, "include repo folder basename (never full paths)")
	allowHTTP := fs.Bool("allow-insecure-http", false, "allow plain http:// (local dev only)")
	_ = fs.Parse(args)

	rawURL := strings.TrimRight(strings.TrimSpace(*serverURL), "/")
	if rawURL == "" {
		fmt.Fprintln(os.Stderr, "error: --url is required (e.g. --url https://usage.example.com)")
		os.Exit(2)
	}
	parsedURL, err := url.Parse(rawURL)
	if err != nil || (parsedURL.Scheme != "https" && parsedURL.Scheme != "http") || parsedURL.Host == "" {
		fmt.Fprintf(os.Stderr, "error: invalid --url %q\n", rawURL)
		os.Exit(2)
	}
	if parsedURL.Scheme == "http" && !*allowHTTP {
		fmt.Fprintln(os.Stderr, "error: refusing plain http:// server URL; use https:// or pass --allow-insecure-http for local dev")
		os.Exit(2)
	}
	if strings.TrimSpace(*apiKey) == "" && strings.TrimSpace(*apiKeyFile) == "" {
		fmt.Fprintln(os.Stderr, "error: either --api-key or --api-key-file is required")
		os.Exit(2)
	}

	h := strings.TrimSpace(*hostID)
	if h == "" {
		h, _ = os.Hostname()
	}
	cfg := collector.Config{
		ServerURL:         rawURL,
		APIKey:            strings.TrimSpace(*apiKey),
		APIKeyFile:        strings.TrimSpace(*apiKeyFile),
		HostID:            h,
		Harness:           collector.NormalizeHarness(*harness),
		SendProjectName:   *sendProject,
		CACertFile:        strings.TrimSpace(*caCert),
		AllowInsecureHTTP: *allowHTTP,
	}
	dest := *cfgPath
	if dest == "" {
		var err error
		dest, err = collector.DefaultConfigPath()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
	}
	if err := collector.SaveConfig(dest, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "error saving config: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Saved config (0600) to %s\n", dest)
	fmt.Println("Next steps:")
	fmt.Println("  1. token-ledger-collector test")
	fmt.Println("  2. token-ledger-collector backfill")
}

func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	cfgPath := fs.String("config", "", "path to config.json")
	stateDir := fs.String("state-dir", "", "path to state directory")
	_ = fs.Parse(args)

	if *cfgPath == "" {
		p, _ := collector.DefaultConfigPath()
		*cfgPath = p
	}
	if *stateDir == "" {
		d, _ := collector.DefaultStateDir()
		*stateDir = d
	}
	st, err := collector.LoadState(*stateDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "state error: %v\n", err)
		os.Exit(1)
	}
	fmtTime := func(unix int64) string {
		if unix <= 0 {
			return "never"
		}
		return time.Unix(unix, 0).UTC().Format(time.RFC3339)
	}
	fmt.Printf("Config path:              %s\n", *cfgPath)
	fmt.Printf("State dir:                %s\n", *stateDir)
	fmt.Printf("agy sessions tracked:     %d (overall last sync UTC: %s)\n", len(st.SessionStepMax), fmtTime(st.LastSyncUnix))
	for _, h := range collector.AllAgyHarnesses() {
		fmt.Printf("  - %-14s UTC:   %s\n", h, fmtTime(st.AgyProductLastSync[h]))
	}
	fmt.Printf("Codex last sync (UTC):    %s (%d rollouts)\n", fmtTime(st.CodexLastSyncUnix), len(st.CodexFiles))
}

func runSetup(args []string) {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	uninst := fs.Bool("uninstall", false, "open wizard on the Uninstall tab")
	noBrowser := fs.Bool("no-browser", false, "do not automatically open the setup URL in a browser")
	addr := fs.String("addr", "127.0.0.1:0", "localhost bind address for the setup wizard")
	_ = fs.Parse(args)

	mode := "install"
	if *uninst {
		mode = "uninstall"
	}
	err := installer.RunWizard(context.Background(), installer.WizardOptions{
		InstallerOptions: installer.Options{
			Version:  version,
			PluginFS: plugins.AgyUsageTrackerFS(),
		},
		InitialMode: mode,
		ListenAddr:  *addr,
		OpenBrowser: !*noBrowser,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "setup failed: %v\n", err)
		os.Exit(1)
	}
}

func runInstallPlugin(args []string) {
	fs := flag.NewFlagSet("install-plugin", flag.ExitOnError)
	dest := fs.String("dest", "", "destination plugin directory (defaults to ~/.gemini/config/plugins/agy-usage-tracker)")
	_ = fs.Parse(args)

	target := strings.TrimSpace(*dest)
	if target == "" {
		paths, err := installer.DefaultPaths()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error resolving default plugin path: %v\n", err)
			os.Exit(1)
		}
		target = paths.PluginDir
	}

	written, err := installer.InstallPluginFiles(plugins.AgyUsageTrackerFS(), target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "install-plugin failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Installed %d agy-usage-tracker file(s) to %s:\n", len(written), target)
	for _, f := range written {
		fmt.Printf("  - %s\n", f)
	}
	fmt.Println("Restart Antigravity (or run `agy plugin list`) to verify the plugin is active.")
}

func runUninstall(args []string) {
	fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
	yes := fs.Bool("yes", false, "skip confirmation prompt")
	purge := fs.Bool("purge", false, "also delete config.json and sync state")
	_ = fs.Parse(args)

	if !*yes {
		fmt.Print("Remove agy-usage-tracker plugin, collector binary, and PATH registration? [y/N]: ")
		reader := bufio.NewReader(os.Stdin)
		line, _ := reader.ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans != "y" && ans != "yes" {
			fmt.Println("Uninstall canceled.")
			return
		}
	}

	opts := installer.Options{Version: version}
	res, err := installer.RunUninstall(opts, installer.UninstallRequest{PurgeConfig: *purge})
	if err != nil {
		fmt.Fprintf(os.Stderr, "uninstall failed: %v\n", err)
		os.Exit(1)
	}
	for _, s := range res.Steps {
		fmt.Printf("[%s] %s: %s\n", strings.ToUpper(s.Status), s.Name, s.Detail)
	}
	if res.PendingSelfDelete {
		if err := installer.ScheduleSelfDeleteForOptions(opts); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not schedule binary removal: %v\n", err)
		}
	}
}
