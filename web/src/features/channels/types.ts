import { z } from 'zod'

// ============================================================================
// Channel Schema & Types
// ============================================================================

export const channelInfoSchema = z.object({
  is_multi_key: z.boolean().default(false),
  multi_key_size: z.number().default(0),
  multi_key_status_list: z.record(z.string(), z.number()).optional(),
  multi_key_disabled_reason: z.record(z.string(), z.string()).optional(),
  multi_key_disabled_time: z.record(z.string(), z.number()).optional(),
  multi_key_polling_index: z.number().default(0),
  multi_key_mode: z.enum(['random', 'polling']).default('random'),
})

export type ChannelInfo = z.infer<typeof channelInfoSchema>

export const channelSchema = z.object({
  id: z.number(),
  type: z.number(),
  key: z.string(),
  openai_organization: z.string().nullish(),
  test_model: z.string().nullish(),
  status: z.number(), // 1: enabled, 0: manual disabled, 2: auto disabled
  name: z.string(),
  weight: z.number().nullish(),
  created_time: z.number(),
  test_time: z.number(),
  response_time: z.number(), // in milliseconds
  base_url: z.string().nullish(),
  other: z.string().default(''),
  balance: z.number().default(0), // in USD
  balance_updated_time: z.number(),
  models: z.string().default(''),
  group: z.string().default('default'),
  used_quota: z.number().default(0),
  model_mapping: z.string().nullish(),
  status_code_mapping: z.string().nullish(),
  priority: z.number().nullish(),
  auto_ban: z.number().nullish(),
  fallback_sequence: z.string().nullish(),
  other_info: z.string().default(''),
  tag: z.string().nullish(),
  setting: z.string().nullish(),
  param_override: z.string().nullish(),
  header_override: z.string().nullish(),
  remark: z.string().default(''),
  max_input_tokens: z.number().default(0),
  channel_info: channelInfoSchema.default({
    is_multi_key: false,
    multi_key_size: 0,
    multi_key_polling_index: 0,
    multi_key_mode: 'random',
  }),
  settings: z.string().default('{}'), // other_settings JSON
  speed_protection: z
    .object({
      enabled: z.boolean().default(false),
      groups: z.array(z.string()).default([]),
      active_groups: z.array(z.string()).default([]),
    })
    .default({ enabled: false, groups: [], active_groups: [] }),
})

export type Channel = z.infer<typeof channelSchema>

// ============================================================================
// Channel Settings Types
// ============================================================================

export interface ChannelSettings {
  force_format?: boolean
  thinking_to_content?: boolean
  proxy?: string
  pass_through_body_enabled?: boolean
  gzip_enabled?: boolean
  upstream_connection_prewarm_enabled?: boolean
  system_prompt?: string
  system_prompt_override?: boolean
  http_protocol?: 'auto' | 'http1' | string
  http2_connection_shards?: number
}

export interface ChannelOtherSettings {
  channel_concurrency_limit?: number
  channel_rpm_limit?: number
  // Same-channel retries after an upstream error, with 1s, 2s, 3s... backoff.
  channel_retry_times?: number
  // Keep the channel-retry budget active while this channel is serving as a
  // fallback; only meaningful when channel_retry_times > 0.
  fallback_retry_enabled?: boolean
  // Per-channel TPM throttle: total tokens per minute, minus the buffer
  // headroom before enforcement; "" / reject / queue switches the mode.
  channel_tpm_limit?: number
  channel_tpm_buffer?: number
  channel_limit_mode?: '' | 'reject' | 'queue'
  rewrite_upstream_429?: boolean
  speed_protection_enabled?: boolean
  speed_protection_groups?: string[]
  azure_responses_version?: string
  vertex_key_type?: 'json' | 'api_key'
  openrouter_enterprise?: boolean
  aws_key_type?: 'ak_sk' | 'api_key'
  allow_service_tier?: boolean
  disable_store?: boolean
  allow_safety_identifier?: boolean
  allow_include_obfuscation?: boolean
  allow_inference_geo?: boolean
  allow_speed?: boolean
  claude_beta_query?: boolean
  disable_task_polling_sleep?: boolean
  station_cache_enabled?: boolean
  simulated_cache_creation_enabled?: boolean
  fake_non_stream_enabled?: boolean
  // Gateway emits a placeholder thinking word downstream within 0.5-1.4s so the
  // upstream real first token has time to arrive; chat streaming only.
  fast_first_token_enabled?: boolean
  video_frame_extraction_enabled?: boolean
  disable_protocol_conversion?: boolean
  upstream_model_update_check_enabled?: boolean
  upstream_model_update_auto_sync_enabled?: boolean
  upstream_model_update_ignored_models?: string[]
  upstream_model_update_last_check_time?: number
  upstream_model_update_last_detected_models?: string[]
  advanced_custom?: AdvancedCustomConfig
}

