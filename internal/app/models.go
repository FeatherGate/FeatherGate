package app

import (
	"encoding/json"
	"time"
)

const (
	ProtocolOpenAI    = "openai"
	ProtocolAnthropic = "anthropic"
	ProtocolGemini    = "gemini"

	CapabilitySupported   = "supported"
	CapabilityUnsupported = "unsupported"
	CapabilityUnknown     = "unknown"
)

type Config struct {
	ManageGoMemory           bool // only the serving process owns the Go runtime limit
	ListenAddr               string
	DatabasePath             string
	APIHost                  string
	AdminHost                string
	UpstreamProxy            string
	RequireProxy             bool
	TrustedLoopbackUpstreams string
	Version                  string
	Commit                   string
	StartedAt                time.Time
}

type Provider struct {
	Revision      string     `json:"revision,omitempty"`
	ID            int64      `json:"id"`
	Name          string     `json:"name"`
	Protocol      string     `json:"protocol"`
	BaseURL       string     `json:"base_url"`
	APIKey        string     `json:"-"`
	APIKeyMasked  string     `json:"api_key_masked"`
	Note          string     `json:"note"`
	ModelOwner    string     `json:"model_owner"`
	AutoSync      bool       `json:"auto_sync"`
	Status        string     `json:"status"`
	LastSyncAt    *time.Time `json:"last_sync_at"`
	NextSyncAt    *time.Time `json:"next_sync_at"`
	LastSyncError string     `json:"last_sync_error,omitempty"`
	ModelCount    int        `json:"model_count"`
	RouteCount    int        `json:"route_count"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

type ProviderModel struct {
	ID                        int64              `json:"id"`
	ProviderID                int64              `json:"provider_id"`
	UpstreamModel             string             `json:"upstream_model"`
	Source                    string             `json:"source"`
	ManagedBySync             bool               `json:"managed_by_sync"`
	MissingStreak             int                `json:"missing_streak"`
	Metadata                  json.RawMessage    `json:"metadata"`
	ContextWindowTokens       *int64             `json:"context_window_tokens"`
	MaxOutputTokens           *int64             `json:"max_output_tokens"`
	SupportedReasoningEfforts *[]string          `json:"supported_reasoning_efforts"`
	ReasoningEffortMap        *map[string]string `json:"reasoning_effort_map"`
	Capabilities              Capabilities       `json:"capabilities"`
	FirstSeenAt               time.Time          `json:"first_seen_at"`
	LastSeenAt                *time.Time         `json:"last_seen_at"`
	Route                     *Route             `json:"route,omitempty"`
}

type Capabilities struct {
	Chat        string `json:"chat"`
	Streaming   string `json:"streaming"`
	Tools       string `json:"tools"`
	Reasoning   string `json:"reasoning"`
	InputText   string `json:"input_text"`
	InputImage  string `json:"input_image"`
	InputAudio  string `json:"input_audio"`
	OutputText  string `json:"output_text"`
	OutputImage string `json:"output_image"`
}

// CapabilityOverrides uses nil to mean "inherit the current provider-model
// discovery value". A pointer to "unknown" is therefore a deliberate manual
// override and remains distinct from an upstream value that is not known yet.
type CapabilityOverrides struct {
	Chat        *string `json:"chat"`
	Streaming   *string `json:"streaming"`
	Tools       *string `json:"tools"`
	Reasoning   *string `json:"reasoning"`
	InputText   *string `json:"input_text"`
	InputImage  *string `json:"input_image"`
	InputAudio  *string `json:"input_audio"`
	OutputText  *string `json:"output_text"`
	OutputImage *string `json:"output_image"`
}

type ProviderModelDefaults struct {
	Capabilities              Capabilities       `json:"capabilities"`
	ContextWindowTokens       *int64             `json:"context_window_tokens"`
	MaxOutputTokens           *int64             `json:"max_output_tokens"`
	SupportedReasoningEfforts *[]string          `json:"supported_reasoning_efforts"`
	ReasoningEffortMap        *map[string]string `json:"reasoning_effort_map"`
}

type Route struct {
	Revision                  string                `json:"revision,omitempty"`
	ID                        int64                 `json:"id"`
	ProviderID                int64                 `json:"provider_id"`
	ProviderName              string                `json:"provider_name,omitempty"`
	ProviderProtocol          string                `json:"provider_protocol,omitempty"`
	ProviderBaseURL           string                `json:"-"`
	ProviderAPIKey            string                `json:"-"`
	ProviderStatus            string                `json:"provider_status,omitempty"`
	ProviderModelID           int64                 `json:"provider_model_id"`
	UpstreamModel             string                `json:"upstream_model"`
	Alias                     string                `json:"route_alias"`
	Enabled                   bool                  `json:"enabled"`
	Available                 bool                  `json:"available"`
	PublicVisible             bool                  `json:"public_visible"`
	CostType                  string                `json:"cost_type"`
	InputPriceNano            *int64                `json:"input_price_nano,omitempty"`
	OutputPriceNano           *int64                `json:"output_price_nano,omitempty"`
	Pricing                   *RoutePricing         `json:"pricing"`
	Capabilities              Capabilities          `json:"capabilities"`
	CapabilityOverrides       CapabilityOverrides   `json:"capability_overrides"`
	UpstreamDefaults          ProviderModelDefaults `json:"upstream_defaults"`
	ContextWindowTokens       *int64                `json:"context_window_tokens"`
	MaxOutputTokens           *int64                `json:"max_output_tokens"`
	SupportedReasoningEfforts *[]string             `json:"supported_reasoning_efforts"`
	ReasoningEffortMap        map[string]string     `json:"reasoning_effort_map"`
	MetadataSources           MetadataSources       `json:"metadata_sources"`
	// The override fields are intentionally excluded from the normal route JSON.
	// They let configuration export preserve inheritance instead of freezing the
	// latest values detected from an upstream model catalog.
	ContextWindowTokensOverride       *int64             `json:"-"`
	MaxOutputTokensOverride           *int64             `json:"-"`
	SupportedReasoningEffortsOverride *[]string          `json:"-"`
	ReasoningEffortMapOverride        *map[string]string `json:"-"`
	ConnectTimeoutSec                 *int               `json:"connect_timeout_sec,omitempty"`
	FirstTokenTimeoutSec              *int               `json:"first_token_timeout_sec,omitempty"`
	TotalTimeoutSec                   *int               `json:"total_timeout_sec,omitempty"`
	CreatedAt                         time.Time          `json:"created_at"`
	UpdatedAt                         time.Time          `json:"updated_at"`
}

type MetadataSources struct {
	ContextWindow      string `json:"context_window"`
	MaxOutput          string `json:"max_output"`
	ReasoningEfforts   string `json:"reasoning_efforts"`
	ReasoningEffortMap string `json:"reasoning_effort_map"`
	Chat               string `json:"chat"`
	Streaming          string `json:"streaming"`
	Tools              string `json:"tools"`
	Reasoning          string `json:"reasoning"`
	InputText          string `json:"input_text"`
	InputImage         string `json:"input_image"`
	InputAudio         string `json:"input_audio"`
	OutputText         string `json:"output_text"`
	OutputImage        string `json:"output_image"`
}

type ModelGroup struct {
	Revision      string    `json:"revision,omitempty"`
	ID            int64     `json:"id"`
	Name          string    `json:"name"`
	Enabled       bool      `json:"enabled"`
	PublicVisible bool      `json:"public_visible"`
	Routes        []Route   `json:"routes,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type PublicModelCatalogEntry struct {
	ID                        string            `json:"id"`
	ContextWindow             *int64            `json:"context_window"`
	MaxOutputTokens           *int64            `json:"max_output_tokens"`
	SupportedReasoningEfforts *[]string         `json:"supported_reasoning_efforts"`
	ReasoningEffortMap        map[string]string `json:"reasoning_effort_map"`
	Capabilities              Capabilities      `json:"capabilities"`
}

