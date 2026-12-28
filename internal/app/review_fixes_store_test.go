package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

func requireNullID(t *testing.T, name string, got sql.NullInt64, want int64, wantValid bool) {
	t.Helper()
	if got.Valid != wantValid || (wantValid && got.Int64 != want) {
		t.Fatalf("%s=%+v, want valid=%t value=%d", name, got, wantValid, want)
	}
}

// A request that is still running when an administrator deletes its group or
// provider must still be completed. The log keeps its snapshots and results;
// only the IDs of rows that no longer exist become NULL.
func TestFinishRequestCompletesAfterProviderOrGroupDeletedMidRequest(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		deleteProvider, deleteGroup bool
	}{
		{"provider deleted", true, false},
		{"group deleted", false, true},
		{"provider and group deleted", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := testStore(t)
			provider, model := cleanupModelFixture(t, store, "inflight", true)
			group, err := store.CreateGroup(ctx, "inflight-group", []int64{model.Route.ID}, true)
			if err != nil {
				t.Fatal(err)
			}
			const requestID = "finish-after-delete"
			if err = store.reservePlaygroundRequest(ctx, model.Route.Alias, requestID, time.Now(), nil); err != nil {
				t.Fatal(err)
			}
			if tc.deleteProvider {
				if err = store.DeleteProvider(ctx, provider.ID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.deleteGroup {
				if err = store.DeleteGroup(ctx, group.ID); err != nil {
					t.Fatal(err)
				}
			}
			inputTokens, outputTokens, reasoningTokens, cost := int64(120), int64(45), int64(9), int64(7300)
			record := RequestRecord{ID: requestID, GroupID: &group.ID, ActualRoute: model.Route, Success: true, HTTPStatus: 200, DurationMS: 1234, FallbackCount: 1, CostNano: &cost, Usage: Usage{InputTokens: &inputTokens, OutputTokens: &outputTokens, ReasoningTokens: &reasoningTokens, Quality: "exact"}}
			if err = store.FinishRequest(ctx, record); err != nil {
				t.Fatalf("completion was lost after the configuration was deleted: %v", err)
			}
			var success, status, fallback int
			var duration int64
			var groupID, routeID, providerID, input, output, reasoning, costNano sql.NullInt64
			var alias, providerName, quality string
			err = store.db.QueryRowContext(ctx, `SELECT success,http_status,duration_ms,fallback_count,model_group_id,actual_route_id,actual_route_alias,provider_id,provider_name,input_tokens,output_tokens,reasoning_tokens,usage_quality,cost_nano FROM request_logs WHERE id=?`, requestID).Scan(&success, &status, &duration, &fallback, &groupID, &routeID, &alias, &providerID, &providerName, &input, &output, &reasoning, &quality, &costNano)
			if err != nil {
				t.Fatal(err)
			}
			if success != 1 || status != 200 || duration != 1234 || fallback != 1 || quality != "exact" {
				t.Fatalf("completion data lost: success=%d status=%d duration=%d fallback=%d quality=%q", success, status, duration, fallback, quality)
			}
			requireNullID(t, "input_tokens", input, inputTokens, true)
			requireNullID(t, "output_tokens", output, outputTokens, true)
			requireNullID(t, "reasoning_tokens", reasoning, reasoningTokens, true)
			requireNullID(t, "cost_nano", costNano, cost, true)
			if alias != model.Route.Alias || providerName != provider.Name {
				t.Fatalf("snapshots lost: alias=%q provider=%q", alias, providerName)
			}
			requireNullID(t, "model_group_id", groupID, group.ID, !tc.deleteGroup)
			requireNullID(t, "provider_id", providerID, provider.ID, !tc.deleteProvider)
			// Deleting a provider cascades to its models and routes.
			requireNullID(t, "actual_route_id", routeID, model.Route.ID, !tc.deleteProvider)
		})
	}
}

