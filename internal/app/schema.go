package app

const supportedSchemaVersion = 11

// Existing databases can have a fixed username constraint. Migration v11
// handles either layout and preserves the original administrator.
const schemaV1 = `
CREATE TABLE IF NOT EXISTS schema_migrations (
  version INTEGER PRIMARY KEY,
  applied_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS settings (
  key TEXT PRIMARY KEY,
  value_json TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS admin (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  username TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  session_epoch INTEGER NOT NULL DEFAULT 1,
  must_change_password INTEGER NOT NULL DEFAULT 1,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS admin_sessions (
  token_hash TEXT PRIMARY KEY,
  csrf_hash TEXT NOT NULL,
  session_epoch INTEGER NOT NULL,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL,
  remote_ip TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_admin_sessions_expires ON admin_sessions(expires_at);

CREATE TABLE IF NOT EXISTS providers (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL UNIQUE,
  protocol TEXT NOT NULL CHECK (protocol IN ('openai','anthropic','gemini')),
  base_url TEXT NOT NULL,
  api_key TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  auto_sync INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'ready' CHECK (status IN ('ready','pending_config','disabled')),
  last_sync_at INTEGER,
  next_sync_at INTEGER,
  last_sync_error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS provider_models (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  provider_id INTEGER NOT NULL REFERENCES providers(id) ON DELETE CASCADE,
  upstream_model TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT 'discovered' CHECK (source IN ('discovered','manual')),
  managed_by_sync INTEGER NOT NULL DEFAULT 1,
  metadata_json TEXT NOT NULL DEFAULT '{}',
  missing_streak INTEGER NOT NULL DEFAULT 0,
  first_seen_at INTEGER NOT NULL,
  last_seen_at INTEGER,
  UNIQUE(provider_id, upstream_model)
);
CREATE INDEX IF NOT EXISTS idx_provider_models_missing ON provider_models(provider_id, missing_streak);

CREATE TABLE IF NOT EXISTS routes (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  provider_model_id INTEGER NOT NULL UNIQUE REFERENCES provider_models(id) ON DELETE CASCADE,
  route_alias TEXT NOT NULL UNIQUE,
  enabled INTEGER NOT NULL DEFAULT 1,
  available INTEGER NOT NULL DEFAULT 1,
  public_visible INTEGER NOT NULL DEFAULT 0,
  cost_type TEXT NOT NULL DEFAULT 'unknown' CHECK (cost_type IN ('free','paid','unknown')),
  input_price_nano INTEGER,
  output_price_nano INTEGER,
  cap_chat TEXT NOT NULL DEFAULT 'unknown' CHECK (cap_chat IN ('supported','unsupported','unknown')),
  cap_stream TEXT NOT NULL DEFAULT 'unknown' CHECK (cap_stream IN ('supported','unsupported','unknown')),
  cap_tools TEXT NOT NULL DEFAULT 'unknown' CHECK (cap_tools IN ('supported','unsupported','unknown')),
  cap_reasoning TEXT NOT NULL DEFAULT 'unknown' CHECK (cap_reasoning IN ('supported','unsupported','unknown')),
  connect_timeout_sec INTEGER,
  first_token_timeout_sec INTEGER,
  total_timeout_sec INTEGER,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  CHECK (input_price_nano IS NULL OR input_price_nano >= 0),
  CHECK (output_price_nano IS NULL OR output_price_nano >= 0)
);

CREATE TABLE IF NOT EXISTS model_groups (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL UNIQUE,
  enabled INTEGER NOT NULL DEFAULT 1,
  public_visible INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS model_group_routes (
  group_id INTEGER NOT NULL REFERENCES model_groups(id) ON DELETE CASCADE,
  route_id INTEGER NOT NULL REFERENCES routes(id) ON DELETE CASCADE,
  position INTEGER NOT NULL,
  PRIMARY KEY(group_id, route_id),
  UNIQUE(group_id, position)
);

CREATE TABLE IF NOT EXISTS downstream_keys (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL UNIQUE,
  token_hash TEXT NOT NULL UNIQUE,
  display_prefix TEXT NOT NULL,
  last4 TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  permission_mode TEXT NOT NULL DEFAULT 'all' CHECK (permission_mode IN ('all','selected')),
  rpm_limit INTEGER,
  daily_limit INTEGER,
  save_content INTEGER NOT NULL DEFAULT 0,
  content_retention_days INTEGER,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  CHECK (rpm_limit IS NULL OR rpm_limit > 0),
  CHECK (daily_limit IS NULL OR daily_limit > 0),
  CHECK (content_retention_days IS NULL OR content_retention_days > 0)
);

CREATE TABLE IF NOT EXISTS downstream_key_models (
  key_id INTEGER NOT NULL REFERENCES downstream_keys(id) ON DELETE CASCADE,
  model_id TEXT NOT NULL,
  PRIMARY KEY(key_id, model_id)
);

CREATE TABLE IF NOT EXISTS request_logs (
  id TEXT PRIMARY KEY,
  downstream_key_id INTEGER REFERENCES downstream_keys(id) ON DELETE SET NULL,
  downstream_key_name TEXT NOT NULL,
  client_model TEXT NOT NULL,
  model_group_id INTEGER REFERENCES model_groups(id) ON DELETE SET NULL,
  actual_route_id INTEGER REFERENCES routes(id) ON DELETE SET NULL,
  actual_route_alias TEXT NOT NULL DEFAULT '',
  provider_id INTEGER REFERENCES providers(id) ON DELETE SET NULL,
  provider_name TEXT NOT NULL DEFAULT '',
  success INTEGER NOT NULL,
  http_status INTEGER NOT NULL,
  started_at INTEGER NOT NULL,
  duration_ms INTEGER NOT NULL,
  ttft_ms INTEGER,
  tps REAL,
  tps_quality TEXT NOT NULL DEFAULT 'unknown',
  input_tokens INTEGER,
  output_tokens INTEGER,
  reasoning_tokens INTEGER,
  usage_quality TEXT NOT NULL DEFAULT 'unknown',
  cost_nano INTEGER,
  fallback_count INTEGER NOT NULL DEFAULT 0,
  attempts_json TEXT NOT NULL DEFAULT '[]',
  final_error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_request_logs_key_time ON request_logs(downstream_key_id, started_at);
CREATE INDEX IF NOT EXISTS idx_request_logs_time_success ON request_logs(started_at, success);
CREATE INDEX IF NOT EXISTS idx_request_logs_group_time ON request_logs(model_group_id, started_at);
CREATE INDEX IF NOT EXISTS idx_request_logs_route_time ON request_logs(actual_route_id, started_at);

CREATE TABLE IF NOT EXISTS request_contents (
  request_id TEXT PRIMARY KEY REFERENCES request_logs(id) ON DELETE CASCADE,
  prompt_json TEXT NOT NULL,
  response_text TEXT NOT NULL,
  expires_at INTEGER,
  truncated INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_request_contents_expires ON request_contents(expires_at);

CREATE TABLE IF NOT EXISTS model_sync_runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  provider_id INTEGER REFERENCES providers(id) ON DELETE SET NULL,
  trigger TEXT NOT NULL,
  status TEXT NOT NULL,
  authoritative INTEGER NOT NULL DEFAULT 0,
  http_status INTEGER NOT NULL DEFAULT 0,
  safe_error TEXT NOT NULL DEFAULT '',
  model_count INTEGER NOT NULL DEFAULT 0,
  started_at INTEGER NOT NULL,
  finished_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS maintenance_state (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);

INSERT OR IGNORE INTO settings(key,value_json,updated_at) VALUES
 ('timeouts','{"connect":10,"failover_after":120,"max_duration":0,"stream_idle":300,"request_body":300,"first_token":120,"total":180,"stream_total":1800}',unixepoch()*1000),
 ('retention','{"metadata_days":365,"max_error_bytes":8192,"max_content_bytes":1048576}',unixepoch()*1000);
`

