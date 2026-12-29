// Read-only workspace directory helper and Vue composable for add-on
// micro-frontends. Uses only relative imports so hack/compose-addon-portal.sh
// bundles it cleanly into standalone add-on scaffolds.

import { computed, getCurrentScope, onScopeDispose, ref, watch, type ComputedRef, type Ref } from 'vue'
import { workspaceDirectoryPath } from '../addons/addonFetch.ts'
import type { DockMember } from '../addons/dockContext.ts'

export const DEFAULT_DIRECTORY_TTL_MS = 30_000

export interface WorkspaceDirectoryMember {
  userId: string
  email?: string
  displayName?: string
  role: string
  rbacIdentity?: string
}

export interface WorkspaceDirectoryResponse {
  workspace?: string
  organization?: string
  cluster?: string
  members: WorkspaceDirectoryMember[]
}

export interface WorkspaceDirectoryResult {
  members: WorkspaceDirectoryMember[]
  available: boolean
}

export type WorkspaceDirectoryFetch = (input: string, init?: RequestInit) => Promise<Response>

export interface WorkspaceDirectoryContext {
  cluster?: string
  publicShare?: unknown
  fetch?: WorkspaceDirectoryFetch
  members?: () => Promise<DockMember[]>
}

export interface FetchWorkspaceDirectoryOptions {
  signal?: AbortSignal
  ttlMs?: number
  forceRefresh?: boolean
}

interface CacheEntry {
  members: WorkspaceDirectoryMember[]
  available: boolean
  at: number
  generation: number
}

interface TransportBucket {
  cache: Map<string, CacheEntry>
  inflight: Map<string, Promise<WorkspaceDirectoryResult>>
}

const transportBuckets = new WeakMap<object, TransportBucket>()
let clearEpoch = 0
let globalClearEpoch = 0
const clusterClearEpoch = new Map<string, number>()

function currentGeneration(cluster: string): number {
  return Math.max(globalClearEpoch, clusterClearEpoch.get(cluster) ?? 0)
}

function getTransportBucket(transport: object): TransportBucket {
  let bucket = transportBuckets.get(transport)
  if (!bucket) {
    bucket = { cache: new Map(), inflight: new Map() }
    transportBuckets.set(transport, bucket)
  }
  return bucket
}

/** Clears cached workspace directory entries (all clusters when omitted). */
export function clearWorkspaceDirectoryCache(cluster?: string): void {
  if (cluster) {
    const key = cluster.trim()
    if (key) {
      clusterClearEpoch.set(key, ++clearEpoch)
    }
    return
  }
  globalClearEpoch = ++clearEpoch
  clusterClearEpoch.clear()
}

// Cross-bundle-safe check: micro-frontends and the Console host are separate
// Vite bundles, so `instanceof AddonFetchDeniedError` fails across bundles.
function isAddonFetchDenied(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false
  const record = err as { code?: unknown; name?: unknown }
  return record.code === 'ADDON_FETCH_DENIED' || record.name === 'AddonFetchDeniedError'
}

function abortError(signal: AbortSignal): Error {
  const reason = signal.reason
  if (reason instanceof Error) return reason
  return new DOMException('The operation was aborted', 'AbortError')
}

function raceWithSignal<T>(promise: Promise<T>, signal?: AbortSignal): Promise<T> {
  if (!signal) return promise
  if (signal.aborted) return Promise.reject(abortError(signal))
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => reject(abortError(signal))
    signal.addEventListener('abort', onAbort, { once: true })
    promise.then(
      value => {
        signal.removeEventListener('abort', onAbort)
        resolve(value)
      },
      err => {
        signal.removeEventListener('abort', onAbort)
        reject(err)
      },
    )
  })
}

function normalizeDirectoryMember(raw: unknown): WorkspaceDirectoryMember | null {
  if (!raw || typeof raw !== 'object') return null
  const entry = raw as Record<string, unknown>
  const userId = typeof entry.userId === 'string' ? entry.userId.trim() : ''
  if (!userId) return null
  const email = typeof entry.email === 'string' ? entry.email.trim() : ''
  const displayName = typeof entry.displayName === 'string' ? entry.displayName.trim() : ''
  const rbacIdentity = typeof entry.rbacIdentity === 'string' ? entry.rbacIdentity.trim() : ''
  const role = typeof entry.role === 'string' && entry.role.trim() ? entry.role.trim() : 'member'
  return {
    userId,
    role,
    ...(email ? { email } : {}),
    ...(displayName ? { displayName } : {}),
    ...(rbacIdentity ? { rbacIdentity } : {}),
  }
}

