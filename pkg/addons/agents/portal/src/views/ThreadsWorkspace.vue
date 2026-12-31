<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, onScopeDispose, ref, shallowRef, watch } from 'vue'
import {
  AppWindow,
  ArrowLeft,
  Bot,
  ChevronRight,
  Folder,
  FolderGit2,
  FolderPlus,
  GripVertical,
  Layers,
  Link2Off,
  Loader2,
  Lock,
  Maximize,
  Menu,
  MessageSquareShare,
  Minimize,
  MoreHorizontal,
  MoreVertical,
  PanelLeft,
  PanelRight,
  Pencil,
  Pin,
  Plus,
  Search,
  Server,
  SlidersHorizontal,
  Trash2,
  Users,
  X,
} from 'lucide-vue-next'
import { followAddonTarget } from '@portal/addons/addonLinks'
import { type AIAgentMenuChoice } from '@portal/agentkit/AIAgentModelMenu.vue'
import AIConversationIdentity from '@portal/agentkit/AIConversationIdentity.vue'
import AIMobileSheet from '@portal/agentkit/AIMobileSheet.vue'
import AITextAttachmentReader from '@portal/agentkit/AITextAttachmentReader.vue'
import PresenceStack, { type PresenceState, type PresenceViewer } from '@portal/portalkit/PresenceStack.vue'
import type { AgentKitAttachmentReceipt } from '@portal/agentkit/composer'
import { attachmentDisplayLabel } from '@portal/agentkit/textAttachment'
import AIWorkspace from '@portal/agentkit/AIWorkspace.vue'
import { detectAIModelBrand, harnessLabelForName, providerTypeForHarness } from '@portal/agentkit/modelBrand'
import {
  effectiveEffortForModel,
  normalizeReasoningEffortMap,
  reasoningEffortLabel,
} from '@portal/agentkit/modelReasoning'
import { ensureAgentUIStyles } from '@portal/agentkit/styles'
import {
  acquireInertSiblings,
  focusFirstInContainer,
  isEscapeDismissEvent,
  restoreFocusTarget,
  trapTabInContainer,
} from '@portal/portalkit/focusTrap'
import { useShowThinking } from '@portal/agentkit/thinkingPreference'
import { useWorkspaceDirectory } from '@portal/portalkit/workspaceDirectory'
import {
  assistantThreadPinStorageKey,
  readAssistantThreadPins,
  removeAssistantThreadPin,
  toggleAssistantThreadPin,
} from '@portal/agentkit/threadPins'
import {
  markAssistantThreadRead,
  markAssistantThreadUnread,
  reconcileAssistantThreadReadState,
  removeAssistantThreadReadState,
} from '@portal/agentkit/threadReadState'
import AIThreadsSkeleton from '@portal/agentkit/AIThreadsSkeleton.vue'
import LocalProjectModal, { type RemovedLocalProjectEvent } from '@portal/agentkit/LocalProjectModal.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { toast } from '@portal/portalkit/toast'
import ChatTitleControl from '../components/ChatTitleControl.vue'
import LocalProjectOverviewPopover from '../components/LocalProjectOverviewPopover.vue'
import ProjectGroupMenu from '../components/ProjectGroupMenu.vue'
import ProjectOverviewPopover from '../components/ProjectOverviewPopover.vue'
import ThreadOverviewPopover from '../components/ThreadOverviewPopover.vue'
import ThreadPullRequestsSection from '../components/ThreadPullRequestsSection.vue'
import ThreadHoverCard from '../components/ThreadHoverCard.vue'
import ThreadNewFolderDialog from '../components/ThreadNewFolderDialog.vue'
import ThreadRailItem from '../components/ThreadRailItem.vue'
import ThreadRowMenu from '../components/ThreadRowMenu.vue'
import ThreadsZeroAgentsState from '../components/ThreadsZeroAgentsState.vue'
import ThreadSidebarMenu from '../components/ThreadSidebarMenu.vue'
import { ApiError, type ApiClient, type SessionSearchMatch } from '../api'
import { deleteProject } from '../projectsApi'
import { cancelPendingPrefetchesForCluster, invalidateCachedThread, prefetchThreadSnapshot, syncThreadCacheUser, THREAD_SNAPSHOT_LIMIT } from '../chat/threadCache'
import { bootstrapWorkspaceAssistant } from '../workspaceBootstrap'
import {
  activateAgentWorkbenchTab,
  bindSideQuestionTabSession,
  buildPromoteSideQuestionSettings,
  closeAgentWorkbenchTab,
  createDefaultAgentWorkbenchState,
  dismissAgentWorkbenchLauncher,
  enrichWorkbenchForEdgeWorkspace,
  enrichWorkbenchForProject,
  formatSideQuestionHeading,
  isAttachmentTab,
  isProjectWorkbenchTab,
  isSideQuestionTab,
  isSubagentTab,
  isUIMockTab,
  openAgentWorkbenchLauncher,
  openAgentWorkbenchTab,
  openAttachmentTab,
  openSideQuestionTab,
  openSubagentTab,
  openUIMockTab,
  reorderAgentWorkbenchTab,
  selectAgentWorkbenchLauncherExistingTab,
  selectAgentWorkbenchLauncherTab,
  stripAttachmentTabs,
  stripDelegatedWorkbenchTab,
  stripEdgeWorkspaceTabs,
  stripProjectWorkbenchTabs,
  stripSideQuestionTabs,
  stripSubagentTabs,
  stripUIMockTabs,
  updateSideQuestionTabTitle,
  type AgentBuiltInTab,
  type AgentWorkbenchBuiltInTab,
  type AgentWorkbenchState,
  type AgentWorkbenchTabDescriptor,
  type AgentWorkbenchTabDropPlacement,
  type AgentWorkbenchTabID,
} from '../agent-workbench'
import {
  clearSessionProjectCache,
  hasNewProjectDraftHandoff,
  isSessionProjectUnlinked,
  normalizeProjectList,
  resolveSessionProject,
  setSessionProjectCache,
  settleSessionUnlinkCache,
  syncSessionProjectFromServer,
  takeNewProjectDraftHandoff,
  takePendingProjectHandoff,
  takePendingProjectTabHandoff,
  touchedProjectsFromSession,
  latestThreadForProject,
} from '../projectAffinity'
import { detectModelProvider, type ProviderBrand } from '../providerBrand'
import { isHiddenChildSession, isHiddenSession, isSideQuestionSession, listSessionsWithTargetCount } from '../sessionPagination'
import { groupSubagentChildren, isTerminalGroupStatus, mergeDelegatedPullRequests, workerStateLabel, workerStateTone } from '../chat/delegatedWorkbench'
import { pathFor, type Route } from '../routes'
import type { AppStore, SliceKey } from '../store'
import {
  addCustomFolder,
  folderFromSession,
  folderRevision,
  groupAggregateThreads,
  groupAggregateThreadsByMode,
  mergeGroupKeysForManualOrder,
  mergeOrderedKeys,
  pruneProjectGroupOrder,
  pruneThreadManualOrder,
  readCustomFolders,
  readPinnedProjects,
  readProjectGroupOrder,
  readThreadManualOrder,
  removePinnedProject,
  removeThreadKeyFromManualOrder,
  reorderThreadKeys,
  resolveSessionFolder,
  setSessionFolderCache,
  sortAggregateThreads,
  togglePinnedProject,
  writePinnedProjects,
  writeProjectGroupOrder,
  writeThreadManualOrder,
  type AggregateThread,
  type ThreadDropPlacement,
  type ThreadFolderGroup,
  type ThreadManualOrderMap,
} from '../threadFolders'
import {
  DEFAULT_THREAD_SIDEBAR_PREFS,
  readThreadSidebarPrefs,
  writeThreadSidebarPrefs,
  type ThreadSidebarPrefs,
} from '../threadSidebarPrefs'
import {
  isNotificationAudioSupported,
  playThreadNotificationSound,
  primeNotificationAudio,
  readNotificationSoundEnabled,
  shouldPlayThreadNotificationSound,
  threadNotificationDedupeKey,
  writeNotificationSoundEnabled,
  type ThreadNotificationEvent,
} from '../threadNotifications'
import {
  buildMoveSessionSettings,
  buildThreadHref,
  copyTextToClipboard,
  formatHoverUpdatedTime,
  formatTranscriptMarkdown,
  isSessionCreator,
  loadFullTranscriptSnapshot,
  threadKey,
  type MoveThreadTarget,
} from '../threadActions'
import {
  createAgentsEdgeWorkspaceClient,
  declaredLocalProjectKeysForEdges,
  edgeFolderCatalogForEdge,
  edgeHarnessModelsForAgent,
  edgeNameForAgent,
  formatEdgeMutationError,
  localProjectCatalogForEdges,
  localProjectGroupKey,
  localProjectIdentityForSession,
  removeLocalProjectFromSpec,
  type EdgeFolderCatalog,
  type EdgeWorkspaceClient,
  type LocalProjectEntry,
  type WorkspaceLocalProject,
} from '../agent-config'
import { isWaitingOnQuestion, sessionLabel, type Agent, type CodeFileOpenRequest, type EdgeServer, type EdgeWorkspaceSetting, type RequestKind, type RunVerbTarget, type Session, type SubagentCall, type SubagentChildEntry, type SubagentPendingRequest, type ToolUI, type TrackedPullRequest, type TurnStatus } from '../types'
import type { FileLinkTarget } from '@portal/agentkit/fileLinks'
import { applySnapshot, emptyChatState, openPullRequestExternal, pendingRequests } from '../chat/reducer'
import { compareTimestampsDesc, mergeSessionMonotonic } from '@portal/agentkit/thread/sessionFreshness'
import { authorLabel, draftKey, enrichUserWithDirectory, readChatDraft, writeChatDraft } from '../chat/view'
import { agentReadiness, pickHealthyFallbackAgent, preferredAgentName } from '../readiness'
import { useAgentReadiness } from '../vue/agentReadiness'
import { useAgentDOMID, useAgentsRuntime, useStoreRevision } from '../vue/runtime'
import { dockButtons, openDockForPage } from '../dockButtons'
import AgentChat from './AgentChat.vue'
import GenerativeUIView from '../components/GenerativeUIView.vue'
import DelegatedWorkbenchPane from '../components/DelegatedWorkbenchPane.vue'
import SubagentWorkbenchView from '../components/SubagentWorkbenchView.vue'
import AgentWorkbench from './AgentWorkbench.vue'
import AgentWorkbenchHeader from './AgentWorkbenchHeader.vue'
import AgentWorkbenchLauncher from './AgentWorkbenchLauncher.vue'
import EdgeWorkspaceCodePane from './EdgeWorkspaceCodePane.vue'
import ProjectCodePane from './projects/ProjectCodePane.vue'
import ProjectHistoryPane from './projects/ProjectHistoryPane.vue'
import ProjectIntegrationsPane from './projects/ProjectIntegrationsPane.vue'
import ProjectPreviewPane from './projects/ProjectPreviewPane.vue'
import ProjectPublishingPane from './projects/ProjectPublishingPane.vue'
import ProjectSettingsPane from './projects/ProjectSettingsPane.vue'
import ProjectShareDialog from './projects/ProjectShareDialog.vue'

type WorkbenchTab = AgentWorkbenchTabID
type NavMode = 'push' | 'replace'

const props = defineProps<{
  store: AppStore
  api: ApiClient
  agent?: string
  threadId?: string
}>()
const emit = defineEmits<{ navigate: [route: Route, mode?: NavMode] }>()

const domID = useAgentDOMID()
ensureAgentUIStyles()
const revision = useStoreRevision(() => props.store)
let unmounted = false
onBeforeUnmount(() => { unmounted = true })

const agentsList = computed(() => { revision.value; return props.store.agents.data })
const projectsList = computed(() => { revision.value; return props.store.projects.data })
const edgesList = computed(() => { revision.value; return props.store.edges?.data ?? [] })
const workspaceLocalProjects = computed(() => localProjectCatalogForEdges(edgesList.value))
const declaredLocalProjectKeys = computed(() => declaredLocalProjectKeysForEdges(edgesList.value))
const userKey = computed(() => props.api.ctx.user?.id || props.api.ctx.user?.email || '')
watch(userKey, next => {
  syncThreadCacheUser(next)
}, { immediate: true })

const defaultAgentName = computed(() => preferredAgentName(agentsList.value))

// ---- aggregate cross-agent sessions -----------------------------------------

const activeEntries = ref<AggregateThread[]>([])
const settledEntries = ref<AggregateThread[]>([])
const sideQuestionEntries = ref<AggregateThread[]>([])
const archivedSideQuestionEntries = ref<AggregateThread[]>([])
const loadingThreads = ref(false)
const loadError = ref('')
let loadSerial = 0
const pendingTitles = ref<Record<string, string>>({})

function clearPendingTitle(id: string): void {
  if (!(id in pendingTitles.value)) return
  const next = { ...pendingTitles.value }
  delete next[id]
  pendingTitles.value = next
}

function entryTitle(entry: AggregateThread): string {
  return entry.session.title?.trim() || pendingTitles.value[entry.session.id] || sessionLabel(entry.session)
}

const liveActiveTurn = ref<{ agent: string; id: string; activeTurnID?: string; activeTurnStatus?: TurnStatus; activeRequestKind?: RequestKind } | null>(null)

watch(() => props.api.cluster, () => {
  liveActiveTurn.value = null
})

let activeSilentSerial = 0
let turnStatusSeq = 0

const notificationSoundEnabled = ref(readNotificationSoundEnabled())
const notificationSoundSupported = isNotificationAudioSupported()
const notifiedEventKeys = new Set<string>()
const trackedInFlightTurns = new Map<string, { turnId: string; status: TurnStatus }>()
const liveTurnByKey = new Map<string, { turnId?: string; status?: TurnStatus; requestKind?: RequestKind; clearedTurnId?: string; seq: number }>()
let backgroundPollTimer: ReturnType<typeof setTimeout> | undefined

function stopBackgroundTurnPoll(): void {
  if (backgroundPollTimer !== undefined) {
    clearTimeout(backgroundPollTimer)
    backgroundPollTimer = undefined
  }
}

function overlayLiveTurnStatus(entry: AggregateThread, fetchStartSeq: number): AggregateThread {
  const live = liveTurnByKey.get(threadKey(entry.agentName, entry.session.id))
  if (!live || live.seq <= fetchStartSeq) return entry
  if (!isTurnStatusActive(live.status) && isTurnStatusActive(entry.session.activeTurnStatus)) {
    if (!live.clearedTurnId || live.clearedTurnId !== entry.session.activeTurnID) return entry
  }
  return {
    ...entry,
    session: {
      ...entry.session,
      activeTurnID: live.turnId,
      activeTurnStatus: live.status,
      activeRequestKind: live.status === 'waiting' ? live.requestKind : undefined,
    },
  }
}

function sideQuestionParentID(session: Session): string {
  return typeof session.settings?.parentSessionId === 'string' ? session.settings.parentSessionId.trim() : ''
}

function sortByUpdatedDesc(items: AggregateThread[]): AggregateThread[] {
  return [...items].sort((a, b) => compareTimestampsDesc(a.session.updatedAt, b.session.updatedAt))
}

async function loadAllThreads(opts?: { silent?: boolean }): Promise<void> {
  const silent = Boolean(opts?.silent)
  if (silent && (loadingThreads.value || activeSilentSerial !== 0)) return
  const agents = agentsList.value
  const expectedStore = props.store
  const api = props.api
  const cluster = api.cluster
  if (!agents.length) {
    loadSerial += 1
    activeSilentSerial = 0
    loadingThreads.value = false
    loadError.value = ''
    activeEntries.value = []
    settledEntries.value = []
    sideQuestionEntries.value = []
    archivedSideQuestionEntries.value = []
    trackedInFlightTurns.clear()
    liveTurnByKey.clear()
    stopBackgroundTurnPoll()
    return
  }
  const fetchStartSeq = turnStatusSeq
  const serial = ++loadSerial
  if (silent) {
    activeSilentSerial = serial
  } else {
    activeSilentSerial = 0
    loadingThreads.value = true
    loadError.value = ''
  }
  try {
    const keepGoing = () => !unmounted && serial === loadSerial && props.store === expectedStore && props.api.cluster === cluster
    const jobs = agents.map(async agent => {
      const name = agent.metadata.name
      const displayName = agent.spec.displayName?.trim() || name
      const activePromise = listSessionsWithTargetCount(api, name, { targetPrimaryCount: 100, pageSize: 100, shouldContinue: keepGoing })
      if (silent) {
        const [activeRes] = await Promise.allSettled([activePromise])
        return { name, displayName, activeRes, archivedRes: null }
      }
      const [activeRes, archivedRes] = await Promise.allSettled([
        activePromise,
        listSessionsWithTargetCount(api, name, { archived: true, targetPrimaryCount: 50, pageSize: 50, shouldContinue: keepGoing }),
      ])
      return { name, displayName, activeRes, archivedRes }
    })
    const results = await Promise.all(jobs)
    if (unmounted || serial !== loadSerial || props.store !== expectedStore || props.api.cluster !== cluster) return

    let activeSucceeded = 0
    let firstError: unknown = null
    let completeSnapshot = results.length === agents.length && results.length > 0
    const activeItems: AggregateThread[] = []
    const settledItems: AggregateThread[] = []
    const sideItems: AggregateThread[] = []
    const archivedSideItems: AggregateThread[] = []
    for (const { name, displayName, activeRes, archivedRes } of results) {
      if (activeRes.status === 'fulfilled') {
        activeSucceeded += 1
        if (activeRes.value.hasMore) completeSnapshot = false
        for (const session of activeRes.value.items) {
          if (isHiddenSession(session)) continue
          syncSessionProjectFromServer(cluster, name, session)
          const fld = folderFromSession(session)
          if (fld) setSessionFolderCache(cluster, name, session.id, fld)
          const entry = overlayLiveTurnStatus({ agentName: name, agentDisplayName: displayName, session }, fetchStartSeq)
          if (isSideQuestionSession(session)) sideItems.push(entry)
          else if (!isHiddenChildSession(session)) activeItems.push(entry)
        }
      } else {
        completeSnapshot = false
        if (firstError === null) firstError = activeRes.reason
      }
      if (archivedRes && archivedRes.status === 'fulfilled') {
        if (archivedRes.value.hasMore) completeSnapshot = false
        for (const session of archivedRes.value.items) {
          if (isHiddenSession(session)) continue
          syncSessionProjectFromServer(cluster, name, session)
          const fld = folderFromSession(session)
          if (fld) setSessionFolderCache(cluster, name, session.id, fld)
          const entry: AggregateThread = { agentName: name, agentDisplayName: displayName, session }
          if (isSideQuestionSession(session)) archivedSideItems.push(entry)
          else if (!isHiddenChildSession(session)) settledItems.push(entry)
        }
      } else {
        completeSnapshot = false
      }
    }
    if (activeSucceeded === 0 && firstError !== null) {
      if (!silent) {
        loadError.value = firstError instanceof Error ? firstError.message : 'Could not load threads.'
      }
      return
    }
    for (const item of [...activeItems, ...settledItems, ...sideItems, ...archivedSideItems]) {
      if (item.session.title?.trim()) clearPendingTitle(item.session.id)
    }
    activeEntries.value = sortByUpdatedDesc(activeItems)
    sideQuestionEntries.value = sortByUpdatedDesc(sideItems)
    if (!silent) {
      settledEntries.value = sortByUpdatedDesc(settledItems)
      archivedSideQuestionEntries.value = sortByUpdatedDesc(archivedSideItems)
      if (completeSnapshot && Object.keys(manualThreadOrder.value).length > 0) {
        const validKeysByGroup = new Map<string, Set<string>>()
        const addValid = (groupKey: string, key: string) => {
          const set = validKeysByGroup.get(groupKey)
          if (set) set.add(key)
          else validKeysByGroup.set(groupKey, new Set([key]))
        }
        for (const entry of [...activeItems, ...settledItems]) {
          const key = threadKey(entry.agentName, entry.session.id)
          addValid('__flat__', key)
          addValid(`a:${entry.agentName}`, key)
          addValid(entryProjectOrFolderGroupKey(entry), key)
        }
        const pruned = pruneThreadManualOrder(manualThreadOrder.value, validKeysByGroup)
        if (pruned.changed) {
          manualThreadOrder.value = pruned.order
          writeThreadManualOrder(cluster, userKey.value, pruned.order)
        }
      }
      if (
        completeSnapshot
        && props.store.projects.hasSnapshot
        && Boolean(props.store.edges?.hasSnapshot)
        && projectGroupOrder.value.length > 0
      ) {
        const validProjectKeys = new Set([
          ...allKnownProjectGroups([...activeItems, ...settledItems]).map(g => g.key),
          ...declaredLocalProjectKeys.value,
        ])
        const prunedProjects = pruneProjectGroupOrder(projectGroupOrder.value, validProjectKeys)
        if (prunedProjects.changed) {
          projectGroupOrder.value = prunedProjects.order
          writeProjectGroupOrder(cluster, userKey.value, prunedProjects.order)
        }
      }
    }
    reconcileBackgroundTurnTransitions([...activeItems, ...sideItems])
  } catch (err) {
    if (unmounted || serial !== loadSerial || props.store !== expectedStore || props.api.cluster !== cluster) return
    if (!silent) {
      loadError.value = err instanceof Error ? err.message : 'Could not load threads.'
    }
  } finally {
    if (silent) {
      if (activeSilentSerial === serial) activeSilentSerial = 0
    } else if (serial === loadSerial) {
      loadingThreads.value = false
    }
  }
}

watch(
  [() => props.api.cluster, () => agentsList.value.map(a => a.metadata.name).join(',')],
  () => { void loadAllThreads() },
  { immediate: true },
)

// ---- rail filters, folders & responsive collapse ----------------------------

const searchQuery = ref('')
const searchOpen = ref(false)
const searchInputRef = ref<HTMLInputElement | null>(null)
watch(searchInputRef, el => {
  if (el) el.focus()
})
function openSearch(): void {
  filterMenuOpen.value = false
  closeProjectMenu()
  searchOpen.value = true
}
function closeSearch(): void {
  searchQuery.value = ''
  searchOpen.value = false
}

const remoteSearchEntries = ref<AggregateThread[]>([])
const remoteSearchMatches = ref<Record<string, SessionSearchMatch>>({})
const remoteSearching = ref(false)
const remoteSearchQuery = ref('')
let remoteSearchSerial = 0
let remoteSearchTimer: ReturnType<typeof setTimeout> | null = null
let remoteSearchAbort: AbortController | null = null

function resetRemoteSearch(): void {
  remoteSearchSerial += 1
  if (remoteSearchTimer) {
    clearTimeout(remoteSearchTimer)
    remoteSearchTimer = null
  }
  remoteSearchAbort?.abort()
  remoteSearchAbort = null
  remoteSearchEntries.value = []
  remoteSearchMatches.value = {}
  remoteSearchQuery.value = ''
  remoteSearching.value = false
}

function entrySearchSnippet(entry: AggregateThread): string {
  const q = searchQuery.value.trim()
  if (!q || remoteSearchQuery.value !== q) return ''
  return remoteSearchMatches.value[threadKey(entry.agentName, entry.session.id)]?.snippet ?? ''
}

onScopeDispose(() => {
  resetRemoteSearch()
})

const agentFilter = ref('')
const filterMenuOpen = ref(false)
const filterBtnRef = ref<HTMLButtonElement | null>(null)
const activeAgentFilterLabel = computed(() => {
  if (!agentFilter.value) return ''
  const found = agentsList.value.find(a => a.metadata.name === agentFilter.value)
  return found?.spec.displayName?.trim() || agentFilter.value
})

function chooseAgentFilter(agentName: string): void {
  agentFilter.value = agentName
  filterMenuOpen.value = false
  if (agentName) {
    composeAgent.value = agentName
    userPickedComposeAgent.value = true
    try { localStorage.setItem(lastUsedAgentKey.value, agentName) } catch { /* ignore */ }
  } else if (props.agent && !props.threadId) {
    emit('navigate', { kind: 'threads' }, 'replace')
  }
}

function clearAgentFilter(): void {
  chooseAgentFilter('')
}

const { showThinking, toggleShowThinking } = useShowThinking()
const sidebarPrefs = ref<ThreadSidebarPrefs>({ ...DEFAULT_THREAD_SIDEBAR_PREFS })
const manualThreadOrder = ref<ThreadManualOrderMap>({})
const projectGroupOrder = ref<string[]>([])
const archivedOnly = ref(false)
const showRemovedProjects = ref(false)
const unreadOnly = ref(false)
const visibilityFilter = ref<'' | 'private' | 'shared'>('')

watch(
  [searchQuery, archivedOnly, agentFilter, () => props.api.cluster, () => agentsList.value.map(a => a.metadata.name).join(',')],
  () => {
    const q = searchQuery.value.trim()
    resetRemoteSearch()
    if (!q) return
    const cluster = props.api.cluster
    const api = props.api
    const archived = archivedOnly.value
    const selectedAgent = agentFilter.value
    const targets = selectedAgent
      ? agentsList.value.filter(a => a.metadata.name === selectedAgent)
      : agentsList.value
    if (!targets.length) return
    const serial = remoteSearchSerial
    remoteSearching.value = true
    remoteSearchTimer = setTimeout(async () => {
      remoteSearchTimer = null
      const ac = new AbortController()
      remoteSearchAbort = ac
      const fetchStartSeq = turnStatusSeq
      try {
        const results = await Promise.allSettled(
          targets.map(async agent => {
            const name = agent.metadata.name
            const displayName = agent.spec.displayName?.trim() || name
            const page = await api.sessions(
              name,
              { ...(archived ? { archived: true } : {}), query: q, limit: 50 },
              ac.signal,
            )
            return { name, displayName, page }
          }),
        )
        if (unmounted || serial !== remoteSearchSerial || ac.signal.aborted || props.api.cluster !== cluster) return
        const entries: AggregateThread[] = []
        const matches: Record<string, SessionSearchMatch> = {}
        const seen = new Set<string>()
        for (const res of results) {
          if (res.status !== 'fulfilled') continue
          const { name, displayName, page } = res.value
          for (const session of page?.items ?? []) {
            if (!session?.id || isHiddenChildSession(session) || isHiddenSession(session)) continue
            const key = threadKey(name, session.id)
            if (seen.has(key)) continue
            seen.add(key)
            syncSessionProjectFromServer(cluster, name, session)
            const fld = folderFromSession(session)
            if (fld) setSessionFolderCache(cluster, name, session.id, fld)
            entries.push(overlayLiveTurnStatus({ agentName: name, agentDisplayName: displayName, session }, fetchStartSeq))
            const m = page?.matches?.[session.id]
            if (m) matches[key] = m
          }
        }
        remoteSearchEntries.value = entries
        remoteSearchMatches.value = matches
        remoteSearchQuery.value = q
      } finally {
        if (serial === remoteSearchSerial && !unmounted) {
          remoteSearching.value = false
          if (remoteSearchAbort === ac) remoteSearchAbort = null
        }
      }
    }, 220)
  },
)

watch([() => props.api.cluster, userKey], ([c, u]) => {
  sidebarPrefs.value = readThreadSidebarPrefs(c, u)
  manualThreadOrder.value = readThreadManualOrder(c, u)
  projectGroupOrder.value = readProjectGroupOrder(c, u)
}, { immediate: true })

function updateSidebarPrefs(patch: Partial<ThreadSidebarPrefs>): void {
  const next = { ...sidebarPrefs.value, ...patch }
  sidebarPrefs.value = next
  writeThreadSidebarPrefs(props.api.cluster, userKey.value, next)
}

function selectSidebarAgentFilter(agentName: string): void {
  agentFilter.value = agentName
  if (agentName) {
    composeAgent.value = agentName
    userPickedComposeAgent.value = true
    try { localStorage.setItem(lastUsedAgentKey.value, agentName) } catch { /* ignore */ }
  } else if (props.agent && !props.threadId) {
    emit('navigate', { kind: 'threads' }, 'replace')
  }
}

function resetSidebarFilters(): void {
  clearAgentFilter()
  archivedOnly.value = false
  showRemovedProjects.value = false
  unreadOnly.value = false
  visibilityFilter.value = ''
}

const hasActiveSidebarFilters = computed(() =>
  Boolean(agentFilter.value) || archivedOnly.value || showRemovedProjects.value || unreadOnly.value || Boolean(visibilityFilter.value),
)

const customFolders = ref<string[]>([])
watch([() => props.api.cluster, userKey], ([c, u]) => {
  customFolders.value = readCustomFolders(c, u)
}, { immediate: true })

const allFolderNames = computed(() => {
  folderRevision.value
  const set = new Set<string>(customFolders.value)
  for (const entry of [...activeEntries.value, ...settledEntries.value]) {
    const f = resolveSessionFolder(props.api.cluster, entry.agentName, entry.session)
    if (f) set.add(f)
  }
  return Array.from(set).sort((a, b) => a.localeCompare(b))
})

const newFolderOpen = ref(false)
const newFolderName = ref('')
const collapsedGroups = ref<Record<string, boolean>>({})

function submitNewFolder(name?: string): void {
  const clean = (name ?? newFolderName.value).trim()
  if (!clean) return
  customFolders.value = addCustomFolder(props.api.cluster, userKey.value, clean)
  newFolderName.value = ''
  newFolderOpen.value = false
  if (activeSessionID.value && selectedEntry.value && !activeProjectName.value) {
    void assignSessionFolder(selectedEntry.value.agentName, selectedEntry.value.session, clean)
  } else if (!activeSessionID.value && !pendingProject.value) {
    pendingFolder.value = clean
  }
}

function toggleGroup(key: string): void {
  clearHoverCard()
  closeProjectMenu()
  collapsedGroups.value = { ...collapsedGroups.value, [key]: !collapsedGroups.value[key] }
}

function openNewFolderDialog(): void {
  filterMenuOpen.value = false
  clearHoverCard()
  closeProjectMenu()
  newFolderOpen.value = true
}

const DEFAULT_VISIBLE_THREADS_PER_GROUP = 6
const DEFAULT_VISIBLE_THREADS_FLAT = 12
const expandedGroupLists = ref<Record<string, boolean>>({})

function groupPageLimit(group: ThreadFolderGroup): number {
  return group.kind === 'flat' ? DEFAULT_VISIBLE_THREADS_FLAT : DEFAULT_VISIBLE_THREADS_PER_GROUP
}

function visibleGroupItems(group: ThreadFolderGroup): AggregateThread[] {
  const limit = groupPageLimit(group)
  if (
    searchQuery.value.trim()
    || expandedGroupLists.value[group.key]
    || group.items.length <= limit
  ) {
    return group.items
  }
  const activeSid = activeSessionID.value
  const activeAg = activeAgent.value
  if (activeSid && activeAg) {
    const activeIdx = group.items.findIndex(e => e.session.id === activeSid && e.agentName === activeAg)
    if (activeIdx >= limit) {
      return group.items.slice(0, activeIdx + 1)
    }
  }
  return group.items.slice(0, limit)
}

function hiddenGroupCount(group: ThreadFolderGroup): number {
  return Math.max(0, group.items.length - visibleGroupItems(group).length)
}

function setGroupExpanded(groupKey: string, expanded: boolean): void {
  expandedGroupLists.value = { ...expandedGroupLists.value, [groupKey]: expanded }
}

function matchesFilter(entry: AggregateThread): boolean {
  if (agentFilter.value && entry.agentName !== agentFilter.value) return false
  if (visibilityFilter.value === 'private' && entry.session.visibility === 'shared') return false
  if (visibilityFilter.value === 'shared' && entry.session.visibility !== 'shared') return false
  const q = searchQuery.value.trim().toLowerCase()
  if (!q) return true
  const title = entryTitle(entry).toLowerCase()
  const proj = (resolveSessionProject(props.api.cluster, entry.agentName, entry.session) || '').toLowerCase()
  const fld = (resolveSessionFolder(props.api.cluster, entry.agentName, entry.session) || '').toLowerCase()
  return title.includes(q)
    || entry.agentName.toLowerCase().includes(q)
    || entry.agentDisplayName.toLowerCase().includes(q)
    || proj.includes(q)
    || fld.includes(q)
}

const sourceEntries = computed(() => (archivedOnly.value ? settledEntries.value : activeEntries.value))
const liveProjectNameSet = computed<Set<string> | null>(() => {
  revision.value
  if (!props.store.projects.hasSnapshot) return null
  return new Set(projectsList.value.map(p => p.name.trim()).filter(Boolean))
})
const liveLocalProjectKeySet = computed<Set<string> | null>(() => {
  revision.value
  if (!props.store.edges?.hasSnapshot) return null
  return declaredLocalProjectKeys.value
})
function isEntryOnlyInRemovedProject(entry: AggregateThread): boolean {
  const project = resolveSessionProject(props.api.cluster, entry.agentName, entry.session)
  if (project) {
    return liveProjectNameSet.value !== null && !liveProjectNameSet.value.has(project)
  }
  const lp = localProjectIdentityForSession(entry, agentsList.value, workspaceLocalProjects.value)
  if (lp) {
    return liveLocalProjectKeySet.value !== null && !liveLocalProjectKeySet.value.has(lp.key)
  }
  return false
}
function isActiveSelectedEntry(entry: AggregateThread): boolean {
  return Boolean(activeSessionID.value && activeSessionID.value === entry.session.id && activeAgent.value === entry.agentName)
}
const removedProjectGroupCount = computed(() => {
  folderRevision.value
  const liveCloud = liveProjectNameSet.value
  const liveLocal = liveLocalProjectKeySet.value
  if (liveCloud === null && liveLocal === null) return 0
  const removedCloud = new Set<string>()
  const removedLocal = new Set<string>()
  for (const entry of sourceEntries.value) {
    const project = resolveSessionProject(props.api.cluster, entry.agentName, entry.session)
    if (project) {
      if (liveCloud !== null && !liveCloud.has(project)) {
        removedCloud.add(project)
      }
      continue
    }
    if (liveLocal !== null) {
      const lp = localProjectIdentityForSession(entry, agentsList.value, workspaceLocalProjects.value)
      if (lp && !liveLocal.has(lp.key)) removedLocal.add(lp.key)
    }
  }
  return removedCloud.size + removedLocal.size
})
const visibleCountByAgent = computed(() => {
  const counts = new Map<string, number>()
  for (const entry of sourceEntries.value) {
    counts.set(entry.agentName, (counts.get(entry.agentName) ?? 0) + 1)
  }
  return counts
})
const sidebarAgentOptions = computed(() =>
  agentsList.value.map(ag => ({
    name: ag.metadata.name,
    displayName: ag.spec.displayName?.trim() || ag.metadata.name,
    count: visibleCountByAgent.value.get(ag.metadata.name) ?? 0,
    toneClass: agentToneClass(ag.metadata.name),
  })),
)
const filteredActive = computed(() => {
  const q = searchQuery.value.trim()
  const allowRemoved = showRemovedProjects.value || Boolean(q)
  const hasRemoved = !allowRemoved && sourceEntries.value.some(isEntryOnlyInRemovedProject)
  const localMatches = sourceEntries.value.filter(entry =>
    matchesFilter(entry)
    && (!unreadOnly.value || unreadKeySet.value.has(threadKey(entry.agentName, entry.session.id)))
    && (!hasRemoved || !isEntryOnlyInRemovedProject(entry) || isActiveSelectedEntry(entry)),
  )
  if (!q || remoteSearchQuery.value !== q || !remoteSearchEntries.value.length) {
    return sortAggregateThreads(localMatches, sidebarPrefs.value.sortBy)
  }
  const seen = new Set(localMatches.map(entry => threadKey(entry.agentName, entry.session.id)))
  const merged = [...localMatches]
  for (const entry of remoteSearchEntries.value) {
    const key = threadKey(entry.agentName, entry.session.id)
    if (seen.has(key)) continue
    if (agentFilter.value && entry.agentName !== agentFilter.value) continue
    if (visibilityFilter.value === 'private' && entry.session.visibility === 'shared') continue
    if (visibilityFilter.value === 'shared' && entry.session.visibility !== 'shared') continue
    if (unreadOnly.value && !unreadKeySet.value.has(key)) continue
    if (!allowRemoved && isEntryOnlyInRemovedProject(entry) && !isActiveSelectedEntry(entry)) continue
    seen.add(key)
    merged.push(entry)
  }
  return sortAggregateThreads(merged, sidebarPrefs.value.sortBy)
})

