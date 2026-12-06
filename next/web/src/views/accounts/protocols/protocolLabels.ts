// Display names of protocols and models in the protocol cards. A
// protocol is named, in this order, with the label the server gives it (a
// plugin's protocol has no other name), with the console's own name
// ("Chat Completions"), or with its id.
import { reactive } from 'vue'
import { useI18n } from 'vue-i18n'
import { useOptionalT } from '@/composables/optionalText'
import type { LText } from '@/api/types'
import { lt } from '@/i18n'
import { usePlatforms } from '@/composables/platforms'
import { REST, type ProtocolColumn } from './protocolBinding'

/** The labels the server gave so far, by protocol id; shared by every caller. */
const served = reactive(new Map<string, LText>())

/** Keeps the labels of protocols a response carries (GET /account-types selectable_protocols, GET /protocols), for callers that only hold ids. */
export function learnProtocolLabels(items: ReadonlyArray<{ protocol: string; label?: LText | null }> | undefined) {
  // A label without a text names nothing: the console's own name stays.
  for (const { protocol, label } of items ?? []) if (label && Object.values(label).some(Boolean)) served.set(protocol, label)
}

export function useProtocolLabels() {
  const { t } = useI18n()
  const tr = useOptionalT()
  const platforms = usePlatforms()
  platforms.load()

  /** Name of a protocol id; `label` is the server's, when the caller has it at hand. */
  const protocolName = (id: string, label?: LText | null) => lt(label ?? served.get(id)) || tr(`accounts.protocols.names.${id}`, undefined, id)
  /** Name of a column; a conversion is named with its platform ("Anthropic Messages"), which the server's label already has. */
  const columnName = (c: ProtocolColumn) => (c.via === 'converted' && !served.has(c.key) ? `${platforms.label(c.platform)} ${protocolName(c.key)}` : protocolName(c.key))
  /** The protocol a request on the column is sent upstream as. */
  const targetName = (c: ProtocolColumn) => (c.target ? protocolName(c.target) : '')
  /** A model id, or "other models" for the catch-all entry. */
  const modelName = (m: string) => (m === REST ? t('accounts.protocols.rules.rest') : m)
  /** Platforms named together ("Anthropic / OpenAI"); `label` names one the catalog lacks. */
  const platformsName = (list: ReadonlyArray<{ id: string; label?: LText | null }>) => list.map(p => platforms.label(p.id, p.label)).join(' / ')

  return { protocolName, columnName, targetName, modelName, platformLabel: platforms.label, platformsName }
}
