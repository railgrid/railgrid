<script setup lang="ts">
// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import { nextTick, onMounted, ref } from 'vue'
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

const confirmButton = ref<HTMLButtonElement | null>(null)
const cancelButton = ref<HTMLButtonElement | null>(null)
const titleId = `k-ai-delete-${Math.random().toString(36).slice(2, 9)}`

function close(): void {
  if (!props.busy) emit('close')
}

function confirm(): void {
  if (!props.busy) emit('confirm')
}

function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape') {
    event.preventDefault()
    close()
  }
}

onMounted(() => {
  void nextTick(() => cancelButton.value?.focus() ?? confirmButton.value?.focus())
})
</script>

<template>
  <Teleport :to="overlayTarget">
    <div class="k-ai-confirm-dialog__overlay" @click.self="close" @keydown="onKeydown">
      <div
        class="k-ai-confirm-dialog"
        role="alertdialog"
        aria-modal="true"
        :aria-labelledby="titleId"
        :aria-busy="busy || undefined"
      >
        <div class="k-ai-confirm-dialog__head">
          <span class="k-ai-confirm-dialog__icon" aria-hidden="true">
            <Trash2 :size="18" :stroke-width="1.9" />
          </span>
          <h2 :id="titleId" class="k-ai-confirm-dialog__title">{{ heading }}</h2>
        </div>
        <div class="k-ai-confirm-dialog__body">
          <p class="k-ai-confirm-dialog__message">
            This permanently deletes <strong>{{ itemTitle }}</strong> and its conversation history.
          </p>
          <p v-if="error" class="k-ai-confirm-dialog__error" role="alert">{{ error }}</p>
        </div>
        <div class="k-ai-confirm-dialog__foot">
          <button ref="cancelButton" class="k-ai-confirm-dialog__btn" type="button" :disabled="busy" @click="close">
            Cancel
          </button>
          <button
            ref="confirmButton"
            class="k-ai-confirm-dialog__btn k-ai-confirm-dialog__btn--danger"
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
