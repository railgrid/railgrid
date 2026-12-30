import type { ApiClient } from '../api'
import type { AgentSkillCatalog, SessionSnapshot } from '../types'
import { applySnapshot, emptyChatState, oldestItemSeq, type ChatState } from './reducer'

export const MAX_CACHED_THREADS = 25
export const MAX_CONCURRENT_PREFETCHES = 2
export const MAX_SSE_CATCHUP_EVENTS = 200
export const THREAD_SNAPSHOT_LIMIT = 200
export const PREFETCH_TTL_MS = 30 * 1000
export const MAX_SKILL_CATALOGS = 20
export const SKILL_CATALOG_TTL_MS = 5 * 60 * 1000

export interface CachedThreadEntry {
  state: ChatState
  hasEarlierMessages: boolean
  runIDs: Map<string, string>
  boundProjects: string[]
  cachedAt: number
  /** Raw snapshot captured by an unjoined speculative prefetch; consumed on first open. */
  prefetchedSnapshot?: SessionSnapshot
}

interface InFlightPrefetch {
  promise: Promise<SessionSnapshot>
  controller: AbortController
  claimed: boolean
}

interface CachedSkillCatalogEntry {
  catalog: AgentSkillCatalog
  cachedAt: number
}

const threadCache = new Map<string, CachedThreadEntry>()
const inFlightPrefetches = new Map<string, InFlightPrefetch>()
const skillCatalogCache = new Map<string, CachedSkillCatalogEntry>()
const inFlightSkillCatalogs = new Map<string, Promise<AgentSkillCatalog>>()
let activeCacheUser = ''

export function syncThreadCacheUser(userKey: string): void {
  const next = userKey.trim()
  if (activeCacheUser && next !== activeCacheUser) {
    clearAllThreadCaches()
  }
  activeCacheUser = next
}

function threadCacheKey(cluster: string, agent: string, sessionID: string): string {
  return `${cluster}\0${agent}\0${sessionID}`
}

function skillCatalogKey(cluster: string, agent: string, skillsKey: string): string {
  return `${cluster}\0${agent}\0${skillsKey}`
}

function promoteLRU<K, V>(cache: Map<K, V>, key: K, value: V): void {
  cache.delete(key)
  cache.set(key, value)
}

function evictLRU<K, V>(cache: Map<K, V>, maxEntries: number): void {
  while (cache.size > maxEntries) {
    const oldest = cache.keys().next().value
    if (oldest === undefined) break
    cache.delete(oldest)
  }
}

export function getCachedThread(
  cluster: string,
  agent: string,
  sessionID: string,
  now = Date.now(),
): CachedThreadEntry | undefined {
  if (!cluster || !agent || !sessionID) return undefined
  const key = threadCacheKey(cluster, agent, sessionID)
  const entry = threadCache.get(key)
  if (!entry) return undefined
  if (entry.prefetchedSnapshot && now - entry.cachedAt > PREFETCH_TTL_MS) {
    threadCache.delete(key)
    return undefined
  }
  promoteLRU(threadCache, key, entry)
  return entry
}

export function putCachedThread(cluster: string, agent: string, sessionID: string, entry: CachedThreadEntry): void {
  if (!cluster || !agent || !sessionID) return
  const key = threadCacheKey(cluster, agent, sessionID)
  promoteLRU(threadCache, key, entry)
  evictLRU(threadCache, MAX_CACHED_THREADS)
}

export function invalidateCachedThread(cluster: string, agent: string, sessionID: string): void {
  if (!cluster || !agent || !sessionID) return
  const key = threadCacheKey(cluster, agent, sessionID)
  threadCache.delete(key)
  const pending = inFlightPrefetches.get(key)
  if (pending && !pending.claimed) {
    pending.controller.abort()
    inFlightPrefetches.delete(key)
  }
}

export function cancelPendingPrefetchesForCluster(cluster: string): void {
  if (!cluster) return
  const prefix = `${cluster}\0`
  for (const [key, pending] of inFlightPrefetches) {
    if (!key.startsWith(prefix)) continue
    pending.controller.abort()
    inFlightPrefetches.delete(key)
  }
}

export function clearClusterThreadCache(cluster: string): void {
  if (!cluster) return
  const prefix = `${cluster}\0`
  for (const key of Array.from(threadCache.keys())) {
    if (key.startsWith(prefix)) threadCache.delete(key)
  }
  for (const key of Array.from(skillCatalogCache.keys())) {
    if (key.startsWith(prefix)) skillCatalogCache.delete(key)
  }
  for (const key of Array.from(inFlightSkillCatalogs.keys())) {
    if (key.startsWith(prefix)) inFlightSkillCatalogs.delete(key)
  }
  cancelPendingPrefetchesForCluster(cluster)
}

export function clearAllThreadCaches(): void {
  threadCache.clear()
  skillCatalogCache.clear()
  inFlightSkillCatalogs.clear()
  for (const pending of inFlightPrefetches.values()) {
    pending.controller.abort()
  }
  inFlightPrefetches.clear()
  activeCacheUser = ''
}

