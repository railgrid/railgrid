<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  Floating selection action pill for assistant responses: highlights within a
  [data-quote-source="assistant"] region offer Quote (⌘L / Ctrl+L) and
  Side Question (⌘E / Ctrl+E).
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ensureAgentUIStyles } from './styles'
import { isEscapeDismissEvent } from '../portalkit/focusTrap'
import {
  computeSelectionMenuPosition,
  extractSelectedQuoteText,
  isMacPlatform,
  selectionMenuShortcutAction,
  selectionShortcutLabel,
  shouldRefreshSelectionOnKeyUp,
  type SelectionRect,
} from './textSelection'

const props = withDefaults(defineProps<{
  container: HTMLElement | null
  canQuote?: boolean
  canSideQuestion?: boolean
  sourceSelector?: string
}>(), {
  canQuote: true,
  canSideQuestion: false,
  sourceSelector: '[data-quote-source="assistant"]',
})

const emit = defineEmits<{
  quote: [text: string]
  'side-question': [text: string]
}>()

ensureAgentUIStyles()

const mac = isMacPlatform()
const quoteShortcut = selectionShortcutLabel('L', mac)
const sideQuestionShortcut = selectionShortcutLabel('E', mac)

const active = ref<{ text: string; rect: SelectionRect } | null>(null)
const menuRef = ref<HTMLElement | null>(null)
const menuStyle = ref<Record<string, string> | null>(null)
let rafID: number | null = null

const hasAnyAction = computed(() => props.canQuote || props.canSideQuestion)
const docked = ref(false)
let coarseQuery: MediaQueryList | null = null

function syncCoarseMode(): void {
  docked.value = Boolean(coarseQuery?.matches)
}

function containerBounds(el: HTMLElement | null): SelectionRect | null {
  if (!el || typeof el.getBoundingClientRect !== 'function') return null
  const r = el.getBoundingClientRect()
  if (r.width <= 0 && r.height <= 0) return null
  return { left: r.left, top: r.top, right: r.right, bottom: r.bottom, width: r.width, height: r.height }
}

function updateMenuPosition(anchor: SelectionRect): void {
  if (docked.value) {
    menuStyle.value = null
    return
  }
  if (typeof window === 'undefined') return
  const menuEl = menuRef.value
  const measured = menuEl?.getBoundingClientRect()
  const menuSize = {
    width: measured && measured.width > 0 ? measured.width : (props.canQuote && props.canSideQuestion ? 228 : 112),
    height: measured && measured.height > 0 ? measured.height : 34,
  }
  const pos = computeSelectionMenuPosition(
    anchor,
    menuSize,
    { width: window.innerWidth, height: window.innerHeight },
    containerBounds(props.container),
  )
  if (!pos.visible) {
    menuStyle.value = null
    return
  }
  menuStyle.value = {
    left: `${pos.left}px`,
    top: `${pos.top}px`,
  }
}

function cancelPendingFrame(): void {
  if (rafID !== null && typeof window !== 'undefined') {
    window.cancelAnimationFrame(rafID)
  }
  rafID = null
}

function clearMenu(): void {
  cancelPendingFrame()
  active.value = null
  menuStyle.value = null
}

function refreshFromSelection(): void {
  if (!hasAnyAction.value || typeof window === 'undefined') {
    clearMenu()
    return
  }
  const extracted = extractSelectedQuoteText(window.getSelection(), props.container, props.sourceSelector)
  if (!extracted) {
    clearMenu()
    return
  }
  active.value = extracted
  updateMenuPosition(extracted.rect)
  void nextTick(() => {
    if (active.value) updateMenuPosition(active.value.rect)
  })
}

function onPointerUp(event: Event): void {
  const target = event.target as Node | null
  if (target && menuRef.value?.contains(target)) return
  // Defer slightly so double-click / triple-click word selection settles.
  if (typeof window !== 'undefined') {
    cancelPendingFrame()
    rafID = window.requestAnimationFrame(() => {
      rafID = null
      refreshFromSelection()
    })
  } else {
    refreshFromSelection()
  }
}

function onKeyUp(event: KeyboardEvent): void {
  if (!shouldRefreshSelectionOnKeyUp(event)) return
  refreshFromSelection()
}

function onSelectionChange(): void {
  if (typeof window === 'undefined') return
  if (!hasAnyAction.value) {
    if (active.value) clearMenu()
    return
  }
  const extracted = extractSelectedQuoteText(window.getSelection(), props.container, props.sourceSelector)
  if (!extracted) {
    if (active.value) clearMenu()
    return
  }
  if (docked.value) {
    active.value = extracted
    menuStyle.value = null
    return
  }
  if (active.value) {
    active.value = extracted
    updateMenuPosition(extracted.rect)
  }
}

function onPointerDown(event: PointerEvent): void {
  if (docked.value) return
  const target = event.target as Node | null
  if (target && menuRef.value?.contains(target)) return
  if (active.value) clearMenu()
}

