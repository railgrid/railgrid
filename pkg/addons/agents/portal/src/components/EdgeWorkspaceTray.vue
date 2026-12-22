<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  AppWindow,
  Check,
  ChevronDown,
  FolderGit2,
  FolderMinus,
  FolderPlus,
  GitBranch,
  GitFork,
  Layers,
  Loader2,
  Monitor,
  Search,
  Settings,
} from 'lucide-vue-next'
import type { EdgeFolderCatalog, LocalProjectEntry, WorkspaceLocalProject } from '../agent-config'
import type { ApiClient } from '../api'
import type { ProjectSummary } from '../projectsApi'
import type { AppStore } from '../store'
import type { EdgeWorkspaceSetting, FolderBranchesResponse, WorktreeSummary } from '../types'
import ConfigureBranchesModal from './ConfigureBranchesModal.vue'
import LocalProjectModal, { type RemovedLocalProjectEvent } from './LocalProjectModal.vue'

const props = defineProps<{
  api: ApiClient
  store: AppStore
  agentName: string
  catalog?: EdgeFolderCatalog | null
  hostedProjects?: readonly ProjectSummary[]
  selectedHostedProject?: string
  allowHostedProjectSwitch?: boolean
  allLocalProjects?: readonly WorkspaceLocalProject[]
  canSwitchAgent?: boolean
  modelValue: EdgeWorkspaceSetting | null
  disabled?: boolean
}>()

const emit = defineEmits<{
  'update:modelValue': [value: EdgeWorkspaceSetting | null]
  'select-hosted-project': [projectName: string]
  'select-local-project-on-edge': [project: WorkspaceLocalProject]
}>()

const trayEl = ref<HTMLElement | null>(null)
const openMenu = ref<'project' | 'worktree' | null>(null)
const branchesModalOpen = ref(false)
const modalOpen = ref(false)
const editingProject = ref<LocalProjectEntry | null>(null)
const worktreeQuery = ref('')

const worktreesLoading = ref(false)
const worktreesError = ref('')
const worktrees = ref<WorktreeSummary[]>([])

const branchesLoading = ref<Record<string, boolean>>({})
const branchesByFolder = ref<Record<string, FolderBranchesResponse>>({})
const branchesError = ref('')

let worktreesSeq = 0
let branchesSeq = 0

const showHostedProjects = computed(() =>
  props.allowHostedProjectSwitch !== false && Boolean(props.hostedProjects?.length),
)

const activeHostedProject = computed<ProjectSummary | null>(() => {
  const name = props.selectedHostedProject?.trim()
  if (!name) return null
  return props.hostedProjects?.find(p => p.name === name) ?? { name, displayName: name } as ProjectSummary
})

const activeProject = computed<LocalProjectEntry | null>(() => {
  if (props.selectedHostedProject) return null
  const cat = props.catalog
  const mv = props.modelValue
  if (!cat || !mv) return null
  if (mv.folderSetId) {
    const setMatch = cat.projects.find(p => p.kind === 'set' && p.id === mv.folderSetId)
    return setMatch ?? null
  }
  const singleMatch = cat.projects.find(
    p => p.kind === 'folder' && p.primaryFolderId === mv.primaryFolderId && !(mv.additionalFolderIds?.length),
  )
  if (singleMatch) return singleMatch
  // Ad-hoc fallback for legacy/direct multi-folder binding (require primary folder ready)
  const primary = cat.folders.find(f => f.id === mv.primaryFolderId)
  if (!primary) return null
  const ids = [mv.primaryFolderId, ...(mv.additionalFolderIds ?? [])]
  const memberFolders = ids.map(id => cat.folders.find(f => f.id === id)).filter((f): f is NonNullable<typeof f> => Boolean(f))
  const blocker = memberFolders.find(f => !f.allowDirect)
  const isGitProject = Boolean(primary.isGitRepo)
  return {
    id: mv.primaryFolderId,
    kind: 'folder',
    displayName: primary.displayName?.trim() || mv.primaryFolderId,
    primaryFolderId: mv.primaryFolderId,
    additionalFolderIds: mv.additionalFolderIds ?? [],
    folders: memberFolders,
    isGitProject,
    allowDirectAll: !blocker,
    ...(blocker ? { directBlockerName: blocker.displayName?.trim() || blocker.id } : {}),
    defaultMode: !blocker && (!isGitProject || primary.defaultMode === 'direct') ? 'direct' : 'worktree',
  }
})

