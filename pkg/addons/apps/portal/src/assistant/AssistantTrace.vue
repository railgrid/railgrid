<script setup lang="ts">
// A turn's work in order: commentary, reasoning and action blocks (v1's
// assistantTraceBlocks loop).
import AssistantActionLog from './AssistantActionLog.vue'
import { renderAssistantMarkdown } from './markdown'
import type { TraceBlock } from './types'

defineProps<{ messageId: string; blocks: TraceBlock[]; stopping?: boolean }>()
const emit = defineEmits<{ 'open-file': [path: string]; 'open-preview': [] }>()
</script>

<template>
  <template v-for="(block, index) in blocks" :key="block.key">
    <AssistantActionLog
      v-if="block.kind === 'actions'"
      :message-id="`${messageId}-trace-${index}`"
      :items="block.items"
      :stopping="stopping"
      @open-file="emit('open-file', $event)"
      @open-preview="emit('open-preview')"
    />
    <div v-else-if="block.kind === 'reasoning'" class="k-ai-prose app-studio-assistant-reasoning" v-html="renderAssistantMarkdown(block.message)" />
    <div v-else class="k-ai-prose" v-html="renderAssistantMarkdown(block.message)" />
  </template>
</template>

<style scoped>
.app-studio-assistant-reasoning {
  color: var(--color-text-muted);
  font-style: italic;
}
</style>
