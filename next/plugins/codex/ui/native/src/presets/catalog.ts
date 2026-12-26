// Official Codex Desktop & Codex CLI (`codex-rs` 0.179.0) upstream identity presets:
// - Desktop: `Codex Desktop/0.179.0 ({os_type} {os_version}; {arch}) {terminal_token} (Codex Desktop; 26.1215.22330)`
//   with `Originator: Codex Desktop` and default terminal token `unknown`.
// - CLI (interactive TUI): `codex-tui/0.179.0 ({os_type} {os_version}; {arch}) {terminal_token} (codex-tui; 0.179.0)`
//   with `Originator: codex-tui` and each OS family's default terminal token.
//
// OS type, version string (`os_info` 3.14.0 formatting via `osInfoVersion`),
// architecture token, and terminal tokens strictly match `codex-rs/login/src/auth/default_client.rs`
// and `codex-rs/terminal-detection/src/lib.rs` (zero shell names such as bash/zsh/pwsh/cmd).
import type { LocalizedText } from '@sub2api/host'

export const CODEX_CLI_VERSION = '0.179.0'
export const CODEX_DESKTOP_SUFFIX_VERSION = '26.1215.22330'
export const DESKTOP_ORIGINATOR = 'Codex Desktop'
export const CLI_ORIGINATOR = 'codex-tui'
export const LEGACY_CLI_ORIGINATOR = 'codex_cli_rs'
export const DEFAULT_ORIGINATOR = DESKTOP_ORIGINATOR
export const DEFAULT_DESKTOP_TERMINAL = 'unknown'
export const CUSTOM_SHELL_VALUE = '__custom__'

export type PresetOSFamily = 'macos' | 'linux' | 'windows'
export type PresetClientKind = 'desktop' | 'cli'
export type ClientPresetId =
  | 'macos-desktop'
  | 'macos-cli'
  | 'linux-cli'
  | 'windows-desktop'
  | 'windows-cli'

export const DEFAULT_CLIENT_PRESET_ID: ClientPresetId = 'macos-desktop'

export interface PresetIdentity {
  userAgent: string
  originator: string
}

export interface OSVersionPreset {
  id: string
  osType: string
  version: string
  arch: string
  label: LocalizedText
}

export interface ShellPreset {
  token: string
  label: LocalizedText
}

export interface ClientPreset {
  id: ClientPresetId
  family: PresetOSFamily
  kind: PresetClientKind
  originator: string
  suffixVersion: string
  label: LocalizedText
  shellPlaceholder: string
  versions: readonly OSVersionPreset[]
  shells: readonly ShellPreset[]
}

export type ParsedPresetMode = 'empty' | 'preset' | 'legacy'

export interface ParsedPresetSelection {
  mode: ParsedPresetMode
  presetId?: ClientPresetId
  versionId?: string
  shellToken?: string
  customShell?: boolean
  /** Historical kernel or suffix version when a stored preset pre-dates `CODEX_CLI_VERSION`. */
  legacyVersion?: string
}

const shell = (token: string, zh: string, en = zh): ShellPreset => ({ token, label: { zh, en } })
const osVer = (id: string, osType: string, version: string, arch: string, text: string): OSVersionPreset => ({
  id,
  osType,
  version,
  arch,
  label: { zh: text, en: text }
})

