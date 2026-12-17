<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch, watchEffect } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ArrowLeft, Hexagon, PanelLeftClose, PanelLeftOpen } from 'lucide-vue-next'

import AccountAccessMenu from '@/components/AccountAccessMenu.vue'
import { claimLayoutInsets } from '@/composables/useLayoutInsets'
import { useSidebarExpansion } from '@/composables/useSidebarExpansion'
import { useAuthStore } from '@/stores/auth'
import { managementIcons } from './managementIcons'
import { consumeManagementNavigation, rememberManagementNavigation } from './managementNavigationFocus'
import { managementSections } from './managementSections'

const auth = useAuthStore()
const router = useRouter()
const route = useRoute()
const { sidebarExpanded, sidebarHovered, narrow, toggleSidebar, closeNarrowSidebar } = useSidebarExpansion()
watch(() => route.fullPath, () => { if (narrow.value) closeNarrowSidebar() })

const sidebar = ref<HTMLElement | null>(null)
const main = ref<HTMLElement | null>(null)
const sidebarFocused = ref(false)
let hoverEnterTimer: ReturnType<typeof setTimeout> | undefined
let hoverLeaveTimer: ReturnType<typeof setTimeout> | undefined
let hoverCheckTimer: ReturnType<typeof setTimeout> | undefined
let hoverCheckFrame: number | null = null
let disposed = false

const isPinnedDesktopSidebar = computed(() => !narrow.value && sidebarExpanded.value)
const effectiveSidebarExpanded = computed(() =>
  sidebarExpanded.value || (!narrow.value && (sidebarHovered.value || sidebarFocused.value)),
)
const isHoverOverlay = computed(() =>
  !narrow.value && !sidebarExpanded.value && (sidebarHovered.value || sidebarFocused.value),
)

const layoutInsets = claimLayoutInsets()
watchEffect(() => {
  const width = isPinnedDesktopSidebar.value ? 240 : 56
  layoutInsets.set({
    left: isPinnedDesktopSidebar.value ? '15rem' : '3.5rem',
    right: '0px',
    bottom: '0px',
    navigationTop: '0px',
    navigationRight: '0px',
    navigationWidth: width,
  })
})

function clearSidebarHoverTimers() {
  if (hoverEnterTimer !== undefined) {
    clearTimeout(hoverEnterTimer)
    hoverEnterTimer = undefined
  }
  if (hoverLeaveTimer !== undefined) {
    clearTimeout(hoverLeaveTimer)
    hoverLeaveTimer = undefined
  }
  if (hoverCheckTimer !== undefined) {
    clearTimeout(hoverCheckTimer)
    hoverCheckTimer = undefined
  }
  if (hoverCheckFrame !== null && typeof cancelAnimationFrame === 'function') {
    cancelAnimationFrame(hoverCheckFrame)
    hoverCheckFrame = null
  }
}

function hasOpenSidebarPopover(): boolean {
  const aside = sidebar.value
  if (!aside) return false
  if (aside.querySelector('[aria-expanded="true"][aria-haspopup]')) return true
  if (typeof document !== 'undefined' && document.querySelector('[role="dialog"][aria-modal="true"]')) return true
  return false
}

function collapseHoverIfIdle() {
  if (disposed || narrow.value || sidebarExpanded.value) return
  const aside = sidebar.value
  if (!aside) return
  if (sidebarFocused.value || hasOpenSidebarPopover()) return
  if (aside.matches(':hover')) return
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
  if (sidebarFocused.value || hasOpenSidebarPopover()) return
  hoverLeaveTimer = setTimeout(() => {
    hoverLeaveTimer = undefined
    collapseHoverIfIdle()
  }, 150)
}

function onSidebarFocusIn(event: FocusEvent) {
  if (narrow.value || sidebarExpanded.value) return
  const target = event.target as HTMLElement | null
  if (!target) return
  let keyboardFocused = false
  try {
    keyboardFocused = target.matches(':focus-visible')
  } catch {
    keyboardFocused = false
  }
  if (keyboardFocused) sidebarFocused.value = true
}

function onSidebarFocusOut(event: FocusEvent) {
  const next = event.relatedTarget as Node | null
  if (next && sidebar.value?.contains(next)) return
  sidebarFocused.value = false
  if (hoverLeaveTimer !== undefined) clearTimeout(hoverLeaveTimer)
  hoverLeaveTimer = setTimeout(() => {
    hoverLeaveTimer = undefined
    collapseHoverIfIdle()
  }, 80)
}

