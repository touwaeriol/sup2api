<script setup lang="ts">
// Native account form of the codex plugin (manifest accountTypes[].form
// {mode: "native", component: "CodexAuthForm"}). The account editor mounts it
// with the §23.5 props (nativeAccountFormProps) and calls validate() before
// saving. Every call of a login (start, each poll, the exchange) asks
// proxyTicket for the form's current proxy choice, so each request to OpenAI
// leaves through the proxy the form names at that moment.
//
// - The flow of the account type is shown (codex_device: device code,
//   codex_oauth: Sign in with Codex), under the personal-use notice
//   (UsageNotice: own use only, with links to OpenAI's terms).
// - A finished flow writes the credentials it returned into v-model.
// - Editing: the current email / plan / expiry and "Re-authorize". Until a
//   re-authorization finishes v-model is left as loaded, so the masked
//   sensitive fields go back as "******" and the core keeps the stored tokens.
// - Upstream identity: "Global settings" (`user_agent = ""`, `originator = ""`)
//   or "Dedicated preset" (`UserAgentPresetPicker`, which auto-generates both
//   `user_agent` and `originator` for official Codex Desktop and CLI presets),
//   kept across re-authorizations; plus `installation_id` (a UUIDv4 pre-filled
//   on create and kept across re-authorizations). Every call of a login sends
//   the current client headers too.
import { computed, nextTick, onScopeDispose, ref, watch } from 'vue'
import {
  nativeAccountFormProps,
  SAlert,
  SBadge,
  SButton,
  SCredentialForm,
  SDescItem,
  SDescriptions,
  SField,
  SHint,
  SInput,
  SSegmented,
  useCredentialForm,
  type Rule,
  type SelectOption
} from '@sub2api/ui'
import {
  fetchAutomationDefaults,
  summarizeAutomation,
  useCodexHost,
  type AutoMode,
  type AutomationDefaults,
  type CodexCredentials,
  type CreditsSnapshot,
  type ThresholdDir
} from './host'
import {
  AGENT_FIELDS,
  AUTOMATION_FIELDS,
  agentOf,
  FLOW_OF,
  generateUUIDv4,
  hasAccessToken,
  mergeCredentials,
  revertAuthorizedCredentials,
  summarize
} from './flow'
import {
  autoCreditsFormHint,
  automationOf,
  autoResetFormHint,
  cachedAutomationDefaults,
  creditsSnapshotText,
  formatDays,
  resolveEffectivePolicy,
  setAccountAutomation,
  setAutomationDefaults
} from './automation'
import { HEADER_VALUE, linuxUserAgentRule, UUID_V4 } from './settings'
import { type PresetIdentity } from './presets/catalog'
import { defaultPresetIdentity } from './presets/selector'
import DeviceFlow from './DeviceFlow.vue'
import OAuthFlow from './OAuthFlow.vue'
import UsageNotice from './UsageNotice.vue'
import UserAgentPresetPicker from './UserAgentPresetPicker.vue'
import CodexSubscriptionExpiry from './CodexSubscriptionExpiry.vue'
import { planLabel as planOf, subscriptionOf } from './subscription'

const props = defineProps(nativeAccountFormProps)
const emit = defineEmits<{ (e: 'update:modelValue', value: Record<string, unknown>): void }>()
const host = useCodexHost()
const t = host.t

