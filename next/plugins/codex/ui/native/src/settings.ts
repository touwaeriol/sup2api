import type { Rule, Rules } from '@sub2api/ui'
import type { AutomationDefaults, ThresholdDir } from './host'
import { isLinuxUserAgent } from './presets/parser'

// The plugin settings (Go: codex.Settings, checked again by parseSettings,
// which is final): the client headers of the accounts that set none, ""
// for the built-in ones; the session pools; native Responses WebSocket and its
// per-account upstream connection cap; client telemetry; encrypted content
// rectification; and global quota/credits automation.
export interface CodexSettingsValue extends Record<string, unknown> {
  user_agent?: string
  originator?: string
  session_pool_size?: number
  session_ttl_minutes?: number
  turn_pool_size?: number
  turn_ttl_minutes?: number
  native_websocket?: boolean
  ws_max_connections?: number
  telemetry_enabled?: boolean
  encrypted_rectify_enabled?: boolean
  auto_reset_enabled?: boolean
  auto_reset_threshold_dir?: ThresholdDir
  auto_reset_days?: number
  auto_credits_enabled?: boolean
}

export const THRESHOLD_DIRS = ['gte', 'lte'] as const

export const DEFAULT_AUTOMATION: AutomationDefaults = {
  auto_reset_enabled: false,
  auto_reset_threshold_dir: 'gte',
  auto_reset_days: 3,
  auto_credits_enabled: false
}

export const SETTINGS_DEFAULTS: CodexSettingsValue = {
  user_agent: '',
  originator: '',
  session_pool_size: 4,
  session_ttl_minutes: 240,
  turn_pool_size: 5,
  turn_ttl_minutes: 10,
  native_websocket: true,
  ws_max_connections: 8,
  telemetry_enabled: true,
  encrypted_rectify_enabled: true,
  ...DEFAULT_AUTOMATION
}

/** A header value: no control character but tab (Go: paramoverride.ValidHeaderValue). */
export const HEADER_VALUE = /^[^\x00-\x08\x0A-\x1F\x7F]*$/

/** Canonical RFC 9562 UUID v4 string (Go: codex.isUUIDv4). */
export const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i

/** Validates optional `user_agent`: RFC 9110 header value and Linux-only OS when non-empty. */
export function linuxUserAgentRule(
  invalidMsg: () => string = () => 'Must not contain control characters other than tab',
  notLinuxMsg: () => string = () =>
    "The system in the User-Agent's parentheses must be Linux or a Linux distribution, e.g. (Ubuntu 24.4.0; x86_64)"
): Rule {
  return {
    type: 'string',
    validator: (v) => {
      if (v === undefined || v === null) return true
      if (typeof v !== 'string') return invalidMsg()
      if (!HEADER_VALUE.test(v)) return invalidMsg()
      const s = v.trim()
      if (!s) return true
      return isLinuxUserAgent(s) ? true : notLinuxMsg()
    }
  }
}

export const SETTINGS_RULES: Rules<CodexSettingsValue> = {
  user_agent: linuxUserAgentRule(),
  originator: { type: 'string', pattern: HEADER_VALUE },
  session_pool_size: { type: 'integer', min: 0, max: 64 },
  session_ttl_minutes: { type: 'integer', min: 5, max: 1440 },
  turn_pool_size: { type: 'integer', min: 0, max: 64 },
  turn_ttl_minutes: { type: 'integer', min: 1, max: 1440 },
  native_websocket: { type: 'boolean' },
  ws_max_connections: { type: 'integer', min: 1, max: 1024 },
  telemetry_enabled: { type: 'boolean' },
  encrypted_rectify_enabled: { type: 'boolean' },
  auto_reset_enabled: { type: 'boolean' },
  auto_reset_threshold_dir: { type: 'string', enum: THRESHOLD_DIRS },
  auto_reset_days: { type: 'number', min: 0, max: 7 },
  auto_credits_enabled: { type: 'boolean' }
}
