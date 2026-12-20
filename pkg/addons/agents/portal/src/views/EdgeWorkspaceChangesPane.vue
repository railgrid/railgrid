<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Copy, GitBranch, RefreshCw, Trash2 } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../api'
import { copyTextToClipboard } from '../threadActions'
import type { SessionWorkspaceGitStatus, WorkspaceGitDiff, WorkspaceGitFile, WorkspaceGitStatus } from '../types'

const props = defineProps<{
  api: ApiClient
  agent: string
  sessionId: string
  refreshToken?: number
}>()

const loading = ref(false)
const diffLoading = ref(false)
const discarding = ref(false)
const error = ref('')
const status = ref<SessionWorkspaceGitStatus | null>(null)
const selectedFolderID = ref('')
const selectedFilePath = ref('')
const scope = ref<'working' | 'staged' | 'branch'>('working')
const diff = ref<WorkspaceGitDiff | null>(null)

const activeFolder = computed<WorkspaceGitStatus | null>(() => {
  const list = status.value?.folders ?? []
  if (!list.length) return null
  return list.find(f => f.folderId === selectedFolderID.value) ?? list[0]
})

const diffLines = computed(() => {
  const raw = diff.value?.unifiedDiff ?? ''
  if (!raw) return []
  return raw.split('\n').map((text, idx) => {
    let cls = 'is-context'
    if (text.startsWith('+++') || text.startsWith('---') || text.startsWith('diff --git')) cls = 'is-meta'
    else if (text.startsWith('@@')) cls = 'is-hunk'
    else if (text.startsWith('+')) cls = 'is-add'
    else if (text.startsWith('-')) cls = 'is-del'
    return { idx, text, cls }
  })
})

async function loadStatus() {
  if (!props.agent || !props.sessionId) return
  loading.value = true
  error.value = ''
  try {
    const res = await props.api.sessionWorkspaceGitStatus(props.agent, props.sessionId)
    status.value = res
    if (res.folders.length && !res.folders.some(f => f.folderId === selectedFolderID.value)) {
      selectedFolderID.value = res.primaryFolderId || res.folders[0].folderId
    }
    const folder = res.folders.find(f => f.folderId === selectedFolderID.value) ?? res.folders[0]
    if (folder) {
      const files = folder.files ?? []
      if (selectedFilePath.value && !files.some(f => f.path === selectedFilePath.value)) {
        selectedFilePath.value = files[0]?.path ?? ''
      } else if (!selectedFilePath.value && files.length) {
        selectedFilePath.value = files[0].path
      }
      await loadDiff()
    } else {
      diff.value = null
    }
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Could not load git status.'
  } finally {
    loading.value = false
  }
}

async function loadDiff() {
  const folder = activeFolder.value
  if (!folder || !props.agent || !props.sessionId) {
    diff.value = null
    return
  }
  diffLoading.value = true
  try {
    diff.value = await props.api.sessionWorkspaceGitDiff(props.agent, props.sessionId, {
      folderId: folder.folderId,
      path: selectedFilePath.value || undefined,
      scope: scope.value,
    })
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Could not load unified diff.'
  } finally {
    diffLoading.value = false
  }
}

function selectFolder(id: string) {
  selectedFolderID.value = id
  const folder = status.value?.folders.find(f => f.folderId === id)
  selectedFilePath.value = folder?.files?.[0]?.path ?? ''
  void loadDiff()
}

function selectFile(file: WorkspaceGitFile) {
  selectedFilePath.value = file.path
  void loadDiff()
}

function setScope(next: 'working' | 'staged' | 'branch') {
  if (scope.value === next) return
  scope.value = next
  void loadDiff()
}

async function copyText(label: string, value: string | undefined) {
  if (!value) return
  const ok = await copyTextToClipboard(value)
  toast(ok ? 'ok' : 'error', ok ? `Copied ${label}.` : `Could not copy ${label}.`)
}

async function discardWorktree() {
  if (!status.value || status.value.mode === 'direct' || status.value.external || discarding.value) return
  const ok = await confirmDialog({
    title: 'Discard managed git worktree?',
    message: 'Removes this thread’s isolated worktree checkout(s) and discards uncommitted changes inside them. Your main repository checkout is untouched.',
    danger: true,
    confirmLabel: 'Discard worktree',
  })
  if (!ok) return
  discarding.value = true
  error.value = ''
  try {
    await props.api.discardSessionWorkspace(props.agent, props.sessionId)
    toast('info', 'Worktree discarded.')
    selectedFilePath.value = ''
    await loadStatus()
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Could not discard worktree.'
  } finally {
    discarding.value = false
  }
}