// ---- pins, unread, hover preview card, and row action menu ------------------

const threadsRailScope = computed(() => ['agents-threads', props.api.cluster, userKey.value].join(':'))
const pinnedKeys = ref<string[]>([])
watch(threadsRailScope, scope => {
  pinnedKeys.value = readAssistantThreadPins(scope, [])
}, { immediate: true })
const pinnedKeySet = computed(() => new Set(pinnedKeys.value))

const pinnedProjectKeys = ref<string[]>([])
watch([() => props.api.cluster, userKey], ([cluster, user]) => {
  pinnedProjectKeys.value = readPinnedProjects(cluster, user)
}, { immediate: true })
const pinnedProjectKeySet = computed(() => new Set(pinnedProjectKeys.value))

const unreadKeys = ref<string[]>([])
const unreadKeySet = computed(() => new Set(unreadKeys.value))

const pinnedActive = computed(() => {
  if (archivedOnly.value) return []
  const rank = new Map(pinnedKeys.value.map((key, idx) => [key, idx]))
  return filteredActive.value
    .filter(entry => pinnedKeySet.value.has(threadKey(entry.agentName, entry.session.id)))
    .sort((a, b) => (rank.get(threadKey(a.agentName, a.session.id)) ?? 0) - (rank.get(threadKey(b.agentName, b.session.id)) ?? 0))
})
const unpinnedActive = computed(() =>
  archivedOnly.value
    ? filteredActive.value
    : filteredActive.value.filter(entry => !pinnedKeySet.value.has(threadKey(entry.agentName, entry.session.id))),
)
const localProjectGroupSeeds = computed(() =>
  workspaceLocalProjects.value.map(lp => ({
    key: lp.key,
    id: lp.id,
    displayName: lp.displayName,
    edgeName: lp.edgeName,
    edgeKind: lp.edgeKind,
    isSet: lp.kind === 'set',
  })),
)
const projectGroupingOptions = computed(() => ({
  workspaceProjects: projectsList.value.map(p => p.name),
  workspaceProjectsKnown: Boolean(props.store.projects.hasSnapshot),
  localProjects: localProjectGroupSeeds.value,
  localProjectsKnown: Boolean(props.store.edges?.hasSnapshot),
  declaredLocalProjectKeys: declaredLocalProjectKeys.value,
  resolveLocalProject: (entry: AggregateThread) =>
    localProjectIdentityForSession(entry, agentsList.value, workspaceLocalProjects.value),
  pinnedProjectKeys: pinnedProjectKeys.value,
  projectOrder: projectGroupOrder.value,
}))
function allKnownProjectGroups(
  entries: readonly AggregateThread[] = [...activeEntries.value, ...settledEntries.value],
): ThreadFolderGroup[] {
  return groupAggregateThreads(entries, props.api.cluster, [], {
    ...projectGroupingOptions.value,
    includeEmptyFolders: true,
  }).filter(isProjectGroup)
}
const rawGroupedActive = computed(() => {
  folderRevision.value
  return groupAggregateThreadsByMode(unpinnedActive.value, props.api.cluster, allFolderNames.value, sidebarPrefs.value.groupBy, {
    ...projectGroupingOptions.value,
    includeEmptyFolders: !archivedOnly.value && !unreadOnly.value && !searchQuery.value.trim() && !agentFilter.value,
    sortBy: sidebarPrefs.value.sortBy,
    manualOrder: manualThreadOrder.value,
  })
})
const groupedActive = computed(() => {
  const groups = rawGroupedActive.value
  const allowRemoved = showRemovedProjects.value || Boolean(searchQuery.value.trim())
  if (allowRemoved || !groups.some(group => group.removed)) return groups
  return groups.filter(group => !group.removed || group.items.some(entry => isEntryActiveInGroup(entry, group)))
})

function projectDisplayTitle(projectName: string): string {
  const clean = projectName.trim()
  if (!clean) return ''
  const obj = projectsList.value.find(p => p.name === clean)
  return obj?.displayName?.trim() || clean
}

function isEntryActiveInGroup(entry: AggregateThread, _group: ThreadFolderGroup): boolean {
  return activeSessionID.value === entry.session.id && activeAgent.value === entry.agentName
}

function isEntryActiveInRailGroup(entry: AggregateThread, _group: ThreadFolderGroup): boolean {
  return railActiveSessionID.value === entry.session.id && railActiveAgent.value === entry.agentName
}

function entrySubtitleLabel(entry: AggregateThread): string {
  const proj = resolveSessionProject(props.api.cluster, entry.agentName, entry.session)
  if (proj) {
    const obj = projectsList.value.find(p => p.name === proj)
    return obj?.displayName?.trim() || proj
  }
  const lp = localProjectIdentityForSession(entry, agentsList.value, workspaceLocalProjects.value)
  if (lp) {
    return lp.edgeName ? `${lp.displayName} · ${lp.edgeName}` : lp.displayName
  }
  const fld = resolveSessionFolder(props.api.cluster, entry.agentName, entry.session)
  return fld || 'No project'
}

function markAllThreadsRead(): void {
  const scope = threadsRailScope.value
  let marked = 0
  for (const entry of [...activeEntries.value, ...settledEntries.value]) {
    const key = threadKey(entry.agentName, entry.session.id)
    if (!unreadKeySet.value.has(key)) continue
    markAssistantThreadRead(scope, { id: key, updatedAt: entry.session.updatedAt })
    marked += 1
  }
  unreadKeys.value = []
  if (marked > 0) toast('ok', 'All threads marked as read.')
}

const PROJECT_GROUP_DRAG_MIME = 'application/x-railgrid-project-group'
const draggedProjectGroupKey = ref('')
const dropProjectGroupKey = ref('')
const dropProjectGroupPlacement = ref<ThreadDropPlacement>('before')

function clearProjectGroupDragState(): void {
  draggedProjectGroupKey.value = ''
  dropProjectGroupKey.value = ''
  dropProjectGroupPlacement.value = 'before'
}

const draggedThreadKey = ref('')
const draggedSourceGroupKey = ref('')
const dropGroupKey = ref('')
const dropRowKey = ref('')
const dropRowGroupKey = ref('')
const dropRowPlacement = ref<ThreadDropPlacement>('before')

function clearThreadDragState(): void {
  draggedThreadKey.value = ''
  draggedSourceGroupKey.value = ''
  dropGroupKey.value = ''
  dropRowKey.value = ''
  dropRowGroupKey.value = ''
  dropRowPlacement.value = 'before'
}

watch([() => props.api.cluster, () => sidebarPrefs.value.groupBy], () => {
  clearThreadDragState()
  clearProjectGroupDragState()
})

function isProjectGroup(group: Pick<ThreadFolderGroup, 'kind'>): boolean {
  return group.kind === 'project' || group.kind === 'local-project'
}

function isReorderableProjectGroup(group: Pick<ThreadFolderGroup, 'kind' | 'removed'>): boolean {
  return sidebarPrefs.value.groupBy === 'project'
    && !group.removed
    && isProjectGroup(group)
}

const visiblePinnedProjectGroups = computed(() =>
  groupedActive.value.filter(g => isReorderableProjectGroup(g) && pinnedProjectKeySet.value.has(g.key)),
)
const visibleUnpinnedProjectGroups = computed(() =>
  groupedActive.value.filter(g => isReorderableProjectGroup(g) && !pinnedProjectKeySet.value.has(g.key)),
)

function projectBucketForKey(key: string): ThreadFolderGroup[] {
  return pinnedProjectKeySet.value.has(key) ? visiblePinnedProjectGroups.value : visibleUnpinnedProjectGroups.value
}

function canDragProjectGroup(group: Pick<ThreadFolderGroup, 'key' | 'kind' | 'removed'>): boolean {
  return isReorderableProjectGroup(group) && projectBucketForKey(group.key).length > 1
}

function canDropProjectGroupOn(
  draggedKey: string,
  targetGroup: Pick<ThreadFolderGroup, 'key' | 'kind' | 'removed'>,
): boolean {
  return Boolean(draggedKey)
    && draggedKey !== targetGroup.key
    && isReorderableProjectGroup(targetGroup)
    && pinnedProjectKeySet.value.has(draggedKey) === pinnedProjectKeySet.value.has(targetGroup.key)
}

function isProjectGroupDragEvent(event?: DragEvent): boolean {
  if (draggedProjectGroupKey.value) return true
  const types = event?.dataTransfer?.types
  return Boolean(types && Array.from(types).includes(PROJECT_GROUP_DRAG_MIME))
}

function computeSectionDropPlacement(event: DragEvent): ThreadDropPlacement {
  const target = event.currentTarget as { getBoundingClientRect?: () => DOMRect } | null | undefined
  if (!target || typeof target.getBoundingClientRect !== 'function') return 'before'
  const rect = target.getBoundingClientRect()
  return event.clientY > rect.top + rect.height / 2 ? 'after' : 'before'
}

function resolveProjectGroupDropPlacement(
  draggedKey: string,
  targetKey: string,
  event: DragEvent,
): ThreadDropPlacement {
  const liveGroups = projectBucketForKey(draggedKey)
  const draggedIdx = liveGroups.findIndex(g => g.key === draggedKey)
  const targetIdx = liveGroups.findIndex(g => g.key === targetKey)
  if (draggedIdx >= 0 && targetIdx >= 0) {
    if (targetIdx === draggedIdx + 1) return 'after'
    if (targetIdx === draggedIdx - 1) return 'before'
  }
  return computeSectionDropPlacement(event)
}

function reorderProjectGroup(draggedKey: string, targetKey: string, placement: ThreadDropPlacement): void {
  if (!draggedKey || !targetKey || draggedKey === targetKey) return
  if (pinnedProjectKeySet.value.has(draggedKey)) {
    if (!pinnedProjectKeySet.value.has(targetKey)) return
    const baseKeys = pinnedProjectKeys.value
    if (!baseKeys.includes(draggedKey) || !baseKeys.includes(targetKey)) return
    const nextPins = reorderThreadKeys(baseKeys, draggedKey, targetKey, placement)
    if (nextPins.length === baseKeys.length && nextPins.every((k, i) => k === baseKeys[i])) return
    pinnedProjectKeys.value = nextPins
    writePinnedProjects(props.api.cluster, userKey.value, nextPins)
    return
  }
  if (pinnedProjectKeySet.value.has(targetKey)) return
  const visibleLive = visibleUnpinnedProjectGroups.value.map(g => g.key)
  const allKnownLive = allKnownProjectGroups()
    .filter(g => !g.removed && !pinnedProjectKeySet.value.has(g.key))
    .map(g => g.key)
  const baseKeys = mergeOrderedKeys(projectGroupOrder.value, [...allKnownLive, ...visibleLive])
  if (!baseKeys.includes(draggedKey) || !baseKeys.includes(targetKey)) return
  const nextOrder = reorderThreadKeys(baseKeys, draggedKey, targetKey, placement)
  if (nextOrder.length === baseKeys.length && nextOrder.every((k, i) => k === baseKeys[i])) return
  projectGroupOrder.value = nextOrder
  writeProjectGroupOrder(props.api.cluster, userKey.value, nextOrder)
}

function startProjectGroupDrag(group: ThreadFolderGroup, event: DragEvent): void {
  if (!canDragProjectGroup(group)) {
    event.preventDefault?.()
    return
  }
  event.stopPropagation?.()
  clearThreadDragState()
  draggedProjectGroupKey.value = group.key
  dropProjectGroupKey.value = ''
  dropProjectGroupPlacement.value = 'before'
  clearHoverCard()
  closeRowMenu()
  closeProjectMenu()
  if (event.dataTransfer) {
    event.dataTransfer.effectAllowed = 'move'
    event.dataTransfer.setData(PROJECT_GROUP_DRAG_MIME, group.key)
    event.dataTransfer.setData('text/plain', group.key)
  }
}

function onProjectGroupDragOver(group: ThreadFolderGroup, event: DragEvent): void {
  const draggedKey = draggedProjectGroupKey.value
  if (!draggedKey) return
  if (!canDropProjectGroupOn(draggedKey, group)) {
    dropProjectGroupKey.value = ''
    dropProjectGroupPlacement.value = 'before'
    return
  }
  event.preventDefault?.()
  if (event.dataTransfer) event.dataTransfer.dropEffect = 'move'
  dropProjectGroupKey.value = group.key
  dropProjectGroupPlacement.value = resolveProjectGroupDropPlacement(draggedKey, group.key, event)
}

function dropProjectGroupOnGroup(group: ThreadFolderGroup, placement: ThreadDropPlacement, event?: DragEvent): void {
  if (event) {
    event.preventDefault?.()
    event.stopPropagation?.()
  }
  const draggedKey = draggedProjectGroupKey.value || event?.dataTransfer?.getData?.(PROJECT_GROUP_DRAG_MIME) || ''
  clearProjectGroupDragState()
  if (!canDropProjectGroupOn(draggedKey, group)) return
  reorderProjectGroup(draggedKey, group.key, placement)
}

function onSectionDragOver(group: ThreadFolderGroup, event: DragEvent): void {
  if (isProjectGroupDragEvent(event)) {
    onProjectGroupDragOver(group, event)
    return
  }
  onThreadGroupDragOver(group, event)
}

function onSectionDragLeave(groupKey: string, event: DragEvent): void {
  const current = event.currentTarget
  const related = event.relatedTarget
  if (
    typeof HTMLElement !== 'undefined'
    && typeof Node !== 'undefined'
    && current instanceof HTMLElement
    && related instanceof Node
    && current.contains(related)
  ) {
    return
  }
  if (dropProjectGroupKey.value === groupKey) {
    dropProjectGroupKey.value = ''
    dropProjectGroupPlacement.value = 'before'
  }
  onThreadGroupDragLeave(groupKey, event)
}

function onSectionDrop(group: ThreadFolderGroup, event: DragEvent): void {
  if (isProjectGroupDragEvent(event)) {
    const draggedKey = draggedProjectGroupKey.value || event?.dataTransfer?.getData?.(PROJECT_GROUP_DRAG_MIME) || ''
    dropProjectGroupOnGroup(group, resolveProjectGroupDropPlacement(draggedKey, group.key, event), event)
    return
  }
  void dropThreadOnGroup(group, '', 'before', event)
}

function findEntryByThreadKey(key: string): AggregateThread | undefined {
  return sourceEntries.value.find(e => threadKey(e.agentName, e.session.id) === key)
}

function entryProjectOrFolderGroupKey(entry: AggregateThread): string {
  const proj = resolveSessionProject(props.api.cluster, entry.agentName, entry.session)
  if (proj) return `p:${proj}`
  const lp = localProjectIdentityForSession(entry, agentsList.value, workspaceLocalProjects.value)
  if (lp) return lp.key
  const fld = resolveSessionFolder(props.api.cluster, entry.agentName, entry.session)
  if (fld) return `f:${fld}`
  return '__none__'
}

function canDropInGroup(
  entry: AggregateThread | undefined,
  group: { key?: string; kind: ThreadFolderGroup['kind'] | 'pinned'; agentName?: string; removed?: boolean },
): boolean {
  if (!entry || group.removed) return false
  if (group.kind === 'agent') return entry.agentName === group.agentName
  if (group.kind === 'local-project') return entryProjectOrFolderGroupKey(entry) === group.key
  const entryGroupKey = entryProjectOrFolderGroupKey(entry)
  if (
    entryGroupKey.startsWith('lp:')
    && (group.kind === 'folder' || group.kind === 'none' || group.kind === 'project')
  ) {
    return false
  }
  return true
}

function startThreadDrag(entry: AggregateThread, groupKey: string, event: DragEvent): void {
  clearProjectGroupDragState()
  const key = threadKey(entry.agentName, entry.session.id)
  draggedThreadKey.value = key
  draggedSourceGroupKey.value = groupKey
  dropGroupKey.value = ''
  dropRowKey.value = ''
  dropRowGroupKey.value = ''
  clearHoverCard()
  closeRowMenu()
  closeProjectMenu()
  if (event.dataTransfer) {
    event.dataTransfer.effectAllowed = 'move'
    event.dataTransfer.setData('text/plain', key)
  }
}

function onThreadRowDragOver(
  targetEntry: AggregateThread,
  group: { key: string; kind: ThreadFolderGroup['kind'] | 'pinned'; agentName?: string },
  event: DragEvent,
  placement: ThreadDropPlacement,
): void {
  if (isProjectGroupDragEvent(event)) return
  const draggedEntry = findEntryByThreadKey(draggedThreadKey.value)
  const targetKey = threadKey(targetEntry.agentName, targetEntry.session.id)
  if (!draggedEntry || targetKey === draggedThreadKey.value || !canDropInGroup(draggedEntry, group)) return
  event.preventDefault()
  event.stopPropagation()
  if (event.dataTransfer) event.dataTransfer.dropEffect = 'move'
  dropRowKey.value = targetKey
  dropRowGroupKey.value = group.key
  dropRowPlacement.value = placement
  dropGroupKey.value = group.key !== draggedSourceGroupKey.value ? group.key : ''
}

function onThreadRowDragLeave(targetEntry: AggregateThread, groupKey: string): void {
  const targetKey = threadKey(targetEntry.agentName, targetEntry.session.id)
  if (dropRowGroupKey.value !== groupKey || dropRowKey.value !== targetKey) return
  dropRowKey.value = ''
  dropRowGroupKey.value = ''
}

function onThreadGroupDragOver(
  group: { key: string; kind: ThreadFolderGroup['kind'] | 'pinned'; agentName?: string },
  event: DragEvent,
): void {
  if (isProjectGroupDragEvent(event)) return
  const draggedEntry = findEntryByThreadKey(draggedThreadKey.value)
  if (!canDropInGroup(draggedEntry, group)) return
  event.preventDefault()
  if (event.dataTransfer) event.dataTransfer.dropEffect = 'move'
  dropGroupKey.value = group.key
  dropRowKey.value = ''
  dropRowGroupKey.value = ''
}

function onThreadGroupDragLeave(groupKey: string, event: DragEvent): void {
  const current = event.currentTarget
  const related = event.relatedTarget
  if (
    typeof HTMLElement !== 'undefined'
    && typeof Node !== 'undefined'
    && current instanceof HTMLElement
    && related instanceof Node
    && current.contains(related)
  ) {
    return
  }
  if (dropGroupKey.value === groupKey) dropGroupKey.value = ''
  if (dropRowGroupKey.value === groupKey) {
    dropRowKey.value = ''
    dropRowGroupKey.value = ''
  }
}

function persistPinnedOrder(nextPins: string[]): void {
  pinnedKeys.value = nextPins
  try {
    window.localStorage.setItem(assistantThreadPinStorageKey(threadsRailScope.value), JSON.stringify(nextPins))
  } catch {
    // Storage may be unavailable.
  }
}

async function dropThreadOnGroup(
  group: {
    key: string
    kind: ThreadFolderGroup['kind'] | 'pinned'
    label: string
    agentName?: string
    items?: readonly AggregateThread[]
  },
  targetRowKey = '',
  placement: ThreadDropPlacement = 'before',
  event?: DragEvent,
): Promise<void> {
  if (isProjectGroupDragEvent(event)) return
  if (event) {
    event.preventDefault()
    event.stopPropagation()
  }
  const key = draggedThreadKey.value || event?.dataTransfer?.getData('text/plain') || ''
  const sourceKey = draggedSourceGroupKey.value
  const entry = findEntryByThreadKey(key)
  clearThreadDragState()
  if (!entry || !canDropInGroup(entry, group)) return

  if (group.kind === 'pinned') {
    if (targetRowKey && targetRowKey !== key) {
      persistPinnedOrder(reorderThreadKeys(pinnedKeys.value, key, targetRowKey, placement))
    } else if (!pinnedKeys.value.includes(key)) {
      persistPinnedOrder([key, ...pinnedKeys.value])
    }
    return
  }

  const actualGroupKey = entryProjectOrFolderGroupKey(entry)
  const entryProject = resolveSessionProject(props.api.cluster, entry.agentName, entry.session)
  const alreadyInTargetGroup = group.kind === 'project'
    ? entryProject === group.label
    : actualGroupKey === group.key
  let moveTarget: MoveThreadTarget | null = null
  if ((group.kind === 'folder' || group.kind === 'project' || group.kind === 'none') && !alreadyInTargetGroup) {
    if (group.kind === 'folder') moveTarget = { kind: 'folder', name: group.label }
    else if (group.kind === 'project') moveTarget = { kind: 'project', name: group.label }
    else if (group.kind === 'none') moveTarget = { kind: 'none' }
  }

  if (moveTarget && actioningKey.value) return

  const cluster = props.api.cluster
  const prevPins = [...pinnedKeys.value]
  const prevManualOrder: ThreadManualOrderMap = { ...manualThreadOrder.value }
  const prevSortBy = sidebarPrefs.value.sortBy
  const groupChanged = sourceKey !== group.key

  if (pinnedKeySet.value.has(key)) {
    removeAssistantThreadPin(threadsRailScope.value, key)
    pinnedKeys.value = pinnedKeys.value.filter(k => k !== key)
  }

  if (targetRowKey && targetRowKey !== key) {
    const switchingToManual = sidebarPrefs.value.sortBy !== 'manual'
    const visibleKeys = (group.items ?? []).map(e => threadKey(e.agentName, e.session.id))
    const baseKeys = mergeGroupKeysForManualOrder(
      visibleKeys,
      manualThreadOrder.value[group.key],
      !switchingToManual,
    )
    const nextOrder: ThreadManualOrderMap = { ...manualThreadOrder.value }
    if (switchingToManual) {
      for (const other of groupedActive.value) {
        if (other.key === group.key || !other.items.length) continue
        const otherVisible = other.items.map(e => threadKey(e.agentName, e.session.id))
        nextOrder[other.key] = mergeGroupKeysForManualOrder(otherVisible, nextOrder[other.key], false)
      }
    }
    nextOrder[group.key] = reorderThreadKeys(baseKeys, key, targetRowKey, placement)
    if (groupChanged && nextOrder[sourceKey]) {
      const cleanedSource = nextOrder[sourceKey].filter(k => k !== key)
      if (cleanedSource.length) nextOrder[sourceKey] = cleanedSource
      else delete nextOrder[sourceKey]
    }
    manualThreadOrder.value = nextOrder
    writeThreadManualOrder(cluster, userKey.value, nextOrder)
    if (switchingToManual) {
      updateSidebarPrefs({ sortBy: 'manual' })
    }
  } else if (groupChanged && sidebarPrefs.value.sortBy === 'manual') {
    const visibleKeys = (group.items ?? []).map(e => threadKey(e.agentName, e.session.id))
    const baseKeys = mergeGroupKeysForManualOrder(visibleKeys, manualThreadOrder.value[group.key], true)
    const nextOrder: ThreadManualOrderMap = { ...manualThreadOrder.value }
    nextOrder[group.key] = [key, ...baseKeys.filter(k => k !== key)]
    if (nextOrder[sourceKey]) {
      const cleanedSource = nextOrder[sourceKey].filter(k => k !== key)
      if (cleanedSource.length) nextOrder[sourceKey] = cleanedSource
      else delete nextOrder[sourceKey]
    }
    manualThreadOrder.value = nextOrder
    writeThreadManualOrder(cluster, userKey.value, nextOrder)
  }

  if (groupChanged && collapsedGroups.value[group.key]) {
    collapsedGroups.value = { ...collapsedGroups.value, [group.key]: false }
  }

  if (moveTarget) {
    const moved = await moveThread(entry, moveTarget)
    if (!moved && !unmounted && props.api.cluster === cluster) {
      if (prevPins.length !== pinnedKeys.value.length || prevPins.some((p, i) => p !== pinnedKeys.value[i])) {
        persistPinnedOrder(prevPins)
      }
      manualThreadOrder.value = prevManualOrder
      writeThreadManualOrder(cluster, userKey.value, prevManualOrder)
      if (sidebarPrefs.value.sortBy !== prevSortBy) {
        updateSidebarPrefs({ sortBy: prevSortBy })
      }
    }
  }
}

const menuEntryKey = ref('')
const menuAnchorEl = ref<HTMLElement | null>(null)
const menuAnchorPoint = ref<{ x: number; y: number } | null>(null)
const projectMenuGroupKey = ref('')
const projectMenuAnchorEl = ref<HTMLElement | null>(null)
const projectMenuAnchorPoint = ref<{ x: number; y: number } | null>(null)
const renamingKey = ref('')
const actioningKey = ref('')
const menuEntry = computed<AggregateThread | null>(() => {
  if (!menuEntryKey.value) return null
  return [...activeEntries.value, ...settledEntries.value].find(
    e => threadKey(e.agentName, e.session.id) === menuEntryKey.value,
  ) ?? null
})
const projectMenuGroup = computed<ThreadFolderGroup | null>(() =>
  projectMenuGroupKey.value
    ? (groupedActive.value.find(g => g.key === projectMenuGroupKey.value) ?? null)
    : null,
)
const menuEntryProject = computed(() =>
  menuEntry.value ? resolveSessionProject(props.api.cluster, menuEntry.value.agentName, menuEntry.value.session) : null,
)
const menuEntryFolder = computed(() =>
  menuEntry.value ? resolveSessionFolder(props.api.cluster, menuEntry.value.agentName, menuEntry.value.session) : null,
)

const hoveredEntry = shallowRef<AggregateThread | null>(null)
const hoveredRect = shallowRef<DOMRect | null>(null)
const hoverCardOpen = ref(false)
let hoverTimer: ReturnType<typeof setTimeout> | undefined

function clearHoverCard(): void {
  if (hoverTimer !== undefined) {
    clearTimeout(hoverTimer)
    hoverTimer = undefined
  }
  hoverCardOpen.value = false
  hoveredEntry.value = null
  hoveredRect.value = null
}

watch(filterMenuOpen, open => {
  if (open) clearHoverCard()
})

function startRowHover(entry: AggregateThread, rowEl: HTMLElement): void {
  if (!railOpen.value || menuEntry.value || projectMenuGroup.value || filterMenuOpen.value || renamingKey.value) {
    clearHoverCard()
    return
  }
  if (hoverTimer !== undefined) {
    clearTimeout(hoverTimer)
    hoverTimer = undefined
  }
  hoveredEntry.value = entry
  hoveredRect.value = rowEl.getBoundingClientRect()
  hoverTimer = setTimeout(() => {
    hoverTimer = undefined
    if (railOpen.value && !menuEntry.value && !projectMenuGroup.value && !filterMenuOpen.value && !renamingKey.value && hoveredEntry.value === entry) {
      hoverCardOpen.value = true
    }
  }, 240)
}

function openRowMenu(entry: AggregateThread, anchor: HTMLElement): void {
  clearHoverCard()
  closeProjectMenu()
  const key = threadKey(entry.agentName, entry.session.id)
  if (menuEntryKey.value === key && !menuAnchorPoint.value) {
    closeRowMenu()
    return
  }
  menuEntryKey.value = key
  menuAnchorEl.value = anchor
  menuAnchorPoint.value = null
}

function openRowContextMenu(entry: AggregateThread, payload: { anchor: HTMLElement; point: { x: number; y: number } }): void {
  clearHoverCard()
  closeProjectMenu()
  menuEntryKey.value = threadKey(entry.agentName, entry.session.id)
  menuAnchorEl.value = payload.anchor
  menuAnchorPoint.value = payload.point
}

function closeRowMenu(): void {
  menuEntryKey.value = ''
  menuAnchorEl.value = null
  menuAnchorPoint.value = null
}

function projectGroupDisplayName(group: ThreadFolderGroup): string {
  return group.kind === 'project' ? projectDisplayTitle(group.label) : group.label
}

function openProjectMenu(group: ThreadFolderGroup, event: MouseEvent): void {
  clearHoverCard()
  closeRowMenu()
  if (projectMenuGroupKey.value === group.key && !projectMenuAnchorPoint.value) {
    closeProjectMenu()
    return
  }
  projectMenuGroupKey.value = group.key
  projectMenuAnchorEl.value = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
  projectMenuAnchorPoint.value = null
}

function onProjectHeaderContextMenu(group: ThreadFolderGroup, event: MouseEvent): void {
  if (!isProjectGroup(group)) return
  event.preventDefault()
  event.stopPropagation()
  clearHoverCard()
  closeRowMenu()
  const headerEl = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
  const anchor = headerEl?.querySelector<HTMLElement>('[data-testid="project-group-menu-btn"]') ?? headerEl
  projectMenuGroupKey.value = group.key
  projectMenuAnchorEl.value = anchor
  projectMenuAnchorPoint.value = { x: event.clientX, y: event.clientY }
}

function onProjectHeaderKeydown(group: ThreadFolderGroup, event: KeyboardEvent): void {
  if (isProjectGroup(group) && (event.key === 'ContextMenu' || (event.shiftKey && event.key === 'F10'))) {
    event.preventDefault()
    event.stopPropagation()
    clearHoverCard()
    closeRowMenu()
    const target = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
    const headerEl = target?.closest('.k-ai-conversation-rail__project-header') as HTMLElement | null
    const anchor = headerEl?.querySelector<HTMLElement>('[data-testid="project-group-menu-btn"]') ?? target
    projectMenuGroupKey.value = group.key
    projectMenuAnchorEl.value = anchor
    projectMenuAnchorPoint.value = null
    return
  }
  if (!canDragProjectGroup(group) || !event.altKey || !event.shiftKey) return
  if (event.key !== 'ArrowUp' && event.key !== 'ArrowDown') return
  const liveGroups = projectBucketForKey(group.key)
  const idx = liveGroups.findIndex(g => g.key === group.key)
  if (idx < 0) return
  const direction = event.key === 'ArrowUp' ? -1 : 1
  const target = liveGroups[idx + direction]
  if (!target) return
  event.preventDefault()
  const focusEl = event.currentTarget as { focus?: () => void } | null | undefined
  reorderProjectGroup(group.key, target.key, direction < 0 ? 'before' : 'after')
  void nextTick(() => focusEl?.focus?.())
}

function onRailListScroll(): void {
  clearHoverCard()
  closeProjectMenu()
  closeRowMenu()
}

function closeProjectMenu(): void {
  projectMenuGroupKey.value = ''
  projectMenuAnchorEl.value = null
  projectMenuAnchorPoint.value = null
}

watch([projectMenuGroupKey, projectMenuGroup], ([key, group]) => {
  if (key && !group) closeProjectMenu()
})

function togglePinProjectGroup(group: ThreadFolderGroup): void {
  pinnedProjectKeys.value = togglePinnedProject(props.api.cluster, userKey.value, group.key, pinnedProjectKeys.value)
}

async function copyProjectGroupName(group: ThreadFolderGroup): Promise<void> {
  const name = projectGroupDisplayName(group).trim()
  if (!name) return
  const ok = await copyTextToClipboard(name)
  if (ok) toast('ok', `Copied "${name}".`)
  else toast('error', 'Could not copy to clipboard.')
}

function openProjectSettings(projectName: string): void {
  const clean = projectName.trim()
  if (!clean) return
  selectWorkbenchProject(clean)
  workbench.value = activateAgentWorkbenchTab(
    enrichWorkbenchForProject(workbench.value, 'project-settings'),
    'project-settings',
  )
  workspaceOpen.value = true
}

function findEdgeForLocalProject(group: ThreadFolderGroup): EdgeServer | undefined {
  if (group.kind !== 'local-project' || !group.edgeName) return undefined
  const targetKind = group.edgeKind || 'LinuxServer'
  return edgesList.value.find(
    e => e.metadata.name === group.edgeName && (e.kind || 'LinuxServer') === targetKind,
  )
}

function resolveLocalProjectEntryForGroup(group: ThreadFolderGroup): LocalProjectEntry | null {
  if (group.kind !== 'local-project') return null
  const ready = workspaceLocalProjects.value.find(lp => lp.key === group.key)
  if (ready) return ready
  const edge = findEdgeForLocalProject(group)
  const id = group.localProjectId
  if (!edge || !id) return null
  const targetKind = group.localProjectIsSet ? 'set' : 'folder'
  const catalog = edgeFolderCatalogForEdge(edge, { includeUnready: true })
  return catalog.projects.find(p => p.kind === targetKind && p.id === id) ?? null
}

const editingLocalProjectModal = ref<{
  open: boolean
  edgeKind: string
  edgeName: string
  project: LocalProjectEntry | null
  agentName: string
}>({
  open: false,
  edgeKind: 'LinuxServer',
  edgeName: '',
  project: null,
  agentName: '',
})

const editingLocalProjectCatalog = computed<EdgeFolderCatalog | null>(() => {
  const modal = editingLocalProjectModal.value
  if (!modal.open || !modal.edgeName) return null
  const edge = edgesList.value.find(
    e => e.metadata.name === modal.edgeName && (e.kind || 'LinuxServer') === modal.edgeKind,
  )
  return edge ? edgeFolderCatalogForEdge(edge) : null
})

const localProjectEdgeClient = computed<EdgeWorkspaceClient>(() =>
  createAgentsEdgeWorkspaceClient(props.api, props.store),
)

function closeLocalProjectSettingsModal(): void {
  editingLocalProjectModal.value = {
    open: false,
    edgeKind: 'LinuxServer',
    edgeName: '',
    project: null,
    agentName: '',
  }
}

watch(() => props.api.cluster, () => {
  closeProjectMenu()
  closeRowMenu()
  closeLocalProjectSettingsModal()
})

