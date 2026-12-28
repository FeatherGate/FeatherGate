package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

func useMemoryLimit(t testing.TB, s *Server, mib int64) *admission.Manager {
	t.Helper()
	s.store.closeMemoryController(s.memory)
	s.memory = s.store.newMemoryController(admission.Options{Sampler: func() admission.Sample { return admission.Sample{} }})
	s.memory.SetLimit(mib)
	return s.memory
}
func admissionAPIError(t testing.TB, err error, status int, code string) {
	t.Helper()
	var api *APIError
	if !errors.As(memoryError(err), &api) || api.Status != status || api.Code != code {
		t.Fatalf("want %d/%s got %v", status, code, err)
	}
}
func waitMemory(t testing.TB, f func() bool) {
	t.Helper()
	end := time.Now().Add(4 * time.Second)
	for time.Now().Before(end) {
		if f() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("memory state did not converge")
}

func TestMemoryChatToolReservation(t *testing.T) {
	m := admission.New(admission.Options{LimitMiB: 64, Sampler: func() admission.Sample { return admission.Sample{} }})
	defer m.Close()
	openAI := Route{ProviderProtocol: ProtocolOpenAI}
	anthropic := Route{ProviderProtocol: ProtocolAnthropic}
	gemini := Route{ProviderProtocol: ProtocolGemini}
	tools := ChatRequest{Stream: true, Tools: []json.RawMessage{json.RawMessage(`{"type":"function"}`)}}
	history := ChatRequest{Stream: true, Messages: []ChatMessage{{Role: "tool", ToolCallID: "call-1"}}}
	calls := ChatRequest{Stream: true, Messages: []ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{{ID: "call-1"}}}}}
	choice := ChatRequest{Stream: true, ToolChoice: json.RawMessage(`"none"`)}
	const base, extra = 256 << 10, 2 * admission.MiB
	for _, tc := range []struct {
		name   string
		req    ChatRequest
		routes []Route
		want   int64
	}{
		{"declared", tools, []Route{openAI}, base},
		{"history", history, []Route{openAI}, base},
		{"assistant-calls", calls, []Route{openAI}, base},
		{"choice", choice, []Route{openAI, openAI}, 2 * base},
		{"anthropic", tools, []Route{anthropic}, base + extra},
		{"mixed-history", history, []Route{anthropic, openAI}, 2*base + extra},
		{"mixed-choice", choice, []Route{openAI, anthropic}, 2*base + extra},
		{"gemini", tools, []Route{openAI, gemini}, 2*base + extra + 4*admission.MiB},
		{"unknown", tools, []Route{openAI, {ProviderProtocol: "custom"}}, 2*base + extra},
		{"unset", tools, []Route{{}}, base + extra},
		{"empty", tools, nil, base + extra},
		{"plain-mixed", ChatRequest{Stream: true}, []Route{openAI, anthropic}, 2 * base},
		{"nonstream", ChatRequest{Tools: tools.Tools}, []Route{openAI}, admission.ResponsePlan().Growth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(save, playground bool, want int64) {
				t.Helper()
				ticket, err := m.Begin(t.Context(), admission.Decode, admission.Plan{})
				if err != nil {
					t.Fatal(err)
				}
				defer ticket.Release()
				if err := admitChatExecution(t.Context(), ticket, tc.req, admission.Plan{}, save, playground, tc.routes); err != nil {
					t.Fatal(err)
				}
				if got := m.Snapshot().ReservedBytes; got != want {
					t.Fatalf("reserved %d bytes, want %d", got, want)
				}
			}
			check(false, false, tc.want)
			check(true, false, tc.want+2*contentLogLimit)
			check(false, true, tc.want+2*playgroundPreviewBytes)
		})
	}
}

func TestMemoryLongHistoryKeepsOrderToolsAndExtensions(t *testing.T) {
	var body bytes.Buffer
	body.Grow(3400000)
	body.WriteString("{\"model\":\"synthetic\",\"messages\":[")
	for i := 0; i < 99996; i++ {
		if i > 0 {
			body.WriteByte(',')
		}
		if i == 0 {
			body.WriteString("{\"role\":\"user\",\"content\":\"a\",\"trace\":{\"keep\":[true,1,\"x\"]}}")
		} else if i%2 == 0 {
			body.WriteString("{\"role\":\"user\",\"content\":\"a\"}")
		} else {
			body.WriteString("{\"role\":\"assistant\",\"content\":\"b\"}")
		}
	}
	body.WriteString(",{\"role\":\"assistant\",\"tool_calls\":[{\"id\":\"call_synthetic\",\"type\":\"function\",\"function\":{\"name\":\"synthetic_tool\",\"arguments\":\"{}\"}}]},{\"role\":\"tool\",\"tool_call_id\":\"call_synthetic\",\"content\":\"synthetic result\"},{\"role\":\"user\",\"content\":\"continue\"},{\"role\":\"assistant\",\"content\":\"done\"}],\"client_extension\":{\"keep\":true}}")
	raw := body.Bytes()
	req, err := ValidateChatRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Messages) != 100000 {
		t.Fatal("message count changed")
	}
	for i := 0; i < 99996; i++ {
		role, content := "user", "a"
		if i%2 != 0 {
			role, content = "assistant", "b"
		}
		if req.Messages[i].Role != role || req.Messages[i].Content != content {
			t.Fatalf("message%d changed order/content", i)
		}
	}
	if req.Messages[99997].Role != "tool" || req.Messages[99997].ToolCallID != "call_synthetic" {
		t.Fatal("tool relationship changed")
	}
	first, err := json.Marshal(req.Messages[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(first, []byte("\"trace\"")) || !bytes.Equal(req.Raw["client_extension"], []byte("{\"keep\":true}")) {
		t.Fatal("extension lost")
	}
	for _, count := range []int{1004, 10000} {
		tiny := []byte("{\"model\":\"synthetic\",\"messages\":[" + strings.Repeat("{\"role\":\"user\",\"content\":\"x\"},", count-1) + "{\"role\":\"user\",\"content\":\"x\"}]}")
		got, err := ValidateChatRequest(tiny)
		if err != nil || len(got.Messages) != count {
			t.Fatalf("valid history%d rejected", count)
		}
	}
	for _, raw := range []string{"{\"model\":\"synthetic\",\"messages\":[]}", "{\"model\":\"synthetic\",\"messages\":[{\"role\":\"bad\",\"content\":\"x\"}]}", "{\"model\":\"synthetic\",\"messages\":[{\"role\":\"tool\",\"content\":\"x\"}]}"} {
		_, err := ValidateChatRequest([]byte(raw))
		admissionAPIError(t, err, 400, "invalid_messages")
	}
	_, err = ValidateChatRequest([]byte("{\"model\":\"synthetic\",\"messages\":[{\"role\":\"user\",\"content\":1e99999}]}"))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 400 {
		t.Fatal("unrepresentable typed number did not remain400")
	}
	runtime.KeepAlive(req)
}
