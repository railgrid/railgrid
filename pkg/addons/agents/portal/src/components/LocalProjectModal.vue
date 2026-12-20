<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ArrowUp, ChevronRight, Folder, FolderGit2, Loader2, Plus, X } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { deriveFolderSlug, type EdgeFolderCatalog, type LocalProjectEntry } from '../agent-config'
import type { ApiClient } from '../api'
import type { AppStore } from '../store'
import type { BrowseEntry, EdgeFolderSetSpec, EdgeFolderSpec, EdgeWorkspaceSetting, FolderBrowseResponse } from '../types'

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

const emit = defineEmits<{
  close: []
  created: [setting: EdgeWorkspaceSetting]
  removed: [projectId: string]
}>()

const projectName = ref('')
const dirs = ref<DraftDirectory[]>([])
const manualPath = ref('')
const pickerOpen = ref(false)
const saving = ref(false)
const removing = ref(false)
const formError = ref('')

// Remote directory browser state
const browseLoading = ref(false)
const browseError = ref('')
const browseState = ref<FolderBrowseResponse | null>(null)

const browseSupported = computed(() => props.catalog.allowedFolderRootsConfigured)
const isEditing = computed(() => Boolean(props.editingProject))
const showNameInput = computed(() => dirs.value.length > 1 || isEditing.value)
const busy = computed(() => saving.value || removing.value)

async function loadBrowse(targetPath?: string) {
  if (!props.open) return
  browseLoading.value = true
  browseError.value = ''
  try {
    browseState.value = await props.api.browseAgentEdgeFolders(props.agentName, targetPath)
  } catch (e) {
    browseError.value = e instanceof Error ? e.message : 'Host directory browser is unavailable. You can enter an absolute path below.'
    browseState.value = null
  } finally {
    browseLoading.value = false
  }
}

function openPicker() {
  pickerOpen.value = true
  formError.value = ''
  if (browseSupported.value && !browseState.value && !browseLoading.value) {
    void loadBrowse()
  }
}

function addDirectory(rawPath: string, isGitRepo?: boolean): boolean {
  const path = rawPath.trim()
  if (!path.startsWith('/')) {
    formError.value = 'Directory path must be an absolute path on the edge host.'
    return false
  }
  if (dirs.value.some(d => d.path === path)) {
    formError.value = ''
    pickerOpen.value = false
    return true
  }
  const existingSpec = props.catalog.allSpecFolders.find(f => f.path === path)
  const baseSlug = deriveFolderSlug(path) || 'project'
  let id = existingSpec?.id ?? baseSlug
  if (!existingSpec) {
    const used = new Set([...props.catalog.allSpecFolders.map(f => f.id), ...dirs.value.map(d => d.id)])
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
      displayName: existingSpec?.displayName || deriveFolderSlug(path) || id,
      path,
      allowDirect: Boolean(existingSpec?.allowDirect),
      isGitRepo,
      ...(existingSpec?.description ? { description: existingSpec.description } : {}),
    },
  ]
  if (dirs.value.length > 1 && !projectName.value.trim()) {
    projectName.value = dirs.value.map(d => d.displayName || d.id).join(' + ')
  }
  manualPath.value = ''
  formError.value = ''
  pickerOpen.value = false
  return true
}

