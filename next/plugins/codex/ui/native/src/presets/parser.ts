import {
  CLI_ORIGINATOR,
  CODEX_CLI_VERSION,
  CODEX_DESKTOP_SUFFIX_VERSION,
  DESKTOP_ORIGINATOR,
  LEGACY_CLI_ORIGINATOR,
  LINUX_DISTRO_PREFIXES,
  osInfoVersion,
  UA_CLIENT_PRESETS,
  type ParsedPresetSelection,
  type PresetClientKind,
  type PresetOSFamily
} from './catalog'

function extractUserAgentOSSegment(ua: string): string {
  const slash = ua.indexOf('/')
  let search = slash >= 0 ? ua.slice(slash + 1) : ua
  let open = search.indexOf('(')
  if (open < 0) {
    open = ua.indexOf('(')
    if (open < 0) return ''
    search = ua
  }
  const rest = search.slice(open + 1)
  const closeIdx = rest.indexOf(')')
  if (closeIdx < 0) return ''
  let sysPart = rest.slice(0, closeIdx).trim().toLowerCase()
  const semi = sysPart.indexOf(';')
  if (semi >= 0) sysPart = sysPart.slice(0, semi).trim()
  return sysPart
}

/** Classifies a User-Agent string (or bare OS label) into `'macos' | 'windows' | 'linux' | ''`. */
export function extractOSFamily(ua: string): PresetOSFamily | '' {
  let sysPart = extractUserAgentOSSegment(ua)
  if (!sysPart && !ua.includes('/')) {
    sysPart = ua.trim().toLowerCase()
    const semi = sysPart.indexOf(';')
    if (semi >= 0) sysPart = sysPart.slice(0, semi).trim()
  }
  if (!sysPart) return ''
  if (
    sysPart.startsWith('mac_os') ||
    sysPart.startsWith('mac os') ||
    sysPart.startsWith('macos') ||
    sysPart.startsWith('darwin')
  ) {
    return 'macos'
  }
  if (sysPart.startsWith('windows')) return 'windows'
  if (sysPart.includes('linux')) return 'linux'
  const normalized = sysPart.replace(/_/g, ' ')
  if (LINUX_DISTRO_PREFIXES.some((p) => sysPart.startsWith(p) || normalized.startsWith(p))) {
    return 'linux'
  }
  if (sysPart.startsWith('raspberry') || normalized.startsWith('raspberry')) return 'linux'
  return ''
}

/** True when `ua` classifies as a Linux OS or distribution (Go: `codexprim.IsLinuxUserAgent`). */
export function isLinuxUserAgent(ua: string): boolean {
  return extractOSFamily(ua) === 'linux'
}

