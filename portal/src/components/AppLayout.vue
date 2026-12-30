<script setup lang="ts">
import { gettingStartedFocused } from '@/composables/gettingStartedFocus'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { ref, onMounted, onUnmounted, computed, watch, watchEffect, nextTick } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'
import { useAddonsStore } from '@/stores/addons'
import { preferredOverlayAgentName, useAgentsOverlayStore } from '@/stores/agentsOverlay'
import { useTerminalSessionsStore } from '@/stores/terminalSessions'
import { useSidebarExpansion, useSidebarHoverOverlay, useMobileDrawer, useShellNavigationOpenRequest } from '@/composables/useSidebarExpansion'
import { useNavigationDock } from '@/composables/useNavigationDock'
import { useDockInsets } from '@/composables/useDockInsets'
import { MOBILE_HEADER_HEIGHT_PX, NAV_DRAWER_MOBILE_PX, NAV_RAIL_COLLAPSED_PX, NAV_RAIL_EXPANDED_PX } from '@/composables/useLayoutInsets'
import { pageMargins } from '@/lib/dockLayout'
import { AGENTS_LAUNCHER_BOTTOM_CLEARANCE_PX } from '@/lib/overlayResize'
import { useAddonDocksStore } from '@/stores/addonDocks'
import { normalizeNavFilterQuery, shouldHandleQuickSearchShortcut } from '@/composables/navFilter'
import { restoreFocusTarget, subscribeShellMainInert, trapTabInContainer } from '@/portalkit/focusTrap'
import AccountAccessMenu from '@/components/AccountAccessMenu.vue'
import NavigationCustomizer from '@/components/NavigationCustomizer.vue'
import WorkspaceOverflowMenu from '@/components/WorkspaceOverflowMenu.vue'
import WorkspaceSwitcher from '@/components/WorkspaceSwitcher.vue'
import FirstWorkspaceWizard from '@/components/FirstWorkspaceWizard.vue'
import NavIcon from '@/components/NavIcon.vue'
import ModalDialog from '@/portalkit/ModalDialog.vue'
import { toast } from '@/portalkit/toast'
import {
  ArrowLeft,
  Blocks,
  Building2,
  ChevronRight,
  CreditCard,
  FolderTree,
  Hexagon,
  Home,
  GripHorizontal,
  GripVertical,
  PanelLeftClose,
  PanelLeftOpen,
  Plug,
  Search,
  SlidersHorizontal,
  Users,
  X,
  Command,
} from 'lucide-vue-next'
import type { SettingsNavGroup, SettingsNavIcon } from '@/components/settings/settingsNavigation'
import {
  activeChild,
  filterNavGroups,
  isActiveRoute,
  resolveWorkspaceNavigation,
  type NavGroup,
  type NavItem,
  type WorkspaceNavigation,
} from '@/lib/shellNavigation'

const { scopePath, routePath } = useScopedNavigation()

const auth = useAuthStore()
const tenantStore = useTenantStore()
const layoutProps = defineProps<{
  fullBleed?: boolean
  settingsMode?: boolean
  settingsTitle?: string
  settingsBackTo?: string
  settingsBackLabel?: string
  settingsNavGroups?: readonly SettingsNavGroup[]
}>()

const settingsNavIconMap: Record<SettingsNavIcon, typeof SlidersHorizontal> = {
  general: SlidersHorizontal,
  members: Users,
  mcp: Plug,
  organization: Building2,
  workspaces: FolderTree,
  billing: CreditCard,
}
const isSettingsMode = computed(() => Boolean(layoutProps.settingsMode))

const router = useRouter()
const route = useRoute()

// Empty-org guard: when the active org has zero workspaces (after fetch
// completes), every workspace-scoped page would try to query a cluster
// that doesn't exist. Replace the slot with the create-workspace wizard
// instead. Pages that don't need a workspace — the settings page — render
// normally so the user keeps a non-blocked path to manage orgs/workspaces.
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
  if (!list || list.length > 0) return false
  const path = routePath.value
  if (path === '/workspaces' || path === '/settings' || path.startsWith('/settings/')) return false
  if (path === '/organizations' || path.startsWith('/organizations/')) return false
  return true
})

// An explicit organization switch intentionally leaves workspaceUUID empty.
// Keep workspace-scoped routes from rendering against auth.clusterName's
// previous transport target while the user is in that org-only state. The
// settings surfaces are deliberately workspace-optional.
watchEffect(() => {
  if (!auth.token || !tenantStore.orgUUID || tenantStore.workspaceUUID) return
  const list = tenantStore.workspacesByOrg[tenantStore.orgUUID]
  if (!list || list.length === 0) return
  const path = routePath.value
  if (path === '/workspaces' || path === '/settings' || path.startsWith('/settings/') || path === '/organizations' || path.startsWith('/organizations/')) return
  void router.replace(`/${tenantStore.orgUUID}/workspaces`)
})

// The terminal dock sits over the bottom of the page; the page ends above it,
// and the Agents side panel reserves the right edge of the main canvas. The
// panels add-on docks attach to the sides (dock.reserve) take room beside the
// page too, full-bleed pages included, so the page is laid out beside them
// rather than under them (lib/dockLayout.ts).
const agentsOverlay = useAgentsOverlayStore()
const terminalStore = useTerminalSessionsStore()
const addonDocks = useAddonDocksStore()
const dockLayout = useDockInsets()
const margins = computed(() => pageMargins({
  reserved: addonDocks.reserved,
  insets: dockLayout.insets.value,
  navigation: { left: dockLayout.navigation.value.left, right: dockLayout.navigation.value.right },
  agentsPanelWidth: agentsOverlay.sidePanelWidth,
  viewportWidth: dockLayout.viewportWidth.value,
}))
const mainStyle = computed(() => {
  if (gettingStartedFocused.value) return undefined
  const terminalVisible = terminalStore.isVisible && terminalStore.sessions.length > 0 && !terminalStore.panelState.isFullscreen
  const terminalHeight = terminalVisible ? (terminalStore.panelState.isMinimized ? 44 : terminalStore.panelState.height) + 16 : 0
  const launcherReserve = !narrow.value && !layoutProps.fullBleed && agentsOverlay.chatLauncherVisible ? AGENTS_LAUNCHER_BOTTOM_CLEARANCE_PX : 0
  const paddingBottom = terminalHeight + launcherReserve
  return {
    ...(margins.value.left ? { marginLeft: `${margins.value.left}px` } : {}),
    ...(margins.value.right ? { marginRight: `${margins.value.right}px` } : {}),
    ...(paddingBottom > 0 ? { paddingBottom: `${paddingBottom}px` } : {}),
  }
})