watchEffect((onCleanup) => {
  if (typeof document === 'undefined' || !isHoverOverlay.value) return
  const scheduleCheck = () => {
    if (hoverCheckTimer !== undefined) clearTimeout(hoverCheckTimer)
    hoverCheckTimer = setTimeout(() => {
      hoverCheckTimer = undefined
      collapseHoverIfIdle()
    }, 0)
  }
  const onPointerMove = (event: PointerEvent) => {
    if (event.target instanceof Node && sidebar.value && !sidebar.value.contains(event.target)) {
      if (hoverLeaveTimer === undefined) onSidebarMouseLeave()
    }
  }
  document.addEventListener('pointerdown', scheduleCheck, true)
  document.addEventListener('click', scheduleCheck, true)
  document.addEventListener('keyup', scheduleCheck, true)
  document.addEventListener('pointermove', onPointerMove, true)
  onCleanup(() => {
    if (hoverCheckTimer !== undefined) {
      clearTimeout(hoverCheckTimer)
      hoverCheckTimer = undefined
    }
    document.removeEventListener('pointerdown', scheduleCheck, true)
    document.removeEventListener('click', scheduleCheck, true)
    document.removeEventListener('keyup', scheduleCheck, true)
    document.removeEventListener('pointermove', onPointerMove, true)
  })
})

function toggleSidebarAndFocus() {
  clearSidebarHoverTimers()
  sidebarHovered.value = false
  sidebarFocused.value = false
  toggleSidebar()
}

// A section opened from the sidebar moves focus to its heading, unless the
// user has already put focus somewhere else.
async function focusDestination(previous: Element | null) {
  await nextTick()
  if (document.activeElement !== previous && document.activeElement !== document.body) return
  const heading = main.value?.querySelector<HTMLElement>('h1')
  if (!heading) return
  heading.tabIndex = -1
  heading.focus({ preventScroll: true })
}
watch(() => route.path, async path => {
  const active = document.activeElement
  const fromSidebar = active instanceof HTMLElement && !!sidebar.value?.contains(active)
  const pending = consumeManagementNavigation(path)
  if (!fromSidebar && !pending) return
  await focusDestination(active)
})

const sections = managementSections.map(section => ({
  to: `/management/${section.path}`,
  label: section.title,
  icon: managementIcons[section.icon],
}))

onMounted(() => {
  if (consumeManagementNavigation(route.path)) void focusDestination(document.body)
  if (sidebarHovered.value && typeof requestAnimationFrame === 'function') {
    hoverCheckFrame = requestAnimationFrame(() => {
      hoverCheckFrame = null
      collapseHoverIfIdle()
    })
  }
})

onBeforeUnmount(() => {
  disposed = true
  clearSidebarHoverTimers()
  layoutInsets.release()
})

function handleLogout() {
  auth.logout()
  void router.push('/login')
}
</script>

