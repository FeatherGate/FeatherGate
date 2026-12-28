export type Protocol = 'openai' | 'anthropic' | 'gemini'
export type Capability = 'supported' | 'unsupported' | 'unknown'
export type CapabilityKey = 'chat' | 'streaming' | 'tools' | 'reasoning' | 'input_text' | 'input_image' | 'input_audio' | 'output_text' | 'output_image'
export type CapabilitySet = Record<CapabilityKey, Capability>
export type CapabilityOverrides = Record<CapabilityKey, Capability | null>
export type CostType = 'free' | 'paid' | 'unknown'
export type ReasoningEffort = 'default' | 'none' | 'minimal' | 'low' | 'medium' | 'high' | 'xhigh' | 'max' | 'adaptive'
export type ForcedReasoningEffort = Exclude<ReasoningEffort, 'default'>
export interface KeyReasoningRule {
  mode: 'follow' | 'force'
  effort?: ForcedReasoningEffort
}
export interface KeyReasoningPolicy {
  default: KeyReasoningRule
  models?: Record<string, KeyReasoningRule>
}
export interface RequestReasoning {
  version: 1
  received_effort: string
  received_parameters?: Record<string, string | number | boolean>
  policy_mode: 'follow' | 'force'
  policy_scope: 'default' | 'model'
  policy_effort?: string
  effective_effort: string
}
export interface AttemptReasoning {
  input_effort: string
  mapped_effort: string
  protocol: string
  upstream_model: string
  dispatch_state: 'not_sent' | 'prepared' | 'dispatch_attempted'
  // The level taken from those the Route declares, before its own mapping.
  route_effort?: string
  route_effort_rule?: 'nearest'
  // Set when no reasoning parameter was sent, or by 2026.10.27.1 when the nearest level was.
  fallback?: { effective_effort: string; reason_code: string; reason: string; trigger_http_status?: number }
  parameters: Record<string, string | number | boolean>
  capture_state?: 'captured' | 'unavailable'
}

export interface SessionUser {
  username: string
  must_change_password: boolean
}

export type SettingsSection = 'gateway' | 'retention' | 'account' | 'config' | 'status' | 'display'

export interface ImportSettingChange {
  field: string
  current: number | boolean | null
  incoming: number | boolean
}

export interface SessionResponse {
  authenticated: boolean
  csrf_token?: string
  user?: SessionUser
}

export interface Provider {
  id: number
  // Names the stored state an edit is based on; the gateway refuses to save over another one.
  revision?: string
  name: string
  protocol: Protocol
  base_url: string
  api_key_masked?: string
  status: 'ready' | 'pending_config' | 'disabled'
  note?: string
  auto_sync: boolean
  model_owner?: string
  last_sync_at?: number | string | null
  next_sync_at?: number | string | null
  last_sync_error?: string
  model_count?: number
  route_count?: number
}

export interface DiscoveredModel {
  id: number
  provider_id: number
  upstream_model: string
  source: 'discovered' | 'manual'
  missing_streak: number
  available?: boolean
  route_id?: number | null
  route?: Route | null
  capabilities?: Record<string, Capability>
  metadata?: Record<string, unknown>
  context_window_tokens?: number | null
  max_output_tokens?: number | null
  supported_reasoning_efforts?: ReasoningEffort[] | null
  reasoning_effort_map?: Partial<Record<ReasoningEffort, ReasoningEffort>> | null
  first_seen_at?: number | string
  last_seen_at?: number | string
}

// Prices beyond the standard token prices. Absent fields are unknown.
export interface RoutePricing {
  cached_input_price_nano?: number
  cache_write_price_nano?: number
  audio_input_price_nano?: number
  audio_minute_price_nano?: number
  long_context_threshold_tokens?: number
  long_context_input_multiplier_milli?: number
  long_context_output_multiplier_milli?: number
}

export type MetadataSource = 'upstream' | 'documentation' | 'manual' | 'unknown'

export interface Route {
  id: number
  revision?: string
  provider_id: number
  provider_model_id: number
  provider_name: string
  provider_protocol?: Protocol
  upstream_model: string
  route_alias: string
  enabled: boolean
  availability?: 'available' | 'unavailable'
  available: boolean
  public_visible: boolean
  cost_type: CostType
  input_price_nano?: number | null
  output_price_nano?: number | null
  pricing?: RoutePricing | null
  capabilities: CapabilitySet
  capability_overrides?: CapabilityOverrides
  upstream_defaults?: {
    capabilities: CapabilitySet
    context_window_tokens?: number | null
    max_output_tokens?: number | null
    supported_reasoning_efforts?: ReasoningEffort[] | null
    reasoning_effort_map?: Partial<Record<ReasoningEffort, ReasoningEffort>> | null
  }
  context_window_tokens?: number | null
  max_output_tokens?: number | null
  supported_reasoning_efforts?: ReasoningEffort[] | null
  reasoning_effort_map?: Partial<Record<ReasoningEffort, ReasoningEffort>> | null
  metadata_sources?: Record<CapabilityKey | 'context_window' | 'max_output' | 'reasoning_efforts' | 'reasoning_effort_map', MetadataSource>
  connect_timeout_sec?: number | null
  first_token_timeout_sec?: number | null
  total_timeout_sec?: number | null
}

export interface ModelGroupRoute {
  route_id: number
  route_alias: string
  provider_name: string
  position: number
  cost_type: CostType
  availability: 'available' | 'unavailable'
  capabilities?: Route['capabilities']
}