export interface AdvancedCustomConfig {
  advanced_routes?: AdvancedCustomRoute[]
}

export interface AdvancedCustomRoute {
  incoming_path?: string
  upstream_path?: string
  converter?: AdvancedCustomConverter
  models?: string[]
  auth?: AdvancedCustomRouteAuth
}

export interface AdvancedCustomRouteAuth {
  type?: AdvancedCustomAuthType
  name?: string
  value?: string
}

export type AdvancedCustomConverter =
  | 'none'
  | 'anthropic_messages_to_openai_chat_completions'
  | 'openai_chat_completions_to_anthropic_messages'
  | 'openai_chat_completions_to_openai_responses'
  | 'openai_responses_to_openai_chat_completions'
  | 'openai_responses_to_gemini_generate_content'
  | 'gemini_generate_content_to_openai_chat_completions'
  | 'openai_chat_completions_to_gemini_generate_content'

export type AdvancedCustomAuthType = 'none' | 'header' | 'query'

// ============================================================================
// API Response Types
// ============================================================================

export interface OpencodeUsageWindow {
  used_micro_usd: number
  limit_micro_usd: number
  remaining_micro_usd: number
  used_usd: number
  limit_usd: number
  remaining_usd: number
  percent: number
  reset_at: number
}

export interface OpencodeUsageSnapshot {
  channel_id: number
  five_hour: OpencodeUsageWindow
  week: OpencodeUsageWindow
  month: OpencodeUsageWindow
  pool: OpencodeUsageWindow
  flash_pool?: OpencodeUsageWindow
  glm_pool?: OpencodeUsageWindow
  v41_pool?: OpencodeUsageWindow
  pro_pool?: OpencodeUsageWindow
  flash_pool_active?: boolean
  glm_pool_active?: boolean
  v41_pool_active?: boolean
  pro_pool_active?: boolean
  split_pools?: boolean
  peak_pool?: OpencodeUsageWindow
  off_peak_pool?: OpencodeUsageWindow
  pricing_period: 'peak' | 'off_peak' | '' | ''
  rpm_count: number
  rpm_limit: number
  rpm_reset_at: number
  concurrency_count: number
  concurrency_limit: number
  calibration: {
    last_attempt_at: number
    last_success_at: number
    next_at: number
    last_error?: string
  }
}

export interface OpencodeUsageResponse {
  success: boolean
  message?: string
  data?: OpencodeUsageSnapshot
}

export interface CommandUsageSnapshot {
  channel_id: number
  five_hour: OpencodeUsageWindow
  week: OpencodeUsageWindow
  month: OpencodeUsageWindow
  pool: OpencodeUsageWindow
  flash_pool?: OpencodeUsageWindow
  v41_pool?: OpencodeUsageWindow
  pro_pool?: OpencodeUsageWindow
  split_pools?: boolean
  pooled?: boolean
  flash_pool_active?: boolean
  v41_pool_active?: boolean
  pro_pool_active?: boolean
  peak_pool?: OpencodeUsageWindow
  off_peak_pool?: OpencodeUsageWindow
  pricing_period: 'peak' | 'off_peak' | ''
  rpm_count: number
  rpm_limit: number
  rpm_reset_at: number
  concurrency_count: number
  concurrency_limit: number
}

export interface CommandUsageResponse {
  success: boolean
  message?: string
  data?: CommandUsageSnapshot
}

// ============================================================================
// Command Go Account Pool
// ============================================================================

export type CommandGoAccountStatus = 'active' | 'error' | 'no_quota'

export type CommandGoQuotaWindow = {
  used: number
  cap: number
  percent: number
  reset_at: number
  /** 美元等值（展示用，无法换算时为 0）。 */
  used_usd?: number
  cap_usd?: number
}

