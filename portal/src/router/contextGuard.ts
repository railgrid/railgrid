import { isNavigationFailure, NavigationFailureType, type Router, type RouteLocationNormalized } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'
import { useRouteContextStore } from '@/stores/routeContext'
import { useManagementStore } from '@/stores/management'
import { isOrganizationAddon, preloadAddonScript } from '@/addons/addonScript'
import { parsePortalScope, scopedPath } from '@/portalkit/navigation'
import { preferredWorkspace } from './workspaceEntry'
import { rememberPortalNext } from '@/auth/portalNext'
import { readLandingScope, rememberLandingScope, readOrganizationWorkspace } from './landingPreference'

export function installContextGuard(router: Router): void {
  let navigation = 0
  const attempts = new WeakMap<RouteLocationNormalized, number>()

  function restoreCommittedContext(): void {
    navigation++
    const committed = router.currentRoute.value
    const context = useRouteContextStore()
    context.invalidate()
    context.destination = committed.fullPath
    const scope = parsePortalScope(committed.path)
    if (scope && !committed.meta.public && useAuthStore().token) {
      void context.resolve(scope, true, { warmDashboard: committed.name === 'dashboard' })
    }
    else useAuthStore().setClusterName(null)
  }

  // Context resolution precedes lazy component loading. A failed import or
  // later guard rejection must restore the route Vue actually kept. Ignore
  // failures from superseded navigations so they cannot undo newer context.
  router.onError((_error, to) => {
    if (attempts.get(to) === navigation) restoreCommittedContext()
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
    navigation++
    context.invalidate()
    context.destination = to.fullPath
    const scope = parsePortalScope(to.path)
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
    const attempt = ++navigation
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
      if (!to.meta.public) context.state = 'loading'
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
