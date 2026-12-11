<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ExternalLink, GitBranch, Loader2, RefreshCw, RotateCcw } from 'lucide-vue-next'
import AITimestamp from '@portal/agentkit/AITimestamp.vue'
import AIWorkbenchPane from '@portal/agentkit/AIWorkbenchPane.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../../api'
import {
  getProjectCheckpoints,
  getProjectView,
  restoreProjectCheckpoint,
  type ProjectCommit,
} from '../../projectsApi'
import AgentsWorkbenchSection from '../AgentsWorkbenchSection.vue'

const props = defineProps<{ api: ApiClient; projectName: string; active?: boolean; refreshTick?: number }>()
const emit = defineEmits<{ restored: [] }>()

const loading = ref(false)
const restoringSHA = ref('')
const error = ref('')
const rawCommits = ref<ProjectCommit[]>([])
const sourceRevision = ref(0)
const repoRef = ref('')
const repoBranch = ref('')

let loadSerial = 0

function commitTimestamp(commit: ProjectCommit): string {
  return commit.completedAt || commit.committedAt || commit.createdAt || ''
}

const commits = computed(() => {
  return [...rawCommits.value].sort((a, b) => {
    const ta = Date.parse(commitTimestamp(a))
    const tb = Date.parse(commitTimestamp(b))
    if (Number.isFinite(ta) && Number.isFinite(tb) && ta !== tb) return tb - ta
    return 0
  })
})

function shortSHA(commit: ProjectCommit): string {
  const raw = (commit.shortSHA || commit.commitSHA || '').trim()
  return raw ? raw.slice(0, 7) : 'head'
}

async function load(): Promise<void> {
  if (!props.projectName) return
  const targetProject = props.projectName
  const serial = ++loadSerial
  loading.value = true
  error.value = ''

  try {
    const view = await getProjectView(props.api.ctx, targetProject)
    if (serial !== loadSerial || props.projectName !== targetProject) return
    repoRef.value = view.repository?.ref ?? ''
    repoBranch.value = view.repository?.branch ?? ''
    sourceRevision.value = view.sourceRevision ?? 0

    const viewCommits = view.repository?.commits ?? []
    if (viewCommits.length > 0) {
      rawCommits.value = viewCommits
      return
    }

    const cp = await getProjectCheckpoints(props.api.ctx, targetProject).catch(() => null)
    if (serial !== loadSerial || props.projectName !== targetProject) return
    rawCommits.value = cp?.commits ?? []
    if (cp && typeof cp.sourceRevision === 'number') {
      sourceRevision.value = cp.sourceRevision
    }
  } catch (err) {
    if (serial !== loadSerial || props.projectName !== targetProject) return
    error.value = err instanceof Error ? err.message : 'Git history unavailable.'
  } finally {
    if (serial === loadSerial && props.projectName === targetProject) {
      loading.value = false
    }
  }
}

async function restore(commit: ProjectCommit): Promise<void> {
  const sha = commit.commitSHA?.trim() || ''
  const targetProject = props.projectName
  const targetRev = sourceRevision.value
  if (!sha || !targetProject || restoringSHA.value) return
  const ok = await confirmDialog({
    title: 'Restore project files?',
    message: `Replace working workspace files in ${targetProject} with commit ${sha.slice(0, 7)}.`,
    confirmLabel: 'Restore checkpoint',
    danger: true,
  })
  if (!ok || props.projectName !== targetProject) return
  restoringSHA.value = sha
  try {
    await restoreProjectCheckpoint(props.api.ctx, targetProject, sha, targetRev)
    toast('ok', `Restored workspace to ${sha.slice(0, 7)}.`)
    if (props.projectName === targetProject) {
      emit('restored')
      await load()
    }
  } catch (err) {
    toast('error', err instanceof Error ? err.message : 'Could not restore checkpoint.')
  } finally {
    restoringSHA.value = ''
  }
}

