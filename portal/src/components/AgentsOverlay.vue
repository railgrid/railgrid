<!--
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
-->

<!--
  The console's Agents overlay (v1's AgentOverlay.vue): a docked, resizable
  side panel over any page of a workspace that has bound the agents add-on,
  with one agent's chat in it. The chat is the agents add-on's own element,
  <railgrid-addon-agents>, loaded through the same trusted-script path as
  its page (addons/addonScript.ts) and told it is an overlay by its context's
  `overlay` field (addons/overlayContext.ts). The element stays mounted across
  collapse and reopen for the same workspace so streams and drafts survive.

  It is hidden when the user is already viewing that same agent's full chat
  page (or on mobile while inside a full-screen workbench/chat surface), and
  steps aside on chat-native pages (Workspace Home and Threads) without closing
  overlay.open so the mounted chat element survives and restores seamlessly
  when returning to other workspace pages. Navigating off a workspace route
  (such as /organizations) collapses and hides the overlay while keeping the
  mounted element alive for the same workspace so streams and drafts survive a
  brief round trip; switching org/workspace detaches it.
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Hexagon, Loader2 } from 'lucide-vue-next'
import AIPaneDivider from '@/agentkit/AIPaneDivider.vue'
import type { AddonContext } from '@/addons/addonContext'
import { useAddonContextUser } from '@/addons/useAddonContextUser'
import { createAddonFetch } from '@/addons/addonFetch'
import { resourceRouteCatalog } from '@/addons/addonResourceRoutes'
import { coreAddonScript, loadAddonScript } from '@/addons/addonScript'
import type { AddonOverlay } from '@/addons/overlayContext'
import { notifySessionExpired } from '@/auth/session'
import { gettingStartedFocused } from '@/composables/gettingStartedFocus'
import { useConsolePage } from '@/composables/useConsolePage'
import { useDockInsets } from '@/composables/useDockInsets'
import { useLayoutInsets } from '@/composables/useLayoutInsets'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { toastBottomOffsetPx } from '@/composables/useToastBottomOffset'
import { maxSidePanelWidth, resizeSidePanel } from '@/lib/overlayResize'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import { useAddonDocksStore } from '@/stores/addonDocks'
import { useAddonsStore } from '@/stores/addons'
import { AGENTS_ADDON, useAgentsOverlayStore } from '@/stores/agentsOverlay'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'
import { addonTrack } from '@/telemetry/install'
import { useTerminalSessionsStore } from '@/stores/terminalSessions'
import { useThemeStore } from '@/stores/theme'

type AddonElement = HTMLElement & { railgridContext: AddonContext | null }

const props = withDefaults(defineProps<{
  workspaceRoute?: boolean
  suspended?: boolean
}>(), {
  workspaceRoute: true,
  suspended: false,
})

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const tenant = useTenantStore()
const theme = useThemeStore()
const addons = useAddonsStore()
const overlay = useAgentsOverlayStore()
const docks = useAddonDocksStore()
const terminal = useTerminalSessionsStore()
const insets = useLayoutInsets()
const dockLayout = useDockInsets()
const { scopePath } = useScopedNavigation()
const { pageContext, resolveTarget, shownByPage } = useConsolePage()

const contextUser = useAddonContextUser(auth)

function routeSubPath(): string[] {
  const rest = route.params.subPath
  return (Array.isArray(rest) ? rest : rest ? [rest] : []).filter(Boolean)
}

const onDashboard = computed(() => route.name === 'dashboard')
const activeProjectName = computed<string | null>(() => {
  if (route.name !== 'addon' || route.params.addon !== AGENTS_ADDON) return null
  const [head, second] = routeSubPath()
  return head === 'projects' && second ? second : null
})
const activeAgentsChatAgent = computed(() => {
  if (route.name !== 'addon' || route.params.addon !== AGENTS_ADDON) return null
  const [section, agent, tab] = routeSubPath()
  if (section !== 'agents' || !agent || tab !== 'chat') return null
  return agent
})
const selectedOrOnlyAgent = computed(() => overlay.agent || (overlay.agents.length === 1 ? overlay.agents[0].name : null))
const onSameAgentChat = computed(() => !!activeAgentsChatAgent.value && activeAgentsChatAgent.value === selectedOrOnlyAgent.value)
const onFullScreenChatPage = computed(() => !!activeAgentsChatAgent.value)

