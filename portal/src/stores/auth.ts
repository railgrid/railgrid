import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import type { AuthMode, StoredAuth } from '@/auth/types'
import { loadAuth, saveAuth, clearAuth, parseClusterName, authSessionRevision, advanceAuthSessionRevision, assertAuthSession } from '@/auth/token'
import { authFetch, getBearerToken, notifySessionExpired, resetSessionExpired } from '@/auth/session'
import { fetchAuthConfig, fetchConsoleConfig, loginWithToken } from '@/lib/api'
import { apiOrigin, setApiOrigin } from '@/lib/apiOrigin'
import { setAddonsRelease } from '@/addons/addonScript'
import { STORAGE_KEYS } from '@/lib/constants'
import { selfIdentity, selfURL } from '@/lib/tenancyApi'

// SelfIdentity is the caller's own identity: the tenancy service's User "me".
export interface SelfIdentity {
  user: string
  email?: string
  displayName?: string
  rbacIdentity: string
}

export const useAuthStore = defineStore('auth', () => {
  const stored = loadAuth()
  const token = ref<string | null>(stored?.idToken ?? null)
  const user = ref<{ email: string; userId: string } | null>(
    stored ? { email: stored.email, userId: stored.userId } : null,
  )
  const clusterName = ref<string | null>(stored?.clusterName ?? null)
  const self = ref<SelfIdentity | null>(null)
  let selfRequest: Promise<void> | null = null
  const authMode = ref<AuthMode | null>(null)
  const loading = ref(false)
  const error = ref<string | null>(null)
  const initialized = ref(false)
  const telemetryEnabled = ref(false)
  const inviteEmailDelivery = ref(false)
  // The hub's version as /config.json names it; '' for a build that carries
  // none ("dev"), and until the configuration is read.
  const release = ref('')
  let initializationPromise: Promise<void> | null = null
  let authConfigPromise: Promise<void> | null = null
  const authConfigLoaded = ref(false)

  const isAuthenticated = computed(() => !!token.value && !!clusterName.value)
  const oidcAvailable = computed(() => authMode.value === 'oidc' || authMode.value === 'both')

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
        const resp = await authFetch(selfURL())
        if (!resp.ok) return
        const data = selfIdentity(await resp.json())
        if (revision === authSessionRevision()) self.value = data
      } catch {
        /* identity display only; auth failures surface elsewhere */
      } finally {
        selfRequest = null
      }
    })()
    return selfRequest
  }

  async function ensureAuthConfig(): Promise<void> {
    if (authConfigLoaded.value) return
    if (authConfigPromise) return authConfigPromise

    authConfigPromise = (async () => {
      try {
        const config = await fetchAuthConfig()
        // tokenLogin false means the hub disabled interactive token login
        // (e.g. OIDC-only deployments).
        authMode.value = config.oidc ? (config.tokenLogin ? 'both' : 'oidc') : 'token'
        inviteEmailDelivery.value = config.inviteEmailDelivery === true
        authConfigLoaded.value = true
        error.value = null
      } catch (e) {
        // The persisted bearer still works when auth discovery is
        // temporarily unavailable. Keep the login form usable, and say
        // where the API is: on a development stack the browser may not
        // trust its certificate yet, which only a visit to it fixes.
        if (authMode.value === null) authMode.value = 'token'
        const api = apiOrigin()
        if (typeof window !== 'undefined' && api && api !== window.location.origin) {
          error.value = `The API at ${api} did not answer (${e instanceof Error ? e.message : String(e)}). If it serves a certificate your browser does not trust, open ${api} once and accept it, then reload.`
        }
      } finally {
        authConfigPromise = null
      }
    })()
    return authConfigPromise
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
      // Where kcp is, from the hub: every API request from here on goes
      // there, the sign-in configuration's included. Without it the console
      // would send them to its own address, where nothing answers them, so
      // it does not go on: the login page shows why. The standalone Vite
      // dev server has no /config.json and the API on its own origin.
      try {
        const config = await fetchConsoleConfigWithRetries()
        setApiOrigin(config.apiUrl)
        setAddonsRelease(config.release)
        release.value = (config.release ?? '').trim()
        telemetryEnabled.value = config.telemetry === true
      } catch (e) {
        if (!import.meta.env.DEV) {
          error.value = `The console cannot read its configuration (${e instanceof Error ? e.message : String(e)}); reload the page to try again.`
          authMode.value = 'token'
          return
        }
      }
      // Discovery of login methods (OIDC vs token) is only needed by the login
      // screen. Start it in the background so authenticated reloads do not
      // serialize behind an extra /services/authentication/config round-trip.
      const configPromise = ensureAuthConfig()

      // The bearer persisted in localStorage is the whole session: there is
      // no server-side cookie to fall back on. After a reload it may have
      // expired, so refresh it here; one that cannot be refreshed signs the
      // user out.
      if (token.value) {
        const revision = authSessionRevision()
        try {
          const valid = await getBearerToken()
          // A logout or new login may have replaced this session in flight.
          if (revision !== authSessionRevision()) return
          // getBearerToken refreshes an expired token into localStorage
          // only; mirror it into the reactive ref so everything reading
          // auth.token sees the fresh bearer instead of the one this store
          // was seeded with before the refresh.
          if (valid) token.value = valid
          else logout()
        } catch {
          // Both TokenRefreshTransientError (temporary outage) and AbortError
          // (superseded by a newer login or logout) leave the stored session intact.
        }
      }

      if (!token.value) {
        await configPromise
      }
    } finally {
      // Protected routes use this initialization as a barrier: they wait
      // until a retained bearer has been checked and, if needed, refreshed.
      initialized.value = true
    }
  }

  // fetchConsoleConfigWithRetries asks for /config.json a few times before
  // giving up: a hub that is restarting answers again within seconds.
  async function fetchConsoleConfigWithRetries(attempts = 3) {
    let lastError: unknown
    for (let i = 0; i < attempts; i++) {
      try {
        return await fetchConsoleConfig()
      } catch (e) {
        lastError = e
        if (i + 1 < attempts) await new Promise(resolve => setTimeout(resolve, 1000 * (i + 1)))
      }
    }
    throw lastError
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
      saveAuth(auth)
      token.value = auth.idToken
      user.value = { email: auth.email, userId: auth.userId }
      self.value = null
      clusterName.value = auth.clusterName
      resetSessionExpired()
    } catch (e) {
      error.value = e instanceof Error ? e.message : 'Login failed'
      throw e
    } finally {
      loading.value = false
    }
  }

  function loginFromOIDCResponse(auth: StoredAuth) {
    saveAuth(auth)
    token.value = auth.idToken
    user.value = { email: auth.email, userId: auth.userId }
    self.value = null
    clusterName.value = auth.clusterName
    resetSessionExpired()
  }

  async function getValidToken(): Promise<string> {
    const revision = authSessionRevision()
    // Shared load/refresh core (also used by REST authFetch). It fires
    // SESSION_EXPIRED_EVENT itself when an expired token is permanently
    // rejected, so the shell already redirects; we still clear local state
    // and throw so in-flight callers stop. TokenRefreshTransientError
    // propagates without firing SESSION_EXPIRED_EVENT or logging out.
    const valid = await getBearerToken()
    assertAuthSession(revision)
    if (valid) {
      token.value = valid
      return valid
    }
    // Every caller resolves its bearer here, so a page that fans
    // out N calls after the session died reaches this branch N times. Log
    // out once: a second clearAuth() would only bump the session revision
    // again. Notify the shell first so a cross-tab storage clear also
    // redirects to /login instead of stranding the route in idle state.
    if (token.value !== null) {
      notifySessionExpired()
      if (token.value !== null) logout()
    }
    throw new Error('Session expired')
  }

  // Logout is purely client-side: the hub keeps no session, so dropping the
  // stored bearer is the whole operation.
  function logout() {
    clearAuth()
    token.value = null
    user.value = null
    self.value = null
    clusterName.value = null
  }

  // setClusterName retargets every `/clusters/{clusterName}` request to a
  // different kcp logical cluster. Called from the tenant→auth sync in
  // App.vue when the user picks a different workspace in the sidebar
  // switcher (without this, workspace pages keep showing data from the
  // login-time DefaultCluster regardless of the selection).
  //
  // Persists to StoredAuth so a hard refresh restores the same target
  // instead of snapping back to DefaultCluster. The tenant store also
  // persists the workspaceUUID; on reload App.vue re-syncs from
  // workspace → clusterName once fetchWorkspaces resolves, keeping
  // both sides consistent.
  function setClusterName(name: string | null) {
    if (clusterName.value === name) return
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

  function syncFromStorage(options?: { preserveCluster?: boolean }): 'signed-out' | 'account-changed' | 'refreshed' | 'unchanged' {
    const latest = loadAuth()
    if (latest?.idToken) {
      const accountChanged = token.value === null
        || latest.userId !== user.value?.userId
        || latest.email !== user.value?.email
        || (latest.idToken !== token.value && !latest.userId && !latest.email)
      if (accountChanged) {
        self.value = null
        selfRequest = null
        clusterName.value = null
        advanceAuthSessionRevision()
        resetSessionExpired()
        user.value = null
        token.value = latest.idToken
        user.value = { email: latest.email, userId: latest.userId }
        clusterName.value = latest.clusterName || null
        return 'account-changed'
      }
      const tokenChanged = latest.idToken !== token.value
      token.value = latest.idToken
      user.value = { email: latest.email, userId: latest.userId }
      if (!options?.preserveCluster) {
        clusterName.value = latest.clusterName || null
      }
      if (tokenChanged) {
        resetSessionExpired()
        return 'refreshed'
      }
      return 'unchanged'
    }
    const hadSession = token.value !== null
      || user.value !== null
      || self.value !== null
      || clusterName.value !== null
    self.value = null
    selfRequest = null
    clusterName.value = null
    if (hadSession) {
      advanceAuthSessionRevision()
    }
    token.value = null
    user.value = null
    return hadSession ? 'signed-out' : 'unchanged'
  }

  return {
    token,
    user,
    self,
    memberId,
    clusterName,
    authMode,
    loading,
    error,
    initialized,
    telemetryEnabled,
    inviteEmailDelivery,
    release,
    isAuthenticated,
    oidcAvailable,
    detectAuthMode,
    ensureAuthConfig,
    fetchSelf,
    loginStatic,
    loginFromOIDCResponse,
    getValidToken,
    logout,
    setClusterName,
    syncFromStorage,
  }
})
