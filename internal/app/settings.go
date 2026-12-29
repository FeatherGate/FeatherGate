package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
)

// timeoutSettings contains effective values, never rollback-only legacy limits.
type timeoutSettings struct {
	Connect       int `json:"connect"`
	FailoverAfter int `json:"failover_after"`
	MaxDuration   int `json:"max_duration"`
	StreamIdle    int `json:"stream_idle"`
	RequestBody   int `json:"request_body"`
}

const defaultStreamIdleTimeoutSeconds = 300

func (t *timeoutSettings) UnmarshalJSON(raw []byte) error {
	var values map[string]int
	if err := json.Unmarshal(raw, &values); err != nil {
		return err
	}
	*t = resolveTimeouts(values)
	return nil
}

func resolveTimeouts(values map[string]int) timeoutSettings {
	values = effectiveTimeoutSettings(values)
	return timeoutSettings{Connect: values["connect"], FailoverAfter: values["failover_after"], MaxDuration: values["max_duration"], StreamIdle: values["stream_idle"], RequestBody: values["request_body"]}
}

func (s *Store) runtimeTimeouts() timeoutSettings {
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	return s.timeouts
}

// Load the actual row inside the writer's transaction, before taking the
// snapshot lock. Hold the lock through commit and publication so a later
// writer cannot publish first and a failed commit leaves the old values live.
func (s *Store) commitSettings(ctx context.Context, tx *sql.Tx, refresh bool) error {
	if !refresh {
		return tx.Commit()
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key='timeouts'`).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var next timeoutSettings
	if err := json.Unmarshal(raw, &next); err != nil {
		// Preserve the request-time defaults for missing or malformed legacy rows.
		next = resolveTimeouts(nil)
	}
	var stored []byte
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE((SELECT value_json FROM settings WHERE key=?), '0')", memorySettingKey).Scan(&stored); err != nil {
		return err
	}
	var limit memorySetting
	if json.Unmarshal(stored, &limit) != nil || limit.validate() != nil {
		return invalidConfig("invalid stored memory_limit_mib")
	}
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if err := tx.Commit(); err != nil {
		return err
	}
	s.timeouts = next
	if s.limitMiB != limit.value {
		s.limitMiB = limit.value
		for controller := range s.controllers {
			controller.SetLimit(limit.value)
		}
	}
	return nil
}

// Project the five effective values without writing defaults or changing the
// configuration revision. Legacy total limits do not set a request deadline.
func effectiveTimeoutSettings(values map[string]int) map[string]int {
	out := map[string]int{"connect": 10, "failover_after": 120, "max_duration": 0, "stream_idle": defaultStreamIdleTimeoutSeconds, "request_body": defaultRequestBodyTimeoutSeconds}
	for _, key := range []string{"connect", "stream_idle", "request_body"} {
		if value := values[key]; value >= 1 && value <= 3600 {
			out[key] = value
		}
	}
	failover, exists := values["failover_after"]
	if !exists {
		failover = values["first_token"]
	}
	if failover >= 1 && failover <= 3600 {
		out["failover_after"] = failover
	}
	if value := values["max_duration"]; value >= 0 && value <= 86400 {
		out["max_duration"] = value
	}
	return out
}

func validateTimeouts(values map[string]int) error {
	if values == nil {
		return errors.New("timeouts are required")
	}
	return validateTimeoutFields(values)
}

// Resolve omitted newer timeout fields through the same transaction as writes.
// Older clients and exports preserve the current value, including concurrent saves.
// Returns the document to store; the caller's map is left untouched because it may
// belong to a request or import document that is reused afterwards.
func normalizeStoredTimeouts(ctx context.Context, db configDB, input map[string]int) (map[string]int, error) {
	if input == nil {
		return nil, nil
	}
	if err := validateTimeoutFields(input); err != nil {
		return nil, invalidConfig(err.Error())
	}
	values := make(map[string]int, len(input))
	for key, value := range input {
		values[key] = value
	}
	current := map[string]int{}
	var raw string
	err := db.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key='timeouts'`).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil {
		if err = json.Unmarshal([]byte(raw), &current); err != nil {
			return nil, err
		}
	}
	// Rollback keys belong to the destination database. An import or old client
	// cannot revive obsolete hard limits or overwrite its rollback configuration.
	legacyTotal, exists := current["total"]
	if !exists {
		legacyTotal = 180
	}
	legacyStreamTotal, exists := current["stream_total"]
	if !exists {
		legacyStreamTotal = 1800
	}
	current = effectiveTimeoutSettings(current)
	if _, exists := values["failover_after"]; !exists {
		if legacy, exists := values["first_token"]; exists {
			values["failover_after"] = legacy
		}
	}
	for _, key := range []string{"connect", "failover_after", "max_duration", "request_body", "stream_idle"} {
		if _, exists := values[key]; !exists {
			values[key] = current[key]
		}
	}
	stored := effectiveTimeoutSettings(values)
	stored["first_token"] = stored["failover_after"]
	stored["total"], stored["stream_total"] = legacyTotal, legacyStreamTotal
	return stored, nil
}

