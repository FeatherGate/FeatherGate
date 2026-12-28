package gatewaycmd

import (
	"bytes"
	"log"
	"strings"
	"testing"
)

func TestRetiredMemoryOptionsWarnWithoutValues(t *testing.T) {
	keys := map[string]bool{"GATEWAY_CHAT_READ_PARSE_SLOTS": true, "GATEWAY_CHAT_ADMISSION_WAITERS": true, "GATEWAY_CHAT_ADMISSION_WAIT_MS": true, "GATEWAY_CHAT_REQUEST_RESOURCE_MIB": true, "GATEWAY_CHAT_AGGREGATE_RESOURCE_MIB": true}
	var b bytes.Buffer
	logger := log.New(&b, "", 0)
	warnRetiredAdmissionSettings(func(k string) (string, bool) { return "invalid-must-not-log", keys[k] }, logger)
	for k := range keys {
		if !strings.Contains(b.String(), k) {
			t.Errorf("missing warning for %s", k)
		}
	}
	if strings.Contains(b.String(), "invalid-must-not-log") || strings.Count(b.String(), "memory limit") != len(keys) {
		t.Fatal("warning needs migration guidance without old values")
	}
	b.Reset()
	warnRetiredAdmissionSettings(func(string) (string, bool) { return "", false }, logger)
	if b.Len() != 0 {
		t.Fatal("warned about unset variables")
	}
}
