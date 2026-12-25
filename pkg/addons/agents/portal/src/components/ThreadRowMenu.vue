<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  AppWindow,
  Archive,
  ArchiveRestore,
  ArrowLeft,
  Check,
  ChevronRight,
  Copy,
  FileText,
  Folder,
  FolderInput,
  Hash,
  Link2,
  MessageSquareDot,
  Pencil,
  Pin,
  PinOff,
  Share2,
  Trash2,
  X,
} from 'lucide-vue-next'
import { trapTabInContainer } from '@portal/portalkit/focusTrap'
import type { ProjectSummary } from '../projectsApi'
import type { MoveThreadTarget } from '../threadActions'
import type { AggregateThread } from '../threadFolders'

const props = defineProps<{
  open: boolean
  anchorEl: HTMLElement | null
  anchorPoint?: { x: number; y: number } | null
  entry: AggregateThread | null
  pinned: boolean
  unread: boolean
  busy: boolean
  projects: readonly ProjectSummary[]
  folders: readonly string[]
  currentProject: string | null
  currentFolder: string | null
  canShare?: boolean
}>()

const emit = defineEmits<{
  close: []
  rename: []
  'toggle-pin': []
  'toggle-unread': []
  move: [target: MoveThreadTarget]
  share: []
  'copy-link': []
  'copy-id': []
  'copy-transcript': []
  'toggle-archive': []
  delete: []
}>()

type SubmenuKind = 'move' | 'copy' | ''

const panelRef = ref<HTMLElement | null>(null)
const submenuRef = ref<HTMLElement | null>(null)
const moveBtnRef = ref<HTMLElement | null>(null)
const copyBtnRef = ref<HTMLElement | null>(null)

const panelStyle = ref<Record<string, string>>({})
const submenuStyle = ref<Record<string, string>>({})
const activeSubmenu = ref<SubmenuKind>('')
const inlineSubmenu = ref<SubmenuKind>('')
const submenuVisible = ref(false)
const desktopViewport = ref(typeof window !== 'undefined' ? window.innerWidth >= 768 : true)
let closeTimer: ReturnType<typeof setTimeout> | undefined
let viewportQuery: MediaQueryList | null = null

const isArchived = computed(() => Boolean(props.entry?.session.archived))
const isUnfiled = computed(() => !props.currentProject && !props.currentFolder)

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
  if (!props.open || typeof window === 'undefined') return
  const MENU_WIDTH = 204
  const MARGIN = 10
  const GAP = 6
  const ESTIMATED_HEIGHT = 276
  let left: number
  let top: number
  if (props.anchorPoint) {
    left = props.anchorPoint.x + 2
    if (left + MENU_WIDTH + MARGIN > window.innerWidth) {
      left = Math.max(MARGIN, props.anchorPoint.x - MENU_WIDTH - 2)
    }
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
  const maxTop = Math.max(MARGIN, window.innerHeight - ESTIMATED_HEIGHT - MARGIN)
  top = Math.max(MARGIN, Math.min(top, maxTop))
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
  const SUB_WIDTH = kind === 'move' ? 212 : 184
  const GAP = 4
  const MARGIN = 10
  const ESTIMATED_HEIGHT = kind === 'move'
    ? Math.min(320, Math.max(120, (props.projects.length + props.folders.length + 3) * 28 + 16))
    : 108
  const rightSpace = window.innerWidth - panelRect.right - GAP - MARGIN
  const leftSpace = panelRect.left - GAP - MARGIN
  let left: number | null = null
  if (rightSpace >= SUB_WIDTH) left = panelRect.right + GAP
  else if (leftSpace >= SUB_WIDTH) left = panelRect.left - GAP - SUB_WIDTH
  if (left === null) {
    submenuVisible.value = false
    return
  }
  const rowEl = kind === 'move' ? moveBtnRef.value : copyBtnRef.value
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

watch(
  () => [props.open, props.anchorEl, props.anchorPoint?.x, props.anchorPoint?.y, props.entry?.session.id] as const,
  async ([open]) => {
  if (!open) {
    cancelSubmenuClose()
    activeSubmenu.value = ''
    inlineSubmenu.value = ''
    submenuVisible.value = false
    return
  }
  activeSubmenu.value = ''
  inlineSubmenu.value = ''
  await nextTick()
  updatePanelPosition()
}, { flush: 'post' })

watch([() => props.open, activeSubmenu, inlineSubmenu, desktopViewport], async () => {
  await nextTick()
  updateSubmenuPosition()
}, { flush: 'post' })

function close(): void {
  emit('close')
}

function handleAction(action: () => void): void {
  action()
  close()
}

function handleSubmenuClick(kind: 'move' | 'copy'): void {
  if (desktopViewport.value) hoverSubmenu(kind)
  else {
    inlineSubmenu.value = kind
    activeSubmenu.value = ''
  }
}

function onPointerDown(event: PointerEvent): void {
  if (!props.open) return
  const target = event.target as Node | null
  if (!target) return
  if (props.anchorEl?.contains(target)) return
  if (panelRef.value?.contains(target)) return
  if (submenuRef.value?.contains(target)) return
  close()
}

function onKeydown(event: KeyboardEvent): void {
  if (!props.open) return
  if (event.key === 'Tab' && !desktopViewport.value) {
    trapTabInContainer(event, panelRef.value)
    return
  }
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    if (inlineSubmenu.value) inlineSubmenu.value = ''
    else if (activeSubmenu.value) activeSubmenu.value = ''
    else close()
  }
}

