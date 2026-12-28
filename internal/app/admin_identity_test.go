package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNewAdministratorDefaultsAndKeepsSingleIdentity(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	created, err := store.CreateAdminIfMissing(ctx, "original-password-hash")
	if err != nil || !created {
		t.Fatalf("default initialization: created=%v err=%v", created, err)
	}
	admin, err := store.Admin(ctx)
	if err != nil || admin.Username != "admin" || admin.SessionEpoch != 1 || !admin.MustChange {
		t.Fatalf("default identity/state: username=%q epoch=%d must_change=%v err=%v", admin.Username, admin.SessionEpoch, admin.MustChange, err)
	}
	created, err = store.CreateAdminWithUsernameIfMissing(ctx, "different-admin", "different-password-hash")
	if err != nil || created {
		t.Fatalf("second initialization: created=%v err=%v", created, err)
	}
	unchanged, err := store.Admin(ctx)
	if err != nil || unchanged != admin {
		t.Fatal("second initialization modified the existing administrator")
	}
	if _, err := store.db.Exec(`INSERT INTO admin(id,username,password_hash,updated_at) VALUES(2,'second-admin','test-hash',1)`); err == nil {
		t.Fatal("schema allowed a second administrator")
	}
}

func TestAdministratorUsernameValidation(t *testing.T) {
	for _, username := range []string{"admin", "GatewayOwner", "gateway-owner_01.test", strings.Repeat("a", 64)} {
		if err := ValidateAdminUsername(username); err != nil {
			t.Errorf("valid username %q rejected: %v", username, err)
		}
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, username := range []string{"", " admin", "admin ", "admin name", "-admin", ".admin", "_admin", "admin/name", "admin@host", "管理员", "admin\n", strings.Repeat("a", 65)} {
		if created, err := store.CreateAdminWithUsernameIfMissing(context.Background(), username, "test-hash"); err == nil || created {
			t.Errorf("invalid username %q accepted: created=%v err=%v", username, created, err)
		}
	}
	var count int
	if err := store.db.QueryRow(`SELECT count(*) FROM admin`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("invalid initialization wrote admin rows: count=%d err=%v", count, err)
	}
}

func TestAdministratorLoginAndSessionUseStoredIdentity(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, err := store.db.Exec(`UPDATE admin SET username='GatewayOwner_01' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	server := testServer(t, store)
	t.Cleanup(server.CloseUpstreams)
	password := "Correct-Horse-Battery-Staple-9!"
	for _, username := range []string{"admin", "fixture-owner", "gatewayowner_01", " GatewayOwner_01"} {
		body, _ := json.Marshal(map[string]string{"username": username, "password": password})
		response := request(server.Handler(), http.MethodPost, "/admin/api/auth/login", server.cfg.AdminHost, "", body)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("wrong username %q login status=%d", username, response.Code)
		}
	}
	body, _ := json.Marshal(map[string]string{"username": "GatewayOwner_01", "password": password})
	login := request(server.Handler(), http.MethodPost, "/admin/api/auth/login", server.cfg.AdminHost, "", body)
	if login.Code != http.StatusOK {
		t.Fatalf("stored-identity login status=%d", login.Code)
	}
	var identity struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(login.Body.Bytes(), &identity); err != nil || identity.Username != "GatewayOwner_01" {
		t.Fatalf("login returned username=%q err=%v", identity.Username, err)
	}
	var session *http.Cookie
	for _, cookie := range login.Result().Cookies() {
		if cookie.Name == sessionCookie {
			session = cookie
		}
		if !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.Domain != "" {
			t.Fatal("login weakened cookie security or host scope")
		}
	}
	if session == nil || !session.HttpOnly {
		t.Fatal("login did not set an HttpOnly session cookie")
	}
	req := httptest.NewRequest(http.MethodGet, "https://"+server.cfg.AdminHost+"/admin/api/auth/session", nil)
	req.AddCookie(session)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("session status=%d", response.Code)
	}
	identity.Username = ""
	if err := json.Unmarshal(response.Body.Bytes(), &identity); err != nil || identity.Username != "GatewayOwner_01" {
		t.Fatalf("session returned username=%q err=%v", identity.Username, err)
	}
	before, err := store.Admin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.ReplaceAdminPassword(ctx, "replacement-password-hash", true); err != nil {
		t.Fatal(err)
	}
	after, err := store.Admin(ctx)
	if err != nil || after.Username != before.Username || after.SessionEpoch != before.SessionEpoch+1 || !after.MustChange {
		t.Fatal("password reset changed username or failed to advance session epoch")
	}
	if _, err = store.ValidateSession(ctx, session.Value, "", false); err == nil {
		t.Fatal("password reset did not revoke the previous session")
	}
}

// A v10 database can originate from either the fixed v8 or the portable v9 schema.
func legacyAdminDatabase(t *testing.T, version int, username, hash string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	portable := username != "fixture-owner"
	v1 := schemaV1
	if !portable {
		// Recreate the retired single-name constraint only in the fixture.
		v1 = strings.Replace(v1, "username TEXT NOT NULL,", "username TEXT NOT NULL CHECK (username = 'fixture-owner'),", 1)
		if v1 == schemaV1 {
			t.Fatal("failed to construct a fixed-name administrator")
		}
	}
	for _, schema := range []string{v1, schemaV2, schemaV3, schemaV5, schemaV6, schemaV7, schemaV8} {
		exec(schema)
	}
	if version == 10 {
		exec(schemaV10)
	}
	for i := 1; i <= version; i++ {
		if i != 9 || portable {
			exec(`INSERT INTO schema_migrations(version,applied_at) VALUES(?,1)`, i)
		}
	}
	exec(`INSERT INTO admin(id,username,password_hash,session_epoch,must_change_password,updated_at) VALUES(1,?,?,17,0,123456789)`, username, hash)
	exec(`INSERT INTO admin_sessions(token_hash,csrf_hash,session_epoch,created_at,expires_at,last_seen_at,remote_ip) VALUES(?,?,17,1001,?,1002,'203.0.113.7')`, tokenHash("legacy-session"), tokenHash("legacy-csrf"), time.Now().Add(time.Hour).UnixMilli())
	return path
}

func TestAdministratorMigrationAndRestore(t *testing.T) {
	ctx := context.Background()
	const password = "Synthetic-Legacy-Administrator-9!"
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		version  int
		username string
	}{
		{"v8-fixed", 8, "fixture-owner"},
		{"v9-custom", 9, "Owner_09"},
		{"v10-fixed", 10, "fixture-owner"},
		{"v10-custom", 10, "Owner_10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := legacyAdminDatabase(t, tc.version, tc.username, hash)
			live := filepath.Join(t.TempDir(), "restored.db")
			if _, err := RestoreDatabase(ctx, live, source); err != nil {
				t.Fatal(err)
			}
			store, err := OpenStore(live)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if err := store.migrate(); err != nil {
				t.Fatal(err)
			}
			var version int
			var updatedAt int64
			if err := store.db.QueryRow(`SELECT (SELECT MAX(version) FROM schema_migrations),updated_at FROM admin WHERE id=1`).Scan(&version, &updatedAt); err != nil || version != supportedSchemaVersion || updatedAt != 123456789 {
				t.Fatalf("migration version=%d updated_at=%d err=%v", version, updatedAt, err)
			}
			want := AdminRecord{Username: tc.username, PasswordHash: hash, SessionEpoch: 17}
			if got, err := store.Admin(ctx); err != nil || got != want {
				t.Fatalf("migration changed administrator state: %v", err)
			}
			if got, err := store.ValidateSession(ctx, "legacy-session", "legacy-csrf", true); err != nil || got != want {
				t.Fatalf("migration lost session or changed identity: %v", err)
			}
			server := testServer(t, store)
			defer server.CloseUpstreams()
			body, _ := json.Marshal(map[string]string{"username": tc.username, "password": password})
			login := request(server.Handler(), http.MethodPost, "/admin/api/auth/login", server.cfg.AdminHost, "", body)
			if login.Code != http.StatusOK {
				t.Fatalf("legacy login status=%d", login.Code)
			}
			if _, err := store.db.Exec(`UPDATE admin SET username='AnotherName' WHERE id=1`); err != nil {
				t.Fatalf("fixed username constraint survived upgrade: %v", err)
			}
		})
	}
}

func TestAdministratorMigrationRollsBackOnFailure(t *testing.T) {
	path := legacyAdminDatabase(t, 8, "fixture-owner", "original-hash")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Fail after both the v10 column changes and the v11 table replacement.
	if _, err := db.Exec(`CREATE TRIGGER fail_upgrade BEFORE INSERT ON schema_migrations WHEN NEW.version=11
		BEGIN SELECT RAISE(ABORT,'synthetic migration failure'); END`); err != nil {
		t.Fatal(err)
	}
	if store, err := OpenStore(path); err == nil {
		store.Close()
		t.Fatal("migration unexpectedly succeeded")
	} else if !strings.Contains(err.Error(), "synthetic migration failure") {
		t.Fatal(err)
	}
	var version, columns, admins, sessions int
	if err := db.QueryRow(`SELECT MAX(version),
		(SELECT COUNT(*) FROM pragma_table_info('downstream_keys') WHERE name='reasoning_policy_json'),
		(SELECT COUNT(*) FROM admin WHERE username='fixture-owner' AND password_hash='original-hash'),
		(SELECT COUNT(*) FROM admin_sessions WHERE session_epoch=17) FROM schema_migrations`).Scan(&version, &columns, &admins, &sessions); err != nil || version != 8 || columns != 0 || admins != 1 || sessions != 1 {
		t.Fatalf("failed migration left changes: version=%d columns=%d admins=%d sessions=%d err=%v", version, columns, admins, sessions, err)
	}
	if _, err := db.Exec(`UPDATE admin SET username='AnotherName'`); err == nil {
		t.Fatal("failed migration removed the old username constraint")
	}
}
