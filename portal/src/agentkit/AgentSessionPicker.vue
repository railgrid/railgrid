<script setup lang="ts">
// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import { computed, nextTick, onScopeDispose, ref, useId, watch } from 'vue'
import { Check, ChevronDown, Loader2, MessageSquare, Pencil, Plus, Search, Trash2 } from 'lucide-vue-next'
import AIConversationDeleteDialog from './AIConversationDeleteDialog.vue'
import AIConversationRenameDialog from './AIConversationRenameDialog.vue'
import { ensureAgentUIStyles } from './styles'
import { formatRelativeTime } from './timestamp'
import { sessionDisplayTitle, type AgentThreadController, type Session } from './thread'
import { useAnchoredPopover, usePopupHosting } from '../portalkit/useAnchoredPopover'

const props = withDefaults(defineProps<{
  thread: AgentThreadController
  disabled?: boolean
  allowCreate?: boolean
  allowRename?: boolean
  allowDelete?: boolean
  newLabel?: string
  placeholder?: string
  align?: 'start' | 'end'
}>(), {
  disabled: false,
  allowCreate: true,
  allowRename: true,
  allowDelete: true,
  newLabel: 'New thread',
  placeholder: 'New conversation',
  align: 'start',
})

const emit = defineEmits<{
  select: [id: string]
  create: []
  rename: [id: string, title: string]
  delete: [id: string]
}>()

ensureAgentUIStyles()

const listboxId = useId()
const query = ref('')
const searchInputRef = ref<HTMLInputElement | null>(null)
const popover = useAnchoredPopover({ width: 320, gap: 6, align: props.align })
const { triggerRef, panelRef, panelStyle } = popover
const popupHosting = usePopupHosting(triggerRef)

const renameTarget = ref<{ id: string; title: string } | null>(null)
const renameBusy = ref(false)
const renameError = ref('')
const deleteTarget = ref<{ id: string; title: string } | null>(null)
const deleteBusy = ref(false)
const deleteError = ref('')

const sessions = computed(() => props.thread.sessions.value)
const activeId = computed(() => props.thread.sessionID.value)
const currentLabel = computed(() =>
  props.thread.session.value ? sessionDisplayTitle(props.thread.session.value, props.placeholder) : props.placeholder,
)
const showSearch = computed(() => sessions.value.length > 5)

const filteredSessions = computed(() => {
  const q = query.value.trim().toLowerCase()
  if (!q) return sessions.value
  return sessions.value.filter((item) => sessionDisplayTitle(item).toLowerCase().includes(q))
})

function togglePopover(): void {
  if (props.disabled) return
  popover.toggle()
}

function handleCreate(): void {
  props.thread.newSession()
  emit('create')
  popover.close({ restoreFocus: true })
}

async function handleSelect(id: string): Promise<void> {
  popover.close({ restoreFocus: true })
  await props.thread.selectSession(id)
  emit('select', id)
}

function openRename(item: Session): void {
  popover.close({ restoreFocus: false })
  renameError.value = ''
  renameTarget.value = { id: item.id, title: item.title?.trim() ?? '' }
}

async function submitRename(nextTitle: string): Promise<void> {
  const target = renameTarget.value
  if (!target || renameBusy.value) return
  renameBusy.value = true
  renameError.value = ''
  const updated = await props.thread.renameSession(target.id, nextTitle)
  renameBusy.value = false
  if (!updated) {
    renameError.value = props.thread.error.value || 'Could not rename thread.'
    return
  }
  renameTarget.value = null
  emit('rename', target.id, updated.title ?? nextTitle)
}

function openDelete(item: Session): void {
  popover.close({ restoreFocus: false })
  deleteError.value = ''
  deleteTarget.value = { id: item.id, title: sessionDisplayTitle(item) }
}

async function submitDelete(): Promise<void> {
  const target = deleteTarget.value
  if (!target || deleteBusy.value) return
  deleteBusy.value = true
  deleteError.value = ''
  const ok = await props.thread.deleteSession(target.id)
  deleteBusy.value = false
  if (!ok) {
    deleteError.value = props.thread.error.value || 'Could not delete thread.'
    return
  }
  deleteTarget.value = null
  emit('delete', target.id)
}

let cleanupListeners: (() => void) | null = null

function detachListeners(): void {
  cleanupListeners?.()
  cleanupListeners = null
}