watch([() => editingLocalProjectModal.value.open, editingLocalProjectCatalog], ([open, catalog]) => {
  if (open && !catalog) closeLocalProjectSettingsModal()
})

function openLocalProjectSettings(group: ThreadFolderGroup): void {
  const edge = findEdgeForLocalProject(group)
  const entry = resolveLocalProjectEntryForGroup(group)
  if (!edge || !entry) return
  const edgeName = edge.metadata.name
  const edgeKind = edge.kind || 'LinuxServer'
  const matchesEdge = (a: Agent | undefined) =>
    Boolean(a && edgeNameForAgent(a) === edgeName && (a.spec.runtime?.harness?.edgeRef?.kind || 'LinuxServer') === edgeKind)
  const currentAgentObj = agentsList.value.find(a => a.metadata.name === activeAgent.value)
  const targetAgent = matchesEdge(currentAgentObj)
    ? currentAgentObj
    : agentsList.value.find(matchesEdge)
  editingLocalProjectModal.value = {
    open: true,
    edgeKind,
    edgeName,
    project: entry,
    agentName: targetAgent?.metadata.name || '',
  }
}

function onLocalProjectModalSaved(): void {
  toast('ok', 'Project settings saved.')
}

function handleLocalProjectRemoved(
  edgeKind: string,
  edgeName: string,
  kind: 'set' | 'folder',
  id: string,
  cascadeRemovedSetIds: readonly string[],
  cluster = props.api.cluster,
  user = userKey.value,
): void {
  const removedKey = localProjectGroupKey(edgeName, id, kind, edgeKind)
  let nextPins = removePinnedProject(cluster, user, removedKey, pinnedProjectKeys.value)
  for (const setId of cascadeRemovedSetIds) {
    const setKey = localProjectGroupKey(edgeName, setId, 'set', edgeKind)
    nextPins = removePinnedProject(cluster, user, setKey, nextPins)
  }
  pinnedProjectKeys.value = nextPins
  const preset = pendingEdgePreset.value
  if (preset && (
    (kind === 'set' && preset.folderSetId === id)
    || (kind === 'folder' && (preset.primaryFolderId === id || preset.additionalFolderIds?.includes(id)))
    || (preset.folderSetId && cascadeRemovedSetIds.includes(preset.folderSetId))
  )) {
    pendingEdgePreset.value = null
  }
}

function onLocalProjectModalRemoved(payload: RemovedLocalProjectEvent): void {
  const { edgeKind, edgeName } = editingLocalProjectModal.value
  handleLocalProjectRemoved(edgeKind, edgeName, payload.kind, payload.id, payload.cascadeRemovedSetIds ?? [])
  toast('ok', 'Local project deleted.')
}

function openProjectGroupSettings(group: ThreadFolderGroup): void {
  if (group.kind === 'project') {
    openProjectSettings(group.label)
  } else if (group.kind === 'local-project') {
    openLocalProjectSettings(group)
  }
}

async function deleteProjectGroup(group: ThreadFolderGroup): Promise<void> {
  if (actioningKey.value) return
  const guardKey = `project:${group.key}`
  const cluster = props.api.cluster
  const user = userKey.value

  if (group.kind === 'project') {
    const projectName = group.label.trim()
    if (!projectName) return
    const proj = projectsList.value.find(p => p.name === projectName)
    const title = proj?.displayName?.trim() || projectName
    const ok = await confirmDialog({
      title: `Delete project “${title}”?`,
      message: 'This deletes the Project resource and its preview/production runtime.',
      danger: true,
      confirmLabel: 'Delete project',
    })
    if (!ok || unmounted || props.api.cluster !== cluster || actioningKey.value) return
    actioningKey.value = guardKey
    try {
      await deleteProject(props.api.ctx, projectName, proj?.uid)
      if (unmounted || props.api.cluster !== cluster) return
      await props.store.refresh('projects').catch(() => {})
      if (unmounted || props.api.cluster !== cluster) return
      pinnedProjectKeys.value = removePinnedProject(cluster, user, group.key, pinnedProjectKeys.value)
      if (pendingProject.value === projectName) pendingProject.value = ''
      if (activeProjectName.value === projectName) {
        await unlinkActiveProject().catch(() => {})
      } else if (anchoredProjectName.value === projectName) {
        anchoredProjectName.value = ''
      }
      toast('ok', `Deleted project ${title}.`)
    } catch (error) {
      if (!unmounted && props.api.cluster === cluster) {
        toast('error', error instanceof Error ? error.message : 'Could not delete project.')
      }
    } finally {
      if (actioningKey.value === guardKey) actioningKey.value = ''
    }
    return
  }

  if (group.kind === 'local-project') {
    const edge = findEdgeForLocalProject(group)
    const id = group.localProjectId
    if (!edge || !id) return
    const edgeName = edge.metadata.name
    const edgeKind = edge.kind || 'LinuxServer'
    const isSet = Boolean(group.localProjectIsSet)
    const targetKind = isSet ? 'set' : 'folder'
    const cascadeSetIds = removeLocalProjectFromSpec(edge.spec ?? {}, { kind: targetKind, id }).cascadeRemovedSetIds
    const cascadeNote = cascadeSetIds.length
      ? ` (and ${cascadeSetIds.length} dependent folder ${cascadeSetIds.length === 1 ? 'set' : 'sets'})`
      : ''
    const ok = await confirmDialog({
      title: `Delete local project “${group.label}”?`,
      message: `This removes the local project from ${edgeName}${cascadeNote}. Files on disk and existing threads are not deleted.`,
      danger: true,
      confirmLabel: 'Delete project',
    })
    if (!ok || unmounted || props.api.cluster !== cluster || actioningKey.value) return
    actioningKey.value = guardKey
    try {
      let removedCascadeSetIds: string[] = []
      await props.api.updateEdgeLocalProjects(edgeKind, edgeName, ({ folders, folderSets }) => {
        const result = removeLocalProjectFromSpec({ folders, folderSets }, { kind: targetKind, id })
        removedCascadeSetIds = result.cascadeRemovedSetIds
        return { folders: result.folders, folderSets: result.folderSets }
      })
      if (unmounted || props.api.cluster !== cluster) return
      await props.store.refresh('edges').catch(() => {})
      if (unmounted || props.api.cluster !== cluster) return
      handleLocalProjectRemoved(edgeKind, edgeName, targetKind, id, removedCascadeSetIds, cluster, user)
      toast('ok', `Deleted local project ${group.label}.`)
    } catch (error) {
      if (!unmounted && props.api.cluster === cluster) {
        toast('error', formatEdgeMutationError(error, 'Could not delete local project.'))
      }
    } finally {
      if (actioningKey.value === guardKey) actioningKey.value = ''
    }
  }
}

const projectMenuCanOpenWorkbench = computed(() =>
  Boolean(projectMenuGroup.value && !projectMenuGroup.value.removed && projectMenuGroup.value.kind === 'project'),
)
const projectMenuCanOpenSettings = computed(() =>
  Boolean(
    projectMenuGroup.value
    && !projectMenuGroup.value.removed
    && (projectMenuGroup.value.kind === 'project' || Boolean(resolveLocalProjectEntryForGroup(projectMenuGroup.value))),
  ),
)
const projectMenuCanDelete = computed(() =>
  Boolean(
    projectMenuGroup.value
    && !projectMenuGroup.value.removed
    && (projectMenuGroup.value.kind === 'project' || Boolean(findEdgeForLocalProject(projectMenuGroup.value))),
  ),
)
const projectMenuArchivableThreadCount = computed(() =>
  projectMenuGroup.value?.removed && !archivedOnly.value
    ? projectMenuGroup.value.items.filter(e => !e.session.archived).length
    : 0,
)
const projectMenuDeletableThreadCount = computed(() =>
  projectMenuGroup.value?.removed ? projectMenuGroup.value.items.length : 0,
)

onBeforeUnmount(() => {
  clearHoverCard()
})

function replaceEntryRecord(agentName: string, updated: Session, opts?: { replaceActiveTurn?: boolean }): void {
  if (updated.title?.trim()) clearPendingTitle(updated.id)
  let mergedForActive = updated
  const replaceIn = (list: AggregateThread[]) => {
    const idx = list.findIndex(e => e.session.id === updated.id && e.agentName === agentName)
    if (idx >= 0) {
      const merged = mergeSessionMonotonic(list[idx].session, updated, opts)
      mergedForActive = merged
      list.splice(idx, 1, { ...list[idx], session: merged })
    }
  }
  replaceIn(activeEntries.value)
  replaceIn(settledEntries.value)
  if (activeSessionID.value === updated.id && activeAgent.value === agentName) {
    chatRef.value?.applyExternalSessionUpdate?.(mergedForActive)
  }
}

function startInlineRename(entry: AggregateThread): void {
  if (actioningKey.value) return
  clearHoverCard()
  closeRowMenu()
  renamingKey.value = threadKey(entry.agentName, entry.session.id)
}

function cancelInlineRename(): void {
  renamingKey.value = ''
}

async function saveInlineRename(entry: AggregateThread, nextTitle: string): Promise<void> {
  const key = threadKey(entry.agentName, entry.session.id)
  if (renamingKey.value === key) renamingKey.value = ''
  const clean = nextTitle.trim()
  if (!clean || clean === (entry.session.title?.trim() || '') || actioningKey.value) return
  const previousSession: Session = { ...entry.session, title: entry.session.title }
  const previousPendingTitle = pendingTitles.value[entry.session.id]
  replaceEntryRecord(entry.agentName, { ...entry.session, title: clean })
  actioningKey.value = key
  try {
    const updated = await props.api.editSession(entry.agentName, { sessionID: entry.session.id, title: clean })
    if (unmounted) return
    replaceEntryRecord(entry.agentName, updated, { replaceActiveTurn: true })
  } catch (error) {
    if (!unmounted) {
      const current = [...activeEntries.value, ...settledEntries.value].find(
        e => e.session.id === entry.session.id && e.agentName === entry.agentName,
      )
      if (current?.session.title === clean) {
        if (previousPendingTitle && !previousSession.title?.trim()) {
          pendingTitles.value = { ...pendingTitles.value, [entry.session.id]: previousPendingTitle }
        }
        replaceEntryRecord(entry.agentName, { ...current.session, title: previousSession.title })
      }
      toast('error', `Could not rename thread: ${(error as Error).message}`)
    }
  } finally {
    if (actioningKey.value === key) actioningKey.value = ''
  }
}

function togglePinThread(entry: AggregateThread): void {
  const key = threadKey(entry.agentName, entry.session.id)
  pinnedKeys.value = toggleAssistantThreadPin(threadsRailScope.value, key, pinnedKeys.value)
}

function toggleUnreadThread(entry: AggregateThread): void {
  const key = threadKey(entry.agentName, entry.session.id)
  const record = { id: key, updatedAt: entry.session.updatedAt }
  if (unreadKeySet.value.has(key)) {
    markAssistantThreadRead(threadsRailScope.value, record)
    unreadKeys.value = unreadKeys.value.filter(candidate => candidate !== key)
    return
  }
  markAssistantThreadUnread(threadsRailScope.value, record)
  if (!isEntryRunning(entry)) {
    unreadKeys.value = Array.from(new Set([...unreadKeys.value, key]))
  }
  if (activeSessionID.value === entry.session.id && activeAgent.value === entry.agentName) {
    emit('navigate', agentFilter.value ? { kind: 'threads', agent: agentFilter.value } : { kind: 'threads' })
  }
}

async function moveThread(entry: AggregateThread, target: MoveThreadTarget): Promise<boolean> {
  const key = threadKey(entry.agentName, entry.session.id)
  if (actioningKey.value) return false
  const cluster = props.api.cluster
  const resolvedProject = resolveSessionProject(cluster, entry.agentName, entry.session)
  const resolvedFolder = resolveSessionFolder(cluster, entry.agentName, entry.session)
  const wasProjectUnlinked = isSessionProjectUnlinked(cluster, entry.agentName, entry.session)
  const nextSettings = buildMoveSessionSettings(entry.session, resolvedProject, target)
  const wasActive = activeSessionID.value === entry.session.id && activeAgent.value === entry.agentName
  const prevAnchoredProject = anchoredProjectName.value
  const prevSessionProject = sessionProjectName.value
  const prevSessionProjects = [...sessionProjects.value]
  if (target.kind === 'project') {
    setSessionProjectCache(cluster, entry.agentName, entry.session.id, target.name)
    setSessionFolderCache(cluster, entry.agentName, entry.session.id, null)
  } else if (target.kind === 'folder') {
    if (resolvedProject) setSessionProjectCache(cluster, entry.agentName, entry.session.id, null)
    setSessionFolderCache(cluster, entry.agentName, entry.session.id, target.name)
  } else {
    if (resolvedProject) setSessionProjectCache(cluster, entry.agentName, entry.session.id, null)
    setSessionFolderCache(cluster, entry.agentName, entry.session.id, null)
  }
  if (wasActive) {
    anchoredProjectName.value = target.kind === 'project' ? target.name : ''
    sessionProjectName.value = target.kind === 'project' ? target.name : ''
  }
  actioningKey.value = key
  try {
    const updated = await props.api.editSession(entry.agentName, { sessionID: entry.session.id, settings: nextSettings })
    if (unmounted || props.api.cluster !== cluster) return false
    if (target.kind !== 'project') {
      settleSessionUnlinkCache(cluster, entry.agentName, entry.session.id)
    }
    syncSessionProjectFromServer(cluster, entry.agentName, updated)
    replaceEntryRecord(entry.agentName, updated, { replaceActiveTurn: true })
    toast(
      'ok',
      target.kind === 'project'
        ? `Moved to project ${target.name}.`
        : target.kind === 'folder'
          ? `Moved to folder ${target.name}.`
          : 'Removed from project and folder.',
    )
    return true
  } catch (error) {
    clearSessionProjectCache(cluster, entry.agentName, entry.session.id)
    if (resolvedProject) {
      syncSessionProjectFromServer(cluster, entry.agentName, { id: entry.session.id, settings: { project: resolvedProject } })
    } else if (wasProjectUnlinked) {
      syncSessionProjectFromServer(cluster, entry.agentName, { id: entry.session.id, settings: { projectUnlinked: true } })
    }
    setSessionFolderCache(cluster, entry.agentName, entry.session.id, resolvedFolder || null)
    if (wasActive && props.api.cluster === cluster && activeSessionID.value === entry.session.id && activeAgent.value === entry.agentName) {
      anchoredProjectName.value = prevAnchoredProject
      sessionProjectName.value = prevSessionProject
      sessionProjects.value = prevSessionProjects
    }
    if (!unmounted) toast('error', `Could not move thread: ${(error as Error).message}`)
    return false
  } finally {
    if (actioningKey.value === key) actioningKey.value = ''
  }
}

async function copyThreadLink(entry: AggregateThread): Promise<void> {
  const url = buildThreadHref(props.api.ctx, entry.agentName, entry.session.id)
  const ok = await copyTextToClipboard(url)
  if (!ok) {
    toast('error', 'Could not copy link to clipboard.')
    return
  }
  toast(
    'ok',
    entry.session.visibility === 'shared'
      ? 'Thread link copied.'
      : "Link copied — only you can open this private thread until it's shared.",
  )
}

const directory = useWorkspaceDirectory(() => props.api.ctx)
const directoryMembers = computed(() => directory.members.value)
const currentUserWithRbac = computed(() =>
  enrichUserWithDirectory(props.api.ctx.user ?? null, directoryMembers.value),
)

function canShareEntry(entry: AggregateThread | null): boolean {
  if (!entry || entry.session.visibility === 'shared') return false
  return isSessionCreator(entry.session.createdBy, currentUserWithRbac.value)
}

function countAttachedSideQuestions(agentName: string, sessionID: string): number {
  let count = 0
  for (const sq of sideQuestionEntries.value) {
    if (sq.agentName === agentName && sideQuestionParentID(sq.session) === sessionID) count++
  }
  for (const sq of archivedSideQuestionEntries.value) {
    if (sq.agentName === agentName && sideQuestionParentID(sq.session) === sessionID) count++
  }
  return count
}

function promoteAttachedSideQuestionsLocally(agentName: string, parentSessionID: string): void {
  const promotedByID = new Map<string, Session>()
  const promoteIn = (list: AggregateThread[]) => {
    for (let i = 0; i < list.length; i++) {
      const item = list[i]
      if (item.agentName === agentName && sideQuestionParentID(item.session) === parentSessionID && item.session.visibility !== 'shared') {
        const updatedSession: Session = { ...item.session, visibility: 'shared' }
        list.splice(i, 1, { ...item, session: updatedSession })
        promotedByID.set(updatedSession.id, updatedSession)
      }
    }
  }
  promoteIn(sideQuestionEntries.value)
  promoteIn(archivedSideQuestionEntries.value)
  if (promotedByID.size === 0) return
  for (const tab of workbench.value.tabs) {
    const sqSessionID = tab.sideQuestion?.sessionId
    if (!sqSessionID) continue
    const promoted = promotedByID.get(sqSessionID)
    if (promoted) {
      sideQuestionChatRefs.get(tab.id)?.applyExternalSessionUpdate?.(promoted)
    }
  }
}

async function shareThread(entry: AggregateThread): Promise<void> {
  const key = threadKey(entry.agentName, entry.session.id)
  if (!canShareEntry(entry) || actioningKey.value) return
  const sqCount = countAttachedSideQuestions(entry.agentName, entry.session.id)
  const sqNote = sqCount > 0
    ? ` All ${sqCount === 1 ? 'attached Side Question' : `${sqCount} attached Side Questions`} will also be shared.`
    : ''
  const api = props.api
  const ok = await confirmDialog({
    title: 'Share thread with workspace?',
    message: `Everyone in this workspace will be able to read and reply to "${sessionLabel(entry.session)}". Sharing cannot be undone.${sqNote}`,
    confirmLabel: 'Share with workspace',
  })
  if (!ok || unmounted || actioningKey.value || props.api !== api) return
  clearHoverCard()
  actioningKey.value = key
  try {
    const updated = await api.editSession(entry.agentName, {
      sessionID: entry.session.id,
      visibility: 'shared',
    })
    if (unmounted || props.api !== api) return
    replaceEntryRecord(entry.agentName, updated, { replaceActiveTurn: true })
    promoteAttachedSideQuestionsLocally(entry.agentName, entry.session.id)
    void loadAllThreads()
    toast('ok', 'Thread shared with workspace.')
  } catch (error) {
    if (!unmounted && props.api === api) {
      toast('error', `Could not share thread: ${(error as Error).message}`)
      void loadAllThreads()
    }
  } finally {
    if (actioningKey.value === key) actioningKey.value = ''
  }
}

async function copyThreadID(entry: AggregateThread): Promise<void> {
  const ok = await copyTextToClipboard(entry.session.id)
  toast(ok ? 'ok' : 'error', ok ? 'Thread ID copied.' : 'Could not copy thread ID.')
}

async function copyThreadTranscript(entry: AggregateThread): Promise<void> {
  const key = threadKey(entry.agentName, entry.session.id)
  if (actioningKey.value) return
  const api = props.api
  actioningKey.value = key
  try {
    const result = await loadFullTranscriptSnapshot(
      input => api.snapshot(entry.agentName, input),
      entry.session.id,
      { shouldAbort: () => unmounted || props.api !== api },
    )
    if (!result || unmounted || props.api !== api) return
    const md = formatTranscriptMarkdown(result.session ?? entry.session, result.items)
    const ok = await copyTextToClipboard(md)
    if (!ok) {
      toast('error', 'Could not copy transcript.')
    } else if (result.truncated) {
      toast('warning', 'Partial transcript copied — some earlier or oversized content was truncated.')
    } else {
      toast('ok', 'Transcript copied.')
    }
  } catch (error) {
    if (!unmounted && props.api === api) toast('error', `Could not copy transcript: ${(error as Error).message}`)
  } finally {
    if (actioningKey.value === key) actioningKey.value = ''
  }
}

async function toggleArchiveThread(entry: AggregateThread): Promise<boolean> {
  const key = threadKey(entry.agentName, entry.session.id)
  if (actioningKey.value) return false
  const nextArchived = !entry.session.archived
  clearHoverCard()
  actioningKey.value = key
  try {
    const updated = await props.api.editSession(entry.agentName, { sessionID: entry.session.id, archived: nextArchived })
    if (unmounted) return false
    const merged: AggregateThread = { ...entry, session: { ...entry.session, ...updated, archived: nextArchived } }
    if (nextArchived) {
      const wasPinned = pinnedKeys.value.includes(key)
      const wasActive = activeSessionID.value === entry.session.id && activeAgent.value === entry.agentName
      activeEntries.value = activeEntries.value.filter(e => !(e.session.id === entry.session.id && e.agentName === entry.agentName))
      settledEntries.value = sortByUpdatedDesc([
        merged,
        ...settledEntries.value.filter(e => !(e.session.id === entry.session.id && e.agentName === entry.agentName)),
      ])
      removeAssistantThreadPin(threadsRailScope.value, key)
      removeAssistantThreadReadState(threadsRailScope.value, key)
      pinnedKeys.value = pinnedKeys.value.filter(candidate => candidate !== key)
      unreadKeys.value = unreadKeys.value.filter(candidate => candidate !== key)
      const childSideQuestions = sideQuestionEntries.value.filter(
        sq => sq.agentName === entry.agentName && sideQuestionParentID(sq.session) === entry.session.id,
      )
      if (childSideQuestions.length) {
        const results = await Promise.allSettled(
          childSideQuestions.map(sq => props.api.editSession(sq.agentName, { sessionID: sq.session.id, archived: true })),
        )
        if (unmounted) return false
        const succeeded = childSideQuestions.filter((_, i) => results[i]?.status === 'fulfilled')
        const failedCount = childSideQuestions.length - succeeded.length
        if (succeeded.length) {
          const succeededIDs = new Set(succeeded.map(sq => sq.session.id))
          sideQuestionEntries.value = sideQuestionEntries.value.filter(
            sq => !(sq.agentName === entry.agentName && succeededIDs.has(sq.session.id)),
          )
          archivedSideQuestionEntries.value = sortByUpdatedDesc([
            ...succeeded.map(sq => ({ ...sq, session: { ...sq.session, archived: true } })),
            ...archivedSideQuestionEntries.value.filter(sq => !(sq.agentName === entry.agentName && succeededIDs.has(sq.session.id))),
          ])
        }
        if (failedCount > 0) {
          toast('error', `Archived thread, but ${failedCount} side question${failedCount === 1 ? '' : 's'} could not be archived.`)
        }
      }
      if (wasActive) {
        workbench.value = stripSideQuestionTabs(workbench.value)
        sessionProjectName.value = ''
        emit('navigate', agentFilter.value ? { kind: 'threads', agent: agentFilter.value } : { kind: 'threads' }, 'replace')
      }
      toast('ok', 'Thread archived.', {
        duration: 6000,
        action: {
          label: 'Undo',
          run: async () => {
            const restored = await toggleArchiveThread(merged)
            if (!restored) throw new Error('Could not restore thread.')
            if (wasPinned && !pinnedKeys.value.includes(key)) {
              pinnedKeys.value = toggleAssistantThreadPin(threadsRailScope.value, key, pinnedKeys.value)
            }
            if (wasActive) {
              emit('navigate', { kind: 'threads', agent: entry.agentName, threadID: entry.session.id })
            }
          },
        },
      })
    } else {
      settledEntries.value = settledEntries.value.filter(e => !(e.session.id === entry.session.id && e.agentName === entry.agentName))
      activeEntries.value = sortByUpdatedDesc([
        merged,
        ...activeEntries.value.filter(e => !(e.session.id === entry.session.id && e.agentName === entry.agentName)),
      ])
      const archivedChildren = archivedSideQuestionEntries.value.filter(
        sq => sq.agentName === entry.agentName && sideQuestionParentID(sq.session) === entry.session.id,
      )
      if (archivedChildren.length) {
        const results = await Promise.allSettled(
          archivedChildren.map(sq => props.api.editSession(sq.agentName, { sessionID: sq.session.id, archived: false })),
        )
        if (unmounted) return false
        const succeeded = archivedChildren.filter((_, i) => results[i]?.status === 'fulfilled')
        const failedCount = archivedChildren.length - succeeded.length
        if (succeeded.length) {
          const succeededIDs = new Set(succeeded.map(sq => sq.session.id))
          archivedSideQuestionEntries.value = archivedSideQuestionEntries.value.filter(
            sq => !(sq.agentName === entry.agentName && succeededIDs.has(sq.session.id)),
          )
          sideQuestionEntries.value = sortByUpdatedDesc([
            ...succeeded.map(sq => ({ ...sq, session: { ...sq.session, archived: false } })),
            ...sideQuestionEntries.value.filter(sq => !(sq.agentName === entry.agentName && succeededIDs.has(sq.session.id))),
          ])
        }
        if (failedCount > 0) {
          toast('error', `Restored thread, but ${failedCount} side question${failedCount === 1 ? '' : 's'} could not be restored.`)
        }
      }
      toast('ok', 'Thread restored.')
    }
    if (activeSessionID.value === entry.session.id && activeAgent.value === entry.agentName) {
      chatRef.value?.applyExternalSessionUpdate?.(merged.session)
    }
    return true
  } catch (error) {
    if (!unmounted) toast('error', `Could not ${nextArchived ? 'archive' : 'restore'} thread: ${(error as Error).message}`)
    return false
  } finally {
    if (actioningKey.value === key) actioningKey.value = ''
  }
}

async function deleteThread(entry: AggregateThread): Promise<void> {
  const key = threadKey(entry.agentName, entry.session.id)
  if (actioningKey.value) return
  if (isEntryRunning(entry)) {
    toast('info', 'Stop the running turn before deleting this thread.')
    return
  }
  clearHoverCard()
  const isShared = entry.session.visibility === 'shared'
  const ok = await confirmDialog({
    title: 'Delete this thread?',
    message: isShared
      ? 'The transcript is removed for everyone in this workspace.'
      : 'This private thread and its transcript will be permanently deleted.',
    danger: true,
    confirmLabel: 'Delete',
  })
  if (!ok || unmounted) return
  actioningKey.value = key
  try {
    await props.api.discardSession(entry.agentName, entry.session.id)
    if (unmounted) return
    invalidateCachedThread(props.api.cluster, entry.agentName, entry.session.id)
    clearPendingTitle(entry.session.id)
    activeEntries.value = activeEntries.value.filter(e => !(e.session.id === entry.session.id && e.agentName === entry.agentName))
    settledEntries.value = settledEntries.value.filter(e => !(e.session.id === entry.session.id && e.agentName === entry.agentName))
    const childSideQuestions = [...sideQuestionEntries.value, ...archivedSideQuestionEntries.value].filter(
      sq => sq.agentName === entry.agentName && sideQuestionParentID(sq.session) === entry.session.id,
    )
    if (childSideQuestions.length) {
      const results = await Promise.allSettled(
        childSideQuestions.map(sq => props.api.discardSession(sq.agentName, sq.session.id)),
      )
      if (unmounted) return
      const succeededIDs = new Set(
        childSideQuestions
          .filter((_, i) => results[i]?.status === 'fulfilled')
          .map(sq => sq.session.id),
      )
      const failedCount = childSideQuestions.length - succeededIDs.size
      if (succeededIDs.size) {
        for (const id of succeededIDs) clearPendingTitle(id)
        sideQuestionEntries.value = sideQuestionEntries.value.filter(
          sq => !(sq.agentName === entry.agentName && succeededIDs.has(sq.session.id)),
        )
        archivedSideQuestionEntries.value = archivedSideQuestionEntries.value.filter(
          sq => !(sq.agentName === entry.agentName && succeededIDs.has(sq.session.id)),
        )
      }
      if (failedCount > 0) {
        toast('error', `Deleted thread, but ${failedCount} side question${failedCount === 1 ? '' : 's'} could not be deleted.`)
      }
    }
    removeAssistantThreadPin(threadsRailScope.value, key)
    removeAssistantThreadReadState(threadsRailScope.value, key)
    pinnedKeys.value = pinnedKeys.value.filter(candidate => candidate !== key)
    unreadKeys.value = unreadKeys.value.filter(candidate => candidate !== key)
    const prunedOrder = removeThreadKeyFromManualOrder(manualThreadOrder.value, key)
    if (prunedOrder.changed) {
      manualThreadOrder.value = prunedOrder.order
      writeThreadManualOrder(props.api.cluster, userKey.value, prunedOrder.order)
    }
    if (activeSessionID.value === entry.session.id && activeAgent.value === entry.agentName) {
      workbench.value = stripSideQuestionTabs(workbench.value)
      sessionProjectName.value = ''
      emit('navigate', agentFilter.value ? { kind: 'threads', agent: agentFilter.value } : { kind: 'threads' }, 'replace')
    }
    toast('ok', 'Thread deleted.')
  } catch (error) {
    if (unmounted) return
    toast('error', error instanceof ApiError && error.code === 'turn_active'
      ? 'Stop the running turn before deleting this thread.'
      : `Could not delete thread: ${(error as Error).message}`)
  } finally {
    if (actioningKey.value === key) actioningKey.value = ''
  }
}

async function archiveRemovedGroupThreads(group: ThreadFolderGroup): Promise<void> {
  const guardKey = `group:${group.key}`
  if (actioningKey.value) return
  const targets = group.items.filter(e => !e.session.archived)
  if (!targets.length) return
  clearHoverCard()
  actioningKey.value = guardKey
  try {
    const results = await Promise.allSettled(
      targets.map(entry => props.api.editSession(entry.agentName, { sessionID: entry.session.id, archived: true })),
    )
    if (unmounted) return
    const archivedPairs: Array<{ entry: AggregateThread; merged: AggregateThread }> = []
    let failedCount = 0
    for (let i = 0; i < targets.length; i += 1) {
      const res = results[i]
      const entry = targets[i]!
      if (res?.status === 'fulfilled') {
        archivedPairs.push({ entry, merged: { ...entry, session: { ...entry.session, ...res.value, archived: true } } })
      } else {
        failedCount += 1
      }
    }
    if (!archivedPairs.length) {
      toast('error', `Could not archive ${targets.length === 1 ? 'thread' : 'threads'} from "${group.label}".`)
      return
    }
    const archivedKeySet = new Set(archivedPairs.map(({ entry }) => threadKey(entry.agentName, entry.session.id)))
    activeEntries.value = activeEntries.value.filter(e => !archivedKeySet.has(threadKey(e.agentName, e.session.id)))
    settledEntries.value = sortByUpdatedDesc([
      ...archivedPairs.map(({ merged }) => merged),
      ...settledEntries.value.filter(e => !archivedKeySet.has(threadKey(e.agentName, e.session.id))),
    ])
    for (const key of archivedKeySet) {
      removeAssistantThreadPin(threadsRailScope.value, key)
      removeAssistantThreadReadState(threadsRailScope.value, key)
    }
    pinnedKeys.value = pinnedKeys.value.filter(candidate => !archivedKeySet.has(candidate))
    unreadKeys.value = unreadKeys.value.filter(candidate => !archivedKeySet.has(candidate))
    const childSideQuestions = sideQuestionEntries.value.filter(sq =>
      archivedPairs.some(({ entry }) => sq.agentName === entry.agentName && sideQuestionParentID(sq.session) === entry.session.id),
    )
    let failedSideQuestions = 0
    if (childSideQuestions.length) {
      const sqResults = await Promise.allSettled(
        childSideQuestions.map(sq => props.api.editSession(sq.agentName, { sessionID: sq.session.id, archived: true })),
      )
      if (unmounted) return
      const succeededSQ = childSideQuestions.filter((_, i) => sqResults[i]?.status === 'fulfilled')
      failedSideQuestions = childSideQuestions.length - succeededSQ.length
      if (succeededSQ.length) {
        const succeededKeys = new Set(succeededSQ.map(sq => threadKey(sq.agentName, sq.session.id)))
        sideQuestionEntries.value = sideQuestionEntries.value.filter(sq => !succeededKeys.has(threadKey(sq.agentName, sq.session.id)))
        archivedSideQuestionEntries.value = sortByUpdatedDesc([
          ...succeededSQ.map(sq => ({ ...sq, session: { ...sq.session, archived: true } })),
          ...archivedSideQuestionEntries.value.filter(sq => !succeededKeys.has(threadKey(sq.agentName, sq.session.id))),
        ])
      }
    }
    const activeKey = activeSessionID.value && activeAgent.value ? threadKey(activeAgent.value, activeSessionID.value) : ''
    if (activeKey && archivedKeySet.has(activeKey)) {
      workbench.value = stripSideQuestionTabs(workbench.value)
      sessionProjectName.value = ''
      emit('navigate', agentFilter.value ? { kind: 'threads', agent: agentFilter.value } : { kind: 'threads' }, 'replace')
    }
    const archivedCount = archivedPairs.length
    if (failedCount > 0 || failedSideQuestions > 0) {
      const sqNote = failedSideQuestions > 0 ? ` (${failedSideQuestions} side question${failedSideQuestions === 1 ? '' : 's'} failed)` : ''
      toast('error', `Archived ${archivedCount} of ${targets.length} threads${sqNote}.`)
    } else {
      toast('ok', archivedCount === 1 ? 'Thread archived.' : `Archived ${archivedCount} threads.`)
    }
  } finally {
    if (actioningKey.value === guardKey) actioningKey.value = ''
  }
}

