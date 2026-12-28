package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func importTestDocument() configDocument {
	return configDocument{
		Version:   1,
		Providers: []configProvider{{Name: "import-provider", Protocol: ProtocolOpenAI, BaseURL: "https://example.com/v1", Note: "imported note", AutoSync: true, NeedsAPIKey: true}},
		Routes:    []configRoute{{ProviderName: "import-provider", UpstreamModel: "model-one", Input: RouteInput{Alias: "import-route", Enabled: true, PublicVisible: true, CostType: "free"}}},
		Groups:    []configGroup{{Name: "import-group", Enabled: false, PublicVisible: true, RouteAliases: []string{"import-route"}}},
		Keys:      []KeyInput{{Name: "import-key", Enabled: boolp(true), PermissionMode: "selected", AllowedModels: []string{"import-group"}}},
		Settings:  settingsDocument{Timeouts: map[string]int{"connect": 2, "first_token": 7, "total": 31}, Retention: map[string]int{"metadata_days": 30}, AllowPrivateUpstreams: true},
	}
}

func applyImportRequest(t *testing.T, server *Server, revision string, doc configDocument, decisions map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"revision": revision, "config": doc, "decisions": decisions})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	server.adminConfigImportApply(w, httptest.NewRequest(http.MethodPost, "/admin/api/config/import/apply", bytes.NewReader(body)))
	return w
}

