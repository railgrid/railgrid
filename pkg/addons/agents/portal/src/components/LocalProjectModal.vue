<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ChevronRight, Folder, FolderGit2, Loader2, Plus, X } from 'lucide-vue-next'
import FolderPathPickerModal from '@portal/portalkit/FolderPathPickerModal.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { deriveFolderSlug, deriveProjectSlug, type EdgeFolderCatalog, type LocalProjectEntry } from '../agent-config'
import type { ApiClient } from '../api'
import type { AppStore } from '../store'
import type { EdgeFolderSetSpec, EdgeFolderSpec, EdgeWorkspaceSetting } from '../types'

interface DraftDirectory {
  id: string
  displayName: string
  path: string
  allowDirect: boolean
  isGitRepo?: boolean
  description?: string
}

const props = defineProps<{
  open: boolean
  api: ApiClient
  store: AppStore
  agentName: string
  catalog: EdgeFolderCatalog
  editingProject?: LocalProjectEntry | null
}>()

export interface RemovedLocalProjectEvent {
  kind: 'set' | 'folder'
  id: string
  cascadeRemovedSetIds?: string[]
}

const emit = defineEmits<{
  close: []
  created: [setting: EdgeWorkspaceSetting]
  removed: [payload: RemovedLocalProjectEvent]
}>()

const cardRef = ref<HTMLElement | null>(null)
const projectName = ref('')
const dirs = ref<DraftDirectory[]>([])
const pickerOpen = ref(false)
const saving = ref(false)
const removing = ref(false)
const formError = ref('')
let previousFocus: HTMLElement | null = null

const isEditing = computed(() => Boolean(props.editingProject))
const showNameInput = computed(() => dirs.value.length > 1 || isEditing.value)
const busy = computed(() => saving.value || removing.value)

function normalizePath(raw: string): string {
  const trimmed = raw.trim()
  if (!trimmed) return ''
  if (trimmed === '/') return '/'
  return trimmed.replace(/\/+$/, '')
}

function uniqueClampedId(baseSlug: string, used: ReadonlySet<string>): string {
  const cleanBase = baseSlug || 'project'
  const initial = cleanBase.slice(0, 63)
  if (!used.has(initial)) return initial
  let n = 2
  for (;;) {
    const suffix = `-${n}`
    const candidate = `${cleanBase.slice(0, Math.max(1, 63 - suffix.length))}${suffix}`
    if (!used.has(candidate)) return candidate
    n++
  }
}

function requestClose() {
  if (busy.value) return
  emit('close')
}

function openPicker() {
  formError.value = ''
  pickerOpen.value = true
}

function addDirectory(rawPath: string, isGitRepo?: boolean): boolean {
  const path = normalizePath(rawPath)
  if (!path.startsWith('/')) {
    formError.value = 'Directory path must be an absolute path on the edge host.'
    return false
  }
  if (dirs.value.some(d => normalizePath(d.path) === path)) {
    formError.value = ''
    pickerOpen.value = false
    return true
  }
  const existingSpec = props.catalog.allSpecFolders.find(f => normalizePath(f.path) === path)
  const baseSlug = deriveFolderSlug(path) || 'project'
  let id = existingSpec?.id ?? baseSlug
  if (!existingSpec) {
    const used = new Set([
      ...props.catalog.allSpecFolders.map(f => f.id),
      ...props.catalog.allSpecFolderSets.map(s => s.id),
      ...dirs.value.map(d => d.id),
    ])
    id = uniqueClampedId(baseSlug, used)
  }
  const nonGit = isGitRepo === false
  dirs.value = [
    ...dirs.value,
    {
      id,
      displayName: existingSpec?.displayName || deriveFolderSlug(path) || id,
      path,
      allowDirect: existingSpec ? Boolean(existingSpec.allowDirect) : nonGit,
      isGitRepo,
      ...(existingSpec?.description ? { description: existingSpec.description } : {}),
    },
  ]
  if (dirs.value.length > 1 && !projectName.value.trim()) {
    projectName.value = dirs.value.map(d => d.displayName || d.id).join(' + ')
  }
  formError.value = ''
  pickerOpen.value = false
  return true
}

function onPickFolder(path: string, isGitRepo?: boolean) {
  addDirectory(path, isGitRepo)
}

function removeDir(path: string) {
  dirs.value = dirs.value.filter(d => d.path !== path)
}

