<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ArrowLeft, Check, ChevronDown, ChevronRight, ChevronUp, Lock, Users, X } from 'lucide-vue-next'
import { trapTabInContainer } from '@portal/portalkit/focusTrap'
import type {
  ThreadGroupBy,
  ThreadSidebarPrefs,
  ThreadSortBy,
  ThreadSubtitleMode,
} from '../threadSidebarPrefs'

export interface SidebarAgentOption {
  name: string
  displayName: string
  count: number
  toneClass: string
}

const props = withDefaults(defineProps<{
  open: boolean
  anchorEl: HTMLElement | null
  prefs: ThreadSidebarPrefs
  archivedOnly: boolean
  showRemovedProjects?: boolean
  removedProjectCount?: number
  unreadOnly: boolean
  visibilityFilter: '' | 'private' | 'shared'
  agentFilter: string
  agents: readonly SidebarAgentOption[]
  totalActiveCount: number
  unreadCount: number
  notificationSound?: boolean
  notificationSoundSupported?: boolean
  showThinking?: boolean
}>(), {
  showRemovedProjects: false,
  removedProjectCount: 0,
  notificationSound: false,
  notificationSoundSupported: true,
  showThinking: false,
})

const emit = defineEmits<{
  close: []
  'update:groupBy': [value: ThreadGroupBy]
  'update:sortBy': [value: ThreadSortBy]
  'update:archivedOnly': [value: boolean]
  'update:showRemovedProjects': [value: boolean]
  'update:unreadOnly': [value: boolean]
  'update:visibilityFilter': [value: '' | 'private' | 'shared']
  'update:agentFilter': [value: string]
  'update:subtitle': [value: ThreadSubtitleMode]
  'update:showProviderIcon': [value: boolean]
  'update:showTimestamp': [value: boolean]
  'toggle-notification-sound': []
  'toggle-show-thinking': []
  'mark-all-read': []
}>()

type SubmenuKind = 'group' | 'sort' | 'filters' | 'subtitle' | 'decorations' | ''

const panelRef = ref<HTMLElement | null>(null)
const submenuRef = ref<HTMLElement | null>(null)
const groupBtnRef = ref<HTMLElement | null>(null)
const sortBtnRef = ref<HTMLElement | null>(null)
const filtersBtnRef = ref<HTMLElement | null>(null)
const subtitleBtnRef = ref<HTMLElement | null>(null)
const decorationsBtnRef = ref<HTMLElement | null>(null)

const advancedOpen = ref(false)
const activeSubmenu = ref<SubmenuKind>('')
const inlineSubmenu = ref<SubmenuKind>('')
const submenuVisible = ref(false)
const panelStyle = ref<Record<string, string>>({})
const submenuStyle = ref<Record<string, string>>({})
const desktopViewport = ref(typeof window !== 'undefined' ? window.innerWidth >= 768 : true)
let closeTimer: ReturnType<typeof setTimeout> | undefined
let viewportQuery: MediaQueryList | null = null

const groupByLabels: Record<ThreadGroupBy, string> = {
  project: 'Project / Folder',
  agent: 'Agent',
  visibility: 'Visibility',
  none: 'None',
}

const sortByLabels: Record<ThreadSortBy, string> = {
  updated: 'Updated',
  created: 'Created',
  title: 'Title',
  manual: 'Manual',
}

const subtitleLabels: Record<ThreadSubtitleMode, string> = {
  agent: 'Agent',
  project: 'Project',
  none: 'None',
}

const activeFilterSummary = computed(() => {
  const parts: string[] = []
  if (props.unreadOnly) parts.push('Unread')
  if (props.visibilityFilter === 'private') parts.push('Private')
  else if (props.visibilityFilter === 'shared') parts.push('Shared')
  if (props.agentFilter) {
    const match = props.agents.find(a => a.name === props.agentFilter)
    parts.push(match?.displayName || props.agentFilter)
  }
  return parts.join(', ')
})

const decorationSummary = computed(() => {
  const enabled: string[] = []
  if (props.prefs.showProviderIcon) enabled.push('Model')
  if (props.prefs.showTimestamp) enabled.push('Time')
  if (enabled.length === 2) return 'All'
  if (enabled.length === 0) return 'None'
  return enabled[0]
})

