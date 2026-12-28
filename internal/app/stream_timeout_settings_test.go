package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func assertCanonicalTimeouts(t *testing.T, values, want map[string]int) {
	t.Helper()
	if !reflect.DeepEqual(values, want) {
		t.Fatalf("timeouts=%+v want=%+v", values, want)
	}
}

func TestStreamTimeoutSettingsLegacyDefaultsReadOnly(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	ctx := context.Background()
	legacy := map[string]int{"connect": 10, "first_token": 60, "total": 180, "stream_total": 1800}
	if err := store.PutSetting(ctx, "timeouts", legacy); err != nil {
		t.Fatal(err)
	}
	before := mustConfigRevision(t, store)
	w := httptest.NewRecorder()
	s.adminSettingsGet(w, httptest.NewRequest("GET", "/", nil))
	var doc settingsDocument
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || w.Code != 200 {
		t.Fatalf("GET %d: %s (%v)", w.Code, w.Body.String(), err)
	}
	want := map[string]int{"connect": 10, "failover_after": 60, "max_duration": 0, "stream_idle": 300, "request_body": 300}
	assertCanonicalTimeouts(t, doc.Timeouts, want)
	exported, err := s.exportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertCanonicalTimeouts(t, exported.Settings.Timeouts, want)
	var effective timeoutSettings
	if err := store.GetSetting(ctx, "timeouts", &effective); err != nil || effective.FailoverAfter != 60 || effective.MaxDuration != 0 || effective.StreamIdle != 300 {
		t.Fatalf("runtime legacy decode: %+v %v", effective, err)
	}
	if after := mustConfigRevision(t, store); before != after {
		t.Fatalf("read changed persisted revision: %s -> %s", before, after)
	}
	var raw map[string]int
	if err := store.GetSetting(ctx, "timeouts", &raw); err != nil {
		t.Fatal(err)
	}
	assertCanonicalTimeouts(t, raw, legacy)
}

func TestStreamTimeoutSettingsSaveAndLegacyOmission(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	ctx := context.Background()
	if err := store.PutSetting(ctx, "timeouts", map[string]int{"connect": 10, "first_token": 60, "total": 241, "stream_total": 2468}); err != nil {
		t.Fatal(err)
	}
	update := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.adminSettingsUpdate(w, httptest.NewRequest("PATCH", "/", strings.NewReader(body)))
		return w
	}
	for _, body := range []string{
		`{"timeouts":{"connect":11,"failover_after":62,"max_duration":86400,"stream_idle":721,"request_body":401},"retention":{"metadata_days":365}}`,
		`{"timeouts":{"connect":12,"first_token":63,"total":1,"stream_total":2}}`,
	} {
		w := update(body)
		if w.Code != 200 {
			t.Fatalf("save %d: %s", w.Code, w.Body.String())
		}
		var response settingsDocument
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Timeouts) != 5 {
			t.Fatalf("save response must contain canonical fields: %s (%v)", w.Body.String(), err)
		}
	}
	exported, err := s.exportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertCanonicalTimeouts(t, exported.Settings.Timeouts, map[string]int{"connect": 12, "failover_after": 63, "max_duration": 86400, "stream_idle": 721, "request_body": 401})
	var stored map[string]int
	if err := store.GetSetting(ctx, "timeouts", &stored); err != nil || stored["first_token"] != 63 || stored["total"] != 241 || stored["stream_total"] != 2468 {
		t.Fatalf("save changed rollback limits: %+v %v", stored, err)
	}
	if w := update(`{"timeouts":{"connect":10,"failover_after":65,"first_token":3,"max_duration":null,"stream_idle":1},"retention":{"metadata_days":365}}`); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if err := store.GetSetting(ctx, "timeouts", &stored); err != nil || stored["max_duration"] != 0 || stored["first_token"] != 65 || stored["request_body"] != 401 {
		t.Fatalf("unlimited/new-key precedence not retained: %+v %v", stored, err)
	}
}