/** A client header the plugin would refuse: a control character but tab; user_agent must also name Linux when non-empty. */
const agentRule: Rule = { pattern: HEADER_VALUE, message: () => t('agent.invalid') }
const userAgentRule: Rule = linuxUserAgentRule(() => t('agent.invalid'), () => t('agent.notLinux'))
/** installation_id: empty (the plugin fills it in) or a UUIDv4 (Go: codex.isUUIDv4). */
const installationRule: Rule = {
  validator: (v) => {
    const s = typeof v === 'string' ? v : ''
    if (!s.trim()) return true
    if (!HEADER_VALUE.test(s)) return t('agent.invalid')
    return UUID_V4.test(s.trim()) || t('agent.invalidUuid')
  }
}
/** auto_reset_days: optional (empty inherits global default), or a finite number in [0, 7]. */
const autoResetDaysRule: Rule = {
  validator: (v) => {
    if (v === undefined || v === null || v === '') return true
    if (typeof v === 'string' && !v.trim()) return true
    const n = typeof v === 'number' ? v : Number(v)
    return (Number.isFinite(n) && n >= 0 && n <= 7) || t('automation.invalidDays')
  }
}
const form = useCredentialForm(props, emit, {
  rules: {
    ...Object.fromEntries(AGENT_FIELDS.map((k) => [k, agentRule])),
    user_agent: userAgentRule,
    installation_id: installationRule,
    auto_reset_days: autoResetDaysRule
  }
})
// Claim user_agent & originator and automation fields so server/local validation errors show inside their own panels.
const releaseUA = form.claim('user_agent', () => t('agent.title'))
const releaseOrig = form.claim('originator', () => t('agent.title'))
const releaseAuto = AUTOMATION_FIELDS.map((k) => form.claim(k, () => t('automation.panelTitle')))
onScopeDispose(() => {
  releaseUA()
  releaseOrig()
  for (const r of releaseAuto) r()
})

// CONTRACTS §23.5: the editor always passes accountType and proxyTicket.
const type = computed(() => props.accountType!.type)
const flow = computed(() => FLOW_OF[type.value])
const editing = computed(() => props.mode === 'edit')

/** Pre-generated UUID v4 in create mode so the Installation ID input is immediately populated before login. */
const prefillInstallationId = ref('')

function initModelWithInstallationId(raw: Record<string, unknown> | null | undefined): Record<string, unknown> {
  const base: Record<string, unknown> = { ...(raw || {}) }
  if (props.mode !== 'create') {
    prefillInstallationId.value = typeof base.installation_id === 'string' ? base.installation_id : ''
    return base
  }
  const cur = typeof base.installation_id === 'string' ? base.installation_id.trim() : ''
  if (!('installation_id' in base) || !cur) {
    const generated = generateUUIDv4()
    prefillInstallationId.value = generated
    const next = { ...base, installation_id: generated }
    emit('update:modelValue', next)
    return next
  }
  prefillInstallationId.value = cur
  return base
}

/** v-model as the editor loaded it (edit: the masked credentials; create: pre-filled installation_id), restored when a re-authorization is undone. */
const original = ref<Record<string, unknown>>(initModelWithInstallationId(props.modelValue))
/** Credentials a flow returned in this form. */
const fresh = ref<CodexCredentials | null>(null)
const reauthOpen = ref(false)
const flowBusy = ref(false)
const localError = ref('')
const root = ref<HTMLElement>()

const effectiveModel = computed<Record<string, unknown>>(() => {
  const mv = props.modelValue || {}
  if (props.mode === 'create' && !('installation_id' in mv) && prefillInstallationId.value) {
    return { ...mv, installation_id: prefillInstallationId.value }
  }
  return mv
})

const installationIdValue = computed(() =>
  typeof effectiveModel.value.installation_id === 'string' ? effectiveModel.value.installation_id : ''
)

// Another account, or another auth method picked while creating (the editor
// resets the credentials then): start over.
watch(
  () => [props.account?.id, type.value] as const,
  () => {
    original.value = initModelWithInstallationId(props.modelValue)
    fresh.value = null
    reauthOpen.value = false
    flowBusy.value = false
    localError.value = ''
    form.clearValidate()
  }
)
// The editor cleared the credentials under us (e.g. reopened for a new account).
let pendingEmittedModel: Record<string, unknown> | null = null
watch(
  () => props.modelValue,
  (v) => {
    pendingEmittedModel = null
    if (fresh.value && !hasAccessToken(v)) fresh.value = null
    if (props.mode === 'create' && v && !('installation_id' in v) && Object.keys(v).length === 0) {
      original.value = initModelWithInstallationId(v)
      return
    }
    if (v && 'installation_id' in v) {
      prefillInstallationId.value = typeof v.installation_id === 'string' ? v.installation_id : ''
    }
  }
)

const current = computed(() => summarize(original.value))
const hasCurrent = computed(() => editing.value && hasAccessToken(original.value))
/** The flow is shown: creating without fresh tokens, or re-authorizing. */
const showFlow = computed(() => !fresh.value && (!hasCurrent.value || reauthOpen.value))
const freshSummary = computed(() => summarize(fresh.value as Record<string, unknown> | null))

