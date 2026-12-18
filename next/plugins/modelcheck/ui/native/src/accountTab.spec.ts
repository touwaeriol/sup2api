import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import '@sub2api/ui'
import { codexAccount, fixtureHost, result, stubs } from './test.fixture'
import { defaultConfig, type AccountOverride } from './host'

// The account detail tab: the highest-probability model with its Top-3,
// the summary and source, the account override saved inline, and runs.
enableAutoUnmount(afterEach)
afterEach(async () => (await import('./host')).setHost(null))

function routes(over: { override?: AccountOverride | null } = {}) {
  let override = over.override ?? null
  const r = {
    'GET /catalog': () => ({ groups: [{ id: 1, name: 'codex-pool' }], accounts: [codexAccount(109, 'codex-team-02', ['gpt-6.3-astra', 'gpt-6.2-astra', 'gpt-6-luna'])] }),
    'GET /config': () => ({ version: 4, updated_at: 1, config: { ...defaultConfig(), accounts: override ? { '109': override } : {} } }),
    'GET /results': () => ({
      stats: { total: 2, matched: 1, mismatched: 1, insufficient: 0, pending: 0, running: 0, error: 0 },
      items: [result({}), result({ model: 'gpt-6.2-astra', state: 'matched', top_model: 'gpt-6.2-astra', top_probability: 0.968, top_candidates: [], checked_at: new Date(Date.now() - 3600_000).toISOString() })],
      page: { page: 1, page_size: 200, total: 2 }
    }),
    'PUT /accounts/override': vi.fn((b: any) => {
      override = b.mode === 'follow' ? null : { mode: b.mode, models: b.models ?? [] }
      return { version: 5, updated_at: 2, override }
    }),
    'POST /run': vi.fn(() => ({ queued: 2 })),
    'GET /history': vi.fn(() => ({ items: [historyRun, oldRun] }))
  }
  return r
}

const ok = (n: number, ms: number) => ({
  outcome: 'ok',
  elapsed_ms: ms,
  finish_reason: 'stop',
  input_tokens: 120,
  output_tokens: 900,
  text: '12, 7, 300',
  text_bytes: n,
  diagnostic: { parsed_numbers: 301, minimum_numbers: 166, accepted: true, raw_out_of_range_count: 0 }
})

const historyRun = {
  id: 7,
  model: 'gpt-6.3-astra',
  state: 'insufficient',
  reference_built_at: '2026-12-14T11:57:33.071Z',
  checked_at: 1_765_000_000,
  summary: {
    verifier: 'ikale',
    protocol: 'openai.responses',
    top_model: 'gpt-5.5',
    top_probability: 0,
    probability_status: 'uncalibrated',
    top_candidates: [],
    valid_samples: 2,
    message: '2/3 valid answers: 1 timed out'
  },
  rounds: [
    {
      analysis: 'partial',
      valid_samples: 2,
      samples: [
        { expected_count: 301, attempts: [ok(70000, 37200)] },
        { expected_count: 310, attempts: [{ outcome: 'timeout', elapsed_ms: 180000, error_code: 'probe_timeout', error: 'ran past 180s', text: '1, 2', text_bytes: 4 }] },
        { expected_count: 320, attempts: [ok(10, 41000)] }
      ]
    }
  ]
}

// A run of 0.3.0–0.3.3: rounds, re-sends, no outcome or time recorded.
const oldRun = {
  id: 6,
  model: 'gpt-6.2-astra',
  state: 'matched',
  reference_built_at: '',
  checked_at: 1_764_000_000,
  summary: { verifier: 'ikale', protocol: 'openai.responses', top_model: 'gpt-6.2-astra', top_probability: 0.9, probability_status: 'reference_calibrated', top_candidates: [], valid_samples: 3, message: '' },
  rounds: [
    {
      vote: 'matched',
      valid_samples: 3,
      samples: [
        {
          expected_count: 300,
          attempts: [
            { status: 529, error_code: 'overloaded_error', error: 'busy', text: '', text_bytes: 0 },
            { text: '1', text_bytes: 1, diagnostic: { parsed_numbers: 1, minimum_numbers: 165, accepted: false, raw_out_of_range_count: 0 } }
          ]
        }
      ]
    },
    { vote: 'matched', valid_samples: 3, samples: [{ expected_count: 300, attempts: [{ text: '1', text_bytes: 1 }] }] }
  ]
}

