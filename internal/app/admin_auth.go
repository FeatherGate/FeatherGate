package app

import (
	"net/http"
	"time"
)

func (s *Server) adminLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &in, 64<<10) {
		return
	}
	// Throttle by client address only: the submitted username is attacker-chosen
	// (up to the body limit), so it must never size or key the limiter table.
	key := remoteIP(r)
	if !s.loginLimiter.Allow(key) {
		writeJSON(w, 429, map[string]any{"error": "too many login attempts; try again later", "code": "login_rate_limited"})
		return
	}
	admin, err := s.store.Admin(r.Context())
	if err != nil || in.Username != admin.Username || !VerifyPassword(admin.PasswordHash, in.Password) {
		s.loginLimiter.Failure(key)
		time.Sleep(250 * time.Millisecond)
		writeJSON(w, 401, map[string]any{"error": "invalid username or password", "code": "invalid_credentials"})
		return
	}
	session, err := randomToken("", 32)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	csrf, err := randomToken("", 24)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	expires := time.Now().Add(30 * 24 * time.Hour)
	if err = s.store.CreateSession(r.Context(), session, csrf, admin.SessionEpoch, remoteIP(r), expires); err != nil {
		writeAPIError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: session, Path: "/", Expires: expires, MaxAge: 30 * 24 * 3600, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.SetCookie(w, &http.Cookie{Name: csrfCookie, Value: csrf, Path: "/", Expires: expires, MaxAge: 30 * 24 * 3600, Secure: true, HttpOnly: false, SameSite: http.SameSiteStrictMode})
	s.loginLimiter.Success(key)
	writeJSON(w, 200, map[string]any{"username": admin.Username, "must_change_password": admin.MustChange, "expires_at": expires})
}
func (s *Server) adminLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		_ = s.store.DeleteSession(r.Context(), c.Value)
	}
	clearAdminCookies(w)
	w.WriteHeader(204)
}
func (s *Server) adminSession(w http.ResponseWriter, r *http.Request) {
	a, err := s.store.Admin(r.Context())
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"username": a.Username, "must_change_password": a.MustChange})
}

// Preserve the password-only contract for existing clients.
func (s *Server) adminChangePassword(w http.ResponseWriter, r *http.Request, admin AdminRecord) {
	var in struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if !decodeJSON(w, r, &in, 64<<10) {
		return
	}
	s.changeCredentials(w, r, admin, in.Current, nil, &in.New)
}

func (s *Server) adminChangeCredentials(w http.ResponseWriter, r *http.Request, admin AdminRecord) {
	var in struct {
		Current  string  `json:"current_password"`
		Username *string `json:"new_username"`
		Password *string `json:"new_password"`
	}
	if !decodeJSON(w, r, &in, 64<<10) {
		return
	}
	s.changeCredentials(w, r, admin, in.Current, in.Username, in.Password)
}

func (s *Server) changeCredentials(w http.ResponseWriter, r *http.Request, admin AdminRecord, current string, username, password *string) {
	if current == "" || !VerifyPassword(admin.PasswordHash, current) {
		writeJSON(w, 400, map[string]any{"error": "current password is incorrect", "code": "current_password_incorrect"})
		return
	}
	updated, err := s.store.UpdateAdminCredentials(r.Context(), admin, username, password)
	if err != nil {
		if api, ok := err.(*APIError); ok {
			writeJSON(w, api.Status, map[string]any{"error": api.Message, "code": api.Code})
		} else {
			writeAPIError(w, err)
		}
		return
	}
	clearAdminCookies(w)
	writeJSON(w, 200, map[string]any{
		"ok": true, "username": updated.Username, "must_change_password": updated.MustChange,
		"all_sessions_revoked": true, "message": "credentials changed, sign in again",
	})
}
