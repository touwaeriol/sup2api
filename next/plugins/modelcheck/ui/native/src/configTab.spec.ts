import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import '@sub2api/ui'
import { codexAccount, fixtureHost, stubs } from './test.fixture'
import { defaultConfig, type ModelCheckConfig } from './host'

// The configuration tab: the schedule (a platform task) and the automatic
// disabling are saved through the save bar with the saved rules; a group
// rule is saved at once.
enableAutoUnmount(afterEach)
afterEach(async () => (await import('./host')).setHost(null))

function routes() {
  let version = 3
  let config: ModelCheckConfig = {
    ...defaultConfig(),
    schedule_mode: 'every',
    every: '24h',
    groups: [{ group_id: 1, scope: 'all', account_ids: [], models: ['gpt-6.3-astra'] }],
    accounts: { '115': { mode: 'exempt', models: [] } }
  }
  return {
    'GET /config': () => ({ version, updated_at: 1, config }),
    'PUT /config': vi.fn((b: any) => {
      config = b.config
      version++
      return { version, updated_at: 2, config }
    }),
    'GET /verifiers': () => ({ items: [{ id: 'ikale', name: { en: 'Ikale fingerprint (Dubias)', zh: 'Ikale 数字指纹（Dubias）' }, models: [] }] }),
    'GET /catalog': () => ({
      groups: [{ id: 1, name: 'codex-vip' }, { id: 2, name: 'codex-pool' }],
      accounts: [codexAccount(108, 'codex-pro-main', ['gpt-6.3-astra']), { ...codexAccount(115, 'codex-personal-dev', []), group_ids: [2] }]
    }),
    'POST /run': vi.fn(() => ({ queued: 1 }))
  }
}

async function mountTab() {
  vi.resetModules()
  const r = routes()
  const f = fixtureHost(r)
  ;(await import('./host')).setHost(f.host)
  const { default: ConfigTab } = await import('./ConfigTab.vue')
  const w = mount(ConfigTab, { global: { stubs }, attachTo: document.body })
  await flushPromises()
  return { w, r, ...f }
}

const byLabel = (w: ReturnType<typeof mount>, name: 'SSelect' | 'SSwitch', label: string) =>
  w.findAllComponents({ name }).find((x) => x.props('ariaLabel') === label)!

describe('ConfigTab', () => {
  it('saves the schedule and the automatic disabling', async () => {
    const { w, api } = await mountTab()
    expect(w.find('[data-testid="mc-save"]').exists()).toBe(false)
    byLabel(w, 'SSelect', 'Schedule (platform task)').vm.$emit('update:modelValue', '12h')
    byLabel(w, 'SSwitch', 'Disable mismatched accounts automatically').vm.$emit('update:modelValue', true)
    await flushPromises()
    await w.get('[data-testid="mc-save"]').trigger('click')
    await flushPromises()
    const body = api.put.mock.calls[0][1] as { version: number; config: ModelCheckConfig }
    expect(api.put.mock.calls[0][0]).toBe('/config')
    expect(body.version).toBe(3)
    expect(body.config).toMatchObject({ schedule_mode: 'every', every: '12h', auto_disable_on_mismatch: true })
    // The saved rules and overrides go along unchanged.
    expect(body.config.groups).toEqual([{ group_id: 1, scope: 'all', account_ids: [], models: ['gpt-6.3-astra'] }])
    expect(body.config.accounts).toEqual({ '115': { mode: 'exempt', models: [] } })
    expect(w.find('[data-testid="mc-save"]').exists()).toBe(false)
  })

  it('saves the account status switches, defaulting a configuration without them', async () => {
    const { w, api } = await mountTab()
    const sw = (label: string) => byLabel(w, 'SSwitch', label)
    expect([sw('Check enabled accounts'), sw('Check disabled accounts'), sw('Check automatically disabled accounts')].map((x) => x.props('modelValue'))).toEqual([true, false, true])
    sw('Check disabled accounts').vm.$emit('update:modelValue', true)
    sw('Check automatically disabled accounts').vm.$emit('update:modelValue', false)
    await flushPromises()
    await w.get('[data-testid="mc-save"]').trigger('click')
    await flushPromises()
    expect(api.put.mock.calls[0][1].config.account_statuses).toEqual({ active: true, disabled: true, auto_disabled: false })
    const { normalizeConfig } = await import('./host')
    expect(normalizeConfig({ enabled: true }).account_statuses).toEqual({ active: true, disabled: false, auto_disabled: true })
    expect(normalizeConfig({ account_statuses: { active: false } as never }).account_statuses).toEqual({ active: false, disabled: false, auto_disabled: true })
  })

  it('lists a period the console does not offer as is', async () => {
    const { w } = await mountTab()
    byLabel(w, 'SSelect', 'Schedule (platform task)').vm.$emit('update:modelValue', '6h')
    await flushPromises()
    const opts = byLabel(w, 'SSelect', 'Schedule (platform task)').props('options') as Array<{ value: string; label: string }>
    expect(opts.map((o) => o.value)).toEqual(['off', '6h', '12h', '24h', '168h', 'cron'])
    const { setSchedule, normalizeConfig, scheduleValue } = await import('./host')
    const c = normalizeConfig({ schedule_mode: 'every', every: '30m' })
    expect(scheduleValue(c)).toBe('30m')
    setSchedule(c, 'cron')
    expect(c).toMatchObject({ schedule_mode: 'cron', cron: '0 3 * * *', every: '30m' })
  })

  it('asks a five-field cron before saving a custom schedule', async () => {
    const { w, api } = await mountTab()
    byLabel(w, 'SSelect', 'Schedule (platform task)').vm.$emit('update:modelValue', 'cron')
    await flushPromises()
    const cron = w.get('input[data-testid="mc-cron"]')
    await cron.setValue('0 3 * *')
    expect(w.get('[data-testid="mc-save"]').attributes('disabled')).toBeDefined()
    await cron.setValue('30 2 * * 1')
    await w.get('[data-testid="mc-save"]').trigger('click')
    await flushPromises()
    expect(api.put.mock.calls[0][1].config).toMatchObject({ schedule_mode: 'cron', cron: '30 2 * * 1' })
  })

  it('turns off the schedule and keeps the strategy draft when a rule is removed', async () => {
    const { w, api, host } = await mountTab()
    byLabel(w, 'SSelect', 'Schedule (platform task)').vm.$emit('update:modelValue', 'off')
    await flushPromises()
    const remove = w.findAll('button').find((b) => b.text() === 'Remove')!
    await remove.trigger('click')
    await flushPromises()
    expect(host.confirm).toHaveBeenCalled()
    // The removal saves the saved strategy; the draft schedule stays unsaved.
    expect(api.put.mock.calls[0][1].config).toMatchObject({ schedule_mode: 'every', groups: [] })
    expect(w.find('[data-testid="mc-save"]').exists()).toBe(true)
    await w.get('[data-testid="mc-save"]').trigger('click')
    await flushPromises()
    expect(api.put.mock.calls[1][1]).toMatchObject({ version: 4, config: { schedule_mode: 'off', groups: [] } })
  })
})
