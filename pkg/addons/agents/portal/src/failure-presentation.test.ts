import { describe, expect, it } from 'vitest'
import { retryAfterLine, retryAfterTimes, runFailurePresentation, stripRetryAfter } from './failure-presentation'

describe('runFailurePresentation', () => {
  it('presents runner capacity exhaustion clearly', () => {
    expect(runFailurePresentation('failed', 'starting the harness turn: runner execution capacity is full (busy)')).toEqual({
      title: 'Harness is busy',
      summary: 'Another turn or pending approval is currently using this harness. Finish, approve, or stop it in its thread, then try again.',
    })
  })

  it('does not misclassify unrelated tool busy errors as harness capacity', () => {
    expect(runFailurePresentation('failed', 'tool failed: database is locked (busy)')).toEqual({
      title: 'Run failed',
      summary: 'The run stopped with: tool failed: database is locked (busy)',
    })
  })

  it('names an out-of-credits model refusal and points at model connections', () => {
    const p = runFailurePresentation('failed', 'railgrid: model API HTTP 402 402: This request would exceed your available credits given your current in-flight requests. Retry after in-flight requests settle, or add credits.')
    expect(p.title).toBe('The model is out of credits')
    expect(p.recovery?.target).toBe('model-connections')
  })

  it('names other providers\' billing refusals as out of credits', () => {
    for (const diagnostic of [
      'HTTP 402 Payment Required',
      'openai: 429 insufficient_quota: You exceeded your current quota',
      'insufficient credits for this request',
      'the account is out of credits',
      'anthropic: 400 Your credit balance is too low to access the Anthropic API',
    ]) {
      expect(runFailurePresentation('failed', diagnostic).title, diagnostic).toBe('The model is out of credits')
    }
  })

  it('does not call a rate limit or a quota setting out of credits', () => {
    for (const diagnostic of [
      '429 RESOURCE_EXHAUSTED: You have exceeded the requests-per-minute quota for model gemini',
      'Error 429: rate limit exceeded; quota resets in 60s',
      'HTTP 403: no quota project set for this request',
    ]) {
      const p = runFailurePresentation('failed', diagnostic)
      expect(p.title, diagnostic).not.toBe('The model is out of credits')
      expect(p.summary, diagnostic).toContain(diagnostic.slice(0, 20))
    }
  })

  it('falls back to the generic summary without a diagnostic', () => {
    expect(runFailurePresentation('failed', '').summary).toBe('Review the run details for more information.')
  })

  it('redacts secrets in the fallback summary', () => {
    expect(runFailurePresentation('failed', 'upstream said Authorization: Bearer abcdefghijklmnop').summary).not.toContain('abcdefghijklmnop')
  })
})

