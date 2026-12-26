import { afterEach, describe, expect, it } from 'vitest'
import type { VueWrapper } from '@vue/test-utils'
import { cleanup, mountSettings as mount } from '@sub2api/ui/testing'
import CodexSettings from './CodexSettings.vue'
import { cachedAutomationDefaults, invalidateAutomation } from './automation'
import { setHost } from './host'

type M = Record<string, any>

const LINUX_CLI_UA = 'codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
const DEBIAN_CLI_UA = 'codex-tui/0.179.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
const MAC_DESKTOP_UA = 'Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)'
const WIN_DESKTOP_UA = 'Codex Desktop/0.179.0 (Windows 10.0.26100; x86_64) unknown (Codex Desktop; 26.1215.22330)'

/** CodexSettings over a fake core holding `values` (no secrets: ui.settings.secrets is empty). */
const mountSettings = (values: M = {}, granted = ['plugin:manage']) => mount(CodexSettings, { plugin: 'codex', setHost, values, granted })
const input = (w: VueWrapper, id: string) => w.get(`[data-testid="codex-settings-${id}"]`)
const pickMode = (w: VueWrapper, mode: 'host' | 'preset') =>
  w.get(`[data-testid="codex-settings-ua-mode"] input[value="${mode}"]`).setValue(true)

afterEach(() => {
  invalidateAutomation()
  cleanup()
})

