<script setup lang="ts">
import { gettingStartedFocused } from '@/composables/gettingStartedFocus'
import { useAgentOverlayStore } from '@/stores/agentOverlay'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { ref, onMounted, onUnmounted, computed, watch, watchEffect, nextTick } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useTerminalSessionsStore } from '@/stores/terminalSessions'
import { useTenantStore } from '@/stores/tenant'
import { useSidebarExpansion } from '@/composables/useSidebarExpansion'
import { useNavigationDock } from '@/composables/useNavigationDock'
import {
  filteredNavChildren,
  matchesNavFilter,
  normalizeNavFilterQuery,
  shouldHandleQuickSearchShortcut,
} from '@/composables/navFilter'
import { useDelayedLoading } from '@/portalkit/useDelayedLoading'
import CliQuickstartModal from '@/components/CliQuickstartModal.vue'
import HelpSupportModal from '@/components/HelpSupportModal.vue'
import CommandBar from '@/components/CommandBar.vue'
import AccountAccessMenu from '@/components/AccountAccessMenu.vue'
import ProviderNavOverflow from '@/components/ProviderNavOverflow.vue'
import WorkspaceSwitcher from '@/components/WorkspaceSwitcher.vue'
import FirstWorkspaceWizard from '@/components/FirstWorkspaceWizard.vue'
import { Hexagon, Home, MessageSquare, GripHorizontal, GripVertical, Puzzle, Settings, PanelLeftClose, PanelLeftOpen, ChevronRight, CircleHelp, Loader2, RefreshCw, CircleAlert, Search, X, Command } from 'lucide-vue-next'
import { useProvidersStore } from '@/stores/providers'
import { useAdminStore } from '@/stores/admin'
import { useThreadsStore } from '@/stores/threads'
import { useCommandBarStore } from '@/stores/commandBar'
import {
  flattenProviderItems,
  hasActiveNavRoute,
  isActiveRoute,
  isProviderItemActive as isProviderNavItemActive,
  type HorizontalSection,
  type NavItem,
  type ProviderRouteItem,
} from '@/lib/shellNavigation'

const { scopePath, routePath } = useScopedNavigation()

const auth = useAuthStore()
const terminalStore = useTerminalSessionsStore()
const providersStore = useProvidersStore()
const tenantStore = useTenantStore()
const adminStore = useAdminStore()
const commandBar = useCommandBarStore()

// Probe platform-admin access once so the account menu can show the /bonkers entry
// only to allowlisted identities. Non-admins get a single quiet 403 and the
// menu item stays hidden.
onMounted(() => { void adminStore.checkAccess() })
const layoutProps = defineProps<{ fullBleed?: boolean }>()

const router = useRouter()
const route = useRoute()

// Empty-org guard: when the active org has zero workspaces (after fetch
// completes), every workspace-scoped page would try to query a cluster
// that doesn't exist. Replace the slot with the create-workspace wizard
// instead. Pages that don't need a workspace — the settings page
// and the providers catalog — render normally so the user keeps a
// non-blocked path to manage orgs/workspaces.
//
// workspacesByOrg[uuid] is undefined while the initial fetch is in
// flight; we only show the wizard once it lands as an empty array, so
// the UI doesn't flash the wizard between an org switch and the fetch
// resolving.
const showWorkspaceWizard = computed(() => {
  if (!auth.token) return false
  const orgUUID = tenantStore.orgUUID
  if (!orgUUID) return false
  const list = tenantStore.workspacesByOrg[orgUUID]
  const activeWorkspace = tenantStore.activeWorkspace
  if (activeWorkspace?.clusterName) return false
  if (!tenantStore.workspaceSelectionHydrated) return false
  if (!list || list.some((workspace) => !workspace.deletionRequestedAt)) return false
  const path = routePath.value
  if (path === '/workspaces' || path === '/settings' || path.startsWith('/settings/')) return false
  if (path === '/providers') return false
  if (path === '/organizations' || path.startsWith('/organizations/')) return false
  return true
})

// Do not mount workspace-scoped content against a selected workspace whose
// kcp cluster is still provisioning (or whose backing row disappeared). The
// list guard avoids a hard-refresh flash while the persisted workspace is
// being hydrated; once the list arrives, readiness is authoritative.
const showWorkspacePending = computed(() => {
  const path = routePath.value
  if (path === '/workspaces' || path === '/settings' || path.startsWith('/settings/')) return false
  if (path === '/providers') return false
  if (path === '/organizations' || path.startsWith('/organizations/')) return false
  if (!auth.token) return false
  if (!tenantStore.workspaceSelectionHydrated) return true
  if (!tenantStore.workspaceUUID) return true
  return !tenantStore.activeWorkspaceUsable
})
const showWorkspacePendingIndicator = useDelayedLoading(showWorkspacePending)
const showWorkspacePendingContent = computed(() =>
  tenantStore.workspaceLoadState === 'error' || showWorkspacePendingIndicator.value,
)
const workspacePendingTitle = computed(() => {
  if (tenantStore.workspaceLoadState === 'error') return 'Workspace data is unavailable'
  if (!tenantStore.workspaceSelectionHydrated) return 'Loading workspace…'
  return 'Workspace is still provisioning'
})

// An explicit organization switch intentionally leaves workspaceUUID empty.
// Keep workspace-scoped routes from rendering against auth.clusterName's
// previous transport target while the user is in that org-only state. The
// settings and catalog surfaces are deliberately workspace-optional.
watchEffect(() => {
  if (!auth.token || !tenantStore.orgUUID || tenantStore.workspaceUUID) return
  const list = tenantStore.workspacesByOrg[tenantStore.orgUUID]
  if (!list || list.length === 0) return
  const path = routePath.value
  if (path === '/workspaces' || path === '/settings' || path.startsWith('/settings/') || path === '/providers' || path === '/organizations' || path.startsWith('/organizations/')) return
  void router.replace(`/${tenantStore.orgUUID}/workspaces`)
})

// Keep the routed slot suppressed for the whole navigation transition, but
// defer the explanatory shell so a fast workspace switch does not flash a
// status message. Watching the token (rather than only its boolean state)
// resets the timer for a newer switch that starts before an older navigation
// settles.
const WORKSPACE_TRANSITION_INDICATOR_DELAY_MS = 200
const showWorkspaceTransitionIndicator = ref(false)
let workspaceTransitionTimer: ReturnType<typeof setTimeout> | undefined

function clearWorkspaceTransitionTimer(): void {
  if (workspaceTransitionTimer === undefined) return
  clearTimeout(workspaceTransitionTimer)
  workspaceTransitionTimer = undefined
}

watch(
  () => tenantStore.workspaceTransitionToken,
  (token) => {
    clearWorkspaceTransitionTimer()
    showWorkspaceTransitionIndicator.value = false
    if (token === null) return
    workspaceTransitionTimer = setTimeout(() => {
      workspaceTransitionTimer = undefined
      if (tenantStore.workspaceTransitionToken === token) {
        showWorkspaceTransitionIndicator.value = true
      }
    }, WORKSPACE_TRANSITION_INDICATOR_DELAY_MS)
  },
  { immediate: true, flush: 'sync' },
)

onUnmounted(() => {
  clearWorkspaceTransitionTimer()
})

const mainPaddingBottom = computed(() => {
  if (!terminalStore.isVisible || terminalStore.sessions.length === 0) return undefined
  if (terminalStore.panelState.isFullscreen) return undefined
  const h = terminalStore.panelState.isMinimized ? 40 : terminalStore.panelState.height
  return `${h + 16}px`
})

const mainClass = computed(() => [
  'relative z-10 min-h-0 min-w-0 flex-1',
  {
    'railgrid-shell-main--chat-closing': assistantOverlay.sidePanelClosing,
    'railgrid-shell-main--chat-launcher': assistantOverlay.chatLauncherVisible,
  },
  layoutProps.fullBleed ? 'overflow-hidden p-0' : 'overflow-y-auto px-4 py-5 sm:px-8',
])

const assistantOverlay = useAgentOverlayStore()
const mainStyle = computed(() => {
  if (gettingStartedFocused.value) return undefined
  // Reserve chat space only in the content track; navigation owns the outer edge.
  const space = { marginRight: `${assistantOverlay.sidePanelWidth}px` }
  if (layoutProps.fullBleed) {
    return assistantOverlay.chatLauncherVisible && mainPaddingBottom.value
      ? { ...space, paddingBottom: mainPaddingBottom.value }
      : space
  }
  if (assistantOverlay.chatLauncherVisible) return { ...space, paddingBottom: `calc(${mainPaddingBottom.value || '0px'} + 64px)` }
  return { ...space, paddingBottom: mainPaddingBottom.value }
})

const slotClass = computed(() => [
  'relative z-10',
  // Single source of truth for page content width: every non-full-bleed page
  // renders in the SAME fluid full-width column so the layout doesn't shift
  // when navigating. Pages must NOT add their own mx-auto/max-w-* wrapper —
  // that reintroduces per-page width drift. Wide-screen density comes from
  // responsive grid columns inside each page, not from capping the column.
  // Full-bleed provider workbenches opt out and manage their own width.
  layoutProps.fullBleed ? 'h-full min-h-0' : 'w-full',
])

// Static destinations: Home sits ungrouped above Work and Workspace;
// Add-ons and Settings sit at the end of the Workspace section. The
// same items are shared by vertical, horizontal, and floating chrome.
const threadsStore = useThreadsStore()
const staticNavItems = computed<NavItem[]>(() => [
  { label: 'Home', to: scopePath('/'), icon: Home, exact: true },
  {
    label: 'Threads',
    to: scopePath('/threads'),
    icon: MessageSquare,
    exact: true,
    ...(threadsStore.badgeText ? { badge: threadsStore.badgeText, ariaLabel: `Threads, ${threadsStore.badgeCount} waiting` } : {}),
  },
])