const SHELL_DESKTOP_DEFAULT = shell(
  DEFAULT_DESKTOP_TERMINAL,
  '默认 · 桌面进程 (unknown)',
  'Default · Desktop process (unknown)'
)
const SHELL_APPLE_TERMINAL_DEFAULT = shell(
  'Apple_Terminal/455',
  '默认 · 系统终端 Terminal.app (Apple_Terminal/455)',
  'Default · Terminal.app (Apple_Terminal/455)'
)
const SHELL_APPLE_TERMINAL = shell('Apple_Terminal/455', '系统终端 Terminal.app (Apple_Terminal/455)', 'Terminal.app (Apple_Terminal/455)')
const SHELL_ITERM2 = shell('iTerm.app/3.5.11', 'iTerm2 (iTerm.app/3.5.11)')
const SHELL_XTERM_DEFAULT = shell('xterm-256color', '默认 · SSH / 标准终端 (xterm-256color)', 'Default · SSH / xterm (xterm-256color)')
const SHELL_XTERM = shell('xterm-256color', 'SSH / 标准终端 (xterm-256color)', 'SSH / xterm (xterm-256color)')
const SHELL_TMUX = shell('tmux-256color', 'tmux (tmux-256color)')
const SHELL_VSCODE = shell('vscode/1.105.1', 'VS Code / Cursor (vscode/1.105.1)')
const SHELL_GNOME = shell('gnome-terminal', 'GNOME 终端 (gnome-terminal)', 'GNOME Terminal (gnome-terminal)')
const SHELL_KONSOLE = shell('Konsole/241203', 'KDE Konsole (Konsole/241203)')
const SHELL_GHOSTTY = shell('ghostty/1.1.3', 'Ghostty (ghostty/1.1.3)')
const SHELL_KITTY = shell('kitty', 'kitty (kitty)')
const SHELL_ALACRITTY = shell('Alacritty', 'Alacritty (Alacritty)')
const SHELL_WEZTERM = shell('WezTerm/20240203-110809-5046fc22', 'WezTerm (WezTerm/20240203-110809-5046fc22)')
const SHELL_WARP = shell('WarpTerminal', 'Warp (WarpTerminal)')
const SHELL_REX = shell('rex', 'Rex (rex)')
const SHELL_ORCA = shell('Orca', 'Orca (Orca)')
const SHELL_WT_DEFAULT = shell('WindowsTerminal', '默认 · Windows Terminal (WindowsTerminal)', 'Default · Windows Terminal (WindowsTerminal)')
const SHELL_WT = shell('WindowsTerminal', 'Windows Terminal (WindowsTerminal)')
const SHELL_WSL_XTERM = shell('xterm-256color', 'SSH / WSL (xterm-256color)')

const MACOS_VERSIONS: readonly OSVersionPreset[] = [
  osVer('macos-15.7.1-arm64', 'Mac OS', '15.7.1', 'arm64', 'macOS Sequoia 15.7.1 · Apple Silicon (arm64)'),
  osVer('macos-15.6.1-arm64', 'Mac OS', '15.6.1', 'arm64', 'macOS Sequoia 15.6.1 · Apple Silicon (arm64)'),
  osVer('macos-15.5-arm64', 'Mac OS', '15.5', 'arm64', 'macOS Sequoia 15.5 · Apple Silicon (arm64)'),
  osVer('macos-26.2-arm64', 'Mac OS', '26.2', 'arm64', 'macOS Tahoe 26.2 · Apple Silicon (arm64)'),
  osVer('macos-26.1-arm64', 'Mac OS', '26.1', 'arm64', 'macOS Tahoe 26.1 · Apple Silicon (arm64)'),
  osVer('macos-14.8.1-arm64', 'Mac OS', '14.8.1', 'arm64', 'macOS Sonoma 14.8.1 · Apple Silicon (arm64)'),
  osVer('macos-14.7.4-arm64', 'Mac OS', '14.7.4', 'arm64', 'macOS Sonoma 14.7.4 · Apple Silicon (arm64)'),
  osVer('macos-15.4.1-arm64', 'Mac OS', '15.4.1', 'arm64', 'macOS Sequoia 15.4.1 · Apple Silicon (arm64)'),
  osVer('macos-15.3.2-arm64', 'Mac OS', '15.3.2', 'arm64', 'macOS Sequoia 15.3.2 · Apple Silicon (arm64)'),
  osVer('macos-13.7.4-arm64', 'Mac OS', '13.7.4', 'arm64', 'macOS Ventura 13.7.4 · Apple Silicon (arm64)'),
  osVer('macos-15.7.1-x86_64', 'Mac OS', '15.7.1', 'x86_64', 'macOS Sequoia 15.7.1 · Intel (x86_64)'),
  osVer('macos-14.7.4-x86_64', 'Mac OS', '14.7.4', 'x86_64', 'macOS Sonoma 14.7.4 · Intel (x86_64)')
]

