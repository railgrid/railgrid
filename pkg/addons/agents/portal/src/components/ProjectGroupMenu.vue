<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  AppWindow,
  Archive,
  Copy,
  Pin,
  PinOff,
  Settings,
  Trash2,
} from 'lucide-vue-next'
import type { ThreadFolderGroup } from '../threadFolders'

const props = defineProps<{
  open: boolean
  anchorEl: HTMLElement | null
  anchorPoint?: { x: number; y: number } | null
  group: ThreadFolderGroup | null
  displayName: string
  pinned: boolean
  busy: boolean
  canOpenWorkbench?: boolean
  canOpenSettings?: boolean
  canDelete?: boolean
  archivableThreadCount?: number
  deletableThreadCount?: number
}>()

const emit = defineEmits<{
  close: []
  'toggle-pin': []
  'copy-name': []
  'open-workbench': []
  'open-settings': []
  'delete-project': []
  'archive-threads': []
  'delete-threads': []
}>()

const panelRef = ref<HTMLElement | null>(null)
const panelStyle = ref<Record<string, string>>({})

function applyPosition(estimatedHeight: number): void {
  if (!props.open || typeof window === 'undefined') return
  const MENU_WIDTH = 204
  const MARGIN = 10
  const GAP = 6
  let left: number
  let top: number
  if (props.anchorPoint) {
    left = props.anchorPoint.x + 2
    if (left + MENU_WIDTH + MARGIN > window.innerWidth) {
      left = props.anchorPoint.x - MENU_WIDTH - 2
    }
    left = Math.max(MARGIN, Math.min(left, window.innerWidth - MENU_WIDTH - MARGIN))
    top = props.anchorPoint.y + 2
  } else {
    if (!props.anchorEl) return
    const anchorRect = props.anchorEl.getBoundingClientRect()
    const spaceRight = window.innerWidth - anchorRect.right - GAP - MARGIN
    left = anchorRect.right + GAP
    if (spaceRight < MENU_WIDTH) {
      left = Math.max(MARGIN, Math.min(anchorRect.left, window.innerWidth - MENU_WIDTH - MARGIN))
    }
    top = anchorRect.top
    if (spaceRight < MENU_WIDTH) top = anchorRect.bottom + 4
  }
  const maxTop = Math.max(MARGIN, window.innerHeight - estimatedHeight - MARGIN)
  top = Math.max(MARGIN, Math.min(top, maxTop))
  panelStyle.value = {
    top: `${Math.round(top)}px`,
    left: `${Math.round(left)}px`,
    width: `${MENU_WIDTH}px`,
  }
}

function menuItems(): HTMLButtonElement[] {
  if (!panelRef.value) return []
  return Array.from(panelRef.value.querySelectorAll<HTMLButtonElement>('[role="menuitem"]:not(:disabled)'))
}

watch(
  () => [props.open, props.anchorEl, props.anchorPoint?.x, props.anchorPoint?.y, props.group?.key] as const,
  async ([open]) => {
    if (!open) return
    applyPosition(200)
    await nextTick()
    if (!props.open) return
    const measuredHeight = panelRef.value?.getBoundingClientRect().height || 200
    applyPosition(measuredHeight)
    if (!props.anchorPoint) {
      menuItems()[0]?.focus?.()
    }
  },
  { flush: 'post', immediate: true },
)

function close(): void {
  emit('close')
}

function handleAction(action: () => void): void {
  action()
  close()
}

function onPointerDown(event: PointerEvent): void {
  if (!props.open) return
  const target = event.target as Node | null
  if (!target) return
  if (!props.anchorPoint && props.anchorEl?.contains(target)) return
  if (panelRef.value?.contains(target)) return
  close()
}

