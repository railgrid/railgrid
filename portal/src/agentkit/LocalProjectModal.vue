<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ChevronRight, Cloud, Folder, FolderGit2, Loader2, Monitor, Plus, X } from 'lucide-vue-next'
import FolderPathPickerModal from '../portalkit/FolderPathPickerModal.vue'
import InlineNotification from '../portalkit/InlineNotification.vue'
import {
  deriveFolderSlug,
  deriveProjectSlug,
  type EdgeFolderCatalog,
  type EdgeFolderSetSpec,
  type EdgeFolderSpec,
  type EdgeWorkspaceClient,
  type EdgeWorkspaceSetting,
  type LocalProjectEntry,
} from './edgeWorkspace'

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
  client: EdgeWorkspaceClient
  agentName: string
  catalog?: EdgeFolderCatalog | null
  canCreateHosted?: boolean
  connectEdgeHref?: string
  hasConnectedEdge?: boolean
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
  'created-hosted': [projectName: string]
  removed: [payload: RemovedLocalProjectEvent]
  'connect-edge': [event: MouseEvent]
}>()

const cardRef = ref<HTMLElement | null>(null)
const cloudNameInputRef = ref<HTMLInputElement | null>(null)
const createMode = ref<'cloud' | 'local'>('cloud')
const cloudDisplayName = ref('')
const projectName = ref('')
const dirs = ref<DraftDirectory[]>([])
const pickerOpen = ref(false)
const saving = ref(false)
const removing = ref(false)
const formError = ref('')
let previousFocus: HTMLElement | null = null

const isEditing = computed(() => Boolean(props.editingProject))
const showTargetSwitch = computed(() => !isEditing.value && Boolean(props.canCreateHosted))
const effectiveMode = computed<'cloud' | 'local'>(() => {
  if (isEditing.value) return 'local'
  if (props.canCreateHosted) return createMode.value
  return 'local'
})
const cloudSlugPreview = computed(() => {
  const clean = cloudDisplayName.value.trim()
  return clean ? deriveProjectSlug(clean) : ''
})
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

function onConnectEdgeClick(event: MouseEvent) {
  if (busy.value) {
    event.preventDefault()
    return
  }
  emit('connect-edge', event)
  if (event.defaultPrevented) {
    previousFocus = null
    emit('close')
  }
}

function openPicker() {
  formError.value = ''
  pickerOpen.value = true
}

