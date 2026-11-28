// Package server implements the HTTP API, authentication middleware, and
// embedded Web UI server for token-ledger.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jbmay/token-ledger/internal/auth"
	"github.com/jbmay/token-ledger/internal/store"
	"github.com/jbmay/token-ledger/internal/web"
)

type ctxKey int

const (
	ctxKeySession ctxKey = iota
	ctxKeyAPIToken
)

// Server serves the ingest API, dashboard API, auth endpoints, and embedded SPA.
type Server struct {
	store              *store.Store
	auth               *auth.Manager
	mux                *http.ServeMux
	ingestLimit        *tokenBucketLimiter
	catalogHTTPClient  *http.Client
	catalogURLOverride map[string]string
	devReloader        *devReloader
}

// New wires all HTTP routes and middleware.
func New(st *store.Store, authMgr *auth.Manager) *Server {
	return NewWithOptions(st, authMgr, Options{})
}

// NewWithOptions wires all HTTP routes and middleware with optional dev hot reload support.
func NewWithOptions(st *store.Store, authMgr *auth.Manager, opts Options) *Server {
	s := &Server{
		store:             st,
		auth:              authMgr,
		mux:               http.NewServeMux(),
		ingestLimit:       newTokenBucketLimiter(600, 300), // 10 req/sec sustained, 300 burst per token (supports large initial backfills)
		catalogHTTPClient: &http.Client{Timeout: 20 * time.Second},
	}
	if strings.TrimSpace(opts.DevStaticDir) != "" {
		s.devReloader = newDevReloader(opts.DevStaticDir, opts.ShutdownCh)
	}
	s.registerRoutes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Apply strict baseline security headers on every response.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'")
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	// Health & readiness probes (unauthenticated for Kubernetes).
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)

	// Auth endpoints.
	s.mux.HandleFunc("GET /api/auth/status", s.handleAuthStatus)
	s.mux.HandleFunc("POST /api/auth/login", s.handlePasswordLogin)
	s.mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	s.mux.HandleFunc("GET /auth/oidc/login", s.handleOIDCLogin)
	s.mux.HandleFunc("GET /auth/oidc/callback", s.handleOIDCCallback)

	// Write-only Collector Ingest API (strict bearer API token auth).
	s.mux.Handle("GET /api/v1/collector/ping", s.requireIngestToken(http.HandlerFunc(s.handleCollectorPing)))
	s.mux.Handle("POST /api/v1/usage/batch", s.requireIngestToken(http.HandlerFunc(s.handleUsageBatch)))

	// Authenticated Dashboard & Admin API (UI session only — never ingest tokens).
	s.mux.Handle("GET /api/dashboard", s.requireUIAuth(http.HandlerFunc(s.handleDashboard)))
	s.mux.Handle("GET /api/export", s.requireUIAuth(http.HandlerFunc(s.handleExport)))

	s.mux.Handle("GET /api/pricing/profiles", s.requireUIAuth(http.HandlerFunc(s.handleListProfiles)))
	s.mux.Handle("POST /api/pricing/profiles", s.requireUIAuth(http.HandlerFunc(s.handleUpsertProfile)))
	s.mux.Handle("DELETE /api/pricing/profiles/{id}", s.requireUIAuth(http.HandlerFunc(s.handleDeleteProfile)))

	s.mux.Handle("GET /api/pricing/rates", s.requireUIAuth(http.HandlerFunc(s.handleListRates)))
	s.mux.Handle("POST /api/pricing/rates", s.requireUIAuth(http.HandlerFunc(s.handleUpsertRate)))
	s.mux.Handle("DELETE /api/pricing/rates/{id}", s.requireUIAuth(http.HandlerFunc(s.handleDeleteRate)))

	s.mux.Handle("GET /api/pricing/export", s.requireUIAuth(http.HandlerFunc(s.handleExportPricing)))
	s.mux.Handle("POST /api/pricing/import", s.requireUIAuth(http.HandlerFunc(s.handleImportPricing)))
	s.mux.Handle("GET /api/pricing/catalog/sources", s.requireUIAuth(http.HandlerFunc(s.handleListCatalogSources)))
	s.mux.Handle("POST /api/pricing/catalog/sync", s.requireUIAuth(http.HandlerFunc(s.handleSyncCatalog)))

	s.mux.Handle("GET /api/subscriptions", s.requireUIAuth(http.HandlerFunc(s.handleListSubscriptions)))
	s.mux.Handle("POST /api/subscriptions", s.requireUIAuth(http.HandlerFunc(s.handleUpsertSubscription)))
	s.mux.Handle("DELETE /api/subscriptions/{id}", s.requireUIAuth(http.HandlerFunc(s.handleDeleteSubscription)))

	s.mux.Handle("GET /api/tokens", s.requireUIAuth(http.HandlerFunc(s.handleListTokens)))
	s.mux.Handle("POST /api/tokens", s.requireUIAuth(http.HandlerFunc(s.handleCreateToken)))
	s.mux.Handle("POST /api/tokens/{id}/revoke", s.requireUIAuth(http.HandlerFunc(s.handleRevokeToken)))
	s.mux.Handle("DELETE /api/tokens/{id}", s.requireUIAuth(http.HandlerFunc(s.handleDeleteToken)))

	if s.devReloader != nil {
		s.mux.HandleFunc("GET /__dev/reload.js", s.devReloader.serveScript)
		s.mux.HandleFunc("GET /__dev/reload", s.devReloader.serveSSE)
		diskSrv := http.FileServer(http.Dir(s.devReloader.dir))
		s.mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeError(w, http.StatusNotFound, "not found")
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			if r.URL.Path == "/" || r.URL.Path == "/index.html" {
				s.devReloader.serveIndex(w, r)
				return
			}
			diskSrv.ServeHTTP(w, r)
		})
		return
	}

	// Embedded static Web UI.
	staticFS, err := fs.Sub(web.StaticFS, "static")
	if err != nil {
		panic(err)
	}
	fileSrv := http.FileServer(http.FS(staticFS))
	s.mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		fileSrv.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ready",
		"dialect": s.store.Dialect(),
	})
}

