package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestOutputImageMetadataUsesExplicitFacts(t *testing.T) {
	tests := []struct {
		name, raw, want string
	}{
		{"output modalities", `{"output_modalities":["text","image"]}`, CapabilitySupported},
		{"supported output modalities", `{"supportedOutputModalities":["image"]}`, CapabilitySupported},
		{"architecture modalities", `{"architecture":{"output_modalities":["image/png"]}}`, CapabilitySupported},
		{"text only", `{"modalities":{"output":["text"]}}`, CapabilityUnsupported},
		{"explicit boolean", `{"supports_image_output":true}`, CapabilitySupported},
		{"nested boolean", `{"capabilities":{"output":{"image":true}}}`, CapabilitySupported},
		{"image task", `{"task":"image_generation"}`, CapabilitySupported},
		{"task object", `{"task":{"name":"text-to-image"}}`, CapabilitySupported},
		{"pipeline tag", `{"pipeline_tag":"text-to-image"}`, CapabilitySupported},
		{"explicit true wins", `{"output_modalities":["text"],"output_image":true}`, CapabilitySupported},
		{"explicit false wins", `{"task":"image_generation","output_modalities":["image"],"supports_image_generation":false}`, CapabilityUnsupported},
		{"name gives no capability", `{"id":"gemini-image-generation-gpt-image-1"}`, CapabilityUnknown},
		{"input is independent", `{"input_modalities":["text","image"]}`, CapabilityUnknown},
		{"malformed metadata", `{"output_modalities":42}`, CapabilityUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			caps := discoveredProviderCapabilities(Provider{Protocol: ProtocolOpenAI, BaseURL: "https://example.com/v1"}, "image-model", json.RawMessage(tt.raw), unknownCapabilities())
			if caps.OutputImage != tt.want {
				t.Fatalf("output image = %q, want %q", caps.OutputImage, tt.want)
			}
		})
	}
	for _, protocol := range []string{ProtocolGemini, ProtocolAnthropic} {
		caps := discoveredCapabilities(protocol, json.RawMessage(`{"output_modalities":["text","image"]}`), unknownCapabilities())
		if caps.OutputImage != CapabilitySupported {
			t.Fatalf("%s physical metadata was discarded: %+v", protocol, caps)
		}
		entry := publicRouteCatalog(Route{ProviderProtocol: protocol, Capabilities: caps})
		if entry.Capabilities.OutputImage != CapabilityUnsupported || caps.OutputImage != CapabilitySupported {
			t.Fatalf("%s public catalog must describe execution without changing metadata: %+v", protocol, entry)
		}
	}
	merged := mergeModelCapabilities(Capabilities{OutputImage: CapabilitySupported}, unknownCapabilities())
	if merged.OutputImage != CapabilitySupported {
		t.Fatalf("unknown detail overwrote known image output: %+v", merged)
	}
}

