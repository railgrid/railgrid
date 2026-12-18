import { describe, expect, it } from 'vitest'
import { formatAmount, formatCount, formatDuration, formatShortDuration, mayReportUsage, presentExpiry, presentProviderUsage, presentUsageWindow, summarizeProviderUsage } from './provider-usage'
import type { ProviderUsage, ProviderUsageWindow } from './types'

const NOW = Date.parse('2026-12-18T12:00:00Z')
const MINUTE = 60_000
const HOUR = 60 * MINUTE
const at = (ms: number) => new Date(NOW + ms).toISOString()

function window(over: Partial<ProviderUsageWindow>): ProviderUsageWindow {
  return { name: 'allowance', unit: 'tokens', renewal: 'none', ...over }
}

describe('mayReportUsage', () => {
  it('asks only the provider types that can answer', () => {
    expect(mayReportUsage('openai-compatible')).toBe(true)
    expect(['openai', 'anthropic', 'google', 'claude-code', 'codex', 'antigravity', '', undefined].map(mayReportUsage)).toEqual(Array(8).fill(false))
  })
})

describe('formatting', () => {
  it('writes counts compactly', () => {
    expect([0, 950, 1000, 1234, 12_345, 380_000, 999_950, 1_000_000, 1_250_000, 2_500_000_000].map(formatCount)).toEqual(['0', '950', '1K', '1.23K', '12.3K', '380K', '1M', '1M', '1.25M', '2.5B'])
  })

  it('writes money with cents and tokens without a unit', () => {
    expect(formatAmount(3.2, 'usd')).toBe('$3.20')
    expect(formatAmount(1234.5, 'usd')).toBe('$1,234.50')
    expect(formatAmount(250_000, 'usd')).toBe('$250K')
    expect(formatAmount(380_000, 'tokens')).toBe('380K')
  })

  it('writes durations in at most two units', () => {
    expect(formatDuration(3 * HOUR + 12 * MINUTE + 40_000)).toBe('3h 12m')
    expect(formatDuration(2 * 24 * HOUR + 4 * HOUR + 30 * MINUTE)).toBe('2d 4h')
    expect(formatDuration(5 * HOUR)).toBe('5h')
    expect(formatDuration(40 * MINUTE)).toBe('40m')
    expect(formatDuration(20_000)).toBe('less than a minute')
    expect([3 * HOUR + 12 * MINUTE, 40 * MINUTE, 50 * HOUR, 20_000].map(formatShortDuration)).toEqual(['3h', '40m', '2d', '<1m'])
  })
})

describe('presentUsageWindow', () => {
  it('leads with percent used and keeps the raw numbers second', () => {
    const view = presentUsageWindow(window({ limit: 1_000_000, used: 620_000, renewal: 'fixed', resetTime: at(3 * HOUR + 12 * MINUTE) }), NOW)
    expect(view).toMatchObject({ label: 'Allowance', percent: 62, headline: '62% used', detail: '620K of 1M tokens', renewal: 'Resets in 3h 12m', tone: 'neutral', spent: false, short: '62% · 3h' })
    expect(view.resetTime).toBe(at(3 * HOUR + 12 * MINUTE))
  })

  it('reads money', () => {
    const view = presentUsageWindow(window({ name: 'credits', unit: 'usd', limit: 10, used: 3.2 }), NOW)
    expect(view).toMatchObject({ label: 'Credits', percent: 32, headline: '32% used', detail: '$3.20 of $10.00', renewal: 'Does not renew', short: '32%' })
  })

  it('works out the quantity the provider left out', () => {
    expect(presentUsageWindow(window({ limit: 1000, remaining: 250 }), NOW)).toMatchObject({ percent: 75, detail: '750 of 1K tokens' })
  })

  it('says only what was used when there is no limit', () => {
    expect(presentUsageWindow(window({ used: 380_000 }), NOW)).toMatchObject({ percent: null, headline: '380K tokens used', detail: '', tone: 'neutral', short: '380K used' })
    expect(presentUsageWindow(window({ unit: 'usd', used: 3.2 }), NOW)).toMatchObject({ percent: null, headline: '$3.20 used' })
    expect(presentUsageWindow(window({ unit: 'usd', remaining: 6.8 }), NOW)).toMatchObject({ percent: null, headline: '$6.80 left' })
  })

  it('warns from 80% and never rounds an unspent allowance to 100%', () => {
    expect(presentUsageWindow(window({ limit: 100, used: 79 }), NOW).tone).toBe('neutral')
    expect(presentUsageWindow(window({ limit: 100, used: 80 }), NOW).tone).toBe('warning')
    expect(presentUsageWindow(window({ limit: 1000, used: 999 }), NOW)).toMatchObject({ percent: 99, tone: 'warning', spent: false })
    expect(presentUsageWindow(window({ limit: 1_000_000, used: 10 }), NOW)).toMatchObject({ percent: 0, headline: 'Less than 1% used', short: '<1%' })
  })

  it('describes a continuous refill', () => {
    expect(presentUsageWindow(window({ limit: 100, used: 40, renewal: 'continuous', resetTime: at(40 * MINUTE) }), NOW)).toMatchObject({ renewal: 'Refills continuously · full again in 40m', short: '40% · 40m' })
    expect(presentUsageWindow(window({ limit: 100, used: 0, renewal: 'continuous' }), NOW).renewal).toBe('Full')
    expect(presentUsageWindow(window({ limit: 100, used: 40, renewal: 'continuous' }), NOW).renewal).toBe('Refills continuously')
  })

  it('says how a spent allowance comes back', () => {
    expect(presentUsageWindow(window({ limit: 100, used: 100, renewal: 'fixed', resetTime: at(3 * HOUR + 12 * MINUTE) }), NOW)).toMatchObject({ percent: 100, headline: '100% used', tone: 'danger', spent: true, renewal: 'Allowance spent · back in 3h 12m', short: 'Spent · 3h' })
    expect(presentUsageWindow(window({ limit: 100, used: 130, renewal: 'continuous', resetTime: at(40 * MINUTE) }), NOW)).toMatchObject({ percent: 100, renewal: 'Allowance spent · refilling, full again in 40m' })
    expect(presentUsageWindow(window({ limit: 100, remaining: 0, renewal: 'continuous' }), NOW).renewal).toBe('Allowance spent · refilling, next tokens shortly')
    expect(presentUsageWindow(window({ limit: 100, used: 100 }), NOW).renewal).toBe('Allowance spent · raise the allowance to continue')
    expect(presentUsageWindow(window({ name: 'credits', unit: 'usd', remaining: 0 }), NOW)).toMatchObject({ spent: true, tone: 'danger', renewal: 'Credits spent · add credits to continue', short: 'Spent' })
  })

  it('never counts down to a reset that has passed', () => {
    const passed = presentUsageWindow(window({ limit: 100, used: 50, renewal: 'fixed', resetTime: at(-5 * MINUTE) }), NOW)
    expect(passed).toMatchObject({ renewal: 'Resets now', short: '50%' })
    expect(passed.resetTime).toBeUndefined()
    expect(presentUsageWindow(window({ limit: 100, used: 100, renewal: 'fixed', resetTime: at(-5 * MINUTE) }), NOW).renewal).toBe('Allowance spent · resets now')
    expect(presentUsageWindow(window({ limit: 100, used: 50, renewal: 'continuous', resetTime: at(-1) }), NOW).renewal).toBe('Refills continuously')
    expect(presentUsageWindow(window({ limit: 100, used: 50, renewal: 'fixed', resetTime: 'soon' }), NOW).renewal).toBe('')
    expect(presentUsageWindow(window({ limit: 100, used: 50, renewal: 'fixed', periodSeconds: 5 * 3600 }), NOW).renewal).toBe('Resets every 5h')
  })

  it('ignores numbers that are not quantities', () => {
    expect(presentUsageWindow(window({ limit: Number.NaN, used: -5 }), NOW)).toMatchObject({ percent: null, headline: '', short: '' })
  })
})

