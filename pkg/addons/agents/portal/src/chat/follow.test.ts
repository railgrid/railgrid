import { describe, expect, it } from 'vitest'
import type { SessionEvent } from '../types'
import { followSession, loadWithRetry, type FollowStatus } from './follow'
import { applySnapshot, emptyChatState, project } from './reducer'

const ev = (seq: number, type: string, data: unknown): SessionEvent => ({ sessionID: 's', seq, type, data, createdAt: '2026-12-05T10:00:00Z' })

describe('followSession', () => {
  it('resumes after the last sequence when the stream drops, and stops on abort', async () => {
    const state = emptyChatState('s')
    const opened: number[] = []
    const statuses: FollowStatus[] = []
    const controller = new AbortController()
    const scripts: SessionEvent[][] = [
      [ev(1, 'turn.started', { turn: { id: 't', sessionID: 's', actor: 'a', status: 'running', createdAt: 'x' } }),
        ev(2, 'item.completed', { item: { sessionID: 's', seq: 1, id: 'u', turnID: 't', type: 'user_message', status: 'completed', content: 'hi', createdAt: 'x', updatedAt: 'x' } })],
      // The server replays from afterSequence; an overlapping event is harmless.
      [ev(2, 'item.completed', {}), ev(3, 'turn.completed', { turn: { id: 't', sessionID: 's', actor: 'a', status: 'completed', createdAt: 'x' } })],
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
      onChange: () => {},
      onStatus: s => statuses.push(s),
      sleep: async () => {},
    }, controller.signal)
    expect(opened).toEqual([0, 2, 3])
    expect(state.lastSeq).toBe(3)
    expect(project(state).map(m => m.content)).toEqual(['hi', ''])
    expect(project(state)[1].progress?.status).toBe('completed')
    expect(statuses[0]).toBe('connecting')
    expect(statuses).toContain('live')
    expect(statuses.at(-1)).toBe('closed')
  })

  it('backs off on errors and gives up on a fatal one', async () => {
    const delays: number[] = []
    let calls = 0
    const statuses: FollowStatus[] = []
    await followSession({
      state: emptyChatState('s'),
      open: () => {
        calls++
        return (async function* () {
          throw calls < 3 ? new Error('network') : Object.assign(new Error('gone'), { status: 404 })
        })()
      },
      onChange: () => {},
      onStatus: s => statuses.push(s),
      fatal: e => (e as { status?: number }).status === 404,
      backoff: [10, 20],
      sleep: async ms => { delays.push(ms) },
    }, new AbortController().signal)
    expect(calls).toBe(3)
    expect(delays).toEqual([10, 20])
    expect(statuses).toEqual(['connecting', 'reconnecting', 'reconnecting', 'closed'])
  })

  it('starts at snapshot eventSeq and batches burst notifications once per burst', async () => {
    const state = emptyChatState('s')
    applySnapshot(state, { items: [], turns: [], requests: [], eventSeq: 25 })
    const opened: number[] = []
    let changes = 0
    const controller = new AbortController()
    const events: SessionEvent[] = [
      ev(26, 'turn.started', { turn: { id: 't2', sessionID: 's', actor: 'a', status: 'running', createdAt: 'x' } }),
      ev(27, 'item.completed', { item: { sessionID: 's', seq: 1, id: 'u2', turnID: 't2', type: 'user_message', status: 'completed', content: 'hey', createdAt: 'x', updatedAt: 'x' } }),
      ev(28, 'turn.completed', { turn: { id: 't2', sessionID: 's', actor: 'a', status: 'completed', createdAt: 'x' } }),
    ]
    let sent = false
    await followSession({
      state,
      open: (after, _signal, onOpen) => {
        opened.push(after)
        return (async function* () {
          if (sent) {
            controller.abort()
            return
          }
          sent = true
          onOpen()
          yield* events
        })()
      },
      onChange: () => { changes++ },
      sleep: async () => {},
    }, controller.signal)
    expect(opened).toEqual([25, 28])
    expect(state.lastSeq).toBe(28)
    expect(changes).toBe(1)
  })
})

describe('loadWithRetry', () => {
  it('retries transient failures with backoff and stops immediately on fatal errors or abort', async () => {
    const delays: number[] = []
    const statuses: FollowStatus[] = []
    let attempts = 0
    const res = await loadWithRetry({
      load: async () => {
        attempts++
        if (attempts < 3) throw new Error('503')
        return 'hydrated'
      },
      fatal: () => false,
      backoff: [15, 30],
      onStatus: s => statuses.push(s),
      sleep: async ms => { delays.push(ms) },
    }, new AbortController().signal)
    expect(res).toBe('hydrated')
    expect(delays).toEqual([15, 30])
    expect(statuses).toEqual(['connecting', 'reconnecting', 'reconnecting'])

    let sleptOnFatal = false
    const fatalStatuses: FollowStatus[] = []
    await expect(loadWithRetry({
      load: async () => { throw Object.assign(new Error('forbidden'), { status: 403 }) },
      fatal: e => (e as { status?: number }).status === 403,
      onStatus: s => fatalStatuses.push(s),
      sleep: async () => { sleptOnFatal = true },
    }, new AbortController().signal)).rejects.toThrow('forbidden')
    expect(sleptOnFatal).toBe(false)
    expect(fatalStatuses).toEqual(['connecting', 'closed'])

    const controller = new AbortController()
    await expect(loadWithRetry({
      load: async () => { throw new Error('offline') },
      sleep: async () => { controller.abort() },
    }, controller.signal)).rejects.toBeDefined()
  })
})
