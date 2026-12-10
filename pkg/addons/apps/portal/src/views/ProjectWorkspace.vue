<script setup lang="ts">
// The project workspace: v1's main layout. The conversation pane (the title
// bar, then the assistant workbench, which src/assistant/ owns) and, beside
// it, the workbench: its tab strip (Preview, Code, Publishing, History,
// Skills, Project Settings, and the New tab launcher), a resizable divider,
// and the open tab's panel. Hidden, the workbench gives the conversation the
// whole width; on a narrow screen one pane shows at a time.
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch, type Component } from 'vue'
import { AppWindow, ArrowLeft, Code2, GitBranch, GripVertical, History, LayoutGrid, Link2, Loader2, PanelLeft, PanelRight, Rocket, Settings2, Sparkles, Users } from 'lucide-vue-next'
import AIConversationIdentity from '@portal/agentkit/AIConversationIdentity.vue'
import AIPaneDivider from '@portal/agentkit/AIPaneDivider.vue'
import AIWorkbenchLauncher from '@portal/agentkit/AIWorkbenchLauncher.vue'
import AIWorkbenchTabs from '@portal/agentkit/AIWorkbenchTabs.vue'
import type { AIWorkbenchLauncherItemView, AIWorkbenchTabView } from '@portal/agentkit/ai'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import { api, isProjectAPINotFoundError, type ProjectCR } from '../api'
import { projectsWatch } from '../api/client'
import { watchCollection } from '@portal/portalkit/watch'
import AssistantWorkbench from '../assistant/AssistantWorkbench.vue'
import CodeExplorer from '../CodeExplorer.vue'
import SkillsWorkbench from '../SkillsWorkbench.vue'
import { contextFingerprint, errorText } from '../format'
import { applyRefusal, projectModel, projectReadiness, projectSetup, readinessPollDelay, refusalHolds, type Refusal } from '../projectReadiness'
import { pathFor, type WorkbenchRouteTab } from '../routes'
import {
  CONVERSATION_BASE_MIN_WIDTH,
  SPLIT_MAX_PERCENT,
  clampSplitPercentForWidth,
  parseSplitPercent,
  splitMinimumPercentForWidth,
  splitPercentFromPointer,
} from '../split'
import {
  WORKBENCH_SPLIT_KEY,
  WORKBENCH_VISIBILITY_KEY,
  activateWorkbenchTab,
  canonicalWorkbenchBuiltInTab,
  closeWorkbenchTab,
  createDefaultWorkbenchState,
  openWorkbenchBuiltInTab,
  parseWorkbenchState,
  readStorage,
  reorderWorkbenchTab,
  selectExistingWorkbenchTabFromLauncher,
  selectWorkbenchLauncherBuiltInTab,
  serializeWorkbenchState,
  workbenchStorageKey,
  writeStorage,
  type WorkbenchBuiltInTab,
  type WorkbenchState,
  type WorkbenchTabDescriptor,
  type WorkbenchTabDropPlacement,
} from '../workbench'
import type { Project, ProjectAssistantSkill, ProjectAssistantSkillsResponse, RailgridContext } from '../types'
import HistoryPane from './HistoryPane.vue'
import IntegrationsPane from './IntegrationsPane.vue'
import ProvidersPane from './ProvidersPane.vue'
import PreviewPane from './PreviewPane.vue'
import ProjectSettingsPane from './ProjectSettingsPane.vue'
import PublishingPane from './PublishingPane.vue'
import ProjectShare from '../ProjectShare.vue'

// The Share dialog (ProjectShare): who can open production and the preview.
const shareOpen = ref(false)
const shareButtonRef = ref<HTMLButtonElement | null>(null)
function openShare() { shareOpen.value = true }
function closeShare() {
  shareOpen.value = false
  void nextTick(() => shareButtonRef.value?.focus())
}

// initialMessage is the request the project was just created from: the
// assistant sends it as the first turn (AssistantWorkbench).
const props = defineProps<{ ctx: RailgridContext; name: string; tab?: WorkbenchRouteTab; initialMessage?: string }>()
const emit = defineEmits<{ back: []; deleted: []; 'tab-change': [tab: WorkbenchRouteTab | undefined]; 'initial-message': [] }>()

const PROJECT_POLL_MS = 15_000
const APP_STUDIO_ICON_URL = '/services/portal/addons/apps/icon.svg'

// ---- the project ------------------------------------------------------------------

const project = ref<Project | null>(null)
const projectObject = ref<ProjectCR | null>(null)
const loading = ref(false)
const error = ref<string | null>(null)
const stale = ref(false)
const replaced = ref(false)
let loadSerial = 0
let pollTimer: number | undefined
let unmounted = false

async function load(options: { quiet?: boolean } = {}) {
  const serial = ++loadSerial
  const owner = contextFingerprint(props.ctx)
  const name = props.name
  if (!options.quiet) loading.value = true
  try {
    const [view, object] = await Promise.all([api.getProject(props.ctx, name), api.getProjectObject(props.ctx, name).catch(() => null)])
    if (serial !== loadSerial || unmounted || owner !== contextFingerprint(props.ctx) || name !== props.name) return
    if (project.value?.uid && view.uid && project.value.uid !== view.uid) {
      replaced.value = true
      return
    }
    project.value = view
    projectObject.value = object
    error.value = null
    stale.value = false
  } catch (e) {
    if (serial !== loadSerial || unmounted) return
    if (project.value) stale.value = true
    else error.value = isProjectAPINotFoundError(e) ? `Project ${name} was not found in this workspace.` : errorText(e, 'Could not load the project.')
  } finally {
    if (serial === loadSerial) loading.value = false
  }
}

