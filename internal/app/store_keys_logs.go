package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type KeyInput struct {
	Name                 string              `json:"name"`
	Enabled              *bool               `json:"enabled,omitempty"`
	PermissionMode       string              `json:"permission_mode"`
	AllowedModels        []string            `json:"allowed_models"`
	RPMLimit             *int                `json:"rpm_limit"`
	DailyLimit           *int                `json:"daily_limit"`
	SaveContent          bool                `json:"save_content"`
	ContentRetentionDays *int                `json:"content_retention_days"`
	ReasoningPolicy      *KeyReasoningPolicy `json:"reasoning_policy,omitempty"`
}

func validateKeyInput(in KeyInput) error {
	if strings.TrimSpace(in.Name) == "" || len(strings.TrimSpace(in.Name)) > 120 {
		return errors.New("key name is required")
	}
	if in.PermissionMode == "" {
		in.PermissionMode = "all"
	}
	if in.PermissionMode != "all" && in.PermissionMode != "selected" {
		return errors.New("permission_mode must be all or selected")
	}
	if in.RPMLimit != nil && *in.RPMLimit <= 0 {
		return errors.New("rpm_limit must be positive")
	}
	if in.DailyLimit != nil && *in.DailyLimit <= 0 {
		return errors.New("daily_limit must be positive")
	}
	if in.ContentRetentionDays != nil && *in.ContentRetentionDays <= 0 {
		return errors.New("content_retention_days must be positive")
	}
	if _, err := normalizeKeyReasoningPolicy(in.ReasoningPolicy); err != nil {
		return err
	}
	return nil
}

const keyColumns = `id,name,display_prefix,last4,enabled,permission_mode,rpm_limit,daily_limit,save_content,content_retention_days,created_at,updated_at,reasoning_policy_json`

func scanKey(scanner interface{ Scan(...any) error }, extra ...any) (DownstreamKey, error) {
	var k DownstreamKey
	var enabled, save int
	var rpm, daily, ret sql.NullInt64
	var created, updated int64
	var policy sql.NullString
	fields := []any{&k.ID, &k.Name, &k.DisplayPrefix, &k.Last4, &enabled, &k.PermissionMode, &rpm, &daily, &save, &ret, &created, &updated, &policy}
	err := scanner.Scan(append(fields, extra...)...)
	if err != nil {
		return k, err
	}
	var input *KeyReasoningPolicy
	if policy.Valid {
		input = &KeyReasoningPolicy{}
		if err := json.Unmarshal([]byte(policy.String), input); err != nil {
			return k, fmt.Errorf("key reasoning policy: %w", err)
		}
	}
	k.ReasoningPolicy, err = normalizeKeyReasoningPolicy(input)
	if err != nil {
		return k, err
	}
	k.Enabled = enabled != 0
	k.SaveContent = save != 0
	if rpm.Valid {
		x := int(rpm.Int64)
		k.RPMLimit = &x
	}
	if daily.Valid {
		x := int(daily.Int64)
		k.DailyLimit = &x
	}
	if ret.Valid {
		x := int(ret.Int64)
		k.ContentRetentionDays = &x
	}
	k.CreatedAt = timeFromMS(created)
	k.UpdatedAt = timeFromMS(updated)
	return k, err
}
func (s *Store) keyPermissions(ctx context.Context, id int64) ([]string, error) {
	return keyPermissionsFromDB(ctx, s.db, id)
}

func keyPermissionsFromDB(ctx context.Context, db configDB, id int64) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT model_id FROM downstream_key_models WHERE key_id=? ORDER BY model_id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
func (s *Store) ListKeys(ctx context.Context) ([]DownstreamKey, error) {
	return readCollection(ctx, s.db, func(db configDB) ([]DownstreamKey, error) { return listKeys(ctx, db) })
}

