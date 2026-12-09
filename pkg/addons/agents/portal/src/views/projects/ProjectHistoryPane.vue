<script setup lang="ts">
import { ref, watch } from 'vue'
import { History, Loader2, RefreshCw, RotateCcw } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../../api'
import { getProjectCheckpoints, restoreProjectCheckpoint, type ProjectCommit } from '../../projectsApi'

const props = defineProps<{ api: ApiClient; projectName: string; active?: boolean; refreshTick?: number }>()

const loading = ref(false)
const restoringSHA = ref('')
const error = ref('')
const commits = ref<ProjectCommit[]>([])
const sourceRevision = ref(0)

async function load(): Promise<void> {
  if (!props.projectName) return
  loading.value = true
  error.value = ''
  try {
    const res = await getProjectCheckpoints(props.api.ctx, props.projectName)
    commits.value = res.commits ?? []
    sourceRevision.value = res.sourceRevision ?? 0
  } catch (err) {
    error.value = err instanceof Error ? err.message : 'Git history unavailable.'
  } finally {
    loading.value = false
  }
}

async function restore(commit: ProjectCommit): Promise<void> {
  const sha = commit.commitSHA?.trim() || ''
  if (!sha || restoringSHA.value) return
  const ok = await confirmDialog({
    title: 'Restore project files?',
    message: `Replace working workspace files in ${props.projectName} with commit ${sha.slice(0, 7)}.`,
    confirmLabel: 'Restore checkpoint',
    danger: true,
  })
  if (!ok) return
  restoringSHA.value = sha
  try {
    await restoreProjectCheckpoint(props.api.ctx, props.projectName, sha, sourceRevision.value)
    toast('ok', `Restored workspace to ${sha.slice(0, 7)}.`)
    await load()
  } catch (err) {
    toast('error', err instanceof Error ? err.message : 'Could not restore checkpoint.')
  } finally {
    restoringSHA.value = ''
  }
}

watch([() => props.projectName, () => props.active, () => props.refreshTick], ([name, active]) => {
  if (name && active) void load()
}, { immediate: true })
</script>

<template>
  <div class="agents-project-pane">
    <div class="agents-project-toolbar">
      <div class="agents-project-toolbar__url">
        <History :size="14" :stroke-width="1.75" aria-hidden="true" />
        <span>Commit checkpoints ({{ commits.length }})</span>
      </div>
      <button type="button" class="k-icon-action" :disabled="loading" title="Refresh history" aria-label="Refresh history" @click="load">
        <RefreshCw :size="14" :class="{ 'k-spin': loading }" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </div>

    <div class="agents-project-pane__scroll">
      <InlineNotification v-if="error" tone="warning" title="Commit history unavailable" :message="error" action-label="Retry" @action="load" />
      <div v-else-if="loading && commits.length === 0" class="agents-project-state">
        <Loader2 class="k-spin" :size="18" aria-hidden="true" />
        <span>Loading commit checkpoints…</span>
      </div>
      <div v-else-if="commits.length === 0" class="agents-project-state">
        <span>No commits recorded yet for {{ projectName }}.</span>
      </div>
      <div v-else class="agents-project-cards">
        <div v-for="(commit, index) in commits" :key="commit.commitSHA || index" class="k-card agents-commit-row">
          <div class="agents-commit-row__info">
            <div class="agents-commit-row__msg">{{ commit.message || 'Workspace checkpoint' }}</div>
            <div class="agents-commit-row__meta">
              <code>{{ (commit.commitSHA || '').slice(0, 7) || 'head' }}</code>
              <span v-if="commit.author">· {{ commit.author }}</span>
              <span v-if="commit.committedAt">· {{ commit.committedAt }}</span>
            </div>
          </div>
          <StatusBadge v-if="index === 0" status="HEAD" tone="success" />
          <button
            v-else
            type="button"
            class="k-btn k-btn--secondary"
            :disabled="!!restoringSHA"
            @click="restore(commit)"
          >
            <RotateCcw :size="13" :stroke-width="1.75" aria-hidden="true" />
            {{ restoringSHA === commit.commitSHA ? 'Restoring…' : 'Restore' }}
          </button>
        </div>
      </div>
    </div>
  </div>
</template>
