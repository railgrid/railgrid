import { describe, expect, it } from 'vitest'
import type { Item, Turn } from '../types'
import { applyItems, applyTurn, delegationOf, emptyChatState, project } from './reducer'

const S = 's1'
const at = (n: number) => `2026-12-05T10:00:${String(n).padStart(2, '0')}Z`

function item(id: string, seq: number, type: string, status: string, extra: Partial<Item> = {}): Item {
  return { sessionID: S, seq, id, turnID: 't1', type, status, createdAt: at(seq), updatedAt: at(seq), ...extra }
}

function turn(status: Turn['status']): Turn {
  return { id: 't1', sessionID: S, actor: 'alice', status, createdAt: at(1) }
}

const delegateCall = (status: string, content?: string) => item('call-1', 2, 'tool_call', status, {
  content,
  data: { callID: 'c1', name: 'delegate', arguments: { agent: 'researcher', task: 'What is 2+2?' } },
})

describe('delegated calls', () => {
  it('shows a delegate call as a delegated-call row, linked to the run it started', () => {
    const state = emptyChatState(S)
    applyTurn(state, turn('completed'))
    applyItems(state, [
      item('in', 1, 'user_message', 'completed', { content: 'ask the researcher' }),
      delegateCall('completed', 'run researcher-1a2b3c4d5e6f (agent researcher): Succeeded\n4'),
      item('ans', 3, 'agent_message', 'completed', { content: 'It is 4.' }),
    ])
    const answer = project(state).find(m => m.role === 'assistant')!
    const trace = answer.progress!.trace
    expect(trace).toHaveLength(1)
    const block = trace[0]
    expect(block.kind).toBe('delegation')
    if (block.kind !== 'delegation') return
    expect(block.delegation).toEqual({
      tool: 'delegate', agent: 'researcher', task: 'What is 2+2?', pending: false,
      runs: [{ name: 'researcher-1a2b3c4d5e6f', agent: 'researcher', phase: 'Succeeded' }],
    })
    // The call stays one of the turn's tools.
    expect(answer.tools.map(t => t.name)).toEqual(['delegate'])
    expect(answer.content).toBe('It is 4.')
  })

  it('shows a delegate still waiting, with no run yet', () => {
    const state = emptyChatState(S)
    applyTurn(state, turn('running'))
    applyItems(state, [item('in', 1, 'user_message', 'completed', { content: 'go' }), delegateCall('in_progress')])
    const block = project(state).find(m => m.role === 'assistant')!.progress!.trace[0]
    expect(block.kind === 'delegation' && block.delegation.pending && block.delegation.runs.length === 0).toBe(true)
  })

  it('reads every run a join collected, once each, and what was refused', () => {
    const join = delegationOf({
      id: 'c', name: 'join', pending: false, args: '{}',
      result: 'run a-1 (agent a): Succeeded\nfine\n\nrun b-2 (agent b): PendingApproval\nwaiting\n\nrun a-1 (agent a): Succeeded',
    })
    expect(join?.runs).toEqual([{ name: 'a-1', agent: 'a', phase: 'Succeeded' }, { name: 'b-2', agent: 'b', phase: 'PendingApproval' }])
    const refused = delegationOf({ id: 'c', name: 'spawn', pending: false, args: '{"agent":"b","task":"x"}', error: 'agent "b" already handed a task down this chain' })
    expect(refused).toMatchObject({ tool: 'spawn', agent: 'b', runs: [], error: 'agent "b" already handed a task down this chain' })
    expect(delegationOf({ id: 'c', name: 'web_fetch', pending: false })).toBeNull()
  })
})
