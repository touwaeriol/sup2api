<script setup lang="ts">
// Native account form of the codex plugin (manifest accountTypes[].form {mode: "native", component: "CodexAuthForm"}).
// It keeps the credentials to save: those of a fresh authorization (CodexAuthPanel) or the stored ones, with the client
// identity and the automation policy, which are edited without authorizing again.
import { computed, nextTick, ref, watch } from 'vue'
import { nativeAccountFormProps, SAlert, SCredentialForm, useCredentialForm, type Rule } from '@sub2api/ui'
import { HEADER_VALUE, HubAccountIssue } from '@subhub/plugin-ui'
import CodexAgentFields from './CodexAgentFields.vue'
import CodexAuthorized from './CodexAuthorized.vue'
import CodexAuthPanel from './CodexAuthPanel.vue'
import CodexAutomationFields from './CodexAutomationFields.vue'
import CodexCurrentAccount from './CodexCurrentAccount.vue'
import {
  accountKeyOf,
  AGENT_FIELDS,
  agentOf,
  buildHubAuthPayload,
  generateUUIDv4,
  hasAccountKey,
  normalizeLegacyCredentials
} from './credentials'
import { accountIssues, hubUi, useCodexHost, type CodexCredentials } from './host'
import { mergeCredentials, revertAuthorizedCredentials } from './mergeCredentials'
import { UUID_V4 } from './settings'
import { subscriptionOf } from './subscription'
import { mergeLiveSubscription, mergeRemoteAccountSummary, summarize } from './summary'
import { useCodexRemoteAccount, type ModelPatch } from './useCodexRemoteAccount'

type Model = Record<string, unknown>

const props = defineProps(nativeAccountFormProps)
const emit = defineEmits<{ (e: 'update:modelValue', value: Model): void }>()
const host = useCodexHost()
const t = host.t

const textOf = (v: unknown) => (typeof v === 'string' ? v : '')

const installationRule: Rule = {
  validator: (v) => {
    const s = textOf(v)
    if (!s.trim()) return true
    if (!HEADER_VALUE.test(s)) return t('agent.invalid')
    return UUID_V4.test(s.trim()) || t('agent.invalidUuid')
  }
}
const autoResetDaysRule: Rule = {
  validator: (v) => {
    if (v === undefined || v === null || (typeof v === 'string' && !v.trim())) return true
    const n = Number(v)
    return (Number.isFinite(n) && n >= 0 && n <= 7) || t('automation.invalidDays')
  }
}
const form = useCredentialForm(props, emit, {
  rules: {
    ...Object.fromEntries(AGENT_FIELDS.map((k) => [k, { pattern: HEADER_VALUE, message: () => t('agent.invalid') } as Rule])),
    installation_id: installationRule,
    auto_reset_days: autoResetDaysRule
  }
})

const type = computed(() => props.accountType!.type)
const editing = computed(() => props.mode === 'edit')

// ---- the v-model

let lastEmitted: Model | null = null

function publish(next: Model) {
  draft.value = next
  lastEmitted = next
  emit('update:modelValue', next)
}

/** The model to begin with: the old key alias renamed, and an installation id for a new account. */
function initialModel(raw: Model | null | undefined): Model {
  const base = normalizeLegacyCredentials(raw)
  let next = base
  if (props.mode === 'create') {
    if (!textOf(base.installation_id).trim()) next = { ...base, installation_id: generateUUIDv4() }
  } else if (textOf(raw?.hub_api_key).trim() && !textOf(raw?.account_api_key).trim()) {
    next = { ...base }
  }
  if (next !== base) {
    lastEmitted = next
    emit('update:modelValue', next)
  }
  return next
}

const original = ref<Model>(initialModel(props.modelValue))
const draft = ref<Model>(original.value)
/** The account authorized in this form, not saved yet. */
const fresh = ref<CodexCredentials | null>(null)
/** The hub account made for a new account: authorizing again updates it instead of leaving it behind. */
const created = ref<{ remoteAccountId?: number; accountApiKey?: string } | null>(null)
const reauthOpen = ref(false)
const flowBusy = ref(false)

