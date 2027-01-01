import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import type { User } from '@/api/types'
import { openCard, texts } from '@/views/keys/testing/cells'
import UserLimitsCell from './UserLimitsCell.vue'
import { userLimitsBody, userLimitsForm } from './userLimits'

enableAutoUnmount(afterEach)
beforeEach(() => {
  i18n.global.locale.value = 'zh'
})
const render = (u: Partial<User>) =>
  mount(UserLimitsCell, { props: { user: { id: 2, email: 'amy@x', display_name: '', status: 'active', ...u } }, global: { plugins: [i18n] }, attachTo: document.body })
type Cell = ReturnType<typeof render>
const pills = (w: Cell) => w.findAll('[data-limit]').map(p => [p.attributes('data-limit'), p.text()])
const card = (w: Cell) => openCard(w, '[data-testid="user-limits"]', 'user-limits-detail')
const table = async (w: Cell) => [...(await card(w)).querySelectorAll('tr')].map(r => texts(r, 'th, td'))

describe('user limits cell', () => {
  it('shows the live use of a user without caps, in the order of the key and account lists', () => {
    expect(pills(render({ live: { rpm: 18, tpm: 42_600, concurrency: 2 } }))).toEqual([['concurrency', '2'], ['rpm', '18'], ['tpm', '42.6K']])
  })

  it('warns from 80 % of a cap and alarms at it', () => {
    const w = render({ rpm_limit: 60, tpm_limit: 1000, max_concurrency: 10, live: { rpm: 48, tpm: 1000, concurrency: 7 } })
    expect(pills(w).map(p => p[1])).toEqual(['7/10', '48/60', '1K/1K'])
    expect(w.get('[data-limit="rpm"]').classes()).toContain('ring-warning-500/60')
    expect(w.get('[data-limit="tpm"]').classes()).toContain('ring-danger-500/60')
    expect(w.get('[data-limit="concurrency"]').classes()).not.toContain('ring-1')
  })

  it('mutes a user that is not active, without an alarm', async () => {
    const w = render({ status: 'disabled', rpm_limit: 60, live: { rpm: 60, tpm: 0, concurrency: 0 } })
    expect(w.find('.opacity-50').exists()).toBe(true)
    expect(w.html()).not.toMatch(/danger|warning/)
    expect((await table(w))[2]).toEqual(['RPM', '60', '60', '100%'])
  })

  it('shows — when the live use was not reported', async () => {
    const w = render({ tpm_limit: 200_000 })
    expect(pills(w).map(p => p[1])).toEqual(['—', '—', '—/200K'])
    expect((await table(w))[3]).toEqual(['TPM', '—', '200,000', '—'])
  })

  it('spells the figures out in the hover card', async () => {
    const w = render({ rpm_limit: 60, tpm_limit: 200_000, live: { rpm: 60, tpm: 164_000, concurrency: 4 } })
    expect(await table(w)).toEqual([
      ['指标', '当前实时', '限制上限', '状态 / 占比'],
      ['并发', '4', '不限', '—'],
      ['RPM', '60', '60', '100% · 已达上限 · 新请求返回 429'],
      ['TPM', '164,000', '200,000', '82% · 接近上限']
    ])
    const text = document.querySelector('[data-testid="user-limits-detail"]')!.textContent
    expect(text).toContain('amy@x')
    expect(text).toContain('所有 API Key 合计')
  })
})

describe('user limits form', () => {
  it('shows unlimited caps empty and sends empty fields as 0', () => {
    expect(userLimitsForm({ rpm_limit: 0, tpm_limit: 5 })).toEqual({ rpm_limit: null, tpm_limit: 5, max_concurrency: null })
    expect(userLimitsBody({ rpm_limit: null, tpm_limit: 5, max_concurrency: 0 })).toEqual({ rpm_limit: 0, tpm_limit: 5, max_concurrency: 0 })
  })
})
