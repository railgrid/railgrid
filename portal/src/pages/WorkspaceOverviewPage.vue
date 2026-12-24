<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ArrowDown, Building2, Settings } from 'lucide-vue-next'
import AddonContract from '@/components/AddonContract.vue'
import AppLayout from '@/components/AppLayout.vue'
import DashboardAgentComposer from '@/components/DashboardAgentComposer.vue'
import DashboardUsageTile from '@/components/DashboardUsageTile.vue'
import WorkspaceControlHeader from '@/components/WorkspaceControlHeader.vue'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { useTenantStore } from '@/stores/tenant'

const tenant = useTenantStore()
const { scopePath } = useScopedNavigation()

const workspace = computed(() => tenant.activeWorkspace)
const isAddon = computed(() => workspace.value?.type === 'Addon')
// Display names only: the raw IDs live in Workspace and Organization settings.
const workspaceName = computed(() => workspace.value?.displayName?.trim() || (isAddon.value ? 'Add-on' : 'Workspace'))
const organizationName = computed(() => tenant.activeOrg?.displayName?.trim() || 'Organization')

const surfaceRef = ref<HTMLElement | null>(null)
const usageAnchorRef = ref<HTMLElement | null>(null)
const cueButtonRef = ref<HTMLButtonElement | null>(null)
const meteringEnabled = ref(false)
const usageVisible = ref(false)
let usageObserver: IntersectionObserver | null = null
let unmounted = false

const showUsageCue = computed(() => meteringEnabled.value && !usageVisible.value)

function disconnectUsageObserver(): void {
  if (usageObserver) {
    usageObserver.disconnect()
    usageObserver = null
  }
}

function updateUsageVisibilityFromScroll(): void {
  if (!meteringEnabled.value) {
    usageVisible.value = false
    return
  }
  const surface = surfaceRef.value
  const anchor = usageAnchorRef.value
  if (!surface || !anchor) return
  if (typeof surface.getBoundingClientRect === 'function' && typeof anchor.getBoundingClientRect === 'function') {
    const surfaceRect = surface.getBoundingClientRect()
    const anchorRect = anchor.getBoundingClientRect()
    if (surfaceRect.height > 0 && anchorRect.height > 0) {
      usageVisible.value = anchorRect.top < surfaceRect.bottom - 24
      return
    }
  }
  usageVisible.value = surface.scrollTop > 48
}

function observeUsageVisibility(): void {
  disconnectUsageObserver()
  if (unmounted || !meteringEnabled.value) {
    usageVisible.value = false
    return
  }
  const surface = surfaceRef.value
  const anchor = usageAnchorRef.value
  if (!surface || !anchor) return
  updateUsageVisibilityFromScroll()
  if (typeof IntersectionObserver !== 'function') return
  usageObserver = new IntersectionObserver(
    (entries) => {
      const entry = entries[entries.length - 1]
      if (!entry) return
      usageVisible.value = entry.isIntersecting
    },
    { root: surface, rootMargin: '0px 0px -24px 0px', threshold: 0 },
  )
  usageObserver.observe(anchor)
}

function onMeteringChange(installed: boolean): void {
  meteringEnabled.value = installed
  if (!installed) {
    usageVisible.value = false
    disconnectUsageObserver()
  }
}

function onSurfaceScroll(): void {
  if (usageObserver) return
  updateUsageVisibilityFromScroll()
}

function prefersReducedMotion(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches
}

function scrollToUsage(): void {
  const target = usageAnchorRef.value
  if (!target) return
  const behavior: ScrollBehavior = prefersReducedMotion() ? 'auto' : 'smooth'
  if (typeof target.scrollIntoView === 'function') {
    target.scrollIntoView({ behavior, block: 'start' })
  } else {
    const surface = surfaceRef.value
    if (surface && typeof surface.scrollTo === 'function') {
      surface.scrollTo({ top: target.offsetTop, behavior })
    }
  }
  const heading = typeof target.querySelector === 'function'
    ? target.querySelector<HTMLElement>('h2[tabindex="-1"]')
    : null
  if (heading && typeof heading.focus === 'function') {
    heading.focus({ preventScroll: true })
  }
}

watch(showUsageCue, (visible) => {
  if (visible) return
  const btn = cueButtonRef.value
  if (btn && typeof document !== 'undefined' && document.activeElement === btn && typeof btn.blur === 'function') {
    btn.blur()
  }
})

watch([workspace, isAddon], ([ws, addon]) => {
  if (!ws || addon) {
    meteringEnabled.value = false
    usageVisible.value = false
    disconnectUsageObserver()
  }
})

watch([meteringEnabled, surfaceRef, usageAnchorRef], async ([enabled], _prev, onCleanup) => {
  let cancelled = false
  onCleanup(() => {
    cancelled = true
    disconnectUsageObserver()
  })
  if (!enabled) {
    usageVisible.value = false
    return
  }
  await nextTick()
  if (cancelled || unmounted || !meteringEnabled.value) return
  observeUsageVisibility()
})

onBeforeUnmount(() => {
  unmounted = true
  disconnectUsageObserver()
})
</script>

