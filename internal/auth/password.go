// Package auth provides Argon2id password authentication, HttpOnly server-backed
// sessions, optional OIDC (Authorization Code + PKCE), and basic brute-force throttling.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	SessionCookieName = "tl_session"
	oidcStateCookie   = "tl_oidc_state"

	argonMemory  = 19 * 1024 // 19 MiB (OWASP baseline)
	argonTime    = 2
	argonThreads = 1
	argonKeyLen  = 32
)

// Config controls dashboard authentication behavior.
type Config struct {
	AdminUsername     string
	AdminPassword     string
	AdminPasswordHash string
	SessionTTL        time.Duration
	CookieSecureMode  string // "auto", "true", "false"
	DisableUIAuth     bool
	StateSecret       string // HMAC key for stateless OIDC state cookies (auto-generated if empty)
	OIDC              OIDCConfig
}

// OIDCConfig holds optional OpenID Connect settings.
type OIDCConfig struct {
	IssuerURL     string
	ClientID      string
	ClientSecret  string
	RedirectURL   string
	Scopes        []string
	AllowedEmails []string
	AllowedSubs   []string
	AllowAnyUser  bool
}

// Enabled reports whether OIDC has the minimum required configuration.
func (c OIDCConfig) Enabled() bool {
	return strings.TrimSpace(c.IssuerURL) != "" &&
		strings.TrimSpace(c.ClientID) != "" &&
		strings.TrimSpace(c.RedirectURL) != ""
}

// Manager verifies admin credentials, coordinates optional OIDC, and manages
// login rate limiting and cookies.
type Manager struct {
	cfg            Config
	passwordHash   string
	stateSecretKey []byte
	oidc           *OIDCProvider
	limiter        *loginLimiter
}

// NewManager initializes password hashing and optional OIDC discovery.
func NewManager(cfg Config, oidcProvider *OIDCProvider) (*Manager, error) {
	if strings.TrimSpace(cfg.AdminUsername) == "" {
		cfg.AdminUsername = "admin"
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 7 * 24 * time.Hour
	}
	if cfg.CookieSecureMode == "" {
		cfg.CookieSecureMode = "auto"
	}

	var pwHash string
	if strings.TrimSpace(cfg.AdminPasswordHash) != "" {
		if !isValidArgonHash(cfg.AdminPasswordHash) {
			return nil, errors.New("invalid ADMIN_PASSWORD_HASH format")
		}
		pwHash = strings.TrimSpace(cfg.AdminPasswordHash)
	} else if cfg.AdminPassword != "" {
		h, err := HashPassword(cfg.AdminPassword)
		if err != nil {
			return nil, fmt.Errorf("hash admin password: %w", err)
		}
		pwHash = h
	}

	if !cfg.DisableUIAuth && pwHash == "" && oidcProvider == nil {
		return nil, errors.New("UI auth requires ADMIN_PASSWORD, ADMIN_PASSWORD_HASH, OIDC configuration, or explicit DISABLE_UI_AUTH=true")
	}

	var secretKey []byte
	if strings.TrimSpace(cfg.StateSecret) != "" {
		sum := sha256.Sum256([]byte(cfg.StateSecret))
		secretKey = sum[:]
	} else {
		secretKey = make([]byte, 32)
		if _, err := rand.Read(secretKey); err != nil {
			return nil, err
		}
	}

	return &Manager{
		cfg:            cfg,
		passwordHash:   pwHash,
		stateSecretKey: secretKey,
		oidc:           oidcProvider,
		limiter:        newLoginLimiter(),
	}, nil
}

func (m *Manager) UIAuthDisabled() bool { return m.cfg.DisableUIAuth }
func (m *Manager) PasswordEnabled() bool { return m.passwordHash != "" }
func (m *Manager) OIDCEnabled() bool     { return m.oidc != nil }
func (m *Manager) SessionTTL() time.Duration { return m.cfg.SessionTTL }
func (m *Manager) OIDC() *OIDCProvider   { return m.oidc }

