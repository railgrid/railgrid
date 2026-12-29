<script setup lang="ts">
// One agent: v1's resource workspace. The conversation is primary; beside it
// the workbench holds Config, Tools, Schedules & triggers, Runs and Skills as
// tabs the person opens, closes and reorders. Config, Schedules & triggers
// and Runs are addresses of their own (routes.ts); Tools and Skills are the
// workbench's only.
import ResourceDeleteFailure from '@portal/portalkit/ResourceDeleteFailure.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import AIConversationIdentity from '@portal/agentkit/AIConversationIdentity.vue'
import AITextAttachmentReader from '@portal/agentkit/AITextAttachmentReader.vue'
import type { AgentKitAttachmentReceipt } from '@portal/agentkit/composer'
import { attachmentDisplayLabel } from '@portal/agentkit/textAttachment'
import AIWorkspace from '@portal/agentkit/AIWorkspace.vue'
import ChatTitleControl from '../components/ChatTitleControl.vue'
import ProjectOverviewPopover from '../components/ProjectOverviewPopover.vue'
import ThreadOverviewPopover from '../components/ThreadOverviewPopover.vue'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Bot, PanelRight, Share2, Trash2 } from 'lucide-vue-next'
import type { ApiClient } from '../api'
import { mutate } from '../mutate'
import { getSessionProjectCache, latestSessionForProject, normalizeProjectList } from '../projectAffinity'
import { listSessionsWithTargetCount } from '../sessionPagination'
import { pathFor, type AgentTab, type Route } from '../routes'
import {
  activateAgentWorkbenchTab,
  closeAgentWorkbenchTab,
  createDefaultAgentWorkbenchState,
  dismissAgentWorkbenchLauncher,
  enrichWorkbenchForProject,
  isAttachmentTab,
  isProjectWorkbenchTab,
  isSubagentTab,
  openAgentWorkbenchLauncher,
  openAgentWorkbenchTab,
  openAttachmentTab,
  openSubagentTab,
  reorderAgentWorkbenchTab,
  selectAgentWorkbenchLauncherExistingTab,
  selectAgentWorkbenchLauncherTab,
  stripAttachmentTabs,
  stripProjectWorkbenchTabs,
  stripSubagentTabs,
  type AgentWorkbenchBuiltInTab,
  type AgentWorkbenchState,
  type AgentWorkbenchTabDropPlacement,
  type AgentWorkbenchTabID,
  type ProjectBuiltInTab,
} from '../agent-workbench'
import type { AppStore } from '../store'
import { isReady, type CodeFileOpenRequest, type SubagentCall, type TrackedPullRequest } from '../types'
import { openPullRequestExternal } from '../chat/reducer'
import type { FileLinkTarget } from '@portal/agentkit/fileLinks'
import { sameDeleteTarget } from '../vue/tableDeletion'
import { useAgentDOMID, useAuthorityGuard, useStoreRevision } from '../vue/runtime'
import { useAgentReadiness } from '../vue/agentReadiness'
import Activity from './Activity.vue'
import AgentChat from './AgentChat.vue'
import AgentConfig from './AgentConfig.vue'
import AgentSkillsWorkbench from './AgentSkillsWorkbench.vue'
import SubagentWorkbenchView from '../components/SubagentWorkbenchView.vue'
import AgentWorkbench from './AgentWorkbench.vue'
import AgentWorkbenchHeader from './AgentWorkbenchHeader.vue'
import AgentWorkbenchLauncher from './AgentWorkbenchLauncher.vue'
import AgentsWorkbenchSection from './AgentsWorkbenchSection.vue'
import RunDetail from './RunDetail.vue'
import ProjectPreviewPane from './projects/ProjectPreviewPane.vue'
import ProjectCodePane from './projects/ProjectCodePane.vue'
import ProjectPublishingPane from './projects/ProjectPublishingPane.vue'
import ProjectHistoryPane from './projects/ProjectHistoryPane.vue'
import ProjectIntegrationsPane from './projects/ProjectIntegrationsPane.vue'
import ProjectSettingsPane from './projects/ProjectSettingsPane.vue'
import ProjectShareDialog from './projects/ProjectShareDialog.vue'

type WorkbenchTab = AgentWorkbenchTabID
type NavMode = 'push' | 'replace'
type AIWorkspaceHandle = {
  open: (trigger?: HTMLElement | null) => void
  close: () => void
}

const domID = useAgentDOMID()

const props = defineProps<{
  store: AppStore
  api: ApiClient
  name: string
  tab: AgentTab
  runId?: string
  threadId?: string
  initialProject?: string
  newInProject?: string
  automationCreateOpen?: boolean
}>()
const emit = defineEmits<{ navigate: [route: Route, mode?: NavMode] }>()
const revision = useStoreRevision(() => props.store)
const chatView = ref<{
  startNewChat: () => void
  setDraft?: (text: string) => void
  setSessionProject: (projectName: string | null) => Promise<void>
  setSessionProjects?: (projects: readonly string[] | null) => Promise<void>
  draftScope?: string
  hasActiveTurn?: () => boolean
} | null>(null)
const projectsList = computed(() => { revision.value; return props.store.projects.data })
const activeSessionID = ref(props.threadId || '')
const activeThreadSubagents = ref<SubagentCall[]>([])
interface ThreadAttachmentEntry {
  receipt: AgentKitAttachmentReceipt
  sessionID: string
  agent: string
  loadAttachment: (receipt: AgentKitAttachmentReceipt, signal: AbortSignal) => Promise<Blob>
}
const activeThreadAttachments = ref<ThreadAttachmentEntry[]>([])
const activeThreadAttachmentsById = computed(() =>
  new Map(activeThreadAttachments.value.map(entry => [entry.receipt.id, entry])),
)
const activeThreadPullRequests = ref<TrackedPullRequest[]>([])
const pendingProject = ref(props.newInProject || props.initialProject || '')
const anchoredProjectName = ref('')
const sessionProjectName = ref('')
const sessionProjects = ref<string[]>([])
const projectRefreshTick = ref(0)
const codeFileOpenRequest = ref<CodeFileOpenRequest | null>(null)
let codeFileOpenNonce = 0
const resolvedInitialThreadID = ref<string | undefined>(props.initialProject || props.newInProject ? '' : props.threadId)
const resolvingProjectEntry = ref(Boolean(props.initialProject && !props.newInProject))
const shareDialogOpen = ref(false)
const activeProjectName = computed(() => anchoredProjectName.value || sessionProjectName.value || pendingProject.value || '')
const activeProject = computed(() => activeProjectName.value ? props.store.project(activeProjectName.value) : undefined)
const activeLinkedProjects = computed(() =>
  normalizeProjectList([
    ...sessionProjects.value,
    ...(sessionProjectName.value ? [sessionProjectName.value] : []),
  ]),
)
const activeThreadProjects = computed(() => {
  const names = normalizeProjectList([
    ...activeLinkedProjects.value,
    ...(activeProjectName.value ? [activeProjectName.value] : []),
  ])
  return names.map(name => ({
    name,
    project: projectsList.value.find(p => p.name === name),
  }))
})
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)
const deleteBusy = ref(false)
const deleteButton = ref<HTMLButtonElement | null>(null)
const deleteFailure = ref('')
let deleteOperation = 0
watch([() => props.store, () => props.name], () => {
  deleteOperation++
  deleteBusy.value = false
  deleteFailure.value = ''
}, { flush: 'sync' })
const workspace = ref<AIWorkspaceHandle | null>(null)

