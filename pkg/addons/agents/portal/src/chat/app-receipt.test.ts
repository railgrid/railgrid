import { describe, expect, it } from 'vitest'
import type { Item, Turn } from '../types'
import { applyItems, applyTurn, emptyChatState, project } from './reducer'

const S = 's1'
const at = (n: number) => `2026-12-05T10:00:${String(n).padStart(2, '0')}Z`
const app = { connection: 'reports', resourceUri: 'ui://reports/result', resultSize: 11, resultSha256: 'a'.repeat(64) }

function item(id: string, seq: number, type: string, status: string, extra: Partial<Item> = {}): Item {
  return { sessionID: S, seq, id, turnID: 't1', type, status, createdAt: at(seq), updatedAt: at(seq), ...extra }
}

function tools(items: Item[]) {
  const state = emptyChatState(S)
  const turn: Turn = { id: 't1', sessionID: S, actor: 'alice', status: 'completed', createdAt: at(1) }
  applyTurn(state, turn)
  applyItems(state, [item('in', 1, 'user_message', 'completed', { content: 'report' }), ...items,
    item('ans', 9, 'agent_message', 'completed', { content: 'Done.' })])
  return project(state).find(m => m.role === 'assistant')!.tools
}

describe('MCP App receipts on tool items', () => {
  it('names the view of a settled, successful call by its item', () => {
    const [tool] = tools([item('t-t1-c1', 2, 'tool_call', 'completed', { content: '{"total":3}', data: { callID: 'c1', name: 'reports__report', app } })])
    expect(tool!.app).toEqual({ itemID: 't-t1-c1', seq: 2, connection: 'reports', resourceUri: 'ui://reports/result', resultSha256: 'a'.repeat(64) })
  })

  it('names none for a failed or running call, or a call without an app', () => {
    const got = tools([
      item('t-t1-c1', 2, 'tool_call', 'failed', { content: 'boom', data: { callID: 'c1', name: 'reports__report', error: true, app } }),
      item('t-t1-c2', 3, 'tool_call', 'in_progress', { data: { callID: 'c2', name: 'reports__report', app } }),
      item('t-t1-c3', 4, 'tool_call', 'completed', { content: 'ok', data: { callID: 'c3', name: 'reports__plain' } }),
      item('t-t1-c4', 5, 'tool_call', 'completed', { content: 'ok', data: { callID: 'c4', name: 'reports__report', app: { connection: 7 } } }),
    ])
    expect(got.map(t => t.app)).toEqual([undefined, undefined, undefined, undefined])
  })
})