async function save() {
  if (busy.value) return
  if (!dirs.value.length) {
    formError.value = 'Add at least one folder to create a project.'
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
  const dirsSnapshot = dirs.value.map(d => ({ ...d }))
  const projectNameSnapshot = projectName.value.trim()
  const editingSnapshot = props.editingProject
  const existingSpecPathByID = new Map(props.catalog.allSpecFolders.map(f => [f.id, normalizePath(f.path)]))
  if (dirsSnapshot[0]?.isGitRepo === false && !dirsSnapshot.every(d => d.isGitRepo === false || d.allowDirect)) {
    formError.value = 'Non-git primary projects require "Allow direct checkout editing" on every member folder.'
    saving.value = false
    return
  }
  try {
    let createdSetting!: EdgeWorkspaceSetting
    await props.api.updateEdgeLocalProjects(props.catalog.edgeKind, props.catalog.edgeName, ({ folders, folderSets }) => {
      const nextFolders: EdgeFolderSpec[] = [...(folders ?? [])]
      let nextSets: EdgeFolderSetSpec[] = [...(folderSets ?? [])]
      if (editingSnapshot) {
        const stillExists = editingSnapshot.kind === 'set'
          ? nextSets.some(s => s.id === editingSnapshot.id)
          : nextFolders.some(f => f.id === editingSnapshot.id)
        if (!stillExists) {
          const conflict = new Error('This project was modified or removed elsewhere. Close and reopen to reload.') as Error & { status?: number }
          conflict.status = 409
          throw conflict
        }
      }
      const resolvedIDs: string[] = []
      for (let i = 0; i < dirsSnapshot.length; i++) {
        const d = dirsSnapshot[i]
        const id = d.id.trim()
        const normPath = normalizePath(d.path)
        const idx = nextFolders.findIndex(f => f.id === id)
        const prevSpecPath = existingSpecPathByID.get(id)
        if (idx >= 0 && normalizePath(nextFolders[idx].path) !== (prevSpecPath ?? normPath)) {
          const conflict = new Error(`Folder ID "${id}" was modified elsewhere for a different path. Close and reopen to reload.`) as Error & { status?: number }
          conflict.status = 409
          throw conflict
        }
        if (idx < 0 && nextSets.some(s => s.id === id)) {
          const conflict = new Error(`Folder ID "${id}" conflicts with an existing project set. Close and reopen to reload.`) as Error & { status?: number }
          conflict.status = 409
          throw conflict
        }
        const singleRename = dirsSnapshot.length === 1 && editingSnapshot?.kind === 'folder' && projectNameSnapshot
          ? projectNameSnapshot
          : ''
        const displayName = singleRename || d.displayName.trim()
        const allowDirect = d.isGitRepo === false ? true : d.allowDirect
        const defaultMode = d.isGitRepo === false
          ? 'direct'
          : (idx >= 0 && nextFolders[idx].defaultMode === 'direct' && allowDirect ? 'direct' : 'worktree')
        const entry: EdgeFolderSpec = {
          id,
          path: normPath,
          defaultMode,
          allowDirect,
          ...(displayName ? { displayName } : {}),
          ...(d.description?.trim() ? { description: d.description.trim() } : idx >= 0 && nextFolders[idx].description ? { description: nextFolders[idx].description } : {}),
        }
        if (idx >= 0) nextFolders[idx] = entry
        else nextFolders.push(entry)
        resolvedIDs.push(id)
      }

      const primaryDraft = dirsSnapshot[0]
      const allDirect = dirsSnapshot.every(d => d.isGitRepo === false || d.allowDirect)
      const primaryFolderSpec = nextFolders.find(f => f.id === resolvedIDs[0])
      const resolvedMode: 'direct' | 'worktree' = allDirect && (primaryDraft.isGitRepo === false || primaryFolderSpec?.defaultMode === 'direct')
        ? 'direct'
        : 'worktree'

      if (resolvedIDs.length > 1) {
        const displayName = projectNameSnapshot || dirsSnapshot.map(d => d.displayName || d.id).join(' + ')
        let setID = editingSnapshot?.kind === 'set'
          ? editingSnapshot.id
          : (deriveProjectSlug(displayName) || `${resolvedIDs[0]}-set`)
        if (editingSnapshot?.kind !== 'set') {
          const usedIDs = new Set([
            ...nextSets.map(s => s.id),
            ...nextFolders.map(f => f.id),
          ])
          setID = uniqueClampedId(setID, usedIDs)
        }
        const newSet: EdgeFolderSetSpec = {
          id: setID,
          displayName,
          primaryFolderId: resolvedIDs[0],
          additionalFolderIds: resolvedIDs.slice(1),
        }
        nextSets = [...nextSets.filter(s => s.id !== setID), newSet]
        createdSetting = {
          folderSetId: setID,
          primaryFolderId: resolvedIDs[0],
          additionalFolderIds: resolvedIDs.slice(1),
          mode: resolvedMode,
        }
      } else {
        if (editingSnapshot?.kind === 'set') {
          nextSets = nextSets.filter(s => s.id !== editingSnapshot.id)
        }
        createdSetting = {
          primaryFolderId: resolvedIDs[0],
          mode: resolvedMode,
        }
      }
      return {
        folders: nextFolders,
        folderSets: nextSets,
      }
    })
    await props.store.refresh('edges')
    emit('created', createdSetting)
    emit('close')
  } catch (e) {
    const err = e as (Error & { status?: number; name?: string }) | null
    if (err?.status === 409) {
      formError.value = err.name === 'Error' && err.message && err.message.includes('Close and reopen')
        ? err.message
        : 'This edge was modified elsewhere. Close and reopen to reload, then try again.'
    } else {
      formError.value = e instanceof Error ? e.message : 'Could not save project.'
    }
  } finally {
    saving.value = false
  }
}

async function removeProject() {
  const editing = props.editingProject
  if (!editing || busy.value) return
  removing.value = true
  formError.value = ''
  try {
    const cascadeRemovedSetIds: string[] = []
    await props.api.updateEdgeLocalProjects(props.catalog.edgeKind, props.catalog.edgeName, ({ folders, folderSets }) => {
      let nextFolders = [...(folders ?? [])]
      let nextSets = [...(folderSets ?? [])]
      if (editing.kind === 'set') {
        nextSets = nextSets.filter(s => s.id !== editing.id)
      } else {
        nextFolders = nextFolders.filter(f => f.id !== editing.id)
        const keptSets: EdgeFolderSetSpec[] = []
        for (const s of nextSets) {
          if (s.primaryFolderId === editing.id || (s.additionalFolderIds ?? []).includes(editing.id)) {
            cascadeRemovedSetIds.push(s.id)
          } else {
            keptSets.push(s)
          }
        }
        nextSets = keptSets
      }
      return {
        folders: nextFolders,
        folderSets: nextSets,
      }
    })
    await props.store.refresh('edges')
    emit('removed', {
      kind: editing.kind,
      id: editing.id,
      ...(cascadeRemovedSetIds.length ? { cascadeRemovedSetIds } : {}),
    })
    emit('close')
  } catch (e) {
    const status = (e as { status?: number } | null)?.status
    formError.value = status === 409
      ? 'This edge was modified elsewhere. Close and reopen to reload, then try again.'
      : (e instanceof Error ? e.message : 'Could not remove project.')
  } finally {
    removing.value = false
  }
}

function onKeydown(e: KeyboardEvent) {
  if (!props.open || pickerOpen.value || e.key !== 'Escape') return
  e.preventDefault()
  e.stopPropagation()
  requestClose()
}

watch(() => props.open, (isOpen) => {
  if (!isOpen) {
    pickerOpen.value = false
    if (previousFocus && typeof previousFocus.focus === 'function') {
      previousFocus.focus()
    }
    previousFocus = null
    return
  }
  previousFocus = typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
    ? document.activeElement
    : null
  pickerOpen.value = false
  formError.value = ''
  const editing = props.editingProject
  if (editing) {
    projectName.value = editing.displayName
    dirs.value = editing.folders.map(f => {
      const sp = props.catalog.allSpecFolders.find(x => x.id === f.id)
      return {
        id: f.id,
        displayName: sp?.displayName || f.displayName || f.id,
        path: sp?.path || f.path || '',
        allowDirect: Boolean(sp?.allowDirect ?? f.allowDirect),
        isGitRepo: f.isGitRepo,
        ...(sp?.description ? { description: sp.description } : {}),
      }
    })
  } else {
    projectName.value = ''
    dirs.value = []
  }
  void nextTick(() => {
    cardRef.value?.focus()
  })
}, { immediate: true })

onMounted(() => window.addEventListener('keydown', onKeydown, true))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown, true))
</script>

