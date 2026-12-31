package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

func (s *Server) adminRequests(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	exclusive, err := parseEndExclusive(q)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	distinctNames, err := parseReportFlag(q, "distinct_names", "invalid_request_filter")
	if err != nil {
		writeAPIError(w, err)
		return
	}
	f := LogFilter{
		Query: q.Get("q"), Source: q.Get("source"), Endpoint: q.Get("endpoint"), Model: q.Get("model"),
		KeyName: q.Get("key_name"), RouteAlias: q.Get("route_alias"), ProviderName: q.Get("provider_name"),
		Outcome: q.Get("outcome"), CostType: q.Get("cost_type"), Effort: q.Get("effort"),
		Delivery: q.Get("delivery"), StreamOutcome: q.Get("stream_outcome"), FailureKind: q.Get("failure_kind"),
		EndExclusive: exclusive, DistinctNames: distinctNames,
	}
	if v, _ := strconv.Atoi(q.Get("limit")); v > 0 {
		f.Limit = v
	}
	if v, _ := strconv.Atoi(q.Get("offset")); v >= 0 {
		f.Offset = v
	}
	invalidFilter := func(name string) {
		writeAPIError(w, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "invalid_request_filter", Message: "Invalid request filter: " + name})
	}
	for name, dest := range map[string]**int64{"key_id": &f.KeyID, "group_id": &f.GroupID, "route_id": &f.RouteID, "provider_id": &f.ProviderID} {
		if q.Get(name) == "" && len(q[name]) <= 1 {
			continue
		}
		v, err := strconv.ParseInt(strings.TrimSpace(q.Get(name)), 10, 64)
		if err != nil || v <= 0 || len(q[name]) != 1 {
			invalidFilter(name)
			return
		}
		*dest = &v
	}
	for name, dest := range map[string]**bool{"success": &f.Success, "fallback": &f.Fallback} {
		v := q.Get(name)
		if v == "" && len(q[name]) <= 1 {
			continue
		}
		if (v != "true" && v != "false") || len(q[name]) != 1 {
			invalidFilter(name)
			return
		}
		x := v == "true"
		*dest = &x
	}
	if raw := q.Get("http_status"); raw != "" || len(q["http_status"]) > 1 {
		v, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || v < 100 || v > 599 || len(q["http_status"]) != 1 {
			invalidFilter("http_status")
			return
		}
		f.HTTPStatus = &v
	}
	invalidRange := func(message string) {
		writeAPIError(w, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "invalid_time_range", Message: message})
	}
	for _, name := range []string{"from", "to"} {
		if len(q[name]) > 1 {
			invalidRange(name + " must be specified at most once")
			return
		}
		if q.Get(name) == "" {
			continue
		}
		v, err := time.Parse(time.RFC3339, q.Get(name))
		if err != nil {
			invalidRange(name + " must be an RFC 3339 time")
			return
		}
		if name == "from" {
			f.From = &v
		} else {
			f.To = &v
		}
	}
	if f.From != nil && f.To != nil && (f.From.After(*f.To) || (f.EndExclusive && f.From.Equal(*f.To))) {
		invalidRange("invalid request log time range")
		return
	}
	result, err := s.store.ListRequestLogs(r.Context(), f)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, 200, result)
}
func (s *Server) adminUsage(w http.ResponseWriter, r *http.Request) {
	values, err := reportParams(r, "invalid_usage_query")
	if err != nil {
		writeAPIError(w, err)
		return
	}
	q, err := ParseUsageQuery(values, time.Now(), s.store.shanghai)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	v, err := s.store.UsageAnalytics(r.Context(), q)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, 200, v)
}

type settingsDocument struct {
	MemoryLimit           memorySetting  `json:"memory_limit_mib,omitzero"`
	Timeouts              map[string]int `json:"timeouts"`
	Retention             map[string]int `json:"retention"`
	AllowPrivateUpstreams bool           `json:"allow_private_upstreams"`
}

// The local probe policy can authorize billable requests. Keep it outside
// settingsDocument, which is also the portable import/export format.
type gatewaySettings struct {
	settingsDocument
	HealthProbes healthProbeSettings `json:"health_probes"`
}

type settingsPatch struct {
	HealthProbes          healthProbePatch `json:"health_probes"`
	MemoryLimit           memorySetting    `json:"memory_limit_mib"`
	Revision              editRevision     `json:"revision"`
	Timeouts              settingValues    `json:"timeouts"`
	Retention             settingValues    `json:"retention"`
	AllowPrivateUpstreams *bool            `json:"allow_private_upstreams"`
}