function addDirectory(rawPath: string, isGitRepo?: boolean): boolean {
  const cat = props.catalog
  if (!cat) return false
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
  const existingSpec = cat.allSpecFolders.find(f => normalizePath(f.path) === path)
  const baseSlug = deriveFolderSlug(path) || 'project'
  let id = existingSpec?.id ?? baseSlug
  if (!existingSpec) {
    const used = new Set([
      ...cat.allSpecFolders.map(f => f.id),
      ...cat.allSpecFolderSets.map(s => s.id),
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

async function saveHosted() {
  if (busy.value) return
  const cleanName = cloudDisplayName.value.trim()
  if (!cleanName) {
    formError.value = 'Enter a project name.'
    return
  }
  if (!props.client.createHostedProject) {
    formError.value = 'Railgrid Cloud project creation is unavailable in this workspace.'
    return
  }
  saving.value = true
  formError.value = ''
  try {
    const created = await props.client.createHostedProject(cleanName)
    await props.client.refreshProjects?.()
    emit('created-hosted', created.name)
    emit('close')
  } catch (e) {
    formError.value = e instanceof Error ? e.message : 'Could not create project.'
  } finally {
    saving.value = false
  }
}

async function save() {
  const cat = props.catalog
  if (busy.value || !cat) return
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
  if (dirsSnapshot[0]?.isGitRepo === false && !dirsSnapshot.every(d => d.isGitRepo === false || d.allowDirect)) {
    formError.value = 'Non-git primary projects require "Allow direct checkout editing" on every member folder.'
    saving.value = false
    return
  }
  try {
    let createdSetting!: EdgeWorkspaceSetting
    await props.client.updateLocalProjects(cat.edgeKind, cat.edgeName, ({ folders, folderSets }) => {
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
        if (idx >= 0 && normalizePath(nextFolders[idx].path) !== normPath) {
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
    await props.client.refreshEdges()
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
  const cat = props.catalog
  if (!editing || !cat || busy.value) return
  removing.value = true
  formError.value = ''
  try {
    const cascadeRemovedSetIds: string[] = []
    await props.client.updateLocalProjects(cat.edgeKind, cat.edgeName, ({ folders, folderSets }) => {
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
    await props.client.refreshEdges()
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
  cloudDisplayName.value = ''
  const editing = props.editingProject
  if (editing && props.catalog) {
    createMode.value = 'local'
    projectName.value = editing.displayName
    dirs.value = editing.folders.map(f => {
      const sp = props.catalog!.allSpecFolders.find(x => x.id === f.id)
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
    createMode.value = props.canCreateHosted ? 'cloud' : 'local'
    projectName.value = ''
    dirs.value = []
  }
  void nextTick(() => {
    if (effectiveMode.value === 'cloud') cloudNameInputRef.value?.focus()
    else cardRef.value?.focus()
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
            <span v-if="catalog && (!showTargetSwitch || isEditing)" class="lp-edge-pill mono">{{ catalog.edgeName }}</span>
          </div>
          <button type="button" class="lp-close" aria-label="Close" :disabled="busy" @click="requestClose">
            <X :size="15" aria-hidden="true" />
          </button>
        </header>

        <div class="lp-body">
          <div v-if="showTargetSwitch" class="lp-seg" role="tablist" aria-label="Project location">
            <button
              type="button"
              role="tab"
              :aria-selected="createMode === 'cloud' ? 'true' : 'false'"
              class="lp-seg__btn"
              :class="{ 'is-active': createMode === 'cloud' }"
              :disabled="busy"
              data-create-target-cloud
              @click="createMode = 'cloud'; formError = ''"
            >
              <Cloud :size="13" aria-hidden="true" />
              <span>Railgrid Cloud</span>
            </button>
            <button
              type="button"
              role="tab"
              :aria-selected="createMode === 'local' ? 'true' : 'false'"
              class="lp-seg__btn"
              :class="{ 'is-active': createMode === 'local' }"
              :disabled="busy"
              data-create-target-local
              @click="createMode = 'local'; formError = ''"
            >
              <Monitor :size="13" aria-hidden="true" />
              <span>{{ catalog ? `Local · ${catalog.edgeName}` : 'Local' }}</span>
            </button>
          </div>

          <InlineNotification v-if="formError" tone="error" :message="formError" />

          <template v-if="effectiveMode === 'cloud'">
            <label class="lp-field">
              <span class="lp-label-row">
                <span class="lp-label">Project name</span>
                <span v-if="cloudSlugPreview" class="lp-slug mono">{{ cloudSlugPreview }}</span>
              </span>
              <input
                ref="cloudNameInputRef"
                v-model="cloudDisplayName"
                type="text"
                class="k-input lp-name-input"
                maxlength="128"
                :disabled="busy"
                placeholder="e.g. Expense Hub"
                data-cloud-project-name
                @keydown.enter.prevent="saveHosted"
              />
            </label>
          </template>

          <template v-else-if="catalog">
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
          </template>

          <div v-else class="lp-empty" data-local-edge-empty>
            <div class="lp-empty__icon" aria-hidden="true">
              <Monitor :size="18" />
            </div>
            <p class="lp-empty__title">
              {{ hasConnectedEdge ? 'No Edge attached to this agent' : 'No Edge connected' }}
            </p>
            <p class="lp-empty__copy">
              <template v-if="hasConnectedEdge">
                Local projects run through a Harness agent on a connected Edge. Use a Harness agent, or
                <a
                  v-if="connectEdgeHref"
                  :href="connectEdgeHref"
                  class="lp-empty__link"
                  :aria-disabled="busy ? 'true' : undefined"
                  :tabindex="busy ? -1 : undefined"
                  data-connect-edge-link
                  @click="onConnectEdgeClick"
                >connect a new Edge</a><button
                  v-else
                  type="button"
                  class="lp-empty__link lp-empty__link--btn"
                  :disabled="busy"
                  data-connect-edge-link
                  @click="onConnectEdgeClick"
                >connect a new Edge</button>.
              </template>
              <template v-else>
                Local projects run on folders from your own machine.
                <a
                  v-if="connectEdgeHref"
                  :href="connectEdgeHref"
                  class="lp-empty__link"
                  :aria-disabled="busy ? 'true' : undefined"
                  :tabindex="busy ? -1 : undefined"
                  data-connect-edge-link
                  @click="onConnectEdgeClick"
                >Connect an Edge</a>
                <button
                  v-else
                  type="button"
                  class="lp-empty__link lp-empty__link--btn"
                  :disabled="busy"
                  data-connect-edge-link
                  @click="onConnectEdgeClick"
                >Connect an Edge</button>
                to get started.
              </template>
            </p>
          </div>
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
              v-if="effectiveMode === 'cloud'"
              type="button"
              class="lp-pill lp-pill--primary"
              :disabled="busy || !cloudDisplayName.trim()"
              data-cloud-project-submit
              @click="saveHosted"
            >
              <Loader2 v-if="saving" :size="13" class="k-spin" aria-hidden="true" />
              <span>{{ saving ? 'Creating…' : 'Create Project' }}</span>
            </button>
            <button
              v-else-if="dirs.length || isEditing"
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
      v-if="catalog"
      :open="pickerOpen"
      :browse-supported="true"
      :browse="(path) => client.browseFolders(agentName, path)"
      :existing-paths="dirs.map(d => d.path)"
      @select="onPickFolder"
      @close="pickerOpen = false"
    />
  </Teleport>
</template>

