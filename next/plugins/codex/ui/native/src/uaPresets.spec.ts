import { describe, expect, it } from 'vitest'
import { localizedText } from '@sub2api/ui'
import { HEADER_VALUE } from './settings'
import {
  CLI_ORIGINATOR,
  CODEX_CLI_VERSION,
  CODEX_DESKTOP_SUFFIX_VERSION,
  DEFAULT_CLIENT_PRESET_ID,
  DEFAULT_DESKTOP_TERMINAL,
  DESKTOP_ORIGINATOR,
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

const FORBIDDEN_SHELL_NAMES = new Set(['bash', 'zsh', 'fish', 'pwsh', 'powershell', 'cmd', 'zellij', 'Rex'])

describe('uaPresets', () => {
  it('defaults to macos-desktop and exposes the 5 official Desktop and CLI presets', () => {
    expect(DEFAULT_CLIENT_PRESET_ID).toBe('macos-desktop')
    expect(UA_CLIENT_PRESETS.map((p) => p.id)).toEqual([
      'macos-desktop',
      'macos-cli',
      'linux-cli',
      'windows-desktop',
      'windows-cli'
    ])
    expect(findClientPreset('linux-desktop')).toBeUndefined()

    expect(defaultPresetIdentity()).toEqual({
      originator: 'Codex Desktop',
      userAgent: 'Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)'
    })
    expect(defaultPresetIdentity('linux-cli')).toEqual({
      originator: 'codex-tui',
      userAgent: 'codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
    })
  })

  it('round-trips every built-in OS version/arch and genuine terminal-detection identifier cleanly', () => {
    for (const preset of UA_CLIENT_PRESETS) {
      expect(preset.versions.length).toBeGreaterThan(0)
      expect(preset.shells.length).toBeGreaterThan(0)
      if (preset.kind === 'desktop') {
        expect(preset.originator).toBe(DESKTOP_ORIGINATOR)
        expect(preset.suffixVersion).toBe(CODEX_DESKTOP_SUFFIX_VERSION)
        expect(preset.shells[0]!.token).toBe(DEFAULT_DESKTOP_TERMINAL)
      } else {
        expect(preset.originator).toBe(CLI_ORIGINATOR)
        expect(preset.suffixVersion).toBe(CODEX_CLI_VERSION)
        expect(preset.shells[0]!.token).not.toBe(DEFAULT_DESKTOP_TERMINAL)
      }
      expect(localizedText(preset.shells[0]!.label, 'zh')).toContain('默认')
      expect(localizedText(preset.shells[0]!.label, 'en')).toContain('Default')

      for (const shell of preset.shells) {
        expect(FORBIDDEN_SHELL_NAMES.has(shell.token)).toBe(false)
      }

      for (const ver of preset.versions) {
        for (const shell of preset.shells) {
          const identity = formatPresetIdentity(preset.id, ver.id, shell.token)
          expect(HEADER_VALUE.test(identity.userAgent)).toBe(true)
          expect(HEADER_VALUE.test(identity.originator)).toBe(true)
          expect(extractOSFamily(identity.userAgent)).toBe(preset.family)
          expect(identity.originator).toBe(preset.originator)
          expect(identity.userAgent).toBe(
            `${preset.originator}/${CODEX_CLI_VERSION} (${ver.osType} ${osInfoVersion(ver.version)}; ${ver.arch}) ${shell.token} (${preset.originator}; ${preset.suffixVersion})`
          )
          expect(parsePresetUserAgent(identity.userAgent, identity.originator)).toEqual({
            mode: 'preset',
            presetId: preset.id,
            versionId: ver.id,
            shellToken: shell.token
          })
        }
      }
    }

    expect(formatPresetIdentity('macos-desktop', 'macos-15.5-arm64', '   ').userAgent).toBe(
      'Codex Desktop/0.179.0 (Mac OS 15.5.0; arm64) unknown (Codex Desktop; 26.1215.22330)'
    )
    expect(formatPresetIdentity('linux-cli', 'debian-13-x86_64', '   ').userAgent).toBe(
      'codex-tui/0.179.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
    )
  })

  it('reverse-parses current and historical Desktop/CLI presets across macOS, Windows, and Linux', () => {
    expect(parsePresetUserAgent('')).toEqual({ mode: 'empty' })
    expect(parsePresetUserAgent('   ', '')).toEqual({ mode: 'empty' })
    expect(parsePresetUserAgent('', 'custom-only-originator')).toEqual({ mode: 'legacy' })
    expect(parsePresetUserAgent('my-custom-agent/2.0')).toEqual({ mode: 'legacy' })
    expect(parsePresetUserAgent('codex_cli_rs/0.179.0 (FreeBSD 14.2; x86_64) xterm')).toEqual({ mode: 'legacy' })

    // Discontinued Linux Desktop User-Agent falls back safely to read-only legacy mode.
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
    ).toEqual({
      mode: 'preset',
      presetId: 'macos-desktop',
      versionId: 'macos-15.7.1-arm64',
      shellToken: 'unknown'
    })
    expect(
      parsePresetUserAgent('codex-tui/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.179.0)')
    ).toEqual({
      mode: 'preset',
      presetId: 'windows-cli',
      versionId: 'win-10.0.26100-x86_64',
      shellToken: 'WindowsTerminal'
    })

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
  })

  it('preserves OS version within the same OS family and non-default terminal within CLI on switchClientPreset', () => {
    const macCli = formatPresetIdentity('macos-cli', 'macos-15.5-arm64', 'kitty')
    const parsedMacCli = parsePresetUserAgent(macCli.userAgent, macCli.originator)
    // MacOS · CLI -> MacOS · Desktop keeps macOS 15.5 arm64, resets shell to desktop default `unknown`
    expect(switchClientPreset('macos-desktop', parsedMacCli)).toEqual(
      formatPresetIdentity('macos-desktop', 'macos-15.5-arm64', 'unknown')
    )
    // MacOS · CLI -> Linux · CLI keeps shared non-default `kitty`, resets OS to Linux default
    expect(switchClientPreset('linux-cli', parsedMacCli)).toEqual(
      formatPresetIdentity('linux-cli', 'ubuntu-24.04-x86_64', 'kitty')
    )
    expect(switchClientPreset('macos-desktop', { mode: 'legacy' })).toEqual(defaultPresetIdentity('macos-desktop'))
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

  it('classifies OS families across macOS, Windows, and 47+ Linux distros, and upgrades unpinned first-party UAs to 0.179.0', () => {
    expect(LINUX_DISTRO_PREFIXES.length).toBeGreaterThanOrEqual(47)
    expect(extractOSFamily('Codex Desktop/0.179.0 (mac_os 15.7.1; arm64) unknown')).toBe('macos')
    expect(extractOSFamily('Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown')).toBe('macos')
    expect(extractOSFamily('codex-tui/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal')).toBe('windows')
    expect(isLinuxUserAgent('Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown')).toBe(false)

    for (const prefix of LINUX_DISTRO_PREFIXES) {
      expect(isLinuxUserAgent(`codex-tui/0.179.0 (${prefix} 1.0.0; x86_64) xterm-256color`)).toBe(true)
      expect(isLinuxUserAgent(`codex-tui/0.179.0 (${prefix.replace(/ /g, '_')} 1.0.0; x86_64) xterm-256color`)).toBe(true)
    }

    const legacyDesktop = 'Codex Desktop/0.179.0-alpha.3 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1100.1)'
    expect(upgradeFirstPartyUserAgent(legacyDesktop, false)).toBe(
      'Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1100.1)'
    )
    expect(upgradeFirstPartyUserAgent(legacyDesktop, true)).toBe(legacyDesktop)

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
    }
    expect(isFirstPartyOriginator('my-custom-agent')).toBe(false)
    expect(isFirstPartyOriginator('')).toBe(false)
  })

  it('picks weighted random presets (macOS 60%, Windows 30%, Linux 10%) different from currentUA', () => {
    const first = pickRandomPresetIdentity('', () => 0)
    const second = pickRandomPresetIdentity(first.userAgent, () => 0)
    expect(second.userAgent).not.toBe(first.userAgent)
    expect(parsePresetUserAgent(first.userAgent, first.originator).mode).toBe('preset')
    expect(parsePresetUserAgent(second.userAgent, second.originator).mode).toBe('preset')

    const seenPresets = new Set<string>()
    const famCounts: Record<string, number> = { macos: 0, windows: 0, linux: 0 }
    for (let i = 0; i < 100; i++) {
      const sample = pickRandomPresetIdentity('', () => (i + 0.5) / 100)
      const p = parsePresetUserAgent(sample.userAgent, sample.originator)
      expect(p.mode).toBe('preset')
      expect(FORBIDDEN_SHELL_NAMES.has(p.shellToken!)).toBe(false)
      seenPresets.add(p.presetId!)
      famCounts[extractOSFamily(sample.userAgent)] = (famCounts[extractOSFamily(sample.userAgent)] ?? 0) + 1
    }
    expect(seenPresets).toEqual(
      new Set(['macos-desktop', 'macos-cli', 'windows-desktop', 'windows-cli', 'linux-cli'])
    )
    expect(famCounts).toEqual({ macos: 60, windows: 30, linux: 10 })
  })

  it('sanitizes custom terminal tokens containing spaces or parentheses so User-Agent stays parseable', () => {
    expect(sanitizeShellToken('  My Term (Beta)/1.2  ')).toBe('My_Term__Beta_/1.2')
    const ident = formatPresetIdentity('macos-cli', 'macos-15.7.1-arm64', 'My Term (Beta)/1.2')
    expect(ident.userAgent).toBe(
      'codex-tui/0.179.0 (Mac OS 15.7.1; arm64) My_Term__Beta_/1.2 (codex-tui; 0.179.0)'
    )
    expect(parsePresetUserAgent(ident.userAgent, ident.originator)).toEqual({
      mode: 'preset',
      presetId: 'macos-cli',
      versionId: 'macos-15.7.1-arm64',
      shellToken: 'My_Term__Beta_/1.2',
      customShell: true
    })
  })
})
