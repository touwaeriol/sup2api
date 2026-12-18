<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { SBadge, SDateTime, SLink, useViewport } from '@sub2api/ui'
import { confidence, dashboardRoute, firstModelBadge, loadSummary, stateMark, stateTone, summaryBadge, unixDate, useMcHost, type AccountSummary } from './host'

// account.list.quota slot: the first verified model's result inline (the
// rules' first model, firstModelBadge): "✗ gpt-5.6-luna 100.0%" with its
// highest-probability model and calibrated confidence, "? Insufficient
// samples", "? Low confidence", "Pending", "Checking" or "Failed"
// otherwise. With more models a small "M/T" badge follows in the overall
// tone (summaryBadge: danger on any mismatch), so a later mismatch shows
// too. An account no rule covers (or exempt) renders nothing. The rows of
// one list render share one GET /summary (loadSummary). Hovering or
// focusing the badge opens a card of each model with its
// highest-probability model and its confidence (or why there is none:
// insufficient samples), and a link to the
// account's results; a tap toggles it on touch screens. As in dynweight's
// weight badge the card is our own teleported panel: Enter or ArrowDown
// moves focus into it, Tab past its ends or Escape brings it back.
const props = defineProps<{ account: { id: number; name?: string; status?: string } }>()
const t = useMcHost().t
const { touch } = useViewport()
const summary = ref<AccountSummary | null>(null)

async function load() {
  const id = props.account?.id
  const s = id ? await loadSummary(id) : null
  if (props.account?.id === id) summary.value = s // the row may show another account by now
}
// The list keeps a row's instance across its reloads: a new row object reloads too.
watch(() => props.account, load, { immediate: true })

const badge = computed(() => (summary.value && summary.value.total > 0 ? summaryBadge(summary.value) : null))
const first = computed(() => (badge.value && summary.value ? firstModelBadge(summary.value) : null))
const modelLine = (m: AccountSummary['models'][number]) => {
  if (m.state === 'pending' || m.state === 'running' || m.state === 'error' || !m.top_model) return t(`state.${m.state}`)
  const line = t('card.top', { model: m.top_model, p: confidence(m) })
  return m.state === 'insufficient' || m.state === 'low_confidence' ? `${t(`state.${m.state}`)} · ${line}` : line
}

// ---- the card
const anchor = ref<HTMLElement>()
const card = ref<HTMLElement>()
const open = ref(false)
const pos = ref({ top: 0, left: 0 })
let timer: ReturnType<typeof setTimeout> | undefined
let returning = false

function later(fn: () => void, ms: number) {
  clearTimeout(timer)
  timer = setTimeout(fn, ms)
}

async function show() {
  clearTimeout(timer)
  if (open.value) return
  open.value = true
  window.addEventListener('scroll', hide, true)
  window.addEventListener('resize', hide)
  document.addEventListener('pointerdown', onOutside, true)
  await nextTick()
  const a = anchor.value?.getBoundingClientRect()
  const c = card.value
  if (!a || !c) return
  const m = 8
  const { offsetWidth: w, offsetHeight: h } = c
  const below = a.bottom + 4 + h <= window.innerHeight - m || a.top - 4 - h < m
  const left = a.left + w <= window.innerWidth - m ? a.left : a.right - w
  pos.value = { top: below ? a.bottom + 4 : a.top - 4 - h, left: Math.min(Math.max(m, left), Math.max(m, window.innerWidth - w - m)) }
}

function hide() {
  clearTimeout(timer)
  open.value = false
  window.removeEventListener('scroll', hide, true)
  window.removeEventListener('resize', hide)
  document.removeEventListener('pointerdown', onOutside, true)
}

function onOutside(e: PointerEvent) {
  const target = e.target as Node
  if (!anchor.value?.contains(target) && !card.value?.contains(target)) hide()
}

const cardLinks = () => [...(card.value?.querySelectorAll<HTMLElement>('a[href]') ?? [])]

async function intoCard(e: KeyboardEvent) {
  e.preventDefault()
  await show()
  cardLinks()[0]?.focus()
}