const pendingSpecProjectLabel = computed(() => {
  if (props.selectedHostedProject || activeProject.value) return ''
  const cat = props.catalog
  const mv = props.modelValue
  if (!cat || !mv) return ''
  if (mv.folderSetId) {
    const sp = cat.allSpecFolderSets.find(s => s.id === mv.folderSetId)
    if (sp) return `${sp.displayName?.trim() || sp.id} (not ready)`
  }
  const spFolder = cat.allSpecFolders.find(f => f.id === mv.primaryFolderId)
  if (spFolder) return `${spFolder.displayName?.trim() || spFolder.id} (not ready)`
  return ''
})

const selectedGitFolders = computed(() => activeProject.value?.folders.filter(f => f.isGitRepo) ?? [])

const isReusingWorktree = computed(() =>
  Boolean(props.modelValue?.reuseWorkspaceKey || (props.modelValue?.externalWorktreePaths && Object.keys(props.modelValue.externalWorktreePaths).length)),
)

const showWorktreeControl = computed(() => Boolean(
  !props.selectedHostedProject && props.catalog && activeProject.value && selectedGitFolders.value.length > 0,
))
const showBranchControl = computed(() => showWorktreeControl.value && props.modelValue?.mode !== 'direct' && !isReusingWorktree.value)

const projectLabel = computed(() => {
  if (activeHostedProject.value) {
    return activeHostedProject.value.displayName?.trim() || activeHostedProject.value.name
  }
  const cat = props.catalog
  if (cat && !cat.projects.length && !showHostedProjects.value) {
    return `Connect a local project on ${cat.edgeName}`
  }
  if (!cat || !props.modelValue) return 'No Project'
  if (!activeProject.value) {
    return pendingSpecProjectLabel.value || 'No Project'
  }
  const extra = props.modelValue.folderSetId ? 0 : (props.modelValue.additionalFolderIds?.length ?? 0)
  return extra ? `${activeProject.value.displayName} +${extra}` : activeProject.value.displayName
})

const worktreeLabel = computed(() => {
  const mv = props.modelValue
  if (!mv) return 'New Worktree'
  if (mv.mode === 'direct') return 'Local Checkout'
  if (isReusingWorktree.value) return mv.worktreeLabel || mv.reuseWorkspaceKey || 'Reused Worktree'
  return 'New Worktree'
})

const customBranchCount = computed(() => {
  let n = 0
  for (const f of selectedGitFolders.value) {
    const picked = props.modelValue?.baseRefs?.[f.id] ?? props.modelValue?.baseRef
    const head = branchesByFolder.value[f.id]?.currentBranch || f.currentBranch
    if (picked && picked !== head) n++
  }
  return n
})

const filteredWorktrees = computed(() => {
  const q = worktreeQuery.value.trim().toLowerCase()
  if (!q) return worktrees.value
  return worktrees.value.filter(w => w.name.toLowerCase().includes(q) || (w.branch ?? '').toLowerCase().includes(q))
})

function toggleMenu(name: 'project' | 'worktree') {
  if (props.disabled) return
  if (openMenu.value === name) {
    openMenu.value = null
    return
  }
  openMenu.value = name
  if (name === 'worktree') void loadWorktrees()
}

function openBranchesModal() {
  if (props.disabled) return
  openMenu.value = null
  branchesModalOpen.value = true
  void loadBranches(true)
}

function pickHostedProject(projectName: string) {
  emit('select-hosted-project', projectName)
  openMenu.value = null
}

function pickLocalProjectOnOtherEdge(project: WorkspaceLocalProject) {
  emit('select-local-project-on-edge', project)
  openMenu.value = null
}

function pickProject(project: LocalProjectEntry) {
  emit('select-hosted-project', '')
  emit('update:modelValue', {
    ...(project.kind === 'set' ? { folderSetId: project.id } : {}),
    primaryFolderId: project.primaryFolderId,
    ...(project.additionalFolderIds.length ? { additionalFolderIds: [...project.additionalFolderIds] } : {}),
    mode: project.isGitProject ? project.defaultMode : (project.allowDirectAll ? 'direct' : 'worktree'),
  })
  openMenu.value = null
}