const planLabel = (plan: string) => planOf(t, plan)
/** The stored plan and billing-period end (non-sensitive credential fields), enriched with cached verified_at when known. */
const currentSubscription = computed(() => ({
  plan: current.value.plan,
  active_until: current.value.activeUntil,
  ...(props.account?.id ? { verified_at: subscriptionOf(props.account.id)?.verified_at } : {})
}))

// ------------------------------------------------------------------ automation policy & preview

const automationDefaults = ref<AutomationDefaults>(cachedAutomationDefaults())
const accountCredits = ref<CreditsSnapshot | null>(null)

async function loadAccountAutomation(id: number | undefined) {
  accountCredits.value = id ? (automationOf(id)?.credits ?? null) : null
  if (host.can?.('codex:view') !== true) return
  if (!id) {
    try {
      const d = await fetchAutomationDefaults()
      if (d) {
        setAutomationDefaults(d)
        automationDefaults.value = cachedAutomationDefaults()
      }
    } catch {
      // Silent fallback to built-in / cached defaults.
    }
    return
  }
  try {
    const res = await summarizeAutomation([id], false)
    if (res?.defaults) {
      setAutomationDefaults(res.defaults)
      automationDefaults.value = cachedAutomationDefaults()
    }
    const summary = res?.accounts?.[String(id)]
    if (summary) setAccountAutomation(id, summary)
    if (props.account?.id === id) accountCredits.value = summary?.credits ?? null
  } catch {
    // Silent fallback when summary cache is unreachable.
  }
}

watch(
  () => props.account?.id,
  (id) => {
    void loadAccountAutomation(id)
  },
  { immediate: true }
)

const effectivePolicy = computed(() => resolveEffectivePolicy(effectiveModel.value, automationDefaults.value))
const autoModeOptions = computed<SelectOption[]>(() => [
  { value: 'inherit', label: t('automation.modeInherit') },
  { value: 'on', label: t('automation.modeOn') },
  { value: 'off', label: t('automation.modeOff') }
])
const thresholdDirOptions = computed<SelectOption[]>(() => [
  { value: 'gte', label: t('automation.dirGte') },
  { value: 'lte', label: t('automation.dirLte') }
])
const autoResetDaysInput = computed<string | number | null>(() => {
  const raw = effectiveModel.value.auto_reset_days
  return raw === undefined || raw === null || raw === '' ? null : (raw as string | number)
})
const autoResetDaysPlaceholder = computed(() =>
  t('automation.daysPlaceholder', { days: formatDays(automationDefaults.value.auto_reset_days) })
)
const autoResetHintText = computed(() => autoResetFormHint(t, effectivePolicy.value))
const autoCreditsHintText = computed(() => autoCreditsFormHint(t, effectivePolicy.value, accountCredits.value))
const automationError = computed(
  () =>
    form.error('auto_reset_mode') ||
    form.error('auto_reset_threshold_dir') ||
    (effectivePolicy.value.auto_reset_mode !== 'on' ? form.error('auto_reset_days') : undefined) ||
    form.error('auto_credits_mode')
)

function formatTime(ms: number | null): string {
  return ms ? host.i18n.formatDateTime(ms) : t('current.unknown')
}

function onBusy(busy: boolean) {
  flowBusy.value = busy
  // A flow started after a refused save: the hint has been read.
  if (busy) localError.value = ''
}

function onAuthorized(creds: CodexCredentials) {
  fresh.value = creds
  flowBusy.value = false
  localError.value = ''
  const merged = mergeCredentials(effectiveModel.value, creds, { keepExistingAgent: editing.value })
  if (typeof merged.installation_id === 'string') {
    prefillInstallationId.value = merged.installation_id
  }
  emit('update:modelValue', merged)
}

/** Throws the fresh tokens away and shows the flow again. */
function again() {
  const prevFresh = fresh.value
  fresh.value = null
  localError.value = ''
  emit('update:modelValue', revertAuthorizedCredentials(original.value, effectiveModel.value, prevFresh))
  reauthOpen.value = editing.value && hasCurrent.value
}

/** The account's own client headers as the form holds them now. */
const agent = computed(() => agentOf(effectiveModel.value))
const agentError = computed(() => form.error('user_agent') || form.error('originator'))

