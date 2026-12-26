<script setup lang="ts">
// The codex plugin settings (manifest ui.settings.component), shown in the
// plugin's settings tab: the default upstream identity (`user_agent` and
// `originator`) of accounts that follow global settings, plus session/turn
// pools, WebSocket, telemetry and encrypted content controls (GET / PUT /plugins/codex/settings).
import { computed, onScopeDispose, watch } from 'vue'
import {
  SHint,
  SInput,
  SSegmented,
  SSettingRow,
  SSettingsGroup,
  SSettingsPage,
  SSwitch,
  usePluginSettings,
  type SelectOption
} from '@sub2api/ui'
import { useCodexHost, type ThresholdDir } from './host'
import { DEFAULT_AUTOMATION, HEADER_VALUE, SETTINGS_DEFAULTS, SETTINGS_RULES, type CodexSettingsValue } from './settings'
import { formatDays, invalidateAutomation, setAutomationDefaults } from './automation'
import {
  CODEX_CLI_VERSION,
  CODEX_DESKTOP_SUFFIX_VERSION,
  DESKTOP_ORIGINATOR,
  type PresetIdentity
} from './presets/catalog'
import { defaultPresetIdentity } from './presets/selector'
import UserAgentPresetPicker from './UserAgentPresetPicker.vue'

const host = useCodexHost()
const t = host.t
const settings = usePluginSettings<CodexSettingsValue>({
  pluginKey: host.plugin.key,
  api: host.api,
  rules: {
    ...SETTINGS_RULES,
    user_agent: { type: 'string', pattern: HEADER_VALUE, message: () => t('agent.invalid') },
    originator: { type: 'string', pattern: HEADER_VALUE, message: () => t('agent.invalid') }
  },
  defaults: SETTINGS_DEFAULTS
})
const releaseOrig = settings.claim('originator', () => t('settings.upstreamIdentity'))
const releaseAutoDir = settings.claim('auto_reset_threshold_dir', () => t('settings.autoResetThreshold'))
onScopeDispose(() => {
  releaseOrig()
  releaseAutoDir()
})

const uaValue = computed(() => String(settings.get('user_agent') ?? ''))
const originatorValue = computed(() => String(settings.get('originator') ?? ''))
const identityError = computed(() => settings.error('user_agent') || settings.error('originator'))

const autoResetEnabled = computed(() => Boolean(settings.get('auto_reset_enabled')))
const autoResetDir = computed<ThresholdDir>(() => (settings.get('auto_reset_threshold_dir') === 'lte' ? 'lte' : 'gte'))
const autoResetDaysDisplay = computed(() => {
  const raw = settings.get('auto_reset_days')
  const n = typeof raw === 'number' && Number.isFinite(raw) ? raw : DEFAULT_AUTOMATION.auto_reset_days
  return formatDays(n)
})
const autoResetThresholdError = computed(
  () => settings.error('auto_reset_days') || settings.error('auto_reset_threshold_dir')
)
const thresholdDirOptions = computed<SelectOption[]>(() => [
  { value: 'gte', label: t('automation.dirGte') },
  { value: 'lte', label: t('automation.dirLte') }
])
const autoResetExplainText = computed(() => {
  const base = t(
    autoResetDir.value === 'lte' ? 'settings.autoResetExplainLte' : 'settings.autoResetExplainGte',
    { days: autoResetDaysDisplay.value }
  )
  return autoResetEnabled.value ? base : `${base} ${t('settings.autoResetSavedAsDefault')}`
})

function onSelectAutoResetDir(raw: SelectOption['value']) {
  settings.set('auto_reset_threshold_dir', raw === 'lte' ? 'lte' : 'gte')
}

watch(
  () => settings.saving.value,
  (isSaving, wasSaving) => {
    if (wasSaving && !isSaving && !settings.dirty.value) {
      invalidateAutomation()
      setAutomationDefaults({
        auto_reset_enabled: autoResetEnabled.value,
        auto_reset_threshold_dir: autoResetDir.value,
        auto_reset_days: Number(autoResetDaysDisplay.value),
        auto_credits_enabled: Boolean(settings.get('auto_credits_enabled'))
      })
    }
  }
)

type SettingsIdentityMode = 'host' | 'preset'
const identityMode = computed<SettingsIdentityMode>(() =>
  uaValue.value.trim() === '' && originatorValue.value.trim() === '' ? 'host' : 'preset'
)
const identityModeOptions = computed<SelectOption[]>(() => [
  { value: 'host', label: t('settings.modeHost') },
  { value: 'preset', label: t('settings.modePreset') }
])

function onIdentityChange(next: PresetIdentity) {
  settings.set('user_agent', next.userAgent)
  settings.set('originator', next.originator)
}

function onSelectIdentityMode(raw: SelectOption['value']) {
  const nextMode = raw === 'preset' ? 'preset' : 'host'
  if (nextMode === 'host') {
    onIdentityChange({ userAgent: '', originator: '' })
    return
  }
  if (uaValue.value.trim() === '' && originatorValue.value.trim() === '') {
    onIdentityChange(defaultPresetIdentity())
  }
}
</script>