// VerifyAdminCredentials checks username and password in constant time.
func (m *Manager) VerifyAdminCredentials(username, password string) bool {
	if m.passwordHash == "" {
		return false
	}
	uOK := subtle.ConstantTimeCompare([]byte(strings.TrimSpace(username)), []byte(m.cfg.AdminUsername)) == 1
	pOK := VerifyPassword(password, m.passwordHash)
	return uOK && pOK
}

// AllowLoginAttempt applies per-IP rate limiting to prevent credential stuffing.
func (m *Manager) AllowLoginAttempt(clientIP string) bool {
	return m.limiter.allow(clientIP)
}

// ShouldSetSecureCookie determines whether cookies should carry the Secure flag.
func (m *Manager) ShouldSetSecureCookie(r *http.Request) bool {
	switch strings.ToLower(strings.TrimSpace(m.cfg.CookieSecureMode)) {
	case "true", "1", "yes":
		return true
	case "false", "0", "no":
		return false
	default:
		if r.TLS != nil {
			return true
		}
		return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
	}
}

// SetSessionCookie writes the HttpOnly session cookie.
func (m *Manager) SetSessionCookie(w http.ResponseWriter, r *http.Request, value string) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   m.ShouldSetSecureCookie(r),
		MaxAge:   int(m.cfg.SessionTTL.Seconds()),
	})
}

// ClearSessionCookie expires the session cookie immediately.
func (m *Manager) ClearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   m.ShouldSetSecureCookie(r),
		MaxAge:   -1,
	})
}

func (m *Manager) signPayload(payload []byte) string {
	mac := hmac.New(sha256.New, m.stateSecretKey)
	mac.Write(payload)
	sig := mac.Sum(nil)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (m *Manager) verifyPayload(token string) ([]byte, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return nil, errors.New("malformed signed cookie")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, m.stateSecretKey)
	mac.Write(payload)
	expected := mac.Sum(nil)
	if !hmac.Equal(sig, expected) {
		return nil, errors.New("invalid cookie signature")
	}
	return payload, nil
}

// HashPassword produces an Argon2id encoded hash string.
func HashPassword(plain string) (string, error) {
	if plain == "" {
		return "", errors.New("password must not be empty")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(plain), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf(
		"argon2id$%d$%d$%d$%s$%s",
		argonMemory,
		argonTime,
		argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

func isValidArgonHash(encoded string) bool {
	parts := strings.Split(strings.TrimSpace(encoded), "$")
	return len(parts) == 6 && parts[0] == "argon2id"
}

// VerifyPassword validates plain against an Argon2id encoded hash in constant time.
func VerifyPassword(plain, encoded string) bool {
	parts := strings.Split(strings.TrimSpace(encoded), "$")
	if len(parts) != 6 || parts[0] != "argon2id" {
		return false
	}
	mem, err1 := strconv.ParseUint(parts[1], 10, 32)
	iters, err2 := strconv.ParseUint(parts[2], 10, 32)
	threads, err3 := strconv.ParseUint(parts[3], 10, 8)
	salt, err4 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err5 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(plain), salt, uint32(iters), uint32(mem), uint8(threads), uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// ReadSecretFile loads a secret from a file (trimming trailing newlines), useful
// for Kubernetes mounted Secrets and NixOS sops-nix/agenix.
func ReadSecretFile(path string) (string, error) {
	raw, err := os.ReadFile(strings.TrimSpace(path))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// loginLimiter implements a simple sliding-window rate limiter per client IP.
type loginLimiter struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{attempts: make(map[string][]time.Time)}
}

func (l *loginLimiter) allow(key string) bool {
	const (
		maxAttempts = 12
		window      = 5 * time.Minute
	)
	now := time.Now()
	cutoff := now.Add(-window)

	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.attempts) > 4096 {
		// Bound memory under distributed probes.
		for k, ts := range l.attempts {
			if len(ts) == 0 || ts[len(ts)-1].Before(cutoff) {
				delete(l.attempts, k)
			}
		}
	}

	hist := l.attempts[key]
	kept := hist[:0]
	for _, t := range hist {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= maxAttempts {
		l.attempts[key] = kept
		return false
	}
	l.attempts[key] = append(kept, now)
	return true
}