describe('presentExpiry', () => {
  it('says when the key expires', () => {
    expect(presentExpiry(at(76 * HOUR), NOW)).toMatchObject({ text: 'Key expires in 3d 4h', expired: false })
    expect(presentExpiry(at(-HOUR), NOW)).toMatchObject({ text: 'Key expired', expired: true })
    expect(presentExpiry(undefined, NOW)).toBeNull()
    expect(presentExpiry('never', NOW)).toBeNull()
  })
})

describe('presentProviderUsage', () => {
  const windows: ProviderUsageWindow[] = [
    window({ name: 'credits', unit: 'usd', limit: 10, used: 3.2 }),
    window({ limit: 1_000_000, used: 900_000, renewal: 'fixed', resetTime: at(3 * HOUR) }),
  ]

  it('tells a provider that reports nothing from one that could not be asked', () => {
    expect(presentProviderUsage({ supported: false, source: '' }, NOW)).toEqual({ kind: 'unsupported' })
    expect(presentProviderUsage({ supported: true, source: 'openrouter', message: 'OpenRouter did not answer.' }, NOW)).toEqual({ kind: 'unavailable', message: 'OpenRouter did not answer.', expiry: null })
    expect(presentProviderUsage({ supported: true, source: 'openrouter', windows: [window({})] }, NOW)).toMatchObject({ kind: 'unavailable', message: 'Usage could not be read just now.' })
  })

  it('presents each window and the key expiry', () => {
    const view = presentProviderUsage({ supported: true, source: 'switchboard', windows, expiresAt: at(76 * HOUR) }, NOW)
    expect(view.kind).toBe('windows')
    if (view.kind !== 'windows') return
    expect(view.windows.map(w => w.headline)).toEqual(['32% used', '90% used'])
    expect(view.expiry?.text).toBe('Key expires in 3d 4h')
  })

  it('summarizes the window closest to its limit for the list', () => {
    const usage: ProviderUsage = { supported: true, source: 'switchboard', windows }
    expect(summarizeProviderUsage(usage, NOW)).toEqual({ text: '90% · 3h', title: 'Allowance: 90% used · 900K of 1M tokens · Resets in 3h', tone: 'warning' })
    expect(summarizeProviderUsage({ ...usage, windows: [...windows, window({ name: 'credits', unit: 'usd', remaining: 0 })] }, NOW)).toMatchObject({ text: 'Spent', tone: 'danger' })
    expect(summarizeProviderUsage({ supported: false, source: '' }, NOW)).toBeNull()
    expect(summarizeProviderUsage({ supported: true, source: 'openrouter', message: 'no' }, NOW)).toBeNull()
    expect(summarizeProviderUsage(null, NOW)).toBeNull()
  })
})