const remote = useCodexRemoteAccount(draft, () => editing.value, () => fresh.value !== null)
const remoteAccount = remote.remote
void remote.load(props.account?.id)

// Which message to show, translated in the template so it follows a language switch.
const localError = ref<'' | 'validate.inProgress' | 'validate.required'>('')
type FieldError = '' | 'agent.invalid' | 'agent.invalidUuid'
const agentError = ref<FieldError>('')
const installationError = ref<FieldError>('')
const root = ref<HTMLElement>()
// A new key drops the panel with what was typed in it and the answers it waits for.
const panelKey = ref(0)

function startOver(model: Model | null | undefined) {
  original.value = draft.value = initialModel(model)
  fresh.value = null
  created.value = null
  remote.forgetEdits()
}

watch(
  () => [props.account?.id, type.value, props.mode] as const,
  () => {
    startOver(props.modelValue)
    reauthOpen.value = false
    flowBusy.value = false
    localError.value = ''
    agentError.value = ''
    installationError.value = ''
    panelKey.value++
    form.clearValidate()
    void remote.load(props.account?.id)
  }
)

watch(
  () => props.modelValue,
  (v) => {
    const own = v === lastEmitted
    lastEmitted = null
    if (own) return
    if (!hasAccountKey(v)) fresh.value = null
    // The editor emptied the form for the next account.
    if (props.mode === 'create' && v && Object.keys(v).length === 0) startOver(v)
    else draft.value = normalizeLegacyCredentials(v)
  }
)

// ---- what is shown

const current = computed(() =>
  mergeLiveSubscription(
    mergeRemoteAccountSummary(summarize(original.value), remoteAccount.value),
    props.account?.id ? subscriptionOf(props.account.id) : undefined
  )
)
const freshSummary = computed(() => summarize({ ...fresh.value }))
const hasCurrent = computed(() => editing.value && hasAccountKey(original.value))
const showFlow = computed(() => !fresh.value && (!hasCurrent.value || reauthOpen.value))

const authPayload = computed(() => {
  const model = remote.shown.value
  const agent = agentOf(model)
  const global = !agent.user_agent.trim() && !agent.originator.trim()
  const id = props.account?.id
  // "Follow the default" of an account Codex Hub already has clears the identity it stored, that of a new account
  // included: only for an operator who picked it.
  const reauthorizing = Boolean(id || created.value?.accountApiKey || created.value?.remoteAccountId)
  return buildHubAuthPayload({
    userAgent: agent.user_agent,
    originator: agent.originator,
    pinUserAgentVersion: global ? undefined : model.pin_user_agent_version === true,
    installationId: textOf(model.installation_id),
    clearClientIdentity: global && (!reauthorizing || remote.agentTouched.value),
    accountId: id,
    remoteAccountId: id ? undefined : created.value?.remoteAccountId,
    accountApiKey: id ? accountKeyOf(draft.value) || accountKeyOf(original.value) : created.value?.accountApiKey
  })
})

// ---- edits and authorization

function clearFieldError(field: 'agent' | 'installation_id') {
  if (field === 'agent') agentError.value = ''
  else installationError.value = ''
}

/** Whether the client identity can be sent: the hub would refuse it only after the login. */
function checkIdentity(): boolean {
  const model = remote.shown.value
  const installation = textOf(model.installation_id)
  agentError.value = AGENT_FIELDS.every((k) => HEADER_VALUE.test(textOf(model[k]))) ? '' : 'agent.invalid'
  installationError.value = ''
  if (!HEADER_VALUE.test(installation)) installationError.value = 'agent.invalid'
  else if (installation.trim() && !UUID_V4.test(installation.trim())) installationError.value = 'agent.invalidUuid'
  return !agentError.value && !installationError.value
}

const onPatchIdentity = (patch: ModelPatch) => publish(remote.patchIdentity(patch))
const onPatchAutomation = (patch: ModelPatch) => publish(remote.patchAutomation(patch))

function onBusy(busy: boolean) {
  flowBusy.value = busy
  if (busy) localError.value = ''
}