watch(() => [props.agent, props.sessionId, props.refreshToken], () => {
  void loadStatus()
}, { immediate: true })
</script>

<template>
  <div class="ew-changes" data-edge-workspace-changes>
    <div class="ew-changes__header">
      <div class="ew-changes__meta">
        <span class="ew-changes__mode">{{ status?.external ? 'external' : (status?.mode || 'worktree') }}</span>
        <span v-if="activeFolder?.branch" class="ew-changes__branch mono">
          <GitBranch :size="12" aria-hidden="true" />
          {{ activeFolder.branch }}
        </span>
      </div>
      <div class="ew-changes__actions">
        <button v-if="activeFolder?.branch" type="button" class="k-btn k-btn--ghost" title="Copy branch" @click="copyText('branch', activeFolder?.branch)">
          <Copy :size="12" aria-hidden="true" /> Branch
        </button>
        <button v-if="activeFolder?.path" type="button" class="k-btn k-btn--ghost" title="Copy host path" @click="copyText('path', activeFolder?.path)">
          <Copy :size="12" aria-hidden="true" /> Path
        </button>
        <button type="button" class="k-btn k-btn--ghost" :disabled="loading" @click="loadStatus">
          <RefreshCw :size="12" :class="{ 'k-spin': loading }" aria-hidden="true" /> Refresh
        </button>
        <button
          v-if="status && status.mode !== 'direct' && !status.external && status.workspaceKey"
          type="button"
          class="k-btn k-btn--ghost ew-changes__danger"
          :disabled="discarding"
          @click="discardWorktree"
        >
          <Trash2 :size="12" aria-hidden="true" /> Discard worktree
        </button>
      </div>
    </div>

    <InlineNotification v-if="error" tone="error" :message="error" />

    <div v-if="status && status.folders.length > 1" class="ew-changes__folders">
      <button
        v-for="folder in status.folders"
        :key="folder.folderId"
        type="button"
        class="k-btn k-btn--ghost ew-changes__pill"
        :class="{ 'is-active': activeFolder?.folderId === folder.folderId }"
        @click="selectFolder(folder.folderId)"
      >
        <span>{{ folder.folderId }}</span>
        <span class="ew-changes__count">{{ folder.files?.length ?? 0 }}</span>
      </button>
    </div>

    <div v-if="activeFolder" class="ew-changes__scopes">
      <button type="button" class="k-btn k-btn--ghost" :class="{ 'is-active': scope === 'working' }" @click="setScope('working')">Working tree</button>
      <button type="button" class="k-btn k-btn--ghost" :class="{ 'is-active': scope === 'staged' }" @click="setScope('staged')">Staged</button>
      <button v-if="activeFolder.mode === 'worktree'" type="button" class="k-btn k-btn--ghost" :class="{ 'is-active': scope === 'branch' }" @click="setScope('branch')">Branch vs base</button>
    </div>

    <div v-if="!loading && status && !status.folders.length" class="ew-changes__empty">
      No worktree has been created yet. Send the first message in this thread to check out the repository.
    </div>

    <div v-else-if="activeFolder && activeFolder.clean && scope === 'working'" class="ew-changes__empty">
      Working tree is clean on <code class="mono">{{ activeFolder.branch || 'HEAD' }}</code>.
    </div>

    <div v-else-if="activeFolder" class="ew-changes__body">
      <ul v-if="activeFolder.files?.length" class="ew-changes__files">
        <li v-for="file in activeFolder.files" :key="file.path">
          <button
            type="button"
            class="ew-changes__file"
            :class="{ 'is-active': selectedFilePath === file.path }"
            @click="selectFile(file)"
          >
            <span class="ew-changes__badge" :class="`is-${file.status === '??' ? 'untracked' : file.status.toLowerCase()}`">{{ file.status }}</span>
            <span class="ew-changes__path mono">{{ file.path }}</span>
            <span v-if="!file.binary && (file.additions || file.deletions)" class="ew-changes__stat mono">
              <span v-if="file.additions" class="is-add">+{{ file.additions }}</span>
              <span v-if="file.deletions" class="is-del">-{{ file.deletions }}</span>
            </span>
          </button>
        </li>
      </ul>

      <div class="ew-changes__diff">
        <div v-if="diffLoading" class="ew-changes__empty">Loading diff…</div>
        <div v-else-if="diff?.binary" class="ew-changes__empty">Binary file — diff preview unavailable.</div>
        <div v-else-if="!diffLines.length" class="ew-changes__empty">No diff output for this selection.</div>
        <template v-else>
          <InlineNotification v-if="diff?.truncated" tone="warning" message="Diff output was truncated to keep the preview responsive." />
          <pre class="ew-changes__pre mono"><div v-for="line in diffLines" :key="line.idx" class="ew-changes__line" :class="line.cls">{{ line.text || ' ' }}</div></pre>
        </template>
      </div>
    </div>
  </div>
