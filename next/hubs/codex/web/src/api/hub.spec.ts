import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { apiRequest } from '@/kit'
import {
  DEFAULT_HUB_SETTINGS,
  fetchHubSettings,
  normalizeHubSettings,
  saveHubSettings
} from './hub'
import type { HubSettings } from './types'

vi.mock('@/kit', () => ({
  apiRequest: vi.fn()
}))

const mockedApiRequest = vi.mocked(apiRequest)

describe('hub settings normalization and serialization', () => {
  beforeEach(() => {
    mockedApiRequest.mockReset()
  })

  it('strips read-only configured_*, default_*, and native_websocket keys in normalizeHubSettings', () => {
    const serverResponse = {
      originator: 'Codex CLI',
      default_originator: 'Codex CLI',
      configured_originator: 'Codex CLI',
      user_agent: 'Codex CLI/0.180.0 (Linux; x86_64) xterm',
      default_user_agent: 'Codex CLI/0.180.0 (Linux; x86_64) xterm',
      configured_user_agent: 'Codex CLI/0.180.0 (Linux; x86_64) xterm',
      telemetry_enabled: false,
      native_websocket: false,
      native_websocket_enabled: false,
      ws_max_connections: 16,
      encrypted_rectify_enabled: false,
      auto_reset_enabled: true,
      auto_reset_threshold_dir: 'lte',
      auto_reset_days: 4.5,
      auto_credits_enabled: true,
      require_proxy: true,
      session_pool_size: 48,
      session_ttl_minutes: 720,
      turn_pool_size: 96,
      turn_ttl_minutes: 360,
      unexpected_readonly_flag: 'ignored'
    }

    const normalized = normalizeHubSettings(serverResponse)

    expect(normalized).toEqual({
      originator: 'Codex CLI',
      user_agent: 'Codex CLI/0.180.0 (Linux; x86_64) xterm',
      telemetry_enabled: false,
      native_websocket_enabled: false,
      ws_max_connections: 16,
      encrypted_rectify_enabled: false,
      auto_reset_enabled: true,
      auto_reset_threshold_dir: 'lte',
      auto_reset_days: 4.5,
      auto_credits_enabled: true,
      require_proxy: true,
      session_pool_size: 48,
      session_ttl_minutes: 720,
      turn_pool_size: 96,
      turn_ttl_minutes: 360
    })

    const keys = Object.keys(normalized)
    expect(keys).not.toContain('configured_originator')
    expect(keys).not.toContain('configured_user_agent')
    expect(keys).not.toContain('default_originator')
    expect(keys).not.toContain('default_user_agent')
    expect(keys).not.toContain('native_websocket')
    expect(keys).not.toContain('unexpected_readonly_flag')
  })

  it('omits optional pool settings when absent or non-finite and falls back to native_websocket boolean', () => {
    const normalized = normalizeHubSettings({
      native_websocket: false,
      session_pool_size: Number.NaN,
      turn_pool_size: Number.POSITIVE_INFINITY
    })

    expect(normalized.native_websocket_enabled).toBe(false)
    expect(normalized.originator).toBe(DEFAULT_HUB_SETTINGS.originator)
    expect('session_pool_size' in normalized).toBe(false)
    expect('session_ttl_minutes' in normalized).toBe(false)
    expect('turn_pool_size' in normalized).toBe(false)
    expect('turn_ttl_minutes' in normalized).toBe(false)
  })

  it('sends canonical PUT /api/v1/settings payload without UI/read-only keys and preserves pool sizes across save', async () => {
    const rawGetResponse = {
      originator: 'Codex CLI',
      default_originator: 'Codex CLI',
      configured_originator: 'Codex CLI',
      user_agent: 'Codex CLI/0.180.0 (Linux; x86_64) xterm',
      default_user_agent: 'Codex CLI/0.180.0 (Linux; x86_64) xterm',
      configured_user_agent: 'Codex CLI/0.180.0 (Linux; x86_64) xterm',
      telemetry_enabled: true,
      native_websocket: true,
      native_websocket_enabled: true,
      ws_max_connections: 8,
      encrypted_rectify_enabled: true,
      auto_reset_enabled: false,
      auto_reset_threshold_dir: 'gte',
      auto_reset_days: 3,
      auto_credits_enabled: false,
      require_proxy: true,
      session_pool_size: 32,
      session_ttl_minutes: 600,
      turn_pool_size: 64,
      turn_ttl_minutes: 300
    }

    mockedApiRequest.mockResolvedValueOnce(rawGetResponse)
    const loaded = await fetchHubSettings()

    const edited: HubSettings = {
      ...loaded,
      originator: 'Codex Desktop',
      native_websocket_enabled: false,
      auto_reset_enabled: true,
      auto_reset_days: 4
    }
    // Simulate accidental runtime residue on object reference to verify strict allowlist serialization.
    Object.assign(edited as unknown as Record<string, unknown>, {
      configured_originator: 'stale-orig',
      configured_user_agent: 'stale-ua',
      default_originator: 'stale-default'
    })

    mockedApiRequest.mockResolvedValueOnce({
      ...rawGetResponse,
      originator: 'Codex Desktop',
      configured_originator: 'Codex Desktop',
      native_websocket: false,
      native_websocket_enabled: false,
      auto_reset_enabled: true,
      auto_reset_days: 4
    })

    const saved = await saveHubSettings(edited)

    expect(mockedApiRequest).toHaveBeenNthCalledWith(2, '/api/v1/settings', {
      method: 'PUT',
      body: {
        originator: 'Codex Desktop',
        user_agent: 'Codex CLI/0.180.0 (Linux; x86_64) xterm',
        telemetry_enabled: true,
        native_websocket: false,
        ws_max_connections: 8,
        encrypted_rectify_enabled: true,
        auto_reset_enabled: true,
        auto_reset_threshold_dir: 'gte',
        auto_reset_days: 4,
        auto_credits_enabled: false,
        require_proxy: true,
        session_pool_size: 32,
        session_ttl_minutes: 600,
        turn_pool_size: 64,
        turn_ttl_minutes: 300
      }
    })

    const sentBody = (mockedApiRequest.mock.calls[1]?.[1] as { body: Record<string, unknown> }).body
    expect(sentBody).not.toHaveProperty('native_websocket_enabled')
    expect(sentBody).not.toHaveProperty('configured_originator')
    expect(sentBody).not.toHaveProperty('configured_user_agent')
    expect(sentBody).not.toHaveProperty('default_originator')
    expect(sentBody).not.toHaveProperty('default_user_agent')

    expect(saved.originator).toBe('Codex Desktop')
    expect(saved.native_websocket_enabled).toBe(false)
    expect(saved.session_pool_size).toBe(32)
    expect(saved.turn_pool_size).toBe(64)
    expect(saved).not.toHaveProperty('configured_originator')
  })

  it('covers exactly the fields of the server SettingsRules', async () => {
    const goSource = readFileSync(resolve(process.cwd(), '../internal/engine/persona/settings.go'), 'utf8')
    const rules = /var SettingsRules = fieldcheck\.Fields\{\n([\s\S]*?)\n\}/.exec(goSource)?.[1] ?? ''
    const serverFields = [...rules.matchAll(/^\s*"(\w+)":/gm)].map((m) => m[1]).sort()
    expect(serverFields).toHaveLength(15)

    mockedApiRequest.mockResolvedValueOnce({})
    await saveHubSettings({
      ...DEFAULT_HUB_SETTINGS,
      session_pool_size: 0,
      session_ttl_minutes: 600,
      turn_pool_size: 0,
      turn_ttl_minutes: 300
    })
    const sent = (mockedApiRequest.mock.calls[0][1] as { body: Record<string, unknown> }).body
    expect(Object.keys(sent).sort()).toEqual(serverFields)
    expect(sent.session_pool_size).toBe(0)
    expect(sent.turn_pool_size).toBe(0)
  })

  it('sends deliberately cleared identity fields as empty strings', async () => {
    mockedApiRequest.mockResolvedValueOnce({})
    await saveHubSettings({ ...DEFAULT_HUB_SETTINGS, originator: '', user_agent: '' })
    expect(mockedApiRequest.mock.calls[0][1]).toMatchObject({
      body: { originator: '', user_agent: '' }
    })
    expect(normalizeHubSettings({ originator: '', user_agent: '' })).toMatchObject({
      originator: '',
      user_agent: ''
    })
  })

  it.each([
    ['an untouched identity unset', '', ''],
    ['a customized identity', 'codex-tui', 'codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color'],
    ['a partly customized identity', '', 'custom-agent/1.0']
  ])('keeps %s across load and save', async (_name, originator, userAgent) => {
    mockedApiRequest.mockResolvedValue({
      originator: originator || 'Codex Desktop',
      default_originator: originator || 'Codex Desktop',
      configured_originator: originator,
      user_agent: userAgent || 'Codex Desktop/0.180.0 (default)',
      default_user_agent: userAgent || 'Codex Desktop/0.180.0 (default)',
      configured_user_agent: userAgent,
      telemetry_enabled: true
    })
    const loaded = await fetchHubSettings()
    expect(loaded.fallback_originator).toBe(originator ? undefined : 'Codex Desktop')
    expect(loaded.fallback_user_agent).toBe(userAgent ? undefined : 'Codex Desktop/0.180.0 (default)')

    const saved = await saveHubSettings(loaded)
    const { body } = mockedApiRequest.mock.calls[1][1] as { body: Record<string, unknown> }
    expect(body).toMatchObject({ originator, user_agent: userAgent })
    expect(Object.keys(body).filter((key) => /^(fallback|configured|default)_/.test(key))).toEqual([])
    expect(saved).toEqual(loaded)
  })
})
