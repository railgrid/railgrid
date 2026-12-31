<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue'
import { LoaderCircle, UsersRound } from 'lucide-vue-next'
import { resolveModalPanelClasses, useInjectedModalPanelClass } from './modal-scope'
import { useAnchoredPopover, usePopupHosting } from './useAnchoredPopover'

export interface PresenceViewer {
  id: string
  name: string
  initials?: string
  isSelf?: boolean
  location?: string
  color?: string
  jumpable?: boolean
  actor?: string
}

export type PresenceState = 'ready' | 'connecting' | 'unavailable'

const props = withDefaults(defineProps<{
  viewers: readonly PresenceViewer[]
  state?: PresenceState
  maxVisible?: number
  label?: string
  compact?: boolean
  heading?: string
  hideWhenEmpty?: boolean
  touchTarget?: boolean
}>(), {
  state: 'ready',
  maxVisible: 3,
  label: 'Active viewers',
  compact: false,
  heading: undefined,
  hideWhenEmpty: false,
  touchTarget: false,
})

const emit = defineEmits<{
  select: [viewer: PresenceViewer]
}>()

const popoverId = `k-presence-pop-${useId()}`
const rootRef = ref<HTMLElement | null>(null)
const { open, triggerRef, panelRef, panelStyle, toggle, close, updatePosition } = useAnchoredPopover({
  width: 240,
  gap: 6,
  align: 'end',
})
const { host: popupHost, modalPopover, reset: resetPopupHost, promote: promotePopup } = usePopupHosting(triggerRef)
const injectedPanelClass = useInjectedModalPanelClass()
const popoverClasses = computed(() => resolveModalPanelClasses(injectedPanelClass))

const isHidden = computed(() => props.hideWhenEmpty && props.viewers.length === 0)
const headingText = computed(() => props.heading?.trim() || '')
const visibleViewers = computed(() => props.viewers.slice(0, props.maxVisible))
const overflowCount = computed(() => Math.max(0, props.viewers.length - props.maxVisible))

function viewerInitials(viewer: PresenceViewer): string {
  if (viewer.initials?.trim()) return viewer.initials.trim().slice(0, 2).toUpperCase()
  const parts = viewer.name.trim().split(/\s+/).filter(Boolean)
  if (!parts.length) return '?'
  if (parts.length === 1) return parts[0].slice(0, 2).toUpperCase()
  return `${parts[0][0]}${parts[parts.length - 1][0]}`.toUpperCase()
}

const triggerText = computed(() => {
  if (props.state === 'connecting') return 'Checking'
  if (props.state === 'unavailable') return 'Presence unavailable'
  return props.viewers.length > 1 ? `Viewing (${props.viewers.length})` : 'Viewing now'
})

const accessibleLabel = computed(() => {
  if (props.label && props.label !== 'Active viewers') return props.label
  if (props.compact && props.viewers.length > 0) {
    const base = headingText.value || props.label
    return `${base} (${props.viewers.length})`
  }
  return props.label
})

const portalTheme = ref<string | undefined>(undefined)

watch(isHidden, (hidden) => {
  if (hidden && open.value) close()
})

watch(open, async (isOpen) => {
  if (!isOpen) return
  portalTheme.value = rootRef.value?.closest('[data-theme]')?.getAttribute('data-theme') || undefined
  resetPopupHost()
  await nextTick()
  if (!open.value) return
  if (!promotePopup(panelRef.value)) await nextTick()
  if (!open.value) return
  updatePosition()
  const firstFocusable = panelRef.value?.querySelector<HTMLElement>('button:not([disabled])')
  if (firstFocusable) firstFocusable.focus({ preventScroll: true })
  else panelRef.value?.focus({ preventScroll: true })
})

function isEventInside(event: Event): boolean {
  const path = typeof event.composedPath === 'function' ? event.composedPath() : []
  if (path.length > 0) {
    if (rootRef.value && path.includes(rootRef.value)) return true
    if (panelRef.value && path.includes(panelRef.value)) return true
    return false
  }
  const target = event.target as Node | null
  if (!target) return true
  return Boolean(rootRef.value?.contains(target) || panelRef.value?.contains(target))
}

function onOutsidePointer(event: PointerEvent): void {
  if (!open.value || isEventInside(event)) return
  close()
}

function onOutsideFocus(event: FocusEvent): void {
  if (!open.value || isEventInside(event)) return
  close()
}