function submenuLabel(kind: SubmenuKind): string {
  switch (kind) {
    case 'group': return 'Group By'
    case 'sort': return 'Sort By'
    case 'filters': return 'Filters'
    case 'subtitle': return 'Subtitle'
    case 'decorations': return 'Decorations'
    default: return ''
  }
}

function submenuTrigger(kind: SubmenuKind): HTMLElement | null {
  switch (kind) {
    case 'group': return groupBtnRef.value
    case 'sort': return sortBtnRef.value
    case 'filters': return filtersBtnRef.value
    case 'subtitle': return subtitleBtnRef.value
    case 'decorations': return decorationsBtnRef.value
    default: return null
  }
}

function cancelSubmenuClose(): void {
  if (closeTimer !== undefined) {
    clearTimeout(closeTimer)
    closeTimer = undefined
  }
}

function scheduleSubmenuClose(): void {
  cancelSubmenuClose()
  closeTimer = setTimeout(() => {
    closeTimer = undefined
    activeSubmenu.value = ''
  }, 160)
}

function hoverSubmenu(kind: SubmenuKind): void {
  cancelSubmenuClose()
  activeSubmenu.value = kind
}

function updatePanelPosition(): void {
  if (!props.open || !props.anchorEl || typeof window === 'undefined') return
  const MENU_WIDTH = 248
  const MARGIN = 10
  const GAP = 6
  const ESTIMATED_HEIGHT = advancedOpen.value ? 406 : 248
  const anchorRect = props.anchorEl.getBoundingClientRect()
  const railRect = props.anchorEl.closest('aside')?.getBoundingClientRect()
  const fitsBesideRail = Boolean(railRect && railRect.width > 0 && railRect.right + GAP + MENU_WIDTH + MARGIN <= window.innerWidth)
  const left = fitsBesideRail && railRect
    ? railRect.right + GAP
    : Math.max(MARGIN, Math.min(anchorRect.left, window.innerWidth - MENU_WIDTH - MARGIN))
  const maxTop = Math.max(MARGIN, window.innerHeight - ESTIMATED_HEIGHT - MARGIN)
  const preferredTop = fitsBesideRail ? anchorRect.top : anchorRect.bottom + GAP
  const top = Math.max(MARGIN, Math.min(preferredTop, maxTop))
  panelStyle.value = {
    top: `${Math.round(top)}px`,
    left: `${Math.round(left)}px`,
    width: `${MENU_WIDTH}px`,
  }
}

function updateSubmenuPosition(): void {
  const kind = activeSubmenu.value
  if (!props.open || !kind || !desktopViewport.value || inlineSubmenu.value) {
    submenuVisible.value = false
    return
  }
  const panelRect = panelRef.value?.getBoundingClientRect()
  if (!panelRect || panelRect.width === 0) {
    submenuVisible.value = false
    return
  }
  const SUB_WIDTH = 212
  const GAP = 4
  const MARGIN = 10
  const fallbackHeight = kind === 'filters'
    ? Math.min(460, Math.max(240, (props.agents.length + 8) * 30 + 24))
    : kind === 'group'
      ? 164
      : 132
  const measuredHeight = submenuRef.value?.offsetHeight ?? 0
  const ESTIMATED_HEIGHT = measuredHeight > 0
    ? Math.min(measuredHeight, window.innerHeight - MARGIN * 2)
    : fallbackHeight
  const rightSpace = window.innerWidth - panelRect.right - GAP - MARGIN
  const leftSpace = panelRect.left - GAP - MARGIN
  let left: number | null = null
  if (rightSpace >= SUB_WIDTH) left = panelRect.right + GAP
  else if (leftSpace >= SUB_WIDTH) left = panelRect.left - GAP - SUB_WIDTH
  if (left === null) {
    submenuVisible.value = false
    return
  }
  const rowEl = submenuTrigger(kind)
  const rowTop = rowEl?.getBoundingClientRect().top ?? panelRect.top
  const maxTop = Math.max(MARGIN, window.innerHeight - ESTIMATED_HEIGHT - MARGIN)
  const top = Math.max(MARGIN, Math.min(rowTop - 4, maxTop))
  submenuStyle.value = {
    top: `${Math.round(top)}px`,
    left: `${Math.round(left)}px`,
    width: `${SUB_WIDTH}px`,
  }
  submenuVisible.value = true
}