function applyProject(next: Project) {
  if (next.name !== props.name) return
  project.value = next
}

// ---- readiness: nobody types to the assistant until the Project is Ready -------
//
// The Project object carries the conditions (projectReadiness.ts). It is
// followed by watch (followProject): each version the controller writes
// arrives as it is written, and reads the project's view again. Only while
// that watch is failing is it read on a short backoff until Ready, and the
// view on the 15s poll above. A turn refused as not ready re-arms it.

const readinessRefusal = ref<Refusal | null>(null)
const readiness = computed(() => applyRefusal(projectReadiness(projectObject.value), readinessRefusal.value, projectObject.value?.metadata?.resourceVersion))
// The project's source and sandbox, as its controllers report them: a step
// still under way, or one a person has to look at (projectSetup).
const setup = computed(() => projectSetup(projectObject.value))
const assignedModel = computed(() => projectModel(projectObject.value))
let readinessTimer: number | undefined
let readinessAttempt = 0
let readinessSerial = 0
let projectWatchHealthy = false
let stopProjectWatch: (() => void) | null = null
let viewReloadTimer: number | undefined
let refusalTimer: number | undefined

// followProject watches the Project: its object goes straight to
// projectObject (readiness), and a change reads the view again, shortly.
function followProject() {
  stopProjectWatch?.()
  stopProjectWatch = null
  projectWatchHealthy = false
  const source = projectsWatch(props.ctx, props.name)
  if (!source) return
  const owner = contextFingerprint(props.ctx)
  const name = props.name
  const current = () => !unmounted && owner === contextFingerprint(props.ctx) && name === props.name
  const take = (items: Array<{ metadata: { name: string } }>) => {
    const object = items.find(item => item.metadata.name === name) as unknown as ProjectCR | undefined
    if (!object || !current()) return
    if (!projectObject.value?.metadata?.uid || !object.metadata?.uid || projectObject.value.metadata.uid === object.metadata.uid) projectObject.value = object
    const refusal = readinessRefusal.value
    if (refusal && !refusalHolds(refusal, object.metadata?.resourceVersion, Date.now())) readinessRefusal.value = null
  }
  let first = true
  projectWatchHealthy = true
  stopProjectWatch = watchCollection(source.fetch, source.targets[0], {
    onSync: items => {
      take(items)
      if (first) { first = false; return }
      scheduleViewReload()
    },
    onEvent: (_event, items) => { take(items); scheduleViewReload() },
    onError: failure => {
      projectWatchHealthy = !failure
      if (failure) followReadiness()
      else { clearReadinessTimer(); scheduleViewReload() }
    },
  })
}

function scheduleViewReload() {
  if (viewReloadTimer !== undefined || unmounted) return
  viewReloadTimer = window.setTimeout(() => { viewReloadTimer = undefined; void load({ quiet: true }) }, 250)
}

function clearReadinessTimer() {
  window.clearTimeout(readinessTimer)
  readinessTimer = undefined
}

function scheduleReadinessRead() {
  clearReadinessTimer()
  if (unmounted || readiness.value.ready || projectWatchHealthy) return
  readinessTimer = window.setTimeout(() => { readinessTimer = undefined; void readProjectObject() }, readinessPollDelay(readinessAttempt++))
}

async function readProjectObject() {
  const serial = ++readinessSerial
  const owner = contextFingerprint(props.ctx)
  const name = props.name
  try {
    const object = await api.getProjectObject(props.ctx, name)
    if (serial !== readinessSerial || unmounted || owner !== contextFingerprint(props.ctx) || name !== props.name) return
    if (!projectObject.value?.metadata?.uid || !object.metadata?.uid || projectObject.value.metadata.uid === object.metadata.uid) projectObject.value = object
    const refusal = readinessRefusal.value
    if (refusal && !refusalHolds(refusal, object.metadata?.resourceVersion, Date.now())) readinessRefusal.value = null
  } catch {
    // Not readable yet, or a blip: the next read tries again.
    if (serial !== readinessSerial || unmounted) return
  }
  scheduleReadinessRead()
}

function followReadiness() {
  readinessAttempt = 0
  clearReadinessTimer()
  void readProjectObject()
}

// The settings pane wrote the object (spec.model): it is the newest read,
// and the conditions it carries are for the previous generation, so the
// workspace follows it again until it is Ready.
function onProjectObjectUpdated(object: ProjectCR) {
  if (object.metadata?.name !== props.name) return
  projectObject.value = object
  followReadiness()
}

function onAssistantNotReady(message: string) {
  readinessRefusal.value = { message, resourceVersion: projectObject.value?.metadata?.resourceVersion ?? '', until: Date.now() + 10_000 }
  followReadiness()
  // A refusal runs out with time, which no watch event would notice.
  window.clearTimeout(refusalTimer)
  refusalTimer = window.setTimeout(() => { refusalTimer = undefined; void readProjectObject() }, 10_050)
}

watch(() => readiness.value.ready, (ready) => {
  if (ready) clearReadinessTimer()
  else if (readinessTimer === undefined) followReadiness()
}, { immediate: true })

function reopen() {
  replaced.value = false
  project.value = null
  void load()
}

// ---- the workbench ----------------------------------------------------------------

