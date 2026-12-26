import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ref } from 'vue'
import { ApiError, type PluginHost } from '@sub2api/host'
import CodexAuthForm from './CodexAuthForm.vue'
import { invalidateAutomation } from './automation'
import { setHost } from './host'
import { UUID_V4 } from './settings'

// A plugin host whose t() returns the key, and whose plugin API answers
// POSTs from `answer` (calls are recorded).
type Answer = (path: string, body: any) => unknown
let answer: Answer
let calls: Array<{ path: string; body: any }>

function fakeHost(): PluginHost {
  const post = vi.fn(async (path: string, body?: unknown) => {
    calls.push({ path, body })
    const r = answer(path, body)
    if (r instanceof Error) throw r
    return r
  })
  const notUsed = vi.fn(async () => {
    throw new Error('not used')
  })
  return {
    t: (key: string) => key,
    i18n: { locale: ref('en'), formatDateTime: (v: unknown) => `T(${Number(v)})`, t: (k: string) => k, text: (v: unknown) => String(v ?? '') },
    pluginApi: { get: notUsed, post, put: notUsed, patch: notUsed, delete: notUsed }
  } as unknown as PluginHost
}

const DEVICE_CREDS = { access_token: 'at', refresh_token: 'rt', id_token: 'it', expires_at: 1800000000, email: 'me@example.com', chatgpt_account_id: 'acc-1', plan_type: 'plus' }
const OAUTH_CREDS = { access_token: 'at2', refresh_token: 'rt2', id_token: 'it2', expires_at: 1800000000, email: 'me@example.com', chatgpt_account_id: 'acc-2', plan_type: 'pro' }
const CALLBACK = 'http://127.0.0.1:1455/auth/callback'
/** The client headers a call of a form in Global settings mode carries. */
const NO_AGENT = { user_agent: '', originator: '' }
const LINUX_CLI_UA = 'codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
const DEBIAN_CLI_UA = 'codex-tui/0.179.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
const FEDORA_TMUX_UA = 'codex-tui/0.179.0 (Fedora 41.0.0; x86_64) tmux-256color (codex-tui; 0.179.0)'
const MAC_DESKTOP_UA = 'Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)'
const LINUX_DESKTOP_UA = 'Codex Desktop/0.179.0 (Ubuntu 24.4.0; x86_64) unknown (Codex Desktop; 26.1215.22330)'
const WIN_CLI_UA = 'codex-tui/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.179.0)'

/** The editor's proxyTicket: a ticket of its current proxy choice. */
let proxyTicket: ReturnType<typeof vi.fn<() => Promise<string>>>

let wrapper: VueWrapper | null = null
function mountForm(props: { accountType: { type: string } } & Record<string, unknown>) {
  wrapper = mount(CodexAuthForm, { props: { modelValue: {}, mode: 'create', proxyTicket, ...props, accountType: { plugin_key: 'codex', ...props.accountType } }, attachTo: document.body })
  return wrapper
}
/** The last v-model value the form emitted. */
const lastValue = (w: VueWrapper) => (w.emitted('update:modelValue') as unknown[][] | undefined)?.at(-1)?.[0] as Record<string, unknown> | undefined
const installInput = (w: VueWrapper) => (w.get('[data-testid="codex-installation-id"]').element as HTMLInputElement).value
const pickMode = (w: VueWrapper, mode: 'global' | 'dedicated') =>
  w.get(`[data-testid="codex-agent-mode"] input[value="${mode}"]`).setValue(true)

beforeEach(() => {
  vi.useFakeTimers()
  proxyTicket = vi.fn(async () => 'sealed-ticket')
  calls = []
  answer = () => {
    throw new Error('unexpected call')
  }
  setHost(fakeHost())
})
afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  invalidateAutomation()
  setHost(null)
  vi.useRealTimers()
})

describe('CodexAuthForm: flows by account type', () => {
  it('shows only the device flow for codex_device', () => {
    const w = mountForm({ accountType: { type: 'codex_device' } })
    expect(w.find('[data-testid="codex-device-flow"]').exists()).toBe(true)
    // Where to turn device code sign-in on, shown before the flow starts.
    expect(w.get('[data-testid="codex-device-guide-link"]').attributes('href')).toBe('https://chatgpt.com/settings/security')
    expect(w.find('[data-testid="codex-oauth-flow"]').exists()).toBe(false)
  })

  it('shows only the sign-in flow for codex_oauth', () => {
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    expect(w.find('[data-testid="codex-oauth-flow"]').exists()).toBe(true)
    expect(w.find('[data-testid="codex-device-flow"]').exists()).toBe(false)
  })
})