async function deleteRemovedGroupThreads(group: ThreadFolderGroup): Promise<void> {
  const guardKey = `group:${group.key}`
  if (actioningKey.value) return
  const targets = [...group.items]
  if (!targets.length) return
  if (targets.some(entry => isEntryRunning(entry))) {
    toast('info', 'Stop running turns before deleting these threads.')
    return
  }
  clearHoverCard()
  const count = targets.length
  const sharedCount = targets.filter(entry => entry.session.visibility === 'shared').length
  const sharedNote = sharedCount > 0
    ? sharedCount === count
      ? ' Their transcripts are removed for everyone in this workspace.'
      : ` ${sharedCount} shared ${sharedCount === 1 ? 'thread will' : 'threads will'} be removed for everyone in this workspace.`
    : ''
  const ok = await confirmDialog({
    title: count === 1 ? `Delete thread in "${group.label}"?` : `Delete ${count} threads in "${group.label}"?`,
    message: `The project "${group.label}" was removed. Permanently delete ${count === 1 ? 'this thread and its transcript' : `these ${count} threads and their transcripts`}?${sharedNote}`,
    danger: true,
    confirmLabel: count === 1 ? 'Delete' : `Delete ${count} threads`,
  })
  if (!ok || unmounted) return
  actioningKey.value = guardKey
  try {
    const results = await Promise.allSettled(
      targets.map(entry => props.api.discardSession(entry.agentName, entry.session.id)),
    )
    if (unmounted) return
    const deletedEntries: AggregateThread[] = []
    let failedCount = 0
    for (let i = 0; i < targets.length; i += 1) {
      if (results[i]?.status === 'fulfilled') deletedEntries.push(targets[i]!)
      else failedCount += 1
    }
    if (!deletedEntries.length) {
      toast('error', `Could not delete ${count === 1 ? 'thread' : 'threads'} from "${group.label}".`)
      return
    }
    const deletedKeySet = new Set(deletedEntries.map(entry => threadKey(entry.agentName, entry.session.id)))
    for (const entry of deletedEntries) {
      invalidateCachedThread(props.api.cluster, entry.agentName, entry.session.id)
      clearPendingTitle(entry.session.id)
    }
    activeEntries.value = activeEntries.value.filter(e => !deletedKeySet.has(threadKey(e.agentName, e.session.id)))
    settledEntries.value = settledEntries.value.filter(e => !deletedKeySet.has(threadKey(e.agentName, e.session.id)))
    const childSideQuestions = [...sideQuestionEntries.value, ...archivedSideQuestionEntries.value].filter(sq =>
      deletedEntries.some(entry => sq.agentName === entry.agentName && sideQuestionParentID(sq.session) === entry.session.id),
    )
    let failedSideQuestions = 0
    if (childSideQuestions.length) {
      const sqResults = await Promise.allSettled(
        childSideQuestions.map(sq => props.api.discardSession(sq.agentName, sq.session.id)),
      )
      if (unmounted) return
      const succeededSQ = childSideQuestions.filter((_, i) => sqResults[i]?.status === 'fulfilled')
      failedSideQuestions = childSideQuestions.length - succeededSQ.length
      if (succeededSQ.length) {
        const succeededKeys = new Set(succeededSQ.map(sq => threadKey(sq.agentName, sq.session.id)))
        for (const sq of succeededSQ) clearPendingTitle(sq.session.id)
        sideQuestionEntries.value = sideQuestionEntries.value.filter(sq => !succeededKeys.has(threadKey(sq.agentName, sq.session.id)))
        archivedSideQuestionEntries.value = archivedSideQuestionEntries.value.filter(sq => !succeededKeys.has(threadKey(sq.agentName, sq.session.id)))
      }
    }
    let nextOrder = manualThreadOrder.value
    let orderChanged = false
    for (const key of deletedKeySet) {
      removeAssistantThreadPin(threadsRailScope.value, key)
      removeAssistantThreadReadState(threadsRailScope.value, key)
      const pruned = removeThreadKeyFromManualOrder(nextOrder, key)
      if (pruned.changed) {
        nextOrder = pruned.order
        orderChanged = true
      }
    }
    if (orderChanged) {
      manualThreadOrder.value = nextOrder
      writeThreadManualOrder(props.api.cluster, userKey.value, nextOrder)
    }
    pinnedKeys.value = pinnedKeys.value.filter(candidate => !deletedKeySet.has(candidate))
    unreadKeys.value = unreadKeys.value.filter(candidate => !deletedKeySet.has(candidate))
    const activeKey = activeSessionID.value && activeAgent.value ? threadKey(activeAgent.value, activeSessionID.value) : ''
    if (activeKey && deletedKeySet.has(activeKey)) {
      workbench.value = stripSideQuestionTabs(workbench.value)
      sessionProjectName.value = ''
      emit('navigate', agentFilter.value ? { kind: 'threads', agent: agentFilter.value } : { kind: 'threads' }, 'replace')
    }
    const deletedCount = deletedEntries.length
    if (failedCount > 0 || failedSideQuestions > 0) {
      const sqNote = failedSideQuestions > 0 ? ` (${failedSideQuestions} side question${failedSideQuestions === 1 ? '' : 's'} failed)` : ''
      toast('error', `Deleted ${deletedCount} of ${count} threads${sqNote}.`)
    } else {
      toast('ok', deletedCount === 1 ? 'Thread deleted.' : `Deleted ${deletedCount} threads.`)
    }
  } finally {
    if (actioningKey.value === guardKey) actioningKey.value = ''
  }
}

// ---- active selection & instant new thread ----------------------------------

const selectedEntry = computed<AggregateThread | null>(() => {
  if (!props.threadId) return null
  const all = [...activeEntries.value, ...settledEntries.value, ...remoteSearchEntries.value]
  return all.find(e => e.session.id === props.threadId && (!props.agent || e.agentName === props.agent))
    || all.find(e => e.session.id === props.threadId)
    || null
})

const lastUsedAgentKey = computed(() => `railgrid:agents:threads:last-agent:${encodeURIComponent(props.api.cluster)}`)
const userPickedComposeAgent = ref(false)
const composeAgent = ref(defaultAgentName.value)
watch(
  [defaultAgentName, () => agentsList.value.map(a => a.metadata.name).join(','), () => props.api.cluster],
  ([fallback]) => {
    const names = agentsList.value.map(a => a.metadata.name)
    if (!names.length) {
      composeAgent.value = fallback
      return
    }
    if (hasNewProjectDraftHandoff(props.api.cluster) && !props.agent && !props.threadId) {
      composeAgent.value = fallback
      return
    }
    if (!userPickedComposeAgent.value && !props.agent && !props.threadId) {
      try {
        const saved = localStorage.getItem(lastUsedAgentKey.value)
        if (saved && names.includes(saved)) {
          const savedAgent = agentsList.value.find(a => a.metadata.name === saved)
          if (savedAgent && agentReadiness(savedAgent).ready) {
            composeAgent.value = saved
          } else {
            composeAgent.value = pickHealthyFallbackAgent(agentsList.value) || saved
          }
          return
        }
      } catch { /* ignore */ }
      const currentAgent = agentsList.value.find(a => a.metadata.name === composeAgent.value)
      if (!currentAgent || !agentReadiness(currentAgent).ready) {
        const healthy = pickHealthyFallbackAgent(agentsList.value)
        if (healthy) {
          composeAgent.value = healthy
          return
        }
      }
    }
    if (!names.includes(composeAgent.value)) {
      composeAgent.value = pickHealthyFallbackAgent(agentsList.value) || fallback
    }
  },
  { immediate: true },
)

const resolvingThreadAgent = computed(() =>
  Boolean(props.threadId && !props.agent && !selectedEntry.value && (loadingThreads.value || !props.store.agents.hasSnapshot)),
)
const unresolvedThread = computed(() =>
  Boolean(props.threadId && !props.agent && !selectedEntry.value && !resolvingThreadAgent.value && props.store.agents.hasSnapshot && agentsList.value.length > 0),
)
const agentsLoadError = computed(() =>
  !props.agent && !props.store.agents.hasSnapshot && props.store.agents.loaded ? (props.store.agents.error || 'Could not list workspace agents.') : '',
)
const agentReadyToMount = computed(() =>
  !resolvingThreadAgent.value && !unresolvedThread.value && Boolean(props.agent || (props.store.agents.hasSnapshot && agentsList.value.length > 0)),
)
const noWorkspaceAgents = computed(() =>
  Boolean(props.store.agents.hasSnapshot && !agentsList.value.length && !props.agent),
)

const activeAgent = computed(() => {
  if (props.threadId && props.agent) return props.agent
  if (selectedEntry.value) return selectedEntry.value.agentName
  return composeAgent.value || defaultAgentName.value
})
const activeAgentDisplayName = computed(() => {
  const found = agentsList.value.find(a => a.metadata.name === activeAgent.value)
  return found?.spec.displayName?.trim() || activeAgent.value
})
const activeSessionID = computed(() => props.threadId || '')
const pendingFolder = ref('')
const pendingProject = ref('')
const anchoredProjectName = ref('')
const sessionProjectName = ref('')
const sessionProjects = ref<string[]>([])
const sessionProjectsSynced = ref(false)
const projectRefreshTick = ref(0)
const codeFileOpenRequest = ref<CodeFileOpenRequest | null>(null)
let codeFileOpenNonce = 0
const codeDiffOpenNonce = ref(0)
const shareDialogOpen = ref(false)
const activeHomeProject = computed(() => {
  if (sessionProjectName.value) return sessionProjectName.value
  if (!activeSessionID.value && pendingProject.value) return pendingProject.value
  if (selectedEntry.value) {
    return resolveSessionProject(props.api.cluster, selectedEntry.value.agentName, selectedEntry.value.session) || ''
  }
  return ''
})
const activeProjectName = computed(() => {
  if (anchoredProjectName.value) return anchoredProjectName.value
  return activeHomeProject.value
})
const activeProject = computed(() =>
  activeProjectName.value ? projectsList.value.find(p => p.name === activeProjectName.value) : undefined,
)
const activeTouchedProjects = computed(() =>
  sessionProjectsSynced.value
    ? normalizeProjectList(sessionProjects.value)
    : (selectedEntry.value ? touchedProjectsFromSession(selectedEntry.value.session) : []),
)
const activeTouchedProjectItems = computed(() =>
  activeTouchedProjects.value.map(name => ({
    name,
    project: projectsList.value.find(p => p.name === name),
  })),
)
const activeThreadProjects = computed(() => {
  const names = normalizeProjectList([
    ...(activeHomeProject.value ? [activeHomeProject.value] : []),
    ...activeTouchedProjects.value,
    ...(activeProjectName.value ? [activeProjectName.value] : []),
  ])
  return names.map(name => ({
    name,
    project: projectsList.value.find(p => p.name === name),
  }))
})

async function assignSessionFolder(agentName: string, session: Session, folderName: string): Promise<void> {
  const clean = folderName.trim()
  setSessionFolderCache(props.api.cluster, agentName, session.id, clean || null)
  const nextSettings: Record<string, unknown> = { ...(session.settings ?? {}) }
  const resolvedProject = resolveSessionProject(props.api.cluster, agentName, session)
  if (resolvedProject && !nextSettings.project) {
    nextSettings.project = resolvedProject
    delete nextSettings.projectUnlinked
  }
  if (clean) {
    nextSettings.folder = clean
    delete nextSettings.hidden
  } else {
    delete nextSettings.folder
  }
  try {
    const updated = await props.api.editSession(agentName, { sessionID: session.id, settings: nextSettings })
    replaceEntryRecord(agentName, updated, { replaceActiveTurn: true })
  } catch {
    // Optimistic cache keeps the UI responsive if edit-session fails transiently.
  }
}

const activeThreadKey = computed(() =>
  activeSessionID.value && activeAgent.value ? threadKey(activeAgent.value, activeSessionID.value) : '',
)
watch(
  [
    threadsRailScope,
    activeThreadKey,
    liveActiveTurn,
    () => [...activeEntries.value, ...settledEntries.value].map(e => `${e.agentName}:${e.session.id}:${e.session.updatedAt}:${e.session.activeTurnStatus ?? ''}`).join('|'),
  ],
  () => {
    const all = [...activeEntries.value, ...settledEntries.value]
    if (!all.length) {
      unreadKeys.value = []
      return
    }
    const reconciled = reconcileAssistantThreadReadState(
      threadsRailScope.value,
      all.map(e => ({ id: threadKey(e.agentName, e.session.id), updatedAt: e.session.updatedAt })),
      activeThreadKey.value,
    )
    const runningKeys = new Set(
      all.filter(e => isEntryRunning(e)).map(e => threadKey(e.agentName, e.session.id)),
    )
    unreadKeys.value = runningKeys.size
      ? reconciled.filter(key => !runningKeys.has(key))
      : reconciled
  },
  { immediate: true },
)

let preserveAnchoredOnNextNav = false
const optimisticSelection = ref<{ agent: string; threadID: string } | null>(null)
let optimisticSelectionTimer: ReturnType<typeof setTimeout> | null = null

function clearOptimisticSelection(): void {
  if (optimisticSelectionTimer !== null) {
    clearTimeout(optimisticSelectionTimer)
    optimisticSelectionTimer = null
  }
  optimisticSelection.value = null
}

function setOptimisticSelection(agent: string, threadID: string): void {
  clearOptimisticSelection()
  optimisticSelection.value = { agent, threadID }
  optimisticSelectionTimer = setTimeout(() => {
    optimisticSelectionTimer = null
    optimisticSelection.value = null
  }, 2000)
}

const railActiveAgent = computed(() => optimisticSelection.value?.agent ?? activeAgent.value)
const railActiveSessionID = computed(() => optimisticSelection.value?.threadID ?? activeSessionID.value)

function prefetchThread(entry: AggregateThread): void {
  if (railActiveSessionID.value === entry.session.id && railActiveAgent.value === entry.agentName) return
  prefetchThreadSnapshot(props.api, entry.agentName, entry.session.id, THREAD_SNAPSHOT_LIMIT)
}
watch(() => props.api.cluster, (_next, prev) => {
  if (prev) cancelPendingPrefetchesForCluster(prev)
})

function selectThread(entry: AggregateThread, projectContext = ''): void {
  clearHoverCard()
  const alreadyActive = activeSessionID.value === entry.session.id && activeAgent.value === entry.agentName
  const anchor = projectContext.trim()
  pendingFolder.value = ''
  pendingProject.value = ''
  anchoredProjectName.value = anchor
  sessionProjectName.value = resolveSessionProject(props.api.cluster, entry.agentName, entry.session) || ''
  sessionProjects.value = touchedProjectsFromSession(entry.session)
  sessionProjectsSynced.value = false
  if (mobileViewport.value || (narrowViewport.value && !alreadyActive)) railOpen.value = false
  if (mobileViewport.value) mobileComposeView.value = false
  if (!alreadyActive) {
    setOptimisticSelection(entry.agentName, entry.session.id)
    if (anchor) preserveAnchoredOnNextNav = true
    emit('navigate', { kind: 'threads', agent: entry.agentName, threadID: entry.session.id })
  } else {
    clearOptimisticSelection()
    drilledChild.value = null
  }
}

const chatRef = ref<InstanceType<typeof AgentChat> | null>(null)
let preservePendingOnNextNav = false
function resolveComposeAgentForNewThread(): boolean {
  if (agentFilter.value) {
    const switched = composeAgent.value !== agentFilter.value
    composeAgent.value = agentFilter.value
    return switched
  }
  const currentAgent = agentsList.value.find(a => a.metadata.name === composeAgent.value)
  if (!currentAgent || !agentReadiness(currentAgent).ready) {
    const healthy = pickHealthyFallbackAgent(agentsList.value)
    if (healthy && healthy !== composeAgent.value) {
      composeAgent.value = healthy
      userPickedComposeAgent.value = true
      return true
    }
  }
  return false
}

function startNewThread(presetFolder = ''): void {
  clearOptimisticSelection()
  pendingEdgePreset.value = null
  pendingProject.value = ''
  pendingFolder.value = presetFolder
  anchoredProjectName.value = ''
  sessionProjectName.value = ''
  sessionProjects.value = []
  sessionProjectsSynced.value = false
  const switchedAgent = resolveComposeAgentForNewThread()
  if (narrowViewport.value) railOpen.value = false
  if (mobileViewport.value) mobileComposeView.value = true
  if (props.threadId) {
    if (presetFolder) preservePendingOnNextNav = true
    emit('navigate', agentFilter.value ? { kind: 'threads', agent: agentFilter.value } : { kind: 'threads' })
  } else if (!switchedAgent) {
    chatRef.value?.startNewChat()
  }
}

watch(
  [() => props.agent, () => props.threadId],
  ([nextAgent, nextThreadID], prev) => {
    clearOptimisticSelection()
    const [prevAgent, prevThreadID] = prev ?? [undefined, undefined]
    const preservePending = preservePendingOnNextNav
    preservePendingOnNextNav = false
    const preserveAnchored = preserveAnchoredOnNextNav
    preserveAnchoredOnNextNav = false
    const routeChanged = Boolean(prev) && (nextAgent !== prevAgent || nextThreadID !== prevThreadID)
    if (routeChanged) clearHoverCard()
    if (!preservePending && routeChanged) {
      pendingProject.value = ''
      pendingFolder.value = ''
    }
    if (routeChanged && nextThreadID !== prevThreadID) {
      if (!preserveAnchored) anchoredProjectName.value = ''
      sessionProjectName.value = nextThreadID && selectedEntry.value
        ? resolveSessionProject(props.api.cluster, selectedEntry.value.agentName, selectedEntry.value.session) || ''
        : ''
      sessionProjects.value = nextThreadID && selectedEntry.value
        ? touchedProjectsFromSession(selectedEntry.value.session)
        : []
      sessionProjectsSynced.value = false
    } else if (!nextThreadID && routeChanged) {
      if (!preserveAnchored) anchoredProjectName.value = ''
      sessionProjectName.value = ''
      sessionProjects.value = []
      sessionProjectsSynced.value = false
    }
    if (nextAgent && !nextThreadID) {
      agentFilter.value = nextAgent
      composeAgent.value = nextAgent
      userPickedComposeAgent.value = true
      if (!preservePending) {
        if (!preserveAnchored) anchoredProjectName.value = ''
        sessionProjectName.value = ''
        sessionProjects.value = []
      }
      try { localStorage.setItem(lastUsedAgentKey.value, nextAgent) } catch { /* ignore */ }
    } else if (!nextAgent && !nextThreadID && (prevAgent || prevThreadID)) {
      agentFilter.value = ''
    }
  },
  { immediate: true },
)

// resumeProject is a project handed over by "Open in Thread": its latest
// thread opens once the thread list is in, and only a project with none
// starts a new chat in it.
const resumeProject = ref('')
const pendingWorkbenchTab = ref<'code' | 'preview' | ''>('')

watch(() => props.api.cluster, cluster => {
  clearOptimisticSelection()
  const handedProject = takePendingProjectHandoff(cluster)
  const handedTab = takePendingProjectTabHandoff(cluster)
  if (handedProject && !props.threadId) {
    pendingProject.value = handedProject
    if (handedTab === 'code') {
      anchoredProjectName.value = handedProject
      resumeProject.value = ''
      pendingWorkbenchTab.value = 'code'
    } else {
      resumeProject.value = handedProject
    }
  }
}, { immediate: true })

watch(
  [agentReadyToMount, chatRef, activeAgent, defaultAgentName, () => props.threadId, () => props.api.cluster],
  ([ready, chat, currentAgent, fallbackAgent, tid, cluster]) => {
    if (!ready || !chat || tid) return
    if (!hasNewProjectDraftHandoff(cluster)) return
    if (fallbackAgent && currentAgent !== fallbackAgent) {
      // Switch to default assistant without consuming the handoff yet so the
      // remounted <AgentChat> instance receives the primed draft after swap.
      composeAgent.value = fallbackAgent
      agentFilter.value = ''
      userPickedComposeAgent.value = true
      return
    }
    const draft = takeNewProjectDraftHandoff(cluster)
    if (draft) chat.applyDraft(draft)
  },
  { immediate: true, flush: 'post' },
)

function startNewAgentThread(agentName: string): void {
  if (!agentName) return
  pendingEdgePreset.value = null
  pendingProject.value = ''
  pendingFolder.value = ''
  anchoredProjectName.value = ''
  sessionProjectName.value = ''
  sessionProjects.value = []
  sessionProjectsSynced.value = false
  composeAgent.value = agentName
  userPickedComposeAgent.value = true
  try { localStorage.setItem(lastUsedAgentKey.value, agentName) } catch { /* ignore */ }
  if (narrowViewport.value) railOpen.value = false
  if (mobileViewport.value) mobileComposeView.value = true
  if (props.threadId) {
    emit('navigate', agentFilter.value ? { kind: 'threads', agent: agentFilter.value } : { kind: 'threads' })
  } else {
    chatRef.value?.startNewChat()
  }
}

function startNewProjectThread(projectName: string): void {
  pendingEdgePreset.value = null
  pendingProject.value = projectName
  pendingFolder.value = ''
  anchoredProjectName.value = projectName
  sessionProjectName.value = ''
  sessionProjects.value = []
  sessionProjectsSynced.value = false
  const switchedAgent = resolveComposeAgentForNewThread()
  if (narrowViewport.value) railOpen.value = false
  if (mobileViewport.value) mobileComposeView.value = true
  if (props.threadId) {
    preservePendingOnNextNav = true
    preserveAnchoredOnNextNav = true
    emit('navigate', agentFilter.value ? { kind: 'threads', agent: agentFilter.value } : { kind: 'threads' })
  } else if (!switchedAgent) {
    chatRef.value?.startNewChat()
  }
}

function selectComposeAgent(next: string): void {
  if (!next) return
  const prev = activeAgent.value
  if (!activeSessionID.value && prev && prev !== next) {
    const userID = props.api.ctx.user?.id || props.api.ctx.user?.email || ''
    const sourceKey = draftKey(props.api.cluster, userID, prev, '')
    const targetKey = draftKey(props.api.cluster, userID, next, '')
    if (sourceKey && targetKey) {
      const sourceDraft = readChatDraft(sourceKey)
      const targetDraft = readChatDraft(targetKey)
      const sourceHasTransferable = Boolean(sourceDraft.content.trim()) || sourceDraft.contentParts.some(part => part.type === 'skill' || part.type === 'quote' || part.type === 'command')
      const targetHasDraft = Boolean(targetDraft.content.trim()) || targetDraft.contentParts.some(part => part.type === 'attachment' || part.type === 'skill' || part.type === 'quote' || part.type === 'command')
      if (sourceHasTransferable && !targetHasDraft) {
        writeChatDraft(targetKey, {
          content: sourceDraft.content,
          contentParts: sourceDraft.contentParts.filter(part => part.type === 'text' || part.type === 'skill' || part.type === 'quote' || part.type === 'command'),
        })
        if (!sourceDraft.contentParts.some(part => part.type === 'attachment')) {
          writeChatDraft(sourceKey, { content: '', contentParts: [] })
        }
      }
    }
  }
  pendingEdgePreset.value = null
  userPickedComposeAgent.value = true
  composeAgent.value = next
  try { localStorage.setItem(lastUsedAgentKey.value, next) } catch { /* ignore */ }
}

const pendingEdgePreset = ref<EdgeWorkspaceSetting | null>(null)

function startNewLocalProjectThread(lp: WorkspaceLocalProject): void {
  const currentAgentObj = agentsList.value.find(a => a.metadata.name === activeAgent.value)
  const targetAgent = edgeNameForAgent(currentAgentObj) === lp.edgeName
    ? currentAgentObj
    : agentsList.value.find(a => edgeNameForAgent(a) === lp.edgeName)
  if (!targetAgent) {
    toast('info', `No harness agent is configured for ${lp.edgeName}.`)
    return
  }
  pendingProject.value = ''
  pendingFolder.value = ''
  anchoredProjectName.value = ''
  sessionProjectName.value = ''
  sessionProjects.value = []
  sessionProjectsSynced.value = false
  const switchedAgent = targetAgent.metadata.name !== activeAgent.value
  if (switchedAgent || composeAgent.value !== targetAgent.metadata.name) {
    selectComposeAgent(targetAgent.metadata.name)
  }
  if (switchedAgent) {
    if (agentFilter.value && agentFilter.value !== targetAgent.metadata.name) {
      agentFilter.value = ''
    }
    toast('info', `Switched to ${targetAgent.spec.displayName?.trim() || targetAgent.metadata.name} on ${lp.edgeName}.`)
  }
  pendingEdgePreset.value = {
    primaryFolderId: lp.primaryFolderId,
    ...(lp.kind === 'set' ? { folderSetId: lp.id } : {}),
    ...(lp.additionalFolderIds.length ? { additionalFolderIds: [...lp.additionalFolderIds] } : {}),
    mode: lp.isGitProject ? lp.defaultMode : 'direct',
  }
  if (narrowViewport.value) railOpen.value = false
  if (mobileViewport.value) mobileComposeView.value = true
  if (props.threadId) {
    preservePendingOnNextNav = true
    emit('navigate', agentFilter.value ? { kind: 'threads', agent: targetAgent.metadata.name } : { kind: 'threads' })
  } else {
    chatRef.value?.startNewChat()
  }
}

function startNewLocalProjectThreadByKey(groupKey: string): void {
  const lp = workspaceLocalProjects.value.find(p => p.key === groupKey)
  if (lp) startNewLocalProjectThread(lp)
}

function onSelectPendingProject(projectName: string): void {
  pendingProject.value = projectName
  anchoredProjectName.value = projectName
  if (projectName) pendingEdgePreset.value = null
}

watch(() => activeSessionID.value, id => {
  if (id) pendingEdgePreset.value = null
})

// ---- responsive rail + collapsible right-hand workbench (closed by default) -
onBeforeUnmount(() => {
  clearOptimisticSelection()
  cancelPendingPrefetchesForCluster(props.api.cluster)
})

// A project handed over by "Open in Thread" opens its latest thread once the
// thread list is in; one with no thread keeps the new chat in the project.
watch([resumeProject, activeEntries, loadingThreads], ([project, entries, loading]) => {
  if (!project || loading) return
  if (props.threadId || pendingProject.value !== project) {
    resumeProject.value = ''
    return
  }
  if (!entries.length) return
  resumeProject.value = ''
  const latest = latestThreadForProject(project, entries, entry => resolveSessionProject(props.api.cluster, entry.agentName, entry.session))
  if (!latest) return
  pendingProject.value = ''
  emit('navigate', { kind: 'threads', agent: latest.agentName, threadID: latest.session.id }, 'replace')
})

const agentsRuntime = useAgentsRuntime()
const liveCtx = computed(() => agentsRuntime?.ctx.value ?? props.api.ctx)
const viewportWidth = ref(typeof window !== 'undefined' ? window.innerWidth : 1280)
const narrowViewport = computed(() => viewportWidth.value < 1280)
const mobileViewportQuery = ref(
  typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    ? window.matchMedia('(max-width: 767px)').matches
    : (typeof window !== 'undefined' ? window.innerWidth < 768 : false),
)
const mobileViewport = computed(() => mobileViewportQuery.value)
const workspaceCompact = ref(false)
const mobileComposeView = ref(false)
const mobileDetailsOpen = ref(false)
const hasBrowseableThreads = computed(() =>
  activeEntries.value.length > 0 || settledEntries.value.length > 0 || archivedOnly.value || loadingThreads.value,
)
const showMobileInbox = computed(() =>
  mobileViewport.value && !props.threadId && !mobileComposeView.value && !noWorkspaceAgents.value && hasBrowseableThreads.value,
)
const activeSideQuestionTab = computed(() =>
  workbench.value.tabs.find(t => t.id === workbenchTab.value && t.sideQuestion) ?? null,
)
const activeChatTitle = ref('')
const activeThreadHeaderTitle = computed(() => {
  if (selectedEntry.value) return entryTitle(selectedEntry.value)
  if (activeChatTitle.value) return activeChatTitle.value
  if (activeSessionID.value && pendingTitles.value[activeSessionID.value]) {
    return pendingTitles.value[activeSessionID.value]
  }
  return 'New chat'
})
const workbenchBadgeCount = computed(() =>
  workbench.value.tabs.length > 99 ? '99+' : String(workbench.value.tabs.length),
)
const workbenchButtonLabel = computed(() =>
  workbench.value.tabs.length > 0
    ? `Show workbench (${workbench.value.tabs.length} open)`
    : 'Show workbench',
)
const mountedDocksList = computed(() => dockButtons(liveCtx.value))
function goBackToMobileInbox(): void {
  mobileDetailsOpen.value = false
  mobileComposeView.value = false
  if (props.threadId) {
    emit('navigate', agentFilter.value ? { kind: 'threads', agent: agentFilter.value } : { kind: 'threads' })
  }
}
function openMobileHeaderRename(): void {
  if (drilledChild.value) return
  mobileDetailsOpen.value = false
  chatRef.value?.startRename?.()
}
function onMobileDetailsToggleDraftVisibility(): void {
  const next = activeSessionVisibility.value === 'shared' ? 'private' : 'shared'
  chatRef.value?.selectDraftVisibility?.(next)
  mobileDetailsOpen.value = false
}
async function onMobileDetailsShareThread(): Promise<void> {
  if (drilledChild.value) return
  if (!activeChatVisibilityState.value?.canShare || activeChatVisibilityState.value?.busy) return
  mobileDetailsOpen.value = false
  if (selectedEntry.value) {
    await shareThread(selectedEntry.value)
    return
  }
  const ok = await confirmDialog({
    title: 'Share thread with workspace?',
    message: 'Everyone in this workspace will be able to read and reply to this conversation. Sharing cannot be undone.',
    confirmLabel: 'Share with workspace',
  })
  if (!ok || unmounted) return
  chatRef.value?.shareActiveSession?.()
}
async function onMobileDetailsCopyShareUrl(): Promise<void> {
  const url = activeChatVisibilityState.value?.shareUrl
  if (!url) return
  const ok = await copyTextToClipboard(url)
  toast(ok ? 'ok' : 'error', ok ? 'Copied link to shared thread.' : 'Could not copy link to clipboard.')
  mobileDetailsOpen.value = false
}
watch(mobileViewport, isMobile => {
  if (!isMobile) mobileDetailsOpen.value = false
})
const reducedMotion = typeof window !== 'undefined' && typeof window.matchMedia === 'function'
  ? window.matchMedia('(prefers-reduced-motion: reduce)').matches
  : false
const initialDesktopAgentHandoff = viewportWidth.value >= 768 && Boolean(props.agent && !props.threadId) && !reducedMotion
const railOpen = ref(viewportWidth.value >= 768 && !initialDesktopAgentHandoff)
let mobileMediaQuery: MediaQueryList | null = null
function syncMobileMedia(event?: MediaQueryListEvent | MediaQueryList): void {
  if (event) {
    mobileViewportQuery.value = event.matches
  } else if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    mobileViewportQuery.value = window.matchMedia('(max-width: 767px)').matches
  } else {
    mobileViewportQuery.value = viewportWidth.value < 768
  }
}
function onResize(): void {
  clearHoverCard()
  viewportWidth.value = window.innerWidth
  syncMobileMedia()
}
onMounted(() => {
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    mobileMediaQuery = window.matchMedia('(max-width: 767px)')
    syncMobileMedia(mobileMediaQuery)
    mobileMediaQuery.addEventListener?.('change', syncMobileMedia)
  }
  window.addEventListener('resize', onResize)
  window.addEventListener('blur', clearHoverCard)
  window.addEventListener('pointerdown', unlockNotificationAudioOnGesture, { passive: true })
  window.addEventListener('keydown', unlockNotificationAudioOnGesture, { passive: true })
  if (initialDesktopAgentHandoff) {
    requestAnimationFrame(() => {
      if (viewportWidth.value >= 768) railOpen.value = true
    })
  }
})
onBeforeUnmount(() => {
  mobileMediaQuery?.removeEventListener?.('change', syncMobileMedia)
  window.removeEventListener('resize', onResize)
  window.removeEventListener('blur', clearHoverCard)
  window.removeEventListener('pointerdown', unlockNotificationAudioOnGesture)
  window.removeEventListener('keydown', unlockNotificationAudioOnGesture)
  stopBackgroundTurnPoll()
})
const mobileRailRef = ref<HTMLElement | null>(null)
const mobileRailModalOpen = computed(() => mobileViewport.value && railOpen.value && !showMobileInbox.value)
let previousMobileRailFocus: HTMLElement | null = null
let releaseMobileRailInert: (() => void) | null = null

function clearMobileRailInert() {
  releaseMobileRailInert?.()
  releaseMobileRailInert = null
}

function setMobileRailSiblingsInert(rail: HTMLElement | null) {
  clearMobileRailInert()
  releaseMobileRailInert = acquireInertSiblings(rail, {
    stopAt: rail?.parentElement ?? null,
    exclude: el => el.classList.contains('agents-mobile-rail-backdrop'),
  })
}

function onMobileRailKeydown(event: KeyboardEvent) {
  if (!mobileRailModalOpen.value) return
  if (event.key === 'Tab') {
    trapTabInContainer(event, mobileRailRef.value)
    return
  }
  if (isEscapeDismissEvent(event)) {
    event.preventDefault()
    event.stopPropagation()
    railOpen.value = false
  }
}

watch(mobileRailModalOpen, async (open, prev) => {
  if (typeof document === 'undefined') return
  if (open && !prev) {
    previousMobileRailFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
    await nextTick()
    if (mobileRailModalOpen.value) {
      setMobileRailSiblingsInert(mobileRailRef.value)
      focusFirstInContainer(mobileRailRef.value)
    }
  } else if (!open && prev) {
    clearMobileRailInert()
    const target = previousMobileRailFocus
    previousMobileRailFocus = null
    restoreFocusTarget(target)
  }
})

onBeforeUnmount(() => {
  clearMobileRailInert()
})

watch(railOpen, open => {
  if (!open) {
    filterMenuOpen.value = false
    clearHoverCard()
    closeRowMenu()
    closeProjectMenu()
  }
})
watch(mobileViewport, mobile => {
  if (!mobile && !workspaceOpen.value) railOpen.value = true
})

const zeroStateRef = ref<InstanceType<typeof ThreadsZeroAgentsState> | null>(null)
const bootstrappingAgent = ref(false)
const bootstrapError = ref('')
const pendingBootstrapPrompt = ref('')
let bootstrapSeq = 0

watch(() => props.api.cluster, () => {
  bootstrapSeq += 1
  bootstrappingAgent.value = false
  bootstrapError.value = ''
  pendingBootstrapPrompt.value = ''
  pendingTitles.value = {}
})

async function sendFromZeroAgents(prompt: string): Promise<void> {
  if (!prompt || bootstrappingAgent.value) return
  const seq = ++bootstrapSeq
  const targetCluster = props.api.cluster
  const targetStore = props.store
  const isCurrent = () =>
    !unmounted && seq === bootstrapSeq && props.api.cluster === targetCluster && props.store === targetStore

  bootstrappingAgent.value = true
  bootstrapError.value = ''
  try {
    const name = await bootstrapWorkspaceAssistant(props.api, props.store)
    if (!isCurrent()) return
    composeAgent.value = name
    pendingBootstrapPrompt.value = prompt
  } catch (err) {
    if (isCurrent()) {
      bootstrapError.value = err instanceof Error ? err.message : 'Could not create Workspace Assistant.'
    }
  } finally {
    if (isCurrent()) bootstrappingAgent.value = false
  }
}

watch(
  [agentReadyToMount, chatRef, activeAgent, pendingBootstrapPrompt],
  ([ready, chat, currentAgent, prompt]) => {
    if (!ready || !chat || !currentAgent || !prompt) return
    pendingBootstrapPrompt.value = ''
    chat.sendPrompt(prompt)
  },
  { flush: 'post' },
)

function openAIModels(path = 'models', event?: MouseEvent): void {
  const target = { addon: 'ai', path }
  if (event) {
    followAddonTarget(props.api.ctx, target, event)
    return
  }
  props.api.ctx.navigateTo?.(target)
}

