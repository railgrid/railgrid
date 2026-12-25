<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AIWorkbenchLauncher owns the shared launcher presentation. Providers supply
  filtered, admitted tab views and retain ownership of tab state, navigation,
  and admission decisions.
-->
<script setup lang="ts">
import { ArrowLeft, ArrowRight, ArrowUpRight, ChevronRight, PanelRight, Search, X } from 'lucide-vue-next'
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { ensureAgentUIStyles } from '../agentkit/styles'
import AIWorkbenchPane from './AIWorkbenchPane.vue'
import type { AIWorkbenchLauncherItemView } from './ai'
import { safeConversationID } from './conversation'

const props = withDefaults(defineProps<{
  existingTabs?: readonly AIWorkbenchLauncherItemView[]
  suggestedItems?: readonly AIWorkbenchLauncherItemView[]
  /** Controlled query; providers decide how the filtered arrays are built. */
  query?: string
  description?: string
  variant?: 'cards' | 'rows' | 'palette'
  hideHeader?: boolean
  autoFocus?: boolean
  active?: boolean
  backLabel?: string
  searchLabel?: string
  searchPlaceholder?: string
  existingHeading?: string
  suggestedHeading?: string
  emptyLabel?: string
  showSearch?: boolean
  canDismiss?: boolean
  showKeyboardHints?: boolean
}>(), {
  existingTabs: () => [],
  suggestedItems: () => [],
  query: '',
  description: 'Open a workbench tool.',
  variant: 'cards',
  hideHeader: false,
  autoFocus: false,
  active: false,
  backLabel: undefined,
  searchLabel: 'Search workbench tools',
  searchPlaceholder: 'Search for tools...',
  existingHeading: 'Jump to existing tab',
  suggestedHeading: 'Suggested',
  emptyLabel: 'No workbench tabs found.',
  showSearch: true,
  canDismiss: true,
  showKeyboardHints: false,
})

const emit = defineEmits<{
  'update:query': [query: string]
  'select-existing': [id: string, event: MouseEvent]
  select: [id: string, event: MouseEvent]
  back: []
  dismiss: []
}>()

ensureAgentUIStyles()

const launcherID = safeConversationID('k-ai-workbench-launcher')
const listboxID = `${launcherID}-listbox`
const existingHeadingID = `${launcherID}-existing-heading`
const suggestedHeadingID = `${launcherID}-suggested-heading`
const searchInputRef = ref<HTMLInputElement | null>(null)
const launcherRootRef = ref<HTMLDivElement | null>(null)
const activeIndex = ref(-1)
const liveAnnouncement = ref('')

const isPalette = computed(() => props.variant === 'palette')

interface LauncherSection {
  existing: boolean
  items: AIWorkbenchLauncherItemView[]
  heading: string
  badge: string | number | undefined
  id: string
}

const sections = computed<LauncherSection[]>(() => {
  const groups = new Map<string, AIWorkbenchLauncherItemView[]>()
  for (const item of props.suggestedItems) {
    const heading = isPalette.value ? (item.group || '') : (item.group || props.suggestedHeading)
    const items = groups.get(heading) || []
    items.push(item)
    groups.set(heading, items)
  }
  const suggested: LauncherSection[] = [...groups].map(([heading, items], index) => {
    const badge = items.find(item => item.groupBadge !== undefined)?.groupBadge
    return { existing: false, items, heading, badge, id: `${suggestedHeadingID}-${index}` }
  })
  return [
    ...(props.existingTabs.length ? [{ existing: true, items: [...props.existingTabs], heading: props.existingHeading, badge: undefined, id: existingHeadingID }] : []),
    ...suggested,
  ]
})

const flatItems = computed(() => {
  const out: Array<{ existing: boolean; item: AIWorkbenchLauncherItemView; optionId: string }> = []
  let idx = 0
  for (const section of sections.value) {
    for (const item of section.items) {
      out.push({ existing: section.existing, item, optionId: `${launcherID}-opt-${idx++}` })
    }
  }
  return out
})

const itemOffsetBySection = computed(() => {
  const offsets: number[] = []
  let cursor = 0
  for (const section of sections.value) {
    offsets.push(cursor)
    cursor += section.items.length
  }
  return offsets
})

const activeOptionId = computed(() => {
  if (!isPalette.value || activeIndex.value < 0) return undefined
  return flatItems.value[activeIndex.value]?.optionId
})