function normalizeDockMember(raw: unknown): WorkspaceDirectoryMember | null {
  if (!raw || typeof raw !== 'object') return null
  const entry = raw as Record<string, unknown>
  const userId = typeof entry.user === 'string' ? entry.user.trim() : ''
  if (!userId) return null
  const email = typeof entry.email === 'string' ? entry.email.trim() : ''
  const displayName = typeof entry.displayName === 'string' ? entry.displayName.trim() : ''
  const rbacIdentity = typeof entry.rbacIdentity === 'string' ? entry.rbacIdentity.trim() : ''
  return {
    userId,
    role: 'member',
    ...(email ? { email } : {}),
    ...(displayName ? { displayName } : {}),
    ...(rbacIdentity ? { rbacIdentity } : {}),
  }
}

function cloneMembers(members: readonly WorkspaceDirectoryMember[]): WorkspaceDirectoryMember[] {
  return members.map(member => ({ ...member }))
}

interface LoadedDirectoryResult extends WorkspaceDirectoryResult {
  cacheable: boolean
}

async function fallbackToLegacyMembers(ctx: WorkspaceDirectoryContext): Promise<LoadedDirectoryResult> {
  if (typeof ctx.members !== 'function') {
    return { members: [], available: false, cacheable: true }
  }
  try {
    const raw = await ctx.members()
    const members = Array.isArray(raw)
      ? raw.map(normalizeDockMember).filter((m): m is WorkspaceDirectoryMember => m !== null)
      : []
    return { members, available: true, cacheable: true }
  } catch {
    // Transient legacy members() errors must not be negatively cached for TTL.
    return { members: [], available: false, cacheable: false }
  }
}

async function loadDirectory(ctx: WorkspaceDirectoryContext, cluster: string): Promise<LoadedDirectoryResult> {
  if (typeof ctx.fetch === 'function') {
    try {
      const response = await ctx.fetch(workspaceDirectoryPath(cluster))
      if (response.ok) {
        const body = await response.json() as Partial<WorkspaceDirectoryResponse>
        const members = Array.isArray(body?.members)
          ? body.members.map(normalizeDirectoryMember).filter((m): m is WorkspaceDirectoryMember => m !== null)
          : []
        return { members, available: true, cacheable: true }
      }
      if (response.status === 404 || response.status === 405) {
        return fallbackToLegacyMembers(ctx)
      }
      throw new Error(`Could not load workspace directory (HTTP ${response.status})`)
    } catch (err) {
      if (isAddonFetchDenied(err)) {
        return fallbackToLegacyMembers(ctx)
      }
      throw err
    }
  }
  return fallbackToLegacyMembers(ctx)
}

/**
 * Fetches the effective read-only member directory for `ctx.cluster`.
 *
 * - Immediately returns `{ members: [], available: false }` when `ctx.cluster`
 *   is empty, `ctx.publicShare` is set, or no transport (`ctx.fetch` /
 *   `ctx.members`) is bound yet (zero network calls, not cached).
 * - Deduplicates concurrent in-flight requests and caches results per
 *   `(transport, cluster)` for `ttlMs` (default 30s) so session/context swaps
 *   never leak a prior user's cached directory.
 * - On older Console hosts where `/directory` is denied (`ADDON_FETCH_DENIED`)
 *   or returns `404`/`405`, degrades gracefully to `ctx.members()` if present
 *   or `{ members: [], available: false }` without throwing. Transient
 *   `ctx.members()` failures are not negatively cached.
 */
