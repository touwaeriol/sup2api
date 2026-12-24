import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import { SECRET_MASK } from '@sub2api/ui'
import { cleanup, control, fakeHost, fillControls, keyAndUrlCases, messagesT, mountAccountForm } from '@sub2api/ui/testing'
import { forms } from './forms'
import messages from './messages'

const { Sub2APIKeyForm } = forms(messagesT(messages))
const LABELS = { api_key: 'API key', base_url: messages.en.baseUrl.label }

beforeEach(() => fakeHost())
afterEach(cleanup)

describe('Sub2APIKeyForm', () => {
  const accountType = { plugin_key: 'sub2api', type: 'apikey' }
  // The shared api_key and base_url cases (keyAndUrlCases).
  for (const c of keyAndUrlCases('sk-abcdefgh', 'https://site.example.com', true)) {
    it(c.name, async () => {
      const { w, saved, validate } = mountAccountForm(Sub2APIKeyForm, { accountType, stored: c.stored })
      await fillControls(w, LABELS, c.input ?? {})
      expect({ value: saved(), ok: await validate() }).toEqual({ value: c.out, ok: c.ok })
    })
  }

  it('labels, help and placeholders', async () => {
    const { w } = mountAccountForm(Sub2APIKeyForm, { accountType })
    await flushPromises()
    expect(w.findAll('label').map((l) => l.text()).filter(Boolean)).toEqual([`${messages.en.baseUrl.label}*`, 'API key*', 'Support count_tokens'])
    expect(control(w, LABELS.api_key).attributes('placeholder')).toBe('sk-...')
    expect(control(w, LABELS.base_url).attributes('placeholder')).toBe('https://your-sub2api.example.com')
    for (const help of [messages.en.apiKey.help, messages.en.baseUrl.help]) expect(w.text()).toContain(help)
  })

  it('count_tokens: on until turned off, for new and saved accounts, and saved only when toggled', async () => {
    const stored = { api_key: SECRET_MASK, base_url: 'https://site.example.com' }
    for (const options of [{ accountType }, { accountType, stored }]) {
      const { w, saved } = mountAccountForm(Sub2APIKeyForm, options)
      await flushPromises()
      const before = saved()
      expect(before).not.toHaveProperty('count_tokens')
      expect(w.get('[role="switch"]').attributes('aria-checked')).toBe('true')
      await w.get('[role="switch"]').trigger('click')
      expect(saved()).toEqual({ ...before, count_tokens: false })
      expect(w.get('[role="switch"]').attributes('aria-checked')).toBe('false')
    }
  })

  it('shows a server error at its field', async () => {
    const { w } = mountAccountForm(Sub2APIKeyForm, { accountType, errors: { api_key: 'invalid key' } })
    await flushPromises()
    expect(w.text()).toContain('invalid key')
  })
})