<template>
  <SSettingsPage :settings="settings">
    <SSettingsGroup>
      <SSettingRow
        stacked
        prop="user_agent"
        :label="t('settings.upstreamIdentity')"
        :description="t('settings.upstreamIdentityHint')"
        :error="identityError"
      >
        <div class="cx-settings-ua">
          <div>
            <SSegmented
              :model-value="identityMode"
              :options="identityModeOptions"
              :aria-label="t('settings.upstreamIdentity')"
              :disabled="!settings.canEdit.value"
              size="sm"
              data-testid="codex-settings-ua-mode"
              @update:model-value="onSelectIdentityMode"
            />
          </div>
          <SHint v-if="identityMode === 'host'" size="xs" data-testid="codex-settings-ua-host-hint">
            {{
              t('settings.hostModeHint', {
                version: CODEX_CLI_VERSION,
                desktopVersion: CODEX_DESKTOP_SUFFIX_VERSION,
                originator: DESKTOP_ORIGINATOR
              })
            }}
          </SHint>
          <UserAgentPresetPicker
            v-else
            :user-agent="uaValue"
            :originator="originatorValue"
            :disabled="!settings.canEdit.value"
            testid-prefix="codex-settings-ua"
            @change="onIdentityChange"
          />
        </div>
      </SSettingRow>
      <SSettingRow prop="session_pool_size" :label="t('settings.sessionPoolSize')" :description="t('settings.sessionPoolSizeHint')">
        <SInput
          v-bind="settings.bindNumber('session_pool_size')"
          type="number"
          :min="0"
          :max="64"
          placeholder="4"
          data-testid="codex-settings-session-pool-size"
        />
      </SSettingRow>
      <SSettingRow prop="session_ttl_minutes" :label="t('settings.sessionTtlMinutes')" :description="t('settings.sessionTtlMinutesHint')">
        <SInput
          v-bind="settings.bindNumber('session_ttl_minutes')"
          type="number"
          :min="5"
          :max="1440"
          placeholder="240"
          data-testid="codex-settings-session-ttl-minutes"
        />
      </SSettingRow>
      <SSettingRow prop="turn_pool_size" :label="t('settings.turnPoolSize')" :description="t('settings.turnPoolSizeHint')">
        <SInput
          v-bind="settings.bindNumber('turn_pool_size')"
          type="number"
          :min="0"
          :max="64"
          placeholder="5"
          data-testid="codex-settings-turn-pool-size"
        />
      </SSettingRow>
      <SSettingRow prop="turn_ttl_minutes" :label="t('settings.turnTtlMinutes')" :description="t('settings.turnTtlMinutesHint')">
        <SInput
          v-bind="settings.bindNumber('turn_ttl_minutes')"
          type="number"
          :min="1"
          :max="1440"
          placeholder="10"
          data-testid="codex-settings-turn-ttl-minutes"
        />
      </SSettingRow>
      <SSettingRow prop="native_websocket" :label="t('settings.nativeWebSocket')" :description="t('settings.nativeWebSocketHint')">
        <SSwitch v-bind="settings.bind('native_websocket')" data-testid="codex-settings-native-websocket" />
      </SSettingRow>
      <SSettingRow prop="ws_max_connections" :label="t('settings.wsMaxConnections')" :description="t('settings.wsMaxConnectionsHint')">
        <SInput
          v-bind="settings.bindNumber('ws_max_connections')"
          type="number"
          :min="1"
          :max="1024"
          placeholder="8"
          data-testid="codex-settings-ws-max-connections"
        />
      </SSettingRow>
      <SSettingRow prop="telemetry_enabled" :label="t('settings.telemetryEnabled')" :description="t('settings.telemetryEnabledHint')">
        <SSwitch v-bind="settings.bind('telemetry_enabled')" data-testid="codex-settings-telemetry-enabled" />
      </SSettingRow>
      <SSettingRow prop="encrypted_rectify_enabled" :label="t('settings.encryptedRectifyEnabled')" :description="t('settings.encryptedRectifyEnabledHint')">
        <SSwitch v-bind="settings.bind('encrypted_rectify_enabled')" data-testid="codex-settings-encrypted-rectify-enabled" />
      </SSettingRow>
    </SSettingsGroup>

    <SSettingsGroup :title="t('settings.automationGroup')" :description="t('settings.automationGroupHint')">
      <SSettingRow prop="auto_reset_enabled" :label="t('settings.autoResetEnabled')" :description="t('settings.autoResetEnabledHint')">
        <SSwitch v-bind="settings.bind('auto_reset_enabled')" data-testid="codex-settings-auto-reset-enabled" />
      </SSettingRow>
      <SSettingRow
        stacked
        prop="auto_reset_days"
        :label="t('settings.autoResetThreshold')"
        :description="t('settings.autoResetThresholdHint')"
        :error="autoResetThresholdError"
      >
        <div class="cx-auto-threshold" :class="{ 'cx-auto-threshold--dim': !autoResetEnabled }">
          <div class="cx-threshold-row">
            <SSegmented
              :model-value="autoResetDir"
              :options="thresholdDirOptions"
              :aria-label="t('settings.autoResetThreshold')"
              :disabled="!settings.canEdit.value"
              size="sm"
              data-testid="codex-settings-auto-reset-dir"
              @update:model-value="onSelectAutoResetDir"
            />
            <SInput
              v-bind="settings.bindNumber('auto_reset_days')"
              type="number"
              size="sm"
              class="cx-days-input cx-num"
              :min="0"
              :max="7"
              :step="0.5"
              placeholder="3"
              :suffix="t('automation.daysUnit')"
              :disabled="!settings.canEdit.value"
              data-testid="codex-settings-auto-reset-days"
            />
          </div>
          <SHint size="xs" data-testid="codex-settings-auto-reset-hint">{{ autoResetExplainText }}</SHint>
        </div>
      </SSettingRow>
      <SSettingRow prop="auto_credits_enabled" :label="t('settings.autoCreditsEnabled')" :description="t('settings.autoCreditsEnabledHint')">
        <SSwitch v-bind="settings.bind('auto_credits_enabled')" data-testid="codex-settings-auto-credits-enabled" />
      </SSettingRow>
    </SSettingsGroup>
  </SSettingsPage>
</template>
