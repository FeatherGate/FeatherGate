package app

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// Original estimators retained only as a compatibility oracle.
func estimateTokens(text string) int64 {
	runes := int64(len([]rune(text)))
	if runes == 0 {
		return 0
	}
	return (runes + 3) / 4
}

func usageOrEstimate(u Usage, input, output string) Usage {
	if u.InputTokens != nil && u.OutputTokens != nil {
		if u.Quality == "" {
			u.Quality = "real"
		}
		return u
	}
	u.InputTokens = int64ptr(estimateTokens(input))
	u.OutputTokens = int64ptr(estimateTokens(output))
	u.Quality = "estimated"
	return u
}

func adapterInputText(messages []ChatMessage) string {
	var b strings.Builder
	for _, m := range messages {
		if s, ok := contentText(m.Content); ok {
			b.WriteString(s)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func messagesText(messages []ChatMessage) string {
	var b strings.Builder
	for _, m := range messages {
		b.WriteString(m.Role)
		b.WriteByte(':')
		if s, ok := contentText(m.Content); ok {
			b.WriteString(s)
		}
		for _, tc := range m.ToolCalls {
			b.WriteString(tc.Function.Name)
			b.WriteString(tc.Function.Arguments)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func TestRetentionMessageEstimatesMatchOriginal(t *testing.T) {
	messages := []ChatMessage{
		{Role: "user", Content: ""},
		{Role: "assistant", Content: nil, ToolCalls: []ToolCall{{Function: ToolFunctionCall{Name: "lookup", Arguments: `{"n":9007199254740993,"city":"北京"}`}}}},
		{Role: "tool", Content: "☃️結果"},
		{Role: "user", Content: []ChatContentPart{{Type: "text", Text: "before"}, {Type: "image_url", ImageURL: &ChatImageURL{URL: "data:image/png;base64,AA=="}}, {Type: "text", Text: "after"}}},
		{Role: "user", Content: []ChatContentPart{{Type: "text", Text: ""}, {Type: "text", Text: "empty neighbor"}}},
		{Role: "user", Content: []any{map[string]any{"type": "text", "text": "raw 🐾"}}},
		{Role: "user", Content: []ChatContentPart{{Type: " INPUT_TEXT ", Text: "noncanonical"}, {Type: "INPUT_IMAGE", ImageURL: &ChatImageURL{URL: "fixture"}}}},
		{Role: "user", Content: []ChatContentPart{{Type: "text", Text: "not counted"}, {Type: "image_url", ImageURL: &ChatImageURL{URL: " "}}}},
		{Role: "user", Content: []ChatContentPart{{Type: "text", Text: "not counted"}, {Type: "input_audio"}}},
		{Role: "system", Content: strings.Repeat("a😀界", 2000)},
	}
	for n := 0; n <= len(messages); n++ {
		selected := messages[:n]
		for scope, wantText := range map[estimateScope]string{adapterEstimate: adapterInputText(selected), executorEstimate: messagesText(selected)} {
			if got := messageRunes(selected, scope); got != int64(utf8.RuneCountInString(wantText)) {
				t.Fatalf("n=%d scope=%d count=%d want=%d", n, scope, got, utf8.RuneCountInString(wantText))
			}
			for _, usage := range []Usage{{}, {InputTokens: int64ptr(100)}, {OutputTokens: int64ptr(0)}, {InputTokens: int64ptr(0), OutputTokens: int64ptr(3)}, {Quality: "estimated", InputTokens: int64ptr(1), OutputTokens: int64ptr(8)}} {
				const out = "流📝 + output"
				got := estimateMessageUsage(usage, selected, out, scope)
				if want := usageOrEstimate(usage, wantText, out); !reflect.DeepEqual(got, want) {
					t.Fatalf("n=%d scope=%d usage changed: got %+v want %+v", n, scope, got, want)
				}
			}
		}
	}
}

func TestRetentionBoundedAndExact(t *testing.T) {
	for _, size := range []int{0, 1, contentLogLimit - 4, contentLogLimit - 3, contentLogLimit - 2, contentLogLimit - 1, contentLogLimit, contentLogLimit + 1} {
		for _, suffix := range []string{"", "界", "😀", "abcde", "😅尾\n"} {
			original := strings.Repeat("x", size) + suffix
			for _, mode := range []textRetention{discardText, keepLogText, keepAllText} {
				out := responseTextCollector{mode: mode}
				out.append(original[:size])
				for _, r := range suffix {
					out.append(string(r))
				}
				got := out.body.String()
				switch mode {
				case discardText:
					if out.body.Cap() != 0 || got != "" {
						t.Fatal("retained discarded response")
					}
				case keepLogText:
					if len(got) > contentLogLimit+utf8.UTFMax || !utf8.ValidString(got) || (len(got) > contentLogLimit) != (len(original) > contentLogLimit) || truncateUTF8(got, contentLogLimit) != truncateUTF8(original, contentLogLimit) {
						t.Fatalf("log prefix mismatch at %d + %q", size, suffix)
					}
				case keepAllText:
					if got != original {
						t.Fatal("lost unbounded output")
					}
				}
				if mode.captured(original) != got {
					t.Fatal("synthesized and native retention differ")
				}
				estimate := out.estimate(Usage{}, 11)
				if value64(estimate.OutputTokens) != estimateTokens(original) || value64(estimate.InputTokens) != 3 || estimate.Quality != "estimated" {
					t.Fatal("per-event rounding or clipped estimate")
				}
			}
		}
	}
}

// Only the regression oracle needs to reassemble the original conversation.
func contentText(v any) (string, bool) {
	parts, _, err := parseChatContent(v)
	if err != nil {
		return "", false
	}
	var text strings.Builder
	for _, part := range parts {
		if part.Type == "text" {
			text.WriteString(part.Text)
		}
	}
	return text.String(), true
}
