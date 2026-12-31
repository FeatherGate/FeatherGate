package app

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Keep legacy validation errors while returning structured conflict details.
func writeEditError(w http.ResponseWriter, err error) {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		writeAPIError(w, apiErr)
		return
	}
	writeJSON(w, 400, map[string]any{"error": err.Error()})
}

// actionTarget reads the snapshot confirmed by the operator. Only omission
// opts older clients out of the version check, just like PATCH without revision.
func actionTarget(w http.ResponseWriter, r *http.Request) (int64, editRevision, bool) {
	id, ok := pathID(w, r)
	if !ok {
		return 0, "", false
	}
	values := r.Header.Values("X-Config-Revision")
	if len(values) == 0 {
		return id, "", true
	}
	if len(values) != 1 || strings.TrimSpace(values[0]) == "" || strings.Contains(values[0], ",") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "expected one non-empty X-Config-Revision"})
		return 0, "", false
	}
	return id, editRevision(values[0]), true
}

func (s *Server) adminProvidersList(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.ListProviders(r.Context())
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": v})
}
func (s *Server) adminProvidersCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ProviderInput
		Model string `json:"model"`
	}
	if !decodeJSON(w, r, &in, 1<<20) {
		return
	}
	p, err := s.store.CreateProviderWithModel(r.Context(), in.ProviderInput, in.Model)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	var syncErr string
	if p.Status == "ready" {
		if err = s.syncProvider(r.Context(), p.ID, "create"); err != nil {
			syncErr = err.Error()
		}
	}
	p, err = s.store.Provider(r.Context(), p.ID)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	p.Revision = p.editToken()
	p.APIKey = ""
	models, _ := s.store.ListProviderModels(r.Context(), p.ID)
	p.countModels(models)
	writeJSON(w, 201, map[string]any{"provider": p, "models": models, "sync_error": syncErr})
}
func (s *Server) adminProviderGet(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	p, err := s.store.Provider(r.Context(), id)
	if err != nil {
		notFound(w)
		return
	}
	p.Revision = p.editToken()
	p.APIKey = ""
	models, _ := s.store.ListProviderModels(r.Context(), id)
	p.countModels(models)
	writeJSON(w, 200, map[string]any{"provider": p, "models": models})
}

func (p *Provider) countModels(models []ProviderModel) {
	p.ModelCount, p.RouteCount = len(models), 0
	for _, model := range models {
		if model.Route != nil {
			p.RouteCount++
		}
	}
}

