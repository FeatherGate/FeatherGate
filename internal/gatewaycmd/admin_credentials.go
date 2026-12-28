package gatewaycmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unicode/utf8"
)

const maxCredentialBytes = 64 << 10

func credentialsPath(dbPath string) (string, error) {
	db, err := filepath.Abs(dbPath)
	if err != nil {
		return "", err
	}
	path := filepath.Join(filepath.Dir(db), "admin-credentials.json")
	if path == db {
		return "", errors.New("the credentials file and database must be different files")
	}
	return path, nil
}

// Accept only one JSON object. Never include input bytes or user-supplied field
// names in an error. In particular, reject null and repeated keys.
func parseLocalCredentials(data []byte) (username, password *string, err error) {
	invalid := errors.New("expected one JSON object containing username or password or both, each a string")
	if !utf8.Valid(data) {
		return nil, nil, invalid
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if start, e := dec.Token(); e != nil || start != json.Delim('{') {
		return nil, nil, invalid
	}
	for dec.More() {
		key, e := dec.Token()
		if e != nil {
			return nil, nil, invalid
		}
		var value *string
		if dec.Decode(&value) != nil || value == nil {
			return nil, nil, invalid
		}
		switch {
		case key == "username" && username == nil:
			username = value
		case key == "password" && password == nil:
			password = value
		default:
			return nil, nil, invalid
		}
	}
	if end, e := dec.Token(); e != nil || end != json.Delim('}') || (username == nil && password == nil) {
		return nil, nil, invalid
	}
	if _, e := dec.Token(); e != io.EOF {
		return nil, nil, invalid
	}
	return username, password, nil
}

// This file is consumed only on explicit local invocation, never by serve.
// Require a private regular file owned by the current service account.
func applyCredentials(dbPath string) error {
	path, err := credentialsPath(dbPath)
	if err != nil {
		return err
	}
	db, err := os.Stat(dbPath)
	if err != nil || !db.Mode().IsRegular() || db.Size() == 0 {
		return errors.New("set GATEWAY_DB to the existing initialized database")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("open local credentials file: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Nlink != 1 || int(stat.Uid) != os.Geteuid() ||
		(info.Mode().Perm() != 0600 && info.Mode().Perm() != 0400) || os.SameFile(info, db) {
		return errors.New("use a private regular file owned by the command user, chmod 600, with no links")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxCredentialBytes+1))
	if err != nil {
		return err
	}
	defer clear(raw)
	if len(raw) > maxCredentialBytes {
		return errors.New("credentials file exceeds 64 KiB")
	}
	username, password, err := parseLocalCredentials(raw)
	if err != nil {
		return err
	}
	store, err := openStore(dbPath)
	if err != nil {
		return err
	}
	defer store.Close()
	ctx := context.Background()
	current, err := store.Admin(ctx)
	if err != nil {
		return errors.New("cannot read an existing administrator")
	}
	updated, err := store.UpdateAdminCredentials(ctx, current, username, password)
	if err != nil {
		return err
	}
	// Do not remove a replacement written by another process.
	if final, e := os.Lstat(path); e != nil || !os.SameFile(info, final) || info.Size() != final.Size() || !info.ModTime().Equal(final.ModTime()) {
		return errors.New("credentials were applied, but the file changed during the update, inspect it locally")
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("credentials were applied, but you must remove the local credentials file: %w", err)
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"username": updated.Username, "must_change_password": updated.MustChange, "all_sessions_revoked": true})
}
