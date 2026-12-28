package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestChatMessagePresenceAndOpaqueExtensions(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{`{"ROLE":"user"}`, `{"role":"user"}`},
		{`{"RoLE":"assistant","cOnTeNt":null,"TOOL_CALLS":null,"tool_call_id":"","namE":""}`, `{"content":null,"name":"","role":"assistant","tool_call_id":"","tool_calls":null}`},
		{`{"role":"assistant","content":"","tool_calls":[]}`, `{"content":"","role":"assistant","tool_calls":[]}`},
		{`{"role":"assistant","content":"one","Content":"two","thought_signature":{"x":9007199254740993}}`, `{"content":"two","role":"assistant","thought_signature":{"x":9007199254740993}}`},
		{`{"role":"assistant","tool_calls":[{"id":"a","type":"function","signature":7,"function":{"arguments":"{}","name":"f","extension":[null,false,9007199254740993]}}]}`, `{"role":"assistant","tool_calls":[{"function":{"arguments":"{}","extension":[null,false,9007199254740993],"name":"f"},"id":"a","signature":7,"type":"function"}]}`},
	} {
		var m ChatMessage
		if err := json.Unmarshal([]byte(test.input), &m); err != nil {
			t.Fatal(err)
		}
		// Aliases injected by an adapter must also lose to absent or normalized typed fields.
		m.Extensions["nAme"] = json.RawMessage(`"unverified"`)
		m.Extensions["cOntent"] = json.RawMessage(`"unverified"`)
		if len(m.ToolCalls) > 0 {
			m.ToolCalls[0].Extensions["iD"] = json.RawMessage(`"unverified"`)
			m.ToolCalls[0].Function.Extensions["argUMENTS"] = json.RawMessage(`"unverified"`)
		}
		for range 2 {
			encoded, err := json.Marshal(m)
			if err != nil || string(encoded) != test.want {
				t.Fatalf("message = %s, want %s (%v)", encoded, test.want, err)
			}
		}
	}
}

func TestChatMessageAliasNeverBypassesProjection(t *testing.T) {
	for _, key := range []string{"MeSSages", "MESSAGES", "meſſages"} {
		raw := []byte(`{"model":"mock","` + key + `":[{"role":"user","content":"unverified-duplicate"}],"messages":[{"role":"user","content":"checked"}],"ext":9007199254740993}`)
		in, err := ValidateChatRequest(raw)
		if err != nil {
			t.Fatal(err)
		}
		if len(in.Raw["messages"]) == 0 || len(in.Raw[key]) == 0 {
			t.Fatal("standalone validation lost original fields")
		}
		r := Route{ProviderProtocol: ProtocolOpenAI, ProviderBaseURL: "https://mock.invalid/v1", UpstreamModel: "mock", ProviderAPIKey: "synthetic"}
		req, _, err := NewOpenAIAdapter().BuildChatRequest(context.Background(), r, in)
		if err != nil {
			t.Fatal(err)
		}
		wire, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range [][]byte{wire, redactedPromptJSON(in)} {
			if bytes.Contains(b, []byte("unverified-duplicate")) || !bytes.Contains(b, []byte("checked")) || !bytes.Contains(b, []byte("9007199254740993")) {
				t.Fatal("unverified alias forwarded or extension lost")
			}
			var top map[string]json.RawMessage
			if err := json.Unmarshal(b, &top); err != nil {
				t.Fatal(err)
			}
			for k := range top {
				if k != "messages" && strings.EqualFold(k, "messages") {
					t.Fatal("duplicate messages retained")
				}
			}
		}
	}
}
