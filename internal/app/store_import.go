package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Both *sql.DB and *sql.Tx implement configDB. Import helpers must only use the
// transaction passed to them, never the Store's connection pool.
type configDB interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func invalidConfig(message string) error {
	return &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_config", Message: message}
}

// Hash row contents, not millisecond timestamps. This detects deletions,
// permission/membership edits, model changes, and multiple writes in one tick.
func configRevision(ctx context.Context, db configDB) (string, error) {
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	for _, query := range []string{
		`SELECT * FROM providers ORDER BY id`,
		`SELECT * FROM provider_models ORDER BY id`,
		`SELECT * FROM routes ORDER BY id`,
		`SELECT * FROM model_groups ORDER BY id`,
		`SELECT * FROM model_group_routes ORDER BY group_id,position`,
		`SELECT * FROM downstream_keys ORDER BY id`,
		`SELECT * FROM downstream_key_models ORDER BY key_id,model_id`,
		`SELECT * FROM settings ORDER BY key`,
	} {
		if err := enc.Encode(query); err != nil {
			return "", err
		}
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			return "", err
		}
		columns, err := rows.Columns()
		if err != nil {
			rows.Close()
			return "", err
		}
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err = rows.Scan(pointers...); err != nil {
				rows.Close()
				return "", err
			}
			if err = enc.Encode(values); err != nil {
				rows.Close()
				return "", err
			}
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return "", err
		}
		if err = rows.Close(); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

type importRouteState struct {
	id              int64
	provider, model string
	public          bool
}
type importGroupState struct {
	id     int64
	public bool
}
type importKeyState struct {
	id             int64
	enabled        bool
	permissionMode string
}
type importSnapshot struct {
	providers map[string]Provider
	routes    map[string]importRouteState
	groups    map[string]importGroupState
	keys      map[string]importKeyState
}

func loadImportSnapshot(ctx context.Context, db configDB) (importSnapshot, error) {
	out := importSnapshot{map[string]Provider{}, map[string]importRouteState{}, map[string]importGroupState{}, map[string]importKeyState{}}
	queries := []struct {
		query string
		scan  func(*sql.Rows) error
	}{
		{`SELECT id,name,protocol,base_url,model_owner FROM providers`, func(rows *sql.Rows) error {
			var p Provider
			if err := rows.Scan(&p.ID, &p.Name, &p.Protocol, &p.BaseURL, &p.ModelOwner); err != nil {
				return err
			}
			out.providers[p.Name] = p
			return nil
		}},
		{`SELECT r.id,r.route_alias,p.name,pm.upstream_model,r.public_visible FROM routes r JOIN provider_models pm ON pm.id=r.provider_model_id JOIN providers p ON p.id=pm.provider_id`, func(rows *sql.Rows) error {
			var name string
			var r importRouteState
			if err := rows.Scan(&r.id, &name, &r.provider, &r.model, &r.public); err != nil {
				return err
			}
			out.routes[name] = r
			return nil
		}},
		{`SELECT id,name,public_visible FROM model_groups`, func(rows *sql.Rows) error {
			var name string
			var g importGroupState
			if err := rows.Scan(&g.id, &name, &g.public); err != nil {
				return err
			}
			out.groups[name] = g
			return nil
		}},
		{`SELECT id,name,enabled,permission_mode FROM downstream_keys`, func(rows *sql.Rows) error {
			var name string
			var k importKeyState
			if err := rows.Scan(&k.id, &name, &k.enabled, &k.permissionMode); err != nil {
				return err
			}
			out.keys[name] = k
			return nil
		}},
	}
	for _, query := range queries {
		rows, err := db.QueryContext(ctx, query.query)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			if err = query.scan(rows); err != nil {
				rows.Close()
				return out, err
			}
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return out, err
		}
		if err = rows.Close(); err != nil {
			return out, err
		}
	}
	return out, nil
}

// Bind the normalized input before filling in any database-specific defaults.
// The admin may still choose how to resolve conflicts after preview.
func importRevision(dbRevision string, doc configDocument, allowPrivate bool) (string, error) {
	revision := configToken(struct {
		Database     string
		Document     configDocument
		AllowPrivate bool
	}{dbRevision, doc, allowPrivate})
	if revision == "" {
		return "", invalidConfig("cannot encode import document")
	}
	return revision, nil
}