function onKeydown(event: KeyboardEvent): void {
  if (!props.open) return
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    const shouldRestoreFocus = !props.anchorPoint
    const anchor = props.anchorEl
    close()
    if (shouldRestoreFocus) anchor?.focus?.()
    return
  }
  if (event.key === 'Tab') {
    close()
    return
  }
  if (event.key === 'ArrowDown' || event.key === 'ArrowUp' || event.key === 'Home' || event.key === 'End') {
    const items = menuItems()
    if (!items.length) return
    event.preventDefault()
    event.stopPropagation()
    const active = typeof document !== 'undefined' ? document.activeElement : null
    const currentIndex = items.findIndex(el => el === active)
    let nextIndex = 0
    if (event.key === 'Home') {
      nextIndex = 0
    } else if (event.key === 'End') {
      nextIndex = items.length - 1
    } else if (event.key === 'ArrowDown') {
      nextIndex = currentIndex < 0 ? 0 : (currentIndex + 1) % items.length
    } else {
      nextIndex = currentIndex < 0 ? items.length - 1 : (currentIndex - 1 + items.length) % items.length
    }
    items[nextIndex]?.focus?.()
  }
}

onMounted(() => {
  document.addEventListener('pointerdown', onPointerDown, true)
  document.addEventListener('keydown', onKeydown, true)
  if (typeof window !== 'undefined') {
    window.addEventListener('resize', close)
    window.addEventListener('blur', close)
  }
})

onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', onPointerDown, true)
  document.removeEventListener('keydown', onKeydown, true)
  if (typeof window !== 'undefined') {
    window.removeEventListener('resize', close)
    window.removeEventListener('blur', close)
  }
})
</script>

<template>
  <Teleport to="body">
    <div
      v-if="open && group"
      ref="panelRef"
      class="agents-thread-menu"
      :style="panelStyle"
      role="menu"
      :aria-label="`Project options for ${displayName}`"
      data-testid="project-group-menu"
    >
      <template v-if="group.removed">
        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitem"
          data-testid="project-menu-copy-name"
          @click="handleAction(() => emit('copy-name'))"
        >
          <Copy :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Copy Project Name</span>
        </button>

        <div
          v-if="(archivableThreadCount ?? 0) > 0 || (deletableThreadCount ?? 0) > 0"
          class="agents-thread-menu__divider"
        />

        <button
          v-if="(archivableThreadCount ?? 0) > 0"
          type="button"
          class="agents-thread-menu__item"
          role="menuitem"
          :disabled="busy"
          data-testid="project-menu-archive-threads"
          @click="handleAction(() => emit('archive-threads'))"
        >
          <Archive :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">{{
            archivableThreadCount === 1 ? 'Archive thread' : `Archive ${archivableThreadCount} threads`
          }}</span>
        </button>
        <button
          v-if="(deletableThreadCount ?? 0) > 0"
          type="button"
          class="agents-thread-menu__item is-danger"
          role="menuitem"
          :disabled="busy"
          data-testid="project-menu-delete-threads"
          @click="handleAction(() => emit('delete-threads'))"
        >
          <Trash2 :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">{{
            deletableThreadCount === 1 ? 'Delete thread' : `Delete ${deletableThreadCount} threads`
          }}</span>
        </button>
      </template>

      <template v-else>
        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitem"
          data-testid="project-menu-pin"
          @click="handleAction(() => emit('toggle-pin'))"
        >
          <PinOff v-if="pinned" :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <Pin v-else :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">{{ pinned ? 'Unpin Project' : 'Pin Project' }}</span>
        </button>
        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitem"
          data-testid="project-menu-copy-name"
          @click="handleAction(() => emit('copy-name'))"
        >
          <Copy :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Copy Project Name</span>
        </button>
        <button
          v-if="canOpenWorkbench"
          type="button"
          class="agents-thread-menu__item"
          role="menuitem"
          data-testid="project-menu-workbench"
          @click="handleAction(() => emit('open-workbench'))"
        >
          <AppWindow :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Open Workbench</span>
        </button>
        <button
          v-if="canOpenSettings"
          type="button"
          class="agents-thread-menu__item"
          role="menuitem"
          :disabled="busy"
          data-testid="project-menu-settings"
          @click="handleAction(() => emit('open-settings'))"
        >
          <Settings :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Project Settings</span>
        </button>

        <div v-if="canDelete" class="agents-thread-menu__divider" />

        <button
          v-if="canDelete"
          type="button"
          class="agents-thread-menu__item is-danger"
          role="menuitem"
          :disabled="busy"
          data-testid="project-menu-delete"
          @click="handleAction(() => emit('delete-project'))"
        >
          <Trash2 :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Delete Project</span>
        </button>
      </template>
    </div>
  </Teleport>
</template>
