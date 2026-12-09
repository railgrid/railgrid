import { describe, expect, it } from 'vitest'
import type { SessionEvent } from './types'
import { followSession, type FollowStatus } from './follow'
import { applySnapshot, emptyState, project } from './reducer'

const ev = (seq: number, type: string, data: unknown): SessionEvent => ({
  sessionID: 's',
  seq,
  type,
  data,
  createdAt: '2026-12-05T10:00:00Z',
})

describe('followSession', () => {
  it('opens at snapshot eventSeq and batches rapid bursts before notifying once per batch', async () => {
    const state = emptyState('s')
    applySnapshot(state, {
      items: [],
      turns: [],
      requests: [],
      eventSeq: 40,
    })
    const opened: number[] = []
    const statuses: FollowStatus[] = []
    let changes = 0
    const controller = new AbortController()
    const scripts: SessionEvent[][] = [
      [
        ev(41, 'turn.started', { turn: { id: 't1', sessionID: 's', actor: 'a', status: 'running', createdAt: 'x' } }),
        ev(42, 'item.completed', { item: { sessionID: 's', seq: 1, id: 'u1', turnID: 't1', type: 'user_message', status: 'completed', content: 'hi', createdAt: 'x', updatedAt: 'x' } }),
        ev(43, 'item.completed', { item: { sessionID: 's', seq: 2, id: 'a1', turnID: 't1', type: 'agent_message', phase: 'final', status: 'completed', content: 'done', createdAt: 'x', updatedAt: 'x' } }),
        ev(44, 'turn.completed', { turn: { id: 't1', sessionID: 's', actor: 'a', status: 'completed', createdAt: 'x' } }),
      ],
    ]

    await followSession({
      state,
      open: (after, _signal, onOpen) => {
        opened.push(after)
        const events = scripts.shift()
        return (async function* () {
          if (!events) {
            controller.abort()
            return
          }
          onOpen()
          yield* events
        })()
      },
      onChange: () => { changes++ },
      onStatus: s => statuses.push(s),
      sleep: async () => {},
    }, controller.signal)

    expect(opened).toEqual([40, 44])
    expect(state.lastSeq).toBe(44)
    expect(changes).toBe(1)
    expect(project(state).map(m => m.content)).toEqual(['hi', 'done'])
    expect(statuses.at(-1)).toBe('closed')
  })
})
