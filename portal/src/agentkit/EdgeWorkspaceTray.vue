<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  Check,
  ChevronDown,
  Cloud,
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
  X,
} from 'lucide-vue-next'
import { ensureAgentUIStyles } from './styles'
import { restoreFocusTarget, trapTabInContainer, isEscapeDismissEvent } from '../portalkit/focusTrap'
import ConfigureBranchesModal from './ConfigureBranchesModal.vue'
import LocalProjectModal, { type RemovedLocalProjectEvent } from './LocalProjectModal.vue'
import type {
  EdgeFolderCatalog,
  EdgeWorkspaceClient,
  EdgeWorkspaceSetting,
  FolderBranchesResponse,
  HostedProjectOption,
  LocalProjectEntry,
  WorkspaceLocalProject,
  WorktreeSummary,
} from './edgeWorkspace'

const props = withDefaults(defineProps<{
  client: EdgeWorkspaceClient
  agentName: string
  catalog?: EdgeFolderCatalog | null
  hostedProjects?: readonly HostedProjectOption[]
  selectedHostedProject?: string
  allowHostedProjectSwitch?: boolean
  canCreateHostedProject?: boolean
  connectEdgeHref?: string
  connectCodeHref?: string
  hasConnectedEdge?: boolean
  allLocalProjects?: readonly WorkspaceLocalProject[]
  canSwitchAgent?: boolean
  modelValue: EdgeWorkspaceSetting | null
  disabled?: boolean
}>(), {
  allowHostedProjectSwitch: true,
})

const emit = defineEmits<{
  'update:modelValue': [value: EdgeWorkspaceSetting | null]
  'select-hosted-project': [projectName: string]
  'imported-hosted-project': [projectName: string]
  'select-local-project-on-edge': [project: WorkspaceLocalProject]
  'connect-edge': [event: MouseEvent]
  'connect-code': [event: MouseEvent]
}>()

ensureAgentUIStyles()

const trayEl = ref<HTMLElement | null>(null)
const projectTriggerRef = ref<HTMLElement | null>(null)
const worktreeTriggerRef = ref<HTMLElement | null>(null)
const projectMenuRef = ref<HTMLElement | null>(null)
const worktreeMenuRef = ref<HTMLElement | null>(null)
const openMenu = ref<'project' | 'worktree' | null>(null)
const desktopViewport = ref(typeof window === 'undefined' || typeof window.matchMedia !== 'function' ? true : window.matchMedia('(min-width: 768px)').matches)
const desktopMenuStyle = ref<Record<string, string>>({})
let viewportQuery: MediaQueryList | null = null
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
const canCreateHosted = computed(() =>
  Boolean(props.canCreateHostedProject && props.allowHostedProjectSwitch !== false && props.client.createHostedProject),
)
const canCreateAnyProject = computed(() => Boolean(props.catalog || canCreateHosted.value))

