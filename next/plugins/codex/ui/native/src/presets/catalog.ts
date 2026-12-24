// Official Codex Desktop & Codex CLI (`codex-rs` 0.179.0) upstream identity presets:
// - Desktop: `Codex Desktop/0.179.0 ({os_type} {os_version}; {arch}) {terminal_token} (Codex Desktop; 26.1215.22330)`
//   with `Originator: Codex Desktop` and default terminal token `unknown`.
// - CLI (interactive TUI): `codex-tui/0.179.0 ({os_type} {os_version}; {arch}) {terminal_token} (codex-tui; 0.179.0)`
//   with `Originator: codex-tui` and each OS family's default terminal token.
//
// OS type, version string (`os_info` 3.14.0 formatting via `osInfoVersion`),
// architecture token, and terminal tokens match `codex-rs/login/src/auth/default_client.rs`
// and `codex-rs/terminal-detection/src/lib.rs`.
import type { LocalizedText } from '@sub2api/host'

export const CODEX_CLI_VERSION = '0.179.0'
export const CODEX_DESKTOP_SUFFIX_VERSION = '26.1215.22330'
export const DESKTOP_ORIGINATOR = 'Codex Desktop'
export const CLI_ORIGINATOR = 'codex-tui'
export const LEGACY_CLI_ORIGINATOR = 'codex_cli_rs'
export const DEFAULT_ORIGINATOR = CLI_ORIGINATOR
export const DEFAULT_DESKTOP_TERMINAL = 'unknown'
export const CUSTOM_SHELL_VALUE = '__custom__'

export type PresetOSFamily = 'macos' | 'linux' | 'windows'
export type PresetClientKind = 'desktop' | 'cli'
export type ClientPresetId = 'linux-cli'

export const DEFAULT_CLIENT_PRESET_ID: ClientPresetId = 'linux-cli'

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

const SHELL_XTERM_DEFAULT = shell('xterm-256color', '默认 · SSH / 标准终端 (xterm-256color)', 'Default · SSH / xterm (xterm-256color)')
const SHELL_BASH = shell('bash', 'Bash (bash)')
const SHELL_ZSH = shell('zsh', 'Zsh (zsh)')
const SHELL_FISH = shell('fish', 'Fish (fish)')
const SHELL_TMUX = shell('tmux-256color', 'tmux · bash / zsh (tmux-256color)')
const SHELL_VSCODE = shell('vscode/1.105.1', 'VS Code / Cursor (vscode/1.105.1)')
const SHELL_GNOME = shell('gnome-terminal', 'GNOME 终端 · bash (gnome-terminal)', 'GNOME Terminal · bash (gnome-terminal)')
const SHELL_KONSOLE = shell('Konsole/241203', 'KDE Konsole · bash / zsh (Konsole/241203)')
const SHELL_GHOSTTY = shell('ghostty/1.1.3', 'Ghostty · zsh / bash (ghostty/1.1.3)')
const SHELL_KITTY = shell('kitty', 'kitty · zsh / fish (kitty)')
const SHELL_ALACRITTY = shell('Alacritty', 'Alacritty · zsh / bash (Alacritty)')
const SHELL_WEZTERM = shell('WezTerm/20240203-110809-5046fc22', 'WezTerm (WezTerm/20240203-110809-5046fc22)')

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

const LINUX_NONDEFAULT_SHELLS: readonly ShellPreset[] = [
  SHELL_BASH,
  SHELL_ZSH,
  SHELL_FISH,
  SHELL_TMUX,
  SHELL_VSCODE,
  SHELL_GNOME,
  SHELL_KONSOLE,
  SHELL_GHOSTTY,
  SHELL_KITTY,
  SHELL_ALACRITTY,
  SHELL_WEZTERM
]

// Official selectable client presets: locked strictly to Linux · CLI to match
// the bundled Linux OpenSSL TLS 1.3 transport fingerprint.
export const UA_CLIENT_PRESETS: readonly ClientPreset[] = [
  {
    id: 'linux-cli',
    family: 'linux',
    kind: 'cli',
    originator: CLI_ORIGINATOR,
    suffixVersion: CODEX_CLI_VERSION,
    label: { zh: 'Linux · CLI', en: 'Linux · CLI' },
    shellPlaceholder: 'xterm-256color / bash / zsh / fish',
    versions: LINUX_VERSIONS,
    shells: [SHELL_XTERM_DEFAULT, ...LINUX_NONDEFAULT_SHELLS]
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
