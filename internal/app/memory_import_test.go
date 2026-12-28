package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

func memoryApplyHTTP(s *Server, raw, revision string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	body := fmt.Sprintf(`{"revision":%q,"config":%s}`, revision, raw)
	s.adminConfigImportApply(w, httptest.NewRequest("POST", "/admin/api/config/import/apply", strings.NewReader(body)))
	return w
}

func TestMemoryImportPresenceAndPreviewBinding(t *testing.T) {
	s := testServer(t, testStore(t))
	m := useMemoryLimit(t, s, 0)
	const omitted = `{"version":1,"settings":{}}`
	const automatic = `{"version":1,"settings":{"memory_limit_mib":0}}`
	const manual = `{"version":1,"settings":{"memory_limit_mib":96}}`

	// Even on a fresh installation with identical effective values, a
	// preview for omission must not authorize a reset, or vice versa.
	keep := previewImportSettings(t, s, omitted, "[]")
	reset := previewImportSettings(t, s, automatic, "[]")
	if keep == reset {
		t.Fatal("explicit automatic sizing and omission share a preview")
	}
	requireImportError(t, memoryApplyHTTP(s, automatic, keep), 409, "config_changed")
	requireImportError(t, memoryApplyHTTP(s, omitted, reset), 409, "config_changed")
	applyImportSettings(t, s, omitted, keep, 200)
	var rows int
	if err := s.store.DB().QueryRow("SELECT count(*) FROM settings WHERE key='memory_limit_mib'").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("missing field created %d rows: %v", rows, err)
	}
	manualPreview := previewImportSettings(t, s, manual, `[{"field":"memory_limit_mib","current":0,"incoming":96}]`)
	if m.Snapshot().LimitMiB != 0 {
		t.Fatal("preview published the target")
	}
	applyImportSettings(t, s, manual, manualPreview, 200)
	if got := m.Snapshot(); s.memory != m || got.LimitMiB != 96 || got.LimitBytes != 96<<20 || got.Source != "manual" {
		t.Fatalf("import did not update the serving controller: %+v", got)
	}
	previewImportSettings(t, s, manual, "[]")
	keep = previewImportSettings(t, s, omitted, "[]")
	reset = previewImportSettings(t, s, automatic, `[{"field":"memory_limit_mib","current":96,"incoming":0}]`)
	requireImportError(t, memoryApplyHTTP(s, automatic, keep), 409, "config_changed")
	requireImportError(t, memoryApplyHTTP(s, omitted, reset), 409, "config_changed")
	applyImportSettings(t, s, omitted, keep, 200)
	if m.Snapshot().LimitMiB != 96 {
		t.Fatal("legacy import reset the manual limit")
	}
	applyImportSettings(t, s, automatic, reset, 200)
	if got := m.Snapshot(); s.memory != m || got.LimitMiB != 0 || got.Source != "fallback" || got.LimitBytes != 256<<20 {
		t.Fatalf("automatic sizing not restored: %+v", got)
	}
}

func memoryExportHTTP(t *testing.T, s *Server, want int64) string {
	t.Helper()
	w := httptest.NewRecorder()
	s.adminConfigExport(w, httptest.NewRequest("GET", "/admin/api/config/export", nil))
	var doc map[string]json.RawMessage
	var settings map[string]json.RawMessage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &doc) != nil || string(doc["version"]) != "1" ||
		json.Unmarshal(doc["settings"], &settings) != nil || string(settings["memory_limit_mib"]) != fmt.Sprint(want) {
		t.Fatalf("export HTTP %d, memory_limit_mib=%s, want %d", w.Code, settings["memory_limit_mib"], want)
	}
	// The empty fixture has no resource names or labels. Require the
	// portable schema even when the source has real-looking host readings.
	for field := range doc {
		switch field {
		case "version", "exported_at", "providers", "routes", "model_groups", "api_keys", "settings":
		default:
			t.Fatalf("unexpected top-level export field %q", field)
		}
	}
	for field := range settings {
		switch field {
		case "allow_private_upstreams", "timeouts", "retention", "memory_limit_mib":
		default:
			t.Fatalf("unexpected exported setting %q", field)
		}
	}
	return w.Body.String()
}

