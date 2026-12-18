import { ref } from 'vue'
import { vi } from 'vitest'
import type { PluginHost } from '@sub2api/host'
import { messagesT } from '@sub2api/ui/testing'
import messages from './messages'
import type { AccountSummary, CatalogAccount, Result } from './host'

// The plugin host of the specs: English messages, the plugin API as mocks
// answering by "METHOD path", the permissions granted.
type Handler = (body?: any) => unknown
export function fixtureHost(routes: Record<string, Handler>, granted: string[] = ['modelcheck:manage', 'account:read']) {
  const call = (method: string) =>
    vi.fn(async (path: string, body?: any) => {
      const h = routes[`${method} ${path}`]
      if (!h) throw new Error(`unexpected ${method} ${path}`)
      return h(body)
    })
  const api = { get: call('GET'), put: call('PUT'), post: call('POST') }
  const host = {
    t: messagesT(messages),
    i18n: { locale: ref('en'), t: (k: string) => k, text: (v: { en: string }) => v.en, formatNumber: (n: number) => String(n), formatDateTime: (v: unknown) => String(v) },
    can: (k: string) => granted.includes(k),
    permissions: { has: (k: string) => granted.includes(k), any: (...k: string[]) => k.some((x) => granted.includes(x)), superuser: () => false },
    toast: vi.fn(),
    confirm: vi.fn(async () => true),
    router: { currentRoute: ref({ query: {} }), replace: vi.fn(), push: vi.fn() },
    api: { get: vi.fn() },
    pluginApi: api
  }
  return { host: host as unknown as PluginHost, api, toast: host.toast }
}

/** RouterLink as a plain link: the specs mount without a router. */
export const stubs = { RouterLink: { props: ['to'], template: '<a href="#"><slot /></a>' } }

export const codexAccount = (id: number, name: string, models: string[]): CatalogAccount => ({
  id,
  name,
  plugin_key: 'codex',
  type: 'codex_oauth',
  status: 'active',
  group_ids: [1],
  native_protocols: ['openai.responses'],
  inspectable_models: models
})

export const summary = (matched: number, mismatched: number, total: number, extra: Partial<AccountSummary> = {}): AccountSummary => ({
  total,
  matched,
  mismatched,
  low_confidence: 0,
  insufficient: 0,
  pending: total - matched - mismatched,
  running: 0,
  error: 0,
  source: 'group',
  checked_at: 1_765_000_000,
  models: [],
  ...extra
})

export const result = (over: Partial<Result>): Result => ({
  account_id: 109,
  account_name: 'codex-team-02',
  plugin_key: 'codex',
  account_type: 'codex_oauth',
  account_status: 'active',
  native_protocol: 'openai.responses',
  source: 'account',
  source_group_ids: [],
  model: 'gpt-6.3-astra',
  verifier: 'ikale',
  state: 'mismatched',
  top_model: 'gpt-5.5',
  top_probability: 0.912,
  probability_status: 'reference_calibrated',
  top_candidates: [
    { model: 'gpt-5.5', probability: 0.912, score: 0 },
    { model: 'gpt-5.6-luna', probability: 0.061, score: 0 },
    { model: 'gpt-4o', probability: 0.019, score: 0 }
  ],
  rounds_completed: 1,
  valid_samples: 3,
  reference_built_at: '2026-12-14T11:57:33.071Z',
  message: '',
  checked_at: 1_765_000_000,
  ...over
})
