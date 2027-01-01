import { beforeEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n'
import { rateLimitsErrors, rateLimitsForm } from './rateLimitForm'

const MAX = { rpm_limit: 1_000_000, tpm_limit: 1_000_000_000_000, max_concurrency: 100_000 }

describe('rate limit form errors', () => {
  beforeEach(() => {
    i18n.global.locale.value = 'zh'
  })

  it('takes whole numbers from 0 to the cap of each field, and empty ones', () => {
    expect(rateLimitsErrors(MAX)).toEqual({})
    expect(rateLimitsErrors({ rpm_limit: 0, tpm_limit: 0, max_concurrency: 0 })).toEqual({})
    expect(rateLimitsErrors(rateLimitsForm())).toEqual({})
  })

  it('refuses each field past its cap, in the words of the field', () => {
    expect(rateLimitsErrors({ rpm_limit: MAX.rpm_limit + 1, tpm_limit: MAX.tpm_limit + 1, max_concurrency: MAX.max_concurrency + 1 })).toEqual({
      rpm_limit: '请输入 0 到 1,000,000 之间的整数，或留空',
      tpm_limit: '请输入 0 到 1,000,000,000,000 之间的整数，或留空',
      max_concurrency: '请输入 0 到 100,000 之间的整数，或留空'
    })
  })

  it('refuses negative numbers and fractions, in the language of the console', () => {
    i18n.global.locale.value = 'en'
    expect(rateLimitsErrors({ rpm_limit: -1, tpm_limit: 1.5, max_concurrency: null })).toEqual({
      rpm_limit: 'Enter a whole number from 0 to 1,000,000, or leave it empty',
      tpm_limit: 'Enter a whole number from 0 to 1,000,000,000,000, or leave it empty'
    })
  })
})
