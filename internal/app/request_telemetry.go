package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Telemetry is added independently of numbered schema migrations.
const schemaRequestTelemetry = `
CREATE TABLE IF NOT EXISTS request_telemetry (
  request_id TEXT PRIMARY KEY REFERENCES request_logs(id) ON DELETE CASCADE,
  endpoint TEXT NOT NULL,
  delivery_mode TEXT NOT NULL,
  stream_outcome TEXT,
  first_event_ms INTEGER,
  first_visible_text_ms INTEGER
);
CREATE INDEX IF NOT EXISTS idx_request_telemetry_endpoint ON request_telemetry(endpoint);
`

type requestTelemetry struct {
	textProbeEligible bool // in-memory only, set for unambiguous plain Chat requests
	// A reference to the original resolution, used only at failed request
	// completion. It contains credentials and must never be serialized.
	probeRoutes      []Route
	endpoint         string
	deliveryMode     string
	streamOutcome    string
	firstEvent       *int64
	firstVisibleText *int64
}

type streamDeliveryTiming struct {
	chatStarted      bool // excludes keep-alive comments sent before route selection
	firstEvent       time.Time
	firstVisibleText time.Time
}

func (t *requestTelemetry) finishStream(started time.Time, timing streamDeliveryTiming, committed bool, err error) {
	t.firstEvent = elapsedRequestMS(started, timing.firstEvent)
	t.firstVisibleText = elapsedRequestMS(started, timing.firstVisibleText)
	var diagnostic *diagnosticError
	switch {
	case err == nil:
		t.streamOutcome = "complete"
	case errors.As(err, &diagnostic) && diagnostic.source == "downstream":
		t.streamOutcome = "client_canceled"
	case committed:
		t.streamOutcome = "upstream_interrupted"
	default:
		t.streamOutcome = "failed_before_stream"
	}
}

func elapsedRequestMS(started, observed time.Time) *int64 {
	if observed.IsZero() {
		return nil
	}
	value := max(int64(0), observed.Sub(started).Milliseconds())
	return &value
}

// Called only after the downstream write and flush both succeeded.
func (t *streamDeliveryTiming) observeChatVisibility(visible bool) {
	if visible && t != nil && t.firstVisibleText.IsZero() {
		t.firstVisibleText = time.Now()
	}
}

func (t *streamDeliveryTiming) observeChatForward(data []byte) {
	if t == nil || !t.firstVisibleText.IsZero() {
		return
	}
	forwarded := time.Now()
	if _, _, visible := streamEventSignals(data); visible {
		t.firstVisibleText = forwarded
	}
}

func nativeResponsesValidTimingEvent(event, declared string) bool {
	if event == "" {
		return false
	}
	for _, kind := range []string{event, declared} {
		switch strings.TrimPrefix(strings.ToLower(strings.TrimSpace(kind)), "response.") {
		case "ping", "heartbeat", "keepalive", "keep_alive", "keep-alive":
			return false
		}
	}
	return true
}

type nativeVisiblePart struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Refusal string `json:"refusal"`
}

func (p nativeVisiblePart) visible() bool {
	return p.Type == "output_text" && p.Text != "" || p.Type == "refusal" && p.Refusal != ""
}

type nativeVisibleItem struct {
	Type    string              `json:"type"`
	Role    string              `json:"role"`
	Content []nativeVisiblePart `json:"content"`
}

func (i nativeVisibleItem) visible() bool {
	if i.Type != "message" || i.Role != "assistant" {
		return false
	}
	for _, part := range i.Content {
		if part.visible() {
			return true
		}
	}
	return false
}

func nativeResponsesVisibleText(event string, root, object map[string]json.RawMessage) bool {
	switch event {
	case "response.output_text.delta", "response.refusal.delta":
		return nativeResponsesString(root["delta"]) != ""
	case "response.output_text.done":
		return nativeResponsesString(root["text"]) != ""
	case "response.refusal.done":
		return nativeResponsesString(root["refusal"]) != ""
	case "response.content_part.added", "response.content_part.done":
		var part nativeVisiblePart
		return json.Unmarshal(root["part"], &part) == nil && part.visible()
	case "response.output_item.added", "response.output_item.done":
		var item nativeVisibleItem
		return json.Unmarshal(root["item"], &item) == nil && item.visible()
	case "response.completed", "response.incomplete", "response.failed":
		var output []nativeVisibleItem
		if json.Unmarshal(object["output"], &output) == nil {
			for _, item := range output {
				if item.visible() {
					return true
				}
			}
		}
	}
	return false
}

func (t *requestTelemetry) save(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO request_telemetry(request_id,endpoint,delivery_mode,stream_outcome,first_event_ms,first_visible_text_ms)
SELECT id,?,?,NULLIF(?,''),?,? FROM request_logs WHERE id=?
ON CONFLICT(request_id) DO UPDATE SET endpoint=excluded.endpoint,delivery_mode=excluded.delivery_mode,
  stream_outcome=excluded.stream_outcome,first_event_ms=excluded.first_event_ms,first_visible_text_ms=excluded.first_visible_text_ms`,
		t.endpoint, t.deliveryMode, t.streamOutcome, nullableI64(t.firstEvent), nullableI64(t.firstVisibleText), id)
	return err
}
