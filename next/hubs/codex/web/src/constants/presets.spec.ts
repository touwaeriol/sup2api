import { describe, expect, it } from 'vitest'
import { DEFAULT_HUB_SETTINGS } from '@/api/hub'
import {
  CODEX_OFFICIAL_VERSION,
  OFFICIAL_CLIENT_PRESETS,
  detectClientPreset,
  findOfficialPreset,
  summarizeClientIdentity
} from '@/utils/presets'

describe('constants/presets (Codex 0.180.0 official client identities)', () => {
  it('pins CODEX_OFFICIAL_VERSION to 0.180.0 and leaves the default hub identity unset', () => {
    expect(CODEX_OFFICIAL_VERSION).toBe('0.180.0')
    expect(DEFAULT_HUB_SETTINGS.originator).toBe('')
    expect(DEFAULT_HUB_SETTINGS.user_agent).toBe('')
  })

  it('defines all five 0.180.0 Desktop and CLI presets with linux-cli first as the default', () => {
    expect(OFFICIAL_CLIENT_PRESETS.map((p) => p.key)).toEqual([
      'linux-cli',
      'macos-desktop',
      'macos-cli',
      'windows-desktop',
      'windows-cli'
    ])

    for (const preset of OFFICIAL_CLIENT_PRESETS) {
      expect(preset.userAgent).toContain('0.180.0')
      if (preset.key.endsWith('-desktop')) {
        expect(preset.originator).toBe('Codex Desktop')
        expect(preset.userAgent.startsWith('Codex Desktop/0.180.0 ')).toBe(true)
      } else {
        expect(preset.originator).toBe('codex-tui')
        expect(preset.userAgent.startsWith('codex-tui/0.180.0 ')).toBe(true)
      }
    }
  })

  it('detects inherit, exact official presets, and custom overrides accurately', () => {
    expect(detectClientPreset('', '')).toBe('inherit')

    const winDesktop = findOfficialPreset('windows-desktop')!
    expect(detectClientPreset(winDesktop.originator, winDesktop.userAgent)).toBe('windows-desktop')

    const winCli = findOfficialPreset('windows-cli')!
    expect(detectClientPreset(winCli.originator, winCli.userAgent)).toBe('windows-cli')

    const linuxCli = findOfficialPreset('linux-cli')!
    expect(detectClientPreset(linuxCli.originator, linuxCli.userAgent)).toBe('linux-cli')

    expect(detectClientPreset('codex-tui', 'codex-tui/0.179.0 (Linux; x86_64)')).toBe('custom')
  })

  it('summarizes global inherit, matched official presets, and custom user-agent identities', () => {
    expect(summarizeClientIdentity('', '')).toEqual({
      badge: '跟随全局',
      detail: '使用全局默认客户端身份',
      isGlobal: true
    })

    const macCli = findOfficialPreset('macos-cli')!
    expect(summarizeClientIdentity(macCli.originator, macCli.userAgent)).toEqual({
      badge: 'MacOS · CLI',
      detail: macCli.userAgent,
      isGlobal: false
    })

    const custom = summarizeClientIdentity(
      'codex_vscode',
      'codex_vscode/0.180.0 (Windows 10.0.26100; x86_64) VSCode/1.99.0'
    )
    expect(custom.isGlobal).toBe(false)
    expect(custom.badge).toBe('codex_vscode (Windows 10.0.26100 · x86_64)')
  })
})
