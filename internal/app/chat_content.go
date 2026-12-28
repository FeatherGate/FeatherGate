package app

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"
)

const (
	maxChatAudioParts             = 4
	maxChatAudioPartDecodedBytes  = 12 << 20
	maxChatAudioTotalDecodedBytes = 14 << 20
	maxChatImageParts             = 100
	maxChatImagePartDecodedBytes  = 5 << 20
	maxChatImageTotalDecodedBytes = 500 << 20
)

type chatContentStats struct {
	hasText           bool
	hasImage          bool
	hasAudio          bool
	imageParts        int
	audioParts        int
	imageDecodedBytes int
	audioDecodedBytes int
}

type chatImageData struct {
	mimeType     string
	base64Data   string
	encodedBytes int
	decodedBytes int
}

type chatContentValidationError struct {
	code    string
	message string
}

func (e *chatContentValidationError) Error() string { return e.message }

// Normalized request parts are immutable. Reuse them for retries, native
// adapters and log projection instead of encoding and parsing the media again.
// Noncanonical inputs still take the full validation/normalization path.
func canonicalChatParts(parts []ChatContentPart) bool {
	for _, part := range parts {
		switch part.Type {
		case "text":
			// Empty text is omitted in the JSON representation.
			if part.Text == "" || !utf8.ValidString(part.Text) || part.ImageURL != nil || part.InputAudio != nil {
				return false
			}
		case "image_url":
			image := part.ImageURL
			if image == nil || part.InputAudio != nil || part.Text != "" || image.URL == "" ||
				strings.TrimSpace(image.URL) != image.URL || !utf8.ValidString(image.URL) ||
				strings.ToLower(strings.TrimSpace(image.Detail)) != image.Detail {
				return false
			}
		case "input_audio":
			audio := part.InputAudio
			if audio == nil || part.ImageURL != nil || part.Text != "" || !utf8.ValidString(audio.Data) ||
				strings.ToLower(strings.TrimSpace(audio.Format)) != audio.Format {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func parseChatContent(v any) ([]ChatContentPart, bool, error) {
	if v == nil {
		return nil, false, nil
	}
	if text, ok := v.(string); ok {
		return []ChatContentPart{{Type: "text", Text: text}}, true, nil
	}
	if parts, ok := v.([]ChatContentPart); ok && parts != nil && canonicalChatParts(parts) {
		return parts, false, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, false, err
	}
	var rawParts []json.RawMessage
	if err := json.Unmarshal(raw, &rawParts); err != nil {
		return nil, false, errorsForContent("unsupported_content", "content must be text or an array of text/image_url/input_image/input_audio blocks")
	}
	parts := make([]ChatContentPart, 0, len(rawParts))
	for index, rawPart := range rawParts {
		var header struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(rawPart, &header); err != nil || strings.TrimSpace(header.Type) == "" {
			return nil, false, errorsForContent("unsupported_content", fmt.Sprintf("content part %d has no valid type", index))
		}
		switch strings.ToLower(strings.TrimSpace(header.Type)) {
		case "text", "input_text":
			var part struct {
				Text *string `json:"text"`
			}
			if err := json.Unmarshal(rawPart, &part); err != nil || part.Text == nil {
				return nil, false, errorsForContent("unsupported_content", fmt.Sprintf("text content part %d requires a string text field", index))
			}
			parts = append(parts, ChatContentPart{Type: "text", Text: *part.Text})
		case "input_audio":
			var part struct {
				InputAudio *ChatInputAudio `json:"input_audio"`
			}
			if err := json.Unmarshal(rawPart, &part); err != nil || part.InputAudio == nil {
				return nil, false, errorsForContent("invalid_audio", fmt.Sprintf("audio content part %d requires input_audio", index))
			}
			copy := *part.InputAudio
			copy.Format = strings.ToLower(strings.TrimSpace(copy.Format))
			parts = append(parts, ChatContentPart{Type: "input_audio", InputAudio: &copy})
		case "image_url", "input_image":
			image, err := parseChatImagePart(rawPart, index)
			if err != nil {
				return nil, false, err
			}
			parts = append(parts, ChatContentPart{Type: "image_url", ImageURL: image})
		default:
			return nil, false, errorsForContent("unsupported_content", fmt.Sprintf("content part %d type %q is not supported", index, header.Type))
		}
	}
	return parts, false, nil
}

func parseChatImagePart(raw json.RawMessage, index int) (*ChatImageURL, error) {
	var part struct {
		ImageURL json.RawMessage `json:"image_url"`
		Detail   string          `json:"detail"`
	}
	if err := json.Unmarshal(raw, &part); err != nil || len(part.ImageURL) == 0 || string(part.ImageURL) == "null" {
		return nil, errorsForContent("invalid_image", fmt.Sprintf("image content part %d requires image_url", index))
	}
	image := ChatImageURL{Detail: strings.ToLower(strings.TrimSpace(part.Detail))}
	if err := json.Unmarshal(part.ImageURL, &image.URL); err != nil {
		var nested ChatImageURL
		if err := json.Unmarshal(part.ImageURL, &nested); err != nil {
			return nil, errorsForContent("invalid_image", fmt.Sprintf("image content part %d has an invalid image_url", index))
		}
		image.URL = nested.URL
		if image.Detail == "" {
			image.Detail = nested.Detail
		}
	}
	image.URL = strings.TrimSpace(image.URL)
	image.Detail = strings.ToLower(strings.TrimSpace(image.Detail))
	if image.URL == "" {
		return nil, errorsForContent("invalid_image", fmt.Sprintf("image content part %d requires a non-empty image_url", index))
	}
	return &image, nil
}

func errorsForContent(code, message string) error {
	return &chatContentValidationError{code: code, message: message}
}

func validateAudioData(audio ChatInputAudio) (int, error) {
	if audio.Format != "wav" && audio.Format != "mp3" {
		return 0, errorsForContent("invalid_audio", "input_audio.format must be wav or mp3")
	}
	if strings.TrimSpace(audio.Data) == "" {
		return 0, errorsForContent("invalid_audio", "input_audio.data must be non-empty base64")
	}
	if strings.ContainsAny(audio.Data, " \r\n\t") {
		return 0, errorsForContent("invalid_audio", "input_audio.data must be base64 without whitespace")
	}
	// Reject oversized encoded values before allocating the decoded buffer.
	if len(audio.Data) > base64.StdEncoding.EncodedLen(maxChatAudioPartDecodedBytes)+2 {
		return 0, errorsForContent("audio_too_large", fmt.Sprintf("each audio input must be at most %d MiB", maxChatAudioPartDecodedBytes>>20))
	}
	decoded, err := base64.StdEncoding.DecodeString(audio.Data)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(audio.Data)
	}
	if err != nil {
		return 0, errorsForContent("invalid_audio", "input_audio.data is not valid base64")
	}
	if len(decoded) == 0 {
		return 0, errorsForContent("invalid_audio", "input_audio.data decodes to an empty file")
	}
	if len(decoded) > maxChatAudioPartDecodedBytes {
		return 0, errorsForContent("audio_too_large", fmt.Sprintf("each audio input must be at most %d MiB", maxChatAudioPartDecodedBytes>>20))
	}
	return len(decoded), nil
}

func validateImageData(image ChatImageURL) (chatImageData, error) {
	switch image.Detail {
	case "", "auto", "low", "high", "original":
	default:
		return chatImageData{}, errorsForContent("invalid_image", "image_url.detail must be auto, low, high, or original")
	}
	// The portable gateway contract intentionally accepts embedded images only.
	// Fetching arbitrary URLs here would require a separate SSRF-hardened client,
	// while forwarding them is inconsistent across OpenAI, Anthropic, and Gemini.
	const dataPrefix = "data:"
	if !strings.HasPrefix(image.URL, dataPrefix) {
		return chatImageData{}, errorsForContent("invalid_image", "image_url.url must be a base64 data URL; remote URLs and file IDs are not supported")
	}
	header, encoded, found := strings.Cut(strings.TrimPrefix(image.URL, dataPrefix), ",")
	if !found || encoded == "" {
		return chatImageData{}, errorsForContent("invalid_image", "image_url.url must contain non-empty base64 image data")
	}
	mediaType, encoding, found := strings.Cut(strings.ToLower(header), ";")
	if !found || encoding != "base64" {
		return chatImageData{}, errorsForContent("invalid_image", "image_url.url must use the data:image/...;base64,... form")
	}
	switch mediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return chatImageData{}, errorsForContent("invalid_image", "image input must be PNG, JPEG, GIF, or WebP")
	}
	if strings.ContainsAny(encoded, " \r\n\t") {
		return chatImageData{}, errorsForContent("invalid_image", "image_url.url base64 data must not contain whitespace")
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(maxChatImagePartDecodedBytes)+2 {
		return chatImageData{}, errorsForContent("image_too_large", fmt.Sprintf("each image input must be at most %d MiB", maxChatImagePartDecodedBytes>>20))
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(encoded)
	}
	if err != nil {
		return chatImageData{}, errorsForContent("invalid_image", "image_url.url does not contain valid base64")
	}
	if len(decoded) == 0 {
		return chatImageData{}, errorsForContent("invalid_image", "image_url.url decodes to an empty file")
	}
	if len(decoded) > maxChatImagePartDecodedBytes {
		return chatImageData{}, errorsForContent("image_too_large", fmt.Sprintf("each image input must be at most %d MiB", maxChatImagePartDecodedBytes>>20))
	}
	if detected := http.DetectContentType(decoded); detected != mediaType {
		return chatImageData{}, errorsForContent("invalid_image", fmt.Sprintf("image data is %s, not declared %s", detected, mediaType))
	}
	return chatImageData{mimeType: mediaType, base64Data: encoded, encodedBytes: len(encoded), decodedBytes: len(decoded)}, nil
}

func normalizeChatMessageContent(v any, role string) (any, chatContentStats, error) {
	parts, originalString, err := parseChatContent(v)
	if err != nil {
		return nil, chatContentStats{}, err
	}
	stats := chatContentStats{}
	for _, part := range parts {
		switch part.Type {
		case "text":
			if part.Text != "" {
				stats.hasText = true
			}
		case "input_audio":
			if role != "user" {
				return nil, stats, errorsForContent("invalid_audio", "input_audio is only allowed in user messages")
			}
			if part.InputAudio == nil {
				return nil, stats, errorsForContent("invalid_audio", "input_audio is required")
			}
			size, err := validateAudioData(*part.InputAudio)
			if err != nil {
				return nil, stats, err
			}
			stats.hasAudio = true
			stats.audioParts++
			stats.audioDecodedBytes += size
		case "image_url":
			if role != "user" {
				return nil, stats, errorsForContent("invalid_image", "image_url is only allowed in user messages")
			}
			if part.ImageURL == nil {
				return nil, stats, errorsForContent("invalid_image", "image_url is required")
			}
			image, err := validateImageData(*part.ImageURL)
			if err != nil {
				return nil, stats, err
			}
			stats.hasImage = true
			stats.imageParts++
			stats.imageDecodedBytes += image.decodedBytes
		}
	}
	if originalString {
		if len(parts) == 0 {
			return "", stats, nil
		}
		return parts[0].Text, stats, nil
	}
	if v == nil {
		return nil, stats, nil
	}
	if !stats.hasAudio && !stats.hasImage {
		var text strings.Builder
		for _, part := range parts {
			text.WriteString(part.Text)
		}
		return text.String(), stats, nil
	}
	return parts, stats, nil
}

func chatMessagesHaveImageDetail(messages []ChatMessage) bool {
	for _, message := range messages {
		parts, _, err := parseChatContent(message.Content)
		if err != nil {
			continue
		}
		for _, part := range parts {
			if part.ImageURL != nil && part.ImageURL.Detail != "" {
				return true
			}
		}
	}
	return false
}

func redactedPromptJSON(req ChatRequest) []byte {
	top := extensionFields(req.Raw, []string{"messages"})
	messages := make([]map[string]any, 0, len(req.Messages))
	for _, message := range req.Messages {
		entry := map[string]any{"role": message.Role}
		if message.Name != "" {
			entry["name"] = message.Name
		}
		if message.ToolCallID != "" {
			entry["tool_call_id"] = message.ToolCallID
		}
		if len(message.ToolCalls) > 0 {
			entry["tool_calls"] = message.ToolCalls
		}
		if content, ok := message.Content.(string); ok {
			entry["content"] = content
		} else if message.Content != nil {
			parts, _, err := parseChatContent(message.Content)
			if err != nil {
				entry["content"] = "[unavailable]"
			} else {
				safe := make([]map[string]any, 0, len(parts))
				for _, part := range parts {
					if part.Type == "text" {
						safe = append(safe, map[string]any{"type": "text", "text": part.Text})
						continue
					}
					if part.Type == "image_url" {
						image := map[string]any{"url": "[redacted]", "source": "data_url"}
						if part.ImageURL != nil {
							image["detail"] = part.ImageURL.Detail
							if inspected, inspectErr := validateImageData(*part.ImageURL); inspectErr == nil {
								image["media_type"] = inspected.mimeType
								image["encoded_bytes"] = inspected.encodedBytes
								image["decoded_bytes"] = inspected.decodedBytes
							}
						}
						safe = append(safe, map[string]any{"type": "image_url", "image_url": image})
						continue
					}
					encodedBytes := 0
					format := ""
					if part.InputAudio != nil {
						encodedBytes = len(part.InputAudio.Data)
						format = part.InputAudio.Format
					}
					safe = append(safe, map[string]any{"type": "input_audio", "input_audio": map[string]any{"data": "[redacted]", "format": format, "encoded_bytes": encodedBytes}})
				}
				entry["content"] = safe
			}
		}
		messages = append(messages, entry)
	}
	top["messages"] = messages
	redacted, err := json.Marshal(top)
	if err != nil {
		return []byte(`{"messages":"[unavailable]"}`)
	}
	return redacted
}
