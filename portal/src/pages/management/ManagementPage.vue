<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch, watchEffect } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ArrowLeft, Hexagon, PanelLeftClose, PanelLeftOpen, Tag } from 'lucide-vue-next'

import AccountAccessMenu from '@/components/AccountAccessMenu.vue'
import { claimLayoutInsets, MOBILE_HEADER_HEIGHT_PX, NAV_DRAWER_MOBILE_PX, NAV_RAIL_COLLAPSED_PX, NAV_RAIL_EXPANDED_PX } from '@/composables/useLayoutInsets'
import { useSidebarExpansion, useSidebarHoverOverlay } from '@/composables/useSidebarExpansion'
import { useAuthStore } from '@/stores/auth'
import { managementIcons } from './managementIcons'
import { consumeManagementNavigation, rememberManagementNavigation } from './managementNavigationFocus'
import { managementSections } from './managementSections'

const auth = useAuthStore()
// The hub's version; a build that carries none says so.
const platformVersion = computed(() => auth.release || 'dev build')
const router = useRouter()
const route = useRoute()
const { sidebarExpanded, sidebarHovered, narrow, toggleSidebar, closeNarrowSidebar } = useSidebarExpansion()
watch(() => route.fullPath, () => { if (narrow.value) closeNarrowSidebar() })

const sidebar = ref<HTMLElement | null>(null)
const main = ref<HTMLElement | null>(null)
const mobileMenuTriggerRef = ref<HTMLButtonElement | null>(null)
const mobileDrawerCloseRef = ref<HTMLButtonElement | null>(null)

const {
  isPinnedDesktopSidebar,
  effectiveSidebarExpanded,
  isHoverOverlay,
  resetSidebarHover,
  onSidebarMouseEnter,
  onSidebarMouseLeave,
  onSidebarFocusIn,
  onSidebarFocusOut,
} = useSidebarHoverOverlay({
  asideRef: sidebar,
  sidebarExpanded,
  sidebarHovered,
  narrow,
})

// The rail is sized from the constants its insets are published from, as
// AppLayout's is, so the two agree at any root font size.
const railWidth = (expanded: boolean) => `${expanded ? NAV_RAIL_EXPANDED_PX : NAV_RAIL_COLLAPSED_PX}px`

const isDrawerLabelsVisible = computed(() => narrow.value || effectiveSidebarExpanded.value)

const layoutInsets = claimLayoutInsets()
watchEffect(() => {
  const width = narrow.value ? 0 : (isPinnedDesktopSidebar.value ? NAV_RAIL_EXPANDED_PX : NAV_RAIL_COLLAPSED_PX)
  layoutInsets.set({
    left: `${width}px`,
    right: '0px',
    bottom: '0px',
    navigationTop: '0px',
    navigationLeft: `${width}px`,
    navigationRight: '0px',
    navigationWidth: width,
  })
})

function toggleSidebarAndFocus() {
  const wasExpanded = sidebarExpanded.value
  resetSidebarHover()
  toggleSidebar()
  if (narrow.value && wasExpanded) {
    void nextTick(() => mobileMenuTriggerRef.value?.focus())
  }
}

function closeMobileDrawerAndFocus() {
  if (!narrow.value || !sidebarExpanded.value) return
  closeNarrowSidebar()
  void nextTick(() => mobileMenuTriggerRef.value?.focus())
}

function onMobileDrawerEscape(event: KeyboardEvent) {
  if (event.key !== 'Escape' || event.defaultPrevented) return
  if (!narrow.value || !sidebarExpanded.value) return
  event.preventDefault()
  closeMobileDrawerAndFocus()
}

watch(() => narrow.value && sidebarExpanded.value, async (open) => {
  if (!open) return
  await nextTick()
  if (narrow.value && sidebarExpanded.value) {
    mobileDrawerCloseRef.value?.focus()
  }
})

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
  document.addEventListener('keydown', onMobileDrawerEscape)
  if (consumeManagementNavigation(route.path)) void focusDestination(document.body)
})