function clearProject() {
  emit('select-hosted-project', '')
  emit('update:modelValue', null)
  openMenu.value = null
}

function pickMode(mode: 'worktree' | 'direct') {
  const mv = props.modelValue
  const proj = activeProject.value
  if (!mv || !proj) return
  if (mode === 'direct' && !proj.allowDirectAll) return
  emit('update:modelValue', {
    primaryFolderId: mv.primaryFolderId,
    ...(mv.folderSetId ? { folderSetId: mv.folderSetId } : {}),
    ...(mv.additionalFolderIds?.length ? { additionalFolderIds: [...mv.additionalFolderIds] } : {}),
    mode,
  })
  openMenu.value = null
}

function pickWorktree(wt: WorktreeSummary) {
  const mv = props.modelValue
  if (!mv || wt.busy) return
  if (wt.external && wt.externalPaths) {
    emit('update:modelValue', {
      primaryFolderId: mv.primaryFolderId,
      ...(mv.folderSetId ? { folderSetId: mv.folderSetId } : {}),
      ...(mv.additionalFolderIds?.length ? { additionalFolderIds: [...mv.additionalFolderIds] } : {}),
      mode: 'worktree',
      externalWorktreePaths: { ...wt.externalPaths },
      worktreeLabel: wt.name,
    })
  } else if (wt.workspaceKey) {
    emit('update:modelValue', {
      primaryFolderId: mv.primaryFolderId,
      ...(mv.folderSetId ? { folderSetId: mv.folderSetId } : {}),
      ...(mv.additionalFolderIds?.length ? { additionalFolderIds: [...mv.additionalFolderIds] } : {}),
      mode: 'worktree',
      reuseWorkspaceKey: wt.workspaceKey,
      worktreeLabel: wt.name,
    })
  }
  openMenu.value = null
}

function pickBranch(folderId: string, branch: string) {
  const mv = props.modelValue
  if (!mv) return
  const nextRefs: Record<string, string> = {}
  if (mv.baseRef) {
    for (const f of selectedGitFolders.value) {
      nextRefs[f.id] = mv.baseRef
    }
  }
  Object.assign(nextRefs, mv.baseRefs ?? {})
  const folder = selectedGitFolders.value.find(f => f.id === folderId)
  const head = branchesByFolder.value[folderId]?.currentBranch || folder?.currentBranch
  if (!branch || (head && branch === head)) {
    delete nextRefs[folderId]
  } else {
    nextRefs[folderId] = branch
  }
  const hasRefs = Object.keys(nextRefs).length > 0
  emit('update:modelValue', {
    primaryFolderId: mv.primaryFolderId,
    ...(mv.folderSetId ? { folderSetId: mv.folderSetId } : {}),
    ...(mv.additionalFolderIds?.length ? { additionalFolderIds: [...mv.additionalFolderIds] } : {}),
    mode: 'worktree',
    ...(hasRefs ? { baseRefs: nextRefs } : {}),
  })
}

async function loadWorktrees() {
  const mv = props.modelValue
  if (!mv) return
  const seq = ++worktreesSeq
  worktreesLoading.value = true
  worktreesError.value = ''
  try {
    const res = await props.api.listAgentEdgeWorktrees(props.agentName, mv.primaryFolderId, mv.additionalFolderIds ?? [])
    if (seq !== worktreesSeq) return
    worktrees.value = res.worktrees ?? []
  } catch (e) {
    if (seq !== worktreesSeq) return
    worktreesError.value = e instanceof Error ? e.message : 'Could not list past worktrees.'
    worktrees.value = []
  } finally {
    if (seq === worktreesSeq) worktreesLoading.value = false
  }
}

async function loadBranches(force = false) {
  const seq = ++branchesSeq
  branchesError.value = ''
  await Promise.all(selectedGitFolders.value.map(async f => {
    if (!force && branchesByFolder.value[f.id]) return
    branchesLoading.value = { ...branchesLoading.value, [f.id]: true }
    try {
      const res = await props.api.listAgentEdgeBranches(props.agentName, f.id)
      if (seq !== branchesSeq) return
      branchesByFolder.value = { ...branchesByFolder.value, [f.id]: res }
    } catch (e) {
      if (seq !== branchesSeq) return
      branchesError.value = e instanceof Error ? e.message : `Could not load branches for ${f.id}.`
    } finally {
      if (seq === branchesSeq) {
        branchesLoading.value = { ...branchesLoading.value, [f.id]: false }
      }
    }
  }))
}