const agent = computed(() => { revision.value; return props.store.agent(props.name) })
const slice = computed(() => { revision.value; return props.store.agents })
const title = computed(() => agent.value?.spec.displayName || agent.value?.metadata.name || props.name)
const subtitle = computed(() => agent.value?.spec.description || '')
const readError = computed(() => {
  if (!slice.value.error) return null
  return !slice.value.hasSnapshot ? `Could not load this agent. ${slice.value.error}` : slice.value.error
})
// The reconciler's Ready, once it is about this generation: why the agent
// cannot run, next to its name.
const notReady = computed(() => {
  const a = agent.value
  const ready = a?.status?.conditions?.find(c => c.type === 'Ready')
  if (!a || !ready || isReady(a)) return ''
  if (ready.observedGeneration && a.metadata.generation && ready.observedGeneration < a.metadata.generation) return ''
  return ready.reason || 'Not ready'
})
const notReadyMessage = computed(() => agent.value?.status?.conditions?.find(c => c.type === 'Ready')?.message || '')
// The chat's composer waits for this: the Agent is followed until it is
// ready (vue/agentReadiness.ts), so a just-created one opens on its setup.
const { readiness, settled: agentRead, rearm: rearmReadiness } = useAgentReadiness(() => props.store, () => props.api, () => props.name)

function isMobileViewport(): boolean {
  if (typeof window === 'undefined') return false
  if (typeof window.matchMedia === 'function') return window.matchMedia('(max-width: 767px)').matches
  return window.innerWidth <= 767
}

// Layout choices are local to this browser, caller, workspace, and agent.
const workbenchStorageKey = computed(() => {
  const ctx = props.api.ctx
  const userKey = ctx.user?.id || ctx.user?.email || ''
  return `railgrid:agents:workbench:${encodeURIComponent(JSON.stringify([ctx.cluster, userKey, props.name]))}:keep-open:v2`
})
function preferredWorkbenchOpen(): boolean {
  try { return localStorage.getItem(workbenchStorageKey.value) === '1' } catch { return false }
}
const keepWorkbenchOpen = ref(preferredWorkbenchOpen())
function setKeepWorkbenchOpen(event: Event): void {
  keepWorkbenchOpen.value = (event.target as HTMLInputElement).checked
  try { localStorage.setItem(workbenchStorageKey.value, keepWorkbenchOpen.value ? '1' : '0') } catch { /* Storage may be unavailable. */ }
}

// The route's tab as a workbench tab: Schedules & triggers is the
// automation tab, the rest map one to one.
function workbenchTabFor(tab: AgentTab): AgentWorkbenchBuiltInTab | null {
  return tab === 'chat' ? null : tab
}

const initialTab = workbenchTabFor(props.tab) ?? (props.automationCreateOpen ? 'automation' : (props.initialProject || props.newInProject ? 'preview' : null))
const workbenchExplicitlyOpened = ref(initialTab !== null)
const workspaceCompact = ref(isMobileViewport())
function initialWorkbenchOpen(): boolean {
  return initialTab !== null || (!workspaceCompact.value && keepWorkbenchOpen.value)
}
const workspaceOpen = ref(initialWorkbenchOpen())
const defaultBaseState = createDefaultAgentWorkbenchState()
const workbench = ref<AgentWorkbenchState>(
  props.initialProject || props.newInProject
    ? enrichWorkbenchForProject(defaultBaseState, (initialTab && isProjectWorkbenchTab(initialTab) ? initialTab : 'preview') as ProjectBuiltInTab)
    : initialTab
      ? openAgentWorkbenchTab(defaultBaseState, initialTab)
      : defaultBaseState,
)
const configMounted = ref(initialTab === 'config' || initialTab === 'automation' || workspaceOpen.value)
const runsMounted = ref(initialTab === 'runs')
const skillsMounted = ref(false)
const workbenchTab = computed(() => workbench.value.activeTabID)
const openSubagentTabs = computed(() => workbench.value.tabs.filter(isSubagentTab))
const openAttachmentTabs = computed(() => workbench.value.tabs.filter(isAttachmentTab))