const addonsNavItem = computed<NavItem>(() => ({ label: 'Add-ons', to: scopePath('/providers'), icon: Puzzle, exact: true }))
const settingsNavItem = computed<NavItem>(() => ({
  label: 'Settings',
  to: scopePath(tenantStore.workspaceUUID ? '/settings/workspaces' : '/settings/organizations'),
  icon: Settings,
  exact: false,
}))

// horizontalNavSections groups providers into Work and Workspace for the
// horizontal and floating docks and their ProviderNavOverflow menu.
const horizontalNavSections = computed<HorizontalSection[]>(() => {
  const sections: HorizontalSection[] = []
  sections.push({ key: 'static', label: null, icon: null, items: [...staticNavItems.value, addonsNavItem.value, settingsNavItem.value] })
  if (providersStore.workNavItems.length) {
    sections.push({
      key: 'work',
      label: 'Work',
      icon: null,
      items: flattenProviderItems(providersStore.workNavItems),
    })
  }
  if (providersStore.workspaceNavItems.length) {
    sections.push({
      key: 'workspace',
      label: 'Workspace',
      icon: null,
      items: flattenProviderItems(providersStore.workspaceNavItems),
    })
  }
  return sections
})

// Flat docks keep the platform destinations and the active provider family in
// the primary track. The overflow component owns the inactive provider menu,
// so this shell still has one source of truth for provider sections without
// turning every compact mode into a catalog wall.
const horizontalProviderSections = computed(() =>
  horizontalNavSections.value.filter((section) => section.key !== 'static'),
)

// Bind the browser route to the pure shell-navigation predicates. Keeping
// this adapter local makes the template concise while the matching rules can
// be exercised independently of Vue and router state.
const isActive = (path: string, exact = false) => isActiveRoute(route.path, path, exact)
const isProviderItemActive = (item: ProviderRouteItem) => isProviderNavItemActive(route.path, item)

function handleLogout() {
  auth.logout()
  router.push('/login')
}

function retryWorkspaceHydration() {
  if (!tenantStore.orgUUID) return
  void tenantStore.fetchWorkspaces(tenantStore.orgUUID, {
    selectDefault: tenantStore.workspaceMode !== 'organization',
  })
}

const showCliModal = ref(false)
const showHelpModal = ref(false)

// --- Collapsible + hover-to-expand sidebar rail ---
// The vertical dock defaults to a 56px icon rail so the canvas isn't taxed by
// a permanent label column. Hovering the unpinned rail temporarily expands it
// as an overlay (240px) without shifting the page; clicking the pin toggle
// locks it open and persists per browser.
const { sidebarExpanded, narrow, toggleSidebar, closeNarrowSidebar } = useSidebarExpansion()

const sidebarHovered = ref(false)
const sidebarFocused = ref(false)
const navFilterQuery = ref('')
const navFilterInputRef = ref<HTMLInputElement | null>(null)
const navFilterFocused = ref(false)
let hoverEnterTimer: ReturnType<typeof setTimeout> | undefined
let hoverLeaveTimer: ReturnType<typeof setTimeout> | undefined

const isPinnedDesktopSidebar = computed(() =>
  !narrow.value && sidebarExpanded.value,
)
const effectiveSidebarExpanded = computed(() =>
  sidebarExpanded.value || (!narrow.value && (sidebarHovered.value || sidebarFocused.value)),
)
const isHoverOverlay = computed(() =>
  !narrow.value && !sidebarExpanded.value && (sidebarHovered.value || sidebarFocused.value),
)
const isMacPlatform = typeof navigator !== 'undefined' && /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent)
const quickSearchShortcutLabel = isMacPlatform ? 'Cmd+K' : 'Ctrl+K'

function clearSidebarHoverTimers() {
  if (hoverEnterTimer !== undefined) {
    clearTimeout(hoverEnterTimer)
    hoverEnterTimer = undefined
  }
  if (hoverLeaveTimer !== undefined) {
    clearTimeout(hoverLeaveTimer)
    hoverLeaveTimer = undefined
  }
}

function resetSidebarHover() {
  clearSidebarHoverTimers()
  sidebarHovered.value = false
  sidebarFocused.value = false
}

function hasOpenSidebarPopover(): boolean {
  const aside = dockedRef.value
  if (!aside) return false
  if (aside.querySelector('[aria-expanded="true"][aria-haspopup]')) return true
  if (typeof document !== 'undefined' && document.querySelector('[role="dialog"][aria-modal="true"]')) return true
  return false
}

function collapseHoverIfIdle() {
  if (narrow.value || sidebarExpanded.value) return
  if (navFilterFocused.value || sidebarFocused.value || hasOpenSidebarPopover()) return
  if (dockedRef.value?.matches(':hover')) return
  sidebarHovered.value = false
}

function onSidebarMouseEnter() {
  if (narrow.value || sidebarExpanded.value) return
  if (hoverLeaveTimer !== undefined) {
    clearTimeout(hoverLeaveTimer)
    hoverLeaveTimer = undefined
  }
  if (sidebarHovered.value || hoverEnterTimer !== undefined) return
  hoverEnterTimer = setTimeout(() => {
    hoverEnterTimer = undefined
    sidebarHovered.value = true
  }, 90)
}

function onSidebarMouseLeave() {
  if (narrow.value || sidebarExpanded.value) return
  if (hoverEnterTimer !== undefined) {
    clearTimeout(hoverEnterTimer)
    hoverEnterTimer = undefined
  }
  if (navFilterFocused.value || sidebarFocused.value || hasOpenSidebarPopover()) return
  hoverLeaveTimer = setTimeout(() => {
    hoverLeaveTimer = undefined
    collapseHoverIfIdle()
  }, 150)
}

function onSidebarFocusIn(event: FocusEvent) {
  if (narrow.value || sidebarExpanded.value) return
  const target = event.target as HTMLElement | null
  if (!target) return
  let keyboardOrInput = target === navFilterInputRef.value
  if (!keyboardOrInput) {
    try {
      keyboardOrInput = target.matches(':focus-visible')
    } catch {
      keyboardOrInput = false
    }
  }
  if (keyboardOrInput) {
    sidebarFocused.value = true
  }
}

function onSidebarFocusOut(event: FocusEvent) {
  const next = event.relatedTarget as Node | null
  if (next && dockedRef.value?.contains(next)) return
  sidebarFocused.value = false
  if (hoverLeaveTimer !== undefined) clearTimeout(hoverLeaveTimer)
  hoverLeaveTimer = setTimeout(() => {
    hoverLeaveTimer = undefined
    collapseHoverIfIdle()
  }, 80)
}

function onNavFilterFocusOut() {
  navFilterFocused.value = false
  collapseHoverIfIdle()
}

watchEffect((onCleanup) => {
  if (typeof document === 'undefined' || !isHoverOverlay.value) return
  const scheduleCheck = () => {
    setTimeout(() => { collapseHoverIfIdle() }, 0)
  }
  document.addEventListener('pointerdown', scheduleCheck, true)
  document.addEventListener('click', scheduleCheck, true)
  document.addEventListener('keyup', scheduleCheck, true)
  onCleanup(() => {
    document.removeEventListener('pointerdown', scheduleCheck, true)
    document.removeEventListener('click', scheduleCheck, true)
    document.removeEventListener('keyup', scheduleCheck, true)
  })
})

async function openSidebarQuickSearch() {
  if (!effectiveSidebarExpanded.value) {
    if (narrow.value) toggleSidebar()
    else sidebarHovered.value = true
  }
  await nextTick()
  navFilterInputRef.value?.focus()
}

function onGlobalQuickSearchKeydown(event: KeyboardEvent) {
  if (!shouldHandleQuickSearchShortcut(event, {
    gettingStartedFocused: gettingStartedFocused.value,
    isVerticalDock: isVerticalDock.value,
    filterInputEl: navFilterInputRef.value,
  })) {
    return
  }
  event.preventDefault()
  if (commandBar.open) {
    commandBar.closeBar()
  } else {
    commandBar.openBar('shortcut')
  }
}

onMounted(() => {
  window.addEventListener('keydown', onGlobalQuickSearchKeydown)
})

onUnmounted(() => {
  clearSidebarHoverTimers()
  window.removeEventListener('keydown', onGlobalQuickSearchKeydown)
})

const {
  dockState,
  floatRef,
  dockedRef,
  isDragging,
  nearEdge,
  isVerticalDock,
  isHorizontalDock,
  showFloat,
  isDefaultFloat,
  hasCustomPos,
  floatStyle,
  layoutClass,
  layoutInsetsStyle,
  onDragStart,
  onDragHandleKeydown,
  resetDockPos,
} = useNavigationDock(computed(() => !narrow.value && sidebarExpanded.value), computed(() => gettingStartedFocused.value ? 0 : assistantOverlay.sidePanelWidth))

async function toggleSidebarAndFocus() {
  clearSidebarHoverTimers()
  if (sidebarExpanded.value) {
    sidebarHovered.value = false
  }
  toggleSidebar()
  await nextTick()
  if (document.activeElement === document.body) dockedRef.value?.querySelector<HTMLButtonElement>('.shell-sidebar-toggle')?.focus()
}
watch(() => route.fullPath, () => {
  if (narrow.value) closeNarrowSidebar()
  else if (!sidebarExpanded.value) {
    resetSidebarHover()
    navFilterQuery.value = ''
  }
})
watch(effectiveSidebarExpanded, (expanded) => {
  if (!expanded) navFilterQuery.value = ''
})

