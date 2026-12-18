<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { SAlert, SBadge, SButton, SCard, SDateTime, SField, SHint, SRadioGroup, SRowAction, STable, useAutoRefresh, type SelectOption, type TableColumn } from '@sub2api/ui'
import HistoryPanel from './HistoryPanel.vue'
import ModelPicker from './ModelPicker.vue'
import ProbCell from './ProbCell.vue'
import {
  canManage,
  emptyStats,
  errorMessage,
  fetchConfig,
  fetchResults,
  resultKey,
  saveOverride,
  stateTone,
  unixDate,
  useCatalog,
  useMcHost,
  useRun,
  type AccountOverride,
  type OverrideChoice,
  type Result,
  type Stats
} from './host'

// account.detail.tabs slot: the verification of one account. A summary
// line (fingerprint M/T matched, where its models come from), a run of all
// its models, and an inline panel setting its own models: follow its
// groups' rules, verify the models ticked, or exempt it (PUT
// /accounts/override, then everything reloads). Below, each model with its
// result, the highest-probability model and Top-3, the reference data,
// and a rerun; under them the recent verification details (HistoryPanel),
// read again whenever the results reload.
const props = defineProps<{ account: { id: number; name?: string } }>()
const host = useMcHost()
const t = host.t
const manage = computed(() => canManage())
const catalog = useCatalog()

const rows = ref<Array<Result & { key: string }>>([])
const stats = ref<Stats>(emptyStats())
/** undefined: the configuration could not be read; null: no override. */
const override = ref<AccountOverride | null | undefined>(null)
const loading = ref(false)
const error = ref('')
/** Bumped by every load: an open HistoryPanel reads again. */
const stamp = ref(0)

async function load() {
  const id = props.account.id
  loading.value = true
  try {
    const [r, cfg] = await Promise.all([fetchResults({ account_id: String(id), page_size: 200 }), fetchConfig().catch(() => null)])
    if (props.account.id !== id) return
    rows.value = r.items.map(x => ({ ...x, key: resultKey(x) }))
    stats.value = r.stats
    stamp.value++
    override.value = cfg ? (cfg.config?.accounts?.[String(id)] ?? null) : undefined
    error.value = ''
  } catch (e) {
    if (props.account.id === id) error.value = errorMessage(e, t('status.loadFailed'))
  } finally {
    if (props.account.id === id) loading.value = false
  }
}
watch(() => props.account.id, load, { immediate: true })
useAutoRefresh(load, () => (stats.value.running > 0 ? 10_000 : 0))

const sourceKey = computed(() => {
  const o = override.value
  if (o?.mode === 'exempt') return 'exempt'
  if (o?.mode === 'custom') return 'custom'
  if (!stats.value.total) return 'none'
  // Without the configuration (unreadable) the results tell where the models come from.
  return o === undefined && rows.value.some(r => r.source === 'account') ? 'custom' : 'follow'
})

// ---- the inline panel
const panel = reactive({ open: false, mode: 'follow' as OverrideChoice, models: [] as string[], saving: false })
const candidates = computed(() => catalog.account(props.account.id)?.inspectable_models ?? [])
const modeOptions = computed<SelectOption[]>(() => (['follow', 'custom', 'exempt'] as const).map(v => ({ value: v, label: t(`mode.${v}`) })))

function togglePanel() {
  if (!panel.open) {
    const o = override.value
    Object.assign(panel, { mode: o?.mode ?? 'follow', models: [...(o?.models ?? rows.value.map(r => r.model))] })
  }
  panel.open = !panel.open
}

async function savePanel() {
  if (panel.mode === 'custom' && !panel.models.length) {
    host.toast(t('groupModal.needModels'), 'warning')
    return
  }
  panel.saving = true
  try {
    const body = await saveOverride({ account_id: props.account.id, mode: panel.mode, ...(panel.mode === 'custom' ? { models: [...panel.models] } : {}) })
    override.value = body?.override ?? null
    host.toast(t('acct.saved'), 'success')
    panel.open = false
    await load()
  } catch (e) {
    host.toast(errorMessage(e, t('actionFailed')), 'error')
  } finally {
    panel.saving = false
  }
}

