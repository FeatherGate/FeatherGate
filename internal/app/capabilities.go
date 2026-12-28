package app

import (
	"encoding/json"
	"net/url"
	"strings"
)

// discoveredCapabilities combines protocol knowledge with fields that an
// upstream actually publishes. It intentionally makes only positive, explicit
// inferences; absent fields remain unknown and are available for manual
// override in the admin UI.
func discoveredCapabilities(protocol string, raw json.RawMessage, base Capabilities) Capabilities {
	caps := normalizeCapabilities(base)
	fillUnknown := func(destination *string, value string) {
		if *destination == CapabilityUnknown {
			*destination = value
		}
	}
	switch protocol {
	case ProtocolAnthropic:
		fillUnknown(&caps.Chat, CapabilitySupported)
		fillUnknown(&caps.Streaming, CapabilitySupported)
		fillUnknown(&caps.InputText, CapabilitySupported)
		fillUnknown(&caps.OutputText, CapabilitySupported)
		caps.InputAudio = CapabilityUnsupported
	case ProtocolGemini:
		fillUnknown(&caps.Chat, CapabilitySupported)
		fillUnknown(&caps.Streaming, CapabilitySupported)
		fillUnknown(&caps.InputText, CapabilitySupported)
		fillUnknown(&caps.OutputText, CapabilitySupported)
	}
	var root map[string]any
	if json.Unmarshal(raw, &root) == nil && root != nil {
		if modalities, ok := firstMetadataStringList(root, [][]string{
			{"input_modalities"}, {"inputModalities"},
			{"supported_input_modalities"}, {"supportedInputModalities"},
			{"architecture", "input_modalities"}, {"architecture", "inputModalities"},
			{"modalities", "input"}, {"capabilities", "input_modalities"}, {"capabilities", "inputModalities"},
		}); ok {
			caps.InputText = boolCapability(modalityPresent(modalities, "text"))
			caps.InputImage = boolCapability(modalityPresent(modalities, "image"))
			caps.InputAudio = boolCapability(modalityPresent(modalities, "audio"))
		}
		if modalities, ok := firstMetadataStringList(root, [][]string{
			{"output_modalities"}, {"outputModalities"},
			{"supported_output_modalities"}, {"supportedOutputModalities"},
			{"architecture", "output_modalities"}, {"architecture", "outputModalities"},
			{"modalities", "output"}, {"capabilities", "output_modalities"}, {"capabilities", "outputModalities"},
		}); ok {
			caps.OutputText = boolCapability(modalityPresent(modalities, "text"))
			caps.OutputImage = boolCapability(modalityPresent(modalities, "image"))
		}

		if parameters, ok := firstMetadataStringList(root, [][]string{
			{"supported_parameters"}, {"supportedParameters"}, {"parameters", "supported"}, {"capabilities", "supported_parameters"},
		}); ok {
			if anyMetadataString(parameters, "tools", "tool_choice", "function_calling", "functions") {
				caps.Tools = CapabilitySupported
			}
			if anyMetadataString(parameters, "reasoning", "reasoning_effort", "thinking") {
				caps.Reasoning = CapabilitySupported
			}
			if anyMetadataString(parameters, "stream", "streaming") {
				caps.Streaming = CapabilitySupported
			}
		}

		if efforts := firstReasoningEfforts(root); efforts != nil {
			if len(*efforts) == 0 {
				caps.Reasoning = CapabilityUnsupported
			} else {
				caps.Reasoning = CapabilitySupported
			}
		}
		applyTaskCapabilityHints(root, &caps)
		// Dedicated capability fields are the strongest upstream signal. Apply
		// them last so a broad task or modality label cannot override an explicit
		// supports_* false value.
		applyExplicitCapabilities(root, &caps)
	}

	// A chat route that the adapter can invoke necessarily has a textual
	// request/response contract even when the catalog omits modality arrays.
	if caps.Chat == CapabilitySupported {
		if caps.InputText == CapabilityUnknown {
			caps.InputText = CapabilitySupported
		}
		if caps.OutputText == CapabilityUnknown {
			caps.OutputText = CapabilitySupported
		}
	}
	// The documented Anthropic Messages contract has no audio input block and
	// this adapter cannot safely translate one. A custom extension must use an
	// adapter that documents its wire representation instead of being guessed.
	if protocol == ProtocolAnthropic {
		caps.InputAudio = CapabilityUnsupported
	}
	return normalizeCapabilities(caps)
}