const storageScope = computed(() => ({ cluster: props.ctx.cluster, user: props.ctx.user?.id || props.ctx.user?.email || '', project: props.name }))
const workbench = ref<WorkbenchState>(createDefaultWorkbenchState())
const workbenchVisible = ref(readStorage(WORKBENCH_VISIBILITY_KEY) !== 'false')
const workbenchLauncherQuery = ref('')
const draggedTabID = ref('')
const dragOverTabID = ref('')
const dragOverPlacement = ref<WorkbenchTabDropPlacement>('before')
const codeExplorerRefreshRevision = ref(0)
const previewRefreshRevision = ref(0)

const activeWorkbenchTab = computed(() => workbench.value.tabs.find((tab) => tab.id === workbench.value.activeTabID) ?? null)

const TAB_ICONS: Record<WorkbenchBuiltInTab, Component> = {
  preview: AppWindow, code: Code2, publishing: Rocket, history: History, settings: Settings2, skills: Sparkles,
  providers: PanelRight, integrations: Link2, launcher: LayoutGrid,
}

function workbenchTabPanelID(tab: WorkbenchTabDescriptor): string {
  return `app-studio-workbench-panel-${tab.id.replace(/[^a-zA-Z0-9_-]/g, '-')}`
}

function workbenchTabControlID(tab: WorkbenchTabDescriptor): string {
  return `app-studio-workbench-tab-${tab.id.replace(/[^a-zA-Z0-9_-]/g, '-')}`
}

const workbenchTabItems = computed<AIWorkbenchTabView[]>(() => workbench.value.tabs.map((tab) => ({
  id: tab.id,
  controlId: workbenchTabControlID(tab),
  dataTabId: tab.id,
  title: tab.title,
  selected: workbench.value.activeTabID === tab.id,
  active: workbench.value.activeTabID === tab.id,
  dragged: draggedTabID.value === tab.id,
  dragOver: dragOverTabID.value === tab.id,
  dropPlacement: dragOverTabID.value === tab.id ? dragOverPlacement.value : undefined,
  draggable: true,
  controls: workbenchTabPanelID(tab),
  tabindex: workbench.value.activeTabID === tab.id ? 0 : -1,
  closeable: tab.closeable,
})))

function workbenchTabIconByID(id: string): Component {
  const tab = workbench.value.tabs.find((item) => item.id === id)
  return tab ? TAB_ICONS[tab.kind] : LayoutGrid
}

const launcherQuery = computed(() => workbenchLauncherQuery.value.trim().toLowerCase())
const launcherExistingTabs = computed<AIWorkbenchLauncherItemView[]>(() => workbench.value.tabs
  .filter((tab) => tab.id !== workbench.value.activeTabID && (!launcherQuery.value || `${tab.title} ${tab.subtitle ?? ''}`.toLowerCase().includes(launcherQuery.value)))
  .map((tab) => ({ id: tab.id, title: tab.title, subtitle: tab.subtitle || (tab.kind === 'preview' ? 'Preview your app' : 'Open tab'), icon: TAB_ICONS[tab.kind] })))
const LAUNCHER_GROUPS: Partial<Record<WorkbenchBuiltInTab, string>> = {
  preview: 'Build and review', code: 'Build and review',
  publishing: 'Deploy and recover', history: 'Deploy and recover',
  settings: 'Configure project', skills: 'Configure project',
  providers: 'Configure project', integrations: 'Configure project',
}
const launcherSuggestedItems = computed<AIWorkbenchLauncherItemView[]>(() => (['preview', 'code', 'publishing', 'history', 'skills', 'settings', 'providers', 'integrations'] as WorkbenchBuiltInTab[])
  .filter((kind) => !workbench.value.tabs.some((tab) => tab.kind === kind))
  .map((kind) => {
    const tab = canonicalWorkbenchBuiltInTab(kind)
    return { id: `builtin:${kind}`, title: tab.title, subtitle: tab.subtitle || 'Preview your app', icon: TAB_ICONS[kind], group: LAUNCHER_GROUPS[kind] }
  })
  .filter((item) => !launcherQuery.value || `${item.title} ${item.subtitle} ${item.group ?? ''}`.toLowerCase().includes(launcherQuery.value)))

function setWorkbench(next: WorkbenchState) {
  workbench.value = next
  writeStorage(workbenchStorageKey(storageScope.value), serializeWorkbenchState(next))
  const kind = activeWorkbenchTab.value?.kind
  const routeTab = kind && kind !== 'launcher' && kind !== 'preview' ? kind as WorkbenchRouteTab : undefined
  if (routeTab !== props.tab && !(routeTab === undefined && props.tab === 'preview')) emit('tab-change', routeTab)
}

function openTab(kind: WorkbenchBuiltInTab) {
  setWorkbench(openWorkbenchBuiltInTab(workbench.value, kind))
  if (!workbenchVisible.value) toggleWorkbenchPane()
}

function activateWorkbenchTabByID(id: string) {
  setWorkbench(activateWorkbenchTab(workbench.value, id))
}

function closeWorkbenchTabByID(id: string) {
  setWorkbench(closeWorkbenchTab(workbench.value, id))
}

function openWorkbenchLauncher() {
  setWorkbench(openWorkbenchBuiltInTab(workbench.value, 'launcher'))
}

function openWorkbenchLauncherItem(id: string) {
  const kind = id.replace(/^builtin:/, '') as WorkbenchBuiltInTab
  workbenchLauncherQuery.value = ''
  setWorkbench(selectWorkbenchLauncherBuiltInTab(workbench.value, kind))
}

function selectExistingWorkbenchLauncherTab(id: string) {
  workbenchLauncherQuery.value = ''
  setWorkbench(selectExistingWorkbenchTabFromLauncher(workbench.value, id))
}