func writeSettings(w http.ResponseWriter, d gatewaySettings, status admission.Snapshot, err error) {
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, 200, struct {
		gatewaySettings
		Revision string             `json:"revision"`
		Memory   admission.Snapshot `json:"memory"`
	}{d, configToken(d), status})
}

func (s *Server) adminSettingsGet(w http.ResponseWriter, r *http.Request) {
	s.store.settingsMu.Lock()
	d, err := readGatewaySettings(r.Context(), s.store.db, s.gateway.allowPrivate())
	status := s.memory.Snapshot()
	s.store.settingsMu.Unlock()
	writeSettings(w, d, status, err)
}

func (s *Server) adminSettingsUpdate(w http.ResponseWriter, r *http.Request) {
	var patch settingsPatch
	if !decodeSettingsPatch(w, r, &patch) {
		return
	}
	s.store.settingsMu.Lock()
	d, err := s.store.patchSettings(r.Context(), patch, s.gateway.allowPrivate())
	if err == nil && patch.AllowPrivateUpstreams != nil {
		s.gateway.setAllowPrivate(d.AllowPrivateUpstreams)
	}
	status := s.memory.Snapshot()
	s.store.settingsMu.Unlock()
	writeSettings(w, d, status, err)
}

// A change can authorize paid probes. Reject a second document or trailing
// garbage instead of accepting only the first part of a malformed request.
func decodeSettingsPatch(w http.ResponseWriter, r *http.Request, patch *settingsPatch) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	err := dec.Decode(patch)
	if err == nil {
		err = dec.Decode(new(json.RawMessage))
		if err == io.EOF && r.ContentLength <= 1<<20 {
			return true
		}
	}
	var tooLarge *http.MaxBytesError
	if r.ContentLength > 1<<20 || errors.As(err, &tooLarge) {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body is too large (limit 1 MiB)"})
	} else {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
	}
	return false
}

type configProvider struct {
	Name        string  `json:"name"`
	Protocol    string  `json:"protocol"`
	BaseURL     string  `json:"base_url"`
	Note        string  `json:"note"`
	ModelOwner  *string `json:"model_owner,omitempty"`
	AutoSync    bool    `json:"auto_sync"`
	NeedsAPIKey bool    `json:"needs_api_key"`
}
type configRoute struct {
	ProviderName  string     `json:"provider_name"`
	UpstreamModel string     `json:"upstream_model"`
	Input         RouteInput `json:"config"`
}
type configGroup struct {
	Name          string   `json:"name"`
	Enabled       bool     `json:"enabled"`
	PublicVisible bool     `json:"public_visible"`
	RouteAliases  []string `json:"route_aliases"`
}
type configDocument struct {
	Version    int              `json:"version"`
	ExportedAt time.Time        `json:"exported_at"`
	Providers  []configProvider `json:"providers"`
	Routes     []configRoute    `json:"routes"`
	Groups     []configGroup    `json:"model_groups"`
	Keys       []KeyInput       `json:"api_keys"`
	Settings   settingsDocument `json:"settings"`

	privatePolicySet bool
}

// A v1 export always specifies the policy, but a partial import may omit it.
// Preserve the distinction from explicit false when encoding the revision too.
type configFields configDocument
type configFile struct {
	configFields
	Settings struct {
		settingsDocument
		AllowPrivate *bool `json:"allow_private_upstreams,omitempty"`
	} `json:"settings"`
}

func (d configDocument) hasPrivatePolicy() bool {
	return d.privatePolicySet || d.Settings.AllowPrivateUpstreams
}

func (d configDocument) MarshalJSON() ([]byte, error) {
	file := configFile{configFields: configFields(d)}
	file.Settings.settingsDocument = d.Settings
	if d.hasPrivatePolicy() {
		file.Settings.AllowPrivate = &d.Settings.AllowPrivateUpstreams
	}
	return json.Marshal(file)
}

func (d *configDocument) UnmarshalJSON(raw []byte) error {
	var file configFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		return err
	}
	*d = configDocument(file.configFields)
	d.Settings = file.Settings.settingsDocument
	if file.Settings.AllowPrivate != nil {
		d.privatePolicySet = true
		d.Settings.AllowPrivateUpstreams = *file.Settings.AllowPrivate
	}
	return nil
}

// Use the actual overrides for both export and editing. Discovered defaults
// can change independently and must not be mistaken for new admin edits.
func (v Route) configInput() RouteInput {
	return RouteInput{
		Alias: v.Alias, Enabled: v.Enabled, PublicVisible: v.PublicVisible,
		CostType: v.CostType, InputPriceNano: v.InputPriceNano, OutputPriceNano: v.OutputPriceNano, Pricing: v.Pricing,
		CapabilityOverrides: &v.CapabilityOverrides,
		ContextWindowTokens: v.ContextWindowTokensOverride, MaxOutputTokens: v.MaxOutputTokensOverride,
		SupportedReasoningEfforts: cloneOptionalStrings(v.SupportedReasoningEffortsOverride),
		ReasoningEffortMap:        cloneOptionalMapValue(v.ReasoningEffortMapOverride),
		ConnectTimeoutSec:         v.ConnectTimeoutSec, FirstTokenTimeoutSec: v.FirstTokenTimeoutSec, TotalTimeoutSec: v.TotalTimeoutSec,
	}
}

