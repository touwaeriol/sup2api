import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { ref } from 'vue'
import { i18n } from '@/i18n'
import { useLiveRatesStore } from '@/stores/liveRates'
import AdminDashboard from './AdminDashboard.vue'

const { get, push } = vi.hoisted(() => ({ get: vi.fn(), push: vi.fn() }))
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get } }))
vi.mock('vue-router', () => ({ useRouter: () => ({ push }), RouterLink: { props: ['to'], template: '<a><slot /></a>' } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ has: () => true, hasAction: () => true }) }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ theme: 'light' }) }))
const summaries: Array<{ groupBy: string; extra: unknown }> = []
vi.mock('@/views/usage/useUsageSummary', () => ({
  useUsageSummary: (_p: string, _f: unknown, groupBy: string, _e: unknown, extra?: () => unknown) => {
    summaries.push({ groupBy, extra: extra?.() })
    return { rows: ref([]), loading: ref(false), error: ref(null), reload: vi.fn() }
  }
}))
vi.mock('@/components/stats/UsageCharts.vue', () => ({ default: { name: 'UsageCharts', props: { summaryPath: String, modelSources: Boolean }, template: '<div />' } }))
vi.mock('@/components/stats/RankingBars.vue', () => ({ default: { name: 'RankingBars', emits: ['select'], template: '<div />' } }))
vi.mock('@/components/stats/DistributionCard.vue', () => ({ default: { name: 'DistributionCard', emits: ['select'], template: '<div />' } }))
vi.mock('@/components/plugin/PluginSlot.vue', () => ({ default: { template: '<div />' } }))
enableAutoUnmount(afterEach)

const totals = (requests: number, cost: string) => ({ requests, success: requests, input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_creation_tokens: 0, prompt_tokens: null, total_cost: cost, standard_cost: cost, latency_ms_avg: 0, first_token_ms_avg: 0 })
const overview = { tz: 'UTC', today: totals(12, '3.5'), yesterday: totals(6, '1'), last_30d: totals(300, '80'), last_5m: { requests: 10, tokens: 500 } }
const render = () => mount(AdminDashboard, { global: { plugins: [i18n] } })