export async function fetchWorkspaceDirectory(
  ctx: WorkspaceDirectoryContext | null | undefined,
  options: FetchWorkspaceDirectoryOptions = {},
): Promise<WorkspaceDirectoryResult> {
  if (!ctx || !ctx.cluster || ctx.publicShare) {
    return { members: [], available: false }
  }
  if (options.signal?.aborted) {
    throw abortError(options.signal)
  }
  const cluster = ctx.cluster.trim()
  if (!cluster) {
    return { members: [], available: false }
  }
  const transport = typeof ctx.fetch === 'function'
    ? ctx.fetch
    : (typeof ctx.members === 'function' ? ctx.members : null)
  if (!transport) {
    return { members: [], available: false }
  }

  const bucket = getTransportBucket(transport)
  const generation = currentGeneration(cluster)
  const ttlMs = options.ttlMs ?? DEFAULT_DIRECTORY_TTL_MS
  if (!options.forceRefresh && ttlMs > 0) {
    const cached = bucket.cache.get(cluster)
    if (cached && cached.generation === generation && Date.now() - cached.at < ttlMs) {
      return { members: cloneMembers(cached.members), available: cached.available }
    }
  }
  if (!options.forceRefresh) {
    const pending = bucket.inflight.get(cluster)
    if (pending) {
      const result = await raceWithSignal(pending, options.signal)
      return { members: cloneMembers(result.members), available: result.available }
    }
  }

  const tracked = loadDirectory(ctx, cluster).then(
    resolved => {
      if (bucket.inflight.get(cluster) === tracked) {
        bucket.inflight.delete(cluster)
      }
      if (ttlMs > 0 && resolved.cacheable && currentGeneration(cluster) === generation) {
        bucket.cache.set(cluster, {
          members: cloneMembers(resolved.members),
          available: resolved.available,
          at: Date.now(),
          generation,
        })
      }
      return { members: resolved.members, available: resolved.available }
    },
    err => {
      if (bucket.inflight.get(cluster) === tracked) {
        bucket.inflight.delete(cluster)
      }
      throw err
    },
  )
  bucket.inflight.set(cluster, tracked)
  const result = await raceWithSignal(tracked, options.signal)
  return { members: cloneMembers(result.members), available: result.available }
}

/** Matches an actor identifier against userId, rbacIdentity, email, or `railgrid:<email>`. */
export function resolveWorkspaceMember(
  members: readonly WorkspaceDirectoryMember[],
  actorId: string | null | undefined,
): WorkspaceDirectoryMember | undefined {
  const raw = (actorId ?? '').trim()
  if (!raw || !members.length) return undefined
  const lower = raw.toLowerCase()
  const emailAlias = lower.startsWith('railgrid:') && !lower.startsWith('railgrid:static:')
    ? lower.slice('railgrid:'.length)
    : ''
  for (const member of members) {
    if (member.userId === raw) return member
  }
  for (const member of members) {
    if (member.rbacIdentity && member.rbacIdentity.toLowerCase() === lower) return member
  }
  for (const member of members) {
    const memberEmail = member.email?.toLowerCase() ?? ''
    if (!memberEmail) continue
    if (memberEmail === lower || (emailAlias && memberEmail === emailAlias)) return member
  }
  return undefined
}

/** Returns the best human-readable label for a directory member. */
export function displayNameForMember(member: WorkspaceDirectoryMember): string {
  return member.displayName?.trim() || member.email?.trim() || member.userId
}

/** Strips the `railgrid:` prefix for non-static actors when no directory entry matches. */
export function formatActorFallback(actorId: string | null | undefined): string {
  const raw = (actorId ?? '').trim()
  if (!raw) return ''
  if (raw.startsWith('railgrid:') && !raw.startsWith('railgrid:static:')) {
    return raw.slice('railgrid:'.length)
  }
  return raw
}

export interface UseWorkspaceDirectoryReturn {
  members: Ref<WorkspaceDirectoryMember[]>
  loading: Ref<boolean>
  loaded: Ref<boolean>
  available: Ref<boolean>
  error: Ref<string | null>
  byUserID: ComputedRef<Map<string, WorkspaceDirectoryMember>>
  byEmail: ComputedRef<Map<string, WorkspaceDirectoryMember>>
  byRBACIdentity: ComputedRef<Map<string, WorkspaceDirectoryMember>>
  lookupMember: (actorId: string | null | undefined) => WorkspaceDirectoryMember | undefined
  lookupDisplayName: (actorId: string | null | undefined) => string | undefined
  isFormerMember: (actorId: string | null | undefined) => boolean
  displayNameFor: (actorId: string | null | undefined, fallback?: string) => string
  refresh: () => Promise<void>
}

/**
 * Vue composable exposing a reactive, cluster-scoped workspace directory with
 * lookup indexes and `displayNameFor` resolution. Automatically resets and
 * re-fetches whenever the workspace cluster changes (and stays idle in
 * `publicShare` mode).
 */