// discoveredProviderCapabilities adds defaults that are only safe when both
// the provider identity and its model contract are known. Generic
// OpenAI-compatible catalogs intentionally remain conservative: many expose
// embeddings, rerankers, speech, or image models through the same /models
// shape, so protocol alone is not evidence of Chat Completions support.
func discoveredProviderCapabilities(provider Provider, modelID string, raw json.RawMessage, base Capabilities) Capabilities {
	caps := discoveredCapabilities(provider.Protocol, raw, base)
	if provider.Protocol != ProtocolOpenAI || !isOfficialDeepSeekBaseURL(provider.BaseURL) || !isOfficialDeepSeekChatModel(modelID) {
		return caps
	}

	fillUnknown := func(destination *string, value string) {
		if *destination == CapabilityUnknown {
			*destination = value
		}
	}
	// DeepSeek's official catalog deliberately returns only id/object/owned_by.
	// Its official Chat Completions contract supplies the missing semantics:
	// string message input, textual assistant output, and SSE streaming. The
	// documented V4 models are text-only; the exact upstream vision experiment
	// is handled separately without generalizing from a model-name prefix.
	fillUnknown(&caps.Chat, CapabilitySupported)
	fillUnknown(&caps.Streaming, CapabilitySupported)
	fillUnknown(&caps.InputText, CapabilitySupported)
	if isOfficialDeepSeekVisionModel(modelID) {
		fillUnknown(&caps.InputImage, CapabilitySupported)
	} else {
		fillUnknown(&caps.InputImage, CapabilityUnsupported)
	}
	fillUnknown(&caps.InputAudio, CapabilityUnsupported)
	fillUnknown(&caps.OutputText, CapabilitySupported)

	if isDocumentedDeepSeekV4Model(modelID) {
		fillUnknown(&caps.Tools, CapabilitySupported)
		fillUnknown(&caps.Reasoning, CapabilitySupported)
	}
	return normalizeCapabilities(caps)
}

func isOfficialDeepSeekBaseURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	hostname := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	return hostname == "api.deepseek.com"
}

func isOfficialDeepSeekChatModel(modelID string) bool {
	switch strings.ToLower(strings.TrimSpace(modelID)) {
	case "deepseek-chat", "deepseek-reasoner", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp", "deepseek-v4-pro":
		return true
	default:
		return false
	}
}

func isDocumentedDeepSeekV4Model(modelID string) bool {
	switch strings.ToLower(strings.TrimSpace(modelID)) {
	case "deepseek-chat", "deepseek-reasoner", "deepseek-v4-flash", "deepseek-v4-pro":
		return true
	default:
		return false
	}
}

func isOfficialDeepSeekVisionModel(modelID string) bool {
	return strings.EqualFold(strings.TrimSpace(modelID), "deepseek-v4-flash-vision-exp")
}

func applyExplicitCapabilities(root map[string]any, caps *Capabilities) {
	applyCapabilityPaths(root, &caps.Chat,
		[]string{"supports_chat"}, []string{"supportsChat"}, []string{"chat"},
		[]string{"capabilities", "chat"})
	applyCapabilityPaths(root, &caps.Streaming,
		[]string{"supports_streaming"}, []string{"supportsStreaming"}, []string{"streaming"}, []string{"stream"},
		[]string{"capabilities", "streaming"}, []string{"capabilities", "stream"})
	applyCapabilityPaths(root, &caps.Tools,
		[]string{"supports_tools"}, []string{"supportsTools"}, []string{"tool_calling"}, []string{"toolCalling"},
		[]string{"function_calling"}, []string{"functionCalling"}, []string{"capabilities", "tools"},
		[]string{"capabilities", "tool_calling"}, []string{"capabilities", "function_calling"})
	applyCapabilityPaths(root, &caps.Reasoning,
		[]string{"supports_reasoning"}, []string{"supportsReasoning"}, []string{"reasoning"}, []string{"thinking"},
		[]string{"capabilities", "reasoning"}, []string{"capabilities", "thinking"}, []string{"capabilities", "effort"})
	applyCapabilityPaths(root, &caps.InputText,
		[]string{"supports_text_input"}, []string{"supportsTextInput"}, []string{"input_text"},
		[]string{"capabilities", "input_text"}, []string{"capabilities", "input", "text"})
	applyCapabilityPaths(root, &caps.InputImage,
		[]string{"supports_image_input"}, []string{"supportsImageInput"}, []string{"supports_images"}, []string{"supportsImages"}, []string{"supports_vision"}, []string{"supportsVision"}, []string{"input_image"},
		[]string{"capabilities", "input_image"}, []string{"capabilities", "input", "image"}, []string{"capabilities", "vision"})
	applyCapabilityPaths(root, &caps.InputAudio,
		[]string{"supports_audio_input"}, []string{"supportsAudioInput"}, []string{"input_audio"},
		[]string{"capabilities", "input_audio"}, []string{"capabilities", "input", "audio"})
	applyCapabilityPaths(root, &caps.OutputText,
		[]string{"supports_text_output"}, []string{"supportsTextOutput"}, []string{"output_text"},
		[]string{"capabilities", "output_text"}, []string{"capabilities", "output", "text"})
	applyCapabilityPaths(root, &caps.OutputImage,
		[]string{"supports_image_output"}, []string{"supportsImageOutput"}, []string{"output_image"},
		[]string{"supports_image_generation"}, []string{"supportsImageGeneration"},
		[]string{"capabilities", "output_image"}, []string{"capabilities", "output", "image"},
		[]string{"capabilities", "image_generation"})
}