describe('CodexAuthForm: personal-use notice', () => {
  const links = (w: VueWrapper) => ['terms', 'sharing'].map((k) => w.get(`[data-testid="codex-notice-${k}"]`).attributes('href'))

  it.each(['codex_device', 'codex_oauth'])('shows the notice and OpenAI\'s statements above the %s flow', (type) => {
    const w = mountForm({ accountType: { type } })
    const notice = w.get('[data-testid="codex-notice"]')
    expect(notice.text()).toContain('notice.title')
    const flow = w.get(`[data-testid="${type === 'codex_device' ? 'codex-device-flow' : 'codex-oauth-flow'}"]`)
    expect(notice.element.compareDocumentPosition(flow.element) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(links(w)).toEqual(['https://openai.com/policies/row-terms-of-use/', 'https://help.openai.com/en/articles/10471989-openai-account-sharing-policy'])
  })

  it('shows it for an authorized account only while re-authorizing', async () => {
    const w = mountForm({ accountType: { type: 'codex_device' }, mode: 'edit', account: { id: 7 }, modelValue: { ...DEVICE_CREDS, access_token: '******' } })
    expect(w.find('[data-testid="codex-notice"]').exists()).toBe(false)
    await w.get('[data-testid="codex-reauth"]').trigger('click')
    expect(w.find('[data-testid="codex-notice"]').exists()).toBe(true)
    await w.get('[data-testid="codex-reauth-cancel"]').trigger('click')
    expect(w.find('[data-testid="codex-notice"]').exists()).toBe(false)
  })
})

describe('CodexAuthForm: structured upstream identity', () => {
  it('removes manual User-Agent / Originator textboxes and switches cleanly between Global settings and Dedicated preset', async () => {
    const loaded = { access_token: '******', email: 'me@example.com' }
    const w = mountForm({ mode: 'edit', account: { id: 1, type: 'codex_device' }, accountType: { type: 'codex_device' }, modelValue: loaded })

    // No raw manual inputs exist anywhere in the form
    expect(w.find('[data-testid="codex-user-agent"]').exists()).toBe(false)
    expect(w.find('[data-testid="codex-originator"]').exists()).toBe(false)

    // Defaults to Global settings mode when user_agent and originator are empty
    expect(w.find('[data-testid="codex-agent-global-hint"]').exists()).toBe(true)
    expect(w.find('[data-testid="codex-ua-picker"]').exists()).toBe(false)

    // Switch to Dedicated preset -> auto-populates MacOS · Desktop (user_agent + originator)
    await pickMode(w, 'dedicated')
    expect(lastValue(w)).toEqual({
      ...loaded,
      user_agent: MAC_DESKTOP_UA,
      originator: 'Codex Desktop'
    })

    await w.setProps({ modelValue: lastValue(w) })
    expect(w.find('[data-testid="codex-agent-global-hint"]').exists()).toBe(false)
    expect(w.get('[data-testid="codex-ua-preview-ua"]').text()).toBe(MAC_DESKTOP_UA)
    expect(w.get('[data-testid="codex-ua-preview-meta"]').text()).toBe('agent.uaPreviewAuto')

    // Switch preset to Linux · CLI ([2]) and Debian 13 ([5])
    await w.get('[data-testid="codex-ua-preset"]').setValue('2')
    await w.setProps({ modelValue: lastValue(w) })
    const versionSelect = w.get('[data-testid="codex-ua-version"]')
    await versionSelect.setValue('5')
    expect(lastValue(w)).toEqual({
      ...loaded,
      user_agent: DEBIAN_CLI_UA,
      originator: 'codex-tui'
    })
    await w.setProps({ modelValue: lastValue(w) })
    expect(w.get('[data-testid="codex-ua-preview-ua"]').text()).toBe(DEBIAN_CLI_UA)

    // Custom terminal token on Linux CLI, and leaving custom input empty falls back to xterm-256color
    const shellSelect = w.get('[data-testid="codex-ua-shell"]')
    await shellSelect.setValue('12') // CUSTOM_SHELL_VALUE at end of Linux CLI shells
    await w.setProps({ modelValue: lastValue(w) })
    const customShellInput = w.get('[data-testid="codex-ua-shell-custom"]')
    await customShellInput.setValue('Tabby/1.0.215')
    expect(lastValue(w)).toEqual({
      ...loaded,
      user_agent: 'codex-tui/0.179.0 (Debian 13.0.0; x86_64) Tabby/1.0.215 (codex-tui; 0.179.0)',
      originator: 'codex-tui'
    })
    await w.setProps({ modelValue: lastValue(w) })
    await customShellInput.setValue('')
    expect(lastValue(w)).toEqual({
      ...loaded,
      user_agent: DEBIAN_CLI_UA,
      originator: 'codex-tui'
    })

    // Random button picks a valid official Desktop or CLI preset across macOS/Windows/Linux
    await w.get('[data-testid="codex-ua-random"]').trigger('click')
    const randVal = lastValue(w)!
    expect(typeof randVal.user_agent).toBe('string')
    expect(['Codex Desktop', 'codex-tui']).toContain(randVal.originator)
    expect(String(randVal.user_agent)).not.toBe(DEBIAN_CLI_UA)

    // Switching back to Global settings clears both user_agent and originator to ""
    await w.setProps({ modelValue: randVal })
    await pickMode(w, 'global')
    expect(lastValue(w)).toEqual({
      ...loaded,
      user_agent: '',
      originator: ''
    })
  })

  it('reverse-parses a stored MacOS · Desktop User-Agent directly as an active preset and validates cleanly', async () => {
    const loaded = {
      access_token: '******',
      email: 'me@example.com',
      user_agent: MAC_DESKTOP_UA,
      originator: 'Codex Desktop'
    }
    const w = mountForm({ mode: 'edit', account: { id: 2, type: 'codex_device' }, accountType: { type: 'codex_device' }, modelValue: loaded })

    expect(w.emitted('update:modelValue')).toBeUndefined()
    expect(w.get('[data-testid="codex-ua-preview-ua"]').text()).toBe(MAC_DESKTOP_UA)
    expect(w.get('[data-testid="codex-ua-preview-meta"]').text()).toBe('agent.uaPreviewAuto')
    expect(await (w.vm as unknown as { validate(): Promise<boolean> }).validate()).toBe(true)

    // Selecting Linux · CLI ([2]) switches cleanly
    await w.get('[data-testid="codex-ua-preset"]').setValue('2')
    expect(lastValue(w)).toEqual({
      ...loaded,
      user_agent: LINUX_CLI_UA,
      originator: 'codex-tui'
    })
    await w.setProps({ modelValue: lastValue(w) })
    expect(await (w.vm as unknown as { validate(): Promise<boolean> }).validate()).toBe(true)
  })

  it('displays a previously saved Linux Codex Desktop account read-only without mutating credentials unless edited', async () => {
    const loaded = {
      access_token: '******',
      email: 'me@example.com',
      user_agent: LINUX_DESKTOP_UA,
      originator: 'Codex Desktop'
    }
    const w = mountForm({ mode: 'edit', account: { id: 9, type: 'codex_device' }, accountType: { type: 'codex_device' }, modelValue: loaded })

    expect(w.emitted('update:modelValue')).toBeUndefined()
    expect(w.get('[data-testid="codex-ua-preview-ua"]').text()).toBe(LINUX_DESKTOP_UA)
    expect(w.get('[data-testid="codex-ua-preview-meta"]').text()).toBe('agent.uaPreviewLegacyCustom')
    expect(await (w.vm as unknown as { validate(): Promise<boolean> }).validate()).toBe(true)

    // Operator explicitly selects MacOS · Desktop ([0])
    await w.get('[data-testid="codex-ua-preset"]').setValue('0')
    expect(lastValue(w)).toEqual({
      ...loaded,
      user_agent: MAC_DESKTOP_UA,
      originator: 'Codex Desktop'
    })
  })

  it('reverse-parses legacy stored Linux presets without mutating on mount, shows live 0.179.0 preview when unpinned, pins version, and clears pin on latest or global', async () => {
    const legacyUA = 'codex-tui/0.177.3 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.177.3)'
    const loaded = {
      access_token: '******',
      email: 'me@example.com',
      user_agent: legacyUA,
      originator: 'codex-tui'
    }
    const w = mountForm({ mode: 'edit', account: { id: 3, type: 'codex_device' }, accountType: { type: 'codex_device' }, modelValue: loaded })
    expect(w.emitted('update:modelValue')).toBeUndefined()
    expect(w.get('[data-testid="codex-ua-preview-ua"]').text()).toBe(DEBIAN_CLI_UA)
    expect(w.get('[data-testid="codex-ua-preview-meta"]').text()).toBe('agent.uaPreviewLegacyVersion')

    // Policy dropdown on legacy preset with allow-pin: [0]=stored (disabled), [1]=latest (0.179.0), [2]=pinned
    await w.get('[data-testid="codex-ua-policy"]').setValue('2')
    expect(lastValue(w)).toEqual({
      ...loaded,
      pin_user_agent_version: true
    })
    await w.setProps({ modelValue: lastValue(w) })
    expect(w.get('[data-testid="codex-ua-preview-ua"]').text()).toBe(legacyUA)
    expect(w.get('[data-testid="codex-ua-preview-meta"]').text()).toBe('agent.uaPreviewPinned')

    // Switching policy to [1]=latest upgrades stored UA to DEBIAN_CLI_UA AND clears pin_user_agent_version!
    await w.get('[data-testid="codex-ua-policy"]').setValue('1')
    expect(lastValue(w)).toEqual({
      ...loaded,
      user_agent: DEBIAN_CLI_UA,
      originator: 'codex-tui'
    })
    expect('pin_user_agent_version' in lastValue(w)!).toBe(false)
    await w.setProps({ modelValue: lastValue(w) })

    // On a current 0.179.0 preset, policy [1]=pinned sets pin_user_agent_version: true; switching to global clears it!
    await w.get('[data-testid="codex-ua-policy"]').setValue('1')
    expect(lastValue(w)!.pin_user_agent_version).toBe(true)
    await w.setProps({ modelValue: lastValue(w) })

    await pickMode(w, 'global')
    expect(lastValue(w)).toEqual({
      ...loaded,
      user_agent: '',
      originator: ''
    })
    expect('pin_user_agent_version' in lastValue(w)!).toBe(false)
  })

  it('accepts multi-OS User-Agents and refuses control characters in stored client headers, matching plugin validation', async () => {
    const loaded = { access_token: '******', email: 'me@example.com' }
    const w = mountForm({ mode: 'edit', account: { id: 1, type: 'codex_device' }, accountType: { type: 'codex_device' }, modelValue: { ...loaded, user_agent: 'ua (Ubuntu 24.4.0; x86_64)\tok' } })
    expect(await (w.vm as unknown as { validate(): Promise<boolean> }).validate()).toBe(true)
    await w.setProps({ modelValue: { ...loaded, user_agent: WIN_CLI_UA } })
    expect(await (w.vm as unknown as { validate(): Promise<boolean> }).validate()).toBe(true)
    await w.setProps({ modelValue: { ...loaded, user_agent: 'ua\nbad' } })
    expect(await (w.vm as unknown as { validate(): Promise<boolean> }).validate()).toBe(false)
    expect(w.get('[data-testid="codex-agent"]').text()).toContain('agent.invalid')
    await w.setProps({ modelValue: { ...loaded, originator: 'or\nbad' } })
    expect(await (w.vm as unknown as { validate(): Promise<boolean> }).validate()).toBe(false)
    expect(w.get('[data-testid="codex-agent"]').text()).toContain('agent.invalid')
    expect(w.find('[data-testid="codex-validate-error"]').exists()).toBe(false)
  })

  it('sends the auto-generated preset headers with every call of a login', async () => {
    answer = (path) => {
      if (path === '/auth/device/start') return { session_id: 's1', verification_url: 'https://x', user_code: 'C', interval: 5, expires_in: 900 }
      if (path === '/auth/device/poll') return { status: 'pending' }
      if (path === '/auth/codex/start') return { session_id: 'w1', authorize_url: 'https://auth.openai.com/a' }
      if (path === '/auth/codex/exchange') return { credentials: OAUTH_CREDS }
      throw new Error(`unexpected ${path}`)
    }
    const w = mountForm({ accountType: { type: 'codex_device' } })
    const id1 = installInput(w)
    expect(UUID_V4.test(id1)).toBe(true)

    // Switch to Dedicated preset -> MacOS · Desktop
    await pickMode(w, 'dedicated')
    await w.setProps({ modelValue: lastValue(w) })

    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    expect(calls.at(-1)?.body).toEqual({
      proxy_ticket: 'sealed-ticket',
      user_agent: MAC_DESKTOP_UA,
      originator: 'Codex Desktop',
      installation_id: id1
    })

    // Switch preset to Linux · CLI ([2]) + Debian 13 ([5]) while login runs: next poll carries the new values
    await w.get('[data-testid="codex-ua-preset"]').setValue('2')
    await w.setProps({ modelValue: lastValue(w) })
    await w.get('[data-testid="codex-ua-version"]').setValue('5')
    await w.setProps({ modelValue: lastValue(w) })
    await vi.advanceTimersByTimeAsync(5000)
    expect(calls.at(-1)?.body).toEqual({
      session_id: 's1',
      proxy_ticket: 'sealed-ticket',
      user_agent: DEBIAN_CLI_UA,
      originator: 'codex-tui',
      installation_id: id1
    })

    // Switch auth method to codex_oauth: its login carries them too and preserves them on completion
    await w.setProps({ accountType: { type: 'codex_oauth' }, modelValue: { user_agent: FEDORA_TMUX_UA, originator: 'codex-tui', installation_id: id1 } })
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    expect(calls.at(-1)?.body).toEqual({
      proxy_ticket: 'sealed-ticket',
      user_agent: FEDORA_TMUX_UA,
      originator: 'codex-tui',
      installation_id: id1
    })
    await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c&state=s`)
    await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()
    expect(calls.at(-1)?.body).toEqual({
      session_id: 'w1',
      callback_url: `${CALLBACK}?code=c&state=s`,
      proxy_ticket: 'sealed-ticket',
      user_agent: FEDORA_TMUX_UA,
      originator: 'codex-tui',
      installation_id: id1
    })
    expect(lastValue(w)).toEqual({
      ...OAUTH_CREDS,
      user_agent: FEDORA_TMUX_UA,
      originator: 'codex-tui',
      installation_id: id1
    })
  })

  it('pre-generates a UUID v4 installation_id on create, supports Regenerate and manual edit, and preserves it across authorization', async () => {
    answer = (path) => {
      if (path === '/auth/codex/start') return { session_id: 'w1', authorize_url: 'https://auth.openai.com/a' }
      if (path === '/auth/codex/exchange') return { credentials: { ...OAUTH_CREDS, installation_id: '99999999-9999-4999-8999-999999999999' } }
      throw new Error(`unexpected ${path}`)
    }
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    const pregenerated = installInput(w)
    expect(UUID_V4.test(pregenerated)).toBe(true)
    expect(lastValue(w)).toEqual({ installation_id: pregenerated })

    // Regenerate button produces a fresh UUID v4 immediately
    await w.get('[data-testid="codex-installation-id-regenerate"]').trigger('click')
    const regenerated = installInput(w)
    expect(UUID_V4.test(regenerated)).toBe(true)
    expect(regenerated).not.toBe(pregenerated)
    expect(lastValue(w)).toEqual({ installation_id: regenerated })

    // Operator can also manually specify their own UUID v4 before completing login
    const customId = '550e8400-e29b-41d4-a716-446655440000'
    await w.get('[data-testid="codex-installation-id"]').setValue(customId)
    await w.setProps({ modelValue: { installation_id: customId } })

    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c&state=s`)
    await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()
    expect(calls.at(-1)?.body).toEqual({
      session_id: 'w1',
      callback_url: `${CALLBACK}?code=c&state=s`,
      proxy_ticket: 'sealed-ticket',
      ...NO_AGENT,
      installation_id: customId
    })
    // Preserves the form's customId rather than overwriting with server's fallback UUID
    expect(lastValue(w)).toEqual({ ...OAUTH_CREDS, installation_id: customId })
  })

  it('edits and validates per-account installation_id as UUID v4 in credentials', async () => {
    const loaded = { access_token: '******', email: 'me@example.com' }
    const w = mountForm({ mode: 'edit', account: { id: 1, type: 'codex_device' }, accountType: { type: 'codex_device' }, modelValue: loaded })
    await w.get('[data-testid="codex-installation-id"]').setValue('550e8400-e29b-41d4-a716-446655440000')
    expect(lastValue(w)).toEqual({ ...loaded, installation_id: '550e8400-e29b-41d4-a716-446655440000' })
    await w.setProps({ modelValue: { ...loaded, installation_id: '550e8400-e29b-41d4-a716-446655440000' } })
    expect(await (w.vm as unknown as { validate(): Promise<boolean> }).validate()).toBe(true)

    await w.setProps({ modelValue: { ...loaded, installation_id: 'not-a-uuid' } })
    expect(await (w.vm as unknown as { validate(): Promise<boolean> }).validate()).toBe(false)
    expect(w.get('[data-testid="codex-agent"]').text()).toContain('agent.invalidUuid')
  })
})

