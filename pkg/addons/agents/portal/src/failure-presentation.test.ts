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

  it('falls back to the generic summary without a diagnostic', () => {
    expect(runFailurePresentation('failed', '').summary).toBe('Review the run details for more information.')
  })

  it('redacts secrets in the fallback summary', () => {
    expect(runFailurePresentation('failed', 'upstream said Authorization: Bearer abcdefghijklmnop').summary).not.toContain('abcdefghijklmnop')
  })
})
