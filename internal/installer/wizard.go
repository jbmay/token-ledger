package installer

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web/index.html web/styles.css web/app.js
var wizardWebFS embed.FS

// WizardOptions configures the local browser-based setup/uninstall server.
type WizardOptions struct {
	InstallerOptions Options
	InitialMode      string // "install" or "uninstall"
	ListenAddr       string // defaults to "127.0.0.1:0"
	OpenBrowser      bool
}

const setupCookieName = "tl_setup"

// NewWizardHandler constructs the localhost HTTP handler for the installer UI and API.
func NewWizardHandler(opts WizardOptions, token string, shutdownFn func(selfDelete bool)) http.Handler {
	mode := "install"
	if strings.EqualFold(strings.TrimSpace(opts.InitialMode), "uninstall") {
		mode = "uninstall"
	}

	readAsset := func(name string) []byte {
		b, err := wizardWebFS.ReadFile(name)
		if err != nil {
			panic(err)
		}
		return b
	}
	indexHTML := readAsset("web/index.html")
	stylesCSS := readAsset("web/styles.css")
	appJS := readAsset("web/app.js")

	validToken := func(cand string) bool {
		if token == "" || cand == "" {
			return false
		}
		return subtle.ConstantTimeCompare([]byte(cand), []byte(token)) == 1
	}

	hasValidCookie := func(r *http.Request) bool {
		c, err := r.Cookie(setupCookieName)
		if err != nil {
			return false
		}
		return validToken(c.Value)
	}

	setSecurityHeaders := func(w http.ResponseWriter) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
	}

	writeWizardJSON := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w)
		switch r.URL.Path {
		case "/":
			if r.Method != http.MethodGet {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			qTok := r.URL.Query().Get("token")
			if qTok != "" {
				if !validToken(qTok) {
					http.Error(w, "forbidden: invalid installer token", http.StatusForbidden)
					return
				}
				http.SetCookie(w, &http.Cookie{
					Name:     setupCookieName,
					Value:    token,
					Path:     "/",
					HttpOnly: true,
					SameSite: http.SameSiteStrictMode,
				})
				http.Redirect(w, r, "/", http.StatusFound)
				return
			}
			if !hasValidCookie(r) {
				http.Error(w, "forbidden: open the full installer URL with ?token=... printed in the terminal", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(indexHTML)

		case "/styles.css":
			if r.Method != http.MethodGet {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			_, _ = w.Write(stylesCSS)

		case "/app.js":
			if r.Method != http.MethodGet {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			_, _ = w.Write(appJS)

		default:
			http.NotFound(w, r)
		}
	})

	requireAPI := func(method string, next func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			setSecurityHeaders(w)
			if r.Method != method {
				writeWizardJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
				return
			}
			if !hasValidCookie(r) {
				writeWizardJSON(w, http.StatusForbidden, map[string]string{"error": "missing or invalid setup session cookie"})
				return
			}
			if method == http.MethodPost && r.Header.Get("X-Requested-With") != "fetch" {
				writeWizardJSON(w, http.StatusForbidden, map[string]string{"error": "missing CSRF header"})
				return
			}
			next(w, r)
		}
	}

	mux.HandleFunc("/api/status", requireAPI(http.MethodGet, func(w http.ResponseWriter, r *http.Request) {
		st := InspectStatus(opts.InstallerOptions)
		writeWizardJSON(w, http.StatusOK, struct {
			Status
			InitialMode string `json:"initial_mode"`
		}{
			Status:      st,
			InitialMode: mode,
		})
	}))

	decodeBody := func(r *http.Request, dst any) error {
		body, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
		if err != nil {
			return err
		}
		if len(strings.TrimSpace(string(body))) == 0 {
			return nil
		}
		return json.Unmarshal(body, dst)
	}

	mux.HandleFunc("/api/test", requireAPI(http.MethodPost, func(w http.ResponseWriter, r *http.Request) {
		var req InstallRequest
		if err := decodeBody(r, &req); err != nil {
			writeWizardJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request payload"})
			return
		}
		testCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		tokName, cfg, err := TestConnection(testCtx, opts.InstallerOptions, req)
		if err != nil {
			writeWizardJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeWizardJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"token_name": tokName,
			"server_url": cfg.ServerURL,
		})
	}))

	mux.HandleFunc("/api/install", requireAPI(http.MethodPost, func(w http.ResponseWriter, r *http.Request) {
		var req InstallRequest
		if err := decodeBody(r, &req); err != nil {
			writeWizardJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request payload"})
			return
		}
		instCtx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		defer cancel()
		res, err := RunInstall(instCtx, opts.InstallerOptions, req)
		if err != nil {
			writeWizardJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeWizardJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("/api/uninstall", requireAPI(http.MethodPost, func(w http.ResponseWriter, r *http.Request) {
		var req UninstallRequest
		if err := decodeBody(r, &req); err != nil {
			writeWizardJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request payload"})
			return
		}
		res, err := RunUninstall(opts.InstallerOptions, req)
		if err != nil {
			writeWizardJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeWizardJSON(w, http.StatusOK, res)
		if res.PendingSelfDelete && shutdownFn != nil {
			go func() {
				time.Sleep(1200 * time.Millisecond)
				shutdownFn(true)
			}()
		}
	}))

	mux.HandleFunc("/api/shutdown", requireAPI(http.MethodPost, func(w http.ResponseWriter, r *http.Request) {
		writeWizardJSON(w, http.StatusOK, map[string]any{"ok": true})
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		if shutdownFn != nil {
			go func() {
				time.Sleep(150 * time.Millisecond)
				shutdownFn(false)
			}()
		}
	}))

	return mux
}

func randomSetupToken() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// RunWizard starts a localhost setup wizard, opens the user's browser, and blocks until completion or cancellation.
func RunWizard(ctx context.Context, opts WizardOptions) error {
	normOpts, err := normalizeOptions(opts.InstallerOptions)
	if err != nil {
		return err
	}
	opts.InstallerOptions = normOpts

	token, err := randomSetupToken()
	if err != nil {
		return fmt.Errorf("generate setup token: %w", err)
	}

	addr := strings.TrimSpace(opts.ListenAddr)
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	defer func() { _ = ln.Close() }()

	setupURL := fmt.Sprintf("http://%s/?token=%s", ln.Addr().String(), token)
	fmt.Println("Token Ledger Setup Wizard is running:")
	fmt.Printf("  %s\n\n", setupURL)
	fmt.Println("Complete installation in your browser window (press Ctrl+C here to cancel).")

	var (
		shutdownOnce sync.Once
		shutdownCh   = make(chan bool, 1)
	)
	triggerShutdown := func(selfDelete bool) {
		shutdownOnce.Do(func() {
			shutdownCh <- selfDelete
		})
	}

	srv := &http.Server{
		Handler:           NewWizardHandler(opts, token, triggerShutdown),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	if opts.OpenBrowser {
		if err := OpenBrowser(setupURL); err != nil {
			fmt.Fprintf(os.Stderr, "note: could not auto-open browser (%v); open the URL above manually.\n", err)
		}
	}

	sigCtx, stopSig := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSig()

	idleTimer := time.NewTimer(30 * time.Minute)
	defer idleTimer.Stop()

	selfDelete := false
	select {
	case err := <-errCh:
		if err != nil {
			return err
		}
	case sd := <-shutdownCh:
		selfDelete = sd
	case <-sigCtx.Done():
	case <-idleTimer.C:
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)

	if selfDelete {
		return normOpts.ScheduleSelfDelete(normOpts.Paths.BinaryPath, normOpts.Paths.InstallDir)
	}
	return nil
}

// ScheduleSelfDeleteForOptions invokes the resolved self-delete hook for opts.
func ScheduleSelfDeleteForOptions(opts Options) error {
	normOpts, err := normalizeOptions(opts)
	if err != nil {
		return err
	}
	return normOpts.ScheduleSelfDelete(normOpts.Paths.BinaryPath, normOpts.Paths.InstallDir)
}
