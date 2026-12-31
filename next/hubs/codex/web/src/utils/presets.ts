import { t } from '@/kit'

export type ClientPresetKey =
  | 'inherit'
  | 'linux-cli'
  | 'macos-desktop'
  | 'macos-cli'
  | 'windows-desktop'
  | 'windows-cli'
  | 'custom'

export interface OfficialClientPreset {
  key: Exclude<ClientPresetKey, 'inherit' | 'custom'>
  label: string
  originator: string
  userAgent: string
}

export const CODEX_OFFICIAL_VERSION = '0.180.0'

// Official Codex 0.180.0 upstream client identity presets aligned with codex-rs 0.180.0
export const OFFICIAL_CLIENT_PRESETS: readonly OfficialClientPreset[] = [
  {
    key: 'linux-cli',
    label: 'Linux · CLI',
    originator: 'codex-tui',
    userAgent: 'codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)'
  },
  {
    key: 'macos-desktop',
    label: 'MacOS · Desktop',
    originator: 'Codex Desktop',
    userAgent: 'Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)'
  },
  {
    key: 'macos-cli',
    label: 'MacOS · CLI',
    originator: 'codex-tui',
    userAgent: 'codex-tui/0.180.0 (Mac OS 15.7.1; arm64) Apple_Terminal/455 (codex-tui; 0.180.0)'
  },
  {
    key: 'windows-desktop',
    label: 'Windows · Desktop',
    originator: 'Codex Desktop',
    userAgent: 'Codex Desktop/0.180.0 (Windows 10.0.26100; x86_64) unknown (Codex Desktop; 26.1215.22330)'
  },
  {
    key: 'windows-cli',
    label: 'Windows · CLI',
    originator: 'codex-tui',
    userAgent: 'codex-tui/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.180.0)'
  }
] as const

export function findOfficialPreset(key: string): OfficialClientPreset | undefined {
  return OFFICIAL_CLIENT_PRESETS.find((item) => item.key === key)
}

export function detectClientPreset(
  originator: string | undefined | null,
  userAgent: string | undefined | null
): ClientPresetKey {
  const orig = (originator ?? '').trim()
  const ua = (userAgent ?? '').trim()
  if (!orig && !ua) return 'inherit'
  const exact = OFFICIAL_CLIENT_PRESETS.find((p) => p.originator === orig && p.userAgent === ua)
  if (exact) return exact.key
  return 'custom'
}

export function summarizeClientIdentity(originator?: string | null, userAgent?: string | null): {
  badge: string
  detail: string
  isGlobal: boolean
} {
  const orig = (originator ?? '').trim()
  const ua = (userAgent ?? '').trim()
  if (!orig && !ua) {
    return {
      badge: t('common.followGlobal'),
      detail: t('identity.followGlobalDetail'),
      isGlobal: true
    }
  }
  const matched = OFFICIAL_CLIENT_PRESETS.find((p) => p.originator === orig && p.userAgent === ua)
  if (matched) {
    return { badge: matched.label, detail: matched.userAgent, isGlobal: false }
  }

  let osSummary = ''
  const parenMatch = ua.match(/\(([^;()]+);\s*([^()]+)\)/)
  if (parenMatch) {
    osSummary = `${parenMatch[1].trim()} · ${parenMatch[2].trim()}`
  }
  const prefix = orig || ua.split('/')[0] || t('common.custom')
  return {
    badge: osSummary ? `${prefix} (${osSummary})` : prefix,
    detail: ua || orig,
    isGlobal: false
  }
}