onBeforeUnmount(() => {
  document.removeEventListener('keydown', onMobileDrawerEscape)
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
  <div class="relative flex h-dvh bg-surface text-text-primary" :class="narrow ? 'flex-col' : 'flex-row'">
    <Transition name="fade">
      <div
        v-if="narrow && sidebarExpanded"
        class="shell-drawer-scrim fixed inset-0 bg-black/45"
        aria-hidden="true"
        @pointerdown.stop.prevent="closeMobileDrawerAndFocus"
        @click.stop.prevent
      />
    </Transition>
    <div v-if="!isPinnedDesktopSidebar && !narrow" aria-hidden="true" class="flex-shrink-0" :style="{ width: railWidth(false) }" />
    <aside
      ref="sidebar"
      class="management-sidebar railgrid-shell-aside z-50 flex flex-shrink-0 flex-col overflow-hidden border-r border-border-default bg-surface-raised px-2"
      :style="{ width: narrow ? `${NAV_DRAWER_MOBILE_PX}px` : railWidth(effectiveSidebarExpanded) }"
      :class="[
        narrow
          ? [
              'shell-sidebar-mobile fixed inset-y-0 left-0 h-dvh motion-safe:transition-transform motion-safe:duration-200 motion-safe:ease-out',
              sidebarExpanded ? 'translate-x-0 shell-sidebar-overlay--left' : '-translate-x-full pointer-events-none',
            ]
          : [
              'h-full py-3 transition-[width,box-shadow] duration-200 ease-out',
              !isPinnedDesktopSidebar ? 'absolute inset-y-0 left-0' : 'relative',
              isHoverOverlay ? 'shell-sidebar-overlay--left' : '',
            ],
      ]"
      :inert="narrow && !sidebarExpanded"
      :aria-label="narrow ? 'Management navigation drawer' : undefined"
      :role="narrow && sidebarExpanded ? 'dialog' : undefined"
      :aria-modal="narrow && sidebarExpanded ? 'true' : undefined"
      @mouseenter="onSidebarMouseEnter"
      @mouseleave="onSidebarMouseLeave"
      @focusin="onSidebarFocusIn"
      @focusout="onSidebarFocusOut"
      @keydown.esc="narrow && sidebarExpanded ? closeMobileDrawerAndFocus() : (isHoverOverlay && resetSidebarHover())"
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
          :class="isDrawerLabelsVisible ? 'opacity-100' : 'pointer-events-none opacity-0'"
          :inert="!isDrawerLabelsVisible"
        >
          <span class="type-display text-[11px] font-bold tracking-[0.08em] text-text-primary">RAILGRID</span>
          <span class="k-badge k-badge--muted k-badge--label">Management</span>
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

      <div class="mt-2 mb-1 flex h-4 shrink-0 items-center">
        <span
          v-if="isDrawerLabelsVisible"
          class="px-2.5 font-mono text-[10px] font-semibold uppercase leading-none tracking-[0.12em] text-text-secondary/80 select-none"
        >Platform</span>
        <span v-else class="mx-2 h-px w-full bg-border-default/60" role="separator" title="Platform" />
      </div>

      <nav
        class="-mr-1 flex min-h-0 flex-1 flex-col overflow-y-auto overflow-x-hidden pr-1"
        :class="narrow ? 'overscroll-contain shell-nav-scroll-fade pb-4' : ''"
        aria-label="Management"
      >
        <router-link
          v-for="s in sections"
          :key="s.to"
          :to="s.to"
          class="shell-nav-link flex h-8 shrink-0 items-center rounded-md text-xs font-medium transition-colors duration-200"
          :class="route.path === s.to
            ? 'bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]'
            : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary'"
          :aria-current="route.path === s.to ? 'page' : undefined"
          :aria-label="isDrawerLabelsVisible ? undefined : s.label"
          :title="isDrawerLabelsVisible ? undefined : s.label"
          @click="rememberManagementNavigation($event, s.to, route.path)"
        >
          <span class="flex h-8 w-10 shrink-0 items-center justify-center">
            <component :is="s.icon" class="h-4 w-4 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          </span>
          <span class="min-w-0 truncate pr-2 transition-opacity duration-150" :class="isDrawerLabelsVisible ? 'opacity-100' : 'opacity-0'">{{ s.label }}</span>
        </router-link>
      </nav>

      <div class="mt-1 shrink-0 space-y-1 border-t border-border-default/60 pt-2">
        <div
          class="flex h-8 shrink-0 items-center text-[11px] text-text-muted"
          :title="isDrawerLabelsVisible ? undefined : `Platform ${platformVersion}`"
          data-testid="platform-version"
        >
          <span class="flex h-8 w-10 shrink-0 items-center justify-center">
            <Tag class="h-3.5 w-3.5 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          </span>
          <span class="min-w-0 truncate pr-2 transition-opacity duration-150" :class="isDrawerLabelsVisible ? 'opacity-100' : 'sr-only'">
            Platform <span class="font-mono">{{ platformVersion }}</span>
          </span>
        </div>
        <router-link
          to="/"
          class="shell-nav-link flex h-8 shrink-0 items-center rounded-md text-xs font-medium text-text-secondary transition-colors hover:bg-surface-overlay/50 hover:text-text-primary"
          :aria-label="isDrawerLabelsVisible ? undefined : 'Back to workspace'"
          :title="isDrawerLabelsVisible ? undefined : 'Back to workspace'"
        >
          <span class="flex h-8 w-10 shrink-0 items-center justify-center">
            <ArrowLeft class="h-4 w-4 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          </span>
          <span class="min-w-0 truncate pr-2 transition-opacity duration-150" :class="isDrawerLabelsVisible ? 'opacity-100' : 'opacity-0'">Back to workspace</span>
        </router-link>

        <AccountAccessMenu
          :expanded="isDrawerLabelsVisible"
          @logout="handleLogout"
        />

        <div v-if="!narrow" class="flex h-8 items-center justify-between border-t border-border-default/60 pt-1.5">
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

    <!-- Mobile 52px top bar stacked above management <main> -->
    <header
      v-if="narrow"
      class="shell-mobile-header relative z-30 shrink-0 border-b border-border-subtle bg-surface-raised"
      :inert="narrow && sidebarExpanded"
    >
      <div class="flex items-center justify-between gap-2 px-2" :style="{ height: `${MOBILE_HEADER_HEIGHT_PX}px` }">
        <button
          ref="mobileMenuTriggerRef"
          type="button"
          class="shell-mobile-hit36 flex h-9 w-9 shrink-0 items-center justify-center rounded-md border-0 bg-transparent p-0 text-text-primary transition-colors hover:bg-surface-overlay focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          aria-label="Open navigation"
          :aria-expanded="sidebarExpanded"
          @click="toggleSidebarAndFocus"
        >
          <PanelLeftOpen class="h-5 w-5" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <div class="min-w-0 flex-1 truncate text-center text-xs font-semibold text-text-primary">
          Management
        </div>
        <div class="h-9 w-9 shrink-0" aria-hidden="true" />
      </div>
    </header>

    <main ref="main" class="railgrid-shell-main min-h-0 min-w-0 flex-1 overflow-y-auto overscroll-contain" :inert="narrow && sidebarExpanded">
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
.shell-drawer-scrim {
  z-index: calc(var(--k-layer-menu, 1000) - 3);
}
.shell-sidebar-mobile {
  padding-top: max(0.75rem, env(safe-area-inset-top, 0px));
  padding-bottom: max(0.75rem, env(safe-area-inset-bottom, 0px));
}
.shell-mobile-header {
  padding-top: env(safe-area-inset-top, 0px);
}
.shell-mobile-hit36 {
  position: relative;
}
.shell-mobile-hit36::after {
  content: "";
  position: absolute;
  inset: -4px;
}
.shell-nav-scroll-fade {
  -webkit-mask-image: linear-gradient(to bottom, #000 0%, #000 calc(100% - 28px), transparent 100%);
  mask-image: linear-gradient(to bottom, #000 0%, #000 calc(100% - 28px), transparent 100%);
}
.fade-enter-active,
.fade-leave-active {
  transition: opacity 0.15s ease;
}
.fade-enter-from,
.fade-leave-to {
  opacity: 0;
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
    min-height: 44px;
  }
}
</style>
