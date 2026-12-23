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

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch, type CSSProperties } from 'vue'
import { useRoute } from 'vue-router'
import { ChevronRight, MoreHorizontal, Pin } from 'lucide-vue-next'
import NavIcon from '@/components/NavIcon.vue'
import type { NavItem } from '@/lib/shellNavigation'

const props = defineProps<{
  items: readonly NavItem[]
  pinnedNames: ReadonlySet<string>
  expanded: boolean
  dockSide: 'left' | 'right'
  isItemActive: (item: NavItem) => boolean
  isChildActive: (path: string) => boolean
}>()

const emit = defineEmits<{
  togglePin: [addonName: string]
  openChange: [open: boolean]
}>()

const route = useRoute()
const panelId = useId()
const triggerRef = ref<HTMLButtonElement | null>(null)
const panelRef = ref<HTMLElement | null>(null)
const backdropRef = ref<HTMLElement | null>(null)
const isOpen = ref(false)
const positionReady = ref(false)
const position = ref({ top: 0, left: 0 })
const expandedSections = ref<Record<string, boolean>>({})

const mobileMedia = typeof window !== 'undefined' && typeof window.matchMedia === 'function'
  ? window.matchMedia('(max-width: 767px)')
  : null
const isMobileSheet = ref(mobileMedia?.matches ?? false)
function onMobileMediaChange(event: MediaQueryListEvent) {
  isMobileSheet.value = event.matches
}

let hoverOpenTimer: ReturnType<typeof setTimeout> | undefined
let hoverCloseTimer: ReturnType<typeof setTimeout> | undefined
let expandRepositionTimer: ReturnType<typeof setTimeout> | undefined
let positionFrame: number | null = null
let disposed = false

const unpinnedActive = computed(() =>
  props.items.some(item => !props.pinnedNames.has(item.addonName ?? '') && props.isItemActive(item)),
)

const panelStyle = computed<CSSProperties>(() => ({
  top: `${position.value.top}px`,
  left: `${position.value.left}px`,
  visibility: positionReady.value ? 'visible' : 'hidden',
}))

function clearTimers() {
  if (hoverOpenTimer !== undefined) {
    clearTimeout(hoverOpenTimer)
    hoverOpenTimer = undefined
  }
  if (hoverCloseTimer !== undefined) {
    clearTimeout(hoverCloseTimer)
    hoverCloseTimer = undefined
  }
  if (expandRepositionTimer !== undefined) {
    clearTimeout(expandRepositionTimer)
    expandRepositionTimer = undefined
  }
}

function clearCloseTimer() {
  if (hoverCloseTimer !== undefined) {
    clearTimeout(hoverCloseTimer)
    hoverCloseTimer = undefined
  }
}

function clamp(value: number, minimum: number, maximum: number): number {
  const upperBound = Math.max(minimum, maximum)
  return Math.min(Math.max(value, minimum), upperBound)
}

function updatePosition() {
  if (!isOpen.value || disposed || typeof window === 'undefined') return
  const trigger = triggerRef.value
  const panel = panelRef.value
  if (!trigger || !panel) return

  const margin = 12
  const gap = 8
  const triggerRect = trigger.getBoundingClientRect()
  const panelRect = panel.getBoundingClientRect()
  const panelWidth = panelRect.width || 240
  const panelHeight = panelRect.height || 320

  const top = clamp(triggerRect.top - 4, margin, window.innerHeight - panelHeight - margin)
  let left = props.dockSide === 'right'
    ? triggerRect.left - panelWidth - gap
    : triggerRect.right + gap

  if (props.dockSide !== 'right' && left + panelWidth > window.innerWidth - margin) {
    left = triggerRect.left - panelWidth - gap
  } else if (props.dockSide === 'right' && left < margin) {
    left = triggerRect.right + gap
  }
  left = clamp(left, margin, window.innerWidth - panelWidth - margin)

  position.value = { top, left }
  positionReady.value = true
}

function schedulePosition() {
  if (!isOpen.value || typeof window === 'undefined') return
  if (positionFrame !== null) {
    window.cancelAnimationFrame(positionFrame)
    positionFrame = null
  }
  void nextTick(() => {
    if (!isOpen.value || disposed) return
    if (typeof window.requestAnimationFrame === 'function') {
      positionFrame = window.requestAnimationFrame(() => {
        positionFrame = null
        updatePosition()
      })
    } else {
      updatePosition()
    }
  })
}

function setOpen(next: boolean, restoreFocus = false) {
  if (isOpen.value === next) return
  isOpen.value = next
  if (next) {
    positionReady.value = false
    schedulePosition()
  } else {
    positionReady.value = false
    if (restoreFocus) void nextTick(() => triggerRef.value?.focus())
  }
  emit('openChange', next)
}

function openMenu() {
  clearTimers()
  setOpen(true)
}

function closeMenu(restoreFocus = false) {
  clearTimers()
  setOpen(false, restoreFocus)
}

function toggleOpen() {
  if (isOpen.value) closeMenu()
  else openMenu()
}

