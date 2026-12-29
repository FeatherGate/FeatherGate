package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

const healthProbeSettingKey = "health_probes"

type healthProbeSettings struct {
	CatalogEnabled bool `json:"catalog_enabled"`
	TextEnabled    bool `json:"text_enabled"`
	DailyLimit     int  `json:"daily_limit"`
	IncidentLimit  int  `json:"incident_limit"`
}

// Only omission preserves a policy. Require each exact field once, including
// explicit false values, so a partial form cannot silently enable paid calls.
type healthProbePatch struct {
	settings *healthProbeSettings
}

func (p *healthProbePatch) UnmarshalJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') || p.settings != nil {
		return errors.New("expected one health_probes object")
	}
	var next healthProbeSettings
	fields := map[string]any{
		"catalog_enabled": &next.CatalogEnabled,
		"text_enabled":    &next.TextEnabled,
		"daily_limit":     &next.DailyLimit,
		"incident_limit":  &next.IncidentLimit,
	}
	for dec.More() {
		token, err := dec.Token()
		name, _ := token.(string)
		dst := fields[name]
		var value json.RawMessage
		if err != nil || dst == nil || dec.Decode(&value) != nil || string(value) == "null" || json.Unmarshal(value, dst) != nil {
			return errors.New("invalid health_probes field")
		}
		delete(fields, name)
	}
	if len(fields) != 0 || next.DailyLimit < 1 || next.DailyLimit > 1000 || next.IncidentLimit < 1 || next.IncidentLimit > 32 {
		return errors.New("incomplete or out-of-range health_probes")
	}
	p.settings = &next
	return nil
}

func storedHealthProbeSettings(raw sql.NullString) (healthProbeSettings, error) {
	if !raw.Valid {
		return healthProbeSettings{CatalogEnabled: true, DailyLimit: 30, IncidentLimit: 8}, nil
	}
	var policy healthProbePatch
	if err := json.Unmarshal([]byte(raw.String), &policy); err != nil {
		return healthProbeSettings{}, invalidConfig("invalid stored health_probes")
	}
	return *policy.settings, nil
}

// The scheduler can check the current policy in the same transaction as a
// quota reservation. A malformed stored policy must never authorize a call.
func readHealthProbeSettings(ctx context.Context, db configDB) (healthProbeSettings, error) {
	var raw sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT (SELECT value_json FROM settings WHERE key=?)`, healthProbeSettingKey).Scan(&raw); err != nil {
		return healthProbeSettings{}, err
	}
	return storedHealthProbeSettings(raw)
}