func (s *Server) adminProviderUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		ProviderInput
		Revision editRevision `json:"revision"`
	}
	if !decodeJSON(w, r, &in, 1<<20) {
		return
	}
	p, err := s.store.updateProvider(r.Context(), id, in.ProviderInput, in.Revision)
	if err != nil {
		writeEditError(w, err)
		return
	}
	p.Revision = p.editToken()
	p.APIKey = ""
	writeJSON(w, 200, p)
}
func (s *Server) adminProviderDelete(w http.ResponseWriter, r *http.Request) {
	id, revision, ok := actionTarget(w, r)
	if !ok {
		return
	}
	refs, err := s.store.deleteProviderIfCurrent(r.Context(), id, revision, r.URL.Query().Get("confirm") == "true")
	if err != nil {
		writeAPIError(w, err)
		return
	}
	if len(refs) > 0 {
		writeJSON(w, 409, map[string]any{"error": "provider is referenced by model groups", "affected_groups": refs, "confirmation_required": true})
		return
	}
	w.WriteHeader(204)
}
func (s *Server) adminProviderModels(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	v, err := s.store.ListProviderModels(r.Context(), id)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": v})
}
func (s *Server) adminProviderModelManual(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		Model string `json:"model"`
	}
	if !decodeJSON(w, r, &in, 64<<10) {
		return
	}
	m, err := s.store.AddManualModel(r.Context(), id, in.Model)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	if s.refreshRouteModelPricing(r.Context(), m.ID) {
		m, err = s.store.ProviderModel(r.Context(), id, m.ID)
		if err != nil {
			writeAPIError(w, err)
			return
		}
	}
	writeJSON(w, 201, m)
}
func (s *Server) adminProviderModelDelete(w http.ResponseWriter, r *http.Request) {
	providerID, ok := pathID(w, r)
	if !ok {
		return
	}
	modelID, err := strconv.ParseInt(r.PathValue("model_id"), 10, 64)
	if err != nil || modelID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid provider model id"})
		return
	}
	if r.URL.Query().Get("confirm") != "true" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "deleting a missing model also removes its route and model group memberships", "confirmation_required": true})
		return
	}
	if err = s.store.DeleteMissingProviderModel(r.Context(), providerID, modelID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			notFound(w)
		} else {
			writeAPIError(w, err)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (s *Server) adminProviderModelRefreshMetadata(w http.ResponseWriter, r *http.Request) {
	providerID, ok := pathID(w, r)
	if !ok {
		return
	}
	modelID, err := strconv.ParseInt(r.PathValue("model_id"), 10, 64)
	if err != nil || modelID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid provider model id"})
		return
	}
	provider, err := s.store.Provider(r.Context(), providerID)
	if err != nil {
		notFound(w)
		return
	}
	model, err := s.store.ProviderModel(r.Context(), providerID, modelID)
	if err != nil {
		notFound(w)
		return
	}
	if provider.Status != "ready" || provider.APIKey == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "provider API key is not configured"})
		return
	}
	adapter, err := s.adapters.Get(provider.Protocol)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	detailAdapter, supported := adapter.(ModelDetailDiscoverer)
	if !supported {
		writeJSON(w, http.StatusNotImplemented, map[string]any{"error": "provider protocol has no model detail probe"})
		return
	}
	probeCtx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	detail, err := detailAdapter.DiscoverModel(probeCtx, provider, model.UpstreamModel, s.gateway.httpClient(10*time.Second))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	if isDirectOpenAIPricingProvider(provider.Protocol, provider.BaseURL) {
		officialOpenAIDocs.refreshPricing(probeCtx, s.gateway.httpClient(3*time.Second), model.UpstreamModel)
	}
	applyCtx, cancelApply := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancelApply()
	updated, err := s.store.ApplyModelDetail(applyCtx, provider, modelID, detail)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}
func (s *Server) adminProviderSync(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.syncProvider(r.Context(), id, "manual"); err != nil {
		writeJSON(w, 502, map[string]any{"error": err.Error()})
		return
	}
	models, _ := s.store.ListProviderModels(r.Context(), id)
	writeJSON(w, 200, map[string]any{"ok": true, "models": models})
}
func (s *Server) adminProvidersSyncAll(w http.ResponseWriter, r *http.Request) {
	result := s.syncAll(r.Context(), "manual")
	writeJSON(w, 200, result)
}

func (s *Server) syncProvider(ctx context.Context, id int64, trigger string) error {
	p, err := s.store.Provider(ctx, id)
	if err != nil {
		return err
	}
	if p.Status != "ready" || p.APIKey == "" {
		return errors.New("provider API key is not configured")
	}
	adapter, err := s.adapters.Get(p.Protocol)
	if err != nil {
		return err
	}
	started := time.Now()
	toCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	result, discoverErr := adapter.Discover(toCtx, p, s.gateway.httpClient(10*time.Second))
	applyCtx, cancelApply := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancelApply()
	if err := s.store.ApplyDiscovery(applyCtx, p, result, trigger, started, discoverErr); err != nil {
		return err
	}
	return discoverErr
}
func (s *Server) syncAll(ctx context.Context, trigger string) map[string]any {
	return s.syncProviders(ctx, trigger, false)
}

