import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import type { AuthMode, HealthzResponse, StoredAuth } from '@/auth/types'
import { loadAuth, saveAuth, clearAuth, parseClusterName, authSessionRevision, assertAuthSession, authBrowserSessionID } from '@/auth/token'
import { authFetch, getBearerToken, resetSessionExpired } from '@/auth/session'
import { bootstrapBrowserSession, fetchHealthz, loginWithToken } from '@/lib/api'
import { STORAGE_KEYS } from '@/lib/constants'

// SelfIdentity is the caller's own identity from GET /api/users/me.
export interface SelfIdentity {
  user: string
  email?: string
  displayName?: string
  rbacIdentity: string
}

export const useAuthStore = defineStore('auth', () => {
  const stored = loadAuth()
  const browserSessionID = ref(authBrowserSessionID(stored))
  const token = ref<string | null>(stored?.idToken ?? null)
  const user = ref<{ email: string; userId: string } | null>(
    stored ? { email: stored.email, userId: stored.userId } : null,
  )
  const clusterName = ref<string | null>(stored?.clusterName ?? null)
  const self = ref<SelfIdentity | null>(null)
  let selfRequest: Promise<void> | null = null
  const authMode = ref<AuthMode | null>(null)
  const healthz = ref<HealthzResponse | null>(null)
  const browserSessionReady = ref(false)
  const loading = ref(false)
  const error = ref<string | null>(null)
  const initialized = ref(false)
  let initializationPromise: Promise<void> | null = null

  const isAuthenticated = computed(() => !!token.value && !!clusterName.value)

  function isBrowserSessionCurrent(expected: string | undefined): boolean {
    return expected === browserSessionID.value && expected === authBrowserSessionID()
  }

  function assertBrowserSession(): void {
    if (!isBrowserSessionCurrent(browserSessionID.value)) throw new DOMException('The account has changed', 'AbortError')
  }

  // memberId is what someone types to add this user to an organization or
  // workspace: the email, or the RBAC identity when there is none (static
  // tokens deliberately have no email, so the token never shows up in
  // member lists).
  const memberId = computed(() => user.value?.email?.trim() || self.value?.email?.trim() || self.value?.rbacIdentity || '')

  // fetchSelf loads the caller's identity once per session. Best-effort:
  // hubs without the endpoint leave memberId falling back to the email.
  function fetchSelf(): Promise<void> {
    if (self.value || !token.value) return Promise.resolve()
    if (selfRequest) return selfRequest
    const revision = authSessionRevision()
    selfRequest = (async () => {
      try {
        const resp = await authFetch('/api/users/me')
        if (!resp.ok) return
        const data = (await resp.json()) as SelfIdentity
        if (revision === authSessionRevision()) self.value = data
      } catch {
        /* identity display only; auth failures surface elsewhere */
      } finally {
        selfRequest = null
      }
    })()
    return selfRequest
  }

  async function detectAuthMode() {
    if (initialized.value) return
    if (initializationPromise) return initializationPromise

    initializationPromise = initializeAuth()
    try {
      await initializationPromise
    } finally {
      initializationPromise = null
    }
  }

  async function initializeAuth() {
    try {
      try {
        const h = await fetchHealthz()
        healthz.value = h
        // tokenLogin === false means the hub explicitly disabled interactive
        // token login (e.g. OIDC-only deployments); absent = legacy hub that
        // always offered it.
        const tokenLoginOffered = h.tokenLogin !== false
        authMode.value = h.oidc ? (tokenLoginOffered ? 'both' : 'oidc') : 'token'
      } catch {
        // The portal can still restore a cached browser session when auth
        // discovery is temporarily unavailable. Keep the login form usable.
        authMode.value = 'token'
      }

      // A hard refresh may retain a portal bearer while the hub's opaque
      // session cookie has expired or was cleared. Re-establish it through a
      // same-origin request; failures are non-fatal because the bearer-backed
      // portal can still complete its normal API bootstrap.
      if (token.value) {
        const revision = authSessionRevision()
        try {
          assertBrowserSession()
          const valid = await getBearerToken()
          assertBrowserSession()
          if (valid) {
            // getBearerToken refreshes an expired token into localStorage
            // only; mirror it into the reactive ref so everything reading
            // auth.token (provider contexts, the deprecated railgridContext.token)
            // sees the fresh bearer instead of the one this store was seeded
            // with before the refresh.
            assertAuthSession(revision)
            token.value = valid
            await bootstrapBrowserSession(valid)
            // A logout or new login may have replaced this session in flight.
            assertAuthSession(revision)
            assertBrowserSession()
            browserSessionReady.value = true
          }
        } catch {
          // Do not overwrite readiness established by a newer login.
          if (revision === authSessionRevision()) browserSessionReady.value = false
        }
      }
    } finally {
      // Protected routes use this initialization as a barrier. In particular,
      // provider UIs must not mount a private preview iframe before a retained
      // portal bearer has re-established the hub's HttpOnly browser session.
      initialized.value = true
    }
  }

  async function loginStatic(staticToken: string) {
    loading.value = true
    error.value = null
    try {
      const resp = await loginWithToken(staticToken)
      const kubeconfigStr = resp.kubeconfig
        ? atob(typeof resp.kubeconfig === 'string' ? resp.kubeconfig : '')
        : ''
      const cluster = parseClusterName(kubeconfigStr)

      const auth: StoredAuth = {
        idToken: resp.idToken || staticToken,
        refreshToken: resp.refreshToken,
        expiresAt: resp.expiresAt ?? 0,
        issuerUrl: resp.issuerUrl,
        clientId: resp.clientId,
        email: resp.email ?? '',
        userId: resp.userId ?? '',
        clusterName: cluster,
      }
      browserSessionID.value = saveAuth(auth)
      token.value = auth.idToken
      user.value = { email: auth.email, userId: auth.userId }
      self.value = null
      clusterName.value = auth.clusterName
      browserSessionReady.value = true
      resetSessionExpired()
    } catch (e) {
      error.value = e instanceof Error ? e.message : 'Login failed'
      throw e
    } finally {
      loading.value = false
    }
  }

  function loginFromOIDCResponse(auth: StoredAuth) {
    browserSessionID.value = saveAuth(auth)
    token.value = auth.idToken
    user.value = { email: auth.email, userId: auth.userId }
    self.value = null
    clusterName.value = auth.clusterName
    browserSessionReady.value = true
    resetSessionExpired()
  }

  async function getValidToken(): Promise<string> {
    assertBrowserSession()
    const revision = authSessionRevision()
    // Shared load/refresh core (also used by REST authFetch). It fires
    // SESSION_EXPIRED_EVENT itself when an expired token can't be
    // refreshed, so the shell already redirects; we still clear local
    // state and throw so in-flight callers stop.
    const valid = await getBearerToken()
    assertAuthSession(revision)
    assertBrowserSession()
    if (valid) {
      token.value = valid
      return valid
    }
    // Every provider request resolves its bearer here, so a page that fans
    // out N calls after the session died reaches this branch N times. Log
    // out once: a second POST /auth/logout and a second clearAuth() would
    // only duplicate what the first already did.
    if (token.value !== null) logout()
    throw new Error('Session expired')
  }

  function logout() {
    void fetch('/auth/logout', { method: 'POST', credentials: 'same-origin' }).catch(() => {
      /* local logout must still complete when the hub is unavailable */
    })
    clearAuth()
    browserSessionID.value = undefined
    token.value = null
    user.value = null
    self.value = null
    clusterName.value = null
    browserSessionReady.value = false
  }

  // setClusterName retargets every `/clusters/{clusterName}` request to a
  // different kcp logical cluster. Called from the tenant→auth sync in
  // App.vue when the user picks a different workspace in the sidebar
  // switcher (without this, MCP/edges/workload pages keep showing data
  // from the login-time DefaultCluster regardless of the selection).
  //
  // Persists to StoredAuth so a hard refresh restores the same target
  // instead of snapping back to DefaultCluster. The tenant store also
  // persists the workspaceUUID; on reload App.vue re-syncs from
  // workspace → clusterName once fetchWorkspaces resolves, keeping
  // both sides consistent.
  function setClusterName(name: string | null) {
    if (clusterName.value === name || !isBrowserSessionCurrent(browserSessionID.value)) return
    clusterName.value = name
    try {
      const raw = localStorage.getItem(STORAGE_KEYS.auth)
      // Best-effort persist: skip when no StoredAuth exists yet (the
      // setter can fire before login completes on a stale localStorage).
      if (!raw) return
      const parsed = JSON.parse(raw) as { clusterName?: string }
      if (parsed && parsed.clusterName !== name) {
        parsed.clusterName = name ?? ''
        localStorage.setItem(STORAGE_KEYS.auth, JSON.stringify(parsed))
      }
    } catch {
      /* ignore quota / parse errors — in-memory update is what matters */
    }
  }

  return {
    token,
    user,
    self,
    memberId,
    clusterName,
    authMode,
    healthz,
    browserSessionReady,
    browserSessionID,
    isBrowserSessionCurrent,
    loading,
    error,
    initialized,
    isAuthenticated,
    detectAuthMode,
    fetchSelf,
    loginStatic,
    loginFromOIDCResponse,
    getValidToken,
    logout,
    setClusterName,
  }
})
