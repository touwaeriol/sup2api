<script setup lang="ts">
import { computed, ref } from 'vue'
import { SAlert, SBadge, SButton, SCard, SChip, SHint, SInput, SRowAction, SSelect, SSettingRow, SSkeleton, SSwitch, STable, type SelectOption, type TableColumn } from '@sub2api/ui'
import AccountOverrideModal from './AccountOverrideModal.vue'
import GroupRuleModal from './GroupRuleModal.vue'
import {
  accountStatuses,
  canManage,
  clone,
  cronValid,
  errorMessage,
  everyChoices,
  fetchConfig,
  fetchVerifiers,
  normalizeConfig,
  saveConfig,
  scheduleValue,
  setSchedule,
  useCatalog,
  useMcHost,
  useRun,
  type AccountOverride,
  type ConfigBody,
  type GroupRule,
  type ModelCheckConfig,
  type Verifier
} from './host'

// The configuration in three cards: the verifier and default strategy
// (master switch, verifier, the schedule the plugin keeps as a
// platform task, first check on add, automatic disabling of mismatched
// accounts) saved through the bar below; the group rules and the account
// overrides, each saved as soon as its dialog or removal is confirmed
// (PUT /config with the saved strategy, so unsaved strategy edits stay
// a draft).
const host = useMcHost()
const t = host.t
const manage = computed(() => canManage())
const catalog = useCatalog()

const saved = ref<ConfigBody | null>(null)
const draft = ref<ModelCheckConfig | null>(null)
const verifiers = ref<Verifier[]>([])
const error = ref('')
const saving = ref(false)

/** The strategy fields: what the save bar saves. */
const strategyOf = ({ groups: _g, accounts: _a, ...rest }: ModelCheckConfig) => rest

async function load() {
  try {
    const [body, vs] = await Promise.all([fetchConfig(), fetchVerifiers().catch(() => [])])
    verifiers.value = vs
    apply({ ...body, config: normalizeConfig(body?.config) }, true)
    error.value = ''
  } catch (e) {
    error.value = errorMessage(e, t('cfg.loadFailed'))
  }
}
void load()
defineExpose({ reload: () => Promise.all([load(), catalog.reload()]) })

/** Takes a saved configuration; the strategy draft is kept unless `all`. */
function apply(body: ConfigBody, all: boolean) {
  const c = normalizeConfig(body.config)
  saved.value = { ...body, config: c }
  draft.value = all || !draft.value ? clone(c) : { ...clone(c), ...strategyOf(draft.value) }
}

const dirty = computed(() => !!draft.value && !!saved.value && JSON.stringify(strategyOf(draft.value)) !== JSON.stringify(strategyOf(saved.value.config)))
const cronBad = computed(() => draft.value?.schedule_mode === 'cron' && !cronValid(draft.value.cron))

async function put(config: ModelCheckConfig, done: string): Promise<boolean> {
  if (!saved.value) return false
  saving.value = true
  try {
    const body = await saveConfig({ version: saved.value.version, config })
    apply(body, false)
    host.toast(t(done), 'success')
    return true
  } catch (e) {
    host.toast(errorMessage(e, t('actionFailed')), 'error')
    return false
  } finally {
    saving.value = false
  }
}

/** Saves the strategy draft with the saved rules and overrides. */
async function saveStrategy() {
  if (!draft.value || !saved.value || cronBad.value) return
  if (await put({ ...clone(saved.value.config), ...strategyOf(draft.value) }, 'cfg.saved')) draft.value = clone(saved.value.config)
}

function discard() {
  if (saved.value) draft.value = clone(saved.value.config)
}

/** Saves the saved configuration changed by `edit` (rules, overrides). */
function persist(edit: (c: ModelCheckConfig) => void, done = 'cfg.saved') {
  if (!saved.value) return Promise.resolve(false)
  const next = clone(saved.value.config)
  edit(next)
  return put(next, done)
}

