<script setup lang="ts">
// The workbench's History tab: v1's ProjectHistory (the repository's commit
// list, its selection, and restoring the working copy to one commit with
// restore-workspace, fenced by the source revision the page read).
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { api } from '../api'
import ProjectHistory from '../ProjectHistory.vue'
import { errorText } from '../format'
import { reconcileHistorySelection, repositoryCommitSelectable, selectedHistoryCommit } from '../sourceHistory'
import type { Project, RailgridContext } from '../types'

const props = defineProps<{ ctx: RailgridContext; project: Project; assistantBusy?: boolean }>()
const emit = defineEmits<{ refreshed: [project: Project]; 'open-settings': []; restored: [] }>()

const selectedCommitSHA = ref('')
const refreshing = ref(false)
const restoreBusy = ref(false)
const error = ref<string | null>(null)
const feedback = ref<string | null>(null)
let refreshSerial = 0
let restoreSerial = 0
let unmounted = false

onBeforeUnmount(() => {
  unmounted = true
  refreshSerial += 1
  restoreSerial += 1
})

watch([() => props.project.name, () => props.project.uid] as const, () => {
  refreshSerial += 1
  restoreSerial += 1
  selectedCommitSHA.value = ''
  refreshing.value = false
  restoreBusy.value = false
  error.value = null
  feedback.value = null
})

const commits = computed(() => props.project.repository?.commits ?? [])
const selectedEntry = computed(() => selectedHistoryCommit(commits.value, selectedCommitSHA.value))
const restoreDisabledReason = computed(() => {
  if (restoreBusy.value) return 'Project files are being restored.'
  if (refreshing.value) return 'Wait for Git history to finish refreshing before restoring project files.'
  if (props.assistantBusy) return 'Wait for or stop the active assistant run before restoring project files.'
  if (!props.project.repository?.ref) return 'Connect a Git repository before restoring project files.'
  if (!props.project.sourceRevision) return 'Refresh History before restoring project files.'
  if (!selectedEntry.value || !repositoryCommitSelectable(selectedEntry.value)) return 'Select a successful commit to restore.'
  return ''
})

watch(commits, (next) => { selectedCommitSHA.value = reconcileHistorySelection(selectedCommitSHA.value, next) }, { immediate: true })

async function refresh() {
  const name = props.project.name
  if (refreshing.value || restoreBusy.value) return
  const current = ++refreshSerial
  refreshing.value = true
  error.value = null
  try {
    const project = await api.getProject(props.ctx, name)
    if (current !== refreshSerial || unmounted || name !== props.project.name) return
    emit('refreshed', project)
  } catch (e) {
    if (current === refreshSerial && !unmounted && name === props.project.name) error.value = errorText(e)
  } finally {
    if (current === refreshSerial && !unmounted) refreshing.value = false
  }
}

async function restore() {
  const name = props.project.name
  const commit = selectedEntry.value
  const commitSHA = commit?.commitSHA?.trim() ?? ''
  const expectedSourceRevision = props.project.sourceRevision ?? 0
  if (!repositoryCommitSelectable(commit) || !commitSHA || !expectedSourceRevision || restoreDisabledReason.value) return
  const confirmed = await confirmDialog({
    title: 'Restore project files?',
    message: `This replaces the current project files with commit ${commitSHA.slice(0, 7)}. Files added since that commit and uncommitted workspace changes will be removed. Git history and production are unchanged.`,
    confirmLabel: 'Restore files',
    danger: true,
  })
  if (!confirmed || unmounted || name !== props.project.name) return
  const current = ++restoreSerial
  restoreBusy.value = true
  error.value = null
  feedback.value = null
  let restored = false
  try {
    const result = await api.restoreWorkspace(props.ctx, name, commitSHA, expectedSourceRevision)
    if (current !== restoreSerial || unmounted || name !== props.project.name) return
    const written = result.written?.length ?? 0
    const deleted = result.deleted?.length ?? 0
    const restoredSHA = result.commitSHA?.trim() || commitSHA
    feedback.value = `Restored project files to ${restoredSHA.slice(0, 7)}: ${written} written, ${deleted} removed. Development sync is queued.`
    emit('restored')
    restored = true
  } catch (e) {
    if (current === restoreSerial && !unmounted && name === props.project.name) error.value = errorText(e)
  } finally {
    if (current === restoreSerial) restoreBusy.value = false
  }
  if (restored && !unmounted && name === props.project.name) void refresh()
}
</script>

<template>
  <section tabindex="-1" aria-label="History" class="grid gap-3 outline-none">
    <ProjectHistory
      :repository-ref="project.repository?.ref"
      :repository-status="project.repository?.status"
      :repository-message="project.repository?.message"
      :commits="commits"
      :selected-commit="selectedCommitSHA"
      :refreshing="refreshing"
      :restore-busy="restoreBusy"
      :restore-disabled="Boolean(restoreDisabledReason)"
      :restore-disabled-reason="restoreDisabledReason"
      :error="error || project.repository?.commitsError || null"
      :feedback="feedback"
      @select="selectedCommitSHA = $event"
      @refresh="refresh"
      @restore="restore"
    >
      <template #connect>
        <button type="button" class="k-btn k-btn--ghost justify-self-start" @click="emit('open-settings')">Connect Git in project settings</button>
      </template>
    </ProjectHistory>
  </section>
</template>
