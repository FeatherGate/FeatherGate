package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

const probePolicyOn = `{"catalog_enabled":false,"text_enabled":true,"daily_limit":1000,"incident_limit":32}`

func probeSettingsRequest(t *testing.T, server *Server, body string, want healthProbeSettings) string {
	t.Helper()
	w := memoryAdminCall(server, memorySettingsPath, body)
	var response struct {
		HealthProbes healthProbePatch `json:"health_probes"`
		Revision     string           `json:"revision"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Revision == "" ||
		response.HealthProbes.settings == nil || *response.HealthProbes.settings != want {
		t.Fatalf("settings with health_probes: %d %s", w.Code, w.Body)
	}
	got, err := readHealthProbeSettings(t.Context(), server.store.db)
	if err != nil || got != want {
		t.Fatalf("scheduler saw %+v, want %+v: %v", got, want, err)
	}
	return response.Revision
}

func TestHealthProbePolicySettings(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	s := testServer(t, store)
	memorySettingsSession(t, s)
	defaults := healthProbeSettings{true, false, 30, 8}
	enabled := healthProbeSettings{false, true, 1000, 32}
	rev := probeSettingsRequest(t, s, "", defaults)
	var rows int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM settings WHERE key='health_probes'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("reading defaults wrote %d rows: %v", rows, err)
	}
	body := fmt.Sprintf(`{"revision":%q,"health_probes":%s}`, rev, probePolicyOn)
	saved := probeSettingsRequest(t, s, body, enabled)
	if saved == rev || probeSettingsRequest(t, s, "", enabled) != saved {
		t.Fatal("probe policy must participate in the settings revision")
	}
	if w := memoryAdminCall(s, memorySettingsPath, body); w.Code != 409 || memoryResponseCode(w.Body.Bytes()) != "config_conflict" {
		t.Fatalf("stale probe update: %d %s", w.Code, w.Body)
	}
	legacy := probeSettingsRequest(t, s, `{"timeouts":{"connect":17}}`, enabled)
	if legacy == saved || store.runtimeTimeouts().Connect != 17 {
		t.Fatal("legacy patch did not preserve policy while saving its own fields")
	}
	s.CloseUpstreams()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	restarted := testServer(t, reopened)
	if got := probeSettingsRequest(t, restarted, "", enabled); got != legacy {
		t.Fatal("reopening the same database changed the settings revision")
	}
	body = fmt.Sprintf(`{"revision":%q,"health_probes":{"catalog_enabled":true,"text_enabled":false,"daily_limit":1,"incident_limit":1},"retention":{"metadata_days":17}}`, legacy)
	probeSettingsRequest(t, restarted, body, healthProbeSettings{true, false, 1, 1})
	if got := mustSettings(t, restarted, ""); got.Retention["metadata_days"] != 17 {
		t.Fatal("valid combined update was not committed")
	}
}

func TestHealthProbePolicyStrictAndAtomic(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	memorySettingsSession(t, s)
	defaults := healthProbeSettings{true, false, 30, 8}
	rev := probeSettingsRequest(t, s, "", defaults)
	replace := func(from, to string) string { return strings.Replace(probePolicyOn, from, to, 1) }
	bad := []string{
		`{"health_probes":` + probePolicyOn + `}`,
		fmt.Sprintf(`{"revision":%q,"health_probes":%s,"health_probes":%s}`, rev, probePolicyOn, probePolicyOn),
		fmt.Sprintf(`{"revision":%q,"health_probes":%s} {}`, rev, probePolicyOn),
	}
	for _, raw := range []string{
		"null", "true", "[]", "{}",
		replace(`"catalog_enabled":false,`, ""), replace(`"text_enabled":true,`, ""),
		replace(`"daily_limit":1000,`, ""), replace(`,"incident_limit":32`, ""),
		replace("false", "null"), replace("true", "1"), replace("true", `"true"`),
		replace("text_enabled", "TEXT_ENABLED"), replace("true", `true,"extra":1`),
		replace("true", `true,"text_enabled":false`), replace("32", "null"),
		replace("1000", "0"), replace("1000", "1001"), replace("1000", "2.5"),
		replace("32", "0"), replace("32", "33"), replace("32", `"8"`),
	} {
		bad = append(bad, fmt.Sprintf(`{"revision":%q,"health_probes":%s,"timeouts":{"connect":14}}`, rev, raw))
	}
	for _, body := range bad {
		if w := memoryAdminCall(s, memorySettingsPath, body); w.Code != 400 {
			t.Fatalf("invalid policy returned %d: %s", w.Code, body)
		}
	}
	if _, err := store.db.Exec(`CREATE TRIGGER reject_policy BEFORE INSERT ON settings WHEN NEW.key='health_probes'
		BEGIN SELECT RAISE(ABORT, 'synthetic failure'); END`); err != nil {
		t.Fatal(err)
	}
	wasPrivate := s.gateway.allowPrivate()
	body := fmt.Sprintf(`{"revision":%q,"health_probes":%s,"timeouts":{"connect":21},"memory_limit_mib":64,"allow_private_upstreams":%t}`, rev, probePolicyOn, !wasPrivate)
	if w := memoryAdminCall(s, memorySettingsPath, body); w.Code != 500 {
		t.Fatalf("failed policy insert: %d %s", w.Code, w.Body)
	}
	if probeSettingsRequest(t, s, "", defaults) != rev || store.runtimeTimeouts().Connect != 10 ||
		s.memory.Snapshot().LimitMiB != 0 || s.gateway.allowPrivate() != wasPrivate {
		t.Fatal("rejected settings changed persisted or live values")
	}
}

func TestHealthProbePolicyNotPortable(t *testing.T) {
	source := testServer(t, testStore(t))
	memorySettingsSession(t, source)
	before := mustSettings(t, source, "")
	probeSettingsRequest(t, source, fmt.Sprintf(`{"revision":%q,"health_probes":%s}`, before.Revision, probePolicyOn), healthProbeSettings{false, true, 1000, 32})
	exported := memoryExportHTTP(t, source, 0)
	if strings.Contains(exported, "health_probes") {
		t.Fatal("export included a machine-local probe policy")
	}
	dst := testServer(t, testStore(t))
	memorySettingsSession(t, dst)
	revision := previewImportSettings(t, dst, exported, "[]")
	raw := `{"version":1,"settings":{"health_probes":` + probePolicyOn + `}}`
	w := httptest.NewRecorder()
	dst.adminConfigImportPreview(w, httptest.NewRequest("POST", "/admin/api/config/import/preview", strings.NewReader(raw)))
	if w.Code != 400 || memoryApplyHTTP(dst, raw, revision).Code != 400 {
		t.Fatal("import accepted a probe policy")
	}
	applyImportSettings(t, dst, exported, revision, 200)
	probeSettingsRequest(t, dst, "", healthProbeSettings{true, false, 30, 8})
	legacy := `{"version":1,"settings":{}}`
	applyImportSettings(t, source, legacy, previewImportSettings(t, source, legacy, "[]"), 200)
	probeSettingsRequest(t, source, "", healthProbeSettings{false, true, 1000, 32})
}

func TestHealthProbePolicyConcurrencyAndInvalidStorage(t *testing.T) {
	store := testStore(t)
	a, b := testServer(t, store), testServer(t, store)
	rev := mustSettings(t, a, "").Revision
	raceSettingsWrites(t, a, b, fmt.Sprintf(`{"revision":%q,"health_probes":%s}`, rev, probePolicyOn))
	if _, err := store.db.Exec(`UPDATE settings SET value_json='{"text_enabled":true}' WHERE key='health_probes'`); err != nil {
		t.Fatal(err)
	}
	tx, err := store.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if policy, err := readHealthProbeSettings(t.Context(), tx); err == nil || policy.TextEnabled || policy.CatalogEnabled {
		t.Fatalf("malformed stored policy authorized a probe: %+v %v", policy, err)
	}
}
