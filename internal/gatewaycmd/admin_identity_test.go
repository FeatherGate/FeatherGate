package gatewaycmd

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type adminCommandOutput struct {
	Username           string `json:"username"`
	TemporaryPassword  string `json:"temporary_password"`
	MustChangePassword bool   `json:"must_change_password"`
	AllSessionsRevoked bool   `json:"all_sessions_revoked"`
}

func captureAdminCommand(t *testing.T, command func() error) (adminCommandOutput, error) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdout
	os.Stdout = writer
	defer func() { os.Stdout = previous }()
	commandErr := command()
	_ = writer.Close()
	os.Stdout = previous
	data, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	var output adminCommandOutput
	if commandErr != nil {
		return output, commandErr
	}
	if err = json.Unmarshal(data, &output); err != nil {
		t.Fatal("command did not return valid JSON")
	}
	return output, nil
}

func TestInitUsesDefaultAdministrator(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	t.Setenv("GATEWAY_DB", path)
	t.Setenv("GATEWAY_ADMIN_USERNAME", "")
	output, err := captureAdminCommand(t, func() error { return run([]string{"init"}, "dev", "unknown") })
	if err != nil {
		t.Fatal(err)
	}
	if output.Username != "admin" || output.TemporaryPassword == "" || !output.MustChangePassword {
		t.Fatal("init did not return the default administrator and temporary password state")
	}
	store, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	admin, err := store.Admin(context.Background())
	if err != nil || admin.Username != output.Username || !admin.MustChange {
		t.Fatal("init output did not match the stored administrator")
	}
}

func TestInitUsernameAndResetPreserveStoredIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	t.Setenv("GATEWAY_ADMIN_USERNAME", "GatewayOwner_01")
	output, err := captureAdminCommand(t, func() error { return initAdmin(path) })
	if err != nil {
		t.Fatal(err)
	}
	if output.Username != "GatewayOwner_01" || output.TemporaryPassword == "" {
		t.Fatal("init ignored GATEWAY_ADMIN_USERNAME")
	}
	store, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	before, err := store.Admin(ctx)
	if err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err = store.CreateSession(ctx, "pre-reset-session", "pre-reset-csrf", before.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GATEWAY_ADMIN_USERNAME", "DifferentAdministrator")
	if _, err := captureAdminCommand(t, func() error { return initAdmin(path) }); err == nil {
		t.Fatal("repeated init accepted a new identity")
	}
	// Reset acts on the existing account even when initialization settings are invalid.
	t.Setenv("GATEWAY_ADMIN_USERNAME", "invalid username")
	reset, err := captureAdminCommand(t, func() error { return resetPassword(path) })
	if err != nil {
		t.Fatal(err)
	}
	if reset.Username != before.Username || reset.TemporaryPassword == "" || !reset.AllSessionsRevoked {
		t.Fatal("reset output did not retain the actual administrator identity")
	}
	store, err = openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	after, err := store.Admin(ctx)
	if err != nil || after.Username != before.Username || after.PasswordHash == before.PasswordHash || after.SessionEpoch != before.SessionEpoch+1 || !after.MustChange {
		t.Fatal("reset changed identity or failed to reset password/session state")
	}
	if _, err = store.ValidateSession(ctx, "pre-reset-session", "pre-reset-csrf", true); err == nil {
		t.Fatal("reset left the previous session valid")
	}
}

func TestInvalidInitUsernameDoesNotCreateDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	t.Setenv("GATEWAY_ADMIN_USERNAME", "invalid username")
	if _, err := captureAdminCommand(t, func() error { return initAdmin(path) }); err == nil {
		t.Fatal("init accepted an invalid username")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("invalid init created a database")
	}
}