const workspaceOpen = ref(false)
const PROJECT_WORKBENCH_SLICES: SliceKey[] = ['toolConnections']
let stopProjectWorkbenchFollow: (() => void) | null = null
let projectWorkbenchFollowedStore: AppStore | null = null
function clearProjectWorkbenchFollow(): void {
  stopProjectWorkbenchFollow?.()
  stopProjectWorkbenchFollow = null
  projectWorkbenchFollowedStore = null
}
watch(
  [() => props.store, workspaceOpen, () => Boolean(activeProjectName.value)],
  ([store, open, hasProject]) => {
    const shouldFollow = Boolean(open && hasProject && store)
    if (projectWorkbenchFollowedStore && (!shouldFollow || projectWorkbenchFollowedStore !== store)) {
      clearProjectWorkbenchFollow()
    }
    if (shouldFollow && store && projectWorkbenchFollowedStore !== store) {
      projectWorkbenchFollowedStore = store
      void store.refreshAll?.(PROJECT_WORKBENCH_SLICES)
      stopProjectWorkbenchFollow = store.follow?.(PROJECT_WORKBENCH_SLICES) ?? null
    }
  },
  { immediate: true },
)
onBeforeUnmount(() => {
  clearProjectWorkbenchFollow()
})
const workbenchMaximized = ref(false)
const defaultBaseState = createDefaultAgentWorkbenchState()
const workbench = ref<AgentWorkbenchState>(defaultBaseState)
watch(pendingWorkbenchTab, tab => {
  if (tab !== 'code') return
  pendingWorkbenchTab.value = ''
  if (pendingProject.value) selectWorkbenchProject(pendingProject.value)
  workbench.value = activateAgentWorkbenchTab(enrichWorkbenchForProject(workbench.value, 'code'), 'code')
  workspaceOpen.value = true
}, { immediate: true })
const workbenchTab = computed(() => workbench.value.activeTabID)
const openSideQuestionTabs = computed(() => workbench.value.tabs.filter(isSideQuestionTab))
const openUIMockTabs = computed(() => workbench.value.tabs.filter(isUIMockTab))
const openSubagentTabs = computed(() => workbench.value.tabs.filter(isSubagentTab))
const openAttachmentTabs = computed(() => workbench.value.tabs.filter(isAttachmentTab))
const activeThreadUIMocks = ref<ToolUI[]>([])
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
const delegatedChildren = ref<SubagentChildEntry[]>([])
const delegatedLoading = ref(false)
const delegatedError = ref('')
const delegatedBusyRequestIds = ref<Set<string>>(new Set())
const delegatedInitialLoaded = ref(false)
const drilledChild = ref<SubagentChildEntry | null>(null)
const knownDelegatedGroupIDs = ref<Set<string>>(new Set())
const delegatedGroups = computed(() => groupSubagentChildren(delegatedChildren.value))
const canShowDelegatedDiff = computed(() => Boolean(activeSessionHasEdgeWorkspace.value && !activeProjectName.value))
const mergedPullRequests = computed(() => mergeDelegatedPullRequests(activeThreadPullRequests.value, delegatedGroups.value))
const displayedChatAgent = computed(() => drilledChild.value?.agentRef || activeAgent.value)
const displayedChatSessionID = computed(() => drilledChild.value?.sessionId || activeSessionID.value)
const displayedCodeAgent = computed(() => drilledChild.value?.agentRef || selectedEntry.value?.agentName || activeAgent.value)
const displayedCodeSessionID = computed(() => drilledChild.value?.sessionId || activeSessionID.value)
const drilledBreadcrumb = computed(() => {
  const child = drilledChild.value
  if (!child) return null
  const live = delegatedChildren.value.find(c => c.sessionId === child.sessionId) ?? child
  return {
    parentTitle: selectedEntry.value ? entryTitle(selectedEntry.value) : 'Main thread',
    role: live.subagent.role,
    agentRef: live.agentRef,
    stateLabel: workerStateLabel(live.subagent.workerState, live.activeTurnState),
    stateTone: workerStateTone(live.subagent.workerState, live.activeTurnState),
    noParentChat: live.subagent.contextMode === 'artifacts-only' || live.subagent.contextMode === 'none',
  }
})

let delegatedPollTimer: ReturnType<typeof setTimeout> | null = null
let delegatedFetchSeq = 0
let delegatedFetchInFlight = false
let delegatedPostTurnUntil = 0
let delegatedTurnEndedWhileHidden = false

function shouldPollDelegated(): boolean {
  if (unmounted || !activeAgent.value || !activeSessionID.value) return false
  if (delegatedGroups.value.some(g => !isTerminalGroupStatus(g.groupStatus))) return true
  const live = liveActiveTurn.value
  if (
    live
    && live.agent === activeAgent.value
    && live.id === activeSessionID.value
    && (live.activeTurnStatus === 'running' || live.activeTurnStatus === 'queued')
  ) {
    return true
  }
  return Date.now() < delegatedPostTurnUntil
}

function scheduleDelegatedPoll(): void {
  stopDelegatedPoll()
  if (!shouldPollDelegated()) return
  delegatedPollTimer = setTimeout(async () => {
    delegatedPollTimer = null
    if (unmounted) return
    if (typeof document === 'undefined' || document.visibilityState === 'visible') {
      await refreshDelegatedChildren()
    }
    if (!unmounted) scheduleDelegatedPoll()
  }, 3000)
}

async function refreshDelegatedChildren(opts: { autoOpenNew?: boolean } = {}): Promise<void> {
  const cluster = props.api.cluster
  const agentName = activeAgent.value
  const parentID = activeSessionID.value
  if (unmounted || !agentName || !parentID) {
    delegatedFetchSeq++
    delegatedFetchInFlight = false
    delegatedLoading.value = false
    delegatedInitialLoaded.value = false
    delegatedChildren.value = []
    delegatedError.value = ''
    return
  }
  if (opts.autoOpenNew === undefined && delegatedFetchInFlight) return
  const seq = ++delegatedFetchSeq
  delegatedFetchInFlight = true
  if (!delegatedChildren.value.length) delegatedLoading.value = true
  try {
    const items = await props.api.listSubagentChildren(agentName, parentID)
    if (unmounted || props.api.cluster !== cluster || seq !== delegatedFetchSeq || activeSessionID.value !== parentID || activeAgent.value !== agentName) return
    delegatedChildren.value = items
    delegatedError.value = ''
    const visibleGroups = groupSubagentChildren(items)
    if (drilledChild.value) {
      const updated = visibleGroups.flatMap(g => g.children).find(c => c.sessionId === drilledChild.value!.sessionId)
      drilledChild.value = updated ?? null
    }
    if (visibleGroups.length === 0 && workbench.value.tabs.some(tab => tab.kind === 'delegated')) {
      workbench.value = stripDelegatedWorkbenchTab(workbench.value)
    }
    const nextGroupIDs = new Set(visibleGroups.map(g => g.groupId).filter(Boolean))
    let sawNewGroup = false
    for (const gid of nextGroupIDs) {
      if (!knownDelegatedGroupIDs.value.has(gid)) {
        sawNewGroup = true
        knownDelegatedGroupIDs.value.add(gid)
      }
    }
    const allowAutoOpen = opts.autoOpenNew !== false && delegatedInitialLoaded.value
    delegatedInitialLoaded.value = true
    if (sawNewGroup && allowAutoOpen) {
      workbench.value = openAgentWorkbenchTab(workbench.value, 'delegated')
      if (!workspaceOpen.value) workspaceOpen.value = true
    }
  } catch (e) {
    if (unmounted || props.api.cluster !== cluster || seq !== delegatedFetchSeq || activeSessionID.value !== parentID || activeAgent.value !== agentName) return
    delegatedError.value = e instanceof Error ? e.message : 'Failed to load delegated workers.'
  } finally {
    if (seq === delegatedFetchSeq) {
      delegatedFetchInFlight = false
      delegatedLoading.value = false
    }
  }
}

function openDelegatedChild(child: SubagentChildEntry): void {
  drilledChild.value = child
  if (workbenchMaximized.value) workbenchMaximized.value = false
  if (mobileViewport.value || workspaceCompact.value) workspaceOpen.value = false
}

function openDelegatedChildDiff(child: SubagentChildEntry): void {
  drilledChild.value = child
  if (!canShowDelegatedDiff.value) return
  codeDiffOpenNonce.value++
  workbench.value = openAgentWorkbenchTab(workbench.value, 'code')
  if (!workspaceOpen.value) workspaceOpen.value = true
}

const delegatedBusyAction = ref(false)

async function invokeDelegatedAction(target: RunVerbTarget): Promise<void> {
  if (delegatedBusyAction.value) return
  const cluster = props.api.cluster
  const agentName = activeAgent.value
  const parentID = activeSessionID.value
  delegatedBusyAction.value = true
  try {
    await props.api.callVerbTarget(target)
    if (unmounted || props.api.cluster !== cluster || activeAgent.value !== agentName || activeSessionID.value !== parentID) return
    delegatedError.value = ''
    const verb = (target.verb ?? '').toLowerCase()
    if (verb === 'detach-thread' || verb.includes('detach')) {
      toast('ok', 'Detached from thread.')
    } else if (verb === 'cancel') {
      toast('ok', 'Stopped delegated group.')
    } else {
      toast('ok', 'Action completed.')
    }
    await refreshDelegatedChildren({ autoOpenNew: false })
    if (unmounted || props.api.cluster !== cluster || activeAgent.value !== agentName || activeSessionID.value !== parentID) return
    if (delegatedGroups.value.length === 0) {
      workbench.value = stripDelegatedWorkbenchTab(workbench.value)
    }
    if (drilledChild.value) {
      const stillVisible = delegatedGroups.value.some(g =>
        g.children.some(c => c.sessionId === drilledChild.value?.sessionId),
      )
      if (!stillVisible) drilledChild.value = null
    }
    scheduleDelegatedPoll()
  } catch (e) {
    const message = e instanceof Error ? e.message : 'Action failed.'
    if (!unmounted && props.api.cluster === cluster && activeAgent.value === agentName && activeSessionID.value === parentID) {
      delegatedError.value = message
    }
    toast('error', message)
  } finally {
    delegatedBusyAction.value = false
  }
}

async function respondDelegatedRequest(detail: { child: SubagentChildEntry; request: SubagentPendingRequest; approved?: boolean; answer?: string }): Promise<void> {
  const reqId = detail.request.id
  if (delegatedBusyRequestIds.value.has(reqId)) return
  const cluster = props.api.cluster
  const agentName = activeAgent.value
  const parentID = activeSessionID.value
  const nextBusy = new Set(delegatedBusyRequestIds.value)
  nextBusy.add(reqId)
  delegatedBusyRequestIds.value = nextBusy
  try {
    const input = detail.request.kind === 'input'
      ? { sessionID: detail.child.sessionId, requestID: reqId, answer: detail.answer ?? '' }
      : { sessionID: detail.child.sessionId, requestID: reqId, approved: Boolean(detail.approved) }
    await props.api.respond(detail.child.agentRef, input)
    if (!unmounted && props.api.cluster === cluster && activeAgent.value === agentName && activeSessionID.value === parentID) {
      await refreshDelegatedChildren({ autoOpenNew: false })
    }
  } catch (e) {
    if (!unmounted && props.api.cluster === cluster && activeAgent.value === agentName && activeSessionID.value === parentID) {
      delegatedError.value = e instanceof Error ? e.message : 'Failed to submit response.'
    }
  } finally {
    const doneBusy = new Set(delegatedBusyRequestIds.value)
    doneBusy.delete(reqId)
    delegatedBusyRequestIds.value = doneBusy
  }
}

function stopDelegatedPoll(): void {
  if (delegatedPollTimer) {
    clearTimeout(delegatedPollTimer)
    delegatedPollTimer = null
  }
}

function startDelegatedPoll(): void {
  scheduleDelegatedPoll()
}

function onDelegatedVisibilityChange(): void {
  if (unmounted || typeof document === 'undefined' || document.visibilityState !== 'visible') return
  if (!activeAgent.value || !activeSessionID.value) return
  if (delegatedTurnEndedWhileHidden || shouldPollDelegated() || delegatedGroups.value.length > 0) {
    delegatedTurnEndedWhileHidden = false
    void refreshDelegatedChildren().then(() => {
      if (!unmounted) scheduleDelegatedPoll()
    })
  }
}

watch(
  () => {
    const live = liveActiveTurn.value
    const status = live && live.agent === activeAgent.value && live.id === activeSessionID.value
      ? live.activeTurnStatus ?? ''
      : ''
    return [props.api.cluster, activeAgent.value, activeSessionID.value, status] as const
  },
  ([cluster, agent, sessionID, status], prev) => {
    const [prevCluster, prevAgent, prevSessionID, prevStatus] = prev ?? ['', '', '', '']
    const sameThread = cluster === prevCluster && agent === prevAgent && sessionID === prevSessionID
    if (status === 'running' || status === 'queued') {
      delegatedTurnEndedWhileHidden = false
      scheduleDelegatedPoll()
    } else if (sameThread && (prevStatus === 'running' || prevStatus === 'queued')) {
      delegatedPostTurnUntil = Date.now() + 12_000
      if (typeof document === 'undefined' || document.visibilityState === 'visible') {
        void refreshDelegatedChildren().then(() => {
          if (!unmounted) scheduleDelegatedPoll()
        })
      } else {
        delegatedTurnEndedWhileHidden = true
      }
    }
  },
)

onMounted(() => {
  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', onDelegatedVisibilityChange)
  }
  if (activeAgent.value && activeSessionID.value) {
    void refreshDelegatedChildren({ autoOpenNew: false }).then(() => {
      if (!unmounted) scheduleDelegatedPoll()
    })
  }
})
onBeforeUnmount(() => {
  delegatedFetchSeq++
  stopDelegatedPoll()
  if (typeof document !== 'undefined') {
    document.removeEventListener('visibilitychange', onDelegatedVisibilityChange)
  }
})
const activeThreadSideQuestions = computed(() => {
  const sid = activeSessionID.value
  const ag = activeAgent.value
  if (!sid || !ag) return []
  return sideQuestionEntries.value.filter(
    entry => entry.agentName === ag && sideQuestionParentID(entry.session) === sid,
  )
})
const activeSideQuestionCount = computed(() =>
  activeSessionID.value && activeAgent.value
    ? countAttachedSideQuestions(activeAgent.value, activeSessionID.value)
    : 0,
)
const activeChatVisibilityState = ref<{
  visibility: 'private' | 'shared'
  persisted: boolean
  ready: boolean
  sessionKey: string
  canShare: boolean
  busy: boolean
  createdBy: string
  hasAttachments: boolean
  error: string
  shareUrl: string
} | null>(null)
const activeChatVisibility = computed<'private' | 'shared'>(() =>
  activeChatVisibilityState.value?.visibility ?? 'private',
)
const activeSessionVisibility = computed<'private' | 'shared'>(() =>
  selectedEntry.value
    ? (selectedEntry.value.session.visibility === 'shared' ? 'shared' : 'private')
    : activeChatVisibility.value,
)
const workbenchVisible = computed(() => workspaceOpen.value && agentReadyToMount.value && Boolean(activeAgent.value))
const workspaceRef = ref<{ open: (trigger?: HTMLElement | null) => void; close: () => void } | null>(null)
const sideQuestionChatRefs = new Map<string, InstanceType<typeof AgentChat>>()
const sideQuestionPresenceByTab = ref<Record<string, { viewers: PresenceViewer[]; state: PresenceState }>>({})

function sideQuestionPresenceFor(tabID: string): { viewers: PresenceViewer[]; state: PresenceState } {
  return sideQuestionPresenceByTab.value[tabID] ?? { viewers: [], state: 'ready' }
}

function setSideQuestionPresence(tabID: string, payload: { viewers: PresenceViewer[]; state: PresenceState }): void {
  if (!workbench.value.tabs.some(t => t.id === tabID)) return
  sideQuestionPresenceByTab.value = {
    ...sideQuestionPresenceByTab.value,
    [tabID]: payload,
  }
}

function setSideQuestionChatRef(tabID: string, el: unknown): void {
  if (el && typeof el === 'object') {
    sideQuestionChatRefs.set(tabID, el as InstanceType<typeof AgentChat>)
  } else {
    sideQuestionChatRefs.delete(tabID)
    if (tabID in sideQuestionPresenceByTab.value) {
      const next = { ...sideQuestionPresenceByTab.value }
      delete next[tabID]
      sideQuestionPresenceByTab.value = next
    }
  }
}

watch([() => props.api.cluster, activeSessionID, activeAgent], ([nextCluster, nextSessionID, nextAgent], [prevCluster, prevSessionID, prevAgent]) => {
  if (nextCluster !== prevCluster || nextSessionID !== prevSessionID || nextAgent !== prevAgent) {
    delegatedFetchSeq++
    if (!workspaceOpen.value) {
      workbench.value = createDefaultAgentWorkbenchState()
    } else {
      workbench.value = stripSideQuestionTabs(workbench.value, nextSessionID || undefined)
      workbench.value = stripUIMockTabs(workbench.value, nextSessionID || undefined)
      workbench.value = stripSubagentTabs(workbench.value, nextSessionID || undefined)
      workbench.value = stripAttachmentTabs(workbench.value, nextSessionID || undefined)
      workbench.value = stripDelegatedWorkbenchTab(workbench.value)
    }
    drilledChild.value = null
    delegatedChildren.value = []
    delegatedInitialLoaded.value = false
    knownDelegatedGroupIDs.value = new Set()
    delegatedError.value = ''
    delegatedBusyRequestIds.value = new Set()
    delegatedFetchInFlight = false
    delegatedPostTurnUntil = 0
    delegatedTurnEndedWhileHidden = false
    stopDelegatedPoll()
    void refreshDelegatedChildren({ autoOpenNew: false }).then(() => {
      if (!unmounted) startDelegatedPoll()
    })
    activeThreadUIMocks.value = []
    activeThreadAttachments.value = nextCluster === prevCluster && nextSessionID
      ? activeThreadAttachments.value.filter(entry => entry.sessionID === nextSessionID && entry.agent === nextAgent)
      : []
    if (nextCluster !== prevCluster || prevSessionID || !nextSessionID || nextAgent !== prevAgent) {
      activeThreadSubagents.value = []
      activeThreadPullRequests.value = []
    }
  }
})

function onUIArtifactsChange(items: ToolUI[]): void {
  if (drilledChild.value) return
  activeThreadUIMocks.value = items
  if (!items.length) return
  const byID = new Map(items.map(item => [item.id, item]))
  let changed = false
  const nextTabs = workbench.value.tabs.map(tab => {
    if (tab.kind !== 'ui-mock' || !tab.uiMock) return tab
    const fresh = byID.get(tab.uiMock.uiId)
    if (!fresh || fresh.title === tab.title) return tab
    changed = true
    return { ...tab, title: fresh.title, uiMock: { ...tab.uiMock, title: fresh.title } }
  })
  if (changed) workbench.value = { ...workbench.value, tabs: nextTabs }
}

function openUIMock(ui: ToolUI): void {
  if (drilledChild.value) return
  const parentSessionId = activeSessionID.value
  if (!parentSessionId) return
  const existingIndex = activeThreadUIMocks.value.findIndex(item => item.id === ui.id)
  if (existingIndex < 0) {
    activeThreadUIMocks.value = [ui, ...activeThreadUIMocks.value]
  } else if (ui.seq >= activeThreadUIMocks.value[existingIndex].seq) {
    const next = [...activeThreadUIMocks.value]
    next[existingIndex] = ui
    activeThreadUIMocks.value = next
  }
  workbench.value = openUIMockTab(workbench.value, {
    parentSessionId,
    uiId: ui.id,
    title: ui.title,
  })
  workspaceOpen.value = true
}

function openUIMockByID(uiId: string): void {
  const match = activeThreadUIMocks.value.find(item => item.id === uiId)
  if (match) openUIMock(match)
}

function resolveUIMockForTab(tab: { uiMock?: { uiId: string } }): ToolUI | null {
  const id = tab.uiMock?.uiId
  if (!id) return null
  return activeThreadUIMocks.value.find(item => item.id === id) ?? null
}

function onSubagentsChange(items: SubagentCall[]): void {
  if (drilledChild.value) return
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
  if (drilledChild.value) return
  const agent = activeAgent.value
  const sid = activeSessionID.value
  activeThreadPullRequests.value = agent && sid && dismissingPRKeys.size
    ? items.filter(item => !dismissingPRKeys.has(`${agent}:${sid}:${item.key}`))
    : items
}

const dismissingPRKeys = new Set<string>()

async function dismissPullRequest(pr: TrackedPullRequest): Promise<void> {
  const agent = activeAgent.value
  const sid = activeSessionID.value
  if (!agent || !sid || drilledChild.value || pr.dismissible === false) return
  const token = `${agent}:${sid}:${pr.key}`
  if (dismissingPRKeys.has(token)) return
  dismissingPRKeys.add(token)
  const idx = activeThreadPullRequests.value.findIndex(item => item.key === pr.key)
  activeThreadPullRequests.value = activeThreadPullRequests.value.filter(item => item.key !== pr.key)
  try {
    await props.api.dismissSessionPullRequest(agent, sid, pr.key)
  } catch (error) {
    if (activeAgent.value === agent && activeSessionID.value === sid && !activeThreadPullRequests.value.some(item => item.key === pr.key)) {
      const next = [...activeThreadPullRequests.value]
      const insertAt = idx >= 0 ? Math.min(idx, next.length) : next.length
      next.splice(insertAt, 0, pr)
      activeThreadPullRequests.value = next
    }
    if (!unmounted) {
      toast('error', error instanceof Error ? `Could not remove pull request: ${error.message}` : 'Could not remove pull request.')
    }
  } finally {
    dismissingPRKeys.delete(token)
  }
}

function openSubagentByID(subagentID: string): void {
  if (drilledChild.value) return
  const parentSessionId = activeSessionID.value
  if (!parentSessionId) return
  const match = activeThreadSubagents.value.find(item => item.id === subagentID || item.conversationID === subagentID)
  if (!match) return
  workbench.value = openSubagentTab(workbench.value, {
    parentSessionId,
    subagentId: match.id,
    title: match.role,
  })
  workspaceOpen.value = true
}

function resolveSubagentForTab(tab: { subagent?: { subagentId: string } }): SubagentCall | null {
  const id = tab.subagent?.subagentId
  if (!id) return null
  return activeThreadSubagents.value.find(item => item.id === id) ?? null
}

