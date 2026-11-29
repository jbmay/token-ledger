package installer

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jbmay/token-ledger/internal/collector"
	"github.com/jbmay/token-ledger/internal/protocol"
	"github.com/jbmay/token-ledger/plugins"
)

func TestUpdatePathListAndContains(t *testing.T) {
	winDir := `C:\Users\alice\AppData\Local\Programs\token-ledger`

	// Adds to empty PATH.
	got, changed := UpdatePathList("", winDir, ';', true, true)
	if !changed || got != winDir {
		t.Fatalf("empty add got (%q, %v)", got, changed)
	}

	// Deduplicates case-insensitively and ignores trailing slash.
	existing := `%SystemRoot%\system32;c:\users\alice\appdata\local\programs\token-ledger\`
	got, changed = UpdatePathList(existing, winDir, ';', true, true)
	if changed || got != existing {
		t.Fatalf("expected no-op duplicate check, got (%q, %v)", got, changed)
	}
	if !PathContainsDir(existing, winDir, true) {
		t.Fatal("expected PathContainsDir case-insensitive match")
	}

	// Prepends when missing.
	got, changed = UpdatePathList(`C:\Windows\System32;D:\Tools`, winDir, ';', true, true)
	if !changed || !strings.HasPrefix(got, winDir+";") {
		t.Fatalf("expected prepended dir, got %q (changed=%v)", got, changed)
	}

	// Removes matching entries cleanly.
	removed, rChanged := UpdatePathList(got, winDir, ';', true, false)
	if !rChanged || removed != `C:\Windows\System32;D:\Tools` {
		t.Fatalf("expected clean removal, got (%q, %v)", removed, rChanged)
	}

	// Removes when not present -> no-op.
	removed2, rChanged2 := UpdatePathList(`C:\Windows\System32`, winDir, ';', true, false)
	if rChanged2 || removed2 != `C:\Windows\System32` {
		t.Fatalf("expected no-op removal, got (%q, %v)", removed2, rChanged2)
	}
}

func TestInstallPluginFilesAndCopyBinary(t *testing.T) {
	tmp := t.TempDir()
	pluginDest := filepath.Join(tmp, "plugins", "agy-usage-tracker")

	files, err := InstallPluginFiles(plugins.AgyUsageTrackerFS(), pluginDest)
	if err != nil {
		t.Fatalf("InstallPluginFiles: %v", err)
	}
	wantFiles := []string{"README.md", "assets/logo.svg", "hooks.json", "plugin.json"}
	if len(files) != len(wantFiles) {
		t.Fatalf("expected %v, got %v", wantFiles, files)
	}
	for _, rel := range wantFiles {
		b, err := os.ReadFile(filepath.Join(pluginDest, filepath.FromSlash(rel)))
		if err != nil || len(b) == 0 {
			t.Fatalf("missing extracted %s: %v", rel, err)
		}
	}
	// Ensure fs.ReadFile matches original embedded data.
	hookBytes, err := fs.ReadFile(plugins.AgyUsageTrackerFS(), "hooks.json")
	if err != nil || !strings.Contains(string(hookBytes), "token-ledger-collector hook --harness agy") {
		t.Fatalf("unexpected embedded hooks.json: %v %s", err, string(hookBytes))
	}

	// CopyBinary: fresh copy -> overwrite upgrade -> identical self-copy skip.
	src1 := filepath.Join(tmp, "setup-v1.exe")
	src2 := filepath.Join(tmp, "setup-v2.exe")
	dest := filepath.Join(tmp, "installed", "token-ledger-collector.exe")
	if err := os.WriteFile(src1, []byte("binary-v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src2, []byte("binary-v2"), 0o755); err != nil {
		t.Fatal(err)
	}

	copied, err := CopyBinary(src1, dest)
	if err != nil || !copied {
		t.Fatalf("expected first CopyBinary=true, got (%v, %v)", copied, err)
	}
	copied, err = CopyBinary(src2, dest)
	if err != nil || !copied {
		t.Fatalf("expected upgrade CopyBinary=true, got (%v, %v)", copied, err)
	}
	raw, _ := os.ReadFile(dest)
	if string(raw) != "binary-v2" {
		t.Fatalf("expected upgraded bytes, got %q", string(raw))
	}
	copied, err = CopyBinary(dest, dest)
	if err != nil || copied {
		t.Fatalf("expected same-file CopyBinary=false, got (%v, %v)", copied, err)
	}
}

func mockIngestServer(t *testing.T, uploaded *[]protocol.UsageEvent) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tl_live_testsecret" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/collector/ping":
			_ = json.NewEncoder(w).Encode(protocol.PingResponse{
				OK:        true,
				TokenName: "win-workstation",
			})
		case "/api/v1/usage/batch":
			var req protocol.BatchRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, `{"error":"bad json"}`, http.StatusBadRequest)
				return
			}
			if uploaded != nil {
				*uploaded = append(*uploaded, req.Events...)
			}
			_ = json.NewEncoder(w).Encode(protocol.BatchResponse{Accepted: len(req.Events), Upserted: len(req.Events)})
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestRunInstallAndUninstallEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	fakeHome := filepath.Join(tmp, "home")
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("ANTIGRAVITY_GEMINI_DIR", filepath.Join(fakeHome, ".gemini"))

	// Seed a tiny agy-desktop transcript so backfill finds real numeric usage.
	desktopConv := filepath.Join(fakeHome, ".gemini", "antigravity", "brain", "conv-win-1", ".system_generated", "logs")
	if err := os.MkdirAll(desktopConv, 0o755); err != nil {
		t.Fatal(err)
	}
	transcriptLine := `{"step_index":0,"type":"PLANNER_RESPONSE","created_at":"2026-11-28T10:00:00Z","model":"gemini-4-neon-xhigh","input_tokens":1200,"output_tokens":300}` + "\n"
	if err := os.WriteFile(filepath.Join(desktopConv, "transcript.jsonl"), []byte(transcriptLine), 0o600); err != nil {
		t.Fatal(err)
	}

	var uploaded []protocol.UsageEvent
	srv := mockIngestServer(t, &uploaded)
	defer srv.Close()

	srcExe := filepath.Join(tmp, "download", "token-ledger-setup-windows-amd64.exe")
	if err := os.MkdirAll(filepath.Dir(srcExe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcExe, []byte("fake-pe-exe"), 0o755); err != nil {
		t.Fatal(err)
	}

	inPath := false
	registeredUninstall := false
	paths := Paths{
		InstallDir: filepath.Join(tmp, "Programs", "token-ledger"),
		BinaryPath: filepath.Join(tmp, "Programs", "token-ledger", "token-ledger-collector.exe"),
		PluginDir:  filepath.Join(fakeHome, ".gemini", "config", "plugins", "agy-usage-tracker"),
		ConfigPath: filepath.Join(tmp, "appdata", "token-ledger", "config.json"),
		StateDir:   filepath.Join(tmp, "localappdata", "token-ledger", "state"),
	}
	opts := Options{
		Version:        "0.2.0",
		ExecutablePath: srcExe,
		Paths:          paths,
		PluginFS:       plugins.AgyUsageTrackerFS(),
		IsInPath:       func(dir string) bool { return inPath },
		AddToPath: func(dir string) (bool, error) {
			if inPath {
				return false, nil
			}
			inPath = true
			return true, nil
		},
		RemoveFromPath: func(dir string) (bool, error) {
			if !inPath {
				return false, nil
			}
			inPath = false
			return true, nil
		},
		RegisterUninstall: func(version, installDir, binaryPath string) error {
			registeredUninstall = true
			return nil
		},
		UnregisterUninstall: func() error {
			registeredUninstall = false
			return nil
		},
	}

	doTrue := true
	res, err := RunInstall(context.Background(), opts, InstallRequest{
		ServerURL:         srv.URL,
		APIKey:            "tl_live_testsecret",
		HostID:            "win-laptop",
		Harness:           "agy",
		SendProjectName:   &doTrue,
		AllowInsecureHTTP: true,
		RunBackfill:       &doTrue,
	})
	if err != nil {
		t.Fatalf("RunInstall: %v", err)
	}
	if !res.OK || res.TokenName != "win-workstation" {
		t.Fatalf("unexpected install result: %+v", res)
	}
	if !inPath || !registeredUninstall {
		t.Fatalf("expected PATH & uninstall registration: inPath=%v reg=%v", inPath, registeredUninstall)
	}
	if len(uploaded) != 1 || uploaded[0].Harness != collector.HarnessAgyDesktop || uploaded[0].InputTokens != 1200 {
		t.Fatalf("expected 1 backfilled agy-desktop event, got %+v", uploaded)
	}

	st := InspectStatus(opts)
	if !st.BinaryInstalled || !st.PluginInstalled || !st.ConfigExists || st.ExistingConfig == nil || !st.ExistingConfig.HasAPIKey {
		t.Fatalf("unexpected InspectStatus after install: %+v", st)
	}

	// Uninstall keeping config first.
	ures, err := RunUninstall(opts, UninstallRequest{PurgeConfig: false})
	if err != nil || !ures.OK || ures.PendingSelfDelete {
		t.Fatalf("RunUninstall keep config failed: %+v err=%v", ures, err)
	}
	if _, err := os.Stat(paths.PluginDir); !os.IsNotExist(err) {
		t.Fatalf("expected plugin dir deleted, got err=%v", err)
	}
	if _, err := os.Stat(paths.BinaryPath); !os.IsNotExist(err) {
		t.Fatalf("expected binary deleted, got err=%v", err)
	}
	if _, err := os.Stat(paths.ConfigPath); err != nil {
		t.Fatalf("expected config preserved when PurgeConfig=false, got err=%v", err)
	}
	if inPath || registeredUninstall {
		t.Fatalf("expected PATH and registry cleaned up: inPath=%v reg=%v", inPath, registeredUninstall)
	}

	// Reinstall running FROM paths.BinaryPath and keep existing API key, then purge uninstall.
	opts2 := opts
	if _, err := CopyBinary(srcExe, paths.BinaryPath); err != nil {
		t.Fatal(err)
	}
	opts2.ExecutablePath = paths.BinaryPath
	if _, err := RunInstall(context.Background(), opts2, InstallRequest{
		ServerURL:         srv.URL,
		KeepExistingKey:   true,
		HostID:            "win-laptop",
		Harness:           "agy",
		AllowInsecureHTTP: true,
		RunBackfill:       &doTrue,
	}); err != nil {
		t.Fatalf("reinstall with KeepExistingKey failed: %v", err)
	}

	selfScheduled := false
	opts2.ScheduleSelfDelete = func(binaryPath, installDir string) error {
		selfScheduled = true
		return nil
	}
	ures2, err := RunUninstall(opts2, UninstallRequest{PurgeConfig: true})
	if err != nil || !ures2.OK || !ures2.PendingSelfDelete {
		t.Fatalf("expected PendingSelfDelete when running from installed path, got %+v err=%v", ures2, err)
	}
	if _, err := os.Stat(paths.ConfigPath); !os.IsNotExist(err) {
		t.Fatalf("expected config deleted when PurgeConfig=true, got err=%v", err)
	}
	if err := ScheduleSelfDeleteForOptions(opts2); err != nil || !selfScheduled {
		t.Fatalf("expected ScheduleSelfDeleteForOptions call, err=%v scheduled=%v", err, selfScheduled)
	}
}

func TestWizardSecurityAndHTTPFlow(t *testing.T) {
	tmp := t.TempDir()
	fakeHome := filepath.Join(tmp, "home")
	t.Setenv("HOME", fakeHome)
	t.Setenv("ANTIGRAVITY_GEMINI_DIR", filepath.Join(fakeHome, ".gemini"))

	srvMock := mockIngestServer(t, nil)
	defer srvMock.Close()

	srcExe := filepath.Join(tmp, "setup.exe")
	if err := os.WriteFile(srcExe, []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}

	paths := Paths{
		InstallDir: filepath.Join(tmp, "bin"),
		BinaryPath: filepath.Join(tmp, "bin", "token-ledger-collector.exe"),
		PluginDir:  filepath.Join(fakeHome, ".gemini", "config", "plugins", "agy-usage-tracker"),
		ConfigPath: filepath.Join(tmp, "cfg", "config.json"),
		StateDir:   filepath.Join(tmp, "state"),
	}
	inPath := false
	h := NewWizardHandler(WizardOptions{
		InstallerOptions: Options{
			Version:             "0.3.0",
			ExecutablePath:      srcExe,
			Paths:               paths,
			PluginFS:            plugins.AgyUsageTrackerFS(),
			IsInPath:            func(string) bool { return inPath },
			AddToPath:           func(string) (bool, error) { inPath = true; return true, nil },
			RemoveFromPath:      func(string) (bool, error) { inPath = false; return true, nil },
			RegisterUninstall:   func(string, string, string) error { return nil },
			UnregisterUninstall: func() error { return nil },
		},
		InitialMode: "install",
	}, "secret-tok", nil)

	// 1. Unauthenticated root and /api/status must fail with 403.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without token, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on /api/status without cookie, got %d", rec.Code)
	}

	// 2. Opening with ?token=... sets HttpOnly Strict cookie and redirects to /.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?token=secret-tok", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302 on valid ?token, got %d", rec.Code)
	}
	var sessCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == setupCookieName {
			sessCookie = c
		}
	}
	if sessCookie == nil || !sessCookie.HttpOnly || sessCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected strict HttpOnly setup cookie, got %+v", sessCookie)
	}

	// 3. Root HTML + /api/status succeed with cookie.
	rec = httptest.NewRecorder()
	reqRoot := httptest.NewRequest(http.MethodGet, "/", nil)
	reqRoot.AddCookie(sessCookie)
	h.ServeHTTP(rec, reqRoot)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Token Ledger Setup") {
		t.Fatalf("expected wizard HTML, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	reqStat := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	reqStat.AddCookie(sessCookie)
	h.ServeHTTP(rec, reqStat)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "0.3.0") {
		t.Fatalf("expected status JSON, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. POST without X-Requested-With header is rejected (CSRF guard).
	payload := `{"server_url":"` + srvMock.URL + `","api_key":"tl_live_testsecret","allow_insecure_http":true}`
	rec = httptest.NewRecorder()
	reqNoCSRF := httptest.NewRequest(http.MethodPost, "/api/test", strings.NewReader(payload))
	reqNoCSRF.AddCookie(sessCookie)
	h.ServeHTTP(rec, reqNoCSRF)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing X-Requested-With, got %d", rec.Code)
	}

	// 5. POST /api/test succeeds with CSRF header.
	rec = httptest.NewRecorder()
	reqTest := httptest.NewRequest(http.MethodPost, "/api/test", strings.NewReader(payload))
	reqTest.AddCookie(sessCookie)
	reqTest.Header.Set("X-Requested-With", "fetch")
	h.ServeHTTP(rec, reqTest)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "win-workstation") {
		t.Fatalf("expected /api/test success, got %d %s", rec.Code, rec.Body.String())
	}

	// 6. POST /api/install succeeds and installs binary, plugin, and config.
	rec = httptest.NewRecorder()
	reqInst := httptest.NewRequest(http.MethodPost, "/api/install", bytes.NewBufferString(payload))
	reqInst.AddCookie(sessCookie)
	reqInst.Header.Set("X-Requested-With", "fetch")
	h.ServeHTTP(rec, reqInst)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("expected /api/install success, got %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(paths.PluginDir, "hooks.json")); err != nil {
		t.Fatalf("expected plugin hooks.json installed: %v", err)
	}

	// 7. POST /api/uninstall removes installed artifacts.
	rec = httptest.NewRecorder()
	reqUn := httptest.NewRequest(http.MethodPost, "/api/uninstall", strings.NewReader(`{"purge_config":true}`))
	reqUn.AddCookie(sessCookie)
	reqUn.Header.Set("X-Requested-With", "fetch")
	h.ServeHTTP(rec, reqUn)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("expected /api/uninstall success, got %d %s", rec.Code, rec.Body.String())
	}
}