// The rail's width, from the one place the docks read it too.
const railWidth = (expanded: boolean) => `${expanded ? NAV_RAIL_EXPANDED_PX : NAV_RAIL_COLLAPSED_PX}px`

const mainClass = computed(() => [
  'relative z-10 min-h-0 min-w-0 flex-1',
  {
    'railgrid-shell-main--chat-closing': agentsOverlay.sidePanelClosing,
    'railgrid-shell-main--chat-launcher': !narrow.value && agentsOverlay.chatLauncherVisible,
  },
  layoutProps.fullBleed ? 'overflow-hidden p-0' : 'overflow-y-auto px-4 py-5 sm:px-8',
])

const slotClass = computed(() => [
  'relative z-10',
  // Single source of truth for page content width: every non-full-bleed page
  // renders in the SAME fluid full-width column so the layout doesn't shift
  // when navigating. Pages must NOT add their own mx-auto/max-w-* wrapper —
  // that reintroduces per-page width drift. Wide-screen density comes from
  // responsive grid columns inside each page, not from capping the column.
  // Full-bleed pages opt out and manage their own width.
  layoutProps.fullBleed ? 'h-full min-h-0' : 'w-full',
])

// Settings lives in the account-and-access menu rather than competing as a
// primary destination. The same menu is shared by vertical, horizontal, and
// floating chrome.
//
// The add-ons the workspace has bound follow, each with the pages it brings.
const addonsStore = useAddonsStore()
watch(
  () => [tenantStore.orgUUID, tenantStore.activeWorkspace?.uuid, tenantStore.activeWorkspace?.clusterName, tenantStore.activeWorkspace?.type] as const,
  ([org, workspace, cluster, type]) => {
    // An add-on's own workspace binds nothing, and has no catalog.
    if (!org || !workspace || !cluster || type === 'Addon') addonsStore.clear()
    else if (addonsStore.scope !== `${org}:${workspace}`) void addonsStore.load(org, workspace)
  },
  { immediate: true },
)
const consoleItems = computed<NavItem[]>(() => [{ label: 'Home', to: scopePath('/'), icon: Home, exact: true }])
// The add-ons, resolved from the workspace's saved layout (or out-of-box defaults).
// The sidebar lists each entry's sections below it; the horizontal and floating
// docks show the ordered entries flat.
const canCustomizeNav = computed(() => {
  const workspace = tenantStore.activeWorkspace
  return Boolean(
    tenantStore.orgUUID
    && workspace?.clusterName
    && workspace.type !== 'Addon'
    && workspace.role === 'admin'
    && addonsStore.loaded,
  )
})
const resolvedNav = computed(() =>
  resolveWorkspaceNavigation(addonsStore.withPages, scopePath, tenantStore.activeWorkspace?.navigation),
)
const searchableNavGroups = computed<NavGroup[]>(() => {
  const groups: NavGroup[] = []
  if (resolvedNav.value.topItems.length) {
    groups.push({ key: 'top', items: resolvedNav.value.topItems })
  }
  groups.push(...resolvedNav.value.sections)
  if (resolvedNav.value.overflowItems.length) {
    groups.push({ key: 'overflow', label: 'MORE', items: resolvedNav.value.overflowItems })
  }
  return groups
})
// The add-on catalog, where the workspace has one (an add-on's own workspace
// binds nothing). It sits at the foot of the dock, by the account menu.
const catalogItem = computed<NavItem | null>(() => {
  const workspace = tenantStore.activeWorkspace
  if (!workspace?.clusterName || workspace.type === 'Addon') return null
  return { label: 'Add-ons', to: scopePath('/addons'), icon: Blocks, exact: true }
})
const staticNavItems = computed<NavItem[]>(() => [
  ...consoleItems.value,
  ...resolvedNav.value.topItems,
  ...resolvedNav.value.sections.flatMap(group => group.items),
  ...resolvedNav.value.overflowItems,
  ...(catalogItem.value ? [catalogItem.value] : []),
])

// Bind the browser route to the pure shell-navigation predicates. Keeping
// this adapter local makes the template concise while the matching rules can
// be exercised independently of Vue and router state.
const isActive = (path: string, exact = false, excludePrefixes?: readonly string[]) =>
  isActiveRoute(route.path, path, exact, excludePrefixes)

function handleLogout() {
  auth.logout()
  router.push('/login')
}

// --- Collapsible + hover-to-expand sidebar rail ---
// The vertical dock defaults to a 56px icon rail so the canvas isn't taxed by
// a permanent label column. Hovering the unpinned rail temporarily expands it
// as an overlay (240px) without shifting the page; clicking the pin toggle
// locks it open and persists per browser.
const { sidebarExpanded, sidebarHovered, narrow, toggleSidebar, openNarrowSidebar, closeNarrowSidebar } = useSidebarExpansion()
const shellRootRef = ref<HTMLElement | null>(null)
const openShellNavRequest = useShellNavigationOpenRequest()
const mobileFullBleedHiddenChrome = computed(() => !gettingStartedFocused.value && narrow.value && Boolean(layoutProps.fullBleed) && route.name !== 'dashboard')
watch(openShellNavRequest, () => {
  if (narrow.value) openNarrowSidebar()
})

function syncMobileViewportHeight() {
  const el = shellRootRef.value
  if (!el || typeof window === 'undefined') return
  const vv = window.visualViewport
  if (narrow.value && vv && vv.height > 0) {
    el.style.setProperty('--app-viewport-height', `${Math.round(vv.height)}px`)
  } else {
    el.style.removeProperty('--app-viewport-height')
  }
}
watch(narrow, syncMobileViewportHeight)

const mobileDrawerOpen = computed(() => !gettingStartedFocused.value && narrow.value && sidebarExpanded.value)
let mobileDrawerPrevFocus: HTMLElement | null = null
function onMobileDrawerKeydown(event: KeyboardEvent) {
  if (!mobileDrawerOpen.value) return
  if (event.key === 'Tab') {
    trapTabInContainer(event, dockedRef.value)
  }
}
watch(mobileDrawerOpen, (open, prev) => {
  if (typeof window === 'undefined' || typeof document === 'undefined') return
  if (open && !prev) {
    mobileDrawerPrevFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
    window.addEventListener('keydown', onMobileDrawerKeydown, true)
  } else if (!open && prev) {
    window.removeEventListener('keydown', onMobileDrawerKeydown, true)
    const target = mobileDrawerPrevFocus
    mobileDrawerPrevFocus = null
    if (!mobileMenuTriggerRef.value) restoreFocusTarget(target)
  }
})
const shellModalInert = ref(false)
let unsubscribeShellMainInert: (() => void) | null = null
onMounted(() => {
  unsubscribeShellMainInert = subscribeShellMainInert((active) => {
    shellModalInert.value = active
  })
})
onUnmounted(() => {
  unsubscribeShellMainInert?.()
  unsubscribeShellMainInert = null
  shellModalInert.value = false
  window.removeEventListener('keydown', onMobileDrawerKeydown, true)
  if (mobileDrawerOpen.value && !mobileMenuTriggerRef.value) restoreFocusTarget(mobileDrawerPrevFocus)
  mobileDrawerPrevFocus = null
})