func (s *Server) requireIngestToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer := extractBearer(r.Header.Get("Authorization"))
		if bearer == "" {
			writeError(w, http.StatusUnauthorized, "missing bearer API token")
			return
		}
		tok, err := s.store.AuthenticateAPIToken(r.Context(), bearer)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusUnauthorized, "invalid or revoked API token")
				return
			}
			writeError(w, http.StatusInternalServerError, "authentication error")
			return
		}
		if !s.ingestLimit.allow(tok.ID) {
			writeError(w, http.StatusTooManyRequests, "ingest rate limit exceeded")
			return
		}
		ctx := context.WithValue(r.Context(), ctxKeyAPIToken, tok)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) requireUIAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reject ingest bearer tokens on dashboard/admin routes explicitly.
		if extractBearer(r.Header.Get("Authorization")) != "" {
			writeError(w, http.StatusForbidden, "ingest tokens cannot access dashboard endpoints")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if !isSameOriginMutation(r) {
				writeError(w, http.StatusForbidden, "cross-origin mutation rejected")
				return
			}
		}
		if s.auth.UIAuthDisabled() {
			next.ServeHTTP(w, r)
			return
		}
		cookie, err := r.Cookie(auth.SessionCookieName)
		if err != nil || strings.TrimSpace(cookie.Value) == "" {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		sess, err := s.store.LookupSession(r.Context(), cookie.Value)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "session expired or invalid")
			return
		}
		ctx := context.WithValue(r.Context(), ctxKeySession, sess)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func isSameOriginMutation(r *http.Request) bool {
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" {
		if sfs != "same-origin" && sfs != "none" {
			return false
		}
	}
	// Require custom header sent by fetch() clients or explicit same-origin header.
	if strings.EqualFold(r.Header.Get("X-Requested-With"), "fetch") {
		return true
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		host := strings.ToLower(strings.TrimSpace(r.Host))
		oLower := strings.ToLower(origin)
		if oLower == "http://"+host || oLower == "https://"+host {
			return true
		}
		return false
	}
	return false
}

func extractBearer(header string) string {
	h := strings.TrimSpace(header)
	if len(h) < 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(h[7:])
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	// Ensure no trailing junk after first JSON value.
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("unexpected trailing JSON content")
	}
	return nil
}

func clientIP(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if parts := strings.Split(xff, ","); len(parts) > 0 {
			return strings.TrimSpace(parts[0])
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// tokenBucketLimiter is a simple thread-safe per-key token bucket rate limiter.
type tokenBucketLimiter struct {
	mu      sync.Mutex
	ratePer float64 // tokens per second
	burst   float64
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newTokenBucketLimiter(perMinute float64, burst float64) *tokenBucketLimiter {
	return &tokenBucketLimiter{
		ratePer: perMinute / 60.0,
		burst:   burst,
		buckets: make(map[string]*bucket),
	}
}

func (l *tokenBucketLimiter) allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	if !ok {
		l.buckets[key] = &bucket{tokens: l.burst - 1, last: now}
		return true
	}
	elapsed := now.Sub(b.last).Seconds()
	b.last = now
	b.tokens += elapsed * l.ratePer
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens -= 1
	return true
}