describe('CodexSettings', () => {
  it('fills defaults (Follow host OS) and saves the whole value with structured client preset', async () => {
    const { w, core, settings } = await mountSettings({})
    expect(w.find('[data-testid="codex-settings-user-agent"]').exists()).toBe(false)
    expect(w.find('[data-testid="codex-settings-originator"]').exists()).toBe(false)
    expect(w.find('[data-testid="codex-settings-ua-host-hint"]').exists()).toBe(true)

    expect(settings.value()).toEqual({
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
      auto_reset_enabled: false,
      auto_reset_threshold_dir: 'gte',
      auto_reset_days: 3,
      auto_credits_enabled: false
    })
    expect(settings.dirty.value).toBe(false)

    await pickMode(w, 'preset')
    await input(w, 'session-pool-size').setValue('6')
    await input(w, 'session-ttl-minutes').setValue('180')
    await input(w, 'turn-pool-size').setValue('7')
    await input(w, 'turn-ttl-minutes').setValue('15')
    await input(w, 'native-websocket').setValue(false)
    await input(w, 'ws-max-connections').setValue('4')
    await input(w, 'telemetry-enabled').setValue(false)
    await input(w, 'encrypted-rectify-enabled').setValue(false)
    await input(w, 'auto-reset-enabled').setValue(true)
    await w.get('[data-testid="codex-settings-auto-reset-dir"] input[value="lte"]').setValue(true)
    await input(w, 'auto-reset-days').setValue('2.5')
    await input(w, 'auto-credits-enabled').setValue(true)
    expect(w.get('[data-testid="codex-settings-auto-reset-hint"]').text()).toContain('settings.autoResetExplainLte')
    expect(await settings.save()).toBe(true)
    expect(core.puts).toEqual([
      {
        user_agent: MAC_DESKTOP_UA,
        originator: 'Codex Desktop',
        session_pool_size: 6,
        session_ttl_minutes: 180,
        turn_pool_size: 7,
        turn_ttl_minutes: 15,
        native_websocket: false,
        ws_max_connections: 4,
        telemetry_enabled: false,
        encrypted_rectify_enabled: false,
        auto_reset_enabled: true,
        auto_reset_threshold_dir: 'lte',
        auto_reset_days: 2.5,
        auto_credits_enabled: true
      }
    ])
  })

  it('labels, help, placeholders and legacy custom preview fallback', async () => {
    const { w } = await mountSettings({ user_agent: 'custom-legacy/1.0', originator: 'ops' })
    for (const key of [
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
    expect(w.get('[data-testid="codex-settings-ua-preview-meta"]').text()).toBe('agent.uaPreviewLegacyCustom')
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

  it('encrypted rectify: missing key loads on, and saving another setting keeps the stored value', async () => {
    const legacy = await mountSettings({ telemetry_enabled: false })
    expect((input(legacy.w, 'encrypted-rectify-enabled').element as HTMLInputElement).checked).toBe(true)
    await input(legacy.w, 'session-pool-size').setValue('6')
    expect(await legacy.settings.save()).toBe(true)
    expect(legacy.core.puts.at(-1)).toMatchObject({ session_pool_size: 6, encrypted_rectify_enabled: true })

    const off = await mountSettings({ encrypted_rectify_enabled: false })
    expect((input(off.w, 'encrypted-rectify-enabled').element as HTMLInputElement).checked).toBe(false)
    await input(off.w, 'session-pool-size').setValue('6')
    expect(await off.settings.save()).toBe(true)
    expect(off.core.puts.at(-1)).toMatchObject({ session_pool_size: 6, encrypted_rectify_enabled: false })
  })

  it('without edit rights every control is disabled and there is no save bar', async () => {
    const { w } = await mountSettings({}, [])
    expect(w.find('fieldset').attributes('disabled')).toBeDefined()
    expect(w.find('[data-testid="settings-save-bar"]').exists()).toBe(false)
  })

  it('auto-generates MacOS Desktop default and multi-OS presets, shells, custom shell token, and Built-in default reset', async () => {
    const { w, core, settings } = await mountSettings({})

    // Switch from Built-in default -> Client preset (defaults to MacOS · Desktop)
    await pickMode(w, 'preset')
    expect(settings.value().user_agent).toBe(MAC_DESKTOP_UA)
    expect(settings.value().originator).toBe('Codex Desktop')
    expect(w.get('[data-testid="codex-settings-ua-preview-ua"]').text()).toBe(MAC_DESKTOP_UA)

    // Switch preset to Linux · CLI ([2]) -> Originator: codex-tui, default Ubuntu 24.04 x86_64
    await w.get('[data-testid="codex-settings-ua-preset"]').setValue('2')
    expect(settings.value().user_agent).toBe(LINUX_CLI_UA)
    expect(settings.value().originator).toBe('codex-tui')

    // Switch Linux OS version to Debian 13 ([5]) -> Originator: codex-tui, default terminal xterm-256color
    const versionSelect = w.get('[data-testid="codex-settings-ua-version"]')
    await versionSelect.setValue('5')
    expect(settings.value().user_agent).toBe(DEBIAN_CLI_UA)
    expect(settings.value().originator).toBe('codex-tui')

    // Switch Linux CLI shell to tmux-256color (index 1) and custom token (index 12)
    const shellSelect = w.get('[data-testid="codex-settings-ua-shell"]')
    await shellSelect.setValue('1')
    expect(settings.value().user_agent).toBe(
      'codex-tui/0.179.0 (Debian 13.0.0; x86_64) tmux-256color (codex-tui; 0.179.0)'
    )
    await shellSelect.setValue('12')
    const customShell = w.get('[data-testid="codex-settings-ua-shell-custom"]')
    await customShell.setValue('Tabby/1.0.215')
    expect(settings.value().user_agent).toBe(
      'codex-tui/0.179.0 (Debian 13.0.0; x86_64) Tabby/1.0.215 (codex-tui; 0.179.0)'
    )
    expect(settings.value().originator).toBe('codex-tui')

    expect(await settings.save()).toBe(true)
    expect(core.puts.at(-1)).toEqual({
      user_agent: 'codex-tui/0.179.0 (Debian 13.0.0; x86_64) Tabby/1.0.215 (codex-tui; 0.179.0)',
      originator: 'codex-tui',
      session_pool_size: 4,
      session_ttl_minutes: 240,
      turn_pool_size: 5,
      turn_ttl_minutes: 10,
      native_websocket: true,
      ws_max_connections: 8,
      telemetry_enabled: true,
      encrypted_rectify_enabled: true,
      auto_reset_enabled: false,
      auto_reset_threshold_dir: 'gte',
      auto_reset_days: 3,
      auto_credits_enabled: false
    })

    // Switch back to Built-in default -> clears user_agent and originator to ""
    await pickMode(w, 'host')
    expect(settings.value().user_agent).toBe('')
    expect(settings.value().originator).toBe('')
    expect(w.find('[data-testid="codex-settings-ua-host-hint"]').exists()).toBe(true)
  })

  it('does not pollute global cachedAutomationDefaults on unsaved direction switches, syncing only after save()', async () => {
    invalidateAutomation()
    const { w, settings } = await mountSettings({})
    expect(cachedAutomationDefaults()).toEqual({
      auto_reset_enabled: false,
      auto_reset_threshold_dir: 'gte',
      auto_reset_days: 3,
      auto_credits_enabled: false
    })

    // Toggle direction & switches WITHOUT saving -> module cache remains untouched!
    await input(w, 'auto-reset-enabled').setValue(true)
    await w.get('[data-testid="codex-settings-auto-reset-dir"] input[value="lte"]').setValue(true)
    await input(w, 'auto-reset-days').setValue('1.5')
    await input(w, 'auto-credits-enabled').setValue(true)
    expect(settings.dirty.value).toBe(true)
    expect(cachedAutomationDefaults()).toEqual({
      auto_reset_enabled: false,
      auto_reset_threshold_dir: 'gte',
      auto_reset_days: 3,
      auto_credits_enabled: false
    })

    // Resetting unsaved edits keeps cache clean.
    settings.reset()
    await w.vm.$nextTick()
    expect(cachedAutomationDefaults().auto_reset_threshold_dir).toBe('gte')

    // Re-apply and commit via save() -> cache updates only after successful persistence.
    await input(w, 'auto-reset-enabled').setValue(true)
    await w.get('[data-testid="codex-settings-auto-reset-dir"] input[value="lte"]').setValue(true)
    await input(w, 'auto-reset-days').setValue('1.5')
    await input(w, 'auto-credits-enabled').setValue(true)
    expect(await settings.save()).toBe(true)
    expect(cachedAutomationDefaults()).toEqual({
      auto_reset_enabled: true,
      auto_reset_threshold_dir: 'lte',
      auto_reset_days: 1.5,
      auto_credits_enabled: true
    })
  })
})

// One case per constraint of the settings: the value the form saves and
// whether it lets it be saved.
describe('CodexSettings rules', () => {
  const cases: Array<{ name: string; set: M; ok: boolean }> = [
    { name: 'defaults', set: {}, ok: true },
    { name: 'both set (Linux)', set: { user_agent: DEBIAN_CLI_UA, originator: 'codex-tui' }, ok: true },
    { name: 'macOS Desktop User-Agent accepted', set: { user_agent: MAC_DESKTOP_UA, originator: 'Codex Desktop' }, ok: true },
    { name: 'Windows Desktop User-Agent accepted', set: { user_agent: WIN_DESKTOP_UA, originator: 'Codex Desktop' }, ok: true },
    { name: 'a tab is allowed in Linux UA', set: { user_agent: 'ua (Ubuntu 24.4.0; x86_64)\tb' }, ok: true },
    { name: 'a line break in the User-Agent', set: { user_agent: 'a (Ubuntu)\nb' }, ok: false },
    { name: 'a NUL in the originator', set: { originator: 'a\u0000' }, ok: false },
    { name: 'DEL in the originator', set: { originator: 'a\u007f' }, ok: false },
    { name: 'a unit separator in the User-Agent', set: { user_agent: '\u001f' }, ok: false },
    // Kept as it is; the plugin's ValidateSettings refuses it (code unknown).
    { name: 'a key the form does not know', set: { other: 'x' }, ok: true },
    { name: 'pool size disabled (0)', set: { session_pool_size: 0 }, ok: true },
    { name: 'pool size max (64)', set: { session_pool_size: 64 }, ok: true },
    { name: 'pool size negative', set: { session_pool_size: -1 }, ok: false },
    { name: 'pool size over 64', set: { session_pool_size: 65 }, ok: false },
    { name: 'ttl min (5)', set: { session_ttl_minutes: 5 }, ok: true },
    { name: 'ttl max (1440)', set: { session_ttl_minutes: 1440 }, ok: true },
    { name: 'ttl below 5', set: { session_ttl_minutes: 4 }, ok: false },
    { name: 'ttl over 1440', set: { session_ttl_minutes: 1441 }, ok: false },
    { name: 'turn pool size disabled (0)', set: { turn_pool_size: 0 }, ok: true },
    { name: 'turn pool size max (64)', set: { turn_pool_size: 64 }, ok: true },
    { name: 'turn pool size negative', set: { turn_pool_size: -1 }, ok: false },
    { name: 'turn pool size over 64', set: { turn_pool_size: 65 }, ok: false },
    { name: 'turn ttl min (1)', set: { turn_ttl_minutes: 1 }, ok: true },
    { name: 'turn ttl max (1440)', set: { turn_ttl_minutes: 1440 }, ok: true },
    { name: 'turn ttl below 1', set: { turn_ttl_minutes: 0 }, ok: false },
    { name: 'turn ttl over 1440', set: { turn_ttl_minutes: 1441 }, ok: false },
    { name: 'native WebSocket off', set: { native_websocket: false }, ok: true },
    { name: 'native WebSocket not a boolean', set: { native_websocket: 'yes' }, ok: false },
    { name: 'ws connections min (1)', set: { ws_max_connections: 1 }, ok: true },
    { name: 'ws connections max (1024)', set: { ws_max_connections: 1024 }, ok: true },
    { name: 'ws connections below 1', set: { ws_max_connections: 0 }, ok: false },
    { name: 'ws connections over 1024', set: { ws_max_connections: 1025 }, ok: false },
    { name: 'telemetry disabled', set: { telemetry_enabled: false }, ok: true },
    { name: 'telemetry not a boolean', set: { telemetry_enabled: 'yes' }, ok: false },
    { name: 'encrypted rectify disabled', set: { encrypted_rectify_enabled: false }, ok: true },
    { name: 'encrypted rectify not a boolean', set: { encrypted_rectify_enabled: 'yes' }, ok: false },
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
        auto_reset_enabled: false,
        auto_reset_threshold_dir: 'gte',
        auto_reset_days: 3,
        auto_credits_enabled: false,
        ...c.set
      })
      expect(await settings.validate()).toBe(c.ok)
    })
  }
})
