package app

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func previewImportSettings(t *testing.T, s *Server, raw, expected string) string {
	t.Helper()
	w := httptest.NewRecorder()
	s.adminConfigImportPreview(w, httptest.NewRequest("POST", "/admin/api/config/import/preview", strings.NewReader(raw)))
	var got struct {
		Revision               string
		Add, Modify, Conflicts []string
		Changes                []any `json:"settings_changes"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Revision == "" || len(got.Add)+len(got.Modify)+len(got.Conflicts) != 0 {
		t.Fatalf("unexpected preview: %d %s", w.Code, w.Body)
	}
	var want []any
	if err := json.Unmarshal([]byte(expected), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Changes, want) {
		t.Errorf("settings changes: got %s, want %s", w.Body, expected)
	}
	return got.Revision
}

func applyImportSettings(t *testing.T, s *Server, raw, revision string, status int) {
	t.Helper()
	w := httptest.NewRecorder()
	body := fmt.Sprintf(`{"revision":%q,"config":%s}`, revision, raw)
	s.adminConfigImportApply(w, httptest.NewRequest("POST", "/admin/api/config/import/apply", strings.NewReader(body)))
	if w.Code != status {
		t.Fatalf("apply: got %d %s, want %d", w.Code, w.Body, status)
	}
}

func TestImportSettingsPreviewRetentionOnly(t *testing.T) {
	s := testServer(t, testStore(t))
	before := mustSettings(t, s, `{"retention":{"metadata_days":63},"allow_private_upstreams":true}`)
	raw := `{"version":1,"settings":{"retention":{"metadata_days":45}}}`
	revision := previewImportSettings(t, s, raw, `[{"field":"retention.metadata_days","current":63,"incoming":45}]`)
	if mustSettings(t, s, "").Revision != before.Revision {
		t.Fatal("preview mutated settings")
	}
	applyImportSettings(t, s, raw, revision, 200)
	before.Retention["metadata_days"] = 45
	if got := mustSettings(t, s, ""); !reflect.DeepEqual(got.settingsDocument, before.settingsDocument) {
		t.Fatalf("partial import changed unrelated settings: %+v", got)
	}
	previewImportSettings(t, s, raw, "[]")
}

func TestImportSettingsPreviewPolicyPresence(t *testing.T) {
	s := testServer(t, testStore(t))
	s.gateway.setAllowPrivate(true)
	const omitted = `{"version":1}`
	const disable = `{"version":1,"settings":{"allow_private_upstreams":false}}`
	const enable = `{"version":1,"settings":{"allow_private_upstreams":true}}`
	keep := previewImportSettings(t, s, omitted, "[]")
	off := previewImportSettings(t, s, disable, `[{"field":"allow_private_upstreams","current":true,"incoming":false}]`)
	applyImportSettings(t, s, disable, keep, 409)
	applyImportSettings(t, s, omitted, off, 409)
	applyImportSettings(t, s, omitted, keep, 200)
	if !s.gateway.allowPrivate() {
		t.Error("omitted policy disabled private upstreams")
	}
	applyImportSettings(t, s, disable, off, 200)
	if s.gateway.allowPrivate() {
		t.Fatal("explicit false ignored")
	}
	previewImportSettings(t, s, disable, "[]")
	on := previewImportSettings(t, s, enable, `[{"field":"allow_private_upstreams","current":false,"incoming":true}]`)
	applyImportSettings(t, s, enable, on, 200)
	if !s.gateway.allowPrivate() {
		t.Fatal("explicit true ignored")
	}
}

func TestImportSettingsPreviewExportIncludesFalse(t *testing.T) {
	s := testServer(t, testStore(t))
	s.gateway.setAllowPrivate(false)
	w := httptest.NewRecorder()
	s.adminConfigExport(w, httptest.NewRequest("GET", "/admin/api/config/export", nil))
	if w.Code != 200 {
		t.Fatalf("export: %d %s", w.Code, w.Body)
	}
	s.gateway.setAllowPrivate(true)
	raw := w.Body.String()
	revision := previewImportSettings(t, s, raw, `[{"field":"allow_private_upstreams","current":true,"incoming":false}]`)
	applyImportSettings(t, s, raw, revision, 200)
	if s.gateway.allowPrivate() {
		t.Fatal("round trip lost explicit false")
	}
}

func TestImportSettingsPreviewRejectsUnknownFields(t *testing.T) {
	s := testServer(t, testStore(t))
	for _, raw := range []string{
		`{"version":1,"unknown":true}`,
		`{"version":1,"settings":{"allow_private_upstream":true}}`,
	} {
		w := httptest.NewRecorder()
		s.adminConfigImportPreview(w, httptest.NewRequest("POST", "/admin/api/config/import/preview", strings.NewReader(raw)))
		if w.Code != 400 {
			t.Fatalf("unknown field in %s: %d %s", raw, w.Code, w.Body)
		}
	}
}

func TestImportSettingsPreviewEffectiveValues(t *testing.T) {
	s := testServer(t, testStore(t))
	current := mustSettings(t, s, `{"timeouts":{"connect":10,"failover_after":12,"stream_idle":57,"max_duration":31,"request_body":123},"retention":{"metadata_days":63,"max_error_bytes":111},"allow_private_upstreams":false}`)
	raw := `{"version":1,"settings":{"timeouts":{"connect":22,"first_token":7,"total":8,"stream_total":9,"max_duration":null},"retention":{"metadata_days":63,"max_error_bytes":222,"extra":0},"allow_private_upstreams":true}}`
	revision := previewImportSettings(t, s, raw, `[
		{"field":"allow_private_upstreams","current":false,"incoming":true},
		{"field":"retention.extra","current":null,"incoming":0},
		{"field":"retention.max_error_bytes","current":111,"incoming":222},
		{"field":"timeouts.connect","current":10,"incoming":22},
		{"field":"timeouts.failover_after","current":12,"incoming":7},
		{"field":"timeouts.max_duration","current":31,"incoming":0}
	]`)
	applyImportSettings(t, s, raw, revision, 200)
	current.Timeouts["connect"], current.Timeouts["failover_after"], current.Timeouts["max_duration"] = 22, 7, 0
	current.Retention["max_error_bytes"], current.Retention["extra"] = 222, 0
	got := mustSettings(t, s, "")
	if !maps.Equal(got.Timeouts, current.Timeouts) || !maps.Equal(got.Retention, current.Retention) || !got.AllowPrivateUpstreams {
		t.Fatalf("applied settings differ from preview: %+v", got)
	}
	previewImportSettings(t, s, raw, "[]")
}