function onWorkbenchTabKeydownByID(tabID: string, event: KeyboardEvent) {
  if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return
  event.preventDefault()
  const tabs = workbench.value.tabs
  const currentIndex = tabs.findIndex((tab) => tab.id === tabID)
  if (currentIndex < 0 || tabs.length === 0) return
  const nextIndex = event.key === 'Home' ? 0 : event.key === 'End' ? tabs.length - 1 : (currentIndex + (event.key === 'ArrowRight' ? 1 : -1) + tabs.length) % tabs.length
  const nextTab = tabs[nextIndex]
  activateWorkbenchTabByID(nextTab.id)
  void nextTick(() => document.getElementById(workbenchTabControlID(nextTab))?.focus())
}

function startWorkbenchTabDragByID(id: string, event: DragEvent) {
  draggedTabID.value = id
  event.dataTransfer?.setData('text/plain', id)
  if (event.dataTransfer) event.dataTransfer.effectAllowed = 'move'
}

function dragOverWorkbenchTabByID(id: string, event: DragEvent) {
  if (!draggedTabID.value || draggedTabID.value === id) return
  event.preventDefault()
  const target = event.currentTarget instanceof HTMLElement ? event.currentTarget.getBoundingClientRect() : null
  dragOverTabID.value = id
  dragOverPlacement.value = target && event.clientX > target.left + target.width / 2 ? 'after' : 'before'
}

function dropWorkbenchTabByID(id: string, event: DragEvent) {
  event.preventDefault()
  if (draggedTabID.value) setWorkbench(reorderWorkbenchTab(workbench.value, draggedTabID.value, id, dragOverPlacement.value))
  clearWorkbenchTabDragState()
}

function clearWorkbenchTabDragState() {
  draggedTabID.value = ''
  dragOverTabID.value = ''
}

function toggleWorkbenchPane() {
  workbenchVisible.value = !workbenchVisible.value
  writeStorage(WORKBENCH_VISIBILITY_KEY, String(workbenchVisible.value))
  if (workbenchVisible.value) void nextTick(syncSplitRegion)
}

function restoreWorkbench() {
  const saved = parseWorkbenchState(readStorage(workbenchStorageKey(storageScope.value)))
  let state = saved ?? createDefaultWorkbenchState()
  if (props.tab) state = openWorkbenchBuiltInTab(state, props.tab)
  workbench.value = state
}

// ---- the split ------------------------------------------------------------------------

const splitRegionRef = ref<HTMLElement | null>(null)
const splitWidth = ref(parseSplitPercent(readStorage(WORKBENCH_SPLIT_KEY)))
const splitRegionWidth = ref(0)
const splitResizing = ref(false)
let splitPointerID: number | null = null
let splitTarget: HTMLElement | null = null
let splitObserver: ResizeObserver | undefined

const assistantRef = ref<InstanceType<typeof AssistantWorkbench> | null>(null)
const threadRailExpanded = computed(() => Boolean(assistantRef.value?.threadRailExpanded))
const conversationMinimumWidth = computed(() => CONVERSATION_BASE_MIN_WIDTH + (assistantRef.value?.threadRailLayoutWidth ?? 0))
const assistantBusy = computed(() => Boolean(assistantRef.value?.busy))
const activeThreadTitle = computed(() => assistantRef.value?.activeThreadTitle || 'New thread')
const canRenameActiveThread = computed(() => Boolean(assistantRef.value?.canRenameActiveThread))

const renderedSplitWidth = computed(() => clampSplitPercentForWidth(splitWidth.value, splitRegionWidth.value, conversationMinimumWidth.value))
const splitMinimumPercent = computed(() => splitMinimumPercentForWidth(splitRegionWidth.value, conversationMinimumWidth.value))
const conversationPaneStyle = computed(() => ({
  '--conversation-split-basis': workbenchVisible.value ? `${renderedSplitWidth.value}%` : '100%',
  '--conversation-min-width': `${conversationMinimumWidth.value}px`,
}))

function syncSplitRegion() {
  splitRegionWidth.value = splitRegionRef.value?.getBoundingClientRect().width ?? 0
}

function startResize(event: PointerEvent) {
  if (!splitRegionRef.value || window.innerWidth < 768) return
  const target = event.currentTarget
  if (!(target instanceof HTMLElement)) return
  stopResize()
  event.preventDefault()
  splitPointerID = event.pointerId
  splitTarget = target
  splitResizing.value = true
  try { target.setPointerCapture(event.pointerId) } catch { /* window listeners remain */ }
  window.addEventListener('pointermove', resizeWorkspace)
  window.addEventListener('pointerup', stopResize)
  window.addEventListener('pointercancel', stopResize)
  window.addEventListener('blur', stopResize)
}

function resizeWorkspace(event: PointerEvent) {
  if (!splitResizing.value || (splitPointerID !== null && event.pointerId !== splitPointerID)) return
  const rect = splitRegionRef.value?.getBoundingClientRect()
  if (!rect) return
  splitRegionWidth.value = rect.width
  const pct = splitPercentFromPointer(event.clientX, rect, conversationMinimumWidth.value)
  if (pct !== null) splitWidth.value = pct
}

function stopResize() {
  const wasResizing = splitResizing.value
  splitResizing.value = false
  window.removeEventListener('pointermove', resizeWorkspace)
  window.removeEventListener('pointerup', stopResize)
  window.removeEventListener('pointercancel', stopResize)
  window.removeEventListener('blur', stopResize)
  if (splitTarget && splitPointerID !== null) {
    try { if (splitTarget.hasPointerCapture(splitPointerID)) splitTarget.releasePointerCapture(splitPointerID) } catch { /* detached */ }
  }
  splitTarget = null
  splitPointerID = null
  if (wasResizing) writeStorage(WORKBENCH_SPLIT_KEY, String(splitWidth.value))
}