const workspaceOverflowOpen = ref(false)
const customizingNav = ref(false)
const navSaving = ref(false)
const navSaveError = ref('')
const navFilterQuery = ref('')
const navFilterInputRef = ref<HTMLInputElement | null>(null)
const navFilterFocused = ref(false)
const mobileMenuTriggerRef = ref<HTMLButtonElement | null>(null)
const mobileDrawerCloseRef = ref<HTMLButtonElement | null>(null)

const {
  sidebarFocused,
  isPinnedDesktopSidebar,
  effectiveSidebarExpanded,
  isHoverOverlay,
  clearHoverEnterTimer,
  clearSidebarHoverTimers,
  resetSidebarHover,
  collapseHoverIfIdle,
  scheduleHoverIdleCheck,
  onSidebarMouseEnter,
  onSidebarMouseLeave,
  onSidebarFocusIn,
  onSidebarFocusOut,
} = useSidebarHoverOverlay({
  asideRef: () => dockedRef.value,
  sidebarExpanded,
  sidebarHovered,
  narrow,
  isBlocked: () => isSettingsMode.value || navFilterFocused.value || workspaceOverflowOpen.value || customizingNav.value,
  extraExpanded: () => isSettingsMode.value || workspaceOverflowOpen.value || customizingNav.value,
  isKeyboardFocusTarget: target => target === navFilterInputRef.value,
})
const isMacPlatform = typeof navigator !== 'undefined' && /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent)
const quickSearchShortcutLabel = isMacPlatform ? 'Cmd+K' : 'Ctrl+K'

function onNavFilterFocusOut() {
  navFilterFocused.value = false
  collapseHoverIfIdle()
}

async function openSidebarQuickSearch() {
  if (!effectiveSidebarExpanded.value) {
    if (narrow.value) toggleSidebar()
    else sidebarHovered.value = true
  }
  await nextTick()
  navFilterInputRef.value?.focus()
}

function onGlobalQuickSearchKeydown(event: KeyboardEvent) {
  if (isSettingsMode.value) return
  if (!shouldHandleQuickSearchShortcut(event, {
    gettingStartedFocused: gettingStartedFocused.value,
    isVerticalDock: isVerticalDock.value,
    filterInputEl: navFilterInputRef.value,
  })) {
    return
  }
  event.preventDefault()
  void openSidebarQuickSearch()
}

const { closeMobileDrawerAndFocus } = useMobileDrawer({
  asideRef: () => dockedRef.value,
  triggerRef: mobileMenuTriggerRef,
  closeButtonRef: mobileDrawerCloseRef,
  narrow,
  sidebarExpanded,
  closeNarrowSidebar,
})

onMounted(() => {
  window.addEventListener('keydown', onGlobalQuickSearchKeydown)
  syncMobileViewportHeight()
  window.visualViewport?.addEventListener('resize', syncMobileViewportHeight)
  window.visualViewport?.addEventListener('scroll', syncMobileViewportHeight)
})

