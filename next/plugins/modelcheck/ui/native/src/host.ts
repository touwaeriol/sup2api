import { reactive, ref } from 'vue'
import { definePluginHost, MAX_ACCOUNT_BATCH } from '@sub2api/host'
import type { SelectOption, Tone } from '@sub2api/ui'

// Plugin-scoped host handed to register(); shared by all modelcheck
// components. All API shapes (CONTRACTS §164) live in this file.
export const { setHost, useHost: useMcHost } = definePluginHost('modelcheck')

/** Manifest userPermission (host.can prefixes it with plugin.modelcheck:). */
export const canManage = () => useMcHost().can('modelcheck:manage')

const api = () => useMcHost().pluginApi

// ------------------------------------------------------------------ configuration

export type Scope = 'all' | 'accounts'
export type OverrideMode = 'custom' | 'exempt'
export type ScheduleMode = 'off' | 'every' | 'cron'

export interface GroupRule {
  group_id: number
  scope: Scope
  account_ids: number[]
  models: string[]
  verifier?: string
}

export interface AccountOverride {
  mode: OverrideMode
  models: string[]
  verifier?: string
}

/** The account statuses the core writes; each has its own switch in account_statuses. */
export const accountStatuses = ['active', 'disabled', 'auto_disabled'] as const
export type AccountStatus = (typeof accountStatuses)[number]

export interface ModelCheckConfig {
  enabled: boolean
  verifier: string
  schedule_mode: ScheduleMode
  /** '6h' | '12h' | '24h' | '168h' while schedule_mode is 'every'. */
  every: string
  /** Five-field UTC cron while schedule_mode is 'cron'. */
  cron: string
  trigger_on_add: boolean
  auto_disable_on_mismatch: boolean
  /** Whether accounts of each status are verified (queued and probed). */
  account_statuses: Record<AccountStatus, boolean>
  groups: GroupRule[]
  accounts: Record<string, AccountOverride>
}

export interface ConfigBody {
  version: number
  /** When it was saved (unix seconds or RFC 3339; 0 / null = never). */
  updated_at: Timestamp
  config: ModelCheckConfig
}

export const fetchConfig = () => api().get<ConfigBody>('/config')
export const saveConfig = (body: { version: number; config: ModelCheckConfig }) => api().put<ConfigBody>('/config', body)

/** 'follow' drops the account's override: its groups' rules apply again. */
export type OverrideChoice = 'follow' | OverrideMode

export interface OverrideBody {
  version: number
  updated_at: Timestamp
  override: AccountOverride | null
}

export const saveOverride = (body: { account_id: number; mode: OverrideChoice; models?: string[] }) =>
  api().put<OverrideBody>('/accounts/override', body)

// ------------------------------------------------------------------ verifiers and catalog

export interface Verifier {
  id: string
  name: { en: string; zh: string }
  models: string[]
}

export interface CatalogGroup {
  id: number
  name: string
}

export interface CatalogAccount {
  id: number
  name: string
  plugin_key: string
  type: string
  status: string
  group_ids: number[]
  /** The native chat protocols the account serves (none: it cannot be verified). */
  native_protocols: string[]
  inspectable_models: string[]
}

export interface Catalog {
  groups: CatalogGroup[]
  accounts: CatalogAccount[]
}

export async function fetchVerifiers(): Promise<Verifier[]> {
  const r = await api().get<{ items: Verifier[] | null }>('/verifiers')
  return r?.items ?? []
}

export async function fetchCatalog(): Promise<Catalog> {
  const r = await api().get<Partial<Catalog> | null>('/catalog')
  return { groups: r?.groups ?? [], accounts: r?.accounts ?? [] }
}

/** An account the verifier can reach: one native chat protocol at least. */
export const inspectable = (a: CatalogAccount) => a.native_protocols.length > 0

// ------------------------------------------------------------------ results

export type State = 'matched' | 'mismatched' | 'low_confidence' | 'insufficient' | 'pending' | 'running' | 'error'
export const states: readonly State[] = ['mismatched', 'matched', 'low_confidence', 'insufficient', 'pending', 'running', 'error']

