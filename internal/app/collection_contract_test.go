package app

import (
	"context"
	"encoding/json"
	"testing"
)

func assertEmptyJSONArray(t *testing.T, name string, value any, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %s: %v", name, err)
	}
	if string(raw) != "[]" {
		t.Fatalf("%s encoded as %s, want []", name, raw)
	}
}

func TestEmptyCollectionContractsEncodeAsArrays(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()

	providers, err := store.ListProviders(ctx)
	assertEmptyJSONArray(t, "providers", providers, err)
	models, err := store.ListProviderModels(ctx, 999)
	assertEmptyJSONArray(t, "provider models", models, err)
	routes, err := store.ListRoutes(ctx, false)
	assertEmptyJSONArray(t, "routes", routes, err)
	groups, err := store.ListGroups(ctx, true)
	assertEmptyJSONArray(t, "groups", groups, err)
	groupRoutes, err := store.GroupRoutes(ctx, 999)
	assertEmptyJSONArray(t, "group routes", groupRoutes, err)
	keys, err := store.ListKeys(ctx)
	assertEmptyJSONArray(t, "keys", keys, err)
	permissions, err := store.keyPermissions(ctx, 999)
	assertEmptyJSONArray(t, "key permissions", permissions, err)
	providerRefs, err := store.ProviderReferences(ctx, 999)
	assertEmptyJSONArray(t, "provider references", providerRefs, err)
	routeRefs, err := store.RouteReferences(ctx, 999)
	assertEmptyJSONArray(t, "route references", routeRefs, err)
	publicModels, err := store.PublicModels(ctx, DownstreamKey{PermissionMode: "all"})
	assertEmptyJSONArray(t, "public models", publicModels, err)
	dashboard, err := store.Dashboard(ctx)
	if err != nil {
		t.Fatal(err)
	}
	days := dashboard["days"].([]map[string]any)
	if len(days) != 7 {
		t.Fatalf("empty dashboard: got %d days, want 7", len(days))
	}
	for _, day := range days {
		if day["requests"] != int64(0) || day["input_tokens"] != int64(0) || day["output_tokens"] != int64(0) {
			t.Fatalf("empty dashboard: nonzero day %v", day)
		}
	}
	if dashboard["group_total"] != int64(0) || dashboard["today_success_rate"] != nil || dashboard["running"] != 0 {
		t.Fatalf("empty dashboard: groups=%v rate=%v running=%v", dashboard["group_total"], dashboard["today_success_rate"], dashboard["running"])
	}
	assertEmptyJSONArray(t, "dashboard.group_share", dashboard["group_share"], nil)
	assertEmptyJSONArray(t, "dashboard.route_usage", dashboard["route_usage"], nil)
}

func TestGroupWithoutRoutesEncodesNestedRoutesAsArray(t *testing.T) {
	store := testStore(t)
	group, err := store.CreateGroup(context.Background(), "empty-group", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	assertEmptyJSONArray(t, "group.routes", group.Routes, nil)
}