function backToBadge() {
  hide()
  returning = true
  anchor.value?.querySelector<HTMLElement>('a[href]')?.focus()
  returning = false
}

function onCardTab(e: KeyboardEvent) {
  const links = cardLinks()
  if (document.activeElement !== (e.shiftKey ? links[0] : links.at(-1))) return
  e.preventDefault()
  backToBadge()
}

function onFocusOut(e: FocusEvent) {
  const next = e.relatedTarget as Node | null
  if (!next || (!anchor.value?.contains(next) && !card.value?.contains(next))) later(hide, 0)
}

function onTap(e: MouseEvent) {
  if (!touch.value) return
  e.preventDefault()
  if (open.value) hide()
  else void show()
}

onBeforeUnmount(hide)
</script>

<template>
  <span
    v-if="summary && badge"
    ref="anchor"
    class="mc-acct-badge"
    @mouseenter="touch || later(show, 200)"
    @mouseleave="touch || later(hide, 150)"
    @focusin="touch || returning || show()"
    @focusout="onFocusOut"
    @keydown.esc="hide"
    @click.capture="onTap"
  >
    <SLink
      :to="dashboardRoute('status', account.id)"
      :aria-label="t('card.title', { m: summary.matched, t: summary.total })"
      aria-haspopup="true"
      :aria-expanded="open"
      @keydown.enter="intoCard"
      @keydown.down="intoCard"
    >
      <SBadge v-if="first" :tone="first.tone" size="xs" class="mc-num" :data-testid="`mc-badge-${account.id}`">
        <template v-if="first.model">{{ first.mark }} <span class="mc-acct-model" :title="first.text">{{ first.model }}</span>{{ first.pct && ` ${first.pct}` }}</template>
        <template v-else>{{ first.text }}</template>
      </SBadge>
      <SBadge v-else :tone="badge.tone" size="xs" class="mc-num" :data-testid="`mc-badge-${account.id}`">{{ badge.text }}</SBadge>
      <SBadge v-if="first && summary.total > 1" :tone="badge.tone" size="xs" class="mc-num mc-ml-xs" :data-testid="`mc-badge-sum-${account.id}`">{{ summary.matched }}/{{ summary.total }}</SBadge>
    </SLink>
    <Teleport to="body">
      <div
        v-if="open"
        ref="card"
        class="mc-acct-card"
        role="region"
        :aria-label="t('card.title', { m: summary.matched, t: summary.total })"
        :style="{ top: `${pos.top}px`, left: `${pos.left}px` }"
        @mouseenter="touch || show()"
        @mouseleave="touch || later(hide, 150)"
        @focusout="onFocusOut"
        @keydown.esc.stop="backToBadge"
        @keydown.tab="onCardTab"
      >
        <div class="mc-acct-card-head">
          <b>{{ t('card.title', { m: summary.matched, t: summary.total }) }}</b>
          <span v-if="summary.mismatched" class="mc-muted">· {{ t('card.mismatched', { n: summary.mismatched }) }}</span>
          <span v-if="summary.low_confidence" class="mc-muted">· {{ t('card.low_confidence', { n: summary.low_confidence }) }}</span>
          <span v-if="summary.insufficient" class="mc-muted">· {{ t('card.insufficient', { n: summary.insufficient }) }}</span>
          <SDateTime class="mc-muted" :value="unixDate(summary.checked_at)" mode="relative" :empty="t('status.never')" />
        </div>
        <table class="mc-mini">
          <tbody>
            <tr v-for="m in summary.models" :key="m.model">
              <td class="mc-mono mc-ellipsis" :title="m.model">{{ m.model }}</td>
              <td>
                <SBadge :tone="stateTone(m.state)" size="xs">{{ stateMark(m.state) }}</SBadge>
                <span class="mc-ml mc-mono">{{ modelLine(m) }}</span>
              </td>
            </tr>
          </tbody>
        </table>
        <div class="mc-acct-card-foot">
          <SLink :to="dashboardRoute('status', account.id)">{{ t('card.results') }}</SLink>
        </div>
      </div>
    </Teleport>
  </span>
</template>
