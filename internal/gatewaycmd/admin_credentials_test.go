package gatewaycmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/app"
)

func TestLocalCredentialFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "custom-name.db")
	t.Setenv("GATEWAY_DB", path)
	t.Setenv("GATEWAY_ADMIN_USERNAME", "")
	change := func() error { return run([]string{"admin", "apply-credentials"}, "dev", "unknown") }
	file, err := credentialsPath(path)
	if err != nil || file != filepath.Join(dir, "admin-credentials.json") {
		t.Fatal("wrong credential path")
	}
	ctx := context.Background()
	put := func(data string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(`{"username":"InitialOwner"}`)
	if change() == nil {
		t.Fatal("unexpected implicit initialization")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("missing database was created")
	}
	init, err := captureAdminCommand(t, func() error { return run([]string{"init"}, "dev", "unknown") })
	if err != nil || init.Username != "admin" || len(init.TemporaryPassword) < 12 {
		t.Fatal("unexpected initialization")
	}
	store, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	before, err := store.Admin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !app.VerifyPassword(before.PasswordHash, init.TemporaryPassword) {
		t.Fatal("initial random password cannot be used")
	}
	if err = store.CreateSession(ctx, "local-session", "local-csrf", before.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if found, err := store.Admin(ctx); err != nil || found != before {
		t.Fatal("opening the database applied a file implicitly")
	}
	apply := func() adminCommandOutput {
		t.Helper()
		out, err := captureAdminCommand(t, change)
		if err != nil {
			t.Fatal(err)
		}
		if out.TemporaryPassword != "" || !out.AllSessionsRevoked {
			t.Fatal("password disclosed or sessions preserved")
		}
		if _, err = os.Stat(file); !os.IsNotExist(err) {
			t.Fatal("one-time file left behind")
		}
		return out
	}
	renamed := apply()
	if renamed.Username != "InitialOwner" || !renamed.MustChangePassword {
		t.Fatal("rename should preserve initial password state")
	}
	if _, err := store.ValidateSession(ctx, "local-session", "local-csrf", true); err == nil {
		t.Fatal("session survived rename")
	}
	first, err := store.Admin(ctx)
	if err != nil || first.PasswordHash != before.PasswordHash || first.SessionEpoch != before.SessionEpoch+1 {
		t.Fatal("unexpected account after rename")
	}
	for _, invalid := range []string{
		`{}`, `{"username":""}`, `{"username":"NewName","password":"short"}`, `{"unknown":"fixture"}`,
		`{"username":"NewName","password":null}`, `{"username":"NewName","username":"Another"}`,
		`{"password":"test"}{}`, `[]`, `{"password":false}`, strings.Repeat("x", maxCredentialBytes+1),
	} {
		put(invalid)
		if err := change(); err == nil {
			t.Fatal("invalid file accepted")
		}
		if _, err := os.Stat(file); err != nil {
			t.Fatal("invalid input was removed")
		}
		if now, e := store.Admin(ctx); e != nil || now != first {
			t.Fatal("invalid input modified the account")
		}
	}
	data, _ := json.Marshal(map[string]string{"password": "Local-synthetic-1!"})
	put(string(data))
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if change() == nil {
		t.Fatal("world-readable file accepted")
	}
	if err := os.Chmod(file, 0600); err != nil {
		t.Fatal(err)
	}
	linked := file + ".source"
	if err := os.Rename(file, linked); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linked, file); err != nil {
		t.Fatal(err)
	}
	if change() == nil {
		t.Fatal("symlink accepted")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(linked, file); err != nil {
		t.Fatal(err)
	}
	if change() == nil {
		t.Fatal("hard link accepted")
	}
	if err := os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	if out := apply(); out.Username != "InitialOwner" || out.MustChangePassword {
		t.Fatal("password-only change failed")
	}
	now, err := store.Admin(ctx)
	if err != nil || !app.VerifyPassword(now.PasswordHash, "Local-synthetic-1!") {
		t.Fatal("new local password missing")
	}
	data, _ = json.Marshal(map[string]string{"username": "OtherOwner", "password": "Local-synthetic-2!"})
	put(string(data))
	if out := apply(); out.Username != "OtherOwner" || out.MustChangePassword {
		t.Fatal("combined change failed")
	}
	final, err := store.Admin(ctx)
	if err != nil || final.Username != "OtherOwner" || !app.VerifyPassword(final.PasswordHash, "Local-synthetic-2!") {
		t.Fatal("new credentials were not saved")
	}
	if err := change(); err == nil {
		t.Fatal("no file should remain for replay")
	}
	reset, err := captureAdminCommand(t, func() error { return run([]string{"admin", "reset-password"}, "dev", "unknown") })
	if err != nil || reset.Username != final.Username || len(reset.TemporaryPassword) < 12 || reset.TemporaryPassword == init.TemporaryPassword {
		t.Fatal("reset did not provide a new temporary password for the current username")
	}
}