/** Probes one verification sends, all at once and each once; with all of them valid it gets a calibrated probability. */
export const PROBES = 3

export interface Candidate {
  model: string
  /** 0..1 */
  probability: number
  score: number
}

export interface Result {
  account_id: number
  account_name: string
  plugin_key: string
  account_type: string
  account_status: string
  native_protocol: string
  source: 'account' | 'group'
  source_group_ids: number[]
  model: string
  verifier: string
  state: State
  top_model: string
  /** 0..1 */
  top_probability: number
  /** 'reference_calibrated': top_probability is a confidence; otherwise there is none. */
  probability_status: ProbabilityStatus
  top_candidates: Candidate[]
  /** 1 when the answers were ranked. */
  rounds_completed: number
  /** How many of the PROBES answers were valid. */
  valid_samples: number
  /** built_at of the reference data the answers were scored with ('' before 0.3.0). */
  reference_built_at: string
  message: string
  /** Unix seconds or RFC 3339; 0 / null = never. */
  checked_at: Timestamp
}

export type ProbabilityStatus = 'reference_calibrated' | 'uncalibrated' | ''

export interface Stats {
  total: number
  matched: number
  mismatched: number
  low_confidence: number
  insufficient: number
  pending: number
  running: number
  error: number
}

export interface ResultsQuery {
  group_id?: string
  account_id?: string
  q?: string
  model?: string
  state?: string
  page?: number
  page_size?: number
}

export interface ResultsBody {
  stats: Stats
  items: Result[]
  page: { page: number; page_size: number; total: number }
}

/** GET /results without the empty filters. */
export async function fetchResults(q: ResultsQuery): Promise<ResultsBody> {
  const query = Object.fromEntries(Object.entries(q).filter(([, v]) => v !== '' && v !== undefined && v !== null).map(([k, v]) => [k, String(v)]))
  const r = await api().get<Partial<ResultsBody> | null>('/results', query)
  return {
    stats: r?.stats ?? emptyStats(),
    items: r?.items ?? [],
    page: r?.page ?? { page: 1, page_size: Number(q.page_size) || 50, total: 0 }
  }
}

export const emptyStats = (): Stats => ({ total: 0, matched: 0, mismatched: 0, low_confidence: 0, insufficient: 0, pending: 0, running: 0, error: 0 })

export interface RunBody {
  account_ids?: number[]
  group_id?: number
  models?: string[]
  state?: string
}

export const runChecks = (body: RunBody) => api().post<{ queued: number }>('/run', body)

/**
 * Queues checks and toasts the outcome; `busy` is the tag of the run in
 * flight (a row key, 'all', …) for the button that started it. Reloads
 * through `reload` once queued.
 */
export function useRun(reload: () => unknown) {
  const host = useMcHost()
  const busy = ref('')
  async function run(body: RunBody, tag: string): Promise<boolean> {
    busy.value = tag
    try {
      const r = await runChecks(body)
      host.toast(host.t('run.queued', { n: r?.queued ?? 0 }), 'success')
      await reload()
      return true
    } catch (e) {
      host.toast(errorMessage(e, host.t('actionFailed')), 'error')
      return false
    } finally {
      busy.value = ''
    }
  }
  return { busy, run }
}

/** Row key of a (account, model) result. */
export const resultKey = (r: { account_id: number; model: string }) => `${r.account_id}|${r.model}`

// ------------------------------------------------------------------ history

/** How the detector read one answer. */
export interface Diagnostic {
  parsed_numbers: number
  minimum_numbers: number
  accepted: boolean
  raw_out_of_range_count: number
}

/** How a probe ended (0.3.4; older runs have none: attemptOutcome guesses). */
export type Outcome = 'ok' | 'invalid' | 'timeout' | 'overloaded' | 'error'

/** One probe of a challenge. */
export interface Attempt {
  outcome?: Outcome
  /** How long the probe took (0.3.4). */
  elapsed_ms?: number
  status?: number
  error_code?: string
  error?: string
  finish_reason?: string
  input_tokens?: number
  output_tokens?: number
  /** The answer, cut to 64 KiB; text_bytes is its full length. */
  text: string
  text_bytes: number
  diagnostic?: Diagnostic
}