func normalizeConfigImport(doc *configDocument) (map[string]bool, error) {
	if doc.Version != 1 {
		return nil, invalidConfig("unsupported config version")
	}
	if err := validateSettings(doc.Settings, true); err != nil {
		return nil, invalidConfig(err.Error())
	}
	items := map[string]bool{}
	add := func(key string) error {
		if items[key] {
			return invalidConfig("duplicate imported item: " + key)
		}
		items[key] = true
		return nil
	}
	for i := range doc.Providers {
		p := &doc.Providers[i]
		p.Name, p.Protocol = strings.TrimSpace(p.Name), strings.ToLower(strings.TrimSpace(p.Protocol))
		p.BaseURL, p.Note = strings.TrimRight(strings.TrimSpace(p.BaseURL), "/"), strings.TrimSpace(p.Note)
		if err := validateProviderInput(ProviderInput{Name: p.Name, Protocol: p.Protocol, BaseURL: p.BaseURL, ModelOwner: p.ModelOwner}); err != nil {
			return nil, invalidConfig("provider:" + p.Name + ": " + err.Error())
		}
		if p.ModelOwner != nil {
			p.ModelOwner = stringPointer(strings.TrimSpace(*p.ModelOwner))
		}
		if err := add("provider:" + p.Name); err != nil {
			return nil, err
		}
	}
	for i := range doc.Routes {
		r := &doc.Routes[i]
		r.ProviderName, r.Input.Alias = strings.TrimSpace(r.ProviderName), strings.TrimSpace(r.Input.Alias)
		model, err := normalizeManualModel(r.UpstreamModel)
		if err != nil {
			return nil, invalidConfig("route:" + r.Input.Alias + ": " + err.Error())
		}
		r.UpstreamModel = model
		// Database IDs in an export are not portable; resolve names in the plan.
		input := r.Input
		input.ProviderModelID = 1
		if err = validateRouteInput(input); err != nil {
			return nil, invalidConfig("route:" + r.Input.Alias + ": " + err.Error())
		}
		for _, price := range []*int64{input.InputPriceNano, input.OutputPriceNano} {
			if price != nil && *price < 0 {
				return nil, invalidConfig("route:" + r.Input.Alias + ": prices must be non-negative")
			}
		}
		if err = add("route:" + r.Input.Alias); err != nil {
			return nil, err
		}
	}
	for i := range doc.Groups {
		g := &doc.Groups[i]
		g.Name = strings.TrimSpace(g.Name)
		if g.Name == "" || len(g.Name) > 200 {
			return nil, invalidConfig("group name is required and must be at most 200 characters")
		}
		if err := add("group:" + g.Name); err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for j, alias := range g.RouteAliases {
			alias = strings.TrimSpace(alias)
			if alias == "" || seen[alias] {
				return nil, invalidConfig("group:" + g.Name + ": empty or duplicate route alias")
			}
			seen[alias], g.RouteAliases[j] = true, alias
		}
	}
	for i := range doc.Keys {
		k := &doc.Keys[i]
		k.Name = strings.TrimSpace(k.Name)
		if err := validateKeyInput(*k); err != nil {
			return nil, invalidConfig("key:" + k.Name + ": " + err.Error())
		}
		if err := add("key:" + k.Name); err != nil {
			return nil, err
		}
		k.AllowedModels = uniqueStrings(k.AllowedModels)
	}
	return items, nil
}

func validateImportReferences(doc configDocument, current importSnapshot, decisions map[string]string, final bool) error {
	providers := map[string]bool{}
	for name := range current.providers {
		providers[name] = true
	}
	for _, p := range doc.Providers {
		providers[p.Name] = true
	}
	routes := map[string]importRouteState{}
	for name, r := range current.routes {
		routes[name] = r
	}
	for _, r := range doc.Routes {
		if !providers[r.ProviderName] {
			return invalidConfig("route:" + r.Input.Alias + ": unknown provider " + r.ProviderName)
		}
		_, exists := current.routes[r.Input.Alias]
		if !exists || decisions["route:"+r.Input.Alias] == "import" {
			routes[r.Input.Alias] = importRouteState{provider: r.ProviderName, model: r.UpstreamModel, public: r.Input.PublicVisible}
		}
	}
	groups := map[string]importGroupState{}
	for name, g := range current.groups {
		groups[name] = g
	}
	for _, g := range doc.Groups {
		for _, alias := range g.RouteAliases {
			if _, exists := routes[alias]; !exists {
				return invalidConfig("group:" + g.Name + ": unknown route " + alias)
			}
		}
		_, exists := current.groups[g.Name]
		if !exists || decisions["group:"+g.Name] == "import" {
			groups[g.Name] = importGroupState{public: g.PublicVisible}
		}
	}
	if !final {
		return nil
	}
	modelAliases := map[[2]string]string{}
	for alias, r := range routes {
		model := [2]string{r.provider, r.model}
		if other, exists := modelAliases[model]; exists {
			return invalidConfig("routes " + other + " and " + alias + " use the same provider model")
		}
		modelAliases[model] = alias
		if g, exists := groups[alias]; exists && g.public && r.public {
			return invalidConfig("public model id conflicts with a route and model group: " + alias)
		}
	}
	return nil
}

