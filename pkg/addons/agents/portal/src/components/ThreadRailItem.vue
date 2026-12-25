<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { Archive, ArchiveRestore, CircleHelp, Loader2, MoreVertical, Pin, Users } from 'lucide-vue-next'
import AIProviderBrandIcon from '@portal/agentkit/AIProviderBrandIcon.vue'
import { splitSearchHighlights } from '@portal/agentkit/ai'
import type { ProviderBrand } from '../providerBrand'
import type { AggregateThread } from '../threadFolders'
import type { ThreadSubtitleMode } from '../threadSidebarPrefs'

const props = withDefaults(defineProps<{
  entry: AggregateThread
  active: boolean
  running: boolean
  blockedOnQuestion?: boolean
  pinned: boolean
  unread: boolean
  menuOpen: boolean
  renaming: boolean
  busy: boolean
  providerBrand: ProviderBrand | null
  relativeTime: string
  title: string
  subtitleMode?: ThreadSubtitleMode
  subtitleLabel?: string
  showProviderIcon?: boolean
  showTimestamp?: boolean
  draggable?: boolean
  dragging?: boolean
  dropPlacement?: 'before' | 'after' | null
  searchSnippet?: string
  searchQuery?: string
}>(), {
  blockedOnQuestion: false,
  subtitleMode: 'agent',
  subtitleLabel: '',
  showProviderIcon: false,
  showTimestamp: true,
  draggable: false,
  dragging: false,
  dropPlacement: null,
  searchSnippet: '',
  searchQuery: '',
})

const snippetSegments = computed(() =>
  props.searchSnippet ? splitSearchHighlights(props.searchSnippet, props.searchQuery) : [],
)

const showMetaRow = computed(() => props.subtitleMode !== 'none')
const showInlineProviderIcon = computed(() =>
  props.subtitleMode === 'none' && props.showProviderIcon && Boolean(props.providerBrand),
)

const emit = defineEmits<{
  select: []
  prefetch: []
  'quick-archive': []
  'open-menu': [anchor: HTMLElement]
  'open-context-menu': [payload: { anchor: HTMLElement; point: { x: number; y: number } }]
  'hover-start': [rowEl: HTMLElement]
  'hover-end': []
  'rename-start': []
  'rename-save': [title: string]
  'rename-cancel': []
  dragstart: [event: DragEvent]
  dragover: [event: DragEvent, placement: 'before' | 'after']
  dragleave: []
  drop: [event: DragEvent, placement: 'before' | 'after']
  dragend: []
}>()

const rowRef = ref<HTMLElement | null>(null)
const selectBtnRef = ref<HTMLButtonElement | null>(null)
const menuBtnRef = ref<HTMLElement | null>(null)
const renameInputRef = ref<HTMLInputElement | null>(null)
const renameDraft = ref('')
const composing = ref(false)
let renameSettled = false
const PREFETCH_HOVER_DWELL_MS = 120
let prefetchTimer: ReturnType<typeof setTimeout> | null = null

function clearPrefetchTimer(): void {
  if (prefetchTimer !== null) {
    clearTimeout(prefetchTimer)
    prefetchTimer = null
  }
}

onBeforeUnmount(() => {
  clearPrefetchTimer()
})

watch(() => props.renaming, async active => {
  composing.value = false
  if (!active) return
  renameSettled = false
  renameDraft.value = props.title
  await nextTick()
  renameInputRef.value?.focus()
  renameInputRef.value?.select()
}, { flush: 'post', immediate: true })

function startRename(): void {
  if (props.renaming || props.busy) return
  emit('rename-start')
}

function onSelectClick(event: MouseEvent): void {
  if (event.detail > 1) return
  emit('hover-end')
  clearPrefetchTimer()
  emit('select')
}

function onSelectPointerDown(event: PointerEvent): void {
  if (props.active || props.renaming || event.button !== 0) return
  clearPrefetchTimer()
  emit('prefetch')
}

function commitRename(restoreFocus = false): void {
  if (!props.renaming || renameSettled) return
  renameSettled = true
  const trimmed = renameDraft.value.trim()
  if (!trimmed || trimmed === props.title.trim()) {
    emit('rename-cancel')
  } else {
    emit('rename-save', trimmed)
  }
  if (restoreFocus) {
    void nextTick(() => selectBtnRef.value?.focus())
  }
}