func (s *Server) exportConfig(ctx context.Context) (configDocument, error) {
	doc := configDocument{Version: 1, ExportedAt: time.Now().UTC(), privatePolicySet: true}
	providers, err := s.store.ListProviders(ctx)
	if err != nil {
		return doc, err
	}
	for _, p := range providers {
		doc.Providers = append(doc.Providers, configProvider{Name: p.Name, Protocol: p.Protocol, BaseURL: p.BaseURL, Note: p.Note, ModelOwner: stringPointer(p.ModelOwner), AutoSync: p.AutoSync, NeedsAPIKey: true})
	}
	routes, err := s.store.ListRoutes(ctx, false)
	if err != nil {
		return doc, err
	}
	for _, v := range routes {
		doc.Routes = append(doc.Routes, configRoute{
			ProviderName:  v.ProviderName,
			UpstreamModel: v.UpstreamModel,
			Input:         v.configInput(),
		})
	}
	groups, err := s.store.ListGroups(ctx, true)
	if err != nil {
		return doc, err
	}
	for _, g := range groups {
		cg := configGroup{Name: g.Name, Enabled: g.Enabled, PublicVisible: g.PublicVisible}
		for _, v := range g.Routes {
			cg.RouteAliases = append(cg.RouteAliases, v.Alias)
		}
		doc.Groups = append(doc.Groups, cg)
	}
	keys, err := s.store.ListKeys(ctx)
	if err != nil {
		return doc, err
	}
	for _, k := range keys {
		enabled := k.Enabled
		policy := k.ReasoningPolicy
		doc.Keys = append(doc.Keys, KeyInput{Name: k.Name, Enabled: &enabled, PermissionMode: k.PermissionMode, AllowedModels: k.AllowedModels, RPMLimit: k.RPMLimit, DailyLimit: k.DailyLimit, SaveContent: k.SaveContent, ContentRetentionDays: k.ContentRetentionDays, ReasoningPolicy: &policy})
	}
	s.store.settingsMu.Lock()
	doc.Settings, err = readSettingsDocument(ctx, s.store.db, s.gateway.allowPrivate())
	s.store.settingsMu.Unlock()
	return doc, err
}
func (s *Server) adminConfigExport(w http.ResponseWriter, r *http.Request) {
	doc, err := s.exportConfig(r.Context())
	if err != nil {
		writeAPIError(w, err)
		return
	}
	w.Header().Set("Content-Disposition", "attachment; filename=ai-gateway-config.json")
	writeJSON(w, 200, doc)
}
func (s *Server) configDiff(ctx context.Context, doc configDocument) (map[string]any, error) {
	s.store.settingsMu.Lock()
	defer s.store.settingsMu.Unlock()
	return s.store.previewConfigImport(ctx, doc, s.gateway.allowPrivate())
}
func (s *Server) adminConfigImportPreview(w http.ResponseWriter, r *http.Request) {
	var doc configDocument
	if !decodeJSON(w, r, &doc, 4<<20) {
		return
	}
	diff, err := s.configDiff(r.Context(), doc)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, 200, diff)
}
func (s *Server) adminConfigImportApply(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Revision  string            `json:"revision"`
		Config    configDocument    `json:"config"`
		Decisions map[string]string `json:"decisions"`
	}
	if !decodeJSON(w, r, &in, 4<<20) {
		return
	}
	s.store.settingsMu.Lock()
	result, err := s.store.applyConfigImport(r.Context(), in.Revision, in.Config, in.Decisions, s.gateway.allowPrivate())
	if err == nil && in.Config.hasPrivatePolicy() {
		// Do not publish the runtime setting until the import has committed.
		s.gateway.setAllowPrivate(in.Config.Settings.AllowPrivateUpstreams)
	}
	s.store.settingsMu.Unlock()
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "applied": result, "note": "Imported providers have no API key; new imported API keys are disabled until rotated."})
}