async function resolveProjectEntryThread(): Promise<void> {
  if (props.newInProject) {
    resolvingProjectEntry.value = false
    pendingProject.value = props.newInProject
    resolvedInitialThreadID.value = ''
    return
  }
  if (!props.initialProject) {
    resolvingProjectEntry.value = false
    resolvedInitialThreadID.value = props.threadId
    return
  }
  resolvingProjectEntry.value = true
  pendingProject.value = props.initialProject
  resolvedInitialThreadID.value = ''
  try {
    const page = await listSessionsWithTargetCount(props.api, props.name, { targetPrimaryCount: 100, pageSize: 100 })
    const latest = latestSessionForProject(props.api.cluster, props.name, props.initialProject, page.items)
    if (latest) {
      resolvedInitialThreadID.value = latest
      activeSessionID.value = latest
      pendingProject.value = ''
    } else {
      resolvedInitialThreadID.value = ''
      activeSessionID.value = ''
    }
  } catch {
    resolvedInitialThreadID.value = ''
  } finally {
    resolvingProjectEntry.value = false
  }
}

watch([() => props.initialProject, () => props.newInProject, () => props.threadId, () => props.tab], ([nextInitial, nextNewIn, nextThreadID, nextTab], prev) => {
  const effectiveThreadChanged = Boolean(nextThreadID && activeSessionID.value && nextThreadID !== activeSessionID.value)
  const leavingThreadForNewChat = !nextThreadID && !nextInitial && !nextNewIn && nextTab === 'chat' && Boolean(prev)
  if (effectiveThreadChanged || leavingThreadForNewChat) {
    anchoredProjectName.value = ''
    sessionProjects.value = []
    if (!nextThreadID) sessionProjectName.value = ''
  }
  if (nextNewIn) {
    anchoredProjectName.value = nextNewIn
    sessionProjects.value = []
    pendingProject.value = nextNewIn
    resolvedInitialThreadID.value = ''
    chatView.value?.startNewChat()
  } else if (nextInitial) {
    void resolveProjectEntryThread()
  } else if (nextThreadID) {
    resolvedInitialThreadID.value = nextThreadID
    activeSessionID.value = nextThreadID
  } else if (props.tab !== 'chat' && activeSessionID.value) {
    resolvedInitialThreadID.value = activeSessionID.value
  } else {
    resolvedInitialThreadID.value = undefined
  }
}, { immediate: true })

watch(activeProjectName, (next, prev) => {
  if (next && next !== prev) {
    const targetTab = (isProjectWorkbenchTab(workbench.value.activeTabID)
      ? workbench.value.activeTabID
      : 'preview') as ProjectBuiltInTab
    workbench.value = enrichWorkbenchForProject(workbench.value, targetTab)
    workspaceOpen.value = true
    workbenchExplicitlyOpened.value = true
  } else if (!next && prev) {
    workbench.value = stripProjectWorkbenchTabs(workbench.value)
    if (!keepWorkbenchOpen.value) {
      workspaceOpen.value = false
      workbenchExplicitlyOpened.value = false
    }
  }
})

function onSessionChange(info: { id: string; title: string }): void {
  const prevSessionID = activeSessionID.value
  activeSessionID.value = info.id
  if (info.id !== prevSessionID) {
    workbench.value = stripSubagentTabs(workbench.value, info.id || undefined)
    workbench.value = stripAttachmentTabs(workbench.value, info.id || undefined)
    activeThreadAttachments.value = info.id
      ? activeThreadAttachments.value.filter(entry => entry.sessionID === info.id)
      : []
    if (prevSessionID || !info.id) {
      activeThreadSubagents.value = []
      activeThreadPullRequests.value = []
    }
  }
  if (resolvingProjectEntry.value) return
  if (info.id && pendingProject.value) {
    const boundHere = getSessionProjectCache(props.api.cluster, props.name, info.id) || sessionProjectName.value
    if (boundHere) {
      pendingProject.value = ''
    } else if (!props.newInProject && resolvedInitialThreadID.value === info.id) {
      pendingProject.value = ''
    }
  }
}

function onSubagentsChange(items: SubagentCall[]): void {
  activeThreadSubagents.value = items
  if (!items.length) return
  const byID = new Map(items.map(item => [item.id, item]))
  let changed = false
  const nextTabs = workbench.value.tabs.map(tab => {
    if (tab.kind !== 'subagent' || !tab.subagent) return tab
    const fresh = byID.get(tab.subagent.subagentId)
    if (!fresh || fresh.role === tab.title) return tab
    changed = true
    return { ...tab, title: fresh.role, subagent: { ...tab.subagent, title: fresh.role } }
  })
  if (changed) workbench.value = { ...workbench.value, tabs: nextTabs }
}

function onPullRequestsChange(items: TrackedPullRequest[]): void {
  const agent = props.name
  const sid = activeSessionID.value
  activeThreadPullRequests.value = agent && sid && dismissingPRKeys.size
    ? items.filter(item => !dismissingPRKeys.has(`${agent}:${sid}:${item.key}`))
    : items
}

let unmounted = false
onBeforeUnmount(() => {
  unmounted = true
})

const dismissingPRKeys = new Set<string>()

async function dismissPullRequest(pr: TrackedPullRequest): Promise<void> {
  const sid = activeSessionID.value
  if (!sid || pr.dismissible === false) return
  const agent = props.name
  const token = `${agent}:${sid}:${pr.key}`
  if (dismissingPRKeys.has(token)) return
  dismissingPRKeys.add(token)
  const idx = activeThreadPullRequests.value.findIndex(item => item.key === pr.key)
  activeThreadPullRequests.value = activeThreadPullRequests.value.filter(item => item.key !== pr.key)
  try {
    await props.api.dismissSessionPullRequest(agent, sid, pr.key)
  } catch (error) {
    if (!unmounted) {
      if (props.name === agent && activeSessionID.value === sid && !activeThreadPullRequests.value.some(item => item.key === pr.key)) {
        const next = [...activeThreadPullRequests.value]
        const insertAt = idx >= 0 ? Math.min(idx, next.length) : next.length
        next.splice(insertAt, 0, pr)
        activeThreadPullRequests.value = next
      }
      toast('error', error instanceof Error ? `Could not remove pull request: ${error.message}` : 'Could not remove pull request.')
    }
  } finally {
    dismissingPRKeys.delete(token)
  }
}

