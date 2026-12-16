import { describe, expect, it } from 'vitest'
import { runFailurePresentation } from './failure-presentation'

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
