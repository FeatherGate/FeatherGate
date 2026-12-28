package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestKeyReasoningForcePrecedesClientEffortValidation(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct {
			Effort string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || (body.Effort != "high" && body.Effort != "") {
			t.Errorf("upstream effort=%q error=%v", body.Effort, err)
		}
		reasoningFlowReply(w, false)
	}))
	t.Cleanup(upstream.Close)
	store := testStore(t)
	seedReasoningFlow(t, store, upstream.URL, upstream.URL)
	if _, err := store.DB().Exec(`UPDATE routes SET reasoning_efforts_json='["high"]'`); err != nil {
		t.Fatal(err)
	}
	server := testServer(t, store)
	t.Cleanup(server.CloseUpstreams)
	policy := KeyReasoningPolicy{
		Default: KeyReasoningRule{Mode: "force", Effort: "high"},
		Models: map[string]KeyReasoningRule{
			"general-chat": {Mode: "follow"},
			"route-2":      {Mode: "force", Effort: "high"},
		},
	}
	forcedToken := reasoningFlowKey(t, store, "validation-force", "selected", []string{"route-1", "general-chat"}, policy)
	followToken := reasoningFlowKey(t, store, "validation-follow", "all", nil, KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "follow"}})
	for _, tc := range []struct {
		name, model, token, effort, messages, received string
		status                                         int
	}{
		{"unknown string", "route-1", forcedToken, `"private-client-control\nsecret"`, `[{"role":"user","content":"hi"}]`, "[unrecognized]", 200},
		{"oversized string", "route-1", forcedToken, `"` + strings.Repeat("private", 2000) + `"`, `[{"role":"user","content":"hi"}]`, "[unrecognized]", 200},
		{"incompatible known effort", "route-1", forcedToken, `"max"`, `[{"role":"user","content":"hi"}]`, "max", 200},
		{"known effort", "route-1", forcedToken, `"high"`, `[{"role":"user","content":"hi"}]`, "high", 200},
		{"null effort", "route-1", forcedToken, `null`, `[{"role":"user","content":"hi"}]`, "", 200},
		{"ordinary follow unknown", "route-1", followToken, `"private-client-control"`, `[{"role":"user","content":"hi"}]`, "[unrecognized]", 200},
		{"model follow unknown", "general-chat", forcedToken, `"private-client-control"`, `[{"role":"user","content":"hi"}]`, "[unrecognized]", 200},
		{"ordinary follow incompatible tool history", "route-1", followToken, `"low"`, `[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"test","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":"ok"},{"role":"user","content":"hi"}]`, "low", 200},
		{"model follow incompatible tool history", "general-chat", forcedToken, `"low"`, `[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"test","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":"ok"},{"role":"user","content":"hi"}]`, "low", 200},
		{"force preserves ACL", "route-2", forcedToken, `"private-client-control"`, `[{"role":"user","content":"hi"}]`, "", 403},
		{"force preserves messages validation", "route-1", forcedToken, `"private-client-control"`, `[]`, "", 400},
		{"force preserves effort type", "route-1", forcedToken, `{"private":"control"}`, `[{"role":"user","content":"hi"}]`, "", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := calls.Load()
			body := []byte(`{"model":"` + tc.model + `","messages":` + tc.messages + `,"reasoning_effort":` + tc.effort + `}`)
			response := request(server.Handler(), http.MethodPost, "/v1/chat/completions", "api.example.invalid", tc.token, body)
			if response.Code != tc.status {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			if tc.status != 200 {
				if calls.Load() != before {
					t.Fatal("rejected request reached upstream")
				}
				return
			}
			if calls.Load() != before+1 {
				t.Fatal("force did not dispatch exactly once")
			}
			audit, attempts := reasoningFlowLog(t, store, response.Header().Get("X-Request-ID"))
			force := tc.token == forcedToken && tc.model != "general-chat"
			wantMode, wantEffective := "follow", tc.received
			if force {
				wantMode, wantEffective = "force", "high"
			}
			if audit.ReceivedEffort != tc.received || audit.EffectiveEffort != wantEffective || audit.PolicyMode != wantMode || len(attempts) != 1 {
				t.Fatalf("audit=%+v attempts=%+v", audit, attempts)
			}
			encoded, err := json.Marshal(audit)
			if err != nil || strings.Contains(string(encoded), "private") || strings.Contains(string(encoded), "secret") {
				t.Fatalf("unbounded client effort entered audit: %s error=%v", encoded, err)
			}
		})
	}
	if _, err := ValidateChatRequest([]byte(`{"model":"route-1","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"private-client-control"}`)); err != nil {
		t.Fatal("unknown string effort must remain eligible for audited fallback", err)
	}
}

