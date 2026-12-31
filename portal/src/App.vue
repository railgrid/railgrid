<script setup lang="ts">
import { gettingStartedFocused } from '@/composables/gettingStartedFocus'
import RouteContextState from '@/components/RouteContextState.vue'
import { useRouteContextStore } from '@/stores/routeContext'
import { rememberPortalNext, validPortalNext } from '@/auth/portalNext'
import { parsePortalScope, portalRoutePath } from '@/portalkit/navigation'
import { computed, onMounted, onUnmounted, ref, watch, watchEffect } from 'vue'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'
import { useRoute, useRouter } from 'vue-router'
import { SESSION_EXPIRED_EVENT, resetSessionExpired } from '@/auth/session'
import { STORAGE_KEYS } from '@/lib/constants'
import { recoverFromChunkError } from '@/router/chunkRecovery'
import { setAddonsRelease } from '@/addons/addonScript'
import { loadConsoleRelease } from '@/lib/api'
import { useLayoutInsets } from '@/composables/useLayoutInsets'
import { toastRightOffsetCss, toastTopOffsetPx } from '@/composables/useToastBottomOffset'
import ControlPlaneProvisioning from '@/components/ControlPlaneProvisioning.vue'
import PkConfirmDialog from '@/portalkit/ConfirmDialog.vue'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import ToastHost from '@/portalkit/ToastHost.vue'
import TerminalDock from '@/components/TerminalDock.vue'
import AgentsOverlay from '@/components/AgentsOverlay.vue'
import AddonDocks from '@/components/AddonDocks.vue'

const routeContext = useRouteContextStore()

const auth = useAuthStore()
const tenant = useTenantStore()
const layoutInsets = useLayoutInsets()
const route = useRoute()
const isPublicRoute = computed(() => Boolean(route.meta.public))
const isPublicShareRoute = computed(() => Boolean(route.meta.publicShare))
const isWorkspaceRoute = computed(() => Boolean(parsePortalScope(route.path)?.workspaceUUID))
const scopeBlocked = computed(() => routeContext.blocksRoute(route.path, isPublicRoute.value))
const scopeKey = computed(() => `${route.params.orgID ?? ''}:${route.params.workspaceID ?? ''}`)
const router = useRouter()
const routerReady = ref(false)

// A portal bearer authenticates the caller; auth.clusterName is only the
// current workspace's kcp cluster target. Organization-only screens therefore
// remain authenticated while the target is intentionally empty.
const hasPortalSession = computed(() => !!auth.token)

// Keep an already-visible chooser mounted behind the loading screen. Its
// navigation handler needs to receive the rejection when opening a workspace
// fails. Remounting it starts its automatic workspace selection over again.
const mountedChooserPath = computed<string | null>((previous) => {
  if (route.name !== 'workspace-chooser' || !hasPortalSession.value) return null
  return !scopeBlocked.value || previous === route.path ? route.path : null
})

// First-login takeover: while the hub is still provisioning the user's
// personal org + first workspace, tenant.bootstrap() keeps bootstrapState
// at 'provisioning' and we cover the whole app with the "creating control
// plane" screen. Returning users (cached selection) flip straight to
// 'ready' inside bootstrap(), so this never flashes for them.
const showProvisioning = computed(
  () => !isPublicRoute.value && hasPortalSession.value && tenant.bootstrapState === 'provisioning',
)

// TenantSettingsPage and the organization chooser own their contextual error
// surfaces. Other routes still need a shell-level destination for a tenant
// operation failure, so keep one inline notification as the cross-route
// fallback rather than turning store errors into duplicate toasts.
const showTenantErrorInline = computed(() => {
  if (isPublicRoute.value || !hasPortalSession.value || !tenant.error) return false
  const path = portalRoutePath(route.path)
  return route.name !== 'onboarding' && path !== '/workspaces' && !path.startsWith('/settings') && !path.startsWith('/organizations')
})

