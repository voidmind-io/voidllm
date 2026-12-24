import { describe, it, expect } from 'vitest'
import { ApiError } from '../api/client'
import { policyErrorMessage } from '../components/features/privacy/policyForm'
import { describeOAuthApiError } from '../hooks/useMCPOAuth'
import { parseLimits } from './keys/keyForm'

// Everything behind cost_reports and pii_governance is in Pro and in Enterprise.
describe('license hints name both paid plans', () => {
  const unavailable = new ApiError(403, 'no', 'feature_unavailable')

  it('for a refused privacy policy', () => {
    expect(policyErrorMessage(unavailable)).toContain('requires a Pro or Enterprise license')
  })

  it('for a refused sign-in on a shared server', () => {
    expect(describeOAuthApiError(unavailable, 'failed')).toContain('needs a Pro or Enterprise license')
  })

  it('for a cost limit on a new key', () => {
    const limits = parseLimits(
      { dailyTokens: '', monthlyTokens: '', dailyCost: '5', monthlyCost: '', requestsPerMinute: '', requestsPerDay: '', tokensPerMinute: '' },
      false,
    )
    expect(limits.dailyCost.error).toContain('require a Pro or Enterprise license')
  })
})