const LINUX_VERSIONS: readonly OSVersionPreset[] = [
  osVer('ubuntu-24.04-x86_64', 'Ubuntu', '24.04', 'x86_64', 'Ubuntu 24.04 LTS · x86_64'),
  osVer('ubuntu-22.04-x86_64', 'Ubuntu', '22.04', 'x86_64', 'Ubuntu 22.04 LTS · x86_64'),
  osVer('ubuntu-24.04-aarch64', 'Ubuntu', '24.04', 'aarch64', 'Ubuntu 24.04 LTS · aarch64'),
  osVer('ubuntu-22.04-aarch64', 'Ubuntu', '22.04', 'aarch64', 'Ubuntu 22.04 LTS · aarch64'),
  osVer('debian-12-x86_64', 'Debian', '12', 'x86_64', 'Debian 12 Bookworm · x86_64'),
  osVer('debian-13-x86_64', 'Debian', '13', 'x86_64', 'Debian 13 Trixie · x86_64'),
  osVer('debian-12-aarch64', 'Debian', '12', 'aarch64', 'Debian 12 Bookworm · aarch64'),
  osVer('debian-13-aarch64', 'Debian', '13', 'aarch64', 'Debian 13 Trixie · aarch64'),
  // os-release has no VERSION_ID on Arch: os_info reports Unknown.
  osVer('arch-rolling-x86_64', 'Arch Linux', 'Unknown', 'x86_64', 'Arch Linux Rolling · x86_64'),
  osVer('fedora-41-x86_64', 'Fedora', '41', 'x86_64', 'Fedora 41 · x86_64'),
  osVer('fedora-40-x86_64', 'Fedora', '40', 'x86_64', 'Fedora 40 · x86_64'),
  osVer('fedora-41-aarch64', 'Fedora', '41', 'aarch64', 'Fedora 41 · aarch64')
]

const WINDOWS_VERSIONS: readonly OSVersionPreset[] = [
  osVer('win-10.0.26100-x86_64', 'Windows', '10.0.26100', 'x86_64', 'Windows 11 24H2 · x86_64 (10.0.26100)'),
  osVer('win-10.0.26200-x86_64', 'Windows', '10.0.26200', 'x86_64', 'Windows 11 25H2 · x86_64 (10.0.26200)'),
  osVer('win-10.0.22631-x86_64', 'Windows', '10.0.22631', 'x86_64', 'Windows 11 23H2 · x86_64 (10.0.22631)'),
  osVer('win-10.0.19045-x86_64', 'Windows', '10.0.19045', 'x86_64', 'Windows 10 22H2 · x86_64 (10.0.19045)'),
  osVer('win-10.0.26100-arm64', 'Windows', '10.0.26100', 'arm64', 'Windows 11 24H2 · ARM64 (10.0.26100)'),
  osVer('win-10.0.26200-arm64', 'Windows', '10.0.26200', 'arm64', 'Windows 11 25H2 · ARM64 (10.0.26200)')
]

const MACOS_NONDEFAULT_SHELLS: readonly ShellPreset[] = [
  SHELL_ITERM2,
  SHELL_GHOSTTY,
  SHELL_VSCODE,
  SHELL_WARP,
  SHELL_WEZTERM,
  SHELL_KITTY,
  SHELL_ALACRITTY,
  SHELL_TMUX,
  SHELL_REX,
  SHELL_ORCA,
  SHELL_XTERM
]

const LINUX_NONDEFAULT_SHELLS: readonly ShellPreset[] = [
  SHELL_TMUX,
  SHELL_VSCODE,
  SHELL_GNOME,
  SHELL_KONSOLE,
  SHELL_GHOSTTY,
  SHELL_KITTY,
  SHELL_ALACRITTY,
  SHELL_WEZTERM,
  SHELL_WARP,
  SHELL_REX,
  SHELL_ORCA
]

const WINDOWS_NONDEFAULT_SHELLS: readonly ShellPreset[] = [
  SHELL_VSCODE,
  SHELL_WEZTERM,
  SHELL_ALACRITTY,
  SHELL_WARP,
  SHELL_WSL_XTERM
]

