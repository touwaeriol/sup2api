import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount as vueMount, type VueWrapper } from '@vue/test-utils'
import { ref } from 'vue'
import { ApiError, type PluginHost } from '@sub2api/host'
import { SECRET_MASK, SSettingsPage, type PluginSettingsForm } from '@sub2api/ui'
import { cleanup, fakeCore, fakeHost, mountSettings as mount } from '@sub2api/ui/testing'
import CodexSettings from './CodexSettings.vue'
import { cachedAutomationDefaults, clearAutomation } from './automation'
import { setHost, useCodexHost, type HubRemoteSettings, type HubSettingsRouteResponse } from './host'
import messages from './messages'
import { REMOTE_DEFAULTS } from './settings'

type M = Record<string, any>

const SETTINGS_DEFAULTS = { hub_base_url: '', hub_api_key: '', ...REMOTE_DEFAULTS }
/** The settings of Codex Hub in `values`; those missing have their default. */
const pickRemoteSettings = (values: M) =>
  Object.fromEntries(Object.entries(REMOTE_DEFAULTS).map(([k, v]) => [k, values[k] ?? v])) as unknown as HubRemoteSettings

const LINUX_CLI_UA = 'codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)'
const MAC_DESKTOP_UA = 'Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)'
const WIN_DESKTOP_UA = 'Codex Desktop/0.180.0 (Windows 10.0.26100; x86_64) unknown (Codex Desktop; 26.1215.22330)'

/** CodexSettings over a fake core holding `values` with `hub_api_key` registered as a secret. */
const mountSettings = (values: M = {}, granted = ['plugin:manage']) =>
  mount(CodexSettings, { plugin: 'codex', setHost, values, granted, secrets: ['hub_api_key'] })

const customMounted: VueWrapper[] = []

function unmountCustom() {
  while (customMounted.length) {
    customMounted.pop()?.unmount()
  }
  setHost(null)
}

function mountSettingsWithHub(opts: {
  values?: M
  granted?: string[]
  remote?: Partial<HubRemoteSettings>
  onGetHub?: () => HubSettingsRouteResponse | Promise<HubSettingsRouteResponse>
  onPutHub?: () => HubSettingsRouteResponse | undefined
} = {}) {
  const locale = ref('en')
  const core = fakeCore('codex', opts.values ?? {}, ['hub_api_key'])
  let hubStored: HubRemoteSettings = pickRemoteSettings({ ...SETTINGS_DEFAULTS, ...(opts.remote ?? {}) })
  const hubGets: number[] = []
  const hubPuts: HubRemoteSettings[] = []

  const getSpy = vi.fn(async (path: string) => {
    expect(path).toBe('/hub/settings')
    hubGets.push(hubGets.length + 1)
    if (opts.onGetHub) return await opts.onGetHub()
    return { configured: true, reachable: true, settings: { ...hubStored } } satisfies HubSettingsRouteResponse
  })
  const putSpy = vi.fn(async (path: string, body: unknown) => {
    expect(path).toBe('/hub/settings')
    const next = pickRemoteSettings(body as M)
    hubPuts.push(next)
    const refused = opts.onPutHub?.()
    if (refused) return refused
    hubStored = { ...next }
    return { configured: true, reachable: true, settings: { ...hubStored } } satisfies HubSettingsRouteResponse
  })
  const postSpy = vi.fn()

  const host = fakeHost({ granted: opts.granted ?? ['plugin:manage'], plugin: 'codex', api: core.api })
  Object.assign(host.i18n, { locale })
  ;(host as unknown as { pluginApi: Record<string, unknown> }).pluginApi = {
    get: getSpy,
    put: putSpy,
    post: postSpy
  }
  setHost(host as PluginHost)

  return (async () => {
    const w = vueMount(CodexSettings, { attachTo: document.body })
    customMounted.push(w)
    await flushPromises()
    const settings = w.findComponent(SSettingsPage).props('settings') as PluginSettingsForm<M>
    return { w, core, settings, hubGets, hubPuts, getSpy, putSpy, postSpy, locale, hubStored: () => hubStored }
  })()
}
const remoteLocked = (w: VueWrapper) =>
  w.get('[data-testid="codex-settings-remote-groups"]').attributes('disabled') !== undefined
const input = (w: VueWrapper, id: string) => w.get(`[data-testid="codex-settings-${id}"]`)
const pickIdentityMode = (w: VueWrapper, mode: 'host' | 'preset') =>
  w.get(`[data-testid="codex-settings-ua-mode"] input[value="${mode}"]`).setValue(true)

afterEach(() => {
  unmountCustom()
  clearAutomation()
  cleanup()
})