/** One challenge: one probe since 0.3.4 (before, a challenge could be sent again). */
export interface Sample {
  expected_count: number
  attempts: Attempt[]
  /** How the analysis of all the answers read this one. */
  diagnostic?: Diagnostic
}

/** What a verification sent and got; a run before 0.3.4 has one per round. */
export interface Trace {
  samples: Sample[]
  /** The detector's decision: scored, partial, unscorable, not_model. */
  analysis?: string
  valid_samples: number
  /** Why a round before 0.3.4 was short. */
  error?: string
}

export interface HistoryRun {
  id: number
  model: string
  state: State | string
  reference_built_at: string
  checked_at: Timestamp
  summary: {
    verifier: string
    protocol: string
    top_model: string
    top_probability: number
    probability_status: ProbabilityStatus
    top_candidates: Candidate[] | null
    valid_samples: number
    message: string
  }
  rounds: Trace[] | null
}

/** A probe's outcome; a run before 0.3.4 recorded none: an error, else an answer the detector accepted or not. */
export const attemptOutcome = (a: Attempt): Outcome =>
  a.outcome ?? (a.error || a.error_code ? 'error' : a.diagnostic && !a.diagnostic.accepted ? 'invalid' : 'ok')

export const outcomeTone = (o: Outcome) => (o === 'ok' ? 'success' : o === 'timeout' || o === 'error' ? 'danger' : 'warning')

/** A duration in seconds with one decimal: "37.2 s" ('' when unknown). */
export const elapsedText = (ms: number | undefined) => (ms == null ? '' : useMcHost().t('history.seconds', { s: (ms / 1000).toFixed(1) }))

/** The last probe of every challenge of a run, in order (one per challenge since 0.3.4). */
export const runProbes = (run: HistoryRun): Attempt[] =>
  (run.rounds ?? []).flatMap(r => r.samples ?? []).flatMap(s => (s.attempts?.length ? [s.attempts[s.attempts.length - 1]] : []))

/** The last verifications of an account (5 per model), newest first per model. */
export async function fetchHistory(accountId: number, model?: string): Promise<HistoryRun[]> {
  const r = await api().get<{ items: HistoryRun[] | null } | null>('/history', { account_id: String(accountId), ...(model ? { model } : {}) })
  return r?.items ?? []
}

// ------------------------------------------------------------------ account list decorations

export interface SummaryModel {
  model: string
  state: State | string
  top_model: string
  top_probability: number
  probability_status?: ProbabilityStatus
  valid_samples?: number
}

export interface AccountSummary extends Stats {
  source: 'account' | 'group'
  checked_at: Timestamp
  models: SummaryModel[]
}

export interface Mismatched {
  count: number
  account_ids: number[]
}

export const fetchMismatched = () => api().get<Mismatched>('/mismatched')

// The account list renders the quota slot once per row: the ids asked for
// in the same tick share one GET /summary (MAX_ACCOUNT_BATCH ids each).
type Waiters = Map<number, Array<(s: AccountSummary | null) => void>>
let pending: Waiters | null = null

/** The verification summary of an account; null when no rule covers it (or it is exempt). */
export function loadSummary(accountId: number): Promise<AccountSummary | null> {
  return new Promise(resolve => {
    if (!pending) {
      pending = new Map()
      queueMicrotask(flushSummaries)
    }
    pending.set(accountId, [...(pending.get(accountId) ?? []), resolve])
  })
}

async function flushSummaries() {
  const batch: Waiters = pending ?? new Map()
  pending = null
  const ids = [...batch.keys()]
  const chunks = Array.from({ length: Math.ceil(ids.length / MAX_ACCOUNT_BATCH) }, (_, i) => ids.slice(i * MAX_ACCOUNT_BATCH, (i + 1) * MAX_ACCOUNT_BATCH))
  const answers = await Promise.all(
    chunks.map(chunk =>
      api()
        .get<{ accounts: Record<string, AccountSummary> | null } | null>('/summary', { account_ids: chunk.join(',') })
        .then(r => r?.accounts ?? {})
        .catch(() => ({})) // the slot is optional
    )
  )
  const found: Record<string, AccountSummary> = Object.assign({}, ...answers)
  for (const [id, waiters] of batch) waiters.forEach(resolve => resolve(found[id] ?? null))
}

