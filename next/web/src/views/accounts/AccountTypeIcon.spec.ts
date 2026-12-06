import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import type { AccountType } from '@/api/types'
import PlatformIcon from '@/components/platform/PlatformIcon.vue'
import { i18n } from '@/i18n'
import PluginAvatar from '@/views/plugins/parts/PluginAvatar.vue'
import { codex, openai } from './protocols/fixtures'
import AccountTypeIcon from './AccountTypeIcon.vue'

// The platform list falls back to the built-in catalog.
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get: vi.fn().mockRejectedValue(new Error('offline')) } }))

const render = (accountType?: AccountType) => mount(AccountTypeIcon, { props: { accountType }, global: { plugins: [i18n] } })

describe('account type icon', () => {
  it("shows the plugin's own icon, named by the plugin, and nothing else", () => {
    const w = render({ ...codex, plugin_key: 'codex', plugin_name: { en: 'Codex' }, icon: 'assets/openai.svg', asset_base: '/p/codex/' })
    expect(w.findAllComponents(PluginAvatar)).toHaveLength(1)
    expect(w.findAllComponents(PlatformIcon)).toHaveLength(0)
    expect(w.get('[data-testid="account-type-icon"]').attributes('title')).toBe('Codex')
    expect(w.get('img').attributes('src')).toBe('/p/codex/assets/openai.svg')
    expect(w.text()).toBe('')
  })

  it('falls back to the first available platform of the type', () => {
    const at = { ...openai, platforms: [{ id: 'foo', label: { en: 'Foo' }, builtin: false, available: false }, ...openai.platforms, { id: 'anthropic', label: { en: 'Anthropic' }, builtin: true, available: true }] } as AccountType
    const w = render(at)
    expect(w.findAllComponents(PlatformIcon).map(i => i.props('id'))).toEqual(['openai'])
    expect(w.findAllComponents(PluginAvatar)).toHaveLength(0)
  })

  it('shows nothing for a type that is gone or serves no platform now', () => {
    expect(render().html()).toBe('<!--v-if-->')
    expect(render({ ...openai, platforms: [{ id: 'foo', label: { en: 'Foo' }, builtin: false, available: false }] } as AccountType).find('[data-testid="account-type-icon"]').exists()).toBe(false)
  })
})