function onTriggerMouseEnter() {
  clearCloseTimer()
  if (!props.expanded || isOpen.value || hoverOpenTimer !== undefined) return
  hoverOpenTimer = setTimeout(() => {
    hoverOpenTimer = undefined
    if (!props.expanded || !triggerRef.value?.matches(':hover')) return
    setOpen(true)
  }, 60)
}

function onScheduleClose() {
  if (hoverOpenTimer !== undefined) {
    clearTimeout(hoverOpenTimer)
    hoverOpenTimer = undefined
  }
  clearCloseTimer()
  hoverCloseTimer = setTimeout(() => {
    hoverCloseTimer = undefined
    setOpen(false)
  }, 180)
}

function isSectionsOpen(item: NavItem): boolean {
  if (!item.children?.length) return false
  return expandedSections.value[item.to] ?? props.isItemActive(item)
}

function toggleSections(item: NavItem) {
  expandedSections.value = { ...expandedSections.value, [item.to]: !isSectionsOpen(item) }
  schedulePosition()
}

function handleDocumentPointerDown(event: PointerEvent) {
  if (!isOpen.value) return
  const target = event.target as Node | null
  if (!target) return
  if (triggerRef.value?.contains(target) || panelRef.value?.contains(target)) return
  if (backdropRef.value?.contains(target)) {
    event.preventDefault()
    event.stopPropagation()
    closeMenu(true)
    return
  }
  closeMenu()
}

function handleDocumentKeydown(event: KeyboardEvent) {
  if (isOpen.value && event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    closeMenu(true)
  }
}

function handleViewportChange() {
  if (isOpen.value) updatePosition()
}

watch(() => route.fullPath, () => {
  closeMenu()
})

watch(() => props.expanded, (expanded) => {
  if (!expanded) {
    if (hoverOpenTimer !== undefined) {
      clearTimeout(hoverOpenTimer)
      hoverOpenTimer = undefined
    }
    return
  }
  if (!isOpen.value) return
  schedulePosition()
  if (expandRepositionTimer !== undefined) clearTimeout(expandRepositionTimer)
  expandRepositionTimer = setTimeout(() => {
    expandRepositionTimer = undefined
    if (isOpen.value && !disposed) updatePosition()
  }, 210)
})

watch(() => props.items.length, (len) => {
  if (len === 0) closeMenu()
  else if (isOpen.value) schedulePosition()
})

onMounted(() => {
  mobileMedia?.addEventListener('change', onMobileMediaChange)
  if (typeof document !== 'undefined') {
    document.addEventListener('pointerdown', handleDocumentPointerDown, true)
    document.addEventListener('keydown', handleDocumentKeydown)
  }
  if (typeof window !== 'undefined') {
    window.addEventListener('resize', handleViewportChange)
    window.addEventListener('scroll', handleViewportChange, true)
  }
})

onBeforeUnmount(() => {
  disposed = true
  clearTimers()
  mobileMedia?.removeEventListener('change', onMobileMediaChange)
  if (positionFrame !== null && typeof window !== 'undefined') {
    window.cancelAnimationFrame(positionFrame)
    positionFrame = null
  }
  if (typeof document !== 'undefined') {
    document.removeEventListener('pointerdown', handleDocumentPointerDown, true)
    document.removeEventListener('keydown', handleDocumentKeydown)
  }
  if (typeof window !== 'undefined') {
    window.removeEventListener('resize', handleViewportChange)
    window.removeEventListener('scroll', handleViewportChange, true)
  }
})
</script>