// ---- strategy options
// A value the plugin accepts but the console does not offer (another verifier, another period) is listed as is.
const verifierOptions = computed<SelectOption[]>(() => {
  const opts = verifiers.value.map(v => ({ value: v.id, label: host.i18n.text(v.name) }))
  const cur = draft.value?.verifier
  return cur && !opts.some(o => o.value === cur) ? [...opts, { value: cur, label: cur }] : opts
})
const scheduleOptions = computed<SelectOption[]>(() => {
  const opts = ['off', ...everyChoices, 'cron'].map(v => ({ value: v, label: t(`cfg.schedule.${v}`) }))
  const cur = draft.value ? scheduleValue(draft.value) : 'off'
  return opts.some(o => o.value === cur) ? opts : [...opts, { value: cur, label: t('cfg.everyN', { every: cur }) }]
})
const schedule = computed({
  get: () => (draft.value ? scheduleValue(draft.value) : 'off'),
  set: (v: string) => draft.value && setSchedule(draft.value, v)
})

// ---- group rules
const groupRows = computed(() => (saved.value?.config.groups ?? []).map(g => ({ ...g, key: String(g.group_id) })))
const groupColumns = computed<TableColumn[]>(() => [
  { key: 'group', label: t('cfg.groups.col.group'), mobile: 'title' },
  { key: 'scope', label: t('cfg.groups.col.scope'), mobile: 'meta' },
  { key: 'models', label: t('cfg.groups.col.models'), mobile: 'detail', mobileSpan: 2 },
  { key: 'verifier', label: t('cfg.groups.col.verifier'), nowrap: true, mobile: 'meta' },
  { key: 'actions', label: '', align: 'right', nowrap: true }
])
const verifierName = (id?: string) => {
  if (!id) return t('cfg.groups.defaultVerifier')
  const v = verifiers.value.find(x => x.id === id)
  return v ? host.i18n.text(v.name) : id
}

const groupModal = ref({ open: false, rule: null as GroupRule | null })
const openGroup = (rule: GroupRule | null) => (groupModal.value = { open: true, rule })
async function saveGroup(rule: GroupRule) {
  const ok = await persist(c => {
    const i = c.groups.findIndex(g => g.group_id === rule.group_id)
    if (i >= 0) c.groups[i] = rule
    else c.groups.push(rule)
  })
  if (ok) groupModal.value.open = false
}
async function removeGroup(rule: GroupRule) {
  if (!(await host.confirm({ message: t('cfg.groups.removeConfirm', { name: catalog.groupName(rule.group_id) }), confirmText: t('remove'), danger: true }))) return
  await persist(c => (c.groups = c.groups.filter(g => g.group_id !== rule.group_id)))
}

const { busy, run } = useRun(() => undefined)

// ---- account overrides
const accountRows = computed(() =>
  Object.entries(saved.value?.config.accounts ?? {})
    .map(([id, o]) => ({ ...o, id: Number(id), protocols: catalog.account(Number(id))?.native_protocols ?? [] }))
    .sort((a, b) => a.id - b.id)
)
const accountColumns = computed<TableColumn[]>(() => [
  { key: 'account', label: t('cfg.accounts.col.account'), mobile: 'title' },
  { key: 'protocols', label: t('cfg.accounts.col.protocol'), mobile: 'meta' },
  { key: 'mode', label: t('cfg.accounts.col.mode'), nowrap: true, mobile: 'status' },
  { key: 'models', label: t('cfg.accounts.col.models'), mobile: 'detail', mobileSpan: 2 },
  { key: 'actions', label: '', align: 'right', nowrap: true }
])

const overrideModal = ref({ open: false, accountId: 0, override: null as AccountOverride | null })
const openOverride = (id: number, o: AccountOverride | null) => (overrideModal.value = { open: true, accountId: id, override: o })
async function saveOverride(id: number, o: AccountOverride) {
  if (await persist(c => (c.accounts[String(id)] = o))) overrideModal.value.open = false
}
async function removeOverride(id: number) {
  if (!(await host.confirm({ message: t('cfg.accounts.removeConfirm', { name: catalog.accountName(id) }), confirmText: t('remove'), danger: true }))) return
  await persist(c => delete c.accounts[String(id)])
}
</script>

