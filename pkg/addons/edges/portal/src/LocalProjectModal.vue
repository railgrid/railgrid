<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ArrowUp, Folder, FolderGit2, FolderPlus, Loader2, Plus, Trash2, X } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { browseEdgeFolders, patchEdge, type BrowseEntry, type FolderBrowseResponse } from './api'
import type { EdgeFolderSetSpec, EdgeFolderSpec, EdgeKind, EdgesContext } from './types'

interface DraftDirectory {
  id: string
  displayName: string
  path: string
  allowDirect: boolean
  description?: string
}

const props = defineProps<{
  open: boolean
  ctx: EdgesContext
  kind: EdgeKind
  edgeName: string
  readyHarness?: string
  allowedFolderRootsConfigured: boolean
  existingFolders: readonly EdgeFolderSpec[]
  existingFolderSets: readonly EdgeFolderSetSpec[]
  editingProject?: {
    kind: 'set' | 'folder'
    id: string
    displayName: string
    folderIds: string[]
  } | null
}>()

const emit = defineEmits<{
  close: []
  saved: []
}>()

const projectName = ref('')
const dirs = ref<DraftDirectory[]>([])
const manualPath = ref('')
const saving = ref(false)
const formError = ref('')

const browseLoading = ref(false)
const browseError = ref('')
const browseState = ref<FolderBrowseResponse | null>(null)

const canBrowse = computed(() => props.allowedFolderRootsConfigured && Boolean(props.readyHarness))

function deriveSlug(rawPath: string): string {
  const trimmed = rawPath.trim().replace(/\/+$/, '')
  const base = trimmed.split('/').pop() ?? ''
  return base
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, '-')
    .replace(/^[^a-z0-9]+|[-_.]+$/g, '')
    .slice(0, 62)
}

async function loadBrowse(targetPath?: string) {
  if (!props.open || !props.readyHarness) return
  browseLoading.value = true
  browseError.value = ''
  try {
    browseState.value = await browseEdgeFolders(props.ctx, props.kind, props.edgeName, props.readyHarness, targetPath)
  } catch (e) {
    browseError.value = e instanceof Error ? e.message : 'Host directory browser is unavailable. You can still enter an absolute path below.'
    browseState.value = null
  } finally {
    browseLoading.value = false
  }
}

function addDirectory(rawPath: string) {
  const path = rawPath.trim()
  if (!path.startsWith('/')) {
    formError.value = 'Directory path must be an absolute path on the edge host.'
    return
  }
  if (dirs.value.some(d => d.path === path)) {
    formError.value = ''
    return
  }
  const existing = props.existingFolders.find(f => f.path === path)
  const baseSlug = deriveSlug(path) || 'project'
  let id = existing?.id ?? baseSlug
  if (!existing) {
    const used = new Set([...props.existingFolders.map(f => f.id), ...dirs.value.map(d => d.id)])
    if (used.has(id)) {
      let n = 2
      while (used.has(`${baseSlug}-${n}`)) n++
      id = `${baseSlug}-${n}`
    }
  }
  dirs.value = [
    ...dirs.value,
    {
      id,
      displayName: existing?.displayName || deriveSlug(path) || id,
      path,
      allowDirect: Boolean(existing?.allowDirect),
      ...(existing?.description ? { description: existing.description } : {}),
    },
  ]
  if (dirs.value.length > 1 && !projectName.value.trim()) {
    projectName.value = dirs.value.map(d => d.displayName || d.id).join(' + ')
  }
  manualPath.value = ''
  formError.value = ''
}

function addEntry(entry: BrowseEntry) {
  addDirectory(entry.path)
}

function addManualPath() {
  if (!manualPath.value.trim()) return
  addDirectory(manualPath.value)
}

function removeDir(path: string) {
  dirs.value = dirs.value.filter(d => d.path !== path)
}

function browseUp() {
  if (!browseState.value) return
  if (browseState.value.parent) {
    void loadBrowse(browseState.value.parent)
  } else if (browseState.value.roots.length > 1 && browseState.value.path) {
    void loadBrowse('')
  }
}

