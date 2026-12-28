package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

const memorySettingKey = "memory_limit_mib"

// Absence in an older patch or partial import preserves the machine's policy.
// An explicit zero restores automatic sizing. JSON null would be ambiguous.
type memorySetting struct {
	value int64
	set   bool
}

func (m *memorySetting) UnmarshalJSON(raw []byte) error {
	var value *int64
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return errors.New("memory_limit_mib must be an integer")
	}
	*m = memorySetting{value: *value, set: true}
	return nil
}
func (m memorySetting) MarshalJSON() ([]byte, error) { return strconv.AppendInt(nil, m.value, 10), nil }
func (m memorySetting) validate() error {
	if m.set && m.value != 0 && (m.value < 32 || m.value > 1<<20) {
		return errors.New("memory_limit_mib must be zero or between 32 and 1048576")
	}
	return nil
}

// A store may be used by several local handlers. Subscribe under the same
// lock used for post-commit publication so opening a server cannot miss a
// concurrent save. No DB traffic or controller replacement on admission.
func (s *Store) newMemoryController(opts admission.Options) *admission.Manager {
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	opts.LimitMiB = s.limitMiB
	m := admission.New(opts)
	if s.controllers == nil {
		s.controllers = make(map[*admission.Manager]struct{})
	}
	s.controllers[m] = struct{}{}
	return m
}

func (s *Store) closeMemoryController(m *admission.Manager) {
	s.runtimeMu.Lock()
	delete(s.controllers, m)
	s.runtimeMu.Unlock()
	m.Close()
}

// A lightweight, authenticated snapshot. In particular it does not execute
// the full database integrity check used by the system maintenance screen.
func (s *Server) adminMemory(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.memory.Snapshot())
}
