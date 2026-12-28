package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestProviderModelOwnerCreateUpdateAndValidation(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	input := ProviderInput{Name: "source-provider", Protocol: ProtocolOpenAI, BaseURL: "https://example.com/v1"}
	provider, err := store.CreateProvider(ctx, input)
	if err != nil || provider.ModelOwner != "" {
		t.Fatalf("omitted source create: owner=%q err=%v", provider.ModelOwner, err)
	}
	input.ModelOwner = stringPointer(" Team-A ")
	provider, err = store.UpdateProvider(ctx, provider.ID, input)
	if err != nil || provider.ModelOwner != "Team-A" {
		t.Fatalf("trimmed exact source: owner=%q err=%v", provider.ModelOwner, err)
	}
	input.ModelOwner = nil
	provider, err = store.UpdateProvider(ctx, provider.ID, input)
	if err != nil || provider.ModelOwner != "Team-A" {
		t.Fatalf("omitted update lost source: owner=%q err=%v", provider.ModelOwner, err)
	}
	input.Protocol = ProtocolAnthropic
	if _, err = store.UpdateProvider(ctx, provider.ID, input); err == nil {
		t.Fatal("protocol change retained an incompatible source filter")
	}
	input.ModelOwner = stringPointer("")
	provider, err = store.UpdateProvider(ctx, provider.ID, input)
	if err != nil || provider.ModelOwner != "" || provider.Protocol != ProtocolAnthropic {
		t.Fatalf("explicit clear: owner=%q protocol=%q err=%v", provider.ModelOwner, provider.Protocol, err)
	}
	for _, owner := range []string{strings.Repeat("a", maxProviderModelOwnerLength+1), "team\nowner"} {
		input.Protocol, input.ModelOwner = ProtocolOpenAI, stringPointer(owner)
		if _, err = store.UpdateProvider(ctx, provider.ID, input); err == nil {
			t.Fatalf("invalid source %q was accepted", owner)
		}
	}
	for _, protocol := range []string{ProtocolAnthropic, ProtocolGemini} {
		input.Name, input.Protocol, input.ModelOwner = protocol, protocol, stringPointer("team-a")
		if _, err = store.CreateProvider(ctx, input); err == nil {
			t.Fatalf("source filter on %s was accepted", protocol)
		}
	}
}