function openSubagentByID(subagentID: string): void {
  const parentSessionId = activeSessionID.value
  if (!parentSessionId) return
  const match = activeThreadSubagents.value.find(item => item.id === subagentID || item.conversationID === subagentID)
  if (!match) return
  workbenchExplicitlyOpened.value = true
  workbench.value = openSubagentTab(workbench.value, {
    parentSessionId,
    subagentId: match.id,
    title: match.role,
  })
  workspace.value?.open()
  workspaceOpen.value = true
}

function resolveSubagentForTab(tab: { subagent?: { subagentId: string } }): SubagentCall | null {
  const id = tab.subagent?.subagentId
  if (!id) return null
  return activeThreadSubagents.value.find(item => item.id === id) ?? null
}

function openAttachmentInWorkbench(payload: { receipt: AgentKitAttachmentReceipt; sessionID: string; agent: string }): void {
  const parentSessionId = activeSessionID.value || payload.sessionID
  if (!parentSessionId) return
  const entry: ThreadAttachmentEntry = {
    ...payload,
    loadAttachment: (receipt: AgentKitAttachmentReceipt, signal: AbortSignal): Promise<Blob> =>
      props.api.attachmentBytes(payload.agent, payload.sessionID, receipt.id, signal),
  }
  const existingIdx = activeThreadAttachments.value.findIndex(item => item.receipt.id === payload.receipt.id)
  if (existingIdx < 0) {
    activeThreadAttachments.value = [entry, ...activeThreadAttachments.value]
  } else {
    const existing = activeThreadAttachments.value[existingIdx]
    const reused = existing.agent === payload.agent && existing.sessionID === payload.sessionID
      ? { ...payload, loadAttachment: existing.loadAttachment }
      : entry
    const next = [...activeThreadAttachments.value]
    next[existingIdx] = reused
    activeThreadAttachments.value = next
  }
  workbenchExplicitlyOpened.value = true
  workbench.value = openAttachmentTab(workbench.value, {
    parentSessionId,
    attachmentId: payload.receipt.id,
    title: attachmentDisplayLabel(payload.receipt),
    filename: payload.receipt.filename,
  })
  workspace.value?.open()
  workspaceOpen.value = true
}

function resolveAttachmentForTab(tab: { attachment?: { attachmentId: string } }): ThreadAttachmentEntry | null {
  const id = tab.attachment?.attachmentId
  if (!id) return null
  return activeThreadAttachmentsById.value.get(id) ?? null
}

function childSubagentsOf(parentSubagentID: string): SubagentCall[] {
  return activeThreadSubagents.value.filter(item => item.parentSubagentID === parentSubagentID)
}

function onSessionProject(projectName: string): void {
  sessionProjectName.value = projectName
  if (projectName) pendingProject.value = ''
}

function onSessionProjects(projects: string[]): void {
  const next = normalizeProjectList(projects)
  sessionProjects.value = next
  sessionProjectName.value = next[0] || ''
  if (next.length) pendingProject.value = ''
}

function onProjectBound(projectName: string): void {
  anchoredProjectName.value = projectName
  sessionProjectName.value = projectName
  if (projectName && !sessionProjects.value.includes(projectName)) {
    sessionProjects.value = normalizeProjectList([projectName, ...sessionProjects.value])
  }
  pendingProject.value = ''
  workbench.value = enrichWorkbenchForProject(workbench.value, 'preview')
  workspaceOpen.value = true
  workbenchExplicitlyOpened.value = true
  if (projectName && !props.store.project(projectName)) {
    void props.store.refresh('projects')
  }
}

function selectWorkbenchProject(projectName: string): void {
  const clean = projectName.trim()
  if (!clean) return
  anchoredProjectName.value = clean
  if (!props.store.project(clean)) {
    void props.store.refresh('projects')
  }
}

function openFileInWorkbench(target: FileLinkTarget): void {
  if (!target.path || !activeProjectName.value) return
  workbench.value = activateAgentWorkbenchTab(enrichWorkbenchForProject(workbench.value, 'code'), 'code')
  workspaceOpen.value = true
  workbenchExplicitlyOpened.value = true
  codeFileOpenRequest.value = { nonce: ++codeFileOpenNonce, ...target }
}

watch([activeSessionID, activeProjectName], () => {
  codeFileOpenRequest.value = null
})

function openProjectInWorkbench(projectName: string): void {
  const clean = projectName.trim()
  if (!clean) return
  selectWorkbenchProject(clean)
  workbench.value = activateAgentWorkbenchTab(enrichWorkbenchForProject(workbench.value, 'preview'), 'preview')
  workspaceOpen.value = true
  workbenchExplicitlyOpened.value = true
}

function onProjectUpdated(_projectName: string): void {
  projectRefreshTick.value++
}

function onProjectTemplateChanged(_templateName: string): void {
  void props.store.refresh('projects')
  projectRefreshTick.value++
}

function startThreadInProject(projectName: string): void {
  anchoredProjectName.value = projectName
  sessionProjectName.value = ''
  sessionProjects.value = []
  pendingProject.value = projectName
  resolvedInitialThreadID.value = ''
  chatView.value?.startNewChat()
  workbench.value = enrichWorkbenchForProject(workbench.value, 'preview')
  workspaceOpen.value = true
  workbenchExplicitlyOpened.value = true
}

function unlinkActiveProject(): void {
  const currentActive = activeProjectName.value
  const linked = activeLinkedProjects.value
  if (currentActive && !linked.includes(currentActive)) {
    anchoredProjectName.value = ''
    return
  }
  if (linked.length > 1 && currentActive) {
    const remaining = linked.filter(name => name !== currentActive)
    anchoredProjectName.value = remaining[0] ?? ''
    sessionProjectName.value = remaining[0] ?? ''
    sessionProjects.value = remaining
    if (activeSessionID.value) {
      void (chatView.value?.setSessionProjects
        ? chatView.value.setSessionProjects(remaining)
        : chatView.value?.setSessionProject(remaining[0] ?? null))
    }
    return
  }
  if (activeSessionID.value) {
    void chatView.value?.setSessionProject(null)
  }
  anchoredProjectName.value = ''
  sessionProjectName.value = ''
  sessionProjects.value = []
  pendingProject.value = ''
  workbench.value = stripProjectWorkbenchTabs(workbench.value)
  if (!keepWorkbenchOpen.value) workspaceOpen.value = false
}

