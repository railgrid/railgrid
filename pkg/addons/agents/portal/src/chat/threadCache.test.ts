import { beforeEach, describe, expect, it, vi } from 'vitest'
import { emptyChatState } from './reducer'
import {
  clearAllThreadCachesForTest,
  clearClusterThreadCache,
  getCachedSkillCatalog,
  getCachedThread,
  getInFlightPrefetchCountForTest,
  getThreadCacheSizeForTest,
  invalidateCachedThread,
  loadOrDedupeSkillCatalog,
  MAX_CACHED_THREADS,
  MAX_CONCURRENT_PREFETCHES,
  PREFETCH_TTL_MS,
  prefetchThreadSnapshot,
  putCachedSkillCatalog,
  putCachedThread,
  SKILL_CATALOG_TTL_MS,
  syncThreadCacheUser,
  takeOrJoinPrefetch,
  THREAD_SNAPSHOT_LIMIT,
} from './threadCache'
import type { AgentSkillCatalog, SessionSnapshot } from '../types'

function makeEntry(sessionID: string) {
  return {
    state: emptyChatState(sessionID),
    hasEarlierMessages: false,
    runIDs: new Map<string, string>(),
    boundProjects: [],
    cachedAt: Date.now(),
  }
}

function makeSnapshot(sessionID: string, seq = 5): SessionSnapshot {
  return {
    session: {
      id: sessionID,
      createdBy: 'u1',
      visibility: 'private',
      eventSeq: seq,
      itemSeq: 1,
      createdAt: '2026-01-01T00:00:00Z',
      updatedAt: '2026-01-01T00:00:00Z',
    },
    turns: [],
    items: [
      {
        id: `item-${sessionID}`,
        sessionID,
        turnID: 't1',
        seq: 1,
        type: 'user_message',
        status: 'completed',
        content: 'hello',
        createdAt: '2026-01-01T00:00:00Z',
        updatedAt: '2026-01-01T00:00:00Z',
      },
    ],
    requests: [],
    eventSeq: seq,
  }
}

function makeCatalog(digest: string): AgentSkillCatalog {
  return {
    skills: [],
    catalogDigest: digest,
    warnings: [],
    inputCapabilities: { attachments: true, skills: true, resources: false },
  }
}