</template>

<style scoped>
.ew-changes { display: flex; flex-direction: column; gap: 10px; padding: 12px; height: 100%; overflow: auto; }
.ew-changes__header { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; gap: 8px; }
.ew-changes__meta, .ew-changes__actions, .ew-changes__folders, .ew-changes__scopes { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; }
.ew-changes__mode { font-size: 11px; text-transform: uppercase; letter-spacing: .06em; padding: 2px 6px; border-radius: 4px; background: var(--color-surface-hover); color: var(--color-text-secondary); }
.ew-changes__branch { display: inline-flex; align-items: center; gap: 4px; font-size: 12px; color: var(--color-text-primary); }
.ew-changes__danger { color: var(--color-danger); }
.ew-changes__pill.is-active, .ew-changes__scopes .is-active { background: var(--color-accent-subtle); color: var(--color-accent); }
.ew-changes__count { font-size: 10px; padding: 0 5px; border-radius: 999px; background: var(--color-surface-hover); }
.ew-changes__body { display: flex; flex-direction: column; gap: 10px; min-height: 0; flex: 1; }
.ew-changes__files { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 2px; max-height: 180px; overflow-y: auto; border: 1px solid var(--color-border-subtle); border-radius: 6px; }
.ew-changes__file { width: 100%; display: flex; align-items: center; gap: 8px; padding: 6px 8px; background: transparent; border: 0; cursor: pointer; text-align: left; color: var(--color-text-primary); font-size: 12px; }
.ew-changes__file:hover { background: var(--color-surface-hover); }
.ew-changes__file.is-active { background: var(--color-accent-subtle); }
.ew-changes__badge { font-size: 10px; font-weight: 600; min-width: 22px; text-align: center; border-radius: 3px; padding: 1px 4px; background: var(--color-surface-hover); }
.ew-changes__badge.is-m { color: var(--color-warning); }
.ew-changes__badge.is-a, .ew-changes__badge.is-untracked { color: var(--color-success); }
.ew-changes__badge.is-d { color: var(--color-danger); }
.ew-changes__path { flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.ew-changes__stat { display: inline-flex; gap: 4px; font-size: 11px; }
.ew-changes__stat .is-add { color: var(--color-success); }
.ew-changes__stat .is-del { color: var(--color-danger); }
.ew-changes__diff { flex: 1; min-height: 120px; overflow: auto; border: 1px solid var(--color-border-subtle); border-radius: 6px; background: var(--color-surface-overlay, var(--color-surface)); }
.ew-changes__pre { margin: 0; font-size: 11.5px; line-height: 1.5; }
.ew-changes__line { padding: 0 10px; white-space: pre; }
.ew-changes__line.is-add { background: color-mix(in srgb, var(--color-success) 14%, transparent); }
.ew-changes__line.is-del { background: color-mix(in srgb, var(--color-danger) 14%, transparent); }
.ew-changes__line.is-hunk { color: var(--color-accent); background: color-mix(in srgb, var(--color-accent) 10%, transparent); }
.ew-changes__line.is-meta { color: var(--color-text-muted); font-weight: 600; }
.ew-changes__empty { padding: 18px; color: var(--color-text-secondary); font-size: 12px; text-align: center; }
.mono { font-family: var(--font-mono, ui-monospace, monospace); }
</style>
