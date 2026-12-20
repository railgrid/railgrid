import { isExpired, loadAuth, refreshToken } from '@/auth/token'
import type { StoredAuth } from '@/auth/types'
import { apiUrl, setApiOrigin } from '@/lib/apiOrigin'
import { loadConsoleConfig, type ConsoleConfig } from '@/lib/api'
import { addonRow, catalogURL, type AddonObject } from '@/lib/extensionsApi'
import {
  organizationRow,
  organizationsURL,
  selfIdentity,
  selfURL,
  workspaceRow,
  workspacesURL,
  type TenancyObject,
} from '@/lib/tenancyApi'

const SAFE_ADDON_SUBPATH_RE = /^[A-Za-z0-9_~-]+(?:\/[A-Za-z0-9._~-]+)*$/
const DEFAULT_RESOLVE_TIMEOUT_MS = 3000
const DEFAULT_CONCURRENCY = 4

export interface PublicShareAuthUrls {
  consoleUrl: string
  loginUrl: string
  signupUrl: string
}

export interface PassiveViewerIdentity {
  signedIn: boolean
  displayName?: string
  email?: string
}

export interface ResolveMemberShareResult {
  redirectPath: string | null
  viewer: PassiveViewerIdentity
}

export interface PassiveSessionDeps {
  loadAuth?: () => StoredAuth | null
  isExpired?: (auth: StoredAuth) => boolean
  refreshToken?: (auth: StoredAuth) => Promise<StoredAuth | null>
}

export interface ResolveMemberShareOptions {
  addon: string
  token: string
  suffix?: string
  signal?: AbortSignal
  timeoutMs?: number
  concurrency?: number
  fetchImpl?: typeof fetch
  getSession?: () => Promise<StoredAuth | null>
  getConsoleConfig?: () => Promise<ConsoleConfig>
}

/**
 * Validates that an add-on relative console path returned by public-share-resolve
 * stays strictly beneath /<org>/<ws>/addons/<addon>/ with no traversal, leading
 * slash, scheme, query, hash, or control characters.
 */
