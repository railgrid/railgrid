<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AIComposer owns the persistent composer surface. Rich or plain editors,
  context chips, attachments, queue, help, and provider actions remain
  caller-owned slots.
-->
<script setup lang="ts">
import { ensureAgentUIStyles } from '../agentkit/styles'

withDefaults(defineProps<{
  hasQueuedMessages?: boolean
  compact?: boolean
  disabled?: boolean
}>(), {
  hasQueuedMessages: false,
  compact: false,
  disabled: false,
})

ensureAgentUIStyles()
</script>

<template>
  <div
    class="k-ai-composer"
    :class="{
      'k-ai-composer--queued': hasQueuedMessages,
      'k-ai-composer--compact': compact,
      'k-ai-composer--with-tray': Boolean($slots.tray),
    }"
    :aria-disabled="disabled ? 'true' : undefined"
  >
    <div v-if="$slots.tray" class="k-ai-composer__tray">
      <slot name="tray" />
    </div>
    <div :class="$slots.tray ? 'k-ai-composer__surface' : undefined">
      <div class="k-ai-composer__editor">
        <slot name="editor">
          <slot />
        </slot>
        <div v-if="$slots.primary" class="k-ai-composer__primary">
          <slot name="primary" />
        </div>
      </div>
      <div v-if="$slots.footer" class="k-ai-composer__footer">
        <slot name="footer" />
      </div>
      <div v-if="$slots.help" class="k-ai-composer__help">
        <slot name="help" />
      </div>
    </div>
  </div>
</template>
