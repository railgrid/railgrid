import { STORAGE_KEYS } from '@/lib/constants'
import type { StoredAuth } from './types'

const EXPIRY_BUFFER_SECONDS = 30
const REFRESH_TIMEOUT_MS = 15_000
// Login/logout replace the stored session; ordinary bearer refresh does not.
// Fence async work even when an account logs out and immediately logs back in.
let sessionRevision = 0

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
  if (!auth.refreshToken || !auth.issuerUrl || !auth.clientId) return null
  if (options?.signal?.aborted) return null

  const key = `${revision}:${auth.refreshToken}`
  let shared: Promise<StoredAuth | null>
  if (inFlightRefresh && inFlightRefresh.key === key) {
    shared = inFlightRefresh.promise
  } else {
    // Run the underlying IdP refresh without tying it to one caller's signal so
    // an aborted route probe cannot cancel another active caller's refresh, and
    // concurrent callers on rotating-refresh-token IdPs never double-spend.
    const promise = (async (): Promise<StoredAuth | null> => {
      const timeoutController = new AbortController()
      const timer = setTimeout(() => timeoutController.abort(), REFRESH_TIMEOUT_MS)
      try {
        const discoveryRes = await fetch(`${auth.issuerUrl}/.well-known/openid-configuration`, {
          signal: timeoutController.signal,
        })
        if (!discoveryRes.ok) return null
        const discovery = await discoveryRes.json()
        assertAuthSession(revision)
        const tokenEndpoint = typeof discovery?.token_endpoint === 'string' && discovery.token_endpoint
          ? discovery.token_endpoint
          : ''
        if (!tokenEndpoint) return null

        const body = new URLSearchParams({
          grant_type: 'refresh_token',
          refresh_token: auth.refreshToken!,
          client_id: auth.clientId!,
          scope: 'openid profile email offline_access',
        })

        const res = await fetch(tokenEndpoint, {
          method: 'POST',
          headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
          body,
          signal: timeoutController.signal,
        })
        if (!res.ok) return null

        const data = await res.json()
        assertAuthSession(revision)
        const idToken = typeof data.id_token === 'string' && data.id_token ? data.id_token : ''
        if (!idToken) return null
        const refreshTokenNew = (data.refresh_token as string) || auth.refreshToken
        const expiresIn = typeof data.expires_in === 'number' && Number.isFinite(data.expires_in) ? data.expires_in : 0
        const current = loadAuth()
        if (!current) return null
        if (
          current.userId !== auth.userId ||
          current.email !== auth.email ||
          current.issuerUrl !== auth.issuerUrl ||
          current.clientId !== auth.clientId
        ) {
          throw new DOMException('The account has changed', 'AbortError')
        }

        const updated: StoredAuth = {
          ...auth,
          idToken,
          refreshToken: refreshTokenNew,
          expiresAt: expiresIn > 0 ? Math.floor(Date.now() / 1000) + expiresIn : jwtExpirySeconds(idToken),
          clusterName: current.clusterName,
        }
        localStorage.setItem(STORAGE_KEYS.auth, JSON.stringify(updated))
        return updated
      } catch (err) {
        assertAuthSession(revision)
        if (err instanceof DOMException && err.name === 'AbortError' && !timeoutController.signal.aborted) {
          throw err
        }
        return null
      } finally {
        clearTimeout(timer)
        if (inFlightRefresh?.key === key) inFlightRefresh = null
      }
    })()
    inFlightRefresh = { key, promise }
    shared = promise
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
