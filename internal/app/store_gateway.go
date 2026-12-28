package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

func scanProvider(scanner interface{ Scan(...any) error }) (Provider, error) {
	var p Provider
	var auto int
	var last, next sql.NullInt64
	var created, updated int64
	err := scanner.Scan(&p.ID, &p.Name, &p.Protocol, &p.BaseURL, &p.APIKey, &p.Note, &p.ModelOwner, &auto, &p.Status, &last, &next, &p.LastSyncError, &created, &updated)
	p.AutoSync = auto != 0
	p.APIKeyMasked = maskSecret(p.APIKey)
	p.LastSyncAt, p.NextSyncAt = nullableTime(last), nullableTime(next)
	p.CreatedAt, p.UpdatedAt = timeFromMS(created), timeFromMS(updated)
	return p, err
}

const providerColumns = `id,name,protocol,base_url,api_key,note,model_owner,auto_sync,status,last_sync_at,next_sync_at,last_sync_error,created_at,updated_at`

func (s *Store) ListProviders(ctx context.Context) ([]Provider, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+providerColumns+` FROM providers ORDER BY id`)
	if err != nil {
		return nil, err
	}
	out := make([]Provider, 0)
	for rows.Next() {
		p, err := scanProvider(rows)
		if err != nil {
			return nil, err
		}
		p.Revision = p.editToken()
		p.APIKey = ""
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for i := range out {
		if err := out[i].loadCounts(ctx, s.db); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (p *Provider) loadCounts(ctx context.Context, db configDB) error {
	return db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM provider_models WHERE provider_id=?),
		(SELECT count(*) FROM routes r JOIN provider_models pm ON pm.id=r.provider_model_id WHERE pm.provider_id=?)`,
		p.ID, p.ID).Scan(&p.ModelCount, &p.RouteCount)
}

func (s *Store) Provider(ctx context.Context, id int64) (Provider, error) {
	return scanProvider(s.db.QueryRowContext(ctx, `SELECT `+providerColumns+` FROM providers WHERE id=?`, id))
}

type ProviderInput struct {
	Name       string  `json:"name"`
	Protocol   string  `json:"protocol"`
	BaseURL    string  `json:"base_url"`
	APIKey     string  `json:"api_key"`
	Note       string  `json:"note"`
	ModelOwner *string `json:"model_owner,omitempty"`
	AutoSync   *bool   `json:"auto_sync,omitempty"`
	Status     string  `json:"status,omitempty"`
}

func validateProviderInput(in ProviderInput) error {
	in.Name, in.Protocol, in.BaseURL = strings.TrimSpace(in.Name), strings.ToLower(strings.TrimSpace(in.Protocol)), strings.TrimSpace(in.BaseURL)
	if in.Name == "" || len(in.Name) > 120 {
		return errors.New("provider name is required and must be at most 120 characters")
	}
	if !isBuiltinProtocol(in.Protocol) {
		return errors.New("protocol must be openai, anthropic, or gemini")
	}
	if _, err := normalizeBaseURL(in.BaseURL, ""); err != nil {
		return err
	}
	if in.ModelOwner != nil {
		if _, err := normalizeProviderModelOwner(in.Protocol, *in.ModelOwner); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CreateProvider(ctx context.Context, in ProviderInput) (Provider, error) {
	return s.CreateProviderWithModel(ctx, in, "")
}

func (s *Store) CreateProviderWithModel(ctx context.Context, in ProviderInput, model string) (Provider, error) {
	if err := validateProviderInput(in); err != nil {
		return Provider{}, err
	}
	model = strings.TrimSpace(model)
	if model != "" {
		var err error
		model, err = normalizeManualModel(model)
		if err != nil {
			return Provider{}, err
		}
	}
	auto := true
	if in.AutoSync != nil {
		auto = *in.AutoSync
	}
	status := "ready"
	if strings.TrimSpace(in.APIKey) == "" {
		status = "pending_config"
	}
	next := nextDaily(time.Now(), s.shanghai, 4, 0).UnixMilli()
	timestamp := nowMS()
	protocol := strings.ToLower(strings.TrimSpace(in.Protocol))
	baseURL := strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	modelOwner := ""
	if in.ModelOwner != nil {
		modelOwner = strings.TrimSpace(*in.ModelOwner)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Provider{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO providers(name,protocol,base_url,api_key,note,model_owner,auto_sync,status,next_sync_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, strings.TrimSpace(in.Name), protocol, baseURL, strings.TrimSpace(in.APIKey), strings.TrimSpace(in.Note), modelOwner, boolInt(auto), status, next, timestamp, timestamp)
	if err != nil {
		return Provider{}, err
	}
	id, _ := res.LastInsertId()
	if model != "" {
		capabilities := discoveredProviderCapabilities(Provider{ID: id, Protocol: protocol, BaseURL: baseURL}, model, json.RawMessage(`{}`), unknownCapabilities())
		if _, err = tx.ExecContext(ctx, `INSERT INTO provider_models(provider_id,upstream_model,source,managed_by_sync,metadata_json,cap_chat,cap_stream,cap_tools,cap_reasoning,cap_input_text,cap_input_image,cap_input_audio,cap_output_text,cap_output_image,missing_streak,first_seen_at,last_seen_at) VALUES(?,?,'manual',0,'{}',?,?,?,?,?,?,?,?,?,0,?,?)`, id, model, capabilities.Chat, capabilities.Streaming, capabilities.Tools, capabilities.Reasoning, capabilities.InputText, capabilities.InputImage, capabilities.InputAudio, capabilities.OutputText, capabilities.OutputImage, timestamp, timestamp); err != nil {
			return Provider{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return Provider{}, err
	}
	return s.Provider(ctx, id)
}

func providerForWrite(ctx context.Context, tx *sql.Tx, id int64, revision editRevision) (Provider, error) {
	current, err := scanProvider(tx.QueryRowContext(ctx, `SELECT `+providerColumns+` FROM providers WHERE id=?`, id))
	if err != nil {
		return Provider{}, revision.readError(err)
	}
	if err := revision.check(current.editToken()); err != nil {
		return Provider{}, err
	}
	return current, nil
}

func (s *Store) UpdateProvider(ctx context.Context, id int64, in ProviderInput) (Provider, error) {
	return s.updateProvider(ctx, id, in, "")
}

func (s *Store) updateProvider(ctx context.Context, id int64, in ProviderInput, revision editRevision) (Provider, error) {
	if err := validateProviderInput(in); err != nil {
		return Provider{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Provider{}, err
	}
	defer tx.Rollback()
	current, err := providerForWrite(ctx, tx, id, revision)
	if err != nil {
		return Provider{}, err
	}
	if err := validateProviderTargetChange(current.BaseURL, in.BaseURL, current.APIKey != "", in.APIKey); err != nil {
		return Provider{}, err
	}
	modelOwner := current.ModelOwner
	if in.ModelOwner != nil {
		modelOwner = *in.ModelOwner
	}
	modelOwner, err = normalizeProviderModelOwner(in.Protocol, modelOwner)
	if err != nil {
		return Provider{}, err
	}
	auto := current.AutoSync
	if in.AutoSync != nil {
		auto = *in.AutoSync
	}
	key := current.APIKey
	if strings.TrimSpace(in.APIKey) != "" {
		key = strings.TrimSpace(in.APIKey)
	}
	status := "ready"
	if key == "" {
		status = "pending_config"
	}
	_, err = tx.ExecContext(ctx, `UPDATE providers SET name=?,protocol=?,base_url=?,api_key=?,note=?,model_owner=?,auto_sync=?,status=?,updated_at=? WHERE id=?`, strings.TrimSpace(in.Name), strings.ToLower(strings.TrimSpace(in.Protocol)), strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"), key, strings.TrimSpace(in.Note), modelOwner, boolInt(auto), status, nowMS(), id)
	if err != nil {
		return Provider{}, err
	}
	saved, err := scanProvider(tx.QueryRowContext(ctx, `SELECT `+providerColumns+` FROM providers WHERE id=?`, id))
	if err != nil {
		return Provider{}, err
	}
	if err := saved.loadCounts(ctx, tx); err != nil {
		return Provider{}, err
	}
	if err = tx.Commit(); err != nil {
		return Provider{}, err
	}
	return saved, nil
}

func (s *Store) ProviderReferences(ctx context.Context, id int64) ([]string, error) {
	return providerReferences(ctx, s.db, id)
}

func providerReferences(ctx context.Context, db configDB, id int64) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT g.name FROM model_groups g JOIN model_group_routes gr ON gr.group_id=g.id JOIN routes r ON r.id=gr.route_id JOIN provider_models pm ON pm.id=r.provider_model_id WHERE pm.provider_id=? ORDER BY g.name`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) DeleteProvider(ctx context.Context, id int64) error {
	_, err := s.deleteProviderIfCurrent(ctx, id, "", true)
	return err
}

// Confirmation covers every model and route owned at deletion time. Only
// edits to the provider itself change the version the operator confirmed.
func (s *Store) deleteProviderIfCurrent(ctx context.Context, id int64, revision editRevision, confirmed bool) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if revision != "" {
		if _, err := providerForWrite(ctx, tx, id, revision); err != nil {
			return nil, err
		}
	}
	if !confirmed {
		refs, err := providerReferences(ctx, tx, id)
		if err != nil || len(refs) > 0 {
			return refs, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM providers WHERE id=?`, id); err != nil {
		return nil, err
	}
	return nil, tx.Commit()
}

func (s *Store) ListProviderModels(ctx context.Context, providerID int64) ([]ProviderModel, error) {
	return readCollection(ctx, s.db, func(db configDB) ([]ProviderModel, error) {
		return listProviderModels(ctx, db, providerID)
	})
}

func listProviderModels(ctx context.Context, db configDB, providerID int64) ([]ProviderModel, error) {
	routes, err := queryRoutes(ctx, db, false, ` WHERE pm.provider_id=?`, providerID)
	if err != nil {
		return nil, err
	}
	byModel := make(map[int64]*Route, len(routes))
	for i := range routes {
		route := &routes[i]
		byModel[route.ProviderModelID] = route
	}
	rows, err := db.QueryContext(ctx, `SELECT pm.id,pm.provider_id,pm.upstream_model,pm.source,pm.managed_by_sync,pm.missing_streak,pm.metadata_json,pm.context_window_tokens,pm.max_output_tokens,pm.reasoning_efforts_json,pm.reasoning_effort_map_json,pm.cap_chat,pm.cap_stream,pm.cap_tools,pm.cap_reasoning,pm.cap_input_text,pm.cap_input_image,pm.cap_input_audio,pm.cap_output_text,pm.cap_output_image,pm.first_seen_at,pm.last_seen_at,p.protocol,p.base_url FROM provider_models pm JOIN providers p ON p.id=pm.provider_id WHERE pm.provider_id=? ORDER BY pm.upstream_model`, providerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ProviderModel, 0)
	now := time.Now()
	for rows.Next() {
		var m ProviderModel
		var managed int
		var meta, protocol, baseURL string
		var contextWindow, maxOutput sql.NullInt64
		var reasoningEfforts, reasoningEffortMap sql.NullString
		var first int64
		var last sql.NullInt64
		if err := rows.Scan(&m.ID, &m.ProviderID, &m.UpstreamModel, &m.Source, &managed, &m.MissingStreak, &meta, &contextWindow, &maxOutput, &reasoningEfforts, &reasoningEffortMap, &m.Capabilities.Chat, &m.Capabilities.Streaming, &m.Capabilities.Tools, &m.Capabilities.Reasoning, &m.Capabilities.InputText, &m.Capabilities.InputImage, &m.Capabilities.InputAudio, &m.Capabilities.OutputText, &m.Capabilities.OutputImage, &first, &last, &protocol, &baseURL); err != nil {
			return nil, err
		}
		m.ManagedBySync = managed != 0
		m.Metadata = officialOpenAIDocs.withPricingMetadata(json.RawMessage(meta), protocol, baseURL, m.UpstreamModel, now)
		m.ContextWindowTokens = optionalInt64(contextWindow)
		m.MaxOutputTokens = optionalInt64(maxOutput)
		m.SupportedReasoningEfforts, err = scanOptionalStringSlice(reasoningEfforts)
		if err != nil {
			return nil, err
		}
		m.ReasoningEffortMap, err = scanOptionalStringMap(reasoningEffortMap)
		if err != nil {
			return nil, err
		}
		m.FirstSeenAt = timeFromMS(first)
		m.LastSeenAt = nullableTime(last)
		m.Route = byModel[m.ID]
		if m.Route != nil {
			m.Route.Revision = m.Route.editToken()
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) ProviderModel(ctx context.Context, providerID, modelID int64) (ProviderModel, error) {
	models, err := s.ListProviderModels(ctx, providerID)
	if err != nil {
		return ProviderModel{}, err
	}
	for _, model := range models {
		if model.ID == modelID {
			return model, nil
		}
	}
	return ProviderModel{}, sql.ErrNoRows
}

func (s *Store) DeleteMissingProviderModel(ctx context.Context, providerID, modelID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The immediate transaction prevents a concurrent sync from recovering this
	// model between checking its missing state and deleting its configuration.
	var missingStreak int
	if err = tx.QueryRowContext(ctx, `SELECT missing_streak FROM provider_models WHERE id=? AND provider_id=?`, modelID, providerID).Scan(&missingStreak); err != nil {
		return err
	}
	if missingStreak <= 0 {
		return &APIError{Status: http.StatusConflict, Type: "invalid_request_error", Code: "model_not_missing", Message: "Model is no longer missing. Refresh the model list before deleting."}
	}
	// Foreign keys atomically delete the model's route and group memberships.
	// Groups and historical request logs remain; only the log's route ID is cleared.
	if _, err = tx.ExecContext(ctx, `DELETE FROM provider_models WHERE id=? AND provider_id=?`, modelID, providerID); err != nil {
		return err
	}
	return tx.Commit()
}

// ApplyModelDetail stores a model detail that was fetched with snapshot's
// endpoint and credential. A detail fetched before those settings changed
// describes a different upstream, so it is rejected instead of merged.
func (s *Store) ApplyModelDetail(ctx context.Context, snapshot Provider, modelID int64, detail DiscoveredModel) (ProviderModel, error) {
	providerID := snapshot.ID
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProviderModel{}, err
	}
	defer tx.Rollback()
	provider, err := scanProvider(tx.QueryRowContext(ctx, `SELECT `+providerColumns+` FROM providers WHERE id=?`, providerID))
	if err != nil {
		return ProviderModel{}, err
	}
	if providerEndpointChanged(snapshot, provider) {
		return ProviderModel{}, staleProviderError("provider endpoint or credentials changed during the model detail refresh; refresh again")
	}
	var existingRaw string
	var upstreamModel string
	var current Capabilities
	if err = tx.QueryRowContext(ctx, `SELECT upstream_model,metadata_json,cap_chat,cap_stream,cap_tools,cap_reasoning,cap_input_text,cap_input_image,cap_input_audio,cap_output_text,cap_output_image FROM provider_models WHERE id=? AND provider_id=?`, modelID, providerID).Scan(&upstreamModel, &existingRaw, &current.Chat, &current.Streaming, &current.Tools, &current.Reasoning, &current.InputText, &current.InputImage, &current.InputAudio, &current.OutputText, &current.OutputImage); err != nil {
		return ProviderModel{}, err
	}
	if err = validateProviderModelDetailOwner(provider, json.RawMessage(existingRaw), detail.Metadata); err != nil {
		return ProviderModel{}, err
	}
	merged, err := mergeProviderModelDetail(provider, upstreamModel, json.RawMessage(existingRaw), current, detail)
	if err != nil {
		return ProviderModel{}, err
	}
	mergedRaw := merged.Metadata
	normalized := normalizeModelMetadata(mergedRaw)
	// Raw metadata fills gaps, while the protocol adapter's explicit result is
	// authoritative (notably for protocols the gateway cannot translate to
	// audio even if a catalog publishes a broad multimodal label).
	capabilities := merged.Capabilities
	timestamp := nowMS()
	if _, err = tx.ExecContext(ctx, `UPDATE provider_models SET metadata_json=?,context_window_tokens=?,max_output_tokens=?,reasoning_efforts_json=?,reasoning_effort_map_json=?,cap_chat=?,cap_stream=?,cap_tools=?,cap_reasoning=?,cap_input_text=?,cap_input_image=?,cap_input_audio=?,cap_output_text=?,cap_output_image=?,missing_streak=0,last_seen_at=? WHERE id=? AND provider_id=?`, string(mergedRaw), nullInt64(normalized.contextWindow), nullInt64(normalized.maxOutput), marshalOptionalStringSlice(normalized.reasoningEfforts), marshalOptionalStringMap(normalized.reasoningEffortMap), capabilities.Chat, capabilities.Streaming, capabilities.Tools, capabilities.Reasoning, capabilities.InputText, capabilities.InputImage, capabilities.InputAudio, capabilities.OutputText, capabilities.OutputImage, timestamp, modelID, providerID); err != nil {
		return ProviderModel{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE routes SET available=1,updated_at=? WHERE provider_model_id=?`, timestamp, modelID); err != nil {
		return ProviderModel{}, err
	}
	if err = tx.Commit(); err != nil {
		return ProviderModel{}, err
	}
	return s.ProviderModel(ctx, providerID, modelID)
}

func (s *Store) AddManualModel(ctx context.Context, providerID int64, model string) (ProviderModel, error) {
	var err error
	model, err = normalizeManualModel(model)
	if err != nil {
		return ProviderModel{}, err
	}
	provider, err := s.Provider(ctx, providerID)
	if err != nil {
		return ProviderModel{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProviderModel{}, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT INTO provider_models(provider_id,upstream_model,source,managed_by_sync,metadata_json,missing_streak,first_seen_at,last_seen_at) VALUES(?,?,'manual',0,'{}',0,?,?) ON CONFLICT(provider_id,upstream_model) DO UPDATE SET source='manual',managed_by_sync=0,missing_streak=0,last_seen_at=excluded.last_seen_at`, providerID, model, nowMS(), nowMS()); err != nil {
		return ProviderModel{}, err
	}
	// Converting a model resets its missing streak, so a route that sync made
	// unavailable for that streak must be available again. Whether the route is
	// enabled is the administrator's choice and stays unchanged.
	if _, err = tx.ExecContext(ctx, `UPDATE routes SET available=1,updated_at=? WHERE available=0 AND provider_model_id=(SELECT id FROM provider_models WHERE provider_id=? AND upstream_model=?)`, nowMS(), providerID, model); err != nil {
		return ProviderModel{}, err
	}
	if err = tx.Commit(); err != nil {
		return ProviderModel{}, err
	}
	models, err := s.ListProviderModels(ctx, providerID)
	if err != nil {
		return ProviderModel{}, err
	}
	for _, m := range models {
		if m.UpstreamModel == model {
			capabilities := discoveredProviderCapabilities(provider, m.UpstreamModel, m.Metadata, m.Capabilities)
			if _, err = s.db.ExecContext(ctx, `UPDATE provider_models SET cap_chat=?,cap_stream=?,cap_tools=?,cap_reasoning=?,cap_input_text=?,cap_input_image=?,cap_input_audio=?,cap_output_text=?,cap_output_image=? WHERE id=? AND provider_id=?`, capabilities.Chat, capabilities.Streaming, capabilities.Tools, capabilities.Reasoning, capabilities.InputText, capabilities.InputImage, capabilities.InputAudio, capabilities.OutputText, capabilities.OutputImage, m.ID, providerID); err != nil {
				return ProviderModel{}, err
			}
			return s.ProviderModel(ctx, providerID, m.ID)
		}
	}
	return ProviderModel{}, sql.ErrNoRows
}

func normalizeManualModel(model string) (string, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return "", errors.New("model id is required")
	}
	if len(model) > 300 {
		return "", errors.New("model id must be at most 300 characters")
	}
	return model, nil
}

// providerEndpointChanged reports whether the settings that decide which
// upstream answers a catalog or model-detail probe (protocol, base URL, and
// credential) differ between the snapshot the probe used and the stored
// provider. Such a result describes another endpoint and must not be applied.
func providerEndpointChanged(snapshot, current Provider) bool {
	return snapshot.Protocol != current.Protocol || snapshot.BaseURL != current.BaseURL || snapshot.APIKey != current.APIKey
}

func staleProviderError(message string) error {
	return &APIError{Status: http.StatusConflict, Type: "invalid_request_error", Code: "provider_changed", Message: message}
}

func (s *Store) ApplyDiscovery(ctx context.Context, provider Provider, result DiscoveryResult, trigger string, started time.Time, discoverErr error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := scanProvider(tx.QueryRowContext(ctx, `SELECT `+providerColumns+` FROM providers WHERE id=?`, provider.ID))
	if err != nil {
		return err
	}
	var filterErr error
	if discoverErr == nil {
		if current.ModelOwner != provider.ModelOwner {
			filterErr = modelOwnerFilterError("model source filter changed during discovery; sync again")
		} else if providerEndpointChanged(provider, current) {
			// The catalog came from the previous endpoint or credential. Applying
			// it would add that endpoint's models and could mark this one's absent.
			filterErr = staleProviderError("provider endpoint or credentials changed during discovery; sync again")
		} else {
			result.Models, filterErr = filterProviderDiscoveryModels(current, result.Models)
		}
		if filterErr != nil {
			result.Authoritative = false
		}
	}
	provider = current
	finished := nowMS()
	status := "success"
	safeErr := ""
	if discoverErr != nil {
		status = "failed"
		safeErr = truncateUTF8(discoverErr.Error(), 2048)
	} else if filterErr != nil {
		status = "failed"
		safeErr = truncateUTF8(filterErr.Error(), 2048)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO model_sync_runs(provider_id,trigger,status,authoritative,http_status,safe_error,model_count,started_at,finished_at) VALUES(?,?,?,?,?,?,?,?,?)`, provider.ID, trigger, status, boolInt(result.Authoritative), result.HTTPStatus, safeErr, len(result.Models), started.UTC().UnixMilli(), finished); err != nil {
		return err
	}
	if discoverErr != nil || filterErr != nil {
		_, err = tx.ExecContext(ctx, `UPDATE providers SET last_sync_at=?,next_sync_at=?,last_sync_error=?,updated_at=? WHERE id=?`, finished, nextDaily(time.Now(), s.shanghai, 4, 0).UnixMilli(), safeErr, finished, provider.ID)
		if err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		// Upstream errors retain their existing contract: the caller already
		// has discoverErr. A store-side filter failure must reach the caller
		// after its failed run is durably recorded.
		return filterErr
	}
	seen := make(map[string]DiscoveredModel, len(result.Models))
	for _, m := range result.Models {
		m.ID = strings.TrimSpace(m.ID)
		if m.ID == "" {
			continue
		}
		seen[m.ID] = m
		meta := string(m.Metadata)
		if meta == "" {
			meta = "{}"
		}
		incomingCapabilities := m.Capabilities
		var managed int
		var existingRaw string
		var existingCapabilities Capabilities
		modelErr := tx.QueryRowContext(ctx, `SELECT managed_by_sync,metadata_json,cap_chat,cap_stream,cap_tools,cap_reasoning,cap_input_text,cap_input_image,cap_input_audio,cap_output_text,cap_output_image FROM provider_models WHERE provider_id=? AND upstream_model=?`, provider.ID, m.ID).Scan(&managed, &existingRaw, &existingCapabilities.Chat, &existingCapabilities.Streaming, &existingCapabilities.Tools, &existingCapabilities.Reasoning, &existingCapabilities.InputText, &existingCapabilities.InputImage, &existingCapabilities.InputAudio, &existingCapabilities.OutputText, &existingCapabilities.OutputImage)
		if modelErr != nil && !errors.Is(modelErr, sql.ErrNoRows) {
			return modelErr
		}
		if modelErr == nil && managed == 0 {
			incoming := m
			incoming.Metadata = json.RawMessage(meta)
			merged, mergeErr := mergeProviderModelDetail(provider, m.ID, json.RawMessage(existingRaw), existingCapabilities, incoming)
			if mergeErr != nil {
				return mergeErr
			}
			meta = string(merged.Metadata)
			incomingCapabilities = merged.Capabilities
		}
		normalized := normalizeModelMetadata(json.RawMessage(meta))
		capabilities := discoveredProviderCapabilities(provider, m.ID, json.RawMessage(meta), incomingCapabilities)
		_, err = tx.ExecContext(ctx, `INSERT INTO provider_models(provider_id,upstream_model,source,managed_by_sync,metadata_json,context_window_tokens,max_output_tokens,reasoning_efforts_json,reasoning_effort_map_json,cap_chat,cap_stream,cap_tools,cap_reasoning,cap_input_text,cap_input_image,cap_input_audio,cap_output_text,cap_output_image,missing_streak,first_seen_at,last_seen_at) VALUES(?,?,'discovered',1,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,?,?) ON CONFLICT(provider_id,upstream_model) DO UPDATE SET metadata_json=excluded.metadata_json,context_window_tokens=excluded.context_window_tokens,max_output_tokens=excluded.max_output_tokens,reasoning_efforts_json=excluded.reasoning_efforts_json,reasoning_effort_map_json=excluded.reasoning_effort_map_json,cap_chat=excluded.cap_chat,cap_stream=excluded.cap_stream,cap_tools=excluded.cap_tools,cap_reasoning=excluded.cap_reasoning,cap_input_text=excluded.cap_input_text,cap_input_image=excluded.cap_input_image,cap_input_audio=excluded.cap_input_audio,cap_output_text=excluded.cap_output_text,cap_output_image=excluded.cap_output_image,missing_streak=0,last_seen_at=excluded.last_seen_at`, provider.ID, m.ID, meta, nullInt64(normalized.contextWindow), nullInt64(normalized.maxOutput), marshalOptionalStringSlice(normalized.reasoningEfforts), marshalOptionalStringMap(normalized.reasoningEffortMap), capabilities.Chat, capabilities.Streaming, capabilities.Tools, capabilities.Reasoning, capabilities.InputText, capabilities.InputImage, capabilities.InputAudio, capabilities.OutputText, capabilities.OutputImage, finished, finished)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE routes SET available=1,updated_at=? WHERE provider_model_id=(SELECT id FROM provider_models WHERE provider_id=? AND upstream_model=?)`, finished, provider.ID, m.ID)
		if err != nil {
			return err
		}
	}
	if result.Authoritative {
		rows, err := tx.QueryContext(ctx, `SELECT id,upstream_model,missing_streak FROM provider_models WHERE provider_id=? AND managed_by_sync=1`, provider.ID)
		if err != nil {
			return err
		}
		type missing struct {
			id     int64
			name   string
			streak int
		}
		var absent []missing
		for rows.Next() {
			var x missing
			if err := rows.Scan(&x.id, &x.name, &x.streak); err != nil {
				rows.Close()
				return err
			}
			if _, ok := seen[x.name]; !ok {
				absent = append(absent, x)
			}
		}
		rows.Close()
		for _, x := range absent {
			x.streak++
			if _, err = tx.ExecContext(ctx, `UPDATE provider_models SET missing_streak=? WHERE id=?`, x.streak, x.id); err != nil {
				return err
			}
			if x.streak >= 3 {
				if _, err = tx.ExecContext(ctx, `UPDATE routes SET available=0,updated_at=? WHERE provider_model_id=?`, finished, x.id); err != nil {
					return err
				}
			}
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE providers SET last_sync_at=?,next_sync_at=?,last_sync_error='',updated_at=? WHERE id=?`, finished, nextDaily(time.Now(), s.shanghai, 4, 0).UnixMilli(), finished, provider.ID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

type RouteInput struct {
	ProviderModelID int64  `json:"provider_model_id"`
	Alias           string `json:"route_alias"`
	Enabled         bool   `json:"enabled"`
	PublicVisible   bool   `json:"public_visible"`
	CostType        string `json:"cost_type"`
	InputPriceNano  *int64 `json:"input_price_nano"`
	OutputPriceNano *int64 `json:"output_price_nano"`
	// On creation, an explicit null clears that field and an omitted field
	// can inherit the current official default. Updates keep their semantics.
	inputPriceSpecified  bool
	outputPriceSpecified bool
	// Capabilities is retained for configuration/API compatibility. New callers
	// should send CapabilityOverrides so a null field can inherit discovery.
	Capabilities        Capabilities         `json:"capabilities"`
	CapabilityOverrides *CapabilityOverrides `json:"capability_overrides"`
	// Nil means inherit the detected provider-model value. A non-nil empty
	// SupportedReasoningEfforts is an explicit override to no supported efforts.
	ContextWindowTokens       *int64            `json:"context_window_tokens"`
	MaxOutputTokens           *int64            `json:"max_output_tokens"`
	SupportedReasoningEfforts *[]string         `json:"supported_reasoning_efforts"`
	ReasoningEffortMap        map[string]string `json:"reasoning_effort_map"`
	ConnectTimeoutSec         *int              `json:"connect_timeout_sec"`
	FirstTokenTimeoutSec      *int              `json:"first_token_timeout_sec"`
	TotalTimeoutSec           *int              `json:"total_timeout_sec"`
	// Nil keeps the stored extended pricing on update; an empty document clears it.
	Pricing *RoutePricing `json:"pricing"`
}

func normalizeCapabilities(c Capabilities) Capabilities {
	if c.Chat == "" {
		c.Chat = CapabilityUnknown
	}
	if c.Streaming == "" {
		c.Streaming = CapabilityUnknown
	}
	if c.Tools == "" {
		c.Tools = CapabilityUnknown
	}
	if c.Reasoning == "" {
		c.Reasoning = CapabilityUnknown
	}
	if c.InputText == "" {
		c.InputText = CapabilityUnknown
	}
	if c.InputImage == "" {
		c.InputImage = CapabilityUnknown
	}
	if c.InputAudio == "" {
		c.InputAudio = CapabilityUnknown
	}
	if c.OutputText == "" {
		c.OutputText = CapabilityUnknown
	}
	if c.OutputImage == "" {
		c.OutputImage = CapabilityUnknown
	}
	return c
}
func validCapability(v string) bool {
	return v == CapabilitySupported || v == CapabilityUnsupported || v == CapabilityUnknown
}
func validateRouteInput(in RouteInput) error {
	in.Alias = strings.TrimSpace(in.Alias)
	if in.ProviderModelID <= 0 || in.Alias == "" || len(in.Alias) > 200 {
		return errors.New("provider_model_id and route_alias are required")
	}
	if in.CostType == "" {
		in.CostType = "unknown"
	}
	if in.CostType != "free" && in.CostType != "paid" && in.CostType != "unknown" {
		return errors.New("invalid cost_type")
	}
	if err := validateRoutePricing(in.Pricing); err != nil {
		return err
	}
	c := normalizeCapabilities(in.Capabilities)
	if !validCapabilities(c) {
		return errors.New("invalid capability value")
	}
	if in.CapabilityOverrides != nil && !validCapabilityOverrides(*in.CapabilityOverrides) {
		return errors.New("invalid capability override value")
	}
	for _, v := range []*int{in.ConnectTimeoutSec, in.FirstTokenTimeoutSec} {
		if v != nil && (*v < 1 || *v > 3600) {
			return errors.New("timeout must be 1..3600 seconds")
		}
	}
	if in.TotalTimeoutSec != nil && (*in.TotalTimeoutSec < 1 || *in.TotalTimeoutSec > 86400) {
		return errors.New("total_timeout_sec must be 1..86400 seconds")
	}
	for _, value := range []*int64{in.ContextWindowTokens, in.MaxOutputTokens} {
		if value != nil && (*value <= 0 || *value > maxModelTokenLimit) {
			return fmt.Errorf("model token limits must be 1..%d", maxModelTokenLimit)
		}
	}
	if in.SupportedReasoningEfforts != nil {
		if _, ok := normalizeReasoningEfforts(*in.SupportedReasoningEfforts); !ok {
			return errors.New("supported_reasoning_efforts contains an unsupported value")
		}
	}
	for from, to := range in.ReasoningEffortMap {
		if !validReasoningEffort(strings.ToLower(strings.TrimSpace(from))) || !validReasoningEffort(strings.ToLower(strings.TrimSpace(to))) {
			return errors.New("reasoning_effort_map keys and values must be supported reasoning efforts")
		}
	}
	return nil
}

func validCapabilities(c Capabilities) bool {
	return validCapability(c.Chat) && validCapability(c.Streaming) && validCapability(c.Tools) && validCapability(c.Reasoning) &&
		validCapability(c.InputText) && validCapability(c.InputImage) && validCapability(c.InputAudio) && validCapability(c.OutputText) && validCapability(c.OutputImage)
}

func validCapabilityOverrides(overrides CapabilityOverrides) bool {
	for _, value := range []*string{overrides.Chat, overrides.Streaming, overrides.Tools, overrides.Reasoning, overrides.InputText, overrides.InputImage, overrides.InputAudio, overrides.OutputText, overrides.OutputImage} {
		if value != nil && !validCapability(*value) {
			return false
		}
	}
	return true
}

func capabilitiesWereProvided(c Capabilities) bool {
	return c.Chat != "" || c.Streaming != "" || c.Tools != "" || c.Reasoning != "" || c.InputText != "" || c.InputImage != "" || c.InputAudio != "" || c.OutputText != "" || c.OutputImage != ""
}

func stringPointer(value string) *string {
	copy := value
	return &copy
}

func routeCapabilityOverrides(in RouteInput) CapabilityOverrides {
	if in.CapabilityOverrides != nil {
		return *in.CapabilityOverrides
	}
	if !capabilitiesWereProvided(in.Capabilities) {
		return CapabilityOverrides{}
	}
	legacy := normalizeCapabilities(in.Capabilities)
	return CapabilityOverrides{
		Chat: stringPointer(legacy.Chat), Streaming: stringPointer(legacy.Streaming), Tools: stringPointer(legacy.Tools), Reasoning: stringPointer(legacy.Reasoning),
		InputText: stringPointer(legacy.InputText), InputImage: stringPointer(legacy.InputImage), InputAudio: stringPointer(legacy.InputAudio), OutputText: stringPointer(legacy.OutputText), OutputImage: stringPointer(legacy.OutputImage),
	}
}

func nullableCapability(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

const routeSelect = `SELECT
 r.id,pm.provider_id,p.name,p.protocol,p.base_url,p.api_key,p.status,
 r.provider_model_id,pm.upstream_model,r.route_alias,r.enabled,r.available,r.public_visible,
 r.cost_type,r.input_price_nano,r.output_price_nano,
 r.cap_chat_override,r.cap_stream_override,r.cap_tools_override,r.cap_reasoning_override,
 r.cap_input_text_override,r.cap_input_image_override,r.cap_input_audio_override,r.cap_output_text_override,r.cap_output_image_override,
 pm.cap_chat,pm.cap_stream,pm.cap_tools,pm.cap_reasoning,
 pm.cap_input_text,pm.cap_input_image,pm.cap_input_audio,pm.cap_output_text,pm.cap_output_image,
 r.context_window_tokens,r.max_output_tokens,r.reasoning_efforts_json,r.reasoning_effort_map_json,
 pm.context_window_tokens,pm.max_output_tokens,pm.reasoning_efforts_json,pm.reasoning_effort_map_json,
 r.connect_timeout_sec,r.first_token_timeout_sec,r.total_timeout_sec,r.created_at,r.updated_at,pm.metadata_json,r.pricing_json
 FROM routes r JOIN provider_models pm ON pm.id=r.provider_model_id JOIN providers p ON p.id=pm.provider_id`

func optionalString(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	copy := value.String
	return &copy
}

func scanRoute(scanner interface{ Scan(...any) error }) (Route, error) {
	var r Route
	var modelMetadata string
	var enabled, available, pub int
	var inPrice, outPrice sql.NullInt64
	var routeContext, routeMaxOutput, modelContext, modelMaxOutput sql.NullInt64
	var routeEfforts, routeEffortMap, modelEfforts, modelEffortMap, pricing sql.NullString
	var chatOverride, streamOverride, toolsOverride, reasoningOverride sql.NullString
	var inputTextOverride, inputImageOverride, inputAudioOverride, outputTextOverride, outputImageOverride sql.NullString
	var ct, ft, tt sql.NullInt64
	var created, updated int64
	err := scanner.Scan(
		&r.ID, &r.ProviderID, &r.ProviderName, &r.ProviderProtocol, &r.ProviderBaseURL, &r.ProviderAPIKey, &r.ProviderStatus,
		&r.ProviderModelID, &r.UpstreamModel, &r.Alias, &enabled, &available, &pub, &r.CostType, &inPrice, &outPrice,
		&chatOverride, &streamOverride, &toolsOverride, &reasoningOverride, &inputTextOverride, &inputImageOverride, &inputAudioOverride, &outputTextOverride, &outputImageOverride,
		&r.UpstreamDefaults.Capabilities.Chat, &r.UpstreamDefaults.Capabilities.Streaming, &r.UpstreamDefaults.Capabilities.Tools, &r.UpstreamDefaults.Capabilities.Reasoning,
		&r.UpstreamDefaults.Capabilities.InputText, &r.UpstreamDefaults.Capabilities.InputImage, &r.UpstreamDefaults.Capabilities.InputAudio, &r.UpstreamDefaults.Capabilities.OutputText, &r.UpstreamDefaults.Capabilities.OutputImage,
		&routeContext, &routeMaxOutput, &routeEfforts, &routeEffortMap,
		&modelContext, &modelMaxOutput, &modelEfforts, &modelEffortMap,
		&ct, &ft, &tt, &created, &updated, &modelMetadata, &pricing,
	)
	if err != nil {
		return r, err
	}
	r.Enabled = enabled != 0
	r.Available = available != 0
	r.PublicVisible = pub != 0
	if inPrice.Valid {
		x := inPrice.Int64
		r.InputPriceNano = &x
	}
	if outPrice.Valid {
		x := outPrice.Int64
		r.OutputPriceNano = &x
	}
	r.CapabilityOverrides = CapabilityOverrides{
		Chat: optionalString(chatOverride), Streaming: optionalString(streamOverride), Tools: optionalString(toolsOverride), Reasoning: optionalString(reasoningOverride),
		InputText: optionalString(inputTextOverride), InputImage: optionalString(inputImageOverride), InputAudio: optionalString(inputAudioOverride), OutputText: optionalString(outputTextOverride), OutputImage: optionalString(outputImageOverride),
	}
	r.Capabilities = applyCapabilityOverrides(r.UpstreamDefaults.Capabilities, r.CapabilityOverrides)
	r.MetadataSources.Chat = capabilitySource(r.CapabilityOverrides.Chat, r.UpstreamDefaults.Capabilities.Chat)
	r.MetadataSources.Streaming = capabilitySource(r.CapabilityOverrides.Streaming, r.UpstreamDefaults.Capabilities.Streaming)
	r.MetadataSources.Tools = capabilitySource(r.CapabilityOverrides.Tools, r.UpstreamDefaults.Capabilities.Tools)
	r.MetadataSources.Reasoning = capabilitySource(r.CapabilityOverrides.Reasoning, r.UpstreamDefaults.Capabilities.Reasoning)
	r.MetadataSources.InputText = capabilitySource(r.CapabilityOverrides.InputText, r.UpstreamDefaults.Capabilities.InputText)
	r.MetadataSources.InputImage = capabilitySource(r.CapabilityOverrides.InputImage, r.UpstreamDefaults.Capabilities.InputImage)
	r.MetadataSources.InputAudio = capabilitySource(r.CapabilityOverrides.InputAudio, r.UpstreamDefaults.Capabilities.InputAudio)
	r.MetadataSources.OutputText = capabilitySource(r.CapabilityOverrides.OutputText, r.UpstreamDefaults.Capabilities.OutputText)
	r.MetadataSources.OutputImage = capabilitySource(r.CapabilityOverrides.OutputImage, r.UpstreamDefaults.Capabilities.OutputImage)

	r.UpstreamDefaults.ContextWindowTokens = optionalInt64(modelContext)
	r.UpstreamDefaults.MaxOutputTokens = optionalInt64(modelMaxOutput)
	r.UpstreamDefaults.SupportedReasoningEfforts, err = scanOptionalStringSlice(modelEfforts)
	if err != nil {
		return r, err
	}
	r.UpstreamDefaults.ReasoningEffortMap, err = scanOptionalStringMap(modelEffortMap)
	if err != nil {
		return r, err
	}

	r.ContextWindowTokensOverride = optionalInt64(routeContext)
	r.ContextWindowTokens = r.ContextWindowTokensOverride
	r.MetadataSources.ContextWindow = "manual"
	if r.ContextWindowTokens == nil {
		r.ContextWindowTokens = r.UpstreamDefaults.ContextWindowTokens
		r.MetadataSources.ContextWindow = "upstream"
		if r.ContextWindowTokens == nil {
			r.MetadataSources.ContextWindow = "unknown"
		}
	}
	r.MaxOutputTokensOverride = optionalInt64(routeMaxOutput)
	r.MaxOutputTokens = r.MaxOutputTokensOverride
	r.MetadataSources.MaxOutput = "manual"
	if r.MaxOutputTokens == nil {
		r.MaxOutputTokens = r.UpstreamDefaults.MaxOutputTokens
		r.MetadataSources.MaxOutput = "upstream"
		if r.MaxOutputTokens == nil {
			r.MetadataSources.MaxOutput = "unknown"
		}
	}
	r.SupportedReasoningEffortsOverride, err = scanOptionalStringSlice(routeEfforts)
	if err != nil {
		return r, err
	}
	r.SupportedReasoningEfforts = r.SupportedReasoningEffortsOverride
	r.MetadataSources.ReasoningEfforts = "manual"
	if r.SupportedReasoningEfforts == nil {
		r.SupportedReasoningEfforts = r.UpstreamDefaults.SupportedReasoningEfforts
		r.MetadataSources.ReasoningEfforts = "upstream"
		if r.SupportedReasoningEfforts == nil {
			r.MetadataSources.ReasoningEfforts = "unknown"
		}
	}
	r.ReasoningEffortMapOverride, err = scanOptionalStringMap(routeEffortMap)
	if err != nil {
		return r, err
	}
	r.MetadataSources.ReasoningEffortMap = "manual"
	if r.ReasoningEffortMapOverride != nil {
		r.ReasoningEffortMap = cloneStringMap(*r.ReasoningEffortMapOverride)
	} else if r.UpstreamDefaults.ReasoningEffortMap != nil {
		r.ReasoningEffortMap = cloneStringMap(*r.UpstreamDefaults.ReasoningEffortMap)
		r.MetadataSources.ReasoningEffortMap = "upstream"
	} else {
		r.ReasoningEffortMap = map[string]string{}
		r.MetadataSources.ReasoningEffortMap = "unknown"
	}
	applyOfficialOpenAIMetadataSources(&r, json.RawMessage(modelMetadata))
	if ct.Valid {
		x := int(ct.Int64)
		r.ConnectTimeoutSec = &x
	}
	if ft.Valid {
		x := int(ft.Int64)
		r.FirstTokenTimeoutSec = &x
	}
	if tt.Valid {
		x := int(tt.Int64)
		r.TotalTimeoutSec = &x
	}
	r.Pricing = scanRoutePricing(pricing)
	r.CreatedAt = timeFromMS(created)
	r.UpdatedAt = timeFromMS(updated)
	return r, nil
}

func (s *Store) ListRoutes(ctx context.Context, includeSecrets bool) ([]Route, error) {
	return listRoutesFromDB(ctx, s.db, includeSecrets)
}

func listRoutesFromDB(ctx context.Context, db configDB, includeSecrets bool) ([]Route, error) {
	return queryRoutes(ctx, db, includeSecrets, ` ORDER BY r.id`)
}

func queryRoutes(ctx context.Context, db configDB, includeSecrets bool, clause string, args ...any) ([]Route, error) {
	rows, err := db.QueryContext(ctx, routeSelect+clause, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Route, 0)
	for rows.Next() {
		r, err := scanRoute(rows)
		if err != nil {
			return nil, err
		}
		if !includeSecrets {
			r.ProviderAPIKey = ""
			r.ProviderBaseURL = ""
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
func (s *Store) Route(ctx context.Context, id int64) (Route, error) {
	return scanRoute(s.db.QueryRowContext(ctx, routeSelect+` WHERE r.id=?`, id))
}
func (s *Store) RouteByProviderModel(ctx context.Context, id int64) (Route, error) {
	return scanRoute(s.db.QueryRowContext(ctx, routeSelect+` WHERE r.provider_model_id=?`, id))
}

func (s *Store) ensurePublicIDAvailable(ctx context.Context, modelID string, routeID, groupID int64) error {
	return ensurePublicIDAvailable(ctx, s.db, modelID, routeID, groupID)
}
func ensurePublicIDAvailable(ctx context.Context, db configDB, modelID string, routeID, groupID int64) error {
	var n int
	err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM routes WHERE public_visible=1 AND route_alias=? AND id<>?)+(SELECT count(*) FROM model_groups WHERE public_visible=1 AND name=? AND id<>?)`, modelID, routeID, modelID, groupID).Scan(&n)
	if err != nil {
		return err
	}
	if n > 0 {
		return errors.New("public model id conflicts with an existing route or model group")
	}
	return nil
}

func (s *Store) providerModelCapabilities(ctx context.Context, providerModelID int64) (Capabilities, error) {
	return providerModelCapabilities(ctx, s.db, providerModelID)
}
func providerModelCapabilities(ctx context.Context, db configDB, providerModelID int64) (Capabilities, error) {
	var capabilities Capabilities
	err := db.QueryRowContext(ctx, `SELECT cap_chat,cap_stream,cap_tools,cap_reasoning,cap_input_text,cap_input_image,cap_input_audio,cap_output_text,cap_output_image FROM provider_models WHERE id=?`, providerModelID).Scan(
		&capabilities.Chat, &capabilities.Streaming, &capabilities.Tools, &capabilities.Reasoning,
		&capabilities.InputText, &capabilities.InputImage, &capabilities.InputAudio, &capabilities.OutputText, &capabilities.OutputImage,
	)
	return normalizeCapabilities(capabilities), err
}

func optionalMapOverride(values map[string]string) *map[string]string {
	if values == nil {
		return nil
	}
	copy := cloneStringMap(values)
	return &copy
}

func (s *Store) CreateRoute(ctx context.Context, in RouteInput) (Route, error) {
	if !wantsRoutePricingDefaults(in) {
		return createRoute(ctx, s.db, in)
	}
	if err := validateRouteInput(in); err != nil {
		return Route{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Route{}, err
	}
	defer tx.Rollback()
	model, protocol, baseURL, err := routePricingModel(ctx, tx, in.ProviderModelID)
	if err != nil {
		return Route{}, err
	}
	if isDirectOpenAIPricingProvider(protocol, baseURL) {
		if doc := officialOpenAIDocs.pricing(model, time.Now()); doc != nil {
			pricing := *doc.Pricing
			in.CostType = "paid"
			if in.InputPriceNano == nil && !in.inputPriceSpecified && pricing.InputPriceNano != nil {
				in.InputPriceNano = new(*pricing.InputPriceNano)
			}
			if in.OutputPriceNano == nil && !in.outputPriceSpecified && pricing.OutputPriceNano != nil {
				in.OutputPriceNano = new(*pricing.OutputPriceNano)
			}
			if in.Pricing == nil && !pricing.RoutePricing.empty() {
				in.Pricing = new(pricing.RoutePricing)
			}
		}
	}
	route, err := createRoute(ctx, tx, in)
	if err != nil {
		return Route{}, err
	}
	if err := tx.Commit(); err != nil {
		return Route{}, err
	}
	return route, nil
}
func createRoute(ctx context.Context, db configDB, in RouteInput) (Route, error) {
	if err := validateRouteInput(in); err != nil {
		return Route{}, err
	}
	normalizeRouteMetadataInput(&in)
	overrides := routeCapabilityOverrides(in)
	defaults, err := providerModelCapabilities(ctx, db, in.ProviderModelID)
	if err != nil {
		return Route{}, err
	}
	effective := applyCapabilityOverrides(defaults, overrides)
	if in.CostType == "" {
		in.CostType = "unknown"
	}
	if in.PublicVisible {
		if err := ensurePublicIDAvailable(ctx, db, in.Alias, 0, 0); err != nil {
			return Route{}, err
		}
	}
	now := nowMS()
	res, err := db.ExecContext(ctx, `INSERT INTO routes(
provider_model_id,route_alias,enabled,available,public_visible,cost_type,input_price_nano,output_price_nano,
cap_chat,cap_stream,cap_tools,cap_reasoning,
cap_chat_override,cap_stream_override,cap_tools_override,cap_reasoning_override,cap_input_text_override,cap_input_image_override,cap_input_audio_override,cap_output_text_override,cap_output_image_override,
context_window_tokens,max_output_tokens,reasoning_efforts_json,reasoning_effort_map_json,
connect_timeout_sec,first_token_timeout_sec,total_timeout_sec,created_at,updated_at,pricing_json
) VALUES(?,?,?,1,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.ProviderModelID, strings.TrimSpace(in.Alias), boolInt(in.Enabled), boolInt(in.PublicVisible), in.CostType, nullInt64(in.InputPriceNano), nullInt64(in.OutputPriceNano),
		effective.Chat, effective.Streaming, effective.Tools, effective.Reasoning,
		nullableCapability(overrides.Chat), nullableCapability(overrides.Streaming), nullableCapability(overrides.Tools), nullableCapability(overrides.Reasoning),
		nullableCapability(overrides.InputText), nullableCapability(overrides.InputImage), nullableCapability(overrides.InputAudio), nullableCapability(overrides.OutputText), nullableCapability(overrides.OutputImage),
		nullInt64(in.ContextWindowTokens), nullInt64(in.MaxOutputTokens), marshalOptionalStringSlice(in.SupportedReasoningEfforts), marshalOptionalStringMap(optionalMapOverride(in.ReasoningEffortMap)),
		nullInt(in.ConnectTimeoutSec), nullInt(in.FirstTokenTimeoutSec), nullInt(in.TotalTimeoutSec), now, now, marshalRoutePricing(in.Pricing),
	)
	if err != nil {
		return Route{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Route{}, err
	}
	return scanRoute(db.QueryRowContext(ctx, routeSelect+` WHERE r.id=?`, id))
}
func (s *Store) UpdateRoute(ctx context.Context, id int64, in RouteInput) (Route, error) {
	return s.updateRouteIfCurrent(ctx, id, in, "")
}

func checkRouteRevision(ctx context.Context, tx *sql.Tx, id int64, revision editRevision) error {
	if revision == "" {
		return nil
	}
	current, err := scanRoute(tx.QueryRowContext(ctx, routeSelect+` WHERE r.id=?`, id))
	if err != nil {
		return revision.readError(err)
	}
	return revision.check(current.editToken())
}

func (s *Store) updateRouteIfCurrent(ctx context.Context, id int64, in RouteInput, revision editRevision) (Route, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Route{}, err
	}
	defer tx.Rollback()
	if err := checkRouteRevision(ctx, tx, id, revision); err != nil {
		return Route{}, err
	}
	saved, err := updateRoute(ctx, tx, id, in)
	if err != nil {
		return Route{}, err
	}
	return saved, tx.Commit()
}
func updateRoute(ctx context.Context, db configDB, id int64, in RouteInput) (Route, error) {
	if err := validateRouteInput(in); err != nil {
		return Route{}, err
	}
	normalizeRouteMetadataInput(&in)
	overrides := routeCapabilityOverrides(in)
	defaults, err := providerModelCapabilities(ctx, db, in.ProviderModelID)
	if err != nil {
		return Route{}, err
	}
	effective := applyCapabilityOverrides(defaults, overrides)
	if in.CostType == "" {
		in.CostType = "unknown"
	}
	if in.PublicVisible {
		if err := ensurePublicIDAvailable(ctx, db, in.Alias, id, 0); err != nil {
			return Route{}, err
		}
	}
	_, err = db.ExecContext(ctx, `UPDATE routes SET
provider_model_id=?,route_alias=?,enabled=?,public_visible=?,cost_type=?,input_price_nano=?,output_price_nano=?,
cap_chat=?,cap_stream=?,cap_tools=?,cap_reasoning=?,
cap_chat_override=?,cap_stream_override=?,cap_tools_override=?,cap_reasoning_override=?,cap_input_text_override=?,cap_input_image_override=?,cap_input_audio_override=?,cap_output_text_override=?,cap_output_image_override=?,
context_window_tokens=?,max_output_tokens=?,reasoning_efforts_json=?,reasoning_effort_map_json=?,
connect_timeout_sec=?,first_token_timeout_sec=?,total_timeout_sec=?,pricing_json=CASE WHEN ? THEN ? ELSE pricing_json END,updated_at=? WHERE id=?`,
		in.ProviderModelID, strings.TrimSpace(in.Alias), boolInt(in.Enabled), boolInt(in.PublicVisible), in.CostType, nullInt64(in.InputPriceNano), nullInt64(in.OutputPriceNano),
		effective.Chat, effective.Streaming, effective.Tools, effective.Reasoning,
		nullableCapability(overrides.Chat), nullableCapability(overrides.Streaming), nullableCapability(overrides.Tools), nullableCapability(overrides.Reasoning),
		nullableCapability(overrides.InputText), nullableCapability(overrides.InputImage), nullableCapability(overrides.InputAudio), nullableCapability(overrides.OutputText), nullableCapability(overrides.OutputImage),
		nullInt64(in.ContextWindowTokens), nullInt64(in.MaxOutputTokens), marshalOptionalStringSlice(in.SupportedReasoningEfforts), marshalOptionalStringMap(optionalMapOverride(in.ReasoningEffortMap)),
		nullInt(in.ConnectTimeoutSec), nullInt(in.FirstTokenTimeoutSec), nullInt(in.TotalTimeoutSec), boolInt(in.Pricing != nil), marshalRoutePricing(in.Pricing), nowMS(), id,
	)
	if err != nil {
		return Route{}, err
	}
	return scanRoute(db.QueryRowContext(ctx, routeSelect+` WHERE r.id=?`, id))
}
func (s *Store) RouteReferences(ctx context.Context, id int64) ([]string, error) {
	return routeReferences(ctx, s.db, id)
}

func routeReferences(ctx context.Context, db configDB, id int64) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT g.name FROM model_groups g JOIN model_group_routes gr ON gr.group_id=g.id WHERE gr.route_id=? ORDER BY g.name`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) DeleteRoute(ctx context.Context, id int64) error {
	_, err := s.deleteRouteIfCurrent(ctx, id, nil, "", true)
	return err
}

func (s *Store) DeleteRouteForProviderModel(ctx context.Context, id, providerModelID int64) error {
	_, err := s.deleteRouteIfCurrent(ctx, id, &providerModelID, "", true)
	return err
}

// The immediate transaction keeps the checked snapshot and group references
// stable through deletion. Non-empty references mean confirmation is pending.
func (s *Store) deleteRouteIfCurrent(ctx context.Context, id int64, expectedModelID *int64, revision editRevision, confirmed bool) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := checkRouteRevision(ctx, tx, id, revision); err != nil {
		return nil, err
	}
	if !confirmed {
		refs, err := routeReferences(ctx, tx, id)
		if err != nil || len(refs) > 0 {
			return refs, err
		}
	}
	if expectedModelID != nil {
		result, err := tx.ExecContext(ctx, `DELETE FROM routes WHERE id=? AND provider_model_id=?`, id, *expectedModelID)
		if err != nil {
			return nil, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		if count == 0 {
			return nil, &APIError{Status: http.StatusConflict, Type: "invalid_request_error", Code: "route_model_changed", Message: "Route no longer belongs to this model. Refresh the model list before cancelling enablement."}
		}
	} else if _, err := tx.ExecContext(ctx, `DELETE FROM routes WHERE id=?`, id); err != nil {
		return nil, err
	}
	return nil, tx.Commit()
}

func (s *Store) ListGroups(ctx context.Context, withRoutes bool) ([]ModelGroup, error) {
	if !withRoutes {
		return listGroups(ctx, s.db, false)
	}
	return readCollection(ctx, s.db, func(db configDB) ([]ModelGroup, error) {
		return listGroups(ctx, db, true)
	})
}

func listGroups(ctx context.Context, db configDB, withRoutes bool) ([]ModelGroup, error) {
	rows, err := db.QueryContext(ctx, `SELECT id,name,enabled,public_visible,created_at,updated_at FROM model_groups ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ModelGroup, 0)
	for rows.Next() {
		var g ModelGroup
		var enabled, pub int
		var created, updated int64
		if err := rows.Scan(&g.ID, &g.Name, &enabled, &pub, &created, &updated); err != nil {
			return nil, err
		}
		g.Enabled = enabled != 0
		g.PublicVisible = pub != 0
		g.CreatedAt = timeFromMS(created)
		g.UpdatedAt = timeFromMS(updated)
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !withRoutes || len(out) == 0 {
		return out, nil
	}
	// Decode each referenced route once. The list is a read-only snapshot:
	// groups referencing the same route share its nested metadata.
	routes, err := queryRoutes(ctx, db, false, ` WHERE r.id IN (SELECT route_id FROM model_group_routes)`)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*Route, len(routes))
	for i := range routes {
		byID[routes[i].ID] = &routes[i]
	}
	groups := make(map[int64]*ModelGroup, len(out))
	for i := range out {
		out[i].Routes = make([]Route, 0)
		groups[out[i].ID] = &out[i]
	}
	members, err := db.QueryContext(ctx, `SELECT group_id,route_id FROM model_group_routes ORDER BY group_id,position`)
	if err != nil {
		return nil, err
	}
	defer members.Close()
	for members.Next() {
		var groupID, routeID int64
		if err := members.Scan(&groupID, &routeID); err != nil {
			return nil, err
		}
		g, r := groups[groupID], byID[routeID]
		if g == nil || r == nil {
			return nil, errors.New("missing group membership target")
		}
		g.Routes = append(g.Routes, *r)
	}
	return out, members.Err()
}
func (s *Store) Group(ctx context.Context, id int64) (ModelGroup, error) {
	return groupFromDB(ctx, s.db, id)
}

func groupFromDB(ctx context.Context, db configDB, id int64) (ModelGroup, error) {
	var g ModelGroup
	var enabled, pub int
	var created, updated int64
	err := db.QueryRowContext(ctx, `SELECT id,name,enabled,public_visible,created_at,updated_at FROM model_groups WHERE id=?`, id).Scan(&g.ID, &g.Name, &enabled, &pub, &created, &updated)
	if err != nil {
		return g, err
	}
	g.Enabled = enabled != 0
	g.PublicVisible = pub != 0
	g.CreatedAt = timeFromMS(created)
	g.UpdatedAt = timeFromMS(updated)
	g.Routes, err = groupRoutesFromDB(ctx, db, id)
	return g, err
}
func (s *Store) GroupRoutes(ctx context.Context, id int64) ([]Route, error) {
	return groupRoutesFromDB(ctx, s.db, id)
}

func groupRoutesFromDB(ctx context.Context, db configDB, id int64) ([]Route, error) {
	rows, err := db.QueryContext(ctx, routeSelect+` JOIN model_group_routes gr ON gr.route_id=r.id WHERE gr.group_id=? ORDER BY gr.position`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Route, 0)
	for rows.Next() {
		r, err := scanRoute(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
func (s *Store) CreateGroup(ctx context.Context, name string, routeIDs []int64, public bool) (ModelGroup, error) {
	return s.CreateGroupWithState(ctx, name, true, public, routeIDs)
}

func (s *Store) CreateGroupWithState(ctx context.Context, name string, enabled, public bool, routeIDs []int64) (ModelGroup, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 200 {
		return ModelGroup{}, errors.New("group name is required")
	}
	if public {
		if err := s.ensurePublicIDAvailable(ctx, name, 0, 0); err != nil {
			return ModelGroup{}, err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ModelGroup{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO model_groups(name,enabled,public_visible,created_at,updated_at) VALUES(?,?,?,?,?)`, name, boolInt(enabled), boolInt(public), nowMS(), nowMS())
	if err != nil {
		return ModelGroup{}, err
	}
	id, _ := res.LastInsertId()
	for i, rid := range routeIDs {
		if _, err = tx.ExecContext(ctx, `INSERT INTO model_group_routes(group_id,route_id,position) VALUES(?,?,?)`, id, rid, i); err != nil {
			return ModelGroup{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return ModelGroup{}, err
	}
	return s.Group(ctx, id)
}

func groupForWrite(ctx context.Context, tx *sql.Tx, id int64, revision editRevision) (ModelGroup, error) {
	current, err := groupFromDB(ctx, tx, id)
	if err != nil {
		return ModelGroup{}, revision.readError(err)
	}
	if err := revision.check(current.editToken()); err != nil {
		return ModelGroup{}, err
	}
	return current, nil
}

func (s *Store) UpdateGroup(ctx context.Context, id int64, name string, enabled, public bool, routeIDs []int64) (ModelGroup, error) {
	return s.updateGroup(ctx, id, groupInput{Name: name, Enabled: &enabled, PublicVisible: &public, RouteIDs: routeIDs}, "")
}

func (s *Store) updateGroup(ctx context.Context, id int64, in groupInput, revision editRevision) (ModelGroup, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return ModelGroup{}, errors.New("group name is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ModelGroup{}, err
	}
	defer tx.Rollback()
	current, err := groupForWrite(ctx, tx, id, revision)
	if err != nil {
		return ModelGroup{}, err
	}
	enabled, public := current.Enabled, current.PublicVisible
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	if in.PublicVisible != nil {
		public = *in.PublicVisible
	}
	if public {
		if err := ensurePublicIDAvailable(ctx, tx, name, 0, id); err != nil {
			return ModelGroup{}, err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_groups SET name=?,enabled=?,public_visible=?,updated_at=? WHERE id=?`, name, boolInt(enabled), boolInt(public), nowMS(), id); err != nil {
		return ModelGroup{}, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM model_group_routes WHERE group_id=?`, id); err != nil {
		return ModelGroup{}, err
	}
	for i, rid := range in.RouteIDs {
		if _, err = tx.ExecContext(ctx, `INSERT INTO model_group_routes(group_id,route_id,position) VALUES(?,?,?)`, id, rid, i); err != nil {
			return ModelGroup{}, err
		}
	}
	saved, err := groupFromDB(ctx, tx, id)
	if err != nil {
		return ModelGroup{}, err
	}
	if err = tx.Commit(); err != nil {
		return ModelGroup{}, err
	}
	return saved, nil
}

func (s *Store) DeleteGroup(ctx context.Context, id int64) error {
	return s.deleteGroupIfCurrent(ctx, id, "")
}

func (s *Store) deleteGroupIfCurrent(ctx context.Context, id int64, revision editRevision) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if revision != "" {
		if _, err := groupForWrite(ctx, tx, id, revision); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM model_groups WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func SuggestedRouteOrder(routes []Route) []int64 {
	sort.SliceStable(routes, func(i, j int) bool {
		rank := func(v string) int {
			switch v {
			case "free":
				return 0
			case "paid":
				return 1
			default:
				return 2
			}
		}
		return rank(routes[i].CostType) < rank(routes[j].CostType)
	})
	out := make([]int64, len(routes))
	for i, r := range routes {
		out[i] = r.ID
	}
	return out
}

func nextDaily(now time.Time, loc *time.Location, hour, minute int) time.Time {
	local := now.In(loc)
	next := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
	if !next.After(local) {
		next = next.AddDate(0, 0, 1)
	}
	return next.UTC()
}

func (s *Store) ResolveModel(ctx context.Context, model string) (*int64, []Route, error) {
	var gid int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM model_groups WHERE name=? AND enabled=1 AND public_visible=1`, model).Scan(&gid)
	if err == nil {
		routes, err := s.GroupRoutes(ctx, gid)
		return &gid, routes, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	r, err := scanRoute(s.db.QueryRowContext(ctx, routeSelect+` WHERE r.route_alias=? AND r.public_visible=1`, model))
	if err != nil {
		return nil, nil, err
	}
	return nil, []Route{r}, nil
}

func (s *Store) PublicModels(ctx context.Context, key DownstreamKey) ([]string, error) {
	catalog, err := s.PublicModelCatalog(ctx, key)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(catalog))
	for _, model := range catalog {
		out = append(out, model.ID)
	}
	return out, nil
}

func (s *Store) PublicModelCatalog(ctx context.Context, key DownstreamKey) ([]PublicModelCatalogEntry, error) {
	return publicModelCatalog(ctx, s.db, key)
}

// Read the catalog through one database handle so config imports validate
// against the models/routes/groups already updated inside their transaction.
func publicModelCatalog(ctx context.Context, db configDB, key DownstreamKey) ([]PublicModelCatalogEntry, error) {
	rows, err := db.QueryContext(ctx, routeSelect+` ORDER BY r.id`)
	if err != nil {
		return nil, err
	}
	routes := make([]Route, 0)
	byID := make(map[int64]Route)
	for rows.Next() {
		route, scanErr := scanRoute(rows)
		if scanErr != nil {
			rows.Close()
			return nil, scanErr
		}
		routes = append(routes, route)
		byID[route.ID] = route
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rows, err = db.QueryContext(ctx, `SELECT id,name FROM model_groups WHERE enabled=1 AND public_visible=1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	groups := make([]ModelGroup, 0)
	for rows.Next() {
		var group ModelGroup
		if err := rows.Scan(&group.ID, &group.Name); err != nil {
			rows.Close()
			return nil, err
		}
		groups = append(groups, group)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rows, err = db.QueryContext(ctx, `SELECT group_id,route_id FROM model_group_routes ORDER BY group_id,position`)
	if err != nil {
		return nil, err
	}
	members := make(map[int64][]Route)
	for rows.Next() {
		var groupID, routeID int64
		if err := rows.Scan(&groupID, &routeID); err != nil {
			rows.Close()
			return nil, err
		}
		if route, exists := byID[routeID]; exists {
			members[groupID] = append(members[groupID], route)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := make([]PublicModelCatalogEntry, 0)
	for _, g := range groups {
		if KeyAllowsModel(key, g.Name) {
			out = append(out, aggregatePublicGroup(g.Name, members[g.ID]))
		}
	}
	for _, r := range routes {
		if r.Enabled && r.Available && r.PublicVisible && r.ProviderStatus == "ready" && KeyAllowsModel(key, r.Alias) {
			out = append(out, publicRouteCatalog(r))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func publicRouteCatalog(route Route) PublicModelCatalogEntry {
	capabilities := normalizeCapabilities(route.Capabilities)
	if route.ProviderProtocol != ProtocolOpenAI || route.Capabilities.Chat == CapabilityUnsupported || route.Capabilities.InputText == CapabilityUnsupported {
		// Public discovery describes what this gateway can execute. Keep the
		// provider's physical modality metadata on the admin route itself.
		capabilities.OutputImage = CapabilityUnsupported
	}
	return PublicModelCatalogEntry{
		ID:                        route.Alias,
		ContextWindow:             route.ContextWindowTokens,
		MaxOutputTokens:           route.MaxOutputTokens,
		SupportedReasoningEfforts: cloneOptionalStrings(route.SupportedReasoningEfforts),
		ReasoningEffortMap:        cloneStringMap(route.ReasoningEffortMap),
		Capabilities:              capabilities,
	}
}

func aggregatePublicGroup(name string, routes []Route) PublicModelCatalogEntry {
	entry := PublicModelCatalogEntry{ID: name, ReasoningEffortMap: map[string]string{}, Capabilities: unknownCapabilities()}
	if len(routes) == 0 {
		return entry
	}
	entry.ContextWindow = conservativeMinimum(routes, func(route Route) *int64 { return route.ContextWindowTokens })
	entry.MaxOutputTokens = conservativeMinimum(routes, func(route Route) *int64 { return route.MaxOutputTokens })
	entry.SupportedReasoningEfforts = intersectReasoningEfforts(routes)
	entry.Capabilities = aggregateCapabilities(routes)
	return entry
}

func conservativeMinimum(routes []Route, get func(Route) *int64) *int64 {
	var minimum int64
	for i, route := range routes {
		value := get(route)
		if value == nil {
			return nil
		}
		if i == 0 || *value < minimum {
			minimum = *value
		}
	}
	return &minimum
}

func intersectReasoningEfforts(routes []Route) *[]string {
	if len(routes) == 0 {
		return nil
	}
	if routes[0].SupportedReasoningEfforts == nil {
		return nil
	}
	intersection := make(map[string]struct{}, len(*routes[0].SupportedReasoningEfforts))
	for _, value := range *routes[0].SupportedReasoningEfforts {
		intersection[value] = struct{}{}
	}
	for _, route := range routes[1:] {
		if route.SupportedReasoningEfforts == nil {
			return nil
		}
		current := make(map[string]struct{}, len(*route.SupportedReasoningEfforts))
		for _, value := range *route.SupportedReasoningEfforts {
			current[value] = struct{}{}
		}
		for value := range intersection {
			if _, ok := current[value]; !ok {
				delete(intersection, value)
			}
		}
	}
	result := make([]string, 0, len(intersection))
	for value := range intersection {
		result = append(result, value)
	}
	sort.Strings(result)
	return &result
}

func aggregateCapabilities(routes []Route) Capabilities {
	aggregate := func(get func(Route) string) string {
		allSupported := true
		for _, route := range routes {
			switch get(route) {
			case CapabilityUnsupported:
				return CapabilityUnsupported
			case CapabilitySupported:
			default:
				allSupported = false
			}
		}
		if allSupported {
			return CapabilitySupported
		}
		return CapabilityUnknown
	}
	return Capabilities{
		Chat:        aggregate(func(route Route) string { return route.Capabilities.Chat }),
		Streaming:   aggregate(func(route Route) string { return route.Capabilities.Streaming }),
		Tools:       aggregate(func(route Route) string { return route.Capabilities.Tools }),
		Reasoning:   aggregate(func(route Route) string { return route.Capabilities.Reasoning }),
		InputText:   aggregate(func(route Route) string { return route.Capabilities.InputText }),
		InputImage:  aggregate(func(route Route) string { return route.Capabilities.InputImage }),
		InputAudio:  aggregate(func(route Route) string { return route.Capabilities.InputAudio }),
		OutputText:  aggregate(func(route Route) string { return route.Capabilities.OutputText }),
		OutputImage: aggregateImageOutput(routes),
	}
}

// Image output can be routed to a supporting member independently of the
// group's text routes. Advertise it only when an executable OpenAI member
// supports it; disabled, unavailable, or native-protocol members cannot supply it.
func aggregateImageOutput(routes []Route) string {
	unknown := false
	for _, route := range routes {
		if !route.Enabled || !route.Available || route.ProviderStatus != "ready" || route.ProviderProtocol != ProtocolOpenAI || route.Capabilities.Chat == CapabilityUnsupported || route.Capabilities.InputText == CapabilityUnsupported {
			continue
		}
		switch route.Capabilities.OutputImage {
		case CapabilitySupported:
			return CapabilitySupported
		case CapabilityUnsupported:
		default:
			unknown = true
		}
	}
	if unknown {
		return CapabilityUnknown
	}
	return CapabilityUnsupported
}

func cloneOptionalStrings(values *[]string) *[]string {
	if values == nil {
		return nil
	}
	copy := append([]string(nil), (*values)...)
	if copy == nil {
		copy = []string{}
	}
	return &copy
}

func cloneStringMap(values map[string]string) map[string]string {
	copy := make(map[string]string, len(values))
	for key, value := range values {
		copy[key] = value
	}
	return copy
}

func cloneOptionalMapValue(values *map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	return cloneStringMap(*values)
}

func (s *Store) ConfigRevision(ctx context.Context) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	return configRevision(ctx, tx)
}