const viewportWidth = ref(typeof window !== 'undefined' ? window.innerWidth : 1280)
const mobileLayout = computed(() => viewportWidth.value < 768)
function updateViewport(): void {
  viewportWidth.value = window.innerWidth
}
onMounted(() => window.addEventListener('resize', updateViewport))

const mount = ref<HTMLElement | null>(null)
const panel = ref<HTMLElement | null>(null)
const launcher = ref<HTMLButtonElement | null>(null)
const loading = ref(false)
const failure = ref('')
const mountedScope = ref('')
const mountedCluster = ref('')
const closing = ref(false)
let closingAnimation: Animation | null = null
let element: AddonElement | null = null
let epoch = 0
let ended = new AbortController()
let addonFetch: AddonContext['fetch'] | null = null

const suppressedByAddon = computed(() => route.name === 'addon' && overlay.addonOverlayMode === 'hidden')
const onChatNativePage = computed(() => onDashboard.value || suppressedByAddon.value)
const offered = computed(() =>
  overlay.available &&
  props.workspaceRoute &&
  !props.suspended &&
  !gettingStartedFocused.value &&
  !onChatNativePage.value &&
  !onSameAgentChat.value &&
  (!onFullScreenChatPage.value || !mobileLayout.value),
)
const panelVisible = computed(() => offered.value && overlay.open)
const launcherVisible = computed(() => offered.value && !panelVisible.value)
const cluster = computed(() => overlay.cluster)

const launcherLabel = computed(() => {
  const name = selectedOrOnlyAgent.value
  const label = name ? (overlay.agents.find(a => a.name === name)?.displayName || name) : ''
  return label ? `Open ${label} chat` : 'Ask an agent'
})

watch(
  [() => overlay.available, () => overlay.scope, () => overlay.agentsScope, () => props.workspaceRoute, () => props.suspended],
  ([available, scope, loadedScope, workspaceRoute, suspended]) => {
    if (workspaceRoute && !suspended && available && scope && loadedScope !== scope) {
      void overlay.loadAgents()
    }
  },
  { immediate: true },
)

const bottom = computed(() => `${toastBottomOffsetPx({
  navigationBottom: gettingStartedFocused.value ? '0px' : insets.bottom,
  terminalVisible: terminal.isVisible && !gettingStartedFocused.value,
  terminalSessionCount: terminal.sessions.length,
  terminalHeight: terminal.panelState.height,
  terminalMinimized: terminal.panelState.isMinimized,
  terminalFullscreen: terminal.panelState.isFullscreen,
})}px`)

// launcherRight is where the collapsed overlay, and so its launcher, ends:
// at the page area's right edge, left of the panels add-on docks attached to
// the right (clamped as the page's margins are), so the launcher stays in the
// page's bottom corner rather than on top of such a panel. The docks keep
// their own bottom row clear of it (dock.insets.bottomRight).
const launcherRight = computed(() => {
  const reserved = dockLayout.reservation.value.right
  return reserved ? `calc(${insets.right} + ${reserved}px)` : insets.right
})

const width = ref(overlay.panelWidthPref)
const navigationWidth = computed(() => insets.navigationWidth ?? 0)
const maxPanelWidth = computed(() => Math.round(maxSidePanelWidth(viewportWidth.value, navigationWidth.value)))
const minPanelWidth = computed(() => Math.min(320, maxPanelWidth.value))
const panelWidth = computed(() => Math.round(resizeSidePanel(width.value, 0, viewportWidth.value, navigationWidth.value)))
const resizing = ref(false)
let stopResize: (() => void) | undefined