// missingModelRoute returns a provider whose synced model was absent from three
// authoritative catalogs, so sync has marked its route unavailable.
func missingModelRoute(t *testing.T, store *Store, enabled bool) (Provider, ProviderModel, Route) {
	t.Helper()
	ctx := context.Background()
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: "missing-provider", Protocol: ProtocolOpenAI, BaseURL: "https://example.com/v1", APIKey: "fixture-only", AutoSync: boolp(false)})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: "synced-model"}}}, "test", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	models, err := store.ListProviderModels(ctx, provider.ID)
	if err != nil || len(models) != 1 {
		t.Fatalf("models=%v err=%v", models, err)
	}
	route, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: models[0].ID, Alias: "missing-route", Enabled: enabled, PublicVisible: true, CostType: "free"})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err = store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: true, HTTPStatus: 200}, "test", time.Now(), nil); err != nil {
			t.Fatal(err)
		}
	}
	model, err := store.ProviderModel(ctx, provider.ID, models[0].ID)
	if err != nil || model.MissingStreak != 3 || !model.ManagedBySync || model.Source != "discovered" {
		t.Fatalf("fixture model is not missing: %+v err=%v", model, err)
	}
	if route, err = store.Route(ctx, route.ID); err != nil || route.Available || route.Enabled != enabled {
		t.Fatalf("fixture route must be unavailable and keep enabled=%t: %+v err=%v", enabled, route, err)
	}
	return provider, model, route
}

func TestManualConversionRestoresAvailabilityOfMissingModelRoute(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("enabled %t", enabled), func(t *testing.T) {
			ctx := context.Background()
			store := testStore(t)
			provider, _, route := missingModelRoute(t, store, enabled)
			converted, err := store.AddManualModel(ctx, provider.ID, "synced-model")
			if err != nil {
				t.Fatal(err)
			}
			if converted.Source != "manual" || converted.ManagedBySync || converted.MissingStreak != 0 {
				t.Fatalf("model was not converted: %+v", converted)
			}
			if converted.Route == nil || !converted.Route.Available || converted.Route.Enabled != enabled {
				t.Fatalf("returned route not restored with enabled=%t: %+v", enabled, converted.Route)
			}
			after, err := store.Route(ctx, route.ID)
			if err != nil || !after.Available || after.Enabled != enabled {
				t.Fatalf("converted model's route must be available again with enabled=%t: %+v err=%v", enabled, after, err)
			}
			// A manual model is never marked missing again, so the route stays usable.
			for range 3 {
				if err = store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: true, HTTPStatus: 200}, "test", time.Now(), nil); err != nil {
					t.Fatal(err)
				}
			}
			if after, err = store.Route(ctx, route.ID); err != nil || !after.Available || after.Enabled != enabled {
				t.Fatalf("later syncs made the manual route unavailable again: %+v err=%v", after, err)
			}
		})
	}
}

func TestConfigImportConversionRestoresAvailabilityOfMissingModelRoute(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("enabled %t", enabled), func(t *testing.T) {
			ctx := context.Background()
			store := testStore(t)
			provider, model, route := missingModelRoute(t, store, enabled)
			doc := configDocument{Version: 1, Routes: []configRoute{{ProviderName: provider.Name, UpstreamModel: model.UpstreamModel, Input: RouteInput{Alias: route.Alias, Enabled: enabled, PublicVisible: true, CostType: "free"}}}}
			result, err := store.applyConfigImport(ctx, mustImportRevision(t, store, doc), doc, map[string]string{"route:" + route.Alias: "import"}, false)
			if err != nil || result["routes"] != 1 {
				t.Fatalf("import result=%v err=%v", result, err)
			}
			converted, err := store.ProviderModel(ctx, provider.ID, model.ID)
			if err != nil || converted.Source != "manual" || converted.ManagedBySync || converted.MissingStreak != 0 {
				t.Fatalf("imported model was not converted: %+v err=%v", converted, err)
			}
			after, err := store.Route(ctx, route.ID)
			if err != nil || !after.Available || after.Enabled != enabled {
				t.Fatalf("imported model's route must be available again with enabled=%t: %+v err=%v", enabled, after, err)
			}
		})
	}
}

// staleProviderChanges are the provider settings that decide which upstream
// answers a probe. Each one replaces the endpoint or account being probed.
var staleProviderChanges = []struct {
	name   string
	change func(*ProviderInput)
}{
	{"base url", func(in *ProviderInput) { in.BaseURL = "https://replacement.example.com/v1" }},
	{"api key", func(in *ProviderInput) { in.APIKey = "replacement-credential" }},
	{"protocol", func(in *ProviderInput) { in.Protocol = ProtocolAnthropic }},
}

