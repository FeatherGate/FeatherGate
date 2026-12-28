package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

type probeAccountSpec struct {
	Path     string
	RootPath bool
}

type probeProfile struct {
	Protocol string
	Account  *probeAccountSpec
	Note     string
	NoteCode string
}

// probeProfiles deliberately contains only endpoints that are either documented
// by the provider or are already part of the provider's public API contract.
// A missing Account spec is represented to the UI as "not supported" instead
// of guessing a private console or billing endpoint.
var probeProfiles = map[string]probeProfile{
	"deepseek": {
		Protocol: ProtocolOpenAI,
		Account:  &probeAccountSpec{Path: "/user/balance", RootPath: true},
	},
	"kimi": {
		Protocol: ProtocolOpenAI,
		Account:  &probeAccountSpec{Path: "/users/me/balance"},
	},
	"siliconflow": {
		Protocol: ProtocolOpenAI,
		Account:  &probeAccountSpec{Path: "/user/info"},
	},
	"stepfun": {
		Protocol: ProtocolOpenAI,
		Account:  &probeAccountSpec{Path: "/accounts"},
	},
	"glm": {
		Protocol: ProtocolOpenAI,
		Note:     "智谱官方公开文档未提供通用 REST 余额接口，请在智谱控制台查看余额和用量。",
	},
	"qwen": {
		Protocol: ProtocolOpenAI,
		Note:     "阿里云 Model Studio 官方公开文档未提供简单的 API Key 余额接口，请在控制台查看余额和账单。",
	},
	"doubao": {
		Protocol: ProtocolOpenAI,
		Note:     "火山方舟的用量/计费接口属于管理面，需要 AK/SK 签名；当前探测器只有 Bearer API Key。",
	},
	"qianfan": {
		Protocol: ProtocolOpenAI,
		Note:     "百度千帆余额接口需要 AccessKey/SecretKey 签名，不能用模型 API Key 直接查询。",
	},
	"minimax": {
		Protocol: ProtocolOpenAI,
		Note:     "MiniMax 普通 API Key 的余额由官方控制台管理，公开文档未提供通用余额 REST 接口。",
	},
	"hunyuan": {
		Protocol: ProtocolOpenAI,
		Note:     "腾讯混元的计费信息在腾讯云控制台查看，未提供可用的 Bearer 余额接口。",
	},
	"baichuan": {
		Protocol: ProtocolOpenAI,
		Note:     "百川官方公开文档未提供通用 REST 余额接口，请在开放平台控制台查看。",
	},
	"yi": {
		Protocol: ProtocolOpenAI,
		Note:     "零一万物官方公开文档未提供通用 REST 余额接口，请在开放平台控制台查看。",
	},
	"openai": {
		Protocol: ProtocolOpenAI,
		Note:     "OpenAI 账单接口不属于普通 API Key 的通用模型探测接口，未在此处调用。",
	},
	"anthropic": {
		Protocol: ProtocolAnthropic,
		Note:     "Anthropic 官方未提供可由普通 API Key 查询余额的通用接口。",
	},
	"gemini": {
		Protocol: ProtocolGemini,
		Note:     "Gemini 的配额和账单由 Google Cloud/AI Studio 管理，未在此处猜测余额接口。",
	},
	"feathergate": {
		Protocol: ProtocolOpenAI,
		Note:     "当前网关预设没有上游账户余额接口。",
	},
}

type probeAccountResult struct {
	Supported  bool            `json:"supported"`
	Success    bool            `json:"success"`
	Endpoint   string          `json:"endpoint,omitempty"`
	HTTPStatus int             `json:"http_status,omitempty"`
	Data       any             `json:"data,omitempty"`
	Error      string          `json:"error,omitempty"`
	Note       string          `json:"note,omitempty"`
	NoteCode   string          `json:"note_code,omitempty"`
	Debug      *DiscoveryDebug `json:"debug,omitempty"`
}

func probeProfileFor(id string) (probeProfile, bool) {
	id = strings.TrimSpace(id)
	profile, ok := probeProfiles[id]
	// Match one retired, installation-specific ID without shipping its name.
	// Cached clients need their original note code. This is not authentication.
	const retiredID = "5b86057a0f7e2ef841326b06c69cc2c17de6ba3d8c00eccb70d0ffbfa5612def"
	if !ok && strings.HasSuffix(id, "-gateway") && fmt.Sprintf("%x", sha256.Sum256([]byte(id))) == retiredID {
		profile, ok = probeProfiles["feathergate"]
	}
	// Only gateway-authored preset notes carry a localization code. Preserve
	// the original text for older clients and unknown codes.
	if ok && profile.Account == nil && profile.Note != "" {
		profile.NoteCode = "balance_unavailable." + id
	}
	return profile, ok
}

