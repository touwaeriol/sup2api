import type { RateLive, UsageOverview } from '@/api/types'
import { formatTokens, num } from '@/components/stats/stats'
import { formatNumber } from '@/utils/format'

type Translate = (key: string, named: Record<string, unknown>) => string

/** The texts of a dashboard's throughput card. */
export interface ThroughputFigures {
  value: string
  sub: string
  sub2?: string
}

/**
 * Throughput of an overview: the last minute and the requests in flight
 * (`live`, else the overview's own counters), or the average of the last 5
 * minutes when the overview came without them. null stands for counters that
 * could not be read: the average is as old as the overview, so the figures
 * are '—' instead.
 */
export function throughputFigures(overview: UsageOverview | null, t: Translate, live: RateLive | null | undefined = overview?.live): ThroughputFigures {
  if (live === undefined) {
    return {
      value: t('dashboard.user.rpm', { n: formatNumber(num(overview?.last_5m.requests) / 5, 1) }),
      sub: t('dashboard.user.tpm', { n: formatTokens(num(overview?.last_5m.tokens) / 5) })
    }
  }
  return {
    value: t('dashboard.user.rpm', { n: formatNumber(live?.rpm) }),
    sub: t('dashboard.user.liveTpm', { n: live ? formatTokens(live.tpm) : '—' }),
    sub2: t('dashboard.user.liveConcurrency', { n: formatNumber(live?.concurrency) })
  }
}