const OFFICIAL_UA_RE = /^([^/\r\n]+)\/([^\s(/]+) \(([^()]*)\) ([^\s()]+)(?: \(([^()]*)\))?$/
const EXACT_FIRST_PARTY_ORIGINATORS = new Set([
  'codex-tui',
  'Codex Desktop',
  'Codex CLI',
  'codex_cli_rs',
  'codex_vscode',
  'codex_exec',
  'codex_atlas',
  'codex_chatgpt_desktop'
])

/** True when `originator` is an official first-party OpenAI Codex client originator. */
export function isFirstPartyOriginator(originator: string): boolean {
  const orig = originator.trim()
  if (!orig) return false
  return EXACT_FIRST_PARTY_ORIGINATORS.has(orig) || orig.startsWith('Codex ')
}

function parseCodexSemver(v: string): { major: number; minor: number; patch: number; hasPre: boolean } | null {
  const trimmed = v.trim()
  const dash = trimmed.indexOf('-')
  const coreVer = dash >= 0 ? trimmed.slice(0, dash) : trimmed
  const pre = dash >= 0 ? trimmed.slice(dash + 1) : ''
  if (dash >= 0 && !pre) return null
  const parts = coreVer.split('.')
  if (parts.length !== 3 || !parts.every((p) => /^[0-9]+$/.test(p))) return null
  return { major: Number(parts[0]), minor: Number(parts[1]), patch: Number(parts[2]), hasPre: dash >= 0 }
}

function isOlderOrPrereleaseCodexVersion(ver: string, target: string): boolean {
  const cur = parseCodexSemver(ver)
  const tgt = parseCodexSemver(target)
  if (!cur || !tgt) return false
  if (cur.major !== tgt.major) return cur.major < tgt.major
  if (cur.minor !== tgt.minor) return cur.minor < tgt.minor
  if (cur.patch !== tgt.patch) return cur.patch < tgt.patch
  return cur.hasPre && !tgt.hasPre
}

/** Upgrades older/prerelease first-party kernel versions to `CODEX_CLI_VERSION` when unpinned. */
export function upgradeFirstPartyUserAgent(ua: string, pinned = false): string {
  const trimmed = ua.trim()
  if (pinned || !trimmed) return trimmed
  const m = OFFICIAL_UA_RE.exec(trimmed)
  if (!m) return trimmed
  const [, orig, ver, sys, term, suffix] = m
  if (!isFirstPartyOriginator(orig) || !isOlderOrPrereleaseCodexVersion(ver, CODEX_CLI_VERSION)) {
    return trimmed
  }
  let out = `${orig}/${CODEX_CLI_VERSION} (${sys}) ${term}`
  if (suffix !== undefined && suffix !== '') {
    const semi = suffix.indexOf(';')
    if (semi >= 0) {
      const client = suffix.slice(0, semi).trim()
      const cver = suffix.slice(semi + 1).trim()
      if (cver === ver) return `${out} (${client}; ${CODEX_CLI_VERSION})`
    }
    out += ` (${suffix})`
  }
  return out
}

/** Sanitizes a terminal token to `codex-rs/terminal-detection` whitelist `[A-Za-z0-9._-/]`. */
export function sanitizeShellToken(raw?: string): string {
  const trimmed = (raw ?? '').trim()
  return trimmed ? trimmed.replace(/[^A-Za-z0-9._\-/]/g, '_') : ''
}

const PRESET_UA_RE = /^(.+?)\/([^\s(/]+)\s+\(([^;()]+);\s*([^;()]+)\)(?:\s+(.+))?$/
const CLIENT_SUFFIX_RE = /\s+\(([^;()]+);\s*(\d+(?:\.\d+)+[^()]*)\)$/
const RECOGNIZED_KERNEL_VER_RE = /^0\.17[0-9]\.\d+(?:-(?:alpha|beta|rc)\.[0-9A-Za-z.-]+)?$/
const RECOGNIZED_DESKTOP_SUFFIX_VER_RE = /^26\.\d+(?:\.\d+)*[^()]*$/

interface ParsedKindAndLegacy {
  kind: PresetClientKind
  legacyVersion?: string
}

function parseDesktopOriginatorAndSuffix(
  verStr: string,
  trimmedOrig: string,
  suffix: RegExpExecArray | null
): ParsedKindAndLegacy | null {
  if (trimmedOrig && trimmedOrig !== DESKTOP_ORIGINATOR) return null
  if (!suffix) return { kind: 'desktop', legacyVersion: verStr }

  const suffixClient = suffix[1].trim()
  const suffixVer = suffix[2].trim()
  const validSuffixVer =
    RECOGNIZED_DESKTOP_SUFFIX_VER_RE.test(suffixVer) || RECOGNIZED_KERNEL_VER_RE.test(suffixVer)
  if (suffixClient !== DESKTOP_ORIGINATOR || !validSuffixVer) return null

  let legacyVersion: string | undefined
  if (verStr !== CODEX_CLI_VERSION) legacyVersion = verStr
  else if (suffixVer !== CODEX_DESKTOP_SUFFIX_VERSION) legacyVersion = suffixVer
  return { kind: 'desktop', legacyVersion }
}

function parseCliOriginatorAndSuffix(
  uaOrig: string,
  verStr: string,
  trimmedOrig: string,
  suffix: RegExpExecArray | null
): ParsedKindAndLegacy | null {
  if (trimmedOrig && trimmedOrig !== CLI_ORIGINATOR && trimmedOrig !== LEGACY_CLI_ORIGINATOR) {
    return null
  }
  if (!suffix) return { kind: 'cli', legacyVersion: verStr }

  const suffixClient = suffix[1].trim()
  const suffixVer = suffix[2].trim()
  const validClient = suffixClient === CLI_ORIGINATOR || suffixClient === LEGACY_CLI_ORIGINATOR
  if (!validClient || !RECOGNIZED_KERNEL_VER_RE.test(suffixVer)) return null

  let legacyVersion: string | undefined
  if (verStr !== CODEX_CLI_VERSION) {
    legacyVersion = verStr
  } else if (
    uaOrig !== CLI_ORIGINATOR ||
    suffixClient !== CLI_ORIGINATOR ||
    suffixVer !== CODEX_CLI_VERSION ||
    trimmedOrig === LEGACY_CLI_ORIGINATOR
  ) {
    legacyVersion = `${LEGACY_CLI_ORIGINATOR}/${verStr}`
  }
  return { kind: 'cli', legacyVersion }
}

function matchCatalogVersionAndShell(
  kind: PresetClientKind,
  sys: string,
  arch: string,
  term: string,
  legacyVersion?: string
): ParsedPresetSelection {
  for (const preset of UA_CLIENT_PRESETS) {
    if (preset.kind !== kind) continue
    const matchedVer = preset.versions.find((v) => {
      const prefix = `${v.osType} `
      if (!sys.startsWith(prefix)) return false
      const osVersion = sys.slice(prefix.length).trim()
      return (
        v.arch === arch &&
        (v.version === osVersion ||
          osInfoVersion(v.version) === osVersion ||
          (v.osType === 'Arch Linux' && osVersion === 'rolling'))
      )
    })
    if (!matchedVer) continue

    const extra = legacyVersion ? { legacyVersion } : {}
    if (!term) {
      return { mode: 'preset', presetId: preset.id, versionId: matchedVer.id, shellToken: preset.shells[0].token, ...extra }
    }
    const matchedShell = preset.shells.find((s) => s.token === term)
    if (matchedShell) {
      return { mode: 'preset', presetId: preset.id, versionId: matchedVer.id, shellToken: matchedShell.token, ...extra }
    }
    return { mode: 'preset', presetId: preset.id, versionId: matchedVer.id, shellToken: term, customShell: true, ...extra }
  }
  return { mode: 'legacy' }
}

/** Reverse-parses a stored `(user_agent, originator)` back into one of the 5 official presets. */
export function parsePresetUserAgent(
  rawUA: string | null | undefined,
  rawOriginator?: string | null
): ParsedPresetSelection {
  const trimmedUA = (rawUA ?? '').trim()
  const trimmedOrig = (rawOriginator ?? '').trim()
  if (!trimmedUA && !trimmedOrig) return { mode: 'empty' }
  if (!trimmedUA) return { mode: 'legacy' }

  const suffix = CLIENT_SUFFIX_RE.exec(trimmedUA)
  const m = PRESET_UA_RE.exec(suffix ? trimmedUA.slice(0, suffix.index) : trimmedUA)
  if (!m) return { mode: 'legacy' }

  const [, uaOrigRaw, verStr, osAndVer, archRaw, termRaw] = m
  if (verStr !== CODEX_CLI_VERSION && !RECOGNIZED_KERNEL_VER_RE.test(verStr)) {
    return { mode: 'legacy' }
  }

  const uaOrig = uaOrigRaw.trim()
  const parsedKind =
    uaOrig === DESKTOP_ORIGINATOR
      ? parseDesktopOriginatorAndSuffix(verStr, trimmedOrig, suffix)
      : uaOrig === CLI_ORIGINATOR || uaOrig === LEGACY_CLI_ORIGINATOR
        ? parseCliOriginatorAndSuffix(uaOrig, verStr, trimmedOrig, suffix)
        : null
  if (!parsedKind) return { mode: 'legacy' }

  return matchCatalogVersionAndShell(
    parsedKind.kind,
    osAndVer.trim(),
    archRaw.trim(),
    (termRaw ?? '').trim(),
    parsedKind.legacyVersion
  )
}