func probeAccount(ctx context.Context, p Provider, profile probeProfile, client *http.Client) probeAccountResult {
	result := probeAccountResult{Supported: profile.Account != nil, Note: profile.Note, NoteCode: profile.NoteCode}
	if profile.Account == nil {
		return result
	}

	base, err := normalizeBaseURL(p.BaseURL, "")
	if err != nil {
		result.Error = "account probe base URL is invalid"
		return result
	}
	endpoint := probeAccountURL(base, *profile.Account)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		result.Error = "account probe request could not be created"
		return result
	}
	req.Header.Set("Accept", "application/json")
	setBearer(req, p.APIKey)
	debug := discoveryRequestDebug(req, p.APIKey)
	result.Debug = &debug
	result.Endpoint = debug.URL

	resp, err := client.Do(req)
	if err != nil {
		result.Error = "account probe request failed"
		return result
	}
	defer resp.Body.Close()
	result.HTTPStatus = resp.StatusCode
	result.Debug.ResponseHeaders = discoveryResponseHeaders(resp.Header, p.APIKey)
	body, err := readAdapterBody(resp.Body)
	if err != nil {
		result.Error = "account probe response could not be read"
		return result
	}
	result.Debug.RawResponse, result.Debug.RawResponseTruncated = boundedProbeResponse(body, p.APIKey)

	var data any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if decoder.Decode(&data) != nil {
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			result.Error = "account probe returned invalid JSON"
		} else {
			result.Error = fmt.Sprintf("account probe returned HTTP %d", resp.StatusCode)
		}
		return result
	}
	result.Data = sanitizeProbeValue(data, p.APIKey, "")
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		result.Error = fmt.Sprintf("account probe returned HTTP %d", resp.StatusCode)
		return result
	}
	if accountProviderReturnedError(result.Data) {
		result.Error = "account provider returned an error"
		return result
	}
	result.Success = true
	return result
}

func probeAccountURL(base *url.URL, spec probeAccountSpec) string {
	if !spec.RootPath {
		return openAIEndpointURL(base, spec.Path)
	}

	path := strings.TrimRight(base.Path, "/")
	for _, terminal := range []string{"/chat/completions", "/models"} {
		if path == terminal || strings.HasSuffix(path, terminal) {
			path = strings.TrimSuffix(path, terminal)
			break
		}
	}
	for _, suffix := range []string{"/v1beta", "/v1"} {
		if path == suffix || strings.HasSuffix(path, suffix) {
			path = strings.TrimSuffix(path, suffix)
			break
		}
	}
	c := *base
	c.Path = strings.TrimRight(path, "/") + "/" + strings.TrimLeft(spec.Path, "/")
	c.RawPath = ""
	c.RawQuery = ""
	return c.String()
}

func accountProviderReturnedError(value any) bool {
	object, ok := value.(map[string]any)
	if !ok {
		return false
	}
	if status, ok := object["status"].(bool); ok && !status {
		return true
	}
	if errorValue, exists := object["error"]; exists && errorValue != nil {
		if text, ok := errorValue.(string); !ok || strings.TrimSpace(text) != "" {
			return true
		}
	}
	return false
}

func sanitizeProbeValue(value any, apiKey, fieldName string) any {
	if isSensitiveProbeField(fieldName) {
		return "[REDACTED]"
	}
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, child := range typed {
			out[key] = sanitizeProbeValue(child, apiKey, key)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, child := range typed {
			out[i] = sanitizeProbeValue(child, apiKey, "")
		}
		return out
	case string:
		if apiKey != "" {
			return strings.ReplaceAll(typed, apiKey, "[REDACTED]")
		}
		return typed
	default:
		return value
	}
}

func isSensitiveProbeField(name string) bool {
	name = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(name), "-", "_"))
	for _, token := range []string{"api_key", "apikey", "authorization", "access_token", "refresh_token", "secret", "password", "credential"} {
		if strings.Contains(name, token) {
			return true
		}
	}
	return false
}

func sanitizedProbeMetadata(raw json.RawMessage, apiKey string) any {
	if len(raw) == 0 {
		return nil
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return sanitizeProbeValue(value, apiKey, "")
}