watch(
  [panelVisible, panelWidth, mobileLayout],
  () => {
    overlay.setSidePanel(panelVisible.value && !mobileLayout.value ? panelWidth.value : 0, panelVisible.value && mobileLayout.value)
  },
  { immediate: true, flush: 'sync' },
)

watch(
  launcherVisible,
  visible => {
    overlay.setChatLauncherVisible(visible)
  },
  { immediate: true, flush: 'sync' },
)

watch(failure, value => {
  overlay.overlayFailed = !!value
})

function cancelClosingAnimation(): void {
  closingAnimation?.cancel()
  closingAnimation = null
  closing.value = false
  overlay.setSidePanelClosing(false)
}

async function collapse(): Promise<void> {
  if (closingAnimation || !overlay.open) return
  stopResize?.()
  closing.value = true
  overlay.setSidePanelClosing(true)
  if (panel.value && typeof panel.value.animate === 'function' && !window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
    const animation = panel.value.animate([
      { transform: 'translateX(0)', opacity: 1 },
      { transform: 'translateX(32px)', opacity: 0 },
    ], { duration: 160, easing: 'cubic-bezier(.4, 0, 1, 1)', fill: 'forwards' })
    closingAnimation = animation
    try {
      await animation.finished
    } catch {
      return
    }
  }
  overlay.close()
  await nextTick()
  launcher.value?.focus()
  cancelClosingAnimation()
}

function detach() {
  epoch++
  ended.abort(new DOMException('The Agents panel closed', 'AbortError'))
  ended = new AbortController()
  addonFetch = null
  mountedScope.value = ''
  mountedCluster.value = ''
  failure.value = ''
  loading.value = false
  overlay.setActiveSession(null)
  if (element) {
    element.railgridContext = null
    element.remove()
    element = null
  }
}

// Leaving the workspace, losing add-on availability, arriving on the same
// agent's dedicated chat page, or entering a full Project preview closes the
// panel; chat-native pages (Home, Threads) merely step the panel aside without
// closing so it restores automatically when returning to other workspace pages.
watch([() => overlay.scope, () => overlay.available, onSameAgentChat], ([, available, sameChat], [previousScope]) => {
  if (overlay.scope !== previousScope || !available || sameChat) {
    cancelClosingAnimation()
    overlay.close()
  }
})

// Leaving a workspace route (e.g. /organizations) collapses and hides the
// overlay without detaching the mounted element, so streams and drafts survive
// a brief round trip back to the same workspace.
watch(
  [() => props.workspaceRoute, () => overlay.open],
  ([workspaceRoute, isOpen]) => {
    if (!workspaceRoute && isOpen) {
      cancelClosingAnimation()
      overlay.close()
    }
  },
  { immediate: true },
)

watch(
  [activeProjectName, () => overlay.available],
  ([project, available], [prevProject, prevAvailable]) => {
    if (!available) return
    if (project && (!prevAvailable || project !== prevProject)) {
      cancelClosingAnimation()
      overlay.close()
    }
  },
  { immediate: true },
)