watch(workbenchStorageKey, () => {
  keepWorkbenchOpen.value = preferredWorkbenchOpen()
})

function navigate(route: Route, mode?: NavMode): void { emit('navigate', route, mode) }

function ensureWorkbenchSurfaceMounted(tab: AgentWorkbenchTabID): void {
  if (tab === 'config' || tab === 'tools' || tab === 'automation') configMounted.value = true
  if (tab === 'runs') runsMounted.value = true
  if (tab === 'skills') skillsMounted.value = true
}

// routeTab is the address a workbench tab has; Project tabs (unless entered via
// /projects/<name>), Tools, and Skills keep the agent's chat address.
function routeTab(tab: AgentWorkbenchTabID): AgentTab {
  if (tab === 'config' || tab === 'automation' || tab === 'runs') {
    return tab
  }
  return 'chat'
}
function navigateToTab(tab: AgentWorkbenchTabID): void {
  if (props.initialProject && (tab === 'preview' || tab === 'code' || tab === 'publishing' || tab === 'history')) {
    navigate({ kind: 'project', name: props.initialProject, tab })
    return
  }
  const target = routeTab(tab)
  if (target === props.tab && !props.runId) return
  navigate({ kind: 'agent', name: props.name, tab: target, ...(target === 'chat' && (activeSessionID.value || props.threadId) ? { threadID: activeSessionID.value || props.threadId } : {}) })
}

watch([() => props.tab, () => props.automationCreateOpen, () => props.runId], ([tab, createOpen], [previousTab]) => {
  const wanted = workbenchTabFor(tab) ?? (createOpen ? 'automation' : null)
  if (tab === previousTab && !createOpen && wanted !== 'runs') return
  if (wanted) {
    workbenchExplicitlyOpened.value = true
    workbench.value = openAgentWorkbenchTab(workbench.value, wanted)
    workspaceOpen.value = true
    ensureWorkbenchSurfaceMounted(wanted)
  } else if (workbench.value.activeTabID === 'config' || workbench.value.activeTabID === 'automation' || workbench.value.activeTabID === 'runs') {
    // Chat is also the address an explicit workbench close and browser Back
    // land on. Keep that close authoritative until the person reopens it.
    workspaceOpen.value = false
  }
})

function toggleWorkbench(event: MouseEvent): void {
  const trigger = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
  if (workspaceOpen.value) {
    workspace.value?.close()
    return
  }
  workbenchExplicitlyOpened.value = true
  workspace.value?.open(trigger)
  workspaceOpen.value = true
  ensureWorkbenchSurfaceMounted(workbench.value.activeTabID)
  if (workbench.value.activeTabID !== 'launcher') navigateToTab(workbench.value.activeTabID)
}

function openAgentConfig(event: MouseEvent): void {
  const trigger = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
  workspace.value?.open(trigger)
  workbench.value = openAgentWorkbenchTab(workbench.value, 'config')
  selectWorkbenchTab('config')
}

function onWorkspaceCompactChange(compact: boolean): void {
  workspaceCompact.value = compact
  if (compact && !workbenchExplicitlyOpened.value) workspaceOpen.value = false
}

function closeWorkbench(): void {
  workbenchExplicitlyOpened.value = false
  workspaceOpen.value = false
  if (props.tab !== 'chat') {
    navigate({
      kind: 'agent',
      name: props.name,
      tab: 'chat',
      ...(activeSessionID.value ? { threadID: activeSessionID.value } : {}),
    })
  }
}

function selectWorkbenchTab(tab: WorkbenchTab): void {
  workbenchExplicitlyOpened.value = true
  if (tab !== 'launcher') previousWorkbenchTabBeforeLauncher.value = null
  else if (workbench.value.activeTabID !== 'launcher') previousWorkbenchTabBeforeLauncher.value = workbench.value.activeTabID
  workbench.value = activateAgentWorkbenchTab(workbench.value, tab)
  workspaceOpen.value = true
  ensureWorkbenchSurfaceMounted(tab)
  if (tab !== 'launcher') navigateToTab(tab)
}

// The chat's list of the agent's skills opens the Skills tab.
const requestedSkill = ref<{ id: string; nonce: number } | null>(null)
let skillRequestNonce = 0

function openSkillsTab(skillID?: string): void {
  requestedSkill.value = skillID ? { id: skillID, nonce: ++skillRequestNonce } : null
  workspace.value?.open()
  workbench.value = openAgentWorkbenchTab(workbench.value, 'skills')
  selectWorkbenchTab('skills')
}

function handleBuildSkill(): void {
  chatView.value?.setDraft?.('Use the system:build-skill skill to help me design and create a new workspace skill.')
  if (workspaceCompact.value) closeWorkbench()
}

const previousWorkbenchTabBeforeLauncher = ref<WorkbenchTab | null>(null)

watch([activeProjectName, activeSessionID], () => {
  previousWorkbenchTabBeforeLauncher.value = null
})

function openWorkbenchLauncherTab(): void {
  workbenchExplicitlyOpened.value = true
  if (workbench.value.activeTabID !== 'launcher') {
    previousWorkbenchTabBeforeLauncher.value = workbench.value.activeTabID
  }
  workspace.value?.open()
  workspaceOpen.value = true
  workbench.value = openAgentWorkbenchLauncher(workbench.value)
}

function selectWorkbenchLauncherTab(tab: AgentWorkbenchBuiltInTab): void {
  workbenchExplicitlyOpened.value = true
  previousWorkbenchTabBeforeLauncher.value = null
  workbench.value = selectAgentWorkbenchLauncherTab(workbench.value, tab)
  workspaceOpen.value = true
  ensureWorkbenchSurfaceMounted(tab)
  navigateToTab(tab)
}