describe('CodexSettings', () => {
  it('saves connection-only { hub_base_url, hub_api_key } locally and pushes edited 15 remote settings via PUT /hub/settings', async () => {
    const { w, core, settings, hubPuts } = await mountSettingsWithHub({ values: {} })
    expect(w.find('[data-testid="codex-settings-ua-host-hint"]').exists()).toBe(true)
    expect(settings.value()).toEqual(SETTINGS_DEFAULTS)
    expect(settings.dirty.value).toBe(false)

    await input(w, 'hub-base-url').setValue('203.0.113.10:18900')
    await input(w, 'hub-api-key').setValue('cxh_adm_secret_token')
    // First setup: the remote settings open once the connection is saved and the hub's are loaded.
    expect(remoteLocked(w)).toBe(true)
    expect(await settings.save()).toBe(true)
    expect(hubPuts).toEqual([])
    expect(remoteLocked(w)).toBe(false)
    core.puts.length = 0
    await pickIdentityMode(w, 'preset')
    await input(w, 'session-pool-size').setValue('6')
    await input(w, 'session-ttl-minutes').setValue('180')
    await input(w, 'turn-pool-size').setValue('7')
    await input(w, 'turn-ttl-minutes').setValue('15')
    await input(w, 'native-websocket').setValue(false)
    await input(w, 'ws-max-connections').setValue('4')
    await input(w, 'telemetry-enabled').setValue(false)
    await input(w, 'encrypted-rectify-enabled').setValue(false)
    await input(w, 'require-proxy').setValue(true)
    await input(w, 'auto-reset-enabled').setValue(true)
    await w.get('[data-testid="codex-settings-auto-reset-dir"] input[value="lte"]').setValue(true)
    await input(w, 'auto-reset-days').setValue('2.5')
    await input(w, 'auto-credits-enabled').setValue(true)
    expect(w.get('[data-testid="codex-settings-auto-reset-hint"]').text()).toContain('settings.autoResetExplainLte')

    expect(await settings.save()).toBe(true)
    expect(core.puts).toEqual([
      {
        hub_base_url: '203.0.113.10:18900',
        hub_api_key: SECRET_MASK
      }
    ])
    expect(hubPuts).toEqual([
      {
        user_agent: LINUX_CLI_UA,
        originator: 'codex-tui',
        session_pool_size: 6,
        session_ttl_minutes: 180,
        turn_pool_size: 7,
        turn_ttl_minutes: 15,
        native_websocket_enabled: false,
        ws_max_connections: 4,
        telemetry_enabled: false,
        encrypted_rectify_enabled: false,
        require_proxy: true,
        auto_reset_enabled: true,
        auto_reset_threshold_dir: 'lte',
        auto_reset_days: 2.5,
        auto_credits_enabled: true
      }
    ])
    expect(settings.value().hub_api_key).toBe(SECRET_MASK)
    expect(core.stored()).toEqual({
      hub_base_url: '203.0.113.10:18900',
      hub_api_key: 'cxh_adm_secret_token'
    })

    // Switching back to host default clears user_agent and originator and pushes "" to PUT /hub/settings
    await pickIdentityMode(w, 'host')
    expect(settings.value().user_agent).toBe('')
    expect(settings.value().originator).toBe('')
    expect(await settings.save()).toBe(true)
    expect(hubPuts).toHaveLength(2)
    expect(hubPuts[1]).toMatchObject({
      user_agent: '',
      originator: '',
      session_pool_size: 6
    })
  })

  it('loads live remote settings via GET /hub/settings on open (preset mode vs host mode "") and does NOT call PUT /hub/settings when only connection fields change', async () => {
    const existingRemote: HubRemoteSettings = {
      user_agent: LINUX_CLI_UA,
      originator: 'codex-tui',
      session_pool_size: 16,
      session_ttl_minutes: 360,
      turn_pool_size: 9,
      turn_ttl_minutes: 20,
      native_websocket_enabled: false,
      ws_max_connections: 12,
      telemetry_enabled: false,
      encrypted_rectify_enabled: true,
      require_proxy: true,
      auto_reset_enabled: true,
      auto_reset_threshold_dir: 'lte',
      auto_reset_days: 1.5,
      auto_credits_enabled: true
    }

    // 1. Start unconfigured locally while codex-hub already holds existingRemote
    const first = await mountSettingsWithHub({ values: {}, remote: existingRemote })
    expect(first.hubGets).toHaveLength(0)

    // Operator ONLY configures hub_base_url + hub_api_key without touching any of the 14 remote controls
    await input(first.w, 'hub-base-url').setValue('http://127.0.0.1:18900')
    await input(first.w, 'hub-api-key').setValue('cxh_adm_existing')
    expect(await first.settings.save()).toBe(true)

    // CRITICAL: PUT /hub/settings MUST NOT be called, and follow-up read() pulls existingRemote into the UI!
    expect(first.hubPuts).toHaveLength(0)
    expect(first.hubGets).toHaveLength(1)
    expect(first.core.puts).toEqual([
      { hub_base_url: 'http://127.0.0.1:18900', hub_api_key: 'cxh_adm_existing' }
    ])
    expect(first.settings.dirty.value).toBe(false)
    expect(first.settings.value()).toEqual({
      hub_base_url: 'http://127.0.0.1:18900',
      hub_api_key: SECRET_MASK,
      ...existingRemote
    })
    expect(first.w.find('[data-testid="codex-settings-ua-host-hint"]').exists()).toBe(false)
    expect(first.w.get('[data-testid="codex-settings-ua-preview-ua"]').text()).toBe(LINUX_CLI_UA)
    expect(cachedAutomationDefaults()).toEqual({
      auto_reset_enabled: true,
      auto_reset_threshold_dir: 'lte',
      auto_reset_days: 1.5,
      auto_credits_enabled: true
    })

    // Updating only hub_base_url again while already connected also skips PUT /hub/settings
    await input(first.w, 'hub-base-url').setValue('https://hub2.example.com')
    expect(await first.settings.save()).toBe(true)
    expect(first.hubPuts).toHaveLength(0)
    unmountCustom()
    cleanup()

    // 2. Re-open when remote codex-hub is in host mode (user_agent: "", originator: "") even if local DB had stale legacy UA
    const second = await mountSettingsWithHub({
      values: {
        hub_base_url: 'http://127.0.0.1:18900',
        hub_api_key: 'cxh_adm_existing',
        user_agent: 'stale-local-ua/1.0',
        originator: 'stale-orig'
      },
      remote: { user_agent: '', originator: '', session_pool_size: 10 }
    })
    expect(second.hubGets).toHaveLength(1)
    expect(second.settings.value().user_agent).toBe('')
    expect(second.settings.value().originator).toBe('')
    expect(second.settings.value().session_pool_size).toBe(10)
    expect(second.w.find('[data-testid="codex-settings-ua-host-hint"]').exists()).toBe(true)
  })

  it('shows warning banner when GET /hub/settings reports unreachable codex-hub and clears it once fixed', async () => {
    let reachable = false
    const { w, settings, hubPuts } = await mountSettingsWithHub({
      values: { hub_base_url: 'http://10.0.0.99:18900', hub_api_key: 'cxh_adm_key' },
      onGetHub: () =>
        reachable
          ? {
              configured: true,
              reachable: true,
              settings: pickRemoteSettings({ ...SETTINGS_DEFAULTS, session_pool_size: 11 })
            }
          : {
              configured: true,
              reachable: false,
              warning: 'dial tcp 10.0.0.99:18900: connect: connection refused'
            }
    })

    expect(w.get('[data-testid="codex-settings-remote-warning"]').text()).toContain(
      'dial tcp 10.0.0.99:18900: connect: connection refused'
    )

    reachable = true
    await input(w, 'hub-base-url').setValue('http://10.0.0.100:18900')
    expect(await settings.save()).toBe(true)
    expect(hubPuts).toHaveLength(0)
    expect(w.find('[data-testid="codex-settings-remote-warning"]').exists()).toBe(false)
    expect(settings.value().session_pool_size).toBe(11)
  })

  describe('remote settings that were not loaded', () => {
    const CONNECTED = { hub_base_url: 'http://10.0.0.99:18900', hub_api_key: 'cxh_adm_key' }
    const OTHER_HUB: Partial<HubRemoteSettings> = { session_pool_size: 33, telemetry_enabled: false }
    const warning = (w: VueWrapper) => w.get('[data-testid="codex-settings-remote-warning"]').text()

    it.each<[string, () => HubSettingsRouteResponse, string]>([
      ['reachable: false', () => ({ configured: true, reachable: false, warning: 'cannot reach Codex Hub / 无法连接 Codex Hub: EOF' }), 'cannot reach Codex Hub: EOF'],
      ['reachable: false without a reason', () => ({ configured: true, reachable: false }), 'settings.remoteUnknownReason'],
      ['reachable without settings', () => ({ configured: true, reachable: true }), 'settings.remoteUnknownReason'],
      [
        'a failed request',
        () => {
          throw new TypeError('Failed to fetch')
        },
        'Failed to fetch'
      ]
    ])('locks them and never sends them after %s', async (_name, onGetHub, reason) => {
      const { w, settings, core, hubPuts } = await mountSettingsWithHub({ values: CONNECTED, onGetHub })
      expect(warning(w)).toContain(reason)
      expect(remoteLocked(w)).toBe(true)
      expect(w.find('[data-testid="codex-settings-remote-locked"]').text()).toBe('settings.lockedNotLoaded')

      // Even a value that got into the form some other way stays here.
      settings.set('session_pool_size', 9)
      await input(w, 'hub-api-key').setValue('cxh_adm_new')
      expect(await settings.save()).toBe(true)
      expect(core.stored()).toEqual({ ...CONNECTED, hub_api_key: 'cxh_adm_new' })
      expect(hubPuts).toEqual([])
      expect(remoteLocked(w)).toBe(true)
    })

    it('says the connection is incomplete rather than failed while the key is missing', async () => {
      const { w } = await mountSettingsWithHub({
        values: { hub_base_url: 'http://10.0.0.99:18900' },
        onGetHub: () => ({ configured: false, reachable: false })
      })
      expect(w.find('[data-testid="codex-settings-remote-warning"]').exists()).toBe(false)
      expect(remoteLocked(w)).toBe(true)
    })

    it('unlocks them once a retry loads them', async () => {
      let up = false
      const settingsOfHub = pickRemoteSettings({ ...SETTINGS_DEFAULTS, ...OTHER_HUB })
      const { w, settings, hubPuts } = await mountSettingsWithHub({
        values: CONNECTED,
        onGetHub: () => (up ? { configured: true, reachable: true, settings: settingsOfHub } : { configured: true, reachable: false })
      })
      up = true
      await w.get('[data-testid="codex-settings-remote-retry"]').trigger('click')
      await flushPromises()
      expect(w.find('[data-testid="codex-settings-remote-warning"]').exists()).toBe(false)
      expect(remoteLocked(w)).toBe(false)

      await input(w, 'ws-max-connections').setValue('3')
      expect(await settings.save()).toBe(true)
      expect(hubPuts).toEqual([{ ...settingsOfHub, ws_max_connections: 3 }])
    })

    it('does not write the settings of one hub to another when the address changes', async () => {
      let remote = pickRemoteSettings({ ...SETTINGS_DEFAULTS, session_pool_size: 11 })
      const { w, settings, core, hubPuts } = await mountSettingsWithHub({
        values: CONNECTED,
        onGetHub: () => ({ configured: true, reachable: true, settings: remote })
      })
      await input(w, 'ws-max-connections').setValue('3')
      await input(w, 'hub-base-url').setValue('http://10.0.0.100:18900')
      expect(remoteLocked(w)).toBe(true)
      expect(w.get('[data-testid="codex-settings-remote-locked"]').text()).toBe('settings.lockedUrlChanged')
      await input(w, 'hub-base-url').setValue(CONNECTED.hub_base_url)
      expect(remoteLocked(w)).toBe(false)

      await input(w, 'hub-base-url').setValue('http://10.0.0.100:18900')
      remote = pickRemoteSettings({ ...SETTINGS_DEFAULTS, ...OTHER_HUB })
      expect(await settings.save()).toBe(true)
      expect(core.stored().hub_base_url).toBe('http://10.0.0.100:18900')
      expect(hubPuts).toEqual([])
      expect(pickRemoteSettings(settings.value())).toEqual(remote)
      expect(remoteLocked(w)).toBe(false)
    })
  })

  it.each<[string, () => HubSettingsRouteResponse]>([
    ['is answered reachable: false', () => ({ configured: true, reachable: false, warning: 'no answer / 没有响应' })],
    [
      'fails',
      () => {
        throw new ApiError(502, { code: 'hub_unreachable', message: 'no answer / 没有响应' })
      }
    ]
  ])('does not report "saved" when the remote save %s, and keeps the edits', async (_name, onPutHub) => {
    let refuse = true
    const { w, settings, core, hubPuts, locale } = await mountSettingsWithHub({
      values: { hub_base_url: 'http://127.0.0.1:18900', hub_api_key: 'cxh_adm_1' },
      onPutHub: () => (refuse ? onPutHub() : undefined)
    })
    await input(w, 'session-pool-size').setValue('6')
    expect(await settings.save()).toBe(false)
    await flushPromises()
    expect(core.puts).toHaveLength(1)
    expect(settings.dirty.value).toBe(true)
    expect(settings.value().session_pool_size).toBe(6)

    const alert = () => w.get('[data-testid="codex-settings-remote-save-error"]').text()
    expect(alert()).toContain('settings.remoteSaveFailedTitle')
    expect(alert()).toContain('no answer')
    expect(alert()).not.toContain('没有响应')
    locale.value = 'zh'
    await flushPromises()
    expect(alert()).toContain('没有响应')
    expect(alert()).not.toContain('no answer')

    refuse = false
    expect(await settings.save()).toBe(true)
    expect(hubPuts).toHaveLength(2)
    expect(w.find('[data-testid="codex-settings-remote-save-error"]').exists()).toBe(false)
  })

  describe('a failed remote save', () => {
    const failSave = async () => {
      let refuse = true
      const page = await mountSettingsWithHub({
        values: { hub_base_url: 'http://127.0.0.1:18900', hub_api_key: 'cxh_adm_1' },
        onPutHub: () => (refuse ? { configured: true, reachable: false, warning: 'no answer / 没有响应' } : undefined)
      })
      await input(page.w, 'session-pool-size').setValue('6')
      expect(await page.settings.save()).toBe(false)
      await flushPromises()
      const banner = () => page.w.find('[data-testid="codex-settings-remote-save-error"]').exists()
      expect(banner()).toBe(true)
      return { ...page, banner, recover: () => (refuse = false) }
    }

    it('is no longer reported once the edits are discarded', async () => {
      const { settings, banner } = await failSave()
      settings.reset()
      await flushPromises()
      expect(settings.dirty.value).toBe(false)
      expect(banner()).toBe(false)
    })

    it('is no longer reported once the settings are read again', async () => {
      const { settings, banner } = await failSave()
      await settings.reload()
      await flushPromises()
      expect(settings.value().session_pool_size).toBe(SETTINGS_DEFAULTS.session_pool_size)
      expect(banner()).toBe(false)
    })

    it('stays reported while the edits are there, and a retry sends them', async () => {
      const { w, settings, hubPuts, banner, recover } = await failSave()
      await input(w, 'turn-pool-size').setValue('7')
      expect(banner()).toBe(true)
      expect(settings.dirty.value).toBe(true)

      recover()
      expect(await settings.save()).toBe(true)
      expect(hubPuts.at(-1)).toMatchObject({ session_pool_size: 6, turn_pool_size: 7 })
      await flushPromises()
      expect(banner()).toBe(false)
    })
  })

  it('keeps the result of the connection test in the current language', async () => {
    const { w, postSpy, locale } = await mountSettingsWithHub({
      values: { hub_base_url: 'http://127.0.0.1:18900', hub_api_key: 'cxh_adm_1' }
    })
    postSpy.mockRejectedValue(new ApiError(502, { code: 'hub_unreachable', message: 'no answer / 没有响应' }))
    await w.get('[data-testid="codex-settings-test-btn"]').trigger('click')
    await flushPromises()
    expect(w.text()).toContain('no answer')
    expect(w.text()).not.toContain('没有响应')
    locale.value = 'zh'
    await flushPromises()
    expect(w.text()).toContain('没有响应')
    expect(w.text()).not.toContain('no answer')
  })

  it('shows field errors of the core in one language', async () => {
    const { w, settings, core, locale } = await mountSettingsWithHub({
      values: { hub_base_url: 'http://127.0.0.1:18900', hub_api_key: 'cxh_adm_1' }
    })
    locale.value = 'zh'
    const refusal = (field: string) =>
      new ApiError(400, {
        code: 'invalid_argument',
        message: 'invalid request / 请求参数不正确',
        details: { fields: [{ field, code: 'invalid', message: 'bad value / 取值无效' }] }
      })
    core.refuse(refusal('hub_base_url'))
    await input(w, 'hub-api-key').setValue('cxh_adm_2')
    expect(await settings.save()).toBe(false)
    expect(settings.error('hub_base_url')).toBe('取值无效')
  })

  it('preserves masked hub_api_key when editing other settings and clears it when requested', async () => {
    const { w, core, settings } = await mountSettings({
      hub_base_url: 'http://127.0.0.1:18900',
      hub_api_key: 'cxh_adm_stored'
    })
    expect(settings.value().hub_api_key).toBe(SECRET_MASK)

    await input(w, 'hub-base-url').setValue('https://hub.example.com')
    expect(await settings.save()).toBe(true)
    expect(core.puts.at(-1)).toMatchObject({
      hub_base_url: 'https://hub.example.com',
      hub_api_key: SECRET_MASK
    })
    expect(core.stored().hub_api_key).toBe('cxh_adm_stored')

    await w.get('[data-testid="secret-clear"]').trigger('click')
    expect(await settings.save()).toBe(true)
    expect(core.stored().hub_api_key).toBe('')
  })

  it('renders labels, descriptions, placeholders, and legacy custom UA preview fallback', async () => {
    const { w } = await mountSettingsWithHub({
      values: { hub_base_url: 'http://127.0.0.1:18900', hub_api_key: 'cxh_adm_1' },
      remote: { user_agent: 'custom-legacy/1.0', originator: 'ops' }
    })
    for (const key of [
      'settings.hubGroup',
      'settings.hubGroupHint',
      'settings.hubBaseUrl',
      'settings.hubBaseUrlHint',
      'settings.hubPrivateIpHint',
      'settings.hubApiKey',
      'settings.hubApiKeyHint',
      'settings.testConnection',
      'settings.testConnectionHint',
      'settings.clientGroup',
      'settings.clientGroupHint',
      'settings.upstreamIdentity',
      'settings.upstreamIdentityHint',
      'settings.modeHost',
      'settings.modePreset',
      'settings.sessionPoolSize',
      'settings.sessionPoolSizeHint',
      'settings.sessionTtlMinutes',
      'settings.sessionTtlMinutesHint',
      'settings.turnPoolSize',
      'settings.turnPoolSizeHint',
      'settings.turnTtlMinutes',
      'settings.turnTtlMinutesHint',
      'settings.nativeWebSocket',
      'settings.nativeWebSocketHint',
      'settings.wsMaxConnections',
      'settings.wsMaxConnectionsHint',
      'settings.telemetryEnabled',
      'settings.telemetryEnabledHint',
      'settings.encryptedRectifyEnabled',
      'settings.encryptedRectifyEnabledHint',
      'settings.requireProxy',
      'settings.requireProxyHint',
      'settings.automationGroup',
      'settings.automationGroupHint',
      'settings.autoResetEnabled',
      'settings.autoResetEnabledHint',
      'settings.autoResetThreshold',
      'settings.autoResetThresholdHint',
      'settings.autoResetExplainGte',
      'settings.autoResetSavedAsDefault',
      'settings.autoCreditsEnabled',
      'settings.autoCreditsEnabledHint'
    ]) {
      expect(w.text()).toContain(key)
    }
    expect(w.get('[data-testid="codex-settings-ua-preview-ua"]').text()).toBe('custom-legacy/1.0')
    expect(w.get('[data-testid="codex-settings-ua-preview-meta"]').text()).toContain('agent.uaPreviewLegacyCustom')
    expect(input(w, 'hub-base-url').attributes('placeholder')).toBe('127.0.0.1:18900')
    expect(input(w, 'session-pool-size').attributes('placeholder')).toBe('4')
    expect(input(w, 'session-ttl-minutes').attributes('placeholder')).toBe('240')
    expect(input(w, 'turn-pool-size').attributes('placeholder')).toBe('5')
    expect(input(w, 'turn-ttl-minutes').attributes('placeholder')).toBe('10')
    expect(input(w, 'ws-max-connections').attributes('placeholder')).toBe('8')
    expect(input(w, 'auto-reset-days').attributes('placeholder')).toBe('3')
    expect((input(w, 'native-websocket').element as HTMLInputElement).checked).toBe(true)
    expect((input(w, 'telemetry-enabled').element as HTMLInputElement).checked).toBe(true)
    expect((input(w, 'encrypted-rectify-enabled').element as HTMLInputElement).checked).toBe(true)
    expect((input(w, 'auto-reset-enabled').element as HTMLInputElement).checked).toBe(false)
    expect((input(w, 'auto-credits-enabled').element as HTMLInputElement).checked).toBe(false)
  })

  it('shows what the address and the key look like while they are empty', async () => {
    const { w } = await mountSettings({})
    expect(input(w, 'hub-base-url').attributes('placeholder')).toBe('127.0.0.1:18900')
    expect(input(w, 'hub-api-key').attributes('placeholder')).toBe('cxh_adm_...')
    for (const hint of [messages.zh.settings.hostModeHint, messages.en.settings.hostModeHint]) {
      expect(hint).toContain('30')
      expect(hint).toContain('Installation ID')
      expect(hint).toContain('Linux · CLI')
      expect(hint).toContain('codex-tui/{version}')
      expect(hint).toContain('{originator}')
      expect(hint).not.toContain('Ubuntu 24.4.0')
    }
  })

  it('without edit rights every control is disabled and there is no save bar', async () => {
    const { w } = await mountSettings({}, [])
    expect(w.find('fieldset').attributes('disabled')).toBeDefined()
    expect(w.find('[data-testid="settings-save-bar"]').exists()).toBe(false)
  })

  it('does not pollute global cachedAutomationDefaults on unsaved direction switches, syncing only after save()', async () => {
    clearAutomation()
    const { w, settings, hubPuts } = await mountSettingsWithHub({
      values: { hub_base_url: 'http://127.0.0.1:18900', hub_api_key: 'cxh_adm_1' }
    })
    await input(w, 'auto-reset-enabled').setValue(true)
    await w.get('[data-testid="codex-settings-auto-reset-dir"] input[value="lte"]').setValue(true)
    await input(w, 'auto-reset-days').setValue('1.5')
    await input(w, 'auto-credits-enabled').setValue(true)
    expect(settings.dirty.value).toBe(true)
    expect(cachedAutomationDefaults().auto_reset_enabled).toBe(false)

    settings.reset()
    await w.vm.$nextTick()
    expect(cachedAutomationDefaults().auto_reset_threshold_dir).toBe('gte')

    await input(w, 'auto-reset-enabled').setValue(true)
    await w.get('[data-testid="codex-settings-auto-reset-dir"] input[value="lte"]').setValue(true)
    await input(w, 'auto-reset-days').setValue('1.5')
    await input(w, 'auto-credits-enabled').setValue(true)
    expect(await settings.save()).toBe(true)
    expect(hubPuts).toHaveLength(1)
    expect(cachedAutomationDefaults()).toEqual({
      auto_reset_enabled: true,
      auto_reset_threshold_dir: 'lte',
      auto_reset_days: 1.5,
      auto_credits_enabled: true
    })
  })

  it('saves unsaved URL edits before probing POST /hub/test and displays private-IP SSRF hint on error', async () => {
    const { w, core } = await mountSettings({})
    const host = useCodexHost()
    const postSpy = vi.fn(async (_path: string, _body?: unknown) => ({
      normalized_url: 'http://10.0.0.8:18900',
      health_ok: true,
      auth_checked: true,
      auth_ok: true,
      total_accounts: 6,
      active_accounts: 5,
      message: 'Codex Hub /healthz and management API key verified'
    }))
    ;(host as any).pluginApi = { post: postSpy }

    expect((w.get('[data-testid="codex-settings-test-btn"]').element as HTMLButtonElement).disabled).toBe(true)
    await input(w, 'hub-base-url').setValue('10.0.0.8:18900')
    await input(w, 'hub-api-key').setValue('cxh_adm_live')

    await w.get('[data-testid="codex-settings-test-btn"]').trigger('click')
    await flushPromises()

    expect(core.puts).toHaveLength(1)
    expect(postSpy).toHaveBeenCalledWith('/hub/test', {
      hub_base_url: '10.0.0.8:18900',
      hub_api_key: SECRET_MASK
    })
    expect(w.get('[data-testid="codex-settings-test-ok"]').text()).toContain('http://10.0.0.8:18900')

    postSpy.mockRejectedValueOnce(
      new ApiError(400, {
        code: 'ssrf_private_upstream_blocked',
        message: 'Blocked by SSRF guard; set SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true'
      })
    )
    await w.get('[data-testid="codex-settings-test-btn"]').trigger('click')
    await flushPromises()
    expect(w.get('[data-testid="codex-settings-test-error"]').text()).toContain('SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true')
  })
})