function context(current: number): AddonContext {
  const base = scopePath(`/addons/${AGENTS_ADDON}`)
  const overlayContext: AddonOverlay = {
    open: panelVisible.value,
    agent: overlay.agent,
    project: activeProjectName.value,
    selectAgent: name => { if (current === epoch) overlay.select(name) },
    pageContext: () => (current === epoch ? pageContext(cluster.value) : null),
    close: () => { if (current === epoch) void collapse() },
    pendingDraft: overlay.pendingDraft,
    consumeDraft: id => { if (current === epoch) overlay.consumeDraft(id) },
    pendingSend: overlay.pendingSend,
    consumeSend: id => { if (current === epoch) overlay.consumeSend(id) },
    reportSession: session => { if (current === epoch) overlay.setActiveSession(session) },
  }
  return {
    addon: AGENTS_ADDON,
    user: contextUser.value,
    cluster: cluster.value,
    orgUUID: tenant.orgUUID ?? '',
    workspaceUUID: tenant.activeWorkspace?.uuid ?? '',
    theme: theme.resolved,
    basePath: router.resolve(base).href,
    // The overlay does not route: its element always renders the chat.
    subPath: '',
    fetch: addonFetch ?? createAddonFetch({
      addon: AGENTS_ADDON,
      cluster: cluster.value,
      getToken: () => auth.getValidToken(),
      onUnauthorized: () => notifySessionExpired(),
      isCurrent: () => current === epoch,
      ended: signalOf(ended),
    }),
    // A page of the add-on is the full page, and the panel closes for it.
    navigate: (to, options) => {
      if (current !== epoch) return
      const target = to ? `${base}/${to.replace(/^\/+/, '')}` : base
      overlay.close()
      void (options?.replace ? router.replace(target) : router.push(target))
    },
    openTerminal: () => {},
    downloadKubeconfig: async () => { throw new Error('Not available in the Agents panel.') },
    track: (eventName, eventProps) => {
      if (current !== epoch) return
      addonTrack(AGENTS_ADDON)(eventName, eventProps)
    },
    hrefFor: target => {
      if (current !== epoch) return null
      const location = resolveTarget(target)
      return location ? router.resolve(location).href : null
    },
    navigateTo: (target, options) => {
      if (current !== epoch) return false
      const location = resolveTarget(target)
      if (!location) return false
      if (shownByPage(target)) return true
      void (options?.replace ? router.replace(location) : router.push(location))
      return true
    },
    resourceRoutes: () => (current === epoch ? resourceRouteCatalog(addons.withPages) : []),
    dockAvailable: addon => current === epoch && docks.available(addon),
    openDock: (addon, payload) => { if (current === epoch) docks.open(addon, payload) },
    docks: () => (current === epoch ? docks.mountedDocks() : []),
    members: () => (current === epoch ? docks.listMembers() : Promise.reject(new DOMException('The overlay has closed', 'AbortError'))),
    overlay: overlayContext,
  }
}

function signalOf(controller: AbortController): AbortSignal {
  return controller.signal
}

async function attach() {
  detach()
  if (!panelVisible.value || !cluster.value || !mount.value) return
  const current = epoch
  const targetScope = overlay.scope
  const targetCluster = cluster.value
  addonFetch = createAddonFetch({
    addon: AGENTS_ADDON,
    cluster: targetCluster,
    getToken: () => auth.getValidToken(),
    onUnauthorized: () => notifySessionExpired(),
    isCurrent: () => current === epoch,
    ended: signalOf(ended),
  })
  loading.value = true
  try {
    await loadAddonScript(coreAddonScript(AGENTS_ADDON))
  } catch (e) {
    if (current !== epoch) return
    failure.value = e instanceof Error ? e.message : 'The Agents panel could not be loaded.'
    return
  } finally {
    if (current === epoch) loading.value = false
  }
  if (current !== epoch || !mount.value || !panelVisible.value) return
  element = document.createElement(coreAddonScript(AGENTS_ADDON).tag) as AddonElement
  mountedScope.value = targetScope
  mountedCluster.value = targetCluster
  element.railgridContext = context(current)
  mount.value.appendChild(element)
}

// Mount once when first opened for a workspace; stay mounted across collapse/reopen
// so active streams and drafts survive. Detach only when leaving the workspace.
watch(
  [panelVisible, () => overlay.available, () => overlay.scope, cluster, mount],
  ([showing, available, scope, clusterName, mountEl]) => {
    if (!available || !clusterName) {
      detach()
      return
    }
    if (mountedScope.value && (mountedScope.value !== scope || mountedCluster.value !== clusterName)) {
      detach()
    }
    if (element && (!element.isConnected || (mountEl && element.parentNode !== mountEl))) {
      detach()
    }
    if (showing && !element && !loading.value && !failure.value && mountEl) {
      void attach()
    }
  },
  { flush: 'post' },
)