function onCreated(setting: EdgeWorkspaceSetting) {
  emit('select-hosted-project', '')
  emit('update:modelValue', setting)
  branchesSeq++
  branchesByFolder.value = {}
}

function openCreateProject() {
  editingProject.value = null
  openMenu.value = null
  modalOpen.value = true
}

function openEditProject(project: LocalProjectEntry) {
  editingProject.value = project
  openMenu.value = null
  modalOpen.value = true
}

function onRemoved(payload: RemovedLocalProjectEvent) {
  const mv = props.modelValue
  const active = activeProject.value
  const hitActive = active && active.kind === payload.kind && active.id === payload.id
  const hitUnreadySet = Boolean(payload.kind === 'set' && mv?.folderSetId === payload.id)
  const hitCascade = Boolean(mv?.folderSetId && payload.cascadeRemovedSetIds?.includes(mv.folderSetId))
  const hitMember = Boolean(
    payload.kind === 'folder' && mv && (
      mv.primaryFolderId === payload.id
      || (mv.additionalFolderIds ?? []).includes(payload.id)
    ),
  )
  if (hitActive || hitUnreadySet || hitCascade || hitMember) {
    emit('update:modelValue', null)
  }
  editingProject.value = null
}

function onDocClick(e: MouseEvent) {
  if (openMenu.value && trayEl.value && !trayEl.value.contains(e.target as Node)) {
    openMenu.value = null
  }
}

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && openMenu.value && !modalOpen.value && !branchesModalOpen.value) {
    e.preventDefault()
    e.stopPropagation()
    openMenu.value = null
  }
}

watch(
  () => [props.agentName, props.catalog?.edgeKind, props.catalog?.edgeName],
  () => {
    worktreesSeq++
    branchesSeq++
    worktreesLoading.value = false
    worktreesError.value = ''
    worktrees.value = []
    branchesLoading.value = {}
    branchesByFolder.value = {}
    branchesError.value = ''
    openMenu.value = null
    modalOpen.value = false
    editingProject.value = null
    branchesModalOpen.value = false
  },
)

watch(showBranchControl, (show) => {
  if (!show && branchesModalOpen.value) {
    branchesModalOpen.value = false
  }
})

watch(
  () => [
    props.modelValue?.primaryFolderId,
    props.modelValue?.folderSetId,
    (props.modelValue?.additionalFolderIds ?? []).join(','),
  ],
  () => {
    worktreesSeq++
    branchesSeq++
    worktreesLoading.value = false
    worktreesError.value = ''
    worktrees.value = []
    branchesLoading.value = {}
    branchesByFolder.value = {}
    branchesError.value = ''
    branchesModalOpen.value = false
  },
)

onMounted(() => {
  document.addEventListener('mousedown', onDocClick)
  window.addEventListener('keydown', onKeydown, true)
})
onBeforeUnmount(() => {
  document.removeEventListener('mousedown', onDocClick)
  window.removeEventListener('keydown', onKeydown, true)
})
</script>

