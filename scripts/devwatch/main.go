// Command devwatch runs token-ledger-server in development mode, watching Go
// source files for changes and rebuilding/restarting the server automatically.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	tmpDir, err := os.MkdirTemp("", "token-ledger-dev-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "[dev-watch] create temp dir: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	var (
		seq        int
		currentCmd *exec.Cmd
		currentBin string
	)

	stopCurrent := func() {
		if currentCmd != nil {
			stopServer(currentCmd)
			currentCmd = nil
		}
		if currentBin != "" {
			_ = os.Remove(currentBin)
			currentBin = ""
		}
	}
	defer stopCurrent()

	rebuildAndRestart := func() bool {
		seq++
		ext := ""
		if runtime.GOOS == "windows" {
			ext = ".exe"
		}
		nextBin := filepath.Join(tmpDir, fmt.Sprintf("token-ledger-server-%d%s", seq, ext))
		start := time.Now()
		if err := buildServer(ctx, nextBin); err != nil {
			_ = os.Remove(nextBin)
			if currentCmd != nil {
				fmt.Fprintf(os.Stderr, "[dev-watch] build failed (%v); keeping previous server running\n", err)
			} else {
				fmt.Fprintf(os.Stderr, "[dev-watch] initial build failed (%v); waiting for file changes...\n", err)
			}
			return false
		}
		stopCurrent()
		cmd, err := startServer(nextBin)
		if err != nil {
			_ = os.Remove(nextBin)
			fmt.Fprintf(os.Stderr, "[dev-watch] start server failed: %v\n", err)
			return false
		}
		currentCmd = cmd
		currentBin = nextBin
		fmt.Fprintf(os.Stderr, "[dev-watch] server running (built in %s)\n", time.Since(start).Round(time.Millisecond))
		return true
	}

	_ = rebuildAndRestart()

	lastDigest := goSourceDigest()
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			fmt.Fprintln(os.Stderr, "[dev-watch] shutting down")
			return
		case <-ticker.C:
			digest := goSourceDigest()
			if digest == lastDigest {
				continue
			}
			// Short settle window so multi-file saves trigger one rebuild.
			select {
			case <-ctx.Done():
				return
			case <-time.After(150 * time.Millisecond):
			}
			lastDigest = goSourceDigest()
			fmt.Fprintln(os.Stderr, "[dev-watch] Go source change detected; rebuilding server...")
			_ = rebuildAndRestart()
		}
	}
}

func buildServer(ctx context.Context, outPath string) error {
	cmd := exec.CommandContext(ctx, "go", "build", "-o", outPath, "./cmd/token-ledger-server")
	cmd.Env = withEnvDefault(os.Environ(), "CGO_ENABLED", "0")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func startServer(binPath string) (*exec.Cmd, error) {
	cmd := exec.Command(binPath)
	cmd.Env = withEnvDefault(os.Environ(), "DEV_STATIC_DIR", "./internal/web/static")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

func stopServer(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	if runtime.GOOS == "windows" {
		_ = cmd.Process.Kill()
	} else {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
}

func goSourceDigest() string {
	h := sha256.New()
	for _, root := range []string{"cmd", "internal"} {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			info, statErr := d.Info()
			if statErr != nil {
				return nil
			}
			_, _ = fmt.Fprintf(h, "%s:%d:%d\n", path, info.ModTime().UnixNano(), info.Size())
			return nil
		})
	}
	for _, rootFile := range []string{"go.mod", "go.sum"} {
		if info, err := os.Stat(rootFile); err == nil {
			_, _ = fmt.Fprintf(h, "%s:%d:%d\n", rootFile, info.ModTime().UnixNano(), info.Size())
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func withEnvDefault(env []string, key, value string) []string {
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) && len(entry) > len(prefix) {
			return env
		}
	}
	return append(append([]string(nil), env...), prefix+value)
}

var _ = strconv.Itoa