type importSettingChange struct {
	Field    string `json:"field"`
	Current  any    `json:"current"`
	Incoming any    `json:"incoming"`
}

// Resolve partial imports identically for preview and apply. Leave absent
// sections nil so applying unrelated resources never rewrites those rows.
func planImportSettings(ctx context.Context, tx *sql.Tx, doc configDocument, allowPrivate bool) (current, incoming settingsDocument, err error) {
	current, err = readSettingsDocument(ctx, tx, allowPrivate)
	if err != nil {
		return
	}
	incoming.Timeouts, err = normalizeStoredTimeouts(ctx, tx, doc.Settings.Timeouts)
	if err != nil {
		return
	}
	if doc.Settings.Retention != nil {
		incoming.Retention = make(map[string]int)
		maps.Copy(incoming.Retention, current.Retention)
		maps.Copy(incoming.Retention, doc.Settings.Retention)
	}
	incoming.MemoryLimit = doc.Settings.MemoryLimit
	incoming.AllowPrivateUpstreams = allowPrivate
	if doc.hasPrivatePolicy() {
		incoming.AllowPrivateUpstreams = doc.Settings.AllowPrivateUpstreams
	}
	return
}

func importSettingsChanges(current, incoming settingsDocument) []importSettingChange {
	changes := []importSettingChange{}
	if incoming.MemoryLimit.set && current.MemoryLimit.value != incoming.MemoryLimit.value {
		changes = append(changes, importSettingChange{memorySettingKey, current.MemoryLimit.value, incoming.MemoryLimit.value})
	}
	if current.AllowPrivateUpstreams != incoming.AllowPrivateUpstreams {
		changes = append(changes, importSettingChange{"allow_private_upstreams", current.AllowPrivateUpstreams, incoming.AllowPrivateUpstreams})
	}
	compare := func(prefix string, before, after map[string]int) {
		for _, key := range slices.Sorted(maps.Keys(after)) {
			var previous any
			if value, ok := before[key]; ok {
				if value == after[key] {
					continue
				}
				previous = value
			}
			changes = append(changes, importSettingChange{prefix + key, previous, after[key]})
		}
	}
	compare("retention.", current.Retention, incoming.Retention)
	if incoming.Timeouts != nil {
		// Stored values also include rollback-only limits and first_token.
		compare("timeouts.", current.Timeouts, effectiveTimeoutSettings(incoming.Timeouts))
	}
	return changes
}

