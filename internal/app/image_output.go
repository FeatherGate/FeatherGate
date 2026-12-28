package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"

	_ "golang.org/x/image/webp"
)

const (
	maxImageGenerationRequestBytes int64 = 1 << 20
	maxGeneratedImages                   = 4
	maxGeneratedImageBytes               = 16 << 20
	maxGeneratedImageTotalBytes          = 24 << 20
)

// GeneratedImage is returned only to the requesting client, never persisted in
// request logs. URL is a validated, embedded raster image, not a remote fetch.
type GeneratedImage struct {
	URL      string `json:"url"`
	MIMEType string `json:"mime_type"`
	Bytes    int    `json:"bytes"`
}

func imageRequestError(code, message string) *APIError {
	return &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: code, Message: message}
}

func validateOutputRequest(req *ChatRequest) *APIError {
	req.RequiresTextOutput = true
	var selected []string
	for _, field := range []string{"modalities", "output_modalities", "response_modalities"} {
		raw := req.Raw[field]
		if !hasSemanticValue(raw) {
			continue
		}
		var values []string
		if json.Unmarshal(raw, &values) != nil || len(values) == 0 {
			return imageRequestError("unsupported_output_modality", field+" must be a non-empty array containing text and/or image")
		}
		for i := range values {
			values[i] = strings.ToLower(strings.TrimSpace(values[i]))
			if values[i] != "text" && values[i] != "image" {
				return imageRequestError("unsupported_output_modality", "only text and image output are supported")
			}
		}
		slices.Sort(values)
		values = slices.Compact(values)
		if selected != nil && !slices.Equal(selected, values) {
			return imageRequestError("conflicting_output_modalities", "output modality fields must agree")
		}
		selected = values
	}
	if hasSemanticValue(req.Raw["audio"]) {
		return imageRequestError("unsupported_output_modality", "audio output is not supported")
	}
	if selected != nil {
		req.RequiresImageOutput = slices.Contains(selected, "image")
		req.RequiresTextOutput = slices.Contains(selected, "text")
		putJSON(req.Raw, "modalities", selected)
		delete(req.Raw, "output_modalities")
		delete(req.Raw, "response_modalities")
	}
	if hasSemanticValue(req.Raw["image_config"]) {
		if selected != nil && !req.RequiresImageOutput {
			return imageRequestError("conflicting_output_modalities", "image_config requires image output")
		}
		if err := validateImageConfig(req.Raw["image_config"]); err != nil {
			return err
		}
		req.RequiresImageOutput = true
		if selected == nil {
			putJSON(req.Raw, "modalities", []string{"text", "image"})
		}
	}
	if req.RequiresImageOutput && req.Stream {
		return imageRequestError("image_streaming_not_supported", "image output currently requires stream:false")
	}
	if req.RequiresImageOutput && (len(req.Tools) > 0 || hasSemanticValue(req.ToolChoice)) {
		return imageRequestError("image_tools_not_supported", "image generation cannot be combined with tool calls")
	}
	return nil
}

func validateImageConfig(raw json.RawMessage) *APIError {
	var config map[string]json.RawMessage
	if json.Unmarshal(raw, &config) != nil || config == nil {
		return imageRequestError("invalid_image_config", "image_config must be an object")
	}
	for key, rawValue := range config {
		var value string
		if json.Unmarshal(rawValue, &value) != nil {
			return imageRequestError("invalid_image_config", "image_config values must be strings")
		}
		switch key {
		case "aspect_ratio":
			if !slices.Contains([]string{"1:1", "2:3", "3:2", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9"}, value) {
				return imageRequestError("invalid_image_config", "unsupported image aspect_ratio")
			}
		case "image_size":
			if !slices.Contains([]string{"1K", "2K", "4K"}, value) {
				return imageRequestError("invalid_image_config", "image_size must be 1K, 2K, or 4K")
			}
		default:
			return imageRequestError("invalid_image_config", "unsupported image_config field")
		}
	}
	return nil
}

// The Images API deliberately implements the single-image, base64 contract.
// Unsupported options are rejected before any billable upstream request.
func validateImageGenerationRequest(raw []byte) (ChatRequest, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return ChatRequest{}, imageRequestError("invalid_json", "request body must be a JSON object")
	}
	allowed := map[string]bool{"model": true, "prompt": true, "n": true, "size": true, "response_format": true, "user": true, "image_config": true}
	for field := range fields {
		if !allowed[field] {
			return ChatRequest{}, imageRequestError("unsupported_image_parameter", "unsupported image generation parameter: "+field)
		}
	}
	var input struct {
		Model          string `json:"model"`
		Prompt         string `json:"prompt"`
		N              *int   `json:"n"`
		Size           string `json:"size"`
		ResponseFormat string `json:"response_format"`
		User           string `json:"user"`
	}
	if json.Unmarshal(raw, &input) != nil {
		return ChatRequest{}, imageRequestError("invalid_request", "invalid image generation request")
	}
	if strings.TrimSpace(input.Prompt) == "" || len(input.Prompt) > 128<<10 {
		return ChatRequest{}, imageRequestError("invalid_prompt", "prompt must be non-empty and at most 128 KiB")
	}
	if input.N != nil && *input.N != 1 {
		return ChatRequest{}, imageRequestError("unsupported_image_count", "only n:1 is supported")
	}
	if input.ResponseFormat != "" && input.ResponseFormat != "b64_json" {
		return ChatRequest{}, imageRequestError("unsupported_response_format", "only response_format:b64_json is supported")
	}
	chat := map[string]any{"model": input.Model, "messages": []ChatMessage{{Role: "user", Content: input.Prompt}}, "stream": false, "modalities": []string{"image"}, "n": 1}
	config := map[string]string{}
	if configRaw := fields["image_config"]; hasSemanticValue(configRaw) {
		if err := validateImageConfig(configRaw); err != nil {
			return ChatRequest{}, err
		}
		_ = json.Unmarshal(configRaw, &config)
	}
	if input.Size != "" && input.Size != "auto" {
		ratio, ok := map[string]string{"1024x1024": "1:1", "1536x1024": "3:2", "1024x1536": "2:3", "1792x1024": "16:9", "1024x1792": "9:16"}[input.Size]
		if !ok {
			return ChatRequest{}, imageRequestError("unsupported_image_size", "size must be auto, 1024x1024, 1536x1024, 1024x1536, 1792x1024, or 1024x1792")
		}
		if current, exists := config["aspect_ratio"]; exists && current != ratio {
			return ChatRequest{}, imageRequestError("invalid_image_config", "size and image_config.aspect_ratio disagree")
		}
		// Gemini chooses its native dimensions for this ratio. Exact pixel sizes
		// are not synthesized by resizing the generated image.
		config["aspect_ratio"] = ratio
	}
	if len(config) > 0 {
		chat["image_config"] = config
	}
	if input.User != "" {
		chat["user"] = input.User
	}
	encoded, _ := json.Marshal(chat)
	req, err := ValidateChatRequest(encoded)
	req.ExpectedImageCount = 1
	return req, err
}