export type CommandGoMonthlyQuotaWindow = CommandGoQuotaWindow & {
  remaining: number
  total: number
  remaining_usd?: number
}

export interface CommandGoAccountCredits {
  monthly: number
  purchased: number
  free: number
  total_remaining: number
}

export interface CommandGoAccountWindows {
  five_hour: CommandGoQuotaWindow
  weekly: CommandGoQuotaWindow
  monthly: CommandGoMonthlyQuotaWindow
}

export interface CommandGoAccount {
  id: number
  name: string
  key_mask: string
  status: CommandGoAccountStatus
  consecutive_failures: number
  last_error: string
  last_used_at: number
  last_refreshed_at: number
  plan_id: string
  quota_available: boolean
  credits: CommandGoAccountCredits
  windows: CommandGoAccountWindows
}

export interface CommandGoAccountSummary {
  total: number
  active: number
  error: number
  no_quota: number
}

export interface CommandGoAccountsResponse {
  success: boolean
  message?: string
  data?: {
    accounts: CommandGoAccount[]
    summary: CommandGoAccountSummary
  }
}

export interface CommandGoAccountKeyResponse {
  success: boolean
  message?: string
  data?: {
    key: string
  }
}

export interface CommandGoAccountRef {
  id: number
  name: string
}

export interface CommandGoImportAccountsResponse {
  success: boolean
  message?: string
  data?: {
    created: CommandGoAccountRef[]
    existing: CommandGoAccountRef[]
    invalid: number
  }
}

export interface CommandGoRefreshAllResponse {
  success: boolean
  message?: string
  data?: {
    refreshed: number
    failed: Array<{ id: number; name: string; error: string }>
  }
}

export interface CommandGoRefreshAccountResponse {
  success: boolean
  message?: string
  data?: CommandGoAccount
}

export interface CommandGoRecoverAccountsResponse {
  success: boolean
  message?: string
  data?: {
    updated: number
  }
}

export interface CommandGoDeleteAccountsResponse {
  success: boolean
  message?: string
  data?: {
    deleted: number
  }
}

export interface CommandGoDeleteAccountsParams {
  ids?: number[]
  status?: 'error' | 'no_quota'
}

export interface ChannelQueueItem {
  request_id: string
  user_id: number
  username: string
  group: string
  model: string
  input_tokens: number
  queued_at: number
  kind: 'concurrency' | 'tpm' | string
  position: number
}

export interface ChannelConcurrencyUsageSnapshot {
  channel_id: number
  rpm_count: number
  rpm_limit: number
  rpm_reset_at: number
  concurrency_count: number
  concurrency_limit: number
  tpm_limit: number
  tpm_buffer: number
  tpm_effective: number
  tpm_count: number
  tpm_reset_at: number
  limit_mode: string
  queued_concurrency_count: number
  queued_tpm_count: number
  queue_eta_seconds: number
  queue_items: ChannelQueueItem[]
}

export interface ChannelConcurrencyUsageResponse {
  success: boolean
  message?: string
  data?: ChannelConcurrencyUsageSnapshot
}

export type ChannelRPMUsageSnapshot = ChannelConcurrencyUsageSnapshot
export type ChannelRPMUsageResponse = ChannelConcurrencyUsageResponse

export interface CodeProviderSessionUsage {
  channel_id: number
  channel_name: string
  channel_type: number
  active_sessions: number
  capacity: number
}

export interface CodeProviderSessionUsageResponse {
  success: boolean
  message?: string
  data?: CodeProviderSessionUsage[]
}

export interface CodeProviderUsageOverrideRequest {
  five_hour_used_usd: number
  week_used_usd: number
  month_used_usd: number
  pool_used_usd?: number
  peak_pool_used_usd?: number
  off_peak_pool_used_usd?: number
  flash_pool_used_usd?: number
  glm_pool_used_usd?: number
  v41_pool_used_usd?: number
  pro_pool_used_usd?: number
}

export interface GetChannelsResponse {
  success: boolean
  message?: string
  data?: {
    items: Channel[]
    total: number
    page: number
    page_size: number
    type_counts?: Record<string, number>
    fallback_channel_ids?: number[]
    fallback_channels?: Channel[]
  }
}

export interface SearchChannelsResponse {
  success: boolean
  message?: string
  data?: {
    items: Channel[]
    total: number
    type_counts?: Record<string, number>
    fallback_channel_ids?: number[]
  }
}

