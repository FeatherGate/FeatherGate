package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestWebCredentialChangesAreAtomic(t *testing.T) {
	s := testStore(t)
	srv := testServer(t, s)
	t.Cleanup(srv.CloseUpstreams)
	ctx := context.Background()
	const current = "Correct-Horse-Battery-Staple-9!"
	const replacement = "Changed-Synthetic-Value-2!"
	const path = "/admin/api/auth/change-credentials"
	start, err := s.Admin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	login := func(name, password string, status int) []*http.Cookie {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"username": name, "password": password})
		w := request(srv.Handler(), "POST", "/admin/api/auth/login", srv.cfg.AdminHost, "", body)
		if w.Code != status {
			t.Fatalf("login status %d, want %d", w.Code, status)
		}
		return w.Result().Cookies()
	}
	call := func(cookies []*http.Cookie, fields map[string]string, csrf bool, status int) *httptest.ResponseRecorder {
		t.Helper()
		b, _ := json.Marshal(fields)
		r := httptest.NewRequest("POST", path, bytes.NewReader(b))
		r.Host = srv.cfg.AdminHost
		r.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			r.AddCookie(c)
			if csrf && c.Name == csrfCookie {
				r.Header.Set("Origin", "https://"+srv.cfg.AdminHost)
				r.Header.Set("X-CSRF-Token", c.Value)
			}
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("credential update status %d, want %d", w.Code, status)
		}
		if bytes.Contains(w.Body.Bytes(), []byte(current)) || bytes.Contains(w.Body.Bytes(), []byte(replacement)) {
			t.Fatal("password in response")
		}
		return w
	}
	cookies := login(start.Username, current, 200)
	another := login(start.Username, current, 200)
	both := map[string]string{"current_password": current, "new_username": "Ops.Team", "new_password": replacement}
	call(nil, both, true, 401)
	call(cookies, both, false, 403)
	for _, attempt := range []map[string]string{
		{"current_password": "incorrect", "new_username": "Ops.Team"},
		{"current_password": current, "new_username": "not valid", "new_password": replacement},
		{"current_password": current, "new_username": "Ops.Team", "new_password": "short"},
		{"current_password": current, "new_username": "Ops.Team", "new_password": current},
		{"current_password": current, "new_username": ""},
		{"current_password": current, "new_username": start.Username},
		{"current_password": current},
	} {
		call(cookies, attempt, true, 400)
	}
	if a, e := s.Admin(ctx); e != nil || a != start {
		t.Fatal("failed change modified administrator")
	}
	w := call(cookies, both, true, 200)
	var result struct {
		OK         bool   `json:"ok"`
		Username   string `json:"username"`
		MustChange bool   `json:"must_change_password"`
		Revoked    bool   `json:"all_sessions_revoked"`
	}
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || !result.OK || result.Username != "Ops.Team" || result.MustChange || !result.Revoked {
		t.Fatal("unexpected change acknowledgement")
	}
	if len(w.Result().Cookies()) != 2 {
		t.Fatal("missing cleared cookies")
	}
	for _, c := range w.Result().Cookies() {
		if c.MaxAge >= 0 || c.Value != "" {
			t.Fatal("login cookie not cleared")
		}
	}
	for _, stale := range [][]*http.Cookie{cookies, another} {
		if w := call(stale, both, true, 401); len(w.Header().Values("Set-Cookie")) != 0 {
			t.Fatal("a late 401 could overwrite a newer login's cookies")
		}
	}
	got, err := s.Admin(ctx)
	if err != nil || got.SessionEpoch != start.SessionEpoch+1 || got.MustChange || got.Username != "Ops.Team" {
		t.Fatal("expected a single account revision")
	}
	login(start.Username, replacement, 401)
	login("Ops.Team", current, 401)
	fresh := login("Ops.Team", replacement, 200)
	call(fresh, map[string]string{"current_password": replacement, "new_password": current}, true, 200)
	call(fresh, both, true, 401)
	fresh = login("Ops.Team", current, 200)
	call(fresh, map[string]string{"current_password": current, "new_username": "Updated-Name"}, true, 200)
	login("Updated-Name", current, 200)
	if final, err := s.Admin(ctx); err != nil || final.MustChange || final.SessionEpoch != start.SessionEpoch+3 {
		t.Fatal("rename changed password state or lost a revision")
	}
}

func TestCredentialUpdateRejectsStaleRevisionAndRollsBack(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	before, err := s.Admin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := "LocalOwner"
	updated, err := s.UpdateAdminCredentials(ctx, before, &next, nil)
	if err != nil || !updated.MustChange || updated.PasswordHash != before.PasswordHash || updated.Username != next {
		t.Fatal("rename changed the temporary password or its status")
	}
	other := "OtherOwner"
	_, err = s.UpdateAdminCredentials(ctx, before, &other, nil)
	var api *APIError
	if !errors.As(err, &api) || api.Status != 409 {
		t.Fatal("stale change was not rejected")
	}
	if err := s.CreateSession(ctx, "test-active", "test-csrf", updated.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`CREATE TRIGGER prevent_test_revocation BEFORE DELETE ON admin_sessions BEGIN SELECT RAISE(ABORT, 'synthetic failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.UpdateAdminCredentials(ctx, updated, &other, nil); err == nil {
		t.Fatal("expected update to fail")
	}
	if final, err := s.Admin(ctx); err != nil || final != updated {
		t.Fatal("failed revocation changed credentials")
	}
	if _, err := s.ValidateSession(ctx, "test-active", "test-csrf", true); err != nil {
		t.Fatal("previous session not preserved after rollback")
	}
}
