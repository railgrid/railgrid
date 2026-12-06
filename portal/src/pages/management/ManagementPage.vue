<script setup lang="ts">
import { nextTick, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ArrowLeft, Hexagon, LogOut, PanelLeftClose, PanelLeftOpen, ShieldAlert } from 'lucide-vue-next'

import { useSidebarExpansion } from '@/composables/useSidebarExpansion'
import { useAuthStore } from '@/stores/auth'
import { managementIcons } from './managementIcons'
import { consumeManagementNavigation, rememberManagementNavigation } from './managementNavigationFocus'
import { managementSections } from './managementSections'

const auth = useAuthStore()
const router = useRouter()
const route = useRoute()
const { sidebarExpanded, narrow, toggleSidebar, closeNarrowSidebar } = useSidebarExpansion()
watch(() => route.fullPath, () => { if (narrow.value) closeNarrowSidebar() })
const sidebar = ref<HTMLElement | null>(null)
const main = ref<HTMLElement | null>(null)

// A section opened from the sidebar moves focus to its heading, unless the
// user has already put focus somewhere else.
async function focusDestination(previous: Element | null) {
  await nextTick()
  if (document.activeElement !== previous && document.activeElement !== document.body) return
  const heading = main.value?.querySelector<HTMLElement>('h2')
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
})

function handleLogout() {
  auth.logout()
  void router.replace('/login')
}
</script>

<template>
  <!-- Platform-wide pages must not inherit tenant or workspace navigation, but
       the shell follows the same rail geometry and visual states as AppLayout. -->
  <div class="relative flex h-screen bg-surface text-text-primary">
    <div v-if="narrow && sidebarExpanded" aria-hidden="true" class="w-14 flex-shrink-0" />
    <aside
      ref="sidebar"
      class="management-sidebar relative z-50 flex h-full flex-shrink-0 flex-col border-r border-border-default bg-surface-raised px-2 py-3 transition-[width] duration-200"
      :class="[sidebarExpanded ? 'w-48' : 'w-14', narrow && sidebarExpanded ? '!absolute inset-y-0 left-0' : '']"
      @keydown.esc="narrow && sidebarExpanded && closeNarrowSidebar()"
    >
      <div class="mb-1 flex items-center gap-2 px-2" :class="sidebarExpanded ? '' : 'flex-col gap-1.5 px-0'">
        <div class="flex h-7 w-7 items-center justify-center rounded-lg border border-border-default bg-surface-overlay">
          <Hexagon class="h-3.5 w-3.5 text-accent" :stroke-width="2" aria-hidden="true" />
        </div>
        <template v-if="sidebarExpanded">
          <span class="type-display text-[11px] font-bold tracking-[0.08em] text-text-primary">RAILGRID</span>
          <span class="k-badge k-badge--muted k-badge--label">Management</span>
        </template>
        <button
          type="button"
          class="k-btn k-btn--text flex h-6 w-6 flex-shrink-0 items-center justify-center rounded-md p-0 text-text-muted transition-colors hover:bg-surface-overlay/50 hover:text-text-secondary"
          :class="sidebarExpanded ? 'ml-auto' : ''"
          :title="sidebarExpanded ? 'Collapse sidebar' : 'Expand sidebar'"
          :aria-label="sidebarExpanded ? 'Collapse sidebar' : 'Expand sidebar'"
          :aria-expanded="sidebarExpanded"
          @click="toggleSidebar"
        >
          <component :is="sidebarExpanded ? PanelLeftClose : PanelLeftOpen" class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </div>

      <div class="mx-2 my-2 h-px bg-border-default/50" />
      <p v-if="sidebarExpanded" class="px-3 pb-1 text-[9px] font-semibold uppercase tracking-wider text-text-muted/70">Platform</p>

      <nav class="flex flex-col" aria-label="Management">
        <router-link
          v-for="s in sections"
          :key="s.to"
          :to="s.to"
          class="flex items-center gap-2.5 rounded-md px-3 py-2 text-[11px] font-medium transition-all duration-200"
          :class="[route.path === s.to
            ? 'bg-accent/15 text-accent shadow-[0_0_14px_var(--color-accent-glow)]'
            : 'text-text-muted hover:bg-surface-overlay/50 hover:text-text-secondary', sidebarExpanded ? '' : 'justify-center']"
          :aria-current="route.path === s.to ? 'page' : undefined"
          :aria-label="sidebarExpanded ? undefined : s.label"
          :title="sidebarExpanded ? undefined : s.label"
          @click="rememberManagementNavigation($event, s.to, route.path)"
        >
          <component :is="s.icon" class="h-4 w-4 flex-shrink-0" :stroke-width="1.75" aria-hidden="true" />
          <span v-if="sidebarExpanded">{{ s.label }}</span>
        </router-link>
      </nav>

      <div class="mt-auto">
        <div class="mx-2 my-2 h-px bg-border-default/50" />
        <router-link
          to="/"
          class="flex items-center gap-2.5 rounded-md px-3 py-2 text-[11px] font-medium text-text-muted transition-colors hover:bg-surface-overlay/50 hover:text-text-secondary"
          :class="sidebarExpanded ? '' : 'justify-center'"
          :aria-label="sidebarExpanded ? undefined : 'Back to railgrid'"
          :title="sidebarExpanded ? undefined : 'Back to railgrid'"
        >
          <ArrowLeft class="h-4 w-4 flex-shrink-0" :stroke-width="1.75" aria-hidden="true" />
          <span v-if="sidebarExpanded">Back to railgrid</span>
        </router-link>
        <button
          type="button"
          class="k-btn k-btn--text flex w-full justify-start gap-2.5 rounded-md px-3 py-2 text-[11px] text-text-muted transition-colors hover:bg-surface-overlay/50 hover:text-text-secondary"
          :class="sidebarExpanded ? '' : 'justify-center'"
          :aria-label="sidebarExpanded ? undefined : 'Logout'"
          :title="sidebarExpanded ? undefined : 'Logout'"
          @click="handleLogout"
        >
          <LogOut class="h-4 w-4 flex-shrink-0" :stroke-width="1.75" aria-hidden="true" />
          <span v-if="sidebarExpanded">Logout</span>
        </button>
      </div>
    </aside>

    <main ref="main" class="min-w-0 flex-1 overflow-y-auto">
      <div class="w-full px-4 py-5 sm:px-8">
        <header class="mb-6">
          <h1 class="flex items-center gap-2 text-[17px] font-bold">
            <ShieldAlert class="h-5 w-5 text-accent" :stroke-width="1.75" aria-hidden="true" />
            Platform management
          </h1>
        </header>
        <router-view />
      </div>
    </main>
  </div>
</template>

<style scoped>
@media (pointer: coarse), (any-pointer: coarse) {
  .management-sidebar :where(a, button) {
    min-width: 44px;
    min-height: 44px;
  }
}
</style>