const dockHintId = 'railgrid-dock-hint'
const dockHintText = 'Drag to an edge · Shift+Arrow to dock · Enter to float'
const dockActionLabel = computed(() =>
  dockState.value.mode === 'float' ? 'Reset floating position' : 'Float navigation',
)

// --- Expandable provider sub-navigation (expanded sidebar only) ---
// Provider resource sub-pages start collapsed by default and open only when
// the user explicitly expands them (persisted per browser) or filters via
// Quick search.
const NAV_GROUPS_KEY = 'railgrid-nav-expanded-groups'

function browserStorage(): Storage | null {
  try {
    if (typeof window === 'undefined') return null
    return window.localStorage
  } catch {
    return null
  }
}

function loadExpandedGroups(): Record<string, boolean> {
  try {
    const storage = browserStorage()
    storage?.removeItem('railgrid-nav-collapsed-groups')
    const parsed: unknown = JSON.parse(storage?.getItem(NAV_GROUPS_KEY) || '{}')
    if (parsed && typeof parsed === 'object') return parsed as Record<string, boolean>
  } catch { /* ignore */ }
  return {}
}
const expandedGroups = ref<Record<string, boolean>>(loadExpandedGroups())
function toggleNavGroup(key: string) {
  expandedGroups.value = { ...expandedGroups.value, [key]: !expandedGroups.value[key] }
  try {
    browserStorage()?.setItem(NAV_GROUPS_KEY, JSON.stringify(expandedGroups.value))
  } catch { /* ignore unavailable or quota-limited storage */ }
}
function isNavGroupOpen(key: string, items?: ProviderRouteItem[]): boolean {
  if (activeNavFilterQuery.value) return true
  if (items && hasActiveNavRoute(route.path, items)) return true
  return Boolean(expandedGroups.value[key])
}
function isProviderRowHighlighted(item: ProviderRouteItem): boolean {
  if (isProviderItemActive(item)) return true
  if (!item.children?.length) return false
  if (!effectiveSidebarExpanded.value || !isNavGroupOpen('item:' + item.to, item.children)) {
    return hasActiveNavRoute(route.path, item.children)
  }
  return false
}
function navGroupPanelId(key: string): string {
  return `railgrid-nav-group-${key.replace(/[^a-zA-Z0-9_-]+/g, '-')}`
}

const activeNavFilterQuery = computed(() =>
  normalizeNavFilterQuery(navFilterQuery.value, effectiveSidebarExpanded.value),
)

const filteredWorkNavItems = computed(() => {
  const q = activeNavFilterQuery.value
  const items = providersStore.workNavItems
  if (!q) return items
  return items.filter((item) => matchesNavFilter(item, q))
})

const filteredWorkspaceProviderNavItems = computed(() => {
  const q = activeNavFilterQuery.value
  const items = providersStore.workspaceNavItems
  if (!q) return items
  return items.filter((item) => matchesNavFilter(item, q))
})

const filteredStaticNavItems = computed(() => {
  const q = activeNavFilterQuery.value
  if (!q) return staticNavItems.value
  return staticNavItems.value.filter((item) => item.label.toLowerCase().includes(q))
})

const showAddonsInFilter = computed(() => {
  const q = activeNavFilterQuery.value
  if (!q) return true
  return addonsNavItem.value.label.toLowerCase().includes(q)
})

const showSettingsInFilter = computed(() => {
  const q = activeNavFilterQuery.value
  if (!q) return true
  return settingsNavItem.value.label.toLowerCase().includes(q)
})

const showWorkspaceSection = computed(() =>
  filteredWorkspaceProviderNavItems.value.length > 0
  || showAddonsInFilter.value
  || showSettingsInFilter.value,
)

function filteredChildren(item: ProviderRouteItem): Array<{ to: string; label?: string }> {
  return filteredNavChildren(item as { label?: string; children?: Array<{ to: string; label?: string }> }, activeNavFilterQuery.value)
}

const hasAnyNavFilterMatches = computed(() =>
  filteredStaticNavItems.value.length > 0
  || filteredWorkNavItems.value.length > 0
  || showWorkspaceSection.value,
)

const providerBindingState = computed(() => providersStore.bindingsLoadState)
const providerBindingsStale = computed(() => providersStore.bindingsStale)
const providerBindingError = computed(() => providersStore.bindingsError)
const providerBindingLoading = computed(() => providerBindingState.value === 'loading')
const showProviderBindingLoading = useDelayedLoading(providerBindingLoading, 500)
// Retain navigation during quick refreshes without flashing a status notice.
// Staleness is expected while loading; surface it immediately once loading ends.
const providerBindingStatusVisible = computed(() =>
  showProviderBindingLoading.value
  || providerBindingState.value === 'error'
  || (providerBindingsStale.value && !providerBindingLoading.value),
)
const providerBindingRetryable = computed(() => providerBindingState.value === 'error')
const providerBindingStatusLabel = computed(() => {
  if (providerBindingState.value === 'loading') return 'Refreshing provider access'
  if (providerBindingsStale.value) return 'Provider access needs refresh'
  return 'Provider access unavailable'
})

async function retryProviderBindings(): Promise<void> {
  if (providerBindingState.value === 'loading') return
  try {
    await providersStore.refreshBindings()
  } catch {
    // The store owns the visible error state; the shell keeps the retry action
    // usable without creating an unhandled rejection.
  }
}

interface ContextStatus {
  label: string
  live: boolean
  visible: boolean
  dotClass: string
  textClass: string
}

// Refresh hydration is visually quiet: a persisted workspace ID with no loaded
// row is unknown, not Pending. Once the workspace list is authoritative, the
// shell names a confirmed provisioning or unavailable state. "Live" remains
// reserved for a selected workspace whose backing cluster is known to be usable.
const contextStatus = computed<ContextStatus>(() => {
  if (tenantStore.workspaceTransitioning) {
    return { label: 'Switching', live: false, visible: true, dotClass: 'bg-warning', textClass: 'text-warning' }
  }
  if (!tenantStore.orgUUID) {
    return { label: 'Choose organization', live: false, visible: true, dotClass: 'bg-text-secondary', textClass: 'text-text-secondary' }
  }
  if (tenantStore.workspaceMode === 'organization' || !tenantStore.workspaceUUID) {
    return { label: 'Organization', live: false, visible: false, dotClass: 'bg-accent', textClass: 'text-accent' }
  }
  if (tenantStore.workspaceLoadState === 'error') {
    return { label: 'Unavailable', live: false, visible: true, dotClass: 'bg-danger', textClass: 'text-danger' }
  }
  if (tenantStore.workspaceLoadState === 'idle' || tenantStore.workspaceLoadState === 'loading') {
    return { label: 'Loading workspace', live: false, visible: false, dotClass: 'bg-text-secondary', textClass: 'text-text-secondary' }
  }
  if (tenantStore.activeWorkspace?.clusterName) {
    return { label: 'Workspace live', live: true, visible: false, dotClass: 'bg-success live-dot', textClass: 'text-success' }
  }
  if (tenantStore.activeWorkspace) {
    return { label: 'Provisioning', live: false, visible: true, dotClass: 'bg-warning', textClass: 'text-warning' }
  }
  return { label: 'Unavailable', live: false, visible: true, dotClass: 'bg-danger', textClass: 'text-danger' }
})

// Dock state, pointer/keyboard movement, persistence, and layout-inset
// publication live in useNavigationDock so this component only composes the
// resulting state into its three visual shell variants.

</script>

