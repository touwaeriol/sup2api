import type { RateLimits } from '@/api/types'
import { i18n } from '@/i18n'
import { formatNumber } from '@/utils/format'

/** The rate caps in the order of the form, each with the largest value the server takes. */
export const RATE_LIMITS = [
  { field: 'rpm_limit', label: 'apikeys.limits.rpm', max: 1_000_000 },
  { field: 'tpm_limit', label: 'apikeys.limits.tpm', max: 1_000_000_000_000 },
  { field: 'max_concurrency', label: 'apikeys.limits.concurrency', max: 100_000 }
] as const

/** Form values of the caps: unlimited ones empty. */
export type RateLimitsForm = Record<keyof RateLimits, number | null>

export const rateLimitsForm = (x?: Partial<RateLimits> | null): RateLimitsForm => ({
  rpm_limit: x?.rpm_limit || null,
  tpm_limit: x?.tpm_limit || null,
  max_concurrency: x?.max_concurrency || null
})

/** Request body of form values: empty = 0 (unlimited). */
export const rateLimitsBody = (form: RateLimitsForm): RateLimits => ({
  rpm_limit: form.rpm_limit || 0,
  tpm_limit: form.tpm_limit || 0,
  max_concurrency: form.max_concurrency || 0
})

/** Field errors (translated) of values the server would refuse: caps are whole numbers from 0 to their maximum. */
export function rateLimitsErrors(form: RateLimitsForm): Record<string, string> {
  const body = rateLimitsBody(form)
  const bad = RATE_LIMITS.filter(({ field, max }) => !Number.isInteger(body[field]) || body[field] < 0 || body[field] > max)
  return Object.fromEntries(bad.map(({ field, max }) => [field, i18n.global.t('apikeys.limits.invalid', { max: formatNumber(max) })]))
}
