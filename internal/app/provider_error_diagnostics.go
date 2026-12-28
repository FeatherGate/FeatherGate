package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxProviderErrorBodyBytes    = 64 << 10
	maxProviderErrorMessageBytes = 1024
	maxProviderErrorDepth        = 8
)

type providerDiagnosticFields struct {
	code, message string
	codePresent   bool
}

// Only standard error fields enter diagnostics. We never store the body,
// details, prompts, translated output, or an arbitrary JSON object's rendering.
// A size-limited or malformed body is not partially parsed: its last string may
// contain a credential cut in half, which cannot be safely recognized/redacted.
func providerErrorDetails(body []byte, secret string) (string, string) {
	if len(body) > maxProviderErrorBodyBytes || !utf8.Valid(body) {
		return "unknown", ""
	}
	raw := bytes.TrimSpace(body)
	if len(raw) == 0 {
		return "unknown", ""
	}
	for depth := 0; len(raw) > 0 && raw[0] == '"' && depth < maxProviderErrorDepth; depth++ {
		var wrapped string
		if json.Unmarshal(raw, &wrapped) != nil {
			return "unknown", ""
		}
		raw = []byte(strings.TrimSpace(wrapped))
	}
	if len(raw) == 0 || raw[0] != '{' {
		return "unknown", ""
	}
	fields := extractProviderErrorFields(raw, 0)
	code := fields.code
	if code == "" {
		code = "unknown"
	}
	return code, sanitizeProviderErrorMessage(fields.message, secret)
}

func captureProviderHTTPError(a *AttemptLog, headers http.Header, body []byte, secret string) {
	// HTML error pages occasionally contain JSON or a quoted upstream payload.
	// Ignore them even if a fragment might otherwise be parseable.
	if strings.Contains(strings.ToLower(headers.Get("Content-Type")), "html") {
		return
	}
	code, message := providerErrorDetails(body, secret)
	if message == "" && code == "unknown" {
		return
	}
	d := ensureDiagnostics(a)
	d.ProviderErrorCode, d.ProviderErrorMessage = code, message
}

func newProviderStreamError(protocol string, body []byte, secret string, nonstream bool) *providerStreamError {
	code, message := providerErrorDetails(body, secret)
	return &providerStreamError{protocol: protocol, code: code, message: message, nonstream: nonstream, reasoningRejected: rejectedReasoningHTTP(400, body, secret)}
}

func extractProviderErrorFields(raw []byte, depth int) providerDiagnosticFields {
	if depth >= maxProviderErrorDepth || len(raw) == 0 {
		return providerDiagnosticFields{}
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		// Some compatible proxies wrap the standard error envelope in a JSON
		// string. Unwrap a bounded number of times, without parsing free text.
		var message string
		if json.Unmarshal(raw, &message) != nil {
			return providerDiagnosticFields{}
		}
		fields := extractProviderErrorMessage(message, depth+1)
		if !fields.codePresent {
			fields.code = normalizeProviderErrorCode(message)
		}
		return fields
	}
	if value := object["error"]; hasProviderError(value) {
		fields := extractProviderErrorFields(value, depth+1)
		// OAuth/compatible responses can use error as a string code, with the
		// descriptive message in a sibling field.
		if len(bytes.TrimSpace(value)) > 0 && bytes.TrimSpace(value)[0] == '"' {
			if outer := providerMessageFromObject(object, depth+1); outer.message != "" {
				fields.message = outer.message
			}
		}
		return fields
	}
	fields := providerCodeFromObject(object)
	message := providerMessageFromObject(object, depth+1)
	fields.message = message.message
	if !fields.codePresent && message.codePresent {
		fields.code, fields.codePresent = message.code, true
	}
	return fields
}

func providerCodeFromObject(object map[string]json.RawMessage) providerDiagnosticFields {
	// Preserve the established code/type/status precedence and allowlist.
	// An unknown code must not be replaced with a misleading known type.
	for _, name := range []string{"code", "type", "status"} {
		field := object[name]
		if !hasProviderError(field) {
			continue
		}
		var code string
		if json.Unmarshal(field, &code) != nil {
			code = string(bytes.TrimSpace(field))
		}
		return providerDiagnosticFields{code: normalizeProviderErrorCode(code), codePresent: true}
	}
	return providerDiagnosticFields{}
}

func providerMessageFromObject(object map[string]json.RawMessage, depth int) providerDiagnosticFields {
	for _, name := range []string{"message", "error_description", "error_message"} {
		var message string
		if json.Unmarshal(object[name], &message) == nil && strings.TrimSpace(message) != "" {
			return extractProviderErrorMessage(message, depth)
		}
	}
	return providerDiagnosticFields{}
}

