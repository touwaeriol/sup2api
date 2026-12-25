// Pure helpers of the codex account form (no host, no DOM): the flow of each
// account type, how fresh credentials replace the old ones, and the checks
// on what the operator pastes. Covered by flow.spec.ts.
import type { CodexCredentials } from './host'
import { UUID_V4 } from './settings'

export type Flow = 'device' | 'oauth'

/** The login flow of each account type (manifest accountTypes[].id); the editor always passes the type (CONTRACTS §23.5). */
export const FLOW_OF: Record<string, Flow> = { codex_device: 'device', codex_oauth: 'oauth' }

/**
 * Credential keys the flows write. A fresh authorization replaces all of
 * them, so a key the new login does not return (an id_token the issuer left
 * out) does not survive as a stale or masked value; any other key is kept.
 */
export const CODEX_FIELDS = ['access_token', 'refresh_token', 'id_token', 'expires_at', 'email', 'chatgpt_account_id', 'plan_type'] as const

/**
 * Credential keys of the account's own client headers (User-Agent,
 * originator); "" or absent means the plugin settings' value, else the
 * built-in one. A re-authorization keeps them.
 */
export const AGENT_FIELDS = ['user_agent', 'originator'] as const
export type AgentField = (typeof AGENT_FIELDS)[number]
export const CLIENT_FIELDS = [...AGENT_FIELDS, 'installation_id'] as const
export type ClientField = (typeof CLIENT_FIELDS)[number]
/** Per-account quota & credits automation override keys (manifest accountTypes[].settingsFields). */
export const AUTOMATION_FIELDS = ['auto_reset_mode', 'auto_reset_threshold_dir', 'auto_reset_days', 'auto_credits_mode'] as const
export type AutomationField = (typeof AUTOMATION_FIELDS)[number]
/** The account's own client headers and valid UUIDv4 installation_id, "" for none. */
export interface FormAgent {
  user_agent: string
  originator: string
  installation_id?: string
}