<template>
  <Teleport to="body">
    <div
      v-if="open"
      class="lp-backdrop"
      role="dialog"
      aria-modal="true"
      :aria-label="isEditing ? 'Edit Project' : 'Create Project'"
      data-local-project-modal
      @click.self="requestClose"
    >
      <div ref="cardRef" class="lp-card" tabindex="-1">
        <header class="lp-head">
          <div class="lp-head__title-row">
            <h2 class="lp-title">{{ isEditing ? 'Edit Project' : 'Create Project' }}</h2>
            <span class="lp-edge-pill mono">{{ catalog.edgeName }}</span>
          </div>
          <button type="button" class="lp-close" aria-label="Close" :disabled="busy" @click="requestClose">
            <X :size="15" aria-hidden="true" />
          </button>
        </header>

        <div class="lp-body">
          <InlineNotification v-if="formError" tone="error" :message="formError" />

          <!-- Optional project name (multi-folder or edit mode) -->
          <label v-if="showNameInput" class="lp-field">
            <span class="lp-label">Project Name</span>
            <input
              v-model="projectName"
              type="text"
              class="k-input lp-name-input"
              :disabled="busy"
              placeholder="e.g. Railgrid + Providers"
            />
          </label>

          <div class="lp-field">
            <span class="lp-label">Select Folder(s)</span>

            <!-- Selected folders grouped list -->
            <div v-if="dirs.length" class="lp-list">
              <div v-for="d in dirs" :key="d.path" class="lp-row">
                <FolderGit2 v-if="d.isGitRepo" :size="15" class="lp-row__icon lp-row__icon--git" aria-hidden="true" />
                <Folder v-else :size="15" class="lp-row__icon" aria-hidden="true" />
                <div class="lp-row__text">
                  <span class="lp-row__name">{{ d.displayName || d.id }}</span>
                  <span class="lp-row__path mono">{{ d.path }}</span>
                </div>
                <button
                  type="button"
                  class="lp-row__remove"
                  aria-label="Remove folder"
                  :disabled="busy"
                  @click="removeDir(d.path)"
                >
                  <X :size="13" aria-hidden="true" />
                </button>
              </div>
            </div>

            <!-- Progressive-disclosure "+ Add Folder" button -->
            <button
              type="button"
              class="lp-add-btn"
              data-add-folder-trigger
              :disabled="busy"
              @click="openPicker"
            >
              <Plus :size="15" aria-hidden="true" />
              <span>Add Folder</span>
            </button>
          </div>

          <!-- Collapsed advanced options -->
          <details v-if="dirs.length" class="lp-options">
            <summary class="lp-options__summary">
              <ChevronRight :size="13" class="lp-options__chev" aria-hidden="true" />
              <span>Options</span>
            </summary>
            <div class="lp-options__body">
              <label v-for="d in dirs" :key="d.path" class="lp-check">
                <input
                  :checked="d.isGitRepo === false ? true : d.allowDirect"
                  type="checkbox"
                  class="k-checkbox"
                  :disabled="busy || d.isGitRepo === false"
                  @change="d.allowDirect = ($event.target as HTMLInputElement).checked"
                />
                <span>
                  Allow direct checkout editing for <span class="mono">{{ d.id }}/</span>
                  <template v-if="d.isGitRepo === false"> (required for non-git folder)</template>
                </span>
              </label>
            </div>
          </details>
        </div>

        <footer class="lp-foot" :class="{ 'lp-foot--split': isEditing }">
          <button
            v-if="isEditing"
            type="button"
            class="lp-pill lp-pill--danger"
            :disabled="busy"
            @click="removeProject"
          >
            {{ removing ? 'Removing…' : 'Remove' }}
          </button>
          <div class="lp-foot__right">
            <button type="button" class="lp-pill" :disabled="busy" @click="requestClose">
              Cancel
            </button>
            <button
              v-if="dirs.length || isEditing"
              type="button"
              class="lp-pill lp-pill--primary"
              :disabled="busy || !dirs.length"
              @click="save"
            >
              <Loader2 v-if="saving" :size="13" class="k-spin" aria-hidden="true" />
              <span>{{ saving ? 'Saving…' : (isEditing ? 'Save' : 'Create Project') }}</span>
            </button>
          </div>
        </footer>
      </div>
    </div>

    <FolderPathPickerModal
      :open="pickerOpen"
      :browse-supported="true"
      :browse="(path) => api.browseAgentEdgeFolders(agentName, path)"
      :existing-paths="dirs.map(d => d.path)"
      @select="onPickFolder"
      @close="pickerOpen = false"
    />
  </Teleport>
