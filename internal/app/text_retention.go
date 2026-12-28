package app

import (
	"strings"
	"unicode/utf8"
)

// The per-field log limit excludes the ellipsis appended by FinishRequest.
// Keep at most one extra rune so storage can distinguish exactly-full content
// from a truncated UTF-8 prefix without holding the rest of the response.
const contentLogLimit = 1 << 20

func prefixWithOverflow(text string, remaining int) string {
	if len(text) <= remaining {
		return text
	}
	end := remaining + 1
	for end < min(len(text), remaining+utf8.UTFMax) && !utf8.RuneStart(text[end]) {
		end++
	}
	return text[:end]
}

type textRetention uint8

const (
	keepAllText textRetention = iota // ExecuteStream and Playground return full text
	keepLogText
	discardText
)

func publicRetention(save bool) textRetention {
	if save {
		return keepLogText
	}
	return discardText
}

func (mode textRetention) captured(text string) string {
	switch mode {
	case discardText:
		return ""
	case keepLogText:
		if len(text) > contentLogLimit {
			return strings.Clone(prefixWithOverflow(text, contentLogLimit))
		}
	}
	return text
}

type responseTextCollector struct {
	mode  textRetention
	body  strings.Builder
	runes int64
}

func (o *responseTextCollector) append(text string) {
	if text == "" {
		return
	}
	if o.mode != keepAllText {
		o.runes += int64(utf8.RuneCountInString(text))
	}
	switch o.mode {
	case discardText:
		return
	case keepLogText:
		if o.body.Len() > contentLogLimit {
			return
		}
		text = prefixWithOverflow(text, contentLogLimit-o.body.Len())
	}
	o.body.WriteString(text)
}

func (o *responseTextCollector) estimate(u Usage, inputRunes int64) Usage {
	if hasTokenCounts(u) {
		return knownUsage(u)
	}
	runes := o.runes
	if o.mode == keepAllText {
		runes = int64(utf8.RuneCountInString(o.body.String()))
	}
	return estimatedUsage(u, inputRunes, runes)
}

func hasTokenCounts(u Usage) bool { return u.InputTokens != nil && u.OutputTokens != nil }
func knownUsage(u Usage) Usage {
	if u.Quality == "" {
		u.Quality = "real"
	}
	return u
}

func estimatedUsage(u Usage, inputRunes, outputRunes int64) Usage {
	u.InputTokens = int64ptr((inputRunes + 3) / 4)
	u.OutputTokens = int64ptr((outputRunes + 3) / 4)
	u.Quality = "estimated"
	return u
}

// Preserve both historical estimates: adapters count text plus line breaks,
// the executor also counts roles, separators and the exact tool strings.
// Round once for the entire input, never once per message or token event.
type estimateScope uint8

const (
	adapterEstimate estimateScope = iota
	executorEstimate
)

func messageRunes(messages []ChatMessage, scope estimateScope) int64 {
	var n int64
	for _, m := range messages {
		if scope == executorEstimate {
			n += int64(utf8.RuneCountInString(m.Role)) + 2
			for _, tool := range m.ToolCalls {
				n += int64(utf8.RuneCountInString(tool.Function.Name)) + int64(utf8.RuneCountInString(tool.Function.Arguments))
			}
		}
		count, ok := contentRunes(m.Content)
		if ok {
			n += count
			if scope == adapterEstimate {
				n++
			}
		}
	}
	return n
}

func contentRunes(value any) (int64, bool) {
	switch v := value.(type) {
	case nil:
		return 0, true
	case string:
		return int64(utf8.RuneCountInString(v)), true
	}
	parts, _, err := parseChatContent(value)
	if err != nil {
		return 0, false
	}
	var n int64
	for _, part := range parts {
		if part.Type == "text" {
			n += int64(utf8.RuneCountInString(part.Text))
		}
	}
	return n, true
}

func estimateMessageUsage(u Usage, messages []ChatMessage, output string, scope estimateScope) Usage {
	if hasTokenCounts(u) {
		return knownUsage(u)
	}
	return estimatedUsage(u, messageRunes(messages, scope), int64(utf8.RuneCountInString(output)))
}
