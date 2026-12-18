<script setup lang="ts">
// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import { useId } from 'vue'
import { Trash2 } from 'lucide-vue-next'
import { ensureAgentUIStyles } from './styles'
import ModalDialog from '../portalkit/ModalDialog.vue'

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

const id = useId()

function close(): void {
  if (!props.busy) emit('close')
}

function confirm(): void {
  if (!props.busy) emit('confirm')
}
</script>

<template>
  <ModalDialog
    :open="true"
    role="alertdialog"
    size="sm"
    :busy="busy"
    :danger="true"
    :teleport-to="overlayTarget"
    :aria-labelledby="`${id}-title`"
    :aria-describedby="error ? `${id}-message ${id}-error` : `${id}-message`"
    @close="close"
  >
    <template #header>
      <div class="k-modal__head-main">
        <span class="k-ai-dialog__icon k-ai-dialog__icon--danger" aria-hidden="true">
          <Trash2 :size="18" :stroke-width="1.9" />
        </span>
        <h2 :id="`${id}-title`" class="k-ai-dialog__title">{{ heading }}</h2>
      </div>
    </template>
    <div class="k-ai-dialog__body">
      <p :id="`${id}-message`" class="k-ai-dialog__message">
        This permanently deletes <strong>{{ itemTitle }}</strong> and its conversation history.
      </p>
      <p v-if="error" :id="`${id}-error`" class="k-ai-dialog__error" role="alert">{{ error }}</p>
    </div>
    <template #footer>
      <button class="k-btn k-btn--ghost" type="button" :disabled="busy" @click="close">
        Cancel
      </button>
      <button
        class="k-btn k-btn--danger-solid"
        type="button"
        :disabled="busy"
        @click="confirm"
      >
        {{ busy ? 'Deleting…' : confirmLabel }}
      </button>
    </template>
  </ModalDialog>
</template>
