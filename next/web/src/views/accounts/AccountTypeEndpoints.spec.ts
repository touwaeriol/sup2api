import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import type { AccountServedProtocol } from '@/api/types'
import { i18n } from '@/i18n'
import { claude, openai } from './protocols/fixtures'
import AccountTypeEndpoints from './AccountTypeEndpoints.vue'

// The platform list falls back to the built-in catalog.
// Without plugin:read the plugins are not asked for: providers show by id.
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ has: () => false }) }))
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get: vi.fn().mockRejectedValue(new Error('offline')) } }))

const render = (props: Partial<InstanceType<typeof AccountTypeEndpoints>['$props']> = {}) => mount(AccountTypeEndpoints, { props: { endpoints: openai.endpoints, ...props }, global: { plugins: [i18n] } })
type View = ReturnType<typeof render>
const group = (w: View, platform: string) => w.get(`[data-platform="${platform}"]`)
const lines = (w: View, platform: string) => group(w, platform).findAll('li').map(li => li.text())

describe('endpoints of an account type', () => {
  beforeEach(() => {
    i18n.global.locale.value = 'zh'
  })

  it('lists the endpoints by platform, converted ones with their grade', () => {
    const w = render({ compact: true })
    expect(lines(w, 'openai')).toEqual(['POST /openai.chat', 'POST /openai.responses', 'POST /openai.responses_ws', 'POST /openai.embeddings'])
    expect(lines(w, 'anthropic')).toEqual(['POST /anthropic.count_tokens本地估算', 'POST /anthropic.messages一般'])
    // Without the declared platforms nothing is said about how a conversion is turned on.
    expect(w.find('[data-testid="type-endpoints-needs-model"]').exists()).toBe(false)
  })

  it('says a platform the type does not declare is turned on per model on the account (type picker)', () => {
    const w = render({ compact: true, platforms: ['openai'] })
    expect(group(w, 'openai').find('[data-testid="type-endpoints-needs-model"]').exists()).toBe(false)
    expect(group(w, 'anthropic').get('[data-testid="type-endpoints-needs-model"]').text()).toBe('· 默认不提供，需在账号的协议卡里勾选')
    expect(group(w, 'gemini').find('[data-testid="type-endpoints-needs-model"]').exists()).toBe(true)
  })

  it('greys what an account does not open and lists the models a protocol is limited to (account detail)', () => {
    const served: AccountServedProtocol[] = [
      { protocol: 'openai.chat', via: 'native', grade: 'native', models: null },
      { protocol: 'openai.embeddings', via: 'native', grade: 'native', models: ['text-embedding-3-large'] },
      { protocol: 'anthropic.messages', via: 'converted', grade: 'fair', hops: ['anthropic.messages', 'openai.chat'], models: ['a', 'b', 'c', '*'] },
      { protocol: 'anthropic.count_tokens', via: 'converted', grade: 'local', models: ['a', 'b', 'c', '*'] }
    ]
    const w = render({ platforms: ['openai'], served })
    expect(lines(w, 'openai')).toEqual([
      'POST /openai.chatopenai.chat',
      'POST /openai.responsesopenai.responses未开放',
      'POST /openai.responses_wsopenai.responses_ws未开放',
      'POST /openai.embeddingsopenai.embeddings1 个模型：text-embedding-3-large'
    ])
    expect(lines(w, 'anthropic')).toEqual(['POST /anthropic.count_tokensanthropic.count_tokens本地估算4 个模型：a、b、c …', 'POST /anthropic.messagesanthropic.messages一般4 个模型：a、b、c …'])
    expect(group(w, 'anthropic').get('[data-testid="endpoint-models"]').attributes('title')).toBe('a、b、c、其余模型')
    expect(group(w, 'gemini').findAll('[data-closed]')).toHaveLength(2)
    expect(group(w, 'openai').findAll('[data-testid="endpoint-closed"]')).toHaveLength(2)
  })

  it('judges a count_tokens endpoint by its own entry: closed without one though its generation protocol is open', () => {
    const messages: AccountServedProtocol = { protocol: 'anthropic.messages', via: 'native', grade: 'native', models: ['a'] }
    const count: AccountServedProtocol = { protocol: 'anthropic.count_tokens', via: 'native', grade: 'native', models: null }
    const of = (served: AccountServedProtocol[]) => lines(render({ endpoints: claude.endpoints, platforms: ['anthropic'], served }), 'anthropic')
    expect(of([messages, count])).toEqual(['POST /anthropic.messagesanthropic.messages1 个模型：a', 'POST /anthropic.count_tokensanthropic.count_tokens'])
    // The account's count_tokens switch is off (CONTRACTS §176).
    expect(of([messages])).toEqual(['POST /anthropic.messagesanthropic.messages1 个模型：a', 'POST /anthropic.count_tokensanthropic.count_tokens未开放'])
  })

  it('marks a form conversion, which needs nothing opened on the account (CONTRACTS §155)', () => {
    const endpoints = [
      { method: 'POST', path: '/v1beta/models/:model:streamGenerateContent', protocol: 'gemini.generate', platform: 'gemini', native: true, grade: 'native' as const },
      { method: 'POST', path: '/v1beta/models/:model:generateContent', protocol: 'gemini.generate', platform: 'gemini', native: false, grade: 'good' as const, via: ['gemini.generate', 'gemini.generate'], kind: 'form' as const }
    ]
    const w = render({ endpoints, platforms: ['gemini'] })
    const items = group(w, 'gemini').findAll('li')
    expect(items[1].get('[data-testid="conversion-form"]').text()).toBe('形式转换')
    expect(items[1].find('[data-testid="conversion-grade"]').exists()).toBe(false)
    expect(items[0].find('[data-testid="conversion-form"]').exists()).toBe(false)
    expect(w.find('[data-testid="type-endpoints-needs-model"]').exists()).toBe(false)
  })

  it('warns when the type serves no endpoint now', () => {
    expect(render({ endpoints: [] }).text()).toBe('当前没有已启用的端点')
  })

  it('says what opens a converted protocol, which plugin converts it and how many models a rule keeps off it', () => {
    const served: AccountServedProtocol[] = [
      { protocol: 'openai.chat', via: 'native', grade: 'native', models: null, overridden_models: 0, stale: false },
      { protocol: 'anthropic.messages', via: 'converted', grade: 'fair', models: null, source: 'extra', overridden_models: 2, inbound_provider: 'acme-codec', outbound_provider: 'core', stale: false },
      { protocol: 'gemini.generate', via: 'converted', grade: 'fair', models: ['a'], source: 'model_rule', overridden_models: 0, inbound_provider: 'core', outbound_provider: 'core', stale: false }
    ]
    const w = render({ platforms: ['openai'], served })
    expect(lines(w, 'openai')[0]).toBe('POST /openai.chatopenai.chat')
    expect(lines(w, 'anthropic')[1]).toBe('POST /anthropic.messagesanthropic.messages一般账号勾选2 个模型另有限定转换器：入站 acme-codec')
    expect(lines(w, 'gemini').slice(1)).toEqual(['POST /gemini.generategemini.generate一般模型规则1 个模型：a'])
  })
})