func TestKeyReasoningCatalogValidationOnCreate(t *testing.T) {
	force := func(effort string) KeyReasoningRule { return KeyReasoningRule{Mode: "force", Effort: effort} }
	follow := KeyReasoningRule{Mode: "follow"}
	for _, tc := range []struct {
		name    string
		mode    string
		allowed []string
		setup   string
		policy  KeyReasoningPolicy
		valid   bool
	}{
		{"intersection valid", "all", nil, "", KeyReasoningPolicy{Default: force("high")}, true},
		{"global enum outside intersection", "all", nil, "", KeyReasoningPolicy{Default: force("low")}, false},
		{"none not advertised", "all", nil, "", KeyReasoningPolicy{Default: force("none")}, false},
		{"none advertised", "selected", []string{"route-1"}, `UPDATE routes SET reasoning_efforts_json='["none","high"]' WHERE route_alias='route-1'`, KeyReasoningPolicy{Default: force("none")}, true},
		{"model outside intersection", "all", nil, "", KeyReasoningPolicy{Default: follow, Models: map[string]KeyReasoningRule{"general-chat": force("low")}}, false},
		{"model supported", "all", nil, "", KeyReasoningPolicy{Default: follow, Models: map[string]KeyReasoningRule{"route-2": force("low")}}, true},
		{"unknown model", "all", nil, "", KeyReasoningPolicy{Default: follow, Models: map[string]KeyReasoningRule{"missing": force("high")}}, false},
		{"unknown metadata", "selected", []string{"route-1"}, `UPDATE routes SET reasoning_efforts_json=NULL WHERE route_alias='route-1'`, KeyReasoningPolicy{Default: force("high")}, false},
		{"empty metadata", "selected", []string{"route-1"}, `UPDATE routes SET reasoning_efforts_json='[]' WHERE route_alias='route-1'`, KeyReasoningPolicy{Default: force("high")}, false},
		{"follow unknown metadata", "all", nil, `UPDATE routes SET reasoning_efforts_json=NULL`, KeyReasoningPolicy{Default: follow}, true},
		{"inaccessible model does not constrain default", "selected", []string{"route-2"}, `UPDATE routes SET reasoning_efforts_json=NULL WHERE route_alias='route-1'`, KeyReasoningPolicy{Default: force("high")}, true},
		{"follow overrides exempt unknown models", "all", nil, `UPDATE routes SET reasoning_efforts_json=NULL WHERE route_alias='route-1'`, KeyReasoningPolicy{Default: force("high"), Models: map[string]KeyReasoningRule{"route-1": follow, "general-chat": follow}}, true},
		{"empty accessible catalog", "selected", []string{"missing"}, "", KeyReasoningPolicy{Default: force("high")}, false},
		{"all models exempt", "selected", []string{"route-1"}, "", KeyReasoningPolicy{Default: force("high"), Models: map[string]KeyReasoningRule{"route-1": follow}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := testStore(t)
			seedReasoningFlow(t, store, "http://127.0.0.1:1", "http://127.0.0.1:1")
			if _, err := store.DB().Exec(`UPDATE routes SET reasoning_efforts_json='["high"]' WHERE route_alias='route-1'`); err != nil {
				t.Fatal(err)
			}
			if tc.setup != "" {
				if _, err := store.DB().Exec(tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			revision := mustConfigRevision(t, store)
			_, err := store.CreateKey(context.Background(), KeyInput{Name: "catalog-test", PermissionMode: tc.mode, AllowedModels: tc.allowed, ReasoningPolicy: &tc.policy}, "synthetic-catalog-test")
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%t error=%v", tc.valid, err)
			}
			if !tc.valid && mustConfigRevision(t, store) != revision {
				t.Fatal("invalid policy mutated configuration")
			}
		})
	}
}

func TestKeyReasoningLegacyOmissionAndPermissionChanges(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	seedReasoningFlow(t, store, "http://127.0.0.1:1", "http://127.0.0.1:1")
	policy := KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "high"}}
	key, err := store.CreateKey(ctx, KeyInput{Name: "legacy-force", PermissionMode: "selected", AllowedModels: []string{"route-1"}, ReasoningPolicy: &policy}, "synthetic-legacy-force")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`UPDATE routes SET reasoning_efforts_json=NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AuthenticateKey(ctx, "synthetic-legacy-force"); err != nil {
		t.Fatal("metadata change broke key authentication:", err)
	}
	if _, err := store.ListKeys(ctx); err != nil {
		t.Fatal("metadata change broke key listing:", err)
	}
	input := KeyInput{Name: "legacy-renamed", PermissionMode: "selected", AllowedModels: []string{"route-1"}}
	if _, err := store.UpdateKey(ctx, key.ID, input); err != nil {
		t.Fatal("omitted policy with unchanged permissions must remain compatible:", err)
	}
	input.ReasoningPolicy = &policy
	if _, err := store.UpdateKey(ctx, key.ID, input); err == nil {
		t.Fatal("explicit invalid policy update was accepted")
	}
	input.ReasoningPolicy = nil
	input.AllowedModels = []string{"route-2"}
	if _, err := store.UpdateKey(ctx, key.ID, input); err == nil {
		t.Fatal("permission change accepted an incompatible retained policy")
	}
}

func TestKeyReasoningImportValidatesUpdatedCatalog(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	seedStoreReasoningCatalog(t, store)
	if _, err := store.DB().Exec(`UPDATE routes SET reasoning_efforts_json='["high"]'`); err != nil {
		t.Fatal(err)
	}
	server := testServer(t, store)
	doc, err := server.exportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The existing catalog supports high, while this import atomically replaces
	// its member metadata with low and adds a key using that new choice.
	low := []string{"low"}
	doc.Routes[0].Input.SupportedReasoningEfforts = &low
	doc.Keys = []KeyInput{{Name: "import-low", PermissionMode: "all", ReasoningPolicy: &KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "low"}}}}
	decisions := map[string]string{"route:reasoning-member": "import"}
	if _, err := store.applyConfigImport(ctx, mustImportRevision(t, store, doc), doc, decisions, false); err != nil {
		t.Fatal("import did not validate against its updated metadata:", err)
	}
	keys, err := store.ListKeys(ctx)
	if err != nil || len(keys) != 1 || keys[0].ReasoningPolicy.Default.Effort != "low" {
		t.Fatalf("imported keys=%+v error=%v", keys, err)
	}
	// high would have been valid before the first import, but must now fail.
	doc.Keys = []KeyInput{{Name: "import-high", PermissionMode: "all", ReasoningPolicy: &KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "high"}}}}
	revision := mustConfigRevision(t, store)
	if _, err := store.applyConfigImport(ctx, mustImportRevision(t, store, doc), doc, decisions, false); err == nil || !strings.Contains(err.Error(), "does not advertise forced reasoning effort") {
		t.Fatalf("expected post-import catalog rejection, got %v", err)
	}
	if mustConfigRevision(t, store) != revision {
		t.Fatal("rejected policy import did not roll back")
	}
}

func TestAdminKeyReasoningModelsUsesEffectiveCatalog(t *testing.T) {
	store := testStore(t)
	seedReasoningFlow(t, store, "http://127.0.0.1:1", "http://127.0.0.1:1")
	if _, err := store.DB().Exec(`UPDATE routes SET reasoning_efforts_json='["high"]' WHERE route_alias='route-1'`); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	testServer(t, store).adminKeyReasoningModels(response, httptest.NewRequest(http.MethodGet, "/admin/api/keys/reasoning-models", nil))
	var body struct {
		Items []PublicModelCatalogEntry `json:"items"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &body) != nil || len(body.Items) != 3 {
		t.Fatalf("catalog response=%d %s", response.Code, response.Body.String())
	}
	for _, model := range body.Items {
		if model.ID == "general-chat" && (model.SupportedReasoningEfforts == nil || len(*model.SupportedReasoningEfforts) != 1 || (*model.SupportedReasoningEfforts)[0] != "high") {
			t.Fatalf("group catalog did not use effective intersection: %+v", model)
		}
	}
}