function focusFirstSubmenuItem(): void {
  void nextTick(() => {
    const container = inlineSubmenu.value ? panelRef.value : submenuRef.value
    const first = container?.querySelector<HTMLElement>('button:not(:disabled)')
    first?.focus({ preventScroll: true })
  })
}

function closeSubmenuToTrigger(): void {
  const prev = activeSubmenu.value
  activeSubmenu.value = ''
  submenuVisible.value = false
  if (prev) submenuTrigger(prev)?.focus({ preventScroll: true })
}

function handleSubmenuClick(kind: Exclude<SubmenuKind, ''>, fromKeyboard = false): void {
  cancelSubmenuClose()
  if (!desktopViewport.value) {
    inlineSubmenu.value = kind
    if (fromKeyboard) focusFirstSubmenuItem()
    return
  }
  activeSubmenu.value = kind
  updateSubmenuPosition()
  if (!submenuVisible.value) {
    inlineSubmenu.value = kind
  }
  if (fromKeyboard) focusFirstSubmenuItem()
}

function toggleAdvanced(): void {
  activeSubmenu.value = ''
  advancedOpen.value = !advancedOpen.value
  void nextTick(updatePanelPosition)
}

function handleMarkAllRead(): void {
  if (!props.unreadCount) return
  emit('mark-all-read')
  emit('close')
}

function onDocPointerDown(event: PointerEvent): void {
  if (!props.open) return
  const target = event.target instanceof Node ? event.target : null
  if (!target) {
    emit('close')
    return
  }
  if (panelRef.value?.contains(target) || submenuRef.value?.contains(target) || props.anchorEl?.contains(target)) {
    return
  }
  emit('close')
}

function onDocKeydown(event: KeyboardEvent): void {
  if (!props.open) return
  if (event.key === 'Tab' && !desktopViewport.value) {
    trapTabInContainer(event, panelRef.value)
    return
  }
  if (event.key !== 'Escape') return
  event.preventDefault()
  event.stopPropagation()
  if (inlineSubmenu.value) {
    const prev = inlineSubmenu.value
    inlineSubmenu.value = ''
    void nextTick(() => submenuTrigger(prev)?.focus({ preventScroll: true }))
    return
  }
  if (activeSubmenu.value) {
    closeSubmenuToTrigger()
    return
  }
  emit('close')
  void nextTick(() => props.anchorEl?.focus({ preventScroll: true }))
}

function onViewportChange(event: MediaQueryListEvent | MediaQueryList): void {
  desktopViewport.value = event.matches
  if (desktopViewport.value) inlineSubmenu.value = ''
}

watch(() => props.open, open => {
  cancelSubmenuClose()
  activeSubmenu.value = ''
  inlineSubmenu.value = ''
  submenuVisible.value = false
  if (open) {
    advancedOpen.value = false
    void nextTick(() => {
      updatePanelPosition()
      panelRef.value?.focus({ preventScroll: true })
    })
  }
})

watch([() => props.open, () => props.anchorEl, advancedOpen], () => {
  if (props.open) void nextTick(updatePanelPosition)
})

watch([() => props.open, activeSubmenu, inlineSubmenu, desktopViewport, () => props.agents.length], () => {
  void nextTick(() => {
    updateSubmenuPosition()
    if (submenuVisible.value) void nextTick(updateSubmenuPosition)
  })
})

onMounted(() => {
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    viewportQuery = window.matchMedia('(min-width: 768px)')
    onViewportChange(viewportQuery)
    viewportQuery.addEventListener?.('change', onViewportChange)
  }
  document.addEventListener('pointerdown', onDocPointerDown, { capture: true })
  document.addEventListener('keydown', onDocKeydown, { capture: true })
  window.addEventListener('resize', updatePanelPosition)
})

onBeforeUnmount(() => {
  cancelSubmenuClose()
  viewportQuery?.removeEventListener?.('change', onViewportChange)
  document.removeEventListener('pointerdown', onDocPointerDown, { capture: true })
  document.removeEventListener('keydown', onDocKeydown, { capture: true })
  window.removeEventListener('resize', updatePanelPosition)
})
</script>