func validateTimeoutFields(values map[string]int) error {
	for _, spec := range []struct {
		key      string
		min, max int
	}{{"connect", 1, 3600}, {"failover_after", 1, 3600}, {"max_duration", 0, 86400}, {"request_body", 1, 3600}, {"stream_idle", 1, 3600}} {
		if value, exists := values[spec.key]; exists && (value < spec.min || value > spec.max) {
			return errors.New(spec.key + " timeout is outside the allowed range")
		}
	}
	if _, modern := values["failover_after"]; !modern {
		if value, exists := values["first_token"]; exists && (value < 1 || value > 3600) {
			return errors.New("first_token timeout is outside the allowed range")
		}
	}
	return nil
}

func validateRetention(values map[string]int) error {
	if days := values["metadata_days"]; days < 1 || days > 3650 {
		return errors.New("metadata_days must be 1..3650")
	}
	return nil
}

// Omitted sections are allowed in partial configuration imports. When present,
// they obey precisely the same validation as the normal settings endpoint.
func validateSettings(d settingsDocument, partial bool) error {
	if err := d.MemoryLimit.validate(); err != nil {
		return err
	}
	if !partial || d.Timeouts != nil {
		if err := validateTimeouts(d.Timeouts); err != nil {
			return err
		}
	}
	if !partial || d.Retention != nil {
		if err := validateRetention(d.Retention); err != nil {
			return err
		}
	}
	return nil
}

const upsertSettingSQL = `INSERT INTO settings(key,value_json,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json,updated_at=excluded.updated_at`

func putConfigSettings(ctx context.Context, db configDB, d settingsDocument) error {
	if d.MemoryLimit.set {
		if err := d.MemoryLimit.validate(); err != nil {
			return invalidConfig(err.Error())
		}
		raw, err := d.MemoryLimit.MarshalJSON()
		if err != nil {
			return err
		}
		if _, err = db.ExecContext(ctx, upsertSettingSQL, memorySettingKey, string(raw), nowMS()); err != nil {
			return err
		}
	}
	for _, setting := range []struct {
		key   string
		value map[string]int
	}{{"timeouts", d.Timeouts}, {"retention", d.Retention}} {
		if setting.value == nil {
			continue
		}
		raw, err := json.Marshal(setting.value)
		if err != nil {
			return err
		}
		if _, err = db.ExecContext(ctx, upsertSettingSQL, setting.key, string(raw), nowMS()); err != nil {
			return err
		}
	}
	return nil
}

// Only max_duration has a documented legacy null value (unlimited).
type settingValues map[string]int

func (v *settingValues) UnmarshalJSON(raw []byte) error {
	var input map[string]*int
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	values := make(settingValues, len(input))
	for name, value := range input {
		if value == nil {
			if name == "max_duration" {
				values[name] = 0
				continue
			}
			return errors.New("setting must be an integer")
		}
		values[name] = *value
	}
	*v = values
	return nil
}

func readSettingsDocument(ctx context.Context, db configDB, allowPrivate bool) (settingsDocument, error) {
	return readSettingsSnapshot(ctx, db, allowPrivate, nil)
}

func readGatewaySettings(ctx context.Context, db configDB, allowPrivate bool) (gatewaySettings, error) {
	var d gatewaySettings
	var err error
	d.settingsDocument, err = readSettingsSnapshot(ctx, db, allowPrivate, &d.HealthProbes)
	return d, err
}