<template>
  <div ref="trayEl" class="ew-tray" data-edge-workspace-tray>
    <div class="ew-tray__controls">
      <!-- 1. Unified Project selector (Hosted + Local) -->
      <div class="ew-tray__slot">
        <button
          v-if="catalog && !catalog.projects.length && !showHostedProjects && !activeHostedProject"
          type="button"
          class="ew-tray__btn ew-tray__btn--connect"
          :disabled="disabled"
          @click="openCreateProject"
        >
          <FolderPlus :size="13" aria-hidden="true" />
          <span>{{ projectLabel }}</span>
        </button>

        <template v-else>
          <button
            type="button"
            class="ew-tray__btn"
            :class="{ 'is-open': openMenu === 'project' }"
            :disabled="disabled"
            :aria-expanded="openMenu === 'project' ? 'true' : 'false'"
            data-edge-project-trigger
            @click="toggleMenu('project')"
          >
            <AppWindow v-if="activeHostedProject" :size="13" class="ew-tray__icon--hosted" aria-hidden="true" />
            <Layers v-else-if="activeProject?.kind === 'set'" :size="13" class="ew-tray__icon--local" aria-hidden="true" />
            <FolderGit2 v-else-if="activeProject" :size="13" class="ew-tray__icon--local" aria-hidden="true" />
            <FolderMinus v-else :size="13" aria-hidden="true" />
            <span>{{ projectLabel }}</span>
            <ChevronDown :size="12" aria-hidden="true" />
          </button>

          <div v-if="openMenu === 'project'" class="ew-tray__menu ew-tray__menu--wide" role="dialog" aria-label="Choose Project">
            <template v-if="showHostedProjects">
              <div class="ew-tray__section-head">Hosted Projects</div>
              <button
                v-for="hp in hostedProjects"
                :key="`hosted-${hp.name}`"
                type="button"
                class="ew-tray__item"
                :class="{ 'is-selected': selectedHostedProject === hp.name }"
                @click="pickHostedProject(hp.name)"
              >
                <AppWindow :size="14" class="ew-tray__icon ew-tray__icon--hosted" aria-hidden="true" />
                <span class="ew-tray__item-text">
                  <span class="ew-tray__item-title">{{ hp.displayName?.trim() || hp.name }}</span>
                  <span class="ew-tray__item-sub">Railgrid App</span>
                </span>
                <Check v-if="selectedHostedProject === hp.name" :size="14" aria-hidden="true" />
              </button>
              <div v-if="catalog || (canSwitchAgent && allLocalProjects?.length)" class="ew-tray__divider" />
            </template>

            <template v-if="catalog">
              <div class="ew-tray__section-head">
                <span>Local Projects · <span class="mono">{{ catalog.edgeName }}</span></span>
              </div>
              <div
                v-for="proj in catalog.projects"
                :key="`${proj.kind}-${proj.id}`"
                class="ew-tray__item-row"
                :class="{ 'is-selected': !selectedHostedProject && activeProject?.kind === proj.kind && activeProject?.id === proj.id }"
              >
                <button
                  type="button"
                  class="ew-tray__item ew-tray__item--grow"
                  @click="pickProject(proj)"
                >
                  <Layers v-if="proj.kind === 'set'" :size="14" class="ew-tray__icon ew-tray__icon--local" aria-hidden="true" />
                  <FolderGit2 v-else :size="14" class="ew-tray__icon ew-tray__icon--local" aria-hidden="true" />
                  <span class="ew-tray__item-text">
                    <span class="ew-tray__item-title">{{ proj.displayName }}</span>
                    <span class="ew-tray__item-sub mono">
                      {{ proj.folders.map(f => f.id).join(', ') }}
                      <template v-if="!proj.isGitProject"> · non-git</template>
                    </span>
                  </span>
                </button>
                <button
                  type="button"
                  class="ew-tray__gear"
                  :title="`Edit ${proj.displayName}`"
                  :aria-label="`Edit ${proj.displayName}`"
                  @click.stop="openEditProject(proj)"
                >
                  <Settings :size="13" aria-hidden="true" />
                </button>
                <Check v-if="!selectedHostedProject && activeProject?.kind === proj.kind && activeProject?.id === proj.id" :size="14" class="ew-tray__row-check" aria-hidden="true" />
              </div>

              <button type="button" class="ew-tray__item" @click="openCreateProject">
                <FolderPlus :size="14" class="ew-tray__icon" aria-hidden="true" />
                <span class="ew-tray__item-title">New Local Project…</span>
              </button>
            </template>
            <template v-else-if="canSwitchAgent && allLocalProjects?.length">
              <div class="ew-tray__section-head">
                <span>Local Projects</span>
                <span class="ew-tray__section-hint">Harness</span>
              </div>
              <button
                v-for="lp in allLocalProjects"
                :key="lp.key"
                type="button"
                class="ew-tray__item"
                @click="pickLocalProjectOnOtherEdge(lp)"
              >
                <Layers v-if="lp.kind === 'set'" :size="14" class="ew-tray__icon ew-tray__icon--local" aria-hidden="true" />
                <FolderGit2 v-else :size="14" class="ew-tray__icon ew-tray__icon--local" aria-hidden="true" />
                <span class="ew-tray__item-text">
                  <span class="ew-tray__item-title">{{ lp.displayName }}</span>
                  <span class="ew-tray__item-sub mono">{{ lp.edgeName }} · {{ lp.folders.map(f => f.id).join(', ') }}</span>
                </span>
                <span class="ew-tray__tag">Switch</span>
              </button>
            </template>

            <div class="ew-tray__divider" />
            <button
              type="button"
              class="ew-tray__item"
              :class="{ 'is-selected': !selectedHostedProject && !modelValue }"
              @click="clearProject"
            >
              <FolderMinus :size="14" class="ew-tray__icon" aria-hidden="true" />
              <span class="ew-tray__item-text">
                <span class="ew-tray__item-title">No Project</span>
                <span class="ew-tray__item-sub">Unscoped conversation</span>
              </span>
              <Check v-if="!selectedHostedProject && !modelValue" :size="14" aria-hidden="true" />
            </button>
          </div>
        </template>
      </div>

      <!-- 2. Checkout / Worktree selector -->
      <div v-if="showWorktreeControl" class="ew-tray__slot">
        <button
          type="button"
          class="ew-tray__btn"
          :class="{ 'is-open': openMenu === 'worktree' }"
          :disabled="disabled"
          :aria-expanded="openMenu === 'worktree' ? 'true' : 'false'"
          data-edge-worktree-trigger
          @click="toggleMenu('worktree')"
        >
          <Monitor v-if="modelValue?.mode === 'direct'" :size="13" aria-hidden="true" />
          <GitFork v-else :size="13" aria-hidden="true" />
          <span>{{ worktreeLabel }}</span>
          <ChevronDown :size="12" aria-hidden="true" />
        </button>

        <div v-if="openMenu === 'worktree'" class="ew-tray__menu ew-tray__menu--wide" role="dialog" aria-label="Choose checkout or worktree">
          <button
            type="button"
            class="ew-tray__item"
            :class="{ 'is-selected': modelValue?.mode === 'direct' }"
            :disabled="!activeProject?.allowDirectAll"
            @click="pickMode('direct')"
          >
            <Monitor :size="14" class="ew-tray__icon" aria-hidden="true" />
            <span class="ew-tray__item-text">
              <span class="ew-tray__item-title">Local Checkout</span>
              <span class="ew-tray__item-sub">
                {{ activeProject?.allowDirectAll
                  ? `Work directly in ${selectedGitFolders.map(f => `${f.id}/`).join(', ')}`
                  : `Disabled — ${activeProject?.directBlockerName}/ disallows direct editing` }}
              </span>
            </span>
            <Check v-if="modelValue?.mode === 'direct'" :size="14" aria-hidden="true" />
          </button>

          <button
            type="button"
            class="ew-tray__item"
            :class="{ 'is-selected': modelValue?.mode !== 'direct' && !isReusingWorktree }"
            @click="pickMode('worktree')"
          >
            <GitFork :size="14" class="ew-tray__icon" aria-hidden="true" />
            <span class="ew-tray__item-text">
              <span class="ew-tray__item-title">New Worktree</span>
              <span class="ew-tray__item-sub">Worktree from {{ selectedGitFolders.map(f => `${f.id}/`).join(', ') }}</span>
            </span>
            <Check v-if="modelValue?.mode !== 'direct' && !isReusingWorktree" :size="14" aria-hidden="true" />
          </button>

          <div class="ew-tray__divider" />
          <div class="ew-tray__search">
            <Search :size="12" aria-hidden="true" />
            <input v-model="worktreeQuery" type="text" placeholder="Search past worktrees…" />
          </div>

          <div v-if="worktreesLoading" class="ew-tray__empty">
            <Loader2 :size="13" class="k-spin" aria-hidden="true" /> Loading worktrees…
          </div>
          <div v-else-if="worktreesError" class="ew-tray__empty">{{ worktreesError }}</div>
          <div v-else-if="!filteredWorktrees.length" class="ew-tray__empty">No past worktrees found</div>
          <div v-else class="ew-tray__scroll">
            <button
              v-for="wt in filteredWorktrees"
              :key="wt.path"
              type="button"
              class="ew-tray__item ew-tray__item--compact"
              :class="{ 'is-selected': (wt.workspaceKey && modelValue?.reuseWorkspaceKey === wt.workspaceKey) || (wt.external && modelValue?.externalWorktreePaths?.[activeProject?.primaryFolderId ?? ''] === wt.path) }"
              :disabled="wt.busy"
              @click="pickWorktree(wt)"
            >
              <span class="ew-tray__item-text">
                <span class="ew-tray__item-title mono">{{ wt.name }}</span>
                <span v-if="wt.branch && wt.branch !== wt.name" class="ew-tray__item-sub mono">{{ wt.branch }}</span>
              </span>
              <span v-if="wt.busy" class="ew-tray__tag">busy</span>
              <span v-else-if="wt.external" class="ew-tray__tag ew-tray__tag--ext">external</span>
            </button>
          </div>
        </div>
      </div>
      <span v-else-if="activeProject && !selectedGitFolders.length" class="ew-tray__static">Local folder (non-git)</span>

      <!-- 3. Branches modal trigger -->
      <div v-if="showBranchControl" class="ew-tray__slot">
        <button
          type="button"
          class="ew-tray__btn"
          :class="{ 'is-open': branchesModalOpen }"
          :disabled="disabled"
          aria-haspopup="dialog"
          :aria-expanded="branchesModalOpen ? 'true' : 'false'"
          data-edge-branches-trigger
          @click="openBranchesModal"
        >
          <GitBranch :size="13" aria-hidden="true" />
          <span>Configure Branches</span>
          <span v-if="customBranchCount" class="ew-tray__count">{{ customBranchCount }}</span>
        </button>
      </div>
    </div>

    <!-- Ambient project scope / Edge indicator (informational, NOT a switcher) -->
    <span v-if="activeHostedProject" class="ew-tray__edge" title="Hosted Railgrid App">
      <span class="ew-tray__dot ew-tray__dot--hosted" aria-hidden="true" />
      <span>Railgrid App</span>
    </span>
    <span v-else-if="catalog" class="ew-tray__edge mono" :title="`Bound to ${catalog.edgeKind}/${catalog.edgeName}`">
      <span class="ew-tray__dot" aria-hidden="true" />
      <span>{{ catalog.edgeName }}</span>
    </span>

    <ConfigureBranchesModal
      :open="branchesModalOpen"
      :folders="selectedGitFolders"
      :base-refs="modelValue?.baseRefs"
      :base-ref="modelValue?.baseRef"
      :branches-by-folder="branchesByFolder"
      :branches-loading="branchesLoading"
      :error="branchesError"
      @select="pickBranch"
      @close="branchesModalOpen = false"
    />

    <LocalProjectModal
      v-if="catalog"
      :open="modalOpen"
      :api="api"
      :store="store"
      :agent-name="agentName"
      :catalog="catalog"
      :editing-project="editingProject"
      @close="modalOpen = false; editingProject = null"
      @created="onCreated"
      @removed="onRemoved"
    />
  </div>