func TestProviderSourceFilterRequiresCompleteOwnerDeclarations(t *testing.T) {
	provider := Provider{Protocol: ProtocolOpenAI, ModelOwner: "Team-A"}
	matching := DiscoveredModel{ID: "model-a", Metadata: json.RawMessage(`{"owned_by":"Team-A"}`)}
	for _, tc := range []struct {
		name  string
		other DiscoveredModel
	}{
		{"missing", DiscoveredModel{ID: "model-b", Metadata: json.RawMessage(`{"id":"model-b"}`)}},
		{"null", DiscoveredModel{ID: "model-b", Metadata: json.RawMessage(`{"owned_by":null}`)}},
		{"number", DiscoveredModel{ID: "model-b", Metadata: json.RawMessage(`{"owned_by":123}`)}},
		{"empty", DiscoveredModel{ID: "model-b", Metadata: json.RawMessage(`{"owned_by":""}`)}},
		{"whitespace", DiscoveredModel{ID: "model-b", Metadata: json.RawMessage(`{"owned_by":" Team-A "}`)}},
		{"control", DiscoveredModel{ID: "model-b", Metadata: json.RawMessage(`{"owned_by":"Team\nA"}`)}},
		{"non-object", DiscoveredModel{ID: "model-b", Metadata: json.RawMessage(`[]`)}},
		{"invalid JSON", DiscoveredModel{ID: "model-b", Metadata: json.RawMessage(`{`)}},
		{"conflicting model", DiscoveredModel{ID: " model-a ", Metadata: json.RawMessage(`{"owned_by":"Team-B"}`)}},
		{"conflicting key", DiscoveredModel{ID: "model-b", Metadata: json.RawMessage(`{"owned_by":"Team-A","owned_by":"Team-B"}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := filterProviderDiscoveryModels(provider, []DiscoveredModel{matching, tc.other}); err == nil {
				t.Fatal("ambiguous source catalog was accepted")
			}
		})
	}
	for _, models := range [][]DiscoveredModel{nil, {{ID: " ", Metadata: json.RawMessage(`{}`)}}} {
		if _, err := filterProviderDiscoveryModels(provider, models); err == nil {
			t.Fatal("empty usable catalog was accepted")
		}
	}
	models := []DiscoveredModel{matching, {ID: "model-b", Metadata: json.RawMessage(`{"owned_by":"team-a"}`)}, {ID: "", Metadata: json.RawMessage(`{}`)}}
	filtered, err := filterProviderDiscoveryModels(provider, models)
	if err != nil || len(filtered) != 1 || filtered[0].ID != matching.ID {
		t.Fatalf("case-sensitive owner selection: models=%+v err=%v", filtered, err)
	}
	provider.ModelOwner = "Team-C"
	filtered, err = filterProviderDiscoveryModels(provider, models)
	if err != nil || len(filtered) != 0 {
		t.Fatalf("known other owners must produce a valid empty subset: %+v %v", filtered, err)
	}
	provider.ModelOwner = ""
	unfiltered := []DiscoveredModel{{ID: "unowned-model"}}
	filtered, err = filterProviderDiscoveryModels(provider, unfiltered)
	if err != nil || !reflect.DeepEqual(filtered, unfiltered) {
		t.Fatalf("unfiltered catalog changed: %+v %v", filtered, err)
	}
}

func TestProviderSourceFilterFailureRecordsRunWithoutCatalogChanges(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: "filtered", Protocol: ProtocolOpenAI, BaseURL: "https://example.com/v1", ModelOwner: stringPointer("team-a")})
	if err != nil {
		t.Fatal(err)
	}
	present := DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: "kept", Metadata: json.RawMessage(`{"id":"kept","owned_by":"team-a"}`)}}}
	if err = store.ApplyDiscovery(ctx, provider, present, "test", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	models, _ := store.ListProviderModels(ctx, provider.ID)
	route, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: models[0].ID, Alias: "kept-route", Enabled: true, CostType: "free"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.db.Exec(`UPDATE provider_models SET missing_streak=2 WHERE id=?`, models[0].ID); err != nil {
		t.Fatal(err)
	}
	before, _ := store.ListProviderModels(ctx, provider.ID)
	result := DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: "new", Metadata: json.RawMessage(`{"owned_by":"team-a"}`)}, {ID: "unknown", Metadata: json.RawMessage(`{"id":"unknown"}`)}}}
	err = store.ApplyDiscovery(ctx, provider, result, "manual", time.Now(), nil)
	if err == nil {
		t.Fatal("source validation failure did not reach the sync caller")
	}
	after, _ := store.ListProviderModels(ctx, provider.ID)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("failed source validation changed model or route state: before=%+v after=%+v", before, after)
	}
	routeAfter, routeErr := store.Route(ctx, route.ID)
	if routeErr != nil || !routeAfter.Available {
		t.Fatalf("failed validation disabled an available route: %+v %v", routeAfter, routeErr)
	}
	current, err := store.Provider(ctx, provider.ID)
	if err != nil || current.LastSyncAt == nil || current.LastSyncError == "" {
		t.Fatalf("failed source sync was not persisted: %+v %v", current, err)
	}
	var status, safeError string
	var authoritative int
	if err = store.db.QueryRow(`SELECT status,authoritative,safe_error FROM model_sync_runs WHERE provider_id=? ORDER BY id DESC LIMIT 1`, provider.ID).Scan(&status, &authoritative, &safeError); err != nil || status != "failed" || authoritative != 0 || safeError != current.LastSyncError {
		t.Fatalf("failed run status=%q authoritative=%d error=%q err=%v", status, authoritative, safeError, err)
	}
}

func TestProviderSourceFilterKnownZeroMatchMarksMissingWithoutPruning(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: "filtered", Protocol: ProtocolOpenAI, BaseURL: "https://example.com", ModelOwner: stringPointer("team-a")})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: true, Models: []DiscoveredModel{{ID: "kept", Metadata: json.RawMessage(`{"owned_by":"team-a"}`)}}}, "test", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	models, _ := store.ListProviderModels(ctx, provider.ID)
	route, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: models[0].ID, Alias: "kept", Enabled: true, CostType: "free"})
	if err != nil {
		t.Fatal(err)
	}
	manual, err := store.AddManualModel(ctx, provider.ID, "explicit-manual")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		err = store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: "other-source", Metadata: json.RawMessage(`{"owned_by":"team-b"}`)}}}, "manual", time.Now(), nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	models, err = store.ListProviderModels(ctx, provider.ID)
	if err != nil || len(models) != 2 {
		t.Fatalf("sync pruned or admitted other-source models: %+v %v", models, err)
	}
	for _, model := range models {
		if model.ID == manual.ID && model.MissingStreak != 0 {
			t.Fatal("source filter marked a manual override missing")
		}
		if model.ID != manual.ID && model.MissingStreak != 3 {
			t.Fatalf("authoritative zero-match subset did not mark missing: %+v", model)
		}
	}
	route, err = store.Route(ctx, route.ID)
	if err != nil || route.Available {
		t.Fatalf("missing route must remain configured and become unavailable: %+v %v", route, err)
	}
	var count, authoritative int
	var status string
	if err = store.db.QueryRow(`SELECT status,authoritative,model_count FROM model_sync_runs WHERE provider_id=? ORDER BY id DESC LIMIT 1`, provider.ID).Scan(&status, &authoritative, &count); err != nil || status != "success" || authoritative != 1 || count != 0 {
		t.Fatalf("zero-match run status=%q authoritative=%d count=%d err=%v", status, authoritative, count, err)
	}
}

func TestProviderSourceFilterPreservesUpstreamFailureContract(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: "filtered", Protocol: ProtocolOpenAI, BaseURL: "https://example.com", ModelOwner: stringPointer("team-a")})
	if err != nil {
		t.Fatal(err)
	}
	upstreamErr := errors.New("upstream discovery failed")
	if err = store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: true, HTTPStatus: 503}, "test", time.Now(), upstreamErr); err != nil {
		t.Fatalf("upstream failure changed Store.ApplyDiscovery's existing contract: %v", err)
	}
	current, err := store.Provider(ctx, provider.ID)
	if err != nil || current.LastSyncError != upstreamErr.Error() {
		t.Fatalf("upstream failure was replaced by a source error: %q %v", current.LastSyncError, err)
	}
}

func TestProviderSourceFilterRejectsChangedScopeDuringDiscovery(t *testing.T) {
	for _, owners := range [][2]string{{"", "team-a"}, {"team-a", "team-b"}, {"team-a", ""}} {
		t.Run(owners[0]+" to "+owners[1], func(t *testing.T) {
			ctx := context.Background()
			store := testStore(t)
			input := ProviderInput{Name: "filtered", Protocol: ProtocolOpenAI, BaseURL: "https://example.com", ModelOwner: stringPointer(owners[0])}
			snapshot, err := store.CreateProvider(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			input.ModelOwner = stringPointer(owners[1])
			if _, err = store.UpdateProvider(ctx, snapshot.ID, input); err != nil {
				t.Fatal(err)
			}
			err = store.ApplyDiscovery(ctx, snapshot, DiscoveryResult{Authoritative: true, Models: []DiscoveredModel{{ID: "model", Metadata: json.RawMessage(`{"owned_by":"team-a"}`)}}}, "manual", time.Now(), nil)
			if err == nil || !strings.Contains(err.Error(), "changed during discovery") {
				t.Fatalf("stale source scope was applied: %v", err)
			}
			models, err := store.ListProviderModels(ctx, snapshot.ID)
			if err != nil || len(models) != 0 {
				t.Fatalf("stale discovery changed models: %+v %v", models, err)
			}
			current, _ := store.Provider(ctx, snapshot.ID)
			if current.ModelOwner != owners[1] || current.LastSyncError == "" {
				t.Fatalf("current source setting or failed run lost: %+v", current)
			}
		})
	}
}

func TestProviderSourceFilterManualSyncWorksWithAutoSyncDisabled(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"model-a","owned_by":"team-a"},{"id":"model-b","owned_by":"team-b"}]}`))
	}))
	defer upstream.Close()
	ctx := context.Background()
	store := testStore(t)
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: "filtered", Protocol: ProtocolOpenAI, BaseURL: upstream.URL, APIKey: "synthetic-secret", ModelOwner: stringPointer("team-a"), AutoSync: boolp(false)})
	if err != nil {
		t.Fatal(err)
	}
	server := testServer(t, store)
	if err = server.syncProvider(ctx, provider.ID, "manual"); err != nil {
		t.Fatal(err)
	}
	models, err := store.ListProviderModels(ctx, provider.ID)
	if err != nil || len(models) != 1 || models[0].UpstreamModel != "model-a" {
		t.Fatalf("manual sync did not filter the catalog: %+v %v", models, err)
	}
	current, _ := store.Provider(ctx, provider.ID)
	if current.AutoSync {
		t.Fatal("manual sync enabled automatic sync")
	}
}