// syncProviders synchronizes every eligible provider, or only those whose
// latest synchronization failed.
func (s *Server) syncProviders(ctx context.Context, trigger string, failedOnly bool) map[string]any {
	providers, err := s.store.ListProviders(ctx)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	items := []map[string]any{}
	success := 0
	for _, p := range providers {
		if (!p.AutoSync && trigger == "automatic") || (failedOnly && p.LastSyncError == "") {
			continue
		}
		err := s.syncProvider(ctx, p.ID, trigger)
		item := map[string]any{"id": p.ID, "name": p.Name, "ok": err == nil}
		if err != nil {
			item["error"] = err.Error()
		} else {
			success++
		}
		items = append(items, item)
	}
	return map[string]any{"ok": success == len(items), "success": success, "total": len(items), "items": items}
}

func (s *Server) adminRoutesList(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.ListRoutes(r.Context(), false)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	for i := range v {
		v[i].Revision = v[i].editToken()
	}
	writeJSON(w, 200, map[string]any{"items": v})
}
func (s *Server) adminRoutesCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RouteInput
		InputPrice  optionalRouteCreatePrice `json:"input_price_nano"`
		OutputPrice optionalRouteCreatePrice `json:"output_price_nano"`
	}
	if !decodeJSON(w, r, &body, 1<<20) {
		return
	}
	in := body.RouteInput
	in.InputPriceNano, in.inputPriceSpecified = body.InputPrice.value, body.InputPrice.present
	in.OutputPriceNano, in.outputPriceSpecified = body.OutputPrice.value, body.OutputPrice.present
	if wantsRoutePricingDefaults(in) && validateRouteInput(in) == nil {
		s.refreshRouteModelPricing(r.Context(), in.ProviderModelID)
	}
	v, err := s.store.CreateRoute(r.Context(), in)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	v.ProviderAPIKey = ""
	v.ProviderBaseURL = ""
	v.Revision = v.editToken()
	writeJSON(w, 201, v)
}
func (s *Server) adminRouteUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		RouteInput
		Revision editRevision `json:"revision"`
	}
	if !decodeJSON(w, r, &in, 1<<20) {
		return
	}
	v, err := s.store.updateRouteIfCurrent(r.Context(), id, in.RouteInput, in.Revision)
	if err != nil {
		writeEditError(w, err)
		return
	}
	v.ProviderAPIKey = ""
	v.ProviderBaseURL = ""
	v.Revision = v.editToken()
	writeJSON(w, 200, v)
}
func (s *Server) adminRouteReferences(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	v, err := s.store.RouteReferences(r.Context(), id)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"affected_groups": v})
}
func (s *Server) adminRouteDelete(w http.ResponseWriter, r *http.Request) {
	id, revision, ok := actionTarget(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	var expectedModelID *int64
	if query.Has("provider_model_id") {
		modelID, err := strconv.ParseInt(query.Get("provider_model_id"), 10, 64)
		if err != nil || modelID <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid provider model id"})
			return
		}
		expectedModelID = &modelID
	}
	refs, err := s.store.deleteRouteIfCurrent(r.Context(), id, expectedModelID, revision, query.Get("confirm") == "true")
	if err != nil {
		writeAPIError(w, err)
		return
	}
	if len(refs) > 0 {
		writeJSON(w, 409, map[string]any{"error": "route is referenced by model groups", "affected_groups": refs, "confirmation_required": true})
		return
	}
	w.WriteHeader(204)
}

type groupInput struct {
	Name          string  `json:"name"`
	Enabled       *bool   `json:"enabled,omitempty"`
	PublicVisible *bool   `json:"public_visible,omitempty"`
	RouteIDs      []int64 `json:"route_ids"`
}