<template>
  <div class="workspace-overflow-anchor shrink-0">
    <button
      ref="triggerRef"
      type="button"
      class="shell-nav-link workspace-overflow-trigger flex h-8 w-full items-center rounded-md border-0 bg-transparent p-0 text-xs font-medium transition-colors duration-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
      :class="isOpen || unpinnedActive
        ? 'bg-accent-subtle text-accent shadow-[0_0_14px_var(--color-accent-glow)]'
        : 'text-text-secondary hover:bg-surface-overlay/50 hover:text-text-primary'"
      aria-haspopup="menu"
      :aria-expanded="isOpen ? 'true' : 'false'"
      :aria-controls="panelId"
      :aria-label="expanded ? undefined : 'More workspace add-ons'"
      :title="expanded ? undefined : 'More workspace add-ons'"
      @mouseenter="onTriggerMouseEnter"
      @mouseleave="onScheduleClose"
      @click="toggleOpen"
    >
      <span class="flex h-8 w-10 shrink-0 items-center justify-center">
        <MoreHorizontal class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
      </span>
      <span class="min-w-0 flex-1 truncate pr-2 text-left transition-opacity duration-150" :class="expanded ? 'opacity-100' : 'opacity-0'">
        More
      </span>
    </button>

    <Teleport to="body">
      <div
        v-if="isOpen && isMobileSheet"
        ref="backdropRef"
        class="fixed inset-0 z-[1000] bg-black/45"
        aria-hidden="true"
        @pointerdown.stop.prevent="closeMenu(true)"
        @click.stop.prevent
      />
      <div
        v-if="isOpen"
        :id="panelId"
        ref="panelRef"
        role="menu"
        aria-label="Workspace add-ons"
        :style="isMobileSheet ? undefined : panelStyle"
        class="fixed overflow-y-auto border border-border-default bg-surface-raised p-1.5 shadow-xl"
        :class="isMobileSheet
          ? 'workspace-overflow-sheet z-[1001] overscroll-contain'
          : 'workspace-overflow-panel w-60 max-h-[calc(100dvh-24px)] rounded-xl'"
        @mouseenter="clearCloseTimer"
        @mouseleave="onScheduleClose"
      >
        <div
          v-for="item in items"
          :key="item.to"
          class="workspace-overflow-item"
        >
          <div
            class="workspace-overflow-row group flex h-9 items-center rounded-lg transition-colors"
            :class="isItemActive(item)
              ? 'bg-accent-subtle text-accent'
              : 'text-text-primary hover:bg-surface-overlay/70'"
          >
            <router-link
              :to="item.to"
              role="menuitem"
              class="flex h-9 min-w-0 flex-1 items-center gap-2.5 rounded-lg px-2 text-[13px] font-medium focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              :aria-current="isItemActive(item) ? 'page' : undefined"
              @click="closeMenu(false)"
            >
              <NavIcon :item="item" class="h-4 w-4 shrink-0" />
              <span class="min-w-0 flex-1 truncate">{{ item.label }}</span>
            </router-link>
            <button
              v-if="item.children?.length"
              type="button"
              class="mr-0.5 flex h-6 w-6 shrink-0 items-center justify-center rounded-md border-0 bg-transparent p-0 text-text-secondary transition-colors hover:bg-surface-overlay hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              :aria-label="isSectionsOpen(item) ? `Hide ${item.label} sections` : `Show ${item.label} sections`"
              :aria-expanded="isSectionsOpen(item)"
              @click.stop="toggleSections(item)"
            >
              <ChevronRight class="h-3 w-3 transition-transform duration-150 motion-reduce:transition-none" :class="isSectionsOpen(item) ? 'rotate-90' : ''" :stroke-width="2" aria-hidden="true" />
            </button>
            <button
              v-if="item.addonName"
              type="button"
              class="workspace-overflow-pin mr-1 flex h-6 w-6 shrink-0 items-center justify-center rounded-md border-0 bg-transparent p-0 transition-opacity focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              :class="pinnedNames.has(item.addonName)
                ? 'opacity-100 text-text-secondary hover:bg-surface-overlay hover:text-text-primary'
                : 'opacity-0 group-hover:opacity-100 group-focus-within:opacity-100 focus-visible:opacity-100 text-text-secondary/80 hover:bg-surface-overlay hover:text-text-primary'"
              :aria-label="pinnedNames.has(item.addonName) ? `Unpin ${item.label} from sidebar` : `Pin ${item.label} to sidebar`"
              :aria-pressed="pinnedNames.has(item.addonName)"
              :title="pinnedNames.has(item.addonName) ? 'Unpin from sidebar' : 'Pin to sidebar'"
              @click.stop.prevent="emit('togglePin', item.addonName)"
            >
              <Pin class="h-3.5 w-3.5" :class="pinnedNames.has(item.addonName) ? 'fill-current' : ''" :stroke-width="1.75" aria-hidden="true" />
            </button>
          </div>
          <div
            v-if="isSectionsOpen(item)"
            role="group"
            :aria-label="`${item.label} sections`"
            class="mb-1 ml-4 flex flex-col border-l border-border-default/70 pl-2.5"
          >
            <router-link
              v-for="child in item.children"
              :key="child.to"
              :to="child.to"
              role="menuitem"
              class="flex h-7 items-center rounded-md px-2 text-xs transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              :class="isChildActive(child.to) ? 'bg-accent-subtle font-medium text-accent' : 'text-text-secondary hover:bg-surface-overlay/70 hover:text-text-primary'"
              :aria-current="isChildActive(child.to) ? 'page' : undefined"
              @click="closeMenu(false)"
            >
              <span class="min-w-0 truncate">{{ child.label }}</span>
            </router-link>
          </div>
        </div>
      </div>
    </Teleport>
  </div>
</template>

<style scoped>
.workspace-overflow-panel {
  z-index: var(--k-layer-menu, 1000);
}

.workspace-overflow-sheet {
  inset: auto 8px calc(8px + env(safe-area-inset-bottom, 0px)) 8px;
  width: auto;
  max-width: none;
  max-height: min(75dvh, calc(100dvh - 24px));
  border-radius: 6px;
}

.workspace-overflow-trigger {
  justify-content: flex-start;
  font-weight: 500;
}

.workspace-overflow-row:hover .workspace-overflow-pin,
.workspace-overflow-row:focus-within .workspace-overflow-pin {
  opacity: 1;
}

@media (hover: none) {
  .workspace-overflow-pin {
    opacity: 1;
  }
}

@media (pointer: coarse) {
  .workspace-overflow-trigger,
  .workspace-overflow-row {
    min-height: 44px;
  }
  .workspace-overflow-pin {
    opacity: 1;
    min-height: 36px;
    min-width: 36px;
  }
}
</style>