<template>
  <div class="relative flex h-screen bg-surface" :class="layoutClass" :style="gettingStartedFocused ? undefined : layoutInsetsStyle">
    <span :id="dockHintId" class="sr-only">{{ dockHintText }}</span>
    <!-- Edge snap hint overlays -->
    <Transition name="fade">
      <div v-if="!gettingStartedFocused && nearEdge === 'left'" :class="sidebarExpanded ? 'w-60' : 'w-14'" class="absolute inset-y-0 left-0 z-[60] rounded-r-xl bg-accent/10 border-r border-accent/40" />
    </Transition>
    <Transition name="fade">
      <div v-if="!gettingStartedFocused && nearEdge === 'right'" :class="sidebarExpanded ? 'w-60' : 'w-14'" class="absolute inset-y-0 right-0 z-[60] rounded-l-xl bg-accent/10 border-l border-accent/40" />
    </Transition>
    <Transition name="fade">
      <div v-if="!gettingStartedFocused && nearEdge === 'top'" class="absolute inset-x-0 top-0 z-[60] h-11 rounded-b-xl bg-accent/10 border-b border-accent/40" />
    </Transition>
    <Transition name="fade">
      <div v-if="!gettingStartedFocused && nearEdge === 'bottom'" class="absolute inset-x-0 bottom-0 z-[60] h-11 rounded-t-xl bg-accent/10 border-t border-accent/40" />
    </Transition>

    <!-- VERTICAL SIDEBAR (left or right)
         When unpinned (or on narrow viewports), keep a static 56px rail spacer
         in flex flow and keep <aside> permanently out-of-flow (!absolute) so
         both hover-enter AND the 200ms mouseleave width collapse never alter
         <main> width or trigger DashboardPage ResizeObserver reflows. -->
    <div v-if="!gettingStartedFocused && isVerticalDock && !isPinnedDesktopSidebar" aria-hidden="true" class="w-14 flex-shrink-0" :class="dockState.mode === 'left' ? 'order-first' : 'order-last'" />
    <aside
      v-if="!gettingStartedFocused && isVerticalDock"
      ref="dockedRef"
      class="railgrid-shell-aside z-50 flex h-full flex-shrink-0 flex-col overflow-hidden border-border-default bg-surface-raised py-3 px-2 transition-[width,box-shadow] duration-200 ease-out"
      :class="[
        dockState.mode === 'left' ? 'order-first border-r' : 'order-last border-l',
        effectiveSidebarExpanded ? 'w-60' : 'w-14',
        !isPinnedDesktopSidebar
          ? (dockState.mode === 'left' ? 'absolute inset-y-0 left-0' : 'absolute inset-y-0 right-0')
          : 'relative',
        (narrow && sidebarExpanded) || isHoverOverlay
          ? (dockState.mode === 'left' ? 'shell-sidebar-overlay--left' : 'shell-sidebar-overlay--right')
          : '',
      ]"
      @mouseenter="onSidebarMouseEnter"
      @mouseleave="onSidebarMouseLeave"
      @focusin="onSidebarFocusIn"
      @focusout="onSidebarFocusOut"
      @keydown.esc="narrow && sidebarExpanded ? toggleSidebarAndFocus() : (isHoverOverlay && resetSidebarHover())"
    >
      <!-- Header: fixed 40px brand slot + always-mounted WorkspaceSwitcher so
           icons stay anchored and modals (CreateWorkspaceDialog) never unmount
           during hover collapse. -->
      <div class="flex h-12 shrink-0 items-center border-b border-border-default/60">
        <div class="flex w-10 shrink-0 items-center justify-center">
          <router-link
            :to="scopePath('/')"
            class="shell-brand-link relative flex h-8 w-8 shrink-0 items-center justify-center rounded-md border border-border-default bg-surface-overlay transition-colors hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
            aria-label="Go to home"
            title="Home"
          >
            <Hexagon class="h-4 w-4 text-accent" :stroke-width="2" aria-hidden="true" />
            <span
              v-if="contextStatus.visible && !effectiveSidebarExpanded"
              class="shell-context-status absolute -right-0.5 -top-0.5 flex h-2.5 w-2.5 items-center justify-center rounded-full bg-surface-raised"
              :class="contextStatus.textClass"
              role="status"
              aria-live="polite"
              :title="contextStatus.label"
            >
              <span class="h-1.5 w-1.5 rounded-full" :class="contextStatus.dotClass" aria-hidden="true" />
              <span class="sr-only">{{ contextStatus.label }}</span>
            </span>
          </router-link>
        </div>
        <div
          class="min-w-0 flex-1 pl-1 transition-opacity duration-150"
          :class="effectiveSidebarExpanded ? 'opacity-100' : 'pointer-events-none opacity-0'"
          :inert="!effectiveSidebarExpanded"
        >
          <WorkspaceSwitcher variant="header" />
        </div>
      </div>

      <div v-if="contextStatus.visible && effectiveSidebarExpanded" class="shell-vertical-ops-row mt-1.5 flex min-w-0 items-center px-2">
        <span
          class="shell-context-status shell-context-status--vertical flex min-w-0 flex-1 items-center gap-1 px-0 py-0"
          :class="contextStatus.textClass"
          role="status"
          aria-live="polite"
          :title="contextStatus.label"
        >
          <span class="h-1.5 w-1.5 shrink-0 rounded-full" :class="contextStatus.dotClass" aria-hidden="true" />
          <span class="min-w-0 truncate text-[10px] font-semibold uppercase tracking-widest">{{ contextStatus.label }}</span>
        </span>
      </div>

      <!-- Quick search (Ctrl+K / Cmd+K): fixed 36px height + anchored icon
           column prevents vertical/horizontal jump on expand/collapse. -->
      <div class="py-1.5">
        <div
          class="flex h-8 items-center overflow-hidden rounded-md transition-colors duration-150"
          :class="effectiveSidebarExpanded ? 'border border-border-default bg-surface-overlay/70 pr-2 focus-within:border-accent focus-within:ring-1 focus-within:ring-accent/30' : 'border border-transparent'"
        >
          <button
            v-if="!effectiveSidebarExpanded"
            type="button"
            aria-label="Quick search navigation"
            title="Filter navigation"
            class="shell-nav-link flex h-8 w-10 shrink-0 items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-surface-overlay/50 hover:text-text-primary"
            @click="openSidebarQuickSearch"
          >
            <Search class="h-4 w-4 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          </button>
          <template v-else>
            <span class="flex h-8 w-10 shrink-0 items-center justify-center text-text-secondary" aria-hidden="true">
              <Search class="h-4 w-4 shrink-0" :stroke-width="1.75" />
            </span>
            <input
              ref="navFilterInputRef"
              v-model="navFilterQuery"
              type="text"
              aria-label="Quick search navigation"
              placeholder="Filter navigation..."
              class="min-w-0 flex-1 bg-transparent text-xs text-text-primary placeholder:text-text-secondary/80 focus:outline-none"
              @focus="navFilterFocused = true"
              @blur="onNavFilterFocusOut"
              @keydown.esc.stop="navFilterQuery = ''; navFilterInputRef?.blur()"
            />
            <button
              v-if="navFilterQuery"
              type="button"
              aria-label="Clear navigation filter"
              class="shell-quick-search-clear k-btn k-btn--text flex h-5 w-5 shrink-0 items-center justify-center rounded-sm p-0 text-text-secondary hover:text-text-primary"
              @click="navFilterQuery = ''; navFilterInputRef?.focus()"
            >
              <X class="h-3 w-3" :stroke-width="2" />
            </button>
          </template>
        </div>
      </div>

      <!-- Scrollable nav region. With many providers this is the only
           part of the dock that grows, so it scrolls internally instead
           of squishing the rows and pushing the footer controls off
           screen. min-h-0 lets it shrink below its content height inside
           the flex column; the header above and footer below stay pinned. -->
      <nav aria-label="Primary navigation" class="-mr-1 flex min-h-0 flex-1 flex-col overflow-y-auto overflow-x-hidden pr-1">
      <!-- Static nav items (Home) -->
      <router-link
        v-for="item in filteredStaticNavItems"
        :key="item.to"
        :to="item.to"
        class="shell-nav-link flex h-8 shrink-0 items-center rounded-md text-xs font-medium transition-colors duration-200"
        :class="isActive(item.to, item.exact) ? 'bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]' : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary'"
        :title="effectiveSidebarExpanded ? undefined : (item.ariaLabel ?? item.label)"
        :aria-label="item.ariaLabel ?? (effectiveSidebarExpanded ? undefined : item.label)"
        :aria-current="isActive(item.to, item.exact) ? 'page' : undefined"
      >
        <span class="relative flex h-8 w-10 shrink-0 items-center justify-center">
          <component :is="item.icon" class="h-4 w-4 flex-shrink-0" :stroke-width="1.75" />
          <span v-if="item.badge && !effectiveSidebarExpanded" class="absolute right-1.5 top-1.5 h-2 w-2 rounded-full bg-accent" aria-hidden="true" />
        </span>
        <span class="min-w-0 truncate pr-2 transition-opacity duration-150" :class="effectiveSidebarExpanded ? 'opacity-100' : 'opacity-0'">{{ item.label }}</span>
        <span v-if="item.badge && effectiveSidebarExpanded" class="ml-auto mr-2 k-badge k-badge--muted k-badge--label">{{ item.badge }}</span>
      </router-link>

      <!-- Work section: fixed 28px section cue in both states so icons
           never jump vertically during collapse/expand. -->
      <template v-if="filteredWorkNavItems.length">
        <div
          class="shell-nav-category-cue flex h-7 shrink-0 items-center"
          role="group"
          aria-label="Section: Work"
          :title="effectiveSidebarExpanded ? undefined : 'Section: Work'"
        >
          <span
            v-if="effectiveSidebarExpanded"
            class="truncate px-2.5 font-mono text-[10px] uppercase tracking-[0.12em] text-text-secondary/80"
          >
            Work
          </span>
          <template v-else>
            <div class="mx-2 h-px w-full bg-border-default/50" />
            <span class="sr-only">Section: Work</span>
          </template>
        </div>
        <div>
          <template v-for="item in filteredWorkNavItems" :key="'work-' + item.to">
            <div
              class="group/nav flex h-8 items-center rounded-md text-xs font-medium transition-colors duration-200"
              :class="[isProviderRowHighlighted(item) ? 'bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]' : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary', effectiveSidebarExpanded ? 'pr-1.5' : '']"
              :title="effectiveSidebarExpanded ? undefined : item.label"
            >
              <router-link
                :to="item.to"
                class="shell-nav-link flex h-8 min-w-0 flex-1 items-center"
                :aria-label="effectiveSidebarExpanded ? undefined : item.label"
                :aria-current="isProviderItemActive(item) ? 'page' : undefined"
              >
                <span class="flex h-8 w-10 shrink-0 items-center justify-center">
                  <img v-if="item.iconURL" :src="item.iconURL" alt="" class="h-4 w-4 flex-shrink-0 object-contain" />
                  <Puzzle v-else class="h-4 w-4 flex-shrink-0" :stroke-width="1.75" />
                </span>
                <span class="min-w-0 flex-1 truncate transition-opacity duration-150" :class="effectiveSidebarExpanded ? 'opacity-100' : 'opacity-0'">{{ item.label }}</span>
              </router-link>
              <button
                v-if="effectiveSidebarExpanded && filteredChildren(item).length"
                type="button"
                class="shell-nav-group-toggle k-btn k-btn--text flex h-5 w-5 flex-shrink-0 items-center justify-center rounded-sm p-0 text-text-secondary hover:text-text-primary"
                :title="isNavGroupOpen('item:' + item.to, item.children) ? 'Hide ' + item.label + ' pages' : 'Show ' + item.label + ' pages'"
                :aria-expanded="isNavGroupOpen('item:' + item.to, item.children)"
                :aria-controls="navGroupPanelId('item:' + item.to)"
                @click="toggleNavGroup('item:' + item.to)"
              >
                <ChevronRight
                  class="h-3.5 w-3.5 shrink-0 transition-transform duration-150"
                  :class="isNavGroupOpen('item:' + item.to, item.children) ? 'rotate-90' : ''"
                  :stroke-width="2"
                />
              </button>
            </div>
            <div
              v-if="filteredChildren(item).length"
              :id="navGroupPanelId('item:' + item.to)"
              :hidden="!effectiveSidebarExpanded || !isNavGroupOpen('item:' + item.to, item.children)"
              class="ml-5 my-0.5 space-y-0.5 border-l border-border-default/50 pl-3"
            >
              <router-link
                v-for="child in filteredChildren(item)"
                :key="'wc-' + child.to"
                :to="child.to"
                class="shell-nav-link flex items-center rounded-md px-2 py-1 text-xs font-medium transition-colors duration-200"
                :class="isActive(child.to) ? 'bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]' : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary'"
                :aria-current="isActive(child.to) ? 'page' : undefined"
              >
                <span class="truncate">{{ child.label }}</span>
              </router-link>
            </div>
          </template>
        </div>
      </template>

      <!-- Workspace section: placed providers, then Add-ons, then Settings. -->
      <template v-if="showWorkspaceSection">
        <div
          class="shell-nav-category-cue flex h-7 shrink-0 items-center"
          role="group"
          aria-label="Section: Workspace"
          :title="effectiveSidebarExpanded ? undefined : 'Section: Workspace'"
        >
          <span
            v-if="effectiveSidebarExpanded"
            class="truncate px-2.5 font-mono text-[10px] uppercase tracking-[0.12em] text-text-secondary/80"
          >
            Workspace
          </span>
          <template v-else>
            <div class="mx-2 h-px w-full bg-border-default/50" />
            <span class="sr-only">Section: Workspace</span>
          </template>
        </div>
        <div>
          <template v-for="item in filteredWorkspaceProviderNavItems" :key="'ws-' + item.to">
            <div
              class="group/nav flex h-8 items-center rounded-md text-xs font-medium transition-colors duration-200"
              :class="[isProviderRowHighlighted(item) ? 'bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]' : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary', effectiveSidebarExpanded ? 'pr-1.5' : '']"
              :title="effectiveSidebarExpanded ? undefined : item.label"
            >
              <router-link
                :to="item.to"
                class="shell-nav-link flex h-8 min-w-0 flex-1 items-center"
                :aria-label="effectiveSidebarExpanded ? undefined : item.label"
                :aria-current="isProviderItemActive(item) ? 'page' : undefined"
              >
                <span class="flex h-8 w-10 shrink-0 items-center justify-center">
                  <img v-if="item.iconURL" :src="item.iconURL" alt="" class="h-4 w-4 flex-shrink-0 object-contain" />
                  <Puzzle v-else class="h-4 w-4 flex-shrink-0" :stroke-width="1.75" />
                </span>
                <span class="min-w-0 flex-1 truncate transition-opacity duration-150" :class="effectiveSidebarExpanded ? 'opacity-100' : 'opacity-0'">{{ item.label }}</span>
              </router-link>
              <button
                v-if="effectiveSidebarExpanded && filteredChildren(item).length"
                type="button"
                class="shell-nav-group-toggle k-btn k-btn--text flex h-5 w-5 flex-shrink-0 items-center justify-center rounded-sm p-0 text-text-secondary hover:text-text-primary"
                :title="isNavGroupOpen('item:' + item.to, item.children) ? 'Hide ' + item.label + ' pages' : 'Show ' + item.label + ' pages'"
                :aria-expanded="isNavGroupOpen('item:' + item.to, item.children)"
                :aria-controls="navGroupPanelId('item:' + item.to)"
                @click="toggleNavGroup('item:' + item.to)"
              >
                <ChevronRight
                  class="h-3.5 w-3.5 shrink-0 transition-transform duration-150"
                  :class="isNavGroupOpen('item:' + item.to, item.children) ? 'rotate-90' : ''"
                  :stroke-width="2"
                />
              </button>
            </div>
            <div
              v-if="filteredChildren(item).length"
              :id="navGroupPanelId('item:' + item.to)"
              :hidden="!effectiveSidebarExpanded || !isNavGroupOpen('item:' + item.to, item.children)"
              class="ml-5 my-0.5 space-y-0.5 border-l border-border-default/50 pl-3"
            >
              <router-link
                v-for="child in filteredChildren(item)"
                :key="'wsc-' + child.to"
                :to="child.to"
                class="shell-nav-link flex items-center rounded-md px-2 py-1 text-xs font-medium transition-colors duration-200"
                :class="isActive(child.to) ? 'bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]' : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary'"
                :aria-current="isActive(child.to) ? 'page' : undefined"
              >
                <span class="truncate">{{ child.label }}</span>
              </router-link>
            </div>
          </template>
          <router-link
            v-if="showAddonsInFilter"
            :to="addonsNavItem.to"
            class="shell-nav-link flex h-8 shrink-0 items-center rounded-md text-xs font-medium transition-colors duration-200"
            :class="isActive(addonsNavItem.to, true) ? 'bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]' : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary'"
            :title="effectiveSidebarExpanded ? undefined : addonsNavItem.label"
            :aria-label="effectiveSidebarExpanded ? undefined : addonsNavItem.label"
            :aria-current="isActive(addonsNavItem.to, true) ? 'page' : undefined"
          >
            <span class="flex h-8 w-10 shrink-0 items-center justify-center">
              <Puzzle class="h-4 w-4 flex-shrink-0" :stroke-width="1.75" />
            </span>
            <span class="min-w-0 truncate pr-2 transition-opacity duration-150" :class="effectiveSidebarExpanded ? 'opacity-100' : 'opacity-0'">{{ addonsNavItem.label }}</span>
          </router-link>
          <router-link
            v-if="showSettingsInFilter"
            :to="settingsNavItem.to"
            class="shell-nav-link flex h-8 shrink-0 items-center rounded-md text-xs font-medium transition-colors duration-200"
            :class="isActive(settingsNavItem.to, settingsNavItem.exact) ? 'bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]' : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary'"
            :title="effectiveSidebarExpanded ? undefined : settingsNavItem.label"
            :aria-label="effectiveSidebarExpanded ? undefined : settingsNavItem.label"
            :aria-current="isActive(settingsNavItem.to, settingsNavItem.exact) ? 'page' : undefined"
          >
            <span class="flex h-8 w-10 shrink-0 items-center justify-center">
              <Settings class="h-4 w-4 flex-shrink-0" :stroke-width="1.75" />
            </span>
            <span class="min-w-0 truncate pr-2 transition-opacity duration-150" :class="effectiveSidebarExpanded ? 'opacity-100' : 'opacity-0'">{{ settingsNavItem.label }}</span>
          </router-link>
        </div>
      </template>

      <div
        v-if="effectiveSidebarExpanded && navFilterQuery.trim() && !hasAnyNavFilterMatches"
        class="px-3 py-4 text-xs text-text-secondary"
        role="status"
      >
        No matching pages
      </div>

      <div
        v-if="providerBindingStatusVisible"
        class="shell-binding-status mx-1 mt-3 rounded-md border border-border-subtle bg-surface-overlay px-2 py-2 text-[10px] text-text-secondary"
        role="status"
        aria-live="polite"
        :title="providerBindingError || providerBindingStatusLabel"
      >
        <div class="flex items-center gap-1.5">
          <CircleAlert v-if="providerBindingRetryable" class="h-3 w-3 shrink-0 text-danger" :stroke-width="1.75" aria-hidden="true" />
          <Loader2 v-else-if="providerBindingState === 'loading'" class="h-3 w-3 shrink-0 animate-spin text-accent" :stroke-width="1.75" aria-hidden="true" />
          <RefreshCw v-else class="h-3 w-3 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
          <span v-if="effectiveSidebarExpanded" class="min-w-0 flex-1 truncate">{{ providerBindingStatusLabel }}</span>
          <span v-else class="sr-only">{{ providerBindingStatusLabel }}</span>
          <button
            type="button"
            class="shell-status-action k-btn k-btn--text flex h-5 w-5 shrink-0 items-center justify-center rounded-sm p-0 text-text-secondary hover:text-text-primary"
            :disabled="providerBindingState === 'loading'"
            :aria-label="providerBindingState === 'loading' ? 'Refreshing provider access' : 'Retry provider access'"
            :title="providerBindingState === 'loading' ? 'Refreshing provider access' : 'Retry provider access'"
            @click="retryProviderBindings"
          >
            <Loader2 v-if="providerBindingState === 'loading'" class="h-3 w-3 animate-spin" :stroke-width="1.75" aria-hidden="true" />
            <RefreshCw v-else class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
            <span v-if="effectiveSidebarExpanded" class="sr-only">{{ providerBindingState === 'loading' ? 'Refreshing' : 'Retry' }}</span>
          </button>
        </div>
        <p v-if="effectiveSidebarExpanded && providerBindingError" class="mt-1 text-[10px] text-danger">{{ providerBindingError }}</p>
      </div>

      </nav>
      <!-- end scrollable nav region -->

      <div class="mt-1 shrink-0 border-t border-border-default/60 pt-2 space-y-1">
        <button
          type="button"
          aria-label="Search and run"
          class="shell-command-bar-trigger flex h-8 w-full items-center rounded-md text-xs font-medium text-text-secondary transition-colors hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/30"
          :title="effectiveSidebarExpanded ? undefined : `Search and run (${quickSearchShortcutLabel})`"
          @click="commandBar.openBar('footer')"
        >
          <span class="flex h-8 w-10 shrink-0 items-center justify-center">
            <Command class="h-4 w-4 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          </span>
          <span class="min-w-0 flex-1 truncate text-left transition-opacity duration-150" :class="effectiveSidebarExpanded ? 'opacity-100' : 'opacity-0'">Search and run</span>
          <kbd v-if="effectiveSidebarExpanded" class="mr-2 inline-flex shrink-0 items-center gap-0.5 font-mono text-[10px] text-text-secondary/80" aria-hidden="true">
            <template v-if="isMacPlatform"><Command class="h-2.5 w-2.5" :stroke-width="2" />K</template>
            <template v-else>Ctrl+K</template>
          </kbd>
        </button>

        <button
          type="button"
          aria-label="Open help and community"
          aria-haspopup="dialog"
          aria-controls="help-support-dialog"
          :aria-expanded="showHelpModal"
          class="shell-help flex h-8 w-full items-center rounded-md text-xs font-medium text-text-secondary transition-colors hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/30"
          :title="effectiveSidebarExpanded ? undefined : 'Help'"
          data-track="open_help"
          @click="showHelpModal = true"
        >
          <span class="flex h-8 w-10 shrink-0 items-center justify-center">
            <CircleHelp class="h-4 w-4 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          </span>
          <span class="min-w-0 truncate pr-2 transition-opacity duration-150" :class="effectiveSidebarExpanded ? 'opacity-100' : 'opacity-0'">Help</span>
        </button>

        <!-- Identity, access, and the infrequent organization context share one
             account flyout. Workspace remains the separate operating control. -->
        <AccountAccessMenu
          :expanded="effectiveSidebarExpanded"
          :show-platform-admin="adminStore.isAdmin === true"
          :show-undock="dockState.mode !== 'float'"
          :undock-label="dockActionLabel"
          @cli="showCliModal = true"
          @undock="resetDockPos"
          @logout="handleLogout"
        />

        <!-- Bottom pin / collapse toggle + dock handle -->
        <div class="flex h-8 items-center justify-between border-t border-border-default/60 pt-1.5">
          <div class="flex w-10 shrink-0 items-center justify-center">
            <button
              type="button"
              class="shell-sidebar-toggle k-btn k-btn--ghost flex h-6 w-6 shrink-0 items-center justify-center rounded-md border-0 bg-transparent p-0 text-text-secondary transition-colors hover:bg-surface-overlay/50 hover:text-text-primary"
              :aria-label="sidebarExpanded ? 'Collapse sidebar' : 'Pin sidebar open'"
              :title="sidebarExpanded ? 'Collapse sidebar (hover mode)' : 'Pin sidebar open'"
              @click="toggleSidebarAndFocus"
            >
              <PanelLeftClose v-if="sidebarExpanded" class="h-3.5 w-3.5" :stroke-width="1.75" />
              <PanelLeftOpen v-else class="h-3.5 w-3.5" :stroke-width="1.75" />
            </button>
          </div>
          <div
            class="flex items-center pr-1 transition-opacity duration-150"
            :class="effectiveSidebarExpanded ? 'opacity-100' : 'pointer-events-none opacity-0'"
            :inert="!effectiveSidebarExpanded"
          >
            <button
              type="button"
              class="shell-drag-handle flex h-6 w-6 shrink-0 touch-none cursor-grab items-center justify-center rounded-md border-0 bg-transparent p-0 text-text-secondary/70 transition-colors hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              aria-label="Move navigation dock"
              :aria-describedby="dockHintId"
              :aria-keyshortcuts="'ArrowLeft ArrowRight ArrowUp ArrowDown Shift+ArrowLeft Shift+ArrowRight Shift+ArrowUp Shift+ArrowDown Enter Space Home End PageUp PageDown'"
              :title="dockHintText"
              @pointerdown="onDragStart"
              @keydown="onDragHandleKeydown"
            >
              <GripVertical class="h-3 w-3" :stroke-width="2" />
            </button>
          </div>
        </div>
      </div>
    </aside>

    <!-- HORIZONTAL BAR (top or bottom) -->
    <nav
      v-if="!gettingStartedFocused && isHorizontalDock"
      ref="dockedRef"
      aria-label="Primary navigation"
      class="railgrid-shell-horizontal relative z-50 flex min-w-0 w-full flex-shrink-0 items-center gap-1.5 overflow-hidden border-border-default bg-surface-raised px-4 py-1.5"
      :class="dockState.mode === 'top' ? 'order-first border-b' : 'order-last border-t'"
    >
      <!-- Drag handle -->
      <button
        type="button"
        class="shell-drag-handle flex h-7 w-5 touch-none cursor-grab items-center justify-center rounded-lg border-0 bg-transparent p-0 text-text-secondary transition-colors hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
        aria-label="Move navigation dock"
        :aria-describedby="dockHintId"
        :aria-keyshortcuts="'ArrowLeft ArrowRight ArrowUp ArrowDown Shift+ArrowLeft Shift+ArrowRight Shift+ArrowUp Shift+ArrowDown Enter Space Home End PageUp PageDown'"
        :title="dockHintText"
        @pointerdown="onDragStart"
        @keydown="onDragHandleKeydown"
      >
        <GripHorizontal class="h-3 w-3" :stroke-width="2" />
      </button>

      <div class="mx-0.5 h-5 w-px bg-border-default/40" />

      <!-- Logo -->
      <div class="shell-brand flex shrink-0 items-center gap-1.5 px-1">
        <router-link
          :to="scopePath('/')"
          class="shell-brand-link group flex items-center gap-1.5 rounded-md transition-colors hover:bg-surface-overlay/50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          aria-label="Go to home"
          title="Home"
        >
          <div class="flex h-6 w-6 items-center justify-center rounded-md border border-border-default bg-surface-overlay">
            <Hexagon class="h-3 w-3 text-accent" :stroke-width="2.5" aria-hidden="true" />
          </div>
          <span class="shell-brand-name type-display text-[11px] font-bold tracking-[0.08em] text-text-primary transition-colors group-hover:text-accent">RAILGRID</span>
        </router-link>
        <div
          v-if="contextStatus.visible"
          class="shell-context-status flex items-center gap-0.5 rounded-sm border border-border-subtle bg-surface-overlay px-1.5 py-px"
          :class="contextStatus.textClass"
          role="status"
          aria-live="polite"
          :title="tenantStore.activeWorkspace?.clusterName || contextStatus.label"
        >
          <span class="h-1.5 w-1.5 shrink-0 rounded-full" :class="contextStatus.dotClass" aria-hidden="true" />
          <span class="text-[10px] font-semibold uppercase tracking-widest">{{ contextStatus.label }}</span>
        </div>
      </div>

      <div class="mx-0.5 h-5 w-px bg-border-default/40" />

      <!-- Frequent operating context -->
      <WorkspaceSwitcher variant="horizontal" />

      <div class="mx-0.5 h-5 w-px bg-border-default/40" />

      <!-- Keep platform destinations stable while the provider component
           exposes only the active family inline and puts inactive families in
           its categorized More/Browse menu. -->
      <div class="shell-route-track flex min-w-0 flex-1 items-center gap-1.5 overflow-x-auto railgrid-nav-scroll">
        <router-link
          v-for="item in staticNavItems"
          :key="item.to"
          :to="item.to"
          class="shell-nav-link flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-md px-2.5 py-1 text-[11px] font-medium transition-colors duration-200"
          :class="isActive(item.to, item.exact) ? 'bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]' : 'text-text-secondary hover:bg-surface-overlay/40 hover:text-text-primary'"
          :title="item.label"
          :aria-label="item.label"
          :aria-current="isActive(item.to, item.exact) ? 'page' : undefined"
        >
          <component :is="item.icon" class="h-3.5 w-3.5 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          <span>{{ item.label }}</span>
        </router-link>
        <router-link
          :to="addonsNavItem.to"
          class="shell-nav-link flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-md px-2.5 py-1 text-[11px] font-medium transition-colors duration-200"
          :class="isActive(addonsNavItem.to, true) ? 'bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]' : 'text-text-secondary hover:bg-surface-overlay/40 hover:text-text-primary'"
          :title="addonsNavItem.label"
          :aria-label="addonsNavItem.label"
          :aria-current="isActive(addonsNavItem.to, true) ? 'page' : undefined"
        >
          <Puzzle class="h-3.5 w-3.5 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          <span>{{ addonsNavItem.label }}</span>
        </router-link>
        <router-link
          :to="settingsNavItem.to"
          class="shell-nav-link flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-md px-2.5 py-1 text-[11px] font-medium transition-colors duration-200"
          :class="isActive(settingsNavItem.to, settingsNavItem.exact) ? 'bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]' : 'text-text-secondary hover:bg-surface-overlay/40 hover:text-text-primary'"
          :title="settingsNavItem.label"
          :aria-label="settingsNavItem.label"
          :aria-current="isActive(settingsNavItem.to, settingsNavItem.exact) ? 'page' : undefined"
        >
          <Settings class="h-3.5 w-3.5 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          <span>{{ settingsNavItem.label }}</span>
        </router-link>
        <div v-if="horizontalProviderSections.length" class="mx-0.5 h-5 w-px shrink-0 bg-border-default/40" aria-hidden="true" />
        <ProviderNavOverflow :sections="horizontalProviderSections" />
      </div>

      <div
        v-if="providerBindingStatusVisible"
        class="shell-binding-status flex shrink-0 items-center gap-1 rounded-md border border-border-subtle bg-surface-overlay px-1.5 py-1 text-[10px] text-text-secondary"
        role="status"
        aria-live="polite"
        :title="providerBindingError || providerBindingStatusLabel"
      >
        <CircleAlert v-if="providerBindingRetryable" class="h-3 w-3 shrink-0 text-danger" :stroke-width="1.75" aria-hidden="true" />
        <Loader2 v-else-if="providerBindingState === 'loading'" class="h-3 w-3 shrink-0 animate-spin text-accent" :stroke-width="1.75" aria-hidden="true" />
        <RefreshCw v-else class="h-3 w-3 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
        <span class="hidden xl:inline">{{ providerBindingStatusLabel }}</span>
        <button
          type="button"
          class="shell-status-action k-btn k-btn--text flex h-5 w-5 shrink-0 items-center justify-center rounded-sm p-0 text-text-secondary hover:text-text-primary"
          :disabled="providerBindingState === 'loading'"
          :aria-label="providerBindingState === 'loading' ? 'Refreshing provider access' : 'Retry provider access'"
          :title="providerBindingState === 'loading' ? 'Refreshing provider access' : 'Retry provider access'"
          @click="retryProviderBindings"
        >
          <Loader2 v-if="providerBindingState === 'loading'" class="h-3 w-3 animate-spin" :stroke-width="1.75" aria-hidden="true" />
          <RefreshCw v-else class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </div>
      <button
        type="button"
        aria-label="Open help and community"
        aria-haspopup="dialog"
        aria-controls="help-support-dialog"
        :aria-expanded="showHelpModal"
        class="shell-help flex shrink-0 items-center gap-1 rounded-md px-1.5 py-1 text-text-secondary transition-colors hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/30"
        title="Help"
        data-track="open_help"
        @click="showHelpModal = true"
      >
        <CircleHelp class="h-4 w-4 shrink-0" :stroke-width="1.75" aria-hidden="true" />
        <span class="hidden xl:inline text-[10px] font-medium">Help</span>
      </button>
      <AccountAccessMenu
        :show-platform-admin="adminStore.isAdmin === true"
        :show-undock="dockState.mode !== 'float'"
        :undock-label="dockActionLabel"
        @cli="showCliModal = true"
        @undock="resetDockPos"
        @logout="handleLogout"
      />
    </nav>

    <!-- Main content -->
    <main
      class="railgrid-shell-main"
      :inert="!gettingStartedFocused && assistantOverlay.sidePanelFullscreen"
      :class="mainClass"
      :style="mainStyle"
    >
      <!--
        Keying the slot on auth.clusterName forces the active page to
        unmount + remount when the user switches workspace or org. The
        v0.0.63 fix retargets /clusters/{cluster} so new requests hit the
        right workspace, but pages keep displaying the previous workspace's
        payload until the next poll fires (10s+ for MCP/edges), and
        provider micro-frontends carry their own Pinia caches the
        URL change never invalidates. Unmounting here resets every host
        page's fetch state; ProviderFrame's own watch on
        auth.clusterName re-creates its custom element post-flush so
        the new mountRef div doesn't render empty after the slot
        wrapper rebuilds. The chrome above (sidebar and context switchers)
        stays mounted because the key sits on the slot
        wrapper, not the layout shell.

        When the active org has no workspaces we never get a clusterName,
        so swap the slot out for the create-workspace wizard. A selected
        workspace whose cluster is still provisioning gets a separate pending
        shell; it must never render workspace-scoped content against the old
        auth cluster.
      -->
      <div :key="auth.clusterName ?? 'unauth'" :class="slotClass">
        <div
          v-if="tenantStore.workspaceTransitioning"
          class="flex min-h-52 flex-col items-center justify-center px-4 py-12 text-center"
          aria-busy="true"
        >
          <div v-if="showWorkspaceTransitionIndicator" class="flex flex-col items-center">
            <Loader2 class="h-5 w-5 animate-spin text-accent" :stroke-width="1.75" aria-hidden="true" />
            <p class="mt-3 text-[13px] font-semibold text-text-primary">Switching workspace…</p>
          </div>
        </div>
        <FirstWorkspaceWizard v-else-if="showWorkspaceWizard" />
        <div v-else-if="showWorkspacePending" class="flex min-h-52 flex-col items-center justify-center px-4 py-12 text-center" aria-busy="true">
          <div v-if="showWorkspacePendingContent" class="k-delayed-loading flex flex-col items-center" role="status" aria-live="polite">
            <Loader2 v-if="tenantStore.workspaceLoadState !== 'error'" class="h-5 w-5 animate-spin text-accent" :stroke-width="1.75" aria-hidden="true" />
            <p class="mt-3 text-[13px] font-semibold text-text-primary">{{ workspacePendingTitle }}</p>
            <p v-if="tenantStore.workspaceLoadState === 'error'" class="mt-1 max-w-sm text-[11px] text-danger">
              {{ tenantStore.error ?? 'The workspace list could not be loaded.' }}
            </p>
            <p v-else-if="tenantStore.workspaceSelectionHydrated" class="mt-1 max-w-sm text-[11px] text-text-secondary">
              This workspace will become available when its operating cluster is ready. Workspace-scoped tools stay paused until then.
            </p>
            <div class="mt-4 flex flex-wrap items-center justify-center gap-2">
              <button v-if="tenantStore.workspaceLoadState === 'error'" type="button" class="k-btn k-btn--ghost text-[11px]" @click="retryWorkspaceHydration">
                Retry
              </button>
              <router-link :to="scopePath('/settings/organizations')" class="k-btn k-btn--ghost text-[11px]">Organization settings</router-link>
            </div>
          </div>
        </div>
        <slot v-else />
      </div>
    </main>

    <!-- FLOATING MODE (also shown during drag) -->
    <div
      v-if="!gettingStartedFocused && showFloat"
      ref="floatRef"
      class="fixed z-50 select-none"
      :class="{
        'bottom-4 left-1/2 -translate-x-1/2': isDefaultFloat,
        'cursor-grabbing': isDragging,
      }"
      :style="floatStyle"
    >
      <div role="navigation" aria-label="Primary navigation" class="shell-floating-chrome island flex min-w-0 max-w-full items-center gap-1 overflow-hidden rounded-xl px-2 py-1.5">
        <button
          type="button"
          class="shell-drag-handle island-nav flex h-8 w-5 shrink-0 touch-none cursor-grab items-center justify-center rounded-lg border-0 bg-transparent p-0 text-text-secondary transition-colors hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          :class="{ 'cursor-grabbing': isDragging }"
          aria-label="Move navigation dock"
          :aria-describedby="dockHintId"
          :aria-keyshortcuts="'ArrowLeft ArrowRight ArrowUp ArrowDown Shift+ArrowLeft Shift+ArrowRight Shift+ArrowUp Shift+ArrowDown Enter Space Home End PageUp PageDown'"
          :title="dockHintText"
          @pointerdown="onDragStart"
          @keydown="onDragHandleKeydown"
        >
          <GripHorizontal class="h-3 w-3" :stroke-width="2" />
        </button>

        <div class="mx-0.5 h-5 w-px bg-border-default/40" />

        <div class="shell-brand flex shrink-0 items-center gap-1.5 px-1.5">
          <router-link
            :to="scopePath('/')"
            class="shell-brand-link group flex items-center gap-1.5 rounded-md transition-colors hover:bg-surface-overlay/50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
            aria-label="Go to home"
            title="Home"
          >
            <div class="flex h-6 w-6 items-center justify-center rounded-md border border-border-default bg-surface-overlay">
              <Hexagon class="h-3 w-3 text-accent" :stroke-width="2.5" aria-hidden="true" />
            </div>
            <span class="shell-brand-name type-display text-[11px] font-bold tracking-[0.08em] text-text-primary transition-colors group-hover:text-accent">RAILGRID</span>
          </router-link>
          <div
            v-if="contextStatus.visible"
            class="shell-context-status flex shrink-0 items-center gap-0.5 rounded-sm border border-border-subtle bg-surface-overlay px-1.5 py-px"
            :class="contextStatus.textClass"
            role="status"
            aria-live="polite"
            :title="tenantStore.activeWorkspace?.clusterName || contextStatus.label"
          >
            <span class="h-1.5 w-1.5 shrink-0 rounded-full" :class="contextStatus.dotClass" aria-hidden="true" />
            <span class="text-[10px] font-semibold uppercase tracking-widest">{{ contextStatus.label }}</span>
          </div>
        </div>

        <div class="mx-0.5 h-5 w-px bg-border-default/40" />

        <WorkspaceSwitcher variant="horizontal" />

        <div class="mx-0.5 h-5 w-px bg-border-default/40" />

        <div class="shell-route-track flex min-w-0 items-center gap-1 overflow-x-auto railgrid-nav-scroll">
          <router-link
            v-for="item in staticNavItems"
            :key="item.to"
            :to="item.to"
            class="shell-nav-link island-nav flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-md px-2.5 py-1 text-[11px] font-medium transition-colors duration-200"
            :class="isActive(item.to, item.exact) ? 'active bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]' : 'text-text-secondary hover:bg-surface-overlay/40 hover:text-text-primary'"
            :title="item.label"
            :aria-label="item.label"
            :aria-current="isActive(item.to, item.exact) ? 'page' : undefined"
          >
            <component :is="item.icon" class="h-3.5 w-3.5 shrink-0" :stroke-width="1.75" aria-hidden="true" />
            <span>{{ item.label }}</span>
          </router-link>
          <router-link
            :to="addonsNavItem.to"
            class="shell-nav-link island-nav flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-md px-2.5 py-1 text-[11px] font-medium transition-colors duration-200"
            :class="isActive(addonsNavItem.to, true) ? 'active bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]' : 'text-text-secondary hover:bg-surface-overlay/40 hover:text-text-primary'"
            :title="addonsNavItem.label"
            :aria-label="addonsNavItem.label"
            :aria-current="isActive(addonsNavItem.to, true) ? 'page' : undefined"
          >
            <Puzzle class="h-3.5 w-3.5 shrink-0" :stroke-width="1.75" aria-hidden="true" />
            <span>{{ addonsNavItem.label }}</span>
          </router-link>
          <router-link
            :to="settingsNavItem.to"
            class="shell-nav-link island-nav flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-md px-2.5 py-1 text-[11px] font-medium transition-colors duration-200"
            :class="isActive(settingsNavItem.to, settingsNavItem.exact) ? 'active bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]' : 'text-text-secondary hover:bg-surface-overlay/40 hover:text-text-primary'"
            :title="settingsNavItem.label"
            :aria-label="settingsNavItem.label"
            :aria-current="isActive(settingsNavItem.to, settingsNavItem.exact) ? 'page' : undefined"
          >
            <Settings class="h-3.5 w-3.5 shrink-0" :stroke-width="1.75" aria-hidden="true" />
            <span>{{ settingsNavItem.label }}</span>
          </router-link>
          <div v-if="horizontalProviderSections.length" class="mx-0.5 h-5 w-px shrink-0 bg-border-default/40" aria-hidden="true" />
          <ProviderNavOverflow :sections="horizontalProviderSections" />
        </div>

        <div class="mx-0.5 h-5 w-px bg-border-default/40" />

        <div
          v-if="providerBindingStatusVisible"
          class="shell-binding-status flex shrink-0 items-center gap-1 rounded-md border border-border-subtle bg-surface-overlay px-1.5 py-1 text-[10px] text-text-secondary"
          role="status"
          aria-live="polite"
          :title="providerBindingError || providerBindingStatusLabel"
        >
          <CircleAlert v-if="providerBindingRetryable" class="h-3 w-3 shrink-0 text-danger" :stroke-width="1.75" aria-hidden="true" />
          <Loader2 v-else-if="providerBindingState === 'loading'" class="h-3 w-3 shrink-0 animate-spin text-accent" :stroke-width="1.75" aria-hidden="true" />
          <RefreshCw v-else class="h-3 w-3 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
          <span class="hidden 2xl:inline">{{ providerBindingStatusLabel }}</span>
          <button
            type="button"
            class="shell-status-action k-btn k-btn--text flex h-5 w-5 shrink-0 items-center justify-center rounded-sm p-0 text-text-secondary hover:text-text-primary"
            :disabled="providerBindingState === 'loading'"
            :aria-label="providerBindingState === 'loading' ? 'Refreshing provider access' : 'Retry provider access'"
            :title="providerBindingState === 'loading' ? 'Refreshing provider access' : 'Retry provider access'"
            @click="retryProviderBindings"
          >
            <Loader2 v-if="providerBindingState === 'loading'" class="h-3 w-3 animate-spin" :stroke-width="1.75" aria-hidden="true" />
            <RefreshCw v-else class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
          </button>
        </div>
        <button
          type="button"
          aria-label="Open help and community"
          aria-haspopup="dialog"
          aria-controls="help-support-dialog"
          :aria-expanded="showHelpModal"
          class="shell-help flex shrink-0 items-center gap-1 rounded-md px-1.5 py-1 text-text-secondary transition-colors hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/30"
          title="Help"
          data-track="open_help"
          @click="showHelpModal = true"
        >
          <CircleHelp class="h-4 w-4 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          <span class="hidden 2xl:inline text-[10px] font-medium">Help</span>
        </button>
        <AccountAccessMenu
          :show-platform-admin="adminStore.isAdmin === true"
          :show-undock="hasCustomPos && !isDragging"
          :undock-label="dockActionLabel"
          @cli="showCliModal = true"
          @undock="resetDockPos"
          @logout="handleLogout"
        />
      </div>
    </div>

    <!-- CLI quickstart modal -->
    <CliQuickstartModal v-if="!gettingStartedFocused && showCliModal" @close="showCliModal = false" />
    <HelpSupportModal v-if="!gettingStartedFocused && showHelpModal" @close="showHelpModal = false" />
    <CommandBar
      v-if="!gettingStartedFocused"
      :open="commandBar.open"
      :commands="commandBar.commands"
      :recent-ids="commandBar.recentIds"
      :assistant-available="commandBar.assistantAvailable"
      @close="commandBar.closeBar()"
      @run="cmd => commandBar.runCommand(cmd, 'command_bar')"
      @ask-assistant="commandBar.askAssistant"
    />

  </div>