func (s *Server) adminGroupsList(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.ListGroups(r.Context(), true)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	for i := range v {
		v[i].Revision = v[i].editToken()
	}
	writeJSON(w, 200, map[string]any{"items": v})
}
func (s *Server) adminGroupsCreate(w http.ResponseWriter, r *http.Request) {
	var in groupInput
	if !decodeJSON(w, r, &in, 1<<20) {
		return
	}
	enabled := in.Enabled == nil || *in.Enabled
	public := in.PublicVisible == nil || *in.PublicVisible
	g, err := s.store.CreateGroupWithState(r.Context(), in.Name, enabled, public, in.RouteIDs)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	for i := range g.Routes {
		g.Routes[i].ProviderAPIKey = ""
		g.Routes[i].ProviderBaseURL = ""
	}
	g.Revision = g.editToken()
	writeJSON(w, 201, g)
}
func (s *Server) adminGroupUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		groupInput
		Revision editRevision `json:"revision"`
	}
	if !decodeJSON(w, r, &in, 1<<20) {
		return
	}
	g, err := s.store.updateGroup(r.Context(), id, in.groupInput, in.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		notFound(w)
		return
	}
	if err != nil {
		writeEditError(w, err)
		return
	}
	for i := range g.Routes {
		g.Routes[i].ProviderAPIKey = ""
		g.Routes[i].ProviderBaseURL = ""
	}
	g.Revision = g.editToken()
	writeJSON(w, 200, g)
}
func (s *Server) adminGroupDelete(w http.ResponseWriter, r *http.Request) {
	id, revision, ok := actionTarget(w, r)
	if !ok {
		return
	}
	if err := s.store.deleteGroupIfCurrent(r.Context(), id, revision); err != nil {
		writeAPIError(w, err)
		return
	}
	w.WriteHeader(204)
}
func (s *Server) adminGroupSuggest(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	routes, err := s.store.GroupRoutes(r.Context(), id)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"route_ids": SuggestedRouteOrder(routes)})
}

func (s *Server) adminKeyReasoningModels(w http.ResponseWriter, r *http.Request) {
	models, err := s.store.PublicModelCatalog(r.Context(), DownstreamKey{PermissionMode: "all"})
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": models})
}

func (s *Server) adminKeysList(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.ListKeys(r.Context())
	if err != nil {
		writeAPIError(w, err)
		return
	}
	for i := range v {
		v[i].Revision = v[i].editToken()
	}
	writeJSON(w, 200, map[string]any{"items": v})
}
func (s *Server) adminKeysCreate(w http.ResponseWriter, r *http.Request) {
	var in KeyInput
	if !decodeJSON(w, r, &in, 1<<20) {
		return
	}
	plain, err := randomToken("sk-gw-", 32)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	k, err := s.store.CreateKey(r.Context(), in, plain)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	k.Revision = k.editToken()
	writeJSON(w, 201, map[string]any{"key": k, "secret": plain, "warning": "This secret is shown once and cannot be recovered."})
}
func (s *Server) adminKeyUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		KeyInput
		Revision editRevision `json:"revision"`
	}
	if !decodeJSON(w, r, &in, 1<<20) {
		return
	}
	k, err := s.store.updateKey(r.Context(), id, in.KeyInput, in.Revision)
	if err != nil {
		writeEditError(w, err)
		return
	}
	k.Revision = k.editToken()
	writeJSON(w, 200, k)
}
func (s *Server) adminKeyRotate(w http.ResponseWriter, r *http.Request) {
	id, revision, ok := actionTarget(w, r)
	if !ok {
		return
	}
	plain, err := randomToken("sk-gw-", 32)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	k, err := s.store.rotateKeyIfCurrent(r.Context(), id, plain, revision)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	k.Revision = k.editToken()
	writeJSON(w, 200, map[string]any{"key": k, "secret": plain, "warning": "The previous secret is now invalid. This secret is shown once."})
}
func (s *Server) adminKeyDelete(w http.ResponseWriter, r *http.Request) {
	id, revision, ok := actionTarget(w, r)
	if !ok {
		return
	}
	if err := s.store.deleteKeyIfCurrent(r.Context(), id, revision); err != nil {
		writeAPIError(w, err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) adminDashboard(w http.ResponseWriter, r *http.Request) {
	values, err := reportParams(r, "invalid_dashboard_query")
	if err != nil {
		writeAPIError(w, err)
		return
	}
	loc, err := parseReportZone(values, "invalid_dashboard_query")
	if err != nil {
		writeAPIError(w, err)
		return
	}
	if loc == nil {
		loc = s.store.shanghai
	}
	v, err := s.store.dashboardIn(r.Context(), time.Now().In(loc))
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, 200, v)
}