func TestProviderDiscoveryPreservesRichManualMetadataOnly(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: "filtered", Protocol: ProtocolOpenAI, BaseURL: "https://example.com", ModelOwner: stringPointer("team-a")})
	if err != nil {
		t.Fatal(err)
	}
	rich := json.RawMessage(`{"id":"manual","owned_by":"team-a","context_window":200000,"max_output_tokens":8192,"supported_reasoning_efforts":["low","high"],"reasoning_effort_map":{"medium":"high"},"supports_tools":true,"input_modalities":["text","image"],"custom_catalog_field":"kept"}`)
	manual, err := store.AddManualModel(ctx, provider.ID, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.ApplyModelDetail(ctx, provider, manual.ID, DiscoveredModel{Metadata: rich, Capabilities: Capabilities{Chat: CapabilitySupported}}); err != nil {
		t.Fatal(err)
	}
	// Curated manual catalogs predating source isolation may carry rich
	// metadata without owned_by. The incoming directory must confirm the
	// owner before those fields are merged and preserved.
	legacyRich := strings.Replace(string(rich), `"owned_by":"team-a",`, "", 1)
	if _, err = store.db.Exec(`UPDATE provider_models SET metadata_json=? WHERE id=?`, legacyRich, manual.ID); err != nil {
		t.Fatal(err)
	}
	route, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: manual.ID, Alias: "manual-route", Enabled: true, CostType: "free", CapabilityOverrides: &CapabilityOverrides{}})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: true, Models: []DiscoveredModel{{ID: "sync", Metadata: rich}}}, "test", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	models, _ := store.ListProviderModels(ctx, provider.ID)
	var syncID int64
	for _, model := range models {
		if model.UpstreamModel == "sync" {
			syncID = model.ID
		}
	}
	sparse := DiscoveryResult{Authoritative: true, Models: []DiscoveredModel{{ID: "manual", Metadata: json.RawMessage(`{"id":"manual","owned_by":"team-a","created":123}`)}, {ID: "sync", Metadata: json.RawMessage(`{"id":"sync","owned_by":"team-a"}`)}}}
	if err = store.ApplyDiscovery(ctx, provider, sparse, "manual", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	manual, err = store.ProviderModel(ctx, provider.ID, manual.ID)
	if err != nil || manual.ManagedBySync || manual.Source != "manual" || manual.ContextWindowTokens == nil || *manual.ContextWindowTokens != 200000 || manual.MaxOutputTokens == nil || *manual.MaxOutputTokens != 8192 || manual.SupportedReasoningEfforts == nil || manual.ReasoningEffortMap == nil || (*manual.ReasoningEffortMap)["medium"] != "high" || manual.Capabilities.Chat != CapabilitySupported || manual.Capabilities.Tools != CapabilitySupported || manual.Capabilities.InputImage != CapabilitySupported || !strings.Contains(string(manual.Metadata), `"custom_catalog_field":"kept"`) || !strings.Contains(string(manual.Metadata), `"created":123`) {
		t.Fatalf("sparse discovery erased manual metadata or capabilities: %+v %v", manual, err)
	}
	synced, err := store.ProviderModel(ctx, provider.ID, syncID)
	if err != nil || !synced.ManagedBySync || synced.ContextWindowTokens != nil || synced.MaxOutputTokens != nil || synced.Capabilities.Tools != CapabilityUnknown {
		t.Fatalf("ordinary sync-managed replacement behavior changed: %+v %v", synced, err)
	}
	route, err = store.Route(ctx, route.ID)
	if err != nil || route.ContextWindowTokens == nil || *route.ContextWindowTokens != 200000 || route.Capabilities.Tools != CapabilitySupported || route.Capabilities.InputImage != CapabilitySupported {
		t.Fatalf("manual route lost its inherited rich defaults: %+v %v", route, err)
	}
}

