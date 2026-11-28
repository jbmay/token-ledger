package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// OIDCProvider encapsulates OpenID Connect discovery, PKCE auth URLs, and ID token verification.
type OIDCProvider struct {
	cfg      OIDCConfig
	oauth2   oauth2.Config
	verifier *oidc.IDTokenVerifier
}

type oidcStatePayload struct {
	State     string `json:"s"`
	Nonce     string `json:"n"`
	Verifier  string `json:"v"`
	ExpiresAt int64  `json:"e"`
}

// NewOIDCProvider discovers provider metadata from cfg.IssuerURL and enforces
// fail-closed authorization policy (must set AllowedEmails, AllowedSubs, or AllowAnyUser).
func NewOIDCProvider(ctx context.Context, cfg OIDCConfig) (*OIDCProvider, error) {
	if !cfg.Enabled() {
		return nil, nil
	}
	if !cfg.AllowAnyUser && len(cfg.AllowedEmails) == 0 && len(cfg.AllowedSubs) == 0 {
		return nil, errors.New("OIDC requires OIDC_ALLOWED_EMAILS, OIDC_ALLOWED_SUBS, or explicit OIDC_ALLOW_ANY_USER=true")
	}

	provider, err := oidc.NewProvider(ctx, strings.TrimSpace(cfg.IssuerURL))
	if err != nil {
		return nil, fmt.Errorf("discover OIDC provider %s: %w", cfg.IssuerURL, err)
	}

	scopes := cfg.Scopes
	if len(scopes) == 0 {
		scopes = []string{oidc.ScopeOpenID, "email", "profile"}
	}

	o2 := oauth2.Config{
		ClientID:     strings.TrimSpace(cfg.ClientID),
		ClientSecret: strings.TrimSpace(cfg.ClientSecret),
		RedirectURL:  strings.TrimSpace(cfg.RedirectURL),
		Endpoint:     provider.Endpoint(),
		Scopes:       scopes,
	}

	verifier := provider.Verifier(&oidc.Config{
		ClientID: o2.ClientID,
	})

	return &OIDCProvider{
		cfg:      cfg,
		oauth2:   o2,
		verifier: verifier,
	}, nil
}

// BeginLogin sets a short-lived signed HttpOnly state cookie and returns the IdP redirect URL.
func (m *Manager) BeginOIDCLogin(w http.ResponseWriter, r *http.Request) (string, error) {
	if m.oidc == nil {
		return "", errors.New("OIDC is not configured")
	}
	state, err := randomURLToken(24)
	if err != nil {
		return "", err
	}
	nonce, err := randomURLToken(24)
	if err != nil {
		return "", err
	}
	pkceVerifier := oauth2.GenerateVerifier()

	raw, err := json.Marshal(oidcStatePayload{
		State:     state,
		Nonce:     nonce,
		Verifier:  pkceVerifier,
		ExpiresAt: time.Now().UTC().Add(10 * time.Minute).Unix(),
	})
	if err != nil {
		return "", err
	}

	http.SetCookie(w, &http.Cookie{
		Name:     oidcStateCookie,
		Value:    m.signPayload(raw),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   m.ShouldSetSecureCookie(r),
		MaxAge:   600,
	})

	authURL := m.oidc.oauth2.AuthCodeURL(
		state,
		oidc.Nonce(nonce),
		oauth2.S256ChallengeOption(pkceVerifier),
	)
	return authURL, nil
}

// CompleteOIDCLogin validates state/nonce/PKCE, exchanges the code, verifies the
// ID token, enforces allowlists, and returns the authenticated subject identifier.
func (m *Manager) CompleteOIDCLogin(ctx context.Context, w http.ResponseWriter, r *http.Request) (string, error) {
	if m.oidc == nil {
		return "", errors.New("OIDC is not configured")
	}
	cookie, err := r.Cookie(oidcStateCookie)
	// Always clear the one-time state cookie.
	http.SetCookie(w, &http.Cookie{
		Name:     oidcStateCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   m.ShouldSetSecureCookie(r),
		MaxAge:   -1,
	})
	if err != nil {
		return "", errors.New("missing OIDC state cookie")
	}
	payloadBytes, err := m.verifyPayload(cookie.Value)
	if err != nil {
		return "", errors.New("invalid OIDC state cookie")
	}
	var st oidcStatePayload
	if err := json.Unmarshal(payloadBytes, &st); err != nil {
		return "", errors.New("corrupt OIDC state payload")
	}
	if time.Now().UTC().Unix() > st.ExpiresAt {
		return "", errors.New("OIDC login state expired")
	}

	gotState := r.URL.Query().Get("state")
	if subtle.ConstantTimeCompare([]byte(gotState), []byte(st.State)) != 1 {
		return "", errors.New("OIDC state mismatch")
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		return "", errors.New("missing OIDC authorization code")
	}

	oauthToken, err := m.oidc.oauth2.Exchange(ctx, code, oauth2.VerifierOption(st.Verifier))
	if err != nil {
		return "", fmt.Errorf("OIDC code exchange failed: %w", err)
	}
	rawIDToken, ok := oauthToken.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return "", errors.New("OIDC response missing id_token")
	}

	idToken, err := m.oidc.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return "", fmt.Errorf("verify OIDC id_token: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(st.Nonce)) != 1 {
		return "", errors.New("OIDC nonce mismatch")
	}

	var claims struct {
		Subject       string `json:"sub"`
		Email         string `json:"email"`
		EmailVerified *bool  `json:"email_verified"`
		PreferredUser string `json:"preferred_username"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return "", fmt.Errorf("parse OIDC claims: %w", err)
	}

	if !m.oidc.isAuthorized(claims.Subject, claims.Email, claims.EmailVerified) {
		return "", errors.New("OIDC user is not in allowlist")
	}

	subject := claims.Email
	if subject == "" {
		subject = claims.PreferredUser
	}
	if subject == "" {
		subject = claims.Subject
	}
	return subject, nil
}

func (p *OIDCProvider) isAuthorized(sub, email string, emailVerified *bool) bool {
	if p.cfg.AllowAnyUser {
		return true
	}
	sub = strings.TrimSpace(sub)
	for _, allowed := range p.cfg.AllowedSubs {
		if strings.TrimSpace(allowed) != "" && sub == strings.TrimSpace(allowed) {
			return true
		}
	}
	normEmail := strings.ToLower(strings.TrimSpace(email))
	if normEmail != "" && (emailVerified == nil || *emailVerified) {
		for _, allowed := range p.cfg.AllowedEmails {
			if normEmail == strings.ToLower(strings.TrimSpace(allowed)) {
				return true
			}
		}
	}
	return false
}

func randomURLToken(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