export function useWorkspaceDirectory(
  getContext: () => WorkspaceDirectoryContext | null | undefined,
  options: { ttlMs?: number } = {},
): UseWorkspaceDirectoryReturn {
  const members = ref<WorkspaceDirectoryMember[]>([])
  const loading = ref(false)
  const loaded = ref(false)
  const available = ref(false)
  const error = ref<string | null>(null)

  let generation = 0
  let controller: AbortController | null = null

  const byUserID = computed(() => {
    const map = new Map<string, WorkspaceDirectoryMember>()
    for (const member of members.value) {
      map.set(member.userId, member)
    }
    return map
  })

  const byEmail = computed(() => {
    const map = new Map<string, WorkspaceDirectoryMember>()
    for (const member of members.value) {
      if (member.email) map.set(member.email.toLowerCase(), member)
    }
    return map
  })

  const byRBACIdentity = computed(() => {
    const map = new Map<string, WorkspaceDirectoryMember>()
    for (const member of members.value) {
      if (member.rbacIdentity) map.set(member.rbacIdentity.toLowerCase(), member)
    }
    return map
  })

  function lookupMember(actorId: string | null | undefined): WorkspaceDirectoryMember | undefined {
    return resolveWorkspaceMember(members.value, actorId)
  }

  function lookupDisplayName(actorId: string | null | undefined): string | undefined {
    const matched = resolveWorkspaceMember(members.value, actorId)
    return matched ? displayNameForMember(matched) : undefined
  }

  function isFormerMember(actorId: string | null | undefined): boolean {
    if (!loaded.value || !available.value || members.value.length === 0) return false
    const raw = (actorId ?? '').trim()
    if (!raw || raw.toLowerCase().startsWith('system:')) return false
    return resolveWorkspaceMember(members.value, raw) === undefined
  }

  function displayNameFor(actorId: string | null | undefined, fallback?: string): string {
    const matched = resolveWorkspaceMember(members.value, actorId)
    if (matched) return displayNameForMember(matched)
    const cleanFallback = fallback?.trim() ?? ''
    if (cleanFallback) return cleanFallback
    return formatActorFallback(actorId)
  }

  function reset(): void {
    members.value = []
    available.value = false
    error.value = null
    loading.value = false
    loaded.value = false
  }

  async function runFetch(forceRefresh: boolean): Promise<void> {
    const ctx = getContext()
    const key = !ctx || ctx.publicShare ? '' : (ctx.cluster?.trim() ?? '')
    const hasTransport = Boolean(ctx && (typeof ctx.fetch === 'function' || typeof ctx.members === 'function'))
    controller?.abort()
    controller = null
    const token = ++generation
    if (!key || !hasTransport) {
      reset()
      return
    }
    const localController = new AbortController()
    controller = localController
    loading.value = true
    error.value = null
    try {
      const result = await fetchWorkspaceDirectory(ctx, {
        signal: localController.signal,
        ttlMs: options.ttlMs,
        forceRefresh,
      })
      if (token !== generation) return
      members.value = result.members
      available.value = result.available
      loaded.value = true
    } catch (err) {
      if (token !== generation || localController.signal.aborted) return
      error.value = err instanceof Error ? err.message : 'Failed to load workspace directory'
      loaded.value = true
    } finally {
      if (token === generation) {
        loading.value = false
      }
    }
  }

  watch(
    () => {
      const ctx = getContext()
      const key = !ctx || ctx.publicShare ? '' : (ctx.cluster?.trim() ?? '')
      const fetchFn = typeof ctx?.fetch === 'function' ? ctx.fetch : null
      const membersFn = typeof ctx?.members === 'function' ? ctx.members : null
      return [key, fetchFn, membersFn] as const
    },
    () => {
      void runFetch(false)
    },
    { immediate: true },
  )

  if (getCurrentScope()) {
    onScopeDispose(() => {
      generation += 1
      controller?.abort()
      controller = null
    })
  }

  return {
    members,
    loading,
    loaded,
    available,
    error,
    byUserID,
    byEmail,
    byRBACIdentity,
    lookupMember,
    lookupDisplayName,
    isFormerMember,
    displayNameFor,
    refresh: () => runFetch(true),
  }
}