export function prefetchThreadSnapshot(
  api: Pick<ApiClient, 'cluster' | 'snapshot'>,
  agent: string,
  sessionID: string,
  limit = THREAD_SNAPSHOT_LIMIT,
  now = Date.now(),
): void {
  const cluster = api.cluster
  if (!cluster || !agent || !sessionID) return
  const key = threadCacheKey(cluster, agent, sessionID)
  const existing = threadCache.get(key)
  if (existing) {
    if (existing.prefetchedSnapshot && now - existing.cachedAt > PREFETCH_TTL_MS) {
      threadCache.delete(key)
    } else {
      return
    }
  }
  if (inFlightPrefetches.has(key)) return
  if (inFlightPrefetches.size >= MAX_CONCURRENT_PREFETCHES) return

  const controller = new AbortController()
  const promise = api.snapshot(agent, { sessionID, limit }, controller.signal)
  const record: InFlightPrefetch = { promise, controller, claimed: false }
  inFlightPrefetches.set(key, record)

  void promise.then(
    snapshot => {
      if (record.claimed || controller.signal.aborted) return
      const state = emptyChatState(sessionID)
      applySnapshot(state, snapshot)
      const oldest = oldestItemSeq(state)
      putCachedThread(cluster, agent, sessionID, {
        state,
        hasEarlierMessages: (typeof snapshot.hasEarlier === 'boolean' ? snapshot.hasEarlier : snapshot.items.length >= limit) && oldest > 1,
        runIDs: new Map(),
        boundProjects: [],
        cachedAt: Date.now(),
        prefetchedSnapshot: snapshot,
      })
    },
    () => {
      // Speculative prefetch failures stay silent; openSession surfaces errors if joined.
    },
  ).finally(() => {
    if (inFlightPrefetches.get(key) === record) {
      inFlightPrefetches.delete(key)
    }
  })
}

export function takeOrJoinPrefetch(
  cluster: string,
  agent: string,
  sessionID: string,
  signal?: AbortSignal,
): Promise<SessionSnapshot> | null {
  if (!cluster || !agent || !sessionID) return null
  const key = threadCacheKey(cluster, agent, sessionID)
  const record = inFlightPrefetches.get(key)
  if (!record) return null
  record.claimed = true
  inFlightPrefetches.delete(key)
  if (!signal) return record.promise
  if (signal.aborted) {
    record.controller.abort()
    return Promise.reject(signal.reason ?? new Error('aborted'))
  }
  const onAbort = () => record.controller.abort()
  signal.addEventListener('abort', onAbort, { once: true })
  return record.promise.finally(() => {
    signal.removeEventListener('abort', onAbort)
  })
}

export function getCachedSkillCatalog(
  cluster: string,
  agent: string,
  skillsKey: string,
  now = Date.now(),
): AgentSkillCatalog | undefined {
  if (!cluster || !agent) return undefined
  const key = skillCatalogKey(cluster, agent, skillsKey)
  const entry = skillCatalogCache.get(key)
  if (!entry) return undefined
  if (now - entry.cachedAt > SKILL_CATALOG_TTL_MS) {
    skillCatalogCache.delete(key)
    return undefined
  }
  promoteLRU(skillCatalogCache, key, entry)
  return entry.catalog
}

export function putCachedSkillCatalog(
  cluster: string,
  agent: string,
  skillsKey: string,
  catalog: AgentSkillCatalog,
  now = Date.now(),
): void {
  if (!cluster || !agent) return
  const key = skillCatalogKey(cluster, agent, skillsKey)
  promoteLRU(skillCatalogCache, key, { catalog, cachedAt: now })
  evictLRU(skillCatalogCache, MAX_SKILL_CATALOGS)
}

export function loadOrDedupeSkillCatalog(
  cluster: string,
  agent: string,
  skillsKey: string,
  load: () => Promise<AgentSkillCatalog>,
  now = Date.now(),
): Promise<AgentSkillCatalog> {
  const cached = getCachedSkillCatalog(cluster, agent, skillsKey, now)
  if (cached) return Promise.resolve(cached)
  if (!cluster || !agent) return load()

  const key = skillCatalogKey(cluster, agent, skillsKey)
  const existing = inFlightSkillCatalogs.get(key)
  if (existing) return existing

  const promise: Promise<AgentSkillCatalog> = load()
    .then(catalog => {
      if (inFlightSkillCatalogs.get(key) === promise) {
        putCachedSkillCatalog(cluster, agent, skillsKey, catalog)
      }
      return catalog
    })
    .finally(() => {
      if (inFlightSkillCatalogs.get(key) === promise) {
        inFlightSkillCatalogs.delete(key)
      }
    })
  inFlightSkillCatalogs.set(key, promise)
  return promise
}

export function clearAllThreadCachesForTest(): void {
  clearAllThreadCaches()
}

export function getThreadCacheSizeForTest(): number {
  return threadCache.size
}

export function getInFlightPrefetchCountForTest(): number {
  return inFlightPrefetches.size
}