func TestApplyDiscoveryRejectsCatalogFetchedFromReplacedEndpoint(t *testing.T) {
	for _, tc := range staleProviderChanges {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := testStore(t)
			input := ProviderInput{Name: "stale-endpoint", Protocol: ProtocolOpenAI, BaseURL: "https://old.example.com/v1", APIKey: "old-credential", AutoSync: boolp(false)}
			snapshot, err := store.CreateProvider(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			if err = store.ApplyDiscovery(ctx, snapshot, DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: "kept"}}}, "test", time.Now(), nil); err != nil {
				t.Fatal(err)
			}
			models, err := store.ListProviderModels(ctx, snapshot.ID)
			if err != nil || len(models) != 1 {
				t.Fatalf("models=%v err=%v", models, err)
			}
			route, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: models[0].ID, Alias: "kept-route", Enabled: true, CostType: "free"})
			if err != nil {
				t.Fatal(err)
			}
			// One more authoritative absence would mark the route unavailable.
			if _, err = store.db.Exec(`UPDATE provider_models SET missing_streak=2 WHERE id=?`, models[0].ID); err != nil {
				t.Fatal(err)
			}
			// The administrator replaces the endpoint while discovery is still
			// running against the old one.
			tc.change(&input)
			updated, err := store.UpdateProvider(ctx, snapshot.ID, input)
			if err != nil {
				t.Fatal(err)
			}
			before, err := store.ListProviderModels(ctx, snapshot.ID)
			if err != nil {
				t.Fatal(err)
			}
			stale := DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: "from-old-endpoint"}}}
			err = store.ApplyDiscovery(ctx, snapshot, stale, "automatic", time.Now(), nil)
			if err == nil || !strings.Contains(err.Error(), "changed during discovery") {
				t.Fatalf("catalog from the replaced endpoint was applied: %v", err)
			}
			after, err := store.ListProviderModels(ctx, snapshot.ID)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("stale discovery changed the catalog: before=%+v after=%+v err=%v", before, after, err)
			}
			if routeAfter, routeErr := store.Route(ctx, route.ID); routeErr != nil || !routeAfter.Available {
				t.Fatalf("stale discovery marked a route unavailable: %+v err=%v", routeAfter, routeErr)
			}
			current, err := store.Provider(ctx, snapshot.ID)
			if err != nil || current.LastSyncError == "" || current.BaseURL != updated.BaseURL || current.APIKey != updated.APIKey || current.Protocol != updated.Protocol {
				t.Fatalf("updated provider settings or the failed run were lost: %+v err=%v", current, err)
			}
			var runStatus string
			var authoritative int
			if err = store.db.QueryRow(`SELECT status,authoritative FROM model_sync_runs WHERE provider_id=? ORDER BY id DESC LIMIT 1`, snapshot.ID).Scan(&runStatus, &authoritative); err != nil || runStatus != "failed" || authoritative != 0 {
				t.Fatalf("stale run status=%q authoritative=%d err=%v", runStatus, authoritative, err)
			}
			// A result fetched with the current settings is still applied.
			fresh := DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: "kept"}, {ID: "from-new-endpoint"}}}
			if err = store.ApplyDiscovery(ctx, current, fresh, "automatic", time.Now(), nil); err != nil {
				t.Fatalf("up-to-date discovery was rejected: %v", err)
			}
			models, err = store.ListProviderModels(ctx, snapshot.ID)
			if err != nil || len(models) != 2 {
				t.Fatalf("up-to-date discovery not applied: %+v err=%v", models, err)
			}
			for _, model := range models {
				if model.MissingStreak != 0 {
					t.Fatalf("missing streak not reset by the current catalog: %+v", model)
				}
			}
			if current, err = store.Provider(ctx, snapshot.ID); err != nil || current.LastSyncError != "" {
				t.Fatalf("successful sync did not clear the error: %+v err=%v", current, err)
			}
		})
	}
}

