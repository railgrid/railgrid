<script setup lang="ts">
// A run's place in a delegation: the agent (and run, or chat) that handed it
// over, and the runs it handed over itself, each a link. v1's parent cell and
// child runs on the run page.
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { computed, ref, watch } from 'vue'
import { R, type ApiClient } from '../api'
import type { Route } from '../routes'
import type { Run } from '../types'
import { childRunsOf, RUN_PARENT_RUN_LABEL } from './lineage'

const props = defineProps<{ api: ApiClient; run: Run }>()
const emit = defineEmits<{ navigate: [route: Route] }>()

const parent = computed(() => props.run.spec.parentRunRef)
const children = ref<Run[]>([])
const childrenError = ref('')

watch(() => [props.run.metadata.name, props.run.status?.phase], async () => {
  const name = props.run.metadata.name
  try {
    const items = await props.api.kube.listAll(R.runs, { labelSelector: `${RUN_PARENT_RUN_LABEL}=${name.slice(0, 63).replace(/[-.]+$/, '')}` }) as unknown as Run[]
    if (name === props.run.metadata.name) {
      children.value = childRunsOf(name, items)
      childrenError.value = ''
    }
  } catch (cause) {
    childrenError.value = (cause as Error).message
  }
}, { immediate: true })
</script>

<template>
  <section v-if="parent || children.length || childrenError" class="agents-run-inspector-section" aria-labelledby="agents-run-lineage-heading" data-run-lineage>
    <h2 id="agents-run-lineage-heading" class="agents-run-inspector-heading">Delegation</h2>
    <div class="agents-runmeta">
      <div v-if="parent" class="agents-runmeta-cell">
        <span class="agents-runmeta-k">Handed over by</span>
        <span class="agents-runmeta-v">
          <button class="k-dashboard-action" type="button" @click="emit('navigate', { kind: 'agent', name: parent.agentRef, tab: 'chat' })">{{ parent.agentRef }}</button>
          <template v-if="parent.name">
            · run <button class="k-dashboard-action mono" type="button" data-parent-run @click="emit('navigate', { kind: 'run', id: parent.name })">{{ parent.name }}</button>
          </template>
          <span v-else class="muted"> · in a chat</span>
        </span>
      </div>
      <div v-for="child in children" :key="child.metadata.name" class="agents-runmeta-cell" data-child-run>
        <span class="agents-runmeta-k">Delegated to {{ child.spec.agentRef }}</span>
        <span class="agents-runmeta-v">
          <button class="k-dashboard-action mono" type="button" @click="emit('navigate', { kind: 'run', id: child.metadata.name })">{{ child.metadata.name }}</button>
          <StatusBadge :status="child.status?.phase || 'Pending'" />
        </span>
      </div>
      <p v-if="childrenError" class="agents-hint">Could not list the runs it handed over: {{ childrenError }}</p>
    </div>
  </section>
</template>