function onKeydown(event: KeyboardEvent): void {
  if (!open.value) return
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    close()
    triggerRef.value?.focus({ preventScroll: true })
    return
  }
  if (event.key === 'Tab') {
    const panel = panelRef.value
    if (!panel) return
    const active = document.activeElement
    if (active !== panel && !panel.contains(active)) return
    const focusables = Array.from(panel.querySelectorAll<HTMLElement>('button:not([disabled])'))
    const leavingForward = !event.shiftKey && (focusables.length === 0 || active === focusables[focusables.length - 1])
    const leavingBackward = event.shiftKey && (focusables.length === 0 || active === focusables[0] || active === panel)
    if (leavingForward || leavingBackward) {
      panel.inert = true
      close()
      if (leavingBackward) event.preventDefault()
      triggerRef.value?.focus({ preventScroll: true })
    }
  }
}

function onSelectViewer(viewer: PresenceViewer): void {
  if (viewer.isSelf || !viewer.jumpable) return
  close()
  emit('select', viewer)
}

const SAFE_HEX_COLOR_RE = /^#[0-9a-fA-F]{6}$/

function avatarStyle(viewer: PresenceViewer): Record<string, string> | undefined {
  if (!viewer.color || !SAFE_HEX_COLOR_RE.test(viewer.color)) return undefined
  return { backgroundColor: viewer.color, color: '#ffffff' }
}

function dotStyle(viewer: PresenceViewer): Record<string, string> | undefined {
  if (!viewer.color || !SAFE_HEX_COLOR_RE.test(viewer.color)) return undefined
  return { backgroundColor: viewer.color }
}

onMounted(() => {
  document.addEventListener('pointerdown', onOutsidePointer, true)
  document.addEventListener('focusin', onOutsideFocus)
  document.addEventListener('keydown', onKeydown, true)
})
onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', onOutsidePointer, true)
  document.removeEventListener('focusin', onOutsideFocus)
  document.removeEventListener('keydown', onKeydown, true)
})
</script>

<template>
  <div
    v-if="!isHidden"
    ref="rootRef"
    class="k-presence"
    :class="{ 'k-presence--touch': touchTarget }"
  >
    <button
      ref="triggerRef"
      type="button"
      class="k-presence__trigger"
      :class="{ 'k-presence__trigger--compact': compact }"
      :aria-label="accessibleLabel"
      :aria-expanded="open"
      :aria-controls="popoverId"
      aria-haspopup="dialog"
      @click="toggle"
    >
      <LoaderCircle v-if="state === 'connecting'" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
      <span v-else-if="viewers.length" class="k-presence__avatars" aria-hidden="true">
        <span
          v-for="viewer in visibleViewers"
          :key="viewer.id"
          class="k-presence__avatar"
          :class="{ 'k-presence__avatar--self': viewer.isSelf && !viewer.color }"
          :style="avatarStyle(viewer)"
        >
          {{ viewerInitials(viewer) }}
        </span>
        <span v-if="overflowCount > 0" class="k-presence__overflow">+{{ overflowCount }}</span>
      </span>
      <UsersRound v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
      <span v-if="!compact">{{ triggerText }}</span>
    </button>

    <Teleport :to="popupHost">
      <div
        v-if="open"
        :id="popoverId"
        ref="panelRef"
        tabindex="-1"
        class="k-popover k-presence__popover"
        :class="popoverClasses"
        :data-theme="portalTheme"
        :style="[modalPopover ? { inset: 'auto', margin: '0' } : {}, panelStyle]"
        :popover="modalPopover ? 'manual' : undefined"
        role="dialog"
        :aria-label="accessibleLabel"
      >
        <p v-if="headingText" class="k-presence__heading">{{ headingText }}</p>
        <p v-if="state === 'connecting'" class="k-presence__meta">Checking who is currently viewing…</p>
        <p v-else-if="state === 'unavailable'" class="k-presence__meta">Live viewer presence is currently unavailable.</p>
        <p v-else-if="!viewers.length" class="k-presence__meta">Only you are viewing right now.</p>
        <ul v-else class="k-presence__list">
          <li v-for="viewer in viewers" :key="viewer.id">
            <button
              v-if="viewer.jumpable && !viewer.isSelf"
              type="button"
              class="k-presence__row k-presence__row-btn"
              @click="onSelectViewer(viewer)"
            >
              <span class="k-presence__identity">
                <span class="k-presence__dot" :style="dotStyle(viewer)" aria-hidden="true" />
                <span class="k-presence__name">{{ viewer.name }}</span>
              </span>
              <span v-if="viewer.location" class="k-presence__meta">{{ viewer.location }}</span>
            </button>
            <div v-else class="k-presence__row">
              <span class="k-presence__identity">
                <span class="k-presence__dot" :style="dotStyle(viewer)" aria-hidden="true" />
                <span class="k-presence__name">{{ viewer.name }}</span>
              </span>
              <span v-if="viewer.isSelf && viewer.name.trim().toLowerCase() !== 'you'" class="k-badge k-badge--label">You</span>
              <span v-else-if="viewer.location" class="k-presence__meta">{{ viewer.location }}</span>
            </div>
          </li>
        </ul>
      </div>
    </Teleport>
  </div>
</template>