describe('threadCache', () => {
  beforeEach(() => {
    clearAllThreadCachesForTest()
  })

  it('evicts the least recently used entry past MAX_CACHED_THREADS and promotes on read', () => {
    for (let i = 0; i < MAX_CACHED_THREADS; i++) {
      putCachedThread('c1', 'agent-a', `s-${i}`, makeEntry(`s-${i}`))
    }
    expect(getThreadCacheSizeForTest()).toBe(MAX_CACHED_THREADS)

    // Promote s-0 to most recently used; s-1 becomes the oldest.
    expect(getCachedThread('c1', 'agent-a', 's-0')?.state.sessionID).toBe('s-0')

    putCachedThread('c1', 'agent-a', 's-new', makeEntry('s-new'))
    expect(getThreadCacheSizeForTest()).toBe(MAX_CACHED_THREADS)
    expect(getCachedThread('c1', 'agent-a', 's-0')).toBeDefined()
    expect(getCachedThread('c1', 'agent-a', 's-1')).toBeUndefined()
    expect(getCachedThread('c1', 'agent-a', 's-new')).toBeDefined()
  })

  it('isolates and clears entries by cluster and session', () => {
    putCachedThread('c1', 'agent-a', 's1', makeEntry('s1'))
    putCachedThread('c2', 'agent-a', 's1', makeEntry('s1'))
    putCachedSkillCatalog('c1', 'agent-a', 'k1', makeCatalog('d1'))
    putCachedSkillCatalog('c2', 'agent-a', 'k1', makeCatalog('d2'))

    invalidateCachedThread('c1', 'agent-a', 's1')
    expect(getCachedThread('c1', 'agent-a', 's1')).toBeUndefined()
    expect(getCachedThread('c2', 'agent-a', 's1')).toBeDefined()

    putCachedThread('c1', 'agent-a', 's2', makeEntry('s2'))
    clearClusterThreadCache('c1')
    expect(getCachedThread('c1', 'agent-a', 's2')).toBeUndefined()
    expect(getCachedSkillCatalog('c1', 'agent-a', 'k1')).toBeUndefined()
    expect(getCachedThread('c2', 'agent-a', 's1')).toBeDefined()
    expect(getCachedSkillCatalog('c2', 'agent-a', 'k1')?.catalogDigest).toBe('d2')
  })

  it('deduplicates prefetches, enforces concurrency cap, and caches unjoined snapshots', async () => {
    const resolvers = new Map<string, (snap: SessionSnapshot) => void>()
    const snapshot = vi.fn((_agent: string, opts: { sessionID: string }) =>
      new Promise<SessionSnapshot>(resolve => {
        resolvers.set(opts.sessionID, resolve)
      }),
    )
    const api = { cluster: 'c1', snapshot }

    prefetchThreadSnapshot(api, 'agent-a', 's1', 1000)
    prefetchThreadSnapshot(api, 'agent-a', 's1', 1000) // deduped
    prefetchThreadSnapshot(api, 'agent-a', 's2', 1000)
    prefetchThreadSnapshot(api, 'agent-a', 's3', 1000) // capped at MAX_CONCURRENT_PREFETCHES

    expect(MAX_CONCURRENT_PREFETCHES).toBe(2)
    expect(snapshot).toHaveBeenCalledTimes(2)
    expect(getInFlightPrefetchCountForTest()).toBe(2)

    resolvers.get('s1')!(makeSnapshot('s1', 12))
    await Promise.resolve()
    await Promise.resolve()

    const cached = getCachedThread('c1', 'agent-a', 's1')
    expect(cached?.state.lastSeq).toBe(12)
    expect(cached?.state.items.has('item-s1')).toBe(true)
    expect(cached?.prefetchedSnapshot?.eventSeq).toBe(12)
    expect(getInFlightPrefetchCountForTest()).toBe(1)

    // Joined prefetch hands back the exact in-flight promise and propagates caller abort.
    const callerController = new AbortController()
    const joined = takeOrJoinPrefetch('c1', 'agent-a', 's2', callerController.signal)
    expect(joined).not.toBeNull()
    expect(takeOrJoinPrefetch('c1', 'agent-a', 's2')).toBeNull()
    resolvers.get('s2')!(makeSnapshot('s2', 8))
    const resolved = await joined
    expect(resolved?.eventSeq).toBe(8)
    expect(getCachedThread('c1', 'agent-a', 's2')).toBeUndefined()
  })

  it('aborts a joined prefetch when the caller signal aborts', async () => {
    let capturedSignal: AbortSignal | undefined
    const snapshot = vi.fn((_agent: string, _opts: { sessionID: string }, signal?: AbortSignal) => {
      capturedSignal = signal
      return new Promise<SessionSnapshot>(() => {})
    })
    const api = { cluster: 'c1', snapshot }
    prefetchThreadSnapshot(api, 'agent-a', 's-abort', 1000)

    const callerController = new AbortController()
    const joined = takeOrJoinPrefetch('c1', 'agent-a', 's-abort', callerController.signal)
    expect(joined).not.toBeNull()
    expect(capturedSignal?.aborted).toBe(false)
    callerController.abort()
    expect(capturedSignal?.aborted).toBe(true)
  })

  it('clears caches and aborts prefetches on user switch or sign-out', () => {
    let capturedSignal: AbortSignal | undefined
    const api = {
      cluster: 'c1',
      snapshot: vi.fn((_agent: string, _opts: { sessionID: string }, signal?: AbortSignal) => {
        capturedSignal = signal
        return new Promise<SessionSnapshot>(() => {})
      }),
    }
    syncThreadCacheUser('user-a')
    putCachedThread('c1', 'agent-a', 's1', makeEntry('s1'))
    putCachedSkillCatalog('c1', 'agent-a', 'k1', makeCatalog('d1'))
    prefetchThreadSnapshot(api, 'agent-a', 's2', 1000)

    // Same user is a no-op.
    syncThreadCacheUser('user-a')
    expect(getCachedThread('c1', 'agent-a', 's1')).toBeDefined()
    expect(capturedSignal?.aborted).toBe(false)

    // Switching users clears all cached entries and aborts pending prefetches.
    syncThreadCacheUser('user-b')
    expect(getCachedThread('c1', 'agent-a', 's1')).toBeUndefined()
    expect(getCachedSkillCatalog('c1', 'agent-a', 'k1')).toBeUndefined()
    expect(capturedSignal?.aborted).toBe(true)

    // Sign-out also clears cached entries.
    putCachedThread('c1', 'agent-a', 's3', makeEntry('s3'))
    syncThreadCacheUser('')
    expect(getCachedThread('c1', 'agent-a', 's3')).toBeUndefined()
  })

  it('aborts unclaimed prefetch on invalidate and swallows speculative errors', async () => {
    let capturedSignal: AbortSignal | undefined
    let rejectFn: ((err: Error) => void) | undefined
    const snapshot = vi.fn((_agent: string, _opts: { sessionID: string }, signal?: AbortSignal) => {
      capturedSignal = signal
      return new Promise<SessionSnapshot>((_resolve, reject) => {
        rejectFn = reject
      })
    })
    const api = { cluster: 'c1', snapshot }

    prefetchThreadSnapshot(api, 'agent-a', 's1', 1000)
    invalidateCachedThread('c1', 'agent-a', 's1')
    expect(capturedSignal?.aborted).toBe(true)
    rejectFn?.(new Error('network error'))
    await Promise.resolve()
    await Promise.resolve()
    expect(getInFlightPrefetchCountForTest()).toBe(0)
  })

  it('caches skill catalogs per skillsKey with TTL expiry', () => {
    putCachedSkillCatalog('c1', 'agent-a', 'deploy', makeCatalog('d1'), 1000)
    expect(getCachedSkillCatalog('c1', 'agent-a', 'deploy', 2000)?.catalogDigest).toBe('d1')
    expect(getCachedSkillCatalog('c1', 'agent-a', 'other', 2000)).toBeUndefined()
    expect(getCachedSkillCatalog('c1', 'agent-a', 'deploy', 1000 + SKILL_CATALOG_TTL_MS + 1)).toBeUndefined()
  })

  it('deduplicates concurrent skillCatalog loads, retries after rejection, and ignores stale post-clear resolves', async () => {
    let resolveFirst!: (c: AgentSkillCatalog) => void
    let rejectFirst!: (err: Error) => void
    const load = vi.fn()
      .mockImplementationOnce(() => new Promise<AgentSkillCatalog>(resolve => { resolveFirst = resolve }))
      .mockImplementationOnce(() => new Promise<AgentSkillCatalog>((_resolve, reject) => { rejectFirst = reject }))
      .mockImplementationOnce(async () => makeCatalog('d-retry'))

    // Concurrent calls share one request and populate cache once settled.
    const p1 = loadOrDedupeSkillCatalog('c1', 'agent-a', 'deploy', load)
    const p2 = loadOrDedupeSkillCatalog('c1', 'agent-a', 'deploy', load)
    expect(load).toHaveBeenCalledTimes(1)
    expect(p1).toBe(p2)
    resolveFirst(makeCatalog('d1'))
    const [r1, r2] = await Promise.all([p1, p2])
    expect(r1.catalogDigest).toBe('d1')
    expect(r2.catalogDigest).toBe('d1')
    expect(getCachedSkillCatalog('c1', 'agent-a', 'deploy')?.catalogDigest).toBe('d1')

    // Rejection clears in-flight entry so subsequent calls retry cleanly.
    const failing = loadOrDedupeSkillCatalog('c1', 'agent-b', 'ops', load)
    rejectFirst(new Error('transient failure'))
    await expect(failing).rejects.toThrow('transient failure')
    const retried = await loadOrDedupeSkillCatalog('c1', 'agent-b', 'ops', load)
    expect(retried.catalogDigest).toBe('d-retry')
    expect(load).toHaveBeenCalledTimes(3)

    // Clearing cache on user switch prevents an in-flight resolve from repopulating.
    let resolveStale!: (c: AgentSkillCatalog) => void
    const staleLoad = vi.fn(() => new Promise<AgentSkillCatalog>(resolve => { resolveStale = resolve }))
    syncThreadCacheUser('user-a')
    const stalePromise = loadOrDedupeSkillCatalog('c1', 'agent-c', 'k', staleLoad)
    syncThreadCacheUser('user-b')
    resolveStale(makeCatalog('d-stale'))
    await stalePromise
    expect(getCachedSkillCatalog('c1', 'agent-c', 'k')).toBeUndefined()
  })

  it('expires stale prefetched snapshots after PREFETCH_TTL_MS without expiring hydrated threads', async () => {
    const baseTime = 1_000_000
    putCachedThread('c1', 'agent-a', 's-prefetched', {
      ...makeEntry('s-prefetched'),
      cachedAt: baseTime,
      prefetchedSnapshot: makeSnapshot('s-prefetched', 7),
    })
    putCachedThread('c1', 'agent-a', 's-hydrated', {
      ...makeEntry('s-hydrated'),
      cachedAt: baseTime,
    })

    expect(getCachedThread('c1', 'agent-a', 's-prefetched', baseTime + PREFETCH_TTL_MS)?.state.sessionID).toBe('s-prefetched')
    expect(getCachedThread('c1', 'agent-a', 's-prefetched', baseTime + PREFETCH_TTL_MS + 1)).toBeUndefined()
    expect(getCachedThread('c1', 'agent-a', 's-hydrated', baseTime + PREFETCH_TTL_MS + 1)?.state.sessionID).toBe('s-hydrated')

    // Expired prefetched entries are refetched on the next prefetch trigger.
    putCachedThread('c1', 'agent-a', 's-expired', {
      ...makeEntry('s-expired'),
      cachedAt: baseTime,
      prefetchedSnapshot: makeSnapshot('s-expired', 3),
    })
    const snapshot = vi.fn(async (_agent: string, _opts: { sessionID: string }) => makeSnapshot('s-expired', 9))
    prefetchThreadSnapshot({ cluster: 'c1', snapshot }, 'agent-a', 's-expired', THREAD_SNAPSHOT_LIMIT, baseTime + PREFETCH_TTL_MS + 1)
    expect(snapshot).toHaveBeenCalledTimes(1)
    await Promise.resolve()
    await Promise.resolve()
    expect(getCachedThread('c1', 'agent-a', 's-expired')?.prefetchedSnapshot?.eventSeq).toBe(9)
  })

  it('uses THREAD_SNAPSHOT_LIMIT=200 and respects server hasEarlier on prefetched snapshots', async () => {
    expect(THREAD_SNAPSHOT_LIMIT).toBe(200)
    const truncatedSnap = {
      ...makeSnapshot('s-trunc', 25),
      items: [{ id: 'i-10', sessionID: 's-trunc', seq: 10, type: 'agent_message', status: 'completed', content: 'hi', createdAt: '2026-12-30T00:00:00Z', updatedAt: '2026-12-30T00:00:00Z' }],
      hasEarlier: true,
      truncated: true,
    }
    prefetchThreadSnapshot(
      { cluster: 'c1', snapshot: vi.fn(async () => truncatedSnap) },
      'agent-a',
      's-trunc',
      THREAD_SNAPSHOT_LIMIT,
    )
    await Promise.resolve()
    await Promise.resolve()
    expect(getCachedThread('c1', 'agent-a', 's-trunc')?.hasEarlierMessages).toBe(true)

    const completeSnap = {
      ...makeSnapshot('s-full', 25),
      items: [{ id: 'i-5', sessionID: 's-full', seq: 5, type: 'agent_message', status: 'completed', content: 'hi', createdAt: '2026-12-30T00:00:00Z', updatedAt: '2026-12-30T00:00:00Z' }],
      hasEarlier: false,
      truncated: false,
    }
    prefetchThreadSnapshot(
      { cluster: 'c1', snapshot: vi.fn(async () => completeSnap) },
      'agent-a',
      's-full',
      THREAD_SNAPSHOT_LIMIT,
    )
    await Promise.resolve()
    await Promise.resolve()
    expect(getCachedThread('c1', 'agent-a', 's-full')?.hasEarlierMessages).toBe(false)
  })
})