export interface ModelGroup {
  id: number
  revision?: string
  name: string
  enabled: boolean
  routes: Route[]
  public_visible?: boolean
  capability_summary?: Record<string, { supported: number; unknown: number; total: number }>
}

export interface PublicModel {
  id: string
  kind: 'group' | 'route'
  supported_reasoning_efforts?: ReasoningEffort[] | null
}

export interface DownstreamKey {
  id: number
  revision?: string
  name: string
  masked_key?: string
  display_prefix?: string
  last4?: string
  enabled: boolean
  permission_mode: 'all' | 'selected'
  allowed_models?: string[]
  reasoning_policy?: KeyReasoningPolicy | null
  rpm_limit?: number | null
  daily_limit?: number | null
  save_content: boolean
  content_retention_days?: number | null
  created_at?: number | string
  last_used_at?: number | string | null
}

export type RequestOutcome = 'success' | 'failed' | 'downstream_closed' | 'completed_then_closed'
export type DeliveryMode = 'native_stream' | 'native_responses' | 'legacy_stream' | 'nonstream' | 'nonstream_synthesized' | 'unknown'
export type TPSBasis = 'output_arrival' | 'legacy' | 'unknown'
export type TPSQuality = 'real' | 'approximate' | 'estimated' | 'unknown'

export interface PerformanceMetrics {
  tps?: number | null
  tps_quality?: TPSQuality
  delivery_mode?: DeliveryMode
  tps_basis?: TPSBasis
}

export interface StreamDiagnostics {
  delivery_mode?: DeliveryMode
  timing_version?: 1
  headers_ms?: number
  first_event_ms?: number
  progress_first_ms?: number
  progress_last_ms?: number
  progress_events?: number
  idle_timeout_ms?: number
  output_first_ms?: number
  output_last_ms?: number
  output_events?: number
  reasoning_observed?: boolean
  finish_reasons: Record<string, string>
  expected_choices?: number
  all_choices_finished?: boolean
  usage_received?: boolean
  terminal_received?: boolean
  completion_forwarded?: boolean
}

export interface AttemptDiagnostics {
  version: 1
  error_code?: string
  error_stage?: string
  error_source?: string
  upstream_request_id?: string
  provider_error_code?: string
  provider_error_message?: string
  stream?: StreamDiagnostics
  request_outcome?: RequestOutcome
}

export interface RequestAttempt {
  ordinal: number
  route: string
  provider: string
  state: string
  upstream_status?: number | null
  error?: string | null
  duration_ms?: number
  ttft_ms?: number | null
  parameter_changes?: unknown[]
  diagnostics?: AttemptDiagnostics
  reasoning?: AttemptReasoning
}

export type PageKey = 'dashboard' | 'providers' | 'routes' | 'groups' | 'keys' | 'probe' | 'playground' | 'requests' | 'usage' | 'settings'

// Requests the gateway has not finished: still being handled, or cut off by a restart.
export type UnfinishedState = 'running' | 'interrupted'

export interface RequestRecord extends PerformanceMetrics {
  id: number | string
  state?: UnfinishedState
  started_at: number | string
  source: 'api' | 'playground'
  key_name: string
  client_model: string
  actual_route?: string | null
  provider?: string | null
  success: boolean
  status_code: number
  fallback_count: number
  duration_ms: number
  ttft_ms?: number | null
  input_tokens?: number | null
  output_tokens?: number | null
  reasoning_tokens?: number | null
  reasoning?: RequestReasoning
  usage_quality: 'real' | 'estimated' | 'unknown'
  cost?: string | null
  cost_quality?: 'real' | 'estimated' | 'unknown' | 'free'
  error_code?: string | null
  diagnostics?: AttemptDiagnostics
  attempts: RequestAttempt[]
  last_attempt?: { route: string; provider: string } // the last one that names a Route
  endpoint?: string
  stream_outcome?: string
  first_event_ms?: number
  first_visible_text_ms?: number
  cached_input_tokens?: number
  cache_write_tokens?: number
  audio_input_tokens?: number
  audio_duration_seconds?: number
  service_tier?: string
  usage_raw?: unknown
  // Kept only while the key's retention period lasts.
  content?: { messages: unknown; response?: string }
}

export interface ApiList<T> {
  items: T[]
  total?: number
}

export interface DashboardData {
  today_requests: number
  today_input_tokens: number
  today_output_tokens: number
  today_cost?: string | null
  unknown_cost_requests?: number
  today_running: number
  running: number | null
  today_finished: number
  today_successes: number | null
  today_incomplete: number | null
  today_success_rate: number | null
  group_total: number | null
  provider_count: number
  enabled_route_count: number
  model_group_count: number
  downstream_key_count: number
  recent_requests: RequestRecord[]
  request_days: Array<{ label: string; requests: number; input_tokens: number; output_tokens: number }>
  group_share: Array<{ label: string; value: number }>
  route_usage: Array<{ label: string; value: number }>
}

export interface SystemStatus {
  uptime_seconds: number
  version: string
  git_commit: string
  memory_bytes: number
  database_bytes: number
  disk_total_bytes: number
  disk_free_bytes: number
  sqlite_status: string
  last_provider_sync_at?: number | string | null
  next_provider_sync_at?: number | string | null
  last_cleanup_at?: number | string | null
}

export type JsonObject = Record<string, unknown>