function onViewportChange(event: MediaQueryListEvent | MediaQueryList): void {
  desktopViewport.value = event.matches
}

onMounted(() => {
  if (typeof window.matchMedia === 'function') {
    viewportQuery = window.matchMedia('(min-width: 768px)')
    onViewportChange(viewportQuery)
    viewportQuery.addEventListener?.('change', onViewportChange)
  }
  document.addEventListener('pointerdown', onPointerDown, true)
  document.addEventListener('keydown', onKeydown, true)
})

onBeforeUnmount(() => {
  cancelSubmenuClose()
  viewportQuery?.removeEventListener?.('change', onViewportChange)
  document.removeEventListener('pointerdown', onPointerDown, true)
  document.removeEventListener('keydown', onKeydown, true)
})
</script>

<template>
  <Teleport to="body">
    <div
      v-if="open && entry && !desktopViewport"
      class="k-ai-mobile-sheet-backdrop"
      aria-hidden="true"
      @click="close"
    />
    <div
      v-if="open && entry"
      ref="panelRef"
      class="agents-thread-menu"
      :class="{ 'k-ai-mobile-sheet': !desktopViewport }"
      :style="desktopViewport ? panelStyle : undefined"
      :role="!desktopViewport ? 'dialog' : 'menu'"
      :aria-modal="!desktopViewport ? 'true' : undefined"
      aria-label="Thread options"
      data-testid="thread-row-menu"
      @mouseenter="cancelSubmenuClose"
      @mouseleave="scheduleSubmenuClose"
    >
      <div v-if="!desktopViewport && !inlineSubmenu" class="k-ai-mobile-sheet__head">
        <span class="k-ai-mobile-sheet__title">Thread options</span>
        <button type="button" class="k-ai-mobile-sheet__btn" aria-label="Close" @click="close">
          <X :size="18" :stroke-width="1.9" aria-hidden="true" />
        </button>
      </div>
      <template v-if="inlineSubmenu === 'move'">
        <header class="agents-thread-menu__subhead">
          <button type="button" class="agents-thread-menu__back" aria-label="Back to thread actions" @click="inlineSubmenu = ''">
            <ArrowLeft :size="12" :stroke-width="1.8" aria-hidden="true" />
          </button>
          <span class="agents-thread-menu__subhead-title">Move to…</span>
        </header>
        <div v-if="projects.length" class="agents-thread-menu__section-title">Projects</div>
        <button
          v-for="proj in projects"
          :key="`p:${proj.name}`"
          type="button"
          class="agents-thread-menu__item"
          role="menuitemradio"
          :aria-checked="currentProject === proj.name ? 'true' : 'false'"
          @click="handleAction(() => emit('move', { kind: 'project', name: proj.name }))"
        >
          <AppWindow :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">{{ proj.displayName || proj.name }}</span>
          <Check v-if="currentProject === proj.name" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
        <div v-if="folders.length" class="agents-thread-menu__section-title">Folders</div>
        <button
          v-for="folder in folders"
          :key="`f:${folder}`"
          type="button"
          class="agents-thread-menu__item"
          role="menuitemradio"
          :aria-checked="!currentProject && currentFolder === folder ? 'true' : 'false'"
          @click="handleAction(() => emit('move', { kind: 'folder', name: folder }))"
        >
          <Folder :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">{{ folder }}</span>
          <Check v-if="!currentProject && currentFolder === folder" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
        <div class="agents-thread-menu__divider" />
        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitemradio"
          :aria-checked="isUnfiled ? 'true' : 'false'"
          @click="handleAction(() => emit('move', { kind: 'none' }))"
        >
          <span class="agents-thread-menu__label">No project / folder</span>
          <Check v-if="isUnfiled" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
      </template>

      <template v-else-if="inlineSubmenu === 'copy'">
        <header class="agents-thread-menu__subhead">
          <button type="button" class="agents-thread-menu__back" aria-label="Back to thread actions" @click="inlineSubmenu = ''">
            <ArrowLeft :size="12" :stroke-width="1.8" aria-hidden="true" />
          </button>
          <span class="agents-thread-menu__subhead-title">Copy</span>
        </header>
        <button type="button" class="agents-thread-menu__item" role="menuitem" @click="handleAction(() => emit('copy-link'))">
          <Link2 :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Copy link</span>
        </button>
        <button type="button" class="agents-thread-menu__item" role="menuitem" @click="handleAction(() => emit('copy-id'))">
          <Hash :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Copy thread ID</span>
        </button>
        <button type="button" class="agents-thread-menu__item" role="menuitem" @click="handleAction(() => emit('copy-transcript'))">
          <FileText :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Copy transcript</span>
        </button>
      </template>

      <template v-else>
        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitem"
          :disabled="busy"
          data-testid="thread-menu-rename"
          @mouseenter="activeSubmenu = ''"
          @click="handleAction(() => emit('rename'))"
        >
          <Pencil :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Rename</span>
        </button>
        <button
          v-if="!isArchived"
          type="button"
          class="agents-thread-menu__item"
          role="menuitem"
          data-testid="thread-menu-pin"
          @mouseenter="activeSubmenu = ''"
          @click="handleAction(() => emit('toggle-pin'))"
        >
          <PinOff v-if="pinned" :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <Pin v-else :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">{{ pinned ? 'Unpin' : 'Pin' }}</span>
        </button>
        <button
          v-if="!isArchived"
          type="button"
          class="agents-thread-menu__item"
          role="menuitem"
          data-testid="thread-menu-unread"
          @mouseenter="activeSubmenu = ''"
          @click="handleAction(() => emit('toggle-unread'))"
        >
          <Check v-if="unread" :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <MessageSquareDot v-else :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">{{ unread ? 'Mark Read' : 'Mark Unread' }}</span>
        </button>
        <button
          ref="moveBtnRef"
          type="button"
          class="agents-thread-menu__item"
          :class="{ 'is-submenu-open': activeSubmenu === 'move' }"
          role="menuitem"
          aria-haspopup="menu"
          :aria-expanded="activeSubmenu === 'move' ? 'true' : 'false'"
          data-testid="thread-menu-move"
          @mouseenter="hoverSubmenu('move')"
          @keydown.right.prevent="handleSubmenuClick('move')"
          @click="handleSubmenuClick('move')"
        >
          <FolderInput :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Move to…</span>
          <ChevronRight :size="12" :stroke-width="1.8" class="agents-thread-menu__chev" aria-hidden="true" />
        </button>
        <button
          v-if="canShare"
          type="button"
          class="agents-thread-menu__item"
          role="menuitem"
          :disabled="busy"
          data-testid="thread-menu-share"
          @mouseenter="activeSubmenu = ''"
          @click="handleAction(() => emit('share'))"
        >
          <Share2 :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Share with workspace</span>
        </button>

        <div class="agents-thread-menu__divider" />

        <button
          ref="copyBtnRef"
          type="button"
          class="agents-thread-menu__item"
          :class="{ 'is-submenu-open': activeSubmenu === 'copy' }"
          role="menuitem"
          aria-haspopup="menu"
          :aria-expanded="activeSubmenu === 'copy' ? 'true' : 'false'"
          data-testid="thread-menu-copy"
          @mouseenter="hoverSubmenu('copy')"
          @keydown.right.prevent="handleSubmenuClick('copy')"
          @click="handleSubmenuClick('copy')"
        >
          <Copy :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Copy</span>
          <ChevronRight :size="12" :stroke-width="1.8" class="agents-thread-menu__chev" aria-hidden="true" />
        </button>

        <div class="agents-thread-menu__divider" />

        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitem"
          :disabled="busy"
          data-testid="thread-menu-archive"
          @mouseenter="activeSubmenu = ''"
          @click="handleAction(() => emit('toggle-archive'))"
        >
          <ArchiveRestore v-if="isArchived" :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <Archive v-else :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">{{ isArchived ? 'Unarchive' : 'Archive' }}</span>
        </button>
        <button
          type="button"
          class="agents-thread-menu__item is-danger"
          role="menuitem"
          :disabled="busy"
          data-testid="thread-menu-delete"
          @mouseenter="activeSubmenu = ''"
          @click="handleAction(() => emit('delete'))"
        >
          <Trash2 :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Delete</span>
        </button>
      </template>
    </div>

    <div
      v-if="open && entry && submenuVisible && activeSubmenu"
      ref="submenuRef"
      class="agents-thread-menu agents-thread-menu__submenu"
      :style="submenuStyle"
      role="menu"
      :aria-label="activeSubmenu === 'move' ? 'Move thread destination' : 'Copy thread options'"
      data-testid="thread-row-submenu"
      @mouseenter="cancelSubmenuClose"
      @mouseleave="scheduleSubmenuClose"
    >
      <template v-if="activeSubmenu === 'move'">
        <template v-if="projects.length">
          <div class="agents-thread-menu__section-title">Projects</div>
          <button
            v-for="proj in projects"
            :key="`sp:${proj.name}`"
            type="button"
            class="agents-thread-menu__item"
            role="menuitemradio"
            :aria-checked="currentProject === proj.name ? 'true' : 'false'"
            @click="handleAction(() => emit('move', { kind: 'project', name: proj.name }))"
          >
            <AppWindow :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
            <span class="agents-thread-menu__label">{{ proj.displayName || proj.name }}</span>
            <Check v-if="currentProject === proj.name" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
          </button>
        </template>
        <template v-if="folders.length">
          <div class="agents-thread-menu__section-title">Folders</div>
          <button
            v-for="folder in folders"
            :key="`sf:${folder}`"
            type="button"
            class="agents-thread-menu__item"
            role="menuitemradio"
            :aria-checked="!currentProject && currentFolder === folder ? 'true' : 'false'"
            @click="handleAction(() => emit('move', { kind: 'folder', name: folder }))"
          >
            <Folder :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
            <span class="agents-thread-menu__label">{{ folder }}</span>
            <Check v-if="!currentProject && currentFolder === folder" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
          </button>
        </template>
        <div v-if="projects.length || folders.length" class="agents-thread-menu__divider" />
        <button
          type="button"
          class="agents-thread-menu__item"
          role="menuitemradio"
          :aria-checked="isUnfiled ? 'true' : 'false'"
          @click="handleAction(() => emit('move', { kind: 'none' }))"
        >
          <span class="agents-thread-menu__label">No project / folder</span>
          <Check v-if="isUnfiled" :size="12" :stroke-width="2" class="agents-thread-menu__check" aria-hidden="true" />
        </button>
      </template>

      <template v-else-if="activeSubmenu === 'copy'">
        <button type="button" class="agents-thread-menu__item" role="menuitem" @click="handleAction(() => emit('copy-link'))">
          <Link2 :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Copy link</span>
        </button>
        <button type="button" class="agents-thread-menu__item" role="menuitem" @click="handleAction(() => emit('copy-id'))">
          <Hash :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Copy thread ID</span>
        </button>
        <button type="button" class="agents-thread-menu__item" role="menuitem" @click="handleAction(() => emit('copy-transcript'))">
          <FileText :size="13" :stroke-width="1.75" class="agents-thread-menu__icon" aria-hidden="true" />
          <span class="agents-thread-menu__label">Copy transcript</span>
        </button>
      </template>
    </div>
  </Teleport>
</template>