func (s *Server) adminSystemStatus(w http.ResponseWriter, r *http.Request) {
	out := s.systemSnapshot()
	var stat syscall.Statfs_t
	if err := syscall.Statfs("/", &stat); err == nil {
		out["disk_total_bytes"] = stat.Blocks * uint64(stat.Bsize)
		out["disk_free_bytes"] = stat.Bavail * uint64(stat.Bsize)
	}
	if err := s.store.IntegrityCheck(r.Context()); err != nil {
		out["sqlite_status"] = err.Error()
	} else {
		out["sqlite_status"] = "ok"
	}
	if v, err := s.store.LastMaintenance(r.Context(), "last_cleanup"); err == nil {
		out["last_cleanup_at"] = v
	}
	if v, err := s.store.LastMaintenance(r.Context(), "last_automatic_sync"); err == nil {
		out["last_automatic_sync_at"] = v
	}
	out["next_automatic_sync_at"] = nextDaily(time.Now(), s.store.shanghai, 4, 0)
	writeJSON(w, 200, out)
}
func (s *Server) adminCleanup(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.CleanupRetention(r.Context())
	if err != nil {
		writeAPIError(w, err)
		return
	}
	_ = s.store.Checkpoint(r.Context())
	writeJSON(w, 200, map[string]any{"ok": true, "result": v})
}

type probeInput struct {
	BaseURL  string `json:"base_url"`
	APIKey   string `json:"api_key"`
	Protocol string `json:"protocol"`
	PresetID string `json:"preset_id"`
	Model    string `json:"model"`
}

func (s *Server) adminProbe(w http.ResponseWriter, r *http.Request) {
	var in probeInput
	if !decodeJSON(w, r, &in, 1<<20) {
		return
	}
	requestedModel := strings.TrimSpace(in.Model)
	if requestedModel != "" {
		var err error
		requestedModel, err = normalizeManualModel(requestedModel)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}
	protocols := []string{in.Protocol}
	if in.Protocol == "" || in.Protocol == "auto" {
		protocols = builtinProtocolNames()
	}
	items := []map[string]any{}
	for _, protocol := range protocols {
		if err := r.Context().Err(); err != nil {
			return
		}
		adapter, err := s.adapters.Get(protocol)
		if err != nil {
			continue
		}
		p := Provider{Protocol: protocol, BaseURL: in.BaseURL, APIKey: in.APIKey, Status: "ready"}
		started := time.Now()
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		result, probeErr := adapter.Discover(ctx, p, s.gateway.httpClient(10*time.Second))
		var accountResult *probeAccountResult
		if probeErr == nil {
			if profile, ok := probeProfileFor(in.PresetID); ok && profile.Protocol == protocol {
				account := probeAccount(ctx, p, profile, s.gateway.httpClient(10*time.Second))
				accountResult = &account
			}
		}
		cancel()
		if err := r.Context().Err(); err != nil {
			return
		}
		if probeErr == nil && len(result.Models) == 0 {
			probeErr = errors.New(protocol + " model discovery returned an empty model list")
		}
		modelIDs := make([]string, 0, len(result.Models))
		modelDetails := make([]map[string]any, 0, len(result.Models))
		requestedModelFound := false
		for _, model := range result.Models {
			if id := strings.TrimSpace(model.ID); id != "" {
				modelIDs = append(modelIDs, id)
				if id == requestedModel {
					requestedModelFound = true
				}
				detail := map[string]any{"id": id, "capabilities": model.Capabilities}
				if metadata := sanitizedProbeMetadata(model.Metadata, p.APIKey); metadata != nil {
					detail["metadata"] = metadata
				}
				modelDetails = append(modelDetails, detail)
			}
		}
		item := map[string]any{
			"protocol":         protocol,
			"probe_scope":      "model_catalog",
			"inference_tested": false,
			"success":          probeErr == nil,
			"http_status":      result.HTTPStatus,
			"duration_ms":      time.Since(started).Milliseconds(),
			"model_count":      len(modelIDs),
			"models":           modelIDs,
			"model_details":    modelDetails,
		}
		if requestedModel != "" {
			item["requested_model"] = requestedModel
			item["requested_model_found"] = requestedModelFound
		}
		if accountResult != nil {
			item["account"] = accountResult
		}
		if result.Debug.URL != "" || result.Debug.RawResponse != "" || result.Debug.ResponseShape != "" {
			item["debug"] = result.Debug
		}
		if probeErr != nil {
			item["error"] = safeProbeDiscoveryError(probeErr)
		}
		items = append(items, item)
		if probeErr == nil {
			break
		}
	}
	writeJSON(w, 200, map[string]any{"attempts": items, "credentials_persisted": false})
}

func safeProbeDiscoveryError(err error) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	for _, prefix := range []string{
		"base_url ",
		"openai model discovery ",
		"anthropic model discovery ",
		"gemini model discovery ",
	} {
		if strings.HasPrefix(message, prefix) {
			return truncateUTF8(message, 512)
		}
	}
	return safeUpstreamError(err)
}