func parseGeneratedImages(ctx context.Context, payload []byte) ([]GeneratedImage, error) {
	var response struct {
		Choices []struct {
			Message struct {
				Images []struct {
					ImageURL struct {
						URL string `json:"url"`
					} `json:"image_url"`
				} `json:"images"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(payload, &response) != nil {
		return nil, protocolError("upstream_invalid_image", "upstream image response has an invalid shape")
	}
	images := []GeneratedImage{}
	total := 0
	for _, choice := range response.Choices {
		for _, item := range choice.Message.Images {
			if len(images) >= maxGeneratedImages {
				return nil, protocolError("upstream_invalid_image", "upstream returned too many images")
			}
			url := item.ImageURL.URL
			header, encoded, ok := strings.Cut(url, ",")
			mimeType := strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64")
			if !ok || header != "data:"+mimeType+";base64" || !slices.Contains([]string{"image/png", "image/jpeg", "image/webp", "image/gif"}, mimeType) {
				return nil, protocolError("upstream_invalid_image", "upstream image must be an embedded PNG, JPEG, WebP, or GIF")
			}
			if len(encoded) == 0 || len(encoded) > base64.StdEncoding.EncodedLen(maxGeneratedImageBytes) || strings.ContainsAny(encoded, " \r\n\t") {
				return nil, protocolError("upstream_invalid_image", "upstream image data is empty or exceeds the 16 MiB limit")
			}
			decoded, err := base64.StdEncoding.Strict().DecodeString(encoded)
			if err != nil || len(decoded) == 0 || len(decoded) > maxGeneratedImageBytes || http.DetectContentType(decoded) != mimeType {
				return nil, protocolError("upstream_invalid_image", "upstream image data does not match its declared format")
			}
			config, _, err := image.DecodeConfig(bytes.NewReader(decoded))
			if err != nil || config.Width <= 0 || config.Height <= 0 || config.Width > 16384 || config.Height > 16384 || int64(config.Width)*int64(config.Height) > 32<<20 {
				return nil, protocolError("upstream_invalid_image", "upstream image is corrupt or exceeds the 32 megapixel limit")
			}
			// A small compressed image can expand to millions of pixels.
			// Allow for a 16-bit raster and retained wire/decoded bytes.
			pixels := int64(config.Width) * int64(config.Height)
			admission.Observe(ctx, 2*int64(len(payload))+int64(len(decoded)), pixels*8+int64(len(payload)))
			if _, _, err := image.Decode(bytes.NewReader(decoded)); err != nil {
				return nil, protocolError("upstream_invalid_image", "upstream image could not be decoded")
			}
			total += len(decoded)
			if total > maxGeneratedImageTotalBytes {
				return nil, protocolError("upstream_invalid_image", "upstream images exceed the 24 MiB total limit")
			}
			images = append(images, GeneratedImage{URL: url, MIMEType: mimeType, Bytes: len(decoded)})
		}
	}
	return images, nil
}

func imageGenerationResponse(images []GeneratedImage, usage Usage) []byte {
	data := make([]map[string]any, 0, len(images))
	for _, image := range images {
		_, encoded, _ := strings.Cut(image.URL, ",")
		data = append(data, map[string]any{"b64_json": encoded, "media_type": image.MIMEType})
	}
	response := map[string]any{"created": time.Now().Unix(), "data": data}
	if usage.InputTokens != nil && usage.OutputTokens != nil && usage.Quality == "real" {
		response["usage"] = map[string]any{"input_tokens": *usage.InputTokens, "output_tokens": *usage.OutputTokens, "total_tokens": *usage.InputTokens + *usage.OutputTokens}
	}
	encoded, _ := json.Marshal(response)
	return encoded
}

// Keep diagnostic JSON useful without duplicating image bytes alongside the
// dedicated images result. It never fetches remote content.
func redactImageResponse(payload []byte) any {
	var value any
	if json.Unmarshal(payload, &value) != nil {
		return nil
	}
	var redact func(any) any
	redact = func(v any) any {
		switch item := v.(type) {
		case string:
			if strings.HasPrefix(item, "data:image/") {
				return fmt.Sprintf("[image data redacted; %d encoded bytes]", len(item))
			}
		case []any:
			for i := range item {
				item[i] = redact(item[i])
			}
		case map[string]any:
			for key := range item {
				item[key] = redact(item[key])
			}
		}
		return v
	}
	return redact(value)
}
