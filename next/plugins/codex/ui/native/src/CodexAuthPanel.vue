<script setup lang="ts">
// The ways to authorize an account: device code or browser sign-in through Codex Hub, or the key of an account the hub
// already has. Nothing is stored before the account is saved.
import { computed, ref } from 'vue'
import { SAlert, SSegmented, type SelectOption } from '@sub2api/ui'
import type { ProxyTicketSource } from '@sub2api/host'
import { HubDeviceFlow, HubExternalLink, HubKeyVerifyPanel, HubOAuthFlow } from '@subhub/plugin-ui'
import { FLOW_OF, type HubAuthPayload } from './credentials'
import { exchangeOAuth, hubUi, pollDevice, startDevice, startOAuth, useCodexHost, verifyAccountKey, type CodexCredentials } from './host'
import { CHATGPT_SECURITY_URL } from './links'
import { CODEX_HUB } from './settings'
import UsageNotice from './UsageNotice.vue'

const props = defineProps<{
  type: string
  accountId?: number
  /** Client identity for the hub, and the account to authorize again. */
  auth: HubAuthPayload
  proxyTicket?: ProxyTicketSource
  /** Checks the client identity of the form before a login begins. */
  beforeStart: () => boolean
}>()
const emit = defineEmits<{
  (e: 'authorized', creds: CodexCredentials, source: 'hub' | 'key'): void
  (e: 'busy', busy: boolean): void
}>()
const { t } = useCodexHost()

const method = ref<'hub' | 'key'>('hub')
const methods = computed<SelectOption[]>(() => [
  { value: 'hub', label: t('auth.modeHub') },
  { value: 'key', label: t('auth.modeKey') }
])

const exchange = async (sessionId: string, callback: string, ticket: string) =>
  (await exchangeOAuth(sessionId, callback, props.auth, ticket)).credentials

async function poll(sessionId: string, ticket: string) {
  const { credentials, ...answer } = await pollDevice(sessionId, props.auth, ticket)
  return { ...answer, result: credentials }
}

const verify = async (key: string) =>
  (await verifyAccountKey({ account_api_key: key, ...(props.accountId ? { account_id: props.accountId } : {}) })).credentials
</script>

<template>
  <UsageNotice />
  <div class="codex-panel" data-testid="codex-auth-panel">
    <div class="codex-between">
      <span class="codex-title">{{ t('auth.modeTitle') }}</span>
      <SSegmented v-model="method" :options="methods" :aria-label="t('auth.modeTitle')" size="sm" data-testid="codex-auth-method" />
    </div>

    <HubKeyVerifyPanel
      v-if="method === 'key'"
      :ui="hubUi"
      :rules="CODEX_HUB"
      :verify="verify"
      :account-id="accountId"
      @authorized="emit('authorized', $event, 'key')"
      @busy="emit('busy', $event)"
    />
    <HubDeviceFlow
      v-else-if="FLOW_OF[type] === 'device'"
      :ui="hubUi"
      :start="(ticket) => startDevice(auth, ticket)"
      :poll="poll"
      :proxy-ticket="proxyTicket"
      :before-start="beforeStart"
      @authorized="emit('authorized', $event, 'hub')"
      @busy="emit('busy', $event)"
    >
      <template #guide>
        <SAlert tone="info" dense :title="t('device.guideTitle')" data-testid="codex-device-guide">
          <p>{{ t('device.guidePath') }}</p>
          <HubExternalLink :ui="hubUi" :url="CHATGPT_SECURITY_URL" :label="t('device.guideOpen')" testid="codex-device-guide-link" />
        </SAlert>
      </template>
    </HubDeviceFlow>
    <HubOAuthFlow
      v-else-if="FLOW_OF[type] === 'oauth'"
      :ui="hubUi"
      :start="(ticket) => startOAuth(auth, ticket)"
      :exchange="exchange"
      :proxy-ticket="proxyTicket"
      :before-start="beforeStart"
      @authorized="emit('authorized', $event, 'hub')"
      @busy="emit('busy', $event)"
    />
  </div>
</template>