<template>
  <!-- Platform-wide pages mirror AppLayout's rail geometry, hover-to-expand,
       AccountAccessMenu, and bottom collapse toggle. -->
  <div class="relative flex h-screen bg-surface text-text-primary">
    <div v-if="!isPinnedDesktopSidebar" aria-hidden="true" class="w-14 flex-shrink-0" />
    <aside
      ref="sidebar"
      class="management-sidebar railgrid-shell-aside z-50 flex h-full flex-shrink-0 flex-col overflow-hidden border-r border-border-default bg-surface-raised py-3 px-2 transition-[width,box-shadow] duration-200 ease-out"
      :class="[
        effectiveSidebarExpanded ? 'w-60' : 'w-14',
        !isPinnedDesktopSidebar ? 'absolute inset-y-0 left-0' : 'relative',
        (narrow && sidebarExpanded) || isHoverOverlay ? 'shell-sidebar-overlay--left' : '',
      ]"
      @mouseenter="onSidebarMouseEnter"
      @mouseleave="onSidebarMouseLeave"
      @focusin="onSidebarFocusIn"
      @focusout="onSidebarFocusOut"
      @keydown.esc="narrow && sidebarExpanded ? toggleSidebarAndFocus() : (isHoverOverlay && (sidebarHovered = false, sidebarFocused = false))"
    >
      <div class="flex h-12 shrink-0 items-center border-b border-border-default/60">
        <div class="flex w-10 shrink-0 items-center justify-center">
          <router-link
            to="/"
            class="flex h-8 w-8 shrink-0 items-center justify-center rounded-md border border-border-default bg-surface-overlay transition-colors hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
            aria-label="Back to workspace"
            title="Back to workspace"
          >
            <Hexagon class="h-4 w-4 text-accent" :stroke-width="2" aria-hidden="true" />
          </router-link>
        </div>
        <div
          class="flex min-w-0 flex-1 items-center gap-2 pl-1 transition-opacity duration-150"
          :class="effectiveSidebarExpanded ? 'opacity-100' : 'pointer-events-none opacity-0'"
          :inert="!effectiveSidebarExpanded"
        >
          <span class="type-display text-[11px] font-bold tracking-[0.08em] text-text-primary">RAILGRID</span>
          <span class="k-badge k-badge--muted k-badge--label">Management</span>
        </div>
      </div>

      <div class="mt-2 mb-1 flex h-4 shrink-0 items-center">
        <span
          v-if="effectiveSidebarExpanded"
          class="px-2.5 font-mono text-[10px] font-semibold uppercase leading-none tracking-[0.12em] text-text-secondary/80 select-none"
        >Platform</span>
        <span v-else class="mx-2 h-px w-full bg-border-default/60" role="separator" title="Platform" />
      </div>

      <nav class="-mr-1 flex min-h-0 flex-1 flex-col overflow-y-auto overflow-x-hidden pr-1" aria-label="Management">
        <router-link
          v-for="s in sections"
          :key="s.to"
          :to="s.to"
          class="shell-nav-link flex h-8 shrink-0 items-center rounded-md text-xs font-medium transition-colors duration-200"
          :class="route.path === s.to
            ? 'bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]'
            : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary'"
          :aria-current="route.path === s.to ? 'page' : undefined"
          :aria-label="effectiveSidebarExpanded ? undefined : s.label"
          :title="effectiveSidebarExpanded ? undefined : s.label"
          @click="rememberManagementNavigation($event, s.to, route.path)"
        >
          <span class="flex h-8 w-10 shrink-0 items-center justify-center">
            <component :is="s.icon" class="h-4 w-4 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          </span>
          <span class="min-w-0 truncate pr-2 transition-opacity duration-150" :class="effectiveSidebarExpanded ? 'opacity-100' : 'opacity-0'">{{ s.label }}</span>
        </router-link>
      </nav>

      <div class="mt-1 shrink-0 space-y-1 border-t border-border-default/60 pt-2">
        <router-link
          to="/"
          class="shell-nav-link flex h-8 shrink-0 items-center rounded-md text-xs font-medium text-text-secondary transition-colors hover:bg-surface-overlay/50 hover:text-text-primary"
          :aria-label="effectiveSidebarExpanded ? undefined : 'Back to workspace'"
          :title="effectiveSidebarExpanded ? undefined : 'Back to workspace'"
        >
          <span class="flex h-8 w-10 shrink-0 items-center justify-center">
            <ArrowLeft class="h-4 w-4 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          </span>
          <span class="min-w-0 truncate pr-2 transition-opacity duration-150" :class="effectiveSidebarExpanded ? 'opacity-100' : 'opacity-0'">Back to workspace</span>
        </router-link>

        <AccountAccessMenu
          :expanded="effectiveSidebarExpanded"
          @logout="handleLogout"
        />

        <div class="flex h-8 items-center justify-between border-t border-border-default/60 pt-1.5">
          <div class="flex w-10 shrink-0 items-center justify-center">
            <button
              type="button"
              class="shell-sidebar-toggle k-btn k-btn--ghost flex h-6 w-6 shrink-0 items-center justify-center rounded-md border-0 bg-transparent p-0 text-text-secondary transition-colors hover:bg-surface-overlay/50 hover:text-text-primary"
              :title="sidebarExpanded ? 'Collapse sidebar (hover mode)' : 'Pin sidebar open'"
              :aria-label="sidebarExpanded ? 'Collapse sidebar' : 'Pin sidebar open'"
              :aria-expanded="sidebarExpanded"
              @click="toggleSidebarAndFocus"
            >
              <PanelLeftClose v-if="sidebarExpanded" class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
              <PanelLeftOpen v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
            </button>
          </div>
        </div>
      </div>
    </aside>

    <main ref="main" class="railgrid-shell-main min-w-0 flex-1 overflow-y-auto">
      <div class="w-full px-4 py-5 sm:px-8">
        <router-view />
      </div>
    </main>
  </div>
</template>

<style scoped>
.railgrid-shell-aside {
  z-index: calc(var(--k-layer-menu, 1000) - 2);
}
.shell-sidebar-overlay--left {
  box-shadow: 12px 0 32px -8px color-mix(in srgb, var(--color-text-primary) 14%, transparent);
}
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
@media (pointer: coarse), (any-pointer: coarse) {
  .management-sidebar :where(a, button) {
    min-width: 44px;
    min-height: 44px;
  }
}
</style>
