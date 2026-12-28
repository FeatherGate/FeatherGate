package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These local regression probes retain the original audit boundary scenarios.
// Each probe must pass without reproducing the original defect.
func TestAuditDatabaseFinishAfterParentDelete(t *testing.T) {
	for _, parent := range []string{"provider", "group"} {
		t.Run(parent, func(t *testing.T) {
			s := testStore(t)
			ctx := context.Background()
			k, group := seedGateway(t, s, "https://one.example", "https://two.example")
			route := group.Routes[0]
			if err := s.ReserveRequest(ctx, k, group.Name, "in-flight", time.Now()); err != nil {
				t.Fatal(err)
			}
			var err error
			if parent == "provider" {
				err = s.DeleteProvider(ctx, route.ProviderID)
			} else {
				err = s.DeleteGroup(ctx, group.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			err = s.FinishRequest(ctx, RequestRecord{ID: "in-flight", GroupID: &group.ID, ActualRoute: &route, Success: true, HTTPStatus: 200, DurationMS: 1234})
			if err != nil {
				t.Fatalf("completion failed after parent deletion: %v", err)
			}
			var success, status, duration int
			var groupID, routeID, providerID sql.NullInt64
			var alias, providerName string
			if err = s.db.QueryRowContext(ctx, `SELECT success,http_status,duration_ms,model_group_id,actual_route_id,provider_id,actual_route_alias,provider_name FROM request_logs WHERE id='in-flight'`).Scan(&success, &status, &duration, &groupID, &routeID, &providerID, &alias, &providerName); err != nil {
				t.Fatal(err)
			}
			if success != 1 || status != 200 || duration != 1234 {
				t.Fatalf("completion data lost: %d %d %d", success, status, duration)
			}
			requireNullID(t, "model_group_id", groupID, group.ID, parent != "group")
			requireNullID(t, "actual_route_id", routeID, route.ID, parent != "provider")
			requireNullID(t, "provider_id", providerID, route.ProviderID, parent != "provider")
			if alias != route.Alias || providerName != route.ProviderName {
				t.Fatalf("completion snapshots lost: alias=%q provider=%q", alias, providerName)
			}
		})
	}
}

func TestAuditDatabaseManualModelRestoresAvailability(t *testing.T) {
	for _, viaImport := range []bool{false, true} {
		t.Run(map[bool]string{false: "manual", true: "import"}[viaImport], func(t *testing.T) {
			s := testStore(t)
			ctx := context.Background()
			p, model := cleanupModelFixture(t, s, "audit-manual", true)
			for i := 0; i < 3; i++ {
				missCleanupModel(t, s, p)
			}
			var err error
			if viaImport {
				_, err = importManualModel(ctx, s.db, p, model.UpstreamModel)
			} else {
				_, err = s.AddManualModel(ctx, p.ID, model.UpstreamModel)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.ProviderModel(ctx, p.ID, model.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Source != "manual" || got.ManagedBySync || got.MissingStreak != 0 || got.Route == nil || !got.Route.Available {
				t.Fatalf("manual conversion did not restore route availability: %+v", got)
			}
			// ProviderModel returns the admin catalog representation, which clears
			// ProviderAPIKey and ProviderBaseURL. Resolve the public route exactly
			// as request execution does before checking runtime eligibility.
			groupID, routes, err := s.ResolveModel(ctx, got.Route.Alias)
			if err != nil || groupID != nil || len(routes) != 1 || routes[0].ID != got.Route.ID || !routes[0].Available {
				t.Fatalf("restored public route could not be resolved: group=%v route_count=%d err=%v", groupID, len(routes), err)
			}
			if routes[0].ProviderStatus != "ready" || routes[0].ProviderAPIKey == "" {
				t.Fatal("runtime route is missing its ready provider or credential")
			}
			if len(filterRoutes(routes, ChatRequest{Model: got.Route.Alias})) != 1 {
				t.Fatal("restored route rejected by routing")
			}
		})
	}
}

func TestAuditDatabaseStaleDiscoveryAfterUpdate(t *testing.T) {
	for _, change := range []string{"base_url", "api_key", "protocol"} {
		t.Run(change, func(t *testing.T) {
			s := testStore(t)
			ctx := context.Background()
			input := ProviderInput{Name: "audit-stale", Protocol: ProtocolOpenAI, BaseURL: "https://old.example", APIKey: "synthetic-old-key"}
			old, err := s.CreateProvider(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "base_url":
				input.BaseURL = "https://new.example"
			case "api_key":
				input.APIKey = "synthetic-new-key"
			case "protocol":
				input.Protocol = ProtocolAnthropic
			}
			if _, err = s.UpdateProvider(ctx, old.ID, input); err != nil {
				t.Fatal(err)
			}
			err = s.ApplyDiscovery(ctx, old, DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: "old-endpoint-only-model"}}}, "audit", time.Now(), nil)
			if err == nil || !strings.Contains(err.Error(), "changed during discovery") {
				t.Fatalf("stale result was not rejected: %v", err)
			}
			models, err := s.ListProviderModels(ctx, old.ID)
			if err != nil || len(models) != 0 {
				t.Fatalf("stale result changed catalog: %+v %v", models, err)
			}
			current, err := s.Provider(ctx, old.ID)
			if err != nil || current.BaseURL != input.BaseURL || current.APIKey != input.APIKey || current.Protocol != input.Protocol || current.LastSyncError == "" {
				t.Fatalf("updated provider or rejection state lost: %+v %v", current, err)
			}
			var runStatus string
			var authoritative int
			if err = s.db.QueryRowContext(ctx, `SELECT status,authoritative FROM model_sync_runs WHERE provider_id=? ORDER BY id DESC LIMIT 1`, old.ID).Scan(&runStatus, &authoritative); err != nil || runStatus != "failed" || authoritative != 0 {
				t.Fatalf("stale run status=%q authoritative=%d err=%v", runStatus, authoritative, err)
			}
		})
	}
}

func TestAuditDatabaseNestedListPoolStarvation(t *testing.T) {
	// One free connection is the deterministic equivalent of all eight production
	// connections being held by outer result sets before nested queries start.
	for _, list := range []string{"models", "keys", "groups"} {
		t.Run(list, func(t *testing.T) {
			s := testStore(t)
			_, group := seedGateway(t, s, "https://one.example", "https://two.example")
			s.db.SetMaxOpenConns(1)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			var err error
			switch list {
			case "models":
				_, err = s.ListProviderModels(ctx, group.Routes[0].ProviderID)
			case "keys":
				_, err = s.ListKeys(ctx)
			case "groups":
				_, err = s.ListGroups(ctx, true)
			}
			if err != nil {
				t.Fatalf("list failed with one available connection: %v", err)
			}
			if s.db.Stats().WaitCount != 0 {
				t.Fatal("list waited for a nested connection")
			}
		})
	}
}

func auditCopyFile(t *testing.T, source, destination string) {
	t.Helper()
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(destination, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func auditMakeWALFixture(t *testing.T, marker string) string {
	t.Helper()
	ctx := context.Background()
	s, err := OpenStore(filepath.Join(t.TempDir(), "writer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err = s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.PutSetting(ctx, marker, "committed-in-wal"); err != nil {
		t.Fatal(err)
	}
	mainOnly := filepath.Join(t.TempDir(), "main-only.db")
	auditCopyFile(t, s.path, mainOnly)
	auditAssertMarkerMissing(t, mainOnly, marker)
	fixture := filepath.Join(t.TempDir(), "fixture.db")
	auditCopyFile(t, s.path, fixture)
	auditCopyFile(t, s.path+"-wal", fixture+"-wal")
	return fixture
}

func auditAssertMarkerMissing(t *testing.T, path, marker string) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(path)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var value string
	err = db.QueryRow(`SELECT value_json FROM settings WHERE key=?`, marker).Scan(&value)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected marker absent from %s, value=%q err=%v", filepath.Base(path), value, err)
	}
}

func auditAssertMarkerPreserved(t *testing.T, path, marker string) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(path)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var raw, value string
	if err = db.QueryRow(`SELECT value_json FROM settings WHERE key=?`, marker).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal([]byte(raw), &value); err != nil || value != "committed-in-wal" {
		t.Fatalf("committed WAL marker changed in %s: value=%q err=%v", filepath.Base(path), value, err)
	}
}

func TestAuditDatabaseRestorePreservesSourceWAL(t *testing.T) {
	source := auditMakeWALFixture(t, "audit_source_wal")
	live := filepath.Join(t.TempDir(), "restored.db")
	if _, err := RestoreDatabase(context.Background(), live, source); err != nil {
		t.Fatal(err)
	}
	auditAssertMarkerPreserved(t, live, "audit_source_wal")
}

func TestAuditDatabaseRestoreSafetyBackupPreservesTargetWAL(t *testing.T) {
	live := auditMakeWALFixture(t, "audit_target_wal")
	sourceStore := testStore(t)
	source := filepath.Join(t.TempDir(), "source-backup.db")
	if err := sourceStore.Backup(context.Background(), source); err != nil {
		t.Fatal(err)
	}
	before, err := RestoreDatabase(context.Background(), live, source)
	if err != nil {
		t.Fatal(err)
	}
	auditAssertMarkerPreserved(t, before, "audit_target_wal")
	if _, err = os.Stat(live + "-wal"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old WAL still exists or stat failed: %v", err)
	}
	auditAssertMarkerMissing(t, live, "audit_target_wal")
}