func (s *Store) previewConfigImport(ctx context.Context, doc configDocument, allowPrivate bool) (map[string]any, error) {
	if _, err := normalizeConfigImport(&doc); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	settings, incoming, err := planImportSettings(ctx, tx, doc, allowPrivate)
	if err != nil {
		return nil, err
	}
	current, err := loadImportSnapshot(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err = validateImportReferences(doc, current, nil, false); err != nil {
		return nil, err
	}
	dbRevision, err := configRevision(ctx, tx)
	if err != nil {
		return nil, err
	}
	revision, err := importRevision(dbRevision, doc, allowPrivate)
	if err != nil {
		return nil, err
	}
	added, modified := []string{}, []string{}
	add := func(key string, exists bool) {
		if exists {
			modified = append(modified, key)
		} else {
			added = append(added, key)
		}
	}
	for _, p := range doc.Providers {
		_, exists := current.providers[p.Name]
		add("provider:"+p.Name, exists)
	}
	for _, r := range doc.Routes {
		_, exists := current.routes[r.Input.Alias]
		add("route:"+r.Input.Alias, exists)
	}
	for _, g := range doc.Groups {
		_, exists := current.groups[g.Name]
		add("group:"+g.Name, exists)
	}
	for _, k := range doc.Keys {
		_, exists := current.keys[k.Name]
		add("key:"+k.Name, exists)
	}
	return map[string]any{
		"revision": revision, "add": added, "modify": modified, "conflicts": modified,
		"settings_changes": importSettingsChanges(settings, incoming),
		"note":             "Existing items default to keep-current unless apply decisions select imported.",
	}, nil
}

func (s *Store) applyConfigImport(ctx context.Context, revision string, doc configDocument, decisions map[string]string, allowPrivate bool) (map[string]int, error) {
	items, err := normalizeConfigImport(&doc)
	if err != nil {
		return nil, err
	}
	// OpenStore uses _txlock=immediate: no concurrent configuration writer can
	// slip between the revision check and the final commit.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	dbRevision, err := configRevision(ctx, tx)
	if err != nil {
		return nil, err
	}
	currentRevision, err := importRevision(dbRevision, doc, allowPrivate)
	if err != nil {
		return nil, err
	}
	if revision == "" || revision != currentRevision {
		return nil, &APIError{Status: 409, Type: "conflict_error", Code: "config_changed", Message: "configuration changed after preview; preview again"}
	}
	for key, value := range decisions {
		if !items[key] {
			return nil, invalidConfig("decision refers to an unknown imported item: " + key)
		}
		if value != "import" && value != "current" {
			return nil, invalidConfig("invalid decision for " + key)
		}
	}
	current, err := loadImportSnapshot(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err = validateImportReferences(doc, current, decisions, true); err != nil {
		return nil, err
	}
	_, incoming, err := planImportSettings(ctx, tx, doc, allowPrivate)
	if err != nil {
		return nil, err
	}
	result := map[string]int{"providers": 0, "routes": 0, "groups": 0, "keys": 0}
	// A selected group may relinquish a public ID to an imported route. Apply
	// that visibility change first so per-route validation sees the final plan.
	// The transaction still rolls it back if any subsequent operation fails.
	for _, group := range doc.Groups {
		if existing, exists := current.groups[group.Name]; exists && decisions["group:"+group.Name] == "import" && !group.PublicVisible {
			if _, err = tx.ExecContext(ctx, `UPDATE model_groups SET public_visible=0 WHERE id=?`, existing.id); err != nil {
				return nil, err
			}
		}
	}
	for _, p := range doc.Providers {
		existing, providerExists := current.providers[p.Name]
		if providerExists && decisions["provider:"+p.Name] != "import" {
			continue
		}
		provider, err := s.importProvider(ctx, tx, existing.ID, p)
		if err != nil {
			return nil, fmt.Errorf("provider:%s: %w", p.Name, err)
		}
		current.providers[p.Name] = provider
		result["providers"]++
	}
	for _, r := range doc.Routes {
		existing, routeExists := current.routes[r.Input.Alias]
		if routeExists && decisions["route:"+r.Input.Alias] != "import" {
			continue
		}
		provider, providerExists := current.providers[r.ProviderName]
		if !providerExists {
			return nil, invalidConfig("unknown provider " + r.ProviderName)
		}
		modelID, err := importManualModel(ctx, tx, provider, r.UpstreamModel)
		if err != nil {
			return nil, fmt.Errorf("route:%s model: %w", r.Input.Alias, err)
		}
		r.Input.ProviderModelID = modelID
		var route Route
		if routeExists {
			route, err = updateRoute(ctx, tx, existing.id, r.Input)
		} else {
			route, err = createRoute(ctx, tx, r.Input)
		}
		if err != nil {
			return nil, fmt.Errorf("route:%s: %w", r.Input.Alias, err)
		}
		current.routes[r.Input.Alias] = importRouteState{id: route.ID, provider: r.ProviderName, model: r.UpstreamModel, public: r.Input.PublicVisible}
		result["routes"]++
	}
	for _, g := range doc.Groups {
		existing, groupExists := current.groups[g.Name]
		if groupExists && decisions["group:"+g.Name] != "import" {
			continue
		}
		if err := importGroup(ctx, tx, existing.id, g, current.routes); err != nil {
			return nil, fmt.Errorf("group:%s: %w", g.Name, err)
		}
		result["groups"]++
	}
	for _, k := range doc.Keys {
		existing, keyExists := current.keys[k.Name]
		if keyExists && decisions["key:"+k.Name] != "import" {
			continue
		}
		if err := importKey(ctx, tx, existing, k); err != nil {
			return nil, fmt.Errorf("key:%s: %w", k.Name, err)
		}
		result["keys"]++
	}
	if err = putConfigSettings(ctx, tx, incoming); err != nil {
		return nil, err
	}
	if err = s.commitSettings(ctx, tx, incoming.Timeouts != nil || incoming.MemoryLimit.set); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) importProvider(ctx context.Context, db configDB, id int64, p configProvider) (Provider, error) {
	var err error
	modelOwner := ""
	if id != 0 {
		var previousURL string
		var hasStoredKey bool
		if err = db.QueryRowContext(ctx, `SELECT model_owner,base_url,api_key<>'' FROM providers WHERE id=?`, id).Scan(&modelOwner, &previousURL, &hasStoredKey); err != nil {
			return Provider{}, err
		}
		if err = validateProviderTargetChange(previousURL, p.BaseURL, hasStoredKey, ""); err != nil {
			return Provider{}, err
		}
	}
	if p.ModelOwner != nil {
		modelOwner = *p.ModelOwner
	}
	modelOwner, err = normalizeProviderModelOwner(p.Protocol, modelOwner)
	if err != nil {
		return Provider{}, invalidConfig(err.Error())
	}
	if id == 0 {
		res, execErr := db.ExecContext(ctx, `INSERT INTO providers(name,protocol,base_url,api_key,note,model_owner,auto_sync,status,next_sync_at,created_at,updated_at) VALUES(?,?,?,'',?,?,?,'pending_config',?,?,?)`, p.Name, p.Protocol, p.BaseURL, p.Note, modelOwner, boolInt(p.AutoSync), nextDaily(time.Now(), s.shanghai, 4, 0).UnixMilli(), nowMS(), nowMS())
		if execErr != nil {
			return Provider{}, execErr
		}
		id, err = res.LastInsertId()
	} else {
		_, err = db.ExecContext(ctx, `UPDATE providers SET protocol=?,base_url=?,note=?,model_owner=?,auto_sync=?,status=CASE WHEN api_key='' THEN 'pending_config' ELSE 'ready' END,updated_at=? WHERE id=?`, p.Protocol, p.BaseURL, p.Note, modelOwner, boolInt(p.AutoSync), nowMS(), id)
	}
	return Provider{ID: id, Name: p.Name, Protocol: p.Protocol, BaseURL: p.BaseURL, ModelOwner: modelOwner}, err
}

func importManualModel(ctx context.Context, db configDB, provider Provider, model string) (int64, error) {
	if _, err := db.ExecContext(ctx, `INSERT INTO provider_models(provider_id,upstream_model,source,managed_by_sync,metadata_json,missing_streak,first_seen_at,last_seen_at) VALUES(?,?,'manual',0,'{}',0,?,?) ON CONFLICT(provider_id,upstream_model) DO UPDATE SET source='manual',managed_by_sync=0,missing_streak=0,last_seen_at=excluded.last_seen_at`, provider.ID, model, nowMS(), nowMS()); err != nil {
		return 0, err
	}
	var id int64
	var metadata string
	var caps Capabilities
	if err := db.QueryRowContext(ctx, `SELECT id,metadata_json,cap_chat,cap_stream,cap_tools,cap_reasoning,cap_input_text,cap_input_image,cap_input_audio,cap_output_text,cap_output_image FROM provider_models WHERE provider_id=? AND upstream_model=?`, provider.ID, model).Scan(&id, &metadata, &caps.Chat, &caps.Streaming, &caps.Tools, &caps.Reasoning, &caps.InputText, &caps.InputImage, &caps.InputAudio, &caps.OutputText, &caps.OutputImage); err != nil {
		return 0, err
	}
	// Converting a model resets its missing streak, so a route that sync made
	// unavailable for that streak must be available again. Whether the route is
	// enabled comes from the imported route, never from this conversion.
	if _, err := db.ExecContext(ctx, `UPDATE routes SET available=1,updated_at=? WHERE provider_model_id=? AND available=0`, nowMS(), id); err != nil {
		return 0, err
	}
	caps = discoveredProviderCapabilities(provider, model, json.RawMessage(metadata), caps)
	_, err := db.ExecContext(ctx, `UPDATE provider_models SET cap_chat=?,cap_stream=?,cap_tools=?,cap_reasoning=?,cap_input_text=?,cap_input_image=?,cap_input_audio=?,cap_output_text=?,cap_output_image=? WHERE id=?`, caps.Chat, caps.Streaming, caps.Tools, caps.Reasoning, caps.InputText, caps.InputImage, caps.InputAudio, caps.OutputText, caps.OutputImage, id)
	return id, err
}

func importGroup(ctx context.Context, db configDB, id int64, group configGroup, routes map[string]importRouteState) error {
	if id == 0 {
		res, err := db.ExecContext(ctx, `INSERT INTO model_groups(name,enabled,public_visible,created_at,updated_at) VALUES(?,?,?,?,?)`, group.Name, boolInt(group.Enabled), boolInt(group.PublicVisible), nowMS(), nowMS())
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		if err != nil {
			return err
		}
	} else {
		if _, err := db.ExecContext(ctx, `UPDATE model_groups SET enabled=?,public_visible=?,updated_at=? WHERE id=?`, boolInt(group.Enabled), boolInt(group.PublicVisible), nowMS(), id); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM model_group_routes WHERE group_id=?`, id); err != nil {
			return err
		}
	}
	for position, alias := range group.RouteAliases {
		if _, err := db.ExecContext(ctx, `INSERT INTO model_group_routes(group_id,route_id,position) VALUES(?,?,?)`, id, routes[alias].id, position); err != nil {
			return err
		}
	}
	return nil
}

func importKey(ctx context.Context, db configDB, current importKeyState, key KeyInput) error {
	id := current.id
	if key.PermissionMode == "" {
		key.PermissionMode = current.permissionMode
		if key.PermissionMode == "" {
			key.PermissionMode = "all"
		}
	}
	var existing DownstreamKey
	if id != 0 {
		var err error
		existing, err = keyFromDB(ctx, db, id)
		if err != nil {
			return err
		}
	}
	policy := existing.ReasoningPolicy
	var policyJSON any
	if key.ReasoningPolicy != nil || id == 0 {
		var err error
		policy, err = normalizeKeyReasoningPolicy(key.ReasoningPolicy)
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(policy)
		if err != nil {
			return err
		}
		policyJSON = string(encoded)
	}
	if id == 0 || key.ReasoningPolicy != nil || keyModelPermissionsChanged(existing, key.PermissionMode, key.AllowedModels) {
		if err := validateKeyReasoningCatalog(ctx, db, DownstreamKey{PermissionMode: key.PermissionMode, AllowedModels: uniqueStrings(key.AllowedModels)}, policy); err != nil {
			return err
		}
	}
	if id == 0 {
		// Export intentionally excludes secrets. A fresh import creates a disabled
		// placeholder, never a usable replacement for the exported credential.
		plain, err := randomToken("sk-gw-pending-", 32)
		if err != nil {
			return err
		}
		if key.PermissionMode == "" {
			key.PermissionMode = "all"
		}
		res, err := db.ExecContext(ctx, `INSERT INTO downstream_keys(name,token_hash,display_prefix,last4,enabled,permission_mode,rpm_limit,daily_limit,save_content,content_retention_days,created_at,updated_at,reasoning_policy_json) VALUES(?,?,?,?,0,?,?,?,?,?,?,?,?)`, key.Name, tokenHash(plain), plain[:12], plain[len(plain)-4:], key.PermissionMode, nullInt(key.RPMLimit), nullInt(key.DailyLimit), boolInt(key.SaveContent), nullInt(key.ContentRetentionDays), nowMS(), nowMS(), policyJSON)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		if err != nil {
			return err
		}
	} else {
		enabled := current.enabled
		if key.Enabled != nil {
			enabled = *key.Enabled
		}
		if key.PermissionMode == "" {
			key.PermissionMode = current.permissionMode
		}
		if _, err := db.ExecContext(ctx, `UPDATE downstream_keys SET enabled=?,permission_mode=?,rpm_limit=?,daily_limit=?,save_content=?,content_retention_days=?,reasoning_policy_json=COALESCE(?,reasoning_policy_json),updated_at=MAX(updated_at+1,?) WHERE id=?`, boolInt(enabled), key.PermissionMode, nullInt(key.RPMLimit), nullInt(key.DailyLimit), boolInt(key.SaveContent), nullInt(key.ContentRetentionDays), policyJSON, nowMS(), id); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM downstream_key_models WHERE key_id=?`, id); err != nil {
			return err
		}
	}
	for _, model := range uniqueStrings(key.AllowedModels) {
		if _, err := db.ExecContext(ctx, `INSERT INTO downstream_key_models(key_id,model_id) VALUES(?,?)`, id, model); err != nil {
			return err
		}
	}
	return nil
}
