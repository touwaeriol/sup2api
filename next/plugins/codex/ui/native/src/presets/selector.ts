import {
  CODEX_CLI_VERSION,
  DEFAULT_CLIENT_PRESET_ID,
  findClientPreset,
  osInfoVersion,
  UA_CLIENT_PRESETS,
  type ClientPresetId,
  type ParsedPresetSelection,
  type PresetIdentity
} from './catalog'
import { sanitizeShellToken } from './parser'

/**
 * Formats an official Codex Desktop or Codex CLI `(userAgent, originator)` pair
 * for the latest built-in kernel (`CODEX_CLI_VERSION`). Empty `shellToken`
 * falls back to the preset's default (`unknown` for Desktop, OS default terminal for CLI).
 */
export function formatPresetIdentity(
  presetId: ClientPresetId,
  versionId?: string,
  shellToken?: string
): PresetIdentity {
  const preset = findClientPreset(presetId) ?? UA_CLIENT_PRESETS[0]
  const ver = preset.versions.find((v) => v.id === versionId) ?? preset.versions[0]
  const term = sanitizeShellToken(shellToken) || preset.shells[0].token
  const userAgent = `${preset.originator}/${CODEX_CLI_VERSION} (${ver.osType} ${osInfoVersion(ver.version)}; ${ver.arch}) ${term} (${preset.originator}; ${preset.suffixVersion})`
  return {
    userAgent,
    originator: preset.originator
  }
}

export function defaultPresetIdentity(presetId: ClientPresetId = DEFAULT_CLIENT_PRESET_ID): PresetIdentity {
  return formatPresetIdentity(presetId)
}

/**
 * Switches to `nextPresetId`, preserving the selected OS version when staying within
 * the same OS family (`MacOS · Desktop` <-> `MacOS · CLI`) and preserving a shared
 * non-default terminal only when staying within the same client kind (`CLI` <-> `CLI`).
 */
export function switchClientPreset(
  nextPresetId: ClientPresetId,
  current?: ParsedPresetSelection
): PresetIdentity {
  const next = findClientPreset(nextPresetId) ?? UA_CLIENT_PRESETS[0]
  const prev = current?.presetId ? findClientPreset(current.presetId) : undefined

  const keepVersion =
    prev &&
    prev.family === next.family &&
    current?.versionId &&
    next.versions.some((v) => v.id === current.versionId)
      ? current.versionId
      : next.versions[0].id

  let nextShell = next.shells[0].token
  if (prev && prev.kind === next.kind && current?.shellToken) {
    if (
      !current.customShell &&
      current.shellToken !== prev.shells[0].token &&
      next.shells.some((s) => s.token === current.shellToken)
    ) {
      nextShell = current.shellToken
    }
  }

  return formatPresetIdentity(next.id, keepVersion, nextShell)
}

const RANDOM_CANDIDATES: readonly PresetIdentity[] = UA_CLIENT_PRESETS.flatMap((preset) =>
  preset.versions.flatMap((ver) =>
    preset.shells.map((shell) => formatPresetIdentity(preset.id, ver.id, shell.token))
  )
)

/**
 * Picks a realistic Linux CLI `(userAgent, originator)` combination different from `currentUA`.
 */
export function pickRandomPresetIdentity(
  currentUA: string,
  rand: () => number = Math.random
): PresetIdentity {
  const trimmedCurrent = currentUA.trim()
  const pool = RANDOM_CANDIDATES.filter((c) => c.userAgent !== trimmedCurrent)
  if (!pool.length) {
    return defaultPresetIdentity()
  }
  const r = Math.min(0.999999999, Math.max(0, rand()))
  const idx = Math.min(pool.length - 1, Math.floor(r * pool.length))
  return pool[idx]
}