<template>
  <div>
    <SAlert v-if="error" tone="danger">{{ error }}</SAlert>
    <SSkeleton v-else-if="!draft" :rows="6" />
    <template v-else>
      <SAlert v-if="!manage" class="mc-block">{{ t('cfg.readonly') }}</SAlert>

      <SCard :title="t('cfg.strategy.title')" :subtitle="t('cfg.strategy.hint')" class="mc-block">
        <SSettingRow :label="t('cfg.strategy.enabled')" :description="t('cfg.strategy.enabledHint')">
          <SSwitch v-model="draft.enabled" :disabled="!manage" :aria-label="t('cfg.strategy.enabled')" data-testid="mc-enabled" />
        </SSettingRow>
        <SSettingRow :label="t('cfg.strategy.verifier')" :description="t('cfg.strategy.verifierHint')">
          <SSelect v-model="draft.verifier" :options="verifierOptions" :disabled="!manage" :aria-label="t('cfg.strategy.verifier')" />
        </SSettingRow>
        <SSettingRow :label="t('cfg.strategy.schedule')" :description="t('cfg.strategy.scheduleHint')">
          <SSelect v-model="schedule" :options="scheduleOptions" :disabled="!manage" :aria-label="t('cfg.strategy.schedule')" data-testid="mc-schedule" />
          <SInput
            v-if="draft.schedule_mode === 'cron'"
            v-model="draft.cron"
            mono
            :disabled="!manage"
            :error="cronBad"
            :placeholder="t('cfg.strategy.cronPlaceholder')"
            :aria-label="t('cfg.strategy.cron')"
            data-testid="mc-cron"
          />
        </SSettingRow>
        <SHint v-if="draft.schedule_mode === 'cron'" size="xs" :tone="cronBad ? 'danger' : 'muted'" class="mc-row-hint">{{
          t(cronBad ? 'cfg.strategy.cronInvalid' : 'cfg.strategy.cronHint')
        }}</SHint>
        <SSettingRow
          v-for="st in accountStatuses"
          :key="st"
          :label="t(`cfg.statuses.${st}`)"
          :description="t(`cfg.statuses.${st}Hint`)"
        >
          <SSwitch v-model="draft.account_statuses[st]" :disabled="!manage" :aria-label="t(`cfg.statuses.${st}`)" :data-testid="`mc-status-${st}`" />
        </SSettingRow>
        <SSettingRow :label="t('cfg.strategy.triggerOnAdd')" :description="t('cfg.strategy.triggerOnAddHint')">
          <SSwitch v-model="draft.trigger_on_add" :disabled="!manage" :aria-label="t('cfg.strategy.triggerOnAdd')" />
        </SSettingRow>
        <SSettingRow :label="t('cfg.strategy.autoDisable')" :description="t('cfg.strategy.autoDisableHint')">
          <SSwitch v-model="draft.auto_disable_on_mismatch" :disabled="!manage" :aria-label="t('cfg.strategy.autoDisable')" data-testid="mc-auto-disable" />
        </SSettingRow>
      </SCard>

      <SCard :title="t('cfg.groups.title')" :subtitle="t('cfg.groups.hint')" :padded="false" class="mc-block">
        <template v-if="manage" #actions>
          <SButton size="sm" icon="plus" @click="openGroup(null)">{{ t('cfg.groups.add') }}</SButton>
        </template>
        <STable :columns="groupColumns" :rows="groupRows" row-key="key" dense :empty-text="t('cfg.groups.empty')">
          <template #cell-group="{ row }">{{ catalog.groupName(row.group_id) }}</template>
          <template #cell-scope="{ row }">
            <span v-if="row.scope === 'all'">{{ t('cfg.groups.scopeAll') }}</span>
            <span v-else :title="row.account_ids.map((id: number) => catalog.accountName(id)).join(t('sep'))">{{ t('cfg.groups.scopeAccounts', { n: row.account_ids.length }) }}</span>
          </template>
          <template #cell-models="{ row }">
            <span class="mc-chips"><SChip v-for="m in row.models" :key="m" size="xs" class="mc-mono">{{ m }}</SChip></span>
          </template>
          <template #cell-verifier="{ row }">{{ verifierName(row.verifier) }}</template>
          <template #cell-actions="{ row }">
            <span class="mc-row-actions">
              <SRowAction v-if="manage" :label="t('run.now')" :loading="busy === `g${row.group_id}`" @click="run({ group_id: row.group_id }, `g${row.group_id}`)" />
              <SRowAction v-if="manage" :label="t('edit')" @click="openGroup(row)" />
              <SRowAction v-if="manage" tone="danger" :label="t('remove')" @click="removeGroup(row)" />
            </span>
          </template>
        </STable>
      </SCard>

      <SCard :title="t('cfg.accounts.title')" :subtitle="t('cfg.accounts.hint')" :padded="false" class="mc-block">
        <template v-if="manage" #actions>
          <SButton size="sm" icon="plus" @click="openOverride(0, null)">{{ t('cfg.accounts.add') }}</SButton>
        </template>
        <STable :columns="accountColumns" :rows="accountRows" row-key="id" dense :empty-text="t('cfg.accounts.empty')">
          <template #cell-account="{ row }">{{ catalog.accountName(row.id) }}</template>
          <template #cell-protocols="{ row }">
            <span class="mc-chips"><SBadge v-for="p in row.protocols" :key="p" size="xs" tone="gray" class="mc-mono">{{ p }}</SBadge></span>
          </template>
          <template #cell-mode="{ row }">
            <SBadge :tone="row.mode === 'exempt' ? 'gray' : 'primary'" size="xs">{{ t(`mode.${row.mode}`) }}</SBadge>
          </template>
          <template #cell-models="{ row }">
            <span v-if="row.mode === 'custom'" class="mc-chips"><SChip v-for="m in row.models" :key="m" size="xs" class="mc-mono">{{ m }}</SChip></span>
            <span v-else class="mc-muted">—</span>
          </template>
          <template #cell-actions="{ row }">
            <span class="mc-row-actions">
              <SRowAction v-if="manage" :label="t('edit')" @click="openOverride(row.id, row)" />
              <SRowAction v-if="manage" tone="danger" :label="t('cfg.accounts.remove')" @click="removeOverride(row.id)" />
            </span>
          </template>
        </STable>
      </SCard>

      <div v-if="manage && dirty" class="mc-savebar" role="region" :aria-label="t('save')">
        <SHint v-if="cronBad" tone="danger" class="mc-savebar-text">{{ t('cfg.strategy.cronInvalid') }}</SHint>
        <p v-else class="mc-savebar-text" aria-live="polite">{{ t('cfg.unsaved') }}</p>
        <div class="mc-savebar-actions">
          <SButton :disabled="saving" @click="discard">{{ t('discard') }}</SButton>
          <SButton variant="primary" icon="check" :loading="saving" :disabled="cronBad" data-testid="mc-save" @click="saveStrategy">{{ t('save') }}</SButton>
        </div>
      </div>

      <GroupRuleModal
        v-model:open="groupModal.open"
        :rule="groupModal.rule"
        :taken="groupRows.map(g => g.group_id)"
        :verifiers="verifiers"
        :saving="saving"
        @save="saveGroup"
      />
      <AccountOverrideModal
        v-model:open="overrideModal.open"
        :account-id="overrideModal.accountId"
        :override="overrideModal.override"
        :taken="accountRows.map(a => a.id)"
        :saving="saving"
        @save="saveOverride"
      />
    </template>
  </div>
</template>