func listKeys(ctx context.Context, db configDB) ([]DownstreamKey, error) {
	// The (downstream_key_id, started_at) index gives each key a bounded
	// lookup. Avoid scanning the whole log to group by key.
	rows, err := db.QueryContext(ctx, `SELECT `+keyColumns+`,
		(SELECT max(started_at) FROM request_logs WHERE downstream_key_id=k.id)
		FROM downstream_keys k ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DownstreamKey, 0)
	for rows.Next() {
		var last sql.NullInt64
		k, err := scanKey(rows, &last)
		if err != nil {
			return nil, err
		}
		k.LastUsedAt = nullableTime(last)
		k.AllowedModels = make([]string, 0)
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}
	permissions, err := db.QueryContext(ctx, `SELECT key_id,model_id FROM downstream_key_models ORDER BY key_id,model_id`)
	if err != nil {
		return nil, err
	}
	defer permissions.Close()
	i := 0
	for permissions.Next() {
		var id int64
		var model string
		if err := permissions.Scan(&id, &model); err != nil {
			return nil, err
		}
		for i < len(out) && out[i].ID < id {
			i++
		}
		if i == len(out) || out[i].ID != id {
			return nil, errors.New("missing key for permission")
		}
		out[i].AllowedModels = append(out[i].AllowedModels, model)
	}
	return out, permissions.Err()
}

// Only admin responses need this extra lookup. Keep it off the API key authentication path.
func (k *DownstreamKey) loadLastUsed(ctx context.Context, db configDB) error {
	var lastUsed sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT max(started_at) FROM request_logs WHERE downstream_key_id=?`, k.ID).Scan(&lastUsed); err != nil {
		return err
	}
	k.LastUsedAt = nullableTime(lastUsed)
	return nil
}

func (s *Store) Key(ctx context.Context, id int64) (DownstreamKey, error) {
	return keyFromDB(ctx, s.db, id)
}

// A single SQLite statement sees one key and one ordered ACL. Admin reads
// retain dormant selections; authenticating an unrestricted key skips them.
const keyModelsSQL = `(SELECT json_group_array(model_id) FROM
 (SELECT model_id FROM downstream_key_models WHERE key_id=k.id ORDER BY model_id))`

const authenticateKeySQL = `SELECT ` + keyColumns + `,
 CASE WHEN k.permission_mode='selected' THEN ` + keyModelsSQL + ` END
 FROM downstream_keys k WHERE k.token_hash=? AND k.enabled=1`

func scanKeyWithModels(row *sql.Row) (DownstreamKey, error) {
	var models []byte
	k, err := scanKey(row, &models)
	if err != nil {
		return DownstreamKey{}, err
	}
	if len(models) > 0 {
		if err = json.Unmarshal(models, &k.AllowedModels); err != nil {
			return DownstreamKey{}, err
		}
	}
	return k, nil
}

func keyFromDB(ctx context.Context, db configDB, id int64) (DownstreamKey, error) {
	return scanKeyWithModels(db.QueryRowContext(ctx, `SELECT `+keyColumns+`,`+keyModelsSQL+` FROM downstream_keys k WHERE k.id=?`, id))
}

