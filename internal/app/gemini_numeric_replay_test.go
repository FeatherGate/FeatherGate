package app

import (
	"context"
	"io"
	"strings"
	"testing"
)

// Clients may parse and re-serialize visible arguments while retaining opaque
// signed parts. Numeric spelling can change without changing the exact value.
func TestReviewerGeminiEquivalentNumericReplay(t *testing.T) {
	for _, pair := range [][2]string{
		{"1.0", "1"},
		{"1e3", "1000"},
		{"9007199254740993.0", "9007199254740993"},
		{"-0.00e12", "0"},
		{"0.0012300", "123e-5"},
	} {
		t.Run(pair[0]+"_to_"+pair[1], func(t *testing.T) {
			message := geminiDecodedAssistant(t, `{"candidates":[{"index":0,"content":{"parts":[{"thoughtSignature":"synthetic-signature","functionCall":{"name":"lookup","args":{"n":`+pair[0]+`}}}]},"finishReason":"STOP"}]}`)
			message.ToolCalls[0].Function.Arguments = `{"n":` + pair[1] + `}`
			request := ChatRequest{Model: "m", Messages: []ChatMessage{{Role: "user", Content: "lookup"}, message, {Role: "tool", ToolCallID: message.ToolCalls[0].ID, Content: `{"found":true}`}}}
			built, _, err := NewGeminiAdapter().BuildChatRequest(context.Background(), Route{UpstreamModel: "gemini-2.5-flash"}, request)
			if err != nil {
				t.Fatalf("equivalent numeric argument rejected: %v", err)
			}
			body, err := io.ReadAll(built.Body)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), `"n":`+pair[0]) {
				t.Fatalf("native signed part was changed: %s", body)
			}
		})
	}
}

func TestGeminiJSONEqualityPreservesExactNumericValues(t *testing.T) {
	for _, test := range []struct {
		name, a, b string
		want       bool
	}{
		{"decimal", `1.0`, `1`, true},
		{"exponent", `1e3`, `1000`, true},
		{"negative", `-12.30e1`, `-123`, true},
		{"zero", `-0e-1000000`, `0.000`, true},
		{"large integer", `9007199254740993`, `9007199254740993.0`, true},
		{"adjacent large integers", `9007199254740993`, `9007199254740992`, false},
		{"large fractional precision", `9007199254740993.0000000000000001`, `9007199254740993`, false},
		{"nested", `{"x":[1.0,{"n":1e3}],"y":null}`, `{"y":null,"x":[1,{"n":1000}]}`, true},
		{"missing key differs from null", `{"x":null}`, `{"y":null}`, false},
		{"array order", `[1,2]`, `[2,1]`, false},
		{"number differs from string", `1`, `"1"`, false},
		{"different signs", `-1`, `1`, false},
		{"bounded positive exponent", `10e999999`, `1e1000000`, true},
		{"bounded negative exponent", `1e-1000000`, `10e-1000000`, false},
		{"excess positive exponent", `1e1000001`, `1e1000001`, false},
		{"excess negative exponent", `1e-1000001`, `1e-1000001`, false},
		{"overflowing exponent", `1e999999999999999999999`, `1e999999999999999999999`, false},
		{"excess exponent on zero", `0e999999999999999999999`, `0`, false},
		{"invalid JSON", `01`, `1`, false},
		{"trailing data", `1 2`, `1`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := geminiJSONEqual([]byte(test.a), []byte(test.b)); got != test.want {
				t.Fatalf("comparison=%v, want=%v", got, test.want)
			}
		})
	}
}

func TestGeminiSignedReplayRejectsChangedLargeInteger(t *testing.T) {
	message := geminiDecodedAssistant(t, `{"candidates":[{"content":{"parts":[{"thoughtSignature":"synthetic-signature","functionCall":{"name":"lookup","args":{"n":9007199254740993}}}]},"finishReason":"STOP"}]}`)
	message.ToolCalls[0].Function.Arguments = `{"n":9007199254740992}`
	if _, err := geminiReplayForMessage(message); err == nil {
		t.Fatal("distinct integers beyond float64 precision matched signed history")
	}
}