func mustConfigRevision(t *testing.T, store *Store) string {
	t.Helper()
	revision, err := store.ConfigRevision(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

func mustImportRevision(t *testing.T, store *Store, doc configDocument) string {
	t.Helper()
	preview, err := store.previewConfigImport(context.Background(), doc, false)
	if err != nil {
		t.Fatal(err)
	}
	return preview["revision"].(string)
}

func mustPreviewRevision(t *testing.T, server *Server, doc configDocument) string {
	t.Helper()
	preview, err := server.configDiff(context.Background(), doc)
	if err != nil {
		t.Fatal(err)
	}
	return preview["revision"].(string)
}

// Invalid documents may fail at preview. Bind them directly to exercise
// apply's own validation without triggering a revision conflict first.
func bindInvalidImport(t *testing.T, dbRevision string, doc configDocument, allowPrivate bool) string {
	t.Helper()
	revision, err := importRevision(dbRevision, doc, allowPrivate)
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

func requireImportError(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var body struct{ Error APIError }
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != code {
		t.Fatalf("expected %d %s, got %d %s", status, code, w.Code, w.Body.String())
	}
}

func TestConfigImportBindsPreviewToDocumentAndRuntime(t *testing.T) {
	store := testStore(t)
	server := testServer(t, store)
	server.gateway.setAllowPrivate(false)
	before := mustConfigRevision(t, store)
	doc := importTestDocument()
	revision := mustPreviewRevision(t, server, doc)
	for _, tc := range []struct {
		name   string
		change func(*configDocument)
	}{
		{"provider", func(d *configDocument) { d.Providers[0].BaseURL = "https://other.example.com" }},
		{"route", func(d *configDocument) { d.Routes[0].Input.Enabled = false }},
		{"group", func(d *configDocument) { d.Groups[0].Enabled = true }},
		{"removed group", func(d *configDocument) { d.Groups = nil; d.Keys = nil }},
		{"key", func(d *configDocument) { d.Keys[0].AllowedModels = []string{"import-route"} }},
		{"retention", func(d *configDocument) { d.Settings.Retention["metadata_days"] = 7 }},
		{"timeout", func(d *configDocument) { d.Settings.Timeouts["connect"]++ }},
		{"private policy", func(d *configDocument) { d.Settings.AllowPrivateUpstreams = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := importTestDocument()
			tc.change(&other)
			if mustPreviewRevision(t, server, other) == revision {
				t.Error("different documents received the same revision")
			}
			w := applyImportRequest(t, server, revision, other, map[string]string{"group:import-group": "import"})
			requireImportError(t, w, http.StatusConflict, "config_changed")
			if mustConfigRevision(t, store) != before || server.gateway.allowPrivate() {
				t.Fatal("mismatched document changed configuration")
			}
		})
	}
	for _, invalid := range []string{"", before} {
		requireImportError(t, applyImportRequest(t, server, invalid, doc, nil), http.StatusConflict, "config_changed")
	}
	doc.Settings.AllowPrivateUpstreams = false
	revision = mustPreviewRevision(t, server, doc)
	server.gateway.setAllowPrivate(true)
	requireImportError(t, applyImportRequest(t, server, revision, doc, nil), http.StatusConflict, "config_changed")
	if mustConfigRevision(t, store) != before || !server.gateway.allowPrivate() {
		t.Fatal("stale preview changed configuration")
	}
}

func TestConfigImportAcceptsReorderedJSON(t *testing.T) {
	store := testStore(t)
	server := testServer(t, store)
	raw := `{"settings":{"timeouts":{"stream_idle":8,"connect":4}},"model_groups":[{"enabled":true,"name":" group-A "}],"version":1}`
	w := httptest.NewRecorder()
	server.adminConfigImportPreview(w, httptest.NewRequest(http.MethodPost, "/admin/api/config/import/preview", strings.NewReader(raw)))
	var preview struct{ Revision string }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &preview) != nil || preview.Revision == "" {
		t.Fatalf("preview failed: %d %s", w.Code, w.Body.String())
	}
	doc := configDocument{Version: 1, Groups: []configGroup{{Name: "group-A", Enabled: true}}, Settings: settingsDocument{Timeouts: map[string]int{"connect": 4, "stream_idle": 8}}}
	if w = applyImportRequest(t, server, preview.Revision, doc, nil); w.Code != http.StatusOK {
		t.Fatalf("equivalent input rejected: %d %s", w.Code, w.Body.String())
	}
}

func TestConfigImportProtectsStoredProviderCredential(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	server := testServer(t, store)
	server.gateway.setAllowPrivate(false)
	const original = "fixture-current"
	p, err := store.CreateProvider(ctx, ProviderInput{Name: "import-provider", Protocol: ProtocolOpenAI, BaseURL: "https://current.example.com/v1", APIKey: original})
	if err != nil {
		t.Fatal(err)
	}
	doc := importTestDocument()
	doc.Providers = append([]configProvider{{Name: "earlier", Protocol: ProtocolOpenAI, BaseURL: "https://new.example.com/v1"}}, doc.Providers...)
	before := mustConfigRevision(t, store)
	revision := mustPreviewRevision(t, server, doc)
	decisions := map[string]string{"provider:import-provider": "import"}
	requireImportError(t, applyImportRequest(t, server, revision, doc, decisions), http.StatusBadRequest, "provider_key_required")
	if mustConfigRevision(t, store) != before || server.gateway.allowPrivate() {
		t.Fatal("rejected cross-origin change left partial changes")
	}
	decisions["provider:import-provider"] = "current"
	if w := applyImportRequest(t, server, revision, doc, decisions); w.Code != http.StatusOK {
		t.Fatalf("keeping the current provider failed: %d %s", w.Code, w.Body.String())
	}
	current, err := store.Provider(ctx, p.ID)
	if err != nil || current.BaseURL != p.BaseURL || current.APIKey != original {
		t.Fatalf("keeping provider changed its URL or credential: %v", err)
	}
}

func TestConfigExportFreshImportRoundTrip(t *testing.T) {
	ctx := context.Background()
	source := testStore(t)
	server := testServer(t, source)
	provider, err := source.CreateProviderWithModel(ctx, ProviderInput{Name: "roundtrip-provider", Protocol: ProtocolOpenAI, BaseURL: "https://example.com/v1", APIKey: "synthetic-upstream-secret", Note: "retained note", ModelOwner: stringPointer("Team-A"), AutoSync: boolp(false)}, "model-one")
	if err != nil {
		t.Fatal(err)
	}
	models, err := source.ListProviderModels(ctx, provider.ID)
	if err != nil || len(models) != 1 {
		t.Fatalf("models: %v, %v", models, err)
	}
	window, output, price := int64(32000), int64(4096), int64(19)
	connect, first, total := 3, 8, 86400
	efforts := []string{"low", "high"}
	route, err := source.CreateRoute(ctx, RouteInput{ProviderModelID: models[0].ID, Alias: "roundtrip-route", Enabled: true, PublicVisible: true, CostType: "paid", InputPriceNano: &price, OutputPriceNano: &price, CapabilityOverrides: &CapabilityOverrides{Chat: stringPointer(CapabilitySupported), Streaming: stringPointer(CapabilityUnsupported)}, ContextWindowTokens: &window, MaxOutputTokens: &output, SupportedReasoningEfforts: &efforts, ReasoningEffortMap: map[string]string{"medium": "high"}, ConnectTimeoutSec: &connect, FirstTokenTimeoutSec: &first, TotalTimeoutSec: &total})
	if err != nil {
		t.Fatal(err)
	}
	group, err := source.CreateGroup(ctx, "roundtrip-group", []int64{route.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = source.UpdateGroup(ctx, group.ID, group.Name, false, true, []int64{route.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err = source.CreateKey(ctx, KeyInput{Name: "roundtrip-key", Enabled: boolp(false), PermissionMode: "selected", AllowedModels: []string{group.Name}}, "synthetic-downstream-secret"); err != nil {
		t.Fatal(err)
	}
	if err = source.updateSettings(ctx, importTestDocument().Settings); err != nil {
		t.Fatal(err)
	}
	original, err := server.exportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	originalBytes, _ := json.Marshal(original)
	if strings.Contains(string(originalBytes), "synthetic-") {
		t.Fatal("export exposed a synthetic secret")
	}
	destination := testStore(t)
	fresh := testServer(t, destination)
	preview, err := fresh.configDiff(ctx, original)
	if err != nil {
		t.Fatal(err)
	}
	w := applyImportRequest(t, fresh, preview["revision"].(string), original, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("import: %d %s", w.Code, w.Body.String())
	}
	reexported, err := fresh.exportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	original.ExportedAt, reexported.ExportedAt = time.Time{}, time.Time{}
	if !reflect.DeepEqual(original, reexported) {
		a, _ := json.Marshal(original)
		b, _ := json.Marshal(reexported)
		t.Fatalf("export/import/export changed configuration\noriginal %s\nimported %s", a, b)
	}
	providers, _ := destination.ListProviders(ctx)
	actual, err := destination.Provider(ctx, providers[0].ID)
	if err != nil || actual.APIKey != "" || actual.Status != "pending_config" || actual.ModelOwner != "Team-A" {
		t.Fatalf("imported provider must need credentials: %+v %v", actual, err)
	}
	keys, err := destination.ListKeys(ctx)
	if err != nil || len(keys) != 1 || keys[0].Enabled {
		t.Fatalf("fresh keys must be disabled: %+v %v", keys, err)
	}
	if got := fresh.gateway.routeTimeouts(ctx, Route{}); got.FailoverAfter != 7*time.Second || got.MaxDuration != 0 {
		t.Fatalf("first-token setting not loaded: %+v", got)
	}
}

func TestConfigImportMalformedDocumentsLeaveNoChanges(t *testing.T) {
	cases := []struct {
		name      string
		mutate    func(*configDocument)
		decisions map[string]string
	}{
		{"unsupported version", func(d *configDocument) { d.Version = 2 }, nil},
		{"bad provider", func(d *configDocument) { d.Providers[0].Protocol = "unsupported" }, nil},
		{"source on incompatible protocol", func(d *configDocument) {
			d.Providers[0].Protocol = ProtocolGemini
			d.Providers[0].ModelOwner = stringPointer("team-a")
		}, nil},
		{"invalid model source", func(d *configDocument) {
			d.Providers[0].ModelOwner = stringPointer(strings.Repeat("a", maxProviderModelOwnerLength+1))
		}, nil},
		{"duplicate provider", func(d *configDocument) {
			p := d.Providers[0]
			p.Name = " " + p.Name + " "
			d.Providers = append(d.Providers, p)
		}, nil},
		{"bad model", func(d *configDocument) { d.Routes[0].UpstreamModel = " " }, nil},
		{"bad route timeout", func(d *configDocument) { v := 0; d.Routes[0].Input.TotalTimeoutSec = &v }, nil},
		{"route duration above maximum", func(d *configDocument) { v := 86401; d.Routes[0].Input.TotalTimeoutSec = &v }, nil},
		{"negative price", func(d *configDocument) { v := int64(-1); d.Routes[0].Input.InputPriceNano = &v }, nil},
		{"missing provider", func(d *configDocument) { d.Routes[0].ProviderName = "missing" }, nil},
		{"duplicate route", func(d *configDocument) { d.Routes = append(d.Routes, d.Routes[0]) }, nil},
		{"model used twice", func(d *configDocument) { r := d.Routes[0]; r.Input.Alias = "other"; d.Routes = append(d.Routes, r) }, nil},
		{"missing route", func(d *configDocument) { d.Groups[0].RouteAliases = []string{"missing"} }, nil},
		{"duplicate group route", func(d *configDocument) { d.Groups[0].RouteAliases = []string{"import-route", "import-route"} }, nil},
		{"public name conflict", func(d *configDocument) { d.Groups[0].Name = "import-route" }, nil},
		{"invalid key", func(d *configDocument) { v := 0; d.Keys[0].RPMLimit = &v }, nil},
		{"invalid global timeout", func(d *configDocument) { d.Settings.Timeouts["max_duration"] = -1 }, nil},
		{"invalid retention", func(d *configDocument) { d.Settings.Retention["metadata_days"] = 3651 }, nil},
		{"unknown decision", func(d *configDocument) {}, map[string]string{"provider:missing": "import"}},
		{"invalid decision", func(d *configDocument) {}, map[string]string{"provider:import-provider": "yes"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := testStore(t)
			server := testServer(t, store)
			server.gateway.setAllowPrivate(false)
			revision := mustConfigRevision(t, store)
			doc := importTestDocument()
			tc.mutate(&doc)
			bound := bindInvalidImport(t, revision, doc, server.gateway.allowPrivate())
			w := applyImportRequest(t, server, bound, doc, tc.decisions)
			requireImportError(t, w, http.StatusBadRequest, "invalid_config")
			if got := mustConfigRevision(t, store); got != revision {
				t.Fatal("malformed import mutated the database")
			}
			if server.gateway.allowPrivate() {
				t.Fatal("malformed import changed runtime policy")
			}
		})
	}
}

func TestConfigImportDatabaseFailureRollsBackEveryStage(t *testing.T) {
	for _, table := range []string{"providers", "provider_models", "routes", "model_groups", "model_group_routes", "downstream_keys", "downstream_key_models", "settings"} {
		t.Run(table, func(t *testing.T) {
			store := testStore(t)
			server := testServer(t, store)
			server.gateway.setAllowPrivate(false)
			when := ""
			if table == "settings" {
				when = " WHEN NEW.key='retention'"
			}
			if _, err := store.db.Exec(`CREATE TRIGGER fail_import BEFORE INSERT ON ` + table + when + ` BEGIN SELECT RAISE(ABORT,'synthetic write failure'); END`); err != nil {
				t.Fatal(err)
			}
			revision := mustConfigRevision(t, store)
			doc := importTestDocument()
			w := applyImportRequest(t, server, mustPreviewRevision(t, server, doc), doc, nil)
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("write failure not reported: %d %s", w.Code, w.Body.String())
			}
			if got := mustConfigRevision(t, store); got != revision {
				t.Fatalf("failed %s write left partial changes", table)
			}
			if server.gateway.allowPrivate() {
				t.Fatal("failed import changed runtime policy")
			}
		})
	}
}

func TestConfigImportPreservesExistingCredentialsAndCurrentDecisions(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	server := testServer(t, store)
	doc := importTestDocument()
	if w := applyImportRequest(t, server, mustPreviewRevision(t, server, doc), doc, nil); w.Code != 200 {
		t.Fatalf("seed import %d %s", w.Code, w.Body.String())
	}
	providers, _ := store.ListProviders(ctx)
	p, err := store.UpdateProvider(ctx, providers[0].ID, ProviderInput{Name: "import-provider", Protocol: ProtocolOpenAI, BaseURL: "https://example.com/v1", APIKey: "synthetic-preserved-secret", Note: "current note"})
	if err != nil {
		t.Fatal(err)
	}
	keys, _ := store.ListKeys(ctx)
	if _, err = store.RotateKey(ctx, keys[0].ID, "synthetic-rotated-downstream-key"); err != nil {
		t.Fatal(err)
	}
	if w := applyImportRequest(t, server, mustPreviewRevision(t, server, doc), doc, nil); w.Code != 200 {
		t.Fatalf("default current %d %s", w.Code, w.Body.String())
	}
	p, err = store.Provider(ctx, p.ID)
	if err != nil || p.Note != "current note" {
		t.Fatalf("default import overwrote current provider: %+v %v", p, err)
	}
	doc.Providers[0].BaseURL = "https://example.com/v2"
	decisions := map[string]string{"provider:import-provider": "import", "route:import-route": "import", "group:import-group": "import", "key:import-key": "import"}
	if w := applyImportRequest(t, server, mustPreviewRevision(t, server, doc), doc, decisions); w.Code != 200 {
		t.Fatalf("update import %d %s", w.Code, w.Body.String())
	}
	p, err = store.Provider(ctx, p.ID)
	if err != nil || p.BaseURL != doc.Providers[0].BaseURL || p.Note != "imported note" || p.APIKey != "synthetic-preserved-secret" {
		t.Fatalf("provider path or note did not change, or credentials were lost: %v", err)
	}
	key, err := store.AuthenticateKey(ctx, "synthetic-rotated-downstream-key")
	if err != nil || !key.Enabled {
		t.Fatalf("import lost existing key: %+v %v", key, err)
	}
}

func TestConfigImportProviderModelOwnerOmissionAndClear(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	server := testServer(t, store)
	doc := importTestDocument()
	if w := applyImportRequest(t, server, mustPreviewRevision(t, server, doc), doc, nil); w.Code != http.StatusOK {
		t.Fatalf("legacy fresh import: %d %s", w.Code, w.Body.String())
	}
	providers, err := store.ListProviders(ctx)
	if err != nil || len(providers) != 1 || providers[0].ModelOwner != "" {
		t.Fatalf("legacy create did not default to unfiltered: %+v %v", providers, err)
	}
	provider, err := store.UpdateProvider(ctx, providers[0].ID, ProviderInput{Name: providers[0].Name, Protocol: ProtocolOpenAI, BaseURL: providers[0].BaseURL, ModelOwner: stringPointer("Team-A")})
	if err != nil {
		t.Fatal(err)
	}
	// A provider without a credential can still move to another origin.
	doc.Providers[0].BaseURL = "https://other.example.com/v1"
	decisions := map[string]string{"provider:import-provider": "import"}
	for _, tc := range []struct {
		name, want string
		owner      *string
	}{
		{"omitted legacy update", "Team-A", nil},
		{"explicit source update", "Team-B", stringPointer(" Team-B ")},
		{"explicit clear", "", stringPointer("")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc.Providers[0].ModelOwner = tc.owner
			if w := applyImportRequest(t, server, mustPreviewRevision(t, server, doc), doc, decisions); w.Code != http.StatusOK {
				t.Fatalf("source import: %d %s", w.Code, w.Body.String())
			}
			current, err := store.Provider(ctx, provider.ID)
			if err != nil || current.ModelOwner != tc.want || current.BaseURL != doc.Providers[0].BaseURL {
				t.Fatalf("source import owner=%q want=%q err=%v", current.ModelOwner, tc.want, err)
			}
		})
	}
	exported, err := server.exportConfig(ctx)
	if err != nil || len(exported.Providers) != 1 || exported.Providers[0].ModelOwner == nil || *exported.Providers[0].ModelOwner != "" {
		t.Fatalf("export must explicitly preserve a cleared source: %+v %v", exported.Providers, err)
	}
	if _, err = store.UpdateProvider(ctx, provider.ID, ProviderInput{Name: provider.Name, Protocol: ProtocolOpenAI, BaseURL: provider.BaseURL, ModelOwner: stringPointer("Team-A")}); err != nil {
		t.Fatal(err)
	}
	doc.Providers[0].ModelOwner, doc.Providers[0].Protocol = nil, ProtocolAnthropic
	revision := mustConfigRevision(t, store)
	if w := applyImportRequest(t, server, mustPreviewRevision(t, server, doc), doc, decisions); w.Code != http.StatusBadRequest {
		t.Fatalf("incompatible retained owner import: %d %s", w.Code, w.Body.String())
	}
	if mustConfigRevision(t, store) != revision {
		t.Fatal("invalid protocol change altered configuration")
	}
}

func TestConfigRevisionDetectsContentChangesAndStaleImport(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	server := testServer(t, store)
	for _, name := range []string{"first", "second"} {
		if _, err := store.CreateProvider(ctx, ProviderInput{Name: name, Protocol: ProtocolOpenAI, BaseURL: "https://example.com"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.Exec(`UPDATE providers SET updated_at=123`); err != nil {
		t.Fatal(err)
	}
	revision := mustConfigRevision(t, store)
	doc := importTestDocument()
	preview := mustPreviewRevision(t, server, doc)
	if _, err := store.db.Exec(`UPDATE providers SET note='changed without clock movement' WHERE name='first'`); err != nil {
		t.Fatal(err)
	}
	if got := mustConfigRevision(t, store); got == revision {
		t.Fatal("revision missed same-timestamp edit")
	}
	requireImportError(t, applyImportRequest(t, server, preview, doc, nil), http.StatusConflict, "config_changed")
	revision = mustConfigRevision(t, store)
	if _, err := store.db.Exec(`DELETE FROM providers WHERE name='first'`); err != nil {
		t.Fatal(err)
	}
	if got := mustConfigRevision(t, store); got == revision {
		t.Fatal("revision missed deletion with unchanged max timestamp")
	}
}

func TestConfigImportConcurrentSameRevisionOnlyOneCommits(t *testing.T) {
	for _, second := range []string{"first", "second"} {
		t.Run("first vs "+second, func(t *testing.T) {
			ctx := context.Background()
			store := testStore(t)
			start := make(chan struct{})
			results := make(chan error, 2)
			var wg sync.WaitGroup
			for _, name := range []string{"first", second} {
				doc := configDocument{Version: 1, Providers: []configProvider{{Name: name, Protocol: ProtocolOpenAI, BaseURL: "https://example.com"}}}
				revision := mustImportRevision(t, store, doc)
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, err := store.applyConfigImport(ctx, revision, doc, nil, false)
					results <- err
				}()
			}
			close(start)
			wg.Wait()
			close(results)
			success, conflict := 0, 0
			for err := range results {
				if err == nil {
					success++
					continue
				}
				var api *APIError
				if errors.As(err, &api) && api.Status == http.StatusConflict && api.Code == "config_changed" {
					conflict++
					continue
				}
				t.Fatalf("unexpected import failure: %v", err)
			}
			if success != 1 || conflict != 1 {
				t.Fatalf("success=%d conflict=%d", success, conflict)
			}
			providers, err := store.ListProviders(ctx)
			if err != nil || len(providers) != 1 {
				t.Fatalf("partial concurrent state: %+v %v", providers, err)
			}
		})
	}
}

func TestSettingsUpdateValidationAndRollback(t *testing.T) {
	store := testStore(t)
	server := testServer(t, store)
	server.gateway.setAllowPrivate(false)
	for _, value := range []int{0, 3601} {
		doc := importTestDocument().Settings
		doc.Timeouts["first_token"] = value
		body, _ := json.Marshal(doc)
		w := httptest.NewRecorder()
		server.adminSettingsUpdate(w, httptest.NewRequest(http.MethodPut, "/admin/api/settings", bytes.NewReader(body)))
		if w.Code != 400 {
			t.Fatalf("invalid timeout accepted: %d %s", w.Code, w.Body.String())
		}
	}
	if _, err := store.db.Exec(`CREATE TRIGGER fail_settings BEFORE INSERT ON settings WHEN NEW.key='retention' BEGIN SELECT RAISE(ABORT,'synthetic settings failure'); END`); err != nil {
		t.Fatal(err)
	}
	revision := mustConfigRevision(t, store)
	body, _ := json.Marshal(importTestDocument().Settings)
	w := httptest.NewRecorder()
	server.adminSettingsUpdate(w, httptest.NewRequest(http.MethodPut, "/admin/api/settings", bytes.NewReader(body)))
	if w.Code != 500 {
		t.Fatalf("settings failure not reported: %d %s", w.Code, w.Body.String())
	}
	if mustConfigRevision(t, store) != revision {
		t.Fatal("settings update left partial timeout write")
	}
	if server.gateway.allowPrivate() {
		t.Fatal("settings failure changed runtime policy")
	}
}

func TestConfigImportUpdateRollsBackExistingRows(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	server := testServer(t, store)
	doc := importTestDocument()
	if w := applyImportRequest(t, server, mustPreviewRevision(t, server, doc), doc, nil); w.Code != 200 {
		t.Fatalf("seed import: %d %s", w.Code, w.Body.String())
	}
	if _, err := store.db.Exec(`CREATE TRIGGER fail_existing_settings BEFORE INSERT ON settings WHEN NEW.key='retention' BEGIN SELECT RAISE(ABORT,'synthetic update failure'); END`); err != nil {
		t.Fatal(err)
	}
	revision := mustConfigRevision(t, store)
	doc.Providers[0].Note = "must roll back"
	doc.Routes[0].Input.Enabled = false
	doc.Groups[0].Enabled = true
	doc.Keys[0].PermissionMode = "all"
	doc.Settings.Timeouts["max_duration"] = 32
	doc.Settings.AllowPrivateUpstreams = false
	decisions := map[string]string{"provider:import-provider": "import", "route:import-route": "import", "group:import-group": "import", "key:import-key": "import"}
	if w := applyImportRequest(t, server, mustPreviewRevision(t, server, doc), doc, decisions); w.Code != 500 {
		t.Fatalf("update failure: %d %s", w.Code, w.Body.String())
	}
	if mustConfigRevision(t, store) != revision {
		t.Fatal("late SQL failure did not restore existing rows")
	}
	if !server.gateway.allowPrivate() {
		t.Fatal("late SQL failure changed runtime policy")
	}
	groups, err := store.ListGroups(ctx, true)
	if err != nil || len(groups) != 1 || len(groups[0].Routes) != 1 {
		t.Fatalf("late SQL failure lost group membership: %+v %v", groups, err)
	}
}

func TestConfigImportPublicIDTransfer(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	server := testServer(t, store)
	if _, err := store.CreateGroup(ctx, "import-route", nil, true); err != nil {
		t.Fatal(err)
	}
	doc := importTestDocument()
	doc.Groups = []configGroup{{Name: "import-route", Enabled: false, PublicVisible: false, RouteAliases: []string{"import-route"}}}
	if w := applyImportRequest(t, server, mustPreviewRevision(t, server, doc), doc, map[string]string{"group:import-route": "import"}); w.Code != 200 {
		t.Fatalf("valid final public-ID plan failed: %d %s", w.Code, w.Body.String())
	}
	routes, err := store.ListRoutes(ctx, false)
	if err != nil || len(routes) != 1 || !routes[0].PublicVisible {
		t.Fatalf("new public route missing: %+v %v", routes, err)
	}
	groups, err := store.ListGroups(ctx, false)
	if err != nil || len(groups) != 1 || groups[0].PublicVisible {
		t.Fatalf("old public group still visible: %+v %v", groups, err)
	}
}