function openAttachmentInWorkbench(payload: { receipt: AgentKitAttachmentReceipt; sessionID: string; agent: string }): void {
  if (drilledChild.value) return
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
  workbench.value = openAttachmentTab(workbench.value, {
    parentSessionId,
    attachmentId: payload.receipt.id,
    title: attachmentDisplayLabel(payload.receipt),
    filename: payload.receipt.filename,
  })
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

function buildMockAsApp(ui: ToolUI): void {
  drilledChild.value = null
  if (workbenchMaximized.value) workbenchMaximized.value = false
  if (mobileViewport.value || workspaceCompact.value) workspaceOpen.value = false
  void nextTick(() => {
    const chatHandle = chatRef.value as unknown as { setDraft?: (text: string) => void } | null
    chatHandle?.setDraft?.(
      `Build the "${ui.title}" interactive mock into a full Railgrid app project (call read_ui with id="${ui.id}" to inspect the exact HTML).`,
    )
  })
}

function openNewSideQuestion(initialPrompt = ''): void {
  const parentSessionId = activeSessionID.value
  const agentName = activeAgent.value
  if (!parentSessionId || !agentName) return
  const parentChat = drilledChild.value ? null : chatRef.value
  const parentItemSeq = parentChat?.latestItemSeq?.() || selectedEntry.value?.session.itemSeq || 0
  const initialModel = parentChat?.currentModel?.() || selectedEntry.value?.session.model || ''
  const initialReasoningEffortByModel = parentChat?.currentReasoningEffortByModel?.() || {}
  const cleanedPrompt = initialPrompt.trim()
  const nextState = openSideQuestionTab(workbench.value, {
    parentSessionId,
    parentItemSeq,
    ...(cleanedPrompt ? { initialPrompt: cleanedPrompt } : {}),
    ...(initialModel ? { initialModel } : {}),
    ...(Object.keys(initialReasoningEffortByModel).length ? { initialReasoningEffortByModel } : {}),
  })
  workbench.value = nextState
  workspaceOpen.value = true
  if (!cleanedPrompt) {
    const newTabID = nextState.activeTabID
    void nextTick(() => sideQuestionChatRefs.get(newTabID)?.focusComposer?.())
  }
}

function openSideQuestionWithQuote(quoteText: string): void {
  const cleaned = quoteText.trim()
  if (!cleaned) {
    openNewSideQuestion()
    return
  }
  const parentSessionId = activeSessionID.value
  const agentName = activeAgent.value
  if (!parentSessionId || !agentName) return
  const parentItemSeq = chatRef.value?.latestItemSeq?.() || selectedEntry.value?.session.itemSeq || 0
  const initialModel = chatRef.value?.currentModel?.() || selectedEntry.value?.session.model || ''
  const initialReasoningEffortByModel = chatRef.value?.currentReasoningEffortByModel?.() || {}
  const nextState = openSideQuestionTab(workbench.value, {
    parentSessionId,
    parentItemSeq,
    initialDraftParts: [
      { type: 'quote', text: cleaned },
      { type: 'text', text: ' ' },
    ],
    ...(initialModel ? { initialModel } : {}),
    ...(Object.keys(initialReasoningEffortByModel).length ? { initialReasoningEffortByModel } : {}),
  })
  workbench.value = nextState
  workspaceOpen.value = true
  const newTabID = nextState.activeTabID
  void nextTick(() => sideQuestionChatRefs.get(newTabID)?.focusComposer?.(true))
}

function reopenSideQuestion(sessionId: string): void {
  const parentSessionId = activeSessionID.value
  if (!parentSessionId || !sessionId) return
  const entry = activeThreadSideQuestions.value.find(item => item.session.id === sessionId)
  const parentItemSeq = typeof entry?.session.settings?.parentItemSeq === 'number'
    ? entry.session.settings.parentItemSeq
    : (selectedEntry.value?.session.itemSeq || 0)
  workbench.value = openSideQuestionTab(workbench.value, {
    parentSessionId,
    parentItemSeq,
    sessionId,
    title: entry ? entryTitle(entry) : 'Side Question',
  })
  workspaceOpen.value = true
}

function onSideQuestionSessionCreated(
  tabID: string,
  info: { id: string; title: string; agent: string; project: string; folder: string; visibility?: 'private' | 'shared' },
): void {
  if (!info.id) return
  const tab = workbench.value.tabs.find(t => t.id === tabID && isSideQuestionTab(t))
  const parentSessionId = tab?.sideQuestion?.parentSessionId || activeSessionID.value
  const parentItemSeq = tab?.sideQuestion?.parentItemSeq ?? 0
  workbench.value = bindSideQuestionTabSession(workbench.value, tabID, info.id, info.title)
  if (info.title && info.title !== 'New chat') {
    pendingTitles.value = { ...pendingTitles.value, [info.id]: info.title }
  }
  mobileComposeView.value = false
  const exists = sideQuestionEntries.value.some(e => e.session.id === info.id && e.agentName === info.agent)
  if (!exists && parentSessionId) {
    const now = new Date().toISOString()
    const agentObj = agentsList.value.find(a => a.metadata.name === info.agent)
    const agentDisplayName = agentObj?.spec.displayName?.trim() || info.agent
    const sqSession: Session = {
      id: info.id,
      createdBy: userKey.value,
      visibility: info.visibility ?? activeSessionVisibility.value,
      ...(info.title && info.title !== 'New chat' ? { title: info.title } : {}),
      settings: {
        kind: 'side-question',
        parentSessionId,
        parentItemSeq,
        ...(info.project.trim() ? { project: info.project.trim() } : {}),
      },
      eventSeq: 0,
      itemSeq: 0,
      createdAt: now,
      updatedAt: now,
    }
    sideQuestionEntries.value = [{ agentName: info.agent, agentDisplayName, session: sqSession }, ...sideQuestionEntries.value]
  }
  void loadAllThreads()
}

function onSideQuestionSessionChange(tabID: string, info: { id: string; title: string; provisional?: boolean }): void {
  if (!info.id) return
  if (!info.title || info.title === 'New chat') {
    if (!info.provisional) clearPendingTitle(info.id)
    return
  }
  workbench.value = updateSideQuestionTabTitle(workbench.value, tabID, info.title)
  if (info.provisional) {
    pendingTitles.value = { ...pendingTitles.value, [info.id]: info.title }
    return
  }
  clearPendingTitle(info.id)
  const idx = sideQuestionEntries.value.findIndex(e => e.session.id === info.id)
  if (idx >= 0) {
    const entry = sideQuestionEntries.value[idx]
    if (entry.session.title !== info.title) {
      sideQuestionEntries.value.splice(idx, 1, { ...entry, session: { ...entry.session, title: info.title } })
    }
  }
}

const sideQuestionActioningID = ref('')

function closeSideQuestionTabAndCollapse(tabID: string): void {
  workbench.value = closeAgentWorkbenchTab(workbench.value, tabID)
  if (workbench.value.tabs.length === 1 && workbench.value.tabs[0]?.id === 'launcher') {
    workspaceOpen.value = false
    workbenchMaximized.value = false
  }
}

async function continueSideQuestionAsConversation(tab: AgentWorkbenchTabDescriptor): Promise<void> {
  const sessionId = tab.sideQuestion?.sessionId?.trim() || ''
  const agentName = activeAgent.value
  const cluster = props.api.cluster
  if (!sessionId || !agentName || sideQuestionActioningID.value) return
  const existing = [...sideQuestionEntries.value, ...archivedSideQuestionEntries.value].find(
    e => e.session.id === sessionId && e.agentName === agentName,
  )
  sideQuestionActioningID.value = tab.id
  try {
    let baseSettings = existing?.session.settings
    if (typeof props.api.snapshot === 'function') {
      const snap = await props.api.snapshot(agentName, { sessionID: sessionId, limit: 1 })
      if (unmounted || props.api.cluster !== cluster) return
      if (snap?.session) baseSettings = snap.session.settings
    }
    const nextSettings = buildPromoteSideQuestionSettings(baseSettings)
    const updated = await props.api.editSession(agentName, { sessionID: sessionId, settings: nextSettings })
    if (unmounted || props.api.cluster !== cluster) return
    if (updated.title?.trim()) clearPendingTitle(sessionId)
    syncSessionProjectFromServer(cluster, agentName, updated)
    sideQuestionEntries.value = sideQuestionEntries.value.filter(
      e => !(e.session.id === sessionId && e.agentName === agentName),
    )
    archivedSideQuestionEntries.value = archivedSideQuestionEntries.value.filter(
      e => !(e.session.id === sessionId && e.agentName === agentName),
    )
    const agentDisplayName = existing?.agentDisplayName
      || agentsList.value.find(a => a.metadata.name === agentName)?.spec.displayName?.trim()
      || agentName
    const promoted: AggregateThread = {
      agentName,
      agentDisplayName,
      session: existing ? mergeSessionMonotonic(existing.session, updated, { replaceActiveTurn: true }) : updated,
    }
    if (updated.archived) {
      settledEntries.value = sortByUpdatedDesc([
        promoted,
        ...settledEntries.value.filter(e => !(e.session.id === sessionId && e.agentName === agentName)),
      ])
    } else {
      activeEntries.value = sortByUpdatedDesc([
        promoted,
        ...activeEntries.value.filter(e => !(e.session.id === sessionId && e.agentName === agentName)),
      ])
    }
    closeSideQuestionTabAndCollapse(tab.id)
    sessionProjectName.value = resolveSessionProject(cluster, agentName, updated) || ''
    emit('navigate', { kind: 'threads', agent: agentName, threadID: sessionId })
    toast('ok', 'Continued as a conversation.')
    void loadAllThreads()
  } catch (error) {
    if (!unmounted && props.api.cluster === cluster) {
      toast('error', `Could not continue as conversation: ${(error as Error).message}`)
    }
  } finally {
    if (sideQuestionActioningID.value === tab.id) sideQuestionActioningID.value = ''
  }
}

async function deleteSideQuestion(tab: AgentWorkbenchTabDescriptor): Promise<void> {
  if (sideQuestionActioningID.value) return
  const sessionId = tab.sideQuestion?.sessionId?.trim() || ''
  const agentName = activeAgent.value
  const cluster = props.api.cluster
  if (!sessionId || !agentName) {
    closeSideQuestionTabAndCollapse(tab.id)
    return
  }
  const existing = [...sideQuestionEntries.value, ...archivedSideQuestionEntries.value].find(
    e => e.session.id === sessionId && e.agentName === agentName,
  )
  const liveRunning = sideQuestionChatRefs.get(tab.id)?.hasActiveTurn?.() ?? false
  if (liveRunning || (existing && isEntryRunning(existing))) {
    toast('info', 'Stop the running turn before deleting this side question.')
    return
  }
  const ok = await confirmDialog({
    title: 'Delete this side question?',
    message: 'The side question transcript will be permanently removed.',
    danger: true,
    confirmLabel: 'Delete',
  })
  if (!ok || unmounted || props.api.cluster !== cluster) return
  sideQuestionActioningID.value = tab.id
  try {
    await props.api.discardSession(agentName, sessionId)
    if (unmounted || props.api.cluster !== cluster) return
    invalidateCachedThread(props.api.cluster, agentName, sessionId)
    clearPendingTitle(sessionId)
    sideQuestionEntries.value = sideQuestionEntries.value.filter(
      e => !(e.session.id === sessionId && e.agentName === agentName),
    )
    archivedSideQuestionEntries.value = archivedSideQuestionEntries.value.filter(
      e => !(e.session.id === sessionId && e.agentName === agentName),
    )
    closeSideQuestionTabAndCollapse(tab.id)
    toast('ok', 'Side question deleted.')
  } catch (error) {
    if (!unmounted && props.api.cluster === cluster) {
      toast('error', error instanceof ApiError && error.code === 'turn_active'
        ? 'Stop the running turn before deleting this side question.'
        : `Could not delete side question: ${(error as Error).message}`)
    }
  } finally {
    if (sideQuestionActioningID.value === tab.id) sideQuestionActioningID.value = ''
  }
}

watch(workspaceOpen, open => {
  if (!open) workbenchMaximized.value = false
})

watch(workbenchVisible, visible => {
  if (visible && narrowViewport.value) {
    railOpen.value = false
  }
}, { immediate: true })

const activeSessionEdgeWorkspace = computed<EdgeWorkspaceSetting | null>(() => {
  const raw = (selectedEntry.value?.session.settings as Record<string, unknown> | undefined)?.edgeWorkspace
  if (!raw || typeof raw !== 'object') return null
  const ew = raw as EdgeWorkspaceSetting
  if (!ew.primaryFolderId && !ew.folderSetId) return null
  return ew
})
const activeSessionHasEdgeWorkspace = computed(() => Boolean(activeSessionEdgeWorkspace.value))
const activeLocalProjectOverview = computed(() => {
  const entry = selectedEntry.value
  const ew = activeSessionEdgeWorkspace.value
  if (!entry || !ew) return null
  const identity = localProjectIdentityForSession(entry, agentsList.value, workspaceLocalProjects.value)
  const lp = identity
    ? workspaceLocalProjects.value.find(p => p.key === identity.key) ?? null
    : null
  const agentObj = agentsList.value.find(a => a.metadata.name === entry.agentName)
  const edgeKind = lp?.edgeKind || agentObj?.spec.runtime?.harness?.edgeRef?.kind || 'LinuxServer'
  const edgeName = identity?.edgeName || edgeNameForAgent(agentObj) || ''
  const isExternal = Boolean(ew.externalWorktreePaths && Object.keys(ew.externalWorktreePaths).length)
  const mode: 'worktree' | 'direct' | 'external' = isExternal
    ? 'external'
    : (ew.mode === 'direct' ? 'direct' : 'worktree')
  const folderIds = [ew.primaryFolderId, ...(ew.additionalFolderIds ?? [])].filter((id): id is string => Boolean(id))
  const edgeObj = edgesList.value.find(e => e.metadata.name === edgeName)
  const folders = folderIds.map(id => {
    const spec = edgeObj?.spec?.folders?.find(f => f.id === id)
    const status = edgeObj?.status?.folders?.find(f => f.id === id)
    return {
      id,
      label: spec?.displayName?.trim() || id,
      branch: ew.baseRefs?.[id] || status?.currentBranch,
    }
  })
  const primaryBranch = ew.baseRef || (ew.primaryFolderId ? folders.find(f => f.id === ew.primaryFolderId)?.branch : undefined)
  return {
    displayName: identity?.displayName || ew.primaryFolderId || ew.folderSetId || 'Local project',
    edgeName,
    edgeKind,
    mode,
    branch: primaryBranch,
    folders,
    localProject: lp,
  }
})
const changesRefreshToken = ref(0)

watch([activeProjectName, activeSessionHasEdgeWorkspace], ([nextProj, hasEdge], prev) => {
  const [prevProj, prevHasEdge] = prev ?? ['', false]
  if (nextProj) {
    if (prevProj && nextProj !== prevProj && !workspaceOpen.value) {
      workbench.value = stripProjectWorkbenchTabs(workbench.value, { keepEdgeWorkspaceTabs: false })
    } else if (prevHasEdge && !prevProj && !workspaceOpen.value) {
      workbench.value = stripEdgeWorkspaceTabs(workbench.value, { keepProjectTabs: false })
    }
    return
  }
  if (hasEdge) {
    if (prevProj) {
      workbench.value = stripProjectWorkbenchTabs(workbench.value, { keepEdgeWorkspaceTabs: true })
    }
    return
  }
  if (prevProj) {
    workbench.value = stripProjectWorkbenchTabs(workbench.value, { keepEdgeWorkspaceTabs: false })
  } else if (prevHasEdge) {
    workbench.value = stripEdgeWorkspaceTabs(workbench.value, { keepProjectTabs: false })
  }
})

function toggleWorkbench(event: MouseEvent): void {
  const trigger = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
  if (workspaceOpen.value) {
    workbenchMaximized.value = false
    workspaceRef.value?.close()
    workspaceOpen.value = false
    return
  }
  workspaceRef.value?.open(trigger)
  workspaceOpen.value = true
}

function toggleWorkbenchMaximize(): void {
  if (!workbenchVisible.value) return
  workbenchMaximized.value = !workbenchMaximized.value
}

function selectWorkbenchTab(tab: WorkbenchTab): void {
  if (tab !== 'launcher') previousWorkbenchTabBeforeLauncher.value = null
  else if (workbench.value.activeTabID !== 'launcher') previousWorkbenchTabBeforeLauncher.value = workbench.value.activeTabID
  workbench.value = activateAgentWorkbenchTab(workbench.value, tab)
  workspaceOpen.value = true
  if (tab.startsWith('side-question:')) {
    void nextTick(() => sideQuestionChatRefs.get(tab)?.focusComposer?.())
  }
}

function closeWorkbenchTab(tab: WorkbenchTab): void {
  if (tab === 'launcher' || tab === previousWorkbenchTabBeforeLauncher.value) {
    previousWorkbenchTabBeforeLauncher.value = null
  }
  workbench.value = closeAgentWorkbenchTab(workbench.value, tab)
}

function reorderWorkbenchTabs(draggedTab: WorkbenchTab, targetTab: WorkbenchTab, placement: AgentWorkbenchTabDropPlacement): void {
  workbench.value = reorderAgentWorkbenchTab(workbench.value, draggedTab, targetTab, placement)
}

const previousWorkbenchTabBeforeLauncher = ref<WorkbenchTab | null>(null)

watch([activeProjectName, activeSessionID], () => {
  previousWorkbenchTabBeforeLauncher.value = null
})

function closeWorkbench(): void {
  workbenchMaximized.value = false
  workspaceRef.value?.close()
  workspaceOpen.value = false
}

function openWorkbenchLauncherTab(): void {
  if (workbench.value.activeTabID !== 'launcher') {
    previousWorkbenchTabBeforeLauncher.value = workbench.value.activeTabID
  }
  workspaceOpen.value = true
  workbench.value = openAgentWorkbenchLauncher(workbench.value)
}

function selectWorkbenchLauncherTab(tab: AgentWorkbenchBuiltInTab): void {
  previousWorkbenchTabBeforeLauncher.value = null
  workbench.value = selectAgentWorkbenchLauncherTab(workbench.value, tab)
  workspaceOpen.value = true
}

function selectWorkbenchLauncherExistingTab(tab: WorkbenchTab): void {
  previousWorkbenchTabBeforeLauncher.value = null
  workbench.value = selectAgentWorkbenchLauncherExistingTab(workbench.value, tab)
  workspaceOpen.value = true
  if (tab.startsWith('side-question:')) {
    void nextTick(() => sideQuestionChatRefs.get(tab)?.focusComposer?.())
  }
}

function dismissWorkbenchLauncher(): void {
  const previousTab = previousWorkbenchTabBeforeLauncher.value ?? undefined
  previousWorkbenchTabBeforeLauncher.value = null
  if (workbench.value.tabs.some(tab => tab.id !== 'launcher')) {
    workbench.value = dismissAgentWorkbenchLauncher(workbench.value, previousTab)
    return
  }
  if (workbenchMaximized.value) {
    workbenchMaximized.value = false
    return
  }
  workspaceRef.value?.close()
  workspaceOpen.value = false
}

// ---- AgentChat integration --------------------------------------------------

const { readiness, rearm: rearmReadiness } = useAgentReadiness(() => props.store, () => props.api, () => displayedChatAgent.value)
const chatMountKey = computed(() => `${props.api.cluster}:${displayedChatAgent.value}`)

function currentThreadReturnPath(): string {
  if (!activeAgent.value) return ''
  return `/addons/agents/${pathFor({ kind: 'threads', agent: activeAgent.value, threadID: activeSessionID.value || undefined })}`
}

function navigateWithThreadReturn(route: Route, mode?: NavMode): void {
  const returnPath = currentThreadReturnPath()
  if (returnPath && typeof props.api.ctx.navigateTo === 'function') {
    const subPath = pathFor(route)
    const sep = subPath.includes('?') ? '&' : '?'
    const navigated = props.api.ctx.navigateTo(
      { addon: 'agents', path: `${subPath}${sep}fromThread=${encodeURIComponent(returnPath)}` },
      mode === 'replace' ? { replace: true } : undefined,
    )
    if (navigated !== false) return
  }
  emit('navigate', route, mode)
}

function openAgentConfigFromWorkbench(tab: AgentBuiltInTab = 'config'): void {
  if (!activeAgent.value) return
  navigateWithThreadReturn({ kind: 'agent', name: activeAgent.value, tab })
}

function handleChatNavigate(route: Route, mode?: NavMode): void {
  if (route.kind === 'agent' && route.tab === 'chat') {
    if (route.threadID) {
      emit('navigate', { kind: 'threads', agent: route.name, threadID: route.threadID }, mode)
    } else {
      emit('navigate', { kind: 'threads' }, mode)
    }
    return
  }
  if (route.kind === 'run') {
    const targetAgent = displayedChatAgent.value || activeAgent.value
    if (targetAgent) {
      navigateWithThreadReturn({ kind: 'agent', name: targetAgent, tab: 'runs', runID: route.id }, mode)
    } else {
      navigateWithThreadReturn(route, mode)
    }
    return
  }
  if (route.kind === 'agent' && route.tab !== 'chat') {
    if (isProjectWorkbenchTab(route.tab)) {
      if (route.name !== activeAgent.value || !activeProjectName.value) return
      workbench.value = openAgentWorkbenchTab(workbench.value, route.tab)
      workspaceOpen.value = true
      return
    }
    navigateWithThreadReturn(route, mode)
    return
  }
  emit('navigate', route, mode)
}

function onSessionChange(info: { id: string; title: string; provisional?: boolean }): void {
  if (!info.id) return
  if (info.id === activeSessionID.value) {
    activeChatTitle.value = info.title && info.title !== 'New chat' ? info.title : ''
  }
  if (!info.title || info.title === 'New chat') {
    if (!info.provisional) clearPendingTitle(info.id)
    return
  }
  if (info.provisional) {
    pendingTitles.value = { ...pendingTitles.value, [info.id]: info.title }
    return
  }
  clearPendingTitle(info.id)
  const existingIdx = activeEntries.value.findIndex(e => e.session.id === info.id)
  const settledIdx = existingIdx < 0 ? settledEntries.value.findIndex(e => e.session.id === info.id) : -1
  if (existingIdx < 0 && settledIdx < 0) return
  const list = existingIdx >= 0 ? activeEntries.value : settledEntries.value
  const idx = existingIdx >= 0 ? existingIdx : settledIdx
  const entry = list[idx]
  if (entry && entry.session.title !== info.title) {
    list.splice(idx, 1, { ...entry, session: { ...entry.session, title: info.title } })
  }
}

function onSessionTurnChange(info: { id: string; agent: string; activeTurnID?: string; activeTurnStatus?: TurnStatus; activeRequestKind?: RequestKind }): void {
  if (drilledChild.value) return
  if (!info.id || !info.agent) return
  const prevLive = liveActiveTurn.value
  const matchesLive = prevLive?.id === info.id && prevLive?.agent === info.agent
  const existingIdx = activeEntries.value.findIndex(e => e.session.id === info.id && e.agentName === info.agent)
  const settledIdx = existingIdx < 0
    ? settledEntries.value.findIndex(e => e.session.id === info.id && e.agentName === info.agent)
    : -1
  const list = existingIdx >= 0 ? activeEntries.value : settledIdx >= 0 ? settledEntries.value : null
  const idx = existingIdx >= 0 ? existingIdx : settledIdx
  const entry = list && idx >= 0 ? list[idx] : undefined
  const wasRunning = matchesLive
    ? (prevLive?.activeTurnStatus === 'running' || prevLive?.activeTurnStatus === 'queued')
    : (entry ? isEntryRunning(entry) : false)
  const nextRequestKind = info.activeTurnStatus === 'waiting' ? info.activeRequestKind : undefined
  const nowRunning = info.activeTurnStatus === 'running' || info.activeTurnStatus === 'queued'
  const prevTurnID = wasRunning && !nowRunning
    ? (matchesLive ? prevLive?.activeTurnID : undefined) || entry?.session.activeTurnID
    : undefined
  liveActiveTurn.value = { ...info, activeRequestKind: nextRequestKind }
  if (list && entry && (entry.session.activeTurnID !== info.activeTurnID || entry.session.activeTurnStatus !== info.activeTurnStatus || entry.session.activeRequestKind !== nextRequestKind)) {
    list.splice(idx, 1, {
      ...entry,
      session: {
        ...entry.session,
        activeTurnID: info.activeTurnID,
        activeTurnStatus: info.activeTurnStatus,
        activeRequestKind: nextRequestKind,
      },
    })
  }
  if (wasRunning && !nowRunning) {
    const reload = loadAllThreads()
    if (prevTurnID && agentsList.value.length > 0) {
      const key = threadKey(info.agent, info.id)
      liveTurnByKey.set(key, {
        turnId: undefined,
        status: undefined,
        requestKind: undefined,
        clearedTurnId: prevTurnID,
        seq: ++turnStatusSeq,
      })
    }
    void reload
  }
}

function onSessionCreated(info: { id: string; title: string; agent: string; project: string; folder: string; visibility?: 'private' | 'shared'; createdBy?: string; edgeWorkspace?: EdgeWorkspaceSetting }): void {
  if (!info.id) return
  const exists = activeEntries.value.some(e => e.session.id === info.id && e.agentName === info.agent)
    || settledEntries.value.some(e => e.session.id === info.id && e.agentName === info.agent)
  const project = info.project.trim()
  const folder = info.folder.trim()
  if (project) syncSessionProjectFromServer(props.api.cluster, info.agent, { id: info.id, settings: { project } })
  if (folder) setSessionFolderCache(props.api.cluster, info.agent, info.id, folder)
  pendingProject.value = ''
  pendingFolder.value = ''
  if (info.title && info.title !== 'New chat') {
    pendingTitles.value = { ...pendingTitles.value, [info.id]: info.title }
  }
  mobileComposeView.value = false
  if (!exists) {
    const now = new Date().toISOString()
    const initialSettings: Record<string, unknown> = {}
    if (project) initialSettings.project = project
    if (folder) initialSettings.folder = folder
    if (info.edgeWorkspace) initialSettings.edgeWorkspace = info.edgeWorkspace
    const agentObj = agentsList.value.find(a => a.metadata.name === info.agent)
    const agentDisplayName = agentObj?.spec.displayName?.trim() || info.agent
    const optimisticSession: Session = {
      id: info.id,
      createdBy: info.createdBy || userKey.value,
      visibility: info.visibility ?? (project ? 'shared' : 'private'),
      ...(Object.keys(initialSettings).length ? { settings: initialSettings } : {}),
      eventSeq: 0,
      itemSeq: 0,
      createdAt: now,
      updatedAt: now,
    }
    activeEntries.value = [
      { agentName: info.agent, agentDisplayName, session: optimisticSession },
      ...activeEntries.value,
    ]
  }
  void loadAllThreads()
}

function onSessionUpdated(info: { agent: string; session: Session }): void {
  const { agent: agentName, session: updated } = info
  if (!agentName || !updated.id) return
  if (drilledChild.value || isHiddenChildSession(updated)) return
  if (updated.id === activeSessionID.value && updated.title?.trim()) {
    activeChatTitle.value = updated.title.trim()
  }
  const prevEntry = activeEntries.value.find(e => e.session.id === updated.id && e.agentName === agentName)
    ?? settledEntries.value.find(e => e.session.id === updated.id && e.agentName === agentName)
  if (updated.id === activeSessionID.value && agentName === activeAgent.value) {
    sessionProjectName.value = resolveSessionProject(props.api.cluster, agentName, updated) || ''
    sessionProjects.value = touchedProjectsFromSession(updated)
    sessionProjectsSynced.value = true
  }
  const promotedToShared = updated.visibility === 'shared' && prevEntry?.session.visibility !== 'shared'
  replaceEntryRecord(agentName, updated)
  if (promotedToShared) {
    promoteAttachedSideQuestionsLocally(agentName, updated.id)
    void loadAllThreads()
  }
}

watch(() => props.threadId, id => {
  mobileDetailsOpen.value = false
  activeChatTitle.value = ''
  if (!id) return
  mobileComposeView.value = false
  const exists = activeEntries.value.some(e => e.session.id === id) || settledEntries.value.some(e => e.session.id === id)
  if (!exists) void loadAllThreads()
})

watch([() => activeAgent.value, () => activeSessionID.value], ([agent, sessionID]) => {
  const live = liveActiveTurn.value
  if (live && (live.agent !== agent || live.id !== sessionID)) {
    liveActiveTurn.value = null
  }
})

function onSessionProject(projectName: string): void {
  if (drilledChild.value) return
  sessionProjectName.value = projectName.trim()
}

function onSessionProjects(projects: string[]): void {
  if (drilledChild.value) return
  sessionProjects.value = normalizeProjectList(projects)
  sessionProjectsSynced.value = true
}

function onProjectBound(projectName: string): void {
  if (drilledChild.value) return
  pendingProject.value = ''
  anchoredProjectName.value = projectName
  sessionProjectName.value = projectName
  if (projectName && !props.store.project(projectName)) void props.store.refresh('projects')
  if (activeSessionID.value && !activeEntries.value.some(e => e.session.id === activeSessionID.value)) {
    void loadAllThreads()
  }
}

function onProjectUpdated(_projectName: string): void {
  projectRefreshTick.value++
}

function onProjectTemplateChanged(_templateName: string): void {
  void props.store.refresh('projects')
  projectRefreshTick.value++
}

function selectWorkbenchProject(projectName: string): void {
  const clean = projectName.trim()
  if (!clean) return
  anchoredProjectName.value = clean
  if (!props.store.project(clean)) {
    void props.store.refresh('projects')
  }
}

function openSkillsRoute(skillID?: string): void {
  const targetAgent = displayedChatAgent.value || activeAgent.value
  if (!targetAgent) return
  navigateWithThreadReturn({ kind: 'agent', name: targetAgent, tab: 'skills', ...(skillID ? { skillID } : {}) })
}

function openLocalCodeTab(): void {
  if (!activeSessionHasEdgeWorkspace.value) return
  workbench.value = openAgentWorkbenchTab(workbench.value, 'code')
  workspaceOpen.value = true
}

function edgeKindPathSegment(kind: string): string {
  if (kind === 'MacOSServer') return 'mac'
  if (kind === 'WindowsServer') return 'windows'
  if (kind === 'KubernetesCluster') return 'kubernetes'
  return 'server'
}

function openActiveEdgeDetail(event: MouseEvent): void {
  const info = activeLocalProjectOverview.value
  if (!info?.edgeName) return
  followAddonTarget(props.api.ctx, {
    addon: 'edges',
    path: `${edgeKindPathSegment(info.edgeKind)}/${encodeURIComponent(info.edgeName)}`,
  }, event)
}

function startThreadInActiveLocalProject(): void {
  const lp = activeLocalProjectOverview.value?.localProject
  if (lp) startNewLocalProjectThread(lp)
}

function openFileInWorkbench(target: FileLinkTarget): void {
  if (!target.path) return
  if (activeProjectName.value) {
    workbench.value = activateAgentWorkbenchTab(enrichWorkbenchForProject(workbench.value, 'code'), 'code')
    workspaceOpen.value = true
    codeFileOpenRequest.value = { nonce: ++codeFileOpenNonce, ...target }
    return
  }
  if (activeSessionHasEdgeWorkspace.value && activeSessionID.value) {
    workbench.value = activateAgentWorkbenchTab(enrichWorkbenchForEdgeWorkspace(workbench.value, 'code'), 'code')
    workspaceOpen.value = true
    codeFileOpenRequest.value = { nonce: ++codeFileOpenNonce, ...target }
  }
}

watch([activeSessionID, activeProjectName], () => {
  codeFileOpenRequest.value = null
})

function openProjectInWorkbench(projectName: string): void {
  if (drilledChild.value) return
  const clean = projectName.trim()
  if (!clean) return
  selectWorkbenchProject(clean)
  workbench.value = activateAgentWorkbenchTab(enrichWorkbenchForProject(workbench.value, 'preview'), 'preview')
  workspaceOpen.value = true
}

function onImportedProject(projectName: string): void {
  if (drilledChild.value) return
  const clean = projectName.trim()
  if (!clean) return
  pendingProject.value = clean
  anchoredProjectName.value = clean
  pendingEdgePreset.value = null
  selectWorkbenchProject(clean)
  workbench.value = activateAgentWorkbenchTab(enrichWorkbenchForProject(workbench.value, 'code'), 'code')
  workspaceOpen.value = true
}

function stripProjectFromEntries(targetID: string, agentName: string, removedProject = ''): void {
  const patch = (list: AggregateThread[]) => {
    const idx = list.findIndex(e => e.session.id === targetID && e.agentName === agentName)
    if (idx < 0) return
    const nextSettings: Record<string, unknown> = { ...(list[idx].session.settings ?? {}) }
    nextSettings.projectUnlinked = true
    delete nextSettings.project
    delete nextSettings.projects
    if (removedProject && Array.isArray(nextSettings.touchedProjects)) {
      const remaining = normalizeProjectList(nextSettings.touchedProjects).filter(p => p !== removedProject)
      if (remaining.length) nextSettings.touchedProjects = remaining
      else delete nextSettings.touchedProjects
    }
    list.splice(idx, 1, {
      ...list[idx],
      session: { ...list[idx].session, settings: nextSettings },
    })
  }
  patch(activeEntries.value)
  patch(settledEntries.value)
}

async function persistParentSessionProjectDirect(agentName: string, sessionID: string, removedProject = ''): Promise<void> {
  const cluster = props.api.cluster
  const entry = activeEntries.value.find(e => e.session.id === sessionID && e.agentName === agentName)
    ?? settledEntries.value.find(e => e.session.id === sessionID && e.agentName === agentName)
  const base = entry?.session.settings && typeof entry.session.settings === 'object' && !Array.isArray(entry.session.settings)
    ? { ...(entry.session.settings as Record<string, unknown>) }
    : {}
  delete base.project
  delete base.projects
  if (removedProject && Array.isArray(base.touchedProjects)) {
    const remaining = normalizeProjectList(base.touchedProjects).filter(p => p !== removedProject)
    if (remaining.length) base.touchedProjects = remaining
    else delete base.touchedProjects
  }
  base.projectUnlinked = true
  setSessionProjectCache(cluster, agentName, sessionID, null)
  const updated = await props.api.editSession(agentName, { sessionID, settings: base })
  if (props.api.cluster === cluster) {
    settleSessionUnlinkCache(cluster, agentName, sessionID)
    replaceEntryRecord(agentName, updated, { replaceActiveTurn: true })
  }
}

async function unlinkActiveProject(): Promise<void> {
  const targetID = activeSessionID.value
  const agentName = activeAgent.value
  const currentActive = activeProjectName.value
  const home = activeHomeProject.value
  if (currentActive && currentActive !== home) {
    anchoredProjectName.value = ''
    return
  }
  pendingProject.value = ''
  anchoredProjectName.value = ''
  sessionProjectName.value = ''
  if (home) {
    sessionProjects.value = sessionProjects.value.filter(name => name !== home)
    sessionProjectsSynced.value = true
  }
  if (targetID) {
    loadSerial += 1
    stripProjectFromEntries(targetID, agentName, home)
    if (drilledChild.value) {
      await persistParentSessionProjectDirect(agentName, targetID, home)
    } else {
      await chatRef.value?.setSessionProject(null)
    }
    void loadAllThreads()
  }
}

async function handleProjectDeleted(): Promise<void> {
  void props.store.refresh('projects')
  await unlinkActiveProject()
}

function isEntryRunning(entry: AggregateThread): boolean {
  const live = liveActiveTurn.value
  const status = live && live.agent === entry.agentName && live.id === entry.session.id
    ? live.activeTurnStatus
    : entry.session.activeTurnStatus
  return status === 'running' || status === 'queued'
}

function isEntryBlockedOnQuestion(entry: AggregateThread): boolean {
  const live = liveActiveTurn.value
  const isLive = Boolean(live && live.agent === entry.agentName && live.id === entry.session.id)
  const status = isLive ? live?.activeTurnStatus : entry.session.activeTurnStatus
  const requestKind = isLive ? live?.activeRequestKind : entry.session.activeRequestKind
  return isWaitingOnQuestion(status, requestKind)
}

function isTurnStatusActive(status?: TurnStatus): boolean {
  return status === 'running' || status === 'queued' || status === 'waiting'
}

function isEntryRunningOrWaiting(entry: AggregateThread): boolean {
  return isTurnStatusActive(entry.session.activeTurnStatus)
}

function unlockNotificationAudioOnGesture(): void {
  if (notificationSoundEnabled.value) {
    primeNotificationAudio()
  }
}

function toggleNotificationSound(): void {
  if (!notificationSoundSupported) {
    toast('info', 'This browser does not support audio chimes.')
    return
  }
  const next = !notificationSoundEnabled.value
  notificationSoundEnabled.value = next
  writeNotificationSoundEnabled(next)
  if (next) {
    primeNotificationAudio()
    playThreadNotificationSound('completed')
    toast('ok', 'Notification sound enabled.')
  } else {
    toast('ok', 'Notification sound muted.')
  }
}

function handleThreadNotification(rawEvent: ThreadNotificationEvent): void {
  const dedupeKey = threadNotificationDedupeKey(rawEvent)
  if (notifiedEventKeys.has(dedupeKey)) return
  const documentHidden = typeof document !== 'undefined' ? Boolean(document.hidden) : false
  const documentHasFocus = typeof document !== 'undefined' && typeof document.hasFocus === 'function'
    ? document.hasFocus()
    : true
  const activeSideQuestionOpen = Boolean(
    rawEvent.sideQuestion
    && rawEvent.agentName === activeAgent.value
    && workbenchVisible.value
    && openSideQuestionTabs.value.some(t => t.id === workbenchTab.value && t.sideQuestion?.sessionId === rawEvent.sessionId),
  )
  if (!shouldPlayThreadNotificationSound({
    enabled: notificationSoundEnabled.value,
    documentHidden,
    documentHasFocus,
    activeAgent: activeAgent.value,
    activeSessionId: activeSessionID.value,
    activeSideQuestionOpen,
    event: rawEvent,
  })) {
    return
  }
  if (notifiedEventKeys.size >= 500) {
    const oldest = notifiedEventKeys.values().next().value
    if (oldest) notifiedEventKeys.delete(oldest)
  }
  notifiedEventKeys.add(dedupeKey)
  playThreadNotificationSound(rawEvent.kind)
}

function patchEntryTurnStatus(
  list: AggregateThread[],
  info: { agent: string; sessionId: string; turnId?: string; status?: TurnStatus; requestKind?: RequestKind },
): void {
  const idx = list.findIndex(e => e.agentName === info.agent && e.session.id === info.sessionId)
  if (idx < 0) return
  const entry = list[idx]
  const nextRequestKind = info.status === 'waiting' ? info.requestKind : undefined
  if (
    entry.session.activeTurnID === info.turnId
    && entry.session.activeTurnStatus === info.status
    && entry.session.activeRequestKind === nextRequestKind
  ) return
  list.splice(idx, 1, {
    ...entry,
    session: {
      ...entry.session,
      activeTurnID: info.turnId,
      activeTurnStatus: info.status,
      activeRequestKind: nextRequestKind,
    },
  })
}

function onAgentTurnStatus(info: { agent: string; sessionId: string; turnId?: string; status?: TurnStatus; requestKind?: RequestKind }): void {
  if (!info.agent || !info.sessionId) return
  const key = threadKey(info.agent, info.sessionId)
  const prevLive = liveTurnByKey.get(key)
  const existingEntry = activeEntries.value.find(e => e.agentName === info.agent && e.session.id === info.sessionId)
    ?? sideQuestionEntries.value.find(e => e.agentName === info.agent && e.session.id === info.sessionId)
  const prevActiveTurnId = (prevLive && isTurnStatusActive(prevLive.status) ? prevLive.turnId : undefined)
    || trackedInFlightTurns.get(key)?.turnId
    || (existingEntry && isTurnStatusActive(existingEntry.session.activeTurnStatus) ? existingEntry.session.activeTurnID : undefined)
  const seq = ++turnStatusSeq
  const nextRequestKind = info.status === 'waiting' ? info.requestKind : undefined
  if (isTurnStatusActive(info.status) && info.status) {
    liveTurnByKey.set(key, { turnId: info.turnId, status: info.status, requestKind: nextRequestKind, seq })
  } else {
    liveTurnByKey.set(key, {
      turnId: undefined,
      status: undefined,
      requestKind: undefined,
      clearedTurnId: prevActiveTurnId || prevLive?.clearedTurnId,
      seq,
    })
  }
  patchEntryTurnStatus(activeEntries.value, { ...info, requestKind: nextRequestKind })
  patchEntryTurnStatus(sideQuestionEntries.value, { ...info, requestKind: nextRequestKind })
  if (isTurnStatusActive(info.status) && info.status) {
    trackedInFlightTurns.set(key, { turnId: info.turnId || '', status: info.status })
  } else {
    const hadInFlight = trackedInFlightTurns.delete(key)
    if (hadInFlight && info.sessionId === displayedCodeSessionID.value && activeSessionHasEdgeWorkspace.value) {
      changesRefreshToken.value++
    }
  }
}

function terminalTurnNotificationDetail(snapState: ReturnType<typeof emptyChatState>, turnID: string, status: 'completed' | 'failed', errorMessage?: string): string | undefined {
  if (status === 'failed') {
    return errorMessage || undefined
  }
  let detail: string | undefined
  for (const item of snapState.items.values()) {
    if (item.turnID === turnID && item.type === 'agent_message' && item.status === 'completed' && item.content?.trim()) {
      detail = item.content
    }
  }
  return detail
}

async function inspectAndNotifyBackgroundThread(entry: AggregateThread, prevTurnId: string): Promise<void> {
  const cluster = props.api.cluster
  try {
    const snap = await props.api.snapshot(entry.agentName, { sessionID: entry.session.id, limit: 10 })
    if (unmounted || props.api.cluster !== cluster) return
    const snapState = applySnapshot(emptyChatState(entry.session.id), snap)
    const sess = snap.session ?? entry.session
    const title = sessionLabel(sess)
    const sideQuestion = isSideQuestionSession(sess)

    if (prevTurnId) {
      const prevTurn = snapState.turns.get(prevTurnId)
      if (prevTurn && (prevTurn.status === 'completed' || prevTurn.status === 'failed')) {
        handleThreadNotification({
          agentName: entry.agentName,
          agentDisplayName: entry.agentDisplayName,
          sessionId: entry.session.id,
          sessionTitle: title,
          turnId: prevTurn.id,
          kind: prevTurn.status,
          sideQuestion,
          detail: terminalTurnNotificationDetail(snapState, prevTurn.id, prevTurn.status, prevTurn.error?.message),
        })
        return
      }
    }

    if (sess.activeTurnStatus === 'waiting') {
      const pending = pendingRequests(snapState)
      const req = (prevTurnId ? pending.find(r => r.turnID === prevTurnId) : undefined) ?? pending[0]
      if (!req) return
      handleThreadNotification({
        agentName: entry.agentName,
        agentDisplayName: entry.agentDisplayName,
        sessionId: entry.session.id,
        sessionTitle: title,
        turnId: req.turnID,
        requestId: req.id,
        kind: req.kind === 'input' ? 'question' : 'approval',
        sideQuestion,
        detail: req.prompt,
      })
      return
    }

    if (!isTurnStatusActive(sess.activeTurnStatus)) {
      const targetTurn = [...snapState.turns.values()].sort((a, b) => compareTimestampsDesc(a.createdAt, b.createdAt))[0]
      if (!targetTurn || (targetTurn.status !== 'completed' && targetTurn.status !== 'failed')) return
      handleThreadNotification({
        agentName: entry.agentName,
        agentDisplayName: entry.agentDisplayName,
        sessionId: entry.session.id,
        sessionTitle: title,
        turnId: targetTurn.id,
        kind: targetTurn.status,
        sideQuestion,
        detail: terminalTurnNotificationDetail(snapState, targetTurn.id, targetTurn.status, targetTurn.error?.message),
      })
    }
  } catch {
    // Ignore transient snapshot failures for background notifications.
  }
}

const mountedSideQuestionKeys = computed(() => {
  const keys = new Set<string>()
  const ag = activeAgent.value
  if (!ag) return keys
  for (const tab of openSideQuestionTabs.value) {
    const sid = tab.sideQuestion?.sessionId
    if (sid) keys.add(threadKey(ag, sid))
  }
  return keys
})

function reconcileBackgroundTurnTransitions(allItems: AggregateThread[]): void {
  const byKey = new Map<string, AggregateThread>()
  for (const item of allItems) {
    byKey.set(threadKey(item.agentName, item.session.id), item)
  }
  const activeKey = activeThreadKey.value
  const mountedSQ = mountedSideQuestionKeys.value
  for (const [key, prev] of trackedInFlightTurns.entries()) {
    if (key === activeKey || mountedSQ.has(key)) continue
    const current = byKey.get(key)
    if (!current) continue
    const nextStatus = current.session.activeTurnStatus
    const leftRunning = (prev.status === 'running' || prev.status === 'queued') && (!isEntryRunningOrWaiting(current) || nextStatus === 'waiting')
    const leftWaiting = prev.status === 'waiting' && !isEntryRunningOrWaiting(current)
    const turnChanged = Boolean(prev.turnId && current.session.activeTurnID && prev.turnId !== current.session.activeTurnID)
    if ((leftRunning || leftWaiting || turnChanged) && notificationSoundEnabled.value) {
      void inspectAndNotifyBackgroundThread(current, prev.turnId)
    }
  }
  trackedInFlightTurns.clear()
  for (const item of allItems) {
    if (isEntryRunningOrWaiting(item) && item.session.activeTurnStatus) {
      trackedInFlightTurns.set(threadKey(item.agentName, item.session.id), {
        turnId: item.session.activeTurnID || '',
        status: item.session.activeTurnStatus,
      })
    }
  }
}

const backgroundInFlightCount = computed(() => {
  const activeKey = activeThreadKey.value
  const mountedSQ = mountedSideQuestionKeys.value
  const activeBg = activeEntries.value.filter(
    e => isEntryRunningOrWaiting(e) && threadKey(e.agentName, e.session.id) !== activeKey,
  ).length
  const sideBg = sideQuestionEntries.value.filter(
    e => isEntryRunningOrWaiting(e) && !mountedSQ.has(threadKey(e.agentName, e.session.id)),
  ).length
  return activeBg + sideBg
})

const backgroundRunningCount = computed(() => {
  const activeKey = activeThreadKey.value
  const mountedSQ = mountedSideQuestionKeys.value
  const isRunning = (e: AggregateThread) =>
    e.session.activeTurnStatus === 'running' || e.session.activeTurnStatus === 'queued'
  const activeBg = activeEntries.value.filter(
    e => isRunning(e) && threadKey(e.agentName, e.session.id) !== activeKey,
  ).length
  const sideBg = sideQuestionEntries.value.filter(
    e => isRunning(e) && !mountedSQ.has(threadKey(e.agentName, e.session.id)),
  ).length
  return activeBg + sideBg
})

const shouldPollBackgroundTurns = computed(() =>
  notificationSoundEnabled.value ? backgroundInFlightCount.value > 0 : backgroundRunningCount.value > 0,
)

function scheduleBackgroundTurnPoll(): void {
  stopBackgroundTurnPoll()
  if (unmounted || !shouldPollBackgroundTurns.value || typeof window === 'undefined') {
    return
  }
  backgroundPollTimer = setTimeout(() => {
    backgroundPollTimer = undefined
    if (unmounted) return
    if (typeof document !== 'undefined' && Boolean(document.hidden) && !notificationSoundEnabled.value) {
      scheduleBackgroundTurnPoll()
      return
    }
    void loadAllThreads({ silent: true }).finally(() => {
      if (!unmounted && shouldPollBackgroundTurns.value) {
        scheduleBackgroundTurnPoll()
      }
    })
  }, 5000)
}

watch(shouldPollBackgroundTurns, shouldPoll => {
  if (shouldPoll && typeof window !== 'undefined') {
    if (backgroundPollTimer === undefined && activeSilentSerial === 0) {
      scheduleBackgroundTurnPoll()
    }
  } else {
    stopBackgroundTurnPoll()
  }
}, { immediate: true })

watch(() => props.api.cluster, () => {
  trackedInFlightTurns.clear()
  notifiedEventKeys.clear()
  liveTurnByKey.clear()
  stopBackgroundTurnPoll()
  activeSilentSerial = 0
})

onScopeDispose(stopBackgroundTurnPoll)

function compactRelativeTime(iso?: string): string {
  if (!iso) return ''
  const ms = Date.parse(iso)
  if (Number.isNaN(ms)) return ''
  const sec = Math.max(0, Math.floor((Date.now() - ms) / 1000))
  if (sec < 45) return 'now'
  const min = Math.floor(sec / 60)
  if (min < 60) return `${min}m`
  const hr = Math.floor(min / 60)
  if (hr < 24) return `${hr}h`
  const day = Math.floor(hr / 24)
  if (day < 30) return `${day}d`
  const mo = Math.floor(day / 30)
  if (mo < 12) return `${mo}mo`
  return `${Math.floor(day / 365)}y`
}

function agentToneClass(agentName: string): string {
  let hash = 0
  for (let i = 0; i < agentName.length; i++) {
    hash = ((hash << 5) - hash + agentName.charCodeAt(i)) | 0
  }
  return `is-tone-${Math.abs(hash) % 6}`
}

function entryProviderBrand(entry: AggregateThread): ProviderBrand | null {
  revision.value
  const ag = agentsList.value.find(a => a.metadata.name === entry.agentName)
  return detectModelProvider({
    sessionModel: entry.session.model,
    agent: ag,
    models: props.store.models.data,
    modelProviders: props.store.modelProviders.data,
  })
}

const providerByEntryKey = computed(() => {
  revision.value
  const map = new Map<string, ProviderBrand | null>()
  for (const entry of [...activeEntries.value, ...settledEntries.value, ...remoteSearchEntries.value]) {
    map.set(`${entry.agentName}:${entry.session.id}`, entryProviderBrand(entry))
  }
  return map
})

const hoveredCardData = computed(() => {
  const entry = hoveredEntry.value
  if (!entry) {
    return {
      title: '',
      groupKind: 'none' as const,
      groupLabel: '',
      agentDisplayName: '',
      agentToneClass: '',
      modelLabel: '',
      effortLabel: '',
      providerBrand: null as ProviderBrand | null,
      updatedLabel: '',
      archived: false,
    }
  }
  revision.value
  const projName = resolveSessionProject(props.api.cluster, entry.agentName, entry.session)
  const folderName = projName ? null : resolveSessionFolder(props.api.cluster, entry.agentName, entry.session)
  const projObj = projName ? projectsList.value.find(p => p.name === projName) : undefined
  const groupKind: 'project' | 'folder' | 'none' = projName ? 'project' : folderName ? 'folder' : 'none'
  const groupLabel = projName ? (projObj?.displayName?.trim() || projName) : (folderName || '')

  const ag = agentsList.value.find(a => a.metadata.name === entry.agentName)
  const isHarness = ag?.spec.runtime.type === 'Harness'
  const defaultModelName = isHarness
    ? (ag?.spec.runtime.harness?.defaultModel?.trim() ?? '')
    : (ag?.spec.runtime.model?.modelRef?.name?.trim() ?? '')
  const modelName = (entry.session.model ?? '').trim() || defaultModelName
  const edgeModels = isHarness ? edgeHarnessModelsForAgent(props.store, ag) : []
  const edgeEntry = modelName ? edgeModels.find(m => m.id === modelName) : undefined
  const modelCR = !isHarness && modelName ? (props.store.models.data ?? []).find(m => m.metadata.name === modelName) : undefined
  const effortMap = normalizeReasoningEffortMap(entry.session.settings?.reasoningEffortByModel)
  const overrideEffort = modelName ? effectiveEffortForModel(effortMap, modelName) : ''
  const rawEffort = overrideEffort || (isHarness ? (edgeEntry?.defaultReasoningEffort || '') : (modelCR?.spec.reasoningEffort?.trim() || ''))
  const effortText = rawEffort ? reasoningEffortLabel(rawEffort) : ''

  return {
    title: entryTitle(entry),
    groupKind,
    groupLabel,
    agentDisplayName: entry.agentDisplayName,
    agentToneClass: agentToneClass(entry.agentName),
    modelLabel: isHarness
      ? (edgeEntry?.displayName?.trim() || modelName || harnessLabelForName(ag?.spec.runtime.harness?.harness))
      : (modelCR?.spec.displayName?.trim() || modelName),
    effortLabel: effortText && effortText !== 'Model default' ? effortText : '',
    providerBrand: providerByEntryKey.value.get(threadKey(entry.agentName, entry.session.id)) ?? null,
    updatedLabel: formatHoverUpdatedTime(entry.session.updatedAt),
    archived: Boolean(entry.session.archived),
    visibility: entry.session.visibility === 'shared' ? 'shared' as const : 'private' as const,
    creatorLabel: entry.session.createdBy
      ? authorLabel(
          entry.session.createdBy,
          currentUserWithRbac.value,
          directoryMembers.value,
          { visibility: entry.session.visibility === 'shared' ? 'shared' : 'private' },
        )
      : '',
  }
})

const composerAgentChoices = computed<AIAgentMenuChoice[]>(() => {
  revision.value
  const models = props.store.models.data ?? []
  const providers = props.store.modelProviders.data ?? []
  return agentsList.value.map(ag => {
    const agReadiness = agentReadiness(ag)
    const readinessFields = agReadiness.ready
      ? {}
      : {
          ready: false as const,
          statusLabel: agReadiness.state === 'waiting' ? 'Setting up' : 'Not ready',
          statusMessage: agReadiness.line,
        }
    const isHarness = ag.spec.runtime.type === 'Harness'
    if (isHarness) {
      const h = ag.spec.runtime.harness
      const defaultModelName = h?.defaultModel?.trim() ?? ''
      const edgeModels = edgeHarnessModelsForAgent(props.store, ag)
      const edgeEntry = defaultModelName ? edgeModels.find(m => m.id === defaultModelName) : undefined
      return {
        name: ag.metadata.name,
        displayName: ag.spec.displayName || ag.metadata.name,
        runtimeType: 'Harness',
        defaultModelLabel: edgeEntry?.displayName?.trim() || defaultModelName || harnessLabelForName(h?.harness),
        brand: detectAIModelBrand({
          providerType: providerTypeForHarness(h?.harness),
          modelID: defaultModelName,
          modelName: h?.harness,
        }),
        ...readinessFields,
      }
    }
    const defaultModelName = ag.spec.runtime.model?.modelRef?.name?.trim() ?? ''
    const modelCR = defaultModelName ? models.find(m => m.metadata.name === defaultModelName) : undefined
    const provider = modelCR?.spec.providerRef?.name
      ? providers.find(p => p.metadata.name === modelCR.spec.providerRef.name)
      : undefined
    return {
      name: ag.metadata.name,
      displayName: ag.spec.displayName || ag.metadata.name,
      runtimeType: 'Model',
      defaultModelLabel: modelCR?.spec.displayName?.trim() || (defaultModelName === 'default' ? '' : defaultModelName),
      brand: detectAIModelBrand({
        providerType: provider?.spec.type,
        modelID: modelCR?.spec.model,
        modelName: defaultModelName,
        baseURL: provider?.spec.baseURL,
      }),
      ...readinessFields,
    }
  })
})

function isGroupExpanded(key: string): boolean {
  return !collapsedGroups.value[key]
}
</script>

<template>
  <div class="agents-threads-root">
    <AIWorkspace
      ref="workspaceRef"
      :id="domID('threads-workbench')"
      class="agents-workspace"
      data-agent-workspace
      :open="workbenchVisible"
      :maximized="workbenchMaximized"
      :mobile-breakpoint="767"
      aria-label="Thread workspace"
      conversation-label="Thread conversation"
      workbench-label="Agent workbench"
      @update:maximized="workbenchMaximized = $event"
      @compact-change="workspaceCompact = $event"
      @close="workspaceOpen = false"
    >
      <template #conversation>
        <AgentChat
          v-if="agentReadyToMount && activeAgent"
          ref="chatRef"
          :key="chatMountKey"
          class="agents-conversation-page"
          :class="{ 'agents-threads-mobile-inbox-mode': showMobileInbox }"
          :store="store"
          :api="api"
          :name="displayedChatAgent"
          :thread-id="displayedChatSessionID || undefined"
          :selected-session="drilledChild ? undefined : selectedEntry?.session"
          :drilled-breadcrumb="drilledBreadcrumb"
          :pending-project="pendingProject || undefined"
          :pending-folder="pendingFolder || undefined"
          :pending-edge-workspace-preset="pendingEdgePreset"
          :projects="projectsList"
          :active-project="activeProjectName || undefined"
          :readiness="readiness"
          :agent-choices="composerAgentChoices"
          :can-switch-agent="!activeSessionID"
          :allow-btw="Boolean(activeSessionID && activeAgent && !drilledChild)"
          :side-question-count="activeSideQuestionCount"
          :can-open-ui-in-workbench="!drilledChild"
          :can-open-project-in-workbench="!drilledChild"
          :can-open-attachment-in-workbench="!drilledChild && !mobileViewport && !workspaceCompact"
          :can-open-file-in-workbench="true"
          hide-rail
          hide-desktop-header-actions-on-mobile
          @not-ready="rearmReadiness"
          @select-agent="selectComposeAgent"
          @select-pending-project="onSelectPendingProject"
          @imported-project="onImportedProject"
          @select-local-project-on-edge="startNewLocalProjectThread"
          @edge-workspace-preset-consumed="pendingEdgePreset = null"
          @session-change="onSessionChange"
          @session-turn-change="onSessionTurnChange"
          @session-created="onSessionCreated"
          @session-updated="onSessionUpdated"
          @visibility-state="!drilledChild && (activeChatVisibilityState = $event)"
          @session-project="onSessionProject"
          @session-projects="onSessionProjects"
          @project-bound="onProjectBound"
          @project-updated="onProjectUpdated"
          @navigate="handleChatNavigate"
          @open-skills="openSkillsRoute"
          @invoke-btw="openNewSideQuestion"
          @side-question-quote="openSideQuestionWithQuote"
          @open-ui="openUIMock"
          @open-project="openProjectInWorkbench"
          @open-attachment="openAttachmentInWorkbench"
          @open-file="openFileInWorkbench"
          @ui-artifacts-change="onUIArtifactsChange"
          @open-subagent="openSubagentByID"
          @subagents-change="onSubagentsChange"
          @pull-requests-change="onPullRequestsChange"
          @turn-notification="handleThreadNotification"
          @turn-status="onAgentTurnStatus"
          @exit-drill="drilledChild = null"
        >
          <template #leading>
            <button
              v-if="mobileViewport && !props.threadId && !hasBrowseableThreads && liveCtx?.openNavigation"
              type="button"
              class="agents-desktop-rail-toggle agents-threads-rail-toggle"
              title="Open workspace navigation"
              aria-label="Open workspace navigation"
              data-testid="threads-empty-portal-menu-btn"
              @click="liveCtx?.openNavigation?.()"
            >
              <Menu aria-hidden="true" />
            </button>
            <button
              v-else-if="mobileViewport"
              type="button"
              class="agents-desktop-rail-toggle agents-threads-rail-toggle"
              title="Back to threads"
              aria-label="Back to threads"
              @click="goBackToMobileInbox"
            >
              <ArrowLeft aria-hidden="true" />
            </button>
            <button
              v-else
              type="button"
              class="agents-desktop-rail-toggle agents-threads-rail-toggle"
              :aria-expanded="railOpen ? 'true' : 'false'"
              title="Toggle threads panel"
              aria-label="Toggle threads panel"
              @click="railOpen = !railOpen"
            >
              <PanelLeft aria-hidden="true" />
            </button>
            <span v-if="!mobileViewport" class="k-ai-conversation-header__divider" aria-hidden="true" />
          </template>

          <template #rail>
            <button
              v-if="mobileViewport && railOpen && !showMobileInbox"
              class="agents-mobile-rail-backdrop"
              type="button"
              aria-label="Close threads"
              @click="railOpen = false"
            />
            <aside
              ref="mobileRailRef"
              class="agents-threads-rail"
              :class="{
                'is-open': railOpen || showMobileInbox,
                'agents-threads-rail--mobile-open': mobileRailModalOpen,
                'agents-threads-rail--mobile-inbox': showMobileInbox,
              }"
              :role="mobileRailModalOpen ? 'dialog' : undefined"
              :aria-modal="mobileRailModalOpen ? 'true' : undefined"
              :aria-hidden="!railOpen && !showMobileInbox ? 'true' : undefined"
              :inert="!railOpen && !showMobileInbox"
              aria-label="Workspace threads"
              tabindex="-1"
              @keydown="onMobileRailKeydown"
            >
              <div class="agents-threads-rail__inner">
              <div class="agents-threads-top">
                <div class="agents-threads-top__bar">
                  <Transition name="agents-threads-header-swap" mode="out-in">
                    <div v-if="searchOpen" key="search" class="agents-threads-header-search">
                      <Loader2 v-if="remoteSearching && searchQuery.trim()" :size="14" :stroke-width="1.75" class="agents-threads-header-search__icon agents-threads-header-search__spinner" aria-hidden="true" />
                      <Search v-else :size="14" :stroke-width="1.75" class="agents-threads-header-search__icon" aria-hidden="true" />
                      <input
                        ref="searchInputRef"
                        v-model="searchQuery"
                        type="text"
                        placeholder="Search threads…"
                        aria-label="Search threads"
                        @keydown.esc.stop="closeSearch"
                      />
                      <button
                        type="button"
                        class="agents-threads-header-btn"
                        title="Close search"
                        aria-label="Close search"
                        @click="closeSearch"
                      >
                        <X :size="14" :stroke-width="1.75" aria-hidden="true" />
                      </button>
                    </div>
                    <div v-else key="controls" class="agents-threads-header-row">
                      <button
                        v-if="mobileViewport && api.ctx?.openNavigation"
                        type="button"
                        class="agents-threads-header-btn agents-threads-portal-btn"
                        title="Open workspace navigation"
                        aria-label="Open workspace navigation"
                        data-testid="threads-portal-menu-btn"
                        @click="api.ctx?.openNavigation?.()"
                      >
                        <Menu :size="18" :stroke-width="1.75" aria-hidden="true" />
                      </button>
                      <button
                        type="button"
                        class="k-ai-conversation-rail__create agents-threads-new-btn"
                        title="New thread"
                        @click="pendingEdgePreset = null; startNewThread()"
                      >
                        <Plus class="k-ai-conversation-rail__button-icon" :stroke-width="1.75" aria-hidden="true" />
                        New thread
                      </button>
                      <div class="agents-threads-header-actions">
                        <button
                          ref="filterBtnRef"
                          type="button"
                          class="agents-threads-header-btn"
                          :class="{ 'is-active': hasActiveSidebarFilters || filterMenuOpen }"
                          :aria-expanded="filterMenuOpen ? 'true' : 'false'"
                          aria-haspopup="menu"
                          data-testid="threads-customize-sidebar-btn"
                          data-threads-filter-control
                          title="Customize Sidebar"
                          aria-label="Customize Sidebar"
                          @click="filterMenuOpen = !filterMenuOpen"
                        >
                          <SlidersHorizontal :size="14" :stroke-width="1.75" aria-hidden="true" />
                        </button>
                        <button
                          type="button"
                          class="agents-threads-header-btn"
                          title="Search threads"
                          aria-label="Search threads"
                          @click="openSearch"
                        >
                          <Search :size="14" :stroke-width="1.75" aria-hidden="true" />
                        </button>
                        <button
                          type="button"
                          class="agents-threads-header-btn"
                          :class="{ 'is-active': newFolderOpen }"
                          :aria-expanded="newFolderOpen ? 'true' : 'false'"
                          aria-haspopup="dialog"
                          data-testid="threads-new-folder-btn"
                          title="Create folder"
                          aria-label="Create folder"
                          @click="openNewFolderDialog"
                        >
                          <FolderPlus :size="14" :stroke-width="1.75" aria-hidden="true" />
                        </button>
                      </div>
                    </div>
                  </Transition>
                </div>

                <div v-if="hasActiveSidebarFilters" class="agents-threads-active-filters" data-testid="threads-active-filters">
                  <div v-if="archivedOnly" class="agents-threads-active-filter">
                    <span class="agents-threads-active-filter__label"><span>Archived only</span></span>
                    <button
                      type="button"
                      class="agents-threads-active-filter__clear"
                      title="Show active threads"
                      aria-label="Clear archived filter"
                      @click="archivedOnly = false"
                    >
                      <X :size="12" :stroke-width="2" aria-hidden="true" />
                    </button>
                  </div>
                  <div v-if="showRemovedProjects" class="agents-threads-active-filter">
                    <span class="agents-threads-active-filter__label"><span>Removed projects</span></span>
                    <button
                      type="button"
                      class="agents-threads-active-filter__clear"
                      title="Hide removed projects"
                      aria-label="Hide removed projects"
                      @click="showRemovedProjects = false"
                    >
                      <X :size="12" :stroke-width="2" aria-hidden="true" />
                    </button>
                  </div>
                  <div v-if="unreadOnly" class="agents-threads-active-filter">
                    <span class="agents-threads-active-filter__label"><span>Unread only</span></span>
                    <button
                      type="button"
                      class="agents-threads-active-filter__clear"
                      title="Show read and unread"
                      aria-label="Clear unread filter"
                      @click="unreadOnly = false"
                    >
                      <X :size="12" :stroke-width="2" aria-hidden="true" />
                    </button>
                  </div>
                  <div v-if="visibilityFilter" class="agents-threads-active-filter">
                    <span class="agents-threads-active-filter__label">
                      <Users v-if="visibilityFilter === 'shared'" :size="11" :stroke-width="1.8" aria-hidden="true" />
                      <Lock v-else :size="11" :stroke-width="1.8" aria-hidden="true" />
                      <span>{{ visibilityFilter === 'shared' ? 'Shared only' : 'Private only' }}</span>
                    </span>
                    <button
                      type="button"
                      class="agents-threads-active-filter__clear"
                      title="Show private and shared"
                      aria-label="Clear visibility filter"
                      @click="visibilityFilter = ''"
                    >
                      <X :size="12" :stroke-width="2" aria-hidden="true" />
                    </button>
                  </div>
                  <div v-if="agentFilter" class="agents-threads-active-filter">
                    <span class="agents-threads-active-filter__label"><span>{{ activeAgentFilterLabel }}</span></span>
                    <button
                      type="button"
                      class="agents-threads-active-filter__clear"
                      title="Show all agents"
                      aria-label="Clear agent filter"
                      @click="clearAgentFilter"
                    >
                      <X :size="12" :stroke-width="2" aria-hidden="true" />
                    </button>
                  </div>
                </div>
              </div>

              <div class="k-ai-conversation-rail__list" :aria-busy="loadingThreads && !activeEntries.length ? 'true' : undefined" @scroll="onRailListScroll" @mouseleave="clearHoverCard">
                <div v-if="loadError" class="k-ai-conversation-rail__empty agents-threads-empty--error">
                  {{ loadError }}
                </div>
                <div v-else-if="loadingThreads && !activeEntries.length && !settledEntries.length" class="k-ai-conversation-rail__loading" role="status" aria-label="Loading threads">
                  <span class="sr-only">Loading threads…</span>
                  <span v-for="width in ['80%', '60%', '66%']" :key="width" class="k-ai-conversation-rail__skeleton" :style="{ width }" />
                </div>
                <div v-else-if="!pinnedActive.length && !groupedActive.length" class="k-ai-conversation-rail__empty agents-threads-empty-state">
                  <span v-if="searchQuery.trim() && remoteSearching">Searching threads…</span>
                  <span v-else-if="searchQuery">No threads match this search.</span>
                  <template v-else-if="archivedOnly">
                    <span>No archived threads{{ agentFilter ? ` for ${activeAgentFilterLabel}` : '' }}.</span>
                    <button type="button" class="k-btn k-btn--text k-btn--sm" @click="archivedOnly = false">Show active threads</button>
                  </template>
                  <template v-else-if="unreadOnly || visibilityFilter">
                    <span>No {{ visibilityFilter ? `${visibilityFilter} ` : '' }}{{ unreadOnly ? 'unread ' : '' }}threads{{ agentFilter ? ` for ${activeAgentFilterLabel}` : '' }}.</span>
                    <button type="button" class="k-btn k-btn--text k-btn--sm" @click="resetSidebarFilters">Reset filters</button>
                  </template>
                  <template v-else-if="agentFilter">
                    <span>No threads for {{ activeAgentFilterLabel }} yet.</span>
                    <button type="button" class="k-btn k-btn--text k-btn--sm" @click="clearAgentFilter">Show all agents</button>
                  </template>
                  <template v-else-if="removedProjectGroupCount > 0 && !showRemovedProjects">
                    <span>No active threads yet.</span>
                    <button type="button" class="k-btn k-btn--text k-btn--sm" @click="showRemovedProjects = true">
                      Show {{ removedProjectGroupCount }} removed {{ removedProjectGroupCount === 1 ? 'project' : 'projects' }}
                    </button>
                  </template>
                  <span v-else>No active threads yet.</span>
                </div>

                <div v-else class="k-ai-conversation-rail__sections" aria-label="Grouped workspace threads">
                  <section
                    v-if="pinnedActive.length"
                    class="agents-threads-pinned"
                    :class="{ 'is-drop-target': dropGroupKey === '__pinned__' && draggedSourceGroupKey !== '__pinned__' }"
                    @dragover="onThreadGroupDragOver({ key: '__pinned__', kind: 'pinned' }, $event)"
                    @dragleave="onThreadGroupDragLeave('__pinned__', $event)"
                    @drop="dropThreadOnGroup({ key: '__pinned__', kind: 'pinned', label: 'Pinned', items: pinnedActive }, '', 'before', $event)"
                  >
                    <div class="agents-threads-pinned-head">
                      <Pin :size="11" :stroke-width="2" aria-hidden="true" />
                      <span>Pinned</span>
                    </div>
                    <ul aria-label="Pinned threads">
                      <li v-for="entry in pinnedActive" :key="`pin:${entry.agentName}:${entry.session.id}`">
                        <ThreadRailItem
                          :entry="entry"
                          :active="railActiveSessionID === entry.session.id && railActiveAgent === entry.agentName"
                          :running="isEntryRunning(entry)"
                          :blocked-on-question="isEntryBlockedOnQuestion(entry)"
                          pinned
                          :unread="unreadKeySet.has(threadKey(entry.agentName, entry.session.id))"
                          :menu-open="menuEntryKey === threadKey(entry.agentName, entry.session.id)"
                          :renaming="renamingKey === threadKey(entry.agentName, entry.session.id)"
                          :busy="actioningKey === threadKey(entry.agentName, entry.session.id)"
                          :provider-brand="providerByEntryKey.get(threadKey(entry.agentName, entry.session.id)) ?? null"
                          :relative-time="compactRelativeTime(entry.session.updatedAt)"
                          :title="entryTitle(entry)"
                          :subtitle-mode="sidebarPrefs.subtitle"
                          :subtitle-label="entrySubtitleLabel(entry)"
                          :show-provider-icon="sidebarPrefs.showProviderIcon"
                          :show-timestamp="sidebarPrefs.showTimestamp"
                          :search-snippet="entrySearchSnippet(entry)"
                          :search-query="searchQuery.trim()"
                          draggable
                          :dragging="draggedThreadKey === threadKey(entry.agentName, entry.session.id)"
                          :drop-placement="dropRowGroupKey === '__pinned__' && dropRowKey === threadKey(entry.agentName, entry.session.id) ? dropRowPlacement : null"
                          @select="selectThread(entry)"
                          @prefetch="prefetchThread(entry)"
                          @quick-archive="toggleArchiveThread(entry)"
                          @open-menu="openRowMenu(entry, $event)"
                          @open-context-menu="openRowContextMenu(entry, $event)"
                          @hover-start="startRowHover(entry, $event)"
                          @hover-end="clearHoverCard"
                          @rename-start="startInlineRename(entry)"
                          @rename-save="saveInlineRename(entry, $event)"
                          @rename-cancel="cancelInlineRename"
                          @dragstart="startThreadDrag(entry, '__pinned__', $event)"
                          @dragover="(e, p) => onThreadRowDragOver(entry, { key: '__pinned__', kind: 'pinned' }, e, p)"
                          @dragleave="onThreadRowDragLeave(entry, '__pinned__')"
                          @drop="(e, p) => dropThreadOnGroup({ key: '__pinned__', kind: 'pinned', label: 'Pinned', items: pinnedActive }, threadKey(entry.agentName, entry.session.id), p, e)"
                          @dragend="clearThreadDragState"
                        />
                      </li>
                    </ul>
                  </section>

                  <section
                    v-for="group in groupedActive"
                    :key="group.key"
                    class="agents-threads-group"
                    :class="{
                      'is-drop-target': dropGroupKey === group.key && draggedSourceGroupKey !== group.key,
                      'is-group-dragging': draggedProjectGroupKey === group.key,
                      'is-group-drop-before': dropProjectGroupKey === group.key && dropProjectGroupPlacement === 'before',
                      'is-group-drop-after': dropProjectGroupKey === group.key && dropProjectGroupPlacement === 'after',
                    }"
                    :data-thread-group-kind="group.kind"
                    :data-thread-group-removed="group.removed ? 'true' : undefined"
                    @dragover="onSectionDragOver(group, $event)"
                    @dragleave="onSectionDragLeave(group.key, $event)"
                    @drop="onSectionDrop(group, $event)"
                  >
                    <div
                      v-if="group.kind !== 'flat'"
                      class="k-ai-conversation-rail__project-header"
                      :class="{
                        'is-removed': group.removed,
                        'is-menu-open': projectMenuGroupKey === group.key,
                        'is-pinned': !group.removed && pinnedProjectKeySet.has(group.key),
                        'is-reorderable': canDragProjectGroup(group),
                        'is-dragging': draggedProjectGroupKey === group.key,
                      }"
                      @contextmenu="onProjectHeaderContextMenu(group, $event)"
                    >
                      <GripVertical
                        v-if="canDragProjectGroup(group)"
                        class="agents-threads-project-grip"
                        :size="10"
                        :stroke-width="1.8"
                        aria-hidden="true"
                      />
                      <button
                        type="button"
                        class="k-ai-conversation-rail__project-toggle"
                        :class="{ 'is-collapsed': collapsedGroups[group.key] }"
                        :aria-expanded="isGroupExpanded(group.key)"
                        :aria-keyshortcuts="canDragProjectGroup(group) ? 'Alt+Shift+ArrowUp Alt+Shift+ArrowDown' : undefined"
                        :draggable="canDragProjectGroup(group) ? 'true' : undefined"
                        @click="toggleGroup(group.key)"
                        @keydown="onProjectHeaderKeydown(group, $event)"
                        @dragstart="startProjectGroupDrag(group, $event)"
                        @dragend="clearProjectGroupDragState"
                      >
                        <AppWindow v-if="group.kind === 'project'" class="k-ai-conversation-rail__project-icon" :size="14" :stroke-width="1.65" aria-hidden="true" />
                        <Layers v-else-if="group.kind === 'local-project' && group.localProjectIsSet" class="k-ai-conversation-rail__project-icon" :class="{ 'agents-threads-local-icon': !group.removed }" :size="14" :stroke-width="1.65" aria-hidden="true" />
                        <FolderGit2 v-else-if="group.kind === 'local-project'" class="k-ai-conversation-rail__project-icon" :class="{ 'agents-threads-local-icon': !group.removed }" :size="14" :stroke-width="1.65" aria-hidden="true" />
                        <span v-else-if="group.kind === 'agent'" class="agents-threads-item__dot" :class="agentToneClass(group.agentName || '')" aria-hidden="true" />
                        <Users v-else-if="group.kind === 'visibility' && group.visibility === 'shared'" class="k-ai-conversation-rail__project-icon" :size="14" :stroke-width="1.65" aria-hidden="true" />
                        <Lock v-else-if="group.kind === 'visibility'" class="k-ai-conversation-rail__project-icon" :size="14" :stroke-width="1.65" aria-hidden="true" />
                        <Folder v-else class="k-ai-conversation-rail__project-icon" :size="14" :stroke-width="1.65" aria-hidden="true" />
                        <span class="k-ai-conversation-rail__project-name">{{ group.kind === 'project' ? projectDisplayTitle(group.label) : group.label }}</span>
                        <Pin
                          v-if="!group.removed && isProjectGroup(group) && pinnedProjectKeySet.has(group.key)"
                          :size="11"
                          :stroke-width="2"
                          class="agents-threads-project-pin"
                          aria-hidden="true"
                          data-testid="project-pinned-icon"
                        />
                        <span v-if="group.removed" class="agents-threads-removed-pill">removed</span>
                        <span v-else-if="group.kind === 'local-project' && group.edgeName" class="agents-threads-edge-pill">{{ group.edgeName }}</span>
                      </button>
                      <div class="agents-threads-project-actions">
                        <button
                          v-if="isProjectGroup(group)"
                          type="button"
                          class="k-ai-conversation-rail__project-add"
                          :aria-expanded="projectMenuGroupKey === group.key ? 'true' : 'false'"
                          aria-haspopup="menu"
                          :title="`Project options for ${projectGroupDisplayName(group)}`"
                          :aria-label="`Project options for ${projectGroupDisplayName(group)}`"
                          data-testid="project-group-menu-btn"
                          @click.stop="openProjectMenu(group, $event)"
                        >
                          <MoreVertical :size="13" :stroke-width="1.75" aria-hidden="true" />
                        </button>
                        <button
                          v-if="(group.kind === 'project' && !group.removed) || (group.kind === 'local-project' && !group.removed && workspaceLocalProjects.some(p => p.key === group.key)) || group.kind === 'folder' || group.kind === 'agent'"
                          type="button"
                          class="k-ai-conversation-rail__project-add"
                          :title="group.kind === 'agent' ? `New thread with ${group.label}` : `New thread in ${group.kind === 'project' ? projectDisplayTitle(group.label) : group.label}`"
                          :aria-label="group.kind === 'agent' ? `New thread with ${group.label}` : `New thread in ${group.kind === 'project' ? projectDisplayTitle(group.label) : group.label}`"
                          @click="group.kind === 'project' ? (pendingEdgePreset = null, startNewProjectThread(group.label)) : group.kind === 'local-project' ? startNewLocalProjectThreadByKey(group.key) : group.kind === 'agent' ? (pendingEdgePreset = null, startNewAgentThread(group.agentName || '')) : (pendingEdgePreset = null, startNewThread(group.label))"
                        >
                          <Plus :size="14" :stroke-width="1.75" aria-hidden="true" />
                        </button>
                      </div>
                    </div>
                    <Transition name="agents-threads-group-collapse">
                      <div
                        v-if="group.kind === 'flat' || !collapsedGroups[group.key]"
                        class="agents-threads-group__body"
                      >
                        <div class="agents-threads-group__inner">
                          <p v-if="!group.items.length" class="agents-threads-group-empty">{{ (group.kind === 'project' || group.kind === 'local-project') ? 'No threads yet' : 'Empty folder' }}</p>
                          <ul v-else class="is-grouped" :aria-label="group.label">
                            <li v-for="entry in visibleGroupItems(group)" :key="`${entry.agentName}:${entry.session.id}`">
                              <ThreadRailItem
                                :entry="entry"
                                :active="isEntryActiveInRailGroup(entry, group)"
                                :running="isEntryRunning(entry)"
                                :blocked-on-question="isEntryBlockedOnQuestion(entry)"
                                :pinned="false"
                                :unread="unreadKeySet.has(threadKey(entry.agentName, entry.session.id))"
                                :menu-open="menuEntryKey === threadKey(entry.agentName, entry.session.id)"
                                :renaming="renamingKey === threadKey(entry.agentName, entry.session.id)"
                                :busy="actioningKey === threadKey(entry.agentName, entry.session.id)"
                                :provider-brand="providerByEntryKey.get(threadKey(entry.agentName, entry.session.id)) ?? null"
                                :relative-time="compactRelativeTime(entry.session.updatedAt)"
                                :title="entryTitle(entry)"
                                :subtitle-mode="sidebarPrefs.subtitle"
                                :subtitle-label="entrySubtitleLabel(entry)"
                                :show-provider-icon="sidebarPrefs.showProviderIcon"
                                :show-timestamp="sidebarPrefs.showTimestamp"
                                :search-snippet="entrySearchSnippet(entry)"
                                :search-query="searchQuery.trim()"
                                draggable
                                :dragging="draggedThreadKey === threadKey(entry.agentName, entry.session.id)"
                                :drop-placement="dropRowGroupKey === group.key && dropRowKey === threadKey(entry.agentName, entry.session.id) ? dropRowPlacement : null"
                                @select="selectThread(entry, group.kind === 'project' ? group.label : '')"
                                @prefetch="prefetchThread(entry)"
                                @quick-archive="toggleArchiveThread(entry)"
                                @open-menu="openRowMenu(entry, $event)"
                                @open-context-menu="openRowContextMenu(entry, $event)"
                                @hover-start="startRowHover(entry, $event)"
                                @hover-end="clearHoverCard"
                                @rename-start="startInlineRename(entry)"
                                @rename-save="saveInlineRename(entry, $event)"
                                @rename-cancel="cancelInlineRename"
                                @dragstart="startThreadDrag(entry, group.key, $event)"
                                @dragover="(e, p) => onThreadRowDragOver(entry, group, e, p)"
                                @dragleave="onThreadRowDragLeave(entry, group.key)"
                                @drop="(e, p) => dropThreadOnGroup(group, threadKey(entry.agentName, entry.session.id), p, e)"
                                @dragend="clearThreadDragState"
                              />
                            </li>
                            <li v-if="hiddenGroupCount(group) > 0" class="agents-threads-show-more-item">
                              <button
                                type="button"
                                class="agents-threads-show-more"
                                data-testid="thread-group-show-more"
                                @click="setGroupExpanded(group.key, true)"
                              >
                                Show {{ hiddenGroupCount(group) }} More
                              </button>
                            </li>
                            <li
                              v-else-if="!searchQuery.trim() && expandedGroupLists[group.key] && group.items.length > groupPageLimit(group)"
                              class="agents-threads-show-more-item"
                            >
                              <button
                                type="button"
                                class="agents-threads-show-more"
                                data-testid="thread-group-show-less"
                                @click="setGroupExpanded(group.key, false)"
                              >
                                Show Less
                              </button>
                            </li>
                          </ul>
                        </div>
                      </div>
                    </Transition>
                  </section>
                </div>
              </div>
              </div>
            </aside>
          </template>

          <template #heading="{ titleControl }">
            <AIConversationIdentity class="agents-agent-heading" :class="{ 'agents-agent-heading--mobile': mobileViewport }">
              <template #icon>
                <Bot :size="16" :stroke-width="1.75" aria-hidden="true" />
              </template>
              <template #title>
                <h1 v-if="mobileViewport" class="agents-mobile-thread-title">{{ titleControl.title }}</h1>
                <ChatTitleControl v-else v-bind="titleControl" />
              </template>
              <template #context>
                <span v-if="mobileViewport" class="agents-threads-agent-subtitle">{{ activeAgentDisplayName }}</span>
                <button
                  v-else
                  type="button"
                  class="agents-threads-agent-link"
                  :aria-label="`Configure ${activeAgentDisplayName}`"
                  @click="navigateWithThreadReturn({ kind: 'agent', name: activeAgent, tab: 'config' })"
                >
                  {{ activeAgentDisplayName }}
                </button>
              </template>
            </AIConversationIdentity>
          </template>

          <template #actions>
            <ProjectOverviewPopover
              v-if="activeProjectName && !mobileViewport"
              :project-name="activeProjectName"
              :project="activeProject"
              :projects="activeThreadProjects"
              :pull-requests="mergedPullRequests"
              :can-dismiss-pull-requests="Boolean(activeSessionID && !drilledChild)"
              :can-unlink="Boolean(activeSessionID && activeHomeProject && activeProjectName === activeHomeProject && !drilledChild)"
              @open-project="emit('navigate', { kind: 'project', name: activeProjectName })"
              @select-project="selectWorkbenchProject"
              @share="shareDialogOpen = true"
              @unlink="unlinkActiveProject"
              @dismiss-pull-request="dismissPullRequest"
            />
            <LocalProjectOverviewPopover
              v-else-if="activeLocalProjectOverview && !mobileViewport"
              :display-name="activeLocalProjectOverview.displayName"
              :edge-name="activeLocalProjectOverview.edgeName"
              :edge-kind="activeLocalProjectOverview.edgeKind"
              :mode="activeLocalProjectOverview.mode"
              :branch="activeLocalProjectOverview.branch"
              :folders="activeLocalProjectOverview.folders"
              :pull-requests="mergedPullRequests"
              :can-dismiss-pull-requests="Boolean(activeSessionID && !drilledChild)"
              :can-open-code="Boolean(activeSessionID)"
              :allow-new-thread="Boolean(activeLocalProjectOverview.localProject)"
              :can-manage-on-edge="Boolean(activeLocalProjectOverview.edgeName)"
              @open-code="openLocalCodeTab"
              @new-thread="startThreadInActiveLocalProject"
              @manage-edge="openActiveEdgeDetail"
              @dismiss-pull-request="dismissPullRequest"
            />
            <ThreadOverviewPopover
              v-else-if="(mergedPullRequests.length || activeTouchedProjectItems.length) && !mobileViewport"
              :pull-requests="mergedPullRequests"
              :projects="activeTouchedProjectItems"
              :can-dismiss-pull-requests="Boolean(activeSessionID && !drilledChild)"
              :session-key="activeSessionID"
              @select-project="openProjectInWorkbench"
              @dismiss-pull-request="dismissPullRequest"
            />

            <button
              v-if="!workbenchVisible"
              class="agents-workbench-toggle"
              :class="{ 'agents-workbench-toggle--chip': mobileViewport && workbench.tabs.length > 0 }"
              type="button"
              :aria-controls="domID('threads-workbench')"
              data-agent-workbench-toggle
              aria-expanded="false"
              :aria-label="workbenchButtonLabel"
              :title="workbenchButtonLabel"
              @click="toggleWorkbench"
            >
              <span v-if="mobileViewport && workbench.tabs.length > 0" class="agents-workbench-toggle__chip-pill">
                <PanelRight :stroke-width="1.75" aria-hidden="true" />
                <span class="agents-workbench-toggle__count" aria-hidden="true">{{ workbenchBadgeCount }}</span>
              </span>
              <PanelRight v-else :stroke-width="1.75" aria-hidden="true" />
            </button>
            <button
              v-if="mobileViewport"
              class="agents-workbench-toggle agents-mobile-details-btn"
              type="button"
              aria-label="Thread details"
              title="Thread details"
              aria-haspopup="dialog"
              :aria-expanded="mobileDetailsOpen ? 'true' : 'false'"
              data-testid="threads-mobile-details-btn"
              @click="mobileDetailsOpen = true"
            >
              <MoreHorizontal :stroke-width="1.9" aria-hidden="true" />
            </button>
          </template>
        </AgentChat>
        <div v-else-if="agentsLoadError" class="agents-threads-empty-workspace" role="status">
          <InlineNotification
            tone="error"
            title="Could not load agents"
            :message="agentsLoadError"
            action-label="Retry"
            :action-busy="store.agents.loading"
            @action="store.refresh('agents')"
          />
        </div>
        <div v-else-if="unresolvedThread" class="agents-threads-empty-workspace" role="status">
          <template v-if="loadError">
            <InlineNotification
              tone="error"
              title="Could not load thread"
              :message="loadError"
              action-label="Retry"
              :action-busy="loadingThreads"
              @action="loadAllThreads()"
            />
            <button type="button" class="k-btn k-btn--ghost" @click="emit('navigate', { kind: 'threads' })">
              Back to Threads
            </button>
          </template>
          <template v-else>
            <p class="agents-threads-empty-workspace__title">Thread not found</p>
            <p class="agents-threads-empty-workspace__desc">This conversation does not exist, was deleted, or is private to its creator.</p>
            <button type="button" class="k-btn k-btn--primary" @click="emit('navigate', { kind: 'threads' })">
              Start a new thread
            </button>
          </template>
        </div>
        <div v-else-if="noWorkspaceAgents" class="agents-threads-zero-shell">
          <button
            v-if="mobileViewport && railOpen"
            class="agents-mobile-rail-backdrop"
            type="button"
            aria-label="Close threads"
            @click="railOpen = false"
          />
          <aside
            class="agents-threads-rail"
            :class="{ 'is-open': railOpen, 'agents-threads-rail--mobile-open': mobileViewport && railOpen }"
            :aria-hidden="!railOpen ? 'true' : undefined"
            :inert="!railOpen"
            aria-label="Workspace threads"
          >
            <div class="agents-threads-rail__inner">
              <div class="agents-threads-top">
                <div class="agents-threads-top__bar">
                  <div class="agents-threads-header-row">
                    <button
                      type="button"
                      class="k-ai-conversation-rail__create agents-threads-new-btn"
                      title="New thread"
                      :disabled="bootstrappingAgent"
                      @click="zeroStateRef?.focusComposer()"
                    >
                      <Plus class="k-ai-conversation-rail__button-icon" :stroke-width="1.75" aria-hidden="true" />
                      New thread
                    </button>
                  </div>
                </div>
                <div class="agents-threads-zero-search">
                  <Search :size="14" :stroke-width="1.75" aria-hidden="true" />
                  <input type="text" placeholder="Search threads…" aria-label="Search threads" disabled />
                </div>
              </div>
              <div class="k-ai-conversation-rail__list">
                <div class="k-ai-conversation-rail__empty agents-threads-empty-state">
                  No threads yet — your first conversation will appear here.
                </div>
              </div>
            </div>
          </aside>
          <div class="agents-threads-zero-main">
            <div class="agents-threads-zero-topbar">
              <button
                v-if="mobileViewport && api.ctx?.openNavigation"
                type="button"
                class="agents-desktop-rail-toggle agents-threads-rail-toggle"
                title="Open workspace navigation"
                aria-label="Open workspace navigation"
                @click="api.ctx?.openNavigation?.()"
              >
                <Menu aria-hidden="true" />
              </button>
              <button
                v-else
                type="button"
                class="agents-desktop-rail-toggle agents-threads-rail-toggle"
                :aria-expanded="railOpen ? 'true' : 'false'"
                title="Toggle threads panel"
                aria-label="Toggle threads panel"
                @click="railOpen = !railOpen"
              >
                <PanelLeft aria-hidden="true" />
              </button>
              <span class="agents-threads-zero-topbar__label">Threads</span>
            </div>
            <ThreadsZeroAgentsState
              ref="zeroStateRef"
              :store="store"
              :api="api"
              :submitting="bootstrappingAgent"
              :error="bootstrapError"
              @send="sendFromZeroAgents"
              @create-agent="emit('navigate', { kind: 'create', resource: 'agent' })"
              @open-models="(path, event) => openAIModels(path, event)"
            />
          </div>
        </div>
        <AIThreadsSkeleton v-else label="Loading threads…" />
      </template>

      <template #workbench-header="{ mobile }">
        <AgentWorkbenchHeader
          :tabs="workbench.tabs"
          :active="workbenchTab"
          @select="selectWorkbenchTab"
          @close="closeWorkbenchTab"
          @reorder="reorderWorkbenchTabs"
          @new-tab="openWorkbenchLauncherTab"
        >
          <template #mobile-sheet-extra="{ closeSheet }">
            <template v-if="activeSideQuestionTab?.sideQuestion">
              <div class="k-ai-mobile-sheet__desc">Side question actions</div>
              <button
                type="button"
                class="k-ai-mobile-sheet__action-row"
                :disabled="!activeSideQuestionTab.sideQuestion.sessionId || sideQuestionActioningID === activeSideQuestionTab.id"
                @click="closeSheet(); continueSideQuestionAsConversation(activeSideQuestionTab)"
              >
                <MessageSquareShare :size="16" :stroke-width="1.75" aria-hidden="true" />
                <span>Continue as conversation</span>
              </button>
              <button
                type="button"
                class="k-ai-mobile-sheet__action-row k-ai-mobile-sheet__action-row--danger"
                :disabled="sideQuestionActioningID === activeSideQuestionTab.id"
                @click="closeSheet(); deleteSideQuestion(activeSideQuestionTab)"
              >
                <Trash2 :size="16" :stroke-width="1.75" aria-hidden="true" />
                <span>Delete side question</span>
              </button>
            </template>
          </template>
        </AgentWorkbenchHeader>
        <div v-if="!mobile" class="agents-workbench-header-actions">
          <button
            type="button"
            class="agents-workbench-toggle agents-workbench-maximize"
            data-agent-workbench-maximize
            :aria-pressed="workbenchMaximized ? 'true' : 'false'"
            :aria-label="workbenchMaximized ? 'Restore pane' : 'Maximize pane'"
            :data-k-tip="workbenchMaximized ? 'Restore pane' : 'Maximize pane'"
            @click="toggleWorkbenchMaximize"
          >
            <Minimize v-if="workbenchMaximized" :stroke-width="1.75" aria-hidden="true" />
            <Maximize v-else :stroke-width="1.75" aria-hidden="true" />
          </button>
          <button
            class="agents-workbench-toggle"
            type="button"
            :aria-controls="domID('threads-workbench')"
            data-agent-workbench-toggle
            aria-expanded="true"
            aria-label="Hide workbench"
            data-k-tip="Hide workbench"
            @click="toggleWorkbench"
          >
            <PanelRight :stroke-width="1.75" aria-hidden="true" />
          </button>
        </div>
      </template>

      <template #workbench>
        <AgentWorkbench
          :active="workbenchTab"
          :tabs="workbench.tabs"
          :has-project="!!activeProjectName"
          :has-edge-workspace="activeSessionHasEdgeWorkspace"
          :has-delegated="delegatedGroups.length > 0"
          :side-question-tabs="openSideQuestionTabs"
          :ui-mock-tabs="openUIMockTabs"
          :subagent-tabs="openSubagentTabs"
          :attachment-tabs="openAttachmentTabs"
        >
          <template v-if="activeProjectName" #preview>
            <ProjectPreviewPane
              :api="api"
              :project-name="activeProjectName"
              :agent-name="activeAgent"
              :thread-scope="activeSessionID || chatRef?.draftScope || ''"
              :can-annotate="Boolean(activeAgent)"
              :assistant-busy="Boolean(chatRef?.hasActiveTurn?.())"
              :active="workbenchVisible && workbenchTab === 'preview'"
              :refresh-tick="projectRefreshTick"
              @open-tab="selectWorkbenchTab($event as WorkbenchTab)"
              @template-changed="onProjectTemplateChanged"
            />
          </template>
          <template v-if="activeProjectName || (activeSessionHasEdgeWorkspace && activeSessionID)" #code>
            <ProjectCodePane
              v-if="activeProjectName"
              :api="api"
              :project-name="activeProjectName"
              :active="workbenchVisible && workbenchTab === 'code'"
              :refresh-tick="projectRefreshTick"
              :open-request="codeFileOpenRequest"
            />
            <EdgeWorkspaceCodePane
              v-else-if="activeSessionHasEdgeWorkspace && displayedCodeSessionID"
              :api="api"
              :agent="displayedCodeAgent"
              :session-id="displayedCodeSessionID"
              :active="workbenchVisible && workbenchTab === 'code'"
              :refresh-token="changesRefreshToken"
              :project-title="activeLocalProjectOverview?.displayName"
              :edge-name="activeLocalProjectOverview?.edgeName"
              :open-request="codeFileOpenRequest"
              :open-diff-nonce="codeDiffOpenNonce"
            />
          </template>
          <template v-if="delegatedGroups.length > 0" #delegated>
            <DelegatedWorkbenchPane
              :groups="delegatedGroups"
              :active-child-session-id="drilledChild?.sessionId"
              :loading="delegatedLoading"
              :error="delegatedError"
              :busy-request-ids="delegatedBusyRequestIds"
              :busy-action="delegatedBusyAction"
              :show-diff-action="canShowDelegatedDiff"
              @open-child="openDelegatedChild"
              @open-child-diff="openDelegatedChildDiff"
              @invoke-action="invokeDelegatedAction"
              @respond-request="respondDelegatedRequest"
            />
          </template>
          <template v-if="activeProjectName" #publishing>
            <ProjectPublishingPane
              :api="api"
              :project-name="activeProjectName"
              :active="workbenchVisible && workbenchTab === 'publishing'"
              :refresh-tick="projectRefreshTick"
              @open-share="shareDialogOpen = true"
              @open-tab="selectWorkbenchTab($event as WorkbenchTab)"
              @promoted="store.refresh('projects')"
            />
          </template>
          <template v-if="activeProjectName" #history>
            <ProjectHistoryPane
              :api="api"
              :project-name="activeProjectName"
              :active="workbenchVisible && workbenchTab === 'history'"
              :refresh-tick="projectRefreshTick"
              @restored="projectRefreshTick++"
            />
          </template>
          <template v-if="activeProjectName" #integrations>
            <ProjectIntegrationsPane
              :store="store"
              :api="api"
              :project-name="activeProjectName"
              :active="workbenchVisible && workbenchTab === 'integrations'"
              @open-share="shareDialogOpen = true"
              @open-tab="selectWorkbenchTab($event as WorkbenchTab)"
            />
          </template>
          <template v-if="activeProjectName" #project-settings>
            <ProjectSettingsPane
              :store="store"
              :api="api"
              :project-name="activeProjectName"
              :refresh-tick="projectRefreshTick"
              @unlink="unlinkActiveProject"
              @deleted="handleProjectDeleted"
              @template-changed="onProjectTemplateChanged"
            />
          </template>
          <template #side-question="{ tab }">
            <div v-if="tab.sideQuestion && activeAgent" class="agents-side-question-pane">
              <div class="agents-side-question-head">
                <span
                  class="agents-side-question-head__title"
                  data-testid="side-question-head-title"
                  :title="formatSideQuestionHeading(tab.title)"
                >
                  {{ formatSideQuestionHeading(tab.title) }}
                </span>
                <div class="agents-side-question-head__actions">
                  <PresenceStack
                    :viewers="sideQuestionPresenceFor(tab.id).viewers"
                    :state="sideQuestionPresenceFor(tab.id).state"
                    compact
                    hide-when-empty
                    heading="Also viewing"
                    :max-visible="2"
                  />
                  <button
                    type="button"
                    class="agents-side-question-head__btn"
                    data-testid="side-question-continue-btn"
                    :disabled="!tab.sideQuestion.sessionId || sideQuestionActioningID === tab.id"
                    title="Continue as a conversation"
                    aria-label="Continue as a conversation"
                    @click="continueSideQuestionAsConversation(tab)"
                  >
                    <MessageSquareShare :size="15" :stroke-width="1.75" aria-hidden="true" />
                  </button>
                  <button
                    type="button"
                    class="agents-side-question-head__btn agents-side-question-head__btn--danger"
                    data-testid="side-question-delete-btn"
                    :disabled="sideQuestionActioningID === tab.id"
                    title="Delete side question"
                    aria-label="Delete side question"
                    @click="deleteSideQuestion(tab)"
                  >
                    <Trash2 :size="15" :stroke-width="1.75" aria-hidden="true" />
                  </button>
                </div>
              </div>
              <AgentChat
                :ref="el => setSideQuestionChatRef(tab.id, el)"
                class="agents-side-question-chat"
                compact
                hide-rail
                :store="store"
                :api="api"
                :name="activeAgent"
                :thread-id="tab.sideQuestion.sessionId"
                :pending-project="activeProjectName || undefined"
                :projects="projectsList"
                :readiness="readiness"
                :can-switch-agent="false"
                :side-question="tab.sideQuestion"
                :side-question-visibility="activeSessionVisibility"
                :presence-active="workbenchVisible && workbenchTab === tab.id"
                :draft-scope-suffix="tab.sideQuestion.draftKey"
                :can-open-project-in-workbench="true"
                :can-open-file-in-workbench="true"
                @not-ready="rearmReadiness"
                @session-created="onSideQuestionSessionCreated(tab.id, $event)"
                @session-change="onSideQuestionSessionChange(tab.id, $event)"
                @presence-state="setSideQuestionPresence(tab.id, $event)"
                @navigate="handleChatNavigate"
                @open-skills="openSkillsRoute"
                @open-project="openProjectInWorkbench"
                @open-file="openFileInWorkbench"
                @turn-notification="handleThreadNotification"
                @turn-status="onAgentTurnStatus"
              />
            </div>
          </template>
          <template #ui-mock="{ tab }">
            <GenerativeUIView
              v-if="resolveUIMockForTab(tab)"
              :ui="resolveUIMockForTab(tab)!"
              :theme="api.ctx.theme"
              mode="workbench"
              :can-build-as-app="true"
              @build-as-app="buildMockAsApp"
            />
            <div v-else class="agents-genui-empty">Loading interactive mock…</div>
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
              :active="workbenchVisible && workbenchTab === 'launcher'"
              :project-name="activeProjectName || undefined"
              :has-edge-workspace="activeSessionHasEdgeWorkspace"
              :local-project-name="activeLocalProjectOverview?.displayName"
              :agent-name="activeAgentDisplayName"
              :can-create-side-question="Boolean(activeSessionID && activeAgent)"
              :side-questions="activeThreadSideQuestions.map(entry => ({
                id: entry.session.id,
                title: entryTitle(entry),
                updatedAt: entry.session.updatedAt,
              }))"
              :ui-mocks="activeThreadUIMocks.map(mock => ({
                id: mock.id,
                title: mock.title,
                summary: mock.summary,
              }))"
              :pull-requests="mergedPullRequests"
              :delegated-groups="delegatedGroups"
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
              @new-side-question="openNewSideQuestion()"
              @open-side-question="reopenSideQuestion"
              @open-ui-mock="openUIMockByID"
              @open-pull-request="openPullRequestExternal"
              @open-subagent="openSubagentByID"
              @open-delegated="selectWorkbenchLauncherTab('delegated')"
              @configure-agent="openAgentConfigFromWorkbench"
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

    <ThreadRowMenu
      :open="Boolean(menuEntry)"
      :anchor-el="menuAnchorEl"
      :anchor-point="menuAnchorPoint"
      :entry="menuEntry"
      :pinned="Boolean(menuEntry && pinnedKeySet.has(threadKey(menuEntry.agentName, menuEntry.session.id)))"
      :unread="Boolean(menuEntry && unreadKeySet.has(threadKey(menuEntry.agentName, menuEntry.session.id)))"
      :busy="Boolean(actioningKey)"
      :projects="projectsList"
      :folders="allFolderNames"
      :current-project="menuEntryProject"
      :current-folder="menuEntryFolder"
      :can-share="canShareEntry(menuEntry)"
      @close="closeRowMenu"
      @rename="menuEntry && startInlineRename(menuEntry)"
      @toggle-pin="menuEntry && togglePinThread(menuEntry)"
      @toggle-unread="menuEntry && toggleUnreadThread(menuEntry)"
      @move="menuEntry && moveThread(menuEntry, $event)"
      @share="menuEntry && shareThread(menuEntry)"
      @copy-link="menuEntry && copyThreadLink(menuEntry)"
      @copy-id="menuEntry && copyThreadID(menuEntry)"
      @copy-transcript="menuEntry && copyThreadTranscript(menuEntry)"
      @toggle-archive="menuEntry && toggleArchiveThread(menuEntry)"
      @delete="menuEntry && deleteThread(menuEntry)"
    />

    <ProjectGroupMenu
      :open="Boolean(projectMenuGroup)"
      :anchor-el="projectMenuAnchorEl"
      :anchor-point="projectMenuAnchorPoint"
      :group="projectMenuGroup"
      :display-name="projectMenuGroup ? projectGroupDisplayName(projectMenuGroup) : ''"
      :pinned="Boolean(projectMenuGroup && pinnedProjectKeySet.has(projectMenuGroup.key))"
      :busy="Boolean(actioningKey)"
      :can-open-workbench="projectMenuCanOpenWorkbench"
      :can-open-settings="projectMenuCanOpenSettings"
      :can-delete="projectMenuCanDelete"
      :archivable-thread-count="projectMenuArchivableThreadCount"
      :deletable-thread-count="projectMenuDeletableThreadCount"
      @close="closeProjectMenu"
      @toggle-pin="projectMenuGroup && togglePinProjectGroup(projectMenuGroup)"
      @copy-name="projectMenuGroup && copyProjectGroupName(projectMenuGroup)"
      @open-workbench="projectMenuGroup && openProjectInWorkbench(projectMenuGroup.label)"
      @open-settings="projectMenuGroup && openProjectGroupSettings(projectMenuGroup)"
      @delete-project="projectMenuGroup && deleteProjectGroup(projectMenuGroup)"
      @archive-threads="projectMenuGroup && archiveRemovedGroupThreads(projectMenuGroup)"
      @delete-threads="projectMenuGroup && deleteRemovedGroupThreads(projectMenuGroup)"
    />

    <LocalProjectModal
      :open="editingLocalProjectModal.open && Boolean(editingLocalProjectCatalog)"
      :client="localProjectEdgeClient"
      :agent-name="editingLocalProjectModal.agentName"
      :catalog="editingLocalProjectCatalog"
      :editing-project="editingLocalProjectModal.project"
      @close="closeLocalProjectSettingsModal"
      @created="onLocalProjectModalSaved"
      @removed="onLocalProjectModalRemoved"
    />

    <ThreadHoverCard
      :open="railOpen && hoverCardOpen && Boolean(hoveredEntry) && !menuEntry && !projectMenuGroup && !filterMenuOpen && !renamingKey"
      :anchor-rect="hoveredRect"
      :title="hoveredCardData.title"
      :group-kind="hoveredCardData.groupKind"
      :group-label="hoveredCardData.groupLabel"
      :agent-display-name="hoveredCardData.agentDisplayName"
      :agent-tone-class="hoveredCardData.agentToneClass"
      :model-label="hoveredCardData.modelLabel"
      :effort-label="hoveredCardData.effortLabel"
      :provider-brand="hoveredCardData.providerBrand"
      :updated-label="hoveredCardData.updatedLabel"
      :archived="hoveredCardData.archived"
      :visibility="hoveredCardData.visibility"
      :creator-label="hoveredCardData.creatorLabel"
    />

    <ThreadNewFolderDialog
      :open="newFolderOpen"
      :existing-folders="allFolderNames"
      @create="submitNewFolder"
      @close="newFolderOpen = false"
    />

    <ThreadSidebarMenu
      :open="filterMenuOpen"
      :anchor-el="filterBtnRef"
      :prefs="sidebarPrefs"
      :archived-only="archivedOnly"
      :show-removed-projects="showRemovedProjects"
      :removed-project-count="removedProjectGroupCount"
      :unread-only="unreadOnly"
      :visibility-filter="visibilityFilter"
      :agent-filter="agentFilter"
      :agents="sidebarAgentOptions"
      :total-active-count="sourceEntries.length"
      :unread-count="unreadKeys.length"
      :notification-sound="notificationSoundEnabled"
      :notification-sound-supported="notificationSoundSupported"
      :show-thinking="showThinking"
      @close="filterMenuOpen = false"
      @update:group-by="updateSidebarPrefs({ groupBy: $event })"
      @update:sort-by="updateSidebarPrefs({ sortBy: $event })"
      @update:archived-only="archivedOnly = $event"
      @update:show-removed-projects="showRemovedProjects = $event"
      @update:unread-only="unreadOnly = $event"
      @update:visibility-filter="visibilityFilter = $event"
      @update:agent-filter="selectSidebarAgentFilter"
      @update:subtitle="updateSidebarPrefs({ subtitle: $event })"
      @update:show-provider-icon="updateSidebarPrefs({ showProviderIcon: $event })"
      @update:show-timestamp="updateSidebarPrefs({ showTimestamp: $event })"
      @toggle-notification-sound="toggleNotificationSound"
      @toggle-show-thinking="toggleShowThinking"
      @mark-all-read="markAllThreadsRead"
    />
    <AIMobileSheet
      :open="mobileDetailsOpen"
      title="Thread details"
      test-id="threads-mobile-details-sheet"
      @close="mobileDetailsOpen = false"
    >
      <div class="k-ai-mobile-sheet__summary" data-testid="threads-mobile-details-summary">
        <div class="k-ai-mobile-sheet__summary-title">{{ activeThreadHeaderTitle }}</div>
        <div class="k-ai-mobile-sheet__summary-meta">
          <span v-if="activeAgentDisplayName">{{ activeAgentDisplayName }}</span>
          <span v-if="activeAgentDisplayName" aria-hidden="true">·</span>
          <span>{{ activeSessionVisibility === 'shared' ? 'Shared with workspace' : 'Private · Only you' }}</span>
        </div>
      </div>

      <div class="k-ai-mobile-sheet__divider" role="separator" />
      <div class="k-ai-mobile-sheet__section-label">Thread</div>
      <button
        v-if="!activeSessionID"
        type="button"
        class="k-ai-mobile-sheet__action-row"
        @click="onMobileDetailsToggleDraftVisibility"
      >
        <Users v-if="activeSessionVisibility === 'shared'" :size="16" :stroke-width="1.75" aria-hidden="true" />
        <Lock v-else :size="16" :stroke-width="1.75" aria-hidden="true" />
        <span>Visibility: {{ activeSessionVisibility === 'shared' ? 'Shared' : 'Private' }} (tap to switch)</span>
      </button>
      <button
        v-else-if="activeSessionVisibility === 'private' && activeChatVisibilityState?.canShare && !drilledChild"
        type="button"
        class="k-ai-mobile-sheet__action-row"
        :disabled="Boolean(activeChatVisibilityState?.busy)"
        @click="onMobileDetailsShareThread"
      >
        <MessageSquareShare :size="16" :stroke-width="1.75" aria-hidden="true" />
        <span>Share thread with workspace</span>
      </button>
      <div
        v-else-if="activeSessionVisibility === 'private'"
        class="k-ai-mobile-sheet__meta-row"
        data-testid="threads-mobile-details-visibility-readonly"
      >
        <Lock :size="16" :stroke-width="1.75" aria-hidden="true" />
        <span>Private — only you can view this thread</span>
      </div>
      <button
        v-else-if="activeChatVisibilityState?.shareUrl"
        type="button"
        class="k-ai-mobile-sheet__action-row"
        @click="onMobileDetailsCopyShareUrl"
      >
        <Users :size="16" :stroke-width="1.75" aria-hidden="true" />
        <span>Copy shared thread link</span>
      </button>
      <div
        v-else
        class="k-ai-mobile-sheet__meta-row"
        data-testid="threads-mobile-details-visibility-readonly"
      >
        <Users :size="16" :stroke-width="1.75" aria-hidden="true" />
        <span>Shared with everyone in this workspace</span>
      </div>
      <button
        v-if="activeSessionID && !drilledChild"
        type="button"
        class="k-ai-mobile-sheet__action-row"
        @click="openMobileHeaderRename"
      >
        <Pencil :size="16" :stroke-width="1.75" aria-hidden="true" />
        <span>Rename thread</span>
      </button>

      <template v-if="activeProjectName">
        <div class="k-ai-mobile-sheet__divider" role="separator" />
        <div class="k-ai-mobile-sheet__section-label">Project</div>
        <button
          type="button"
          class="k-ai-mobile-sheet__action-row"
          @click="mobileDetailsOpen = false; emit('navigate', { kind: 'project', name: activeProjectName })"
        >
          <AppWindow :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span>Open project: {{ projectDisplayTitle(activeProjectName) }}</span>
          <ChevronRight :size="15" aria-hidden="true" style="margin-left:auto" />
        </button>
        <button
          type="button"
          class="k-ai-mobile-sheet__action-row"
          @click="mobileDetailsOpen = false; shareDialogOpen = true"
        >
          <MessageSquareShare :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span>Share project</span>
        </button>
        <template v-if="activeThreadProjects.length > 1">
          <button
            v-for="proj in activeThreadProjects.filter(p => p.name !== activeProjectName)"
            :key="proj.name"
            type="button"
            class="k-ai-mobile-sheet__action-row"
            @click="mobileDetailsOpen = false; selectWorkbenchProject(proj.name)"
          >
            <AppWindow :size="16" :stroke-width="1.75" aria-hidden="true" />
            <span>Switch to {{ projectDisplayTitle(proj.name) }}</span>
          </button>
        </template>
        <button
          v-if="activeSessionID && activeHomeProject && activeProjectName === activeHomeProject && !drilledChild"
          type="button"
          class="k-ai-mobile-sheet__action-row k-ai-mobile-sheet__action-row--danger"
          @click="mobileDetailsOpen = false; unlinkActiveProject()"
        >
          <Link2Off :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span>Unlink project</span>
        </button>
      </template>
      <template v-else-if="activeLocalProjectOverview">
        <div class="k-ai-mobile-sheet__divider" role="separator" />
        <div class="k-ai-mobile-sheet__section-label">Local project</div>
        <div class="k-ai-mobile-sheet__meta-row">
          <FolderGit2 :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span>
            {{ activeLocalProjectOverview.displayName }} · {{ activeLocalProjectOverview.edgeName }}
            <span v-if="activeLocalProjectOverview.branch"> ({{ activeLocalProjectOverview.branch }})</span>
          </span>
        </div>
        <button
          v-if="activeSessionID"
          type="button"
          class="k-ai-mobile-sheet__action-row"
          @click="mobileDetailsOpen = false; openLocalCodeTab()"
        >
          <FolderGit2 :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span>Open code</span>
        </button>
        <button
          v-if="activeLocalProjectOverview.localProject"
          type="button"
          class="k-ai-mobile-sheet__action-row"
          @click="mobileDetailsOpen = false; startThreadInActiveLocalProject()"
        >
          <Plus :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span>New thread in project</span>
        </button>
        <button
          v-if="activeLocalProjectOverview.edgeName"
          type="button"
          class="k-ai-mobile-sheet__action-row"
          @click="mobileDetailsOpen = false; openActiveEdgeDetail($event)"
        >
          <Server :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span>Manage on edge</span>
          <ChevronRight :size="15" aria-hidden="true" style="margin-left:auto" />
        </button>
      </template>
      <template v-else-if="activeTouchedProjectItems.length">
        <div class="k-ai-mobile-sheet__divider" role="separator" />
        <div class="k-ai-mobile-sheet__section-label">Projects in this thread</div>
        <button
          v-for="proj in activeTouchedProjectItems"
          :key="proj.name"
          type="button"
          class="k-ai-mobile-sheet__action-row"
          @click="mobileDetailsOpen = false; openProjectInWorkbench(proj.name)"
        >
          <AppWindow :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span>Open {{ projectDisplayTitle(proj.name) }}</span>
          <ChevronRight :size="15" aria-hidden="true" style="margin-left:auto" />
        </button>
      </template>

      <template v-if="mergedPullRequests.length">
        <div class="k-ai-mobile-sheet__divider" role="separator" />
        <ThreadPullRequestsSection
          :pull-requests="mergedPullRequests"
          :can-dismiss="Boolean(activeSessionID && !drilledChild)"
          @select="mobileDetailsOpen = false"
          @dismiss="dismissPullRequest"
        />
      </template>

      <template v-if="activeSessionID && mountedDocksList.length">
        <div class="k-ai-mobile-sheet__divider" role="separator" />
        <div class="k-ai-mobile-sheet__section-label">Tools</div>
        <button
          v-for="dock in mountedDocksList"
          :key="dock.addon"
          type="button"
          class="k-ai-mobile-sheet__action-row"
          @click="mobileDetailsOpen = false; openDockForPage(liveCtx, dock.addon)"
        >
          <PanelRight :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span>{{ dock.displayName }}</span>
        </button>
      </template>

      <template v-if="activeAgent || liveCtx?.openNavigation">
        <div class="k-ai-mobile-sheet__divider" role="separator" />
        <div class="k-ai-mobile-sheet__section-label">{{ activeAgent && liveCtx?.openNavigation ? 'Agent & Navigation' : activeAgent ? 'Agent' : 'Navigation' }}</div>
        <button
          v-if="activeAgent"
          type="button"
          class="k-ai-mobile-sheet__action-row"
          @click="mobileDetailsOpen = false; navigateWithThreadReturn({ kind: 'agent', name: activeAgent, tab: 'config' })"
        >
          <Bot :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span>Configure {{ activeAgentDisplayName }}</span>
          <ChevronRight :size="15" aria-hidden="true" style="margin-left:auto" />
        </button>
        <button
          v-if="liveCtx?.openNavigation"
          type="button"
          class="k-ai-mobile-sheet__action-row"
          data-testid="threads-mobile-details-workspace-menu-btn"
          @click="mobileDetailsOpen = false; liveCtx?.openNavigation?.()"
        >
          <Menu :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span>Workspace menu</span>
          <ChevronRight :size="15" aria-hidden="true" style="margin-left:auto" />
        </button>
      </template>
    </AIMobileSheet>
  </div>
</template>