// ToastHost teleports its visual stack to <body>, outside AppLayout's DOM
// subtree. Publish the shell clearance at the document root so top-right
// notifications clear a top- or right-docked navigation bar and the
// expanded desktop AgentsOverlay panel.
const suppressShellChromeOffsets = computed(() => isPublicRoute.value || gettingStartedFocused.value || scopeBlocked.value || showProvisioning.value)
const toastTopOffset = computed(() => `${toastTopOffsetPx(
  suppressShellChromeOffsets.value ? '0px' : (layoutInsets.navigationTop ?? '0px'),
)}px`)
const toastRightOffset = computed(() => toastRightOffsetCss(
  suppressShellChromeOffsets.value ? '0px' : layoutInsets.right,
))

watchEffect(() => {
  if (typeof document === 'undefined') return
  document.documentElement.style.setProperty('--k-toast-top-offset', toastTopOffset.value)
  document.documentElement.style.setProperty('--k-toast-right-offset', toastRightOffset.value)
})

// A dead session (401) is detected inside @/auth/session, which does not
// import the router. It signals here instead; the shell owns the logout +
// redirect.
// `replace`, not `push`, so Back doesn't return to the page that just
// failed to authenticate.
function replaceWithLogin(destination: string | null) {
  const next = validPortalNext(destination)
  const loginTarget = next
    ? { name: 'login' as const, query: { returnTo: next } }
    : { name: 'login' as const }
  void router.replace(loginTarget).catch(() => {
    const href = router.resolve(loginTarget).href || '/login'
    recoverFromChunkError(href, { replace: true })
  })
}

function onSessionExpired() {
  const rawDestination = routeContext.destination || route.fullPath
  if (isPublicShareRoute.value && (!rawDestination || rawDestination.startsWith('/s/'))) {
    resetSessionExpired()
    return
  }
  if (route.name === 'login' || route.name === 'auth-callback' || route.name === 'join-invite') {
    auth.logout()
    resetSessionExpired()
    return
  }
  const destination = validPortalNext(routeContext.destination) ?? validPortalNext(route.fullPath)
  if (destination) rememberPortalNext(destination)
  routeContext.invalidate()
  auth.logout()
  replaceWithLogin(destination)
}

function onStorage(event: StorageEvent) {
  if (event.storageArea && event.storageArea !== localStorage) return
  if (event.key !== null && event.key !== STORAGE_KEYS.auth) return
  if (isPublicShareRoute.value) return

  const destination = validPortalNext(routeContext.destination) ?? validPortalNext(route.fullPath)
  const change = auth.syncFromStorage({ preserveCluster: true })
  if (change === 'signed-out' && !isPublicRoute.value) {
    if (destination) rememberPortalNext(destination)
    routeContext.invalidate()
    replaceWithLogin(destination)
  } else if (change === 'account-changed' && !isPublicRoute.value) {
    void router.replace('/').catch(() => {
      recoverFromChunkError('/', { replace: true })
    })
  }
}

function syncDocumentVisibility() {
  if (typeof document === 'undefined') return
  document.documentElement.classList.toggle('is-tab-hidden', Boolean(document.hidden))
}

onMounted(async () => {
  syncDocumentVisibility()
  document.addEventListener('visibilitychange', syncDocumentVisibility)
  window.addEventListener(SESSION_EXPIRED_EVENT, onSessionExpired)
  window.addEventListener('storage', onStorage)
  await router.isReady()
  routerReady.value = true
  if (!isPublicShareRoute.value) {
    await auth.detectAuthMode()
  } else {
    void loadConsoleRelease().then(setAddonsRelease)
  }
})

onUnmounted(() => {
  document.removeEventListener('visibilitychange', syncDocumentVisibility)
  window.removeEventListener(SESSION_EXPIRED_EVENT, onSessionExpired)
  window.removeEventListener('storage', onStorage)
  if (typeof document !== 'undefined') {
    document.documentElement.classList.remove('is-tab-hidden')
    document.documentElement.style.removeProperty('--k-toast-top-offset')
    document.documentElement.style.removeProperty('--k-toast-right-offset')
  }
})

