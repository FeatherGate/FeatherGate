package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type telemetryFlushFailure struct {
	*httptest.ResponseRecorder
	flushes int
}

func (w *telemetryFlushFailure) FlushError() error {
	w.flushes++
	if w.flushes == 2 {
		return io.ErrClosedPipe
	}
	return nil
}

func telemetryLog(t *testing.T, store *Store, endpoint, id string) map[string]any {
	t.Helper()
	logs, err := store.ListRequestLogs(context.Background(), LogFilter{Endpoint: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range logs["items"].([]map[string]any) {
		if item["id"] == id {
			return item
		}
	}
	t.Fatalf("log id %q missing from endpoint %q: %#v", id, endpoint, logs)
	return nil
}

func assertStreamTelemetry(t *testing.T, item map[string]any, mode, outcome string, status int, hasEvent, hasText bool) {
	t.Helper()
	event, eventOK := item["first_event_ms"].(int64)
	visible, textOK := item["first_visible_text_ms"].(int64)
	if item["delivery_mode"] != mode || item["stream_outcome"] != outcome || item["http_status"] != status ||
		eventOK != hasEvent || textOK != hasText || event < 0 || textOK && (!eventOK || visible < event) {
		t.Fatalf("unexpected stream telemetry: %#v", item)
	}
}

func TestPublicChatStreamDeliveryTelemetry(t *testing.T) {
	const role = ": provider comment\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"}}]}\n\n"
	const content = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"answer\"}}]}\n\n"
	const stop = "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	const tools = "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"thought\",\"tool_calls\":[{\"index\":0,\"id\":\"call_fixture\",\"type\":\"function\",\"function\":{\"name\":\"look_up\",\"arguments\":\"{}\"}}]}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n"
	for _, fixture := range []struct {
		name, stream, outcome   string
		status                  int
		event, text, disconnect bool
	}{
		{"complete", role + content + stop, "complete", 200, true, true, false},
		{"tool only", role + tools, "complete", 200, true, false, false},
		{"missing terminal", role + content, "upstream_interrupted", 200, true, true, false},
		{"no valid event", ": provider comment\n\n", "failed_before_stream", 502, false, false, false},
		{"flush failed", role + content + stop, "client_canceled", 200, true, false, true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			store := testStore(t)
			key, _ := seedGateway(t, store, "https://chat-primary.example/v1", "https://chat-secondary.example/v1")
			server := testServer(t, store)
			nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
				return nativeResponsesTestResponse(fixture.stream, true), nil
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(keepAliveChatBody))
			req.Host = "api.example.invalid"
			req.Header.Set("Authorization", "Bearer "+key.DisplayPrefix)
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			var writer http.ResponseWriter = response
			if fixture.disconnect {
				writer = &telemetryFlushFailure{ResponseRecorder: response}
			}
			server.Handler().ServeHTTP(writer, req)
			nativeHandlerRequireStatus(t, response, fixture.status)
			log := telemetryLog(t, store, "/v1/chat/completions", response.Header().Get("X-Request-ID"))
			assertStreamTelemetry(t, log, "native_stream", fixture.outcome, fixture.status, fixture.event, fixture.text)
			if fixture.name == "tool only" && log["ttft_ms"] == nil {
				t.Fatalf("legacy TTFT should still see tool output: %#v", log)
			}
		})
	}
}

func TestPublicResponsesStreamDeliveryTelemetry(t *testing.T) {
	store := testStore(t)
	_, _ = nativeHandlerRoute(t, store, "stream-telemetry")
	token := nativeHandlerKey(t, store, "stream-telemetry", KeyInput{})
	server := testServer(t, store)
	const heartbeat = ": comment\n\nevent: heartbeat\ndata: {\"type\":\"heartbeat\"}\n\n"
	const tool = "event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"delta\":\"{}\"}\n\n"
	const completed = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_fixture_telemetry\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"answer\"}]}]}}\n\n"
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return nativeResponsesTestResponse(heartbeat, true), nil
		}
		return nativeResponsesTestResponse(heartbeat+tool+completed, true), nil
	})
	create := request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, []byte(`{"model":"alias-stream-telemetry","input":"hi","stream":true}`))
	nativeHandlerRequireStatus(t, create, 200)
	createLog := telemetryLog(t, store, "/v1/responses", create.Header().Get("X-Request-ID"))
	assertStreamTelemetry(t, createLog, "native_responses", "complete", 200, true, true)

	get := request(server.Handler(), "GET", "/v1/responses/resp_fixture_telemetry?stream=true", "api.example.invalid", token, nil)
	nativeHandlerRequireStatus(t, get, 200)
	getLog := telemetryLog(t, store, "/v1/responses/{response_id}", get.Header().Get("X-Request-ID"))
	assertStreamTelemetry(t, getLog, "native_responses", "upstream_interrupted", 200, false, false)
}

