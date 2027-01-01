import {
  RATE_LIMITS,
  rateLimitsBody as userLimitsBody,
  rateLimitsErrors as userLimitsErrors,
  rateLimitsForm as userLimitsForm,
  type RateLimitsForm as UserLimitsForm
} from '@/components/limits/rateLimitForm'
import type { RateLimits } from '@/api/types'

// A user has the rate caps alone: the shared form is its whole form.
export { userLimitsBody, userLimitsErrors, userLimitsForm, type UserLimitsForm }

/** The caps of form that differ from those read from the server; none when they were never read. */
export function changedLimits(form: UserLimitsForm, loaded: UserLimitsForm | null): Partial<RateLimits> {
  if (!loaded) return {}
  const body = userLimitsBody(form)
  const was = userLimitsBody(loaded)
  return Object.fromEntries(RATE_LIMITS.filter(({ field }) => body[field] !== was[field]).map(({ field }) => [field, body[field]]))
}