func TestStreamTimeoutSettingsImportPreservesOmittedFields(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	if err := store.PutSetting(ctx, "timeouts", map[string]int{"connect": 10, "first_token": 60, "total": 210, "stream_idle": 88, "stream_total": 2000, "max_duration": 345, "request_body": 456}); err != nil {
		t.Fatal(err)
	}
	legacyDocument := func() configDocument {
		return configDocument{Version: 1, Settings: settingsDocument{Timeouts: map[string]int{"connect": 11, "first_token": 61, "total": 181, "stream_total": 3}}}
	}
	before := mustConfigRevision(t, store)
	preview, err := store.previewConfigImport(ctx, legacyDocument(), false)
	if err != nil {
		t.Fatal(err)
	}
	if got := mustConfigRevision(t, store); got != before {
		t.Fatal("preview persisted normalized settings")
	}
	if _, err := store.applyConfigImport(ctx, preview["revision"].(string), legacyDocument(), nil, false); err != nil {
		t.Fatal(err)
	}
	var got map[string]int
	if err := store.GetSetting(ctx, "timeouts", &got); err != nil || got["stream_idle"] != 88 || got["stream_total"] != 2000 || got["total"] != 210 || got["max_duration"] != 345 || got["request_body"] != 456 || got["failover_after"] != 61 || got["first_token"] != 61 {
		t.Fatalf("import reset values: %+v %v", got, err)
	}
	before = mustConfigRevision(t, store)
	preview, err = store.previewConfigImport(ctx, configDocument{Version: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.applyConfigImport(ctx, preview["revision"].(string), configDocument{Version: 1}, nil, false); err != nil {
		t.Fatal(err)
	}
	if after := mustConfigRevision(t, store); before != after {
		t.Fatal("partial import without settings changed configuration")
	}
}

func TestStreamTimeoutSettingsValidation(t *testing.T) {
	for _, key := range []string{"connect", "failover_after", "first_token", "stream_idle", "request_body", "max_duration"} {
		min, max := 1, 3600
		if key == "max_duration" {
			min, max = 0, 86400
		}
		for _, value := range []int{min - 1, min, max, max + 1} {
			t.Run(fmt.Sprintf("%s=%d", key, value), func(t *testing.T) {
				doc := settingsDocument{Timeouts: map[string]int{key: value}, Retention: map[string]int{"metadata_days": 365}}
				for _, partial := range []bool{false, true} {
					if err := validateSettings(doc, partial); (err == nil) != (value >= min && value <= max) {
						t.Fatalf("partial=%v: %v", partial, err)
					}
				}
			})
		}
	}
	if err := validateTimeouts(map[string]int{"failover_after": 50, "first_token": -1, "total": -1, "stream_total": 100000}); err != nil {
		t.Fatalf("ignored legacy fields must not restrict canonical settings: %v", err)
	}
}

func TestStreamTimeoutSettingsMissingRowAndExportRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	s := testServer(t, store)
	if _, err := store.db.ExecContext(ctx, `DELETE FROM settings WHERE key='timeouts'`); err != nil {
		t.Fatal(err)
	}
	legacy := settingsDocument{Timeouts: map[string]int{"connect": 10, "first_token": 60, "total": 999, "stream_total": 9999}, Retention: map[string]int{"metadata_days": 365}}
	if err := store.updateSettings(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	var stored map[string]int
	if err := store.GetSetting(ctx, "timeouts", &stored); err != nil || stored["total"] != 180 || stored["stream_total"] != 1800 {
		t.Fatalf("missing row rollback defaults: %+v %v", stored, err)
	}
	exported, err := s.exportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertCanonicalTimeouts(t, exported.Settings.Timeouts, map[string]int{"connect": 10, "failover_after": 60, "max_duration": 0, "stream_idle": 300, "request_body": 300})
	exported.Settings.Timeouts["stream_idle"] = 91
	exported.Settings.Timeouts["max_duration"] = 1234
	encoded, err := json.Marshal(exported)
	if err != nil {
		t.Fatal(err)
	}
	var imported configDocument
	if err = json.Unmarshal(encoded, &imported); err != nil {
		t.Fatal(err)
	}
	destination := testStore(t)
	if err := destination.PutSetting(ctx, "timeouts", map[string]int{"total": 456, "stream_total": 4567}); err != nil {
		t.Fatal(err)
	}
	preview, err := destination.previewConfigImport(ctx, imported, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = destination.applyConfigImport(ctx, preview["revision"].(string), imported, nil, false); err != nil {
		t.Fatal(err)
	}
	result, err := testServer(t, destination).exportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertCanonicalTimeouts(t, result.Settings.Timeouts, exported.Settings.Timeouts)
	if err := destination.GetSetting(ctx, "timeouts", &stored); err != nil || stored["total"] != 456 || stored["stream_total"] != 4567 || stored["first_token"] != 60 {
		t.Fatalf("round trip lost destination rollback values: %+v %v", stored, err)
	}
}

func TestTimeoutSettingsDecodeDefaultsAndNewKeyPrecedence(t *testing.T) {
	for _, raw := range []string{`{}`, `{"total":180,"stream_total":1800}`, `{"failover_after":120,"first_token":8,"max_duration":null}`} {
		var got timeoutSettings
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatal(err)
		}
		want := timeoutSettings{Connect: 10, FailoverAfter: 120, MaxDuration: 0, StreamIdle: 300, RequestBody: 300}
		if got != want {
			t.Fatalf("decode %s: %+v want %+v", raw, got, want)
		}
	}
}

func TestRouteTimeoutValidationSeparateDurationRange(t *testing.T) {
	for _, value := range []int{0, 1, 3600, 3601, 86400, 86401} {
		in := RouteInput{ProviderModelID: 1, Alias: "timeout-test", TotalTimeoutSec: &value}
		if err := validateRouteInput(in); (err == nil) != (value >= 1 && value <= 86400) {
			t.Fatalf("total_timeout_sec=%d: %v", value, err)
		}
		in.TotalTimeoutSec = nil
		in.ConnectTimeoutSec = &value
		if err := validateRouteInput(in); (err == nil) != (value >= 1 && value <= 3600) {
			t.Fatalf("connect_timeout_sec=%d: %v", value, err)
		}
		in.ConnectTimeoutSec, in.FirstTokenTimeoutSec = nil, &value
		if err := validateRouteInput(in); (err == nil) != (value >= 1 && value <= 3600) {
			t.Fatalf("first_token_timeout_sec=%d: %v", value, err)
		}
	}
}