func TestMemoryImportPortableExport(t *testing.T) {
	src := testServer(t, testStore(t))
	src.store.closeMemoryController(src.memory)
	src.memory = src.store.newMemoryController(admission.Options{Sampler: func() admission.Sample {
		return admission.Sample{HostTotal: 1000 * admission.MiB, CgroupLimit: 300 * admission.MiB, RSS: 7 * admission.MiB}
	}})
	automatic := memoryExportHTTP(t, src, 0)
	const manual = `{"version":1,"settings":{"memory_limit_mib":1048576}}`
	revision := previewImportSettings(t, src, manual, `[{"field":"memory_limit_mib","current":0,"incoming":1048576}]`)
	applyImportSettings(t, src, manual, revision, 200)
	if got := src.memory.Snapshot(); !got.Clamped || got.Source != "cgroup" || got.LimitBytes != 270*admission.MiB || got.LimitMiB != 1048576 {
		t.Fatalf("source did not apply its local limit: %+v", got)
	}
	exported := memoryExportHTTP(t, src, 1048576)
	dst := testServer(t, testStore(t))
	m := useMemoryLimit(t, dst, 0)
	revision = previewImportSettings(t, dst, exported, `[{"field":"memory_limit_mib","current":0,"incoming":1048576}]`)
	applyImportSettings(t, dst, exported, revision, 200)
	if got := m.Snapshot(); got.Clamped || got.Source != "manual" || got.LimitBytes != 1048576*admission.MiB {
		t.Fatalf("destination inherited the source's clamp: %+v", got)
	}
	var stored string
	if err := dst.store.DB().QueryRow("SELECT value_json FROM settings WHERE key='memory_limit_mib'").Scan(&stored); err != nil || stored != "1048576" {
		t.Fatalf("stored value=%q, err=%v", stored, err)
	}
	// An older v1 export can still update other settings without altering
	// the current target. A new explicit zero resets it on the same server.
	old := `{"version":1,"settings":{"timeouts":{"connect":27}}}`
	revision = previewImportSettings(t, dst, old, `[{"field":"timeouts.connect","current":10,"incoming":27}]`)
	applyImportSettings(t, dst, old, revision, 200)
	if m.Snapshot().LimitMiB != 1048576 || dst.store.runtimeTimeouts().Connect != 27 {
		t.Fatal("legacy import lost the target or the requested timeout")
	}
	memoryExportHTTP(t, dst, 1048576)
	revision = previewImportSettings(t, dst, automatic, `[{"field":"memory_limit_mib","current":1048576,"incoming":0},{"field":"timeouts.connect","current":27,"incoming":10}]`)
	applyImportSettings(t, dst, automatic, revision, 200)
	if m.Snapshot().LimitMiB != 0 || dst.store.runtimeTimeouts().Connect != 10 {
		t.Fatal("automatic export did not restore effective settings")
	}
	memoryExportHTTP(t, dst, 0)
}

func TestMemoryImportRevisionTracksSettingsOnly(t *testing.T) {
	s := testServer(t, testStore(t))
	m := useMemoryLimit(t, s, 0)
	const raw = `{"version":1,"settings":{"memory_limit_mib":32}}`
	const changes = `[{"field":"memory_limit_mib","current":0,"incoming":32}]`
	before := mustSettings(t, s, "").Revision
	revision := previewImportSettings(t, s, raw, changes)
	active, err := m.Begin(t.Context(), admission.Execute, admission.Plan{Growth: 48 * admission.MiB})
	if err != nil {
		t.Fatal(err)
	}
	defer active.Release()
	if previewImportSettings(t, s, raw, changes) != revision || mustSettings(t, s, "").Revision != before {
		t.Fatal("an in-flight request changed a settings or import revision")
	}
	applyImportSettings(t, s, raw, revision, 200)
	var settings struct {
		Limit    *int64             `json:"memory_limit_mib"`
		Memory   admission.Snapshot `json:"memory"`
		Revision string             `json:"revision"`
	}
	w := requestSettings(s, "")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &settings) != nil || settings.Limit == nil || *settings.Limit != 32 ||
		settings.Memory.LimitBytes != 32*admission.MiB || settings.Memory.Active != 1 || settings.Memory.ReservedBytes != 48*admission.MiB ||
		settings.Revision == "" || settings.Revision == before || s.memory != m {
		t.Fatalf("settings did not publish the new target with the old lease: %+v", settings)
	}
	active.Release()
	if m.Snapshot().CommittedBytes != 0 {
		t.Fatal("release missed the original manager")
	}
	const next = `{"version":1,"settings":{"memory_limit_mib":128}}`
	stale := previewImportSettings(t, s, next, `[{"field":"memory_limit_mib","current":32,"incoming":128}]`)
	mustSettings(t, s, `{"memory_limit_mib":64}`)
	requireImportError(t, memoryApplyHTTP(s, next, stale), 409, "config_changed")
	if m.Snapshot().LimitMiB != 64 {
		t.Fatal("stale import replaced the current target")
	}
	memoryExportHTTP(t, s, 64)
}