function onViewportChange(): void {
  if (docked.value || !active.value || typeof window === 'undefined') return
  const extracted = extractSelectedQuoteText(window.getSelection(), props.container, props.sourceSelector)
  if (!extracted) {
    clearMenu()
    return
  }
  active.value = extracted
  updateMenuPosition(extracted.rect)
}

function clearBrowserSelection(): void {
  if (typeof window === 'undefined') return
  try {
    window.getSelection()?.removeAllRanges()
  } catch {
    // ignore
  }
}

function triggerQuote(): void {
  const text = active.value?.text
  if (!text || !props.canQuote) return
  clearMenu()
  clearBrowserSelection()
  emit('quote', text)
}

function triggerSideQuestion(): void {
  const text = active.value?.text
  if (!text || !props.canSideQuestion) return
  clearMenu()
  clearBrowserSelection()
  emit('side-question', text)
}

function onDocKeydown(event: KeyboardEvent): void {
  if (active.value && isEscapeDismissEvent(event)) {
    event.preventDefault()
    event.stopPropagation()
    clearMenu()
    return
  }
  const action = selectionMenuShortcutAction(event, {
    active: Boolean(active.value),
    canQuote: props.canQuote,
    canSideQuestion: props.canSideQuestion,
  })
  if (!action) return
  event.preventDefault()
  event.stopPropagation()
  if (action === 'dismiss') clearMenu()
  else if (action === 'quote') triggerQuote()
  else triggerSideQuestion()
}

let listeningContainer: HTMLElement | null = null

function attachScrollListener(el: HTMLElement | null): void {
  if (listeningContainer) {
    listeningContainer.removeEventListener('scroll', onViewportChange)
    listeningContainer = null
  }
  if (el) {
    el.addEventListener('scroll', onViewportChange, { passive: true })
    listeningContainer = el
  }
}

watch(() => props.container, (el) => {
  attachScrollListener(el)
  if (!el) clearMenu()
}, { immediate: true })

watch([() => props.canQuote, () => props.canSideQuestion], () => {
  if (!hasAnyAction.value) {
    clearMenu()
    return
  }
  if (active.value) {
    void nextTick(() => {
      if (active.value) updateMenuPosition(active.value.rect)
    })
  }
})

onMounted(() => {
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    coarseQuery = window.matchMedia('(pointer: coarse)')
    syncCoarseMode()
    coarseQuery.addEventListener?.('change', syncCoarseMode)
  }
  if (typeof document !== 'undefined') {
    document.addEventListener('mouseup', onPointerUp, true)
    document.addEventListener('touchend', onPointerUp, true)
    document.addEventListener('keyup', onKeyUp, true)
    document.addEventListener('selectionchange', onSelectionChange)
    document.addEventListener('pointerdown', onPointerDown, true)
    document.addEventListener('keydown', onDocKeydown, true)
  }
  if (typeof window !== 'undefined') {
    window.addEventListener('resize', onViewportChange)
  }
})

onBeforeUnmount(() => {
  coarseQuery?.removeEventListener?.('change', syncCoarseMode)
  cancelPendingFrame()
  attachScrollListener(null)
  if (typeof document !== 'undefined') {
    document.removeEventListener('mouseup', onPointerUp, true)
    document.removeEventListener('touchend', onPointerUp, true)
    document.removeEventListener('keyup', onKeyUp, true)
    document.removeEventListener('selectionchange', onSelectionChange)
    document.removeEventListener('pointerdown', onPointerDown, true)
    document.removeEventListener('keydown', onDocKeydown, true)
  }
  if (typeof window !== 'undefined') {
    window.removeEventListener('resize', onViewportChange)
  }
})
</script>

<template>
  <Teleport to="body">
    <div
      v-if="active && (docked || menuStyle) && hasAnyAction"
      ref="menuRef"
      class="k-ai-selection-menu"
      :class="{ 'k-ai-selection-menu--docked': docked }"
      :style="docked ? undefined : menuStyle"
      role="toolbar"
      aria-label="Selection actions"
      data-testid="text-selection-menu"
      @mousedown.prevent
    >
      <button
        v-if="canQuote"
        type="button"
        class="k-ai-selection-menu__btn"
        data-testid="selection-quote-btn"
        @click="triggerQuote"
      >
        <span>Quote</span>
        <kbd class="k-ai-selection-menu__kbd">{{ quoteShortcut }}</kbd>
      </button>
      <span v-if="canQuote && canSideQuestion" class="k-ai-selection-menu__divider" aria-hidden="true" />
      <button
        v-if="canSideQuestion"
        type="button"
        class="k-ai-selection-menu__btn"
        data-testid="selection-side-question-btn"
        @click="triggerSideQuestion"
      >
        <span>Side Question</span>
        <kbd class="k-ai-selection-menu__kbd">{{ sideQuestionShortcut }}</kbd>
      </button>
    </div>
  </Teleport>
</template>
