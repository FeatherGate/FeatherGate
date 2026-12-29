package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
	_ "github.com/mattn/go-sqlite3"
)

type Store struct {
	db        *sql.DB
	authKey   *sql.Stmt
	logWriter requestLogWriter
	path      string
	shanghai  *time.Location

	// Serialize administrative read+snapshot and patch+snapshot across
	// handlers of this store, independently of the request hot path.
	settingsMu  sync.Mutex
	runtimeMu   sync.RWMutex
	limitMiB    int64
	controllers map[*admission.Manager]struct{}
	timeouts    timeoutSettings

	// inflight holds the IDs of reserved requests whose handler is still running in this
	// process. Only one gateway process owns the database (exclusive lock), so an unfinished
	// log row that is not in this set was interrupted by a restart.
	inflightMu sync.RWMutex
	inflight   map[string]struct{}
}

func OpenStore(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	dsn := fmt.Sprintf("file:%s?_busy_timeout=5000&_foreign_keys=on&_journal_mode=WAL&_synchronous=NORMAL&_secure_delete=on&_txlock=immediate", filepath.ToSlash(path))
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(30 * time.Minute)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{
		db: db, path: path, shanghai: loc,
		inflight:  make(map[string]struct{}),
		logWriter: requestLogWriter{busy: make(chan struct{}, 1)},
	}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	s.authKey, err = db.Prepare(authenticateKeySQL)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("prepare key lookup: %w", err)
	}
	_ = os.Chmod(path, 0o600)
	return s, nil
}

func (s *Store) Close() error { return errors.Join(s.authKey.Close(), s.db.Close()) }
func (s *Store) DB() *sql.DB  { return s.db }
func (s *Store) Path() string { return s.path }