// schemaV2 deliberately adds nullable columns. NULL means that the upstream
// did not publish a value (provider_models), or that a route inherits the
// provider-model value (routes). An encoded empty JSON array is therefore
// distinct from NULL and means that reasoning efforts are explicitly
// unsupported.
const schemaV2 = `
ALTER TABLE provider_models ADD COLUMN context_window_tokens INTEGER CHECK (context_window_tokens IS NULL OR (context_window_tokens > 0 AND context_window_tokens <= 100000000));
ALTER TABLE provider_models ADD COLUMN max_output_tokens INTEGER CHECK (max_output_tokens IS NULL OR (max_output_tokens > 0 AND max_output_tokens <= 100000000));
ALTER TABLE provider_models ADD COLUMN reasoning_efforts_json TEXT;
ALTER TABLE provider_models ADD COLUMN cap_chat TEXT NOT NULL DEFAULT 'unknown' CHECK (cap_chat IN ('supported','unsupported','unknown'));
ALTER TABLE provider_models ADD COLUMN cap_stream TEXT NOT NULL DEFAULT 'unknown' CHECK (cap_stream IN ('supported','unsupported','unknown'));
ALTER TABLE provider_models ADD COLUMN cap_tools TEXT NOT NULL DEFAULT 'unknown' CHECK (cap_tools IN ('supported','unsupported','unknown'));
ALTER TABLE provider_models ADD COLUMN cap_reasoning TEXT NOT NULL DEFAULT 'unknown' CHECK (cap_reasoning IN ('supported','unsupported','unknown'));

ALTER TABLE routes ADD COLUMN context_window_tokens INTEGER CHECK (context_window_tokens IS NULL OR (context_window_tokens > 0 AND context_window_tokens <= 100000000));
ALTER TABLE routes ADD COLUMN max_output_tokens INTEGER CHECK (max_output_tokens IS NULL OR (max_output_tokens > 0 AND max_output_tokens <= 100000000));
ALTER TABLE routes ADD COLUMN reasoning_efforts_json TEXT;
ALTER TABLE routes ADD COLUMN reasoning_effort_map_json TEXT;
`