function onAuthorized(creds: CodexCredentials, source: 'hub' | 'key' = 'hub') {
  const prevAgent = agentOf(draft.value)
  const wasGlobal = !prevAgent.user_agent.trim() && !prevAgent.originator.trim()
  fresh.value = creds
  flowBusy.value = false
  localError.value = ''
  if (source === 'hub') remote.markAuthSynced()
  else remote.agentTouched.value = false
  if (!props.account?.id) {
    const id = Number(creds.remote_account_id)
    created.value = { remoteAccountId: id > 0 ? id : undefined, accountApiKey: accountKeyOf({ ...creds }) || undefined }
  }
  const merged = mergeCredentials(draft.value, creds, { keepExistingAgent: editing.value || wasGlobal })
  if (!editing.value && wasGlobal) {
    delete merged.user_agent
    delete merged.originator
    delete merged.pin_user_agent_version
  }
  publish(merged)
}

function again() {
  const discarded = fresh.value
  const currentDraft = editing.value ? draft.value : remote.shown.value
  fresh.value = null
  localError.value = ''
  remote.clearSyncedIdentity()
  publish(revertAuthorizedCredentials(original.value, currentDraft, discarded))
  reauthOpen.value = hasCurrent.value
}

function setReauthOpen(open: boolean) {
  reauthOpen.value = open
  if (open) localError.value = ''
  else flowBusy.value = false
}

async function validate(): Promise<boolean> {
  if (!hasAccountKey(props.modelValue) && !hasAccountKey(draft.value)) {
    localError.value = flowBusy.value ? 'validate.inProgress' : 'validate.required'
    await nextTick()
    root.value?.scrollIntoView?.({ block: 'nearest', behavior: 'smooth' })
    return false
  }
  localError.value = ''
  const identityOk = checkIdentity()
  if (!(await form.validate()) || !identityOk) return false
  const pruned = remote.pruneForSave(draft.value)
  if (pruned.changed) {
    publish(pruned.next)
    await nextTick()
  }
  return true
}

defineExpose({ validate })
</script>

<template>
  <div ref="root" data-testid="codex-auth-form" :data-type="type" :data-mode="mode">
    <SCredentialForm :form="form">
      <SAlert
        v-if="remote.warning.value"
        tone="warning"
        dense
        :title="t('current.remoteWarningTitle')"
        data-testid="codex-remote-warning"
      >
        <span class="codex-break">{{ remote.warning.value }}</span>
      </SAlert>
      <HubAccountIssue
        v-if="editing && !fresh"
        :ui="hubUi"
        :issues="accountIssues"
        :account-id="account?.id"
        :allowed="host.can('codex:view')"
      />

      <CodexCurrentAccount v-if="hasCurrent && !fresh" :account="current" :reauth-open="reauthOpen" @update:reauth-open="setReauthOpen" />
      <CodexAuthorized v-if="fresh" :account="freshSummary" :replaced="hasCurrent" @again="again" />

      <CodexAuthPanel
        v-if="showFlow"
        :key="panelKey"
        :type="type"
        :account-id="account?.id"
        :auth="authPayload"
        :proxy-ticket="proxyTicket"
        :before-start="checkIdentity"
        @authorized="onAuthorized"
        @busy="onBusy"
      />

      <CodexAgentFields
        :account-id="account?.id"
        :account-type="type"
        :model-value="remote.shown.value"
        :form="form"
        :local-agent-error="agentError && t(agentError)"
        :local-installation-error="installationError && t(installationError)"
        @patch-model="onPatchIdentity"
        @clear-local-error="clearFieldError"
      />

      <CodexAutomationFields
        :account-id="account?.id"
        :model-value="remote.shown.value"
        :form="form"
        :remote-credits="remoteAccount?.credits ?? null"
        @patch-model="onPatchAutomation"
      />

      <SAlert v-if="localError" tone="danger" dense data-testid="codex-validate-error">{{ t(localError) }}</SAlert>
    </SCredentialForm>
  </div>
</template>