function cancelRename(restoreFocus = false): void {
  if (!props.renaming || renameSettled) return
  renameSettled = true
  emit('rename-cancel')
  if (restoreFocus) {
    void nextTick(() => selectBtnRef.value?.focus())
  }
}

function onRenameKeydown(event: KeyboardEvent): void {
  if (composing.value || event.isComposing || event.keyCode === 229) return
  if (event.key === 'Enter') {
    event.preventDefault()
    commitRename(true)
  } else if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    cancelRename(true)
  }
}

function onMouseEnter(): void {
  if (props.renaming || props.menuOpen || !rowRef.value) return
  emit('hover-start', rowRef.value)
  if (!props.active) {
    clearPrefetchTimer()
    prefetchTimer = setTimeout(() => {
      prefetchTimer = null
      if (!props.active && !props.renaming && !props.menuOpen) emit('prefetch')
    }, PREFETCH_HOVER_DWELL_MS)
  }
}

function onMouseLeave(): void {
  clearPrefetchTimer()
  emit('hover-end')
}

function openMenu(): void {
  if (!menuBtnRef.value) return
  emit('open-menu', menuBtnRef.value)
}

function onContextMenu(event: MouseEvent): void {
  if (props.renaming) return
  const anchor = menuBtnRef.value ?? rowRef.value
  if (!anchor) return
  event.preventDefault()
  event.stopPropagation()
  emit('open-context-menu', {
    anchor,
    point: { x: event.clientX, y: event.clientY },
  })
}
function computeDropPlacement(event: DragEvent): 'before' | 'after' {
  const rect = rowRef.value?.getBoundingClientRect()
  if (!rect) return 'before'
  return event.clientY > rect.top + rect.height / 2 ? 'after' : 'before'
}

function onDragLeave(event: DragEvent): void {
  const related = event.relatedTarget
  if (rowRef.value && typeof Node !== 'undefined' && related instanceof Node && rowRef.value.contains(related)) return
  emit('dragleave')
}

function onDragStart(event: DragEvent): void {
  if (!props.draggable || props.renaming || props.busy) {
    event.preventDefault()
    return
  }
  const target = event.target instanceof Element ? event.target : null
  if (target?.closest('.agents-threads-item__actions')) {
    event.preventDefault()
    return
  }
  emit('hover-end')
  clearPrefetchTimer()
  emit('dragstart', event)
}
</script>

