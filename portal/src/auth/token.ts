import { STORAGE_KEYS } from '@/lib/constants'
import type { StoredAuth } from './types'

const EXPIRY_BUFFER_SECONDS = 30
const sessionStoragePrefix = 'railgrid:browser-session:'
const sessionIDPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/
// Login/logout replace the browser session; ordinary bearer refresh does not.
// Fence async work even when an account logs out and immediately logs back in.
let sessionRevision = 0

export function authSessionRevision(): number {
  return sessionRevision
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

/** A local login namespace. The Hub still authorizes every provider request. */
export function authBrowserSessionID(auth = loadAuth()): string | undefined {
  const id = auth?.browserSessionID
  return typeof id === 'string' && sessionIDPattern.test(id) ? id : undefined
}

function purgeRetiredBrowserSessionStorage(activeID = authBrowserSessionID()): void {
  try {
    const activePrefix = activeID ? `${sessionStoragePrefix}${activeID}:` : ''
    for (let index = sessionStorage.length - 1; index >= 0; index--) {
      const key = sessionStorage.key(index)
      if (key?.startsWith(sessionStoragePrefix) && (!activePrefix || !key.startsWith(activePrefix))) sessionStorage.removeItem(key)
    }
  } catch {
    // The namespace check still prevents retired drafts from being offered.
  }
}

function publishBrowserSessionChange(): void {
  purgeRetiredBrowserSessionStorage()
  if (typeof window !== 'undefined') window.dispatchEvent(new Event('railgrid-browser-session-change'))
}

/** Remove retired provider records even when the owning provider is unmounted. */
export function installBrowserSessionCleanup(): void {
  purgeRetiredBrowserSessionStorage()
  window.addEventListener('storage', (event) => {
    if (event.storageArea === localStorage && (event.key === STORAGE_KEYS.auth || event.key === null)) {
      publishBrowserSessionChange()
    }
  })
}

export function saveAuth(auth: StoredAuth): string | undefined {
  sessionRevision++
  const browserSessionID = globalThis.crypto?.randomUUID?.()
  localStorage.setItem(STORAGE_KEYS.auth, JSON.stringify({ ...auth, browserSessionID }))
  publishBrowserSessionChange()
  return browserSessionID
}

export function clearAuth(): void {
  sessionRevision++
  localStorage.removeItem(STORAGE_KEYS.auth)
  publishBrowserSessionChange()
}

export function isExpired(auth: StoredAuth): boolean {
  if (!auth.expiresAt) return false
  const now = Math.floor(Date.now() / 1000)
  return now > auth.expiresAt - EXPIRY_BUFFER_SECONDS
}

export async function refreshToken(auth: StoredAuth): Promise<StoredAuth | null> {
  const revision = sessionRevision
  if (!auth.refreshToken || !auth.issuerUrl || !auth.clientId) return null

  try {
    // Discover token endpoint from OIDC provider
    const discoveryRes = await fetch(`${auth.issuerUrl}/.well-known/openid-configuration`)
    assertAuthSession(revision)
    currentStoredLogin(auth)
    if (!discoveryRes.ok) return null
    const discovery = await discoveryRes.json()
    assertAuthSession(revision)
    const tokenEndpoint = discovery.token_endpoint as string

    // Refresh using public client (no client_secret, matches PKCE pattern)
    const body = new URLSearchParams({
      grant_type: 'refresh_token',
      refresh_token: auth.refreshToken,
      client_id: auth.clientId,
      scope: 'openid profile email offline_access',
    })

    const res = await fetch(tokenEndpoint, {
      method: 'POST',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
      body,
    })
    assertAuthSession(revision)
    currentStoredLogin(auth)
    if (!res.ok) return null

    const data = await res.json()
    assertAuthSession(revision)
    const current = currentStoredLogin(auth)
    if (current.idToken !== auth.idToken || current.refreshToken !== auth.refreshToken) return current
    const idToken = data.id_token as string
    const refreshTokenNew = (data.refresh_token as string) || auth.refreshToken
    const expiresIn = data.expires_in as number

    const updated: StoredAuth = {
      ...current,
      idToken,
      refreshToken: refreshTokenNew,
      expiresAt: Math.floor(Date.now() / 1000) + expiresIn,
    }
    localStorage.setItem(STORAGE_KEYS.auth, JSON.stringify(updated))
    return updated
  } catch {
    assertAuthSession(revision)
    currentStoredLogin(auth)
    return null
  }
}

function currentStoredLogin(auth: StoredAuth): StoredAuth {
  const current = loadAuth()
  if (!current || current.browserSessionID !== auth.browserSessionID || current.userId !== auth.userId || current.email !== auth.email) {
    throw new DOMException('The account has changed', 'AbortError')
  }
  return current
}

/** Extract cluster name from kubeconfig server URL (e.g. /clusters/{name}) */
export function parseClusterName(kubeconfig: string): string {
  const match = kubeconfig.match(/\/clusters\/([^\s/"]+)/)
  return match?.[1] ?? ''
}
