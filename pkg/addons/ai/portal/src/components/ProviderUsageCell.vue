<!-- The provider list's Usage cell: the window closest to its limit as
     "62% · 3h", or a dash. It asks for its provider's usage when it is first
     shown, so only the rows on screen are ever asked about; the list keeps
     the answers and asks once per provider. -->
<script setup lang="ts">
import { computed, onMounted } from 'vue'
import { summarizeProviderUsage } from '../provider-usage'
import type { ProviderUsage } from '../types'

const props = defineProps<{
  /** undefined: not asked yet. null: asked, and there is nothing to show. */
  usage: ProviderUsage | null | undefined
  now: number
}>()
const emit = defineEmits<{ request: [] }>()

const summary = computed(() => summarizeProviderUsage(props.usage, props.now))

onMounted(() => {
  if (props.usage === undefined) emit('request')
})
</script>

<template>
  <span v-if="summary" class="ai-usage-cell" :class="{ 'ai-warning': summary.tone === 'warning', 'ai-danger': summary.tone === 'danger' }" :title="summary.title">{{ summary.text }}</span>
  <span v-else class="ai-muted">—</span>
</template>
