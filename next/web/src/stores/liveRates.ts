import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { api, session } from '@sub2api/host'
import type { RateLive, UsageLive } from '@/api/types'

/** How often the top bar reads the counters while the page is visible. */
export const LIVE_RATES_POLL_MS = 5000
/** A read that hangs is given up after this, so the polling goes on. */
export const LIVE_RATES_TIMEOUT_MS = 10_000

/**
 * The whole site's concurrency, RPM and TPM (usage:all:read), shared by the
 * top bar, which polls them, and the operator dashboard, whose overview
 * carries them too: both show the same figures. Reads may overlap, so each is
 * stamped when it is sent and an answer older than the one shown is dropped.
 */
export const useLiveRatesStore = defineStore('liveRates', () => {
  const live = ref<RateLive | null>(null)
  /** An answer (or a failure) has arrived: null figures then are unavailable, not on their way. */
  const loaded = ref(false)
  let seq = 0
  /** The stamp of the read shown now. */
  const applied = ref(0)

  /** Stamps a read about to be sent. */
  const stamp = () => ++seq

  /** Takes up the answer of the read stamped `at`; none means the counters could not be read. */
  function adopt(next: RateLive | null | undefined, at = ++seq) {
    if (at < applied.value) return
    applied.value = at
    live.value = next ?? null
    loaded.value = true
  }

  /** Reads the counters. Never rejects: a background read shows no error, the next one tries again. */
  async function refresh(): Promise<void> {
    const at = stamp()
    try {
      adopt((await api.get<UsageLive>('/usage/live', undefined, { timeoutMs: LIVE_RATES_TIMEOUT_MS }))?.live, at)
    } catch {
      adopt(null, at)
    }
  }

  // Signed out: reads still on their way belong to the previous user.
  session.onChange((s) => {
    if (s) return
    applied.value = ++seq
    live.value = null
    loaded.value = false
  })

  return { live, loaded, applied: computed(() => applied.value), stamp, adopt, refresh }
})