<template>
  <Teleport to="body">
    <div
      v-if="open && !desktopViewport"
      class="k-ai-mobile-sheet-backdrop"
      aria-hidden="true"
      @click="onClose"
    />
    <div
      v-if="open"
      ref="panelRef"
      class="agents-thread-menu agents-sidebar-menu"
      :class="{ 'k-ai-mobile-sheet': !desktopViewport }"
      :style="desktopViewport ? panelStyle : undefined"
      :role="!desktopViewport ? 'dialog' : 'menu'"
      :aria-modal="!desktopViewport ? 'true' : undefined"
      aria-label="Customize sidebar"
      data-testid="threads-sidebar-menu"
      tabindex="-1"
      @mouseenter="cancelSubmenuClose"
      @mouseleave="scheduleSubmenuClose"
    >
      <div v-if="!desktopViewport && !inlineSubmenu" class="k-ai-mobile-sheet__head">
        <span class="k-ai-mobile-sheet__title">Customize sidebar</span>
        <button type="button" class="k-ai-mobile-sheet__btn" aria-label="Close" @click="onClose">
          <X :size="18" :stroke-width="1.9" aria-hidden="true" />
        </button>
      </div>
      <template v-if="inlineSubmenu">
        <div class="agents-thread-menu__subhead">
          <button
            type="button"
            class="agents-thread-menu__back"
            aria-label="Back to Customize Sidebar"
            @click="inlineSubmenu = ''"
          >
            <ArrowLeft :size="13" :stroke-width="1.85" aria-hidden="true" />
          </button>
          <span class="agents-thread-menu__subhead-title">{{ submenuLabel(inlineSubmenu) }}</span>
        </div>

        <template v-if="inlineSubmenu === 'group'">
          <button
            v-for="mode in (['project', 'agent', 'visibility', 'none'] as const)"
            :key="`ig:${mode}`"
            type="button"
            class="agents-thread-menu__item"
            role="menuitemradio"
            :aria-checked="prefs.groupBy === mode ? 'true' : 'false'"
            @click="emit('update:groupBy', mode)"
          >
            <span class="agents-thread-menu__label">{{ groupByLabels[mode] }}</span>
            <Check v-if="prefs.groupBy === mode" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
          </button>
        </template>

        <template v-else-if="inlineSubmenu === 'sort'">
          <button
            v-for="sort in (['updated', 'created', 'title', 'manual'] as const)"
            :key="`is:${sort}`"
            type="button"
            class="agents-thread-menu__item"
            role="menuitemradio"
            :aria-checked="prefs.sortBy === sort ? 'true' : 'false'"
            @click="emit('update:sortBy', sort)"
          >
            <span class="agents-thread-menu__label">{{ sortByLabels[sort] }}</span>
            <Check v-if="prefs.sortBy === sort" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
          </button>
        </template>

        <template v-else-if="inlineSubmenu === 'filters'">
          <button
            type="button"
            class="agents-thread-menu__item"
            role="menuitemcheckbox"
            :aria-checked="unreadOnly ? 'true' : 'false'"
            @click="emit('update:unreadOnly', !unreadOnly)"
          >
            <span class="agents-thread-menu__label">Unread only</span>
            <Check v-if="unreadOnly" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
          </button>
          <div class="agents-thread-menu__divider" />
          <div class="agents-thread-menu__section-title">Visibility</div>
          <button
            type="button"
            class="agents-thread-menu__item"
            role="menuitemradio"
            :aria-checked="!visibilityFilter ? 'true' : 'false'"
            @click="emit('update:visibilityFilter', '')"
          >
            <span class="agents-thread-menu__label">All visibility</span>
            <Check v-if="!visibilityFilter" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
          </button>
          <button
            type="button"
            class="agents-thread-menu__item"
            role="menuitemradio"
            :aria-checked="visibilityFilter === 'private' ? 'true' : 'false'"
            @click="emit('update:visibilityFilter', 'private')"
          >
            <Lock :size="12" :stroke-width="1.8" class="agents-thread-menu__icon" aria-hidden="true" />
            <span class="agents-thread-menu__label">Private only</span>
            <Check v-if="visibilityFilter === 'private'" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
          </button>
          <button
            type="button"
            class="agents-thread-menu__item"
            role="menuitemradio"
            :aria-checked="visibilityFilter === 'shared' ? 'true' : 'false'"
            @click="emit('update:visibilityFilter', 'shared')"
          >
            <Users :size="12" :stroke-width="1.8" class="agents-thread-menu__icon" aria-hidden="true" />
            <span class="agents-thread-menu__label">Shared only</span>
            <Check v-if="visibilityFilter === 'shared'" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
          </button>
          <div class="agents-thread-menu__divider" />
          <div class="agents-thread-menu__section-title">Agent</div>
          <button
            type="button"
            class="agents-thread-menu__item"
            role="menuitemradio"
            :aria-checked="!agentFilter ? 'true' : 'false'"
            @click="emit('update:agentFilter', '')"
          >
            <span class="agents-thread-menu__label">All agents</span>
            <span class="agents-sidebar-menu__count">{{ totalActiveCount }}</span>
            <Check v-if="!agentFilter" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
          </button>
          <button
            v-for="ag in agents"
            :key="`iaf:${ag.name}`"
            type="button"
            class="agents-thread-menu__item"
            role="menuitemradio"
            :aria-checked="agentFilter === ag.name ? 'true' : 'false'"
            @click="emit('update:agentFilter', ag.name)"
          >
            <span class="agents-threads-item__dot" :class="ag.toneClass" aria-hidden="true" />
            <span class="agents-thread-menu__label">{{ ag.displayName }}</span>
            <span class="agents-sidebar-menu__count">{{ ag.count }}</span>
            <Check v-if="agentFilter === ag.name" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
          </button>
        </template>

        <template v-else-if="inlineSubmenu === 'subtitle'">
          <button
            v-for="mode in (['agent', 'project', 'none'] as const)"
            :key="`isub:${mode}`"
            type="button"
            class="agents-thread-menu__item"
            role="menuitemradio"
            :aria-checked="prefs.subtitle === mode ? 'true' : 'false'"
            @click="emit('update:subtitle', mode)"
          >
            <span class="agents-thread-menu__label">{{ subtitleLabels[mode] }}</span>
            <Check v-if="prefs.subtitle === mode" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
          </button>
        </template>

        <template v-else-if="inlineSubmenu === 'decorations'">
          <button
            type="button"
            class="agents-thread-menu__item"
            role="menuitemcheckbox"
            :aria-checked="prefs.showProviderIcon ? 'true' : 'false'"
            @click="emit('update:showProviderIcon', !prefs.showProviderIcon)"
          >
            <span class="agents-thread-menu__label">Model icon</span>
            <Check v-if="prefs.showProviderIcon" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
          </button>
          <button
            type="button"
            class="agents-thread-menu__item"
            role="menuitemcheckbox"
            :aria-checked="prefs.showTimestamp ? 'true' : 'false'"
            @click="emit('update:showTimestamp', !prefs.showTimestamp)"
          >
            <span class="agents-thread-menu__label">Timestamp</span>
            <Check v-if="prefs.showTimestamp" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
          </button>
        </template>
      </template>

      <template v-else>
        <button
          ref="groupBtnRef"
          type="button"
          class="agents-thread-menu__item"
          :class="{ 'is-submenu-open': activeSubmenu === 'group' }"
          role="menuitem"
          aria-haspopup="menu"
          :aria-expanded="activeSubmenu === 'group' ? 'true' : 'false'"
          data-testid="threads-sidebar-group-by"
          @mouseenter="hoverSubmenu('group')"
          @keydown.right.prevent="handleSubmenuClick('group', true)"
          @click="handleSubmenuClick('group')"
        >
          <span class="agents-thread-menu__label">Group By</span>
          <span class="agents-sidebar-menu__value">{{ groupByLabels[prefs.groupBy] }}</span>
          <ChevronRight :size="12" :stroke-width="1.8" class="agents-thread-menu__chev" aria-hidden="true" />
        </button>

        <button
          ref="sortBtnRef"
          type="button"
          class="agents-thread-menu__item"
          :class="{ 'is-submenu-open': activeSubmenu === 'sort' }"
          role="menuitem"
          aria-haspopup="menu"
          :aria-expanded="activeSubmenu === 'sort' ? 'true' : 'false'"
          data-testid="threads-sidebar-sort-by"
          @mouseenter="hoverSubmenu('sort')"
          @keydown.right.prevent="handleSubmenuClick('sort', true)"
          @click="handleSubmenuClick('sort')"
        >
          <span class="agents-thread-menu__label">Sort By</span>
          <span class="agents-sidebar-menu__value">{{ sortByLabels[prefs.sortBy] }}</span>
          <ChevronRight :size="12" :stroke-width="1.8" class="agents-thread-menu__chev" aria-hidden="true" />
        </button>

        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitemcheckbox"
          :aria-checked="archivedOnly ? 'true' : 'false'"
          data-testid="threads-sidebar-archived-only"
          @mouseenter="activeSubmenu = ''"
          @click="emit('update:archivedOnly', !archivedOnly)"
        >
          <span class="agents-thread-menu__label">Archived Only</span>
          <span class="agents-sidebar-menu__switch" :class="{ 'is-on': archivedOnly }" aria-hidden="true">
            <span class="agents-sidebar-menu__switch-thumb" />
          </span>
        </button>

        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitemcheckbox"
          :aria-checked="showRemovedProjects ? 'true' : 'false'"
          data-testid="threads-sidebar-removed-projects"
          @mouseenter="activeSubmenu = ''"
          @click="emit('update:showRemovedProjects', !showRemovedProjects)"
        >
          <span class="agents-thread-menu__label">Removed Projects</span>
          <span v-if="removedProjectCount > 0" class="agents-sidebar-menu__count">{{ removedProjectCount }}</span>
          <span class="agents-sidebar-menu__switch" :class="{ 'is-on': showRemovedProjects }" aria-hidden="true">
            <span class="agents-sidebar-menu__switch-thumb" />
          </span>
        </button>

        <button
          v-if="notificationSoundSupported"
          type="button"
          class="agents-thread-menu__item"
          role="menuitemcheckbox"
          :aria-checked="notificationSound ? 'true' : 'false'"
          title="Play a subtle chime when an agent finishes or needs input"
          data-testid="threads-sidebar-notification-sound"
          @mouseenter="activeSubmenu = ''"
          @click="emit('toggle-notification-sound')"
        >
          <span class="agents-thread-menu__label">Notification Sound</span>
          <span class="agents-sidebar-menu__switch" :class="{ 'is-on': notificationSound }" aria-hidden="true">
            <span class="agents-sidebar-menu__switch-thumb" />
          </span>
        </button>

        <div class="agents-thread-menu__divider" />

        <button
          type="button"
          class="agents-thread-menu__item agents-sidebar-menu__advanced"
          role="menuitem"
          :aria-expanded="advancedOpen ? 'true' : 'false'"
          data-testid="threads-sidebar-advanced-toggle"
          @mouseenter="activeSubmenu = ''"
          @click="toggleAdvanced"
        >
          <span class="agents-thread-menu__label">Advanced</span>
          <ChevronUp v-if="advancedOpen" :size="12" :stroke-width="1.8" class="agents-thread-menu__chev" aria-hidden="true" />
          <ChevronDown v-else :size="12" :stroke-width="1.8" class="agents-thread-menu__chev" aria-hidden="true" />
        </button>

        <template v-if="advancedOpen">
          <button
            ref="filtersBtnRef"
            type="button"
            class="agents-thread-menu__item"
            :class="{ 'is-submenu-open': activeSubmenu === 'filters' }"
            role="menuitem"
            aria-haspopup="menu"
            :aria-expanded="activeSubmenu === 'filters' ? 'true' : 'false'"
            data-testid="threads-sidebar-filters"
            @mouseenter="hoverSubmenu('filters')"
            @keydown.right.prevent="handleSubmenuClick('filters', true)"
            @click="handleSubmenuClick('filters')"
          >
            <span class="agents-thread-menu__label">Filters</span>
            <span v-if="activeFilterSummary" class="agents-sidebar-menu__value">{{ activeFilterSummary }}</span>
            <ChevronRight :size="12" :stroke-width="1.8" class="agents-thread-menu__chev" aria-hidden="true" />
          </button>

          <button
            ref="subtitleBtnRef"
            type="button"
            class="agents-thread-menu__item"
            :class="{ 'is-submenu-open': activeSubmenu === 'subtitle' }"
            role="menuitem"
            aria-haspopup="menu"
            :aria-expanded="activeSubmenu === 'subtitle' ? 'true' : 'false'"
            data-testid="threads-sidebar-subtitle"
            @mouseenter="hoverSubmenu('subtitle')"
            @keydown.right.prevent="handleSubmenuClick('subtitle', true)"
            @click="handleSubmenuClick('subtitle')"
          >
            <span class="agents-thread-menu__label">Subtitle</span>
            <span class="agents-sidebar-menu__value">{{ subtitleLabels[prefs.subtitle] }}</span>
            <ChevronRight :size="12" :stroke-width="1.8" class="agents-thread-menu__chev" aria-hidden="true" />
          </button>

          <button
            ref="decorationsBtnRef"
            type="button"
            class="agents-thread-menu__item"
            :class="{ 'is-submenu-open': activeSubmenu === 'decorations' }"
            role="menuitem"
            aria-haspopup="menu"
            :aria-expanded="activeSubmenu === 'decorations' ? 'true' : 'false'"
            data-testid="threads-sidebar-decorations"
            @mouseenter="hoverSubmenu('decorations')"
            @keydown.right.prevent="handleSubmenuClick('decorations', true)"
            @click="handleSubmenuClick('decorations')"
          >
            <span class="agents-thread-menu__label">Decorations</span>
            <span class="agents-sidebar-menu__value">{{ decorationSummary }}</span>
            <ChevronRight :size="12" :stroke-width="1.8" class="agents-thread-menu__chev" aria-hidden="true" />
          </button>

          <button
            type="button"
            class="agents-thread-menu__item"
            role="menuitemcheckbox"
            :aria-checked="showThinking ? 'true' : 'false'"
            title="Show low-level model reasoning inside thread activity"
            data-testid="threads-sidebar-show-thinking"
            @mouseenter="activeSubmenu = ''"
            @click="emit('toggle-show-thinking')"
          >
            <span class="agents-thread-menu__label">Show Thinking</span>
            <span class="agents-sidebar-menu__switch" :class="{ 'is-on': showThinking }" aria-hidden="true">
              <span class="agents-sidebar-menu__switch-thumb" />
            </span>
          </button>

          <button
            type="button"
            class="agents-thread-menu__item"
            role="menuitem"
            :disabled="unreadCount === 0"
            data-testid="threads-sidebar-mark-all-read"
            @mouseenter="activeSubmenu = ''"
            @click="handleMarkAllRead"
          >
            <span class="agents-thread-menu__label">Mark All as Read</span>
          </button>
        </template>
      </template>
    </div>

    <div
      v-if="open && submenuVisible && activeSubmenu"
      ref="submenuRef"
      class="agents-thread-menu agents-thread-menu__submenu"
      :style="submenuStyle"
      role="menu"
      :aria-label="submenuLabel(activeSubmenu)"
      data-testid="threads-sidebar-submenu"
      @mouseenter="cancelSubmenuClose"
      @mouseleave="scheduleSubmenuClose"
      @keydown.left.prevent="closeSubmenuToTrigger"
    >
      <template v-if="activeSubmenu === 'group'">
        <button
          v-for="mode in (['project', 'agent', 'visibility', 'none'] as const)"
          :key="`sg:${mode}`"
          type="button"
          class="agents-thread-menu__item"
          role="menuitemradio"
          :aria-checked="prefs.groupBy === mode ? 'true' : 'false'"
          @click="emit('update:groupBy', mode)"
        >
          <span class="agents-thread-menu__label">{{ groupByLabels[mode] }}</span>
          <Check v-if="prefs.groupBy === mode" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
      </template>

      <template v-else-if="activeSubmenu === 'sort'">
        <button
          v-for="sort in (['updated', 'created', 'title', 'manual'] as const)"
          :key="`ss:${sort}`"
          type="button"
          class="agents-thread-menu__item"
          role="menuitemradio"
          :aria-checked="prefs.sortBy === sort ? 'true' : 'false'"
          @click="emit('update:sortBy', sort)"
        >
          <span class="agents-thread-menu__label">{{ sortByLabels[sort] }}</span>
          <Check v-if="prefs.sortBy === sort" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
      </template>

      <template v-else-if="activeSubmenu === 'filters'">
        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitemcheckbox"
          :aria-checked="unreadOnly ? 'true' : 'false'"
          @click="emit('update:unreadOnly', !unreadOnly)"
        >
          <span class="agents-thread-menu__label">Unread only</span>
          <Check v-if="unreadOnly" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
        <div class="agents-thread-menu__divider" />
        <div class="agents-thread-menu__section-title">Visibility</div>
        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitemradio"
          :aria-checked="!visibilityFilter ? 'true' : 'false'"
          data-testid="threads-sidebar-filter-vis-all"
          @click="emit('update:visibilityFilter', '')"
        >
          <span class="agents-thread-menu__label">All visibility</span>
          <Check v-if="!visibilityFilter" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitemradio"
          :aria-checked="visibilityFilter === 'private' ? 'true' : 'false'"
          data-testid="threads-sidebar-filter-vis-private"
          @click="emit('update:visibilityFilter', 'private')"
        >
          <Lock :size="12" :stroke-width="1.8" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Private only</span>
          <Check v-if="visibilityFilter === 'private'" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitemradio"
          :aria-checked="visibilityFilter === 'shared' ? 'true' : 'false'"
          data-testid="threads-sidebar-filter-vis-shared"
          @click="emit('update:visibilityFilter', 'shared')"
        >
          <Users :size="12" :stroke-width="1.8" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Shared only</span>
          <Check v-if="visibilityFilter === 'shared'" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
        <div class="agents-thread-menu__divider" />
        <div class="agents-thread-menu__section-title">Agent</div>
        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitemradio"
          :aria-checked="!agentFilter ? 'true' : 'false'"
          @click="emit('update:agentFilter', '')"
        >
          <span class="agents-thread-menu__label">All agents</span>
          <span class="agents-sidebar-menu__count">{{ totalActiveCount }}</span>
          <Check v-if="!agentFilter" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
        <button
          v-for="ag in agents"
          :key="`saf:${ag.name}`"
          type="button"
          class="agents-thread-menu__item"
          role="menuitemradio"
          :aria-checked="agentFilter === ag.name ? 'true' : 'false'"
          @click="emit('update:agentFilter', ag.name)"
        >
          <span class="agents-threads-item__dot" :class="ag.toneClass" aria-hidden="true" />
          <span class="agents-thread-menu__label">{{ ag.displayName }}</span>
          <span class="agents-sidebar-menu__count">{{ ag.count }}</span>
          <Check v-if="agentFilter === ag.name" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
      </template>

      <template v-else-if="activeSubmenu === 'subtitle'">
        <button
          v-for="mode in (['agent', 'project', 'none'] as const)"
          :key="`ssub:${mode}`"
          type="button"
          class="agents-thread-menu__item"
          role="menuitemradio"
          :aria-checked="prefs.subtitle === mode ? 'true' : 'false'"
          @click="emit('update:subtitle', mode)"
        >
          <span class="agents-thread-menu__label">{{ subtitleLabels[mode] }}</span>
          <Check v-if="prefs.subtitle === mode" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
      </template>

      <template v-else-if="activeSubmenu === 'decorations'">
        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitemcheckbox"
          :aria-checked="prefs.showProviderIcon ? 'true' : 'false'"
          @click="emit('update:showProviderIcon', !prefs.showProviderIcon)"
        >
          <span class="agents-thread-menu__label">Model icon</span>
          <Check v-if="prefs.showProviderIcon" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitemcheckbox"
          :aria-checked="prefs.showTimestamp ? 'true' : 'false'"
          @click="emit('update:showTimestamp', !prefs.showTimestamp)"
        >
          <span class="agents-thread-menu__label">Timestamp</span>
          <Check v-if="prefs.showTimestamp" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
      </template>
    </div>
  </Teleport>
</template>
