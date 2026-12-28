package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPlaygroundStreamingFailureIsLoggedWithGatewayStatus(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"code":"internal_server_error","message":"`+cpaAuthUnavailableMessage+`; api_key=temporary-secret-must-not-persist","details":{"prompt":"never-save-prompt"}}}`)
	}))
	t.Cleanup(upstream.Close)

	store := testStore(t)
	server := testServer(t, store)
	body, err := json.Marshal(playgroundInput{
		TargetType: "temporary",
		BaseURL:    upstream.URL + "/v1",
		APIKey:     "temporary-secret-must-not-persist",
		Protocol:   ProtocolOpenAI,
		Request:    json.RawMessage(`{"model":"vision-test","stream":true,"messages":[{"role":"user","content":"hello"}]}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodPost, "/admin/api/tools/playground", strings.NewReader(string(body)))
	response := httptest.NewRecorder()
	server.adminPlayground(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("admin envelope status=%d body=%s", response.Code, response.Body.String())
	}
	var result map[string]any
	if err = json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["success"] != false || result["http_status"] != float64(http.StatusServiceUnavailable) || result["error"] != "all_routes_failed" {
		t.Fatalf("unexpected Playground failure response: %#v", result)
	}
	requestID, _ := result["request_id"].(string)
	if requestID == "" {
		t.Fatalf("Playground response has no request_id: %#v", result)
	}

	var source, keyName, routeAlias, providerName, attempts, finalError string
	var success, status int
	var routeID, providerID sql.NullInt64
	if err = store.DB().QueryRowContext(context.Background(), `SELECT source,downstream_key_name,actual_route_id,actual_route_alias,provider_id,provider_name,success,http_status,attempts_json,final_error FROM request_logs WHERE id=?`, requestID).Scan(
		&source, &keyName, &routeID, &routeAlias, &providerID, &providerName, &success, &status, &attempts, &finalError,
	); err != nil {
		t.Fatal(err)
	}
	if source != "playground" || keyName != "Playground" || success != 0 || status != http.StatusServiceUnavailable || finalError != "all_routes_failed" {
		t.Fatalf("unexpected stored Playground log: source=%q key=%q success=%d status=%d error=%q", source, keyName, success, status, finalError)
	}
	if routeID.Valid || providerID.Valid {
		t.Fatalf("temporary route persisted invalid foreign keys: route=%#v provider=%#v", routeID, providerID)
	}
	if routeAlias != "" || providerName != "" || !strings.Contains(attempts, `"status":"failed"`) {
		t.Fatalf("unexpected temporary attempt metadata: route=%q provider=%q attempts=%s", routeAlias, providerName, attempts)
	}
	var savedAttempts []AttemptLog
	if err = json.Unmarshal([]byte(attempts), &savedAttempts); err != nil || len(savedAttempts) != 1 {
		t.Fatalf("invalid Playground attempts: err=%v attempts=%s", err, attempts)
	}
	wantMessage := cpaAuthUnavailableMessage + "; api_key=[redacted]"
	if savedAttempts[0].Diagnostics == nil || savedAttempts[0].Diagnostics.ProviderErrorMessage != wantMessage || savedAttempts[0].Diagnostics.ProviderErrorCode != "internal_server_error" || savedAttempts[0].SafeError != safeHTTPStatus(503) {
		t.Fatalf("Playground diagnostic not retained: %s", attempts)
	}
	if strings.Contains(attempts, "temporary-secret-must-not-persist") || strings.Contains(attempts, "never-save-prompt") {
		t.Fatal("Playground credentials or arbitrary error details were persisted")
	}
	var contentCount int
	if err = store.DB().QueryRow(`SELECT count(*) FROM request_contents WHERE request_id=?`, requestID).Scan(&contentCount); err != nil || contentCount != 0 {
		t.Fatalf("Playground body was persisted: count=%d err=%v", contentCount, err)
	}

	playgroundLogs, err := store.ListRequestLogs(context.Background(), LogFilter{Source: "playground", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	items := playgroundLogs["items"].([]map[string]any)
	if len(items) != 1 || items[0]["id"] != requestID || items[0]["source"] != "playground" {
		t.Fatalf("unexpected Playground source filter result: %#v", playgroundLogs)
	}
	if diagnostic, ok := items[0]["diagnostics"].(*AttemptDiagnostics); !ok || diagnostic.ProviderErrorMessage != wantMessage || diagnostic.ProviderErrorCode != "internal_server_error" {
		t.Fatalf("persisted Playground diagnostic did not round-trip: %#v", items[0])
	}
	apiLogs, err := store.ListRequestLogs(context.Background(), LogFilter{Source: "api", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(apiLogs["items"].([]map[string]any)) != 0 {
		t.Fatalf("Playground log leaked into API source filter: %#v", apiLogs)
	}
}
