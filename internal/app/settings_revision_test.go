package app

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"strings"
	"testing"
)

func (s *Store) updateSettings(ctx context.Context, d settingsDocument) error {
	_, err := s.patchSettings(ctx, settingsPatch{MemoryLimit: d.MemoryLimit, Timeouts: d.Timeouts, Retention: d.Retention}, false)
	return err
}

func requestSettings(s *Server, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	if body == "" {
		s.adminSettingsGet(w, httptest.NewRequest("GET", "/admin/api/settings", nil))
	} else {
		s.adminSettingsUpdate(w, httptest.NewRequest("PATCH", "/admin/api/settings", strings.NewReader(body)))
	}
	return w
}

type settingsResult struct {
	settingsDocument
	Revision string `json:"revision"`
}

func mustSettings(t *testing.T, s *Server, body string) settingsResult {
	t.Helper()
	w := requestSettings(s, body)
	var got settingsResult
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got.Revision == "" || len(got.Timeouts) != 5 || got.Retention["metadata_days"] == 0 {
		t.Fatalf("settings %d: %s (%v)", w.Code, w.Body.String(), err)
	}
	return got
}

func TestSettingsPartialWritesAndStaleRevision(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	initial := mustSettings(t, s, "")
	legacy := mustSettings(t, s, `{"timeouts":{"first_token":51,"connect":12,"total":1,"stream_total":2},"retention":{"metadata_days":90},"allow_private_upstreams":false}`)
	if legacy.AllowPrivateUpstreams || legacy.Timeouts["failover_after"] != 51 || legacy.Revision == initial.Revision {
		t.Fatalf("legacy save: %+v", legacy)
	}
	retention := mustSettings(t, s, fmt.Sprintf(`{"revision":%q,"retention":{"metadata_days":180}}`, legacy.Revision))
	want := maps.Clone(initial.Retention)
	want["metadata_days"] = 180
	if retention.Revision == legacy.Revision || !maps.Equal(retention.Retention, want) || !maps.Equal(retention.Timeouts, legacy.Timeouts) || retention.AllowPrivateUpstreams {
		t.Fatalf("retention save: %+v", retention)
	}
	stale := requestSettings(s, fmt.Sprintf(`{"revision":%q,"timeouts":{"connect":88},"allow_private_upstreams":true}`, legacy.Revision))
	if stale.Code != 409 || !strings.Contains(stale.Body.String(), `"code":"config_conflict"`) {
		t.Fatalf("stale write: %d %s", stale.Code, stale.Body.String())
	}
	saved := mustSettings(t, s, fmt.Sprintf(`{"revision":%q,"timeouts":{"stream_idle":99}}`, retention.Revision))
	legacy.Timeouts["stream_idle"] = 99
	if !maps.Equal(saved.Timeouts, legacy.Timeouts) || !maps.Equal(saved.Retention, want) || saved.AllowPrivateUpstreams || saved.Revision == retention.Revision || mustSettings(t, s, "").Revision != saved.Revision {
		t.Fatalf("timeout save: %+v", saved)
	}
}

func TestSettingsRejectEmptyAndInvalidWrites(t *testing.T) {
	s := testServer(t, testStore(t))
	before := mustSettings(t, s, "")
	for _, body := range []string{
		`{}`, `{"timeouts":{}}`, `{"timeouts":{"total":99}}`, `{"timeouts":{"typo":1}}`,
		`{"retention":{}}`, `{"retention":{"metadata_days":0}}`, `{"timeouts":{"connect":3601}}`,
		`{"revision":null,"allow_private_upstreams":true}`, `{"revision":"","timeouts":{"connect":18}}`,
		`{"timeouts":{"connect":null}}`, `{"timeouts":null,"allow_private_upstreams":false}`,
		fmt.Sprintf(`{"revision":%q}`, before.Revision),
	} {
		if w := requestSettings(s, body); w.Code != 400 {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	if got := mustSettings(t, s, ""); got.Revision != before.Revision {
		t.Fatalf("invalid writes changed settings: %+v", got)
	}
}

func raceSettingsWrites(t *testing.T, first, second *Server, body string) settingsResult {
	t.Helper()
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, s := range []*Server{first, second} {
		go func() {
			<-start
			results <- requestSettings(s, body)
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a.Code == 409 {
		a, b = b, a
	}
	var saved settingsResult
	if a.Code != 200 || b.Code != 409 || !strings.Contains(b.Body.String(), `"code":"config_conflict"`) || json.Unmarshal(a.Body.Bytes(), &saved) != nil {
		t.Fatalf("concurrent writes: %d %s, %d %s", a.Code, a.Body.String(), b.Code, b.Body.String())
	}
	return saved
}

func TestSettingsConcurrentWritersAcrossServers(t *testing.T) {
	// Both handlers publish a consistent response for the same store.
	store := testStore(t)
	first, second := testServer(t, store), testServer(t, store)
	before := mustSettings(t, first, "")
	body := fmt.Sprintf(`{"revision":%q,"retention":{"metadata_days":73}}`, before.Revision)
	saved := raceSettingsWrites(t, first, second, body)
	if saved.Retention["metadata_days"] != 73 || saved.Revision == before.Revision || saved.Revision != mustSettings(t, second, "").Revision {
		t.Fatalf("concurrent retention save: %+v", saved)
	}
}

func TestSettingsRuntimeOnlyConcurrentWrites(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	s.gateway.setAllowPrivate(false)
	before := mustSettings(t, s, "")
	persisted := mustConfigRevision(t, store)
	body := fmt.Sprintf(`{"revision":%q,"allow_private_upstreams":true}`, before.Revision)
	saved := raceSettingsWrites(t, s, s, body)
	if !saved.AllowPrivateUpstreams || saved.Revision == before.Revision || saved.Revision != mustSettings(t, s, "").Revision || persisted != mustConfigRevision(t, store) {
		t.Fatalf("runtime-only save: %+v", saved)
	}
}