function isTouchOrMobileViewport(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
  return window.matchMedia('(pointer: coarse)').matches || window.matchMedia('(max-width: 767px)').matches
}

function focusSearchIfNeeded(): void {
  if (!props.autoFocus || !props.active || !props.showSearch || isTouchOrMobileViewport()) return
  if (typeof document !== 'undefined' && document.activeElement?.closest('[role="tablist"]')) return
  void nextTick(() => {
    if (!props.showSearch) return
    if (typeof document !== 'undefined' && document.activeElement?.closest('[role="tablist"]')) return
    searchInputRef.value?.focus()
  })
}

function onSearchBlur(): void {
  activeIndex.value = -1
}

onMounted(focusSearchIfNeeded)
watch(() => props.active, (active) => {
  if (active) {
    activeIndex.value = isPalette.value && props.query.trim() && flatItems.value.length > 0 ? 0 : -1
    focusSearchIfNeeded()
  }
})
watch(() => props.query, (q) => {
  activeIndex.value = isPalette.value && q.trim() && flatItems.value.length > 0 ? 0 : -1
})
watch(() => props.backLabel, (next, prev) => {
  activeIndex.value = isPalette.value && props.query.trim() && flatItems.value.length > 0 ? 0 : -1
  if (!isPalette.value || next === prev) return
  liveAnnouncement.value = next ? `Showing ${next}` : 'Returned to workbench launcher'
  if (props.active && props.showSearch && !isTouchOrMobileViewport()) {
    void nextTick(() => {
      searchInputRef.value?.focus()
    })
  }
})
watch(() => flatItems.value.length, (len) => {
  if (len === 0) activeIndex.value = -1
  else if (activeIndex.value >= len) activeIndex.value = len - 1
  else if (isPalette.value && props.query.trim() && activeIndex.value < 0) activeIndex.value = 0
})

function selectItem(existing: boolean, item: AIWorkbenchLauncherItemView, event: MouseEvent): void {
  if (existing) emit('select-existing', item.id, event)
  else emit('select', item.id, event)
}

function updateQuery(event: Event): void {
  const target = event.target as HTMLInputElement | null
  emit('update:query', target?.value || '')
}

function clearQuery(): void {
  emit('update:query', '')
  if (isPalette.value) {
    void nextTick(() => {
      searchInputRef.value?.focus()
    })
  }
}

function scrollFocusedIntoView(index: number): void {
  void nextTick(() => {
    const opt = flatItems.value[index]
    if (!opt || !launcherRootRef.value) return
    const el = launcherRootRef.value.querySelector<HTMLElement>(`[id="${opt.optionId}"]`)
    el?.scrollIntoView?.({ block: 'nearest' })
  })
}

function handleKeydown(event: KeyboardEvent): void {
  if (!isPalette.value || event.isComposing) return
  const target = event.target as HTMLElement | null
  if (event.key === 'Escape') {
    if (target?.closest('[role="dialog"], [role="alertdialog"], [data-k-modal], [data-k-menu]')) return
    if (props.query) {
      event.preventDefault()
      event.stopPropagation()
      clearQuery()
      return
    }
    if (props.backLabel) {
      event.preventDefault()
      event.stopPropagation()
      emit('back')
      return
    }
    if (props.canDismiss) {
      event.preventDefault()
      event.stopPropagation()
      emit('dismiss')
    }
    return
  }
  if (target?.closest('.k-ai-launcher__search-actions, .k-ai-launcher__back, .k-ai-launcher__search-clear')) {
    return
  }
  const onSearchOrCard = target === searchInputRef.value || Boolean(target?.closest('.k-ai-launcher__card'))
  if (event.key === 'ArrowDown') {
    if (!onSearchOrCard || !flatItems.value.length) return
    event.preventDefault()
    activeIndex.value = (activeIndex.value + 1) % flatItems.value.length
    scrollFocusedIntoView(activeIndex.value)
    return
  }
  if (event.key === 'ArrowUp') {
    if (!onSearchOrCard || !flatItems.value.length) return
    event.preventDefault()
    activeIndex.value = activeIndex.value <= 0 ? flatItems.value.length - 1 : activeIndex.value - 1
    scrollFocusedIntoView(activeIndex.value)
    return
  }
  if (event.key === 'Home') {
    if (!onSearchOrCard || !flatItems.value.length || (target === searchInputRef.value && Boolean(props.query))) return
    event.preventDefault()
    activeIndex.value = 0
    scrollFocusedIntoView(0)
    return
  }
  if (event.key === 'End') {
    if (!onSearchOrCard || !flatItems.value.length || (target === searchInputRef.value && Boolean(props.query))) return
    event.preventDefault()
    activeIndex.value = flatItems.value.length - 1
    scrollFocusedIntoView(activeIndex.value)
    return
  }
  if (event.key === 'Enter') {
    if (target !== searchInputRef.value) return
    const entry = activeIndex.value >= 0 ? flatItems.value[activeIndex.value] : undefined
    if (!entry) return
    event.preventDefault()
    selectItem(entry.existing, entry.item, new MouseEvent('click', { bubbles: true }))
  }
}