func TestRequestTelemetryPercentilesAndHistoricalRows(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	token := nativeHandlerKey(t, store, "telemetry-aggregate", KeyInput{})
	key, err := store.AuthenticateKey(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-time.Hour)
	save := func(id string, telemetry *requestTelemetry) {
		t.Helper()
		if err := store.ReserveRequest(ctx, key, "fixture", id, start); err != nil {
			t.Fatal(err)
		}
		if err := store.FinishRequest(ctx, RequestRecord{ID: id, HTTPStatus: 200, TPSQuality: "unknown", Usage: Usage{Quality: "unknown"}, Telemetry: telemetry}); err != nil {
			t.Fatal(err)
		}
	}
	for i := int64(1); i <= 20; i++ {
		event := 10 * i
		row := &requestTelemetry{endpoint: "/v1/chat/completions", deliveryMode: "native_stream", streamOutcome: "complete", firstEvent: &event}
		if i <= 2 {
			text := 20 * i
			row.firstVisibleText = &text
		}
		save(fmt.Sprintf("fixture-stream-%d", i), row)
	}
	save("fixture-prestream", &requestTelemetry{endpoint: "/v1/chat/completions", deliveryMode: "native_stream", streamOutcome: "failed_before_stream"})
	save("fixture-json", &requestTelemetry{endpoint: "/v1/chat/completions", deliveryMode: "nonstream"})
	save("fixture-historical", nil)

	old := telemetryLog(t, store, "unknown", "fixture-historical")
	if old["delivery_mode"] != "unknown" || old["first_event_ms"] != nil || old["stream_outcome"] != nil {
		t.Fatalf("invented history: %#v", old)
	}
	rows := map[string]map[string]any{}
	for _, row := range usageView(t, store, func(q *UsageQuery) { q.Group, q.Group2 = "delivery", "stream_outcome" })["rows"].([]map[string]any) {
		rows[row["group"].(string)+"/"+row["group2"].(string)] = row
	}
	complete, prestream := rows["native_stream/complete"], rows["native_stream/failed_before_stream"]
	if len(rows) != 4 || complete["requests"] != int64(20) || prestream["requests"] != int64(1) ||
		rows["nonstream/none"]["requests"] != int64(1) || rows["unknown/none"]["requests"] != int64(1) {
		t.Fatalf("delivery rows: %#v", rows)
	}
	// Nearest-rank percentiles over observed samples only.
	if complete["first_event_samples"] != 20 || complete["first_event_p50_ms"] != int64(100) || complete["first_event_p95_ms"] != int64(190) ||
		complete["first_text_samples"] != 2 || complete["first_text_p50_ms"] != int64(20) || complete["first_text_p95_ms"] != int64(40) {
		t.Fatalf("stream percentiles: %#v", complete)
	}
	if rows["nonstream/none"]["first_event_p50_ms"] != nil || rows["unknown/none"]["first_text_samples"] != 0 {
		t.Fatalf("invented timings: %#v", rows)
	}
}

func TestRequestTelemetryAndFinalLogWriteAreAtomic(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	const id = "atomic-log"
	if err := store.reservePlaygroundRequest(ctx, "fixture", id, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
CREATE TRIGGER fail_telemetry BEFORE INSERT ON request_telemetry
BEGIN SELECT RAISE(ABORT, 'fixture write failure'); END;`); err != nil {
		t.Fatal(err)
	}
	record := RequestRecord{
		ID: id, Success: true, HTTPStatus: 200, TPSQuality: "unknown", Usage: Usage{Quality: "unknown"},
		Telemetry: &requestTelemetry{endpoint: "/v1/chat/completions", deliveryMode: "nonstream"},
	}
	if err := store.FinishRequest(ctx, record); err == nil {
		t.Fatal("injected telemetry write failure was ignored")
	}
	log := telemetryLog(t, store, "unknown", id)
	if log["http_status"] != 0 || log["success"] != false {
		t.Fatalf("final log committed despite telemetry failure: %#v", log)
	}
	if _, err := store.DB().ExecContext(ctx, "DROP TRIGGER fail_telemetry"); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishRequest(ctx, record); err != nil {
		t.Fatal(err)
	}
	log = telemetryLog(t, store, "/v1/chat/completions", id)
	if log["http_status"] != 200 || log["success"] != true || log["delivery_mode"] != "nonstream" {
		t.Fatalf("retry did not commit final log and telemetry: %#v", log)
	}
	if _, err := store.DB().ExecContext(ctx, "DELETE FROM request_logs WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := store.DB().QueryRowContext(ctx, "SELECT count(*) FROM request_telemetry WHERE request_id=?", id).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("log retention must also remove telemetry: count=%d err=%v", remaining, err)
	}
}