// Tenant errors belong to the route that initiated the operation. Clear them
// as navigation leaves that context so a failed settings mutation cannot
// reappear later as a shell announcement on an unrelated destination.
watch(
  () => route.fullPath,
  (path, previousPath) => {
    if (path !== previousPath) tenant.clearError()
  },
)

// Tenant → auth bridge: the shell's workspace switcher changes the active
// workspace in the tenant store, but requests to `/clusters/{cluster}` are
// built from auth.clusterName. Mirror activeWorkspace.clusterName →
// auth.clusterName so workspace-scoped pages retarget the new cluster.
// The hub omits clusterName until the workspace reports Ready. Keep the
// retained login cluster during the initial async hydration (this watcher is
// intentionally not immediate), but clear it as soon as an explicit org-only
// selection leaves no active workspace. This prevents workspace-scoped pages
// from continuing to target the previous org's cluster.
watch(
  () => tenant.activeWorkspace?.clusterName,
  (cluster) => {
    auth.setClusterName(cluster ?? null)
  },
  { flush: 'sync' },
)

// A persisted organization-only selection starts with no activeWorkspace, so
// the bridge above has no value transition to observe on a hard refresh. Once
// bootstrap begins hydrating that authority boundary (or reports an error),
// clear any login-time cluster target; a workspace-scoped route must never
// continue using the previous organization's cluster in the meantime.
watch(
  () => [tenant.orgUUID, tenant.workspaceMode, tenant.workspaceSelectionHydrated, tenant.workspaceLoadState] as const,
  ([, mode, hydrated]) => {
    if (mode === 'organization' || hydrated) {
      auth.setClusterName(tenant.activeWorkspace?.clusterName ?? null)
    }
  },
)
</script>

<template>
  <div class="railgrid-workspace-viewport">
    <Transition name="route-gate">
      <RouteContextState v-if="scopeBlocked" />
    </Transition>
    <router-view v-slot="{ Component }">
      <component v-if="mountedChooserPath" :is="Component" :key="mountedChooserPath" v-show="!scopeBlocked" />
      <component v-else-if="!scopeBlocked" :is="Component" :key="scopeKey" />
    </router-view>
  </div>
  <InlineNotification
    v-if="tenant.error && showTenantErrorInline"
    class="pointer-events-auto fixed inset-x-4 top-4 z-(--k-layer-toast) mx-auto max-w-[720px] shadow-xl"
    tone="error"
    title="Tenant operation failed"
    :message="tenant.error ?? ''"
    announce="assertive"
  />
  <ControlPlaneProvisioning v-if="showProvisioning" :attempts="tenant.bootstrapAttempts" />
  <!-- One dock for the whole portal, outside the routed page: a terminal an
       add-on's page opened stays open while the user moves on. -->
  <TerminalDock v-if="routerReady && hasPortalSession && !isPublicRoute" v-show="isWorkspaceRoute && !scopeBlocked && !showProvisioning" />
  <!-- The Agents panel stays mounted across non-workspace routes and loading
       gates so a brief visit to /organizations collapses and hides it without
       dropping active streams or drafts; switching org/workspace still detaches it. -->
  <AgentsOverlay
    v-if="routerReady && hasPortalSession && !isPublicRoute"
    :workspace-route="isWorkspaceRoute"
    :suspended="scopeBlocked || showProvisioning"
  />
  <!-- Add-ons with a dock (spec.ui.dock) draw over every page of a workspace
       that bound them, and stay while the user moves on. -->
  <AddonDocks v-if="routerReady && hasPortalSession && !isPublicRoute && isWorkspaceRoute && !scopeBlocked && !showProvisioning" />
  <PkConfirmDialog />
  <ToastHost owner="primary" />
</template>

<style scoped>
.route-gate-leave-active {
  transition: opacity 180ms ease-out;
  pointer-events: none;
}
.route-gate-leave-to {
  opacity: 0;
}
@media (prefers-reduced-motion: reduce) {
  .route-gate-leave-active {
    transition: none;
  }
}
</style>
