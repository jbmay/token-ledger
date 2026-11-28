package server

import (
	"net/http"
	"strings"

	"github.com/jbmay/token-ledger/internal/auth"
)

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	resp := map[string]any{
		"authenticated":    false,
		"password_enabled": s.auth.PasswordEnabled(),
		"oidc_enabled":     s.auth.OIDCEnabled(),
		"ui_auth_disabled": s.auth.UIAuthDisabled(),
	}
	if s.auth.UIAuthDisabled() {
		resp["authenticated"] = true
		resp["subject"] = "local"
		resp["auth_method"] = "disabled"
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		if sess, err := s.store.LookupSession(r.Context(), c.Value); err == nil {
			resp["authenticated"] = true
			resp["subject"] = sess.Subject
			resp["auth_method"] = sess.AuthMethod
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePasswordLogin(w http.ResponseWriter, r *http.Request) {
	if !s.auth.PasswordEnabled() {
		writeError(w, http.StatusForbidden, "password login is disabled")
		return
	}
	if !s.auth.AllowLoginAttempt(clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many login attempts; try again later")
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeStrictJSON(w, r, 4096, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid login request")
		return
	}
	if !s.auth.VerifyAdminCredentials(req.Username, req.Password) {
		writeError(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	cookieVal, sess, err := s.store.CreateSession(r.Context(), strings.TrimSpace(req.Username), "password", s.auth.SessionTTL())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create session")
		return
	}
	s.auth.SetSessionCookie(w, r, cookieVal)
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"subject":       sess.Subject,
		"auth_method":   sess.AuthMethod,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !isSameOriginMutation(r) {
		writeError(w, http.StatusForbidden, "cross-origin logout rejected")
		return
	}
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		_ = s.store.DeleteSession(r.Context(), c.Value)
	}
	s.auth.ClearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	if !s.auth.OIDCEnabled() {
		writeError(w, http.StatusNotFound, "OIDC is not enabled")
		return
	}
	redirectURL, err := s.auth.BeginOIDCLogin(w, r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start OIDC login")
		return
	}
	http.Redirect(w, r, redirectURL, http.StatusFound)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if !s.auth.OIDCEnabled() {
		writeError(w, http.StatusNotFound, "OIDC is not enabled")
		return
	}
	subject, err := s.auth.CompleteOIDCLogin(r.Context(), w, r)
	if err != nil {
		http.Redirect(w, r, "/?auth_error=oidc_failed", http.StatusFound)
		return
	}
	cookieVal, _, err := s.store.CreateSession(r.Context(), subject, "oidc", s.auth.SessionTTL())
	if err != nil {
		http.Redirect(w, r, "/?auth_error=session_failed", http.StatusFound)
		return
	}
	s.auth.SetSessionCookie(w, r, cookieVal)
	http.Redirect(w, r, "/", http.StatusFound)
}
