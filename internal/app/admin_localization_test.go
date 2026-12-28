package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Older clients read the string field. The admin console selects translations
// by code without inspecting provider messages or the submitted username.
func TestAdminLanguageIndependentErrors(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	t.Cleanup(s.CloseUpstreams)
	admin, err := store.Admin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const session, csrf = "synthetic-i18n", "synthetic-csrf"
	if err = store.CreateSession(t.Context(), session, csrf, admin.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, method, token, origin, validation, body string
		status                                        int
		code, legacy                                  string
	}{
		{"login", "POST", "", "", "", `{"username":"invalid","password":"invalid"}`, 401, "invalid_credentials", "invalid username or password"},
		{"session", "GET", "", "", "", "", 401, "authentication_required", "authentication required"},
		{"session", "GET", "expired", "", "", "", 401, "session_expired", "session expired"},
		{"change-credentials", "POST", session, "", "", "{}", 403, "invalid_origin", "invalid origin"},
		{"change-credentials", "POST", session, "https://" + s.cfg.AdminHost, "invalid", "{}", 403, "invalid_csrf", "csrf validation failed"},
		{"change-credentials", "POST", session, "https://" + s.cfg.AdminHost, csrf, `{"current_password":"wrong","new_username":"other"}`, 400, "current_password_incorrect", "current password is incorrect"},
	} {
		r := httptest.NewRequest(tc.method, "/admin/api/auth/"+tc.path, bytes.NewBufferString(tc.body))
		r.Host = s.cfg.AdminHost
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Accept-Language", "en")
		if tc.token != "" {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: tc.token})
			r.AddCookie(&http.Cookie{Name: csrfCookie, Value: csrf})
			r.Header.Set("X-CSRF-Token", tc.validation)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		var answer struct{ Error, Code string }
		if w.Code != tc.status || json.Unmarshal(w.Body.Bytes(), &answer) != nil || answer.Code != tc.code || answer.Error != tc.legacy {
			t.Errorf("%s: status=%d code=%q", tc.code, w.Code, answer.Code)
		}
	}
}

// Exercise limiter and store errors separately. An epoch conflict occurs
// between authenticated session lookup and commit, after password validation.
func TestAdminFailureCodeCompatibility(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	t.Cleanup(s.CloseUpstreams)
	check := func(w *httptest.ResponseRecorder, status int, code, legacy string) {
		t.Helper()
		var answer struct{ Error, Code string }
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &answer) != nil || answer.Code != code || answer.Error != legacy {
			t.Errorf("%s: status=%d code=%q", code, w.Code, answer.Code)
		}
	}

	r := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", bytes.NewBufferString("{}"))
	r.Host = s.cfg.AdminHost
	r.Header.Set("Content-Type", "application/json")
	for range loginFailureLimit {
		s.loginLimiter.Failure(remoteIP(r))
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	check(w, 429, "login_rate_limited", "too many login attempts; try again later")

	admin, err := store.Admin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	current, err := randomToken("fixture-", 24)
	if err != nil {
		t.Fatal(err)
	}
	admin, err = store.UpdateAdminCredentials(t.Context(), admin, nil, &current)
	if err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRequest(http.MethodPost, "/admin/api/auth/change-credentials", nil)
	w = httptest.NewRecorder()
	s.changeCredentials(w, r, admin, current, nil, nil)
	check(w, 400, "invalid_admin_credentials", "provide a different username or a new password")

	winner, stale := "updated-name", "stale-name"
	if _, err := store.UpdateAdminCredentials(t.Context(), admin, &winner, nil); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	s.changeCredentials(w, r, admin, current, &stale, nil)
	check(w, 409, "admin_changed", "administrator credentials changed, sign in again")
}
