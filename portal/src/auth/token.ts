import { STORAGE_KEYS } from '@/lib/constants'
import type { StoredAuth } from './types'

const EXPIRY_BUFFER_SECONDS = 30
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
      try {
        const discoveryRes = await fetch(`${auth.issuerUrl}/.well-known/openid-configuration`)
        if (!discoveryRes.ok) return null
        const discovery = await discoveryRes.json()
        assertAuthSession(revision)
        const tokenEndpoint = discovery.token_endpoint as string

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
        })
        if (!res.ok) return null

        const data = await res.json()
        assertAuthSession(revision)
        const idToken = data.id_token as string
        const refreshTokenNew = (data.refresh_token as string) || auth.refreshToken
        const expiresIn = data.expires_in as number

        const updated: StoredAuth = {
          ...auth,
          idToken,
          refreshToken: refreshTokenNew,
          expiresAt: Math.floor(Date.now() / 1000) + expiresIn,
        }
        localStorage.setItem(STORAGE_KEYS.auth, JSON.stringify(updated))
        return updated
      } catch {
        assertAuthSession(revision)
        return null
      } finally {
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
