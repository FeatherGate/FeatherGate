package app

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminHostV1PathDoesNotFallBackToSPA(t *testing.T) {
	store := testStore(t)
	server := testServer(t, store)

	response := request(server.Handler(), "GET", "/v1/not-a-real-endpoint", "admin.example.invalid", "", nil)
	if response.Code != 404 {
		t.Fatalf("admin-host /v1 path status = %d, want 404; body=%q", response.Code, response.Body.String())
	}
	if contentType := response.Header().Get("Content-Type"); strings.Contains(contentType, "text/html") {
		t.Fatalf("admin-host /v1 path fell back to SPA content type %q", contentType)
	}
	if strings.Contains(strings.ToLower(response.Body.String()), "<!doctype html") {
		t.Fatalf("admin-host /v1 path returned SPA HTML: %q", response.Body.String())
	}
}

func TestRemoteIPTrustsCFConnectingIPOnlyFromLoopback(t *testing.T) {
	t.Run("loopback proxy is trusted", func(t *testing.T) {
		request := httptest.NewRequest("GET", "https://admin.example.invalid/", nil)
		request.RemoteAddr = "127.0.0.1:43210"
		request.Header.Set("CF-Connecting-IP", "203.0.113.9")
		if got := remoteIP(request); got != "203.0.113.9" {
			t.Fatalf("remoteIP = %q, want trusted CF address", got)
		}
	})

	t.Run("non-loopback peer cannot spoof header", func(t *testing.T) {
		request := httptest.NewRequest("GET", "https://admin.example.invalid/", nil)
		request.RemoteAddr = "198.51.100.20:43210"
		request.Header.Set("CF-Connecting-IP", "203.0.113.9")
		if got := remoteIP(request); got != "198.51.100.20" {
			t.Fatalf("remoteIP = %q, want direct peer address", got)
		}
	})
}

func TestGeminiUsageOnlyEventIsNotValidOutput(t *testing.T) {
	stream := "data: {\"usageMetadata\":{\"promptTokenCount\":7,\"candidatesTokenCount\":0}}\n\n"
	decoder := NewGeminiAdapter().NewStreamDecoder(
		Route{},
		ChatRequest{Model: "client-model"},
		strings.NewReader(stream),
	)

	data, text, usage, valid, done, err := decoder.Next()
	if err != nil {
		t.Fatalf("Next returned error: %v", err)
	}
	if valid {
		t.Fatal("usage-only hidden event was reported as valid downstream output")
	}
	if !done {
		t.Fatal("stream ending after a hidden usage-only event was not reported done")
	}
	if len(data) != 0 || text != "" {
		t.Fatalf("hidden event produced downstream data=%q text=%q", data, text)
	}
	if usage == nil || usage.InputTokens == nil || *usage.InputTokens != 7 {
		t.Fatalf("hidden event usage was not retained for accounting: %#v", usage)
	}
}

func TestGeminiSkipsHiddenUsageUntilVisibleChunk(t *testing.T) {
	stream := strings.Join([]string{
		"data: {\"usageMetadata\":{\"promptTokenCount\":7,\"candidatesTokenCount\":0}}",
		"",
		"data: {\"responseId\":\"gemini-response\",\"candidates\":[{\"index\":0,\"content\":{\"parts\":[{\"text\":\"visible\"}]}}]}",
		"",
	}, "\n")
	decoder := NewGeminiAdapter().NewStreamDecoder(
		Route{},
		ChatRequest{Model: "client-model"},
		strings.NewReader(stream),
	)

	data, text, usage, valid, done, err := decoder.Next()
	if err != nil {
		t.Fatalf("Next returned error: %v", err)
	}
	if !valid || done || text != "visible" || len(data) == 0 {
		t.Fatalf("visible event result: valid=%v done=%v text=%q data=%q", valid, done, text, data)
	}
	if strings.Contains(string(data), `"usage"`) {
		t.Fatalf("hidden usage leaked into downstream chunk without include_usage: %s", data)
	}
	if usage == nil || usage.InputTokens == nil || *usage.InputTokens != 7 {
		t.Fatalf("usage was not retained for accounting: %#v", usage)
	}
}

func TestCompactRawPreservesLargeToolJSON(t *testing.T) {
	wantPayload := strings.Repeat("tool-argument-", 100_000)
	raw, err := json.Marshal(map[string]string{"payload": wantPayload})
	if err != nil {
		t.Fatal(err)
	}

	got := compactRaw(raw, 64)
	if len(got) <= 64 {
		t.Fatalf("large tool JSON was truncated to %d bytes", len(got))
	}
	if !json.Valid([]byte(got)) {
		t.Fatal("large tool JSON became invalid")
	}
	var decoded map[string]string
	if err := json.Unmarshal([]byte(got), &decoded); err != nil {
		t.Fatalf("preserved tool JSON cannot be decoded: %v", err)
	}
	if decoded["payload"] != wantPayload {
		t.Fatalf("large tool payload changed: got %d bytes, want %d", len(decoded["payload"]), len(wantPayload))
	}
}
