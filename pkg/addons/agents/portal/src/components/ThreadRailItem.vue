<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { Archive, ArchiveRestore, Loader2, MoreVertical, Pin } from 'lucide-vue-next'
import ProviderBrandIcon from './ProviderBrandIcon.vue'
import type { ProviderBrand } from '../providerBrand'
import type { AggregateThread } from '../threadFolders'
import type { ThreadSubtitleMode } from '../threadSidebarPrefs'

const props = withDefaults(defineProps<{
  entry: AggregateThread
  active: boolean
  running: boolean
  pinned: boolean
  unread: boolean
  menuOpen: boolean
  renaming: boolean
  busy: boolean
  agentToneClass: string
  providerBrand: ProviderBrand | null
  relativeTime: string
  title: string
  subtitleMode?: ThreadSubtitleMode
  subtitleLabel?: string
  showProviderIcon?: boolean
  showTimestamp?: boolean
}>(), {
  subtitleMode: 'agent',
  subtitleLabel: '',
  showProviderIcon: true,
  showTimestamp: true,
})

const showMetaRow = computed(() =>
  props.subtitleMode !== 'none' || (props.showProviderIcon && Boolean(props.providerBrand)),
)

const emit = defineEmits<{
  select: []
  'quick-archive': []
  'open-menu': [anchor: HTMLElement]
  'open-context-menu': [payload: { anchor: HTMLElement; point: { x: number; y: number } }]
  'hover-start': [rowEl: HTMLElement]
  'hover-end': []
  'rename-start': []
  'rename-save': [title: string]
  'rename-cancel': []
}>()

const rowRef = ref<HTMLElement | null>(null)
const selectBtnRef = ref<HTMLButtonElement | null>(null)
const menuBtnRef = ref<HTMLElement | null>(null)
const renameInputRef = ref<HTMLInputElement | null>(null)
const renameDraft = ref('')
const composing = ref(false)
let renameSettled = false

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
  emit('select')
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
</script>

<template>
  <div
    ref="rowRef"
    class="k-ai-conversation-rail__item agents-threads-item"
    :class="{
      'is-active': active,
      'is-running': running,
      'is-menu-open': menuOpen,
      'is-renaming': renaming,
      'is-unread': unread && !active,
    }"
    @mouseenter="onMouseEnter"
    @mouseleave="emit('hover-end')"
    @contextmenu="onContextMenu"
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
        @click="onSelectClick"
      >
        <span class="agents-threads-item__row">
          <span
            v-if="unread && !active && !running"
            class="agents-threads-item__unread"
            aria-label="Unread thread"
          />
          <Pin
            v-if="pinned"
            :size="11"
            :stroke-width="2"
            class="agents-threads-item__pin"
            aria-hidden="true"
          />
          <span class="k-ai-conversation-rail__item-title agents-threads-item__title" @dblclick.stop.prevent="startRename">{{ title }}</span>
          <Loader2
            v-if="running"
            class="k-ai-conversation-rail__item-spinner agents-threads-item__status"
            :stroke-width="1.75"
            aria-label="Running"
          />
          <span v-else-if="showTimestamp && relativeTime" class="agents-threads-item__time">
            {{ relativeTime }}
          </span>
        </span>
        <span v-if="showMetaRow" class="agents-threads-item__meta">
          <span v-if="subtitleMode === 'agent'" class="agents-threads-item__agent">
            <span class="agents-threads-item__dot" :class="agentToneClass" aria-hidden="true" />
            <span class="agents-threads-item__agent-name">{{ entry.agentDisplayName }}</span>
          </span>
          <span v-else-if="subtitleMode === 'project'" class="agents-threads-item__project-sub">
            {{ subtitleLabel || 'No project' }}
          </span>
          <ProviderBrandIcon
            v-if="showProviderIcon && providerBrand"
            :brand="providerBrand"
            :size="13"
            class="agents-threads-item__provider"
          />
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