/** Generates a cryptographically random RFC 9562 UUID v4 (with non-secure context fallback). */
export function generateUUIDv4(): string {
  if (typeof globalThis.crypto?.randomUUID === 'function') {
    const u = globalThis.crypto.randomUUID()
    if (UUID_V4.test(u)) return u.toLowerCase()
  }
  const bytes = new Uint8Array(16)
  if (typeof globalThis.crypto?.getRandomValues === 'function') {
    globalThis.crypto.getRandomValues(bytes)
  } else {
    for (let i = 0; i < 16; i++) bytes[i] = Math.floor(Math.random() * 256)
  }
  bytes[6] = (bytes[6] & 0x0f) | 0x40
  bytes[8] = (bytes[8] & 0x3f) | 0x80
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

/** The client headers of creds ("" where it has none or not a string) plus valid UUIDv4 installation_id. */
export function agentOf(creds: Record<string, unknown> | null | undefined): FormAgent {
  const v = (k: string) => (typeof creds?.[k] === 'string' ? (creds[k] as string) : '')
  const inst = v('installation_id').trim()
  return {
    user_agent: v('user_agent'),
    originator: v('originator'),
    ...(UUID_V4.test(inst) ? { installation_id: inst } : {})
  }
}

/** base with the client headers, pin_user_agent_version, installation_id, and automation overrides of from (where from has them). */
export function withAgent(base: Record<string, unknown>, from: Record<string, unknown> | null | undefined): Record<string, unknown> {
  const out: Record<string, unknown> = { ...base }
  for (const k of CLIENT_FIELDS) if (from && k in from) out[k] = from[k]
  if (from) {
    if (from.pin_user_agent_version === true) out.pin_user_agent_version = true
    else delete out.pin_user_agent_version
    for (const k of AUTOMATION_FIELDS) {
      if (k in from) {
        if (from[k] !== undefined) out[k] = from[k]
        else delete out[k]
      }
    }
  }
  return out
}

export function mergeCredentials(
  current: Record<string, unknown> | null | undefined,
  fresh: CodexCredentials,
  options?: { keepExistingAgent?: boolean }
): Record<string, unknown> {
  const out: Record<string, unknown> = { ...(current || {}) }
  const existingInstallId = typeof current?.installation_id === 'string' ? current.installation_id.trim() : ''
  for (const k of CODEX_FIELDS) delete out[k]
  for (const [k, v] of Object.entries(fresh)) if (v !== undefined && v !== null) out[k] = v
  // Keep an existing account's installation_id across re-authorizations (or an operator-typed override);
  // keep the form's user_agent / originator and automation overrides authoritative. On re-authorization
  // of an existing account whose stored JSON omitted empty user_agent/originator (`omitempty`), keep them
  // absent rather than adopting a fresh preset so existing accounts never jump longitudinally.
  if (existingInstallId) out.installation_id = existingInstallId
  const preserveExistingAgent = options?.keepExistingAgent === true || hasAccessToken(current)
  for (const k of AGENT_FIELDS) {
    if (current && k in current) out[k] = current[k]
    else if (preserveExistingAgent) delete out[k]
  }
  for (const k of AUTOMATION_FIELDS) {
    if (current && k in current && current[k] !== undefined) out[k] = current[k]
    else delete out[k]
  }
  return out
}

/** Restores `original` when "Authorize again" discards `fresh`, keeping operator edits in `current` without leaking a discarded flow's auto-generated `installation_id` or server-assigned `user_agent`/`originator`. */
export function revertAuthorizedCredentials(
  original: Record<string, unknown>,
  current: Record<string, unknown> | null | undefined,
  fresh: CodexCredentials | null
): Record<string, unknown> {
  const out = withAgent(original, current)
  if (current) {
    for (const k of AUTOMATION_FIELDS) {
      if (k in current && current[k] !== undefined) out[k] = current[k]
      else delete out[k]
    }
  }
  const origInst = typeof original.installation_id === 'string' ? original.installation_id.trim() : ''
  if (!origInst && fresh?.installation_id && out.installation_id === fresh.installation_id) {
    delete out.installation_id
  }
  for (const k of AGENT_FIELDS) {
    if (!(k in original) && fresh?.[k] && out[k] === fresh[k]) {
      delete out[k]
    }
  }
  return out
}

/** Whether the credentials hold an access token (the core's mask "******" counts: it keeps the stored one). */
export function hasAccessToken(creds: Record<string, unknown> | null | undefined): boolean {
  const v = creds?.access_token
  return typeof v === 'string' && v.trim() !== ''
}

export interface CredentialSummary {
  email: string
  plan: string
  /** ms since the epoch, or null when unknown. */
  expiresAt: number | null
  accountId: string
  /** End of the ChatGPT billing period (RFC 3339), '' when unknown. */
  activeUntil: string
}

const str = (v: unknown) => (typeof v === 'string' ? v.trim() : '')

export function summarize(creds: Record<string, unknown> | null | undefined): CredentialSummary {
  const c = creds || {}
  const exp = Number(c.expires_at)
  return {
    email: str(c.email),
    plan: str(c.plan_type),
    expiresAt: Number.isFinite(exp) && exp > 0 ? exp * 1000 : null,
    accountId: str(c.chatgpt_account_id),
    activeUntil: str(c.subscription_active_until)
  }
}

/** Seconds as m:ss (or h:mm:ss); negative counts as 0. */
export function formatCountdown(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds))
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const ss = String(s % 60).padStart(2, '0')
  return h > 0 ? `${h}:${String(m).padStart(2, '0')}:${ss}` : `${m}:${ss}`
}

/**
 * Shape of the callback address pasted back after Sign in with Codex (only
 * a hint: the plugin parses and checks it). It reads what the plugin's
 * parseCallback reads: the whole address, the address without its scheme, or
 * only the query ("?code=..." or "code=..."), with parameters in the fragment
 * when the query has none; surrounding quotes or angle brackets and
 * HTML-escaped ampersands are tolerated.
 *   empty    nothing pasted yet
 *   invalid  the plugin cannot read it (a malformed %-escape or a ";")
 *   denied   it carries error= (consent refused or failed)
 *   no_code  no code= parameter
 *   ok       looks like the callback
 */
export type CallbackShape = 'empty' | 'invalid' | 'denied' | 'no_code' | 'ok'