<template>
  <div
    ref="rowRef"
    class="k-ai-conversation-rail__item agents-threads-item"
    :class="{
      'is-active': active,
      'is-running': running && !blockedOnQuestion,
      'is-waiting-question': blockedOnQuestion,
      'is-menu-open': menuOpen,
      'is-renaming': renaming,
      'is-unread': unread && !active && !running,
      'is-compact': !showMetaRow,
      'is-dragging': dragging,
      'is-drop-before': dropPlacement === 'before',
      'is-drop-after': dropPlacement === 'after',
    }"
    :draggable="draggable && !renaming && !busy ? 'true' : undefined"
    @mouseenter="onMouseEnter"
    @mouseleave="onMouseLeave"
    @contextmenu="onContextMenu"
    @dragstart="onDragStart"
    @dragover="emit('dragover', $event, computeDropPlacement($event))"
    @dragleave="onDragLeave"
    @drop="emit('drop', $event, computeDropPlacement($event))"
    @dragend="emit('dragend')"
  >
    <div v-if="renaming" class="agents-threads-item__rename-wrap" @click.stop @dblclick.stop>
      <input
        ref="renameInputRef"
        v-model="renameDraft"
        type="text"
        class="agents-threads-item__rename-input"
        aria-label="Rename thread"
        maxlength="253"
        @compositionstart="composing = true"
        @compositionend="composing = false"
        @keydown="onRenameKeydown"
        @blur="commitRename(false)"
      />
    </div>
    <template v-else>
      <button
        ref="selectBtnRef"
        type="button"
        class="k-ai-conversation-rail__item-select agents-threads-item__btn"
        :aria-current="active ? 'page' : undefined"
        @pointerdown="onSelectPointerDown"
        @click="onSelectClick"
      >
        <span class="agents-threads-item__row">
          <span class="agents-threads-item__status-slot" :aria-hidden="!blockedOnQuestion && !running && (!unread || active) ? 'true' : undefined">
            <span
              v-if="blockedOnQuestion"
              class="agents-threads-item__question"
              role="img"
              title="Waiting for your answer"
              aria-label="Waiting for your answer"
              data-testid="thread-item-question-icon"
            >
              <CircleHelp :size="14" :stroke-width="1.85" aria-hidden="true" />
              <span class="agents-threads-item__question-dot" aria-hidden="true" />
            </span>
            <Loader2
              v-else-if="running"
              class="k-ai-conversation-rail__item-spinner agents-threads-item__status"
              :stroke-width="2"
              aria-label="Running"
            />
            <span
              v-else-if="unread && !active"
              class="agents-threads-item__unread"
              role="img"
              aria-label="Unread thread"
            />
          </span>
          <Pin
            v-if="pinned"
            :size="11"
            :stroke-width="2"
            class="agents-threads-item__pin"
            aria-hidden="true"
          />
          <span class="k-ai-conversation-rail__item-title agents-threads-item__title" @dblclick.stop.prevent="startRename">{{ title }}</span>
          <Users
            v-if="entry.session.visibility === 'shared'"
            :size="11"
            :stroke-width="1.9"
            class="agents-threads-item__shared"
            title="Shared with workspace"
            aria-label="Shared with workspace"
            data-testid="thread-item-shared-icon"
          />
          <AIProviderBrandIcon
            v-if="showInlineProviderIcon && providerBrand"
            :brand="providerBrand"
            :size="13"
            class="agents-threads-item__provider agents-threads-item__provider--inline"
          />
          <span v-if="showTimestamp && relativeTime" class="agents-threads-item__time">
            {{ relativeTime }}
          </span>
        </span>
        <span v-if="showMetaRow" class="agents-threads-item__meta">
          <span v-if="subtitleMode === 'agent'" class="agents-threads-item__agent">
            <span class="agents-threads-item__agent-name">{{ entry.agentDisplayName }}</span>
          </span>
          <span v-else-if="subtitleMode === 'project'" class="agents-threads-item__project-sub">
            {{ subtitleLabel || 'No project' }}
          </span>
          <AIProviderBrandIcon
            v-if="showProviderIcon && providerBrand"
            :brand="providerBrand"
            :size="13"
            class="agents-threads-item__provider"
          />
        </span>
        <span
          v-if="searchSnippet"
          class="agents-threads-item__snippet"
          data-testid="thread-item-search-snippet"
        >
          <template v-for="(seg, idx) in snippetSegments" :key="idx">
            <mark v-if="seg.match" class="agents-threads-item__match">{{ seg.text }}</mark>
            <template v-else>{{ seg.text }}</template>
          </template>
        </span>
      </button>

      <div class="agents-threads-item__actions">
        <button
          type="button"
          class="agents-threads-item__action-btn"
          :disabled="busy"
          :title="entry.session.archived ? 'Restore thread' : 'Archive thread'"
          :aria-label="entry.session.archived ? `Restore ${title}` : `Archive ${title}`"
          data-testid="thread-quick-archive"
          @click.stop="emit('quick-archive')"
        >
          <ArchiveRestore v-if="entry.session.archived" :size="13" :stroke-width="1.75" aria-hidden="true" />
          <Archive v-else :size="13" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <button
          ref="menuBtnRef"
          type="button"
          class="agents-threads-item__action-btn agents-threads-item__action-btn--menu"
          :disabled="busy"
          :aria-expanded="menuOpen ? 'true' : 'false'"
          aria-haspopup="menu"
          :title="`Thread options for ${title}`"
          :aria-label="`Thread options for ${title}`"
          data-testid="thread-row-menu-btn"
          @click.stop="openMenu"
        >
          <MoreVertical :size="13" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </div>
    </template>
  </div>
</template>