const activeHostedProject = computed<HostedProjectOption | null>(() => {
  const name = props.selectedHostedProject?.trim()
  if (!name) return null
  return props.hostedProjects?.find(p => p.name === name) ?? { name, displayName: name }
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

function defaultBaseRefFor(folderId: string): string {
  const loaded = branchesByFolder.value[folderId]
  if (!loaded) return ''
  return loaded.defaultBaseRef || loaded.currentBranch || ''
}

const customBranchCount = computed(() => {
  let n = 0
  for (const f of selectedGitFolders.value) {
    const picked = props.modelValue?.baseRefs?.[f.id] ?? props.modelValue?.baseRef
    if (!picked) continue
    if (!branchesByFolder.value[f.id]) {
      n++
      continue
    }
    const defaultRef = defaultBaseRefFor(f.id)
    if (picked !== defaultRef) n++
  }
  return n
})

const filteredWorktrees = computed(() => {
  const q = worktreeQuery.value.trim().toLowerCase()
  if (!q) return worktrees.value
  return worktrees.value.filter(w => w.name.toLowerCase().includes(q) || (w.branch ?? '').toLowerCase().includes(q))
})

function updateDesktopMenuPosition() {
  if (!desktopViewport.value || !openMenu.value || typeof window === 'undefined') {
    desktopMenuStyle.value = {}
    return
  }
  const trigger = openMenu.value === 'project' ? projectTriggerRef.value : worktreeTriggerRef.value
  if (!trigger) return
  const rect = trigger.getBoundingClientRect()
  const maxW = Math.min(openMenu.value === 'worktree' ? 340 : 300, window.innerWidth - 16)
  const left = Math.max(8, Math.min(rect.left, window.innerWidth - maxW - 8))
  const bottom = Math.max(8, window.innerHeight - rect.top + 8)
  desktopMenuStyle.value = {
    position: 'fixed',
    left: `${Math.round(left)}px`,
    bottom: `${Math.round(bottom)}px`,
    top: 'auto',
    right: 'auto',
    maxWidth: `${Math.round(maxW)}px`,
    maxHeight: `${Math.min(420, Math.max(120, Math.round(rect.top - 16)))}px`,
  }
}

function toggleMenu(name: 'project' | 'worktree') {
  if (props.disabled) return
  if (openMenu.value === name) {
    openMenu.value = null
    return
  }
  openMenu.value = name
  updateDesktopMenuPosition()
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
  if (!mv) return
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
  const defaultRef = defaultBaseRefFor(folderId)
  if (!branch || (defaultRef && branch === defaultRef)) {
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
    const res = await props.client.listWorktrees(props.agentName, mv.primaryFolderId, mv.additionalFolderIds ?? [])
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
      const res = await props.client.listBranches(props.agentName, f.id)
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

function onCreatedHosted(projectName: string, meta?: { imported?: boolean; batchCount?: number; partialFailure?: boolean }) {
  if (meta?.partialFailure) return
  emit('update:modelValue', null)
  if (meta?.imported) emit('imported-hosted-project', projectName)
  else emit('select-hosted-project', projectName)
  openMenu.value = null
  editingProject.value = null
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

function onDocClick(e: Event) {
  if (!openMenu.value) return
  const target = e.target as Node | null
  if (!target) return
  if (trayEl.value?.contains(target)) return
  if (projectMenuRef.value?.contains(target)) return
  if (worktreeMenuRef.value?.contains(target)) return
  openMenu.value = null
}

function onViewportChange(event: MediaQueryListEvent | MediaQueryList) {
  desktopViewport.value = event.matches
  updateDesktopMenuPosition()
}

function closeMenu(restoreFocus = false) {
  const prev = openMenu.value
  openMenu.value = null
  if (restoreFocus && prev) {
    restoreFocusTarget(prev === 'project' ? projectTriggerRef.value : worktreeTriggerRef.value)
  }
}

function onKeydown(e: KeyboardEvent) {
  if (!openMenu.value || modalOpen.value || branchesModalOpen.value) return
  if (e.key === 'Tab' && !desktopViewport.value) {
    trapTabInContainer(e, openMenu.value === 'project' ? projectMenuRef.value : worktreeMenuRef.value)
    return
  }
  if (isEscapeDismissEvent(e)) {
    e.preventDefault()
    e.stopPropagation()
    closeMenu(true)
  }
}

watch(
  [() => props.agentName, () => props.catalog?.edgeKind, () => props.catalog?.edgeName],
  ([nextAgent, , nextEdgeName], [prevAgent, , prevEdgeName]) => {
    worktreesSeq++
    branchesSeq++
    worktreesLoading.value = false
    worktreesError.value = ''
    worktrees.value = []
    branchesLoading.value = {}
    branchesByFolder.value = {}
    branchesError.value = ''
    const edgeFlicker = nextAgent === prevAgent && (!prevEdgeName || !nextEdgeName)
    if (edgeFlicker) return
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
  [
    () => props.modelValue?.primaryFolderId,
    () => props.modelValue?.folderSetId,
    () => (props.modelValue?.additionalFolderIds ?? []).join(','),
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
  if (typeof window.matchMedia === 'function') {
    viewportQuery = window.matchMedia('(min-width: 768px)')
    desktopViewport.value = viewportQuery.matches
    viewportQuery.addEventListener?.('change', onViewportChange)
  }
  document.addEventListener('pointerdown', onDocClick, true)
  window.addEventListener('keydown', onKeydown, true)
  window.addEventListener('resize', updateDesktopMenuPosition)
  window.addEventListener('scroll', updateDesktopMenuPosition, true)
})
onBeforeUnmount(() => {
  viewportQuery?.removeEventListener?.('change', onViewportChange)
  document.removeEventListener('pointerdown', onDocClick, true)
  window.removeEventListener('keydown', onKeydown, true)
  window.removeEventListener('resize', updateDesktopMenuPosition)
  window.removeEventListener('scroll', updateDesktopMenuPosition, true)
})
</script>

<template>
  <div ref="trayEl" class="ew-tray" data-edge-workspace-tray>
    <div class="ew-tray__controls">
      <!-- 1. Unified Project selector (Hosted + Local) -->
      <div class="ew-tray__slot">
        <button
          v-if="catalog && !catalog.projects.length && !showHostedProjects && !activeHostedProject && !canCreateHosted"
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
            ref="projectTriggerRef"
            type="button"
            class="ew-tray__btn"
            :class="{ 'is-open': openMenu === 'project' }"
            :disabled="disabled"
            :aria-expanded="openMenu === 'project' ? 'true' : 'false'"
            data-edge-project-trigger
            @click="toggleMenu('project')"
          >
            <Cloud v-if="activeHostedProject" :size="13" class="ew-tray__icon--hosted" aria-hidden="true" />
            <Layers v-else-if="activeProject?.kind === 'set'" :size="13" class="ew-tray__icon--local" aria-hidden="true" />
            <FolderGit2 v-else-if="activeProject" :size="13" class="ew-tray__icon--local" aria-hidden="true" />
            <FolderMinus v-else :size="13" aria-hidden="true" />
            <span>{{ projectLabel }}</span>
            <ChevronDown :size="12" aria-hidden="true" />
          </button>

          <Teleport to="body">
            <div v-if="openMenu === 'project' && !desktopViewport" class="k-ai-mobile-sheet-backdrop" aria-hidden="true" @click="closeMenu(true)" />
            <div
              v-if="openMenu === 'project'"
              ref="projectMenuRef"
              class="ew-tray__menu ew-tray__menu--projects"
              :class="{ 'k-ai-mobile-sheet k-ai-mobile-sheet--framed': !desktopViewport }"
              :style="desktopViewport ? desktopMenuStyle : undefined"
              role="dialog"
              :aria-modal="!desktopViewport ? 'true' : undefined"
              aria-label="Choose Project"
            >
              <header v-if="!desktopViewport" class="k-ai-mobile-sheet__head">
                <h2 class="k-ai-mobile-sheet__title">Choose project</h2>
                <button type="button" class="k-ai-mobile-sheet__btn" aria-label="Close" @click="closeMenu(true)">
                  <X :size="18" :stroke-width="1.9" aria-hidden="true" />
                </button>
              </header>
              <div :class="{ 'k-ai-mobile-sheet__body': !desktopViewport }">
            <template v-if="showHostedProjects">
              <div class="ew-tray__section-head">Hosted Projects</div>
              <button
                v-for="hp in hostedProjects"
                :key="`hosted-${hp.name}`"
                type="button"
                class="ew-tray__item ew-tray__item--single"
                :class="{ 'is-selected': selectedHostedProject === hp.name }"
                title="Railgrid App"
                @click="pickHostedProject(hp.name)"
              >
                <Cloud :size="14" class="ew-tray__icon ew-tray__icon--hosted" aria-hidden="true" />
                <span class="ew-tray__item-title">{{ hp.displayName?.trim() || hp.name }}</span>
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
                  class="ew-tray__item ew-tray__item--single ew-tray__item--grow"
                  :title="proj.folders.map(f => f.id).join(', ')"
                  @click="pickProject(proj)"
                >
                  <Layers v-if="proj.kind === 'set'" :size="14" class="ew-tray__icon ew-tray__icon--local" aria-hidden="true" />
                  <FolderGit2 v-else :size="14" class="ew-tray__icon ew-tray__icon--local" aria-hidden="true" />
                  <span class="ew-tray__item-title">{{ proj.displayName }}</span>
                  <span v-if="proj.folders.length > 1" class="ew-tray__meta">{{ proj.folders.length }}</span>
                  <span v-else-if="!proj.isGitProject" class="ew-tray__meta">non-git</span>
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
                class="ew-tray__item ew-tray__item--single"
                :title="lp.folders.map(f => f.id).join(', ')"
                @click="pickLocalProjectOnOtherEdge(lp)"
              >
                <Layers v-if="lp.kind === 'set'" :size="14" class="ew-tray__icon ew-tray__icon--local" aria-hidden="true" />
                <FolderGit2 v-else :size="14" class="ew-tray__icon ew-tray__icon--local" aria-hidden="true" />
                <span class="ew-tray__item-title">{{ lp.displayName }}</span>
                <span class="ew-tray__meta mono">{{ lp.edgeName }}</span>
              </button>
            </template>

            <template v-if="canCreateAnyProject">
              <div v-if="showHostedProjects || catalog?.projects.length || (canSwitchAgent && allLocalProjects?.length)" class="ew-tray__divider" />
              <button type="button" class="ew-tray__item ew-tray__item--single" data-edge-new-project @click="openCreateProject">
                <FolderPlus :size="14" class="ew-tray__icon" aria-hidden="true" />
                <span class="ew-tray__item-title">New Project</span>
              </button>
            </template>

            <div class="ew-tray__divider" />
            <button
              type="button"
              class="ew-tray__item ew-tray__item--single"
              :class="{ 'is-selected': !selectedHostedProject && !modelValue }"
              @click="clearProject"
            >
              <FolderMinus :size="14" class="ew-tray__icon" aria-hidden="true" />
              <span class="ew-tray__item-title">No Project</span>
              <Check v-if="!selectedHostedProject && !modelValue" :size="14" aria-hidden="true" />
            </button>
              </div>
            </div>
          </Teleport>
        </template>
      </div>

      <!-- 2. Checkout / Worktree selector -->
      <div v-if="showWorktreeControl" class="ew-tray__slot">
        <button
          ref="worktreeTriggerRef"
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

        <Teleport to="body">
          <div v-if="openMenu === 'worktree' && !desktopViewport" class="k-ai-mobile-sheet-backdrop" aria-hidden="true" @click="closeMenu(true)" />
          <div
            v-if="openMenu === 'worktree'"
            ref="worktreeMenuRef"
            class="ew-tray__menu ew-tray__menu--wide"
            :class="{ 'k-ai-mobile-sheet k-ai-mobile-sheet--framed': !desktopViewport }"
            :style="desktopViewport ? desktopMenuStyle : undefined"
            role="dialog"
            :aria-modal="!desktopViewport ? 'true' : undefined"
            aria-label="Choose checkout or worktree"
          >
            <header v-if="!desktopViewport" class="k-ai-mobile-sheet__head">
              <h2 class="k-ai-mobile-sheet__title">Checkout or worktree</h2>
              <button type="button" class="k-ai-mobile-sheet__btn" aria-label="Close" @click="closeMenu(true)">
                <X :size="18" :stroke-width="1.9" aria-hidden="true" />
              </button>
            </header>
            <div :class="{ 'k-ai-mobile-sheet__body': !desktopViewport }">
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
            <input v-model="worktreeQuery" type="text" aria-label="Search past worktrees" placeholder="Search past worktrees…" />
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
        </Teleport>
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
      v-if="canCreateAnyProject"
      :open="modalOpen"
      :client="client"
      :agent-name="agentName"
      :catalog="catalog ?? null"
      :can-create-hosted="canCreateHosted"
      :connect-edge-href="connectEdgeHref"
      :connect-code-href="connectCodeHref"
      :has-connected-edge="hasConnectedEdge"
      :editing-project="editingProject"
      @close="modalOpen = false; editingProject = null"
      @created="onCreated"
      @created-hosted="onCreatedHosted"
      @removed="onRemoved"
      @connect-edge="emit('connect-edge', $event)"
      @connect-code="emit('connect-code', $event)"
    />
  </div>
</template>

