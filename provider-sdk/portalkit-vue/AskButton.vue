<script setup lang="ts">
import { computed } from 'vue'
import { Hexagon } from 'lucide-vue-next'
import type { AskAgent, ProviderAgentResource } from './agent-context'

const props = defineProps<{
  question: string
  resource?: ProviderAgentResource
  ctx?: { askAgent?: AskAgent | null; askAgentAvailable?: boolean } | null
  surface: 'row' | 'header'
}>()

const visible = computed(() =>
  props.ctx?.askAgentAvailable === true && typeof props.ctx?.askAgent === 'function',
)

function onAsk(): void {
  if (!visible.value) return
  props.ctx?.askAgent?.({
    question: props.question,
    ...(props.resource ? { resource: props.resource } : {}),
    surface: props.surface,
  })
}
</script>

<template>
  <button
    v-if="visible"
    type="button"
    :class="surface === 'header' ? 'k-btn k-btn--ghost' : 'k-btn k-btn--ghost k-btn--sm'"
    :aria-label="`Ask the assistant: ${question}`"
    @click="onAsk"
  >
    <Hexagon v-if="surface === 'header'" class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
    <span>{{ surface === 'header' ? 'Ask' : 'Ask why' }}</span>
  </button>
</template>
