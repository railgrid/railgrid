<!--
  A command to copy. What is shown and what is copied may differ: a command
  that carries a credential is shown with the credential masked.
-->
<script setup lang="ts">
import { Check, Copy } from 'lucide-vue-next'
import { useClipboardFeedback } from '@portal/portalkit/useClipboardFeedback'

const props = defineProps<{
  // title heads the snippet; label names it in the copy button ("Copy <label>").
  title: string
  label: string
  // text is what is shown; copyText what is copied (default: text).
  text: string
  copyText?: string
  disabled?: boolean
}>()
const emit = defineEmits<{ copied: [] }>()

const { copiedField, pendingField, errors, copy } = useClipboardFeedback(() => [props.text, props.copyText])

async function onCopy() {
  if (props.disabled) return
  if (await copy(props.copyText ?? props.text, 'snippet', `Could not copy the ${props.label}. Select the command and copy it by hand.`)) emit('copied')
}
</script>

<template>
  <div class="snippet">
    <div class="snippet-head">
      <span>{{ title }}</span>
      <button
        type="button"
        class="k-icon-action k-icon-action--quiet snippet-copy"
        :aria-label="`Copy ${label}`"
        :aria-disabled="disabled || pendingField !== null || undefined"
        :aria-busy="pendingField !== null || undefined"
        :data-k-tip="copiedField ? 'Copied' : `Copy ${label}`"
        @click="onCopy"
      >
        <component :is="copiedField ? Check : Copy" :size="12" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </div>
    <pre>{{ text }}</pre>
    <p
      v-if="errors.snippet || copiedField"
      class="edge-copy-feedback"
      :class="{ 'edge-copy-feedback--error': errors.snippet }"
      role="status"
      aria-live="polite"
    >{{ errors.snippet || `Copied the ${label}.` }}</p>
  </div>
</template>