/** The badge of an account summary: ✓ all matched, ✗ any mismatch, running, else ?. */
export function summaryBadge(s: AccountSummary): { tone: Tone; text: string; kind: 'running' | 'mismatched' | 'matched' | 'unknown' } {
  const t = useMcHost().t
  const n = { m: s.matched, t: s.total }
  if (s.running > 0) return { tone: 'info', text: t('badge.running', { m: s.matched + s.mismatched, t: s.total }), kind: 'running' }
  if (s.mismatched > 0) return { tone: 'danger', text: t('badge.mismatched', n), kind: 'mismatched' }
  if (s.total > 0 && s.matched === s.total) return { tone: 'success', text: t('badge.matched', n), kind: 'matched' }
  return { tone: 'gray', text: t('badge.unknown', n), kind: 'unknown' }
}

/** The inline badge of the first verified model (the rules' first): "✗ gpt-5.6-luna 100.0%". */
export interface FirstModelBadge {
  tone: Tone
  /** ✓ / ✗ / ?; '' while pending, running or failed. */
  mark: string
  /** The highest-probability model, '' when the state is shown instead. */
  model: string
  /** The calibrated probability in percent, else ''. */
  pct: string
  /** The whole badge as one line (the title of the model name). */
  text: string
}

/**
 * The first model's badge: its top model and calibrated percentage when
 * matched or mismatched; else its state ("? Insufficient samples",
 * "Pending"), never an uncalibrated share. Null without models.
 */
export function firstModelBadge(s: AccountSummary): FirstModelBadge | null {
  const m = s.models[0]
  if (!m) return null
  const verdict = m.state === 'matched' || m.state === 'mismatched'
  const mark = verdict || m.state === 'insufficient' || m.state === 'low_confidence' ? stateMark(m.state) : ''
  const model = verdict ? m.top_model : ''
  const pct = model && calibrated(m) ? percent(m.top_probability) : ''
  const text = [mark, model || useMcHost().t(`state.${m.state}`), pct].filter(Boolean).join(' ')
  return { tone: stateTone(m.state), mark, model, pct, text }
}

// ------------------------------------------------------------------ routes

/** The plugin page at a tab, filtered to an account when given (?account=). */
export function dashboardRoute(tab: 'status' | 'config', accountId?: number) {
  const query: Record<string, string> = { tab }
  if (accountId) query.account = String(accountId)
  return { path: '/p/modelcheck/dashboard', query }
}

// ------------------------------------------------------------------ catalog cache

const catalogState = reactive({ groups: [] as CatalogGroup[], accounts: [] as CatalogAccount[], loaded: false })
let catalogLoad: Promise<void> | null = null

/** The plugin's catalog (GET /catalog), loaded once and again after a failure or reload(). */
export function useCatalog() {
  catalogLoad ??= fetchCatalog().then(
    c => {
      Object.assign(catalogState, c, { loaded: true })
    },
    () => {
      catalogLoad = null
    }
  )
  const account = (id: number) => catalogState.accounts.find(a => a.id === id)
  const label = (name: string | undefined, id: number) => (name ? `${name} #${id}` : `#${id}`)
  return {
    state: catalogState,
    ready: () => catalogLoad ?? Promise.resolve(),
    reload: () => {
      catalogLoad = null
      return useCatalog().ready()
    },
    account,
    groupName: (id: number) => label(catalogState.groups.find(g => g.id === id)?.name, id),
    accountName: (id: number, seen?: string) => label(seen || account(id)?.name, id)
  }
}

// ------------------------------------------------------------------ helpers

/** Human-readable message of a failed call (ApiError is an Error), else `fallback`. */
export function errorMessage(e: unknown, fallback: string): string {
  return e instanceof Error && e.message ? e.message : fallback
}

/** Badge tone of a result state. */
export const stateTone = (s: string): Tone =>
  (({ matched: 'success', mismatched: 'danger', low_confidence: 'purple', insufficient: 'gray', pending: 'gray', running: 'info', error: 'warning' }) as Record<string, Tone>)[s] ?? 'gray'

