package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func storeReasoningPolicy() *KeyReasoningPolicy {
	return &KeyReasoningPolicy{
		Default: KeyReasoningRule{Mode: "force", Effort: "high"},
		Models: map[string]KeyReasoningRule{
			"independent-model": {Mode: "force", Effort: "low"},
			"client-choice":     {Mode: "follow"},
		},
	}
}

func seedStoreReasoningCatalog(t *testing.T, store *Store) {
	t.Helper()
	ctx := context.Background()
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: "reasoning-catalog", Protocol: ProtocolOpenAI, BaseURL: "http://127.0.0.1:1", APIKey: "synthetic-upstream-secret"})
	if err != nil {
		t.Fatal(err)
	}
	model, err := store.AddManualModel(ctx, provider.ID, "reasoning-model")
	if err != nil {
		t.Fatal(err)
	}
	efforts := []string{"low", "high"}
	route, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: model.ID, Alias: "reasoning-member", Enabled: true, CostType: "free", SupportedReasoningEfforts: &efforts})
	if err != nil {
		t.Fatal(err)
	}
	// Groups remain public catalog entries after secret-free fresh imports,
	// whose providers are intentionally left pending configuration.
	for _, name := range []string{"default-model", "independent-model", "client-choice"} {
		if _, err := store.CreateGroup(ctx, name, []int64{route.ID}, true); err != nil {
			t.Fatal(err)
		}
	}
}

func requireStoreReasoningPolicy(t *testing.T, got KeyReasoningPolicy, want *KeyReasoningPolicy) {
	t.Helper()
	normalized, err := normalizeKeyReasoningPolicy(want)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, normalized) {
		t.Fatalf("policy = %#v; want %#v", got, normalized)
	}
}