async function save() {
  if (saving.value) return
  if (manualPath.value.trim()) {
    addManualPath()
    if (formError.value) return
  }
  if (!dirs.value.length) {
    formError.value = 'Add at least one directory to save a local project.'
    return
  }
  for (const d of dirs.value) {
    if (!/^[a-z0-9][a-z0-9._-]{0,62}$/.test(d.id.trim())) {
      formError.value = `Folder ID "${d.id}" must start with a lowercase letter or digit and contain only a-z, 0-9, ., _, or -.`
      return
    }
    if (!d.path.trim().startsWith('/')) {
      formError.value = `Path "${d.path}" must be an absolute path on the edge host.`
      return
    }
  }

  saving.value = true
  formError.value = ''
  try {
    const nextFolders: EdgeFolderSpec[] = [...props.existingFolders]
    const resolvedIDs: string[] = []
    for (const d of dirs.value) {
      const id = d.id.trim()
      const idx = nextFolders.findIndex(f => f.id === id)
      const entry: EdgeFolderSpec = {
        id,
        path: d.path.trim(),
        defaultMode: idx >= 0 && nextFolders[idx].defaultMode === 'direct' && d.allowDirect ? 'direct' : 'worktree',
        allowDirect: d.allowDirect,
        ...(d.displayName.trim() ? { displayName: d.displayName.trim() } : {}),
        ...(d.description?.trim() ? { description: d.description.trim() } : {}),
      }
      if (idx >= 0) nextFolders[idx] = entry
      else nextFolders.push(entry)
      resolvedIDs.push(id)
    }

    let nextSets = [...props.existingFolderSets]
    if (resolvedIDs.length > 1) {
      const displayName = projectName.value.trim() || dirs.value.map(d => d.displayName || d.id).join(' + ')
      let setID = props.editingProject?.kind === 'set' ? props.editingProject.id : (deriveSlug(displayName) || `${resolvedIDs[0]}-set`)
      if (props.editingProject?.kind !== 'set') {
        const usedSetIDs = new Set(nextSets.map(s => s.id))
        if (usedSetIDs.has(setID)) {
          const base = setID
          let n = 2
          while (usedSetIDs.has(`${base}-${n}`)) n++
          setID = `${base}-${n}`
        }
      }
      const setEntry: EdgeFolderSetSpec = {
        id: setID,
        displayName,
        primaryFolderId: resolvedIDs[0],
        additionalFolderIds: resolvedIDs.slice(1),
      }
      nextSets = [...nextSets.filter(s => s.id !== setID), setEntry]
    } else if (props.editingProject?.kind === 'set') {
      nextSets = nextSets.filter(s => s.id !== props.editingProject!.id)
    }

    await patchEdge(props.ctx, props.kind, props.edgeName, {
      spec: {
        folders: nextFolders.length ? nextFolders : null,
        folderSets: nextSets.length ? nextSets : null,
      },
    })
    emit('saved')
    emit('close')
  } catch (e) {
    formError.value = e instanceof Error ? e.message : 'Could not save local project.'
  } finally {
    saving.value = false
  }
}

function onKeydown(e: KeyboardEvent) {
  if (props.open && e.key === 'Escape') {
    e.stopPropagation()
    emit('close')
  }
}

watch(() => props.open, (isOpen) => {
  if (!isOpen) return
  formError.value = ''
  manualPath.value = ''
  if (props.editingProject) {
    projectName.value = props.editingProject.displayName
    dirs.value = props.editingProject.folderIds
      .map(id => props.existingFolders.find(f => f.id === id))
      .filter((f): f is EdgeFolderSpec => Boolean(f))
      .map(f => ({
        id: f.id,
        displayName: f.displayName ?? '',
        path: f.path,
        allowDirect: Boolean(f.allowDirect),
        ...(f.description ? { description: f.description } : {}),
      }))
  } else {
    projectName.value = ''
    dirs.value = []
  }
  if (canBrowse.value) {
    void loadBrowse()
  } else {
    browseState.value = null
    browseError.value = ''
  }
}, { immediate: true })

onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
</script>