/** The ✓ / ✗ / ? mark of a state. */
export const stateMark = (s: string) => (s === 'matched' ? '✓' : s === 'mismatched' ? '✗' : '?')

/** A probability (0..1) in percent with one decimal: "91.2%". */
export const percent = (p: number) => `${((Number(p) || 0) * 100).toFixed(1)}%`

/** Whether a verdict carries a confidence (a calibrated probability). */
export const calibrated = (r: { probability_status?: string }) => r.probability_status === 'reference_calibrated'

/** A verdict's confidence: its probability in percent, or "confidence unavailable · based on n/3 valid samples". */
export const confidence = (r: { probability_status?: string; top_probability: number; valid_samples?: number }) =>
  calibrated(r) ? percent(r.top_probability) : useMcHost().t('status.noConfidence', { n: r.valid_samples ?? 0, total: PROBES })

/** The date of a reference data built_at ("2026-12-14"), or ''. */
export const referenceDate = (builtAt: string | null | undefined) => (builtAt ?? '').slice(0, 10)

/** "Top-3: a 91.2% · b 6.1% · c 1.9%" body (without the prefix). */
export const candidatesText = (c: Candidate[] | null | undefined) => (c ?? []).slice(0, 3).map(x => `${x.model} ${percent(x.probability)}`).join(' · ')

/** A time as the plugin answers it: unix seconds or an RFC 3339 string; 0 / null / '' = never. */
export type Timestamp = number | string | null

/** A Timestamp as SDateTime takes it (null = never). */
export const unixDate = (v: Timestamp | undefined) => (typeof v === 'number' ? (v > 0 ? v * 1000 : null) : v || null)

/** Options of an enum whose labels are messages under `group`. */
export function enumOptions(group: string, values: readonly string[]): SelectOption[] {
  const t = useMcHost().t
  return values.map(v => ({ value: v, label: t(`${group}.${v}`) }))
}

/** The models of the accounts given, sorted, once each. */
export const modelsOf = (accounts: CatalogAccount[]) => [...new Set(accounts.flatMap(a => a.inspectable_models))].sort()

/** Deep copy of a JSON value. */
export const clone = <T>(v: T): T => JSON.parse(JSON.stringify(v)) as T

/** The factory configuration, as the plugin answers before a first save. */
export const defaultConfig = (): ModelCheckConfig => ({
  enabled: true,
  verifier: 'ikale',
  schedule_mode: 'off',
  every: '24h',
  cron: '',
  trigger_on_add: false,
  auto_disable_on_mismatch: false,
  // As before the setting: an automatic disable is verified still, so that the plugin can lift its own.
  account_statuses: { active: true, disabled: false, auto_disabled: true },
  groups: [],
  accounts: {}
})

/** A configuration as the plugin may answer it, with the fields it left out. */
export const normalizeConfig = (c: Partial<ModelCheckConfig> | null | undefined): ModelCheckConfig => {
  const out = { ...defaultConfig(), ...(c ?? {}) }
  out.groups = (out.groups ?? []).map(g => ({ ...g, account_ids: g.account_ids ?? [], models: g.models ?? [] }))
  out.accounts = out.accounts ?? {}
  out.account_statuses = { ...defaultConfig().account_statuses, ...(out.account_statuses ?? {}) }
  return out
}

/** The schedule as one select value: 'off', 'cron' or an `every` duration. */
export const everyChoices = ['6h', '12h', '24h', '168h'] as const
export const scheduleValue = (c: ModelCheckConfig) => (c.schedule_mode === 'every' ? c.every : c.schedule_mode)
export function setSchedule(c: ModelCheckConfig, v: string) {
  if (v === 'off' || v === 'cron') {
    c.schedule_mode = v
    if (v === 'cron' && !c.cron) c.cron = '0 3 * * *'
    return
  }
  c.schedule_mode = 'every'
  c.every = v
}

/** Whether a cron expression has five fields. */
export const cronValid = (s: string) => s.trim().split(/\s+/).filter(Boolean).length === 5
