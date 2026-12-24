import { describe, expect, it } from 'vitest'
import { localizedText } from '@sub2api/ui'
import { HEADER_VALUE } from './settings'
import {
  CLI_ORIGINATOR,
  CODEX_CLI_VERSION,
  DEFAULT_CLIENT_PRESET_ID,
  DEFAULT_DESKTOP_TERMINAL,
  findClientPreset,
  LINUX_DISTRO_PREFIXES,
  normalizeOsInfoVersion,
  osInfoVersion,
  UA_CLIENT_PRESETS
} from './presets/catalog'
import {
  extractOSFamily,
  isFirstPartyOriginator,
  isLinuxUserAgent,
  parsePresetUserAgent,
  sanitizeShellToken,
  upgradeFirstPartyUserAgent
} from './presets/parser'
import {
  defaultPresetIdentity,
  formatPresetIdentity,
  pickRandomPresetIdentity,
  switchClientPreset
} from './presets/selector'

describe('uaPresets (linux_only)', () => {
  it('exposes strictly linux-cli in UA_CLIENT_PRESETS and removes MacOS and Windows presets', () => {
    expect(DEFAULT_CLIENT_PRESET_ID).toBe('linux-cli')
    expect(UA_CLIENT_PRESETS.map((p) => p.id)).toEqual(['linux-cli'])
    expect(findClientPreset('linux-desktop')).toBeUndefined()
    expect(findClientPreset('macos-desktop')).toBeUndefined()
    expect(findClientPreset('macos-cli')).toBeUndefined()
    expect(findClientPreset('windows-desktop')).toBeUndefined()
    expect(findClientPreset('windows-cli')).toBeUndefined()

    expect(defaultPresetIdentity()).toEqual({
      originator: 'codex-tui',
      userAgent: 'codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
    })
    expect(defaultPresetIdentity('linux-cli')).toEqual({
      originator: 'codex-tui',
      userAgent: 'codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
    })
  })

  it('round-trips every built-in Linux OS version/arch and terminal identifier cleanly', () => {
    for (const preset of UA_CLIENT_PRESETS) {
      expect(preset.family).toBe('linux')
      expect(preset.kind).toBe('cli')
      expect(preset.originator).toBe(CLI_ORIGINATOR)
      expect(preset.suffixVersion).toBe(CODEX_CLI_VERSION)
      expect(preset.versions.length).toBeGreaterThan(0)
      expect(preset.shells.length).toBeGreaterThan(0)
      expect(preset.shells[0]!.token).not.toBe(DEFAULT_DESKTOP_TERMINAL)
      expect(localizedText(preset.shells[0]!.label, 'zh')).toContain('默认')
      expect(localizedText(preset.shells[0]!.label, 'en')).toContain('Default')

      for (const ver of preset.versions) {
        for (const shell of preset.shells) {
          const identity = formatPresetIdentity(preset.id, ver.id, shell.token)
          expect(HEADER_VALUE.test(identity.userAgent)).toBe(true)
          expect(HEADER_VALUE.test(identity.originator)).toBe(true)
          expect(isLinuxUserAgent(identity.userAgent)).toBe(true)
          expect(identity.originator).toBe(preset.originator)
          expect(identity.userAgent).toBe(
            `${preset.originator}/${CODEX_CLI_VERSION} (${ver.osType} ${osInfoVersion(ver.version)}; ${ver.arch}) ${shell.token} (${preset.originator}; ${preset.suffixVersion})`
          )
          expect(parsePresetUserAgent(identity.userAgent, identity.originator)).toEqual({
            mode: 'preset',
            presetId: 'linux-cli',
            versionId: ver.id,
            shellToken: shell.token
          })
        }
      }
    }

    // Empty custom terminal falls back to Linux CLI default (`xterm-256color`).
    expect(formatPresetIdentity('linux-cli', 'debian-13-x86_64', '   ').userAgent).toBe(
      'codex-tui/0.179.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
    )
  })

  it('reverse-parses historical Linux CLI presets and treats discontinued MacOS/Windows/Desktop UAs as legacy', () => {
    expect(parsePresetUserAgent('')).toEqual({ mode: 'empty' })
    expect(parsePresetUserAgent('   ', '')).toEqual({ mode: 'empty' })
    expect(parsePresetUserAgent('', 'custom-only-originator')).toEqual({ mode: 'legacy' })
    expect(parsePresetUserAgent('my-custom-agent/2.0')).toEqual({ mode: 'legacy' })
    expect(parsePresetUserAgent('codex_cli_rs/0.179.0 (FreeBSD 14.2; x86_64) xterm')).toEqual({ mode: 'legacy' })

    // Discontinued Desktop and MacOS/Windows User-Agents fall back safely to read-only legacy mode.
    expect(
      parsePresetUserAgent(
        'Codex Desktop/0.179.0 (Ubuntu 24.4.0; x86_64) unknown (Codex Desktop; 26.1215.22330)',
        'Codex Desktop'
      )
    ).toEqual({ mode: 'legacy' })
    expect(
      parsePresetUserAgent(
        'Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)',
        'Codex Desktop'
      )
    ).toEqual({ mode: 'legacy' })
    expect(
      parsePresetUserAgent('codex-tui/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.179.0)')
    ).toEqual({ mode: 'legacy' })

    // Historical codex_cli_rs on Linux without suffix
    expect(parsePresetUserAgent('codex_cli_rs/0.173.0 (Arch Linux rolling; x86_64) kitty')).toEqual({
      mode: 'preset',
      presetId: 'linux-cli',
      versionId: 'arch-rolling-x86_64',
      shellToken: 'kitty',
      legacyVersion: '0.173.0'
    })
    expect(parsePresetUserAgent('codex_cli_rs/0.174.0 (Fedora 41.0.0; x86_64) Tabby/1.0.215')).toEqual({
      mode: 'preset',
      presetId: 'linux-cli',
      versionId: 'fedora-41-x86_64',
      shellToken: 'Tabby/1.0.215',
      customShell: true,
      legacyVersion: '0.174.0'
    })

    // Historical and current codex-tui across Linux distros
    for (const ver of ['0.174.0', '0.175.0', '0.177.3']) {
      expect(
        parsePresetUserAgent(`codex-tui/${ver} (Debian 13.0.0; x86_64) xterm-256color (codex-tui; ${ver})`)
      ).toEqual({
        mode: 'preset',
        presetId: 'linux-cli',
        versionId: 'debian-13-x86_64',
        shellToken: 'xterm-256color',
        legacyVersion: ver
      })
    }
    expect(
      parsePresetUserAgent('codex-tui/0.179.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.179.0)')
    ).toEqual({
      mode: 'preset',
      presetId: 'linux-cli',
      versionId: 'debian-13-x86_64',
      shellToken: 'xterm-256color'
    })
  })

  it('preserves Linux OS version and non-default terminal on switchClientPreset', () => {
    const fedoraTmux = formatPresetIdentity('linux-cli', 'fedora-41-x86_64', 'tmux-256color')
    const parsed = parsePresetUserAgent(fedoraTmux.userAgent, fedoraTmux.originator)
    expect(switchClientPreset('linux-cli', parsed)).toEqual(fedoraTmux)
    expect(switchClientPreset('linux-cli', { mode: 'legacy' })).toEqual(defaultPresetIdentity('linux-cli'))
  })

  it('prints OS versions as os_info 3.14.0 does', () => {
    for (const [raw, want] of [
      ['13', '13.0.0'],
      ['24.04', '24.4.0'],
      ['15.7.1', '15.7.1'],
      ['15.4.1', '15.4.1'],
      ['10.0.26100', '10.0.26100'],
      ['1.2.3.4', '1.2.3.4'],
      ['Unknown', 'Unknown'],
      ['', 'Unknown'],
      ['   ', 'Unknown'],
      ['\t\n', 'Unknown'],
      ['+7', '7.0.0']
    ] as const) {
      expect(osInfoVersion(raw)).toBe(want)
      expect(normalizeOsInfoVersion(raw)).toBe(want)
    }
  })

  it('classifies OS families, enforces isLinuxUserAgent, and upgrades unpinned first-party UAs to 0.179.0', () => {
    expect(LINUX_DISTRO_PREFIXES.length).toBeGreaterThanOrEqual(47)
    expect(extractOSFamily('Codex Desktop/0.179.0 (mac_os 15.7.1; arm64) unknown')).toBe('macos')
    expect(isLinuxUserAgent('Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown')).toBe(false)
    expect(isLinuxUserAgent('codex-tui/0.179.0 (Darwin 24.1.0; arm64) zsh')).toBe(false)
    expect(isLinuxUserAgent('codex-tui/0.179.0 (Windows 10.0.26100; x86_64) pwsh')).toBe(false)
    expect(isLinuxUserAgent('codex-tui/0.179.0 (FreeBSD 14.2; x86_64) xterm')).toBe(false)
    expect(isLinuxUserAgent('my-custom-agent/2.0')).toBe(false)

    for (const prefix of LINUX_DISTRO_PREFIXES) {
      expect(isLinuxUserAgent(`codex-tui/0.179.0 (${prefix} 1.0.0; x86_64) xterm-256color`)).toBe(true)
      expect(isLinuxUserAgent(`codex-tui/0.179.0 (${prefix.replace(/ /g, '_')} 1.0.0; x86_64) xterm-256color`)).toBe(true)
    }

    const legacyTui = 'codex-tui/0.177.3 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.177.3)'
    expect(upgradeFirstPartyUserAgent(legacyTui, false)).toBe(
      'codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
    )
    expect(upgradeFirstPartyUserAgent(legacyTui, true)).toBe(legacyTui)

    for (const orig of [
      'codex-tui',
      'Codex Desktop',
      'Codex CLI',
      'codex_cli_rs',
      'codex_vscode',
      'codex_exec',
      'codex_atlas',
      'codex_chatgpt_desktop'
    ]) {
      expect(isFirstPartyOriginator(orig)).toBe(true)
      expect(
        upgradeFirstPartyUserAgent(`${orig}/0.177.0 (Ubuntu 24.4.0; x86_64) dumb (${orig}; 0.177.0)`, false)
      ).toBe(`${orig}/0.179.0 (Ubuntu 24.4.0; x86_64) dumb (${orig}; 0.179.0)`)
    }
    expect(isFirstPartyOriginator('my-custom-agent')).toBe(false)
    expect(isFirstPartyOriginator('')).toBe(false)
  })

  it('picks random presets strictly from official Linux CLI identities different from currentUA', () => {
    const first = pickRandomPresetIdentity('', () => 0)
    const second = pickRandomPresetIdentity(first.userAgent, () => 0)
    expect(second.userAgent).not.toBe(first.userAgent)

    const seenVersions = new Set<string>()
    for (let i = 0; i < 60; i++) {
      const sample = pickRandomPresetIdentity('', () => (i + 0.5) / 60)
      expect(sample.originator).toBe('codex-tui')
      expect(isLinuxUserAgent(sample.userAgent)).toBe(true)
      const p = parsePresetUserAgent(sample.userAgent, sample.originator)
      expect(p.mode).toBe('preset')
      expect(p.presetId).toBe('linux-cli')
      seenVersions.add(p.versionId!)
    }
    expect(seenVersions.size).toBeGreaterThanOrEqual(6)
  })

  it('sanitizes custom terminal tokens containing spaces or parentheses so User-Agent stays parseable', () => {
    expect(sanitizeShellToken('  My Term (Beta)/1.2  ')).toBe('My_Term__Beta_/1.2')
    const ident = formatPresetIdentity('linux-cli', 'debian-13-x86_64', 'My Term (Beta)/1.2')
    expect(ident.userAgent).toBe(
      'codex-tui/0.179.0 (Debian 13.0.0; x86_64) My_Term__Beta_/1.2 (codex-tui; 0.179.0)'
    )
    expect(parsePresetUserAgent(ident.userAgent, ident.originator)).toEqual({
      mode: 'preset',
      presetId: 'linux-cli',
      versionId: 'debian-13-x86_64',
      shellToken: 'My_Term__Beta_/1.2',
      customShell: true
    })
  })
})