type DownstreamKey struct {
	Revision             string             `json:"revision,omitempty"`
	ReasoningPolicy      KeyReasoningPolicy `json:"reasoning_policy"`
	ID                   int64              `json:"id"`
	Name                 string             `json:"name"`
	DisplayPrefix        string             `json:"display_prefix"`
	Last4                string             `json:"last4"`
	Enabled              bool               `json:"enabled"`
	PermissionMode       string             `json:"permission_mode"`
	AllowedModels        []string           `json:"allowed_models,omitempty"`
	RPMLimit             *int               `json:"rpm_limit,omitempty"`
	DailyLimit           *int               `json:"daily_limit,omitempty"`
	SaveContent          bool               `json:"save_content"`
	ContentRetentionDays *int               `json:"content_retention_days,omitempty"`
	LastUsedAt           *time.Time         `json:"last_used_at"`
	CreatedAt            time.Time          `json:"created_at"`
	UpdatedAt            time.Time          `json:"updated_at"`
}

type ChatMessage struct {
	present    messagePresence
	Extensions map[string]json.RawMessage `json:"-"`
	Role       string                     `json:"role"`
	Content    any                        `json:"content,omitempty"`
	Name       string                     `json:"name,omitempty"`
	ToolCallID string                     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall                 `json:"tool_calls,omitempty"`
}

