import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ref } from 'vue'
import { ApiError, type PluginHost, type RequestOptions } from '@sub2api/host'
import { PROXY_TICKET_HEADER } from '@subhub/plugin-ui'
import CodexAuthForm from './CodexAuthForm.vue'
import { clearAutomation } from './automation'
import { accountIssues, setHost } from './host'
import { UUID_V4 } from './settings'
import { clearSubscriptions, setSubscription } from './subscription'

type Answer = (path: string, body: any, opts?: RequestOptions) => unknown
let answer: Answer
const locale = ref('en')
let calls: Array<{ path: string; body: any; headers?: Record<string, string> }>
/** What POST /issue/summary answers; it is asked with every bound account and not listed in calls. */
let issues: Record<string, unknown>

function fakeHost(): PluginHost {
  const post = vi.fn(async (path: string, body?: unknown, opts?: RequestOptions) => {
    if (path === '/issue/summary') return { accounts: issues }
    calls.push({ path, body, ...(opts?.headers ? { headers: opts.headers } : {}) })
    const r = answer(path, body, opts)
    if (r instanceof Error) throw r
    return r
  })
  const notUsed = vi.fn(async () => {
    throw new Error('not used')
  })
  return {
    t: (key: string) => key,
    i18n: {
      locale,
      formatDateTime: (v: unknown) => `T(${Number(v)})`,
      t: (k: string) => k,
      text: (v: unknown) => String(v ?? '')
    },
    can: () => true,
    pluginApi: { get: notUsed, post, put: notUsed, patch: notUsed, delete: notUsed }
  } as unknown as PluginHost
}

const DEVICE_CREDS = {
  account_api_key: 'cxh_ak_device_1',
  remote_account_id: 11,
  email: 'me@example.com',
  chatgpt_account_id: 'acc-1',
  plan_type: 'plus',
  subscription_active_until: '2027-01-15T00:00:00Z'
}
const OAUTH_CREDS = {
  account_api_key: 'cxh_ak_oauth_2',
  remote_account_id: 22,
  email: 'me@example.com',
  chatgpt_account_id: 'acc-2',
  plan_type: 'pro',
  subscription_active_until: '2027-02-01T00:00:00Z'
}
const KEY_CREDS = {
  account_api_key: 'cxh_ak_bound_3',
  remote_account_id: 33,
  email: 'bound@example.com',
  chatgpt_account_id: 'acc-3',
  plan_type: 'team',
  subscription_active_until: '2027-03-01T00:00:00Z'
}
const CALLBACK = 'http://127.0.0.1:1455/auth/callback'
const LINUX_CLI_UA = 'codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)'
const DEBIAN_CLI_UA = 'codex-tui/0.180.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.180.0)'
const MAC_DESKTOP_UA = 'Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)'

let proxyTicket: ReturnType<typeof vi.fn<() => Promise<string>>>
let wrapper: VueWrapper | null = null

function mountForm(props: { accountType: { type: string } } & Record<string, unknown>) {
  wrapper = mount(CodexAuthForm, {
    props: {
      modelValue: {},
      mode: 'create',
      proxyTicket,
      ...props,
      accountType: { plugin_key: 'codex', ...props.accountType }
    },
    attachTo: document.body
  })
  return wrapper
}

const lastValue = (w: VueWrapper) =>
  (w.emitted('update:modelValue') as unknown[][] | undefined)?.at(-1)?.[0] as Record<string, unknown> | undefined
const installInput = (w: VueWrapper) =>
  (w.get('[data-testid="codex-installation-id"]').element as HTMLInputElement).value
const pickAgentMode = (w: VueWrapper, mode: 'global' | 'dedicated') =>
  w.get(`[data-testid="codex-agent-mode"] input[value="${mode}"]`).setValue(true)
const pickAuthMethod = (w: VueWrapper, method: 'hub' | 'key') =>
  w.get(`[data-testid="codex-auth-method"] input[value="${method}"]`).setValue(true)

beforeEach(() => {
  vi.useFakeTimers()
  locale.value = 'en'
  proxyTicket = vi.fn(async () => 'sealed-ticket')
  calls = []
  issues = {}
  answer = () => {
    throw new Error('unexpected call')
  }
  setHost(fakeHost())
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  clearAutomation()
  clearSubscriptions()
  accountIssues.clear()
  setHost(null)
  vi.useRealTimers()
})