// schemaV3 adds modality-aware provider defaults and nullable route overrides.
// Existing route capability values are copied into the override columns so the
// migration cannot silently change routing. Newly-created routes may leave an
// override NULL and follow later provider discovery updates automatically.
const schemaV3 = `
ALTER TABLE provider_models ADD COLUMN reasoning_effort_map_json TEXT;
ALTER TABLE provider_models ADD COLUMN cap_input_text TEXT NOT NULL DEFAULT 'unknown' CHECK (cap_input_text IN ('supported','unsupported','unknown'));
ALTER TABLE provider_models ADD COLUMN cap_input_audio TEXT NOT NULL DEFAULT 'unknown' CHECK (cap_input_audio IN ('supported','unsupported','unknown'));
ALTER TABLE provider_models ADD COLUMN cap_output_text TEXT NOT NULL DEFAULT 'unknown' CHECK (cap_output_text IN ('supported','unsupported','unknown'));

ALTER TABLE routes ADD COLUMN cap_chat_override TEXT CHECK (cap_chat_override IS NULL OR cap_chat_override IN ('supported','unsupported','unknown'));
ALTER TABLE routes ADD COLUMN cap_stream_override TEXT CHECK (cap_stream_override IS NULL OR cap_stream_override IN ('supported','unsupported','unknown'));
ALTER TABLE routes ADD COLUMN cap_tools_override TEXT CHECK (cap_tools_override IS NULL OR cap_tools_override IN ('supported','unsupported','unknown'));
ALTER TABLE routes ADD COLUMN cap_reasoning_override TEXT CHECK (cap_reasoning_override IS NULL OR cap_reasoning_override IN ('supported','unsupported','unknown'));
ALTER TABLE routes ADD COLUMN cap_input_text_override TEXT CHECK (cap_input_text_override IS NULL OR cap_input_text_override IN ('supported','unsupported','unknown'));
ALTER TABLE routes ADD COLUMN cap_input_audio_override TEXT CHECK (cap_input_audio_override IS NULL OR cap_input_audio_override IN ('supported','unsupported','unknown'));
ALTER TABLE routes ADD COLUMN cap_output_text_override TEXT CHECK (cap_output_text_override IS NULL OR cap_output_text_override IN ('supported','unsupported','unknown'));

UPDATE routes SET
  cap_chat_override=cap_chat,
  cap_stream_override=cap_stream,
  cap_tools_override=cap_tools,
  cap_reasoning_override=cap_reasoning;
`