func (s *Store) CreateKey(ctx context.Context, in KeyInput, plain string) (DownstreamKey, error) {
	if err := validateKeyInput(in); err != nil {
		return DownstreamKey{}, err
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	if in.PermissionMode == "" {
		in.PermissionMode = "all"
	}
	policy, err := normalizeKeyReasoningPolicy(in.ReasoningPolicy)
	if err != nil {
		return DownstreamKey{}, err
	}
	policyJSON, err := json.Marshal(policy)
	if err != nil {
		return DownstreamKey{}, err
	}
	prefix := plain
	if len(prefix) > 12 {
		prefix = prefix[:12]
	}
	last4 := plain
	if len(last4) > 4 {
		last4 = last4[len(last4)-4:]
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DownstreamKey{}, err
	}
	defer tx.Rollback()
	if err := validateKeyReasoningCatalog(ctx, tx, DownstreamKey{PermissionMode: in.PermissionMode, AllowedModels: uniqueStrings(in.AllowedModels)}, policy); err != nil {
		return DownstreamKey{}, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO downstream_keys(name,token_hash,display_prefix,last4,enabled,permission_mode,rpm_limit,daily_limit,save_content,content_retention_days,created_at,updated_at,reasoning_policy_json) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, strings.TrimSpace(in.Name), tokenHash(plain), prefix, last4, boolInt(enabled), in.PermissionMode, nullInt(in.RPMLimit), nullInt(in.DailyLimit), boolInt(in.SaveContent), nullInt(in.ContentRetentionDays), nowMS(), nowMS(), string(policyJSON))
	if err != nil {
		return DownstreamKey{}, err
	}
	id, _ := res.LastInsertId()
	for _, m := range uniqueStrings(in.AllowedModels) {
		if _, err = tx.ExecContext(ctx, `INSERT INTO downstream_key_models(key_id,model_id) VALUES(?,?)`, id, m); err != nil {
			return DownstreamKey{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return DownstreamKey{}, err
	}
	return s.Key(ctx, id)
}

func keyForWrite(ctx context.Context, tx *sql.Tx, id int64, revision editRevision) (DownstreamKey, error) {
	current, err := keyFromDB(ctx, tx, id)
	if err != nil {
		return DownstreamKey{}, revision.readError(err)
	}
	if err := revision.check(current.editToken()); err != nil {
		return DownstreamKey{}, err
	}
	return current, nil
}

func (s *Store) UpdateKey(ctx context.Context, id int64, in KeyInput) (DownstreamKey, error) {
	return s.updateKey(ctx, id, in, "")
}

func (s *Store) updateKey(ctx context.Context, id int64, in KeyInput, revision editRevision) (DownstreamKey, error) {
	if err := validateKeyInput(in); err != nil {
		return DownstreamKey{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DownstreamKey{}, err
	}
	defer tx.Rollback()
	// Read the retained policy and permissions under the same write transaction
	// that validates and saves them. A concurrent policy edit must not leave us
	// validating an older policy while COALESCE retains the newly stored one.
	current, err := keyForWrite(ctx, tx, id, revision)
	if err != nil {
		return DownstreamKey{}, err
	}
	enabled := current.Enabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	if in.PermissionMode == "" {
		in.PermissionMode = current.PermissionMode
	}
	policy := current.ReasoningPolicy
	var policyJSON any
	if in.ReasoningPolicy != nil {
		policy, err = normalizeKeyReasoningPolicy(in.ReasoningPolicy)
		if err != nil {
			return DownstreamKey{}, err
		}
		encoded, err := json.Marshal(policy)
		if err != nil {
			return DownstreamKey{}, err
		}
		policyJSON = string(encoded)
	}
	if in.ReasoningPolicy != nil || keyModelPermissionsChanged(current, in.PermissionMode, in.AllowedModels) {
		if err := validateKeyReasoningCatalog(ctx, tx, DownstreamKey{PermissionMode: in.PermissionMode, AllowedModels: uniqueStrings(in.AllowedModels)}, policy); err != nil {
			return DownstreamKey{}, err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE downstream_keys SET name=?,enabled=?,permission_mode=?,rpm_limit=?,daily_limit=?,save_content=?,content_retention_days=?,reasoning_policy_json=COALESCE(?,reasoning_policy_json),updated_at=MAX(updated_at+1,?) WHERE id=?`, strings.TrimSpace(in.Name), boolInt(enabled), in.PermissionMode, nullInt(in.RPMLimit), nullInt(in.DailyLimit), boolInt(in.SaveContent), nullInt(in.ContentRetentionDays), policyJSON, nowMS(), id); err != nil {
		return DownstreamKey{}, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM downstream_key_models WHERE key_id=?`, id); err != nil {
		return DownstreamKey{}, err
	}
	for _, m := range uniqueStrings(in.AllowedModels) {
		if _, err = tx.ExecContext(ctx, `INSERT INTO downstream_key_models(key_id,model_id) VALUES(?,?)`, id, m); err != nil {
			return DownstreamKey{}, err
		}
	}
	return commitAdminKey(ctx, tx, id)
}

// Read the exact saved record, including the admin-only usage timestamp,
// before committing. A failed read must not invalidate the previous secret.
func commitAdminKey(ctx context.Context, tx *sql.Tx, id int64) (DownstreamKey, error) {
	saved, err := keyFromDB(ctx, tx, id)
	if err != nil {
		return DownstreamKey{}, err
	}
	if err := saved.loadLastUsed(ctx, tx); err != nil {
		return DownstreamKey{}, err
	}
	return saved, tx.Commit()
}

func (s *Store) RotateKey(ctx context.Context, id int64, plain string) (DownstreamKey, error) {
	return s.rotateKeyIfCurrent(ctx, id, plain, "")
}

func (s *Store) rotateKeyIfCurrent(ctx context.Context, id int64, plain string, revision editRevision) (DownstreamKey, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DownstreamKey{}, err
	}
	defer tx.Rollback()
	if revision != "" {
		if _, err := keyForWrite(ctx, tx, id, revision); err != nil {
			return DownstreamKey{}, err
		}
	}
	prefix := plain
	if len(prefix) > 12 {
		prefix = prefix[:12]
	}
	last4 := plain
	if len(last4) > 4 {
		last4 = last4[len(last4)-4:]
	}
	_, err = tx.ExecContext(ctx, `UPDATE downstream_keys SET token_hash=?,display_prefix=?,last4=?,updated_at=MAX(updated_at+1,?) WHERE id=?`, tokenHash(plain), prefix, last4, nowMS(), id)
	if err != nil {
		return DownstreamKey{}, err
	}
	return commitAdminKey(ctx, tx, id)
}

func (s *Store) DeleteKey(ctx context.Context, id int64) error {
	return s.deleteKeyIfCurrent(ctx, id, "")
}

func (s *Store) deleteKeyIfCurrent(ctx context.Context, id int64, revision editRevision) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if revision != "" {
		if _, err := keyForWrite(ctx, tx, id, revision); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM downstream_keys WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func (s *Store) AuthenticateKey(ctx context.Context, plain string) (DownstreamKey, error) {
	return scanKeyWithModels(s.authKey.QueryRowContext(ctx, tokenHash(plain)))
}
func KeyAllowsModel(k DownstreamKey, model string) bool {
	if k.PermissionMode == "all" {
		return true
	}
	for _, v := range k.AllowedModels {
		if v == model {
			return true
		}
	}
	return false
}

func (s *Store) ReserveRequest(ctx context.Context, k DownstreamKey, model, requestID string, at time.Time) error {
	if err := s.logWriter.acquire(ctx); err != nil {
		return err
	}
	defer s.logWriter.release()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The body may have waited for capacity or upload since authentication.
	// Revalidate the complete authorization snapshot at the reservation
	// boundary, before quota or logging. Every configuration write (including
	// import and rotation) advances updated_at even in the same millisecond.
	var rpm, daily sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT rpm_limit,daily_limit FROM downstream_keys
	 WHERE id=? AND enabled=1 AND updated_at=?`, k.ID, k.UpdatedAt.UnixMilli()).Scan(&rpm, &daily)
	if errors.Is(err, sql.ErrNoRows) {
		return &APIError{Status: 401, Type: "authentication_error", Code: "invalid_api_key", Message: "invalid API key"}
	}
	if err != nil {
		return err
	}
	if rpm.Valid {
		var n int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM request_logs WHERE downstream_key_id=? AND started_at>=?`, k.ID, at.Add(-60*time.Second).UnixMilli()).Scan(&n); err != nil {
			return err
		}
		if int64(n) >= rpm.Int64 {
			return &APIError{Status: 429, Type: "rate_limit_error", Code: "rpm_limit_exceeded", Message: "rate limit exceeded"}
		}
	}
	if daily.Valid {
		// Reservations can arrive out of order across midnight.
		start := usageBucketStart(at, "day", s.shanghai)
		end := start.AddDate(0, 0, 1)
		var n int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM request_logs WHERE downstream_key_id=? AND started_at>=? AND started_at<?`, k.ID, start.UnixMilli(), end.UnixMilli()).Scan(&n); err != nil {
			return err
		}
		if int64(n) >= daily.Int64 {
			return &APIError{Status: 429, Type: "rate_limit_error", Code: "daily_limit_exceeded", Message: "daily request limit exceeded"}
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO request_logs(id,downstream_key_id,downstream_key_name,client_model,success,http_status,started_at,duration_ms) VALUES(?,?,?,?,0,0,?,0)`, requestID, k.ID, k.Name, model, at.UTC().UnixMilli())
	if err != nil {
		return err
	}
	return s.commitReservation(tx, requestID)
}

// Register after the unique insert, but before the row can be visible to
// readers. A pending ID without a committed row cannot match a log query.
func (s *Store) commitReservation(tx *sql.Tx, id string) error {
	s.inflightMu.Lock()
	s.inflight[id] = struct{}{}
	s.inflightMu.Unlock()
	if err := tx.Commit(); err != nil {
		s.EndRequest(id)
		return err
	}
	return nil
}

// EndRequest clears the running mark of a reserved request. Handlers defer it right after a
// successful reservation, so the mark is released even when completion logging fails.
func (s *Store) EndRequest(requestID string) {
	s.inflightMu.Lock()
	delete(s.inflight, requestID)
	s.inflightMu.Unlock()
}

// Request log state of a row that FinishRequest has not completed yet. Completed rows have
// success=1 or a non-empty final_error (FinishRequest guarantees it), so an unfinished row
// is either still running in this process or was interrupted by a gateway restart.
const (
	requestStateRunning     = "running"
	requestStateInterrupted = "interrupted"
)

func (db requestSnapshot) unfinishedRequestState(requestID string) string {
	if _, ok := db.live[requestID]; ok {
		return requestStateRunning
	}
	return requestStateInterrupted
}

// reservePlaygroundRequest creates the same metadata record as a public API
// request without applying a downstream key's rate limits. Playground request
// bodies are intentionally not persisted; attempts, usage, timing, and errors
// are completed through FinishRequest and follow the normal retention policy.
func (s *Store) reservePlaygroundRequest(ctx context.Context, model, requestID string, at time.Time, borrowed *DownstreamKey) error {
	if err := s.logWriter.acquire(ctx); err != nil {
		return err
	}
	defer s.logWriter.release()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if borrowed != nil {
		var exists int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM downstream_keys WHERE id=? AND updated_at=?`, borrowed.ID, borrowed.UpdatedAt.UnixMilli()).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return &APIError{Status: 409, Type: "conflict_error", Code: "config_conflict", Message: "Downstream key changed. Reload before testing."}
		}
		if err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO request_logs(id,downstream_key_id,downstream_key_name,client_model,source,success,http_status,started_at,duration_ms) VALUES(?,NULL,'Playground',?,'playground',0,0,?,0)`, requestID, model, at.UTC().UnixMilli())
	if err != nil {
		return err
	}
	return s.commitReservation(tx, requestID)
}

func (s *Store) FinishRequest(ctx context.Context, r RequestRecord) error {
	attempts, _ := json.Marshal(r.Attempts)
	if !r.Success && r.FinalError == "" {
		// An empty error on a failed row would read as "still running"; keep the states apart.
		r.FinalError = "request_failed"
	}
	var reasoningJSON any
	if r.Reasoning != nil {
		encoded, err := json.Marshal(r.Reasoning)
		if err != nil {
			return err
		}
		reasoningJSON = string(encoded)
	}
	var routeID, providerID any
	var routeAlias, providerName string
	if r.ActualRoute != nil {
		if r.ActualRoute.ID > 0 {
			routeID = r.ActualRoute.ID
		}
		if r.ActualRoute.ProviderID > 0 {
			providerID = r.ActualRoute.ProviderID
		}
		routeAlias = r.ActualRoute.Alias
		providerName = r.ActualRoute.ProviderName
	} else if last := lastNetworkAttempt(r.Attempts); last != nil && last.RouteID > 0 {
		// A failed request has no final route. Attribute it to the last stored
		// route that was actually called so route statistics include its
		// failures. Temporary playground upstreams are not routes.
		routeID, routeAlias, providerName = last.RouteID, last.RouteAlias, last.ProviderName
		if last.ProviderID > 0 {
			providerID = last.ProviderID
		}
	}
	// The group, route, or provider may be deleted while the upstream request is
	// still running. Resolve each ID against its table so a deleted row becomes
	// NULL instead of failing the foreign key and losing the whole completion;
	// the alias and provider-name snapshots and all completion data are kept.
	if err := s.logWriter.acquire(ctx); err != nil {
		return err
	}
	defer s.logWriter.release()
	exec := s.db.ExecContext
	var tx *sql.Tx
	evidence := failedProbeRoutes(r)
	checkGap := (!r.Success || r.FallbackCount > 0) && len(r.Attempts) > 0
	if r.Telemetry != nil || len(evidence) > 0 || checkGap {
		var err error
		tx, err = s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		exec = tx.ExecContext
	}
	_, err := exec(ctx, `UPDATE request_logs SET model_group_id=(SELECT id FROM model_groups WHERE id=?),actual_route_id=(SELECT id FROM routes WHERE id=?),actual_route_alias=?,provider_id=(SELECT id FROM providers WHERE id=?),provider_name=?,success=?,http_status=?,duration_ms=?,ttft_ms=?,tps=?,tps_quality=?,input_tokens=?,output_tokens=?,reasoning_tokens=?,usage_quality=?,cost_nano=?,fallback_count=?,attempts_json=?,final_error=?,reasoning_json=?,cached_input_tokens=?,cache_write_tokens=?,audio_input_tokens=?,audio_duration_ms=?,usage_json=? WHERE id=?`, nullableID(r.GroupID), routeID, routeAlias, providerID, providerName, boolInt(r.Success), r.HTTPStatus, r.DurationMS, nullableI64(r.TTFTMS), nullableF64(r.TPS), r.TPSQuality, nullableI64(r.Usage.InputTokens), nullableI64(r.Usage.OutputTokens), nullableI64(r.Usage.ReasoningTokens), r.Usage.Quality, nullableI64(r.CostNano), r.FallbackCount, string(attempts), truncateUTF8(r.FinalError, 8192), reasoningJSON, nullableI64(r.Usage.CachedInputTokens), nullableI64(r.Usage.CacheWriteTokens), nullableI64(r.Usage.AudioInputTokens), nullableI64(r.Usage.AudioDurationMS), marshalUsageDetail(r.Usage), r.ID)
	if err != nil {
		return err
	}
	if tx != nil {
		if r.Telemetry != nil {
			if err := r.Telemetry.save(ctx, tx, r.ID); err != nil {
				return err
			}
		}
		if err := writeProbeEvidence(ctx, tx, r, evidence); err != nil {
			return err
		}
		// Only the binary that processed this completion's evidence may
		// clear its rollback marker. An earlier marker must survive.
		if checkGap {
			if _, err := tx.ExecContext(ctx, `DELETE FROM health_probe_gap WHERE request_id=?`, r.ID); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	if r.SaveContent {
		prompt := truncateUTF8(string(r.PromptJSON), contentLogLimit)
		response := truncateUTF8(r.ResponseText, contentLogLimit)
		_, err = s.db.ExecContext(ctx, `INSERT OR REPLACE INTO request_contents(request_id,prompt_json,response_text,expires_at,truncated) VALUES(?,?,?,?,?)`, r.ID, prompt, response, nullableTimeMS(r.ContentExpiresAt), boolInt(len(r.PromptJSON) > contentLogLimit || len(r.ResponseText) > contentLogLimit))
	}
	return err
}
func nullableID(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}
func nullableI64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}
func nullableF64(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}
func nullableTimeMS(v *time.Time) any {
	if v == nil {
		return nil
	}
	return v.UTC().UnixMilli()
}

type LogFilter struct {
	From, To                             *time.Time
	EndExclusive, DistinctNames          bool
	KeyID, GroupID, RouteID, ProviderID  *int64
	Success, Fallback                    *bool
	HTTPStatus                           *int
	Query, Source, Endpoint, Model       string
	KeyName, RouteAlias, ProviderName    string
	Outcome, CostType, Effort            string
	Delivery, StreamOutcome, FailureKind string
	Limit, Offset                        int
}

func (s *Store) ListRequestLogs(ctx context.Context, f LogFilter) (map[string]any, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	f.Offset = max(f.Offset, 0)
	var page map[string]any
	err := s.withRequestSnapshot(ctx, func(db requestSnapshot) error {
		var err error
		page, err = db.listRequestLogs(ctx, f)
		return err
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

func (db requestSnapshot) listRequestLogs(ctx context.Context, f LogFilter) (map[string]any, error) {
	selection, err := db.selectLogPage(ctx, f)
	if err != nil {
		return nil, err
	}
	return db.readLogPage(ctx, selection)
}

func (db requestSnapshot) readLogPage(ctx context.Context, page logPage) (map[string]any, error) {
	query := `SELECT l.id,l.downstream_key_name,l.client_model,l.source,l.actual_route_alias,l.provider_name,l.success,l.http_status,l.started_at,l.duration_ms,l.ttft_ms,l.tps,l.tps_quality,l.input_tokens,l.output_tokens,l.usage_quality,l.cost_nano,l.fallback_count,l.attempts_json,l.final_error,c.prompt_json,c.response_text,l.reasoning_tokens,l.reasoning_json,t.endpoint,t.delivery_mode,t.stream_outcome,t.first_event_ms,t.first_visible_text_ms,l.cached_input_tokens,l.cache_write_tokens,l.audio_input_tokens,l.audio_duration_ms,l.usage_json` +
		logsWithTelemetry + ` LEFT JOIN request_contents c ON c.request_id=l.id` + page.clause
	rows, err := db.QueryContext(ctx, query, page.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, keyName, model, source, route, provider, tpsQ, usageQ, attempts, finalErr string
		var success int
		var status int
		var fallbackCount int
		var started, duration int64
		var ttft, inTok, outTok, cost, reasoningTokens, cachedTokens, cacheWriteTokens, audioInputTokens, audioDurationMS sql.NullInt64
		var tps sql.NullFloat64
		var prompt, response, reasoning, usageDetail sql.NullString
		var endpoint, deliveryMode, outcome sql.NullString
		var firstEvent, firstVisibleText sql.NullInt64
		if err := rows.Scan(&id, &keyName, &model, &source, &route, &provider, &success, &status, &started, &duration, &ttft, &tps, &tpsQ, &inTok, &outTok, &usageQ, &cost, &fallbackCount, &attempts, &finalErr, &prompt, &response, &reasoningTokens, &reasoning, &endpoint, &deliveryMode, &outcome, &firstEvent, &firstVisibleText, &cachedTokens, &cacheWriteTokens, &audioInputTokens, &audioDurationMS, &usageDetail); err != nil {
			return nil, err
		}
		var attemptsVal any
		_ = json.Unmarshal([]byte(attempts), &attemptsVal)
		item := map[string]any{"id": id, "key_name": keyName, "model": model, "source": source, "route": route, "provider": provider, "success": success != 0, "http_status": status, "started_at": timeFromMS(started), "duration_ms": duration, "fallback_count": fallbackCount, "tps_quality": tpsQ, "usage_quality": usageQ, "attempts": attemptsVal, "final_error": finalErr}
		if success == 0 && finalErr == "" {
			item["state"] = db.unfinishedRequestState(id)
		}
		var reasoningVal any
		if reasoning.Valid && json.Unmarshal([]byte(reasoning.String), &reasoningVal) != nil {
			// Usage groups unreadable audits under "unspecified". Keep the
			// record accessible without returning a partially decoded audit.
			reasoningVal = nil
		}
		item["reasoning"] = reasoningVal
		if reasoningTokens.Valid {
			item["reasoning_tokens"] = reasoningTokens.Int64
		}
		var diagnosticAttempts []AttemptLog
		if json.Unmarshal([]byte(attempts), &diagnosticAttempts) == nil {
			if diagnostic := requestDiagnostics(diagnosticAttempts); diagnostic != nil {
				item["diagnostics"] = diagnostic
			}
		}
		if ttft.Valid {
			item["ttft_ms"] = ttft.Int64
		}
		if tps.Valid {
			item["tps"] = tps.Float64
		}
		if inTok.Valid {
			item["input_tokens"] = inTok.Int64
		}
		if outTok.Valid {
			item["output_tokens"] = outTok.Int64
		}
		if cost.Valid {
			item["cost_nano"] = cost.Int64
		}
		if cachedTokens.Valid {
			item["cached_input_tokens"] = cachedTokens.Int64
		}
		if cacheWriteTokens.Valid {
			item["cache_write_tokens"] = cacheWriteTokens.Int64
		}
		if audioInputTokens.Valid {
			item["audio_input_tokens"] = audioInputTokens.Int64
		}
		if audioDurationMS.Valid {
			item["audio_duration_seconds"] = float64(audioDurationMS.Int64) / 1000
		}
		if usageDetail.Valid {
			var detail storedUsageDetail
			if json.Unmarshal([]byte(usageDetail.String), &detail) == nil {
				if detail.ServiceTier != "" {
					item["service_tier"] = detail.ServiceTier
				}
				if len(detail.Usage) > 0 {
					item["usage_raw"] = detail.Usage
				}
			}
		}
		if prompt.Valid {
			item["prompt"] = prompt.String
		}
		if response.Valid {
			item["response"] = response.String
		}
		projectStoredStreamMetrics(item, diagnosticAttempts)
		item["endpoint"] = "unknown"
		if endpoint.String != "" {
			item["endpoint"] = endpoint.String
		}
		if deliveryMode.String != "" {
			item["delivery_mode"] = deliveryMode.String
		}
		if outcome.String != "" {
			item["stream_outcome"] = outcome.String
		}
		if firstEvent.Valid {
			item["first_event_ms"] = firstEvent.Int64
		}
		if firstVisibleText.Valid {
			item["first_visible_text_ms"] = firstVisibleText.Int64
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{"items": items, "total": page.total}, nil
}

func (s *Store) retentionDate(at time.Time, days int) time.Time {
	return at.In(s.shanghai).AddDate(0, 0, days)
}

func (s *Store) CleanupRetention(ctx context.Context) (map[string]int64, error) {
	return s.cleanupRetentionAt(ctx, time.Now())
}

// Use one instant for content, metadata, sessions and the cleanup marker.
func (s *Store) cleanupRetentionAt(ctx context.Context, at time.Time) (map[string]int64, error) {
	retention := map[string]int{"metadata_days": 365}
	_ = s.GetSetting(ctx, "retention", &retention)
	metadataDays := retention["metadata_days"]
	if metadataDays < 1 || metadataDays > 3650 {
		metadataDays = 365
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := at.UnixMilli()
	res1, err := tx.ExecContext(ctx, `DELETE FROM request_contents WHERE expires_at IS NOT NULL AND expires_at<=?`, now)
	if err != nil {
		return nil, err
	}
	cutoff := s.retentionDate(at, -metadataDays).UnixMilli()
	res2, err := tx.ExecContext(ctx, `DELETE FROM request_logs WHERE started_at<?`, cutoff)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM admin_sessions WHERE expires_at<=?`, now); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO maintenance_state(key,value,updated_at) VALUES('last_cleanup',?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, at.UTC().Format(time.RFC3339), now); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	a, _ := res1.RowsAffected()
	b, _ := res2.RowsAffected()
	return map[string]int64{"contents_deleted": a, "logs_deleted": b}, nil
}

func (s *Store) LastMaintenance(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM maintenance_state WHERE key=?`, key).Scan(&v)
	return v, err
}
func (s *Store) SetMaintenance(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO maintenance_state(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, key, value, nowMS())
	return err
}

func (s *Store) MustHaveAdmin(ctx context.Context) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM admin WHERE id=1`).Scan(&n); err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("administrator is not initialized; run gateway init")
	}
	return nil
}
