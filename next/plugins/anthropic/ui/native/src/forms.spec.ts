import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import { SECRET_MASK } from '@sub2api/ui'
import { cleanup, control, fakeHost, fillControls, keyAndUrlCases, messagesT, mountAccountForm } from '@sub2api/ui/testing'
import { forms } from './forms'
import messages from './messages'

const { AnthropicKeyForm } = forms(messagesT(messages))
const LABELS = { api_key: 'API key', base_url: 'Base URL', count_tokens: 'Support count_tokens' }

beforeEach(() => fakeHost())
afterEach(cleanup)

describe('AnthropicKeyForm', () => {
  const accountType = { plugin_key: 'anthropic', type: 'apikey' }
  // The shared api_key and base_url cases (keyAndUrlCases).
  for (const c of keyAndUrlCases('sk-ant-api03-abcdef', 'https://x.example.com/anthropic', false)) {
    it(c.name, async () => {
      const { w, saved, validate } = mountAccountForm(AnthropicKeyForm, { accountType, stored: c.stored })
      await fillControls(w, LABELS, c.input ?? {})
      expect({ value: saved(), ok: await validate() }).toEqual({ value: c.out, ok: c.ok })
    })
  }

  it('labels, help and placeholders', async () => {
    const { w } = mountAccountForm(AnthropicKeyForm, { accountType })
    await flushPromises()
    expect(w.findAll('label').map((l) => l.text()).filter(Boolean)).toEqual(['API key*', 'Base URL', 'Support count_tokens'])
    expect(control(w, LABELS.api_key).attributes('placeholder')).toBe('sk-ant-...')
    expect(control(w, LABELS.base_url).attributes('placeholder')).toBe(messages.en.baseUrl.placeholder)
    for (const help of [messages.en.apiKey.help, messages.en.baseUrl.help, 'Turn off when the upstream does not implement this endpoint.']) expect(w.text()).toContain(help)
    // The official address, offered as a preset.
    expect(w.findAll('datalist option').map((o) => o.attributes('value'))).toEqual(['https://api.anthropic.com'])
  })

  it('count_tokens switch defaults to on for new and legacy accounts and toggles cleanly', async () => {
    const sw = (w: ReturnType<typeof mountAccountForm>['w']) => w.get('[role="switch"]')

    // Create: starts on; turning it off records count_tokens: false, turning it back on records true.
    const created = mountAccountForm(AnthropicKeyForm, { accountType })
    await fillControls(created.w, LABELS, { api_key: 'sk-ant-api03-abcdef' })
    expect(sw(created.w).attributes('aria-checked')).toBe('true')
    expect(created.saved()).toEqual({ api_key: 'sk-ant-api03-abcdef' })
    await sw(created.w).trigger('click')
    expect(sw(created.w).attributes('aria-checked')).toBe('false')
    expect(created.saved()).toEqual({ api_key: 'sk-ant-api03-abcdef', count_tokens: false })
    await sw(created.w).trigger('click')
    expect(sw(created.w).attributes('aria-checked')).toBe('true')
    expect(created.saved()).toEqual({ api_key: 'sk-ant-api03-abcdef', count_tokens: true })

    // Edit legacy account without count_tokens: starts on and stays untouched unless toggled.
    const legacy = mountAccountForm(AnthropicKeyForm, { accountType, stored: { api_key: SECRET_MASK, base_url: 'https://relay.example.com' } })
    await flushPromises()
    expect(sw(legacy.w).attributes('aria-checked')).toBe('true')
    expect(legacy.saved()).toEqual({ api_key: SECRET_MASK, base_url: 'https://relay.example.com' })
    await sw(legacy.w).trigger('click')
    expect(legacy.saved()).toEqual({ api_key: SECRET_MASK, base_url: 'https://relay.example.com', count_tokens: false })

    // Edit account with count_tokens: false: starts off and can be turned back on.
    const disabled = mountAccountForm(AnthropicKeyForm, { accountType, stored: { api_key: SECRET_MASK, count_tokens: false } })
    await flushPromises()
    expect(sw(disabled.w).attributes('aria-checked')).toBe('false')
    await sw(disabled.w).trigger('click')
    expect(sw(disabled.w).attributes('aria-checked')).toBe('true')
    expect(disabled.saved()).toEqual({ api_key: SECRET_MASK, count_tokens: true })
  })

  it('guarded base URL: the official value only, unless the caller holds account:settings:custom', async () => {
    const guardedType = { ...accountType, guarded_settings: [{ field: 'base_url', allowed: ['https://api.anthropic.com'] }] }
    const guarded = mountAccountForm(AnthropicKeyForm, { accountType: guardedType })
    await flushPromises()
    expect(guarded.w.find('select').attributes('disabled')).toBeDefined()
    expect(guarded.w.find('select').text()).toContain('https://api.anthropic.com')
    fakeHost({ granted: ['account:settings:custom'] })
    const free = mountAccountForm(AnthropicKeyForm, { accountType: guardedType })
    await flushPromises()
    expect(free.w.find('input[type="url"]').exists()).toBe(true)
  })

  it('shows a server error at its field', async () => {
    const { w } = mountAccountForm(AnthropicKeyForm, { accountType, errors: { api_key: 'invalid key' } })
    await flushPromises()
    expect(w.text()).toContain('invalid key')
  })
})
