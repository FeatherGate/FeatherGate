package app

import (
	"cmp"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// The fingerprint can cover private fields without exposing an unkeyed hash of
// an upstream credential. Restarting the gateway invalidates open edit forms.
var configTokenKey = []byte(rand.Text())

func configToken(value any) string {
	mac := hmac.New(sha256.New, configTokenKey)
	if err := json.NewEncoder(mac).Encode(value); err != nil {
		// Never accept an empty fingerprint as proof of an unchanged document.
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// A missing revision keeps pre-versioning clients working. A supplied null or
// empty string must not accidentally opt a client out of conflict detection.
type editRevision string

func (rev *editRevision) UnmarshalJSON(raw []byte) error {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || strings.TrimSpace(value) == "" {
		return errors.New("revision must be a non-empty string")
	}
	*rev = editRevision(value)
	return nil
}

func (rev editRevision) check(current string) error {
	if rev != "" && string(rev) != current {
		return &APIError{Status: http.StatusConflict, Type: "conflict_error", Code: "config_conflict", Message: "Configuration changed. Reload before saving."}
	}
	return nil
}

func (rev editRevision) readError(err error) error {
	if rev != "" && errors.Is(err, sql.ErrNoRows) {
		return rev.check("")
	}
	return err
}

// Version the editable snapshot, not discovery timestamps, catalog counts,
// usage counters or the other entities in a list.
func (p Provider) editToken() string {
	return configToken(struct {
		ID                                           int64
		Name, Protocol, URL, Credential, Note, Owner string
		AutoSync                                     bool
	}{p.ID, p.Name, p.Protocol, p.BaseURL, p.APIKey, p.Note, p.ModelOwner, p.AutoSync})
}

func (r Route) editToken() string {
	return configToken(struct {
		ID, ProviderModelID int64
		Input               RouteInput
	}{r.ID, r.ProviderModelID, r.configInput()})
}

func (g ModelGroup) editToken() string {
	ids := make([]int64, len(g.Routes))
	for i, route := range g.Routes {
		ids[i] = route.ID
	}
	return configToken(struct {
		ID                     int64
		Name                   string
		Enabled, PublicVisible bool
		Routes                 []int64
	}{g.ID, g.Name, g.Enabled, g.PublicVisible, ids})
}

func (k DownstreamKey) editToken() string {
	k.Revision = ""
	k.LastUsedAt = nil
	return configToken(k)
}

// Fold ASCII DNS labels only. Unicode names and IPv6 interface names need
// exact spelling before a saved credential can follow them.
func providerOriginHost(host string) string {
	for i := range len(host) {
		if host[i] >= 128 || host[i] == '%' {
			return host
		}
	}
	return strings.ToLower(host)
}

// Different paths can belong to the same API origin.
func validateProviderTargetChange(previousURL, nextURL string, hasStoredKey bool, replacementKey string) error {
	if !hasStoredKey || strings.TrimSpace(replacementKey) != "" || previousURL == nextURL {
		return nil
	}
	old, oldErr := normalizeBaseURL(previousURL, "")
	next, err := normalizeBaseURL(nextURL, "")
	if err != nil {
		return err
	}
	if oldErr == nil && old.Scheme == next.Scheme && providerOriginHost(old.Hostname()) == providerOriginHost(next.Hostname()) {
		defaultPort := "443"
		if old.Scheme == "http" {
			defaultPort = "80"
		}
		if cmp.Or(old.Port(), defaultPort) == cmp.Or(next.Port(), defaultPort) {
			return nil
		}
	}
	return &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "provider_key_required", Message: "Changing the provider origin requires re-entering an API key. The stored key was not reused."}
}