func TestApplyModelDetailRejectsDetailFetchedFromReplacedEndpoint(t *testing.T) {
	for _, tc := range staleProviderChanges {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := testStore(t)
			input := ProviderInput{Name: "stale-detail", Protocol: ProtocolOpenAI, BaseURL: "https://old.example.com/v1", APIKey: "old-credential", AutoSync: boolp(false)}
			snapshot, err := store.CreateProviderWithModel(ctx, input, "detail-model")
			if err != nil {
				t.Fatal(err)
			}
			models, err := store.ListProviderModels(ctx, snapshot.ID)
			if err != nil || len(models) != 1 {
				t.Fatalf("models=%v err=%v", models, err)
			}
			// An applied detail resets the missing streak, which exposes it.
			if _, err = store.db.Exec(`UPDATE provider_models SET missing_streak=2 WHERE id=?`, models[0].ID); err != nil {
				t.Fatal(err)
			}
			tc.change(&input)
			updated, err := store.UpdateProvider(ctx, snapshot.ID, input)
			if err != nil {
				t.Fatal(err)
			}
			before, err := store.ProviderModel(ctx, snapshot.ID, models[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			detail := DiscoveredModel{Metadata: json.RawMessage(`{"context_window":32000}`)}
			_, err = store.ApplyModelDetail(ctx, snapshot, models[0].ID, detail)
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
				t.Fatalf("detail fetched from the replaced endpoint was applied: %v", err)
			}
			after, err := store.ProviderModel(ctx, snapshot.ID, models[0].ID)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("rejected detail changed the model: before=%+v after=%+v err=%v", before, after, err)
			}
			applied, err := store.ApplyModelDetail(ctx, updated, models[0].ID, detail)
			if err != nil || applied.ContextWindowTokens == nil || *applied.ContextWindowTokens != 32000 || applied.MissingStreak != 0 {
				t.Fatalf("up-to-date detail was not applied: %+v err=%v", applied, err)
			}
		})
	}
}

// copyDatabaseFiles copies the named files of a database (suffixes "" and
// "-wal" are the main and write-ahead-log files) to a new location.
func copyDatabaseFiles(t *testing.T, from, to string, suffixes ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range suffixes {
		data, err := os.ReadFile(from + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(to+suffix, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// presentSettingKeys opens the database file at path read-only and returns, in
// order, which of keys are stored in settings.
func presentSettingKeys(t *testing.T, path string, keys []string) []string {
	t.Helper()
	db, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=ro", filepath.ToSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	found := []string{}
	for _, key := range keys {
		var n int
		if err = db.QueryRow(`SELECT count(*) FROM settings WHERE key=?`, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 1 {
			found = append(found, key)
		}
	}
	sort.Strings(found)
	return found
}

// walOnlyStore opens a gateway database whose main file is fully checkpointed
// and then commits one settings row per key through a connection that never
// checkpoints. While the store stays open (until test cleanup) those rows exist
// only in the -wal file, like the files a killed gateway leaves behind.
func walOnlyStore(t *testing.T, path string, keys ...string) {
	t.Helper()
	ctx := context.Background()
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = store.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	conn, err := store.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err = conn.ExecContext(ctx, `PRAGMA wal_autocheckpoint=0`); err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		if _, err = conn.ExecContext(ctx, `INSERT INTO settings(key,value_json,updated_at) VALUES(?,'true',1)`, key); err != nil {
			t.Fatal(err)
		}
	}
	// Prove the scenario: a copy of the main file alone must not contain the rows.
	mainOnly := filepath.Join(t.TempDir(), "main-only.db")
	copyDatabaseFiles(t, path, mainOnly, "")
	if found := presentSettingKeys(t, mainOnly, keys); len(found) != 0 {
		t.Fatalf("rows %v were already checkpointed into the main file", found)
	}
	if info, statErr := os.Stat(path + "-wal"); statErr != nil || info.Size() == 0 {
		t.Fatalf("expected a populated -wal file: %v", statErr)
	}
}

func requireOwnerOnly(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("%s has mode %04o, want 0600", filepath.Base(path), info.Mode().Perm())
	}
}

func requireNoFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s must not exist: %v", filepath.Base(path), err)
	}
}

func TestRestoreDatabaseIncludesCommittedWALTransactionsOfSource(t *testing.T) {
	keys := []string{"wal-only-a", "wal-only-b"}
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, dir string) string
	}{
		{"writer still attached", func(t *testing.T, dir string) string {
			path := filepath.Join(dir, "source.db")
			walOnlyStore(t, path, keys...)
			return path
		}},
		{"main and wal files copied after a crash", func(t *testing.T, dir string) string {
			origin := filepath.Join(dir, "origin.db")
			walOnlyStore(t, origin, keys...)
			crashed := filepath.Join(dir, "crashed", "source.db")
			copyDatabaseFiles(t, origin, crashed, "", "-wal")
			return crashed
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			source := tc.prepare(t, dir)
			livePath := filepath.Join(dir, "live", "gateway.db")
			if _, err := RestoreDatabase(ctx, livePath, source); err != nil {
				t.Fatal(err)
			}
			requireOwnerOnly(t, livePath)
			requireNoFile(t, livePath+"-wal")
			requireNoFile(t, livePath+"-shm")
			restored, err := OpenStore(livePath)
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			if err = restored.IntegrityCheck(ctx); err != nil {
				t.Fatal(err)
			}
			if found := presentSettingKeys(t, livePath, keys); !reflect.DeepEqual(found, keys) {
				t.Fatalf("restore dropped committed transactions that were only in the source -wal file: restored %v, want %v", found, keys)
			}
		})
	}
}

