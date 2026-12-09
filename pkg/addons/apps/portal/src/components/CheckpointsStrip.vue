<script setup lang="ts">
// The project's checkpoints (the `checkpoints` verb): the gates between the
// project and production, as v1's CheckpointChip shows them. A chip with a
// remediation is a button; one with an action URL opens it, one for a page
// of this add-on asks the workspace to open that tab.
import { onBeforeUnmount, ref, watch } from 'vue'
import { Loader2, RefreshCw } from 'lucide-vue-next'
import { api } from '../api'
import { errorText } from '../format'
import CheckpointChip from './CheckpointChip.vue'
import type { Project, ProjectCheckpoint, RailgridContext } from '../types'

const props = defineProps<{ ctx: RailgridContext; project: Project; refreshKey?: number }>()
const emit = defineEmits<{ remediate: [checkpoint: ProjectCheckpoint] }>()

const items = ref<ProjectCheckpoint[]>([])
const loading = ref(false)
const error = ref<string | null>(null)
let serial = 0
let unmounted = false

async function load() {
  const current = ++serial
  loading.value = true
  try {
    const result = await api.getCheckpoints(props.ctx, props.project.name)
    if (current !== serial || unmounted) return
    items.value = result?.items ?? []
    error.value = null
  } catch (e) {
    if (current !== serial || unmounted) return
    error.value = errorText(e, 'Checkpoints are unavailable.')
  } finally {
    if (current === serial) loading.value = false
  }
}

function act(checkpoint: ProjectCheckpoint) {
  const url = checkpoint.remediation?.actionUrl
  if (url && /^https?:\/\//.test(url)) {
    window.open(url, '_blank', 'noopener')
    return
  }
  emit('remediate', checkpoint)
}

watch([() => props.project.name, () => props.project.uid, () => props.refreshKey] as const, () => { void load() }, { immediate: true })
onBeforeUnmount(() => { unmounted = true })
</script>

<template>
  <section class="grid gap-2" aria-label="Path to production" :aria-busy="loading">
    <div class="flex items-center justify-between gap-2">
      <h3 class="text-[11px] font-semibold uppercase tracking-wide text-text-secondary">Path to production</h3>
      <button type="button" class="k-icon-action app-studio-touch-target" :disabled="loading" aria-label="Refresh checkpoints" data-k-tip="Refresh checkpoints" @click="load">
        <Loader2 v-if="loading" class="h-3.5 w-3.5 animate-spin" :stroke-width="1.75" aria-hidden="true" />
        <RefreshCw v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </div>
    <div v-if="items.length" class="flex flex-wrap gap-1.5">
      <CheckpointChip v-for="checkpoint in items" :key="checkpoint.key" :checkpoint="checkpoint" @act="act" />
    </div>
    <ul v-if="items.some((item) => item.state !== 'done' && item.reason)" class="grid gap-1 text-[12px] text-text-secondary">
      <li v-for="checkpoint in items.filter((item) => item.state !== 'done' && item.reason)" :key="`reason:${checkpoint.key}`">
        <span class="font-medium text-text-primary">{{ checkpoint.label }}</span> · {{ checkpoint.reason }}
      </li>
    </ul>
    <p v-else-if="!loading && !error && !items.length" class="text-[12px] text-text-muted">No checkpoints reported.</p>
    <p v-if="error" class="text-[12px] text-danger" role="alert">{{ error }}</p>
  </section>
</template>