function handleResizeKeydown(event: KeyboardEvent) {
  if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return
  const width = splitRegionRef.value?.getBoundingClientRect().width ?? splitRegionWidth.value
  const minimum = splitMinimumPercentForWidth(width, conversationMinimumWidth.value)
  const current = clampSplitPercentForWidth(splitWidth.value, width, conversationMinimumWidth.value)
  const step = event.shiftKey ? 8 : 2
  const next = event.key === 'Home' ? minimum : event.key === 'End' ? SPLIT_MAX_PERCENT : current + (event.key === 'ArrowRight' ? step : -step)
  splitWidth.value = Math.min(SPLIT_MAX_PERCENT, Math.max(minimum, next))
  writeStorage(WORKBENCH_SPLIT_KEY, String(splitWidth.value))
  event.preventDefault()
}

// ---- skills (the Skills tab's catalog) ---------------------------------------------

const assistantSkills = ref<ProjectAssistantSkill[]>([])
const assistantSkillsHasSnapshot = ref(false)
const assistantSkillsLoading = ref(false)
const assistantSkillsError = ref<string | null>(null)
const assistantSkillsWarnings = ref<string[]>([])

async function loadSkills() {
  assistantSkillsLoading.value = true
  try {
    applySkills(await api.listAssistantSkills(props.ctx, props.name))
    assistantSkillsError.value = null
  } catch (e) {
    assistantSkillsError.value = errorText(e, 'Could not load skills.')
  } finally {
    assistantSkillsLoading.value = false
  }
}

function applySkills(response: ProjectAssistantSkillsResponse) {
  assistantSkills.value = response.skills
  assistantSkillsWarnings.value = response.warnings ?? []
  assistantSkillsHasSnapshot.value = true
}

watch(() => activeWorkbenchTab.value?.kind, (kind) => { if (kind === 'skills' && !assistantSkillsHasSnapshot.value) void loadSkills() }, { immediate: true })

// ---- the assistant's signals ---------------------------------------------------------

function onAssistantFileChanged() {
  codeExplorerRefreshRevision.value += 1
  previewRefreshRevision.value += 1
  void load({ quiet: true })
}

const codeOpenPath = ref('')
const codeOpenRevision = ref(0)

function onAssistantOpenFile(path: string) {
  codeOpenPath.value = path
  codeOpenRevision.value += 1
  openTab('code')
}

const workspaceRef = ref<HTMLElement | null>(null)

watch(() => props.tab, (tab) => {
  if (!tab) return
  if (activeWorkbenchTab.value?.kind !== tab) workbench.value = openWorkbenchBuiltInTab(workbench.value, tab)
  if (!workbenchVisible.value) toggleWorkbenchPane()
})

watch([() => props.name, () => contextFingerprint(props.ctx)] as const, () => {
  project.value = null
  projectObject.value = null
  error.value = null
  replaced.value = false
  assistantSkillsHasSnapshot.value = false
  restoreWorkbench()
  followProject()
  void load()
}, { immediate: true })

onMounted(() => {
  pollTimer = window.setInterval(() => { if (document.visibilityState === 'visible' && !projectWatchHealthy) void load({ quiet: true }) }, PROJECT_POLL_MS)
  syncSplitRegion()
  if (typeof ResizeObserver !== 'undefined' && splitRegionRef.value) {
    splitObserver = new ResizeObserver(syncSplitRegion)
    splitObserver.observe(splitRegionRef.value)
  }
})

onBeforeUnmount(() => {
  unmounted = true
  window.clearInterval(pollTimer)
  clearReadinessTimer()
  stopProjectWatch?.()
  stopProjectWatch = null
  window.clearTimeout(viewReloadTimer)
  window.clearTimeout(refusalTimer)
  splitObserver?.disconnect()
  stopResize()
})

const backHref = computed(() => `${(props.ctx.basePath ?? '').replace(/\/+$/, '')}/${pathFor({ kind: 'projects' })}`.replace(/\/$/, '') || '/')
</script>

