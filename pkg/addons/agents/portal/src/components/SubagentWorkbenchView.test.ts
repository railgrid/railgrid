import { describe, expect, it } from 'vitest'
import viewSource from './SubagentWorkbenchView.vue?raw'

describe('SubagentWorkbenchView reasoning steps', () => {
  it('maps reasoning steps into inline reasoning trace blocks without filtering against final text', () => {
    const start = viewSource.indexOf("if (step.kind === 'reasoning')")
    expect(start).toBeGreaterThan(-1)
    const block = viewSource.slice(start, viewSource.indexOf("if (step.kind === 'message')", start))
    expect(block).toContain("kind: 'reasoning'")
    expect(block).toContain('content: step.text ?? text')
    expect(block).not.toContain('finalTrimmed')
  })
})
