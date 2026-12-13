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
  overlayTarget?: string
}>(), {
  disabled: false,
  allowCreate: true,
  allowRename: true,
  allowDelete: true,
  newLabel: 'New thread',
  placeholder: 'New conversation',
  align: 'start',
  overlayTarget: 'body',
})

const emit = defineEmits<{
  select: [id: string]
  create: []
  rename: [id: string, title: string]
  delete: [id: string]
}>()

ensureAgentUIStyles()

const dialogId = useId()
const query = ref('')
const searchInputRef = ref<HTMLInputElement | null>(null)
const popover = useAnchoredPopover({ width: 320, gap: 6, align: () => props.align })
const { triggerRef, panelRef, panelStyle } = popover
const popupHosting = usePopupHosting(triggerRef)

let openSerial = 0
let dialogEpoch = 0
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

function focusInitialElement(): void {
  if (showSearch.value && searchInputRef.value) {
    searchInputRef.value.focus()
    return
  }
  const panel = panelRef.value
  if (!panel) return
  const current = panel.querySelector<HTMLElement>('button[aria-current="true"]')
  const first = panel.querySelector<HTMLElement>('.k-ai-session-picker__create, .k-ai-session-picker__select')
  ;(current ?? first ?? panel).focus()
}

async function openPopover(): Promise<void> {
  if (props.disabled) return
  const serial = ++openSerial
  popupHosting.reset()
  popover.open.value = true
  await nextTick()
  if (serial !== openSerial || !popover.open.value) return
  if (!popupHosting.promote(panelRef.value)) {
    await nextTick()
  }
  if (serial !== openSerial || !popover.open.value) return
  popover.updatePosition()
  focusInitialElement()
}

function togglePopover(): void {
  if (props.disabled) return
  if (popover.open.value) {
    popover.close({ restoreFocus: true })
    return
  }
  void openPopover()
}

function handleCreate(): void {
  if (props.disabled) return
  props.thread.newSession()
  emit('create')
  popover.close({ restoreFocus: true })
}

async function handleSelect(id: string): Promise<void> {
  if (props.disabled) return
  popover.close({ restoreFocus: true })
  if (id === props.thread.sessionID.value && !props.thread.error.value) {
    return
  }
  await props.thread.selectSession(id)
  if (props.thread.sessionID.value === id && !props.thread.error.value) {
    emit('select', id)
  }
}

function openRename(item: Session): void {
  if (props.disabled || renameBusy.value || deleteBusy.value) return
  popover.close({ restoreFocus: false })
  triggerRef.value?.focus()
  deleteTarget.value = null
  deleteError.value = ''
  renameError.value = ''
  renameTarget.value = { id: item.id, title: item.title?.trim() ?? '' }
}

function closeRename(): void {
  if (renameBusy.value) return
  renameTarget.value = null
  renameError.value = ''
}

async function submitRename(nextTitle: string): Promise<void> {
  const target = renameTarget.value
  if (!target || renameBusy.value || deleteBusy.value) return
  const epochAtStart = dialogEpoch
  renameBusy.value = true
  renameError.value = ''
  try {
    const updated = await props.thread.renameSession(target.id, nextTitle)
    if (epochAtStart !== dialogEpoch || renameTarget.value !== target) return
    if (!updated) {
      renameError.value = 'Could not rename thread.'
      return
    }
    renameTarget.value = null
    emit('rename', target.id, updated.title ?? nextTitle)
  } catch (err) {
    if (epochAtStart !== dialogEpoch || renameTarget.value !== target) return
    renameError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (epochAtStart === dialogEpoch) {
      renameBusy.value = false
    }
  }
}

function openDelete(item: Session): void {
  if (props.disabled || renameBusy.value || deleteBusy.value) return
  popover.close({ restoreFocus: false })
  triggerRef.value?.focus()
  renameTarget.value = null
  renameError.value = ''
  deleteError.value = ''
  deleteTarget.value = { id: item.id, title: sessionDisplayTitle(item) }
}

