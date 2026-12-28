import { describe, expect, it, vi } from 'vitest'
import { isHiddenSession, isSideQuestionSession, listSessionsWithTargetCount } from './sessionPagination'
import type { Session } from './types'

function makeSession(id: string, kind?: string): Session {
  return {
    id,
    createdBy: 'u-1',
    visibility: 'private',
    ...(kind ? { settings: { kind, parentSessionId: 'p-1', parentItemSeq: 1 } } : {}),
    eventSeq: 1,
    itemSeq: 1,
    createdAt: '2026-12-10T00:00:00Z',
    updatedAt: '2026-12-10T00:00:00Z',
  }
}

describe('sessionPagination', () => {
  it('detects side-question and hidden sessions cleanly', () => {
    expect(isSideQuestionSession(null)).toBe(false)
    expect(isSideQuestionSession(makeSession('m-1'))).toBe(false)
    expect(isSideQuestionSession(makeSession('sq-1', 'side-question'))).toBe(true)

    expect(isHiddenSession(null)).toBe(false)
    expect(isHiddenSession(makeSession('m-1'))).toBe(false)
    expect(isHiddenSession({ ...makeSession('h-1'), settings: { hidden: false } })).toBe(false)
    expect(isHiddenSession({ ...makeSession('h-2'), settings: { hidden: true } })).toBe(true)
  })

  it('excludes hidden sessions from primaryCount when paginating', async () => {
    const sessions = vi.fn(async (_agent: string, opts?: { continue?: string }) => {
      if (!opts?.continue) {
        return {
          items: [
            { ...makeSession('h-1'), settings: { hidden: true } },
            { ...makeSession('h-2'), settings: { hidden: true } },
          ],
          continue: 'cursor-2',
        }
      }
      return {
        items: [makeSession('m-1')],
      }
    })
    const res = await listSessionsWithTargetCount({ sessions }, 'helper', {
      targetPrimaryCount: 1,
      pageSize: 2,
    })
    expect(sessions).toHaveBeenCalledTimes(2)
    expect(res.primaryCount).toBe(1)
    expect(res.hasMore).toBe(false)
    expect(res.items.map(s => s.id)).toEqual(['h-1', 'h-2', 'm-1'])
  })

  it('stops after a single page when continue cursor is absent', async () => {
    const sessions = vi.fn(async () => ({
      items: [makeSession('m-1'), makeSession('sq-1', 'side-question')],
    }))
    const res = await listSessionsWithTargetCount({ sessions }, 'helper', {
      targetPrimaryCount: 100,
      pageSize: 100,
    })
    expect(sessions).toHaveBeenCalledTimes(1)
    expect(sessions).toHaveBeenCalledWith('helper', { limit: 100 })
    expect(res.primaryCount).toBe(1)
    expect(res.hasMore).toBe(false)
    expect(res.items.map(s => s.id)).toEqual(['m-1', 'sq-1'])
  })

  it('continues past side-question-heavy pages to collect primary threads and deduplicates IDs', async () => {
    const sessions = vi.fn(async (_agent: string, opts?: { archived?: boolean; limit?: number; continue?: string }) => {
      if (!opts?.continue) {
        return {
          items: [
            makeSession('sq-1', 'side-question'),
            makeSession('sq-2', 'side-question'),
            makeSession('sq-3', 'side-question'),
          ],
          continue: 'cursor-2',
        }
      }
      if (opts.continue === 'cursor-2') {
        return {
          items: [
            makeSession('sq-3', 'side-question'), // duplicate across boundary
            makeSession('m-1'),
            makeSession('sq-4', 'side-question'),
          ],
          continue: 'cursor-3',
        }
      }
      return {
        items: [makeSession('m-2'), makeSession('m-3')],
        continue: 'cursor-4',
      }
    })

    const res = await listSessionsWithTargetCount({ sessions }, 'helper', {
      archived: true,
      targetPrimaryCount: 2,
      pageSize: 3,
    })
    expect(sessions).toHaveBeenCalledTimes(3)
    expect(sessions).toHaveBeenNthCalledWith(1, 'helper', { archived: true, limit: 3 })
    expect(sessions).toHaveBeenNthCalledWith(2, 'helper', { archived: true, limit: 3, continue: 'cursor-2' })
    expect(sessions).toHaveBeenNthCalledWith(3, 'helper', { archived: true, limit: 3, continue: 'cursor-3' })
    expect(res.primaryCount).toBe(3)
    expect(res.hasMore).toBe(true)
    expect(res.items.map(s => s.id)).toEqual(['sq-1', 'sq-2', 'sq-3', 'm-1', 'sq-4', 'm-2', 'm-3'])
  })

  it('stops on maxPages cap, repeated cursor cycle, and shouldContinue cancellation', async () => {
    const cycling = vi.fn(async () => ({
      items: [makeSession('sq-1', 'side-question')],
      continue: 'same-cursor',
    }))
    const cycleRes = await listSessionsWithTargetCount({ sessions: cycling }, 'helper', {
      targetPrimaryCount: 10,
      pageSize: 1,
    })
    expect(cycling).toHaveBeenCalledTimes(2)
    expect(cycleRes.hasMore).toBe(false)

    let pageNum = 0
    const infinite = vi.fn(async () => ({
      items: [makeSession(`sq-${++pageNum}`, 'side-question')],
      continue: `next-${pageNum}`,
    }))
    const capped = await listSessionsWithTargetCount({ sessions: infinite }, 'helper', {
      targetPrimaryCount: 10,
      pageSize: 1,
      maxPages: 3,
    })
    expect(infinite).toHaveBeenCalledTimes(3)
    expect(capped.hasMore).toBe(true)

    let active = true
    const cancellable = vi.fn(async () => {
      active = false
      return { items: [makeSession('sq-x', 'side-question')], continue: 'c-2' }
    })
    const cancelled = await listSessionsWithTargetCount({ sessions: cancellable }, 'helper', {
      targetPrimaryCount: 10,
      pageSize: 1,
      shouldContinue: () => active,
    })
    expect(cancellable).toHaveBeenCalledTimes(1)
    expect(cancelled.items.map(s => s.id)).toEqual(['sq-x'])
  })

  it('always fetches the first page even when shouldContinue is false at call time', async () => {
    // AgentChat starts its first load during setup, before it is mounted, when
    // its authority guard still reports "not current". The first page must
    // still be requested, or the chat list stays empty until a turn ends.
    const sessions = vi.fn(async () => ({ items: [makeSession('t-1')], continue: 'next' }))
    const res = await listSessionsWithTargetCount({ sessions }, 'helper', {
      targetPrimaryCount: 10,
      pageSize: 1,
      shouldContinue: () => false,
    })
    expect(sessions).toHaveBeenCalledTimes(1)
    expect(res.items.map(s => s.id)).toEqual(['t-1'])
    expect(res.hasMore).toBe(true)
  })
})
