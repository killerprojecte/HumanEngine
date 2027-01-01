// Consolidated V2 builtin plugin validation & safe network diagnostic vocabulary.

/** Public diagnostic vocabulary. Never include submitted values or unknown property names. */
export const snowLumaFields = [
  'configuration',
  'transport',
  'url',
  'accountId',
  'token',
  'clearToken',
  'credentialEnv',
  'eventToken',
  'clearEventToken',
  'eventHost',
  'eventPort',
  'eventPath',
  'eventCredentialEnv',
] as const
export const snowLumaReasons = [
  'required',
  'invalid_type',
  'invalid_value',
  'invalid_url',
  'websocket_scheme_required',
  'http_scheme_required',
  'url_credentials_forbidden',
  'url_query_forbidden',
  'url_fragment_forbidden',
  'invalid_event_path',
  'invalid_port',
  'conflicting_credential_change',
] as const
export type SnowLumaIssue = {
  field: (typeof snowLumaFields)[number]
  reason: (typeof snowLumaReasons)[number]
}
export function isSnowLumaIssue(value: unknown): value is SnowLumaIssue {
  if (!value || typeof value !== 'object') return false
  const item = value as Record<string, unknown>
  return (
    snowLumaFields.includes(item.field as SnowLumaIssue['field']) &&
    snowLumaReasons.includes(item.reason as SnowLumaIssue['reason'])
  )
}
export function snowLumaValidationInput(value: Record<string, unknown>): Record<string, unknown> {
  const result = { ...value }
  if (value.transport === undefined || value.transport === 'websocket') {
    for (const key of [
      'eventHost',
      'eventPort',
      'eventPath',
      'eventCredentialEnv',
      'eventToken',
      'clearEventToken',
    ])
      delete result[key]
  }
  return result
}
export function getSnowLumaIssues(value: Record<string, unknown>): SnowLumaIssue[] {
  const issues: SnowLumaIssue[] = [],
    http = value.transport === 'http'
  const add = (field: SnowLumaIssue['field'], reason: SnowLumaIssue['reason']) =>
    issues.push({ field, reason })
  if (typeof value.accountId !== 'string' || !value.accountId.trim()) add('accountId', 'required')
  if (typeof value.url !== 'string' || !value.url.trim()) add('url', 'required')
  else {
    const scheme = http ? 'http_scheme_required' : 'websocket_scheme_required'
    if (!(http ? /^https?:\/\//i : /^wss?:\/\//i).test(value.url)) add('url', scheme)
    else {
      try {
        const url = new URL(value.url)
        if (!url.hostname) add('url', 'invalid_url')
        if (url.username || url.password) add('url', 'url_credentials_forbidden')
        if (url.search) add('url', 'url_query_forbidden')
        if (url.hash) add('url', 'url_fragment_forbidden')
      } catch {
        add('url', 'invalid_url')
      }
    }
  }
  if (value.clearToken && value.token) add('token', 'conflicting_credential_change')
  if (http) {
    if (value.clearEventToken && value.eventToken)
      add('eventToken', 'conflicting_credential_change')
    if (value.eventPort === undefined) add('eventPort', 'required')
    else if (
      typeof value.eventPort !== 'number' ||
      !Number.isInteger(value.eventPort) ||
      value.eventPort < 1 ||
      value.eventPort > 65535
    )
      add('eventPort', 'invalid_port')
    if (
      value.eventPath !== undefined &&
      (typeof value.eventPath !== 'string' ||
        !/^\/[a-zA-Z0-9/_-]+$/.test(value.eventPath) ||
        value.eventPath.includes('//'))
    )
      add('eventPath', 'invalid_event_path')
  }
  return issues
}

export const webSearchFields = [
  'provider',
  'fallbackProvider',
  'allowExperimentalHtml',
  'maxResults',
  'timeoutMs',
  'maxResponseBytes',
  'maxConcurrency',
  'tavilyKey',
  'clearTavilyKey',
  'youKey',
  'clearYouKey',
  'deepseekKey',
  'clearDeepseekKey',
] as const
export interface WebSearchIssue {
  field: (typeof webSearchFields)[number]
  reason: 'required' | 'invalid_value'
}
export function isWebSearchIssue(value: unknown): value is WebSearchIssue {
  if (!value || typeof value !== 'object') return false
  const issue = value as Record<string, unknown>
  return (
    webSearchFields.includes(issue.field as WebSearchIssue['field']) &&
    ['required', 'invalid_value'].includes(String(issue.reason))
  )
}
export function getWebSearchIssues(value: Record<string, unknown>): WebSearchIssue[] {
  const issues: WebSearchIssue[] = []
  const html = ['bing', 'google', 'sogou', 'duckduckgo']
  if (
    (html.includes(String(value.provider)) || html.includes(String(value.fallbackProvider))) &&
    value.allowExperimentalHtml !== true
  )
    issues.push({ field: 'allowExperimentalHtml', reason: 'required' })
  for (const [key, clear] of [
    ['tavilyKey', 'clearTavilyKey'],
    ['youKey', 'clearYouKey'],
    ['deepseekKey', 'clearDeepseekKey'],
  ] as const)
    if (value[key] && value[clear]) issues.push({ field: key, reason: 'invalid_value' })
  return issues
}

/** Public diagnostic vocabulary. Never expose arbitrary exception messages. */
export const pluginStartupErrorCodes = [
  'secret_key_unavailable',
  'secret_key_missing',
  'secret_key_permissions',
  'secret_key_invalid',
  'secret_decryption_failed',
  'plugin_setup_failed',
  'plugin_disabled',
  'invalid_plugin_configuration',
  'credential_not_configured',
  'event_credential_not_configured',
  'account_mismatch',
  'connection_failed',
  'connection_closed',
  'request_timeout',
  'request_cancelled',
  'adapter_not_connected',
  'adapter_disposed',
  'invalid_websocket_url',
  'invalid_http_url',
  'invalid_http_event_configuration',
  'http_event_listen_failed',
  'http_action_failed',
  'http_request_failed',
  'invalid_http_response',
  'http_response_too_large',
  'invalid_payload',
  'invalid_identifier',
  'unsupported',
  'invalid_action_parameters',
  'platform_action_failed',
] as const
export type PluginStartupErrorCode = (typeof pluginStartupErrorCodes)[number]
export function isPluginStartupErrorCode(value: unknown): value is PluginStartupErrorCode {
  return typeof value === 'string' && (pluginStartupErrorCodes as readonly string[]).includes(value)
}

export interface SafeNetworkDetails {
  systemCode?: string
  httpStatus?: number
}
const systemCodes = new Set([
  'ECONNREFUSED',
  'ECONNRESET',
  'ENOTFOUND',
  'EAI_AGAIN',
  'EHOSTUNREACH',
  'ENETUNREACH',
  'ETIMEDOUT',
  'EADDRINUSE',
  'EADDRNOTAVAIL',
  'EACCES',
  'EPERM',
  'EPIPE',
  'CERT_HAS_EXPIRED',
  'DEPTH_ZERO_SELF_SIGNED_CERT',
  'ERR_TLS_CERT_ALTNAME_INVALID',
  'UNABLE_TO_VERIFY_LEAF_SIGNATURE',
  'SELF_SIGNED_CERT_IN_CHAIN',
  'UND_ERR_CONNECT_TIMEOUT',
])
export function safeNetworkDetails(value: unknown): SafeNetworkDetails {
  if (!value || typeof value !== 'object') return {}
  const item = value as Record<string, unknown>
  const cause =
    item.cause && typeof item.cause === 'object' ? (item.cause as Record<string, unknown>) : {}
  const code = item.systemCode ?? item.code ?? cause.code
  return {
    ...(typeof code === 'string' && systemCodes.has(code) ? { systemCode: code } : {}),
    ...(typeof item.httpStatus === 'number' &&
    Number.isInteger(item.httpStatus) &&
    item.httpStatus >= 100 &&
    item.httpStatus <= 599
      ? { httpStatus: item.httpStatus }
      : {}),
  }
}
