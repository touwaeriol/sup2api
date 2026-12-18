<script setup lang="ts">
import { computed } from 'vue'
import { SHint, SProgress } from '@sub2api/ui'
import { calibrated, candidatesText, confidence, percent, referenceDate, useMcHost, type Result } from './host'

// The "highest-probability model & probability" cell of the result tables:
// the top model, a bar and its probability, and the Top-3 candidates under
// it; a verdict without a confidence (insufficient samples) shows the top
// model with "confidence unavailable · based on n/3 valid samples" and no
// percentage; a failed check shows its message, a check not run yet a short note.
// The probability is the calibrated probability of the top model (it
// judges at 75% or more); the reference data's version is shown below.
const props = defineProps<{
  row: Pick<Result, 'state' | 'top_model' | 'top_probability' | 'top_candidates' | 'message' | 'probability_status' | 'valid_samples'> &
    Partial<Pick<Result, 'reference_built_at'>>
}>()
const t = useMcHost().t

const tone = computed(() => (props.row.state === 'mismatched' ? 'danger' : props.row.state === 'matched' ? 'success' : 'neutral'))
const withConfidence = computed(() => calibrated(props.row))
const top3 = computed(() => (withConfidence.value ? candidatesText(props.row.top_candidates) : ''))
const reference = computed(() => referenceDate(props.row.reference_built_at))
</script>

<template>
  <SHint v-if="row.state === 'error'" inline size="xs" tone="warning" class="mc-msg">{{ row.message || t('state.error') }}</SHint>
  <div v-else-if="row.top_model" class="mc-top">
    <div class="mc-top-line">
      <span class="mc-mono mc-top-model" :title="row.top_model">{{ row.top_model }}</span>
      <template v-if="withConfidence">
        <SProgress class="mc-bar" :value="row.top_probability * 100" :tone="tone" />
        <span class="mc-num" :title="t('status.probabilityHint')">{{ percent(row.top_probability) }}</span>
      </template>
      <SHint v-else inline size="xs" data-testid="mc-no-confidence">{{ confidence(row) }}</SHint>
    </div>
    <div v-if="top3" class="mc-sub mc-mono">{{ t('status.top3', { list: top3 }) }}</div>
    <div v-if="reference" class="mc-sub" data-testid="mc-reference">
      <span :title="row.reference_built_at">{{ t('status.reference', { v: reference }) }}</span>
    </div>
  </div>
  <span v-else class="mc-muted">{{ t(row.state === 'running' ? 'status.running' : 'status.notRun') }}</span>
</template>
