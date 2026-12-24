import { isNavigationFailure, NavigationFailureType, START_LOCATION, type Router, type RouteLocationNormalized, type RouteLocationRaw } from 'vue-router'
import { authFetch } from '@/auth/session'
import { authSessionRevision } from '@/auth/token'
import { organizationRow, organizationsURL } from '@/lib/tenancyApi'
import { useAddonsStore } from '@/stores/addons'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'
import { useRouteContextStore } from '@/stores/routeContext'
import { useManagementStore } from '@/stores/management'
import { isOrganizationAddon, preloadAddonScript } from '@/addons/addonScript'
import { parsePortalScope, scopedPath } from '@/portalkit/navigation'
import {
  isOrgProvisioning,
  preferredWorkspace,
  selectWorkspaceEntry,
  WORKSPACE_PROVISIONING_POLL_MS,
  WORKSPACE_PROVISIONING_TIMEOUT_MS,
} from './workspaceEntry'
import { readDestination } from './readDestination'
import { isChunkLoadError, recoverFromChunkError } from './chunkRecovery'
import { rememberPortalNext, validPortalNext } from '@/auth/portalNext'
import { readLandingScope, rememberLandingScope, readOrganizationWorkspace } from './landingPreference'

export interface ContextGuardOptions {
  pollIntervalMs?: number
  provisioningTimeoutMs?: number
  recoverNavigation?: (href: string, options?: { replace?: boolean }) => boolean
}