</template>

<style scoped>
.lp-backdrop {
  position: fixed;
  inset: 0;
  z-index: var(--k-layer-modal, 2147483000);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
  background: color-mix(in srgb, var(--color-surface, #000) 58%, transparent);
  backdrop-filter: blur(2px);
}
.lp-card {
  width: 100%;
  max-width: 460px;
  max-height: min(640px, calc(100vh - 32px));
  display: flex;
  flex-direction: column;
  border-radius: 16px;
  padding: 18px 20px 16px;
  background: var(--color-surface-raised);
  border: 1px solid var(--color-border-default);
  box-shadow: 0 20px 50px rgba(0, 0, 0, 0.28);
  overflow: hidden;
}
.lp-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 14px;
  flex: none;
}
.lp-head__title-row {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}
.lp-title {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
  color: var(--color-text-primary);
}
.lp-edge-pill {
  font-size: 10.5px;
  color: var(--color-text-muted);
  background: var(--color-surface);
  border: 1px solid var(--color-border-subtle);
  padding: 1px 6px;
  border-radius: 999px;
}
.lp-close {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  padding: 0;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--color-text-muted);
  cursor: pointer;
}
.lp-close:hover {
  background: var(--color-surface-hover);
  color: var(--color-text-primary);
}
.lp-body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.lp-field {
  display: flex;
  flex-direction: column;
  gap: 7px;
}
.lp-label {
  font-size: 12.5px;
  font-weight: 500;
  color: var(--color-text-secondary);
}
.lp-name-input {
  height: auto;
  min-height: 36px;
  padding: 6px 10px;
  font-size: 13px;
  line-height: 1.4;
  border-radius: 8px;
}
.lp-list {
  border: 1px solid var(--color-border-subtle);
  border-radius: 10px;
  background: var(--color-surface);
  overflow: hidden;
}
.lp-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 9px 12px;
}
.lp-row + .lp-row {
  border-top: 1px solid var(--color-border-subtle);
}
.lp-row__icon {
  color: var(--color-text-muted);
  flex: none;
}
.lp-row__icon--git {
  color: var(--color-success);
}
.lp-row__text {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
}
.lp-row__name {
  font-size: 13px;
  font-weight: 500;
  color: var(--color-text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.lp-row__path {
  font-size: 11px;
  color: var(--color-text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.lp-row__remove {
  width: 24px;
  height: 24px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--color-text-muted);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
  flex: none;
}
.lp-row__remove:hover {
  background: var(--color-surface-hover);
  color: var(--color-text-primary);
}
.lp-add-btn {
  width: 100%;
  height: 40px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 7px;
  border-radius: 10px;
  border: 1px solid var(--color-border-subtle);
  background: var(--color-surface-hover);
  color: var(--color-text-primary);
  font-size: 13px;
  font-weight: 500;
  cursor: pointer;
  transition: background 120ms ease, border-color 120ms ease;
}
.lp-add-btn:hover {
  background: color-mix(in srgb, var(--color-text-primary) 7%, var(--color-surface-hover));
  border-color: var(--color-border-default);
}
.lp-options {
  font-size: 12px;
  color: var(--color-text-secondary);
}
.lp-options__summary {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  cursor: pointer;
  user-select: none;
  list-style: none;
  color: var(--color-text-muted);
  font-weight: 500;
}
.lp-options__summary::-webkit-details-marker { display: none; }
.lp-options__chev { transition: transform 120ms ease; }
.lp-options[open] .lp-options__chev { transform: rotate(90deg); }
.lp-options__body {
  margin-top: 8px;
  padding: 10px 12px;
  border: 1px solid var(--color-border-subtle);
  border-radius: 10px;
  background: var(--color-surface);
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.lp-check {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  font-size: 12px;
  color: var(--color-text-primary);
  cursor: pointer;
}
.lp-foot {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 16px;
  flex: none;
}
.lp-foot--split {
  justify-content: space-between;
}
.lp-foot__right {
  display: flex;
  align-items: center;
  gap: 8px;
}
.lp-pill {
  height: 32px;
  padding: 0 15px;
  border-radius: 999px;
  border: 1px solid var(--color-border-default);
  background: var(--color-surface-hover);
  color: var(--color-text-primary);
  font-size: 13px;
  font-weight: 500;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  cursor: pointer;
  transition: background 120ms ease, opacity 120ms ease;
}
.lp-pill:hover:not(:disabled) {
  background: color-mix(in srgb, var(--color-text-primary) 8%, var(--color-surface-hover));
}
.lp-pill:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}
.lp-pill--primary {
  background: var(--color-accent);
  border-color: transparent;
  color: var(--color-on-accent);
}
.lp-pill--primary:hover:not(:disabled) {
  background: var(--color-accent-hover);
}
.lp-pill--danger {
  background: transparent;
  border-color: transparent;
  color: var(--color-danger);
  padding: 0 10px;
}
.lp-pill--danger:hover:not(:disabled) {
  background: color-mix(in srgb, var(--color-danger) 10%, transparent);
}
.mono {
  font-family: var(--font-mono, ui-monospace, monospace);
}
</style>
