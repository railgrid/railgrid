<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AIWorkbenchTabs owns the shared tab strip, launcher, close affordances, and
  event forwarding used by AI workbenches. Callers own tab identity, active
  state, persistence, keyboard policy, and drag/reorder decisions.
-->
<script setup lang="ts">
import { Check, ChevronDown, ChevronLeft, ChevronRight, Plus, X } from 'lucide-vue-next'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ensureAgentUIStyles } from '../agentkit/styles'
import type { AIWorkbenchTabView } from './ai'
import AIMobileSheet from './AIMobileSheet.vue'
import AIWorkbenchTab from './AIWorkbenchTab.vue'

const props = withDefaults(defineProps<{
  tabs: readonly AIWorkbenchTabView[]
  ariaLabel?: string
  launcher?: boolean
  launcherLabel?: string
  launcherTitle?: string
  launcherDisabled?: boolean
  launcherActive?: boolean
  scrollPreviousLabel?: string
  scrollNextLabel?: string
  /** The caller gives the strip a bounded width, including in narrow panes. */
  fitViewport?: boolean
}>(), {
  ariaLabel: 'Workbench tabs',
  launcher: false,
  launcherLabel: 'New tab',
  launcherTitle: undefined,
  launcherDisabled: false,
  launcherActive: false,
  scrollPreviousLabel: 'Scroll tabs left',
  scrollNextLabel: 'Scroll tabs right',
  fitViewport: false,
})

const emit = defineEmits<{
  select: [id: string, event: MouseEvent]
  keydown: [id: string, event: KeyboardEvent]
  close: [id: string, event: MouseEvent]
  dragstart: [id: string, event: DragEvent]
  dragover: [id: string, event: DragEvent]
  drop: [id: string, event: DragEvent]
  dragend: [id: string, event: DragEvent]
  launch: [event: MouseEvent]
}>()

ensureAgentUIStyles()

const viewport = ref<HTMLDivElement | null>(null)
const hasOverflow = ref(false)
const canScrollPrevious = ref(false)
const canScrollNext = ref(false)
const mobileSheetOpen = ref(false)
const mobileViewport = ref(
  typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    ? window.matchMedia('(max-width: 767px)').matches
    : false,
)
let resizeObserver: ResizeObserver | undefined
let viewportQuery: MediaQueryList | null = null

const selectedTab = computed(() => props.launcherActive ? null : (props.tabs.find((tab) => tab.selected) ?? props.tabs[0] ?? null))

function updateScrollState(): void {
  const element = viewport.value
  if (!element) return

  const maxScrollLeft = Math.max(0, element.scrollWidth - element.clientWidth)
  hasOverflow.value = maxScrollLeft > 1
  canScrollPrevious.value = element.scrollLeft > 1
  canScrollNext.value = element.scrollLeft < maxScrollLeft - 1
}

function revealSelectedTab(): void {
  const element = viewport.value
  const selected = props.tabs.find((tab) => tab.selected)
  if (!element || !selected) return

  const tab = document.getElementById(selected.controlId)
  if (!tab || !element.contains(tab)) return

  const viewportBounds = element.getBoundingClientRect()
  const tabBounds = (tab.closest('.k-workbench-tab') || tab).getBoundingClientRect()
  const left = tabBounds.left < viewportBounds.left
    ? tabBounds.left - viewportBounds.left
    : tabBounds.right > viewportBounds.right
      ? tabBounds.right - viewportBounds.right
      : 0
  if (left) element.scrollBy({ left, behavior: 'auto' })
}

function refreshAfterLayout(): void {
  updateScrollState()
  revealSelectedTab()
}

function scrollByPage(direction: -1 | 1): void {
  const element = viewport.value
  if (!element) return

  const distance = Math.max(120, Math.floor(element.clientWidth * 0.75))
  element.scrollBy({ left: direction * distance, behavior: 'auto' })
}

function observeViewport(element: HTMLDivElement | null): void {
  resizeObserver?.disconnect()
  resizeObserver = undefined
  if (!element) return

  if (typeof ResizeObserver !== 'undefined') {
    resizeObserver = new ResizeObserver(refreshAfterLayout)
    resizeObserver.observe(element)
    const tabList = element.querySelector<HTMLElement>('[role="tablist"]')
    if (tabList) resizeObserver.observe(tabList)
  }

  refreshAfterLayout()
}