export interface GetChannelResponse {
  success: boolean
  message?: string
  data?: Channel
}

export interface ChannelOpsResponse {
  success: boolean
  message?: string
  data?: {
    retry_times: number
  }
}

export interface ChannelTestResponse {
  success: boolean
  message?: string
  error_code?: string
  time?: number
  source_status_code?: number
  data?: {
    response_time?: number
    error?: string
  }
}

export interface ChannelBalanceResponse {
  success: boolean
  message?: string
  balance?: number
  currency?: string
  raw_response?: string
  usage?: OpencodeUsageSnapshot
}

export interface FetchModelsResponse {
  success: boolean
  message?: string
  data?: string[]
}

export interface CopyChannelResponse {
  success: boolean
  message?: string
  data?: {
    id: number
  }
}

// ============================================================================
// Multi-Key Management Types
// ============================================================================

export interface KeyStatus {
  index: number
  status: number // 1: enabled, 2: manual disabled, 3: auto disabled
  disabled_time?: number
  reason?: string
  key_preview?: string
}

export type MultiKeyConfirmAction = {
  type:
    | 'enable'
    | 'disable'
    | 'delete'
    | 'enable-all'
    | 'disable-all'
    | 'delete-disabled'
  keyIndex?: number
}

export interface MultiKeyStatusResponse {
  success: boolean
  message?: string
  data?: {
    keys: KeyStatus[]
    total: number
    page: number
    page_size: number
    total_pages: number
    enabled_count: number
    manual_disabled_count: number
    auto_disabled_count: number
  }
}

// ============================================================================
// API Request Parameters
// ============================================================================

export type ChannelSortBy =
  | 'id'
  | 'name'
  | 'priority'
  | 'balance'
  | 'response_time'
  | 'test_time'

export type ChannelSortOrder = 'asc' | 'desc'

export interface GetChannelsParams {
  p?: number
  page_size?: number
  status?: string // 'enabled', 'disabled', or empty for all
  type?: number
  group?: string
  id_sort?: boolean
  tag_mode?: boolean
  sort_by?: ChannelSortBy
  sort_order?: ChannelSortOrder
}

export interface SearchChannelsParams {
  keyword?: string
  group?: string
  model?: string
  status?: string
  type?: number
  id_sort?: boolean
  tag_mode?: boolean
  sort_by?: ChannelSortBy
  sort_order?: ChannelSortOrder
  p?: number
  page_size?: number
}

export interface ChannelTestParams {
  test_model?: string
}

export interface CopyChannelParams {
  suffix?: string
  reset_balance?: boolean
}

export interface MultiKeyManageParams {
  channel_id: number
  action:
    | 'get_key_status'
    | 'disable_key'
    | 'enable_key'
    | 'enable_all_keys'
    | 'disable_all_keys'
    | 'delete_key'
    | 'delete_disabled_keys'
  key_index?: number
  page?: number
  page_size?: number
  status?: number // 1=enabled, 2=manual_disabled, 3=auto_disabled
}

export interface BatchDeleteParams {
  ids: number[]
}

export interface BatchSetTagParams {
  ids: number[]
  tag: string | null
}

export interface TagOperationParams {
  tag: string
  new_tag?: string
  priority?: number
  weight?: number
  model_mapping?: string
  models?: string
  groups?: string
}

// ============================================================================
// Form Data Types
// ============================================================================

export interface ChannelFormData {
  name: string
  type: number
  base_url: string
  key: string
  openai_organization?: string
  models: string
  group: string
  model_mapping?: string
  priority?: number
  weight?: number
  test_model?: string
  auto_ban?: number
  status: number
  status_code_mapping?: string
  tag?: string
  remark?: string
  setting?: string
  param_override?: string
  header_override?: string
  settings?: string
  other?: string
  // Multi-key specific
  multi_key_mode?: 'single' | 'batch' | 'multi_to_single'
  multi_key_type?: 'random' | 'polling'
  batch_add_set_key_prefix_2_name?: boolean
}

// ============================================================================
// Add Channel Request (special structure)
// ============================================================================

export interface AddChannelRequest {
  mode: 'single' | 'batch' | 'multi_to_single'
  multi_key_mode?: 'random' | 'polling'
  batch_add_set_key_prefix_2_name?: boolean
  channel: Partial<Channel>
}
