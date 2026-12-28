package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func TestNormalizeModelMetadataCommonShapes(t *testing.T) {
	metadata := normalizeModelMetadata(json.RawMessage(`{
		"inputTokenLimit":1000000,
		"limits":{"max_output_tokens":384000},
		"capabilities":{"reasoning":{"efforts":["low","high","max"],"effort_map":{"high":"max"}}}
	}`))
	if metadata.contextWindow == nil || *metadata.contextWindow != 1_000_000 {
		t.Fatalf("context window = %v, want 1000000", metadata.contextWindow)
	}
	if metadata.maxOutput == nil || *metadata.maxOutput != 384_000 {
		t.Fatalf("max output = %v, want 384000", metadata.maxOutput)
	}
	if metadata.reasoningEfforts == nil || !reflect.DeepEqual(*metadata.reasoningEfforts, []string{"high", "low", "max"}) {
		t.Fatalf("efforts = %#v", metadata.reasoningEfforts)
	}
	if metadata.reasoningEffortMap == nil || (*metadata.reasoningEffortMap)["high"] != "max" {
		t.Fatalf("effort map = %#v", metadata.reasoningEffortMap)
	}
}

func TestNormalizeModelMetadataDoesNotGuessMissingValues(t *testing.T) {
	metadata := normalizeModelMetadata(json.RawMessage(`{"id":"deepseek-v4-flash"}`))
	if metadata.contextWindow != nil || metadata.maxOutput != nil || metadata.reasoningEfforts != nil || metadata.reasoningEffortMap != nil {
		t.Fatalf("sparse model metadata must remain unknown: %#v", metadata)
	}
}

func TestMergeModelMetadataKeepsCatalogFieldsAndAddsDetailLimits(t *testing.T) {
	merged, err := mergeModelMetadata(
		json.RawMessage(`{"id":"model","owned_by":"provider"}`),
		json.RawMessage(`{"id":"model","context_window":1000000,"max_output_tokens":384000}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err = json.Unmarshal(merged, &value); err != nil {
		t.Fatal(err)
	}
	if value["owned_by"] != "provider" || value["context_window"] != float64(1_000_000) || value["max_output_tokens"] != float64(384_000) {
		t.Fatalf("unexpected merged metadata: %#v", value)
	}
}

func TestOpenAIModelDetailUsesAuthenticatedStandardEndpoint(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models/vendor/model" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Fatal("missing detail probe authorization")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"vendor/model","context_window":1000000,"max_output_tokens":384000}`))
	}))
	defer upstream.Close()
	adapter := &OpenAIAdapter{}
	detail, err := adapter.DiscoverModel(context.Background(), Provider{BaseURL: upstream.URL + "/v1", APIKey: "secret"}, "vendor/model", upstream.Client())
	if err != nil {
		t.Fatal(err)
	}
	metadata := normalizeModelMetadata(detail.Metadata)
	if metadata.contextWindow == nil || *metadata.contextWindow != 1_000_000 || metadata.maxOutput == nil || *metadata.maxOutput != 384_000 {
		t.Fatalf("unexpected normalized detail: %#v", metadata)
	}
}

func TestAggregatePublicGroupIsConservative(t *testing.T) {
	oneMillion, twoMillion, max384, max128 := int64(1_000_000), int64(2_000_000), int64(384_000), int64(128_000)
	a := []string{"high", "max", "xhigh"}
	b := []string{"high", "max"}
	routes := []Route{
		{ContextWindowTokens: &oneMillion, MaxOutputTokens: &max384, SupportedReasoningEfforts: &a, Capabilities: Capabilities{Chat: CapabilitySupported, Streaming: CapabilitySupported, Tools: CapabilitySupported, Reasoning: CapabilitySupported}},
		{ContextWindowTokens: &twoMillion, MaxOutputTokens: &max128, SupportedReasoningEfforts: &b, Capabilities: Capabilities{Chat: CapabilitySupported, Streaming: CapabilityUnknown, Tools: CapabilitySupported, Reasoning: CapabilitySupported}},
	}
	entry := aggregatePublicGroup("group", routes)
	if entry.ContextWindow == nil || *entry.ContextWindow != oneMillion || entry.MaxOutputTokens == nil || *entry.MaxOutputTokens != max128 {
		t.Fatalf("unexpected minima: %#v", entry)
	}
	if entry.SupportedReasoningEfforts == nil || !reflect.DeepEqual(*entry.SupportedReasoningEfforts, []string{"high", "max"}) {
		t.Fatalf("unexpected effort intersection: %#v", entry.SupportedReasoningEfforts)
	}
	if entry.Capabilities.Streaming != CapabilityUnknown {
		t.Fatalf("streaming aggregate = %q", entry.Capabilities.Streaming)
	}
	routes[1].ContextWindowTokens = nil
	if value := aggregatePublicGroup("group", routes).ContextWindow; value != nil {
		t.Fatalf("unknown member must make group context unknown, got %v", value)
	}
}