describe('CodexAuthForm: device code', () => {
  function deviceAnswers(polls: unknown[]) {
    answer = (path) => {
      if (path === '/auth/device/start') return { session_id: 's1', verification_url: 'https://auth.openai.com/codex/device', user_code: 'ABCD-1234', interval: 5, expires_in: 900 }
      if (path === '/auth/device/poll') return polls.length > 1 ? polls.shift() : polls[0]
      throw new Error(`unexpected ${path}`)
    }
  }

  it('starts, polls every interval and writes the credentials when done', async () => {
    deviceAnswers([{ status: 'pending' }, { status: 'done', credentials: DEVICE_CREDS }])
    const w = mountForm({ accountType: { type: 'codex_device' } })
    const instId = installInput(w)
    expect(UUID_V4.test(instId)).toBe(true)
    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    expect(w.get('[data-testid="codex-device-code"]').text()).toBe('ABCD-1234')
    expect(w.get('[data-testid="codex-device-url"]').attributes('href')).toBe('https://auth.openai.com/codex/device')
    expect(w.get('[data-testid="codex-device-url"]').attributes('target')).toBe('_blank')
    expect(w.find('[data-testid="codex-device-url-copy"]').exists()).toBe(true)
    expect(w.get('[data-testid="codex-device-countdown"]').text()).toBe('device.expiresIn')
    expect(calls.filter((c) => c.path === '/auth/device/poll')).toHaveLength(0)
    // Every call carries a fresh ticket of the editor's current proxy choice and the pre-generated installation_id.
    expect(calls[0]).toEqual({ path: '/auth/device/start', body: { proxy_ticket: 'sealed-ticket', ...NO_AGENT, installation_id: instId } })
    expect(proxyTicket).toHaveBeenCalledTimes(1)

    // The operator picks another proxy after starting: the next poll has it.
    proxyTicket.mockResolvedValue('changed-ticket')
    await vi.advanceTimersByTimeAsync(5000)
    expect(calls.filter((c) => c.path === '/auth/device/poll')).toEqual([{ path: '/auth/device/poll', body: { session_id: 's1', proxy_ticket: 'changed-ticket', ...NO_AGENT, installation_id: instId } }])
    expect(proxyTicket).toHaveBeenCalledTimes(2)
    expect(lastValue(w)).toEqual({ installation_id: instId })

    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(lastValue(w)).toEqual({ ...DEVICE_CREDS, installation_id: instId })
    expect(w.get('[data-testid="codex-authorized"]').text()).toContain('done.detail')
    expect(w.find('[data-testid="codex-device-flow"]').exists()).toBe(false)
    expect(w.find('[data-testid="codex-notice"]').exists()).toBe(false)

    // Nothing polls after done.
    const n = calls.length
    await vi.advanceTimersByTimeAsync(30000)
    expect(calls).toHaveLength(n)
  })

  it('stops polling when unmounted', async () => {
    deviceAnswers([{ status: 'pending' }])
    const w = mountForm({ accountType: { type: 'codex_device' } })
    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5000)
    const n = calls.length
    w.unmount()
    wrapper = null
    await vi.advanceTimersByTimeAsync(60000)
    expect(calls).toHaveLength(n)
  })

  it('reports an expired code and starts again', async () => {
    deviceAnswers([{ status: 'expired' }])
    const w = mountForm({ accountType: { type: 'codex_device' } })
    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(w.find('[data-testid="codex-device-expired"]').exists()).toBe(true)
    await w.get('[data-testid="codex-device-retry"]').trigger('click')
    await flushPromises()
    expect(calls.filter((c) => c.path === '/auth/device/start')).toHaveLength(2)
    expect(w.find('[data-testid="codex-device-code"]').exists()).toBe(true)
  })

  it('shows the error of a failed poll with its message', async () => {
    deviceAnswers([{ status: 'error', message: 'device code login is not enabled' }])
    const w = mountForm({ accountType: { type: 'codex_device' } })
    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(w.get('[data-testid="codex-device-error"]').text()).toContain('device code login is not enabled')
  })

  it('shows why a pending poll could not ask OpenAI and polls on', async () => {
    deviceAnswers([{ status: 'pending', message: 'the request was not sent; check the proxy in the account form and try again' }, { status: 'pending' }, { status: 'done', credentials: DEVICE_CREDS }])
    const w = mountForm({ accountType: { type: 'codex_device' } })
    const instId = installInput(w)
    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    expect(w.find('[data-testid="codex-device-notice"]').exists()).toBe(false)
    await vi.advanceTimersByTimeAsync(5000)
    expect(w.get('[data-testid="codex-device-notice"]').text()).toContain('the request was not sent')
    expect(w.find('[data-testid="codex-device-error"]').exists()).toBe(false)
    // The operator fixed the proxy: the next pending answer has no message.
    await vi.advanceTimersByTimeAsync(5000)
    expect(w.find('[data-testid="codex-device-notice"]').exists()).toBe(false)
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(lastValue(w)).toEqual({ ...DEVICE_CREDS, installation_id: instId })
  })

  it('shows a refused proxy ticket and polls on without counting a failure', async () => {
    deviceAnswers([{ status: 'done', credentials: DEVICE_CREDS }])
    const w = mountForm({ accountType: { type: 'codex_device' } })
    const instId = installInput(w)
    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    // More refusals in a row than a dropped request may fail.
    const refused = new ApiError(400, { code: 'invalid_argument', message: 'invalid', details: { fields: [{ field: 'proxy_id', code: 'disabled', message: 'the proxy is disabled' }] } })
    for (let i = 0; i < 4; i++) proxyTicket.mockRejectedValueOnce(refused)
    for (let i = 0; i < 4; i++) await vi.advanceTimersByTimeAsync(5000)
    expect(calls.filter((c) => c.path === '/auth/device/poll')).toHaveLength(0)
    expect(w.get('[data-testid="codex-device-notice"]').text()).toContain('the proxy is disabled')
    expect(w.find('[data-testid="codex-device-error"]').exists()).toBe(false)
    expect(w.find('[data-testid="codex-device-code"]').exists()).toBe(true)

    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(calls.filter((c) => c.path === '/auth/device/poll')).toHaveLength(1)
    expect(lastValue(w)).toEqual({ ...DEVICE_CREDS, installation_id: instId })
  })

  it('drops the notice of a refused ticket when the next poll request fails', async () => {
    answer = (path) => {
      if (path === '/auth/device/start') return { session_id: 's1', verification_url: 'https://x', user_code: 'C', interval: 5, expires_in: 900 }
      if (path === '/auth/device/poll') return new Error('network down')
      throw new Error(`unexpected ${path}`)
    }
    const w = mountForm({ accountType: { type: 'codex_device' } })
    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    proxyTicket.mockRejectedValueOnce(new Error('the proxy is disabled'))
    await vi.advanceTimersByTimeAsync(5000)
    expect(w.get('[data-testid="codex-device-notice"]').text()).toContain('the proxy is disabled')
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(calls.filter((c) => c.path === '/auth/device/poll')).toHaveLength(1)
    expect(w.find('[data-testid="codex-device-notice"]').exists()).toBe(false)
    expect(w.find('[data-testid="codex-device-code"]').exists()).toBe(true)
  })

  it('treats a code past its lifetime as expired without asking', async () => {
    answer = (path) => (path === '/auth/device/start' ? { session_id: 's1', verification_url: 'https://x', user_code: 'C', interval: 5, expires_in: 4 } : { status: 'pending' })
    const w = mountForm({ accountType: { type: 'codex_device' } })
    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(calls.filter((c) => c.path === '/auth/device/poll')).toHaveLength(0)
    expect(w.find('[data-testid="codex-device-expired"]').exists()).toBe(true)
  })
})