onUnmounted(() => {
  window.removeEventListener('keydown', onGlobalQuickSearchKeydown)
  window.visualViewport?.removeEventListener('resize', syncMobileViewportHeight)
  window.visualViewport?.removeEventListener('scroll', syncMobileViewportHeight)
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
} = useNavigationDock(
  computed(() => !narrow.value && (isSettingsMode.value || sidebarExpanded.value)),
  computed(() => gettingStartedFocused.value ? 0 : agentsOverlay.sidePanelWidth),
  narrow,
  isSettingsMode,
)

const isDrawerLabelsVisible = computed(() => narrow.value || isSettingsMode.value || effectiveSidebarExpanded.value)
const isMobileTransparentHeader = computed(() =>
  narrow.value && route.name === 'dashboard' && Boolean(layoutProps.fullBleed),
)
const mobilePageTitle = computed(() => {
  if (isMobileTransparentHeader.value) return ''
  for (const item of consoleItems.value) {
    if (isActive(item.to, item.exact, item.excludePrefixes)) return item.label
  }
  for (const group of searchableNavGroups.value) {
    for (const item of group.items) {
      const child = activeChild(route.path, item)
      if (child) return child.label
      if (isActive(item.to, item.exact, item.excludePrefixes)) return item.label
    }
  }
  if (catalogItem.value && isActive(catalogItem.value.to, true)) return catalogItem.value.label
  if (isSettingsMode.value) {
    if (layoutProps.settingsTitle) return layoutProps.settingsTitle
    const activeItem = layoutProps.settingsNavGroups?.flatMap(group => group.items).find(item => item.active)
    if (activeItem) return activeItem.label
  }
  const path = routePath.value.replace(/\/+$/, '')
  if (path === '/settings/workspaces/mcp') return 'MCP & tokens'
  if (path === '/settings/workspaces/members' || path === '/settings/organizations/members') return 'Members'
  if (path === '/settings/organizations/workspaces') return 'Workspaces'
  if (path === '/settings/organizations/billing') return 'Plan & billing'
  if (path === '/settings/workspaces' || path === '/settings/organizations') return 'General'
  if (path.startsWith('/settings')) return 'Settings'
  if (path.startsWith('/mcp')) return 'MCP & tokens'
  if (path.startsWith('/organizations')) return 'Organizations'
  if (path.startsWith('/workspaces')) return 'Workspaces'
  return tenantStore.activeWorkspace?.displayName?.trim() || 'Railgrid'
})
const mobileAskAgentLabel = computed(() => {
  const name = (agentsOverlay.agent && agentsOverlay.agents.some(a => a.name === agentsOverlay.agent)
    ? agentsOverlay.agent
    : preferredOverlayAgentName(agentsOverlay.agents)) || null
  const label = name ? (agentsOverlay.agents.find(a => a.name === name)?.displayName || name) : ''
  return label ? `Open ${label} chat` : 'Ask an agent'
})

async function toggleSidebarAndFocus() {
  clearSidebarHoverTimers()
  const wasExpanded = sidebarExpanded.value
  if (wasExpanded) {
    sidebarHovered.value = false
  }
  toggleSidebar()
  await nextTick()
  if (narrow.value) {
    if (wasExpanded) mobileMenuTriggerRef.value?.focus()
    return
  }
  if (document.activeElement === document.body) dockedRef.value?.querySelector<HTMLButtonElement>('.shell-sidebar-toggle')?.focus()
}
watch(() => route.fullPath, () => {
  if (narrow.value) closeNarrowSidebar()
  else if (!sidebarExpanded.value) {
    navFilterQuery.value = ''
    sidebarFocused.value = false
    clearHoverEnterTimer()
    collapseHoverIfIdle()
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

const activeNavFilterQuery = computed(() =>
  normalizeNavFilterQuery(navFilterQuery.value, effectiveSidebarExpanded.value),
)

const filteredConsoleItems = computed(() => consoleItems.value.filter(item => !activeNavFilterQuery.value || item.label.toLowerCase().includes(activeNavFilterQuery.value)))
const filteredSearchGroups = computed(() => filterNavGroups(searchableNavGroups.value, activeNavFilterQuery.value))
const displayedNavGroups = computed<NavGroup[]>(() => {
  if (activeNavFilterQuery.value) return filteredSearchGroups.value
  const groups: NavGroup[] = []
  if (resolvedNav.value.topItems.length) {
    groups.push({ key: 'top', items: resolvedNav.value.topItems })
  }
  groups.push(...resolvedNav.value.sections)
  return groups
})

function onWorkspaceOverflowOpenChange(open: boolean) {
  workspaceOverflowOpen.value = open
  if (!open) {
    scheduleHoverIdleCheck()
  }
}

function openCustomizer() {
  if (!canCustomizeNav.value) return
  navSaveError.value = ''
  navFilterQuery.value = ''
  workspaceOverflowOpen.value = false
  customizingNav.value = true
  if (isVerticalDock.value && narrow.value && !sidebarExpanded.value) {
    toggleSidebar()
  }
}

function closeCustomizer() {
  if (navSaving.value) return
  customizingNav.value = false
  navSaveError.value = ''
  scheduleHoverIdleCheck()
}

async function handleSaveNavigation(nextNav: WorkspaceNavigation | null) {
  const org = tenantStore.orgUUID
  const ws = tenantStore.activeWorkspace?.uuid
  if (!org || !ws || navSaving.value) return
  navSaving.value = true
  navSaveError.value = ''
  try {
    const result = await tenantStore.patchWorkspaceNavigation(org, ws, nextNav)
    if (tenantStore.orgUUID !== org || tenantStore.activeWorkspace?.uuid !== ws) return
    if (!result.ok) {
      navSaveError.value = result.error || 'Could not save navigation layout.'
      toast('error', navSaveError.value)
      return
    }
    customizingNav.value = false
    toast('ok', nextNav === null ? 'Navigation reset to defaults.' : 'Workspace navigation saved.')
    scheduleHoverIdleCheck()
  } finally {
    navSaving.value = false
  }
}

watch(
  [() => tenantStore.orgUUID, () => tenantStore.activeWorkspace?.uuid, canCustomizeNav],
  ([org, ws, allowed], [prevOrg, prevWs]) => {
    if (org !== prevOrg || ws !== prevWs || !allowed) {
      customizingNav.value = false
      navSaveError.value = ''
    }
  },
)

// An add-on's sections show while a person is in it, and while a search
// matches them. The chevron overrides that for as long as the page is open.
const sectionOverrides = ref<Record<string, boolean>>({})
function sectionsOpen(item: NavItem): boolean {
  if (!item.children?.length || !effectiveSidebarExpanded.value) return false
  if (activeNavFilterQuery.value) return true
  return sectionOverrides.value[item.to] ?? isActive(item.to, item.exact, item.excludePrefixes)
}
function toggleSections(item: NavItem) {
  sectionOverrides.value = { ...sectionOverrides.value, [item.to]: !sectionsOpen(item) }
}
// An add-on's own row is the current page unless one of its sections, shown
// below it, is.
function inShownSection(item: NavItem): boolean {
  return sectionsOpen(item) && !!activeChild(route.path, item)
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
  <div ref="shellRootRef" class="railgrid-shell-root relative flex bg-surface" :class="layoutClass" :style="gettingStartedFocused ? undefined : layoutInsetsStyle">
    <span :id="dockHintId" class="sr-only">{{ dockHintText }}</span>
    <!-- Edge snap hint overlays -->
    <Transition name="fade">
      <div v-if="!gettingStartedFocused && !narrow && nearEdge === 'left'" :style="{ width: railWidth(sidebarExpanded) }" class="absolute inset-y-0 left-0 z-[calc(var(--k-layer-menu)-1)] rounded-r-xl bg-accent/10 border-r border-accent/40" />
    </Transition>
    <Transition name="fade">
      <div v-if="!gettingStartedFocused && !narrow && nearEdge === 'right'" :style="{ width: railWidth(sidebarExpanded) }" class="absolute inset-y-0 right-0 z-[calc(var(--k-layer-menu)-1)] rounded-l-xl bg-accent/10 border-l border-accent/40" />
    </Transition>
    <Transition name="fade">
      <div v-if="!gettingStartedFocused && !narrow && nearEdge === 'top'" class="absolute inset-x-0 top-0 z-[calc(var(--k-layer-menu)-1)] h-11 rounded-b-xl bg-accent/10 border-b border-accent/40" />
    </Transition>
    <Transition name="fade">
      <div v-if="!gettingStartedFocused && !narrow && nearEdge === 'bottom'" class="absolute inset-x-0 bottom-0 z-[calc(var(--k-layer-menu)-1)] h-11 rounded-t-xl bg-accent/10 border-t border-accent/40" />
    </Transition>

    <!-- Mobile slide-over drawer backdrop scrim -->
    <Transition name="fade">
      <div
        v-if="!gettingStartedFocused && narrow && sidebarExpanded"
        class="shell-drawer-scrim fixed inset-0 bg-black/45"
        aria-hidden="true"
        @pointerdown.stop.prevent="closeMobileDrawerAndFocus"
        @click.stop.prevent
      />
    </Transition>

    <!-- VERTICAL SIDEBAR (left or right)
         On mobile (< 768px), renders as a 260px full-height slide-over drawer
         with 0px flex spacer so <main> gets 100% viewport width.
         On desktop unpinned mode, keep a static 56px rail spacer in flex flow
         and keep <aside> out-of-flow so hover collapse never shifts <main>. -->
    <div v-if="!gettingStartedFocused && isVerticalDock && !isSettingsMode && !isPinnedDesktopSidebar && !narrow" aria-hidden="true" class="flex-shrink-0" :style="{ width: railWidth(false) }" :class="dockState.mode === 'left' ? 'order-first' : 'order-last'" />
    <aside
      v-if="!gettingStartedFocused && ((isVerticalDock && !mobileFullBleedHiddenChrome) || (narrow && sidebarExpanded))"
      ref="dockedRef"
      class="railgrid-shell-aside z-50 flex flex-shrink-0 flex-col overflow-hidden border-border-default bg-surface-raised px-2"
      :class="[
        narrow
          ? [
              'shell-sidebar-mobile fixed inset-y-0 left-0 h-dvh border-r motion-safe:transition-transform motion-safe:duration-200 motion-safe:ease-out',
              sidebarExpanded ? 'translate-x-0 shell-sidebar-overlay--left' : '-translate-x-full pointer-events-none',
            ]
          : isSettingsMode
            ? [
                'h-full py-3 order-first border-r relative',
              ]
            : [
                'h-full py-3 transition-[width,box-shadow] duration-200 ease-out',
                dockState.mode === 'left' ? 'order-first border-r' : 'order-last border-l',
                !isPinnedDesktopSidebar
                  ? (dockState.mode === 'left' ? 'absolute inset-y-0 left-0' : 'absolute inset-y-0 right-0')
                  : 'relative',
                isHoverOverlay
                  ? (dockState.mode === 'left' ? 'shell-sidebar-overlay--left' : 'shell-sidebar-overlay--right')
                  : '',
              ],
      ]"
      :style="{ width: narrow ? `${NAV_DRAWER_MOBILE_PX}px` : railWidth(isSettingsMode || effectiveSidebarExpanded) }"
      :inert="narrow && !sidebarExpanded"
      :aria-label="narrow ? 'Navigation drawer' : undefined"
      :role="narrow && sidebarExpanded ? 'dialog' : undefined"
      :aria-modal="narrow && sidebarExpanded ? 'true' : undefined"
      @mouseenter="!isSettingsMode && onSidebarMouseEnter()"
      @mouseleave="!isSettingsMode && onSidebarMouseLeave()"
      @focusin="!isSettingsMode && onSidebarFocusIn($event)"
      @focusout="!isSettingsMode && onSidebarFocusOut($event)"
      @keydown.esc="customizingNav ? closeCustomizer() : (narrow && sidebarExpanded ? closeMobileDrawerAndFocus() : (!isSettingsMode && isHoverOverlay && resetSidebarHover()))"
    >
      <!-- Settings sidebar-swap mode: calm, expanded text-driven nav with
           quiet read-only scope headers and zero competing pickers. -->
      <template v-if="isSettingsMode">
        <div class="flex h-12 shrink-0 items-center gap-1 border-b border-border-default/60 px-1">
          <router-link
            :to="settingsBackTo || scopePath('/')"
            class="shell-nav-link flex h-8 min-w-0 flex-1 items-center gap-2 rounded-md px-2 text-xs font-medium text-text-secondary transition-colors hover:bg-surface-overlay hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          >
            <ArrowLeft class="h-3.5 w-3.5 shrink-0" :stroke-width="1.75" aria-hidden="true" />
            <span class="min-w-0 truncate">{{ settingsBackLabel || 'Back to workspace' }}</span>
          </router-link>
          <button
            v-if="narrow"
            ref="mobileDrawerCloseRef"
            type="button"
            class="shell-mobile-hit36 flex h-9 w-9 shrink-0 items-center justify-center rounded-md border-0 bg-transparent p-0 text-text-secondary transition-colors hover:bg-surface-overlay hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
            aria-label="Close navigation"
            @click="closeMobileDrawerAndFocus"
          >
            <PanelLeftClose class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
          </button>
        </div>

        <nav
          aria-label="Settings navigation"
          class="-mr-1 flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto overflow-x-hidden py-4 pr-1"
          :class="{ 'overscroll-contain shell-nav-scroll-fade pb-4': narrow }"
        >
          <div
            v-for="group in settingsNavGroups"
            :key="group.key"
            class="space-y-1"
          >
            <div class="px-2.5 pb-1 select-none">
              <div class="text-[10px] font-semibold uppercase tracking-[0.14em] text-text-muted">
                {{ group.heading }}
              </div>
              <div v-if="group.scopeLabel" class="mt-0.5 truncate text-xs font-medium text-text-primary">
                {{ group.scopeLabel }}
              </div>
            </div>
            <router-link
              v-for="item in group.items"
              :key="item.id"
              :to="item.to"
              class="shell-nav-link flex h-8 shrink-0 items-center gap-2.5 rounded-md px-2.5 text-xs transition-colors duration-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              :class="item.active ? 'bg-accent-subtle font-medium text-accent shell-nav-active' : 'font-medium text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary'"
              :aria-current="item.active ? 'page' : undefined"
            >
              <span class="relative flex h-4 w-4 shrink-0 items-center justify-center">
                <component :is="settingsNavIconMap[item.icon]" class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
                <span
                  v-if="item.alert"
                  class="absolute -right-0.5 -top-0.5 h-2 w-2 rounded-full bg-danger ring-2 ring-surface-raised"
                  aria-hidden="true"
                />
              </span>
              <span class="min-w-0 flex-1 truncate">{{ item.label }}</span>
              <span v-if="item.alert" class="sr-only">, attention needed</span>
              <span
                v-if="item.count !== undefined && item.count !== null"
                class="text-[11px] tabular-nums text-text-muted"
              >
                {{ item.count }}
              </span>
            </router-link>
          </div>
        </nav>

        <div class="mt-1 shrink-0 border-t border-border-default/60 pt-2">
          <AccountAccessMenu
            :expanded="true"
            :show-undock="false"
            @logout="handleLogout"
          />
        </div>
      </template>

      <template v-else>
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
              v-if="contextStatus.visible && !isDrawerLabelsVisible"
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
          :class="isDrawerLabelsVisible ? 'opacity-100' : 'pointer-events-none opacity-0'"
          :inert="!isDrawerLabelsVisible"
        >
          <WorkspaceSwitcher variant="header" />
        </div>
        <button
          v-if="narrow"
          ref="mobileDrawerCloseRef"
          type="button"
          class="shell-mobile-hit36 ml-1 flex h-9 w-9 shrink-0 items-center justify-center rounded-md border-0 bg-transparent p-0 text-text-secondary transition-colors hover:bg-surface-overlay hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          aria-label="Close navigation"
          @click="closeMobileDrawerAndFocus"
        >
          <PanelLeftClose class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </div>

      <div v-if="contextStatus.visible && isDrawerLabelsVisible && !customizingNav" class="shell-vertical-ops-row mt-1.5 flex min-w-0 items-center px-2">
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

      <NavigationCustomizer
        v-if="customizingNav"
        variant="sidebar"
        :addons="addonsStore.withPages"
        :scope-path="scopePath"
        :saved-navigation="tenantStore.activeWorkspace?.navigation ?? null"
        :saving="navSaving"
        :error="navSaveError"
        @save="handleSaveNavigation"
        @cancel="closeCustomizer"
      />

      <template v-else>
      <!-- Quick search (Ctrl+K / Cmd+K): fixed 36px height + anchored icon
           column prevents vertical/horizontal jump on expand/collapse. -->
      <div class="py-1.5">
        <div
          class="flex items-center overflow-hidden rounded-md transition-colors duration-150"
          :class="[
            narrow ? 'h-9' : 'h-8',
            isDrawerLabelsVisible ? 'border border-border-default bg-surface-overlay/70 pr-2 focus-within:border-accent focus-within:ring-1 focus-within:ring-accent/30' : 'border border-transparent',
          ]"
        >
          <button
            v-if="!isDrawerLabelsVisible"
            type="button"
            aria-label="Quick search navigation"
            :title="`Quick search (${quickSearchShortcutLabel})`"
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
              placeholder="Quick search..."
              class="shell-quick-search-input min-w-0 flex-1 bg-transparent text-text-primary placeholder:text-text-secondary/80 focus:outline-none"
              :class="narrow ? 'text-[16px]' : 'text-xs'"
              @focus="navFilterFocused = true"
              @blur="onNavFilterFocusOut"
              @keydown.esc.stop="navFilterQuery = ''; navFilterInputRef?.blur()"
            />
            <button
              v-if="navFilterQuery"
              type="button"
              aria-label="Clear quick search"
              class="shell-quick-search-clear k-btn k-btn--text flex h-5 w-5 shrink-0 items-center justify-center rounded-sm p-0 text-text-secondary hover:text-text-primary"
              @click="navFilterQuery = ''; navFilterInputRef?.focus()"
            >
              <X class="h-3 w-3" :stroke-width="2" />
            </button>
            <kbd v-else-if="!narrow" class="inline-flex shrink-0 items-center gap-0.5 font-mono text-[10px] text-text-secondary/80" aria-hidden="true">
              <template v-if="isMacPlatform"><Command class="h-2.5 w-2.5" :stroke-width="2" />K</template>
              <template v-else>Ctrl+K</template>
            </kbd>
          </template>
        </div>
      </div>

      <!-- Scrollable nav region: the only part of the dock that grows, so
           it scrolls internally instead of pushing the footer controls off
           screen. min-h-0 lets it shrink below its content height inside
           the flex column; the header above and footer below stay pinned. -->
      <nav aria-label="Primary navigation"
        class="-mr-1 flex min-h-0 flex-1 flex-col overflow-y-auto overflow-x-hidden pr-1"
        :class="{ '[scrollbar-width:none]': !isDrawerLabelsVisible, 'overscroll-contain shell-nav-scroll-fade pb-4': narrow }"
      >
      <router-link
        v-for="consoleItem in filteredConsoleItems"
        :key="consoleItem.to"
        :to="consoleItem.to"
        class="shell-nav-link flex h-8 shrink-0 items-center rounded-md text-xs font-medium transition-colors duration-200"
        :class="isActive(consoleItem.to, true) ? 'bg-accent-subtle text-accent shell-nav-active' : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary'"
        :title="isDrawerLabelsVisible ? undefined : consoleItem.label"
        :aria-label="isDrawerLabelsVisible ? undefined : consoleItem.label"
        :aria-current="isActive(consoleItem.to, true) ? 'page' : undefined"
      >
        <span class="flex h-8 w-10 shrink-0 items-center justify-center">
          <NavIcon :item="consoleItem" class="h-4 w-4" />
        </span>
        <span class="min-w-0 truncate pr-2 transition-opacity duration-150" :class="isDrawerLabelsVisible ? 'opacity-100' : 'opacity-0'">{{ consoleItem.label }}</span>
      </router-link>

      <!-- Navigation groups: unlabeled top items (Threads), then customizable sections and More overflow. -->
      <template v-for="(group, groupIndex) in displayedNavGroups" :key="group.key">
        <div v-if="group.label" class="mt-2 mb-1 flex h-4 shrink-0 items-center">
          <span
            v-if="isDrawerLabelsVisible"
            class="px-2.5 text-[10px] font-semibold uppercase leading-none tracking-[0.12em] text-text-secondary/80 select-none"
          >
            {{ group.label }}
          </span>
          <span v-else class="mx-2 h-px w-full bg-border-default/60" role="separator" :title="group.label" />
        </div>
        <div v-else-if="groupIndex > 0" class="mx-2 my-1.5 h-px shrink-0 bg-border-default/60" role="separator" />
        <template v-for="item in group.items" :key="item.to">
          <div
            class="shell-nav-row flex h-8 shrink-0 items-center rounded-md text-xs font-medium transition-colors duration-200"
            :class="isActive(item.to, item.exact, item.excludePrefixes) && !inShownSection(item)
              ? 'bg-accent-subtle text-accent shell-nav-active'
              : isActive(item.to, item.exact, item.excludePrefixes)
                ? 'text-text-primary'
                : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary'"
          >
            <router-link
              :to="item.to"
              class="shell-nav-link flex h-8 min-w-0 flex-1 items-center rounded-md focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              :title="isDrawerLabelsVisible ? undefined : item.label"
              :aria-label="isDrawerLabelsVisible ? undefined : item.label"
              :aria-current="isActive(item.to, item.exact, item.excludePrefixes) && !inShownSection(item) ? 'page' : undefined"
            >
              <span class="flex h-8 w-10 shrink-0 items-center justify-center">
                <NavIcon :item="item" class="h-4 w-4" />
              </span>
              <span class="min-w-0 flex-1 truncate pr-2 transition-opacity duration-150" :class="isDrawerLabelsVisible ? 'opacity-100' : 'opacity-0'">{{ item.label }}</span>
              <span
                v-if="item.badgeKey === 'agents' && isDrawerLabelsVisible && agentsOverlay.agentsScope === agentsOverlay.scope && agentsOverlay.agents.length"
                class="pr-2 text-[11px] text-text-secondary tabular-nums"
              >
                {{ agentsOverlay.agents.length }}
              </span>
            </router-link>
            <button
              v-if="item.children?.length && isDrawerLabelsVisible && !activeNavFilterQuery"
              type="button"
              class="shell-nav-sections-toggle mr-1 flex h-6 w-6 shrink-0 items-center justify-center rounded-md border-0 bg-transparent p-0 text-text-secondary/80 transition-colors hover:bg-surface-overlay hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              :aria-label="sectionsOpen(item) ? `Hide ${item.label} sections` : `Show ${item.label} sections`"
              :aria-expanded="sectionsOpen(item)"
              @click="toggleSections(item)"
            >
              <ChevronRight class="h-3 w-3 transition-transform duration-150 motion-reduce:transition-none" :class="sectionsOpen(item) ? 'rotate-90' : ''" :stroke-width="2" aria-hidden="true" />
            </button>
          </div>
          <div v-if="sectionsOpen(item)" role="group" :aria-label="`${item.label} sections`" class="shell-nav-sections mb-0.5 ml-[19px] flex shrink-0 flex-col border-l border-border-default/70 pl-[13px]">
            <router-link
              v-for="child in item.children"
              :key="child.to"
              :to="child.to"
              class="shell-nav-link flex h-7 shrink-0 items-center rounded-md px-2 text-xs transition-colors duration-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              :class="isActive(child.to) ? 'bg-accent-subtle font-medium text-accent' : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary'"
              :aria-current="isActive(child.to) ? 'page' : undefined"
            >
              <span class="min-w-0 truncate">{{ child.label }}</span>
            </router-link>
          </div>
        </template>
      </template>

      <template v-if="!activeNavFilterQuery && (resolvedNav.overflowItems.length || canCustomizeNav)">
        <div
          v-if="resolvedNav.sections.length === 0"
          class="mx-2 my-1.5 h-px shrink-0 bg-border-default/60"
          role="separator"
        />
        <WorkspaceOverflowMenu
          :items="resolvedNav.overflowItems"
          :can-customize="canCustomizeNav"
          :expanded="isDrawerLabelsVisible"
          :dock-side="dockState.mode === 'right' ? 'right' : 'left'"
          :is-item-active="item => isActive(item.to, item.exact, item.excludePrefixes)"
          :is-child-active="path => isActive(path)"
          @customize="openCustomizer"
          @open-change="onWorkspaceOverflowOpenChange"
        />
      </template>

      <div
        v-if="isDrawerLabelsVisible && navFilterQuery.trim() && !filteredConsoleItems.length && !filteredSearchGroups.length"
        class="px-3 py-4 text-xs text-text-secondary"
        role="status"
      >
        No matching pages
      </div>

      </nav>
      <!-- end scrollable nav region -->

      <div class="mt-1 shrink-0 border-t border-border-default/60 pt-2 space-y-1">
        <router-link
          v-if="catalogItem"
          :to="catalogItem.to"
          class="shell-nav-link flex h-8 shrink-0 items-center rounded-md text-xs font-medium transition-colors duration-200"
          :class="isActive(catalogItem.to, true) ? 'bg-accent-subtle text-accent shell-nav-active' : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary'"
          :title="isDrawerLabelsVisible ? undefined : catalogItem.label"
          :aria-label="isDrawerLabelsVisible ? undefined : catalogItem.label"
          :aria-current="isActive(catalogItem.to, true) ? 'page' : undefined"
        >
          <span class="flex h-8 w-10 shrink-0 items-center justify-center">
            <NavIcon :item="catalogItem" class="h-4 w-4" />
          </span>
          <span class="min-w-0 truncate pr-2 transition-opacity duration-150" :class="isDrawerLabelsVisible ? 'opacity-100' : 'opacity-0'">{{ catalogItem.label }}</span>
        </router-link>
        <!-- Identity, access, and the infrequent organization context share one
             account flyout. Workspace remains the separate operating control. -->
        <AccountAccessMenu
          :expanded="isDrawerLabelsVisible"
          :show-undock="!narrow && dockState.mode !== 'float'"
          :undock-label="dockActionLabel"
          @undock="resetDockPos"
          @logout="handleLogout"
        />

        <!-- Bottom pin / collapse toggle + dock handle (desktop only) -->
        <div v-if="!narrow" class="flex h-8 items-center justify-between border-t border-border-default/60 pt-1.5">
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
      </template>
      </template>
    </aside>

    <!-- HORIZONTAL BAR (top or bottom) -->
    <nav
      v-if="!gettingStartedFocused && isHorizontalDock && !mobileFullBleedHiddenChrome"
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

      <div class="shell-route-track flex min-w-0 flex-1 items-center gap-1.5 overflow-x-auto railgrid-nav-scroll">
        <router-link
          v-for="item in staticNavItems"
          :key="item.to"
          :to="item.to"
          class="shell-nav-link flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-md px-2.5 py-1 text-[11px] font-medium transition-colors duration-200"
          :class="isActive(item.to, item.exact, item.excludePrefixes) ? 'bg-accent-subtle text-accent shell-nav-active' : 'text-text-secondary hover:bg-surface-overlay/40 hover:text-text-primary'"
          :title="item.label"
          :aria-label="item.label"
          :aria-current="isActive(item.to, item.exact, item.excludePrefixes) ? 'page' : undefined"
        >
          <NavIcon :item="item" class="h-3.5 w-3.5" />
          <span>{{ item.label }}</span>
        </router-link>
      </div>

      <button
        v-if="canCustomizeNav"
        type="button"
        class="shell-nav-customize-btn flex h-7 w-7 shrink-0 items-center justify-center rounded-md border-0 bg-transparent p-0 text-text-secondary transition-colors hover:bg-surface-overlay/50 hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
        aria-label="Customize navigation"
        title="Customize navigation"
        @click="openCustomizer"
      >
        <SlidersHorizontal class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
      </button>

      <AccountAccessMenu
        :show-undock="dockState.mode !== 'float'"
        :undock-label="dockActionLabel"
        @undock="resetDockPos"
        @logout="handleLogout"
      />
    </nav>

    <!-- Mobile 52px top bar: transparent overlay on Home, stacked above <main> everywhere else -->
    <header
      v-if="!gettingStartedFocused && narrow && !mobileFullBleedHiddenChrome"
      class="shell-mobile-header z-30 shrink-0"
      :class="isMobileTransparentHeader
        ? 'fixed inset-x-0 top-0 pointer-events-none bg-transparent'
        : 'relative border-b border-border-subtle bg-surface-raised'"
      :inert="narrow && sidebarExpanded"
    >
      <div class="flex items-center justify-between gap-2 px-2" :style="{ height: `${MOBILE_HEADER_HEIGHT_PX}px` }">
        <button
          ref="mobileMenuTriggerRef"
          type="button"
          class="shell-mobile-hit36 pointer-events-auto relative flex h-9 w-9 shrink-0 items-center justify-center rounded-md border-0 bg-transparent p-0 text-text-primary transition-colors hover:bg-surface-overlay focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          aria-label="Open navigation"
          :aria-expanded="sidebarExpanded"
          @click="toggleSidebarAndFocus"
        >
          <PanelLeftOpen class="h-5 w-5" :stroke-width="1.75" aria-hidden="true" />
          <span
            v-if="contextStatus.visible || contextStatus.live"
            class="absolute right-1.5 top-1.5 h-2 w-2 rounded-full ring-2 ring-surface-raised"
            :class="contextStatus.dotClass"
            aria-hidden="true"
          />
        </button>

        <div
          v-if="!isMobileTransparentHeader"
          class="min-w-0 flex-1 truncate text-center text-xs font-semibold text-text-primary"
        >
          {{ mobilePageTitle }}
        </div>
        <div v-else class="flex-1" aria-hidden="true" />

        <button
          v-if="agentsOverlay.chatLauncherVisible"
          type="button"
          class="shell-mobile-hit36 pointer-events-auto flex h-9 w-9 shrink-0 items-center justify-center rounded-md border-0 bg-accent-subtle p-0 text-accent transition-colors hover:bg-accent/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          :aria-label="mobileAskAgentLabel"
          :title="mobileAskAgentLabel"
          @click="agentsOverlay.openOverlay()"
        >
          <Hexagon class="h-4 w-4" :stroke-width="2" aria-hidden="true" />
        </button>
        <div v-else class="h-9 w-9 shrink-0" aria-hidden="true" />
      </div>
    </header>

    <!-- Main content -->
    <main
      class="railgrid-shell-main"
      :inert="!gettingStartedFocused && (agentsOverlay.sidePanelFullscreen || (narrow && sidebarExpanded) || shellModalInert)"
      :class="mainClass"
      :style="mainStyle"
    >
      <!--
        Keying the slot on auth.clusterName forces the active page to
        unmount + remount when the user switches workspace or org, which
        resets every page's fetch state. The chrome above (sidebar and
        context switchers) stays mounted because the key sits on the slot
        wrapper, not the layout shell.

        When the active org has no workspaces we never get a clusterName,
        so swap the slot out for the create-workspace wizard. A selected
        workspace whose cluster is still provisioning gets a separate pending
        shell; it must never render workspace-scoped content against the old
        auth cluster.
      -->
      <div :key="auth.clusterName ?? 'unauth'" :class="slotClass">
        <FirstWorkspaceWizard v-if="showWorkspaceWizard" />
        <slot v-else />
      </div>
    </main>

    <!-- FLOATING MODE (also shown during drag) -->
    <div
      v-if="!gettingStartedFocused && showFloat && !mobileFullBleedHiddenChrome"
      ref="floatRef"
      class="railgrid-shell-floating fixed z-50 select-none"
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
            :class="isActive(item.to, item.exact, item.excludePrefixes) ? 'active bg-accent-subtle text-accent shell-nav-active' : 'text-text-secondary hover:bg-surface-overlay/40 hover:text-text-primary'"
            :title="item.label"
            :aria-label="item.label"
            :aria-current="isActive(item.to, item.exact, item.excludePrefixes) ? 'page' : undefined"
          >
            <NavIcon :item="item" class="h-3.5 w-3.5" />
            <span>{{ item.label }}</span>
          </router-link>
        </div>

        <div class="mx-0.5 h-5 w-px bg-border-default/40" />

        <button
          v-if="canCustomizeNav"
          type="button"
          class="shell-nav-customize-btn flex h-7 w-7 shrink-0 items-center justify-center rounded-md border-0 bg-transparent p-0 text-text-secondary transition-colors hover:bg-surface-overlay/50 hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          aria-label="Customize navigation"
          title="Customize navigation"
          @click="openCustomizer"
        >
          <SlidersHorizontal class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        </button>

        <AccountAccessMenu
          :show-undock="hasCustomPos && !isDragging"
          :undock-label="dockActionLabel"
          @undock="resetDockPos"
          @logout="handleLogout"
        />
      </div>
    </div>

    <ModalDialog
      :open="customizingNav && !isVerticalDock"
      title="Customize workspace navigation"
      description="Sections and add-on placement apply to everyone in this workspace."
      size="sm"
      :busy="navSaving"
      @close="closeCustomizer"
    >
      <NavigationCustomizer
        v-if="customizingNav && !isVerticalDock"
        variant="modal"
        :addons="addonsStore.withPages"
        :scope-path="scopePath"
        :saved-navigation="tenantStore.activeWorkspace?.navigation ?? null"
        :saving="navSaving"
        :error="navSaveError"
        @save="handleSaveNavigation"
        @cancel="closeCustomizer"
      />
    </ModalDialog>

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

/* Own the compact geometry here so text-button padding cannot crush the SVG. */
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

.railgrid-shell-root {
  height: 100vh;
  height: var(--app-viewport-height, 100dvh);
}

.railgrid-shell-aside,
.railgrid-shell-horizontal,
.railgrid-shell-floating {
  z-index: calc(var(--k-layer-menu, 1000) - 2);
}

.railgrid-shell-aside {
  background-color: var(--color-surface-raised);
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

/* Keep the navigation usable for coarse pointers even though the visual
   system is intentionally dense on desktop. */
@media (pointer: coarse) {
  .shell-drag-handle,
  .shell-sidebar-toggle,
  .shell-brand-link,
  .shell-nav-link,
  .shell-nav-row,
  .shell-nav-sections-toggle,
  .shell-nav-customize-btn,
  .shell-quick-search-clear {
    min-height: 44px;
  }

  .railgrid-shell-horizontal .shell-drag-handle,
  .railgrid-shell-horizontal .shell-brand-link,
  .railgrid-shell-horizontal .shell-nav-link,
  .shell-floating-chrome .shell-drag-handle,
  .shell-floating-chrome .shell-brand-link,
  .shell-floating-chrome .shell-nav-link,
  .shell-sidebar-mobile .shell-nav-sections-toggle,
  .shell-sidebar-mobile .shell-quick-search-clear {
    min-width: 44px;
  }
}

@media (pointer: coarse), (max-width: 767px) {
  .shell-quick-search-input {
    font-size: 16px;
  }
}

/* On a narrow viewport the complete chrome becomes one scroll surface. The
   route track must not create a nested scrollbar that can starve the fixed
   brand, context, and account controls. */
@media (max-width: 767px) {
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

/* Slim, unobtrusive scrollbar for the horizontal nav tracks in
   the top/bottom and floating docks. Without this the default chunky
   scrollbar eats vertical space in the thin bar. */
@supports not selector(::-webkit-scrollbar) {
  .railgrid-nav-scroll {
    scrollbar-width: thin;
    scrollbar-color: var(--color-text-muted) transparent;
  }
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