// ---- runs and the table
const { busy, run } = useRun(load)
const runAll = () => run({ account_ids: [props.account.id] }, 'all')
const runRow = (r: Result) => run({ account_ids: [r.account_id], models: [r.model] }, resultKey(r))

const columns = computed<TableColumn[]>(() => [
  { key: 'model', label: t('status.col.model'), nowrap: true, mobile: 'title' },
  { key: 'state', label: t('status.col.state'), nowrap: true, mobile: 'status' },
  { key: 'top', label: t('status.col.top'), mobile: 'detail', mobileSpan: 2 },
  { key: 'checked_at', label: t('status.col.checked'), nowrap: true, mobile: 'meta' },
  ...(manage.value ? [{ key: 'actions', label: '', align: 'right' as const, nowrap: true }] : [])
])
</script>

<template>
  <div>
    <div class="mc-acct-summary">
      <span class="mc-acct-summary-text">
        <SBadge :tone="stats.mismatched ? 'danger' : stats.total && stats.matched === stats.total ? 'success' : 'gray'" size="sm" data-testid="mc-tab-summary">
          {{ t('acct.summary', { m: stats.matched, t: stats.total }) }}
        </SBadge>
        <span v-if="stats.mismatched || stats.pending" class="mc-muted">{{ t('acct.detail', { x: stats.mismatched, y: stats.pending }) }}</span>
        <span class="mc-muted">·</span>
        <span>{{ t('acct.source', { v: t(`acct.sources.${sourceKey}`) }) }}</span>
      </span>
      <span class="mc-acct-summary-actions">
        <SButton v-if="manage" size="sm" icon="settings" :aria-expanded="panel.open" data-testid="mc-configure" @click="togglePanel">{{ t(panel.open ? 'acct.collapse' : 'acct.configure') }}</SButton>
        <SButton v-if="manage" size="sm" variant="primary" icon="play" :loading="busy === 'all'" :disabled="!stats.total" data-testid="mc-run-account" @click="runAll">{{ t('acct.runAll') }}</SButton>
      </span>
    </div>

    <SCard v-if="panel.open" class="mc-block" :title="t('acct.panelTitle')" variant="flat">
      <div class="mc-form">
        <SField :label="t('overrideModal.mode')">
          <SRadioGroup v-model="panel.mode" :options="modeOptions" data-testid="mc-panel-mode" />
        </SField>
        <SField v-if="panel.mode === 'custom'" :label="t('groupModal.models')">
          <ModelPicker v-model="panel.models" :candidates="candidates" addable />
        </SField>
        <SHint v-else size="xs">{{ t(panel.mode === 'exempt' ? 'overrideModal.exemptHint' : 'acct.followHint') }}</SHint>
      </div>
      <template #footer>
        <SButton @click="panel.open = false">{{ t('cancel') }}</SButton>
        <SButton variant="primary" :loading="panel.saving" data-testid="mc-panel-save" @click="savePanel">{{ t('acct.save') }}</SButton>
      </template>
    </SCard>

    <SAlert v-if="error" tone="danger" class="mc-block">{{ error }}</SAlert>

    <STable :columns="columns" :rows="rows" row-key="key" :loading="loading" dense :empty-text="t(sourceKey === 'exempt' ? 'acct.emptyExempt' : 'acct.empty')">
      <template #cell-model="{ row }"><span class="mc-mono">{{ row.model }}</span></template>
      <template #cell-state="{ row }">
        <SBadge :tone="stateTone(row.state)" size="xs" dot>{{ t(`state.${row.state}`) }}</SBadge>
      </template>
      <template #cell-top="{ row }"><ProbCell :row="row" /></template>
      <template #cell-checked_at="{ row }">
        <SDateTime :value="unixDate(row.checked_at)" mode="relative" :empty="t('status.never')" />
      </template>
      <template #cell-actions="{ row }">
        <SRowAction :label="t(row.checked_at ? 'run.retest' : 'run.now')" :loading="busy === resultKey(row)" :disabled="row.state === 'running'" @click="runRow(row)" />
      </template>
    </STable>

    <HistoryPanel v-if="stats.total" :account-id="account.id" :stamp="stamp" />
  </div>
</template>
