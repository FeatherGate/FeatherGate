package admission

import (
	"bytes"
	"strconv"
	"unicode/utf8"
)

const jsonMaxDepth = 10000

type shape struct {
	ExpansionBytes int64
	Bytes          int64
	Objects        int64
	Arrays         int64
	Members        int64
	Elements       int64
	Strings        int64
	Scalars        int64
	MaxDepth       int

	Media bool
}

func jsonWhitespace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }
func jsonHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// Encoding/json accepts invalid UTF-8 and unpaired UTF-16 surrogates in strings,
// replacing them while decoding. This syntax scan deliberately accepts them too.
func jsonStringEnd(raw []byte, i int) (int, int64, bool) {
	expansion := int64(0)
	i++
	for i < len(raw) {
		c := raw[i]
		if c == '"' {
			return i + 1, expansion, true
		}
		if c < 0x20 {
			return i, expansion, false
		}
		if c == '\\' {
			i++
			if i >= len(raw) {
				return i, expansion, false
			}
			switch raw[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				if len(raw)-i < 5 {
					return i, expansion, false
				}
				for j := 1; j <= 4; j++ {
					if !jsonHex(raw[i+j]) {
						return i, expansion, false
					}
				}
				i += 4
			default:
				return i, expansion, false
			}
		} else if c == '<' || c == '>' || c == '&' {
			expansion += 5
		} else if c >= utf8.RuneSelf {
			value, size := utf8.DecodeRune(raw[i:])
			if value == utf8.RuneError && size == 1 {
				expansion += 2
			}
			if value == '\u2028' || value == '\u2029' {
				expansion += 3
			}
			i += size
			continue
		}
		i++
	}
	return i, expansion, false
}
func jsonNumberEnd(raw []byte, i int) (int, bool) {
	if raw[i] == '-' {
		i++
		if i >= len(raw) {
			return i, false
		}
	}
	if raw[i] == '0' {
		i++
	} else {
		if raw[i] < '1' || raw[i] > '9' {
			return i, false
		}
		for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
			i++
		}
	}
	if i < len(raw) && raw[i] == '.' {
		i++
		start := i
		for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
			i++
		}
		if i == start {
			return i, false
		}
	}
	if i < len(raw) && (raw[i] == 'e' || raw[i] == 'E') {
		i++
		if i < len(raw) && (raw[i] == '+' || raw[i] == '-') {
			i++
		}
		start := i
		for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
			i++
		}
		if i == start {
			return i, false
		}
	}
	return i, true
}

const (
	objectKeyOrEnd byte = iota + 1
	objectKeyRequired
	objectColon
	objectValue
	objectCommaOrEnd
	arrayValueOrEnd
	arrayValueRequired
	arrayCommaOrEnd
)