function addEntry(entry: BrowseEntry) {
  addDirectory(entry.path, entry.isGitRepo)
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
  if (busy.value) return
  if (manualPath.value.trim()) {
    if (!addDirectory(manualPath.value)) return
  }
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
  try {
    const nextFolders: EdgeFolderSpec[] = [...props.catalog.allSpecFolders]
    const resolvedIDs: string[] = []
    for (let i = 0; i < dirs.value.length; i++) {
      const d = dirs.value[i]
      const id = d.id.trim()
      const idx = nextFolders.findIndex(f => f.id === id)
      const singleRename = dirs.value.length === 1 && isEditing.value && projectName.value.trim()
        ? projectName.value.trim()
        : ''
      const displayName = singleRename || d.displayName.trim()
      const entry: EdgeFolderSpec = {
        id,
        path: d.path.trim(),
        defaultMode: idx >= 0 && nextFolders[idx].defaultMode === 'direct' && d.allowDirect ? 'direct' : 'worktree',
        allowDirect: d.allowDirect,
        ...(displayName ? { displayName } : {}),
        ...(d.description?.trim() ? { description: d.description.trim() } : idx >= 0 && nextFolders[idx].description ? { description: nextFolders[idx].description } : {}),
      }
      if (idx >= 0) nextFolders[idx] = entry
      else nextFolders.push(entry)
      resolvedIDs.push(id)
    }

    let nextSets: EdgeFolderSetSpec[] = [...props.catalog.allSpecFolderSets]
    let createdSetting: EdgeWorkspaceSetting

    if (resolvedIDs.length > 1) {
      const displayName = projectName.value.trim() || dirs.value.map(d => d.displayName || d.id).join(' + ')
      let setID = props.editingProject?.kind === 'set'
        ? props.editingProject.id
        : (deriveFolderSlug(displayName) || `${resolvedIDs[0]}-set`)
      if (props.editingProject?.kind !== 'set') {
        const usedSetIDs = new Set(nextSets.map(s => s.id))
        if (usedSetIDs.has(setID)) {
          const base = setID
          let n = 2
          while (usedSetIDs.has(`${base}-${n}`)) n++
          setID = `${base}-${n}`
        }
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
        mode: 'worktree',
      }
    } else {
      if (props.editingProject?.kind === 'set') {
        nextSets = nextSets.filter(s => s.id !== props.editingProject!.id)
      }
      createdSetting = {
        primaryFolderId: resolvedIDs[0],
        mode: 'worktree',
      }
    }

    await props.api.patchEdgeLocalProjects(props.catalog.edgeKind, props.catalog.edgeName, {
      folders: nextFolders.length ? nextFolders : null,
      folderSets: nextSets.length ? nextSets : null,
    })
    await props.store.refresh('edges')
    emit('created', createdSetting)
    emit('close')
  } catch (e) {
    formError.value = e instanceof Error ? e.message : 'Could not save project.'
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
    let nextFolders = [...props.catalog.allSpecFolders]
    let nextSets = [...props.catalog.allSpecFolderSets]
    if (editing.kind === 'set') {
      nextSets = nextSets.filter(s => s.id !== editing.id)
    } else {
      nextFolders = nextFolders.filter(f => f.id !== editing.id)
      nextSets = nextSets.filter(
        s => s.primaryFolderId !== editing.id && !(s.additionalFolderIds ?? []).includes(editing.id),
      )
    }
    await props.api.patchEdgeLocalProjects(props.catalog.edgeKind, props.catalog.edgeName, {
      folders: nextFolders.length ? nextFolders : null,
      folderSets: nextSets.length ? nextSets : null,
    })
    await props.store.refresh('edges')
    emit('removed', editing.id)
    emit('close')
  } catch (e) {
    formError.value = e instanceof Error ? e.message : 'Could not remove project.'
  } finally {
    removing.value = false
  }
}

function onKeydown(e: KeyboardEvent) {
  if (!props.open || e.key !== 'Escape') return
  e.stopPropagation()
  if (pickerOpen.value) {
    pickerOpen.value = false
    return
  }
  emit('close')
}

watch(() => props.open, (isOpen) => {
  if (!isOpen) return
  pickerOpen.value = false
  manualPath.value = ''
  formError.value = ''
  browseState.value = null
  browseError.value = ''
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
}, { immediate: true })

onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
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
      @click.self="emit('close')"
    >
      <div class="lp-card">
        <header class="lp-head">
          <div class="lp-head__title-row">
            <h2 class="lp-title">{{ isEditing ? 'Edit Project' : 'Create Project' }}</h2>
            <span class="lp-edge-pill mono">{{ catalog.edgeName }}</span>
          </div>
          <button type="button" class="lp-close" aria-label="Close" @click="emit('close')">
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
                  @click="removeDir(d.path)"
                >
                  <X :size="13" aria-hidden="true" />
                </button>
              </div>
            </div>

            <!-- Progressive-disclosure "+ Add Folder" button -->
            <button
              v-if="!pickerOpen"
              type="button"
              class="lp-add-btn"
              data-add-folder-trigger
              @click="openPicker"
            >
              <Plus :size="15" aria-hidden="true" />
              <span>Add Folder</span>
            </button>

            <!-- Inline folder picker -->
            <div v-else class="lp-picker">
              <InlineNotification
                v-if="!browseSupported"
                tone="warning"
                title="Directory browsing is disabled on this agent"
                message="Start railgrid-agent with --allowed-folder-roots=/path/to/repos to browse host directories, or enter an absolute path below."
              />

              <template v-else>
                <div class="lp-picker__bar">
                  <button
                    type="button"
                    class="lp-picker__icon-btn"
                    :disabled="browseLoading || (!browseState?.parent && !((browseState?.roots.length ?? 0) > 1 && browseState?.path))"
                    title="Up one directory"
                    aria-label="Up one directory"
                    @click="browseUp"
                  >
                    <ArrowUp :size="13" aria-hidden="true" />
                  </button>
                  <span class="lp-picker__path mono">{{ browseState?.path || 'Allowed roots' }}</span>
                  <button
                    v-if="browseState?.path"
                    type="button"
                    class="lp-picker__action"
                    @click="addDirectory(browseState.path)"
                  >
                    Add this
                  </button>
                  <button
                    type="button"
                    class="lp-picker__icon-btn"
                    aria-label="Close folder browser"
                    @click="pickerOpen = false"
                  >
                    <X :size="13" aria-hidden="true" />
                  </button>
                </div>

                <div v-if="browseError" class="lp-picker__empty">{{ browseError }}</div>
                <div v-else-if="browseLoading" class="lp-picker__empty">
                  <Loader2 :size="13" class="k-spin" aria-hidden="true" />
                  <span>Loading directories…</span>
                </div>
                <div v-else-if="!browseState?.entries.length" class="lp-picker__empty">
                  No subdirectories found here.
                </div>
                <ul v-else class="lp-picker__list">
                  <li v-for="entry in browseState.entries" :key="entry.path" class="lp-picker__row">
                    <button type="button" class="lp-picker__nav" @click="loadBrowse(entry.path)">
                      <FolderGit2 v-if="entry.isGitRepo" :size="14" class="lp-row__icon lp-row__icon--git" aria-hidden="true" />
                      <Folder v-else :size="14" class="lp-row__icon" aria-hidden="true" />
                      <span class="lp-picker__name">{{ entry.name }}</span>
                      <span v-if="entry.isGitRepo" class="lp-tag">git</span>
                    </button>
                    <button
                      type="button"
                      class="lp-picker__action"
                      :disabled="dirs.some(d => d.path === entry.path)"
                      @click="addEntry(entry)"
                    >
                      {{ dirs.some(d => d.path === entry.path) ? 'Added' : 'Add' }}
                    </button>
                  </li>
                </ul>
              </template>

              <div class="lp-manual">
                <input
                  v-model="manualPath"
                  type="text"
                  class="k-input mono lp-manual__input"
                  placeholder="/path/to/repo (absolute path)"
                  @keydown.enter.prevent="addManualPath"
                />
                <button type="button" class="lp-picker__action" @click="addManualPath">Add</button>
                <button v-if="!browseSupported" type="button" class="lp-picker__icon-btn" aria-label="Close" @click="pickerOpen = false">
                  <X :size="13" aria-hidden="true" />
                </button>
              </div>
            </div>
          </div>

          <!-- Collapsed advanced options -->
          <details v-if="dirs.length" class="lp-options">
            <summary class="lp-options__summary">
              <ChevronRight :size="13" class="lp-options__chev" aria-hidden="true" />
              <span>Options</span>
            </summary>
            <div class="lp-options__body">
              <label v-for="d in dirs" :key="d.path" class="lp-check">
                <input v-model="d.allowDirect" type="checkbox" class="k-checkbox" />
                <span>
                  Allow direct checkout editing for <span class="mono">{{ d.id }}/</span>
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
            <button type="button" class="lp-pill" :disabled="busy" @click="emit('close')">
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
.lp-picker {
  border: 1px solid var(--color-border-default);
  border-radius: 10px;
  background: var(--color-surface);
  overflow: hidden;
  display: flex;
  flex-direction: column;
}
.lp-picker__bar {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 8px;
  border-bottom: 1px solid var(--color-border-subtle);
  background: var(--color-surface-overlay, var(--color-surface-hover));
}
.lp-picker__icon-btn {
  width: 24px;
  height: 24px;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: var(--color-text-muted);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
  flex: none;
}
.lp-picker__icon-btn:hover:not(:disabled) {
  background: var(--color-surface-hover);
  color: var(--color-text-primary);
}
.lp-picker__icon-btn:disabled {
  opacity: 0.4;
  cursor: not-allowed;
}
.lp-picker__path {
  flex: 1;
  min-width: 0;
  font-size: 11.5px;
  color: var(--color-text-secondary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.lp-picker__list {
  list-style: none;
  margin: 0;
  padding: 4px;
  max-height: 200px;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 1px;
}
.lp-picker__row {
  display: flex;
  align-items: center;
  gap: 6px;
}
.lp-picker__nav {
  flex: 1;
  min-width: 0;
  display: flex;
  align-items: center;
  gap: 7px;
  padding: 6px 8px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--color-text-primary);
  font-size: 12.5px;
  cursor: pointer;
  text-align: left;
}
.lp-picker__nav:hover {
  background: var(--color-surface-hover);
}
.lp-picker__name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.lp-picker__action {
  height: 25px;
  padding: 0 9px;
  border-radius: 6px;
  border: 1px solid var(--color-border-default);
  background: var(--color-surface-raised);
  color: var(--color-text-primary);
  font-size: 11.5px;
  font-weight: 500;
  cursor: pointer;
  flex: none;
}
.lp-picker__action:hover:not(:disabled) {
  background: var(--color-surface-hover);
}
.lp-picker__action:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}
.lp-picker__empty {
  padding: 16px;
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  font-size: 12px;
  color: var(--color-text-muted);
  text-align: center;
}
.lp-tag {
  font-size: 10px;
  padding: 1px 5px;
  border-radius: 3px;
  background: var(--color-accent-subtle);
  color: var(--color-accent);
  font-family: var(--font-mono, ui-monospace, monospace);
  flex: none;
}
.lp-manual {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 7px 8px;
  border-top: 1px solid var(--color-border-subtle);
  background: var(--color-surface-overlay, var(--color-surface));
}
.lp-manual__input {
  flex: 1;
  min-width: 0;
  height: auto;
  min-height: 28px;
  padding: 4px 8px;
  font-size: 11.5px;
  line-height: 1.4;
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