</template>

<style scoped>
/* The page's scrollbar sits beside the docked chat. Remove that native scroll
   layer during dismissal so it cannot linger at the old panel boundary. */
.railgrid-shell-main--chat-closing {
  overflow: hidden;
  scrollbar-gutter: stable;
}

/* Leave room beside the composer for the floating launcher. */
.railgrid-shell-main--chat-launcher {
  --k-ai-dock-pad: 12px 72px 12px 16px;
}

.fade-enter-active,
.fade-leave-active {
  transition: opacity 0.15s ease;
}
.fade-enter-from,
.fade-leave-to {
  opacity: 0;
}

/* Pointer capture is deliberately not required: the shell switches from an
   edge dock to the floating representation as soon as a drag starts, so the
   window listeners below keep a touch or mouse drag alive across that DOM
   replacement. The handle still opts out of browser panning. */
.shell-drag-handle {
  touch-action: none;
}

/* Provider fallbacks append unlayered button rules after host utilities.
   Own the compact geometry here so text-button padding cannot crush the SVG. */
.shell-sidebar-toggle[type="button"] {
  width: 24px;
  height: 24px;
  padding: 0;
  gap: 0;
  border: 0;
  background: transparent;
  color: var(--color-text-secondary);
}
.shell-sidebar-toggle[type="button"]:hover {
  background: var(--color-surface-overlay);
  color: var(--color-text-primary);
}
.shell-sidebar-toggle[type="button"]:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: 2px;
}
.shell-sidebar-toggle[type="button"] > svg {
  width: 14px;
  height: 14px;
  flex: none;
}