export function isSafeAddonSubPath(path: string): boolean {
  if (typeof path !== 'string' || !path) return false
  if (path.startsWith('/') || path.includes('://') || /[\x00-\x1f\x7f?#\\]/.test(path)) return false
  if (!SAFE_ADDON_SUBPATH_RE.test(path)) return false
  const segments = path.split('/')
  return segments.every(seg => seg.length > 0 && seg !== '.' && seg !== '..')
}

function isSafeSignupUrl(raw: string | undefined): raw is string {
  if (typeof raw !== 'string') return false
  const trimmed = raw.trim()
  if (!trimmed || /[\x00-\x1f\x7f]/.test(trimmed)) return false
  if (trimmed.startsWith('/')) return !trimmed.startsWith('//')
  try {
    const parsed = new URL(trimmed)
    return parsed.protocol === 'https:'
  } catch {
    return false
  }
}

export function buildPublicShareAuthUrls(currentFullPath: string, signupUrl?: string): PublicShareAuthUrls {
  const consoleUrl = '/'
  const loginUrl = currentFullPath.startsWith('/s/')
    ? `/login?returnTo=${encodeURIComponent(currentFullPath)}`
    : '/login'
  return {
    consoleUrl,
    loginUrl,
    signupUrl: isSafeSignupUrl(signupUrl) ? signupUrl.trim() : loginUrl,
  }
}

/**
 * Reads a cached session without dispatching SESSION_EXPIRED_EVENT or
 * redirecting away from a public share route.
 */
export async function getPassiveSession(deps: PassiveSessionDeps = {}): Promise<StoredAuth | null> {
  const read = deps.loadAuth ?? loadAuth
  const expired = deps.isExpired ?? isExpired
  const refresh = deps.refreshToken ?? refreshToken

  const stored = read()
  if (!stored?.idToken) return null
  if (!expired(stored)) return stored
  try {
    const refreshed = await refresh(stored)
    return refreshed?.idToken ? refreshed : null
  } catch {
    return null
  }
}

function combineSignals(timeoutMs: number, external?: AbortSignal): { signal: AbortSignal; dispose: () => void } {
  const controller = new AbortController()
  const onExternalAbort = () => controller.abort(external?.reason)
  if (external) {
    if (external.aborted) {
      controller.abort(external.reason)
    } else {
      external.addEventListener('abort', onExternalAbort, { once: true })
    }
  }
  const timer = setTimeout(() => {
    controller.abort(new DOMException('Share resolve timed out', 'TimeoutError'))
  }, timeoutMs)
  return {
    signal: controller.signal,
    dispose: () => {
      clearTimeout(timer)
      external?.removeEventListener('abort', onExternalAbort)
    },
  }
}

async function runWithConcurrency<T>(
  items: readonly T[],
  limit: number,
  signal: AbortSignal,
  worker: (item: T) => Promise<void>,
): Promise<void> {
  if (items.length === 0) return
  let next = 0
  const count = Math.max(1, Math.min(limit, items.length))
  const tasks = Array.from({ length: count }, async () => {
    while (!signal.aborted) {
      const idx = next++
      if (idx >= items.length) return
      await worker(items[idx])
    }
  })
  await Promise.all(tasks)
}

/**
 * For a signed-in visitor opening /s/<addon>/<token>, probes only the caller's
 * own bound workspaces via the RLS-scoped public-share-resolve endpoint.
 * Anonymous visitors trigger zero network calls.
 */
export async function resolveMemberShareTarget(options: ResolveMemberShareOptions): Promise<ResolveMemberShareResult> {
  const addon = options.addon.trim()
  const token = options.token.trim()
  if (!addon || !token) {
    return { redirectPath: null, viewer: { signedIn: false } }
  }

  const session = await (options.getSession ?? (() => getPassiveSession()))()
  if (!session?.idToken) {
    return { redirectPath: null, viewer: { signedIn: false } }
  }

  const cfg = await (options.getConsoleConfig ?? loadConsoleConfig)()
  if (cfg.apiUrl !== undefined) {
    setApiOrigin(cfg.apiUrl)
  }

  const doFetch = options.fetchImpl ?? fetch
  const headers: Record<string, string> = {
    Authorization: `Bearer ${session.idToken}`,
    Accept: 'application/json',
  }
  const { signal, dispose } = combineSignals(options.timeoutMs ?? DEFAULT_RESOLVE_TIMEOUT_MS, options.signal)
  const localAbort = new AbortController()
  const onParentAbort = () => localAbort.abort(signal.reason)
  signal.addEventListener('abort', onParentAbort, { once: true })
  const probeSignal = localAbort.signal

  const fallbackEmail = session.email?.trim() || undefined
  let displayName: string | undefined
  let email = fallbackEmail

  const jsonGet = async (path: string): Promise<Response | null> => {
    try {
      return await doFetch(apiUrl(path), { method: 'GET', headers, signal: probeSignal })
    } catch {
      return null
    }
  }

  try {
    const [selfResp, orgsResp] = await Promise.all([
      jsonGet(selfURL()),
      jsonGet(organizationsURL()),
    ])

    if (selfResp?.ok) {
      try {
        const me = selfIdentity((await selfResp.json()) as TenancyObject)
        if (me.displayName?.trim()) displayName = me.displayName.trim()
        if (me.email?.trim()) email = me.email.trim()
      } catch {
        // Optional display identity only.
      }
    }

    if (!orgsResp) {
      return { redirectPath: null, viewer: { signedIn: true, displayName, email } }
    }
    if (orgsResp.status === 401 || orgsResp.status === 403) {
      return { redirectPath: null, viewer: { signedIn: false } }
    }
    if (!orgsResp.ok) {
      return { redirectPath: null, viewer: { signedIn: true, displayName, email } }
    }

    let orgs: ReturnType<typeof organizationRow>[] = []
    try {
      const list = (await orgsResp.json()) as { items?: TenancyObject[] }
      orgs = (list.items ?? []).map(organizationRow).filter(o => Boolean(o.uuid))
    } catch {
      return { redirectPath: null, viewer: { signedIn: true, displayName, email } }
    }

    const candidates: Array<{ orgUUID: string; workspaceUUID: string; clusterName: string }> = []
    const concurrency = options.concurrency ?? DEFAULT_CONCURRENCY

    await runWithConcurrency(orgs, concurrency, probeSignal, async (org) => {
      const wsResp = await jsonGet(workspacesURL(org.uuid))
      if (!wsResp?.ok) return
      try {
        const list = (await wsResp.json()) as { items?: TenancyObject[] }
        for (const item of list.items ?? []) {
          const row = workspaceRow(item, org.uuid)
          if (row.uuid && row.clusterName) {
            candidates.push({ orgUUID: org.uuid, workspaceUUID: row.uuid, clusterName: row.clusterName })
          }
        }
      } catch {
        // Skip unreadable org workspace list.
      }
    })

    const suffix = options.suffix ?? ''
    let redirectPath: string | null = null

    await runWithConcurrency(candidates, concurrency, probeSignal, async (ws) => {
      if (redirectPath || probeSignal.aborted) return
      const catResp = await jsonGet(catalogURL(ws.orgUUID, ws.workspaceUUID))
      if (!catResp?.ok || probeSignal.aborted) return
      let match: { group: string; version: string } | null = null
      try {
        const list = (await catResp.json()) as { items?: AddonObject[] }
        for (const item of list.items ?? []) {
          const row = addonRow(item)
          if (row.name === addon && row.bound && row.api.group && row.api.version) {
            match = row.api
            break
          }
        }
      } catch {
        return
      }
      if (!match || probeSignal.aborted) return

      const resolvePath = `/clusters/${encodeURIComponent(ws.clusterName)}/apis/${encodeURIComponent(match.group)}/${encodeURIComponent(match.version)}/public-share-resolve`
      let res: Response
      try {
        res = await doFetch(apiUrl(resolvePath), {
          method: 'POST',
          headers: { ...headers, 'Content-Type': 'application/json' },
          body: JSON.stringify({ input: { token } }),
          signal: probeSignal,
        })
      } catch {
        return
      }
      if (!res.ok || probeSignal.aborted) return
      try {
        const body = (await res.json()) as { result?: { path?: string }; path?: string }
        const subPath = body?.result?.path ?? body?.path ?? ''
        if (!isSafeAddonSubPath(subPath)) return
        if (!redirectPath) {
          redirectPath = `/${encodeURIComponent(ws.orgUUID)}/${encodeURIComponent(ws.workspaceUUID)}/addons/${encodeURIComponent(addon)}/${subPath}${suffix}`
          localAbort.abort()
        }
      } catch {
        // Ignore malformed resolve response.
      }
    })

    return {
      redirectPath,
      viewer: { signedIn: true, displayName, email },
    }
  } finally {
    signal.removeEventListener('abort', onParentAbort)
    dispose()
  }
}
