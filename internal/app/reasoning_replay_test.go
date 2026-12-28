package app

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestReasoningReplayAuditMatchesEncodedWire(t *testing.T) {
	long := strings.Repeat("a", 1<<16)
	for _, test := range []struct {
		name        string
		body        any
		emptyReplay bool
	}{
		{"plain", map[string]any{"messages": long, "nested": map[string]any{"reasoning_effort": "high"}}, true},
		{"opaque", map[string]json.RawMessage{"messages": json.RawMessage(`["` + long + `"]`)}, true},
		{"forced", map[string]any{"messages": long, "reasoning_effort": "high"}, false},
		{"dotted", map[string]any{"messages": long, "thinking.type": "enabled"}, false},
		{"deep", map[string]any{"messages": long, "request": map[string]any{"generationConfig": map[string]any{"thinkingConfig": map[string]any{"thinkingLevel": "high"}}}}, false},
		{"container", map[string]any{"messages": long, "reasoning": nil}, false},
		{"small", map[string]any{"messages": "small"}, false},
		{"non-map", json.RawMessage(`{"messages":"` + long + `","reasoning_effort":"medium"}`), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			req, err := jsonRequest(t.Context(), http.MethodPost, "https://synthetic.invalid", test.body)
			if err != nil {
				t.Fatal(err)
			}
			defer req.Body.Close()
			audit := beginReasoningAttempt(ChatRequest{}, Route{})
			captureReasoningAttempt(audit, req)
			wire, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			replay, err := req.GetBody()
			if err != nil {
				t.Fatal(err)
			}
			defer replay.Close()
			if _, mutable := replay.(interface{ Reset([]byte) }); mutable {
				t.Fatal("replay marker exposes Reset")
			}
			if _, ok := replay.(noReasoningReplay); ok != test.emptyReplay {
				t.Fatal("wrong audit path")
			}
			again, err := io.ReadAll(replay)
			if err != nil || !bytes.Equal(again, wire) || req.ContentLength != int64(len(wire)) {
				t.Fatal("audit altered body")
			}
			expected, parseErr := readReasoningParameters(bytes.NewReader(wire))
			if parseErr != nil {
				if audit.CaptureState != "unavailable" || audit.DispatchState != "not_sent" {
					t.Fatal("invalid control container accepted")
				}
			} else if audit.CaptureState != "captured" || audit.DispatchState != "prepared" || !reflect.DeepEqual(audit.Parameters, expected) {
				t.Fatalf("capture differs from encoded body, got %v want %v", audit.Parameters, expected)
			}
			req.GetBody = func() (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader(`{"reasoning_effort":"low"}`)), nil
			}
			changed := beginReasoningAttempt(ChatRequest{}, Route{ProviderProtocol: ProtocolOpenAI})
			captureReasoningAttempt(changed, req)
			if changed.Parameters["reasoning_effort"] != "low" || forcedReasoningMatches(ChatRequest{ReasoningForced: true, ReasoningEffort: "high"}, changed) {
				t.Fatal("stale verification after adapter replaced replay")
			}
		})
	}
	for path := range reasoningParameterPaths {
		root, _, _ := strings.Cut(path, ".")
		if knownEmptyReasoning(map[string]any{path: true}) || knownEmptyReasoning(map[string]json.RawMessage{root: nil}) {
			t.Fatalf("control candidate %s omitted", path)
		}
	}
}

func TestTypedPartsProjectionMatchesWire(t *testing.T) {
	for i, parts := range [][]ChatContentPart{
		nil, {}, {{Type: "text", Text: "&中文"}}, {{Type: "text"}}, {{Type: "text", Text: string([]byte{0xff})}},
		{{Type: "text", Text: "t"}, {Type: "image_url", ImageURL: &ChatImageURL{URL: "data:image/png;base64,YQ==", Detail: "high"}}},
		{{Type: "input_image", ImageURL: &ChatImageURL{URL: " url ", Detail: " HIGH "}}},
		{{Type: "input_audio", InputAudio: &ChatInputAudio{Data: "YQ==", Format: "wav"}}},
		{{Type: "Input_Audio", InputAudio: &ChatInputAudio{Data: "YQ==", Format: " MP3 "}}},
		{{Type: "input_audio"}, {Type: "text", Text: "test"}}, {{Type: "image_url", ImageURL: &ChatImageURL{}}},
		{{Type: "text", Text: "t", ImageURL: &ChatImageURL{URL: "ignored"}}},
	} {
		wire, err := json.Marshal(parts)
		if err != nil {
			t.Fatal(err)
		}
		want, _, wantErr := parseChatContent(json.RawMessage(wire))
		got, _, gotErr := parseChatContent(parts)
		if (wantErr != nil) != (gotErr != nil) || !reflect.DeepEqual(want, got) {
			t.Errorf("case %d: typed projection %v/%v, wire %v/%v", i, got, gotErr, want, wantErr)
		}
	}
}

type deletingMarshaler struct{ parent map[string]any }

func (d deletingMarshaler) MarshalJSON() ([]byte, error) {
	delete(d.parent, "reasoning_effort")
	return []byte(`"placeholder"`), nil
}
func TestReasoningReplayUsesEncodedKeys(t *testing.T) {
	body := map[string]any{"messages": strings.Repeat("x", 65536), "reasoning_effort": "low"}
	body["z"] = deletingMarshaler{body}
	req, err := jsonRequest(t.Context(), http.MethodPost, "https://synthetic.invalid", body)
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	audit := beginReasoningAttempt(ChatRequest{}, Route{})
	captureReasoningAttempt(audit, req)
	if audit.Parameters["reasoning_effort"] != "low" {
		t.Fatal("control on the wire lost after nested marshaler changed the input")
	}
}