function closeDelete(): void {
  if (deleteBusy.value) return
  deleteTarget.value = null
  deleteError.value = ''
}

async function submitDelete(): Promise<void> {
  const target = deleteTarget.value
  if (!target || deleteBusy.value || renameBusy.value) return
  const epochAtStart = dialogEpoch
  deleteBusy.value = true
  deleteError.value = ''
  try {
    const ok = await props.thread.deleteSession(target.id)
    if (epochAtStart !== dialogEpoch || deleteTarget.value !== target) return
    if (!ok) {
      deleteError.value = 'Could not delete thread.'
      return
    }
    deleteTarget.value = null
    emit('delete', target.id)
  } catch (err) {
    if (epochAtStart !== dialogEpoch || deleteTarget.value !== target) return
    deleteError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (epochAtStart === dialogEpoch) {
      deleteBusy.value = false
    }
  }
}

function onPanelKeydown(event: KeyboardEvent): void {
  if (event.isComposing || event.keyCode === 229) return
  const panel = panelRef.value
  if (!panel) return
  const rootNode = panel.getRootNode()
  const active = rootNode instanceof ShadowRoot ? rootNode.activeElement : document.activeElement

  if (event.key === 'Tab') {
    const focusables = Array.from(
      panel.querySelectorAll<HTMLElement>('input:not(:disabled), button:not(:disabled), [tabindex]:not([tabindex="-1"])'),
    )
    if (
      !focusables.length
      || active === panel
      || active === (event.shiftKey ? focusables[0] : focusables[focusables.length - 1])
    ) {
      popover.close({ restoreFocus: false })
      triggerRef.value?.focus()
      if (event.shiftKey) {
        event.preventDefault()
      }
    }
    return
  }

  const createBtn = panel.querySelector<HTMLElement>('.k-ai-session-picker__create:not(:disabled)')
  const selectItems = Array.from(panel.querySelectorAll<HTMLElement>('.k-ai-session-picker__select:not(:disabled)'))
  const items = createBtn ? [createBtn, ...selectItems] : selectItems
  if (!items.length) return
  const inSearch = active === searchInputRef.value
  const activeRowSelect = active instanceof Element
    ? active.closest('.k-ai-session-picker__row')?.querySelector<HTMLElement>('.k-ai-session-picker__select:not(:disabled)')
    : null
  const currentIdx = items.indexOf((activeRowSelect ?? active) as HTMLElement)

  if (event.key === 'ArrowDown') {
    event.preventDefault()
    if (inSearch) {
      ;(selectItems[0] ?? createBtn)?.focus()
      return
    }
    const nextIdx = currentIdx < 0 ? 0 : (currentIdx + 1) % items.length
    items[nextIdx]?.focus()
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    if (inSearch) {
      ;(createBtn ?? selectItems[selectItems.length - 1])?.focus()
      return
    }
    const nextIdx = currentIdx <= 0 ? items.length - 1 : currentIdx - 1
    items[nextIdx]?.focus()
  } else if (!inSearch && event.key === 'Home') {
    event.preventDefault()
    items[0]?.focus()
  } else if (!inSearch && event.key === 'End') {
    event.preventDefault()
    items[items.length - 1]?.focus()
  }
}

let cleanupListeners: (() => void) | null = null

function detachListeners(): void {
  cleanupListeners?.()
  cleanupListeners = null
}

watch(
  () => props.disabled,
  (disabled) => {
    if (disabled && popover.open.value) {
      popover.close({ restoreFocus: false })
    }
  },
)

watch(
  [() => props.thread.agentName.value, () => props.thread.ctx.value?.cluster],
  () => {
    dialogEpoch++
    renameTarget.value = null
    renameBusy.value = false
    renameError.value = ''
    deleteTarget.value = null
    deleteBusy.value = false
    deleteError.value = ''
    if (popover.open.value) {
      popover.close({ restoreFocus: false })
    }
  },
)