<template>
  <div v-if="open" class="lp-modal-backdrop" role="dialog" aria-modal="true" :aria-label="editingProject ? 'Edit local project' : 'New local project'" @click.self="emit('close')">
    <div class="lp-modal">
      <header class="lp-modal__header">
        <div>
          <h2 class="lp-modal__title">{{ editingProject ? 'Edit local project' : 'New local project' }} on <span class="mono">{{ edgeName }}</span></h2>
          <p class="lp-modal__sub">Pick 1 or more directories on this host to expose together as a single local project.</p>
        </div>
        <button type="button" class="k-btn k-btn--ghost lp-icon-btn" aria-label="Close" @click="emit('close')">
          <X :size="15" aria-hidden="true" />
        </button>
      </header>

      <div class="lp-modal__body">
        <InlineNotification v-if="formError" tone="error" :message="formError" />
        <InlineNotification
          v-if="!allowedFolderRootsConfigured"
          tone="warning"
          title="Local folders disabled on this agent"
          message="Start railgrid-agent with --allowed-folder-roots=/path/to/repos to admit local directories."
        />

        <div v-if="canBrowse" class="lp-browser">
          <div class="lp-browser__bar">
            <button
              type="button"
              class="k-btn k-btn--ghost lp-browser__up"
              :disabled="browseLoading || (!browseState?.parent && !((browseState?.roots.length ?? 0) > 1 && browseState?.path))"
              title="Up one directory"
              @click="browseUp"
            >
              <ArrowUp :size="13" aria-hidden="true" />
            </button>
            <span class="lp-browser__path mono">{{ browseState?.path || 'Allowed roots' }}</span>
            <button v-if="browseState?.path" type="button" class="k-btn k-btn--ghost lp-browser__use" @click="addDirectory(browseState.path)">
              <Plus :size="12" aria-hidden="true" /> Add this folder
            </button>
          </div>
          <InlineNotification v-if="browseError" tone="warning" :message="browseError" />
          <div v-else-if="browseLoading" class="lp-browser__empty">
            <Loader2 :size="14" class="k-spin" aria-hidden="true" /> Loading directories…
          </div>
          <div v-else-if="!browseState?.entries.length" class="lp-browser__empty">
            No subdirectories found here.
          </div>
          <ul v-else class="lp-browser__list">
            <li v-for="entry in browseState.entries" :key="entry.path" class="lp-browser__row">
              <button type="button" class="lp-browser__nav" @click="loadBrowse(entry.path)">
                <FolderGit2 v-if="entry.isGitRepo" :size="14" class="lp-git-icon" aria-hidden="true" />
                <Folder v-else :size="14" aria-hidden="true" />
                <span class="lp-browser__name">{{ entry.name }}</span>
                <span v-if="entry.isGitRepo" class="lp-tag">git</span>
              </button>
              <button type="button" class="k-btn k-btn--ghost lp-browser__add" :disabled="dirs.some(d => d.path === entry.path)" @click="addEntry(entry)">
                {{ dirs.some(d => d.path === entry.path) ? 'Added' : 'Add' }}
              </button>
            </li>
          </ul>
        </div>

        <div class="lp-manual">
          <input v-model="manualPath" type="text" class="k-input mono lp-manual__input" placeholder="/path/to/repo (manual absolute path)" @keydown.enter.prevent="addManualPath" />
          <button type="button" class="k-btn k-btn--ghost" @click="addManualPath">
            <FolderPlus :size="13" aria-hidden="true" /> Add path
          </button>
        </div>

        <div v-if="dirs.length" class="lp-selected">
          <label v-if="dirs.length > 1" class="lp-field">
            <span class="lp-label">Local project name</span>
            <input v-model="projectName" type="text" class="k-input" placeholder="e.g. Railgrid + Providers" />
          </label>
          <div class="lp-label">Directories ({{ dirs.length }})</div>
          <div v-for="d in dirs" :key="d.path" class="lp-dir-card">
            <div class="lp-dir-card__head">
              <input v-model="d.displayName" type="text" class="k-input lp-dir-card__name" placeholder="Display name" />
              <span class="lp-dir-card__slug mono">{{ d.id }}</span>
              <button type="button" class="k-btn k-btn--ghost lp-icon-btn" aria-label="Remove directory" @click="removeDir(d.path)">
                <Trash2 :size="13" aria-hidden="true" />
              </button>
            </div>
            <div class="lp-dir-card__path mono">{{ d.path }}</div>
            <label class="lp-check">
              <input v-model="d.allowDirect" type="checkbox" />
              <span>Allow direct local checkout editing (in-place)</span>
            </label>
          </div>
        </div>
      </div>

      <footer class="lp-modal__footer">
        <button type="button" class="k-btn k-btn--ghost" :disabled="saving" @click="emit('close')">Cancel</button>
        <button type="button" class="k-btn k-btn--primary" :disabled="saving || !dirs.length" @click="save">
          <Loader2 v-if="saving" :size="13" class="k-spin" aria-hidden="true" />
          {{ saving ? 'Saving…' : 'Save local project' }}
        </button>
      </footer>
    </div>
  </div>
</template>

