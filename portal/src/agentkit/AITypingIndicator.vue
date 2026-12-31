<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  iMessage-style 3-dot typing indicator rendered as a neutral remote-user
  bubble inside AITranscript. Plain typist names only.
-->
<script setup lang="ts">
import { computed } from 'vue'
import { ensureAgentUIStyles } from './styles'
import { formatTypingSummary } from './typingIndicator.ts'

const props = defineProps<{
  names: readonly string[]
}>()

const summary = computed(() => formatTypingSummary(props.names))

ensureAgentUIStyles()
</script>

<template>
  <span class="k-ai-sr-only" role="status" aria-live="polite" aria-atomic="true">{{ summary.ariaLabel }}</span>
  <article
    v-if="summary.label"
    class="k-ai-message k-ai-message--user k-ai-typing-entry"
    aria-hidden="true"
  >
    <div class="k-ai-message__body">
      <div class="k-ai-message__content k-ai-message__content--bubble k-ai-typing-bubble">
        <span />
        <span />
        <span />
      </div>
      <div class="k-ai-message__after">
        <span class="k-ai-message-metadata k-ai-message-author">{{ summary.label }}</span>
      </div>
    </div>
  </article>
</template>