export function installContextGuard(router: Router, options: ContextGuardOptions = {}): void {
  const pollIntervalMs = options.pollIntervalMs ?? WORKSPACE_PROVISIONING_POLL_MS
  const provisioningTimeoutMs = options.provisioningTimeoutMs ?? WORKSPACE_PROVISIONING_TIMEOUT_MS
  const recoverNavigation = options.recoverNavigation ?? recoverFromChunkError
  let navigation = 0
  let cancelPoll: (() => void) | null = null
  const attempts = new WeakMap<RouteLocationNormalized, number>()

  function nextNavigation(): number {
    cancelPoll?.()
    cancelPoll = null
    return ++navigation
  }

  function runOrganizationEntry(orgID: string, initialPreparing: boolean, fullPath: string): void {
    if (!useAuthStore().token) return
    const retryAttempt = nextNavigation()
    const retryCurrent = () => retryAttempt === navigation
    void (async () => {
      try {
        const redirect = await resolveOrganizationEntry(
          orgID,
          retryCurrent,
          authSessionRevision(),
          initialPreparing,
          fullPath,
        )
        if (redirect && retryCurrent()) {
          await router.replace(redirect)
        } else if (retryCurrent() && useRouteContextStore().state === 'ready') {
          rememberLandingScope(useAuthStore().user, { orgUUID: orgID, workspaceUUID: null })
        }
      } catch {
        // Router navigation errors are handled by router.onError.
      }
    })()
  }

  async function resolveOrganizationEntry(
    orgID: string,
    current: () => boolean,
    session: number,
    initialPreparing: boolean,
    fullPath: string,
  ): Promise<RouteLocationRaw | false | undefined> {
    const context = useRouteContextStore()
    const tenant = useTenantStore()
    const auth = useAuthStore()
    const addons = useAddonsStore()

    context.target = { orgUUID: orgID, workspaceUUID: null }
    context.state = 'loading'
    context.message = ''
    context.loadingLabel = initialPreparing ? 'Preparing workspace…' : 'Loading workspace…'
    auth.setClusterName(null)

    const history = router.options.history
    const rawRetry = history.state?.retryWorkspace
    let retryWorkspace = typeof rawRetry === 'string' ? rawRetry : null
    if (retryWorkspace) history.replace(fullPath, { ...history.state, retryWorkspace: null })

    const retryEntry = () => runOrganizationEntry(orgID, false, router.currentRoute.value.fullPath)

    const started = Date.now()
    while (current() && session === authSessionRevision()) {
      try {
        // Read org lifecycle first: a completed response must precede the
        // workspace list read so a concurrent pre-creation list cannot look
        // permanently empty.
        const orgRes = await readDestination(() => authFetch(organizationsURL(orgID)), current)
        if (!current() || session !== authSessionRevision() || !orgRes) return false
        if (!orgRes.ok) {
          addons.clear()
          auth.setClusterName(null)
          const nextState = [401, 403, 404].includes(orgRes.status) ? 'unavailable' : 'error'
          context.setSettled(
            nextState,
            nextState === 'unavailable'
              ? 'This organization is unavailable or you don’t have access.'
              : 'Unable to check organization readiness. Try again.',
            retryEntry,
          )
          return undefined
        }
        const org = organizationRow(await orgRes.json())
        if (!current() || session !== authSessionRevision()) return false
        if (org.uuid !== orgID) {
          addons.clear()
          auth.setClusterName(null)
          context.setSettled('error', 'Unable to verify this organization. Try again.', retryEntry)
          return undefined
        }

        await tenant.fetchWorkspaces(orgID, { selectDefault: false })
        if (!current() || session !== authSessionRevision()) return false
        if (tenant.workspaceLoadStateByOrg[orgID] !== 'ready') {
          addons.clear()
          auth.setClusterName(null)
          context.setSettled('error', 'Unable to load workspaces. Check your connection and try again.', retryEntry)
          return undefined
        }

        const rows = tenant.workspacesByOrg[orgID] ?? []
        const pendingRetry = retryWorkspace
        const hadRetryWorkspace = pendingRetry !== null
        retryWorkspace = null
        const workspace = selectWorkspaceEntry(rows, readOrganizationWorkspace(auth.user, orgID), pendingRetry)
        if (workspace) {
          context.loadingLabel = 'Loading workspace…'
          return { name: 'dashboard', params: { orgID, workspaceID: workspace.uuid } }
        }

        // Only poll when no explicit retryWorkspace was requested; if a reload
        // retry targeted a deleted or still-provisioning workspace, commit the
        // pre-hydrated chooser so the user can inspect the list and decide.
        if (!hadRetryWorkspace && isOrgProvisioning(org, rows)) {
          if (Date.now() - started >= provisioningTimeoutMs) {
            addons.clear()
            auth.setClusterName(null)
            context.setSettled(
              'pending',
              'Your workspace is still provisioning. Retry when its control plane is ready.',
              retryEntry,
            )
            return undefined
          }
          context.loadingLabel = 'Preparing workspace…'
          await new Promise<void>((resolve) => {
            const timer = setTimeout(() => {
              cancelPoll = null
              resolve()
            }, pollIntervalMs)
            cancelPoll = () => {
              clearTimeout(timer)
              resolve()
            }
          })
          if (!current() || session !== authSessionRevision()) return false
          continue
        }

        // Genuinely empty org: hydrate tenant store and let WorkspaceChooserPage
        // mount straight into the create-workspace form with no loading spinner.
        tenant.activateRouteContext(org, null)
        addons.clear()
        auth.setClusterName(null)
        void auth.fetchSelf().catch(() => {})
        context.loadingLabel = ''
        context.state = 'ready'
        return undefined
      } catch {
        if (!current() || session !== authSessionRevision()) return false
        addons.clear()
        auth.setClusterName(null)
        context.setSettled('error', 'Unable to verify this destination. Check your connection and try again.', retryEntry)
        return undefined
      }
    }
    return false
  }

  function restoreCommittedContext(options?: { skipLoginRecovery?: boolean; loginHref?: string }): void {
    nextNavigation()
    const committed = router.currentRoute.value
    const context = useRouteContextStore()
    context.invalidate()
    context.destination = committed.fullPath
    const scope = parsePortalScope(committed.path)
    if (scope && !committed.meta.public && useAuthStore().token) {
      void context.resolve(scope, true, { warmDashboard: committed.name === 'dashboard' })
    } else if (committed !== START_LOCATION && !committed.meta.public && !useAuthStore().token) {
      const dest = validPortalNext(committed.fullPath)
      if (!options?.skipLoginRecovery && dest) {
        rememberPortalNext(dest)
      }
      useAuthStore().setClusterName(null)
      const fallbackTarget = dest
        ? { name: 'login' as const, query: { returnTo: dest } }
        : { name: 'login' as const }
      const loginHref = options?.loginHref || router.resolve(fallbackTarget).href || '/login'
      if (!options?.skipLoginRecovery && recoverNavigation(loginHref, { replace: true })) {
        return
      }
      context.setSettled(
        'error',
        'Your session has expired. Reload the page to sign in again.',
        () => {
          if (typeof window !== 'undefined' && typeof window.location?.replace === 'function') {
            window.location.replace(loginHref)
          }
        },
      )
    } else {
      useAuthStore().setClusterName(null)
    }
  }

  // Context resolution precedes lazy component loading. A failed import or
  // later guard rejection must restore the route Vue actually kept. Ignore
  // failures from superseded navigations so they cannot undo newer context.
  router.onError((error, to) => {
    if (attempts.get(to) !== navigation) return
    let attemptedLoginRecovery = false
    let failedLoginHref: string | undefined
    if (to.name === 'login') {
      failedLoginHref = router.resolve(to).href || to.fullPath
    }
    if (isChunkLoadError(error)) {
      const href = failedLoginHref ?? (router.resolve(to).href || to.fullPath)
      if (to.name === 'login') attemptedLoginRecovery = true
      if (recoverNavigation(href, { replace: to.name === 'login' })) return
    }
    restoreCommittedContext({ skipLoginRecovery: attemptedLoginRecovery, loginHref: failedLoginHref })
  })
  // Vue Router skips guards when the user returns to the already-current URL
  // while another navigation is pending. Cancel that pending authority read too.
  router.afterEach((to, _from, failure) => {
    const committedScope = parsePortalScope(to.path)
    if (!failure && committedScope && useRouteContextStore().state === 'ready') {
      rememberLandingScope(useAuthStore().user, committedScope)
    }
    // Unscoped destinations have no context resolver to hold the loading
    // gate. Release it only after the route commits, so an outgoing login
    // page cannot remount and redirect back to landing in the meantime.
    if (!failure && !committedScope) {
      useRouteContextStore().invalidate()
      return
    }
    if (isNavigationFailure(failure, NavigationFailureType.aborted) && attempts.get(to) === navigation) {
      restoreCommittedContext()
      return
    }
    if (!isNavigationFailure(failure, NavigationFailureType.duplicated)) return
    const context = useRouteContextStore()
    if (context.state !== 'loading' && context.destination === to.fullPath) return
    const scope = parsePortalScope(to.path)
    if (to.name === 'workspace-chooser' && scope?.orgUUID && !to.meta.public) {
      context.invalidate()
      context.destination = to.fullPath
      runOrganizationEntry(scope.orgUUID, to.query.preparing === '1', to.fullPath)
      return
    }
    nextNavigation()
    context.invalidate()
    context.destination = to.fullPath
    if (scope && !to.meta.public) void context.resolve(scope, true, { warmDashboard: to.name === 'dashboard' })
  })
  router.beforeEach(async (to) => {
    // Old settings entry links retain the workspace in the committed URL.
    // A cold org-only entry opens organization settings; never infer an
    // operating workspace from another tab's persisted selection.
    if (to.meta.workspaceSettingsEntry) {
      const committed = parsePortalScope(router.currentRoute.value.path)
      const workspace = committed?.orgUUID === to.params.orgID ? committed.workspaceUUID : null
      return {
        path: workspace
          ? `/${to.params.orgID}/${workspace}/settings/workspaces`
          : `/${to.params.orgID}/settings/organizations`,
        query: to.query,
        hash: to.hash,
      }
    }
    const attempt = nextNavigation()
    attempts.set(to, attempt)
    const current = () => attempt === navigation
    const context = useRouteContextStore()
    context.destination = to.fullPath
    const scope = parsePortalScope(to.path)
    // Moving between management sections has no tenant scope to resolve.
    // Raising the loading gate would unmount the management shell on every
    // section change; keep it mounted. The checks below still run.
    const retainManagementView = to.meta.management && router.currentRoute.value.meta.management
      && context.state !== 'loading'
    if (!retainManagementView && (to.meta.public || !scope || context.state !== 'ready' ||
      scope.orgUUID !== context.target?.orgUUID || scope.workspaceUUID !== context.target?.workspaceUUID)) {
      context.invalidate()
      if (!to.meta.public) {
        context.state = 'loading'
        if (to.name === 'workspace-chooser') {
          context.loadingLabel = to.query.preparing === '1' ? 'Preparing workspace…' : 'Loading workspace…'
        }
      }
    }
    const tenant = useTenantStore()
    tenant.routeManaged = true
    const auth = useAuthStore()
    if (!to.meta.public) {
      // A hard refresh restores the portal bearer synchronously from storage,
      // but it may have expired and is refreshed asynchronously. Wait for
      // that check before mounting authenticated routes.
      await auth.detectAuthMode()
      if (!current()) return false
      // A bearer authenticates the portal caller; a cluster target is selected
      // separately by the workspace control and is intentionally empty on
      // organization-only routes.
      if (!auth.token) {
        rememberPortalNext(to.fullPath)
        return { name: 'login', query: { returnTo: to.fullPath } }
      }
    }
    // Management routes: confirm access before the shell mounts. Anyone else
    // is sent to landing, so the area never renders or fetches for them.
    if (to.meta.management) {
      const management = useManagementStore()
      const ok = management.isManager === null ? await management.checkAccess() : management.isManager
      if (!current()) return false
      if (!ok) return { name: 'landing' }
    }
    if (to.name === 'landing') {
      context.invalidate()
      context.state = 'loading'
      try {
        await tenant.fetchOrgs()
        if (!current()) return false
        if (tenant.orgLoadState !== 'ready') return { name: 'organizations' }
        // Resume the last visited scope only after rechecking membership.
        // Active state supports existing sessions; the per-account preference
        // also survives the identity reset on sign-out and subsequent sign-in.
        const remembered = tenant.orgUUID
          ? { orgUUID: tenant.orgUUID, workspaceUUID: tenant.workspaceUUID }
          : readLandingScope(auth.user)
        const rememberedOrg = tenant.orgs.find((item) => item.uuid === remembered?.orgUUID)
        const org = rememberedOrg ?? (tenant.orgs.length === 1 ? tenant.orgs[0] : null)
        if (!org) return { name: 'organizations' }
        await tenant.fetchWorkspaces(org.uuid, { selectDefault: false })
        if (!current()) return false
        const list = tenant.workspaceLoadStateByOrg[org.uuid] === 'ready' ? tenant.workspacesByOrg[org.uuid] ?? [] : []
        const workspace = preferredWorkspace(list, readOrganizationWorkspace(auth.user, org.uuid) ?? (rememberedOrg ? remembered?.workspaceUUID ?? null : null))
        return workspace ? scopedPath('/', { orgUUID: org.uuid, workspaceUUID: workspace.uuid }) : `/${org.uuid}/workspaces`
      } catch {
        if (!current()) return false
        return { name: 'organizations' }
      }
    }
    if (to.name === 'workspace-chooser' && scope?.orgUUID && !to.meta.public) {
      return await resolveOrganizationEntry(
        scope.orgUUID,
        current,
        authSessionRevision(),
        to.query.preparing === '1',
        to.fullPath,
      )
    }
    if (scope && !to.meta.public) {
      if (scope.workspaceUUID && to.name === 'addon' && typeof to.params.addon === 'string' && !isOrganizationAddon(to.params.addon) && typeof document !== 'undefined') {
        preloadAddonScript(to.params.addon)
      }
      return await context.resolve(scope, false, { warmDashboard: to.name === 'dashboard' }) && current()
        ? undefined
        : false
    }
    // Unscoped destinations release their loading gate in afterEach.
  })
}