func extractProviderErrorMessage(message string, depth int) providerDiagnosticFields {
	trimmed := strings.TrimSpace(message)
	if trimmed == "" || depth >= maxProviderErrorDepth {
		return providerDiagnosticFields{}
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "\"") {
		return extractProviderErrorFields([]byte(trimmed), depth)
	}
	// CPA and compatible proxies may prefix a JSON-encoded upstream error with
	// a brief status description. Retain only that envelope's standard fields.
	if start := strings.IndexByte(trimmed, '{'); start >= 0 {
		return extractProviderErrorFields([]byte(trimmed[start:]), depth)
	}
	return providerDiagnosticFields{message: trimmed}
}

var (
	providerHTMLPattern   = regexp.MustCompile(`(?i)<\s*(?:/?\s*[a-z][a-z0-9]*\b|!doctype\b|!--)`)
	providerURLPattern    = regexp.MustCompile(`(?i)\bhttps?://[^\s<>"']+`)
	providerAuthPattern   = regexp.MustCompile(`(?i)\b((?:bearer|basic)\s+)(?:\[redacted\]|"[^"]*"|'[^']*'|[^\s,;()"'}\]]+)`)
	providerKeyPattern    = regexp.MustCompile(`(?i)\b(?:sk[-_]|rk[-_]|gh[opusr]_|github_pat_|AIza|AKIA|ASIA|xox[baprs]-)[a-z0-9_.-]+`)
	providerJWTPattern    = regexp.MustCompile(`\beyJ[a-zA-Z0-9_-]+\.[a-zA-Z0-9_.-]+`)
	providerSecretPattern = regexp.MustCompile(`(?i)(["']?\b(?:api[_ -]?key|access[_ -]?token|refresh[_ -]?token|client[_ -]?secret|password|passwd|secret|token|authorization|credential[s]?|signature|key)["']?\s*(?:[:=]|\bis\b)\s*)(?:\[redacted\]|"[^"]*"|'[^']*'|[^\s,;()\]}&]+)`)
)

func sanitizeProviderErrorMessage(message, secret string) string {
	if message == "" || len(message) > maxProviderErrorBodyBytes || !utf8.ValidString(message) {
		return ""
	}
	// Normalize before looking for credentials, so invisible separators cannot
	// defeat exact key matching or the credential patterns.
	message = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return -1
		}
		return r
	}, message)
	message = strings.Join(strings.Fields(message), " ")
	if message == "" || providerHTMLPattern.MatchString(message) {
		return ""
	}
	message = redactKnownProviderSecret(message, secret)
	message = providerURLPattern.ReplaceAllStringFunc(message, func(raw string) string { return sanitizeProviderErrorURL(raw, secret) })
	message = redactKnownProviderSecret(message, secret)
	message = providerAuthPattern.ReplaceAllString(message, "${1}[redacted]")
	message = providerKeyPattern.ReplaceAllString(message, "[redacted]")
	message = providerJWTPattern.ReplaceAllString(message, "[redacted]")
	message = providerSecretPattern.ReplaceAllString(message, "${1}[redacted]")
	if secret != "" && strings.Contains(message, secret) {
		return ""
	}
	if len(message) > maxProviderErrorMessageBytes {
		cut := maxProviderErrorMessageBytes - len("…")
		for cut > 0 && !utf8.RuneStart(message[cut]) {
			cut--
		}
		message = strings.TrimSpace(message[:cut]) + "…"
	}
	return message
}

func redactKnownProviderSecret(message, secret string) string {
	if secret == "" {
		return message
	}
	// Redact before truncation, including keys straddling the persisted limit.
	message = strings.ReplaceAll(message, secret, "[redacted]")
	for _, value := range []string{url.QueryEscape(secret), url.PathEscape(secret), url.QueryEscape(url.QueryEscape(secret)), url.PathEscape(url.PathEscape(secret))} {
		if value != secret {
			// Percent escapes use case-insensitive hex; proxies can echo either.
			message = regexp.MustCompile("(?i)"+regexp.QuoteMeta(value)).ReplaceAllString(message, "[redacted]")
		}
	}
	return message
}

func sanitizeProviderErrorURL(raw, secret string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "[redacted URL]"
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "[redacted URL]"
	}
	u.User = nil
	u.Path = redactKnownProviderSecret(u.Path, secret)
	u.RawPath = ""
	// Fragments can contain OAuth tokens and have no diagnostic request value.
	u.Fragment, u.RawFragment = "", ""
	for name := range query {
		if providerSensitiveQueryName(name) {
			query.Set(name, "[redacted]")
		} else {
			for i, value := range query[name] {
				query[name][i] = redactKnownProviderSecret(value, secret)
			}
		}
	}
	u.RawQuery = query.Encode()
	return u.String()
}

func providerSensitiveQueryName(name string) bool {
	for i := 0; i < maxProviderErrorDepth; i++ {
		decoded, err := url.QueryUnescape(name)
		if err != nil || decoded == name {
			break
		}
		name = decoded
	}
	name = strings.ToLower(name)
	name = strings.Map(func(r rune) rune {
		if r == '_' || r == '-' || r == '.' || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, name)
	for _, marker := range []string{"key", "token", "password", "passwd", "secret", "signature", "credential", "authorization", "auth"} {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}