// scanJSON validates the entire JSON text in O(bytes) time with a
// fixed 10000-byte nesting stack, without decoding values or allocating per node.
// It finishes syntax checking even after the memory estimate would exceed the budget,
// so malformed JSON consistently remains a 400 instead of being hidden by 413.
func scanJSON(raw []byte) (shape, error) {
	estimate := shape{Bytes: int64(len(raw))}
	var stack [jsonMaxDepth]byte
	depth := 0
	rootSeen := false
	for i := 0; ; {
		for i < len(raw) && jsonWhitespace(raw[i]) {
			i++
		}
		if i == len(raw) {
			if rootSeen && depth == 0 {
				return estimate, nil
			}
			return estimate, ErrInvalidJSON
		}
		if depth == 0 && rootSeen {
			return estimate, ErrInvalidJSON
		}
		state := byte(0)
		if depth > 0 {
			state = stack[depth-1]
		}
		switch state {
		case objectKeyOrEnd, objectKeyRequired:
			if raw[i] == '}' && state == objectKeyOrEnd {
				depth--
				i++
				continue
			}
			if raw[i] != '"' {
				return estimate, ErrInvalidJSON
			}
			end, expansion, ok := jsonStringEnd(raw, i)
			if !ok {
				return estimate, ErrInvalidJSON
			}
			estimate.Strings++
			estimate.ExpansionBytes += expansion
			estimate.Members++
			// Field names can be case folded and JSON escaped.
			key := raw[i+1 : end-1]
			if !estimate.Media && mediaKey(key) {
				estimate.Media = true
			}
			stack[depth-1] = objectColon
			i = end
			continue
		case objectColon:
			if raw[i] != ':' {
				return estimate, ErrInvalidJSON
			}
			stack[depth-1] = objectValue
			i++
			continue
		case objectCommaOrEnd:
			switch raw[i] {
			case ',':
				stack[depth-1] = objectKeyRequired
				i++
				continue
			case '}':
				depth--
				i++
				continue
			default:
				return estimate, ErrInvalidJSON
			}
		case arrayCommaOrEnd:
			switch raw[i] {
			case ',':
				stack[depth-1] = arrayValueRequired
				i++
				continue
			case ']':
				depth--
				i++
				continue
			default:
				return estimate, ErrInvalidJSON
			}
		case arrayValueOrEnd:
			if raw[i] == ']' {
				depth--
				i++
				continue
			}
		}
		if depth == 0 {
			rootSeen = true
		} else {
			switch state {
			case objectValue:
				stack[depth-1] = objectCommaOrEnd
			case arrayValueOrEnd, arrayValueRequired:
				estimate.Elements++
				stack[depth-1] = arrayCommaOrEnd
			default:
				return estimate, ErrInvalidJSON
			}
		}
		switch raw[i] {
		case '{', '[':
			if depth == jsonMaxDepth {
				return estimate, ErrInvalidJSON
			}
			if raw[i] == '{' {
				estimate.Objects++
				stack[depth] = objectKeyOrEnd
			} else {
				estimate.Arrays++
				stack[depth] = arrayValueOrEnd
			}
			depth++
			if depth > estimate.MaxDepth {
				estimate.MaxDepth = depth
			}
			i++
		case '"':
			end, expansion, ok := jsonStringEnd(raw, i)
			if !ok {
				return estimate, ErrInvalidJSON
			}
			estimate.Strings++
			estimate.ExpansionBytes += expansion
			i = end
		case 't':
			if len(raw)-i < 4 || string(raw[i:i+4]) != "true" {
				return estimate, ErrInvalidJSON
			}
			estimate.Scalars++
			i += 4
		case 'f':
			if len(raw)-i < 5 || string(raw[i:i+5]) != "false" {
				return estimate, ErrInvalidJSON
			}
			estimate.Scalars++
			i += 5
		case 'n':
			if len(raw)-i < 4 || string(raw[i:i+4]) != "null" {
				return estimate, ErrInvalidJSON
			}
			estimate.Scalars++
			i += 4
		default:
			if raw[i] != '-' && (raw[i] < '0' || raw[i] > '9') {
				return estimate, ErrInvalidJSON
			}
			end, ok := jsonNumberEnd(raw, i)
			if !ok {
				return estimate, ErrInvalidJSON
			}
			estimate.Scalars++
			i = end
		}
	}
}

// The syntax scan validated key already. Only a Unicode escape can encode
// one of the ASCII letters or underscores in these names. Decode at most
// eleven bytes on the stack so unknown keys do not allocate a Go string.
func mediaKey(key []byte) bool {
	var field [len("input_audio")]byte
	if len(key) < len("image_url") || len(key) > 6*len(field) {
		return false
	}
	if bytes.IndexByte(key, '\\') >= 0 {
		n := 0
		for len(key) > 0 {
			if n == len(field) {
				return false
			}
			if key[0] == '\\' {
				if len(key) < 6 || key[1] != 'u' {
					return false
				}
				c, err := strconv.ParseUint(string(key[2:6]), 16, 16)
				if err != nil || c > 127 {
					return false
				}
				field[n] = byte(c)
				key = key[6:]
			} else {
				field[n] = key[0]
				key = key[1:]
			}
			n++
		}
		key = field[:n]
	}
	return bytes.EqualFold(key, []byte("image_url")) || bytes.EqualFold(key, []byte("input_audio")) || bytes.EqualFold(key, []byte("input_image"))
}