function selectWorkbenchLauncherExistingTab(tab: WorkbenchTab): void {
  workbenchExplicitlyOpened.value = true
  previousWorkbenchTabBeforeLauncher.value = null
  workbench.value = selectAgentWorkbenchLauncherExistingTab(workbench.value, tab)
  workspaceOpen.value = true
  const targetTab = workbench.value.tabs.find(item => item.id === tab)
  if (targetTab && !isSubagentTab(targetTab) && !isAttachmentTab(targetTab)) {
    ensureWorkbenchSurfaceMounted(tab)
    navigateToTab(tab)
  }
}

function dismissWorkbenchLauncher(): void {
  const next = dismissAgentWorkbenchLauncher(workbench.value, previousWorkbenchTabBeforeLauncher.value ?? undefined)
  previousWorkbenchTabBeforeLauncher.value = null
  if (next === workbench.value || next.activeTabID === 'launcher') return
  workbench.value = next
  const nextTab = next.tabs.find(tab => tab.id === next.activeTabID)
  if (nextTab && !isSubagentTab(nextTab) && !isAttachmentTab(nextTab)) {
    ensureWorkbenchSurfaceMounted(nextTab.id)
    navigateToTab(nextTab.id)
  }
}

function closeWorkbenchTab(tab: WorkbenchTab): void {
  workbenchExplicitlyOpened.value = true
  if (tab === 'launcher' || tab === previousWorkbenchTabBeforeLauncher.value) {
    previousWorkbenchTabBeforeLauncher.value = null
  }
  const wasActive = workbench.value.activeTabID === tab
  workbench.value = closeAgentWorkbenchTab(workbench.value, tab)
  if (wasActive && workbench.value.activeTabID !== 'launcher') {
    workspaceOpen.value = true
    ensureWorkbenchSurfaceMounted(workbench.value.activeTabID)
    navigateToTab(workbench.value.activeTabID)
  }
}

function reorderWorkbenchTabs(draggedTab: WorkbenchTab, targetTab: WorkbenchTab, placement: AgentWorkbenchTabDropPlacement): void {
  workbench.value = reorderAgentWorkbenchTab(workbench.value, draggedTab, targetTab, placement)
}

// A child page's navigation stays in this workspace when it is about this
// agent: a run opens in the Runs tab, a tab of this agent in the workbench.
function handleChildNavigate(route: Route, mode?: NavMode): void {
  if (route.kind === 'run') {
    navigate({ kind: 'agent', name: props.name, tab: 'runs', runID: route.id }, mode)
    return
  }
  if (route.kind === 'agent' && route.name === props.name) {
    if (route.tab !== 'chat') workbench.value = openAgentWorkbenchTab(workbench.value, route.tab)
    navigate(route, mode)
    return
  }
  navigate(route, mode)
}

const backHref = computed(() => `${(props.api.ctx.basePath ?? '').replace(/\/+$/, '')}/${pathFor({ kind: 'menu', menu: 'agents' })}`)

async function remove(): Promise<void> {
  if (deleteBusy.value) return
  const target = agent.value
  if (!target) return
  const authority = captureAuthority()
  const name = props.name
  const ok = await confirmDialog({
    title: `Delete agent “${name}”?`,
    message: 'This also deletes its chat history and its ServiceAccount.',
    danger: true,
    confirmLabel: 'Delete agent',
  })
  if (!ok || !authorityIsCurrent(authority) || name !== props.name || deleteBusy.value ||
      !sameDeleteTarget(target, agent.value ?? undefined, item => item.metadata.uid)) return
  const operation = ++deleteOperation
  const isCurrent = () => operation === deleteOperation && authorityIsCurrent(authority) && name === props.name
  deleteBusy.value = true
  try {
    const result = await mutate(authority.store, {
      run: async () => { await authority.api.deleteAgent(name, target.metadata.uid); return true },
      success: `Agent deletion requested for ${name}.`,
      failure: 'Delete failed',
      reload: ['agents'],
      onFailure: e => {
        if (isCurrent()) deleteFailure.value = (e as Error).message || 'The request failed.'
        return true
      },
    })
    if (result && isCurrent()) {
      deleteFailure.value = ''
      navigate({ kind: 'menu', menu: 'agents' })
    }
  } finally {
    if (operation === deleteOperation) deleteBusy.value = false
  }
}
</script>

