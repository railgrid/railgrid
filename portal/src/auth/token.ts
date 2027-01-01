import { API_PATHS, STORAGE_KEYS } from '@/lib/constants'
import { apiUrl } from '@/lib/apiOrigin'
import type { StoredAuth } from './types'

const EXPIRY_BUFFER_SECONDS = 30
const REFRESH_TIMEOUT_MS = 15_000
const REFRESH_LOCK_NAME = 'railgrid-oidc-refresh'
// Login/logout replace the stored session; ordinary bearer refresh does not.
// Fence async work even when an account logs out and immediately logs back in.
let sessionRevision = 0

// TokenRefreshTransientError signals that refreshing an expired token failed
// due to a temporary outage (network error, timeout, 429, or 5xx). Callers
// should keep the stored session intact and retry later instead of signing out.
export class TokenRefreshTransientError extends Error {
  readonly transient = true

  constructor(message = 'Temporary error refreshing session') {
    super(message)
    this.name = 'TokenRefreshTransientError'
  }
}

export function isTransientRefreshError(err: unknown): boolean {
  return err instanceof TokenRefreshTransientError ||
    (typeof err === 'object' && err !== null && (err as { transient?: unknown }).transient === true)
}

function isSameAccount(a: StoredAuth, b: StoredAuth): boolean {
  return (
    a.userId === b.userId &&
    a.email === b.email &&
    a.issuerUrl === b.issuerUrl &&
    a.clientId === b.clientId
  )
}

async function withCrossTabRefreshLock<T>(fn: () => Promise<T>): Promise<T> {
  if (typeof navigator !== 'undefined' && typeof navigator.locks?.request === 'function') {
    return await navigator.locks.request(REFRESH_LOCK_NAME, fn)
  }
  return await fn()
}

export function authSessionRevision(): number {
  return sessionRevision
}

export function advanceAuthSessionRevision(): void {
  sessionRevision++
}

export function assertAuthSession(revision: number): void {
  if (revision !== sessionRevision) throw new DOMException('The account has changed', 'AbortError')
}

export function loadAuth(): StoredAuth | null {
  try {
    const raw = localStorage.getItem(STORAGE_KEYS.auth)
    if (!raw) return null
    return JSON.parse(raw) as StoredAuth
  } catch {
    return null
  }
}

export function saveAuth(auth: StoredAuth): void {
  sessionRevision++
  localStorage.setItem(STORAGE_KEYS.auth, JSON.stringify(auth))
}

export function clearAuth(): void {
  sessionRevision++
  localStorage.removeItem(STORAGE_KEYS.auth)
}

export function isExpired(auth: StoredAuth): boolean {
  if (!auth.expiresAt) return false
  const now = Math.floor(Date.now() / 1000)
  return now > auth.expiresAt - EXPIRY_BUFFER_SECONDS
}

function jwtExpirySeconds(jwt: string): number {
  const parts = jwt.split('.')
  if (parts.length !== 3 || !parts[1]) return 0
  try {
    const padded = parts[1].replace(/-/g, '+').replace(/_/g, '/')
    const padLen = (4 - (padded.length % 4)) % 4
    const payload = JSON.parse(atob(padded + '='.repeat(padLen))) as { exp?: unknown }
    return typeof payload.exp === 'number' && Number.isFinite(payload.exp) && payload.exp > 0
      ? Math.floor(payload.exp)
      : 0
  } catch {
    return 0
  }
}

let inFlightRefresh: { key: string; promise: Promise<StoredAuth | null> } | null = null