func TestProviderModelDetailOwnerGuard(t *testing.T) {
	for _, tc := range []struct {
		name, existing, detail string
		wantError              bool
	}{
		{"detail declares matching owner", `{}`, `{"owned_by":"team-a","context_window":32000}`, false},
		{"stored owner confirms sparse detail", `{"owned_by":"team-a"}`, `{"context_window":32000}`, false},
		{"explicit owner mismatch", `{"owned_by":"team-a"}`, `{"owned_by":"team-b","context_window":32000}`, true},
		{"unknown combined owner", `{}`, `{"context_window":32000}`, true},
		{"stored owner mismatch", `{"owned_by":"team-b"}`, `{"context_window":32000}`, true},
		{"invalid detail owner", `{"owned_by":"team-a"}`, `{"owned_by":null,"context_window":32000}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := testStore(t)
			provider, err := store.CreateProviderWithModel(ctx, ProviderInput{Name: "filtered", Protocol: ProtocolOpenAI, BaseURL: "https://example.com", ModelOwner: stringPointer("team-a")}, "manual")
			if err != nil {
				t.Fatal(err)
			}
			models, _ := store.ListProviderModels(ctx, provider.ID)
			if _, err = store.db.Exec(`UPDATE provider_models SET metadata_json=?,missing_streak=2 WHERE id=?`, tc.existing, models[0].ID); err != nil {
				t.Fatal(err)
			}
			before, _ := store.ProviderModel(ctx, provider.ID, models[0].ID)
			updated, err := store.ApplyModelDetail(ctx, provider, models[0].ID, DiscoveredModel{Metadata: json.RawMessage(tc.detail)})
			if (err != nil) != tc.wantError {
				t.Fatalf("detail guard error=%v wantError=%v", err, tc.wantError)
			}
			if tc.wantError {
				after, _ := store.ProviderModel(ctx, provider.ID, models[0].ID)
				if !reflect.DeepEqual(before, after) {
					t.Fatal("rejected detail changed stored metadata or missing state")
				}
			} else if updated.ContextWindowTokens == nil || *updated.ContextWindowTokens != 32000 || updated.MissingStreak != 0 {
				t.Fatalf("accepted detail did not update metadata: %+v", updated)
			}
		})
	}
}

func TestProviderSourceSchemaV8MigratesV7WithoutChangingModelsOrRoutes(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v7.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, schema := range []string{schemaV1, schemaV2, schemaV3, schemaV5, schemaV6, schemaV7} {
		if _, err = db.Exec(schema); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	for version := 1; version <= 7; version++ {
		if _, err = db.Exec(`INSERT INTO schema_migrations(version,applied_at) VALUES(?,1)`, version); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		`INSERT INTO providers(id,name,protocol,base_url,note,auto_sync,created_at,updated_at) VALUES(11,'existing','openai','https://example.com','preserved',0,1,1)`,
		`INSERT INTO provider_models(id,provider_id,upstream_model,source,managed_by_sync,metadata_json,cap_tools,cap_output_image,context_window_tokens,missing_streak,first_seen_at) VALUES(21,11,'manual','manual',0,'{"owned_by":"team-a","custom":"preserved"}','supported','supported',200000,2,1)`,
		`INSERT INTO routes(id,provider_model_id,route_alias,available,input_price_nano,cap_tools_override,created_at,updated_at) VALUES(31,21,'existing-route',0,99,'unsupported',1,1)`,
	} {
		if _, err = db.Exec(statement); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var version int
	if err = store.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != supportedSchemaVersion {
		t.Fatalf("migration version=%d err=%v", version, err)
	}
	provider, err := store.Provider(ctx, 11)
	if err != nil || provider.ModelOwner != "" || provider.Note != "preserved" || provider.AutoSync {
		t.Fatalf("migration changed provider: %+v %v", provider, err)
	}
	model, err := store.ProviderModel(ctx, 11, 21)
	if err != nil || model.ManagedBySync || model.MissingStreak != 2 || model.ContextWindowTokens == nil || *model.ContextWindowTokens != 200000 || model.Capabilities.Tools != CapabilitySupported || model.Capabilities.OutputImage != CapabilitySupported || string(model.Metadata) != `{"owned_by":"team-a","custom":"preserved"}` {
		t.Fatalf("migration changed model: %+v %v", model, err)
	}
	route, err := store.Route(ctx, 31)
	if err != nil || route.Available || route.InputPriceNano == nil || *route.InputPriceNano != 99 || route.CapabilityOverrides.Tools == nil || *route.CapabilityOverrides.Tools != CapabilityUnsupported {
		t.Fatalf("migration changed route: %+v %v", route, err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = OpenStore(path)
	if err != nil {
		t.Fatalf("cannot reopen schema v8: %v", err)
	}
	defer store.Close()
}