// Push updated agent choice, active project, theme, route, and live draft/send prompts into the
// already-mounted custom element without tearing it down. Never push while collapsed
// (`!panelVisible.value`), because `watch(panelVisible)` pushes fresh context on reopen.
watch(
  [
    () => overlay.agent,
    activeProjectName,
    () => theme.resolved,
    () => overlay.pendingDraft,
    () => overlay.pendingSend,
    () => addons.withPages,
    () => route.path,
    () => route.fullPath,
    () => contextUser.value?.id,
    () => contextUser.value?.email,
    () => contextUser.value?.displayName,
    () => docks.mounted,
  ],
  ([, , , draft, send]) => {
    if (draft || send) cancelClosingAnimation()
    if (!panelVisible.value || !element?.railgridContext) return
    element.railgridContext = context(epoch)
  },
)

watch(panelVisible, visible => {
  if (visible) {
    cancelClosingAnimation()
    if (element?.railgridContext) element.railgridContext = context(epoch)
    void nextTick(() => panel.value?.focus())
  } else {
    stopResize?.()
    if (element?.railgridContext?.overlay) {
      const prev = element.railgridContext
      element.railgridContext = { ...prev, overlay: { ...prev.overlay!, open: false } }
    }
  }
})

function resize(event: PointerEvent): void {
  if (event.button !== 0 || !panel.value) return
  event.preventDefault()
  stopResize?.()
  const handle = event.currentTarget as HTMLElement
  const pointerID = event.pointerId
  const prevUserSelect = typeof document !== 'undefined' ? document.body.style.userSelect : ''
  const prevCursor = typeof document !== 'undefined' ? document.body.style.cursor : ''
  if (typeof document !== 'undefined') {
    document.body.style.userSelect = 'none'
    document.body.style.cursor = 'col-resize'
  }
  let x = event.clientX
  let pending = panel.value.offsetWidth
  let frame = 0
  width.value = pending
  resizing.value = true
  const flush = () => {
    frame = 0
    pending = resizeSidePanel(pending, 0, viewportWidth.value, navigationWidth.value)
    width.value = pending
  }
  const move = (e: PointerEvent) => {
    if (e.pointerId !== pointerID) return
    pending = resizeSidePanel(pending, e.clientX - x, viewportWidth.value, navigationWidth.value)
    x = e.clientX
    if (!frame) frame = requestAnimationFrame(flush)
  }
  const stop = () => {
    if (frame) cancelAnimationFrame(frame)
    flush()
    overlay.setPanelWidthPref(width.value)
    resizing.value = false
    if (typeof document !== 'undefined') {
      document.body.style.userSelect = prevUserSelect
      document.body.style.cursor = prevCursor
    }
    handle.removeEventListener('pointermove', move)
    handle.removeEventListener('pointerup', finish)
    handle.removeEventListener('pointercancel', finish)
    handle.removeEventListener('lostpointercapture', finish)
    if (handle.hasPointerCapture(pointerID)) handle.releasePointerCapture(pointerID)
    stopResize = undefined
  }
  const finish = (e: PointerEvent) => {
    if (e.pointerId !== pointerID) return
    if (e.type === 'pointerup') move(e)
    stop()
  }
  stopResize = stop
  handle.addEventListener('pointermove', move)
  handle.addEventListener('pointerup', finish)
  handle.addEventListener('pointercancel', finish)
  handle.addEventListener('lostpointercapture', finish)
  handle.setPointerCapture(pointerID)
}

function resizeWithKeys(event: KeyboardEvent): void {
  if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return
  event.preventDefault()
  const delta = event.key === 'Home' ? 10000 : event.key === 'End' ? -10000 : event.key === 'ArrowLeft' ? -16 : 16
  width.value = resizeSidePanel(panelWidth.value, delta, viewportWidth.value, navigationWidth.value)
  overlay.setPanelWidthPref(width.value)
}

function openFromLauncher(): void {
  cancelClosingAnimation()
  overlay.openOverlay()
}