type AgentConfigMode = 'global' | 'dedicated'
const agentMode = computed<AgentConfigMode>(() =>
  agent.value.user_agent.trim() === '' && agent.value.originator.trim() === '' ? 'global' : 'dedicated'
)
const agentModeOptions = computed<SelectOption[]>(() => [
  { value: 'global', label: t('agent.modeGlobal') },
  { value: 'dedicated', label: t('agent.modeDedicated') }
])

const pinVersion = computed(() => effectiveModel.value.pin_user_agent_version === true)

function currentModelForEmit(): Record<string, unknown> {
  return pendingEmittedModel ?? effectiveModel.value
}

function emitModelUpdate(next: Record<string, unknown>) {
  pendingEmittedModel = next
  emit('update:modelValue', next)
}

function setPinVersion(pinned: boolean) {
  const next: Record<string, unknown> = { ...currentModelForEmit() }
  if (pinned) {
    next.pin_user_agent_version = true
  } else {
    delete next.pin_user_agent_version
  }
  emitModelUpdate(next)
}

function setIdentity(next: PresetIdentity, clearPin = false) {
  const nextModel: Record<string, unknown> = {
    ...currentModelForEmit(),
    user_agent: next.userAgent,
    originator: next.originator
  }
  if (clearPin || (next.userAgent.trim() === '' && next.originator.trim() === '')) {
    delete nextModel.pin_user_agent_version
  }
  emitModelUpdate(nextModel)
  form.clearValidate(['user_agent', 'originator'])
}

function onSelectAgentMode(raw: SelectOption['value']) {
  const nextMode = raw === 'dedicated' ? 'dedicated' : 'global'
  if (nextMode === 'global') {
    setIdentity({ userAgent: '', originator: '' }, true)
    return
  }
  if (agent.value.user_agent.trim() === '' && agent.value.originator.trim() === '') {
    setIdentity(defaultPresetIdentity())
  }
}

function setInstallationId(v: string) {
  prefillInstallationId.value = v
  form.set('installation_id', v)
}

function regenerateInstallationId() {
  const next = generateUUIDv4()
  prefillInstallationId.value = next
  emit('update:modelValue', { ...effectiveModel.value, installation_id: next })
  form.clearValidate('installation_id')
}

function onSelectAutoResetMode(raw: SelectOption['value']) {
  const mode: AutoMode = raw === 'on' || raw === 'off' ? raw : 'inherit'
  const next: Record<string, unknown> = { ...currentModelForEmit() }
  if (mode === 'inherit') {
    delete next.auto_reset_mode
    delete next.auto_reset_threshold_dir
    delete next.auto_reset_days
  } else if (mode === 'off') {
    next.auto_reset_mode = 'off'
    delete next.auto_reset_threshold_dir
    delete next.auto_reset_days
  } else {
    next.auto_reset_mode = 'on'
  }
  emitModelUpdate(next)
  form.clearValidate(['auto_reset_mode', 'auto_reset_threshold_dir', 'auto_reset_days'])
}

function onSelectAutoResetDir(raw: SelectOption['value']) {
  const dir: ThresholdDir = raw === 'lte' ? 'lte' : 'gte'
  const next: Record<string, unknown> = {
    ...currentModelForEmit(),
    auto_reset_mode: 'on',
    auto_reset_threshold_dir: dir
  }
  emitModelUpdate(next)
  form.clearValidate('auto_reset_threshold_dir')
}

function onUpdateAutoResetDays(raw: string | number | FileList | null) {
  const next: Record<string, unknown> = { ...currentModelForEmit(), auto_reset_mode: 'on' }
  if (raw === null || raw === undefined || raw === '' || (typeof raw === 'string' && !raw.trim())) {
    delete next.auto_reset_days
    emitModelUpdate(next)
    form.clearValidate('auto_reset_days')
    return
  }
  next.auto_reset_days = typeof raw === 'number' ? raw : Number(raw)
  emitModelUpdate(next)
}

function onSelectAutoCreditsMode(raw: SelectOption['value']) {
  const mode: AutoMode = raw === 'on' || raw === 'off' ? raw : 'inherit'
  const next: Record<string, unknown> = { ...currentModelForEmit() }
  if (mode === 'inherit') {
    delete next.auto_credits_mode
  } else {
    next.auto_credits_mode = mode
  }
  emitModelUpdate(next)
  form.clearValidate('auto_credits_mode')
}