func (s *Store) migrate() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, schemaV1); err != nil {
		return fmt.Errorf("schema v1: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version,applied_at) VALUES(1,?)`, nowMS()); err != nil {
		return err
	}
	var version int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&version); err != nil {
		return err
	}
	if version > supportedSchemaVersion {
		return fmt.Errorf("database schema version %d is newer than supported version %d", version, supportedSchemaVersion)
	}
	if version < 2 {
		if _, err := tx.ExecContext(ctx, schemaV2); err != nil {
			return fmt.Errorf("schema v2: %w", err)
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,metadata_json FROM provider_models`)
		if err != nil {
			return fmt.Errorf("schema v2 metadata scan: %w", err)
		}
		type modelMetadataBackfill struct {
			id       int64
			metadata normalizedModelMetadata
		}
		backfill := make([]modelMetadataBackfill, 0)
		for rows.Next() {
			var id int64
			var raw string
			if err = rows.Scan(&id, &raw); err != nil {
				rows.Close()
				return fmt.Errorf("schema v2 metadata scan: %w", err)
			}
			backfill = append(backfill, modelMetadataBackfill{id: id, metadata: normalizeModelMetadata(json.RawMessage(raw))})
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("schema v2 metadata scan: %w", err)
		}
		rows.Close()
		for _, item := range backfill {
			if _, err = tx.ExecContext(ctx, `UPDATE provider_models SET context_window_tokens=?,max_output_tokens=?,reasoning_efforts_json=? WHERE id=?`, nullInt64(item.metadata.contextWindow), nullInt64(item.metadata.maxOutput), marshalOptionalStringSlice(item.metadata.reasoningEfforts), item.id); err != nil {
				return fmt.Errorf("schema v2 metadata backfill: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(2,?)`, nowMS()); err != nil {
			return err
		}
		version = 2
	}
	if version < 3 {
		if _, err := tx.ExecContext(ctx, schemaV3); err != nil {
			return fmt.Errorf("schema v3: %w", err)
		}
		rows, err := tx.QueryContext(ctx, `SELECT pm.id,p.protocol,pm.metadata_json,pm.cap_chat,pm.cap_stream,pm.cap_tools,pm.cap_reasoning FROM provider_models pm JOIN providers p ON p.id=pm.provider_id`)
		if err != nil {
			return fmt.Errorf("schema v3 capability scan: %w", err)
		}
		type modelCapabilityBackfill struct {
			id           int64
			protocol     string
			metadata     json.RawMessage
			capabilities Capabilities
		}
		backfill := make([]modelCapabilityBackfill, 0)
		for rows.Next() {
			var item modelCapabilityBackfill
			var raw string
			if err = rows.Scan(&item.id, &item.protocol, &raw, &item.capabilities.Chat, &item.capabilities.Streaming, &item.capabilities.Tools, &item.capabilities.Reasoning); err != nil {
				rows.Close()
				return fmt.Errorf("schema v3 capability scan: %w", err)
			}
			item.metadata = json.RawMessage(raw)
			backfill = append(backfill, item)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("schema v3 capability scan: %w", err)
		}
		rows.Close()
		for _, item := range backfill {
			metadata := normalizeModelMetadata(item.metadata)
			capabilities := discoveredCapabilities(item.protocol, item.metadata, item.capabilities)
			if _, err = tx.ExecContext(ctx, `UPDATE provider_models SET reasoning_effort_map_json=?,cap_input_text=?,cap_input_audio=?,cap_output_text=? WHERE id=?`, marshalOptionalStringMap(metadata.reasoningEffortMap), capabilities.InputText, capabilities.InputAudio, capabilities.OutputText, item.id); err != nil {
				return fmt.Errorf("schema v3 capability backfill: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(3,?)`, nowMS()); err != nil {
			return err
		}
		version = 3
	}
	if version < 4 {
		var schemaV3AppliedAt int64
		if err := tx.QueryRowContext(ctx, `SELECT applied_at FROM schema_migrations WHERE version=3`).Scan(&schemaV3AppliedAt); err != nil {
			return fmt.Errorf("schema v4 read schema v3 timestamp: %w", err)
		}
		rows, err := tx.QueryContext(ctx, `SELECT pm.id,pm.upstream_model,p.protocol,p.base_url,pm.metadata_json,pm.cap_chat,pm.cap_stream,pm.cap_tools,pm.cap_reasoning,pm.cap_input_text,pm.cap_input_audio,pm.cap_output_text FROM provider_models pm JOIN providers p ON p.id=pm.provider_id`)
		if err != nil {
			return fmt.Errorf("schema v4 provider capability scan: %w", err)
		}
		type providerCapabilityBackfill struct {
			id           int64
			modelID      string
			provider     Provider
			metadata     json.RawMessage
			capabilities Capabilities
		}
		backfill := make([]providerCapabilityBackfill, 0)
		for rows.Next() {
			var item providerCapabilityBackfill
			var raw string
			if err = rows.Scan(
				&item.id, &item.modelID, &item.provider.Protocol, &item.provider.BaseURL, &raw,
				&item.capabilities.Chat, &item.capabilities.Streaming, &item.capabilities.Tools, &item.capabilities.Reasoning,
				&item.capabilities.InputText, &item.capabilities.InputAudio, &item.capabilities.OutputText,
			); err != nil {
				rows.Close()
				return fmt.Errorf("schema v4 provider capability scan: %w", err)
			}
			item.metadata = json.RawMessage(raw)
			backfill = append(backfill, item)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("schema v4 provider capability scan: %w", err)
		}
		rows.Close()
		for _, item := range backfill {
			capabilities := discoveredProviderCapabilities(item.provider, item.modelID, item.metadata, item.capabilities)
			if _, err = tx.ExecContext(ctx, `UPDATE provider_models SET cap_chat=?,cap_stream=?,cap_tools=?,cap_reasoning=?,cap_input_text=?,cap_input_audio=?,cap_output_text=? WHERE id=?`, capabilities.Chat, capabilities.Streaming, capabilities.Tools, capabilities.Reasoning, capabilities.InputText, capabilities.InputAudio, capabilities.OutputText, item.id); err != nil {
				return fmt.Errorf("schema v4 provider capability backfill: %w", err)
			}
			// Schema v3 copied the four legacy route capability values into
			// overrides. An inherited "unknown" therefore became indistinguishable
			// from a manual override and would mask any provider fact learned here.
			// Clear only those legacy unknowns whose provider default transitions
			// from unknown to known. Explicit supported/unsupported overrides and
			// all modality overrides remain untouched.
			if _, err = tx.ExecContext(ctx, `UPDATE routes SET
				cap_chat_override=CASE WHEN ?='unknown' AND ?<>'unknown' AND cap_chat_override='unknown' THEN NULL ELSE cap_chat_override END,
				cap_stream_override=CASE WHEN ?='unknown' AND ?<>'unknown' AND cap_stream_override='unknown' THEN NULL ELSE cap_stream_override END,
				cap_tools_override=CASE WHEN ?='unknown' AND ?<>'unknown' AND cap_tools_override='unknown' THEN NULL ELSE cap_tools_override END,
				cap_reasoning_override=CASE WHEN ?='unknown' AND ?<>'unknown' AND cap_reasoning_override='unknown' THEN NULL ELSE cap_reasoning_override END
				WHERE provider_model_id=? AND created_at<=? AND updated_at<=?`,
				item.capabilities.Chat, capabilities.Chat,
				item.capabilities.Streaming, capabilities.Streaming,
				item.capabilities.Tools, capabilities.Tools,
				item.capabilities.Reasoning, capabilities.Reasoning,
				item.id, schemaV3AppliedAt, schemaV3AppliedAt,
			); err != nil {
				return fmt.Errorf("schema v4 legacy route override backfill: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(4,?)`, nowMS()); err != nil {
			return err
		}
		version = 4
	}
	if version < 5 {
		if _, err := tx.ExecContext(ctx, schemaV5); err != nil {
			return fmt.Errorf("schema v5: %w", err)
		}
		rows, err := tx.QueryContext(ctx, `SELECT pm.id,pm.upstream_model,p.protocol,p.base_url,pm.metadata_json,pm.cap_chat,pm.cap_stream,pm.cap_tools,pm.cap_reasoning,pm.cap_input_text,pm.cap_input_image,pm.cap_input_audio,pm.cap_output_text FROM provider_models pm JOIN providers p ON p.id=pm.provider_id`)
		if err != nil {
			return fmt.Errorf("schema v5 provider capability scan: %w", err)
		}
		type imageCapabilityBackfill struct {
			id           int64
			modelID      string
			provider     Provider
			metadata     json.RawMessage
			capabilities Capabilities
		}
		backfill := make([]imageCapabilityBackfill, 0)
		for rows.Next() {
			var item imageCapabilityBackfill
			var raw string
			if err = rows.Scan(
				&item.id, &item.modelID, &item.provider.Protocol, &item.provider.BaseURL, &raw,
				&item.capabilities.Chat, &item.capabilities.Streaming, &item.capabilities.Tools, &item.capabilities.Reasoning,
				&item.capabilities.InputText, &item.capabilities.InputImage, &item.capabilities.InputAudio, &item.capabilities.OutputText,
			); err != nil {
				rows.Close()
				return fmt.Errorf("schema v5 provider capability scan: %w", err)
			}
			item.metadata = json.RawMessage(raw)
			backfill = append(backfill, item)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("schema v5 provider capability scan: %w", err)
		}
		rows.Close()
		for _, item := range backfill {
			capabilities := discoveredProviderCapabilities(item.provider, item.modelID, item.metadata, item.capabilities)
			if _, err = tx.ExecContext(ctx, `UPDATE provider_models SET cap_input_image=? WHERE id=?`, capabilities.InputImage, item.id); err != nil {
				return fmt.Errorf("schema v5 provider capability backfill: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(5,?)`, nowMS()); err != nil {
			return err
		}
		version = 5
	}
	if version < 6 {
		if _, err := tx.ExecContext(ctx, schemaV6); err != nil {
			return fmt.Errorf("schema v6: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(6,?)`, nowMS()); err != nil {
			return err
		}
		version = 6
	}
	if version < 7 {
		if _, err := tx.ExecContext(ctx, schemaV7); err != nil {
			return fmt.Errorf("schema v7: %w", err)
		}
		rows, err := tx.QueryContext(ctx, `SELECT pm.id,p.protocol,pm.metadata_json FROM provider_models pm JOIN providers p ON p.id=pm.provider_id`)
		if err != nil {
			return fmt.Errorf("schema v7 provider capability scan: %w", err)
		}
		type outputImageBackfill struct {
			id       int64
			protocol string
			metadata json.RawMessage
		}
		backfill := make([]outputImageBackfill, 0)
		for rows.Next() {
			var item outputImageBackfill
			var raw string
			if err = rows.Scan(&item.id, &item.protocol, &raw); err != nil {
				rows.Close()
				return fmt.Errorf("schema v7 provider capability scan: %w", err)
			}
			item.metadata = json.RawMessage(raw)
			backfill = append(backfill, item)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("schema v7 provider capability scan: %w", err)
		}
		rows.Close()
		for _, item := range backfill {
			capabilities := discoveredCapabilities(item.protocol, item.metadata, unknownCapabilities())
			if _, err = tx.ExecContext(ctx, `UPDATE provider_models SET cap_output_image=? WHERE id=?`, capabilities.OutputImage, item.id); err != nil {
				return fmt.Errorf("schema v7 provider capability backfill: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(7,?)`, nowMS()); err != nil {
			return err
		}
		version = 7
	}
	if version < 8 {
		if _, err := tx.ExecContext(ctx, schemaV8); err != nil {
			return fmt.Errorf("schema v8: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(8,?)`, nowMS()); err != nil {
			return err
		}
	}
	if version < 10 {
		if _, err := tx.ExecContext(ctx, schemaV10); err != nil {
			return fmt.Errorf("schema v10: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(10,?)`, nowMS()); err != nil {
			return err
		}
	}
	if version < 11 {
		if _, err := tx.ExecContext(ctx, schemaV11); err != nil {
			return fmt.Errorf("schema v11: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(11,?)`, nowMS()); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, routeHealthSchema+probeSchema); err != nil {
		return fmt.Errorf("route health schema: %w", err)
	}
	if _, err := tx.ExecContext(ctx, schemaRequestTelemetry); err != nil {
		return fmt.Errorf("request telemetry schema: %w", err)
	}
	if err := ensureCostColumns(ctx, tx); err != nil {
		return fmt.Errorf("cost accounting columns: %w", err)
	}
	return s.commitSettings(ctx, tx, true)
}

func nowMS() int64                 { return time.Now().UTC().UnixMilli() }
func timeFromMS(v int64) time.Time { return time.UnixMilli(v).UTC() }
func nullableTime(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := timeFromMS(v.Int64)
	return &t
}
func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
func nullInt(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}
func nullInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func maskSecret(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return "not configured"
	}
	if len(v) <= 8 {
		return "••••"
	}
	return v[:4] + "••••" + v[len(v)-4:]
}

func truncateUTF8(v string, max int) string {
	if max <= 0 || len(v) <= max {
		return v
	}
	for max > 0 && (v[max]&0xc0) == 0x80 {
		max--
	}
	return v[:max] + "…"
}

func (s *Store) IntegrityCheck(ctx context.Context) error {
	var result string
	if err := s.db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("sqlite integrity_check: %s", result)
	}
	return nil
}

func (s *Store) Checkpoint(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return err
}

func (s *Store) Backup(ctx context.Context, destination string) error {
	destination, err := filepath.Abs(destination)
	if err != nil {
		return err
	}
	if destination == s.path {
		return errors.New("backup destination must differ from the live database")
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(destination); err == nil {
		return errors.New("backup destination already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	escaped := strings.ReplaceAll(filepath.ToSlash(destination), "'", "''")
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO '`+escaped+`'`); err != nil {
		return err
	}
	if err := os.Chmod(destination, 0o600); err != nil {
		return err
	}
	check, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=ro&_query_only=1", filepath.ToSlash(destination)))
	if err != nil {
		return err
	}
	defer check.Close()
	var result string
	if err = check.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("backup integrity_check: %s", result)
	}
	return nil
}

func RestoreDatabase(ctx context.Context, livePath, sourcePath string) (string, error) {
	livePath, err := filepath.Abs(livePath)
	if err != nil {
		return "", err
	}
	sourcePath, err = filepath.Abs(sourcePath)
	if err != nil {
		return "", err
	}
	if livePath == sourcePath {
		return "", errors.New("restore source must differ from live database")
	}
	check, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=ro&_query_only=1", filepath.ToSlash(sourcePath)))
	if err != nil {
		return "", err
	}
	var result string
	if err = check.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&result); err != nil {
		check.Close()
		return "", err
	}
	if result != "ok" {
		check.Close()
		return "", fmt.Errorf("restore source integrity_check: %s", result)
	}
	var version int
	if err = check.QueryRowContext(ctx, `SELECT max(version) FROM schema_migrations`).Scan(&version); err != nil {
		check.Close()
		return "", errors.New("restore source is not a FeatherGate database")
	}
	check.Close()
	if version > supportedSchemaVersion {
		return "", fmt.Errorf("restore source schema version %d is newer than supported version %d", version, supportedSchemaVersion)
	}
	if err = os.MkdirAll(filepath.Dir(livePath), 0o700); err != nil {
		return "", err
	}
	stamp := time.Now().Format("20060102-150405")
	before := livePath + ".before-restore-" + stamp
	if _, err = os.Stat(livePath); err == nil {
		// The live database may hold committed transactions only in its -wal file
		// (for example after an unclean shutdown), and that file is deleted below.
		// Let SQLite take the safety copy so those transactions are preserved.
		if err = snapshotDatabase(ctx, livePath, before); err != nil {
			return "", fmt.Errorf("snapshot live database before restore: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	tmp := livePath + ".restore.tmp"
	_ = os.Remove(tmp)
	// The restore source may likewise have committed transactions in its -wal
	// file; copying only its main file would restore an older database.
	if err = snapshotDatabase(ctx, sourcePath, tmp); err != nil {
		return before, fmt.Errorf("snapshot restore source: %w", err)
	}
	if err = os.Rename(tmp, livePath); err != nil {
		_ = os.Remove(tmp)
		return before, err
	}
	_ = os.Remove(livePath + "-wal")
	_ = os.Remove(livePath + "-shm")
	return before, nil
}

// snapshotDatabase writes a transactionally consistent copy of the SQLite
// database at source to the new file destination, which must not exist. SQLite
// makes the copy, so committed transactions that are still only in source's
// -wal file are included; copying the main file alone would silently drop them.
// The source is opened read-only. The destination is created with mode 0600,
// synced, and removed again if the snapshot fails.
func snapshotDatabase(ctx context.Context, source, destination string) (err error) {
	// VACUUM INTO accepts an existing empty file. Creating it here keeps the
	// owner-only mode instead of the umask-derived mode SQLite would choose.
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(destination)
		}
	}()
	if err = out.Close(); err != nil {
		return err
	}
	db, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=ro", filepath.ToSlash(source)))
	if err != nil {
		return err
	}
	defer db.Close()
	escaped := strings.ReplaceAll(filepath.ToSlash(destination), "'", "''")
	if _, err = db.ExecContext(ctx, `VACUUM INTO '`+escaped+`'`); err != nil {
		return err
	}
	synced, err := os.OpenFile(destination, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	syncErr := synced.Sync()
	closeErr := synced.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func (s *Store) GetSetting(ctx context.Context, key string, dst any) error {
	var raw string
	if err := s.db.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key=?`, key).Scan(&raw); err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), dst)
}

func (s *Store) PutSetting(ctx context.Context, key string, value any) error {
	if key == memorySettingKey {
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if key != "timeouts" && key != memorySettingKey {
		_, err = s.db.ExecContext(ctx, upsertSettingSQL, key, string(raw), nowMS())
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, upsertSettingSQL, key, string(raw), nowMS()); err != nil {
		return err
	}
	return s.commitSettings(ctx, tx, true)
}

type AdminRecord struct {
	Username     string
	PasswordHash string
	SessionEpoch int64
	MustChange   bool
}

const DefaultAdminUsername = "admin"

// ValidateAdminUsername applies to newly initialized accounts. Migrations keep
// existing usernames exactly as stored, so they cannot change login identity.
func ValidateAdminUsername(username string) error {
	if len(username) < 1 || len(username) > 64 {
		return errors.New("administrator username must contain 1 to 64 ASCII characters")
	}
	for i := 0; i < len(username); i++ {
		c := username[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		if i > 0 && (c == '.' || c == '_' || c == '-') {
			continue
		}
		return errors.New("administrator username must start with a letter or digit and contain only ASCII letters, digits, dots, underscores, or hyphens")
	}
	return nil
}

func (s *Store) CreateAdminIfMissing(ctx context.Context, passwordHash string) (bool, error) {
	return s.CreateAdminWithUsernameIfMissing(ctx, DefaultAdminUsername, passwordHash)
}

func (s *Store) CreateAdminWithUsernameIfMissing(ctx context.Context, username, passwordHash string) (bool, error) {
	if err := ValidateAdminUsername(username); err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO admin(id,username,password_hash,session_epoch,must_change_password,updated_at) VALUES(1,?,?,1,1,?) ON CONFLICT(id) DO NOTHING`, username, passwordHash, nowMS())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (s *Store) Admin(ctx context.Context) (AdminRecord, error) {
	var a AdminRecord
	var must int
	err := s.db.QueryRowContext(ctx, `SELECT username,password_hash,session_epoch,must_change_password FROM admin WHERE id=1`).Scan(&a.Username, &a.PasswordHash, &a.SessionEpoch, &must)
	a.MustChange = must != 0
	return a, err
}

func (s *Store) ReplaceAdminPassword(ctx context.Context, passwordHash string, mustChange bool) error {
	admin, err := s.Admin(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("administrator is not initialized")
	}
	if err != nil {
		return err
	}
	admin.PasswordHash, admin.MustChange = passwordHash, mustChange
	return s.commitAdminCredentials(ctx, admin)
}

// UpdateAdminCredentials is shared by the authenticated console and the local
// recovery command. A nil field preserves its value. A rename alone must not
// dismiss the temporary password reminder.
func (s *Store) UpdateAdminCredentials(ctx context.Context, admin AdminRecord, username, password *string) (AdminRecord, error) {
	invalid := func(message string) (AdminRecord, error) {
		return AdminRecord{}, &APIError{Status: 400, Code: "invalid_admin_credentials", Message: message}
	}
	if password == nil && (username == nil || *username == admin.Username) {
		return invalid("provide a different username or a new password")
	}
	if username != nil {
		if err := ValidateAdminUsername(*username); err != nil {
			return invalid(err.Error())
		}
		admin.Username = *username
	}
	if password != nil {
		if VerifyPassword(admin.PasswordHash, *password) {
			return invalid("new password must differ from current password")
		}
		hash, err := HashPassword(*password)
		if err != nil {
			return invalid(err.Error())
		}
		admin.PasswordHash, admin.MustChange = hash, false
	}
	if err := s.commitAdminCredentials(ctx, admin); err != nil {
		return AdminRecord{}, err
	}
	admin.SessionEpoch++
	return admin, nil
}

// Do expensive password work before acquiring the write lock. A concurrent
// change (including a local reset) invalidates the old epoch and wins the race.
func (s *Store) commitAdminCredentials(ctx context.Context, admin AdminRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE admin
		SET username=?,password_hash=?,session_epoch=session_epoch+1,must_change_password=?,updated_at=?
		WHERE id=1 AND session_epoch=?`, admin.Username, admin.PasswordHash, boolInt(admin.MustChange), nowMS(), admin.SessionEpoch)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return &APIError{Status: 409, Code: "admin_changed", Message: "administrator credentials changed, sign in again"}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM admin_sessions`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CreateSession(ctx context.Context, token, csrf string, epoch int64, remoteIP string, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO admin_sessions(token_hash,csrf_hash,session_epoch,created_at,expires_at,last_seen_at,remote_ip) VALUES(?,?,?,?,?,?,?)`, tokenHash(token), tokenHash(csrf), epoch, nowMS(), expires.UTC().UnixMilli(), nowMS(), truncateUTF8(remoteIP, 128))
	return err
}

func (s *Store) ValidateSession(ctx context.Context, token, csrf string, requireCSRF bool) (AdminRecord, error) {
	var a AdminRecord
	var sessionCSRF string
	var expires int64
	var must int
	err := s.db.QueryRowContext(ctx, `SELECT a.username,a.password_hash,a.session_epoch,a.must_change_password,s.csrf_hash,s.expires_at FROM admin_sessions s JOIN admin a ON a.id=1 WHERE s.token_hash=? AND s.session_epoch=a.session_epoch`, tokenHash(token)).Scan(&a.Username, &a.PasswordHash, &a.SessionEpoch, &must, &sessionCSRF, &expires)
	if err != nil {
		return a, err
	}
	if expires <= nowMS() {
		return a, sql.ErrNoRows
	}
	if requireCSRF && (csrf == "" || tokenHash(csrf) != sessionCSRF) {
		return a, errors.New("csrf validation failed")
	}
	a.MustChange = must != 0
	_, _ = s.db.ExecContext(ctx, `UPDATE admin_sessions SET last_seen_at=? WHERE token_hash=?`, nowMS(), tokenHash(token))
	return a, nil
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM admin_sessions WHERE token_hash=?`, tokenHash(token))
	return err
}

func (s *Store) CleanupSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM admin_sessions WHERE expires_at<=?`, nowMS())
	return err
}