describe('a failure that says when to retry', () => {
  const at = (iso: string) => Date.parse(iso)
  const utc = { locale: 'en-GB', timeZone: 'UTC' }

  it('turns a spent allowance with a time into its own title and line', () => {
    const p = runFailurePresentation('failed', 'failed on all 3 attempts: gpt-5: model API HTTP 429 insufficient_quota: quota exhausted; retry after 2026-12-18T14:05:00Z')
    expect(p).toEqual({
      title: 'The model’s allowance is spent',
      summary: 'The model provider refused this run because the allowance behind the model connection is spent. Retry from where it failed once it is back, or choose another model.',
      recovery: { label: 'Review model connections', target: 'model-connections' },
      retry: { time: '2026-12-18T14:05:00Z', lead: 'none', several: false },
    })
    expect(retryAfterLine(p.retry!, at('2026-12-18T10:53:00Z'), utc)).toBe('It is back at 14:05 (in 3h 12m).')
  })

  it('keeps the raw phrase out of the quoted reason and names a rate limit as a spent allowance', () => {
    const p = runFailurePresentation('failed', 'gemini: model API HTTP 429 RESOURCE_EXHAUSTED: requests-per-minute quota exceeded; retry after 2026-12-18T14:05:00Z')
    expect(p.title).toBe('Run failed')
    expect(p.summary).toBe('The run stopped with: gemini: model API HTTP 429 RESOURCE_EXHAUSTED: requests-per-minute quota exceeded')
    expect(p.retry).toEqual({ time: '2026-12-18T14:05:00Z', lead: 'allowance', several: false })
    expect(retryAfterLine(p.retry!, at('2026-12-18T10:53:00Z'), utc)).toBe('The model’s allowance is spent. It is back at 14:05 (in 3h 12m).')
  })

  it('says only that the provider asked to wait when the failure is not about an allowance', () => {
    const p = runFailurePresentation('failed', 'gpt-5: model API HTTP 503 overloaded; retry after 2026-12-18T14:05:00Z')
    expect(p.summary).toBe('The run stopped with: gpt-5: model API HTTP 503 overloaded')
    expect(p.retry?.lead).toBe('provider')
    expect(retryAfterLine(p.retry!, at('2026-12-18T14:03:00Z'), utc)).toBe('The provider asked to retry after 14:05 (in 2m).')
  })

  it('waits for the earliest of several models', () => {
    const diagnostic = 'failed on all 3 attempts: gpt-5: model API HTTP 429 insufficient_quota: quota exhausted; retry after 2026-12-19T00:00:00Z; claude: model API HTTP 429 rate limit; retry after 2026-12-18T14:05:00Z'
    expect(retryAfterTimes(diagnostic)).toEqual(['2026-12-18T14:05:00Z', '2026-12-19T00:00:00Z'])
    const p = runFailurePresentation('failed', diagnostic)
    expect(p.title).toBe('The model’s allowance is spent')
    expect(p.retry).toEqual({ time: '2026-12-18T14:05:00Z', lead: 'none', several: true })
    expect(retryAfterLine(p.retry!, at('2026-12-18T10:53:00Z'), utc)).toBe('The first model is back at 14:05 (in 3h 12m).')
    expect(retryAfterLine({ ...p.retry!, lead: 'allowance' }, at('2026-12-18T10:53:00Z'), utc)).toBe('The models’ allowances are spent. The first model is back at 14:05 (in 3h 12m).')
  })

  it('counts the same time named twice as one', () => {
    const p = runFailurePresentation('failed', 'a: 429 rate limit; retry after 2026-12-18T14:05:00Z; b: 429 rate limit; retry after 2026-12-18T14:05:00Z')
    expect(p.retry?.several).toBe(false)
  })

  it('ignores a trailing phrase the message limit cut, and does not quote it', () => {
    const diagnostic = 'gpt-5: model API HTTP 503 overloaded; retry after 2026-12-18T14:05:00Z; claude: model API HTTP 503 overloaded; retry after 2026-12-18T09:0'
    expect(retryAfterTimes(diagnostic)).toEqual(['2026-12-18T14:05:00Z'])
    const p = runFailurePresentation('failed', diagnostic)
    expect(p.retry).toEqual({ time: '2026-12-18T14:05:00Z', lead: 'provider', several: false })
    expect(p.summary).toBe('The run stopped with: gpt-5: model API HTTP 503 overloaded; claude: model API HTTP 503 overloaded')
    expect(stripRetryAfter('x; retry after ')).toBe('x')
    expect(runFailurePresentation('failed', 'gpt-5: model API HTTP 503 overloaded; retry after 2026-12-1').retry).toBeUndefined()
  })

  it('says a time that has passed is now', () => {
    const now = at('2026-12-18T15:00:00Z')
    expect(retryAfterLine({ time: '2026-12-18T14:05:00Z', lead: 'none', several: false }, now, utc)).toBe('It should be available again now.')
    expect(retryAfterLine({ time: '2026-12-18T14:05:00Z', lead: 'provider', several: false }, now, utc)).toBe('It should be available again now.')
    expect(retryAfterLine({ time: '2026-12-18T14:05:00Z', lead: 'allowance', several: true }, now, utc)).toBe('The model’s allowance was spent. It should be available again now.')
    expect(retryAfterLine({ time: '2026-12-18T15:00:00Z', lead: 'none', several: false }, now, utc)).toBe('It should be available again now.')
  })

  it('names the day when the time is not today', () => {
    expect(retryAfterLine({ time: '2026-12-19T00:00:00Z', lead: 'none', several: false }, at('2026-12-18T10:53:00Z'), utc)).toBe('It is back at 19 Dec, 00:00 (in 13h 7m).')
  })

  it('leaves a failure without the phrase as it was', () => {
    const credits = runFailurePresentation('failed', 'openai: 429 insufficient_quota: You exceeded your current quota')
    expect(credits.title).toBe('The model is out of credits')
    expect(credits.retry).toBeUndefined()
    expect(runFailurePresentation('failed', 'Error 429: rate limit exceeded; quota resets in 60s')).toEqual({
      title: 'Run failed',
      summary: 'The run stopped with: Error 429: rate limit exceeded; quota resets in 60s',
    })
  })

  it('does not look for a time in a canceled or interrupted run', () => {
    expect(runFailurePresentation('aborted', 'stopped; retry after 2026-12-18T14:05:00Z').retry).toBeUndefined()
    expect(runFailurePresentation('interrupted', 'stream lost; retry after 2026-12-18T14:05:00Z').retry).toBeUndefined()
  })
})