func TestReasoningEffortRouteMapping(t *testing.T) {
	req := ChatRequest{ReasoningEffort: "xhigh", Raw: map[string]json.RawMessage{"reasoning_effort": json.RawMessage(`"xhigh"`)}}
	mapped, change := mapReasoningEffortForRoute(req, Route{ReasoningEffortMap: map[string]string{"xhigh": "max"}})
	if mapped.ReasoningEffort != "max" || change != "reasoning_effort mapped xhigh -> max" {
		t.Fatalf("mapped=%q change=%q", mapped.ReasoningEffort, change)
	}
	if string(mapped.Raw["reasoning_effort"]) != `"max"` || string(req.Raw["reasoning_effort"]) != `"xhigh"` {
		t.Fatalf("mapping must update a cloned raw request only")
	}
}

func TestValidateChatRequestAcceptsLiteralMax(t *testing.T) {
	req, err := ValidateChatRequest([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max"}`))
	if err != nil || req.ReasoningEffort != "max" {
		t.Fatalf("req=%#v err=%v", req, err)
	}
}

func TestValidateChatRequestAcceptsOpenAITextContentBlocksAndTools(t *testing.T) {
	raw := []byte(`{
		"model":"deepseek-v4-flash-ustc",
		"messages":[
			{"role":"system","content":[{"type":"text","text":"You are helpful."}]},
			{"role":"user","content":[{"type":"input_text","text":"Use the tool."}]},
			{"role":"assistant","content":[{"type":"text","text":""}],"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"test\"}"}}]},
			{"role":"tool","tool_call_id":"call_1","content":[{"type":"text","text":"result"}]}
		],
		"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}}}],
		"reasoning_effort":"max"
	}`)
	req, err := ValidateChatRequest(raw)
	if err != nil {
		t.Fatalf("ValidateChatRequest rejected OpenAI text blocks/tool history: %v", err)
	}
	if got := messagesText(req.Messages); !strings.Contains(got, "You are helpful.") || !strings.Contains(got, "result") || !strings.Contains(got, "lookup") {
		t.Fatalf("messagesText did not preserve text/tool accounting input: %q", got)
	}
	for i, message := range req.Messages {
		if message.Content != nil {
			if _, ok := message.Content.(string); !ok {
				t.Fatalf("messages[%d].content was not normalized for text-only upstreams: %#v", i, message.Content)
			}
		}
	}
}

func TestValidateChatRequestRejectsRemoteImageURL(t *testing.T) {
	_, err := ValidateChatRequest([]byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.invalid/a.png"}}]}]}`))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "invalid_image" {
		t.Fatalf("expected invalid_image, got %#v", err)
	}
}

func TestSchemaMigratesExistingDatabaseInPlace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(schemaV1); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT OR IGNORE INTO schema_migrations(version,applied_at) VALUES(1,1)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()

	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var version int
	if err = store.DB().QueryRowContext(context.Background(), `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != supportedSchemaVersion {
		t.Fatalf("version=%d err=%v", version, err)
	}
	for _, table := range []string{"provider_models", "routes"} {
		rows, queryErr := store.DB().Query(`PRAGMA table_info(` + table + `)`)
		if queryErr != nil {
			t.Fatal(queryErr)
		}
		columns := map[string]bool{}
		for rows.Next() {
			var cid, notNull, primaryKey int
			var name, columnType string
			var defaultValue any
			if scanErr := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); scanErr != nil {
				rows.Close()
				t.Fatal(scanErr)
			}
			columns[name] = true
		}
		rows.Close()
		for _, name := range []string{"context_window_tokens", "max_output_tokens", "reasoning_efforts_json"} {
			if !columns[name] {
				t.Fatalf("%s missing %s after migration", table, name)
			}
		}
		if table == "provider_models" {
			for _, name := range []string{"reasoning_effort_map_json", "cap_input_text", "cap_input_image", "cap_input_audio", "cap_output_text"} {
				if !columns[name] {
					t.Fatalf("%s missing %s after migration", table, name)
				}
			}
		}
		if table == "routes" {
			for _, name := range []string{"cap_chat_override", "cap_stream_override", "cap_tools_override", "cap_reasoning_override", "cap_input_text_override", "cap_input_image_override", "cap_input_audio_override", "cap_output_text_override"} {
				if !columns[name] {
					t.Fatalf("%s missing %s after migration", table, name)
				}
			}
		}
	}
	if _, err = store.DB().Exec(`INSERT INTO request_logs(id,downstream_key_name,client_model,success,http_status,started_at,duration_ms) VALUES('migrated-api-request','key','model',1,200,1,1)`); err != nil {
		t.Fatal(err)
	}
	var source string
	if err = store.DB().QueryRow(`SELECT source FROM request_logs WHERE id='migrated-api-request'`).Scan(&source); err != nil || source != "api" {
		t.Fatalf("migrated request source=%q err=%v", source, err)
	}
	if _, err = os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaV4BackfillsOfficialDeepSeekTextConversationDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	for version, schema := range []string{schemaV1, schemaV2} {
		if _, err = db.Exec(schema); err != nil {
			db.Close()
			t.Fatalf("apply schema v%d: %v", version+1, err)
		}
	}
	if _, err = db.Exec(`INSERT INTO schema_migrations(version,applied_at) VALUES(1,1),(2,2)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	result, err := db.Exec(`INSERT INTO providers(name,protocol,base_url,created_at,updated_at) VALUES('deepseek','openai','https://api.deepseek.com',1,1)`)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	providerID, err := result.LastInsertId()
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	result, err = db.Exec(`INSERT INTO provider_models(provider_id,upstream_model,metadata_json,first_seen_at,last_seen_at) VALUES(?,?,?,1,1)`, providerID, "deepseek-v4-flash", `{"id":"deepseek-v4-flash","object":"model","owned_by":"deepseek"}`)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	providerModelID, err := result.LastInsertId()
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO routes(provider_model_id,route_alias,cap_chat,cap_stream,cap_tools,cap_reasoning,created_at,updated_at) VALUES(?,?,'unknown','unknown','unsupported','unknown',1,1)`, providerModelID, "deepseek-v4-flash"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err = db.Exec(schemaV3); err != nil {
		db.Close()
		t.Fatalf("apply schema v3: %v", err)
	}
	if _, err = db.Exec(`INSERT INTO schema_migrations(version,applied_at) VALUES(3,3)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	result, err = db.Exec(`INSERT INTO provider_models(provider_id,upstream_model,metadata_json,first_seen_at,last_seen_at) VALUES(?,?,?,4,4)`, providerID, "deepseek-v4-pro", `{"id":"deepseek-v4-pro","object":"model","owned_by":"deepseek"}`)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	manualProviderModelID, err := result.LastInsertId()
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO routes(provider_model_id,route_alias,cap_chat,cap_stream,cap_tools,cap_reasoning,cap_chat_override,cap_stream_override,cap_tools_override,cap_reasoning_override,created_at,updated_at) VALUES(?,?,'unknown','unknown','unknown','unknown','unknown','unknown','unknown','unknown',4,4)`, manualProviderModelID, "deepseek-v4-pro"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()

	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var version int
	var caps Capabilities
	if err = store.DB().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != supportedSchemaVersion {
		t.Fatalf("version=%d err=%v", version, err)
	}
	if err = store.DB().QueryRow(`SELECT cap_chat,cap_stream,cap_tools,cap_reasoning,cap_input_text,cap_input_image,cap_input_audio,cap_output_text FROM provider_models WHERE id=?`, providerModelID).Scan(&caps.Chat, &caps.Streaming, &caps.Tools, &caps.Reasoning, &caps.InputText, &caps.InputImage, &caps.InputAudio, &caps.OutputText); err != nil {
		t.Fatal(err)
	}
	if caps.Chat != CapabilitySupported || caps.Streaming != CapabilitySupported || caps.Tools != CapabilitySupported || caps.Reasoning != CapabilitySupported || caps.InputText != CapabilitySupported || caps.InputImage != CapabilityUnsupported || caps.InputAudio != CapabilityUnsupported || caps.OutputText != CapabilitySupported {
		t.Fatalf("unexpected migrated DeepSeek capabilities: %#v", caps)
	}
	var chatOverride, streamOverride, toolsOverride, reasoningOverride sql.NullString
	if err = store.DB().QueryRow(`SELECT cap_chat_override,cap_stream_override,cap_tools_override,cap_reasoning_override FROM routes WHERE provider_model_id=?`, providerModelID).Scan(&chatOverride, &streamOverride, &toolsOverride, &reasoningOverride); err != nil {
		t.Fatal(err)
	}
	if chatOverride.Valid || streamOverride.Valid || reasoningOverride.Valid {
		t.Fatalf("legacy unknown overrides still mask learned defaults: chat=%#v stream=%#v reasoning=%#v", chatOverride, streamOverride, reasoningOverride)
	}
	if !toolsOverride.Valid || toolsOverride.String != CapabilityUnsupported {
		t.Fatalf("explicit unsupported override was not preserved: %#v", toolsOverride)
	}
	var imageOverride sql.NullString
	if err = store.DB().QueryRow(`SELECT cap_input_image_override FROM routes WHERE provider_model_id=?`, providerModelID).Scan(&imageOverride); err != nil {
		t.Fatal(err)
	}
	if imageOverride.Valid {
		t.Fatalf("schema v5 invented an image override instead of inheriting provider discovery: %#v", imageOverride)
	}
	var manualChatOverride, manualStreamOverride, manualToolsOverride, manualReasoningOverride sql.NullString
	if err = store.DB().QueryRow(`SELECT cap_chat_override,cap_stream_override,cap_tools_override,cap_reasoning_override FROM routes WHERE provider_model_id=?`, manualProviderModelID).Scan(&manualChatOverride, &manualStreamOverride, &manualToolsOverride, &manualReasoningOverride); err != nil {
		t.Fatal(err)
	}
	for name, override := range map[string]sql.NullString{"chat": manualChatOverride, "stream": manualStreamOverride, "tools": manualToolsOverride, "reasoning": manualReasoningOverride} {
		if !override.Valid || override.String != CapabilityUnknown {
			t.Fatalf("post-v3 manual %s unknown override was cleared: %#v", name, override)
		}
	}
	route, err := store.RouteByProviderModel(context.Background(), providerModelID)
	if err != nil {
		t.Fatal(err)
	}
	if route.Capabilities.Chat != CapabilitySupported || route.Capabilities.InputText != CapabilitySupported || route.Capabilities.OutputText != CapabilitySupported || route.Capabilities.Tools != CapabilityUnsupported {
		t.Fatalf("unexpected effective migrated route: %#v", route)
	}
	manualRoute, err := store.RouteByProviderModel(context.Background(), manualProviderModelID)
	if err != nil {
		t.Fatal(err)
	}
	if manualRoute.Capabilities.Chat != CapabilityUnknown || manualRoute.Capabilities.Streaming != CapabilityUnknown || manualRoute.Capabilities.Tools != CapabilityUnknown || manualRoute.Capabilities.Reasoning != CapabilityUnknown {
		t.Fatalf("post-v3 manual unknown overrides did not remain effective: %#v", manualRoute)
	}
}

func TestProviderSyncUpdatesInheritedRouteMetadata(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: "metadata-provider", Protocol: ProtocolOpenAI, BaseURL: "https://example.test/v1", APIKey: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	apply := func(contextWindow int64) {
		raw, _ := json.Marshal(map[string]any{"id": "model", "context_window": contextWindow, "max_output_tokens": 128_000, "supported_reasoning_efforts": []string{"high", "max"}})
		result := DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: "model", Metadata: raw, Capabilities: Capabilities{Chat: CapabilitySupported, Streaming: CapabilitySupported, Tools: CapabilitySupported, Reasoning: CapabilitySupported}}}}
		if applyErr := store.ApplyDiscovery(ctx, provider, result, "test", time.Now(), nil); applyErr != nil {
			t.Fatal(applyErr)
		}
	}
	apply(1_000_000)
	models, err := store.ListProviderModels(ctx, provider.ID)
	if err != nil || len(models) != 1 {
		t.Fatalf("models=%v err=%v", models, err)
	}
	route, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: models[0].ID, Alias: "model-alias", Enabled: true, PublicVisible: true, CostType: "free", Capabilities: models[0].Capabilities})
	if err != nil {
		t.Fatal(err)
	}
	if route.ContextWindowTokens == nil || *route.ContextWindowTokens != 1_000_000 || route.MetadataSources.ContextWindow != "upstream" {
		t.Fatalf("initial inherited route=%#v", route)
	}
	apply(2_000_000)
	route, err = store.Route(ctx, route.ID)
	if err != nil || route.ContextWindowTokens == nil || *route.ContextWindowTokens != 2_000_000 || route.ContextWindowTokensOverride != nil {
		t.Fatalf("updated inherited route=%#v err=%v", route, err)
	}
}
