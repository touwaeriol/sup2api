<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SBadge, SHint } from '@sub2api/ui'
import type { AccountServedProtocol, AccountTypeEndpoint } from '@/api/types'
import ConversionGradeBadge from '@/components/ConversionGradeBadge.vue'
import FormConversionBadge from '@/components/FormConversionBadge.vue'
import { usePlatforms } from '@/composables/platforms'
import { isConvertedGrade } from '@/utils/conversion'
import { useProviderNames } from '@/views/protocols/providerNames'
import { useProtocolLabels } from './protocols/protocolLabels'

// Endpoints an account type can currently serve, grouped by platform;
// converted ones (and local estimates) are marked with their grade. A
// platform the type does not declare (`platforms` lists the declared ones) is
// reached through conversion, which an account turns on per model
// (DESIGN-2026-11-17-PROTOCOL-BINDING §5.2). With `served` (an account's
// served_protocols) the endpoints the account does not open are greyed, and
// one served for some models only lists them; a converted one says what
// opens it (ticked on the account, or a model rule), who converts it when
// that is not the core, and how many models a rule keeps off it (§UB.1.6).
const props = defineProps<{ endpoints: AccountTypeEndpoint[]; compact?: boolean; platforms?: string[]; served?: AccountServedProtocol[] }>()
const { t } = useI18n()
const catalog = usePlatforms()
catalog.load()
const labels = useProtocolLabels()
const { providerName } = useProviderNames()

const byPlatform = computed(() => {
  const out: Array<{ id: string; label: string; items: AccountTypeEndpoint[] }> = []
  for (const e of props.endpoints) {
    const id = e.platform || '—'
    let g = out.find((x) => x.id === id)
    if (!g) {
      g = { id, label: catalog.label(id), items: [] }
      out.push(g)
    }
    g.items.push(e)
  }
  return out
})

/** A platform reached through conversion only: its endpoints need a model to turn them on (a form conversion follows its form partner, CONTRACTS §156). */
const needsModel = (g: { id: string; items: AccountTypeEndpoint[] }) => !!props.platforms && !props.platforms.includes(g.id) && g.items.some((e) => e.grade !== 'local' && e.kind !== 'form')

/** What the account serves of an endpoint, as the server lists it: every protocol by itself, count_tokens ones included. */
const entryOf = (e: AccountTypeEndpoint) => props.served?.find((s) => s.protocol === e.protocol)
const closed = (e: AccountTypeEndpoint) => !!props.served && !entryOf(e)
/** The first models an endpoint is limited to, and all of them for the tooltip. */
function modelsOf(e: AccountTypeEndpoint) {
  const models = entryOf(e)?.models
  if (!models) return null
  const names = models.map(labels.modelName)
  const sep = t('common.listSeparator')
  return { text: t('accounts.protocols.served.models', { n: names.length, models: names.slice(0, 3).join(sep) + (names.length > 3 ? ' …' : '') }), all: names.join(sep) }
}

const CORE = 'core'
/** The sides of an endpoint's conversion a plugin provides, named; null when the core does both. */
function providersOf(e: AccountTypeEndpoint) {
  const s = entryOf(e)
  const sides = ([['inbound', s?.inbound_provider], ['outbound', s?.outbound_provider]] as const).filter(([, id]) => id && id !== CORE)
  return sides.length ? t('accounts.protocols.served.providers', { names: sides.map(([side, id]) => t(`accounts.protocols.served.${side}`, { name: providerName(id!) })).join(' · ') }) : null
}
</script>

<template>
  <div v-if="endpoints.length" class="space-y-1.5" data-testid="type-endpoints">
    <div v-for="g in byPlatform" :key="g.id" :data-platform="g.id">
      <div class="text-xxs font-semibold uppercase tracking-wide text-fg-muted">
        {{ g.label }}<span v-if="needsModel(g)" class="ml-1.5 font-normal normal-case tracking-normal text-fg-subtle" data-testid="type-endpoints-needs-model">· {{ t('accounts.protocols.served.needsModel') }}</span>
      </div>
      <ul class="space-y-0.5">
        <li v-for="e in g.items" :key="`${e.method} ${e.path}`" class="flex flex-wrap items-center gap-1.5 text-xs" :data-closed="closed(e) || undefined">
          <code class="font-mono" :class="closed(e) ? 'text-fg-subtle line-through decoration-fg-subtle/40' : 'text-gray-700 dark:text-gray-200'">{{ e.method }} {{ e.path }}</code>
          <SHint v-if="!compact" inline size="xs" class="font-mono">{{ e.protocol }}</SHint>
          <SBadge v-if="closed(e)" tone="gray" size="xs" data-testid="endpoint-closed">{{ t('accounts.protocols.served.closed') }}</SBadge>
          <template v-else>
            <FormConversionBadge v-if="e.kind === 'form'" size="xs" />
            <ConversionGradeBadge v-else-if="isConvertedGrade(e.grade)" :grade="e.grade" :via="e.via" />
            <SBadge v-if="entryOf(e)?.source" tone="info" size="xs" data-testid="endpoint-source">{{ t(`accounts.protocols.served.source.${entryOf(e)!.source}`) }}</SBadge>
            <SHint v-if="modelsOf(e)" inline size="xs" :title="modelsOf(e)!.all" data-testid="endpoint-models">{{ modelsOf(e)!.text }}</SHint>
            <SHint v-if="entryOf(e)?.overridden_models" inline size="xs" data-testid="endpoint-overridden">{{ t('accounts.protocols.served.overridden', { n: entryOf(e)!.overridden_models }) }}</SHint>
            <SHint v-if="providersOf(e)" inline size="xs" data-testid="endpoint-providers">{{ providersOf(e) }}</SHint>
          </template>
        </li>
      </ul>
    </div>
  </div>
  <p v-else class="text-xs text-warning-600 dark:text-warning-400">{{ t('accounts.noEndpoints') }}</p>
</template>