func TestKeyReasoningSchemaV10MigratesV8(t *testing.T) {
	for _, startingVersion := range []int{8, 9} {
		t.Run(fmt.Sprintf("from-v%d", startingVersion), func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "v8.db")
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			for _, schema := range []string{schemaV1, schemaV2, schemaV3, schemaV5, schemaV6, schemaV7, schemaV8} {
				if _, err := db.Exec(schema); err != nil {
					db.Close()
					t.Fatal(err)
				}
			}
			for version := 1; version <= startingVersion; version++ {
				if _, err := db.Exec(`INSERT INTO schema_migrations(version,applied_at) VALUES(?,1)`, version); err != nil {
					db.Close()
					t.Fatal(err)
				}
			}
			if _, err := db.Exec(`INSERT INTO downstream_keys(id,name,token_hash,display_prefix,last4,enabled,permission_mode,created_at,updated_at) VALUES(1,'historical',?,'synthetic','old1',1,'all',1,1)`, tokenHash("synthetic-old-key")); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO request_logs(id,downstream_key_name,client_model,success,http_status,started_at,duration_ms) VALUES('historical','historical','model',1,200,1,1)`); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			store, err := OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			var version int
			if err := store.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != supportedSchemaVersion {
				t.Fatalf("schema version = %d: %v", version, err)
			}
			var reservedVersionCount int
			if err := store.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version=9`).Scan(&reservedVersionCount); err != nil {
				t.Fatal(err)
			}
			if (startingVersion == 8 && reservedVersionCount != 0) || (startingVersion == 9 && reservedVersionCount != 1) {
				t.Fatalf("reserved v9 migration was altered: start=%d, count=%d", startingVersion, reservedVersionCount)
			}
			key, err := store.AuthenticateKey(ctx, "synthetic-old-key")
			if err != nil {
				t.Fatal(err)
			}
			requireStoreReasoningPolicy(t, key.ReasoningPolicy, nil)
			var policy, audit sql.NullString
			if err := store.db.QueryRow(`SELECT reasoning_policy_json FROM downstream_keys WHERE id=1`).Scan(&policy); err != nil || policy.Valid {
				t.Fatalf("historical policy should remain NULL: %v, %v", policy, err)
			}
			if err := store.db.QueryRow(`SELECT reasoning_json FROM request_logs WHERE id='historical'`).Scan(&audit); err != nil || audit.Valid {
				t.Fatalf("historical audit should remain NULL: %v, %v", audit, err)
			}
			logs, err := store.ListRequestLogs(ctx, LogFilter{})
			if err != nil {
				t.Fatal(err)
			}
			item := logs["items"].([]map[string]any)[0]
			if value, exists := item["reasoning"]; !exists || value != nil {
				t.Fatalf("historical reasoning = %#v", item)
			}
			// A second migration must not re-add columns or change the stored NULLs.
			if err := store.migrate(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestKeyReasoningCRUDAndLegacyPatch(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	seedStoreReasoningCatalog(t, store)
	key, err := store.CreateKey(ctx, KeyInput{Name: "reasoning-key", PermissionMode: "all", ReasoningPolicy: storeReasoningPolicy()}, "synthetic-reasoning-key")
	if err != nil {
		t.Fatal(err)
	}
	requireStoreReasoningPolicy(t, key.ReasoningPolicy, storeReasoningPolicy())
	if !KeyAllowsModel(key, "unlisted-model") || len(key.AllowedModels) != 0 {
		t.Fatal("all-mode policy overrides unexpectedly changed model permissions")
	}
	listed, err := store.ListKeys(ctx)
	if err != nil || len(listed) != 1 {
		t.Fatalf("list = %v, %v", listed, err)
	}
	requireStoreReasoningPolicy(t, listed[0].ReasoningPolicy, storeReasoningPolicy())
	authenticated, err := store.AuthenticateKey(ctx, "synthetic-reasoning-key")
	if err != nil {
		t.Fatal(err)
	}
	requireStoreReasoningPolicy(t, authenticated.ReasoningPolicy, storeReasoningPolicy())
	server := testServer(t, store)
	patch := func(body string, status int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPatch, "/admin/api/keys/1", strings.NewReader(body))
		r.SetPathValue("id", fmt.Sprint(key.ID))
		w := httptest.NewRecorder()
		server.adminKeyUpdate(w, r)
		if w.Code != status {
			t.Fatalf("PATCH = %d: %s", w.Code, w.Body.String())
		}
	}
	patch(`{"name":"legacy-renamed","permission_mode":"all","allowed_models":[]}`, http.StatusOK)
	key, err = store.Key(ctx, key.ID)
	if err != nil {
		t.Fatal(err)
	}
	requireStoreReasoningPolicy(t, key.ReasoningPolicy, storeReasoningPolicy())
	rotated, err := store.RotateKey(ctx, key.ID, "synthetic-rotated-key")
	if err != nil {
		t.Fatal(err)
	}
	requireStoreReasoningPolicy(t, rotated.ReasoningPolicy, storeReasoningPolicy())
	if _, err := store.AuthenticateKey(ctx, "synthetic-reasoning-key"); err == nil {
		t.Fatal("rotated old credential still authenticates")
	}
	authenticated, err = store.AuthenticateKey(ctx, "synthetic-rotated-key")
	if err != nil {
		t.Fatal(err)
	}
	requireStoreReasoningPolicy(t, authenticated.ReasoningPolicy, storeReasoningPolicy())
	for _, invalid := range []string{`{"default":{"mode":"invalid"}}`, `{"default":{"mode":"force"}}`, `{"default":{"mode":"force","effort":"default"}}`} {
		patch(`{"name":"invalid-update","reasoning_policy":`+invalid+`}`, http.StatusBadRequest)
	}
	key, err = store.Key(ctx, key.ID)
	if err != nil {
		t.Fatal(err)
	}
	requireStoreReasoningPolicy(t, key.ReasoningPolicy, storeReasoningPolicy())
	patch(`{"name":"reset","reasoning_policy":{"default":{"mode":"follow"},"models":{}}}`, http.StatusOK)
	key, err = store.Key(ctx, key.ID)
	if err != nil {
		t.Fatal(err)
	}
	requireStoreReasoningPolicy(t, key.ReasoningPolicy, nil)
	if err := store.DeleteKey(ctx, key.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Key(ctx, key.ID); err == nil {
		t.Fatal("deleted key remained readable")
	}
	// An omitted policy on creation is normalized before its SQL write, rather
	// than relying only on normalization when the row is subsequently scanned.
	created, err := store.CreateKey(ctx, KeyInput{Name: "default-policy"}, "synthetic-default-policy")
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := store.db.QueryRow(`SELECT reasoning_policy_json FROM downstream_keys WHERE id=?`, created.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var stored KeyReasoningPolicy
	if err := json.Unmarshal([]byte(raw), &stored); err != nil || stored.Default.Mode != "follow" {
		t.Fatalf("creation did not persist normalized default: %q, %v", raw, err)
	}
	if _, err := store.CreateKey(ctx, KeyInput{Name: "invalid-create", ReasoningPolicy: &KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "default"}}}, "synthetic-invalid-key"); err == nil {
		t.Fatal("invalid create policy was accepted")
	}
}

func TestKeyReasoningConfigRoundTripAndLegacyOverride(t *testing.T) {
	ctx := context.Background()
	source := testStore(t)
	seedStoreReasoningCatalog(t, source)
	if _, err := source.CreateKey(ctx, KeyInput{Name: "policy-export", PermissionMode: "all", ReasoningPolicy: storeReasoningPolicy()}, "synthetic-export-key"); err != nil {
		t.Fatal(err)
	}
	doc, err := testServer(t, source).exportConfig(ctx)
	if err != nil || len(doc.Keys) != 1 || doc.Keys[0].ReasoningPolicy == nil {
		t.Fatalf("export = %#v: %v", doc.Keys, err)
	}
	destination := testStore(t)
	if _, err := destination.applyConfigImport(ctx, mustImportRevision(t, destination, doc), doc, nil, false); err != nil {
		t.Fatal(err)
	}
	keys, err := destination.ListKeys(ctx)
	if err != nil || len(keys) != 1 || keys[0].Enabled {
		t.Fatalf("fresh import should create disabled placeholder: %#v, %v", keys, err)
	}
	requireStoreReasoningPolicy(t, keys[0].ReasoningPolicy, storeReasoningPolicy())
	reexported, err := testServer(t, destination).exportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	requireStoreReasoningPolicy(t, *reexported.Keys[0].ReasoningPolicy, storeReasoningPolicy())
	// Simulate an old exported document that has never had a policy property.
	doc.Keys[0].ReasoningPolicy = nil
	if _, err := destination.applyConfigImport(ctx, mustImportRevision(t, destination, doc), doc, map[string]string{"key:policy-export": "import"}, false); err != nil {
		t.Fatal(err)
	}
	key, err := destination.Key(ctx, keys[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	requireStoreReasoningPolicy(t, key.ReasoningPolicy, storeReasoningPolicy())
	doc.Keys[0].ReasoningPolicy = &KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "follow"}, Models: map[string]KeyReasoningRule{}}
	if _, err := destination.applyConfigImport(ctx, mustImportRevision(t, destination, doc), doc, map[string]string{"key:policy-export": "import"}, false); err != nil {
		t.Fatal(err)
	}
	key, err = destination.Key(ctx, keys[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	requireStoreReasoningPolicy(t, key.ReasoningPolicy, nil)
	doc.Keys[0].ReasoningPolicy = &KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force"}}
	revision := mustConfigRevision(t, destination)
	bound := bindInvalidImport(t, revision, doc, false)
	var api *APIError
	if _, err := destination.applyConfigImport(ctx, bound, doc, map[string]string{"key:policy-export": "import"}, false); !errors.As(err, &api) || api.Code != "invalid_config" {
		t.Fatalf("expected invalid_config for invalid import policy, got %v", err)
	}
	if got := mustConfigRevision(t, destination); got != revision {
		t.Fatal("invalid policy import changed database state")
	}
}

func TestKeyReasoningLogAuditNullVersusCapturedEmpty(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	for _, id := range []string{"historical", "captured-empty"} {
		if err := store.reservePlaygroundRequest(ctx, "model", id, time.Now(), nil); err != nil {
			t.Fatal(err)
		}
	}
	tokens := int64(0)
	audit := &ReasoningRequestAudit{}
	if err := store.FinishRequest(ctx, RequestRecord{ID: "captured-empty", Success: true, HTTPStatus: 200, Usage: Usage{ReasoningTokens: &tokens}, Reasoning: audit}); err != nil {
		t.Fatal(err)
	}
	logs, err := store.ListRequestLogs(ctx, LogFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var expected any
	encoded, _ := json.Marshal(audit)
	if err := json.Unmarshal(encoded, &expected); err != nil {
		t.Fatal(err)
	}
	for _, item := range logs["items"].([]map[string]any) {
		if item["id"] == "historical" {
			if value, exists := item["reasoning"]; !exists || value != nil {
				t.Fatalf("historical reasoning = %#v", item)
			}
			if _, exists := item["reasoning_tokens"]; exists {
				t.Fatal("historical unknown reasoning tokens became known")
			}
		} else {
			if !reflect.DeepEqual(item["reasoning"], expected) || item["reasoning"] == nil || item["reasoning_tokens"] != tokens {
				t.Fatalf("captured reasoning = %#v, want %#v", item, expected)
			}
		}
	}
}

func TestKeyReasoningFutureSchemaRestoreRejectedBeforeWrites(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	source := filepath.Join(dir, "future.db")
	db, err := sql.Open("sqlite3", source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations(version INTEGER,applied_at INTEGER); INSERT INTO schema_migrations VALUES(?,1)`, supportedSchemaVersion+1); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(dir, "unchanged.db")
	const content = "synthetic unchanged destination"
	if err := os.WriteFile(live, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreDatabase(ctx, live, source); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("supported version %d", supportedSchemaVersion)) {
		t.Fatalf("future-schema restore = %v", err)
	}
	got, err := os.ReadFile(live)
	if err != nil || string(got) != content {
		t.Fatalf("restore modified destination: %q, %v", got, err)
	}
	if store, err := OpenStore(source); err == nil {
		store.Close()
		t.Fatal("future-schema database opened")
	}
}