function onKeydown(event: KeyboardEvent) {
  if (event.key !== 'Escape' || event.defaultPrevented) return
  // A dialog or menu inside the chat closes first.
  if (event.target instanceof Element && event.target.closest('[role="dialog"], [role="alertdialog"], dialog, [role="menu"], [role="listbox"]')) return
  void collapse()
}

onBeforeUnmount(() => {
  stopResize?.()
  cancelClosingAnimation()
  window.removeEventListener('resize', updateViewport)
  overlay.setChatLauncherVisible(false)
  overlay.setSidePanel(0)
  overlay.setSidePanelClosing(false)
  overlay.overlayFailed = false
  detach()
})
</script>

<template>
  <div
    v-if="overlay.available"
    v-show="offered"
    class="agents-overlay-root"
    :class="{
      'agents-overlay-root--expanded': panelVisible,
      'agents-overlay-root--resizing': resizing,
      'agents-overlay-root--closing': closing,
    }"
    :style="{
      '--overlay-width': `${panelWidth}px`,
      '--overlay-bottom': bottom,
      '--overlay-right': launcherRight,
      '--overlay-left': insets.left,
      '--overlay-nav-top': insets.navigationTop ?? '0px',
      '--overlay-nav-right': insets.navigationRight ?? '0px',
      '--overlay-nav-bottom': insets.bottom,
    }"
  >
    <section
      v-show="panelVisible"
      id="railgrid-agent-overlay"
      ref="panel"
      class="agents-overlay-panel"
      tabindex="-1"
      role="complementary"
      :inert="!panelVisible"
      :aria-hidden="!panelVisible"
      aria-label="Agents"
      @keydown="onKeydown"
    >
      <AIPaneDivider
        class="agents-overlay-resize"
        :resizing="resizing"
        desktop-only
        aria-label="Resize Agents panel"
        :aria-valuenow="panelWidth"
        :aria-valuemin="minPanelWidth"
        :aria-valuemax="maxPanelWidth"
        title="Drag or use arrow keys to resize"
        @pointerdown="resize"
        @keydown="resizeWithKeys"
      />
      <InlineNotification
        v-if="failure"
        class="m-3"
        tone="error"
        title="Could not open the Agents panel"
        :message="failure"
        action-label="Retry"
        :action-busy="loading"
        dismissible
        dismiss-label="Close the Agents panel"
        @action="attach"
        @dismiss="collapse"
      />
      <div v-else-if="loading" class="flex items-center gap-2 p-4 text-[12px] text-text-muted" role="status">
        <Loader2 class="h-4 w-4 animate-spin motion-reduce:animate-none" aria-hidden="true" />
        Opening Agents…
      </div>
      <!-- The add-on's element is attached here by hand: it is not Vue's. -->
      <div v-show="!failure && !loading" ref="mount" class="agents-overlay-mount" />
    </section>

    <button
      v-show="launcherVisible"
      ref="launcher"
      type="button"
      class="k-btn k-btn--primary agents-overlay-launcher"
      :aria-label="launcherLabel"
      :title="launcherLabel"
      :aria-expanded="panelVisible"
      aria-controls="railgrid-agent-overlay"
      @click="openFromLauncher"
    >
      <Hexagon :size="22" :stroke-width="2" aria-hidden="true" />
    </button>
  </div>
</template>

<style scoped>
/* Keep a usable panel when a tall terminal leaves too little space above it. */
.agents-overlay-root {
  --overlay-safe-bottom: min(var(--overlay-bottom), max(16px, calc(100dvh - 252px)));
  position: fixed;
  left: var(--overlay-left);
  right: var(--overlay-right);
  bottom: var(--overlay-safe-bottom);
  z-index: calc(var(--k-layer-menu, 1000) - 5);
  pointer-events: none;
}

.agents-overlay-launcher {
  position: absolute;
  right: 16px;
  bottom: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  width: 48px;
  height: 48px;
  padding: 0;
  margin-left: auto;
  border-radius: 6px;
  pointer-events: auto;
  transition: opacity 140ms ease, transform 200ms ease;
}