.railgrid-shell-aside {
  z-index: calc(var(--k-layer-menu, 1000) - 2);
  background-color: var(--color-surface-raised);
}

.shell-sidebar-overlay--left {
  box-shadow: 12px 0 32px -8px color-mix(in srgb, var(--color-surface) 65%, transparent);
}
.shell-sidebar-overlay--right {
  box-shadow: -12px 0 32px -8px color-mix(in srgb, var(--color-surface) 65%, transparent);
}

.shell-quick-search-clear[type="button"] {
  width: 20px;
  height: 20px;
  padding: 0;
  gap: 0;
  border: 0;
  background: transparent;
  color: var(--color-text-secondary);
}
.shell-quick-search-clear[type="button"]:hover {
  background: var(--color-surface-overlay);
  color: var(--color-text-primary);
}

.shell-nav-group-toggle[type="button"] {
  width: 20px;
  height: 20px;
  padding: 0;
  gap: 0;
  border: 0;
  background: transparent;
  color: var(--color-text-secondary);
}
.shell-nav-group-toggle[type="button"]:hover {
  background: var(--color-surface-overlay);
  color: var(--color-text-primary);
}
.shell-nav-group-toggle[type="button"]:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: 2px;
}
.shell-nav-group-toggle[type="button"] > svg {
  width: 14px;
  height: 14px;
  flex: none;
}

