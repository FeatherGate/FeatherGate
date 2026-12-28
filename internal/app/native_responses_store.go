package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// This optional table stores routing/ownership metadata only, never prompts, keys or tool data.
const nativeResponsesSchema = `
CREATE TABLE IF NOT EXISTS native_response_owners (
 key_id INTEGER NOT NULL REFERENCES downstream_keys(id) ON DELETE CASCADE,
 kind TEXT NOT NULL CHECK(kind IN ('response','conversation','item')),
 object_id TEXT NOT NULL,
 route_id INTEGER NOT NULL REFERENCES routes(id) ON DELETE CASCADE,
 model_alias TEXT NOT NULL,
 account_fingerprint TEXT NOT NULL,
 created_at INTEGER NOT NULL,
 expires_at INTEGER,
 PRIMARY KEY(key_id,kind,object_id)
);
CREATE INDEX IF NOT EXISTS idx_native_response_expiry ON native_response_owners(expires_at);
`

type nativeResponseOwner struct {
	Kind, ID, Model, Account string
	RouteID                  int64
}

func nativeAccountFingerprint(route Route) string {
	// Account-bound IDs must not move to a different endpoint or credential.
	raw, _ := json.Marshal([]any{route.ProviderID, route.ProviderProtocol, route.ProviderBaseURL, route.ProviderAPIKey})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *Store) ensureNativeResponsesSchema(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, nativeResponsesSchema)
	return err
}

func (s *Store) nativeResponseOwner(ctx context.Context, keyID int64, kind, id string) (nativeResponseOwner, error) {
	var owner nativeResponseOwner
	err := s.db.QueryRowContext(ctx, `SELECT kind,object_id,route_id,model_alias,account_fingerprint FROM native_response_owners WHERE key_id=? AND kind=? AND object_id=? AND (expires_at IS NULL OR expires_at>?)`, keyID, kind, id, nowMS()).Scan(&owner.Kind, &owner.ID, &owner.RouteID, &owner.Model, &owner.Account)
	return owner, err
}

func (s *Store) rememberNativeResponse(ctx context.Context, keyID int64, kind, id, model string, route Route) error {
	if !validNativeObjectID(id) {
		return protocolError("upstream_invalid_response", "upstream returned an invalid native object identifier")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	account := nativeAccountFingerprint(route)
	var expires any
	// Keep routing metadata until deletion/revocation. Upstream retention is
	// authoritative; a local TTL must not break a still-valid conversation.
	_, err := s.db.ExecContext(ctx, `INSERT INTO native_response_owners(key_id,kind,object_id,route_id,model_alias,account_fingerprint,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(key_id,kind,object_id) DO UPDATE SET expires_at=excluded.expires_at WHERE native_response_owners.account_fingerprint=excluded.account_fingerprint`, keyID, kind, id, route.ID, model, account, nowMS(), expires)
	if err != nil {
		return err
	}
	owner, err := s.nativeResponseOwner(ctx, keyID, kind, id)
	if err != nil {
		return err
	}
	if owner.Account != account {
		return errors.New("native object account collision")
	}
	return nil
}

func (s *Store) deleteNativeResponseOwner(ctx context.Context, keyID int64, kind, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM native_response_owners WHERE key_id=? AND kind=? AND object_id=?`, keyID, kind, id)
	return err
}

func nativeObjectNotFound() error {
	return &APIError{Status: 404, Type: "invalid_request_error", Code: "native_object_not_found", Message: "object not found or not accessible to this API key"}
}

func (s *Server) resolveNativeOwner(ctx context.Context, key DownstreamKey, kind, id string) (nativeResponseOwner, Route, error) {
	owner, err := s.store.nativeResponseOwner(ctx, key.ID, kind, id)
	if err != nil || !KeyAllowsModel(key, owner.Model) {
		return owner, Route{}, nativeObjectNotFound()
	}
	route, err := s.store.Route(ctx, owner.RouteID)
	if err != nil || !nativeRouteEligible(route) || nativeAccountFingerprint(route) != owner.Account {
		return owner, Route{}, nativeObjectNotFound()
	}
	_, routes, err := s.store.ResolveModel(ctx, owner.Model)
	if err != nil {
		return owner, Route{}, nativeObjectNotFound()
	}
	for _, candidate := range routes {
		if candidate.ID == route.ID {
			return owner, route, nil
		}
	}
	return owner, Route{}, nativeObjectNotFound()
}