func TestMemoryImportRejectsInvalidLimits(t *testing.T) {
	s := testServer(t, testStore(t))
	m := useMemoryLimit(t, s, 0)
	before := mustSettings(t, s, `{"memory_limit_mib":96}`).Revision
	keep := previewImportSettings(t, s, `{"version":1,"settings":{}}`, "[]")
	for _, value := range []string{"null", "false", `"32"`, "[]", "{}", "-1", "1", "31", "32.5", "1048577", "18446744073709551616"} {
		t.Run(value, func(t *testing.T) {
			raw := fmt.Sprintf(`{"version":1,"settings":{"memory_limit_mib":%s}}`, value)
			w := httptest.NewRecorder()
			s.adminConfigImportPreview(w, httptest.NewRequest("POST", "/admin/api/config/import/preview", strings.NewReader(raw)))
			if w.Code != 400 {
				t.Fatalf("invalid preview returned %d", w.Code)
			}
			applyImportSettings(t, s, raw, keep, 400)
			if mustSettings(t, s, "").Revision != before || m.Snapshot().LimitMiB != 96 {
				t.Fatal("invalid input changed the stored or live target")
			}
		})
	}
}

func TestMemoryImportCommitFailure(t *testing.T) {
	s := testServer(t, testStore(t))
	m := useMemoryLimit(t, s, 0)
	before := mustSettings(t, s, `{"memory_limit_mib":96,"allow_private_upstreams":false}`).Revision
	// Fail only at COMMIT, after every settings change can be read inside
	// the transaction. No runtime field may be published on this path.
	_, err := s.store.DB().ExecContext(t.Context(), `
		CREATE TABLE memory_parent(id INTEGER PRIMARY KEY);
		CREATE TABLE memory_child(id INTEGER REFERENCES memory_parent(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER fail_memory_commit AFTER UPDATE ON settings WHEN NEW.key='memory_limit_mib'
		BEGIN INSERT INTO memory_child VALUES(1); END;`)
	if err != nil {
		t.Fatal(err)
	}
	const raw = `{"version":1,"settings":{"memory_limit_mib":128,"allow_private_upstreams":true,"timeouts":{"connect":27}}}`
	w := httptest.NewRecorder()
	s.adminConfigImportPreview(w, httptest.NewRequest("POST", "/admin/api/config/import/preview", strings.NewReader(raw)))
	var preview struct{ Revision string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &preview) != nil || preview.Revision == "" {
		t.Fatalf("preview before deferred constraint failure returned %d", w.Code)
	}
	applyImportSettings(t, s, raw, preview.Revision, 500)
	if mustSettings(t, s, "").Revision != before || m.Snapshot().LimitMiB != 96 || s.gateway.allowPrivate() || s.store.runtimeTimeouts().Connect != 10 {
		t.Fatal("failed import published a partial configuration")
	}
	memoryExportHTTP(t, s, 96)
	if _, err = s.store.DB().ExecContext(t.Context(), "DROP TRIGGER fail_memory_commit"); err != nil {
		t.Fatal(err)
	}
	applyImportSettings(t, s, raw, preview.Revision, 200)
	if m.Snapshot().LimitMiB != 128 || !s.gateway.allowPrivate() || s.store.runtimeTimeouts().Connect != 27 {
		t.Fatal("a clean retry failed to publish all settings")
	}
}