function openReauth() {
  reauthOpen.value = true
  localError.value = ''
}

function cancelReauth() {
  reauthOpen.value = false
  flowBusy.value = false
}

async function validate(): Promise<boolean> {
  if (hasAccessToken(props.modelValue)) {
    localError.value = ''
    return form.validate()
  }
  localError.value = t(flowBusy.value ? 'validate.inProgress' : 'validate.required')
  await nextTick()
  root.value?.scrollIntoView?.({ block: 'nearest', behavior: 'smooth' })
  return false
}

defineExpose({ validate })
</script>

<template>
  <div ref="root" data-testid="codex-auth-form" :data-type="type" :data-mode="mode">
    <SCredentialForm :form="form">
      <!-- Editing: what the account holds now -->
      <div v-if="hasCurrent && !fresh" class="cx-panel" data-testid="codex-current">
        <div class="cx-panel-head">
          <span class="cx-title">{{ t('current.title') }}</span>
          <SBadge v-if="current.plan" tone="accent" size="xs">{{ planLabel(current.plan) }}</SBadge>
        </div>
        <SDescriptions dense label-width="8rem">
          <SDescItem :label="t('current.email')" :value="current.email || t('current.unknown')" />
          <SDescItem :label="t('current.expires')">
            <span class="cx-num">{{ formatTime(current.expiresAt) }}</span>
            <span v-if="current.expiresAt && current.expiresAt < Date.now()" class="cx-muted cx-ml">{{ t('current.expired') }}</span>
          </SDescItem>
          <SDescItem :label="t('subscription.until')">
            <CodexSubscriptionExpiry :sub="currentSubscription" />
          </SDescItem>
          <SDescItem v-if="current.accountId" :label="t('current.accountId')" :value="current.accountId" mono />
        </SDescriptions>
        <div class="cx-actions">
          <SButton v-if="!reauthOpen" size="sm" icon="refresh" data-testid="codex-reauth" @click="openReauth">{{ t('current.reauth') }}</SButton>
          <SButton v-else size="sm" variant="ghost" data-testid="codex-reauth-cancel" @click="cancelReauth">{{ t('current.cancelReauth') }}</SButton>
        </div>
        <SHint size="xs">{{ reauthOpen ? t('current.reauthHint') : t('current.kept') }}</SHint>
      </div>

      <!-- A flow finished: the new tokens are in v-model -->
      <SAlert v-if="fresh" tone="success" :title="hasCurrent ? t('done.titleReauth') : t('done.title')" data-testid="codex-authorized">
        <span v-if="freshSummary.email" class="cx-break" data-testid="codex-authorized-email">{{ freshSummary.plan ? t('done.detail', { email: freshSummary.email, plan: planLabel(freshSummary.plan) }) : freshSummary.email }}</span>
        <span v-else>{{ t('done.noEmail') }}</span>
        <span v-if="freshSummary.expiresAt" class="cx-sub cx-num">{{ t('current.expires') }}: {{ formatTime(freshSummary.expiresAt) }}</span>
        <template #actions>
          <SButton size="sm" variant="ghost" icon="refresh" data-testid="codex-again" @click="again">{{ t('done.again') }}</SButton>
        </template>
      </SAlert>

      <!-- The flow: creating, or re-authorizing -->
      <template v-if="showFlow">
        <UsageNotice />
        <DeviceFlow v-if="flow === 'device'" :key="`device-${type}`" :proxy-ticket="proxyTicket!" :agent="agent" @authorized="onAuthorized" @busy="onBusy" />
        <OAuthFlow v-else-if="flow === 'oauth'" :key="`oauth-${type}`" :proxy-ticket="proxyTicket!" :agent="agent" @authorized="onAuthorized" @busy="onBusy" />
      </template>

      <!-- Upstream identity & Installation ID -->
      <div class="cx-panel" data-testid="codex-agent">
        <div class="cx-panel-head cx-panel-head--between">
          <span class="cx-title">{{ t('agent.title') }}</span>
          <SSegmented
            :model-value="agentMode"
            :options="agentModeOptions"
            :aria-label="t('agent.title')"
            size="sm"
            data-testid="codex-agent-mode"
            @update:model-value="onSelectAgentMode"
          />
        </div>

        <SHint v-if="agentMode === 'global'" size="xs" data-testid="codex-agent-global-hint">
          {{ t('agent.globalHint') }}
        </SHint>

        <UserAgentPresetPicker
          v-else
          :key="`${account?.id ?? 'new'}-${type}`"
          :user-agent="agent.user_agent"
          :originator="agent.originator"
          :pin-version="pinVersion"
          allow-pin
          testid-prefix="codex-ua"
          @change="setIdentity"
          @update:pin-version="setPinVersion"
        />

        <SAlert v-if="agentError" tone="danger" dense data-testid="codex-agent-error">{{ agentError }}</SAlert>

        <SField prop="installation_id" :label="t('agent.installationId')" :hint="t('agent.installationIdHint')" size="sm">
          <div class="cx-link-row">
            <SInput :model-value="installationIdValue" mono class="cx-grow" autocomplete="off" spellcheck="false" placeholder="550e8400-e29b-41d4-a716-446655440000" data-testid="codex-installation-id" @update:model-value="setInstallationId(String($event ?? ''))" />
            <SButton size="sm" variant="secondary" icon="refresh" data-testid="codex-installation-id-regenerate" @click="regenerateInstallationId">{{ t('agent.regenerateInstallationId') }}</SButton>
          </div>
        </SField>
      </div>

      <!-- Quota & Credits Automation Overrides -->
      <div class="cx-panel" data-testid="codex-automation">
        <div class="cx-panel-head cx-panel-head--between">
          <span class="cx-title">{{ t('automation.panelTitle') }}</span>
          <SBadge v-if="accountCredits" size="xs" tone="gray" class="cx-num" data-testid="codex-auto-credits-snapshot">
            {{ creditsSnapshotText(t, accountCredits) }}
          </SBadge>
        </div>

        <div class="cx-auto-block">
          <div class="cx-panel-head cx-panel-head--between">
            <span class="cx-auto-label">{{ t('automation.autoResetTitle') }}</span>
            <SSegmented
              :model-value="effectivePolicy.auto_reset_mode"
              :options="autoModeOptions"
              :aria-label="t('automation.autoResetTitle')"
              size="sm"
              data-testid="codex-auto-reset-mode"
              @update:model-value="onSelectAutoResetMode"
            />
          </div>

          <SField v-if="effectivePolicy.auto_reset_mode === 'on'" prop="auto_reset_days" size="sm">
            <div class="cx-threshold-row">
              <SSegmented
                :model-value="effectivePolicy.effective_threshold_dir"
                :options="thresholdDirOptions"
                :aria-label="t('settings.autoResetThreshold')"
                size="sm"
                data-testid="codex-auto-reset-dir"
                @update:model-value="onSelectAutoResetDir"
              />
              <SInput
                :model-value="autoResetDaysInput"
                type="number"
                size="sm"
                class="cx-days-input cx-num"
                :min="0"
                :max="7"
                :step="0.5"
                :placeholder="autoResetDaysPlaceholder"
                :suffix="t('automation.daysUnit')"
                data-testid="codex-auto-reset-days"
                @update:model-value="onUpdateAutoResetDays"
              />
            </div>
          </SField>

          <SHint size="xs" data-testid="codex-auto-reset-hint">{{ autoResetHintText }}</SHint>
        </div>

        <div class="cx-divider" />

        <div class="cx-auto-block">
          <div class="cx-panel-head cx-panel-head--between">
            <span class="cx-auto-label">{{ t('automation.autoCreditsTitle') }}</span>
            <SSegmented
              :model-value="effectivePolicy.auto_credits_mode"
              :options="autoModeOptions"
              :aria-label="t('automation.autoCreditsTitle')"
              size="sm"
              data-testid="codex-auto-credits-mode"
              @update:model-value="onSelectAutoCreditsMode"
            />
          </div>

          <SHint size="xs" data-testid="codex-auto-credits-hint">{{ autoCreditsHintText }}</SHint>
        </div>

        <SAlert v-if="automationError" tone="danger" dense data-testid="codex-automation-error">{{ automationError }}</SAlert>
      </div>

      <SAlert v-if="localError" tone="danger" dense data-testid="codex-validate-error">{{ localError }}</SAlert>
    </SCredentialForm>
  </div>
</template>