<template>
  <section v-if="replaced" class="p-4" aria-labelledby="app-studio-project-replaced">
    <h1 id="app-studio-project-replaced" class="mb-3 text-[15px] font-semibold text-text-primary" tabindex="-1">This project was replaced</h1>
    <InlineNotification
      tone="warning"
      message="Reopen the project to review the replacement. Any unsaved settings for the previous project will be discarded."
      action-label="Reopen project"
      action-busy-label="Reopening…"
      :action-busy="loading"
      @action="reopen"
    />
  </section>
  <div v-else ref="workspaceRef" data-app-studio-workspace class="flex h-full min-h-0 w-full flex-col overflow-hidden bg-surface-raised/70" tabindex="-1">
    <InlineNotification
      v-if="stale"
      class="mx-3 mt-3"
      tone="warning"
      announce="polite"
      message="Could not refresh the project. Showing the last successful project details."
      action-label="Retry"
      :action-busy="loading"
      @action="load()"
    />
    <InlineNotification
      v-if="project?.commitBlock"
      class="mx-3 mt-3"
      tone="warning"
      :title="project.commitBlock.reason === 'RepositoryCommitFailed' ? 'Git commit retry scheduled' : 'Git commit needs attention'"
    >
      <span class="block break-words">{{ project.commitBlock.message }}</span>
      <span v-if="project.commitBlock.reason !== 'RepositoryCommitFailed'" class="block">Your saved commit is preserved. Ask a workspace administrator to resolve the cause and retry it.</span>
    </InlineNotification>
    <div ref="splitRegionRef" class="relative flex min-h-0 flex-1 flex-col overflow-hidden md:flex-row">
      <section
        data-app-studio-conversation-pane
        class="min-h-0 min-w-0 shrink-0 basis-full flex-col md:flex md:min-w-[var(--conversation-min-width)] md:[flex-basis:var(--conversation-split-basis)]"
        :style="conversationPaneStyle"
        :class="['workbench-conversation-pane', workbenchVisible ? 'hidden workbench-conversation-entering' : 'flex workbench-conversation-leaving', splitResizing ? 'transition-none' : '']"
      >
        <header data-app-studio-titlebar class="k-ai-conversation-header flex h-14 shrink-0 items-center gap-2 border-b border-border-subtle bg-surface-raised px-3">
          <button
            type="button"
            class="app-studio-touch-target flex h-8 w-8 shrink-0 items-center justify-center rounded-md text-text-muted transition hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40"
            title="Toggle thread side panel"
            aria-label="Toggle thread side panel"
            :aria-expanded="threadRailExpanded"
            aria-controls="app-studio-thread-rail"
            data-app-studio-thread-rail-toggle
            @click="assistantRef?.toggleThreadPanel()"
            @keydown.esc.stop.prevent="assistantRef?.closeThreadPanel()"
            @pointerenter="assistantRef?.previewThreadPanel()"
            @pointerleave="assistantRef?.closeThreadPanelPreview()"
            @focusin="assistantRef?.previewThreadPanel()"
            @focusout="assistantRef?.closeThreadPanelPreview()"
          >
            <PanelLeft class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
          </button>
          <ResourceBackLink class="k-ai-conversation-back" icon-only :href="backHref" aria-label="Back to projects" title="Back to projects" @back="emit('back')" />
          <div class="k-ai-conversation-header__divider" aria-hidden="true" />
          <AIConversationIdentity class="min-w-0 flex-1">
            <template #icon>
              <img :src="APP_STUDIO_ICON_URL" alt="" class="h-4 w-4 object-contain" />
            </template>
            <template #title>
              <div v-if="!project" class="shimmer h-3.5 w-32 rounded bg-surface-overlay" aria-hidden="true" />
              <button
                v-else
                type="button"
                class="app-studio-touch-target flex max-w-full min-w-0 items-center rounded-sm text-left text-[13px] font-semibold text-text-primary transition hover:text-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40 disabled:cursor-not-allowed disabled:opacity-60"
                :disabled="!canRenameActiveThread"
                :title="canRenameActiveThread ? `Rename thread: ${activeThreadTitle}` : undefined"
                aria-label="Rename thread"
                data-app-studio-thread-title-rename
                @click="assistantRef?.renameActiveThread()"
              >
                <span class="truncate">{{ activeThreadTitle }}</span>
              </button>
            </template>
            <template #context>
              <div v-if="!project" class="shimmer h-2.5 w-48 rounded bg-surface-overlay" aria-hidden="true" />
              <div v-else class="flex min-w-0 items-center gap-1.5 truncate text-[11px] text-text-muted">
                <span class="truncate">{{ project.displayName || project.name }}</span>
                <span aria-hidden="true">·</span>
                <span class="truncate">{{ project.phase || 'Pending' }}</span>
                <span v-if="project.repository?.ref" class="app-studio-titlebar-git flex min-w-0 items-center gap-1.5">
                  <span aria-hidden="true">·</span>
                  <GitBranch class="h-3 w-3 shrink-0" :stroke-width="2" />
                  <span class="truncate">{{ project.repository.name || project.repository.ref }}</span>
                </span>
              </div>
            </template>
          </AIConversationIdentity>
          <button
            type="button"
            class="app-studio-touch-target flex h-8 w-8 shrink-0 items-center justify-center rounded-md border border-transparent text-text-muted transition hover:border-border-subtle hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40"
            :title="workbenchVisible ? 'Hide workbench' : 'Show workbench'"
            :aria-label="workbenchVisible ? 'Hide workbench' : 'Show workbench'"
            :aria-expanded="workbenchVisible"
            aria-controls="app-studio-workbench-pane"
            data-app-studio-workbench-toggle
            @click="toggleWorkbenchPane"
          >
            <PanelRight class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
          </button>
          <button
            ref="shareButtonRef"
            type="button"
            class="k-btn k-btn--primary k-btn--sm app-studio-touch-target"
            title="Share project"
            aria-label="Share project"
            data-app-studio-share
            :disabled="!project"
            @click="openShare"
          >
            <Users class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
            <span class="app-studio-titlebar-share__label">Share</span>
          </button>
        </header>
        <div v-if="setup.state === 'failed'" class="mx-3 mt-3 rounded-lg border border-danger/30 bg-danger-subtle px-4 py-2 text-[12px] text-danger" role="alert">{{ setup.line }}</div>
        <div v-else-if="setup.state === 'waiting'" class="mx-3 mt-3 rounded-lg border border-border-subtle px-4 py-2 text-[12px] text-text-muted" role="status">{{ setup.line }}</div>
        <div v-if="error && !project" class="m-3 rounded-lg border border-danger/30 bg-danger-subtle p-4 text-[12px] text-danger" role="alert">
          <div class="font-medium">Project unavailable</div>
          <div class="mt-1">{{ error }}</div>
          <button type="button" class="app-studio-touch-target mt-3 font-medium underline underline-offset-2" @click="load()">Retry project load</button>
        </div>
        <LoadingSkeleton v-else-if="!project" class="mx-auto w-full max-w-[720px] p-6" label="Loading conversation history…" />
        <div v-else class="relative min-h-0 flex-1">
          <AssistantWorkbench
            ref="assistantRef"
            :key="`${project.name}:${project.uid ?? ''}`"
            :project="project.name"
            :ctx="ctx"
            :initial-message="initialMessage"
            :readiness="readiness"
            :project-model="assignedModel"
            @initial-message="emit('initial-message')"
            @not-ready="onAssistantNotReady"
            @open-settings="openTab('settings')"
            @file-changed="onAssistantFileChanged"
            @open-file="onAssistantOpenFile"
            @open-preview="openTab('preview')"
          />
        </div>
      </section>

      <Transition name="workbench-divider">
        <AIPaneDivider
          v-show="workbenchVisible"
          role="separator"
          aria-orientation="vertical"
          aria-label="Resize conversation and workbench panes"
          :aria-valuemin="splitMinimumPercent"
          :aria-valuemax="SPLIT_MAX_PERCENT"
          :aria-valuenow="renderedSplitWidth"
          :aria-valuetext="`${Math.round(renderedSplitWidth)}% conversation pane`"
          tabindex="0"
          desktop-only
          :resizing="splitResizing"
          title="Resize"
          @pointerdown="startResize"
          @pointerup="stopResize"
          @pointercancel="stopResize"
          @lostpointercapture="stopResize"
          @keydown="handleResizeKeydown"
        />
      </Transition>

      <Transition name="workbench-pane">
        <section
          v-show="workbenchVisible"
          id="app-studio-workbench-pane"
          data-app-studio-workbench-pane
          class="app-studio-workbench flex min-h-0 min-w-0 flex-1 flex-col"
          :aria-hidden="!workbenchVisible"
        >
          <header class="app-studio-workbench-header flex min-h-14 shrink-0 items-center gap-2 border-b border-border-subtle px-3">
            <button
              type="button"
              class="app-studio-touch-target flex h-8 w-8 shrink-0 items-center justify-center rounded-md text-text-muted transition hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40 md:hidden"
              aria-label="Back to conversation"
              @click="toggleWorkbenchPane"
            >
              <ArrowLeft class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
            </button>
            <div class="flex min-w-0 flex-1 items-center gap-1">
              <AIWorkbenchTabs
                :tabs="workbenchTabItems"
                class="min-w-0 flex-1"
                aria-label="Workbench tabs"
                launcher
                fit-viewport
                @dragstart="startWorkbenchTabDragByID"
                @dragover="dragOverWorkbenchTabByID"
                @drop="dropWorkbenchTabByID"
                @dragend="clearWorkbenchTabDragState"
                @select="activateWorkbenchTabByID"
                @keydown="onWorkbenchTabKeydownByID"
                @close="closeWorkbenchTabByID"
                @launch="openWorkbenchLauncher"
              >
                <template #leading>
                  <GripVertical class="app-studio-workbench-header__grip ml-1 h-3 w-3 shrink-0 text-current/50" :stroke-width="1.75" aria-hidden="true" />
                </template>
                <template #icon="{ tab }">
                  <component :is="workbenchTabIconByID(tab.id)" :stroke-width="1.75" aria-hidden="true" />
                </template>
              </AIWorkbenchTabs>
            </div>
          </header>

          <template v-if="!project">
            <LoadingSkeleton v-if="!error" class="min-h-0 flex-1 overflow-auto p-4" label="Loading project workspace…" />
            <div v-else class="min-h-0 flex-1 overflow-auto p-4">
              <div class="rounded-lg border border-danger/30 bg-danger-subtle p-4 text-[12px] text-danger" role="alert">
                <div class="font-medium">Project workspace unavailable</div>
                <div class="mt-1">{{ error }}</div>
                <button type="button" class="app-studio-touch-target mt-3 font-medium underline underline-offset-2" @click="load()">Retry project load</button>
              </div>
            </div>
          </template>
          <template v-else-if="activeWorkbenchTab">
            <div
              v-if="activeWorkbenchTab.kind === 'launcher'"
              class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
              role="tabpanel"
              :id="workbenchTabPanelID(activeWorkbenchTab)"
              :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
            >
              <AIWorkbenchLauncher
                v-model:query="workbenchLauncherQuery"
                variant="rows"
                description="Open a workbench tab for this project."
                search-label="Search workbench tabs"
                search-placeholder="Search workbench tabs"
                :existing-tabs="launcherExistingTabs"
                :suggested-items="launcherSuggestedItems"
                @select-existing="selectExistingWorkbenchLauncherTab"
                @select="openWorkbenchLauncherItem"
              />
            </div>
            <div
              v-else-if="activeWorkbenchTab.kind === 'preview'"
              class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
              role="tabpanel"
              :id="workbenchTabPanelID(activeWorkbenchTab)"
              :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
            >
              <PreviewPane :ctx="ctx" :project="project" :assistant-busy="assistantBusy" :refresh-revision="previewRefreshRevision" @refreshed="applyProject" />
            </div>
            <div
              v-else-if="activeWorkbenchTab.kind === 'code'"
              class="k-ai-workbench-canvas min-h-0 flex-1 overflow-hidden"
              role="tabpanel"
              :id="workbenchTabPanelID(activeWorkbenchTab)"
              :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
            >
              <CodeExplorer :ctx="ctx" :project-name="project.name" :refresh-revision="codeExplorerRefreshRevision" :open-path="codeOpenPath" :open-revision="codeOpenRevision" />
            </div>
            <div
              v-else-if="activeWorkbenchTab.kind === 'skills'"
              class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
              role="tabpanel"
              :id="workbenchTabPanelID(activeWorkbenchTab)"
              :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
            >
              <SkillsWorkbench
                :ctx="ctx"
                :project-name="project.name"
                :skills="assistantSkills"
                :has-snapshot="assistantSkillsHasSnapshot"
                :loading="assistantSkillsLoading"
                :error="assistantSkillsError"
                :warnings="assistantSkillsWarnings"
                @catalog-updated="applySkills"
              />
            </div>
            <div
              v-else-if="activeWorkbenchTab.kind === 'publishing'"
              class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
              role="tabpanel"
              :id="workbenchTabPanelID(activeWorkbenchTab)"
              :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
            >
              <PublishingPane :ctx="ctx" :project="project" @open-settings="openTab('settings')" @open-tab="openTab($event as WorkbenchBuiltInTab)" @open-share="openShare" />
            </div>
            <div
              v-else-if="activeWorkbenchTab.kind === 'history'"
              class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
              role="tabpanel"
              :id="workbenchTabPanelID(activeWorkbenchTab)"
              :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
            >
              <HistoryPane :ctx="ctx" :project="project" :assistant-busy="assistantBusy" @refreshed="applyProject" @open-settings="openTab('settings')" @restored="codeExplorerRefreshRevision += 1; previewRefreshRevision += 1" />
            </div>
            <div
              v-else-if="activeWorkbenchTab.kind === 'providers'"
              class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
              role="tabpanel"
              :id="workbenchTabPanelID(activeWorkbenchTab)"
              :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
            >
              <ProvidersPane :ctx="ctx" :project-name="project.name" />
            </div>
            <div
              v-else-if="activeWorkbenchTab.kind === 'integrations'"
              class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
              role="tabpanel"
              :id="workbenchTabPanelID(activeWorkbenchTab)"
              :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
            >
              <IntegrationsPane :ctx="ctx" :project-name="project.name" />
            </div>
            <div
              v-else-if="activeWorkbenchTab.kind === 'settings'"
              class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
              role="tabpanel"
              :id="workbenchTabPanelID(activeWorkbenchTab)"
              :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
            >
              <ProjectSettingsPane :ctx="ctx" :project="project" :project-object="projectObject" :assistant-busy="assistantBusy" @refreshed="applyProject" @reload-object="readProjectObject" @object-updated="onProjectObjectUpdated" @deleted="emit('deleted')" />
            </div>
          </template>
          <div v-if="loading && project" class="sr-only" role="status"><Loader2 aria-hidden="true" />Refreshing project…</div>
        </section>
      </Transition>
    </div>
    <ProjectShare v-if="project" :ctx="ctx" :project="project" :open="shareOpen" @close="closeShare" @open-publishing="closeShare(); openTab('publishing')" />
  </div>