/** Characters parseCallback trims around the pasted text. */
const CALLBACK_TRIM = /^["'<>`\s]+|["'<>`\s]+$/g

/** The query parameters of a pasted callback, or null when the plugin could not read them (Go url.ParseQuery). */
function callbackParams(query: string): URLSearchParams | null {
  if (query.includes(';') || /%(?![0-9a-fA-F]{2})/.test(query)) return null
  return new URLSearchParams(query)
}

export function callbackShape(raw: string): CallbackShape {
  let text = raw.trim().replace(CALLBACK_TRIM, '').replace(/&amp;/g, '&')
  if (!text) return 'empty'
  let fragment = ''
  const hash = text.indexOf('#')
  if (hash >= 0) {
    fragment = text.slice(hash + 1)
    text = text.slice(0, hash)
  }
  const q = text.indexOf('?')
  let query: string
  if (q >= 0) query = text.slice(q + 1)
  else if (text.includes('://') || (!text.includes('=') && text.includes('/'))) query = '' // an address without a query
  else query = text
  let params = callbackParams(query)
  if (!params) return 'invalid'
  if (!params.get('code') && !params.get('error') && fragment) params = callbackParams(fragment) ?? params
  if (params.get('error')?.trim()) return 'denied'
  return params.get('code')?.trim() ? 'ok' : 'no_code'
}

/** ChatGPT's security settings, where the account owner turns on device code sign-in (Security and login → App security) before a device code works. */
export const CHATGPT_SECURITY_URL = 'https://chatgpt.com/settings/security'

/**
 * OpenAI's own statements behind the personal-use notice: the Terms of Use
 * ("You may not share your account credentials or make your account
 * available to anyone else", and no selling or distributing the services)
 * and the help center's account sharing policy.
 */
export const USAGE_POLICY_LINKS = [
  { key: 'terms', href: 'https://openai.com/policies/row-terms-of-use/' },
  { key: 'sharing', href: 'https://help.openai.com/en/articles/10471989-openai-account-sharing-policy' }
] as const

/** Device code polling: the delay when the plugin gives no usable interval, and the shortest one. */
export const DEFAULT_POLL_MS = 5000
export const MIN_POLL_SECONDS = 2
/** Lifetime of a device code when the start answer has none (Codex: 15 minutes). */
export const DEFAULT_CODE_TTL_SECONDS = 900
/** Failed poll requests in a row (a dropped request, a restarting node) before the flow gives up. */
export const MAX_POLL_FAILURES = 3
/** How often the countdown ticks. */
export const COUNTDOWN_TICK_MS = 1000

/** Poll delay in ms for an interval in seconds: at least MIN_POLL_SECONDS, DEFAULT_POLL_MS when unusable. */
export function pollDelay(interval: unknown): number {
  const n = Number(interval)
  return Number.isFinite(n) && n > 0 ? Math.max(MIN_POLL_SECONDS, n) * 1000 : DEFAULT_POLL_MS
}

/**
 * Official `KnownPlan` SKUs (`codex-rs/protocol/src/auth.rs`) and `wham/usage`
 * `PlanType` SKUs (`rate_limit_status_payload.rs`) with localized labels (`plan.<id>`).
 */
export const KNOWN_PLANS = [
  'free',
  'go',
  'plus',
  'pro',
  'prolite',
  'promax',
  'team',
  'self_serve_business_prolite',
  'self_serve_business_usage_based',
  'business',
  'ent26',
  'hc_consumption',
  'law',
  'finserv',
  'enterprise_cbp_automation',
  'enterprise_cbp_usage_based',
  'enterprise',
  'edu',
  'edu_plus',
  'edu_pro',
  'sci',
  'sci_plus',
  'guest',
  'free_workspace',
  'quorum',
  'k12'
] as const

/** Normalizes raw OpenAI JWT / `wham/usage` plan strings (`hc` -> `enterprise`, `education` -> `edu`). */
export function normalizePlanType(raw: string | null | undefined): string {
  const p = (raw ?? '').trim().toLowerCase()
  if (p === 'hc') return 'enterprise'
  if (p === 'education') return 'edu'
  return p
}

/** Gracefully formats unknown future SKU slugs (e.g. `custom_tier_v2` -> `Custom Tier V2`). */
export function formatUnknownPlanLabel(raw: string | null | undefined): string {
  const norm = (raw ?? '').trim()
  if (!norm) return ''
  return norm
    .split(/[_-\s]+/)
    .filter(Boolean)
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1).toLowerCase())
    .join(' ')
}