type ChatContentPart struct {
	Type       string          `json:"type"`
	Text       string          `json:"text,omitempty"`
	ImageURL   *ChatImageURL   `json:"image_url,omitempty"`
	InputAudio *ChatInputAudio `json:"input_audio,omitempty"`
}

type ChatImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type ChatInputAudio struct {
	Data   string `json:"data"`
	Format string `json:"format"`
}

type ToolCall struct {
	Extensions map[string]json.RawMessage `json:"-"`
	ID         string                     `json:"id"`
	Type       string                     `json:"type"`
	Function   ToolFunctionCall           `json:"function"`
}

type ToolFunctionCall struct {
	Extensions map[string]json.RawMessage `json:"-"`
	Name       string                     `json:"name"`
	Arguments  string                     `json:"arguments"`
}

type ChatRequest struct {
	transcription *transcriptionForm
	decisions     bool

	ReasoningForced               bool                       `json:"-"`
	ReasoningFallbackFromExplicit bool                       `json:"-"`
	Model                         string                     `json:"model"`
	Messages                      []ChatMessage              `json:"messages"`
	Stream                        bool                       `json:"stream"`
	Tools                         []json.RawMessage          `json:"tools,omitempty"`
	ToolChoice                    json.RawMessage            `json:"tool_choice,omitempty"`
	ReasoningEffort               string                     `json:"reasoning_effort,omitempty"`
	RequiresText                  bool                       `json:"-"`
	RequiresImage                 bool                       `json:"-"`
	RequiresAudio                 bool                       `json:"-"`
	RequiresImageOutput           bool                       `json:"-"`
	ExpectedImageCount            int                        `json:"-"`
	RequiresTextOutput            bool                       `json:"-"`
	Raw                           map[string]json.RawMessage `json:"-"`
}

type Usage struct {
	InputTokens     *int64 `json:"input_tokens,omitempty"`
	OutputTokens    *int64 `json:"output_tokens,omitempty"`
	ReasoningTokens *int64 `json:"reasoning_tokens,omitempty"`
	// Cache hits and cache writes are subsets of InputTokens, as reported upstream.
	CachedInputTokens *int64 `json:"cached_input_tokens,omitempty"`
	CacheWriteTokens  *int64 `json:"cache_write_tokens,omitempty"`
	// AudioInputTokens is a subset of InputTokens; AudioDurationMS is billed audio duration.
	AudioInputTokens *int64 `json:"audio_input_tokens,omitempty"`
	AudioDurationMS  *int64 `json:"audio_duration_ms,omitempty"`
	ServiceTier      string `json:"service_tier,omitempty"`
	Quality          string `json:"quality"`
	// Raw is the upstream usage object, kept for logs and the playground only.
	Raw json.RawMessage `json:"-"`
}

