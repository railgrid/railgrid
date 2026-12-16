<script setup lang="ts">
import { computed } from 'vue'
import { AlertCircle, Ban, CheckCircle2, ChevronRight, Loader2 } from 'lucide-vue-next'
import { fmtDuration, type SubagentCall } from '../types'

const props = defineProps<{ subagent: SubagentCall }>()
const emit = defineEmits<{ 'open-subagent': [subagentID: string] }>()

const stepCount = computed(() => props.subagent.steps.length)

const metaLabel = computed(() => {
  const parts: string[] = []
  if (props.subagent.status === 'running') {
    parts.push(stepCount.value > 0 ? `${stepCount.value} ${stepCount.value === 1 ? 'step' : 'steps'}` : 'Running…')
  } else {
    if (props.subagent.durationMS) parts.push(fmtDuration(props.subagent.durationMS))
    if (stepCount.value > 0) parts.push(`${stepCount.value} ${stepCount.value === 1 ? 'step' : 'steps'}`)
    else if (props.subagent.status === 'failed') parts.push('Failed')
    else if (props.subagent.status === 'cancelled') parts.push('Stopped')
    else if (!props.subagent.durationMS) parts.push('Completed')
  }
  return parts.join(' · ')
})
</script>

<template>
  <button
    type="button"
    class="agents-subagent-row"
    :class="`is-${subagent.status}`"
    data-subagent-row
    :data-subagent-id="subagent.id"
    :aria-label="`Inspect subagent ${subagent.role}`"
    @click="emit('open-subagent', subagent.id)"
  >
    <Loader2
      v-if="subagent.status === 'running'"
      class="agents-subagent-row__icon k-spin"
      :size="14"
      :stroke-width="1.75"
      aria-hidden="true"
    />
    <CheckCircle2
      v-else-if="subagent.status === 'completed'"
      class="agents-subagent-row__icon is-success"
      :size="14"
      :stroke-width="1.75"
      aria-hidden="true"
    />
    <AlertCircle
      v-else-if="subagent.status === 'failed'"
      class="agents-subagent-row__icon is-danger"
      :size="14"
      :stroke-width="1.75"
      aria-hidden="true"
    />
    <Ban
      v-else
      class="agents-subagent-row__icon is-muted"
      :size="14"
      :stroke-width="1.75"
      aria-hidden="true"
    />
    <span class="agents-subagent-row__title">{{ subagent.role }}</span>
    <span v-if="subagent.agentType" class="agents-subagent-row__badge">{{ subagent.agentType }}</span>
    <span class="agents-subagent-row__meta">{{ metaLabel }}</span>
    <ChevronRight class="agents-subagent-row__chevron" :size="14" :stroke-width="1.75" aria-hidden="true" />
  </button>
</template>