function onViewportChange(event: MediaQueryListEvent | MediaQueryList): void {
  mobileViewport.value = event.matches
  if (!event.matches) mobileSheetOpen.value = false
}

watch(viewport, (element) => {
  observeViewport(element)
}, { flush: 'post' })

watch(
  () => props.tabs.map((tab) => `${tab.id}\u0000${tab.controlId}\u0000${tab.title}\u0000${Boolean(tab.selected)}`).join('\u0001'),
  async () => {
    await nextTick()
    refreshAfterLayout()
  },
  { flush: 'post' },
)

onMounted(() => {
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    viewportQuery = window.matchMedia('(max-width: 767px)')
    mobileViewport.value = viewportQuery.matches
    viewportQuery.addEventListener?.('change', onViewportChange)
  }
  observeViewport(viewport.value)
})

onBeforeUnmount(() => {
  viewportQuery?.removeEventListener?.('change', onViewportChange)
  resizeObserver?.disconnect()
  resizeObserver = undefined
})

function closeLabel(tab: AIWorkbenchTabView): string {
  return `Close ${tab.title}`
}

function handleMobileSelect(id: string, event: MouseEvent): void {
  mobileSheetOpen.value = false
  emit('select', id, event)
}

function handleMobileLaunch(event: MouseEvent): void {
  mobileSheetOpen.value = false
  emit('launch', event)
}

function handleMobileClose(id: string, event: MouseEvent): void {
  if (props.tabs.length <= 1) mobileSheetOpen.value = false
  emit('close', id, event)
}
</script>