type AttemptLog struct {
	Reasoning        *ReasoningAttemptAudit `json:"reasoning,omitempty"`
	Ordinal          int                    `json:"ordinal"`
	RouteID          int64                  `json:"route_id"`
	RouteAlias       string                 `json:"route_alias"`
	ProviderID       int64                  `json:"provider_id"`
	ProviderName     string                 `json:"provider_name"`
	Status           string                 `json:"status"`
	HTTPStatus       int                    `json:"http_status"`
	SafeError        string                 `json:"safe_error,omitempty"`
	DurationMS       int64                  `json:"duration_ms"`
	TTFTMS           *int64                 `json:"ttft_ms,omitempty"`
	ParameterChanges []string               `json:"parameter_changes,omitempty"`
	Diagnostics      *AttemptDiagnostics    `json:"diagnostics,omitempty"`
	// Playground-only capture of the request sent upstream; never persisted.
	UpstreamRequest *UpstreamRequestDebug `json:"-"`
}

type RequestRecord struct {
	Reasoning        *ReasoningRequestAudit
	Telemetry        *requestTelemetry
	ID               string
	KeyID            int64
	KeyName          string
	ClientModel      string
	GroupID          *int64
	ActualRoute      *Route
	Success          bool
	HTTPStatus       int
	StartedAt        time.Time
	DurationMS       int64
	TTFTMS           *int64
	TPS              *float64
	TPSQuality       string
	Usage            Usage
	CostNano         *int64
	FallbackCount    int
	Attempts         []AttemptLog
	FinalError       string
	PromptJSON       []byte
	ResponseText     string
	SaveContent      bool
	ContentExpiresAt *time.Time
}

type DiscoveryResult struct {
	Models        []DiscoveredModel `json:"models"`
	Authoritative bool              `json:"authoritative"`
	HTTPStatus    int               `json:"http_status"`
	Debug         DiscoveryDebug    `json:"debug,omitempty"`
}

type DiscoveredModel struct {
	ID           string          `json:"id"`
	Metadata     json.RawMessage `json:"metadata,omitempty"`
	Capabilities Capabilities    `json:"capabilities"`
}

// DiscoveryDebug is deliberately bounded and credential-free so the admin
// probe can explain how a base URL was resolved without logging or returning
// an API key. It is not persisted by model synchronization.
type DiscoveryDebug struct {
	URL                  string            `json:"url,omitempty"`
	Method               string            `json:"method,omitempty"`
	Headers              map[string]string `json:"headers,omitempty"`
	ResponseHeaders      map[string]string `json:"response_headers,omitempty"`
	ResponseShape        string            `json:"response_shape,omitempty"`
	FallbackFrom         string            `json:"fallback_from,omitempty"`
	FallbackReason       string            `json:"fallback_reason,omitempty"`
	PageCount            int               `json:"page_count,omitempty"`
	RawResponse          string            `json:"raw_response,omitempty"`
	RawResponseTruncated bool              `json:"raw_response_truncated,omitempty"`
	ReceivedItems        int               `json:"received_items"`
	AcceptedItems        int               `json:"accepted_items"`
	RejectedItems        int               `json:"rejected_items"`
}

type APIError struct {
	Status  int
	Type    string
	Code    string
	Message string
	// Only an actual error status from the final dispatched upstream attempt
	// populates these fields. Provider messages remain administrator-only.
	UpstreamStatus int
	UpstreamCode   string
	RetryAfter     string
	Timeout        *PublicTimeoutFailure
	LastFailure    *PublicTimeoutFailure
	Attempts       int
}

func (e *APIError) Error() string { return e.Message }