watch(() => props.projectName, () => {
  loadSerial++
  loading.value = false
  error.value = ''
  rawCommits.value = []
  sourceRevision.value = 0
  repoRef.value = ''
  repoBranch.value = ''
})

watch([() => props.projectName, () => props.active, () => props.refreshTick], ([name, active]) => {
  if (name && active) void load()
}, { immediate: true })
</script>

<template>
  <AIWorkbenchPane
    title="History"
    description="Review Git commit checkpoints and restore workspace files to an earlier state."
  >
    <template #actions>
      <button
        type="button"
        class="k-btn k-btn--ghost"
        :disabled="loading"
        aria-label="Refresh history"
        @click="load"
      >
        <RefreshCw :size="14" :class="{ 'k-spin': loading }" :stroke-width="1.75" aria-hidden="true" />
        <span>{{ loading ? 'Refreshing…' : 'Refresh' }}</span>
      </button>
    </template>

    <InlineNotification
      v-if="error"
      tone="warning"
      title="Commit history unavailable"
      :message="error"
      action-label="Retry"
      @action="load"
    />

    <div v-else-if="loading && commits.length === 0" class="agents-project-state">
      <Loader2 class="k-spin" :size="18" aria-hidden="true" />
      <span>Loading commit checkpoints…</span>
    </div>

    <div v-else-if="commits.length === 0" class="agents-project-state">
      <span>No commits recorded yet for {{ projectName }}.</span>
    </div>

    <AgentsWorkbenchSection
      v-else
      :title="`Checkpoints (${commits.length})`"
      :description="repoRef ? `Tracking ${repoRef}${repoBranch ? ` on ${repoBranch}` : ''}` : undefined"
    >
      <ol class="agents-history-timeline">
        <li
          v-for="(commit, index) in commits"
          :key="commit.commitSHA || commit.name || index"
          class="agents-history-item"
          :class="{ 'is-head': index === 0 }"
        >
          <span class="agents-history-item__dot" aria-hidden="true" />
          <div class="agents-history-item__body">
            <div class="agents-history-item__top">
              <div class="agents-history-item__title">{{ commit.message || 'Workspace checkpoint' }}</div>
              <StatusBadge v-if="index === 0" status="HEAD" tone="success" />
              <button
                v-else-if="commit.commitSHA"
                type="button"
                class="k-btn k-btn--ghost k-btn--sm"
                :disabled="!!restoringSHA"
                @click="restore(commit)"
              >
                <Loader2 v-if="restoringSHA === commit.commitSHA" class="k-spin" :size="13" aria-hidden="true" />
                <RotateCcw v-else :size="13" :stroke-width="1.75" aria-hidden="true" />
                <span>{{ restoringSHA === commit.commitSHA ? 'Restoring…' : 'Restore' }}</span>
              </button>
            </div>
            <div class="agents-history-item__meta">
              <a
                v-if="commit.commitURL"
                :href="commit.commitURL"
                target="_blank"
                rel="noopener noreferrer"
                class="agents-history-item__sha"
              >
                <code>{{ shortSHA(commit) }}</code>
                <ExternalLink :size="11" aria-hidden="true" />
              </a>
              <code v-else>{{ shortSHA(commit) }}</code>
              <span v-if="commit.branch" class="agents-history-item__branch">
                <GitBranch :size="11" aria-hidden="true" />
                <span>{{ commit.branch }}</span>
              </span>
              <span v-if="typeof commit.fileCount === 'number' && commit.fileCount > 0">
                {{ commit.fileCount }} {{ commit.fileCount === 1 ? 'file' : 'files' }}
              </span>
              <span v-if="commit.author">{{ commit.author }}</span>
              <AITimestamp v-if="commitTimestamp(commit)" :value="commitTimestamp(commit)" />
            </div>
          </div>
        </li>
      </ol>
    </AgentsWorkbenchSection>
  </AIWorkbenchPane>
</template>
