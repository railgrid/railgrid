<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { GripVertical, X } from 'lucide-vue-next'
import { ensureRailgridUIStyles } from '../portalkit/styles'

const props = withDefaults(defineProps<{
  open: boolean
  title: string
  storageKey?: string
  defaultWidth?: number
  minWidth?: number
  maxWidth?: number
  closeLabel?: string
}>(), {
  storageKey: '',
  defaultWidth: 340,
  minWidth: 320,
  maxWidth: 440,
  closeLabel: 'Close panel',
})

const emit = defineEmits<{
  close: []
}>()

ensureRailgridUIStyles()

function clampWidth(value: number): number {
  return Math.min(props.maxWidth, Math.max(props.minWidth, Math.round(value)))
}

function readStoredWidth(): number {
  if (!props.storageKey || typeof localStorage === 'undefined') return clampWidth(props.defaultWidth)
  try {
    const raw = Number(localStorage.getItem(props.storageKey))
    if (Number.isFinite(raw) && raw > 0) return clampWidth(raw)
  } catch { /* Storage can be unavailable. */ }
  return clampWidth(props.defaultWidth)
}

const widthPx = ref(readStoredWidth())
let resizing = false
let startX = 0
let startWidth = 0

function persistWidth(): void {
  if (!props.storageKey || typeof localStorage === 'undefined') return
  try {
    localStorage.setItem(props.storageKey, String(widthPx.value))
  } catch { /* Storage can be unavailable. */ }
}

function onPointerDown(event: PointerEvent): void {
  if (event.button !== 0) return
  resizing = true
  startX = event.clientX
  startWidth = widthPx.value
  window.addEventListener('pointermove', onPointerMove)
  window.addEventListener('pointerup', onPointerUp)
  window.addEventListener('pointercancel', onPointerUp)
}

function onPointerMove(event: PointerEvent): void {
  if (!resizing) return
  widthPx.value = clampWidth(startWidth + (startX - event.clientX))
}

function onPointerUp(): void {
  if (!resizing) return
  resizing = false
  window.removeEventListener('pointermove', onPointerMove)
  window.removeEventListener('pointerup', onPointerUp)
  window.removeEventListener('pointercancel', onPointerUp)
  persistWidth()
}

function onResizeKeydown(event: KeyboardEvent): void {
  if (event.key === 'ArrowLeft') {
    event.preventDefault()
    widthPx.value = clampWidth(widthPx.value + 16)
    persistWidth()
  } else if (event.key === 'ArrowRight') {
    event.preventDefault()
    widthPx.value = clampWidth(widthPx.value - 16)
    persistWidth()
  } else if (event.key === 'Home') {
    event.preventDefault()
    widthPx.value = props.maxWidth
    persistWidth()
  } else if (event.key === 'End') {
    event.preventDefault()
    widthPx.value = props.minWidth
    persistWidth()
  }
}

function onGlobalKeydown(event: KeyboardEvent): void {
  if (props.open && event.key === 'Escape') {
    const active = document.activeElement
    if (active && active.closest('.k-editor-dock')) {
      event.preventDefault()
      emit('close')
    }
  }
}

onMounted(() => document.addEventListener('keydown', onGlobalKeydown))
onBeforeUnmount(() => {
  onPointerUp()
  document.removeEventListener('keydown', onGlobalKeydown)
})
</script>

<template>
  <aside
    v-if="open"
    class="k-editor-dock"
    :style="{ inlineSize: `${widthPx}px` }"
    :aria-label="title"
  >
    <div
      class="k-editor-dock__resize"
      role="separator"
      aria-orientation="vertical"
      aria-label="Resize panel"
      :aria-valuemin="minWidth"
      :aria-valuemax="maxWidth"
      :aria-valuenow="widthPx"
      tabindex="0"
      @pointerdown="onPointerDown"
      @keydown="onResizeKeydown"
    >
      <GripVertical :size="12" aria-hidden="true" />
    </div>
    <div class="k-editor-dock__header">
      <h2 class="k-editor-dock__title">{{ title }}</h2>
      <div class="k-editor-dock__header-actions">
        <slot name="header-actions" />
        <button type="button" class="k-icon-action" :aria-label="closeLabel" @click="emit('close')">
          <X :size="16" :stroke-width="2" aria-hidden="true" />
        </button>
      </div>
    </div>
    <div class="k-editor-dock__body">
      <slot />
    </div>
    <div v-if="$slots.footer" class="k-editor-dock__footer">
      <slot name="footer" />
    </div>
  </aside>
</template>