describe('operator dashboard', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    setActivePinia(createPinia())
    summaries.length = 0
    i18n.global.locale.value = 'zh'
  })

  it('shows the users and accounts cards only when the overview carries them', async () => {
    get.mockResolvedValue(overview)
    const w = render()
    await flushPromises()
    expect(get).toHaveBeenCalledWith('/usage/overview', expect.objectContaining({ tz: expect.any(String) }))
    expect(w.text()).toContain('$3.50')
    expect(w.find('[data-testid="card-users"]').exists()).toBe(false)
    expect(w.find('[data-testid="card-accounts"]').exists()).toBe(false)

    get.mockResolvedValue({ ...overview, users: { total: 40, new_today: 2, active_today: 9 }, accounts: { total: 6, available: 4, auto_disabled: 1, disabled: 1 } })
    const full = render()
    await flushPromises()
    expect(full.get('[data-testid="card-users"]').text()).toContain('9')
    expect(full.get('[data-testid="card-accounts"]').text()).toContain('4/6')
  })

  it('shows the throughput of the last minute live, or of the last 5 without the counters', async () => {
    const card = async (answer: object) => {
      get.mockResolvedValue(answer)
      const w = render()
      await flushPromises()
      return w.get('[data-testid="card-throughput"]').text()
    }
    const live = await card({ ...overview, live: { rpm: 1234, tpm: 56_700, concurrency: 8 } })
    for (const text of ['1,234 RPM', '56.7K TPM · 近 1 分钟', '当前并发 8']) expect(live).toContain(text)
    const average = await card(overview)
    for (const text of ['2 RPM', '100 TPM · 近 5 分钟']) expect(average).toContain(text)
    expect(average).not.toContain('当前并发')
  })

  /** The dashboard on `answer`, its throughput card, and a poll of the counters as the top bar does it. */
  async function open(answer: object) {
    get.mockResolvedValue(answer)
    const w = render()
    await flushPromises()
    const poll = async (next: object | Error) => {
      get.mockImplementation(() => (next instanceof Error ? Promise.reject(next) : Promise.resolve(next)))
      await useLiveRatesStore().refresh()
      await flushPromises()
    }
    return { w, poll, card: () => w.get('[data-testid="card-throughput"]').text() }
  }
  const NEXT = { live: { rpm: 42, tpm: 180_000, concurrency: 6 } }
  const expectNext = (text: string) => {
    for (const part of ['42 RPM', '180.0K TPM · 近 1 分钟', '当前并发 6']) expect(text).toContain(part)
  }
  const expectUnread = (text: string) => {
    for (const part of ['— RPM', '— TPM · 近 1 分钟', '当前并发 —']) expect(text).toContain(part)
    expect(text).not.toContain('近 5 分钟')
  }

  it('follows the counters the top bar polls, without reading the overview again', async () => {
    const { card, poll } = await open({ ...overview, live: { rpm: 1, tpm: 2, concurrency: 3 } })
    expect(useLiveRatesStore().live).toEqual({ rpm: 1, tpm: 2, concurrency: 3 }) // and the top bar follows the overview
    await poll(NEXT)
    expectNext(card())
    for (const failed of [new Error('503'), {}]) {
      await poll(failed)
      expectUnread(card())
      await poll(NEXT)
      expectNext(card())
    }
    expect(get.mock.calls.filter(([path]) => path === '/usage/overview')).toHaveLength(1)
  })

  it('shows the average of an overview without the counters only until the next poll', async () => {
    const failing = await open(overview)
    expect(failing.card()).toContain('100 TPM · 近 5 分钟')
    await failing.poll(new Error('503'))
    expectUnread(failing.card())

    const answering = await open(overview)
    expect(answering.card()).toContain('100 TPM · 近 5 分钟')
    await answering.poll(NEXT)
    expectNext(answering.card())
  })

  it.each([['figures', NEXT, expectNext], ['failure', new Error('503'), expectUnread]])('keeps the %s of a later poll when a slower overview comes without the counters', async (_, polled, expectPolled) => {
    let answer: (o: object) => void = () => {}
    const { w, card, poll } = await open(new Promise<object>((r) => (answer = r)))
    await poll(polled)
    answer(overview)
    await flushPromises()
    expect(w.text()).toContain('$3.50') // the overview is in
    expectPolled(card())
  })

  it('does not pass an earlier average off as current when the overview cannot be read again', async () => {
    const { w, card } = await open(overview)
    expect(card()).toContain('100 TPM · 近 5 分钟')
    get.mockRejectedValue(new Error('503'))
    await w.setProps({ revision: 1 })
    await flushPromises()
    expectUnread(card())
  })

  it('shows no earlier figures as live when the overview cannot be read again and nothing polls', async () => {
    const { w, card } = await open({ ...overview, ...NEXT })
    expectNext(card())
    get.mockRejectedValue(new Error('503'))
    await w.setProps({ revision: 1 })
    await flushPromises()
    expectUnread(card())
    expect(useLiveRatesStore().live).toBeNull() // and so does the top bar

    get.mockResolvedValue({ ...overview, ...NEXT })
    await w.setProps({ revision: 2 })
    await flushPromises()
    expectNext(card())
  })

  it('keeps the figures of a later poll when a slower overview fails', async () => {
    const { w, card, poll } = await open({ ...overview, live: { rpm: 1, tpm: 2, concurrency: 3 } })
    let fail: (e: Error) => void = () => {}
    get.mockImplementation(() => new Promise((_, reject) => (fail = reject)))
    await w.setProps({ revision: 1 })
    await poll(NEXT)
    fail(new Error('503'))
    await flushPromises()
    expect(w.text()).toContain('503') // the failure is in
    expectNext(card())
  })

  it('shows no throughput when neither the overview nor the counters were read', async () => {
    get.mockRejectedValue(new Error('503'))
    const w = render()
    await flushPromises()
    expectUnread(w.get('[data-testid="card-throughput"]').text())
  })

  it('ranks the top 10 users and opens their records with the range', async () => {
    get.mockResolvedValue(overview)
    const w = render()
    await flushPromises()
    expect(summaries).toContainEqual({ groupBy: 'user', extra: { order: 'cost', limit: 10 } })
    expect(summaries.map((s) => s.groupBy)).toContain('group')
    expect(w.findComponent({ name: 'UsageCharts' }).props('modelSources')).toBe(true)
    w.findComponent({ name: 'RankingBars' }).vm.$emit('select', '3')
    expect(push).toHaveBeenCalledWith({ path: '/usage', query: expect.objectContaining({ user_id: '3', from: expect.any(String) }) })
    w.findComponent({ name: 'DistributionCard' }).vm.$emit('select', 'vip')
    expect(push).toHaveBeenLastCalledWith({ path: '/usage', query: expect.objectContaining({ group_name: 'vip' }) })
  })
})
