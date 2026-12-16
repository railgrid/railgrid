<script setup lang="ts">
import { computed } from 'vue'
import { AlertCircle, Ban, CheckCircle2 } from 'lucide-vue-next'
import { fmtDuration, type SubagentCall } from '../types'

const props = defineProps<{ subagent: SubagentCall }>()
const emit = defineEmits<{ 'open-subagent': [subagentID: string] }>()

const tooltip = computed(() => {
  const parts = [props.subagent.role]
  if (props.subagent.agentType) parts.push(props.subagent.agentType)
  if (props.subagent.status === 'running') {
    const count = props.subagent.steps.length
    parts.push(count > 0 ? `Running (${count} ${count === 1 ? 'step' : 'steps'})` : 'Running')
  } else {
    const label = props.subagent.status === 'failed'
      ? 'Failed'
      : props.subagent.status === 'cancelled'
        ? 'Stopped'
        : 'Completed'
    parts.push(label)
    if (props.subagent.durationMS) parts.push(fmtDuration(props.subagent.durationMS))
    const count = props.subagent.steps.length
    if (count > 0) parts.push(`${count} ${count === 1 ? 'step' : 'steps'}`)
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
    :title="tooltip"
    :aria-label="`Inspect subagent ${subagent.role}`"
    @click="emit('open-subagent', subagent.id)"
  >
    <span class="agents-subagent-row__verb">Started</span>
    <span
      v-if="subagent.status === 'running'"
      class="agents-subagent-row__dots"
      aria-hidden="true"
    ><span /><span /><span /><span /></span>
    <CheckCircle2
      v-else-if="subagent.status === 'completed'"
      class="agents-subagent-row__icon"
      :size="15"
      :stroke-width="1.5"
      aria-hidden="true"
    />
    <AlertCircle
      v-else-if="subagent.status === 'failed'"
      class="agents-subagent-row__icon is-danger"
      :size="15"
      :stroke-width="1.5"
      aria-hidden="true"
    />
    <Ban
      v-else
      class="agents-subagent-row__icon is-muted"
      :size="15"
      :stroke-width="1.5"
      aria-hidden="true"
    />
    <span class="agents-subagent-row__title">{{ subagent.role }}</span>
  </button>
</template>
