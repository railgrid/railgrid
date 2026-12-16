import { describe, expect, it } from 'vitest'
import { projectSubagentTranscriptMessages } from './subagentTranscript'
import type { SubagentTurn } from '../types'

describe('projectSubagentTranscriptMessages', () => {
  it('omits empty assistant bubble for completed inferred subagent with no steps or final text', () => {
    const turns: SubagentTurn[] = [
      {
        itemID: 'sa-1',
        seq: 1,
        prompt: 'Check the working directory.',
        status: 'completed',
        inferred: true,
        steps: [],
        durationMS: 8549,
      },
    ]

    const messages = projectSubagentTranscriptMessages(turns, [])
    expect(messages).toHaveLength(1)
    expect(messages[0]).toMatchObject({
      id: 'sa-1-prompt',
      role: 'user',
      content: 'Check the working directory.',
    })
  })

  it('keeps assistant message when running, failed, or carrying steps/final text', () => {
    const running = projectSubagentTranscriptMessages([
      { itemID: 'sa-run', seq: 1, prompt: 'Work', status: 'running', steps: [] },
    ])
    expect(running.map(m => m.role)).toEqual(['user', 'assistant'])

    const withFinal = projectSubagentTranscriptMessages([
      {
        itemID: 'sa-done',
        seq: 2,
        prompt: 'Work',
        status: 'completed',
        steps: [{ id: 't1', kind: 'tool', name: 'Bash', args: 'pwd', status: 'completed', result: '/tmp' }],
        final: 'Done.',
        durationMS: 1200,
      },
    ])
    expect(withFinal.map(m => m.role)).toEqual(['user', 'assistant'])
    expect(withFinal[1].content).toBe('Done.')
    expect(withFinal[1].tools).toHaveLength(1)
  })
})
