import { clearAuth, isExpired, loadAuth, refreshToken } from '@/auth/token'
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
  forceSwitch?: boolean
}

export interface ResolveMemberShareResult {
  redirectPath: string | null
  viewer: PassiveViewerIdentity
}

export interface PassiveSessionDeps {
  loadAuth?: () => StoredAuth | null
  isExpired?: (auth: StoredAuth) => boolean
  refreshToken?: (auth: StoredAuth, options?: { signal?: AbortSignal }) => Promise<StoredAuth | null>
  signal?: AbortSignal
}

export interface ResolveMemberShareOptions {
  addon: string
  token: string
  suffix?: string
  signal?: AbortSignal
  timeoutMs?: number
  concurrency?: number
  fetchImpl?: typeof fetch
  getSession?: (signal?: AbortSignal) => Promise<StoredAuth | null>
  clearDeadSession?: () => void
  getConsoleConfig?: () => Promise<ConsoleConfig>
  consoleConfig?: ConsoleConfig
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
  if (!trimmed || /[\\\x00-\x1f\x7f]/.test(trimmed)) return false
  if (trimmed.startsWith('/')) {
    if (trimmed.startsWith('//')) return false
    try {
      return new URL(trimmed, 'https://railgrid.invalid').origin === 'https://railgrid.invalid'
    } catch {
      return false
    }
  }
  try {
    const parsed = new URL(trimmed)
    return parsed.protocol === 'https:'
  } catch {
    return false
  }
}

export function buildPublicShareAuthUrls(
  currentFullPath: string,
  signupUrl?: string,
  options?: { forceSwitch?: boolean },
): PublicShareAuthUrls {
  const consoleUrl = '/'
  const switchParam = options?.forceSwitch ? '&switch=1' : ''
  const loginUrl = currentFullPath.startsWith('/s/')
    ? `/login?returnTo=${encodeURIComponent(currentFullPath)}${switchParam}`
    : (options?.forceSwitch ? '/login?switch=1' : '/login')
  const safeSignup = isSafeSignupUrl(signupUrl) ? signupUrl.trim() : ''
  return {
    consoleUrl,
    loginUrl,
    signupUrl: safeSignup && safeSignup !== loginUrl ? safeSignup : loginUrl,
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

  if (deps.signal?.aborted) return null
  const stored = read()
  if (!stored?.idToken) return null
  if (!expired(stored)) return stored
  try {
    const refreshed = await refresh(stored, { signal: deps.signal })
    return refreshed?.idToken ? refreshed : null
  } catch {
    return null
  }
}

function combineSignals(timeoutMs: number, external?: AbortSignal): { signal: AbortSignal; dispose: () => void } {
  const controller = new AbortController()
  if (external?.aborted) {
    controller.abort(external.reason)
    return { signal: controller.signal, dispose: () => {} }
  }
  const onExternalAbort = () => controller.abort(external?.reason)
  if (external) {
    external.addEventListener('abort', onExternalAbort, { once: true })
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

function safeSuffix(raw: string | undefined): string {
  if (!raw) return ''
  return raw.startsWith('?') || raw.startsWith('#') ? raw : ''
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
  if (!addon || !token || options.signal?.aborted) {
    return { redirectPath: null, viewer: { signedIn: false } }
  }

  const { signal, dispose } = combineSignals(options.timeoutMs ?? DEFAULT_RESOLVE_TIMEOUT_MS, options.signal)
  const localAbort = new AbortController()
  const onParentAbort = () => localAbort.abort(signal.reason)
  if (signal.aborted) {
    localAbort.abort(signal.reason)
  } else {
    signal.addEventListener('abort', onParentAbort, { once: true })
  }
  const probeSignal = localAbort.signal

  try {
    const session = await (options.getSession ?? (sig => getPassiveSession({ signal: sig })))(signal)
    if (!session?.idToken || signal.aborted) {
      return { redirectPath: null, viewer: { signedIn: false } }
    }

    const cfg = options.consoleConfig ?? await (options.getConsoleConfig ?? loadConsoleConfig)()
    if (signal.aborted) {
      return { redirectPath: null, viewer: { signedIn: false } }
    }
    if (cfg.apiUrl !== undefined) {
      setApiOrigin(cfg.apiUrl)
    }

    const doFetch = options.fetchImpl ?? fetch
    const headers: Record<string, string> = {
      Authorization: `Bearer ${session.idToken}`,
      Accept: 'application/json',
    }
    const clearDead = options.clearDeadSession ?? clearAuth

    const fallbackEmail = session.email?.trim() || undefined
    let displayName: string | undefined
    let email = fallbackEmail

    const jsonGet = async (path: string): Promise<Response | null> => {
      if (probeSignal.aborted) return null
      try {
        return await doFetch(apiUrl(path), { method: 'GET', headers, signal: probeSignal })
      } catch {
        return null
      }
    }

    const [selfResp, orgsResp] = await Promise.all([
      jsonGet(selfURL()),
      jsonGet(organizationsURL()),
    ])

    if (selfResp?.status === 401 || orgsResp?.status === 401) {
      clearDead()
      return { redirectPath: null, viewer: { signedIn: false, forceSwitch: true } }
    }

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
    if (orgsResp.status === 403) {
      if (selfResp?.ok) {
        return { redirectPath: null, viewer: { signedIn: true, displayName, email } }
      }
      return { redirectPath: null, viewer: { signedIn: false, forceSwitch: true } }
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

    const suffix = safeSuffix(options.suffix)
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