.agents-overlay-panel {
  position: relative;
  display: flex;
  flex-direction: column;
  width: 100%;
  height: 100%;
  background: var(--color-surface-raised);
  color: var(--color-text-primary);
  border-left: 1px solid var(--color-border-default);
  transform-origin: top left;
  pointer-events: auto;
}

.agents-overlay-panel .agents-overlay-resize {
  position: absolute;
  top: 0;
  left: 0;
  z-index: 3;
  height: 100%;
  background: transparent;
  touch-action: none;
  user-select: none;
  -webkit-user-select: none;
}
.agents-overlay-panel .agents-overlay-resize :deep(svg) {
  display: none;
}
.agents-overlay-panel .agents-overlay-resize::before {
  content: "";
  position: absolute;
  top: 0;
  bottom: 0;
  left: 0;
  width: 2px;
  background: transparent;
  transition: background-color 140ms ease;
}
.agents-overlay-panel .agents-overlay-resize:hover,
.agents-overlay-panel .agents-overlay-resize:focus-visible,
.agents-overlay-panel .agents-overlay-resize.k-ai-pane-divider--resizing {
  background: transparent;
}
.agents-overlay-panel .agents-overlay-resize:hover::before,
.agents-overlay-panel .agents-overlay-resize:focus-visible::before,
.agents-overlay-panel .agents-overlay-resize.k-ai-pane-divider--resizing::before {
  background: var(--color-accent);
}
.agents-overlay-panel .agents-overlay-resize:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: -2px;
}

.agents-overlay-root--expanded {
  left: auto;
  right: var(--overlay-nav-right, 0px);
  top: var(--overlay-nav-top, 0px);
  bottom: var(--overlay-nav-bottom, 0px);
  width: var(--overlay-width);
  overflow: clip;
}
.agents-overlay-root--expanded .agents-overlay-panel {
  animation: agent-side-panel-enter 240ms cubic-bezier(.16, 1, .3, 1);
}
@keyframes agent-side-panel-enter {
  from { transform: translateX(32px); opacity: 0; }
  to { transform: translateX(0); opacity: 1; }
}

.agents-overlay-mount {
  flex: 1 1 auto;
  min-height: 0;
  min-width: 0;
  display: flex;
  flex-direction: column;
}
.agents-overlay-mount :deep(railgrid-addon-agents) {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
}
.agents-overlay-mount :deep(.agents-vue-root) {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
}

/* Suppress scrollbars during slide-out dismissal so they do not linger at the
   previous panel boundary while <main> reflows. */
.agents-overlay-root--closing .agents-overlay-mount :deep(*) {
  scrollbar-color: transparent transparent;
}
.agents-overlay-root--closing .agents-overlay-mount :deep(*::-webkit-scrollbar-thumb),
.agents-overlay-root--closing .agents-overlay-mount :deep(*::-webkit-scrollbar-track) {
  background: transparent;
}
.agents-overlay-root--resizing .agents-overlay-panel {
  transition: none;
  user-select: none;
  -webkit-user-select: none;
}

@media (max-width: 767px) {
  .agents-overlay-launcher {
    display: none;
  }
  .agents-overlay-root--expanded {
    left: 0;
    right: 0;
    top: 0;
    bottom: 0;
    width: auto;
    height: 100dvh;
  }
  .agents-overlay-panel {
    border-left: 0;
    padding-top: env(safe-area-inset-top, 0px);
    padding-bottom: env(safe-area-inset-bottom, 0px);
  }
  .agents-overlay-resize {
    display: none;
  }
}
@media (max-width: 640px) {
  .agents-overlay-launcher {
    right: 8px;
  }
}
@media (prefers-reduced-motion: reduce) {
  .agents-overlay-root--expanded .agents-overlay-panel,
  .agents-overlay-panel,
  .agents-overlay-launcher {
    transition: none;
    animation: none;
  }
}
</style>
