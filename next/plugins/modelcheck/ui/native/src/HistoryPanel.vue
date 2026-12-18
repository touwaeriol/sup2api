<script setup lang="ts">
import { ref, watch } from 'vue'
import { SAlert, SBadge, SCode, SDateTime, SDisclosure, SHint, SSpinner } from '@sub2api/ui'
import {
  attemptOutcome,
  elapsedText,
  errorMessage,
  fetchHistory,
  outcomeTone,
  referenceDate,
  runProbes,
  stateTone,
  unixDate,
  useMcHost,
  type Attempt,
  type HistoryRun
} from './host'

// The account tab's "recent verification details": a collapsed section
// that reads GET /history when first opened (and again when `stamp`
// changes while open). Each run (5 per model, newest first) shows its 3
// probes in its title, each with its outcome (a timeout stands out) and
// time, and folds open to the detector's decision and every challenge:
// the probe's outcome, time, finish reason, diagnostics and answer text
// (behind its own toggle). A run before 0.3.4 had rounds and re-sends:
// its challenges are listed one after the other, every send of each.
const props = defineProps<{ accountId: number; stamp?: number }>()
const t = useMcHost().t

const open = ref(false)
const runs = ref<HistoryRun[]>([])
const loading = ref(false)
const error = ref('')

async function load() {
  const id = props.accountId
  loading.value = true
  try {
    const items = await fetchHistory(id)
    if (props.accountId !== id) return
    runs.value = items
    error.value = ''
  } catch (e) {
    if (props.accountId === id) error.value = errorMessage(e, t('history.loadFailed'))
  } finally {
    if (props.accountId === id) loading.value = false
  }
}
watch(
  () => [open.value, props.accountId, props.stamp] as const,
  ([isOpen]) => {
    if (isOpen) void load()
  }
)

/** Whether the answer kept is the start of a longer one (text_bytes counts UTF-8 bytes). */
const clipped = (a: Attempt) => a.text_bytes > new TextEncoder().encode(a.text).length

/** A probe's outcome and time: "Timed out · 180.0 s". */
const probeLabel = (a: Attempt) => [t(`history.outcome.${attemptOutcome(a)}`), elapsedText(a.elapsed_ms)].filter(Boolean).join(' · ')

/** A probe's details in a line: its error, numbers, finish reason and tokens. */
function attemptLine(a: Attempt): string {
  const parts: string[] = []
  if (a.error_code || a.error) parts.push([a.status ? `HTTP ${a.status}` : '', a.error_code, a.error].filter(Boolean).join(' '))
  if (a.diagnostic) parts.push(t('history.parsed', { p: a.diagnostic.parsed_numbers, min: a.diagnostic.minimum_numbers }))
  if (a.finish_reason) parts.push(t('history.finish', { v: a.finish_reason }))
  if (a.input_tokens || a.output_tokens) parts.push(t('history.tokens', { i: a.input_tokens ?? 0, o: a.output_tokens ?? 0 }))
  return parts.join(' · ')
}
</script>

<template>
  <SDisclosure v-model:open="open" variant="section" class="mc-block" :label="t('history.title')" :description="t('history.description')" data-testid="mc-history">
    <SSpinner v-if="loading && !runs.length" />
    <SAlert v-else-if="error" tone="danger">{{ error }}</SAlert>
    <SHint v-else-if="!runs.length" size="xs">{{ t('history.empty') }}</SHint>
    <div v-else class="mc-history">
      <SDisclosure v-for="run in runs" :key="run.id" variant="section" class="mc-history-run" data-testid="mc-history-run">
        <template #title>
          <span class="mc-history-head">
            <span class="mc-mono">{{ run.model }}</span>
            <SBadge :tone="stateTone(run.state)" size="xs" dot>{{ t(`state.${run.state}`) }}</SBadge>
            <SDateTime :value="unixDate(run.checked_at)" mode="relative" />
            <SBadge v-for="(a, pi) in runProbes(run)" :key="pi" :tone="outcomeTone(attemptOutcome(a))" size="xs" data-testid="mc-history-probe">{{ probeLabel(a) }}</SBadge>
            <span v-if="run.reference_built_at" class="mc-muted" :title="run.reference_built_at">{{ t('status.reference', { v: referenceDate(run.reference_built_at) }) }}</span>
          </span>
        </template>
        <SHint v-if="run.summary?.message" size="xs" tone="warning">{{ run.summary.message }}</SHint>
        <div v-for="(trace, ti) in run.rounds ?? []" :key="ti" class="mc-history-round">
          <div v-if="trace.analysis" class="mc-history-head mc-muted">{{ t(`history.analysis.${trace.analysis}`) }}</div>
          <SHint v-if="trace.error" size="xs" tone="warning">{{ trace.error }}</SHint>
          <div v-for="(sample, si) in trace.samples ?? []" :key="si" class="mc-history-sample">
            <div class="mc-history-head">{{ t('history.sample', { n: si + 1, count: sample.expected_count }) }}</div>
            <div v-for="(a, ai) in sample.attempts ?? []" :key="ai" class="mc-history-attempt">
              <SBadge :tone="outcomeTone(attemptOutcome(a))" size="xs">{{ probeLabel(a) }}</SBadge>
              <span>{{ attemptLine(a) }}</span>
              <SDisclosure v-if="a.text" :label="t('history.answer')">
                <SHint v-if="clipped(a)" size="xs">{{ t('history.truncated', { n: a.text_bytes }) }}</SHint>
                <SCode class="mc-history-text" :text="a.text" />
              </SDisclosure>
            </div>
          </div>
        </div>
      </SDisclosure>
    </div>
  </SDisclosure>
</template>