</template>

<style scoped>
.app-studio-workbench { container: app-studio-workbench / inline-size; }

@container app-studio-workbench (max-width: 30rem) {
  .app-studio-workbench-header { flex-wrap: wrap; row-gap: 4px; padding-block: 4px; }
}

@container app-studio-workbench (max-width: 21rem) {
  .app-studio-workbench-header { --k-workbench-tabs-scroll-control-display: none; }
  .app-studio-workbench-header__grip { display: none; }
}

@media (hover: none), (any-pointer: coarse) {
  [data-app-studio-titlebar] { gap: 4px; }
  [data-app-studio-titlebar] > [aria-hidden="true"], .app-studio-titlebar-git, .app-studio-titlebar-share__label { display: none; }
}

.workbench-pane-enter-active,
.workbench-pane-leave-active { transition: opacity var(--k-ai-pane-enter-duration) ease-out; }
.workbench-pane-leave-active { transition-duration: var(--k-ai-pane-leave-duration); }
.workbench-pane-enter-from,
.workbench-pane-leave-to { opacity: 0; }
.workbench-divider-enter-active,
.workbench-divider-leave-active { transition: opacity 140ms ease-out; }
.workbench-divider-leave-active { transition-duration: 110ms; }

@media (min-width: 768px) {
  .workbench-conversation-pane { transition: flex-basis var(--k-ai-pane-enter-duration) var(--k-ai-pane-easing); }
  .workbench-conversation-pane.workbench-conversation-leaving { transition-duration: var(--k-ai-pane-leave-duration); }
  .workbench-conversation-pane.transition-none { transition-property: none; }
  .workbench-pane-enter-active { transition: transform var(--k-ai-pane-enter-duration) var(--k-ai-pane-easing), opacity var(--k-ai-pane-enter-duration) ease-out; }
  .workbench-pane-leave-active { transition: transform var(--k-ai-pane-leave-duration) var(--k-ai-pane-easing), opacity var(--k-ai-pane-leave-duration) ease-out; }
  .workbench-pane-enter-from,
  .workbench-pane-leave-to { transform: translateX(18px); }
}

@media (prefers-reduced-motion: reduce) {
  .workbench-conversation-pane,
  .workbench-pane-enter-active,
  .workbench-pane-leave-active,
  .workbench-divider-enter-active,
  .workbench-divider-leave-active { transition: none; }
  .workbench-pane-enter-from,
  .workbench-pane-leave-to { transform: none; }
}
</style>
