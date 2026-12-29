<script setup lang="ts">
import { nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ChevronLeft, X } from 'lucide-vue-next'
import { ensureAgentUIStyles } from './styles'
import {
  acquireShellMainInert,
  focusFirstInContainer,
  isEscapeDismissEvent,
  restoreFocusTarget,
  trapTabInContainer,
} from '../portalkit/focusTrap'

const props = withDefaults(defineProps<{
  open: boolean
  title?: string
  ariaLabel?: string
  showBack?: boolean
  backLabel?: string
  closeLabel?: string
  overlayTarget?: string
  testId?: string
}>(), {
  title: '',
  ariaLabel: '',
  showBack: false,
  backLabel: 'Back',
  closeLabel: 'Close',
  overlayTarget: 'body',
  testId: undefined,
})

const emit = defineEmits<{
  close: []
  back: []
}>()

ensureAgentUIStyles()

const sheetRef = ref<HTMLElement | null>(null)
let previousFocus: HTMLElement | null = null
let releaseInert: (() => void) | null = null

function clearInert() {
  releaseInert?.()
  releaseInert = null
}

function restoreFocus() {
  const target = previousFocus
  previousFocus = null
  restoreFocusTarget(target)
}

function onKeydown(event: KeyboardEvent) {
  if (!props.open) return
  if (isEscapeDismissEvent(event)) {
    event.preventDefault()
    event.stopPropagation()
    emit('close')
    return
  }
  if (event.key === 'Tab') {
    trapTabInContainer(event, sheetRef.value)
  }
}

watch(
  () => props.open,
  async (open, prev) => {
    if (typeof document === 'undefined' || typeof window === 'undefined') return
    if (open && !prev) {
      previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
      clearInert()
      releaseInert = acquireShellMainInert()
      window.addEventListener('keydown', onKeydown, true)
      await nextTick()
      if (props.open && sheetRef.value) {
        focusFirstInContainer(sheetRef.value)
      }
    } else if (!open && prev) {
      window.removeEventListener('keydown', onKeydown, true)
      clearInert()
      restoreFocus()
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  if (typeof window !== 'undefined') window.removeEventListener('keydown', onKeydown, true)
  clearInert()
  if (props.open) restoreFocus()
})
</script>

<template>
  <Teleport :to="overlayTarget">
    <template v-if="open">
      <div
        class="k-ai-mobile-sheet-backdrop"
        aria-hidden="true"
        @click="emit('close')"
      />
      <section
        ref="sheetRef"
        class="k-ai-mobile-sheet k-ai-mobile-sheet--framed"
        role="dialog"
        aria-modal="true"
        :aria-label="ariaLabel || title || 'Sheet'"
        :data-testid="testId"
        tabindex="-1"
      >
        <header v-if="title || showBack || $slots.header" class="k-ai-mobile-sheet__head">
          <slot name="header">
            <button
              v-if="showBack"
              type="button"
              class="k-ai-mobile-sheet__btn"
              :aria-label="backLabel"
              @click="emit('back')"
            >
              <ChevronLeft :size="18" :stroke-width="1.9" aria-hidden="true" />
            </button>
            <h2 class="k-ai-mobile-sheet__title">{{ title }}</h2>
            <button
              type="button"
              class="k-ai-mobile-sheet__btn"
              :aria-label="closeLabel"
              @click="emit('close')"
            >
              <X :size="18" :stroke-width="1.9" aria-hidden="true" />
            </button>
          </slot>
        </header>
        <div class="k-ai-mobile-sheet__body">
          <slot />
        </div>
      </section>
    </template>
  </Teleport>
</template>
