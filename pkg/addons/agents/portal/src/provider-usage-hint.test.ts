import { describe, expect, it } from 'vitest'
import { providerUsageHint } from './provider-usage-hint'
import type { ProviderUsage, ProviderUsageWindow } from './types'

const NOW = Date.parse('2026-12-18T10:00:00Z')
const usage = (...windows: ProviderUsageWindow[]): ProviderUsage => ({ supported: true, source: 'switchboard', windows })
const allowance = (extra: Partial<ProviderUsageWindow>): ProviderUsageWindow => ({ name: 'allowance', unit: 'tokens', renewal: 'fixed', ...extra })

describe('providerUsageHint', () => {
  it('says nothing while the allowance is under 80% used', () => {
    expect(providerUsageHint(usage(allowance({ limit: 1000, used: 790 })), NOW, 'railgrid')).toBeNull()
    expect(providerUsageHint(usage(allowance({ used: 5000 })), NOW, 'railgrid')).toBeNull()
  })

  it('says nothing without an answer, for an unsupported provider, or with no windows', () => {
    expect(providerUsageHint(null, NOW)).toBeNull()
    expect(providerUsageHint({ supported: false, windows: [allowance({ limit: 10, used: 10 })] }, NOW)).toBeNull()
    expect(providerUsageHint({ supported: true, message: 'could not be asked' }, NOW)).toBeNull()
    expect(providerUsageHint(usage(), NOW)).toBeNull()
  })

  it('names the share used and the reset once 80% is used', () => {
    expect(providerUsageHint(usage(allowance({ limit: 1000, used: 850, resetTime: '2026-12-18T13:00:00Z' })), NOW, 'railgrid'))
      .toEqual({ text: 'railgrid: 85% of the allowance used · resets in 3h', spent: false })
    expect(providerUsageHint(usage(allowance({ limit: 1000, remaining: 200 })), NOW))
      .toEqual({ text: '80% of the allowance used', spent: false })
  })

  it('never says 100% of an allowance that is not spent', () => {
    expect(providerUsageHint(usage(allowance({ limit: 1000, used: 999 })), NOW)?.text).toBe('99% of the allowance used')
  })

  it('says a spent allowance is spent and when it is back', () => {
    expect(providerUsageHint(usage(allowance({ limit: 1000, used: 1000, resetTime: '2026-12-18T13:12:00Z' })), NOW))
      .toEqual({ text: 'Allowance spent · back in 3h 12m', spent: true })
    expect(providerUsageHint(usage(allowance({ remaining: 0, resetTime: '2026-12-18T09:00:00Z' })), NOW, 'railgrid'))
      .toEqual({ text: 'railgrid: allowance spent', spent: true })
    expect(providerUsageHint(usage(allowance({ renewal: 'continuous', limit: 10, used: 12, resetTime: '2026-12-18T10:40:00Z' })), NOW)?.text)
      .toBe('Allowance spent · full again in 40m')
  })

  it('leads with the window closest to its limit', () => {
    const credits: ProviderUsageWindow = { name: 'credits', unit: 'usd', renewal: 'none', limit: 10, used: 9 }
    expect(providerUsageHint(usage(allowance({ limit: 1000, used: 100 }), credits), NOW)?.text).toBe('90% of the credits used')
    expect(providerUsageHint(usage(credits, allowance({ limit: 1000, used: 1000 })), NOW)?.text).toBe('Allowance spent')
  })
})