/* Keep the navigation usable for coarse pointers even though the visual
   system is intentionally dense on desktop. */
@media (pointer: coarse) {
  .shell-drag-handle,
  .shell-sidebar-toggle,
  .shell-brand-link,
  .shell-nav-link,
  .shell-nav-group-toggle,
  .shell-quick-search-clear,
  .shell-status-action,
  .shell-help {
    min-height: 44px;
    min-width: 44px;
  }
}

/* On a narrow viewport the complete chrome becomes one scroll surface. The
   route track must not create a nested scrollbar that can starve the fixed
   brand, context, recovery, help, and account controls. */
@media (max-width: 640px) {
  .railgrid-shell-horizontal {
    gap: 0.25rem;
    padding-inline: 0.5rem;
    overflow-x: auto;
    overflow-y: hidden;
    overscroll-behavior-x: contain;
  }

  .railgrid-shell-horizontal .shell-route-track,
  .shell-floating-chrome .shell-route-track {
    flex: 0 0 auto;
    min-width: max-content;
    overflow: visible;
  }

  .railgrid-shell-horizontal .shell-brand-name,
  .island .shell-brand-name {
    display: none;
  }

  .railgrid-shell-horizontal .shell-context-status,
  .island .shell-context-status {
    max-width: 7rem;
    overflow: hidden;
  }

  .railgrid-shell-horizontal .shell-context-status > span:last-child,
  .island .shell-context-status > span:last-child {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .shell-floating-chrome {
    max-width: calc(100vw - 0.5rem);
    overflow-x: auto;
    overflow-y: hidden;
    overscroll-behavior-x: contain;
  }
}

/* Slim, unobtrusive scrollbar for the horizontal provider-nav tracks in
   the top/bottom and floating docks. Without this the default chunky
   scrollbar eats vertical space in the thin bar. */
.railgrid-nav-scroll {
  scrollbar-width: thin;
  scrollbar-color: var(--color-text-muted) transparent;
}
.railgrid-nav-scroll::-webkit-scrollbar {
  height: 4px;
}
.railgrid-nav-scroll::-webkit-scrollbar-track {
  background: transparent;
}
.railgrid-nav-scroll::-webkit-scrollbar-thumb {
  background-color: var(--color-text-muted);
  border-radius: 2px;
}
</style>
