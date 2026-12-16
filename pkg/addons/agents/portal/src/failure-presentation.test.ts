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
      summary: 'Review the run details for more information.',
    })
  })
})