<style scoped>
.lp-modal-backdrop { position: fixed; inset: 0; z-index: 90; display: flex; align-items: center; justify-content: center; padding: 16px; background: color-mix(in srgb, var(--color-surface, #000) 65%, transparent); backdrop-filter: blur(2px); }
.lp-modal { width: 100%; max-width: 560px; max-height: min(680px, calc(100vh - 32px)); display: flex; flex-direction: column; border: 1px solid var(--color-border-default); border-radius: 10px; background: var(--color-surface-raised); box-shadow: 0 20px 50px rgba(0, 0, 0, 0.35); overflow: hidden; }
.lp-modal__header { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; padding: 14px 16px; border-bottom: 1px solid var(--color-border-subtle); }
.lp-modal__title { margin: 0; font-size: 14px; font-weight: 600; color: var(--color-text-primary); }
.lp-modal__sub { margin: 2px 0 0; font-size: 12px; color: var(--color-text-secondary); }
.lp-modal__body { flex: 1; overflow-y: auto; padding: 14px 16px; display: flex; flex-direction: column; gap: 12px; }
.lp-modal__footer { display: flex; justify-content: flex-end; gap: 8px; padding: 12px 16px; border-top: 1px solid var(--color-border-subtle); }
.lp-icon-btn { width: 28px; height: 28px; padding: 0; display: inline-flex; align-items: center; justify-content: center; }
.lp-browser { border: 1px solid var(--color-border-subtle); border-radius: 6px; background: var(--color-surface); overflow: hidden; }
.lp-browser__bar { display: flex; align-items: center; gap: 6px; padding: 6px 8px; border-bottom: 1px solid var(--color-border-subtle); background: var(--color-surface-overlay, var(--color-surface-hover)); }
.lp-browser__up { height: 26px; width: 26px; padding: 0; flex: none; }
.lp-browser__path { flex: 1; min-width: 0; font-size: 12px; color: var(--color-text-secondary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.lp-browser__use { height: 26px; padding: 0 8px; font-size: 12px; flex: none; }
.lp-browser__list { list-style: none; margin: 0; padding: 4px; max-height: 190px; overflow-y: auto; display: flex; flex-direction: column; gap: 2px; }
.lp-browser__row { display: flex; align-items: center; gap: 6px; }
.lp-browser__nav { flex: 1; min-width: 0; display: flex; align-items: center; gap: 7px; padding: 6px 8px; border: 0; border-radius: 4px; background: transparent; color: var(--color-text-primary); font-size: 12px; cursor: pointer; text-align: left; }
.lp-browser__nav:hover { background: var(--color-surface-hover); }
.lp-browser__name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.lp-git-icon { color: var(--color-accent); flex: none; }
.lp-tag { font-size: 11px; padding: 1px 5px; border-radius: 3px; background: var(--color-accent-subtle); color: var(--color-accent); font-family: var(--font-mono, ui-monospace, monospace); }
.lp-browser__add { height: 26px; padding: 0 8px; font-size: 12px; flex: none; }
.lp-browser__empty { padding: 16px; display: flex; align-items: center; justify-content: center; gap: 6px; font-size: 12px; color: var(--color-text-muted); }
.lp-manual { display: flex; gap: 6px; align-items: center; }
.lp-manual__input { flex: 1; min-width: 0; }
.lp-selected { display: flex; flex-direction: column; gap: 8px; }
.lp-field { display: flex; flex-direction: column; gap: 4px; }
.lp-label { font-size: 11px; font-weight: 600; text-transform: uppercase; letter-spacing: .06em; color: var(--color-text-muted); }
.lp-dir-card { display: flex; flex-direction: column; gap: 6px; padding: 10px; border: 1px solid var(--color-border-subtle); border-radius: 6px; background: var(--color-surface); }
.lp-dir-card__head { display: flex; align-items: center; gap: 8px; }
.lp-dir-card__name { flex: 1; min-width: 0; height: auto; min-height: 30px; padding: 4px 8px; font-size: 12px; line-height: 1.4; }
.lp-dir-card__slug { font-size: 11px; color: var(--color-text-muted); flex: none; }
.lp-dir-card__path { font-size: 11px; color: var(--color-text-secondary); overflow-wrap: anywhere; }
.lp-check { display: inline-flex; align-items: center; gap: 6px; font-size: 12px; color: var(--color-text-primary); cursor: pointer; }
.mono { font-family: var(--font-mono, ui-monospace, monospace); }
</style>
