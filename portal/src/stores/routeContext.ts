import { defineStore } from 'pinia'
import { ref, watch } from 'vue'
import { authFetch } from '@/auth/session'
import { authSessionRevision } from '@/auth/token'
import { catalogURL, type AddonObject } from '@/lib/extensionsApi'
import { organizationRow, organizationsURL, statusMessage, workspaceRow, workspacesURL } from '@/lib/tenancyApi'
import { useAddonsStore } from './addons'
import { useAgentsOverlayStore } from './agentsOverlay'
import { useAuthStore } from './auth'
import { useTenantStore } from './tenant'
import { parsePortalScope, type NavigationScope } from '@/portalkit/navigation'
import { readDestination } from '@/router/readDestination'

const DASHBOARD_WARM_TIMEOUT_MS = 1500

export const useRouteContextStore = defineStore('route-context', () => {
  const state = ref<'idle' | 'loading' | 'ready' | 'unavailable' | 'pending' | 'error'>('idle')
  const message = ref('')
  const loadingLabel = ref('')
  const destination = ref('')
  const generation = ref(0)
  const target = ref<NavigationScope | null>(null)
  let identity = ''
  let retryHandler: (() => Promise<void> | void) | null = null
  const auth = useAuthStore()
  const tenant = useTenantStore()
  const addons = useAddonsStore()
  const overlay = useAgentsOverlayStore()

  // Clear authority synchronously on logout/account changes, before another
  // route or an old response can reuse the previous identity's metadata.
  watch(() => JSON.stringify(auth.user), () => {
    invalidate()
    addons.clear()
    tenant.resetForIdentity()
    auth.setClusterName(null)
  }, { flush: 'sync' })

  function blocksRoute(path: string, publicRoute: boolean): boolean {
    if (state.value === 'loading') return true
    const scope = parsePortalScope(path)
    // Resolving finishes before the router commits the destination. Do not
    // remount an outgoing login page (which redirects) or resource in that gap.
    if (target.value && (!scope || scope.orgUUID !== target.value.orgUUID || scope.workspaceUUID !== target.value.workspaceUUID)) return true
    if (!scope || publicRoute) return false
    return state.value !== 'ready' || scope.orgUUID !== tenant.orgUUID || scope.workspaceUUID !== tenant.workspaceUUID
  }

  function invalidate(): void {
    generation.value++
    identity = ''
    target.value = null
    state.value = 'idle'
    message.value = ''
    loadingLabel.value = ''
    retryHandler = null
  }

  function setSettled(
    nextState: 'unavailable' | 'pending' | 'error',
    nextMessage: string,
    onRetry?: () => Promise<void> | void,
  ): void {
    state.value = nextState
    message.value = nextMessage
    loadingLabel.value = ''
    retryHandler = onRetry ?? null
  }

  function retry(): void {
    if (retryHandler) {
      void retryHandler()
      return
    }
    if (target.value) void resolve(target.value, true)
  }

  async function warmDashboardContext(current: () => boolean, session: number): Promise<boolean> {
    let timeoutId: ReturnType<typeof setTimeout> | undefined
    try {
      overlay.markHomeWarmed()
      await Promise.race([
        Promise.all([overlay.loadAgents(), overlay.loadHomeModels()]),
        new Promise<void>((resolveTimer) => {
          timeoutId = setTimeout(resolveTimer, DASHBOARD_WARM_TIMEOUT_MS)
        }),
      ])
    } finally {
      if (timeoutId !== undefined) clearTimeout(timeoutId)
    }
    if (!current() || session !== authSessionRevision()) {
      overlay.consumeHomeWarm()
      return false
    }
    return true
  }

  async function resolve(
    scope: NavigationScope,
    force = false,
    options?: { warmDashboard?: boolean },
  ): Promise<boolean> {
    tenant.routeManaged = true
    const key = JSON.stringify([scope.orgUUID, scope.workspaceUUID, auth.user])
    const wantedScope = scope.workspaceUUID ? `${scope.orgUUID}:${scope.workspaceUUID}` : ''
    const needsWorkspaceCatalog = Boolean(
      scope.workspaceUUID && !scope.workspaceUUID.startsWith('addon-') && tenant.activeWorkspace?.type !== 'Addon',
    )
    const catalogSettled = !needsWorkspaceCatalog || (addons.scope === wantedScope && (addons.loaded || Boolean(addons.error)))
    if (!force && key === identity && state.value === 'ready' && catalogSettled) {
      if (options?.warmDashboard && overlay.available && (!overlay.agentsLoaded || !overlay.homeModelsAttempted)) {
        const revision = ++generation.value
        const session = authSessionRevision()
        return warmDashboardContext(() => revision === generation.value, session)
      }
      return true
    }
    const revision = ++generation.value
    const session = authSessionRevision()
    target.value = scope
    state.value = 'loading'
    message.value = ''
    loadingLabel.value = ''
    retryHandler = null
    auth.setClusterName(null)
    const current = () => revision === generation.value
    try {
      const orgUUID = scope.orgUUID!
      const workspaceUUID = scope.workspaceUUID
      const shouldPrefetchCatalog = Boolean(workspaceUUID && !workspaceUUID.startsWith('addon-'))
      const [orgRes, wsRes, _self, catalogRes] = await Promise.all([
        readDestination(() => authFetch(organizationsURL(orgUUID)), current),
        workspaceUUID
          ? readDestination(() => authFetch(workspacesURL(orgUUID, workspaceUUID)), current)
          : Promise.resolve(null),
        auth.fetchSelf().catch(() => {}),
        shouldPrefetchCatalog
          ? readDestination(() => authFetch(catalogURL(orgUUID, workspaceUUID!)), current).catch(() => null)
          : Promise.resolve(null),
      ])
      if (!current() || session !== authSessionRevision()) return false
      const failed = [orgRes, wsRes].find((response) => response && !response.ok)
      if (failed) {
        addons.clear()
        state.value = [401, 403, 404].includes(failed.status) ? 'unavailable' : 'error'
        message.value = state.value === 'unavailable'
          ? `This ${scope.workspaceUUID ? 'workspace' : 'organization'} is unavailable or you don’t have access.`
          : 'Unable to verify this destination. Try again.'
        return true
      }
      const org = organizationRow(await orgRes!.json())
      const workspace = wsRes ? workspaceRow(await wsRes.json(), orgUUID) : null
      if (!current() || session !== authSessionRevision()) return false
      if (org.uuid !== orgUUID || (workspace && workspace.uuid !== workspaceUUID)) {
        throw new Error('Context response does not match the requested destination')
      }
      tenant.activateRouteContext(org, workspace)
      if (workspace && !workspace.clusterName) {
        addons.clear()
        state.value = 'pending'
        message.value = 'This workspace is still provisioning. Retry when its control plane is ready.'
        return true
      }
      auth.setClusterName(workspace?.clusterName ?? null)

      if (!workspace || workspace.type === 'Addon') {
        addons.clear()
      } else if (catalogRes && catalogRes.ok) {
        try {
          const list = (await catalogRes.json()) as { items?: AddonObject[] }
          if (!current() || session !== authSessionRevision()) return false
          addons.commitCatalog(orgUUID, workspace.uuid, list.items ?? [])
        } catch {
          if (!current() || session !== authSessionRevision()) return false
          if (!(addons.loaded && addons.scope === wantedScope)) {
            addons.commitError(orgUUID, workspace.uuid, 'Could not load add-ons.')
          }
        }
      } else if (!(addons.loaded && addons.scope === wantedScope)) {
        const msg = catalogRes
          ? ((await statusMessage(catalogRes).catch(() => '')) || `Could not load add-ons (HTTP ${catalogRes.status}).`)
          : 'Could not load add-ons.'
        if (!current() || session !== authSessionRevision()) return false
        addons.commitError(orgUUID, workspace.uuid, msg)
      }

      if (options?.warmDashboard && workspace && workspace.type !== 'Addon' && workspace.clusterName && overlay.available) {
        const stillCurrent = await warmDashboardContext(current, session)
        if (!stillCurrent) return false
      }

      identity = key
      state.value = 'ready'
      return true
    } catch {
      if (!current() || session !== authSessionRevision()) return false
      addons.clear()
      state.value = 'error'
      message.value = 'Unable to verify this destination. Check your connection and try again.'
      return true
    }
  }

  return { state, message, loadingLabel, destination, generation, target, resolve, invalidate, setSettled, retry, blocksRoute }
})