</template>

<style scoped>
.ew-tray { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 6px; min-width: 0; }
.ew-tray__controls { display: flex; flex-wrap: wrap; align-items: center; gap: 2px; min-width: 0; }
.ew-tray__slot { position: relative; display: inline-flex; align-items: center; }
.ew-tray__btn { display: inline-flex; align-items: center; gap: 5px; height: 26px; padding: 0 8px; border: 0; border-radius: 999px; background: transparent; color: var(--color-text-secondary); font-size: 12px; font-weight: 500; cursor: pointer; white-space: nowrap; max-width: 240px; overflow: hidden; text-overflow: ellipsis; transition: background 120ms ease, color 120ms ease; }
.ew-tray__btn:hover:not(:disabled), .ew-tray__btn.is-open { background: var(--color-surface-hover); color: var(--color-text-primary); }
.ew-tray__btn:disabled { opacity: 0.45; cursor: not-allowed; }
.ew-tray__btn--connect { color: var(--color-accent); background: var(--color-accent-subtle); }
.ew-tray__static { font-size: 12px; color: var(--color-text-muted); padding: 0 8px; }
.ew-tray__edge { display: inline-flex; align-items: center; gap: 5px; height: 22px; padding: 0 8px; border-radius: 999px; font-size: 11px; color: var(--color-text-muted); background: var(--color-surface); border: 1px solid var(--color-border-subtle); white-space: nowrap; }
.ew-tray__dot { width: 6px; height: 6px; border-radius: 999px; background: var(--color-success); }
.ew-tray__dot--hosted { background: var(--color-accent); }
.ew-tray__icon--hosted { color: var(--color-accent); }
.ew-tray__icon--local { color: var(--color-success); }
.ew-tray__section-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 6px 9px 2px; font-size: 10px; font-weight: 600; text-transform: uppercase; letter-spacing: 0.06em; color: var(--color-text-muted); }
.ew-tray__section-hint { font-size: 9.5px; color: var(--color-accent); }
.ew-tray__menu { position: absolute; bottom: calc(100% + 8px); left: 0; z-index: 60; min-width: 256px; max-width: min(340px, calc(100vw - 32px)); max-height: min(420px, 65vh); overflow-y: auto; padding: 5px; border: 1px solid var(--color-border-default); border-radius: 10px; background: var(--color-surface-raised); box-shadow: 0 12px 32px rgba(0, 0, 0, 0.28); display: flex; flex-direction: column; gap: 2px; }
.ew-tray__menu--wide { min-width: 310px; }
.ew-tray__item { width: 100%; display: flex; align-items: center; gap: 8px; padding: 7px 9px; border: 0; border-radius: 6px; background: transparent; color: var(--color-text-primary); font-size: 12px; text-align: left; cursor: pointer; }
.ew-tray__item:hover:not(:disabled), .ew-tray__item.is-selected { background: var(--color-surface-hover); }
.ew-tray__item:disabled { opacity: 0.45; cursor: not-allowed; }
.ew-tray__item--compact { padding: 5px 8px; }
.ew-tray__item-row { display: flex; align-items: center; border-radius: 6px; padding-right: 6px; }
.ew-tray__item-row:hover, .ew-tray__item-row.is-selected { background: var(--color-surface-hover); }
.ew-tray__item--grow { flex: 1; min-width: 0; background: transparent !important; }
.ew-tray__gear { width: 24px; height: 24px; border: 0; border-radius: 5px; background: transparent; color: var(--color-text-muted); display: inline-flex; align-items: center; justify-content: center; cursor: pointer; opacity: 0; flex: none; transition: opacity 120ms ease, background 120ms ease, color 120ms ease; }
.ew-tray__item-row:hover .ew-tray__gear, .ew-tray__item-row:focus-within .ew-tray__gear { opacity: 1; }
.ew-tray__gear:hover { background: var(--color-surface); color: var(--color-text-primary); }
.ew-tray__row-check { color: var(--color-text-primary); flex: none; margin-left: 2px; }
.ew-tray__icon { color: var(--color-text-muted); flex: none; }
.ew-tray__item-text { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 1px; }
.ew-tray__item-title { font-weight: 500; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.ew-tray__item-sub { font-size: 11px; color: var(--color-text-muted); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.ew-tray__divider { height: 1px; background: var(--color-border-subtle); margin: 4px 2px; }
.ew-tray__search { display: flex; align-items: center; gap: 6px; padding: 0 8px; height: 28px; border: 1px solid var(--color-border-subtle); border-radius: 6px; background: var(--color-surface); margin: 0 2px 2px; color: var(--color-text-muted); }
.ew-tray__search input { flex: 1; min-width: 0; border: 0; outline: 0; background: transparent; color: var(--color-text-primary); font-size: 12px; }
.ew-tray__scroll { max-height: 180px; overflow-y: auto; display: flex; flex-direction: column; gap: 1px; }
.ew-tray__empty { padding: 10px 8px; font-size: 12px; color: var(--color-text-muted); text-align: center; display: flex; align-items: center; justify-content: center; gap: 6px; }
.ew-tray__tag { font-size: 10px; font-weight: 600; text-transform: uppercase; padding: 1px 5px; border-radius: 3px; background: var(--color-surface-hover); color: var(--color-text-muted); }
.ew-tray__tag--ext { color: var(--color-warning); background: color-mix(in srgb, var(--color-warning) 14%, transparent); }
.ew-tray__count { display: inline-flex; align-items: center; justify-content: center; min-width: 16px; height: 16px; padding: 0 5px; border-radius: 999px; font-size: 10px; font-weight: 600; background: var(--color-accent-subtle); color: var(--color-accent); }
.mono { font-family: var(--font-mono, ui-monospace, monospace); }
</style>