<template>
  <AppLayout :full-bleed="Boolean(workspace && !isAddon)">
    <div v-if="workspace && isAddon" class="space-y-5">
      <WorkspaceControlHeader
        :workspace-name="workspaceName"
        :organization-name="organizationName"
        :status="workspace.clusterName ? 'Ready' : 'Provisioning'"
        :status-tone="workspace.clusterName ? 'success' : 'warning'"
      >
        <template #actions>
          <router-link :to="scopePath('/settings/workspaces')" class="k-btn k-btn--ghost text-[12px]">
            <Settings class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
            Workspace settings
          </router-link>
          <router-link :to="scopePath('/settings/organizations')" class="k-btn k-btn--ghost text-[12px]">
            <Building2 class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
            Organization settings
          </router-link>
        </template>
      </WorkspaceControlHeader>

      <AddonContract v-if="tenant.orgUUID" :orgUUID="tenant.orgUUID" :workspace="workspace" />
    </div>

    <div v-else-if="workspace" class="workspace-home-surface" ref="surfaceRef" @scroll.passive="onSurfaceScroll">
      <div class="workspace-home-fold">
        <DashboardAgentComposer />
        <div
          v-if="meteringEnabled"
          class="workspace-home-usage-cue"
          :class="{ 'workspace-home-usage-cue--hidden': !showUsageCue }"
          :aria-hidden="!showUsageCue || undefined"
          :inert="!showUsageCue"
          data-testid="home-scroll-usage-cue"
        >
          <button
            ref="cueButtonRef"
            type="button"
            class="workspace-home-usage-cue__btn"
            :tabindex="showUsageCue ? 0 : -1"
            aria-label="Scroll down to view plan usage"
            aria-controls="workspace-home-usage"
            data-testid="home-scroll-usage-cue-btn"
            @click="scrollToUsage"
          >
            <span class="workspace-home-usage-cue__label">Plan usage</span>
            <ArrowDown class="workspace-home-usage-cue__icon h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
          </button>
        </div>
      </div>
      <!-- The organization's usage against its plan, where the platform meters it. -->
      <div
        id="workspace-home-usage"
        ref="usageAnchorRef"
        class="workspace-home-usage"
        :class="meteringEnabled ? 'mx-auto my-6 w-full max-w-[51.25rem] px-4' : ''"
      >
        <DashboardUsageTile @installed-change="onMeteringChange" />
      </div>
    </div>
  </AppLayout>
</template>

<style scoped>
.workspace-home-surface {
  height: 100%;
  min-height: 0;
  overflow-y: auto;
  overscroll-behavior: contain;
  padding-bottom: env(safe-area-inset-bottom, 0px);
  background: color-mix(in srgb, var(--color-surface-raised, #111320) 70%, var(--color-surface, #0a0b12));
}
.workspace-home-fold {
  display: flex;
  flex-direction: column;
  min-block-size: 100%;
}
.workspace-home-fold > :deep(.dashboard-home),
.workspace-home-fold > :deep(.home-empty) {
  flex: 1 1 auto;
  min-block-size: 0;
  block-size: auto;
}
.workspace-home-usage-cue {
  flex: 0 0 auto;
  display: flex;
  justify-content: center;
  padding: 2px 16px 10px;
  opacity: 1;
  transition: opacity 180ms ease;
}
.workspace-home-usage-cue--hidden {
  opacity: 0;
  pointer-events: none;
}
.workspace-home-usage-cue--hidden .workspace-home-usage-cue__icon {
  animation-play-state: paused;
}
.workspace-home-usage-cue__btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-height: 28px;
  padding: 4px 10px;
  border: 1px solid transparent;
  border-radius: 4px;
  background: transparent;
  color: var(--color-text-muted);
  font-size: 12px;
  font-weight: 500;
  line-height: 1;
  cursor: pointer;
  transition: color 150ms ease, background-color 150ms ease, border-color 150ms ease;
}
.workspace-home-usage-cue__btn:hover {
  color: var(--color-text-primary);
  background: var(--color-surface-overlay);
  border-color: var(--color-border-subtle);
}
.workspace-home-usage-cue__btn:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: 2px;
  color: var(--color-text-primary);
}
.workspace-home-usage-cue__icon {
  flex-shrink: 0;
  color: var(--color-accent);
  animation: rg-home-usage-cue-nudge 2.4s ease-in-out infinite;
}
.workspace-home-usage {
  scroll-margin-top: 1.5rem;
}
@media (max-width: 767px) {
  .workspace-home-usage-cue {
    padding: 0 16px 12px;
  }
  .workspace-home-usage-cue__btn {
    min-height: 36px;
    padding: 6px 12px;
  }
  .workspace-home-usage {
    scroll-margin-top: calc(52px + env(safe-area-inset-top, 0px) + 0.75rem);
  }
}
@media (pointer: coarse) {
  .workspace-home-usage-cue__btn {
    min-height: 44px;
  }
}
@keyframes rg-home-usage-cue-nudge {
  0%, 60%, 100% {
    transform: translateY(0);
  }
  75% {
    transform: translateY(2.5px);
  }
  88% {
    transform: translateY(0);
  }
}
:global(html.is-tab-hidden .workspace-home-usage-cue__icon) {
  animation-play-state: paused;
}
@media (prefers-reduced-motion: reduce) {
  .workspace-home-usage-cue {
    transition: none;
  }
  .workspace-home-usage-cue__icon {
    animation: none !important;
  }
}
</style>
