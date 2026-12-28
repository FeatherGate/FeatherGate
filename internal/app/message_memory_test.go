package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// These two oracles keep the full two-pass decoder and sorted map encoder
// used before the text-only shortcut. Compare the typed view as well as bytes.
func referenceMessageDecode(raw []byte) (ChatMessage, error) {
	type wire ChatMessage
	var v wire
	if err := json.Unmarshal(raw, &v); err != nil {
		return ChatMessage{}, err
	}
	var ext map[string]json.RawMessage
	if err := json.Unmarshal(raw, &ext); err != nil {
		return ChatMessage{}, err
	}
	if ext == nil {
		return ChatMessage{}, fmt.Errorf("message or tool must be an object")
	}
	for key := range ext {
		switch typedField(key, messageFields) {
		case "role":
		case "content":
			v.present.content = true
		case "name":
			v.present.name = true
		case "tool_calls":
			v.present.toolCalls = true
		case "tool_call_id":
			v.present.toolCallID = true
		default:
			continue
		}
		delete(ext, key)
	}
	v.Extensions = ext
	return ChatMessage(v), nil
}

func referenceMessageEncode(m ChatMessage) ([]byte, error) {
	fields := extensionFields(m.Extensions, messageFields)
	fields["role"] = m.Role
	if m.Content != nil || m.present.content {
		fields["content"] = m.Content
	}
	if m.Name != "" || m.present.name {
		fields["name"] = m.Name
	}
	if m.ToolCallID != "" || m.present.toolCallID {
		fields["tool_call_id"] = m.ToolCallID
	}
	if len(m.ToolCalls) > 0 || m.present.toolCalls {
		fields["tool_calls"] = m.ToolCalls
	}
	return json.Marshal(fields)
}

func TestMessageMemoryEquivalence(t *testing.T) {
	checkError := func(got, want error, raw []byte) {
		t.Helper()
		if reflect.TypeOf(got) != reflect.TypeOf(want) || got != nil && got.Error() != want.Error() {
			t.Fatalf("%q: error %T %v, want %T %v", raw, got, got, want, want)
		}
	}
	checkWire := func(m ChatMessage) {
		t.Helper()
		want, refErr := referenceMessageEncode(m)
		got, err := m.MarshalJSON()
		checkError(err, refErr, want)
		if !bytes.Equal(got, want) {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
	check := func(raw string) {
		t.Helper()
		data := []byte(raw)
		want, refErr := referenceMessageDecode(data)
		// A failed unmarshal must leave a reused receiver untouched.
		before := ChatMessage{Role: "previous", Content: "unchanged", Name: "old"}
		got := before
		err := got.UnmarshalJSON(data)
		checkError(err, refErr, data)
		if err != nil {
			if !reflect.DeepEqual(got, before) {
				t.Fatalf("modified receiver on %s", raw)
			}
			return
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %#v, want %#v", raw, got, want)
		}
		checkWire(got)
		// Presence matters after normalization. Extensions stay writable, and
		// reserved aliases injected after the decode cannot override typed data.
		got.Content = nil
		got.Extensions["cOnTeNt"] = json.RawMessage(`"reserved"`)
		got.Extensions["ROLE"] = json.RawMessage(`"reserved"`)
		got.Extensions["MiXeD"] = json.RawMessage(`{"n":9007199254740993}`)
		checkWire(got)
	}
	for _, role := range []string{`"role"`, `"RoLe"`, `"r\u006fle"`} {
		for _, content := range []string{`"content"`, `"CONTENT"`, `"co\u006Etent"`} {
			for _, value := range []string{`""`, `"line\n\t\"\\end"`, `"<&>\u2028\u2029"`, `"中文🙂"`, `"key: value"`, `"\ud800"`, `null`, `[]`, `[{"type":"text","text":"body"}]`} {
				check(`{` + role + `:"user",` + content + `:` + value + `}`)
				check(`{ ` + content + ` : ` + value + `, ` + role + ` : "user" }`)
			}
		}
	}
	for _, raw := range []string{
		`{}`, `null`, `[]`, `42`, `{"role":"user"}`, `{"content":"text"}`, `{"role":"user","c_ontent":"extra"}`,
		`{"role":"user","content":"body","extension":false,"ExtEnsion":{"v":1e+09}}`,
		`{"role":"user","content":"x","e\u0078t":"a","ext":"b","ExT":null}`,
		`{"role":"user","content":"old","Content":"new","ROLE":"assistant"}`,
		`{"role":"user","content":"a","content":null,"tool_calls":null,"tool_call_id":"","name":""}`,
		`{"role":"assistant","content":"text","Name":null,"TOOL_CALLS":[]}`,
		`{"role":"assistant","content":"text","name":""}`,
		`{"role":"assistant","content":"text","tool_call_id":""}`,
		`{"role":"assistant","content":"text","tool_calls":[]}`,
		`{"role":"assistant","content":"text","TOOL_CALLS":null}`,
		`{"role":"assistant","content":"text","tool_callſ":null}`,
		`{"role":"user","content":"text","extra":null}`,
		`{"RoLe":"user","Content":"text","ExTra":false}`,
		`{"role":"assistant","content":"text","tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]}`,
		`{"role":"assistant","tool_calls":[{"id":"a","type":"function","sig":1,"function":{"name":"f","arguments":"{}","PrIvAtE":true}}]}`,
		`{"role":5,"tool_calls":"bad"}`, `{"role":"user","content":"x","name":42}`, `{"role":1,"ROLE":"user","content":"x"}`,
		`{"tool_calls":[{"function":{"arguments":false}}],"role":5}`, `{"role":"user","content":1e500}`,
		`{"role":"user","content":"x"}[]`, `{"role":"user","content":"x",}`,
		"{\"role\":\"user\",\"content\":\"\xff\"}",
	} {
		check(raw)
	}
	checkWire(ChatMessage{Role: "user", Content: "programmatic"})
	checkWire(ChatMessage{Role: "user", Content: "value", Name: "added"})
	checkWire(ChatMessage{Role: "tool", Content: "result", ToolCallID: "id"})
	checkWire(ChatMessage{Role: "assistant", Content: "", ToolCalls: []ToolCall{{ID: "id", Type: "function"}}})
	checkWire(ChatMessage{Role: "user", Content: "text", Extensions: map[string]json.RawMessage{"other": []byte("{")}})
}

func BenchmarkPlainMessageRoundTrip(b *testing.B) {
	for _, size := range []int{12, 180, 4096} {
		raw := []byte(`{"content":"` + strings.Repeat("x", size) + `","role":"user"}`)
		for _, variant := range []string{"reference", "current"} {
			b.Run(fmt.Sprintf("%s/%d", variant, size), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					var m ChatMessage
					var out []byte
					var err error
					if variant == "reference" {
						m, err = referenceMessageDecode(raw)
						if err == nil {
							out, err = referenceMessageEncode(m)
						}
					} else {
						err = m.UnmarshalJSON(raw)
						if err == nil {
							out, err = m.MarshalJSON()
						}
					}
					if err != nil || !bytes.Equal(out, raw) {
						b.Fatal("round trip failed")
					}
				}
			})
		}
	}
}