func TestRestoreDatabaseSafetyBackupIncludesLiveWALTransactions(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	liveKeys := []string{"live-wal-a", "live-wal-b"}
	origin := filepath.Join(dir, "origin.db")
	walOnlyStore(t, origin, liveKeys...)
	// The live database as a killed gateway leaves it: main file plus -wal, no process attached.
	livePath := filepath.Join(dir, "live", "gateway.db")
	copyDatabaseFiles(t, origin, livePath, "", "-wal")
	sourceStore := testStore(t)
	if err := sourceStore.PutSetting(ctx, "restored-marker", true); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "backup.db")
	if err := sourceStore.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	before, err := RestoreDatabase(ctx, livePath, backup)
	if err != nil {
		t.Fatal(err)
	}
	requireOwnerOnly(t, before)
	if found := presentSettingKeys(t, before, liveKeys); !reflect.DeepEqual(found, liveKeys) {
		t.Fatalf("safety backup lost committed transactions that were only in the live -wal file: found %v, want %v", found, liveKeys)
	}
	// The stale -wal file must not survive to be replayed onto the restored database.
	requireOwnerOnly(t, livePath)
	requireNoFile(t, livePath+"-wal")
	requireNoFile(t, livePath+"-shm")
	restored, err := OpenStore(livePath)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if err = restored.IntegrityCheck(ctx); err != nil {
		t.Fatal(err)
	}
	if found := presentSettingKeys(t, livePath, append([]string{"restored-marker"}, liveKeys...)); !reflect.DeepEqual(found, []string{"restored-marker"}) {
		t.Fatalf("restored database has %v, want only the restore source's rows", found)
	}
}

func TestRestoreDatabaseRejectsInvalidSourceBeforeTouchingLiveDatabase(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	livePath := filepath.Join(dir, "gateway.db")
	live, err := OpenStore(livePath)
	if err != nil {
		t.Fatal(err)
	}
	if err = live.PutSetting(ctx, "live-marker", true); err != nil {
		t.Fatal(err)
	}
	if err = live.Close(); err != nil {
		t.Fatal(err)
	}
	liveBytes, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatal(err)
	}
	notGateway := filepath.Join(dir, "other.db")
	other, err := sql.Open("sqlite3", fmt.Sprintf("file:%s", filepath.ToSlash(notGateway)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = other.Exec(`CREATE TABLE unrelated(id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if err = other.Close(); err != nil {
		t.Fatal(err)
	}
	garbage := filepath.Join(dir, "garbage.db")
	if err = os.WriteFile(garbage, []byte(strings.Repeat("not a database ", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{garbage, notGateway, filepath.Join(dir, "missing.db")} {
		if before, restoreErr := RestoreDatabase(ctx, livePath, source); restoreErr == nil || before != "" {
			t.Fatalf("invalid source %s accepted: before=%q err=%v", filepath.Base(source), before, restoreErr)
		}
	}
	after, err := os.ReadFile(livePath)
	if err != nil || !reflect.DeepEqual(liveBytes, after) {
		t.Fatalf("rejected restore changed the live database: %v", err)
	}
	for _, pattern := range []string{".before-restore-*", ".restore.tmp"} {
		if matches, _ := filepath.Glob(livePath + pattern); len(matches) != 0 {
			t.Fatalf("rejected restore left %v behind", matches)
		}
	}
}