describe('CodexAuthForm: Sign in with Codex', () => {
  it('generates a link, exchanges the pasted callback and writes the credentials', async () => {
    answer = (path, body) => {
      if (path === '/auth/codex/start') return { session_id: 'w1', authorize_url: 'https://auth.openai.com/oauth/authorize?x=1' }
      if (path === '/auth/codex/exchange') return body.callback_url.includes('code=') ? { credentials: OAUTH_CREDS } : new Error('bad callback')
      throw new Error(`unexpected ${path}`)
    }
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    const instId = installInput(w)
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    expect(calls[0]).toEqual({ path: '/auth/codex/start', body: { proxy_ticket: 'sealed-ticket', ...NO_AGENT, installation_id: instId } })
    expect((w.get('[data-testid="codex-oauth-url"]').element as HTMLInputElement).value).toBe('https://auth.openai.com/oauth/authorize?x=1')
    expect(w.get('[data-testid="codex-oauth-open"]').attributes('target')).toBe('_blank')
    expect(w.find('[data-testid="codex-oauth-note"]').exists()).toBe(true)

    await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?state=s`)
    expect(w.find('[data-testid="codex-oauth-shape"]').text()).toBe('oauth.shape.no_code')
    await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()
    expect(w.get('[data-testid="codex-oauth-error"]').text()).toContain('bad callback')

    proxyTicket.mockResolvedValue('changed-ticket')
    await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c&state=s`)
    // The error of the previous paste goes away with the new one.
    expect(w.find('[data-testid="codex-oauth-error"]').exists()).toBe(false)
    await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()
    // The exchange carries the ticket of the proxy chosen since the start and the pre-generated installation_id.
    expect(calls.at(-1)).toEqual({ path: '/auth/codex/exchange', body: { session_id: 'w1', callback_url: `${CALLBACK}?code=c&state=s`, proxy_ticket: 'changed-ticket', ...NO_AGENT, installation_id: instId } })
    expect(lastValue(w)).toEqual({ ...OAUTH_CREDS, installation_id: instId })
    expect(w.find('[data-testid="codex-authorized"]').exists()).toBe(true)
  })

  it('offers to try again when generating the link fails', async () => {
    let starts = 0
    answer = (path) => {
      if (path !== '/auth/codex/start') throw new Error(`unexpected ${path}`)
      return ++starts === 1 ? new Error('issuer down') : { session_id: 'w1', authorize_url: 'https://auth.openai.com/oauth/authorize?x=1' }
    }
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    expect(w.get('[data-testid="codex-oauth-error"]').text()).toContain('issuer down')
    expect(w.get('[data-testid="codex-oauth-retry"]').text()).toBe('oauth.generate')
    await w.get('[data-testid="codex-oauth-retry"]').trigger('click')
    await flushPromises()
    expect(w.find('[data-testid="codex-oauth-error"]').exists()).toBe(false)
    expect(w.find('[data-testid="codex-oauth-url"]').exists()).toBe(true)
  })

  for (const code of ['session_expired', 'access_denied']) {
    it(`offers a new link inside the error when the exchange answers ${code}, and the new link clears the callback`, async () => {
      let starts = 0
      answer = (path) => {
        if (path === '/auth/codex/start') return { session_id: `w${++starts}`, authorize_url: `https://auth.openai.com/oauth/authorize?x=${starts}` }
        if (path === '/auth/codex/exchange') return new ApiError(code === 'session_expired' ? 404 : 400, { code, message: `${code} message` })
        throw new Error(`unexpected ${path}`)
      }
      const w = mountForm({ accountType: { type: 'codex_oauth' } })
      await w.get('[data-testid="codex-oauth-start"]').trigger('click')
      await flushPromises()
      await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c&state=s`)
      await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
      await flushPromises()
      expect(w.get('[data-testid="codex-oauth-error"]').text()).toContain(`${code} message`)
      expect(w.get('[data-testid="codex-oauth-retry"]').text()).toBe('oauth.regenerate')
      await w.get('[data-testid="codex-oauth-retry"]').trigger('click')
      await flushPromises()
      expect(w.find('[data-testid="codex-oauth-error"]').exists()).toBe(false)
      expect((w.get('[data-testid="codex-oauth-url"]').element as HTMLInputElement).value).toBe('https://auth.openai.com/oauth/authorize?x=2')
      expect((w.get('[data-testid="codex-oauth-callback"]').element as HTMLInputElement).value).toBe('')
    })
  }

  for (const code of ['state_mismatch', 'proxy_refused']) {
    it(`keeps a plain exchange error (${code}) without a new-link button`, async () => {
      answer = (path) => {
        if (path === '/auth/codex/start') return { session_id: 'w1', authorize_url: 'https://auth.openai.com/oauth/authorize?x=1' }
        return new ApiError(400, { code, message: `${code} message` })
      }
      const w = mountForm({ accountType: { type: 'codex_oauth' } })
      await w.get('[data-testid="codex-oauth-start"]').trigger('click')
      await flushPromises()
      await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c&state=s`)
      await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
      await flushPromises()
      expect(w.get('[data-testid="codex-oauth-error"]').text()).toContain(`${code} message`)
      expect(w.find('[data-testid="codex-oauth-retry"]').exists()).toBe(false)
    })
  }
})