export async function refreshToken(
  auth: StoredAuth,
  options?: { signal?: AbortSignal },
): Promise<StoredAuth | null> {
  const revision = sessionRevision
  if (!auth.refreshToken) return null
  if (options?.signal?.aborted) return null

  const key = `${revision}:${auth.refreshToken}`
  let shared: Promise<StoredAuth | null>
  if (inFlightRefresh && inFlightRefresh.key === key) {
    shared = inFlightRefresh.promise
  } else {
    // Run the refresh without tying it to one caller's signal so an aborted
    // route probe cannot cancel another active caller's refresh, and coalesce
    // concurrent callers (within a tab via inFlightRefresh, across tabs via
    // Web Locks when available) so rotating-refresh-token IdPs never
    // double-spend.
    const entry: { key: string; promise: Promise<StoredAuth | null> } = {
      key,
      promise: Promise.resolve(null),
    }
    entry.promise = (async (): Promise<StoredAuth | null> => {
      try {
        return await withCrossTabRefreshLock(async (): Promise<StoredAuth | null> => {
          assertAuthSession(revision)
          const latest = loadAuth()
          if (!latest) return null
          if (!isSameAccount(latest, auth)) {
            throw new DOMException('The account has changed', 'AbortError')
          }
          if (!isExpired(latest)) {
            // Another tab refreshed the session while we waited.
            return latest
          }
          const tokenToUse = latest.refreshToken || auth.refreshToken!

          const timeoutController = new AbortController()
          const timer = setTimeout(() => timeoutController.abort(), REFRESH_TIMEOUT_MS)
          try {
            let res: Response
            try {
              res = await fetch(apiUrl(API_PATHS.oidcRefresh), {
                method: 'POST',
                headers: {
                  'Content-Type': 'application/json',
                  Accept: 'application/json',
                },
                body: JSON.stringify({ refreshToken: tokenToUse }),
                signal: timeoutController.signal,
              })
            } catch (err) {
              assertAuthSession(revision)
              if (err instanceof DOMException && err.name === 'AbortError' && !timeoutController.signal.aborted) {
                throw err
              }
              throw new TokenRefreshTransientError(
                err instanceof Error ? err.message : 'Network error refreshing session',
              )
            }

            if (res.status === 400 || res.status === 401) return null
            if (!res.ok) {
              throw new TokenRefreshTransientError(`Refresh failed with status ${res.status}`)
            }

            let data: Record<string, unknown>
            try {
              data = (await res.json()) as Record<string, unknown>
            } catch {
              throw new TokenRefreshTransientError('Invalid refresh response')
            }
            assertAuthSession(revision)
            const idTokenRaw = typeof data.idToken === 'string' && data.idToken
              ? data.idToken
              : (typeof data.id_token === 'string' && data.id_token ? data.id_token : '')
            if (!idTokenRaw) return null
            const refreshTokenNew = (typeof data.refreshToken === 'string' && data.refreshToken)
              ? data.refreshToken
              : ((typeof data.refresh_token === 'string' && data.refresh_token) ? data.refresh_token : tokenToUse)
            const expiresAt = typeof data.expiresAt === 'number' && Number.isFinite(data.expiresAt) && data.expiresAt > 0
              ? Math.floor(data.expiresAt)
              : (typeof data.expires_in === 'number' && Number.isFinite(data.expires_in) && data.expires_in > 0
                  ? Math.floor(Date.now() / 1000) + Math.floor(data.expires_in)
                  : jwtExpirySeconds(idTokenRaw))

            const current = loadAuth()
            if (!current) return null
            if (!isSameAccount(current, auth)) {
              throw new DOMException('The account has changed', 'AbortError')
            }

            const updated: StoredAuth = {
              ...auth,
              idToken: idTokenRaw,
              refreshToken: refreshTokenNew,
              expiresAt,
              clusterName: current.clusterName,
            }
            localStorage.setItem(STORAGE_KEYS.auth, JSON.stringify(updated))
            return updated
          } finally {
            clearTimeout(timer)
          }
        })
      } finally {
        if (inFlightRefresh === entry) inFlightRefresh = null
      }
    })()
    inFlightRefresh = entry
    shared = entry.promise
  }

  if (!options?.signal) return shared

  return await new Promise<StoredAuth | null>((resolve, reject) => {
    const signal = options.signal!
    const onAbort = () => resolve(null)
    signal.addEventListener('abort', onAbort, { once: true })
    shared.then(
      (result) => {
        signal.removeEventListener('abort', onAbort)
        resolve(result)
      },
      (err) => {
        signal.removeEventListener('abort', onAbort)
        reject(err)
      },
    )
  })
}

/** Extract cluster name from kubeconfig server URL (e.g. /clusters/{name}) */
export function parseClusterName(kubeconfig: string): string {
  const match = kubeconfig.match(/\/clusters\/([^\s/"]+)/)
  return match?.[1] ?? ''
}