watch(
  popover.open,
  (isOpen) => {
    detachListeners()
    if (!isOpen) {
      openSerial++
      query.value = ''
      return
    }
    const onPointerDown = (event: PointerEvent) => {
      const path = typeof event.composedPath === 'function' ? event.composedPath() : []
      if (path.some((node) => node === triggerRef.value || node === panelRef.value)) return
      const target = event.target as Node | null
      if (target && (triggerRef.value?.contains(target) || panelRef.value?.contains(target))) return
      popover.close({ restoreFocus: false })
    }
    const onFocusIn = (event: FocusEvent) => {
      const path = typeof event.composedPath === 'function' ? event.composedPath() : []
      if (path.some((node) => node === triggerRef.value || node === panelRef.value)) return
      const target = event.target as Node | null
      if (!target) return
      if (triggerRef.value?.contains(target) || panelRef.value?.contains(target)) return
      popover.close({ restoreFocus: false })
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.isComposing || event.keyCode === 229) return
      if (event.key === 'Escape') {
        event.preventDefault()
        event.stopPropagation()
        popover.close({ restoreFocus: true })
      }
    }
    document.addEventListener('pointerdown', onPointerDown, true)
    document.addEventListener('focusin', onFocusIn, true)
    document.addEventListener('keydown', onKeyDown, true)
    cleanupListeners = () => {
      document.removeEventListener('pointerdown', onPointerDown, true)
      document.removeEventListener('focusin', onFocusIn, true)
      document.removeEventListener('keydown', onKeyDown, true)
    }
  },
  { flush: 'post' },
)

onScopeDispose(() => {
  openSerial++
  dialogEpoch++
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
      aria-haspopup="dialog"
      :aria-expanded="popover.open.value"
      :aria-controls="popover.open.value ? dialogId : undefined"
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
        :id="dialogId"
        ref="panelRef"
        class="k-ai-picker-popover k-ai-picker-popover--session"
        :popover="popupHosting.modalPopover.value ? 'manual' : undefined"
        :style="[popupHosting.modalPopover.value ? { inset: 'auto', margin: '0' } : {}, panelStyle]"
        role="dialog"
        tabindex="-1"
        aria-label="Conversation threads"
        @keydown="onPanelKeydown"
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
          <ul v-else class="k-ai-session-picker__list" aria-label="Conversation threads">
            <li
              v-for="item in filteredSessions"
              :key="item.id"
              class="k-ai-session-picker__row"
              :class="{ 'is-selected': item.id === activeId }"
            >
              <button
                type="button"
                class="k-ai-session-picker__select"
                :aria-current="item.id === activeId ? 'true' : undefined"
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
                  :aria-label="`Rename ${sessionDisplayTitle(item)}`"
                  title="Rename thread"
                  @click.stop="openRename(item)"
                >
                  <Pencil :size="12" aria-hidden="true" />
                </button>
                <button
                  v-if="allowDelete"
                  type="button"
                  class="k-ai-session-picker__action k-ai-session-picker__action--danger"
                  :aria-label="`Delete ${sessionDisplayTitle(item)}`"
                  title="Delete thread"
                  @click.stop="openDelete(item)"
                >
                  <Trash2 :size="12" aria-hidden="true" />
                </button>
              </div>
            </li>
          </ul>
        </div>
      </div>
    </Teleport>

    <AIConversationRenameDialog
      v-if="renameTarget"
      :key="renameTarget.id"
      :title="renameTarget.title"
      :busy="renameBusy"
      :error="renameError"
      :overlay-target="overlayTarget"
      @save="submitRename"
      @close="closeRename"
    />

    <AIConversationDeleteDialog
      v-if="deleteTarget"
      :key="deleteTarget.id"
      :item-title="deleteTarget.title"
      :busy="deleteBusy"
      :error="deleteError"
      :overlay-target="overlayTarget"
      @confirm="submitDelete"
      @close="closeDelete"
    />
  </div>
</template>