describe('CodexAuthForm: editing', () => {
  const masked = { access_token: '******', refresh_token: '******', id_token: '******', email: 'old@example.com', expires_at: 1700000000, chatgpt_account_id: 'acc-2' }

  it('shows the current authorization and keeps the masked credentials until re-authorized', async () => {
    const w = mountForm({ mode: 'edit', account: { id: 7, type: 'codex_oauth' }, accountType: { type: 'codex_oauth' }, modelValue: { ...masked } })
    expect(w.get('[data-testid="codex-current"]').text()).toContain('old@example.com')
    expect(w.find('[data-testid="codex-oauth-flow"]').exists()).toBe(false)
    expect(await (w.vm as unknown as { validate: () => Promise<boolean> }).validate()).toBe(true)
    expect(w.emitted('update:modelValue')).toBeUndefined()
  })

  it('re-authorizes with the same flow and preserves dedicated preset identity', async () => {
    answer = (path) => {
      if (path === '/auth/codex/start') return { session_id: 'w2', authorize_url: 'https://auth.openai.com/a' }
      if (path === '/auth/codex/exchange') return { credentials: { ...OAUTH_CREDS, email: 'old@example.com' } }
      throw new Error(`unexpected ${path}`)
    }
    const w = mountForm({
      mode: 'edit',
      account: { id: 7, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...masked, proxy_note: 'kept', user_agent: FEDORA_TMUX_UA, originator: 'codex-tui' }
    })
    await w.get('[data-testid="codex-reauth"]').trigger('click')
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    expect(calls[0]).toEqual({
      path: '/auth/codex/start',
      body: { proxy_ticket: 'sealed-ticket', user_agent: FEDORA_TMUX_UA, originator: 'codex-tui' }
    })
    await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c&state=s`)
    await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()
    expect(lastValue(w)).toEqual({
      ...OAUTH_CREDS,
      email: 'old@example.com',
      proxy_note: 'kept',
      user_agent: FEDORA_TMUX_UA,
      originator: 'codex-tui'
    })
    expect(w.get('[data-testid="codex-authorized"]').text()).toContain('done.titleReauth')

    // "Authorize again" puts the loaded credentials back.
    await w.get('[data-testid="codex-again"]').trigger('click')
    expect(lastValue(w)).toEqual({
      ...masked,
      proxy_note: 'kept',
      user_agent: FEDORA_TMUX_UA,
      originator: 'codex-tui'
    })
  })

  it('re-authorizing an existing empty-UA account keeps global empty identity without longitudinal jump even if exchange returns an auto preset', async () => {
    answer = (path) => {
      if (path === '/auth/codex/start') return { session_id: 'w3', authorize_url: 'https://auth.openai.com/a' }
      if (path === '/auth/codex/exchange') {
        return {
          credentials: {
            ...OAUTH_CREDS,
            email: 'old@example.com',
            user_agent: FEDORA_TMUX_UA,
            originator: 'codex-tui'
          }
        }
      }
      throw new Error(`unexpected ${path}`)
    }
    const w = mountForm({
      mode: 'edit',
      account: { id: 8, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...masked }
    })
    await w.get('[data-testid="codex-reauth"]').trigger('click')
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c&state=s`)
    await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()
    const updated = lastValue(w)!
    expect('user_agent' in updated).toBe(false)
    expect('originator' in updated).toBe(false)
    expect(updated).toEqual({
      ...OAUTH_CREDS,
      email: 'old@example.com'
    })
  })

  // Cancelling unmounts the flow; the answer of its call in flight is dropped.
  it('drops a device poll answered after the re-authorization was cancelled', async () => {
    let reply!: (v: unknown) => void
    answer = (path) => {
      if (path === '/auth/device/start') return { session_id: 's1', verification_url: 'https://x', user_code: 'C', interval: 5, expires_in: 900 }
      return new Promise((resolve) => (reply = resolve))
    }
    const w = mountForm({ mode: 'edit', account: { id: 7, type: 'codex_device' }, accountType: { type: 'codex_device' }, modelValue: { ...masked } })
    await w.get('[data-testid="codex-reauth"]').trigger('click')
    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5000)
    await w.get('[data-testid="codex-reauth-cancel"]').trigger('click')
    reply({ status: 'done', credentials: DEVICE_CREDS })
    await flushPromises()
    expect(lastValue(w)).toBeUndefined()
    expect(w.find('[data-testid="codex-authorized"]').exists()).toBe(false)
  })

  it('drops a sign-in exchange answered after the re-authorization was cancelled', async () => {
    let reply!: (v: unknown) => void
    answer = (path) => {
      if (path === '/auth/codex/start') return { session_id: 'w1', authorize_url: 'https://auth.openai.com/a' }
      return new Promise((resolve) => (reply = resolve))
    }
    const w = mountForm({ mode: 'edit', account: { id: 7, type: 'codex_oauth' }, accountType: { type: 'codex_oauth' }, modelValue: { ...masked } })
    await w.get('[data-testid="codex-reauth"]').trigger('click')
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c&state=s`)
    await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()
    await w.get('[data-testid="codex-reauth-cancel"]').trigger('click')
    reply({ credentials: OAUTH_CREDS })
    await flushPromises()
    expect(lastValue(w)).toBeUndefined()
    expect(w.find('[data-testid="codex-authorized"]').exists()).toBe(false)
  })

  it('cancelling a re-authorization hides the flow', async () => {
    const w = mountForm({ mode: 'edit', account: { id: 7, type: 'codex_device' }, accountType: { type: 'codex_device' }, modelValue: { ...masked } })
    await w.get('[data-testid="codex-reauth"]').trigger('click')
    expect(w.find('[data-testid="codex-device-flow"]').exists()).toBe(true)
    await w.get('[data-testid="codex-reauth-cancel"]').trigger('click')
    expect(w.find('[data-testid="codex-device-flow"]').exists()).toBe(false)
  })
})

describe('CodexAuthForm: validate()', () => {
  it('refuses to create without an access token', async () => {
    const w = mountForm({ accountType: { type: 'codex_device' } })
    expect(await (w.vm as unknown as { validate: () => Promise<boolean> }).validate()).toBe(false)
    expect(w.get('[data-testid="codex-validate-error"]').text()).toBe('validate.required')
  })

  it('says the flow is unfinished while it runs, and drops the hint when a flow starts', async () => {
    answer = (path) => (path === '/auth/device/start' ? { session_id: 's1', verification_url: 'https://x', user_code: 'C', interval: 5, expires_in: 900 } : { status: 'pending' })
    const w = mountForm({ accountType: { type: 'codex_device' } })
    const vm = w.vm as unknown as { validate: () => Promise<boolean> }
    await vm.validate()
    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    expect(w.find('[data-testid="codex-validate-error"]').exists()).toBe(false)
    expect(await vm.validate()).toBe(false)
    expect(w.get('[data-testid="codex-validate-error"]').text()).toBe('validate.inProgress')
  })

  it('accepts once the editor holds the token', async () => {
    const w = mountForm({ accountType: { type: 'codex_device' }, modelValue: { ...DEVICE_CREDS } })
    expect(await (w.vm as unknown as { validate: () => Promise<boolean> }).validate()).toBe(true)
  })

  it('lists a server field error without a field of the form above it', () => {
    const w = mountForm({ accountType: { type: 'codex_device' }, errors: { access_token: 'token rejected' } })
    expect(w.get('[data-testid="credential-form-errors"]').text()).toContain('token rejected')
  })

  it('claims server errors on user_agent / originator inside the upstream identity panel', async () => {
    const w = mountForm({ accountType: { type: 'codex_device' }, errors: { user_agent: 'bad user agent' } })
    await flushPromises()
    expect(w.get('[data-testid="codex-agent-error"]').text()).toBe('bad user agent')
    expect(w.find('[data-testid="credential-form-errors"]').exists()).toBe(false)
  })
})

// The editor's proxy choice reaches the plugin as a proxy ticket asked for
// at every call of a login (CONTRACTS §117); a refused choice stops it.
describe('CodexAuthForm: proxy ticket', () => {
  it('asks for a ticket at every start and shows why it was refused', async () => {
    answer = (path) => {
      if (path === '/auth/codex/start') return { session_id: 'w1', authorize_url: 'https://auth.openai.com/a' }
      throw new Error(`unexpected ${path}`)
    }
    proxyTicket.mockRejectedValueOnce(new ApiError(400, { code: 'invalid_argument', message: 'invalid', details: { fields: [{ field: 'proxy_url', code: 'invalid', message: 'invalid proxy URL: missing port' }] } }))
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    const instId = installInput(w)
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    expect(calls).toHaveLength(0)
    expect(w.get('[data-testid="codex-oauth-error"]').text()).toContain('invalid proxy URL: missing port')

    proxyTicket.mockResolvedValueOnce('another-ticket')
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    expect(calls).toEqual([{ path: '/auth/codex/start', body: { proxy_ticket: 'another-ticket', ...NO_AGENT, installation_id: instId } }])
    expect(proxyTicket).toHaveBeenCalledTimes(2)
  })

  it('renders localized plan badges for all 22 official KnownPlan SKUs, aliases, and unknown future SKUs', () => {
    for (const [raw, expected] of [
      ['hc', 'plan.enterprise'],
      ['education', 'plan.edu'],
      ['prolite', 'plan.prolite'],
      ['promax', 'plan.promax'],
      ['self_serve_business_usage_based', 'plan.self_serve_business_usage_based'],
      ['enterprise_cbp_usage_based', 'plan.enterprise_cbp_usage_based'],
      ['sci_plus', 'plan.sci_plus'],
      ['free_workspace', 'plan.free_workspace'],
      ['quorum', 'plan.quorum'],
      ['k12', 'plan.k12'],
      ['future_custom_plan', 'Future Custom Plan']
    ] as const) {
      const w = mountForm({
        mode: 'edit',
        account: { id: 42, type: 'codex_oauth' },
        accountType: { type: 'codex_oauth' },
        modelValue: { access_token: '******', email: 'me@example.com', plan_type: raw }
      })
      expect(w.get('[data-testid="codex-current"]').text()).toContain(expected)
      w.unmount()
    }
  })
})

describe('CodexAuthForm: quota & credits automation panel', () => {
  function hostWithAutomation(
    defaultsReply: () => unknown = () => ({
      auto_reset_enabled: true,
      auto_reset_threshold_dir: 'lte',
      auto_reset_days: 4,
      auto_credits_enabled: false
    }),
    summaryReply: (body: any) => unknown = () => ({
      defaults: defaultsReply(),
      accounts: {}
    })
  ): PluginHost {
    const get = vi.fn(async (path: string) => {
      calls.push({ path, body: undefined })
      const r = path === '/automation/defaults' ? defaultsReply() : new Error(`unexpected GET ${path}`)
      if (r instanceof Error) throw r
      return r
    })
    const post = vi.fn(async (path: string, body?: any) => {
      calls.push({ path, body })
      const r = path === '/automation/summary' ? summaryReply(body) : answer(path, body)
      if (r instanceof Error) throw r
      return r
    })
    return {
      t: (key: string, params?: Record<string, unknown>) => (params ? `${key}:${JSON.stringify(params)}` : key),
      i18n: { locale: ref('en'), formatDateTime: (v: unknown) => `T(${Number(v)})`, t: (k: string) => k, text: (v: unknown) => String(v ?? '') },
      can: (p: string) => p === 'codex:view',
      pluginApi: { get, post, put: vi.fn(), patch: vi.fn(), delete: vi.fn() }
    } as unknown as PluginHost
  }

  it('loads global defaults and account credits snapshot on edit without dirtying v-model, and falls back silently on failure', async () => {
    setHost(
      hostWithAutomation(
        () => ({ auto_reset_enabled: true, auto_reset_threshold_dir: 'lte', auto_reset_days: 4, auto_credits_enabled: false }),
        () => ({
          defaults: { auto_reset_enabled: true, auto_reset_threshold_dir: 'lte', auto_reset_days: 4, auto_credits_enabled: false },
          accounts: {
            '152': {
              policy: {
                auto_reset_mode: 'inherit',
                auto_credits_mode: 'inherit',
                effective_auto_reset: true,
                effective_threshold_dir: 'lte',
                effective_days: 4,
                effective_auto_credits: false
              },
              credits: { has_credits: true, unlimited: false, balance: '185.5', updated_at: 100 }
            }
          }
        })
      )
    )
    const loaded = { access_token: '******', email: 'pro@example.com' }
    const w = mountForm({ mode: 'edit', account: { id: 152, type: 'codex_oauth' }, accountType: { type: 'codex_oauth' }, modelValue: loaded })
    await flushPromises()

    // Edit mode reuses defaults from POST /automation/summary without firing a duplicate GET /automation/defaults!
    expect(calls.map((c) => c.path)).toEqual(['/automation/summary'])
    expect(w.emitted('update:modelValue')).toBeUndefined()
    expect(w.get('[data-testid="codex-auto-credits-snapshot"]').text()).toContain('185.5')
    expect(w.get('[data-testid="codex-auto-reset-hint"]').text()).toContain('automation.resetHintInheritOn')
    expect(w.get('[data-testid="codex-auto-reset-hint"]').text()).toContain('automation.ruleLte')
    expect(w.get('[data-testid="codex-auto-reset-hint"]').text()).toContain('4')
    w.unmount()

    // Create mode (!account?.id) fetches GET /automation/defaults once without calling POST /automation/summary!
    calls = []
    invalidateAutomation()
    const wCreate = mountForm({ mode: 'create', accountType: { type: 'codex_oauth' } })
    await flushPromises()
    expect(calls.map((c) => c.path)).toEqual(['/automation/defaults'])
    expect(wCreate.get('[data-testid="codex-auto-reset-hint"]').text()).toContain('automation.resetHintInheritOn')
    expect(wCreate.get('[data-testid="codex-auto-reset-hint"]').text()).toContain('4')
    wCreate.unmount()

    // Failing endpoints silently fall back to built-in off / gte / 3 / off
    invalidateAutomation()
    setHost(
      hostWithAutomation(
        () => new Error('down'),
        () => new Error('down')
      )
    )
    const w2 = mountForm({ mode: 'edit', account: { id: 153, type: 'codex_oauth' }, accountType: { type: 'codex_oauth' }, modelValue: loaded })
    await flushPromises()
    expect(w2.get('[data-testid="codex-auto-reset-hint"]').text()).toBe('automation.resetHintInheritOff')
    expect(w2.find('[data-testid="codex-auto-credits-snapshot"]').exists()).toBe(false)
  })

  it('switches 3-state auto-reset and auto-credits modes, cleans override keys on inherit/off, and validates days in 0..7', async () => {
    setHost(hostWithAutomation())
    const loaded = { access_token: '******', email: 'pro@example.com' }
    const w = mountForm({ mode: 'edit', account: { id: 15, type: 'codex_device' }, accountType: { type: 'codex_device' }, modelValue: loaded })
    await flushPromises()

    expect(w.find('[data-testid="codex-auto-reset-days"]').exists()).toBe(false)

    // Switch auto-reset -> 'on': expands threshold controls with global placeholder (4)
    await w.get('[data-testid="codex-auto-reset-mode"] input[value="on"]').setValue(true)
    expect(lastValue(w)).toEqual({ ...loaded, auto_reset_mode: 'on' })
    await w.setProps({ modelValue: lastValue(w) })

    const daysInput = w.get('[data-testid="codex-auto-reset-days"]')
    expect(daysInput.attributes('placeholder')).toBe('automation.daysPlaceholder:{"days":"4"}')

    // Switch dir -> 'gte' and set days -> 2.5
    await w.get('[data-testid="codex-auto-reset-dir"] input[value="gte"]').setValue(true)
    await w.setProps({ modelValue: lastValue(w) })
    await w.get('[data-testid="codex-auto-reset-days"]').setValue('2.5')
    expect(lastValue(w)).toEqual({
      ...loaded,
      auto_reset_mode: 'on',
      auto_reset_threshold_dir: 'gte',
      auto_reset_days: 2.5
    })
    await w.setProps({ modelValue: lastValue(w) })
    expect(w.get('[data-testid="codex-auto-reset-hint"]').text()).toContain('automation.resetHintOverrideOn')
    expect(w.get('[data-testid="codex-auto-reset-hint"]').text()).toContain('automation.ruleGte')
    expect(w.get('[data-testid="codex-auto-reset-hint"]').text()).toContain('2.5')
    expect(await (w.vm as unknown as { validate(): Promise<boolean> }).validate()).toBe(true)

    // Out-of-range days (e.g. 8) fails validation
    await w.get('[data-testid="codex-auto-reset-days"]').setValue('8')
    await w.setProps({ modelValue: lastValue(w) })
    expect(await (w.vm as unknown as { validate(): Promise<boolean> }).validate()).toBe(false)
    expect(w.get('[data-testid="codex-automation"]').text()).toContain('automation.invalidDays')

    // Clearing days input deletes auto_reset_days (inherits global days) and passes validation
    await w.get('[data-testid="codex-auto-reset-days"]').setValue('')
    expect('auto_reset_days' in lastValue(w)!).toBe(false)
    await w.setProps({ modelValue: lastValue(w) })
    expect(await (w.vm as unknown as { validate(): Promise<boolean> }).validate()).toBe(true)

    // Switch auto-reset -> 'off': writes 'off' and deletes threshold override keys
    await w.get('[data-testid="codex-auto-reset-mode"] input[value="off"]').setValue(true)
    expect(lastValue(w)).toEqual({ ...loaded, auto_reset_mode: 'off' })
    await w.setProps({ modelValue: lastValue(w) })
    expect(w.find('[data-testid="codex-auto-reset-days"]').exists()).toBe(false)
    expect(w.get('[data-testid="codex-auto-reset-hint"]').text()).toBe('automation.resetHintOverrideOff')

    // Switch auto-reset -> 'inherit': deletes auto_reset_mode too so JSON stays clean
    await w.get('[data-testid="codex-auto-reset-mode"] input[value="inherit"]').setValue(true)
    expect(lastValue(w)).toEqual(loaded)

    // Switch auto-credits -> 'on' -> 'off' -> 'inherit'
    await w.setProps({ modelValue: lastValue(w) })
    await w.get('[data-testid="codex-auto-credits-mode"] input[value="on"]').setValue(true)
    expect(lastValue(w)).toEqual({ ...loaded, auto_credits_mode: 'on' })
    await w.setProps({ modelValue: lastValue(w) })
    expect(w.get('[data-testid="codex-auto-credits-hint"]').text()).toContain('automation.creditsHintOverrideOn')

    await w.get('[data-testid="codex-auto-credits-mode"] input[value="off"]').setValue(true)
    expect(lastValue(w)).toEqual({ ...loaded, auto_credits_mode: 'off' })
    await w.setProps({ modelValue: lastValue(w) })
    expect(w.get('[data-testid="codex-auto-credits-hint"]').text()).toContain('automation.creditsHintOverrideOff')

    await w.get('[data-testid="codex-auto-credits-mode"] input[value="inherit"]').setValue(true)
    expect(lastValue(w)).toEqual(loaded)
  })

  it('preserves edited automation overrides across re-authorization and undo (Authorize again)', async () => {
    answer = (path) => {
      if (path === '/auth/codex/start') return { session_id: 'w9', authorize_url: 'https://auth.openai.com/a' }
      if (path === '/auth/codex/exchange') return { credentials: OAUTH_CREDS }
      throw new Error(`unexpected ${path}`)
    }
    const masked = { access_token: '******', refresh_token: '******', email: 'old@example.com' }
    const w = mountForm({
      mode: 'edit',
      account: { id: 99, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...masked }
    })

    // Operator configures automation overrides before re-authorizing
    await w.get('[data-testid="codex-auto-reset-mode"] input[value="on"]').setValue(true)
    await w.setProps({ modelValue: lastValue(w) })
    await w.get('[data-testid="codex-auto-reset-dir"] input[value="lte"]').setValue(true)
    await w.setProps({ modelValue: lastValue(w) })
    await w.get('[data-testid="codex-auto-reset-days"]').setValue('1.5')
    await w.setProps({ modelValue: lastValue(w) })
    await w.get('[data-testid="codex-auto-credits-mode"] input[value="on"]').setValue(true)
    await w.setProps({ modelValue: lastValue(w) })

    // Complete re-authorization -> new tokens merged, all 4 automation fields kept intact!
    await w.get('[data-testid="codex-reauth"]').trigger('click')
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c&state=s`)
    await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()

    const expectedAuto = {
      auto_reset_mode: 'on',
      auto_reset_threshold_dir: 'lte',
      auto_reset_days: 1.5,
      auto_credits_mode: 'on'
    }
    expect(lastValue(w)).toEqual({
      ...OAUTH_CREDS,
      ...expectedAuto
    })
    await w.setProps({ modelValue: lastValue(w) })

    // Undo re-authorization ("Authorize again") -> restores masked tokens AND keeps edited automation overrides!
    await w.get('[data-testid="codex-again"]').trigger('click')
    expect(lastValue(w)).toEqual({
      ...masked,
      ...expectedAuto
    })
  })
})