<template>
  <div class="agents-detail agents-detail--workspace">
    <ResourcePage
      class="agents-resource-page"
      :title="title"
      fill
      :show-header="!agent || !slice.hasSnapshot"
      kind="Agent"
      :subtitle="subtitle"
      :loaded="slice.hasSnapshot"
      :loading="slice.loading"
      :error="readError"
      :stale="slice.hasSnapshot && !!slice.error"
      retryable
      @retry="store.refresh('agents')"
    >
      <template #body>
        <div v-if="!agent && !agentRead" class="k-card agents-state" role="status">Loading the agent…</div>
        <div v-else-if="!agent" class="k-card agents-state agents-state-empty" role="status">
          No agent named “{{ name }}” in {{ slice.error ? 'the last loaded workspace snapshot' : 'this workspace' }}.
        </div>
        <div v-else class="agents-resource-body agents-resource-body--workspace">
          <AIWorkspace
            ref="workspace"
            :id="domID('agents-workbench')"
            class="agents-workspace"
            data-agent-workspace
            :open="workspaceOpen"
            :mobile-breakpoint="767"
            aria-label="Agent workspace"
            conversation-label="Agent conversation"
            workbench-label="Agent workbench"
            @compact-change="onWorkspaceCompactChange"
            @close="closeWorkbench"
          >
            <template #conversation>
              <AgentChat
                ref="chatView"
                class="agents-conversation-page"
                :store="store"
                :api="api"
                :name="name"
                :thread-id="resolvedInitialThreadID"
                :projects="projectsList"
                :active-project="activeProjectName || undefined"
                :pending-project="pendingProject || undefined"
                :readiness="readiness"
                :conversation-hidden="workspaceOpen && workspaceCompact"
                :can-open-project-in-workbench="true"
                :can-open-attachment-in-workbench="!workspaceCompact"
                :can-open-file-in-workbench="true"
                @not-ready="rearmReadiness"
                @select-pending-project="pendingProject = $event"
                @session-change="onSessionChange"
                @session-project="onSessionProject"
                @session-projects="onSessionProjects"
                @project-bound="onProjectBound"
                @project-updated="onProjectUpdated"
                @create-in-project="startThreadInProject"
                @navigate="handleChildNavigate"
                @open-skills="openSkillsTab"
                @open-subagent="openSubagentByID"
                @subagents-change="onSubagentsChange"
                @pull-requests-change="onPullRequestsChange"
                @open-project="openProjectInWorkbench"
                @open-attachment="openAttachmentInWorkbench"
                @open-file="openFileInWorkbench"
              >
                <template #leading>
                  <ResourceBackLink
                    class="k-ai-conversation-back"
                    icon-only
                    :href="backHref"
                    :disabled="deleteBusy"
                    aria-label="Back to agents"
                    title="Back to agents"
                    @back="navigate({ kind: 'menu', menu: 'agents' })"
                  />
                  <span class="k-ai-conversation-header__divider" aria-hidden="true" />
                </template>
                <template #heading="{ titleControl }">
                  <AIConversationIdentity class="agents-agent-heading">
                    <template #icon>
                      <Bot :size="16" :stroke-width="1.75" aria-hidden="true" />
                    </template>
                    <template #title>
                      <ChatTitleControl v-bind="titleControl" />
                    </template>
                    <template #context>
                      <h1 data-agent-workspace-title :title="title">{{ title }}</h1>
                    </template>
                  </AIConversationIdentity>
                </template>
                <template #actions>
                  <ProjectOverviewPopover
                    v-if="activeProjectName"
                    :project-name="activeProjectName"
                    :project="activeProject"
                    :projects="activeThreadProjects"
                    :pull-requests="activeThreadPullRequests"
                    :can-dismiss-pull-requests="Boolean(activeSessionID)"
                    :can-unlink="Boolean(activeSessionID && activeLinkedProjects.includes(activeProjectName))"
                    allow-new-thread
                    @open-project="navigate({ kind: 'project', name: activeProjectName })"
                    @select-project="selectWorkbenchProject"
                    @share="shareDialogOpen = true"
                    @new-thread="startThreadInProject(activeProjectName)"
                    @unlink="unlinkActiveProject"
                    @dismiss-pull-request="dismissPullRequest"
                  />
                  <ThreadOverviewPopover
                    v-else-if="activeThreadPullRequests.length"
                    :pull-requests="activeThreadPullRequests"
                    :can-dismiss-pull-requests="Boolean(activeSessionID)"
                    :session-key="activeSessionID"
                    @dismiss-pull-request="dismissPullRequest"
                  />
                  <button
                    v-if="activeProjectName"
                    type="button"
                    class="k-btn k-btn--ghost k-btn--sm agents-share-btn"
                    @click="shareDialogOpen = true"
                  >
                    <Share2 :size="13" :stroke-width="1.75" aria-hidden="true" />
                    <span>Share</span>
                  </button>
                  <StatusBadge v-if="notReady && readiness.state === 'blocked'" class="agents-agent-status" :status="notReady" tone="warning" :title="notReadyMessage || notReady" />
                  <button
                    class="agents-workbench-toggle"
                    type="button"
                    :aria-controls="domID('agents-workbench')"
                    data-agent-workbench-toggle
                    :aria-expanded="workspaceOpen ? 'true' : 'false'"
                    :aria-label="workspaceOpen ? 'Hide workbench' : 'Show workbench'"
                    :title="workspaceOpen ? 'Hide workbench' : 'Show workbench'"
                    @click="toggleWorkbench"
                  >
                    <PanelRight :stroke-width="1.75" aria-hidden="true" />
                  </button>
                </template>
                <template #empty-setup>
                  <button
                    v-show="!workspaceOpen"
                    class="k-ai-launcher__card agents-chat-starter agents-chat-setup"
                    type="button"
                    :aria-labelledby="domID('agents-chat-setup-title')"
                    :aria-describedby="domID('agents-chat-setup-description')"
                    @click="openAgentConfig"
                  >
                    <span>
                      <strong :id="domID('agents-chat-setup-title')">Configure agent</strong>
                      <span :id="domID('agents-chat-setup-description')">Edit instructions, tools, identity and automation in the Workbench.</span>
                    </span>
                    <PanelRight :size="16" :stroke-width="1.75" aria-hidden="true" />
                  </button>
                </template>
              </AgentChat>
            </template>
            <template #workbench-header>
              <AgentWorkbenchHeader
                :tabs="workbench.tabs"
                :active="workbenchTab"
                @select="selectWorkbenchTab"
                @close="closeWorkbenchTab"
                @reorder="reorderWorkbenchTabs"
                @new-tab="openWorkbenchLauncherTab"
              />
            </template>
            <template #workbench>
              <AgentWorkbench :active="workbenchTab" :tabs="workbench.tabs" :has-project="!!activeProjectName" include-agent-tabs :subagent-tabs="openSubagentTabs" :attachment-tabs="openAttachmentTabs">
                <template v-if="activeProjectName" #preview>
                  <ProjectPreviewPane
                    :api="api"
                    :project-name="activeProjectName"
                    :agent-name="name"
                    :thread-scope="activeSessionID || chatView?.draftScope || ''"
                    :can-annotate="true"
                    :assistant-busy="Boolean(chatView?.hasActiveTurn?.())"
                    :active="workspaceOpen && workbenchTab === 'preview'"
                    :refresh-tick="projectRefreshTick"
                    @open-tab="selectWorkbenchTab($event as WorkbenchTab)"
                    @template-changed="onProjectTemplateChanged"
                  />
                </template>
                <template v-if="activeProjectName" #code>
                  <ProjectCodePane :api="api" :project-name="activeProjectName" :active="workspaceOpen && workbenchTab === 'code'" :refresh-tick="projectRefreshTick" :open-request="codeFileOpenRequest" />
                </template>
                <template v-if="activeProjectName" #publishing>
                  <ProjectPublishingPane :api="api" :project-name="activeProjectName" :active="workspaceOpen && workbenchTab === 'publishing'" :refresh-tick="projectRefreshTick" @open-share="shareDialogOpen = true" @open-tab="selectWorkbenchTab($event as WorkbenchTab)" @promoted="store.refresh('projects')" />
                </template>
                <template v-if="activeProjectName" #history>
                  <ProjectHistoryPane :api="api" :project-name="activeProjectName" :active="workspaceOpen && workbenchTab === 'history'" :refresh-tick="projectRefreshTick" @restored="projectRefreshTick++" />
                </template>
                <template v-if="activeProjectName" #integrations>
                  <ProjectIntegrationsPane :store="store" :api="api" :project-name="activeProjectName" :active="workspaceOpen && workbenchTab === 'integrations'" @open-share="shareDialogOpen = true" @open-tab="selectWorkbenchTab($event as WorkbenchTab)" />
                </template>
                <template v-if="activeProjectName" #project-settings>
                  <ProjectSettingsPane :store="store" :api="api" :project-name="activeProjectName" :refresh-tick="projectRefreshTick" @unlink="unlinkActiveProject" @deleted="unlinkActiveProject" @template-changed="onProjectTemplateChanged" />
                </template>
                <template #config>
                  <AgentConfig v-if="configMounted" :store="store" :api="api" :name="name" workbench-sections :automation-active="workspaceOpen && workbenchTab === 'automation'" @navigate="handleChildNavigate">
                    <template #destructive-actions>
                      <AgentsWorkbenchSection v-if="!workspaceCompact" class="agents-config-sec" :heading-id="domID('agent-layout-heading')" title="Layout">
                        <label class="agents-check k-checkbox-hit">
                          <input class="k-checkbox" type="checkbox" data-keep-workbench-open :checked="keepWorkbenchOpen" @change="setKeepWorkbenchOpen" />
                          Keep the workbench open on desktop
                        </label>
                      </AgentsWorkbenchSection>
                      <AgentsWorkbenchSection class="agents-config-sec" :heading-id="domID('agent-delete-heading')" title="Delete agent" description="Delete this agent, its chat history and its ServiceAccount.">
                        <ResourceDeleteFailure
                          v-if="deleteFailure"
                          :title="`Could not delete agent ${name}`"
                          :message="deleteFailure"
                          :return-focus="deleteButton"
                          retry-hint="Use Delete agent to try again."
                          @dismiss="deleteFailure = ''"
                        />
                        <div class="agents-form-actions">
                          <button
                            ref="deleteButton"
                            class="k-btn k-btn--danger-solid"
                            type="button"
                            aria-label="Delete agent"
                            :aria-disabled="deleteBusy || undefined"
                            :aria-busy="deleteBusy ? 'true' : undefined"
                            @click="remove"
                          >
                            <Trash2 :stroke-width="1.75" aria-hidden="true" />
                            {{ deleteBusy ? 'Deleting agent…' : 'Delete agent' }}
                          </button>
                        </div>
                      </AgentsWorkbenchSection>
                    </template>
                  </AgentConfig>
                </template>
                <template #runs>
                  <Activity v-if="runsMounted" v-show="!runId" :store="store" :api="api" :agent="name" @navigate="handleChildNavigate" />
                  <RunDetail v-if="runsMounted && runId" :key="runId" :store="store" :api="api" :run-id="runId" :embedded-agent="name" @navigate="handleChildNavigate" />
                </template>
                <template #skills>
                  <AgentSkillsWorkbench v-if="skillsMounted" :store="store" :api="api" :name="name" :active="workspaceOpen && workbenchTab === 'skills'" :requested-skill="requestedSkill" can-build-skill @build-skill="handleBuildSkill" @requested-skill-handled="nonce => { if (requestedSkill?.nonce === nonce) requestedSkill = null }" />
                </template>
                <template #subagent="{ tab }">
                  <SubagentWorkbenchView
                    v-if="resolveSubagentForTab(tab)"
                    :subagent="resolveSubagentForTab(tab)!"
                    :child-subagents="childSubagentsOf(resolveSubagentForTab(tab)!.id)"
                    :all-subagents="activeThreadSubagents"
                    @open-subagent="openSubagentByID"
                  />
                  <div v-else class="agents-genui-empty">Loading subagent…</div>
                </template>
                <template #attachment="{ tab }">
                  <AITextAttachmentReader
                    v-if="resolveAttachmentForTab(tab)"
                    :receipt="resolveAttachmentForTab(tab)!.receipt"
                    :load-attachment="resolveAttachmentForTab(tab)!.loadAttachment"
                    variant="workbench"
                  />
                  <div v-else class="agents-genui-empty">Loading attachment…</div>
                </template>
                <template #launcher>
                  <AgentWorkbenchLauncher
                    :tabs="workbench.tabs"
                    :active="workspaceOpen && workbenchTab === 'launcher'"
                    :project-name="activeProjectName || undefined"
                    :agent-name="title"
                    include-agent-tabs
                    :supports-artifacts="false"
                    :pull-requests="activeThreadPullRequests"
                    :subagents="activeThreadSubagents.map(sub => ({
                      id: sub.id,
                      parentSubagentID: sub.parentSubagentID,
                      role: sub.role,
                      agentType: sub.agentType,
                      status: sub.status,
                      stepCount: sub.steps.length,
                      durationMS: sub.durationMS,
                    }))"
                    @select="selectWorkbenchLauncherTab"
                    @select-existing-tab="selectWorkbenchLauncherExistingTab"
                    @open-pull-request="openPullRequestExternal"
                    @open-subagent="openSubagentByID"
                    @close-workbench="closeWorkbench"
                    @dismiss="dismissWorkbenchLauncher"
                  />
                </template>
              </AgentWorkbench>
            </template>
          </AIWorkspace>
          <ProjectShareDialog
            v-if="activeProjectName"
            :open="shareDialogOpen"
            :api="api"
            :project-name="activeProjectName"
            @close="shareDialogOpen = false"
          />
        </div>
      </template>
    </ResourcePage>
  </div>
</template>
