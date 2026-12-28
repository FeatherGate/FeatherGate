package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSelectedModelsDailyLimitAndDisable(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	key, _ := seedGateway(t, s, "https://one.example/v1", "https://two.example/v1")

	key, err := s.UpdateKey(ctx, key.ID, KeyInput{
		Name:           key.Name,
		Enabled:        boolp(true),
		PermissionMode: "selected",
		AllowedModels:  []string{"general-chat"},
	})
	if err != nil {
		t.Fatal(err)
	}
	key.DisplayPrefix = "sk-gw-test-secret-value-123456789"
	w := request(testServer(t, s).Handler(), "GET", "/v1/models", "api.example.invalid", key.DisplayPrefix, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "general-chat") || strings.Contains(w.Body.String(), "route-1") {
		t.Fatalf("selected model response code=%d body=%s", w.Code, w.Body.String())
	}

	one := 1
	dailyPlain := "sk-gw-daily-secret-value-123456789"
	daily, err := s.CreateKey(ctx, KeyInput{Name: "daily", Enabled: boolp(true), PermissionMode: "all", DailyLimit: &one}, dailyPlain)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err = s.ReserveRequest(ctx, daily, "general-chat", "daily-one", now); err != nil {
		t.Fatal(err)
	}
	if err = s.ReserveRequest(ctx, daily, "general-chat", "daily-two", now.Add(time.Second)); err == nil || !strings.Contains(err.Error(), "daily request limit") {
		t.Fatalf("second request did not hit daily limit: %v", err)
	}
	if _, err = s.UpdateKey(ctx, daily.ID, KeyInput{Name: daily.Name, Enabled: boolp(false), PermissionMode: "all", DailyLimit: &one}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AuthenticateKey(ctx, dailyPlain); err == nil {
		t.Fatal("disabled key still authenticates")
	}
}

func TestContentLoggingPolicyAndExpiry(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	plain := "sk-gw-content-secret-value-123456789"
	key, err := s.CreateKey(ctx, KeyInput{Name: "content-policy", Enabled: boolp(true), PermissionMode: "all"}, plain)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ReserveRequest(ctx, key, "model", "content-off", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishRequest(ctx, RequestRecord{ID: "content-off", Success: true, HTTPStatus: 200, PromptJSON: json.RawMessage(`{"secret":"must-not-be-saved"}`), ResponseText: "must-not-be-saved"}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM request_contents WHERE request_id='content-off'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("disabled content logging count=%d err=%v", count, err)
	}

	expired := time.Now().Add(-time.Minute)
	if err = s.ReserveRequest(ctx, key, "model", "content-on", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishRequest(ctx, RequestRecord{ID: "content-on", Success: true, HTTPStatus: 200, SaveContent: true, ContentExpiresAt: &expired, PromptJSON: json.RawMessage(`{"message":"temporary"}`), ResponseText: "temporary"}); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM request_contents WHERE request_id='content-on'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("enabled content logging count=%d err=%v", count, err)
	}
	result, err := s.CleanupRetention(ctx)
	if err != nil || result["contents_deleted"] != 1 {
		t.Fatalf("cleanup result=%v err=%v", result, err)
	}
	if err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM request_logs WHERE id IN ('content-off','content-on')`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("metadata was not retained count=%d err=%v", count, err)
	}
}

func TestOpenAIAdapterPreservesToolsReasoningAndStreamToolCalls(t *testing.T) {
	adapter := NewOpenAIAdapter()
	in := ChatRequest{
		Model:           "public-model",
		Messages:        []ChatMessage{{Role: "user", Content: "use the tool"}},
		Stream:          true,
		Tools:           []json.RawMessage{json.RawMessage(`{"type":"function","function":{"name":"weather","parameters":{"type":"object"}}}`)},
		ToolChoice:      json.RawMessage(`{"type":"function","function":{"name":"weather"}}`),
		ReasoningEffort: "high",
		Raw:             map[string]json.RawMessage{"temperature": json.RawMessage(`0.2`)},
	}
	route := Route{UpstreamModel: "upstream-model", ProviderBaseURL: "https://example.com/v1", ProviderAPIKey: "upstream-secret"}
	req, changes, err := adapter.BuildChatRequest(context.Background(), route, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Fatalf("unexpected parameter changes: %v", changes)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{`"model":"upstream-model"`, `"tools"`, `"tool_choice"`, `"reasoning_effort":"high"`, `"temperature":0.2`} {
		if !bytes.Contains(body, []byte(required)) {
			t.Fatalf("upstream body does not contain %s: %s", required, body)
		}
	}
	if strings.Contains(string(body), "public-model") {
		t.Fatalf("public model leaked into upstream body: %s", body)
	}

	stream := "data: {\"id\":\"chatcmpl-tool\",\"object\":\"chat.completion.chunk\",\"model\":\"upstream-model\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"weather\",\"arguments\":\"{\\\"city\\\":\\\"Hefei\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n"
	decoder := adapter.NewStreamDecoder(route, in, strings.NewReader(stream))
	data, _, _, valid, done, err := decoder.Next()
	if err != nil || !valid || done || !bytes.Contains(data, []byte(`"tool_calls"`)) || !bytes.Contains(data, []byte(`"model":"public-model"`)) {
		t.Fatalf("tool stream data=%s valid=%v done=%v err=%v", data, valid, done, err)
	}
	_, _, _, _, done, err = decoder.Next()
	if err != nil || !done {
		t.Fatalf("stream did not end cleanly: done=%v err=%v", done, err)
	}
}

func TestAdminSessionPasswordChangeAndResetSemantics(t *testing.T) {
	s := testStore(t)
	server := testServer(t, s)
	handler := server.Handler()
	adminHost := "admin.example.invalid"
	currentPassword := "Correct-Horse-Battery-Staple-9!"
	newPassword := "Changed-Correct-Horse-2026!"

	loginBody, _ := json.Marshal(map[string]string{"username": DefaultAdminUsername, "password": currentPassword})
	login := request(handler, http.MethodPost, "/admin/api/auth/login", adminHost, "", loginBody)
	if login.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", login.Code, login.Body.String())
	}
	var session, csrf *http.Cookie
	for _, cookie := range login.Result().Cookies() {
		switch cookie.Name {
		case sessionCookie:
			session = cookie
		case csrfCookie:
			csrf = cookie
		}
	}
	if session == nil || csrf == nil {
		t.Fatal("login did not set both admin cookies")
	}
	if !session.Secure || !session.HttpOnly || session.SameSite != http.SameSiteStrictMode || session.MaxAge != 30*24*3600 {
		t.Fatalf("unsafe session cookie: %#v", session)
	}
	if !csrf.Secure || csrf.HttpOnly || csrf.SameSite != http.SameSiteStrictMode || csrf.MaxAge != 30*24*3600 {
		t.Fatalf("unsafe csrf cookie: %#v", csrf)
	}

	adminRequest := func(method, path string, body []byte, withCSRF bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Host = adminHost
		r.RemoteAddr = "127.0.0.1:32123"
		r.AddCookie(session)
		r.AddCookie(csrf)
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		if withCSRF {
			r.Header.Set("Origin", "https://"+adminHost)
			r.Header.Set("X-CSRF-Token", csrf.Value)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := adminRequest(http.MethodGet, "/admin/api/auth/session", nil, false); w.Code != http.StatusOK {
		t.Fatalf("valid session status=%d body=%s", w.Code, w.Body.String())
	}
	changeBody, _ := json.Marshal(map[string]string{"current_password": currentPassword, "new_password": newPassword})
	if w := adminRequest(http.MethodPost, "/admin/api/auth/change-password", changeBody, true); w.Code != http.StatusOK {
		t.Fatalf("change password status=%d body=%s", w.Code, w.Body.String())
	}
	if w := adminRequest(http.MethodGet, "/admin/api/auth/session", nil, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("old session survived password change: status=%d body=%s", w.Code, w.Body.String())
	}
	admin, err := s.Admin(context.Background())
	if err != nil || !VerifyPassword(admin.PasswordHash, newPassword) || admin.MustChange {
		t.Fatalf("password change was not persisted correctly: admin=%+v err=%v", admin, err)
	}

	resetPassword := "Reset-Temporary-Password-2026!"
	resetHash, err := HashPassword(resetPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ReplaceAdminPassword(context.Background(), resetHash, true); err != nil {
		t.Fatal(err)
	}
	admin, err = s.Admin(context.Background())
	if err != nil || !VerifyPassword(admin.PasswordHash, resetPassword) || !admin.MustChange {
		t.Fatalf("reset password semantics incorrect: admin=%+v err=%v", admin, err)
	}
}