describe('CodexAuthForm: flows, outer proxyTicket forwarding & create initialization', () => {
  it('shows device/oauth flow by default, removes inner hubProxyUrl & shadowProxyNote, and pre-populates installation_id on v-model', async () => {
    const w = mountForm({ accountType: { type: 'codex_device' } })
    expect(w.find('[data-testid="codex-device-flow"]').exists()).toBe(true)
    expect(w.find('[data-testid="codex-hub-proxy-url"]').exists()).toBe(false)
    expect(w.find('[data-testid="codex-proxy-note"]').exists()).toBe(false)
    expect(w.get('[data-testid="codex-device-guide-link"]').attributes('href')).toBe('https://chatgpt.com/settings/security')

    const inst = installInput(w)
    expect(UUID_V4.test(inst)).toBe(true)
    expect(lastValue(w)).toEqual({ installation_id: inst })

    await pickAuthMethod(w, 'key')
    expect(w.find('[data-testid="codex-key-flow"]').exists()).toBe(true)
    expect(w.find('[data-testid="codex-device-flow"]').exists()).toBe(false)
  })

  it('forwards outer proxyTicket via X-Sub2API-Proxy-Ticket header on OAuth start & exchange and omits header when ticket is empty', async () => {
    answer = (path) => {
      if (path === '/auth/codex/start') return { session_id: 'w1', authorize_url: 'https://auth.openai.com/a' }
      if (path === '/auth/codex/exchange') return { credentials: OAUTH_CREDS }
      throw new Error(`unexpected ${path}`)
    }
    proxyTicket.mockResolvedValueOnce('ticket-start-1').mockResolvedValueOnce('')
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    const inst = installInput(w)

    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    expect(calls[0]).toEqual({
      path: '/auth/codex/start',
      body: { installation_id: inst, clear_client_identity: true },
      headers: { [PROXY_TICKET_HEADER]: 'ticket-start-1' }
    })

    await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c&state=s`)
    await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()
    expect(calls[1]).toEqual({
      path: '/auth/codex/exchange',
      body: {
        session_id: 'w1',
        callback_url: `${CALLBACK}?code=c&state=s`,
        installation_id: inst,
        clear_client_identity: true
      }
    })
    expect(lastValue(w)).toEqual({ ...OAUTH_CREDS, installation_id: inst })
  })

  it('forwards outer proxyTicket via X-Sub2API-Proxy-Ticket on Device Code start & poll and keeps polling if proxyTicket rejects mid-poll', async () => {
    const polls: unknown[] = [{ status: 'pending' }, { status: 'done', credentials: DEVICE_CREDS }]
    answer = (path) => {
      if (path === '/auth/device/start') {
        return {
          session_id: 's1',
          verification_url: 'https://auth.openai.com/codex/device',
          user_code: 'ABCD-1234',
          interval: 5,
          expires_in: 900
        }
      }
      if (path === '/auth/device/poll') return polls.shift()
      throw new Error(`unexpected ${path}`)
    }
    proxyTicket
      .mockResolvedValueOnce('dev-ticket-1')
      .mockRejectedValueOnce(new Error('invalid residential proxy'))
      .mockResolvedValueOnce('dev-ticket-2')
      .mockResolvedValueOnce('dev-ticket-3')

    const w = mountForm({ accountType: { type: 'codex_device' } })
    const inst = installInput(w)
    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    expect(calls[0]).toEqual({
      path: '/auth/device/start',
      body: { installation_id: inst, clear_client_identity: true },
      headers: { [PROXY_TICKET_HEADER]: 'dev-ticket-1' }
    })

    // First poll: proxyTicket rejects -> shows notice without calling /auth/device/poll, schedules next poll
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(w.get('[data-testid="codex-device-notice"]').text()).toContain('invalid residential proxy')
    expect(calls).toHaveLength(1)

    // Second poll: proxyTicket fixed -> pending
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(calls[1]).toEqual({
      path: '/auth/device/poll',
      body: { session_id: 's1', installation_id: inst, clear_client_identity: true },
      headers: { [PROXY_TICKET_HEADER]: 'dev-ticket-2' }
    })

    // Third poll -> done
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(calls[2]?.headers).toEqual({ [PROXY_TICKET_HEADER]: 'dev-ticket-3' })
    expect(lastValue(w)).toEqual({ ...DEVICE_CREDS, installation_id: inst })
  })
})

describe('CodexAuthForm: orphan Hub account prevention on again() in create mode', () => {
  it('reuses remote_account_id and account_api_key from pendingCreatedTarget when clicking again() and re-authorizing in create mode', async () => {
    const secondCreds = {
      ...OAUTH_CREDS,
      account_api_key: 'cxh_ak_oauth_2_updated',
      email: 'updated@example.com'
    }
    let attempt = 0
    answer = (path) => {
      if (path === '/auth/codex/start') return { session_id: `w-${++attempt}`, authorize_url: 'https://auth.openai.com/a' }
      if (path === '/auth/codex/exchange') return { credentials: attempt === 1 ? OAUTH_CREDS : secondCreds }
      throw new Error(`unexpected ${path}`)
    }
    proxyTicket.mockResolvedValue('')

    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    const inst = installInput(w)

    // First authorization in create mode: no account_id / account_api_key yet
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    expect(calls[0].body).toEqual({ installation_id: inst, clear_client_identity: true })

    await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c1&state=s`)
    await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()
    expect(w.get('[data-testid="codex-authorized"]').text()).toContain('done.title')

    // Operator clicks again() ("重新选择或授权") and runs OAuth again in the same create modal
    await w.get('[data-testid="codex-again"]').trigger('click')
    expect(lastValue(w)).toEqual({ installation_id: inst })

    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    expect(calls[2]).toEqual({
      path: '/auth/codex/start',
      body: {
        installation_id: inst,
        remote_account_id: 22,
        account_api_key: 'cxh_ak_oauth_2'
      }
    })

    await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c2&state=s`)
    await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()
    expect(calls[3]).toEqual({
      path: '/auth/codex/exchange',
      body: {
        session_id: 'w-2',
        callback_url: `${CALLBACK}?code=c2&state=s`,
        installation_id: inst,
        remote_account_id: 22,
        account_api_key: 'cxh_ak_oauth_2'
      }
    })
    expect(lastValue(w)).toEqual({ ...secondCreds, installation_id: inst })
  })
  it('clears the client identity Codex Hub stored only when the operator picked the default one', async () => {
    answer = (path) => {
      if (path === '/account/remote') return { reachable: false, warning: 'down' }
      if (path === '/auth/codex/start') return { session_id: 'w', authorize_url: 'https://auth.openai.com/a' }
      if (path === '/auth/codex/exchange') return { credentials: { ...OAUTH_CREDS, user_agent: LINUX_CLI_UA, originator: 'codex-tui' } }
      throw new Error(`unexpected ${path}`)
    }
    proxyTicket.mockResolvedValue('')
    const start = async (w: VueWrapper) => {
      await w.get('[data-testid="codex-oauth-start"]').trigger('click')
      await flushPromises()
      return calls.at(-1)?.body.clear_client_identity
    }
    const finish = async (w: VueWrapper) => {
      await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c&state=s`)
      await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
      await flushPromises()
      const sent = calls.at(-1)?.body.clear_client_identity
      await w.get('[data-testid="codex-again"]').trigger('click')
      return sent
    }

    // A new account: the choice made before its first login does not count for the next one.
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    await pickAgentMode(w, 'dedicated')
    await pickAgentMode(w, 'global')
    expect(await start(w)).toBe(true)
    expect(await finish(w)).toBe(true)
    expect(await start(w)).toBeUndefined()
    expect(await finish(w)).toBeUndefined()
    await w.get('[data-testid="codex-installation-id-regenerate"]').trigger('click')
    expect(await start(w)).toBeUndefined()
    await finish(w)
    await pickAgentMode(w, 'dedicated')
    await pickAgentMode(w, 'global')
    expect(await start(w)).toBe(true)
    w.unmount()

    // A saved account whose identity could not be read.
    const edit = mountForm({ mode: 'edit', account: { id: 7, type: 'codex_oauth' }, accountType: { type: 'codex_oauth' }, modelValue: { account_api_key: '******' } })
    await flushPromises()
    await edit.get('[data-testid="codex-reauth"]').trigger('click')
    expect(await start(edit)).toBeUndefined()
    await finish(edit)
    await pickAgentMode(edit, 'dedicated')
    await pickAgentMode(edit, 'global')
    expect(await start(edit)).toBe(true)
  })

  it('prunes untouched client identity on first-time create save so codex-hub newly assigned Linux · CLI persona is not overwritten or cleared', async () => {
    answer = (path) => {
      if (path === '/auth/codex/start') return { session_id: 'w-new', authorize_url: 'https://auth.openai.com/a' }
      if (path === '/auth/codex/exchange') {
        return {
          credentials: {
            ...OAUTH_CREDS,
            user_agent: LINUX_CLI_UA,
            originator: 'codex-tui',
            pin_user_agent_version: false
          }
        }
      }
      throw new Error(`unexpected ${path}`)
    }
    proxyTicket.mockResolvedValue('')

    // 1. Default "Follow Global" (even after toggling dedicated -> global before login):
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    const inst = installInput(w)
    await pickAgentMode(w, 'dedicated')
    await pickAgentMode(w, 'global')

    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c&state=s`)
    await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()

    // Stays in global mode without adopting Hub's Linux CLI UA as dedicated override or leaving empty user_agent: ''
    expect(w.find('[data-testid="codex-agent-global-hint"]').exists()).toBe(true)
    expect(lastValue(w)).toEqual({ ...OAUTH_CREDS, installation_id: inst })

    // On validate() (save), untouched CLIENT_FIELDS are pruned so zero redundant/clearing PATCHes are triggered
    await w.setProps({ modelValue: lastValue(w) })
    expect(await (w.vm as unknown as { validate: () => Promise<boolean> }).validate()).toBe(true)
    expect(lastValue(w)).toEqual({ ...OAUTH_CREDS })
    // Installation ID remains visible in the UI if the outer modal stays open
    expect(installInput(w)).toBe(inst)

    // 2. If the operator customizes identity AFTER OAuth before saving, explicit CLIENT_FIELDS are preserved!
    await pickAgentMode(w, 'dedicated')
    await w.get('[data-testid="codex-ua-preset"]').setValue('3')
    await w.setProps({ modelValue: lastValue(w) })
    expect(await (w.vm as unknown as { validate: () => Promise<boolean> }).validate()).toBe(true)
    expect(lastValue(w)).toEqual({
      ...OAUTH_CREDS,
      installation_id: inst,
      user_agent: MAC_DESKTOP_UA,
      originator: 'Codex Desktop'
    })
  })
})

describe('CodexAuthForm: editing shadow accounts, live subscriptionOf merge & always-visible Upstream Identity', () => {
  const masked = {
    account_api_key: '******',
    remote_account_id: 77,
    email: 'old@example.com',
    chatgpt_account_id: 'acc-2',
    plan_type: 'plus',
    subscription_active_until: '2027-01-20T00:00:00Z'
  }

  it('shows 当前授权, managedAutoRefresh fallback or formatted token expiry, and merges live subscriptionOf(id) including downgrade to free', async () => {
    const w = mountForm({
      mode: 'edit',
      account: { id: 7, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...masked }
    })
    expect(w.emitted('update:modelValue')).toBeUndefined()
    expect(w.get('[data-testid="codex-current"]').text()).toContain('current.title')
    expect(w.get('[data-testid="codex-current"]').text()).toContain('old@example.com')
    expect(w.get('[data-testid="codex-current"]').text()).toContain('#77')
    expect(w.get('[data-testid="codex-current"]').text()).toContain('acc-2')
    expect(w.get('[data-testid="codex-current"]').text()).toContain('plan.plus')
    // When expires_at is absent on a shadow account, displays current.managedAutoRefresh instead of "—"
    expect(w.get('[data-testid="codex-current-expires"]').text()).toBe('current.managedAutoRefresh')

    // Live subscription cache update with upgraded plan, new active_until, and token expires_at
    setSubscription(7, {
      plan: 'pro',
      active_until: '2027-05-01T00:00:00Z',
      verified_at: 1800000100,
      expires_at: 1800086400
    })
    await w.vm.$nextTick()
    expect(w.get('[data-testid="codex-current"]').text()).toContain('plan.pro')
    expect(w.get('[data-testid="codex-current-expires"]').text()).toBe(`T(${1800086400 * 1000})`)

    // Downgrade to free in live cache with cleared/omitted active_until clears stale future date
    setSubscription(7, { plan: 'free', verified_at: 1800000500 })
    await w.vm.$nextTick()
    expect(w.get('[data-testid="codex-current"]').text()).toContain('plan.free')
  })

  it('tolerates legacy hub_api_key credentials in edit mode and normalizes into account_api_key', async () => {
    const w = mountForm({
      mode: 'edit',
      account: { id: 8, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { hub_api_key: '******', email: 'legacy@example.com', plan_type: 'pro' }
    })
    expect(w.find('[data-testid="codex-current"]').exists()).toBe(true)
    expect(lastValue(w)).toEqual({ account_api_key: '******', email: 'legacy@example.com', plan_type: 'pro' })
    expect(await (w.vm as unknown as { validate: () => Promise<boolean> }).validate()).toBe(true)
  })

  it('renders Upstream Identity & Automation panels directly editable in edit mode WITHOUT opening Re-authorize (including allow-pin & Installation ID regenerate)', async () => {
    const legacyUA = 'codex-tui/0.179.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
    const w = mountForm({
      mode: 'edit',
      account: { id: 9, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: {
        ...masked,
        user_agent: legacyUA,
        originator: 'codex-tui'
      }
    })

    // Re-auth flow is closed, yet both codex-agent and codex-automation are visible and interactive!
    expect(w.find('[data-testid="codex-oauth-flow"]').exists()).toBe(false)
    expect(w.find('[data-testid="codex-agent"]').exists()).toBe(true)
    expect(w.find('[data-testid="codex-automation"]').exists()).toBe(true)
    expect(w.get('[data-testid="codex-ua-preview-ua"]').text()).toBe(DEBIAN_CLI_UA)
    expect(w.get('[data-testid="codex-ua-preview-meta"]').text()).toBe('agent.uaPreviewLegacyVersion')

    // Pin legacy version via allow-pin policy dropdown ([2] = pinned)
    await w.get('[data-testid="codex-ua-policy"]').setValue('2')
    expect(lastValue(w)).toMatchObject({
      ...masked,
      user_agent: legacyUA,
      originator: 'codex-tui',
      pin_user_agent_version: true
    })
    expect(w.get('[data-testid="codex-ua-preview-ua"]').text()).toBe(legacyUA)
    expect(w.get('[data-testid="codex-ua-preview-meta"]').text()).toBe('agent.uaPreviewPinned')

    // Regenerate Installation ID without opening re-auth
    await w.get('[data-testid="codex-installation-id-regenerate"]').trigger('click')
    const newInst = installInput(w)
    expect(UUID_V4.test(newInst)).toBe(true)
    expect(lastValue(w)?.installation_id).toBe(newInst)

    // Switch to MacOS · Desktop preset ([3]) and then back to Global settings
    await w.get('[data-testid="codex-ua-preset"]').setValue('3')
    expect(lastValue(w)?.user_agent).toBe(MAC_DESKTOP_UA)

    await pickAgentMode(w, 'global')
    expect(lastValue(w)).toEqual({
      ...masked,
      user_agent: '',
      originator: '',
      pin_user_agent_version: false,
      installation_id: newInst
    })

    await w.setProps({ modelValue: lastValue(w) })
    expect(await (w.vm as unknown as { validate: () => Promise<boolean> }).validate()).toBe(true)
  })

  it('forwards current v-model user_agent, originator, pin_user_agent_version, installation_id, and account_id on re-authorization', async () => {
    answer = (path) => {
      if (path === '/account/remote') return { reachable: false }
      if (path === '/auth/codex/start') return { session_id: 'w2', authorize_url: 'https://auth.openai.com/a' }
      if (path === '/auth/codex/exchange') return { credentials: { ...OAUTH_CREDS, email: 'old@example.com' } }
      throw new Error(`unexpected ${path}`)
    }
    proxyTicket.mockResolvedValue('reauth-ticket')
    const w = mountForm({
      mode: 'edit',
      account: { id: 7, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...masked, auto_credits_mode: 'on' }
    })
    await flushPromises()

    // Configure dedicated preset + pin version + regenerate installation_id before re-authorizing
    await pickAgentMode(w, 'dedicated')
    await w.get('[data-testid="codex-ua-policy"]').setValue('1') // pinned on current version
    await w.get('[data-testid="codex-installation-id-regenerate"]').trigger('click')
    const inst = installInput(w)

    await w.get('[data-testid="codex-reauth"]').trigger('click')
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    const authCalls = calls.filter((c) => c.path.startsWith('/auth/'))
    expect(authCalls[0]).toEqual({
      path: '/auth/codex/start',
      body: {
        account_id: 7,
        user_agent: LINUX_CLI_UA,
        originator: 'codex-tui',
        pin_user_agent_version: true,
        installation_id: inst
      },
      headers: { [PROXY_TICKET_HEADER]: 'reauth-ticket' }
    })

    await w.get('[data-testid="codex-oauth-callback"]').setValue(`${CALLBACK}?code=c&state=s`)
    await w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()
    expect(w.get('[data-testid="codex-authorized"]').text()).toContain('done.titleReauth')
    expect(lastValue(w)).toEqual({
      ...OAUTH_CREDS,
      email: 'old@example.com',
      user_agent: LINUX_CLI_UA,
      originator: 'codex-tui',
      pin_user_agent_version: true,
      installation_id: inst,
      auto_credits_mode: 'on'
    })

    // Undo re-authorization keeps operator edits to client identity & automation while restoring masked original credentials
    await w.get('[data-testid="codex-again"]').trigger('click')
    expect(lastValue(w)).toEqual({
      ...masked,
      user_agent: LINUX_CLI_UA,
      originator: 'codex-tui',
      pin_user_agent_version: true,
      installation_id: inst,
      auto_credits_mode: 'on'
    })
  })
})

describe('CodexAuthForm: direct account key binding (/auth/key/verify)', () => {
  it('verifies a pasted cxh_ak_... key and writes bound credentials while preserving installation_id', async () => {
    answer = (path, body) => {
      if (path === '/auth/key/verify') {
        expect(body).toEqual({ account_api_key: 'cxh_ak_bound_3' })
        return { credentials: KEY_CREDS }
      }
      throw new Error(`unexpected ${path}`)
    }
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    const inst = installInput(w)

    await pickAuthMethod(w, 'key')
    await w.get('[data-testid="codex-key-input"]').setValue('cxh_ak_bound_3')
    await w.get('[data-testid="codex-key-verify"]').trigger('click')
    await flushPromises()

    expect(lastValue(w)).toEqual({ ...KEY_CREDS, installation_id: inst })
    expect(w.get('[data-testid="codex-authorized"]').text()).toContain('done.detail')
    expect(w.get('[data-testid="codex-authorized-remote-id"]').text()).toContain('#33')
  })

  it('shows server error when key verification fails', async () => {
    answer = () => new ApiError(400, { code: 'invalid_account_key', message: 'Codex Hub rejected this account API key' })
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    await pickAuthMethod(w, 'key')
    await w.get('[data-testid="codex-key-input"]').setValue('cxh_ak_bad')
    await w.get('[data-testid="codex-key-verify"]').trigger('click')
    await flushPromises()

    expect(w.get('[data-testid="codex-key-error"]').text()).toContain('Codex Hub rejected this account API key')
    expect(w.find('[data-testid="codex-authorized"]').exists()).toBe(false)
  })
})

describe('CodexAuthForm: personal-use notice, validation & device lifecycle', () => {
  it('shows personal-use notice above auth panel when creating or re-authorizing', async () => {
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    expect(w.get('[data-testid="codex-notice"]').text()).toContain('notice.title')

    const editW = mountForm({
      accountType: { type: 'codex_device' },
      mode: 'edit',
      account: { id: 7 },
      modelValue: { ...DEVICE_CREDS, account_api_key: '******' }
    })
    expect(editW.find('[data-testid="codex-notice"]').exists()).toBe(false)
    await editW.get('[data-testid="codex-reauth"]').trigger('click')
    expect(editW.find('[data-testid="codex-notice"]').exists()).toBe(true)
  })

  it('blocks starting flow and fails validate() when installation_id is not a valid UUID v4', async () => {
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    await w.get('[data-testid="codex-installation-id"]').setValue('not-a-uuid')
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    expect(calls).toHaveLength(0)
    expect(w.get('[data-testid="codex-agent"]').text()).toContain('agent.invalidUuid')

    const editW = mountForm({
      mode: 'edit',
      account: { id: 7, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...OAUTH_CREDS, account_api_key: '******' }
    })
    await editW.get('[data-testid="codex-installation-id"]').setValue('bad-uuid')
    await editW.setProps({ modelValue: lastValue(editW) })
    expect(await (editW.vm as unknown as { validate: () => Promise<boolean> }).validate()).toBe(false)
    expect(editW.get('[data-testid="codex-agent"]').text()).toContain('agent.invalidUuid')
  })

  it('refuses to create without an account_api_key and validates auto_reset_days range', async () => {
    const w = mountForm({ accountType: { type: 'codex_device' } })
    expect(await (w.vm as unknown as { validate: () => Promise<boolean> }).validate()).toBe(false)
    expect(w.get('[data-testid="codex-validate-error"]').text()).toBe('validate.required')

    const w2 = mountForm({
      accountType: { type: 'codex_device' },
      modelValue: { ...DEVICE_CREDS, auto_reset_mode: 'on', auto_reset_days: 9 }
    })
    const vm2 = w2.vm as unknown as { validate: () => Promise<boolean> }
    expect(await vm2.validate()).toBe(false)
    expect(w2.get('[data-testid="codex-automation"]').text()).toContain('automation.invalidDays')

    await w2.get('[data-testid="codex-auto-reset-days"]').setValue('2.5')
    await w2.setProps({ modelValue: lastValue(w2) })
    expect(await vm2.validate()).toBe(true)
  })

  it('stops device polling when unmounted and handles expired code retry', async () => {
    const polls: unknown[] = [{ status: 'expired' }]
    answer = (path) => {
      if (path === '/auth/device/start') {
        return {
          session_id: 's1',
          verification_url: 'https://auth.openai.com/codex/device',
          user_code: 'ABCD-1234',
          interval: 5,
          expires_in: 900
        }
      }
      if (path === '/auth/device/poll') return polls[0]
      throw new Error(`unexpected ${path}`)
    }
    const w = mountForm({ accountType: { type: 'codex_device' } })
    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(w.find('[data-testid="codex-device-expired"]').exists()).toBe(true)

    polls[0] = { status: 'pending' }
    await w.get('[data-testid="codex-device-retry"]').trigger('click')
    await flushPromises()
    const countBeforeUnmount = calls.length
    w.unmount()
    wrapper = null
    await vi.advanceTimersByTimeAsync(60000)
    expect(calls).toHaveLength(countBeforeUnmount)
  })

  it('renders localized plan badges for official KnownPlan SKUs, aliases, and unknown future SKUs', () => {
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
        modelValue: { account_api_key: '******', email: 'me@example.com', plan_type: raw }
      })
      expect(w.get('[data-testid="codex-current"]').text()).toContain(expected)
      w.unmount()
      wrapper = null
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
    const post = vi.fn(async (path: string, body?: any, opts?: RequestOptions) => {
      calls.push({ path, body, ...(opts?.headers ? { headers: opts.headers } : {}) })
      const r =
        path === '/automation/summary'
          ? summaryReply(body)
          : path === '/account/remote'
            ? { reachable: false }
            : answer(path, body, opts)
      if (r instanceof Error) throw r
      return r
    })
    return {
      t: (key: string, params?: Record<string, unknown>) => (params ? `${key}:${JSON.stringify(params)}` : key),
      i18n: {
        locale: ref('en'),
        formatDateTime: (v: unknown) => `T(${Number(v)})`,
        t: (k: string) => k,
        text: (v: unknown) => String(v ?? '')
      },
      can: (p: string) => p === 'codex:view',
      pluginApi: { get, post, put: vi.fn(), patch: vi.fn(), delete: vi.fn() }
    } as unknown as PluginHost
  }

  it('loads global defaults and account credits snapshot on edit without dirtying v-model', async () => {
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
    const loaded = { account_api_key: '******', email: 'pro@example.com' }
    const w = mountForm({
      mode: 'edit',
      account: { id: 152, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: loaded
    })
    await flushPromises()

    expect(calls.map((c) => c.path)).toEqual(['/account/remote', '/automation/summary', '/issue/summary'])
    expect(w.emitted('update:modelValue')).toBeUndefined()
    expect(w.get('[data-testid="codex-auto-credits-snapshot"]').text()).toContain('185.5')
    expect(w.get('[data-testid="codex-auto-reset-hint"]').text()).toContain('automation.resetHintInheritOn')
  })
})

describe('CodexAuthForm: Remote-SSOT live account read via POST /account/remote & clean untouched v-model', () => {
  const REMOTE_INST = '550e8400-e29b-41d4-a716-446655440000'
  const MINIMAL_DB_CREDS = {
    account_api_key: '******',
    remote_account_id: 24
  }

  function makeRemoteAccount() {
    return {
      remote_account_id: 24,
      email: 'remote-pro@example.com',
      plan_type: 'pro',
      chatgpt_account_id: 'acc-remote-24',
      expires_at: 1800086400,
      subscription_active_until: '2027-08-01T00:00:00Z',
      subscription_verified_at: 1800000200,
      installation_id: REMOTE_INST,
      user_agent: LINUX_CLI_UA,
      originator: 'codex-tui',
      pin_user_agent_version: true,
      auto_reset_mode: 'on' as const,
      auto_reset_threshold_dir: 'lte' as const,
      auto_reset_days: 2.5,
      auto_credits_mode: 'on' as const,
      credits: { has_credits: true, unlimited: false, balance: '240.0', updated_at: 500 }
    }
  }

  it('loads live metadata, identity, automation, and credits from POST /account/remote without emitting update:modelValue when untouched', async () => {
    answer = (path, body) => {
      if (path === '/account/remote') {
        expect(body).toEqual({ account_id: 24 })
        return { reachable: true, account: makeRemoteAccount() }
      }
      throw new Error(`unexpected ${path}`)
    }

    const w = mountForm({
      mode: 'edit',
      account: { id: 24, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...MINIMAL_DB_CREDS }
    })
    await flushPromises()

    // ZERO v-model emissions on open — untouched edit does not trigger remote identity/automation PATCH
    expect(w.emitted('update:modelValue')).toBeUndefined()
    expect(w.find('[data-testid="codex-remote-warning"]').exists()).toBe(false)

    // Current authorization summary displays live remote email, plan, expiry, account ID, and #24
    const curText = w.get('[data-testid="codex-current"]').text()
    expect(curText).toContain('remote-pro@example.com')
    expect(curText).toContain('plan.pro')
    expect(curText).toContain('acc-remote-24')
    expect(curText).toContain('#24')
    expect(w.get('[data-testid="codex-current-expires"]').text()).toBe(`T(${1800086400 * 1000})`)

    // Client identity panel displays live dedicated preset, pinned policy, and remote installation_id
    expect(w.get('[data-testid="codex-ua-preview-ua"]').text()).toBe(LINUX_CLI_UA)
    expect(w.get('[data-testid="codex-ua-preview-meta"]').text()).toBe('agent.uaPreviewPinned')
    expect(installInput(w)).toBe(REMOTE_INST)

    // Automation panel displays live 'on' override, threshold 2.5, and remote Credits badge
    expect((w.get('[data-testid="codex-auto-reset-days"]').element as HTMLInputElement).value).toBe('2.5')
    expect(w.get('[data-testid="codex-auto-credits-snapshot"]').text()).toContain('automation.creditsBalance')
    expect(await (w.vm as unknown as { validate: () => Promise<boolean> }).validate()).toBe(true)
    expect(w.emitted('update:modelValue')).toBeUndefined()
  })

  it('emits explicit automation fields (including auto_reset_mode: "inherit") without polluting identity when only automation is edited', async () => {
    answer = (path) => {
      if (path === '/account/remote') return { reachable: true, account: makeRemoteAccount() }
      throw new Error(`unexpected ${path}`)
    }

    const w = mountForm({
      mode: 'edit',
      account: { id: 24, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...MINIMAL_DB_CREDS }
    })
    await flushPromises()
    expect(w.emitted('update:modelValue')).toBeUndefined()

    // Switch auto_reset_mode from 'on' back to 'inherit' ("全局默认")
    await w.get('[data-testid="codex-auto-reset-mode"] input[value="inherit"]').setValue(true)
    expect(lastValue(w)).toEqual({
      ...MINIMAL_DB_CREDS,
      auto_reset_mode: 'inherit',
      auto_credits_mode: 'on'
    })
    // Identity panel remains untouched and still displays remote dedicated UA & installation_id
    expect(w.get('[data-testid="codex-ua-preview-ua"]').text()).toBe(LINUX_CLI_UA)
    expect(installInput(w)).toBe(REMOTE_INST)

    // Also switch auto_credits_mode from 'on' back to 'inherit'
    await w.get('[data-testid="codex-auto-credits-mode"] input[value="inherit"]').setValue(true)
    expect(lastValue(w)).toEqual({
      ...MINIMAL_DB_CREDS,
      auto_reset_mode: 'inherit',
      auto_credits_mode: 'inherit'
    })
  })

  it('emits explicit identity fields (keeping user_agent: "" on global switch) without polluting automation when only identity is edited', async () => {
    answer = (path) => {
      if (path === '/account/remote') return { reachable: true, account: makeRemoteAccount() }
      throw new Error(`unexpected ${path}`)
    }

    const w = mountForm({
      mode: 'edit',
      account: { id: 24, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...MINIMAL_DB_CREDS }
    })
    await flushPromises()

    // Regenerate installation_id: seeds remote UA/originator/pin alongside new installation_id, zero automation keys
    await w.get('[data-testid="codex-installation-id-regenerate"]').trigger('click')
    const newInst = installInput(w)
    expect(newInst).not.toBe(REMOTE_INST)
    expect(lastValue(w)).toEqual({
      ...MINIMAL_DB_CREDS,
      user_agent: LINUX_CLI_UA,
      originator: 'codex-tui',
      pin_user_agent_version: true,
      installation_id: newInst
    })
    // Automation panel still displays remote 'on' override
    expect((w.get('[data-testid="codex-auto-reset-days"]').element as HTMLInputElement).value).toBe('2.5')

    // Switch identity back to 'global' -> explicit user_agent: '' and originator: '' so R-BE sends clear_client_identity: true
    await pickAgentMode(w, 'global')
    expect(lastValue(w)).toEqual({
      ...MINIMAL_DB_CREDS,
      user_agent: '',
      originator: '',
      pin_user_agent_version: false,
      installation_id: newInst
    })
  })

  it('preserves remote dedicated identity in HubAuthPayload on re-auth when untouched, and shows warning banner when hub is unreachable', async () => {
    answer = (path) => {
      if (path === '/account/remote') return { reachable: true, account: makeRemoteAccount() }
      if (path === '/auth/codex/start') return { session_id: 'w-rem', authorize_url: 'https://auth.openai.com/a' }
      throw new Error(`unexpected ${path}`)
    }
    proxyTicket.mockResolvedValue('')

    const w = mountForm({
      mode: 'edit',
      account: { id: 24, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...MINIMAL_DB_CREDS }
    })
    await flushPromises()

    await w.get('[data-testid="codex-reauth"]').trigger('click')
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()

    expect(calls.at(-1)).toEqual({
      path: '/auth/codex/start',
      body: {
        account_id: 24,
        user_agent: LINUX_CLI_UA,
        originator: 'codex-tui',
        pin_user_agent_version: true,
        installation_id: REMOTE_INST
      }
    })
    w.unmount()

    // Unreachable codex-hub displays codex-remote-warning without crashing or dirtying v-model
    answer = (path) => {
      if (path === '/account/remote') return { reachable: false, warning: 'Codex Hub upstream unreachable' }
      throw new Error(`unexpected ${path}`)
    }
    const wOffline = mountForm({
      mode: 'edit',
      account: { id: 25, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...MINIMAL_DB_CREDS }
    })
    await flushPromises()
    expect(wOffline.emitted('update:modelValue')).toBeUndefined()
    expect(wOffline.get('[data-testid="codex-remote-warning"]').text()).toContain('Codex Hub upstream unreachable')
  })

  it('shows the pending issue of the account until it is authorized again, and only of the account shown', async () => {
    issues = {
      '25': { code: 'account_banned', message: 'banned / 已封禁', appeal_url: 'https://appeal.example.com/a' },
      '26': { code: 'verification_required', message: '', verify_url: 'javascript:alert(1)' }
    }
    answer = (path) => {
      if (path === '/account/remote') return { reachable: false }
      if (path === '/auth/key/verify') return { credentials: KEY_CREDS }
      throw new Error(`unexpected ${path}`)
    }
    const w = mountForm({
      mode: 'edit',
      account: { id: 25, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...MINIMAL_DB_CREDS }
    })
    await flushPromises()
    const alert = () => w.find('[data-testid="codex-issue-alert"]')
    expect(alert().attributes('data-issue')).toBe('account_banned')
    expect(alert().text()).toContain('banned')
    expect(alert().get('a').attributes('href')).toBe('https://appeal.example.com/a')

    await w.setProps({ account: { id: 26, type: 'codex_oauth' } })
    await flushPromises()
    expect(alert().attributes('data-issue')).toBe('verification_required')
    expect(alert().find('a').exists()).toBe(false)

    await w.get('[data-testid="codex-reauth"]').trigger('click')
    await pickAuthMethod(w, 'key')
    await w.get('[data-testid="codex-key-input"]').setValue('cxh_ak_bound_3')
    await w.get('[data-testid="codex-key-verify"]').trigger('click')
    await flushPromises()
    expect(alert().exists()).toBe(false)
    // Nothing is saved yet: the list still shows the issue.
    expect(accountIssues.of(26)?.code).toBe('verification_required')
  })

  it('strips lingering legacy 0.9.3 DB fields on untouched or partial edit save when codex-hub is reachable', async () => {
    answer = (path) => {
      if (path === '/account/remote') return { reachable: true, account: makeRemoteAccount() }
      throw new Error(`unexpected ${path}`)
    }
    const legacy093Model = {
      ...MINIMAL_DB_CREDS,
      email: 'stale093@example.com',
      plan_type: 'plus',
      user_agent: 'codex_cli_rs/0.170.0 (Old)',
      originator: 'codex-old',
      installation_id: '11111111-1111-4111-8111-111111111111',
      auto_reset_mode: 'off',
      auto_credits_mode: 'on'
    }

    // 1. Untouched Tab 1 save (e.g. operator only changed priority on Tab 3):
    // no emit while open, and validate() strips all stale 0.9.3 fields down to thin binding!
    const wUntouched = mountForm({
      mode: 'edit',
      account: { id: 24, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...legacy093Model }
    })
    await flushPromises()
    expect(wUntouched.emitted('update:modelValue')).toBeUndefined()
    expect(await (wUntouched.vm as unknown as { validate: () => Promise<boolean> }).validate()).toBe(true)
    expect(lastValue(wUntouched)).toEqual({ ...MINIMAL_DB_CREDS })
    wUntouched.unmount()

    // 2. Partial edit (only automation touched): strips stale 0.9.3 identity & metadata fields!
    const wAutoOnly = mountForm({
      mode: 'edit',
      account: { id: 24, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { ...legacy093Model }
    })
    await flushPromises()
    await wAutoOnly.get('[data-testid="codex-auto-credits-mode"] input[value="inherit"]').setValue(true)
    expect(lastValue(wAutoOnly)).toEqual({
      ...MINIMAL_DB_CREDS,
      auto_reset_mode: 'on',
      auto_reset_threshold_dir: 'lte',
      auto_reset_days: 2.5,
      auto_credits_mode: 'inherit'
    })
    wAutoOnly.unmount()
  })
})

describe('CodexAuthForm: errors that stay on screen follow the language', () => {
  const MESSAGE = 'upstream refused / 上游拒绝: status 500'
  const fail = () => new ApiError(502, { code: 'upstream_error', message: MESSAGE })
  async function expectBothLanguages(w: VueWrapper, testid: string) {
    const text = () => w.get(`[data-testid="${testid}"]`).text()
    expect(text()).toContain('upstream refused: status 500')
    expect(text()).not.toContain('上游拒绝')
    locale.value = 'zh'
    await flushPromises()
    expect(text()).toContain('上游拒绝: status 500')
    expect(text()).not.toContain('upstream refused')
  }

  it('browser sign-in', async () => {
    answer = fail
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    await w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    await expectBothLanguages(w, 'codex-oauth-error')
  })

  it('device code: the start, a pending notice and a failed poll', async () => {
    answer = fail
    const w = mountForm({ accountType: { type: 'codex_device' } })
    await w.get('[data-testid="codex-device-start"]').trigger('click')
    await flushPromises()
    await expectBothLanguages(w, 'codex-device-error')

    locale.value = 'en'
    let status = 'pending'
    answer = (path) =>
      path === '/auth/device/start'
        ? { session_id: 'd1', user_code: 'ABCD-1234', verification_url: 'https://auth.openai.com/codex/device', interval: 5, expires_in: 900 }
        : { status, message: MESSAGE }
    await w.get('[data-testid="codex-device-retry"]').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    await expectBothLanguages(w, 'codex-device-notice')

    locale.value = 'en'
    status = 'error'
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    await expectBothLanguages(w, 'codex-device-error')
  })

  it('account key verification', async () => {
    answer = fail
    const w = mountForm({ accountType: { type: 'codex_oauth' } })
    await pickAuthMethod(w, 'key')
    await w.get('[data-testid="codex-key-input"]').setValue('cxh_ak_bad')
    await w.get('[data-testid="codex-key-verify"]').trigger('click')
    await flushPromises()
    await expectBothLanguages(w, 'codex-key-error')
  })

  it.each<[string, Answer]>([
    ['answered unreachable', () => ({ reachable: false, warning: MESSAGE })],
    ['failed', fail]
  ])('remote account settings: %s', async (_name, remote) => {
    answer = remote
    const w = mountForm({
      mode: 'edit',
      account: { id: 26, type: 'codex_oauth' },
      accountType: { type: 'codex_oauth' },
      modelValue: { account_api_key: '******' }
    })
    await flushPromises()
    await expectBothLanguages(w, 'codex-remote-warning')
  })
})
