import { computed, ref, shallowRef, type Ref } from 'vue'
import { useLatest } from '@subhub/plugin-ui'
import { AGENT_FIELDS, AUTOMATION_FIELDS, CLIENT_FIELDS, CODEX_FIELDS } from './credentials'
import { errorMessage, fetchRemoteAccount, useCodexHost, type RemoteAccountView } from './host'
import { setSubscription } from './subscription'

type Model = Record<string, unknown>
export type ModelPatch = (cur: Model) => Model

/** The client identity Codex Hub keeps for the account, as the form's fields. */
function identityOf(remote: RemoteAccountView): Model {
  return {
    user_agent: remote.user_agent ?? '',
    originator: remote.originator ?? '',
    pin_user_agent_version: Boolean(remote.pin_user_agent_version),
    ...(remote.installation_id ? { installation_id: remote.installation_id } : {})
  }
}

/** The automation policy Codex Hub keeps for the account, as the form's fields. */
function automationOf(remote: RemoteAccountView): Model {
  const dir = remote.auto_reset_threshold_dir
  const days = remote.auto_reset_days
  return {
    auto_reset_mode: remote.auto_reset_mode ?? 'inherit',
    ...(dir === 'gte' || dir === 'lte' ? { auto_reset_threshold_dir: dir } : {}),
    ...(typeof days === 'number' && Number.isFinite(days) ? { auto_reset_days: days } : {}),
    auto_credits_mode: remote.auto_credits_mode ?? 'inherit'
  }
}

const without = (model: Model, fields: readonly string[]): Model =>
  Object.fromEntries(Object.entries(model).filter(([k]) => !fields.includes(k)))

/**
 * What Codex Hub has of the edited account. It owns the client identity and the automation policy: the form shows its
 * values over the stored ones until the operator edits them, and submits only the group that was edited.
 */
export function useCodexRemoteAccount(draft: Ref<Model>, editing: () => boolean, authorized: () => boolean) {
  const host = useCodexHost()
  const remote = shallowRef<RemoteAccountView | null>(null)
  /** The raw failure, null while there is none: localized below, so it follows a language switch. */
  const failure = shallowRef<unknown>(null)
  const identityTouched = ref(false)
  const automationTouched = ref(false)
  /** The operator picked another User-Agent or Originator since the last login; an installation id alone is no choice of these. */
  const agentTouched = ref(false)
  const syncedIdentity = shallowRef<Model | null>(null)
  const latest = useLatest()

  async function load(id: number | undefined) {
    const current = latest.next()
    remote.value = null
    failure.value = null
    if (!editing() || !id) return
    try {
      const res = await fetchRemoteAccount(id)
      if (!current()) return
      if (res?.reachable && res.account) {
        remote.value = res.account
        cacheSubscription(id, res.account)
      } else {
        failure.value = (!res?.reachable && res?.warning) || null
      }
    } catch (e) {
      if (current()) failure.value = e
    }
  }

  /** The account the list shows is the one just read: its row need not wait for the next summary. */
  function cacheSubscription(id: number, account: RemoteAccountView) {
    const { plan_type, subscription_active_until, subscription_verified_at: verified, expires_at: expires } = account
    if (!plan_type && !subscription_active_until && !expires) return
    setSubscription(id, {
      plan: plan_type,
      active_until: subscription_active_until ?? '',
      ...(verified && verified > 0 ? { verified_at: verified } : {}),
      ...(expires && expires > 0 ? { expires_at: expires } : {})
    })
  }

  function forgetEdits() {
    identityTouched.value = false
    automationTouched.value = false
    agentTouched.value = false
    syncedIdentity.value = null
  }

  function clearSyncedIdentity() {
    syncedIdentity.value = null
  }

  /** Marks client identity fields as already synchronized by a completed Hub OAuth / Device flow. */
  function markAuthSynced() {
    identityTouched.value = false
    agentTouched.value = false
    syncedIdentity.value = null
  }

  function overlay(model: Model, identity: boolean, automation: boolean): Model {
    const rem = remote.value
    if (editing() && rem) {
      let out = model
      if (identity) out = { ...without(out, CLIENT_FIELDS), ...identityOf(rem) }
      if (automation) out = { ...without(out, AUTOMATION_FIELDS), ...automationOf(rem) }
      return { ...out }
    }
    if (identity && syncedIdentity.value) {
      return { ...without(model, CLIENT_FIELDS), ...syncedIdentity.value }
    }
    return { ...model }
  }

  /** The draft with the Hub's values in the groups nobody edited. */
  const shown = computed(() => overlay(draft.value, !identityTouched.value, !automationTouched.value))

  /** `src` without what the Hub knows better: the metadata of the account, and the groups nobody edited. */
  function prune(src: Model): { next: Model; changed: boolean } {
    const rem = remote.value
    if (!editing() || !rem || authorized()) return { next: src, changed: false }
    const dropped = [
      ...CODEX_FIELDS.filter((k) => k !== 'account_api_key' && k !== 'remote_account_id'),
      ...(identityTouched.value ? [] : CLIENT_FIELDS),
      ...(automationTouched.value ? [] : AUTOMATION_FIELDS)
    ]
    const next = without(src, dropped)
    let changed = Object.keys(next).length !== Object.keys(src).length
    if (!('remote_account_id' in next) && rem.remote_account_id && rem.remote_account_id > 0) {
      next.remote_account_id = rem.remote_account_id
      changed = true
    }
    return { next, changed }
  }

  /**
   * Final save-time pruning: in addition to `prune()` for untouched edit tabs, drops untouched
   * client identity fields on a newly created or freshly authorized account so first-time save
   * never overwrites or clears the deterministic Linux · CLI persona Codex Hub assigned on OAuth.
   */
  function pruneForSave(src: Model): { next: Model; changed: boolean } {
    if (editing() && !authorized()) return prune(src)
    if (identityTouched.value) return { next: src, changed: false }
    const saved = Object.fromEntries(
      Object.entries(src).filter(([k]) => (CLIENT_FIELDS as readonly string[]).includes(k))
    )
    if (Object.keys(saved).length > 0) syncedIdentity.value = saved
    const next = without(src, CLIENT_FIELDS)
    return { next, changed: Object.keys(next).length !== Object.keys(src).length }
  }

  /** The draft after an edit of the identity: the first one starts from the Hub's values. */
  function patchIdentity(patch: ModelPatch): Model {
    const base = overlay(draft.value, !identityTouched.value, false)
    identityTouched.value = true
    syncedIdentity.value = null
    const patched = patch(base)
    if (AGENT_FIELDS.some((k) => (patched[k] || '') !== (base[k] || ''))) agentTouched.value = true
    if (editing()) {
      if (typeof patched.user_agent !== 'string') patched.user_agent = ''
      if (typeof patched.originator !== 'string') patched.originator = ''
    }
    return prune(patched).next
  }

  function patchAutomation(patch: ModelPatch): Model {
    const base = overlay(draft.value, false, !automationTouched.value)
    automationTouched.value = true
    return prune(patch(base)).next
  }

  return {
    remote,
    warning: computed(() => (failure.value === null ? '' : errorMessage(failure.value, host.t('settings.remoteUnknownReason')))),
    shown,
    agentTouched,
    load,
    forgetEdits,
    clearSyncedIdentity,
    markAuthSynced,
    prune,
    pruneForSave,
    patchIdentity,
    patchAutomation
  }
}