function trailingIcon(item: AIWorkbenchLauncherItemView) {
  if (isPalette.value) {
    if (item.trailing === 'chevron') return ChevronRight
    if (item.trailing === 'external') return ArrowUpRight
    return null
  }
  if (item.trailing === 'none') return null
  if (item.trailing === 'chevron') return ChevronRight
  if (item.trailing === 'external') return ArrowUpRight
  return ArrowRight
}

function optionAriaLabel(item: AIWorkbenchLauncherItemView): string | undefined {
  if (item.ariaLabel) return item.ariaLabel
  return isPalette.value ? undefined : `Open ${item.title}`
}

function badgeClass(tone: AIWorkbenchLauncherItemView['badgeTone']): string {
  return `k-ai-launcher__status-tag--${tone || 'muted'}`
}
</script>

<template>
  <AIWorkbenchPane
    :title="hideHeader && isPalette ? undefined : 'New tab'"
    :description="hideHeader && isPalette ? undefined : description"
  >
    <div
      ref="launcherRootRef"
      class="k-ai-launcher"
      :class="{
        'k-ai-launcher--rows': variant === 'rows',
        'k-ai-launcher--palette': isPalette,
      }"
      data-k-workbench-launcher
      @keydown="handleKeydown"
    >
      <h2 v-if="hideHeader && isPalette" class="k-ai-sr-only">New tab launcher</h2>
      <span v-if="isPalette" class="k-ai-sr-only" role="status" aria-live="polite">{{ liveAnnouncement }}</span>

      <div v-if="showSearch" class="k-ai-launcher__search-row">
        <div
          class="k-ai-search k-ai-launcher__search"
          :class="{ 'k-ai-search--clearable': Boolean(props.query) }"
        >
          <Search class="k-ai-search__icon k-ai-launcher__search-icon" :stroke-width="1.75" aria-hidden="true" />
          <input
            ref="searchInputRef"
            type="search"
            class="k-input k-ai-search__input"
            :role="isPalette ? 'combobox' : undefined"
            :aria-expanded="isPalette ? (flatItems.length ? 'true' : 'false') : undefined"
            :aria-autocomplete="isPalette ? 'list' : undefined"
            :aria-controls="isPalette && flatItems.length ? listboxID : undefined"
            :value="props.query"
            :placeholder="searchPlaceholder"
            :aria-label="searchLabel"
            :aria-activedescendant="activeOptionId"
            @input="updateQuery"
            @blur="onSearchBlur"
          />
          <button
            v-if="props.query"
            type="button"
            class="k-ai-search__clear k-ai-launcher__search-clear"
            title="Clear search"
            aria-label="Clear search"
            @click="clearQuery"
          >
            <X :stroke-width="1.75" aria-hidden="true" />
          </button>
        </div>
        <div v-if="$slots['search-actions']" class="k-ai-launcher__search-actions">
          <slot name="search-actions" />
        </div>
      </div>

      <button
        v-if="backLabel"
        type="button"
        class="k-ai-launcher__back"
        data-k-workbench-launcher-back
        @click="emit('back')"
      >
        <ArrowLeft :size="14" :stroke-width="1.75" aria-hidden="true" />
        <span>{{ backLabel }}</span>
      </button>

      <div
        v-if="flatItems.length"
        :id="isPalette ? listboxID : undefined"
        :role="isPalette ? 'listbox' : undefined"
        :aria-label="isPalette ? searchLabel : undefined"
        class="k-ai-launcher__list"
      >
        <section
          v-for="(section, sectionIndex) in sections"
          :key="section.id"
          class="k-ai-launcher__section"
          :class="{ 'k-ai-launcher__section--named': Boolean(section.heading) }"
          :role="isPalette ? 'group' : undefined"
          :aria-labelledby="section.heading ? section.id : undefined"
        >
          <h3 v-if="section.heading" :id="section.id" class="k-ai-launcher__heading">
            <span>{{ section.heading }}</span>
            <span v-if="section.badge !== undefined" class="k-ai-launcher__badge">{{ section.badge }}</span>
          </h3>
          <button
            v-for="(item, itemIndex) in section.items"
            :id="flatItems[itemOffsetBySection[sectionIndex] + itemIndex]?.optionId"
            :key="item.id"
            type="button"
            class="k-ai-launcher__card"
            :class="{
              'k-ai-launcher__card--existing': section.existing,
              'k-ai-launcher__card--indented': (item.indent ?? 0) > 0,
              'k-ai-launcher__card--subtle': Boolean(item.subtle),
              'k-ai-launcher__card--focused': isPalette && activeIndex === itemOffsetBySection[sectionIndex] + itemIndex,
            }"
            :style="item.indent ? { '--k-launcher-indent': String(item.indent) } : undefined"
            :role="isPalette ? 'option' : undefined"
            :aria-selected="isPalette ? (activeIndex === itemOffsetBySection[sectionIndex] + itemIndex ? 'true' : 'false') : undefined"
            :tabindex="isPalette ? -1 : undefined"
            :aria-label="optionAriaLabel(item)"
            :title="item.subtitle ? `${item.title} — ${item.subtitle}` : item.title"
            :data-focused="isPalette && activeIndex === itemOffsetBySection[sectionIndex] + itemIndex ? 'true' : undefined"
            :data-k-workbench-launcher-existing="section.existing ? item.id : undefined"
            :data-k-workbench-launcher-option="section.existing ? undefined : item.id"
            @mousedown="isPalette ? $event.preventDefault() : undefined"
            @click="selectItem(section.existing, item, $event)"
          >
            <span
              class="k-ai-launcher__icon"
              :class="item.iconTone && item.iconTone !== 'default' ? `k-ai-launcher__icon--${item.iconTone}` : undefined"
            >
              <img v-if="item.iconURL" :src="item.iconURL" alt="" />
              <component :is="item.icon || PanelRight" v-else :class="item.iconClass" :stroke-width="1.75" aria-hidden="true" />
            </span>
            <span class="k-ai-launcher__copy">
              <strong>{{ item.title }}</strong>
              <span v-if="isPalette && item.subtitle" class="k-ai-launcher__desc">{{ item.subtitle }}</span>
              <small v-else-if="!isPalette">{{ item.subtitle || 'Open tab' }}</small>
            </span>
            <span v-if="isPalette && item.meta" class="k-ai-launcher__meta">{{ item.meta }}</span>
            <span
              v-if="isPalette && item.badge"
              class="k-ai-launcher__status-tag"
              :class="badgeClass(item.badgeTone)"
            >
              <span class="k-ai-launcher__status-dot" aria-hidden="true" />
              <span v-if="item.badgeSrPrefix" class="k-ai-sr-only">{{ item.badgeSrPrefix }} </span>
              <span>{{ item.badge }}</span>
            </span>
            <kbd v-if="isPalette && item.shortcut" class="k-ai-launcher__shortcut">{{ item.shortcut }}</kbd>
            <component :is="trailingIcon(item)" v-if="trailingIcon(item)" class="k-ai-launcher__trailing" :stroke-width="1.75" aria-hidden="true" />
          </button>
        </section>
      </div>

      <div v-else class="k-ai-launcher__empty" role="status">
        <span>{{ emptyLabel }}</span>
        <div v-if="(isPalette && props.query) || $slots['empty-actions']" class="k-ai-launcher__empty-actions">
          <button
            v-if="isPalette && props.query"
            type="button"
            class="k-dashboard-action k-ai-launcher__empty-clear"
            @click="clearQuery"
          >
            Clear filter
          </button>
          <slot name="empty-actions" />
        </div>
      </div>

      <div v-if="isPalette && showKeyboardHints" class="k-ai-launcher__footer" aria-hidden="true">
        <span class="k-ai-launcher__hint"><kbd>↑</kbd><kbd>↓</kbd> Navigate</span>
        <span class="k-ai-launcher__hint"><kbd>↵</kbd> Open</span>
        <span class="k-ai-launcher__hint"><kbd>Esc</kbd> {{ props.query ? 'Clear' : props.backLabel ? 'Back' : 'Dismiss' }}</span>
      </div>
    </div>
  </AIWorkbenchPane>
</template>