describe('CodexSettings rules', () => {
  const cases: Array<{ name: string; set: M; ok: boolean }> = [
    { name: 'defaults', set: {}, ok: true },
    { name: 'bare IP:Port hub_base_url', set: { hub_base_url: '203.0.113.10:18900' }, ok: true },
    { name: 'https hub_base_url', set: { hub_base_url: 'https://codex-hub.example.com' }, ok: true },
    { name: 'hub_base_url with spaces rejected', set: { hub_base_url: 'http://127.0.0.1 :18900' }, ok: false },
    { name: 'hub_base_url with query rejected', set: { hub_base_url: 'http://127.0.0.1:18900?a=1' }, ok: false },
    { name: 'hub_base_url with ftp scheme rejected', set: { hub_base_url: 'ftp://127.0.0.1:18900' }, ok: false },
    { name: 'hub_api_key valid', set: { hub_api_key: 'cxh_adm_12345' }, ok: true },
    { name: 'hub_api_key with space rejected', set: { hub_api_key: 'cxh_adm_123 45' }, ok: false },
    { name: 'hub_api_key with newline rejected', set: { hub_api_key: 'cxh_adm_123\n45' }, ok: false },
    { name: 'Linux CLI User-Agent accepted', set: { user_agent: LINUX_CLI_UA, originator: 'codex-tui' }, ok: true },
    { name: 'macOS Desktop User-Agent accepted', set: { user_agent: MAC_DESKTOP_UA, originator: 'Codex Desktop' }, ok: true },
    { name: 'Windows Desktop User-Agent accepted', set: { user_agent: WIN_DESKTOP_UA, originator: 'Codex Desktop' }, ok: true },
    { name: 'a line break in the User-Agent', set: { user_agent: 'a (Ubuntu)\nb' }, ok: false },
    { name: 'a NUL in the originator', set: { originator: 'a\u0000' }, ok: false },
    { name: 'pool size disabled (0)', set: { session_pool_size: 0 }, ok: true },
    { name: 'pool size max (64)', set: { session_pool_size: 64 }, ok: true },
    { name: 'pool size negative', set: { session_pool_size: -1 }, ok: false },
    { name: 'pool size over 64', set: { session_pool_size: 65 }, ok: false },
    { name: 'ttl min (5)', set: { session_ttl_minutes: 5 }, ok: true },
    { name: 'ttl max (1440)', set: { session_ttl_minutes: 1440 }, ok: true },
    { name: 'ttl below 5', set: { session_ttl_minutes: 4 }, ok: false },
    { name: 'ttl over 1440', set: { session_ttl_minutes: 1441 }, ok: false },
    { name: 'turn pool size disabled (0)', set: { turn_pool_size: 0 }, ok: true },
    { name: 'turn pool size max (128)', set: { turn_pool_size: 128 }, ok: true },
    { name: 'turn pool size negative', set: { turn_pool_size: -1 }, ok: false },
    { name: 'turn pool size over 128', set: { turn_pool_size: 129 }, ok: false },
    { name: 'turn ttl min (1)', set: { turn_ttl_minutes: 1 }, ok: true },
    { name: 'turn ttl max (1440)', set: { turn_ttl_minutes: 1440 }, ok: true },
    { name: 'turn ttl below 1', set: { turn_ttl_minutes: 0 }, ok: false },
    { name: 'turn ttl over 1440', set: { turn_ttl_minutes: 1441 }, ok: false },
    { name: 'native WebSocket off', set: { native_websocket_enabled: false }, ok: true },
    { name: 'native WebSocket not a boolean', set: { native_websocket_enabled: 'yes' }, ok: false },
    { name: 'ws connections min (1)', set: { ws_max_connections: 1 }, ok: true },
    { name: 'ws connections max (1024)', set: { ws_max_connections: 1024 }, ok: true },
    { name: 'ws connections below 1', set: { ws_max_connections: 0 }, ok: false },
    { name: 'ws connections over 1024', set: { ws_max_connections: 1025 }, ok: false },
    { name: 'telemetry disabled', set: { telemetry_enabled: false }, ok: true },
    { name: 'telemetry not a boolean', set: { telemetry_enabled: 'yes' }, ok: false },
    { name: 'encrypted rectify disabled', set: { encrypted_rectify_enabled: false }, ok: true },
    { name: 'encrypted rectify not a boolean', set: { encrypted_rectify_enabled: 'yes' }, ok: false },
    { name: 'proxy required', set: { require_proxy: true }, ok: true },
    { name: 'proxy required not a boolean', set: { require_proxy: 'yes' }, ok: false },
    { name: 'auto reset enabled', set: { auto_reset_enabled: true }, ok: true },
    { name: 'auto reset not a boolean', set: { auto_reset_enabled: 'yes' }, ok: false },
    { name: 'auto reset threshold dir gte', set: { auto_reset_threshold_dir: 'gte' }, ok: true },
    { name: 'auto reset threshold dir lte', set: { auto_reset_threshold_dir: 'lte' }, ok: true },
    { name: 'auto reset threshold dir invalid', set: { auto_reset_threshold_dir: 'bad' }, ok: false },
    { name: 'auto reset days min (0)', set: { auto_reset_days: 0 }, ok: true },
    { name: 'auto reset days half step (3.5)', set: { auto_reset_days: 3.5 }, ok: true },
    { name: 'auto reset days max (7)', set: { auto_reset_days: 7 }, ok: true },
    { name: 'auto reset days negative', set: { auto_reset_days: -0.5 }, ok: false },
    { name: 'auto reset days over 7', set: { auto_reset_days: 7.5 }, ok: false },
    { name: 'auto reset days not a number', set: { auto_reset_days: 'abc' }, ok: false },
    { name: 'auto credits enabled', set: { auto_credits_enabled: true }, ok: true },
    { name: 'auto credits not a boolean', set: { auto_credits_enabled: 1 }, ok: false }
  ]
  for (const c of cases) {
    it(c.name, async () => {
      const { settings } = await mountSettings({})
      for (const [k, v] of Object.entries(c.set)) settings.set(k, v)
      expect(settings.value()).toEqual({
        ...SETTINGS_DEFAULTS,
        ...c.set
      })
      expect(await settings.validate()).toBe(c.ok)
    })
  }
})