<template>
  <div class="k-workbench-tabs__strip" :class="{ 'k-workbench-tabs__strip--fit': fitViewport, 'k-workbench-tabs__strip--mobile': mobileViewport }">
    <template v-if="mobileViewport">
      <button
        type="button"
        class="k-workbench-tabs__mobile-trigger"
        :aria-label="selectedTab ? `Switch tab: ${selectedTab.title}` : (launcherActive ? (launcherLabel || 'New tab') : 'Open tabs')"
        aria-haspopup="dialog"
        :aria-expanded="mobileSheetOpen ? 'true' : 'false'"
        data-testid="workbench-mobile-tab-switcher"
        @click="mobileSheetOpen = true"
      >
        <span v-if="selectedTab" class="k-workbench-tabs__mobile-icon">
          <slot name="icon" :tab="selectedTab" />
        </span>
        <span class="k-workbench-tabs__mobile-label">
          <slot v-if="selectedTab" name="label" :tab="selectedTab">{{ selectedTab.title }}</slot>
          <template v-else-if="launcherActive">{{ launcherLabel || 'New tab' }}</template>
          <template v-else>Tabs</template>
        </span>
        <slot v-if="selectedTab" name="after-label" :tab="selectedTab" />
        <span class="k-workbench-tabs__mobile-count">({{ props.tabs.length }})</span>
        <ChevronDown :size="15" :stroke-width="1.85" class="k-workbench-tabs__mobile-chevron" aria-hidden="true" />
      </button>

      <button
        v-if="launcher"
        type="button"
        class="k-workbench-tabs__launcher"
        :class="{ 'k-workbench-tabs__launcher--active': launcherActive }"
        :title="launcherTitle || launcherLabel"
        :aria-label="launcherLabel"
        :disabled="launcherDisabled"
        @click="emit('launch', $event)"
      >
        <slot name="launcher-icon">
          <Plus :stroke-width="1.75" aria-hidden="true" />
        </slot>
        <slot name="launcher-indicator" />
      </button>

      <AIMobileSheet
        :open="mobileSheetOpen"
        :title="`Open tabs (${props.tabs.length})`"
        test-id="workbench-mobile-tabs-sheet"
        @close="mobileSheetOpen = false"
      >
        <div class="k-workbench-tabs__mobile-list" role="list" :aria-label="ariaLabel">
          <div v-for="tab in props.tabs" :key="tab.id" class="k-workbench-tabs__mobile-row" role="listitem">
            <button
              :id="tab.controlId"
              type="button"
              :data-tab-id="tab.dataTabId"
              class="k-workbench-tabs__mobile-item"
              :class="{ 'is-selected': tab.selected }"
              :aria-current="tab.selected ? 'page' : undefined"
              :disabled="tab.disabled"
              @click="handleMobileSelect(tab.id, $event)"
            >
              <slot name="icon" :tab="tab" />
              <span class="k-workbench-tabs__mobile-item-label">
                <slot name="label" :tab="tab">{{ tab.title }}</slot>
              </span>
              <slot name="after-label" :tab="tab" />
              <Check v-if="tab.selected" :size="15" :stroke-width="2" aria-hidden="true" />
            </button>
            <button
              v-if="tab.closeable"
              type="button"
              class="k-workbench-tabs__mobile-close"
              :aria-label="closeLabel(tab)"
              @click.stop="handleMobileClose(tab.id, $event)"
            >
              <slot name="close-icon" :tab="tab">
                <X :size="16" :stroke-width="1.75" aria-hidden="true" />
              </slot>
            </button>
          </div>
        </div>
        <slot name="mobile-sheet-extra" :close-sheet="() => { mobileSheetOpen = false }" />
        <button
          v-if="launcher"
          type="button"
          class="k-ai-mobile-sheet__action-row"
          :disabled="launcherDisabled"
          @click="handleMobileLaunch"
        >
          <Plus :size="16" :stroke-width="1.8" aria-hidden="true" />
          <span>{{ launcherLabel }}</span>
        </button>
      </AIMobileSheet>
    </template>

    <template v-else>
    <button
      v-if="hasOverflow"
      type="button"
      class="k-workbench-tabs__scroll-control"
      :aria-label="scrollPreviousLabel"
      :disabled="!canScrollPrevious"
      @click="scrollByPage(-1)"
    >
      <ChevronLeft :stroke-width="1.75" aria-hidden="true" />
    </button>

    <div
      ref="viewport"
      class="k-workbench-tabs__viewport"
      :class="{
        'k-workbench-tabs__viewport--fade-start': canScrollPrevious,
        'k-workbench-tabs__viewport--fade-end': canScrollNext,
      }"
      @scroll.passive="updateScrollState"
    >
      <div class="k-workbench-tabs" role="tablist" :aria-label="ariaLabel">
        <AIWorkbenchTab
          v-for="tab in props.tabs"
          :id="tab.controlId"
          :key="tab.id"
          :data-tab-id="tab.dataTabId"
          :active="tab.active ?? tab.selected"
          :dragged="tab.dragged"
          :drag-over="tab.dragOver"
          :drop-placement="tab.dropPlacement"
          :draggable="tab.draggable"
          :selected="tab.selected"
          :controls="tab.controls"
          :tabindex="tab.tabindex"
          :title="tab.title"
          :disabled="tab.disabled"
          @dragstart="emit('dragstart', tab.id, $event)"
          @dragover="emit('dragover', tab.id, $event)"
          @drop="emit('drop', tab.id, $event)"
          @dragend="emit('dragend', tab.id, $event)"
          @click="emit('select', tab.id, $event)"
          @keydown="emit('keydown', tab.id, $event)"
        >
          <template #leading>
            <slot name="leading" :tab="tab" />
          </template>
          <template #icon>
            <slot name="icon" :tab="tab" />
          </template>
          <slot name="label" :tab="tab">{{ tab.title }}</slot>
          <template #after-label>
            <slot name="after-label" :tab="tab" />
          </template>
          <template #trailing>
            <slot name="trailing" :tab="tab" />
            <button
              v-if="tab.closeable"
              type="button"
              class="k-workbench-tab__close"
              :title="closeLabel(tab)"
              :aria-label="closeLabel(tab)"
              @click.stop="emit('close', tab.id, $event)"
            >
              <slot name="close-icon" :tab="tab">
                <X :stroke-width="1.75" aria-hidden="true" />
              </slot>
            </button>
          </template>
        </AIWorkbenchTab>
      </div>
    </div>

    <button
      v-if="hasOverflow"
      type="button"
      class="k-workbench-tabs__scroll-control"
      :aria-label="scrollNextLabel"
      :disabled="!canScrollNext"
      @click="scrollByPage(1)"
    >
      <ChevronRight :stroke-width="1.75" aria-hidden="true" />
    </button>

    <button
      v-if="launcher"
      type="button"
      class="k-workbench-tabs__launcher"
      :class="{ 'k-workbench-tabs__launcher--active': launcherActive }"
      :title="launcherTitle || launcherLabel"
      :aria-label="launcherLabel"
      :disabled="launcherDisabled"
      @click="emit('launch', $event)"
    >
      <slot name="launcher-icon">
        <Plus :stroke-width="1.75" aria-hidden="true" />
      </slot>
      <slot name="launcher-indicator" />
    </button>
    </template>
  </div>
</template>
