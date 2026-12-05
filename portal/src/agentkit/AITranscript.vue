<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AITranscript is the centered, readable column inside a caller-owned scroll
  root. It deliberately does not scroll, focus, or own message lifecycle.
-->
<script setup lang="ts">
import { ensureAgentUIStyles } from '../agentkit/styles'

ensureAgentUIStyles()
</script>

<template>
  <div class="k-ai-transcript">
    <slot />
  </div>
</template>