// Official selectable client presets (`codex-rs/cli/src/main.rs` compiles
// Codex Desktop integration only on macOS and Windows; `macos-desktop` is the
// built-in default).
export const UA_CLIENT_PRESETS: readonly ClientPreset[] = [
  {
    id: 'macos-desktop',
    family: 'macos',
    kind: 'desktop',
    originator: DESKTOP_ORIGINATOR,
    suffixVersion: CODEX_DESKTOP_SUFFIX_VERSION,
    label: { zh: 'MacOS · Desktop', en: 'MacOS · Desktop' },
    shellPlaceholder: 'unknown / Apple_Terminal/455 / iTerm.app/3.5.11',
    versions: MACOS_VERSIONS,
    shells: [SHELL_DESKTOP_DEFAULT, SHELL_APPLE_TERMINAL, ...MACOS_NONDEFAULT_SHELLS]
  },
  {
    id: 'macos-cli',
    family: 'macos',
    kind: 'cli',
    originator: CLI_ORIGINATOR,
    suffixVersion: CODEX_CLI_VERSION,
    label: { zh: 'MacOS · CLI', en: 'MacOS · CLI' },
    shellPlaceholder: 'Apple_Terminal/455 / iTerm.app/3.5.11 / ghostty/1.1.3',
    versions: MACOS_VERSIONS,
    shells: [SHELL_APPLE_TERMINAL_DEFAULT, ...MACOS_NONDEFAULT_SHELLS]
  },
  {
    id: 'linux-cli',
    family: 'linux',
    kind: 'cli',
    originator: CLI_ORIGINATOR,
    suffixVersion: CODEX_CLI_VERSION,
    label: { zh: 'Linux · CLI', en: 'Linux · CLI' },
    shellPlaceholder: 'xterm-256color / tmux-256color / kitty',
    versions: LINUX_VERSIONS,
    shells: [SHELL_XTERM_DEFAULT, ...LINUX_NONDEFAULT_SHELLS]
  },
  {
    id: 'windows-desktop',
    family: 'windows',
    kind: 'desktop',
    originator: DESKTOP_ORIGINATOR,
    suffixVersion: CODEX_DESKTOP_SUFFIX_VERSION,
    label: { zh: 'Windows · Desktop', en: 'Windows · Desktop' },
    shellPlaceholder: 'unknown / WindowsTerminal / vscode/1.105.1',
    versions: WINDOWS_VERSIONS,
    shells: [SHELL_DESKTOP_DEFAULT, SHELL_WT, ...WINDOWS_NONDEFAULT_SHELLS]
  },
  {
    id: 'windows-cli',
    family: 'windows',
    kind: 'cli',
    originator: CLI_ORIGINATOR,
    suffixVersion: CODEX_CLI_VERSION,
    label: { zh: 'Windows · CLI', en: 'Windows · CLI' },
    shellPlaceholder: 'WindowsTerminal / vscode/1.105.1 / Alacritty',
    versions: WINDOWS_VERSIONS,
    shells: [SHELL_WT_DEFAULT, ...WINDOWS_NONDEFAULT_SHELLS]
  }
]

export function findClientPreset(presetId: string | null | undefined): ClientPreset | undefined {
  return UA_CLIENT_PRESETS.find((p) => p.id === presetId)
}

/**
 * os_info 3.14.0's `Version::from_string` then Display: a string of at most
 * three dot-separated numbers prints as `major.minor.patch` (`13` -> `13.0.0`,
 * `24.04` -> `24.4.0`), anything else as it is, and an empty one as `Unknown`.
 */
export function osInfoVersion(raw: string): string {
  const s = raw.trim()
  if (!s) return 'Unknown'
  const parts = s.split('.')
  if (parts.length > 0 && parts[parts.length - 1] === '') parts.pop()
  if (parts.length === 0 || parts.length > 3) return raw
  const nums: string[] = []
  for (const p of parts) {
    const d = p.startsWith('+') ? p.slice(1) : p
    if (!/^[0-9]+$/.test(d)) return raw
    nums.push(BigInt(d).toString())
  }
  while (nums.length < 3) nums.push('0')
  return nums.join('.')
}

export const normalizeOsInfoVersion = osInfoVersion

/**
 * Authoritative lower-cased prefix table for Linux distribution labels emitted
 * by `os_info` 3.14.0 and common Linux presets (synced 1:1 with `codexprim.LinuxDistroPrefixes`).
 */
export const LINUX_DISTRO_PREFIXES = [
  'ubuntu', 'debian', 'arch', 'fedora', 'alpine',
  'rocky', 'alma', 'redhat', 'red hat', 'centos',
  'nixos', 'opensuse', 'suse', 'manjaro', 'mint',
  'pop', 'kali', 'gentoo', 'endeavouros', 'cachyos',
  'zorin', 'elementary', 'raspberry pi', 'raspbian', 'wolfi',
  'void', 'alpaquita', 'alt linux', 'amazon linux', 'aosc',
  'artix', 'bluefin', 'garuda', 'instantos', 'mabox',
  'mariner', 'nobara', 'uos', 'opencloudos', 'euleros',
  'oracle linux', 'pikaos', 'solus', 'ultramarine', 'openkylin',
  'deepin', 'kylin'
] as const