// Read all persisted sections from one SQLite snapshot. The server holds
// settingsMu while sampling and applying the runtime-only upstream policy.
func readSettingsSnapshot(ctx context.Context, db configDB, allowPrivate bool, probes *healthProbeSettings) (settingsDocument, error) {
	d := settingsDocument{AllowPrivateUpstreams: allowPrivate}
	var timeouts, retention, memory []byte
	var policy sql.NullString
	// Older databases may lack the timeout row until their first settings save.
	if err := db.QueryRowContext(ctx, `SELECT coalesce(t.value_json,'{}'), r.value_json, coalesce((SELECT value_json FROM settings WHERE key='memory_limit_mib'),'0'),
		(SELECT value_json FROM settings WHERE key=?)
		FROM settings r LEFT JOIN settings t ON t.key='timeouts' WHERE r.key='retention'`, healthProbeSettingKey).Scan(&timeouts, &retention, &memory, &policy); err != nil {
		return d, err
	}
	if probes != nil {
		var err error
		if *probes, err = storedHealthProbeSettings(policy); err != nil {
			return d, err
		}
	}
	if json.Unmarshal(memory, &d.MemoryLimit) != nil || d.MemoryLimit.validate() != nil {
		return d, invalidConfig("invalid stored memory_limit_mib")
	}
	if err := json.Unmarshal(timeouts, &d.Timeouts); err != nil {
		return d, err
	}
	d.Timeouts = effectiveTimeoutSettings(d.Timeouts)
	if err := json.Unmarshal(retention, &d.Retention); err != nil {
		return d, err
	}
	return d, nil
}

func (s *Store) patchSettings(ctx context.Context, patch settingsPatch, allowPrivate bool) (gatewaySettings, error) {
	var current gatewaySettings
	d := settingsDocument{MemoryLimit: patch.MemoryLimit, Timeouts: patch.Timeouts, Retention: patch.Retention}
	probes := patch.HealthProbes.settings
	if probes != nil && patch.Revision == "" {
		return current, invalidConfig("revision is required for health_probes")
	}
	if d.Timeouts == nil && d.Retention == nil && !d.MemoryLimit.set && patch.AllowPrivateUpstreams == nil && probes == nil {
		return current, invalidConfig("at least one setting is required")
	}
	if err := validateSettings(d, true); err != nil {
		return current, invalidConfig(err.Error())
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return current, err
	}
	defer tx.Rollback()
	current, err = readGatewaySettings(ctx, tx, allowPrivate)
	if err != nil {
		return current, err
	}
	if err := patch.Revision.check(configToken(current)); err != nil {
		return current, err
	}
	if d.Timeouts != nil {
		hasEffective := false
		for key := range d.Timeouts {
			if key == "total" || key == "stream_total" {
				continue
			}
			if _, ok := current.Timeouts[key]; !ok && key != "first_token" {
				return current, invalidConfig("unknown timeout field")
			}
			hasEffective = true
		}
		if !hasEffective {
			return current, invalidConfig("at least one effective timeout is required")
		}
		if d.Timeouts, err = normalizeStoredTimeouts(ctx, tx, d.Timeouts); err != nil {
			return current, err
		}
		current.Timeouts = effectiveTimeoutSettings(d.Timeouts)
	}
	if d.Retention != nil {
		if current.Retention == nil {
			current.Retention = make(map[string]int)
		}
		maps.Copy(current.Retention, d.Retention)
		d.Retention = current.Retention
	}
	if d.MemoryLimit.set {
		current.MemoryLimit = d.MemoryLimit
	}
	if patch.AllowPrivateUpstreams != nil {
		current.AllowPrivateUpstreams = *patch.AllowPrivateUpstreams
	}
	if err = putConfigSettings(ctx, tx, d); err != nil {
		return current, err
	}
	if probes != nil {
		raw, err := json.Marshal(probes)
		if err != nil {
			return current, err
		}
		if _, err = tx.ExecContext(ctx, upsertSettingSQL, healthProbeSettingKey, string(raw), nowMS()); err != nil {
			return current, err
		}
		current.HealthProbes = *probes
	}
	return current, s.commitSettings(ctx, tx, d.Timeouts != nil || d.MemoryLimit.set)
}