// schemaV5 adds image input as an independently inherited capability. Existing
// routes intentionally keep a NULL override so they follow provider discovery;
// there was no image capability in earlier schemas that could represent a
// deliberate manual choice.
const schemaV5 = `
ALTER TABLE provider_models ADD COLUMN cap_input_image TEXT NOT NULL DEFAULT 'unknown' CHECK (cap_input_image IN ('supported','unsupported','unknown'));
ALTER TABLE routes ADD COLUMN cap_input_image_override TEXT CHECK (cap_input_image_override IS NULL OR cap_input_image_override IN ('supported','unsupported','unknown'));
`

// schemaV6 records whether a request came through the public API or the admin
// Playground. Existing rows are public API calls; the default also keeps older
// inserts and maintenance tools backward-compatible.
const schemaV6 = `
ALTER TABLE request_logs ADD COLUMN source TEXT NOT NULL DEFAULT 'api' CHECK (source IN ('api','playground'));
CREATE INDEX IF NOT EXISTS idx_request_logs_source_time ON request_logs(source, started_at);
`

// schemaV7 records image output separately from image input. A NULL route
// override inherits discovery, including for routes created by older versions.
const schemaV7 = `
ALTER TABLE provider_models ADD COLUMN cap_output_image TEXT NOT NULL DEFAULT 'unknown' CHECK (cap_output_image IN ('supported','unsupported','unknown'));
ALTER TABLE routes ADD COLUMN cap_output_image_override TEXT CHECK (cap_output_image_override IS NULL OR cap_output_image_override IN ('supported','unsupported','unknown'));
`

// An empty model owner preserves the existing unfiltered catalog behavior.
const schemaV8 = `
ALTER TABLE providers ADD COLUMN model_owner TEXT NOT NULL DEFAULT '';
`

// Version 9 is reserved for the portable admin identity migration and must not
// be reused. This feature upgrades schema v8 directly to v10.
// NULL key policies retain the historical follow-client behavior. NULL request
// audits distinguish historical records from newly captured reasoning metadata.
const schemaV10 = `
ALTER TABLE downstream_keys ADD COLUMN reasoning_policy_json TEXT;
ALTER TABLE request_logs ADD COLUMN reasoning_json TEXT;
`

// v10 databases may have a fixed username (from v8) or a configurable one
// (from v9). Rebuild only admin, retaining the account and its session epoch.
// The new version keeps fixed-login binaries from opening upgraded databases.
const schemaV11 = `
CREATE TABLE admin_v11 (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  username TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  session_epoch INTEGER NOT NULL DEFAULT 1,
  must_change_password INTEGER NOT NULL DEFAULT 1,
  updated_at INTEGER NOT NULL
);
INSERT INTO admin_v11(id,username,password_hash,session_epoch,must_change_password,updated_at)
  SELECT id,username,password_hash,session_epoch,must_change_password,updated_at FROM admin;
DROP TABLE admin;
ALTER TABLE admin_v11 RENAME TO admin;
`
