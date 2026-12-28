package app

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
)

func TestOutboundProjectionCanonicalMessages(t *testing.T) {
	in := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":[{"type":"input_text","text":"validated"}]}],"messages_extra":{"id":9007199254740993}}`)
	for _, key := range []string{"MESSAGES", "Messages", "meſſages"} {
		in.Raw[key] = json.RawMessage(`[{"role":"user","content":"unvalidated"}]`)
	}
	before := mustOfficialTestJSON(t, in.Raw)
	for _, base := range []string{"https://api.openai.com/v1", "https://compatible.invalid/v1"} {
		body, _ := officialTestWire(t, officialTestRoute(base, "up"), in)
		for key := range body {
			if key != "messages" && strings.EqualFold(key, "messages") {
				t.Errorf("forwarded unvalidated %q", key)
			}
		}
		if string(body["messages"]) != mustOfficialTestJSON(t, in.Messages) || !strings.Contains(string(body["messages"]), `"content":"validated"`) ||
			string(body["messages_extra"]) != `{"id":9007199254740993}` {
			t.Fatal("typed messages or unrelated extension changed")
		}
	}
	if mustOfficialTestJSON(t, in.Raw) != before {
		t.Fatal("rewrote caller's raw fields")
	}
}

func TestOutboundProjectionToolValues(t *testing.T) {
	const tool = `{"type":"function","function":{"name":"lookup","parameters":{"const":9007199254740993}},"signature":"opaque"}`
	const choice = `{"type":"function","function":{"name":"lookup"}}`
	for _, fields := range []string{"", `,"tools":null,"tool_choice":null`, `,"tools":[],"tool_choice":"auto"`, `,"tools":[` + tool + `],"tool_choice":` + choice} {
		in := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"x"}]`+fields+`}`)
		wantTools, wantChoice := string(in.Raw["tools"]), string(in.Raw["tool_choice"])
		if len(in.Tools) != 0 {
			// The typed version can differ after an adapter conversion.
			in.Raw["tools"], in.Raw["tool_choice"] = json.RawMessage("[]"), json.RawMessage("null")
		}
		for _, base := range []string{"https://api.openai.com/v1", "https://compatible.invalid/v1"} {
			wire, _ := officialTestWire(t, officialTestRoute(base, "up"), in)
			if string(wire["tools"]) != wantTools || string(wire["tool_choice"]) != wantChoice {
				t.Fatalf("tool data changed: %s / %s", wire["tools"], wire["tool_choice"])
			}
		}
	}
}

func TestOutboundProjectionConcurrentAttempts(t *testing.T) {
	in := auditRequest(t, `{"model":"m","stream":true,"stream_options":{"custom":true},"reasoning_effort":"high","max_tokens":11,"temperature":0.5,"messages":[{"role":"user","content":"hi","signature":{"id":9007199254740993}}]}`)
	snapshot := func() string { return mustOfficialTestJSON(t, []any{in, in.Raw}) }
	before := snapshot()
	wantMessages := mustOfficialTestJSON(t, in.Messages)
	adapter := NewOpenAIAdapter()
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			route := officialTestRoute("https://compatible.invalid/v1", "up")
			input := in
			wantEffort, wantOptions, wantMax, wantTemp := `"high"`, `{"custom":true}`, "max_tokens", "0.5"
			switch i % 3 {
			case 1:
				route = officialTestRoute("https://api.openai.com/v1", "gpt-6.1-terra")
				route.ReasoningEffortMap = map[string]string{"high": "medium"}
				input, _ = mapReasoningEffortForRoute(input, route)
				wantEffort, wantOptions, wantMax, wantTemp = `"medium"`, `{"custom":true,"include_usage":true}`, "max_completion_tokens", ""
			case 2:
				input = withoutReasoningEffort(input)
				input.Stream = false
				delete(input.Raw, "stream_options")
				wantEffort, wantOptions = "", ""
			}
			req, _, err := adapter.BuildChatRequest(t.Context(), route, input)
			if err != nil {
				t.Error(err)
				return
			}
			defer req.Body.Close()
			body, err := io.ReadAll(req.Body)
			if err != nil || int64(len(body)) != req.ContentLength || req.GetBody == nil {
				t.Error("missing or unreadable HTTP body")
				return
			}
			replay, err := req.GetBody()
			if err != nil {
				t.Error(err)
				return
			}
			defer replay.Close()
			repeated, err := io.ReadAll(replay)
			if err != nil || !bytes.Equal(repeated, body) {
				t.Error("wire changed on replay")
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(body, &fields) != nil || string(fields["messages"]) != wantMessages ||
				string(fields["reasoning_effort"]) != wantEffort || string(fields["stream_options"]) != wantOptions ||
				string(fields[wantMax]) != "11" || string(fields["temperature"]) != wantTemp ||
				(string(fields["stream"]) == "true") != input.Stream {
				t.Errorf("attempt %d mutated sibling fields: %s", i, body)
			}
		})
	}
	wg.Wait()
	if before != snapshot() {
		t.Fatal("attempts mutated caller input")
	}
}

func TestOutboundProjectionRawMapOwnership(t *testing.T) {
	backing := json.RawMessage("12345")
	original := map[string]json.RawMessage{"n": backing[:3], "empty": {}, "flag": json.RawMessage("true")}
	projected := cloneRawMap(original)
	value := projected["n"]
	if cap(value) != len(value) || &value[0] != &backing[0] || projected["empty"] != nil {
		t.Fatal("raw fields must share immutable bytes with no spare capacity and preserve nil semantics")
	}
	projected["n"] = append(value, '9')
	delete(projected, "flag")
	independent := cloneRaw(original["n"])
	independent[0] = '4'
	if string(backing) != "12345" || string(original["flag"]) != "true" {
		t.Fatal("raw map operations changed the original")
	}
}