func applyCapabilityPaths(root map[string]any, destination *string, paths ...[]string) {
	for _, path := range paths {
		value, ok := metadataPath(root, path)
		if !ok {
			continue
		}
		if capability, valid := metadataCapability(value); valid {
			*destination = capability
			return
		}
	}
}

func metadataCapability(value any) (string, bool) {
	switch typed := value.(type) {
	case bool:
		return boolCapability(typed), true
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case CapabilitySupported, "support", "yes", "true", "enabled", "available":
			return CapabilitySupported, true
		case CapabilityUnsupported, "not_supported", "no", "false", "disabled", "unavailable":
			return CapabilityUnsupported, true
		case CapabilityUnknown:
			return CapabilityUnknown, true
		}
	case map[string]any:
		for _, key := range []string{"supported", "enabled", "available"} {
			if nested, ok := typed[key]; ok {
				return metadataCapability(nested)
			}
		}
	}
	return "", false
}

func firstMetadataStringList(root map[string]any, paths [][]string) ([]string, bool) {
	for _, path := range paths {
		value, ok := metadataPath(root, path)
		if !ok {
			continue
		}
		if values, valid := metadataStringList(value); valid {
			return values, true
		}
	}
	return nil, false
}

func modalityPresent(values []string, wanted string) bool {
	for _, value := range values {
		normalized := strings.ToLower(strings.TrimSpace(value))
		normalized = strings.TrimPrefix(normalized, "input_")
		normalized = strings.TrimPrefix(normalized, "output_")
		if normalized == wanted || strings.HasPrefix(normalized, wanted+"/") {
			return true
		}
		if wanted == "image" && (normalized == "image_url" || normalized == "vision") {
			return true
		}
	}
	return false
}

func anyMetadataString(values []string, wanted ...string) bool {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		set[strings.ToLower(strings.TrimSpace(value))] = struct{}{}
	}
	for _, value := range wanted {
		if _, ok := set[value]; ok {
			return true
		}
	}
	return false
}

func applyTaskCapabilityHints(root map[string]any, caps *Capabilities) {
	var task string
	for _, path := range [][]string{{"task", "name"}, {"task", "id"}, {"task"}, {"pipeline_tag"}, {"pipelineTag"}} {
		value, ok := metadataPath(root, path)
		if !ok {
			continue
		}
		if text, stringOK := value.(string); stringOK {
			task = strings.ToLower(strings.TrimSpace(text))
			break
		}
	}
	if task == "" {
		return
	}
	normalized := strings.NewReplacer("_", " ", "-", " ").Replace(task)
	switch {
	case strings.Contains(normalized, "text generation"), strings.Contains(normalized, "chat completion"):
		caps.Chat = CapabilitySupported
		caps.InputText = CapabilitySupported
		caps.OutputText = CapabilitySupported
	case strings.Contains(normalized, "automatic speech recognition"), strings.Contains(normalized, "speech recognition"), strings.Contains(normalized, "transcription"):
		caps.Chat = CapabilityUnsupported
		caps.InputAudio = CapabilitySupported
		caps.OutputText = CapabilitySupported
	case strings.Contains(normalized, "image to text"), strings.Contains(normalized, "visual question answering"), strings.Contains(normalized, "vision language"):
		caps.Chat = CapabilitySupported
		caps.InputImage = CapabilitySupported
		caps.OutputText = CapabilitySupported
	case strings.Contains(normalized, "image generation"), strings.Contains(normalized, "text to image"):
		caps.Chat = CapabilityUnsupported
		caps.OutputImage = CapabilitySupported
	case strings.Contains(normalized, "text to speech"), strings.Contains(normalized, "speech synthesis"), strings.Contains(normalized, "embedding"):
		caps.Chat = CapabilityUnsupported
	}
}

func applyCapabilityOverrides(base Capabilities, overrides CapabilityOverrides) Capabilities {
	result := normalizeCapabilities(base)
	apply := func(destination *string, override *string) {
		if override != nil {
			*destination = *override
		}
	}
	apply(&result.Chat, overrides.Chat)
	apply(&result.Streaming, overrides.Streaming)
	apply(&result.Tools, overrides.Tools)
	apply(&result.Reasoning, overrides.Reasoning)
	apply(&result.InputText, overrides.InputText)
	apply(&result.InputImage, overrides.InputImage)
	apply(&result.InputAudio, overrides.InputAudio)
	apply(&result.OutputText, overrides.OutputText)
	apply(&result.OutputImage, overrides.OutputImage)
	return normalizeCapabilities(result)
}

func capabilitySource(override *string, upstream string) string {
	if override != nil {
		return "manual"
	}
	if upstream == "" || upstream == CapabilityUnknown {
		return "unknown"
	}
	return "upstream"
}
