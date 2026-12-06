<script setup lang="ts">
// One icon for an account's type, before its plugin and type name in the
// list: the plugin's own icon (as in the type picker and filter), or else the
// first available platform of the type. Nothing for a type that is gone.
import { computed } from 'vue'
import type { AccountType } from '@/api/types'
import { lt } from '@/i18n'
import PlatformIcon from '@/components/platform/PlatformIcon.vue'
import PluginAvatar from '@/views/plugins/parts/PluginAvatar.vue'

const props = defineProps<{ accountType?: AccountType }>()
const name = computed(() => (props.accountType ? lt(props.accountType.plugin_name) || props.accountType.plugin_key : ''))
const platform = computed(() => props.accountType?.platforms.find(p => p.available !== false)?.id)
</script>

<template>
  <span v-if="accountType?.icon" class="inline-flex shrink-0" :title="name" data-testid="account-type-icon">
    <PluginAvatar :name="name" :plugin-key="accountType.plugin_key" :icon="accountType.icon" :asset-base="accountType.asset_base" size="xs" />
  </span>
  <span v-else-if="platform" class="inline-flex shrink-0" data-testid="account-type-icon">
    <PlatformIcon :id="platform" />
  </span>
</template>
