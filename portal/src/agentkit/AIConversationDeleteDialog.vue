<script setup lang="ts">
// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import { nextTick, onBeforeUnmount, onMounted, ref, useId } from 'vue'
import { Trash2 } from 'lucide-vue-next'
import { ensureAgentUIStyles } from './styles'

const props = withDefaults(defineProps<{
  heading?: string
  itemTitle: string
  busy?: boolean
  error?: string
  confirmLabel?: string
  overlayTarget?: string
}>(), {
  heading: 'Delete thread?',
  confirmLabel: 'Delete',
  overlayTarget: 'body',
})

const emit = defineEmits<{
  confirm: []
  close: []
}>()

ensureAgentUIStyles()

const dialog = ref<HTMLElement | null>(null)
const confirmButton = ref<HTMLButtonElement | null>(null)
const cancelButton = ref<HTMLButtonElement | null>(null)
const id = useId()
let previousFocus: HTMLElement | null = null

function close(): void {
  if (!props.busy) emit('close')
}

function confirm(): void {
  if (!props.busy) emit('confirm')
}

function activeWithin(root: HTMLElement): Element | null {
  const rootNode = root.getRootNode()
  return rootNode instanceof ShadowRoot ? rootNode.activeElement : document.activeElement
}

function onDocumentKeydown(event: KeyboardEvent): void {
  if (event.isComposing || event.keyCode === 229) return
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    close()
    return
  }
  if (event.key !== 'Tab') return
  const root = dialog.value
  if (!root) return
  const items = Array.from(
    root.querySelectorAll<HTMLElement>('button:not(:disabled), input:not(:disabled), [tabindex]:not([tabindex="-1"])'),
  ).filter((el) => !el.closest('[inert], [hidden], [aria-hidden="true"]'))
  if (!items.length) {
    event.preventDefault()
    root.focus()
    return
  }
  const active = activeWithin(root)
  const first = items[0]
  const last = items[items.length - 1]
  if (event.shiftKey) {
    if (!active || !root.contains(active) || active === root || active === first) {
      event.preventDefault()
      last?.focus()
    }
  } else if (!active || !root.contains(active) || active === last) {
    event.preventDefault()
    first?.focus()
  }
}

onMounted(() => {
  previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
  document.addEventListener('keydown', onDocumentKeydown, true)
  void nextTick(() => {
    if (cancelButton.value && !cancelButton.value.disabled) {
      cancelButton.value.focus()
    } else if (confirmButton.value && !confirmButton.value.disabled) {
      confirmButton.value.focus()
    } else {
      dialog.value?.focus()
    }
  })
})

onBeforeUnmount(() => {
  document.removeEventListener('keydown', onDocumentKeydown, true)
  const target = previousFocus
  void nextTick(() => {
    if (target?.isConnected) target.focus()
  })
})
</script>

<template>
  <Teleport :to="overlayTarget">
    <div class="k-ai-dialog__overlay" @click.self="close">
      <div
        ref="dialog"
        class="k-ai-dialog"
        role="alertdialog"
        aria-modal="true"
        tabindex="-1"
        :aria-labelledby="`${id}-title`"
        :aria-describedby="error ? `${id}-message ${id}-error` : `${id}-message`"
        :aria-busy="busy || undefined"
      >
        <div class="k-ai-dialog__head">
          <span class="k-ai-dialog__icon k-ai-dialog__icon--danger" aria-hidden="true">
            <Trash2 :size="18" :stroke-width="1.9" />
          </span>
          <h2 :id="`${id}-title`" class="k-ai-dialog__title">{{ heading }}</h2>
        </div>
        <div class="k-ai-dialog__body">
          <p :id="`${id}-message`" class="k-ai-dialog__message">
            This permanently deletes <strong>{{ itemTitle }}</strong> and its conversation history.
          </p>
          <p v-if="error" :id="`${id}-error`" class="k-ai-dialog__error" role="alert">{{ error }}</p>
        </div>
        <div class="k-ai-dialog__foot">
          <button ref="cancelButton" class="k-ai-dialog__btn" type="button" :disabled="busy" @click="close">
            Cancel
          </button>
          <button
            ref="confirmButton"
            class="k-ai-dialog__btn k-ai-dialog__btn--danger"
            type="button"
            :disabled="busy"
            @click="confirm"
          >
            {{ busy ? 'Deleting…' : confirmLabel }}
          </button>
        </div>
      </div>
    </div>
  </Teleport>
</template>
