<script setup lang="ts">
import { computed, onMounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { SField, SHint, SInput, SSectionTitle, SSettingRow, SSettingsGroup, SSpinner, SSwitch } from '@sub2api/ui'
import { CLAUDE_MAX_TOKENS, GATEWAY_SETTINGS_RANGES, GATEWAY_TIMEOUT_RANGE, type GatewayNumberSetting, type GatewaySettings, type GatewayTimeoutSetting } from '@/api/types'
import SettingsSaveBar from '@/components/SettingsSaveBar.vue'
import { useSettingsForm } from '@/composables/useSettingsForm'
import { useAuthStore } from '@/stores/auth'
import ClaudeMaxTokensTable from './ClaudeMaxTokensTable.vue'
import { maxTokensMap, maxTokensRows, type MaxTokensRow } from './claudeMaxTokens'

// Gateway settings (GET/PUT /settings/gateway, CONTRACTS §8, §14.4), with the
// conversion settings of CONVERT-MATRIX §6.1 (Claude max_tokens rule, media download cap)
// and the two time limits of plugin answers and plugin converters (0 = no limit).
const { t } = useI18n()
const auth = useAuthStore()
const canManage = computed(() => auth.has('settings:manage'))

type Key = GatewayNumberSetting | GatewayTimeoutSetting
// The form stays flat: the rule's switch and its rows are two fields.
const MAX_TOKENS = 'claude_max_tokens'
const MAX_TOKENS_ON = 'claude_max_tokens_enabled'
type Form = Record<Key, number | null> & { [MAX_TOKENS]: MaxTokensRow[]; [MAX_TOKENS_ON]: boolean }
const DEFAULTS: Required<Omit<GatewaySettings, typeof MAX_TOKENS>> = {
  max_attempts: 3,
  platform_call_timeout_ms: 2000,
  default_hook_timeout_ms: 300,
  platform_hotpath_timeout_ms: 300,
  queue_sticky_max_waiting: 8,
  queue_sticky_wait_seconds: 120,
  queue_fallback_max_waiting: 0,
  queue_fallback_wait_seconds: 0,
  media_download_max_mb: 64,
  max_request_body_mb: 128,
  plugin_answer_idle_timeout_ms: 0,
  converter_call_timeout_ms: 0
}
/**
 * `limit` marks a time limit: 0 is no limit, any other value lies within GATEWAY_TIMEOUT_RANGE.
 * `queue` puts the field in that group of the queue section.
 */
type Queue = 'sticky' | 'fallback'
type Field = { key: Key; unit?: string; limit?: boolean; queue?: Queue }
const fields: Field[] = [
  { key: 'platform_call_timeout_ms', unit: 'ms' },
  { key: 'default_hook_timeout_ms', unit: 'ms' },
  { key: 'platform_hotpath_timeout_ms', unit: 'ms' },
  { key: 'queue_sticky_max_waiting', queue: 'sticky' },
  { key: 'queue_sticky_wait_seconds', unit: 's', queue: 'sticky' },
  { key: 'queue_fallback_max_waiting', queue: 'fallback' },
  { key: 'queue_fallback_wait_seconds', unit: 's', queue: 'fallback' },
  { key: 'max_request_body_mb', unit: 'MB' },
  { key: 'media_download_max_mb', unit: 'MB' },
  { key: 'plugin_answer_idle_timeout_ms', unit: 'ms', limit: true },
  { key: 'converter_call_timeout_ms', unit: 'ms', limit: true }
]
const rowFields = fields.filter((f) => !f.queue)
const queues = (['sticky', 'fallback'] as const).map((queue) => ({ queue, fields: fields.filter((f) => f.queue === queue) }))
const isLimit = (k: Key): k is GatewayTimeoutSetting => fields.some(f => f.key === k && f.limit)
/** The range a value lies in; a time limit may also be 0. */
const rangeOf = (k: Key) => (isLimit(k) ? GATEWAY_TIMEOUT_RANGE : GATEWAY_SETTINGS_RANGES[k])

const { form, loading, saving, dirty, errors, isLoaded, load, save, reset } = useSettingsForm<Form, GatewaySettings>({
  path: '/settings/gateway',
  defaults: {
    ...DEFAULTS,
    [MAX_TOKENS]: maxTokensRows({ [CLAUDE_MAX_TOKENS.fallbackKey]: CLAUDE_MAX_TOKENS.fallback }),
    [MAX_TOKENS_ON]: false
  },
  fromServer: (r) => ({
    ...(Object.fromEntries(fields.map((f) => [f.key, Number(r[f.key] ?? DEFAULTS[f.key])])) as Record<Key, number>),
    [MAX_TOKENS]: maxTokensRows(r[MAX_TOKENS]?.models),
    [MAX_TOKENS_ON]: !!r[MAX_TOKENS]?.enabled
  }),
  // Client-side check for whole numbers only; ranges are enforced by the server (field errors).
  toBody: (f, errs) => {
    const body = {} as GatewaySettings
    for (const { key } of fields) {
      const n = f[key]
      if (n === null || !Number.isInteger(n)) errs[key] = t('settings.gateway.notInteger')
      else body[key] = n
    }
    // The rows are saved, and so checked, while the rule is off too.
    const maxTokens = maxTokensMap(f[MAX_TOKENS])
    if ('error' in maxTokens) errs[MAX_TOKENS] = t(`settings.gateway.maxTokens.errors.${maxTokens.error}`, CLAUDE_MAX_TOKENS)
    else body[MAX_TOKENS] = { enabled: f[MAX_TOKENS_ON], models: maxTokens.map }
    return body
  }
})

function range(f: Field): string {
  const [min, max] = rangeOf(f.key)
  return t(f.limit ? 'settings.gateway.limitRange' : 'settings.gateway.range', { min, max })
}

const description = (f: Field) => `${t(`settings.gateway.hints.${f.key}`)} ${range(f)}`

const inputProps = (f: Field) => ({
  type: 'number' as const,
  step: '1',
  min: f.limit ? 0 : rangeOf(f.key)[0],
  max: rangeOf(f.key)[1],
  suffix: f.unit,
  name: f.key,
  disabled: !canManage.value
})

onMounted(load)
</script>

<template>
  <SSettingsGroup :title="t('settings.gateway.title')" :description="t('settings.gateway.subtitle')" data-testid="gateway-settings">
    <template v-if="canManage" #actions><SettingsSaveBar :dirty="dirty" :saving="saving" :can-manage="canManage" @save="save" @reset="reset" /></template>
    <SSpinner v-if="loading && !isLoaded" block />
    <template v-else>
      <SSettingRow v-for="f in rowFields" :key="f.key" :label="t(`settings.gateway.fields.${f.key}`)" :description="description(f)" :error="errors[f.key]">
        <SInput v-model="form[f.key]" v-bind="inputProps(f)" class="w-full sm:w-48" />
      </SSettingRow>
      <div class="py-3" data-testid="gateway-queue">
        <SSectionTitle tag="h4" class="!mb-0.5" :title="t('settings.gateway.queue.title')" />
        <SHint size="xs">{{ t('settings.gateway.queue.hint') }}</SHint>
      </div>
      <SSettingRow
        v-for="q in queues"
        :key="q.queue"
        :label="t(`settings.gateway.queue.${q.queue}.title`)"
        :description="t(`settings.gateway.queue.${q.queue}.hint`)"
        stacked
        :data-testid="`gateway-queue-${q.queue}`"
      >
        <div class="grid max-w-xl gap-3 sm:grid-cols-2">
          <SField v-for="f in q.fields" :key="f.key" :label="t(`settings.gateway.fields.${f.key}`)" :hint="range(f)" :error="errors[f.key]" size="sm">
            <SInput v-model="form[f.key]" v-bind="inputProps(f)" class="w-full" />
          </SField>
        </div>
      </SSettingRow>
      <SSettingRow
        :label="t('settings.gateway.fields.claude_max_tokens')"
        :description="t('settings.gateway.hints.claude_max_tokens', CLAUDE_MAX_TOKENS)"
      >
        <SSwitch
          v-model="form[MAX_TOKENS_ON]"
          :disabled="!canManage"
          :aria-label="t('settings.gateway.fields.claude_max_tokens')"
          data-testid="gateway-claude-max-tokens-enabled"
        />
      </SSettingRow>
      <!-- Rows that cannot be saved stay in sight after the rule is turned off. -->
      <SSettingRow
        v-if="form[MAX_TOKENS_ON] || errors[MAX_TOKENS]"
        :label="t('settings.gateway.maxTokens.title')"
        :description="t('settings.gateway.maxTokens.hint', CLAUDE_MAX_TOKENS)"
        :error="errors[MAX_TOKENS]"
        stacked
        data-testid="gateway-claude-max-tokens"
      >
        <ClaudeMaxTokensTable v-model="form[MAX_TOKENS]" :disabled="!canManage" :error="!!errors[MAX_TOKENS]" class="max-w-xl" />
      </SSettingRow>
    </template>
  </SSettingsGroup>
</template>