async function mountTab(r: ReturnType<typeof routes>) {
  vi.resetModules()
  const f = fixtureHost(r)
  ;(await import('./host')).setHost(f.host)
  const { default: Tab } = await import('./ModelCheckAccountTab.vue')
  const w = mount(Tab, { props: { account: { id: 109, name: 'codex-team-02' } }, global: { stubs } })
  await flushPromises()
  return { w, ...f }
}

describe('ModelCheckAccountTab', () => {
  it('shows the summary and the highest-probability model with its Top-3', async () => {
    const { w, api } = await mountTab(routes())
    expect(api.get).toHaveBeenCalledWith('/results', { account_id: '109', page_size: '200' })
    expect(w.get('[data-testid="mc-tab-summary"]').text()).toBe('Fingerprint 1/2 matched')
    expect(w.text()).toContain('Configured by: its groups’ rules')
    expect(w.text()).toContain('gpt-5.5')
    expect(w.text()).toContain('91.2%')
    expect(w.text()).toContain('Top-3: gpt-5.5 91.2% · gpt-5.6-luna 6.1% · gpt-4o 1.9%')
    expect(w.text()).toContain('96.8%')
    // checked_at as unix seconds or as RFC 3339: both read as a time, so both rows offer a recheck.
    expect(w.findAll('button').filter((b) => b.text() === 'Recheck')).toHaveLength(2)
  })

  it('shows a verdict without a confidence as insufficient samples, with no percentage', async () => {
    const r = routes()
    r['GET /results'] = () => ({
      stats: { total: 1, matched: 0, mismatched: 0, insufficient: 1, pending: 0, running: 0, error: 0 },
      items: [result({ state: 'insufficient', top_model: 'gpt-5.6-luna', top_probability: 0, probability_status: 'uncalibrated', valid_samples: 2, top_candidates: [{ model: 'gpt-5.6-luna', probability: 0, score: 1 }] })],
      page: { page: 1, page_size: 200, total: 1 }
    })
    const { w } = await mountTab(r)
    expect(w.text()).toContain('Insufficient samples')
    expect(w.text()).toContain('gpt-5.6-luna')
    expect(w.get('[data-testid="mc-no-confidence"]').text()).toBe('Confidence unavailable · based on 2/3 valid samples')
    expect(w.text()).not.toMatch(/\d%/)
    expect(w.text()).not.toContain('Top-3')
  })

  it('shows the reference data, low confidence apart, and no vote', async () => {
    const r = routes()
    r['GET /results'] = () => ({
      stats: { total: 2, matched: 0, mismatched: 1, low_confidence: 1, insufficient: 0, pending: 0, running: 0, error: 0 },
      items: [result({}), result({ model: 'gpt-6.2-astra', state: 'low_confidence', top_model: 'gpt-6.2-astra', top_probability: 0.62 })],
      page: { page: 1, page_size: 200, total: 2 }
    })
    const { w } = await mountTab(r)
    const refs = w.findAll('[data-testid="mc-reference"]').map((v) => v.text())
    expect(refs).toEqual(['Reference data 2026-12-14', 'Reference data 2026-12-14'])
    expect(w.text()).toContain('Low confidence')
    expect(w.text()).not.toMatch(/rounds|\d\/3 ·/)
  })

  it('reads the recent details when opened, the answers behind their own toggle', async () => {
    const r = routes()
    const { w, api } = await mountTab(r)
    expect(r['GET /history']).not.toHaveBeenCalled()
    await w.get('[data-testid="mc-history"] button').trigger('click')
    await flushPromises()
    expect(api.get).toHaveBeenCalledWith('/history', { account_id: '109' })
    const [run, old] = w.findAll('[data-testid="mc-history-run"]')
    expect(run.text()).toContain('gpt-6.3-astra')
    // The 3 probes in the title, each with its outcome and time; the timeout in danger.
    const probes = run.findAll('[data-testid="mc-history-probe"]')
    expect(probes.map((p) => p.text())).toEqual(['OK · 37.2 s', 'Timed out · 180.0 s', 'OK · 41.0 s'])
    expect(probes[1].attributes('data-tone') ?? probes[1].html()).toContain('danger')
    await run.get('button').trigger('click')
    await flushPromises()
    const text = run.text()
    expect(text).not.toMatch(/Round|Send \d|Sent \d/)
    expect(text).toContain('2/3 valid answers: 1 timed out')
    expect(text).toContain('Ranking only')
    expect(text).toContain('Challenge 2 · 310 numbers asked')
    expect(text).toContain('Timed out · 180.0 s')
    expect(text).toContain('probe_timeout ran past 180s')
    expect(text).toContain('301 numbers, 166 needed · Finish reason stop · Tokens in 120 / out 900')
    expect(text).not.toContain('12, 7, 300')
    const answer = run.findAll('button').find((b) => b.text() === 'Answer')!
    await answer.trigger('click')
    expect(run.text()).toContain('12, 7, 300')
    expect(run.text()).toContain('70000 bytes; the first 64 KB are kept')
    // A run before 0.3.4: the last send of each challenge of every round, outcome guessed, no time.
    expect(old.findAll('[data-testid="mc-history-probe"]').map((p) => p.text())).toEqual(['Invalid answer', 'OK'])
    await old.get('button').trigger('click')
    await flushPromises()
    expect(old.text()).toContain('Error')
    expect(old.text()).toContain('HTTP 529 overloaded_error busy')
  })

  it('saves the account override inline and reloads', async () => {
    const r = routes()
    const { w, api } = await mountTab(r)
    await w.get('[data-testid="mc-configure"]').trigger('click')
    w.findComponent({ name: 'SRadioGroup' }).vm.$emit('update:modelValue', 'custom')
    await flushPromises()
    // The models tick from the account's inspectable models; the ones checked start ticked.
    const luna = w.findAllComponents({ name: 'SCheckbox' }).find((c) => c.text() === 'gpt-6-luna')!
    luna.vm.$emit('update:modelValue', true)
    await flushPromises()
    api.get.mockClear()
    await w.get('[data-testid="mc-panel-save"]').trigger('click')
    await flushPromises()
    expect(api.put).toHaveBeenCalledWith('/accounts/override', { account_id: 109, mode: 'custom', models: ['gpt-6.3-astra', 'gpt-6.2-astra', 'gpt-6-luna'] })
    expect(api.get).toHaveBeenCalledWith('/results', expect.anything())
    expect(w.text()).toContain('Configured by: this account’s override')
    expect(w.find('[data-testid="mc-panel-save"]').exists()).toBe(false)
  })

  it('exempts the account and runs all its models', async () => {
    const r = routes({ override: { mode: 'custom', models: ['gpt-6.3-astra'] } })
    const { w, api } = await mountTab(r)
    expect(w.text()).toContain('Configured by: this account’s override')
    await w.get('[data-testid="mc-run-account"]').trigger('click')
    await flushPromises()
    expect(api.post).toHaveBeenCalledWith('/run', { account_ids: [109] })
    await w.get('[data-testid="mc-configure"]').trigger('click')
    w.findComponent({ name: 'SRadioGroup' }).vm.$emit('update:modelValue', 'exempt')
    await flushPromises()
    await w.get('[data-testid="mc-panel-save"]').trigger('click')
    await flushPromises()
    expect(api.put).toHaveBeenCalledWith('/accounts/override', { account_id: 109, mode: 'exempt' })
    expect(w.text()).toContain('Configured by: exempt')
  })
})