func TestOutputImageLegacyAndOverrideValidation(t *testing.T) {
	var legacy RouteInput
	if err := json.Unmarshal([]byte(`{"provider_model_id":1,"route_alias":"legacy","capabilities":{"chat":"supported"}}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if err := validateRouteInput(legacy); err != nil {
		t.Fatal(err)
	}
	overrides := routeCapabilityOverrides(legacy)
	if overrides.OutputImage == nil || *overrides.OutputImage != CapabilityUnknown {
		t.Fatalf("legacy missing output image must normalize to unknown: %+v", overrides)
	}
	legacy.CapabilityOverrides = &CapabilityOverrides{}
	if restored := routeCapabilityOverrides(legacy); restored.OutputImage != nil {
		t.Fatalf("explicit inheritance did not restore upstream image output: %+v", restored)
	}
	invalid := "sometimes"
	legacy.CapabilityOverrides = &CapabilityOverrides{OutputImage: &invalid}
	if err := validateRouteInput(legacy); err == nil {
		t.Fatal("invalid output image override was accepted")
	}
	legacy.CapabilityOverrides = nil
	legacy.Capabilities.OutputImage = invalid
	if err := validateRouteInput(legacy); err == nil {
		t.Fatal("invalid output image capability was accepted")
	}
}

func TestOutputImageSchemaV7MigratesV6AndPreservesInheritance(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v6.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, schema := range []string{schemaV1, schemaV2, schemaV3, schemaV5, schemaV6} {
		if _, err = db.Exec(schema); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	for version := 1; version <= 6; version++ {
		if _, err = db.Exec(`INSERT INTO schema_migrations(version,applied_at) VALUES(?,1)`, version); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if _, err = db.Exec(`INSERT INTO providers(id,name,protocol,base_url,created_at,updated_at) VALUES(1,'v6-provider','openai','https://example.com/v1',1,1)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	for _, model := range []struct {
		id        int64
		name, raw string
	}{
		{1, "catalog-image", `{"output_modalities":["text","image"]}`},
		{2, "image-name-without-evidence", `{}`},
	} {
		if _, err = db.Exec(`INSERT INTO provider_models(id,provider_id,upstream_model,metadata_json,first_seen_at) VALUES(?,1,?,?,1)`, model.id, model.name, model.raw); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if _, err = db.Exec(`INSERT INTO routes(provider_model_id,route_alias,created_at,updated_at) VALUES(?,?,1,1)`, model.id, model.name); err != nil {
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
	if err = store.DB().QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != supportedSchemaVersion {
		t.Fatalf("migration version=%d err=%v", version, err)
	}
	// init and serve open the same database in separate processes. Validate the
	// persisted version gate as well as the first migration transaction.
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = OpenStore(path)
	if err != nil {
		t.Fatalf("cannot reopen migrated database: %v", err)
	}
	defer store.Close()
	for _, expected := range []struct {
		id   int64
		want string
	}{{1, CapabilitySupported}, {2, CapabilityUnknown}} {
		model, modelErr := store.ProviderModel(ctx, 1, expected.id)
		if modelErr != nil || model.Capabilities.OutputImage != expected.want {
			t.Fatalf("migrated model %+v err=%v, want %s", model, modelErr, expected.want)
		}
		route, routeErr := store.Route(ctx, expected.id)
		if routeErr != nil || route.Capabilities.OutputImage != expected.want || route.CapabilityOverrides.OutputImage != nil {
			t.Fatalf("migrated route must inherit: %+v err=%v", route, routeErr)
		}
	}
}

func TestOutputImagePersistenceSyncDetailAndRestore(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	provider, err := store.CreateProviderWithModel(ctx, ProviderInput{Name: "image-provider", Protocol: ProtocolOpenAI, BaseURL: "https://example.com/v1", APIKey: "test-key"}, "image-model")
	if err != nil {
		t.Fatal(err)
	}
	models, err := store.ListProviderModels(ctx, provider.ID)
	if err != nil || len(models) != 1 || models[0].Capabilities.OutputImage != CapabilityUnknown {
		t.Fatalf("new manual model must start unknown: %+v err=%v", models, err)
	}
	input := RouteInput{ProviderModelID: models[0].ID, Alias: "image-route", Enabled: true, PublicVisible: true, CapabilityOverrides: &CapabilityOverrides{}}
	route, err := store.CreateRoute(ctx, input)
	if err != nil || route.Capabilities.OutputImage != CapabilityUnknown || route.MetadataSources.OutputImage != "unknown" {
		t.Fatalf("new route %+v err=%v", route, err)
	}
	sync := func(raw string) {
		t.Helper()
		result := DiscoveryResult{Models: []DiscoveredModel{{ID: "image-model", Metadata: json.RawMessage(raw), Capabilities: unknownCapabilities()}}}
		if err := store.ApplyDiscovery(ctx, provider, result, "test", time.Now(), nil); err != nil {
			t.Fatal(err)
		}
	}
	sync(`{"output_modalities":["text","image"]}`)
	route, err = store.Route(ctx, route.ID)
	if err != nil || route.Capabilities.OutputImage != CapabilitySupported || route.UpstreamDefaults.Capabilities.OutputImage != CapabilitySupported || route.MetadataSources.OutputImage != "upstream" {
		t.Fatalf("sync must update inherited route: %+v err=%v", route, err)
	}
	input.CapabilityOverrides.OutputImage = stringPointer(CapabilityUnknown)
	route, err = store.UpdateRoute(ctx, route.ID, input)
	if err != nil || route.Capabilities.OutputImage != CapabilityUnknown || route.MetadataSources.OutputImage != "manual" {
		t.Fatalf("manual unknown must remain an override: %+v err=%v", route, err)
	}
	sync(`{"output_modalities":["text"]}`)
	route, err = store.Route(ctx, route.ID)
	if err != nil || route.Capabilities.OutputImage != CapabilityUnknown || route.UpstreamDefaults.Capabilities.OutputImage != CapabilityUnsupported {
		t.Fatalf("sync replaced an explicit override: %+v err=%v", route, err)
	}
	detail, err := store.ApplyModelDetail(ctx, provider, models[0].ID, DiscoveredModel{Metadata: json.RawMessage(`{"supports_image_output":true}`), Capabilities: unknownCapabilities()})
	if err != nil || detail.Capabilities.OutputImage != CapabilitySupported {
		t.Fatalf("detail refresh did not persist image output: %+v err=%v", detail, err)
	}
	manual, err := store.AddManualModel(ctx, provider.ID, "image-model")
	if err != nil || manual.Capabilities.OutputImage != CapabilitySupported {
		t.Fatalf("manual conversion discarded image capability: %+v err=%v", manual, err)
	}
	input.CapabilityOverrides.OutputImage = nil
	route, err = store.UpdateRoute(ctx, route.ID, input)
	if err != nil || route.Capabilities.OutputImage != CapabilitySupported || route.CapabilityOverrides.OutputImage != nil || route.MetadataSources.OutputImage != "upstream" {
		t.Fatalf("restore upstream failed: %+v err=%v", route, err)
	}
	input.CapabilityOverrides.OutputImage = stringPointer(CapabilityUnsupported)
	route, err = store.UpdateRoute(ctx, route.ID, input)
	if err != nil || route.Capabilities.OutputImage != CapabilityUnsupported || route.MetadataSources.OutputImage != "manual" {
		t.Fatalf("manual unsupported failed: %+v err=%v", route, err)
	}
}

func TestOutputImageConfigRoundTripPreservesOverridesAndInheritance(t *testing.T) {
	ctx := context.Background()
	source := testStore(t)
	provider, err := source.CreateProvider(ctx, ProviderInput{Name: "export-images", Protocol: ProtocolOpenAI, BaseURL: "https://example.com/v1", APIKey: "test-key"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"inherited", "manual"} {
		model, err := source.AddManualModel(ctx, provider.ID, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = source.ApplyModelDetail(ctx, provider, model.ID, DiscoveredModel{Metadata: json.RawMessage(`{"output_image":true}`)}); err != nil {
			t.Fatal(err)
		}
		overrides := &CapabilityOverrides{}
		if name == "manual" {
			overrides.OutputImage = stringPointer(CapabilityUnknown)
		}
		if _, err = source.CreateRoute(ctx, RouteInput{ProviderModelID: model.ID, Alias: name, Enabled: true, CapabilityOverrides: overrides}); err != nil {
			t.Fatal(err)
		}
	}
	doc, err := testServer(t, source).exportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the JSON wire format as well as the Go config representation.
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	destination := testStore(t)
	if _, err = destination.applyConfigImport(ctx, mustImportRevision(t, destination, doc), doc, nil, false); err != nil {
		t.Fatal(err)
	}
	actual, err := testServer(t, destination).exportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	doc.ExportedAt, actual.ExportedAt = time.Time{}, time.Time{}
	if !reflect.DeepEqual(doc, actual) {
		t.Fatalf("config import/export changed image inheritance: original=%+v actual=%+v", doc.Routes, actual.Routes)
	}
	providers, err := destination.ListProviders(ctx)
	if err != nil || len(providers) != 1 {
		t.Fatalf("providers %+v err=%v", providers, err)
	}
	result := DiscoveryResult{Models: []DiscoveredModel{
		{ID: "inherited", Metadata: json.RawMessage(`{"output_image":true}`)},
		{ID: "manual", Metadata: json.RawMessage(`{"output_image":true}`)},
	}}
	if err = destination.ApplyDiscovery(ctx, providers[0], result, "test", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	routes, err := destination.ListRoutes(ctx, false)
	if err != nil || len(routes) != 2 {
		t.Fatalf("routes %+v err=%v", routes, err)
	}
	for _, route := range routes {
		if route.Alias == "inherited" && (route.CapabilityOverrides.OutputImage != nil || route.Capabilities.OutputImage != CapabilitySupported) {
			t.Fatalf("inherited output image was frozen by export: %+v", route)
		}
		if route.Alias == "manual" && (route.CapabilityOverrides.OutputImage == nil || route.Capabilities.OutputImage != CapabilityUnknown) {
			t.Fatalf("explicit unknown override lost during export: %+v", route)
		}
	}
	// Re-import on the same provider-model rows must retain discovered defaults.
	decisions := map[string]string{"provider:export-images": "import", "route:inherited": "import", "route:manual": "import"}
	if _, err = destination.applyConfigImport(ctx, mustImportRevision(t, destination, doc), doc, decisions, false); err != nil {
		t.Fatal(err)
	}
	models, err := destination.ListProviderModels(ctx, providers[0].ID)
	if err != nil || len(models) != 2 {
		t.Fatalf("models %+v err=%v", models, err)
	}
	for _, model := range models {
		if model.Capabilities.OutputImage != CapabilitySupported {
			t.Fatalf("import discarded known provider image output: %+v", model)
		}
	}
}

func TestOutputImageGroupCatalogUsesAvailableSupportingOpenAIRoute(t *testing.T) {
	text := Route{Enabled: true, Available: true, ProviderStatus: "ready", ProviderProtocol: ProtocolOpenAI,
		Capabilities: Capabilities{Chat: CapabilitySupported, OutputText: CapabilitySupported, OutputImage: CapabilityUnsupported}}
	image := text
	image.Capabilities.OutputImage = CapabilitySupported
	image.Capabilities.OutputText = CapabilityUnsupported
	entry := aggregatePublicGroup("mixed", []Route{text, image})
	if entry.Capabilities.OutputImage != CapabilitySupported || entry.Capabilities.OutputText != CapabilityUnsupported || entry.Capabilities.Chat != CapabilitySupported {
		t.Fatalf("mixed group lost image member or changed conservative capabilities: %+v", entry)
	}
	for _, mutate := range []func(*Route){
		func(route *Route) { route.Enabled = false },
		func(route *Route) { route.Available = false },
		func(route *Route) { route.ProviderStatus = "pending_config" },
		func(route *Route) { route.ProviderProtocol = ProtocolGemini },
		func(route *Route) { route.ProviderProtocol = ProtocolAnthropic },
	} {
		unusable := image
		mutate(&unusable)
		entry = aggregatePublicGroup("mixed", []Route{text, unusable})
		if entry.Capabilities.OutputImage != CapabilityUnsupported {
			t.Fatalf("unexecutable image member advertised support: %+v", unusable)
		}
	}
	image.Capabilities.OutputImage = CapabilityUnknown
	if got := aggregatePublicGroup("mixed", []Route{text, image}).Capabilities.OutputImage; got != CapabilityUnknown {
		t.Fatalf("unknown eligible image member = %q", got)
	}
	if got := aggregatePublicGroup("empty", nil).Capabilities.OutputImage; got != CapabilityUnknown {
		t.Fatalf("empty group = %q", got)
	}
}
