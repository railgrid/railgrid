<script setup lang="ts">
// A delegate, spawn or join call in a chat's trace: which agent was handed
// what, and the Runs it started or collected, each a link to its run.
import { computed } from 'vue'
import { Users } from 'lucide-vue-next'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import type { DelegatedCall } from '../types'

const props = defineProps<{ call: DelegatedCall }>()
const emit = defineEmits<{ 'view-run': [runID: string] }>()

const heading = computed(() => {
  const call = props.call
  switch (call.tool) {
    case 'join': return call.pending ? 'Waiting for delegated tasks' : 'Collected delegated tasks'
    case 'spawn': return `Handed a task to ${call.agent || 'a delegate'}`
    default: return call.pending ? `Waiting for ${call.agent || 'a delegate'}` : `Delegated to ${call.agent || 'a delegate'}`
  }
})

function tone(phase: string): 'success' | 'danger' | 'warning' | 'muted' | null {
  switch (phase) {
    case 'Succeeded': return 'success'
    case 'Failed': return 'danger'
    case 'Aborted': return 'muted'
    case 'PendingApproval': return 'warning'
    default: return null
  }
}
</script>

<template>
  <div class="agents-delegated-call" data-delegated-call>
    <p class="agents-delegated-call__heading">
      <Users :size="14" :stroke-width="1.75" aria-hidden="true" />
      <span>{{ heading }}</span>
    </p>
    <p v-if="call.task" class="agents-delegated-call__task">{{ call.task }}</p>
    <p v-if="call.error" class="agents-delegated-call__error">{{ call.error }}</p>
    <ul v-if="call.runs.length" class="agents-delegated-call__runs">
      <li v-for="run in call.runs" :key="run.name">
        <button class="k-btn k-btn--ghost k-btn--sm mono" type="button" :aria-label="`View run ${run.name} of ${run.agent}`" @click="emit('view-run', run.name)">{{ run.name }}</button>
        <span class="muted">{{ run.agent }}</span>
        <StatusBadge :tone="tone(run.phase)" :status="run.phase" />
      </li>
    </ul>
  </div>
</template>

<style scoped>
.agents-delegated-call {
  display: grid;
  gap: 4px;
  padding: 6px 0;
}
.agents-delegated-call__heading {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0;
  font-weight: 500;
}
.agents-delegated-call__task {
  margin: 0;
  color: var(--color-text-muted, inherit);
  white-space: pre-wrap;
}
.agents-delegated-call__error {
  margin: 0;
  color: var(--color-danger, inherit);
}
.agents-delegated-call__runs {
  display: grid;
  gap: 2px;
  margin: 0;
  padding: 0;
  list-style: none;
}
.agents-delegated-call__runs li {
  display: flex;
  align-items: center;
  gap: 8px;
}
</style>