watch(
  popover.open,
  (isOpen) => {
    detachListeners()
    if (!isOpen) {
      query.value = ''
      return
    }
    const onPointerDown = (event: PointerEvent) => {
      const target = event.target as Node | null
      if (!target) return
      if (triggerRef.value?.contains(target) || panelRef.value?.contains(target)) return
      popover.close({ restoreFocus: false })
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault()
        popover.close({ restoreFocus: true })
      }
    }
    document.addEventListener('pointerdown', onPointerDown, true)
    document.addEventListener('keydown', onKeyDown, true)
    cleanupListeners = () => {
      document.removeEventListener('pointerdown', onPointerDown, true)
      document.removeEventListener('keydown', onKeyDown, true)
    }
    if (showSearch.value) {
      void nextTick(() => searchInputRef.value?.focus())
    }
  },
  { flush: 'post' },
)

onScopeDispose(() => {
  detachListeners()
})
</script>

<template>
  <div class="k-ai-session-picker">
    <button
      ref="triggerRef"
      type="button"
      class="k-ai-picker-trigger"
      :disabled="disabled"
      aria-haspopup="listbox"
      :aria-expanded="popover.open.value"
      :aria-controls="popover.open.value ? listboxId : undefined"
      aria-label="Conversation threads"
      @click="togglePopover"
    >
      <Loader2 v-if="thread.sessionsLoading.value && sessions.length === 0" :size="14" class="k-ai-picker-trigger__icon k-ai-picker-trigger__icon--spin" aria-hidden="true" />
      <MessageSquare v-else :size="14" class="k-ai-picker-trigger__icon" aria-hidden="true" />
      <span class="k-ai-picker-trigger__label">{{ currentLabel }}</span>
      <ChevronDown :size="14" class="k-ai-picker-trigger__caret" aria-hidden="true" />
    </button>

    <Teleport :to="popupHosting.host.value">
      <div
        v-if="popover.open.value"
        :id="listboxId"
        ref="panelRef"
        class="k-ai-picker-popover"
        :style="panelStyle"
        role="listbox"
        aria-label="Conversation threads"
      >
        <div v-if="allowCreate" class="k-ai-picker-popover__top">
          <button type="button" class="k-ai-session-picker__create" @click="handleCreate">
            <Plus :size="14" aria-hidden="true" />
            <span>{{ newLabel }}</span>
          </button>
        </div>

        <div v-if="showSearch" class="k-ai-picker-popover__search">
          <Search :size="13" class="k-ai-picker-popover__search-icon" aria-hidden="true" />
          <input
            ref="searchInputRef"
            v-model="query"
            type="search"
            class="k-ai-picker-popover__search-input"
            placeholder="Filter threads..."
            aria-label="Filter threads"
          />
        </div>

        <div class="k-ai-picker-popover__list">
          <div v-if="thread.sessionsLoading.value && sessions.length === 0" class="k-ai-picker-popover__empty">
            Loading threads…
          </div>
          <div v-else-if="filteredSessions.length === 0" class="k-ai-picker-popover__empty">
            {{ sessions.length === 0 ? 'No threads yet.' : 'No matching threads.' }}
          </div>
          <div
            v-for="item in filteredSessions"
            :key="item.id"
            class="k-ai-session-picker__row"
            :class="{ 'is-selected': item.id === activeId }"
          >
            <button
              type="button"
              role="option"
              class="k-ai-session-picker__select"
              :aria-selected="item.id === activeId"
              @click="handleSelect(item.id)"
            >
              <span class="k-ai-session-picker__title">{{ sessionDisplayTitle(item) }}</span>
              <span v-if="item.updatedAt || item.createdAt" class="k-ai-session-picker__time">
                {{ formatRelativeTime(item.updatedAt || item.createdAt) }}
              </span>
              <Check v-if="item.id === activeId" :size="14" class="k-ai-picker-popover__check" aria-hidden="true" />
            </button>
            <div v-if="allowRename || allowDelete" class="k-ai-session-picker__actions">
              <button
                v-if="allowRename"
                type="button"
                class="k-ai-session-picker__action"
                aria-label="Rename thread"
                title="Rename thread"
                @click.stop="openRename(item)"
              >
                <Pencil :size="12" aria-hidden="true" />
              </button>
              <button
                v-if="allowDelete"
                type="button"
                class="k-ai-session-picker__action k-ai-session-picker__action--danger"
                aria-label="Delete thread"
                title="Delete thread"
                @click.stop="openDelete(item)"
              >
                <Trash2 :size="12" aria-hidden="true" />
              </button>
            </div>
          </div>
        </div>
      </div>
    </Teleport>

    <AIConversationRenameDialog
      v-if="renameTarget"
      :title="renameTarget.title"
      :busy="renameBusy"
      :error="renameError"
      @save="submitRename"
      @close="renameTarget = null"
    />

    <AIConversationDeleteDialog
      v-if="deleteTarget"
      :item-title="deleteTarget.title"
      :busy="deleteBusy"
      :error="deleteError"
      @confirm="submitDelete"
      @close="deleteTarget = null"
    />
  </div>
</template>
