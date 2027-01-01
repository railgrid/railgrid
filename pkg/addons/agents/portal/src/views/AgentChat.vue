<script setup lang="ts">
// An agent's conversation: v1's AgentChat.vue on the shared assistant
// engine's chat verbs. The session rail lists `session-list`; opening one follows
// its journal (`events`, from the start, then live, resuming after a drop)
// through chat/follow.ts into chat/reducer.ts, whose projection is what the
// transcript renders. Sending starts a `turn`, or `steer`s the active one;
// Stop `interrupt`s it; approvals and questions are answered with `respond`.
//
// The composer is v1's rich composer (components/AgentRichComposer.vue):
// files are picked, pasted or dropped, uploaded as drafts with the
// `attachments` verb and sent with the turn by id; a sent message shows the
// files it carried. A new chat gets its session id in the browser, so files
// can be attached before the first message creates it.
//
// Skill commands use AgentRichComposer.
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, useSlots, watch } from 'vue'
import { ArrowDown, ArrowLeft, ArrowRight, Check, Circle, Loader2, MessageSquare, MessageSquarePlus, PanelLeft, TriangleAlert } from 'lucide-vue-next'
import AIComposer from '@portal/agentkit/AIComposer.vue'
import AIConversationHeader from '@portal/agentkit/AIConversationHeader.vue'
import AIConversationLayout from '@portal/agentkit/AIConversationLayout.vue'
import AIConversationRail from '@portal/agentkit/AIConversationRail.vue'
import RenameChatDialog from '@portal/agentkit/AIConversationRenameDialog.vue'
import AIConversationTurn from '@portal/agentkit/AIConversationTurn.vue'
import AITurnProgress from '@portal/agentkit/AITurnProgress.vue'
import AIWelcomeHero from '@portal/agentkit/AIWelcomeHero.vue'
import AIAgentModelMenu, { type AIAgentMenuChoice, type AIModelMenuChoice } from '@portal/agentkit/AIAgentModelMenu.vue'
import AIPrimaryAction from '@portal/agentkit/AIPrimaryAction.vue'
import AITextSelectionMenu from '@portal/agentkit/AITextSelectionMenu.vue'
import AITranscript from '@portal/agentkit/AITranscript.vue'
import AITypingIndicator from '@portal/agentkit/AITypingIndicator.vue'
import type { AIConversationGroup, AIConversationItem, AIPrimaryActionState } from '@portal/agentkit/ai'
import { assistantComposerPlainContent, isHarnessSlashCommand, isPlanCommandID, isSameAgentKitQuote, MAX_AGENTKIT_COMPOSER_PARTS, MAX_AGENTKIT_QUOTE_CHARS, MAX_AGENTKIT_QUOTE_CHIPS, normalizeAgentKitCommandID, parseAgentKitActionCommand, sanitizeAgentKitQuotePart, type AgentKitAttachmentReceipt, type AgentKitComposerPart, type AgentKitQuoteInput, type AgentKitQuotePart, type AgentKitSkill, type AgentKitSlashCommand } from '@portal/agentkit/composer'
import { welcomeFirstName as extractWelcomeFirstName } from '@portal/agentkit/welcome'
import type { AgentWorkbenchSideQuestion } from '../agent-workbench'
import { detectAIModelBrand, harnessLabelForName, providerTypeForHarness } from '@portal/agentkit/modelBrand'
import { loadAgentModelPreference, saveAgentModelPreference } from '@portal/agentkit/modelPreference'
import {
  effectiveEffortForModel,
  isUnsupportedReasoningEffort,
  normalizeReasoningEffortMap,
  reasoningEffortLabel,
  reasoningOptionsForModel,
} from '@portal/agentkit/modelReasoning'
import { pageContextEnvelope } from '@portal/addons/pageContext'
import { projectStatusTag, type ProjectSummary } from '../projectsApi'
import {
  isProjectMutationToolItem,
  normalizeProjectList,
  projectFromSession,
  resolveSessionProject,
  setSessionProjectCache,
  settleSessionUnlinkCache,
  syncSessionProjectFromServer,
  takeAgentDraftHandoff,
  takeProjectPromptHandoff,
  touchedProjectsFromSession,
} from '../projectAffinity'
import { setSessionFolderCache } from '../threadFolders'
import { isHiddenSession, isSideQuestionSession, listSessionsWithTargetCount } from '../sessionPagination'
import { readAssistantThreadPins, removeAssistantThreadPin, toggleAssistantThreadPin } from '@portal/agentkit/threadPins'
import {
  markAssistantThreadRead, markAssistantThreadUnread, reconcileAssistantThreadReadState, removeAssistantThreadReadState,
} from '@portal/agentkit/threadReadState'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import PresenceStack, { type PresenceState, type PresenceViewer } from '@portal/portalkit/PresenceStack.vue'
import { normalizeActorKey, useResourcePresence } from '@portal/portalkit/useResourcePresence'
import { confirmDialog } from '@portal/portalkit/confirm'
import { failureReason, trackAddon } from '@portal/portalkit/telemetry'
import { toast } from '@portal/portalkit/toast'
import { useWorkspaceDirectory } from '@portal/portalkit/workspaceDirectory'
import { aiPageHref, ApiError, codePageHref, edgesPageHref, errorMessage, followAddonLink, isForbidden, isNotFound, type ApiClient, type EdgeSessionMeta } from '../api'
import { createAgentsEdgeWorkspaceClient, edgeFolderCatalogForAgent, edgeHarnessModelsForAgent, edgeWorkspaceFromSession, isHarnessProviderType, localProjectCatalogForEdges, modelUnreadyMessage, type WorkspaceLocalProject } from '../agent-config'
import { createSessionForDraft } from '../draftSession'
import { classifyBlockedAgent, isModelCatalogPending, type BlockedAgentRecovery } from '../blockedRecovery'
import { agentReadiness, agentSetupSteps, isNotReadyAnswer, notReadyText, type AgentReadiness } from '../readiness'
import { followSession, loadWithRetry, type FollowStatus } from '../chat/follow'
import { createTranscriptScrollController } from '../chat/transcriptScroll'
import {
  createRemoteTypingTracker,
  createTypingBroadcastController,
  parseTypingFocus,
  type TypingFocusPayload,
} from '../chat/typingPresence'
import {
  getCachedSkillCatalog,
  getCachedThread,
  invalidateCachedThread,
  loadOrDedupeSkillCatalog,
  MAX_SSE_CATCHUP_EVENTS,
  putCachedThread,
  syncThreadCacheUser,
  takeOrJoinPrefetch,
  THREAD_SNAPSHOT_LIMIT,
} from '../chat/threadCache'
import {
  activeTurn, applyHistoryPage, applyItems, applyRequests, applySnapshot, applyTurn, availableCommandsOf, configOptionsOf, emptyChatState, oldestItemSeq,
  pendingRequests, project, subagentsOf, uiArtifactsOf, type ChatState,
} from '../chat/reducer'
import { compareTimestampsDesc, mergeSessionMonotonic, pickFresherSession } from '@portal/agentkit/thread/sessionFreshness'
import {
  authorLabel, draftCommandIDs, draftKey, draftReceipts, draftSkillIDs, enrichUserWithDirectory, firstLineTitlePreview, inlineMessageParts, isOwnMessageAuthor, mergeOptimistic, newRequestID, newSessionID,
  readChatDraft, replyText, sendableContent, sendableInlineContent, sessionLoaded, settledOptimistic, writeChatDraft,
  type OptimisticMessage,
} from '../chat/view'
import AgentRichComposer from '../components/AgentRichComposer.vue'
import AgentPlanReviewCard from '../components/AgentPlanReviewCard.vue'
import { extractPlanSummary } from '../plan-summary'
import {
  effectiveConfigOptions,
  findPlanConfigOption,
  savedConfigOptionsFromSettings,
  togglePlanConfigOption,
  toolbarConfigOptions,
} from '../acp-config-options'
import ActionMenu, { type ActionMenuItem } from '@portal/portalkit/ActionMenu.vue'
import type { AvailableCommand, ConfigOption } from '../types'
import PreviewAnnotationsList from '../components/PreviewAnnotationsList.vue'
import {
  ANNOTATION_FALLBACK_PROMPT,
  annotationKey,
  capturesPending,
  emptyAnnotations,
  removeDraftAnnotationAndCleanup,
  setThreadAnnotations,
  threadAnnotations,
  turnInput as annotationTurnInput,
} from '../annotations'
import AgentApprovalCard from '../components/AgentApprovalCard.vue'
import AgentBlockedState from '../components/AgentBlockedState.vue'
import AgentQuestionCard from '../components/AgentQuestionCard.vue'
import EdgeWorkspaceTray from '@portal/agentkit/EdgeWorkspaceTray.vue'
import type { EdgeWorkspaceClient } from '@portal/agentkit/edgeWorkspace'
import { loadEdgeWorkspaceDefault, saveEdgeWorkspaceDefault, stripTransientWorkspaceFields } from '../edgeWorkspaceStorage'
import ProviderUsageHint from '../components/ProviderUsageHint.vue'
import ChatTitleControl from '../components/ChatTitleControl.vue'
import ThreadVisibilityControl from '../components/ThreadVisibilityControl.vue'
import WorkspaceActionsNav from '../components/WorkspaceActionsNav.vue'
import ThreadDockButtons from '../components/ThreadDockButtons.vue'
import { buildThreadHref, isSessionCreator } from '../threadActions'
import { inboxResolutionFailureMessage, type FailureRecoveryTarget } from '../failure-presentation'
import { pathFor, type Route } from '../routes'
import type { AppStore } from '../store'
import { activeRequestKindForTurn, isWaitingOnQuestion, pendingIsQuestion, sessionLabel, type AgentSkillCatalog, type ChatMessage, type EdgeWorkspaceSetting, type InputCapabilities, type QuestionReply, type RequestKind, type Session, type SessionSnapshot, type SubagentCall, type ToolUI, type TrackedPullRequest, type TurnStatus } from '../types'
import { useAgentDOMID, useAgentsRuntime, useAuthorityGuard, useStoreRevision } from '../vue/runtime'
import ChatMessageView from './ChatMessage.vue'
import type { VerifiedMcpAppView } from '../mcp-apps/attended'
import { mayReportProviderUsage, type AIProviderUsageEntry } from '@portal/agentkit/providerUsage'
import type { ToolApp } from '../types'
import type { ThreadNotificationEvent } from '../threadNotifications'
import { citedObjectsFromItems, indexCitedObjects, type RenderResourceCitationsOptions } from '@portal/agentkit/resourceCitations'
import { useResourceRouteCatalog } from '@portal/agentkit/useResourceRouteCatalog'
import type { FileLinkTarget } from '@portal/agentkit/fileLinks'
import { useWorkspaceFileLinks } from '../chat/useWorkspaceFileLinks'

// readiness is the Agent's, as the page follows it (vue/agentReadiness.ts):
// the composer waits for it. not-ready: a turn was refused as not ready.
// pageContext, in the console's Agents overlay, is what the person is looking
// at, appended to a new message when it is sent (@portal/addons/pageContext).
// pageSkillTags are the skill tags that page wants, sent as the turn's
// data.skillTags.
const props = withDefaults(defineProps<{ store: AppStore; api: ApiClient; name: string; threadId?: string; selectedSession?: Session; projects?: readonly ProjectSummary[]; activeProject?: string; pendingProject?: string; pendingFolder?: string; pendingEdgeWorkspacePreset?: EdgeWorkspaceSetting | null; allowHostedProjectSwitch?: boolean; initialVisibility?: 'private' | 'shared'; sideQuestionVisibility?: 'private' | 'shared'; sideQuestionCount?: number; presenceActive?: boolean; compact?: boolean; chatsOpen?: boolean; hideRail?: boolean; conversationHidden?: boolean; hideDesktopHeaderActionsOnMobile?: boolean; readiness?: AgentReadiness; pageContext?: () => string; pageSkillTags?: () => string[]; agentChoices?: readonly AIAgentMenuChoice[]; canSwitchAgent?: boolean; allowBtw?: boolean; sideQuestion?: AgentWorkbenchSideQuestion; draftScopeSuffix?: string; canOpenUiInWorkbench?: boolean; canOpenProjectInWorkbench?: boolean; canOpenAttachmentInWorkbench?: boolean; canOpenFileInWorkbench?: boolean; drilledBreadcrumb?: { parentTitle: string; role: string; agentRef: string; stateLabel: string; stateTone: 'accent' | 'warning' | 'danger' | 'success' | 'muted'; noParentChat?: boolean } | null }>(), {
  allowHostedProjectSwitch: true,
  presenceActive: true,
})
const emit = defineEmits<{ navigate: [route: Route, mode?: 'push' | 'replace']; 'open-skills': [skillID?: string]; 'not-ready': [message: string]; 'update:chatsOpen': [open: boolean]; 'session-change': [info: { id: string; title: string; provisional?: boolean }]; 'session-unavailable': [id: string]; 'session-turn-change': [info: { id: string; agent: string; activeTurnID?: string; activeTurnStatus?: TurnStatus; activeRequestKind?: RequestKind }]; 'session-created': [info: { id: string; title: string; agent: string; project: string; folder: string; visibility: 'private' | 'shared'; createdBy?: string; edgeWorkspace?: EdgeWorkspaceSetting }]; 'session-updated': [info: { agent: string; session: Session }]; 'visibility-state': [state: { visibility: 'private' | 'shared'; persisted: boolean; ready: boolean; sessionKey: string; canShare: boolean; busy: boolean; createdBy: string; hasAttachments: boolean; error: string; shareUrl: string }]; 'presence-state': [state: { viewers: PresenceViewer[]; state: PresenceState }]; 'session-project': [projectName: string]; 'session-projects': [projects: string[]]; 'project-bound': [projectName: string]; 'project-updated': [projectName: string]; 'create-in-project': [projectName: string]; 'select-agent': [agentName: string]; 'select-pending-project': [projectName: string]; 'imported-project': [projectName: string]; 'select-local-project-on-edge': [project: WorkspaceLocalProject]; 'edge-workspace-preset-consumed': []; 'invoke-btw': [question: string]; 'side-question-quote': [quote: string]; 'open-ui': [ui: ToolUI]; 'open-project': [projectName: string]; 'open-attachment': [payload: { receipt: AgentKitAttachmentReceipt; sessionID: string; agent: string }]; 'open-file': [target: FileLinkTarget]; 'ui-artifacts-change': [items: ToolUI[]]; 'open-subagent': [subagentID: string]; 'subagents-change': [items: SubagentCall[]]; 'pull-requests-change': [items: TrackedPullRequest[]]; 'turn-notification': [event: ThreadNotificationEvent]; 'turn-status': [info: { agent: string; sessionId: string; turnId?: string; status?: TurnStatus; requestKind?: RequestKind }]; 'exit-drill': [] }>()
const slots = useSlots()
const domID = useAgentDOMID()
const revision = useStoreRevision(() => props.store)
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)

const agent = computed(() => { revision.value; return props.store.agent(props.name) })
const agentsRuntime = useAgentsRuntime()
const liveCtx = computed(() => agentsRuntime?.ctx.value ?? props.api.ctx)
const user = computed(() => liveCtx.value?.user ?? null)

// ---- sessions -----------------------------------------------------------------

const directory = useWorkspaceDirectory(() => liveCtx.value)
const directoryMembers = computed(() => directory.members.value)
const currentUserWithRbac = computed(() =>
  enrichUserWithDirectory(user.value, directoryMembers.value),
)

const sessions = ref<Session[]>([])
const sessionsLoading = ref(false)
const sessionsError = ref<string | null>(null)
const sessionsHasSnapshot = ref(false)
// The selected session: the route's, or '' for a new chat not yet created.
const sessionID = ref(props.threadId || '')
const selectingSessionID = ref('')
const deletingSessionID = ref('')
const sessionHydrated = ref(false)
let sessionsSerial = 0
const pendingTitles = ref<Record<string, string>>({})

function clearPendingTitle(id: string): void {
  if (!(id in pendingTitles.value)) return
  const next = { ...pendingTitles.value }
  delete next[id]
  pendingTitles.value = next
}

function sessionDisplayTitle(session: Pick<Session, 'id' | 'title'>): string {
  return session.title?.trim() || pendingTitles.value[session.id] || sessionLabel(session)
}

async function loadSessions(): Promise<void> {
  if (props.hideRail) {
    sessionsError.value = null
    sessionsHasSnapshot.value = true
    sessionsLoading.value = false
    return
  }
  const serial = ++sessionsSerial
  const authority = captureAuthority()
  const name = props.name
  sessionsLoading.value = true
  try {
    const page = await listSessionsWithTargetCount(authority.api, name, {
      targetPrimaryCount: 100,
      pageSize: 100,
      shouldContinue: () => serial === sessionsSerial && authorityIsCurrent(authority, { ignoreRoute: true }) && props.name === name,
    })
    if (serial !== sessionsSerial || !authorityIsCurrent(authority, { ignoreRoute: true }) || props.name !== name) return
    const visibleSessions = page.items.filter(s =>
      (!isSideQuestionSession(s) && s.settings?.kind !== 'subagent' && !isHiddenSession(s)) || s.id === props.threadId || s.id === sessionID.value,
    )
    sessions.value = [...visibleSessions].sort((a, b) => compareTimestampsDesc(a.updatedAt, b.updatedAt))
    for (const s of sessions.value) {
      if (s.title?.trim()) clearPendingTitle(s.id)
      syncSessionProjectFromServer(authority.api.cluster, name, s)
    }
    sessionsError.value = null
    sessionsHasSnapshot.value = true
  } catch (error) {
    if (serial !== sessionsSerial || !authorityIsCurrent(authority, { ignoreRoute: true }) || props.name !== name) return
    sessionsError.value = (error as Error).message
  } finally {
    if (serial === sessionsSerial) sessionsLoading.value = false
  }
}

function retrySessions(): void { void loadSessions() }

// The overlay's chat list is a drawer: opening it shows the chats as they are
// now, including ones made elsewhere since the chat was mounted.
watch(() => Boolean(props.compact && props.chatsOpen), open => {
  if (open && !sessionsLoading.value) void loadSessions()
})

const activeSession = computed(() =>
  pickFresherSession(
    sessions.value.find(session => session.id === sessionID.value),
    props.selectedSession?.id === sessionID.value ? props.selectedSession : undefined,
  ),
)

// ---- the open session's journal ------------------------------------------------

const chat = shallowRef<ChatState | null>(null)
const chatVersion = ref(0)
const activeSessionHasServerTitle = computed(() => {
  chatVersion.value
  const chatID = chat.value?.session?.id ?? chat.value?.sessionID
  const title = (chatID === sessionID.value ? chat.value?.session?.title : undefined) || activeSession.value?.title
  return Boolean(title?.trim())
})
const activeSessionLabel = computed(() => {
  chatVersion.value
  const chatID = chat.value?.session?.id ?? chat.value?.sessionID
  const title = (chatID === sessionID.value ? chat.value?.session?.title : undefined) || activeSession.value?.title
  return sessionID.value ? sessionDisplayTitle({ id: sessionID.value, title }) : 'New chat'
})
watch([sessionID, activeSessionLabel, activeSessionHasServerTitle], ([id, title, hasServerTitle]) => {
  emit('session-change', { id, title, provisional: Boolean(id && !hasServerTitle && pendingTitles.value[id]) })
}, { immediate: true })
const followStatus = ref<FollowStatus>('closed')
const loadError = ref('')
const messagesHasSnapshot = ref(false)
const optimistic = ref<OptimisticMessage[]>([])
type PendingHandoff = {
  text: string
  skills: string[]
  attachments?: AgentKitAttachmentReceipt[]
  contentParts?: AgentKitComposerPart[]
  project?: string
  edgeWorkspace?: EdgeWorkspaceSetting
}
const pendingHandoff = ref<PendingHandoff | null>(null)
const handoffOptimistic = ref<OptimisticMessage | null>(null)
const handoffSending = ref(false)
const runIDs = ref(new Map<string, string>())
const SNAPSHOT_LIMIT = THREAD_SNAPSHOT_LIMIT
const COLD_SKELETON_DELAY_MS = 120
let follow: AbortController | null = null
let earlierController: AbortController | null = null
let coldSkeletonTimer: ReturnType<typeof setTimeout> | null = null
const hasEarlierMessages = ref(false)
const loadingEarlier = ref(false)
const earlierError = ref('')
// Declared before the route watcher below opens a session (which clears it).
const approvalBusy = ref<Record<string, 'approve' | 'deny' | 'answer' | string>>({})

const isFatalStreamError = (error: unknown): boolean =>
  isNotFound(error) || isForbidden(error) || (error instanceof ApiError && error.status === 400)

function clearColdSkeletonTimer(): void {
  if (coldSkeletonTimer !== null) {
    clearTimeout(coldSkeletonTimer)
    coldSkeletonTimer = null
  }
}

function closeFollow(): void {
  clearColdSkeletonTimer()
  follow?.abort()
  follow = null
  earlierController?.abort()
  earlierController = null
  pullRequestsController?.abort()
  pullRequestsController = null
  loadingEarlier.value = false
}

function persistCurrentThreadToCache(): void {
  const state = chat.value
  if (!sessionHydrated.value || !state?.sessionID || !props.api.cluster || !props.name) return
  putCachedThread(props.api.cluster, props.name, state.sessionID, {
    state,
    hasEarlierMessages: hasEarlierMessages.value,
    runIDs: new Map(runIDs.value),
    cachedAt: Date.now(),
  })
}

function seedSeenSetsFromState(state: ChatState, opts?: { fresh?: boolean }): void {
  for (const item of state.items.values()) {
    if (item.type !== 'tool_call' || item.status !== 'completed') continue
    seenProjectMutationItems.add(item.id)
    seenLiveUIMocks.add(item.id)
  }
  if (!opts?.fresh) {
    for (const t of state.turns.values()) {
      if ((t.status === 'completed' || t.status === 'failed') && !locallyStartedTurnIDs.has(t.id)) {
        seenTerminalTurnIDs.add(t.id)
      }
    }
    for (const r of pendingRequests(state)) {
      if (!locallyStartedTurnIDs.has(r.turnID)) {
        seenPendingRequestIDs.add(r.id)
      }
    }
  }
}

function sessionAffinityKey(cluster: string, agentName: string, id: string): string {
  return `${cluster}\0${agentName}\0${id}`
}

function hydrateSnapshotMetadata(
  api: ApiClient,
  name: string,
  id: string,
  snapshot: SessionSnapshot,
  opts?: { prefetched?: boolean; fresh?: boolean; resolvedSession?: Session },
): void {
  for (const item of snapshot.items) {
    if (item.type !== 'tool_call' || item.status !== 'completed') continue
    seenProjectMutationItems.add(item.id)
    seenLiveUIMocks.add(item.id)
  }
  if (!opts?.prefetched && snapshot.session?.id) {
    const index = sessions.value.findIndex(item => item.id === snapshot.session!.id)
    if (index >= 0) {
      sessions.value.splice(
        index,
        1,
        mergeSessionMonotonic(sessions.value[index], snapshot.session, { replaceActiveTurn: true }),
      )
    }
  }
  const currentSession = sessions.value.find(item => item.id === id)
  const effectiveSession = opts?.resolvedSession
    ?? (opts?.prefetched ? (currentSession ?? snapshot.session) : snapshot.session)
  syncSessionProjectFromServer(api.cluster, name, effectiveSession)
  const key = sessionAffinityKey(api.cluster, name, id)
  const prevHome = lastKnownHomeBySession.has(key) ? lastKnownHomeBySession.get(key) ?? null : undefined
  const prevTouchedCount = lastKnownTouchedCountBySession.get(key) ?? 0
  const home = resolveSessionProject(api.cluster, name, effectiveSession ?? currentSession)
  const touched = touchedProjectsFromSession(effectiveSession ?? currentSession)
  lastKnownHomeBySession.set(key, home)
  lastKnownTouchedCountBySession.set(key, touched.length)
  emitSessionProjects(id, home, touched)
  if (opts?.fresh && prevHome === null && home && touched.includes(home) && touched.length > prevTouchedCount) {
    emit('project-bound', home)
    void props.store.refresh('projects')
    toast('ok', `Created project "${home}" and enriched workbench.`)
  }
}

const seenProjectMutationItems = new Set<string>()
const seenLiveUIMocks = new Set<string>()
const seenTerminalTurnIDs = new Set<string>()
const seenPendingRequestIDs = new Set<string>()
const locallyStartedTurnIDs = new Set<string>()
const lastKnownHomeBySession = new Map<string, string | null>()
const lastKnownTouchedCountBySession = new Map<string, number>()
watch(() => props.api.cluster, (next, prev) => {
  if (prev && next !== prev) {
    const prefix = `${prev}\0`
    for (const key of Array.from(lastKnownHomeBySession.keys())) {
      if (key.startsWith(prefix)) lastKnownHomeBySession.delete(key)
    }
    for (const key of Array.from(lastKnownTouchedCountBySession.keys())) {
      if (key.startsWith(prefix)) lastKnownTouchedCountBySession.delete(key)
    }
  }
})
let lastEmittedProjectSessionID = ''
let lastEmittedHomeProject = ''
let lastEmittedTouchedSig = ''
let lastEmittedUISig = ''
let lastEmittedSubagentsSig = ''
let lastEmittedPullRequestsSig: string | null = null
let lastEmittedPullRequestsCount = 0
let lastEmittedTurnSig = ''
let pullRequestsFetchSeq = 0
let pullRequestsController: AbortController | null = null

function emitSessionProjects(targetSessionID: string, homeProject: string | null, touchedProjects: readonly string[]): void {
  const home = homeProject?.trim() || ''
  const touched = normalizeProjectList(touchedProjects)
  const touchedSig = touched.join('\0')
  if (
    lastEmittedProjectSessionID === targetSessionID
    && lastEmittedHomeProject === home
    && lastEmittedTouchedSig === touchedSig
  ) return
  const sameSession = lastEmittedProjectSessionID === targetSessionID
  const homeChanged = !sameSession || lastEmittedHomeProject !== home
  const touchedChanged = !sameSession || lastEmittedTouchedSig !== touchedSig
  lastEmittedProjectSessionID = targetSessionID
  lastEmittedHomeProject = home
  lastEmittedTouchedSig = touchedSig
  if (touchedChanged) emit('session-projects', touched)
  if (homeChanged) emit('session-project', home)
}

function emitUIArtifacts(items: ToolUI[]): void {
  const sig = items.map(item => `${item.itemID}:${item.seq}`).join('|')
  if (sig === lastEmittedUISig) return
  lastEmittedUISig = sig
  emit('ui-artifacts-change', items)
}

function emitSubagents(items: SubagentCall[]): void {
  const sig = items.map(item => {
    const stepsSig = item.steps.map(step =>
      `${step.id}:${step.kind}:${step.name ?? ''}:${step.status ?? ''}:${step.failed ? '1' : '0'}:${step.args?.length ?? 0}:${step.result?.length ?? 0}:${step.text?.length ?? 0}`,
    ).join(',')
    return [
      item.id,
      item.status,
      item.role,
      item.agentType ?? '',
      item.model ?? '',
      item.conversationID ?? '',
      item.parentSubagentID ?? '',
      item.prompt ?? '',
      item.error ?? '',
      item.inferred ? '1' : '0',
      item.durationMS ?? '',
      item.updatedAt ?? '',
      item.final ?? '',
      item.turns?.length ?? 0,
      stepsSig,
    ].join(':')
  }).join('|')
  if (sig === lastEmittedSubagentsSig) return
  lastEmittedSubagentsSig = sig
  emit('subagents-change', items)
}

function emitPullRequests(items: TrackedPullRequest[]): void {
  const sig = items.map(item =>
    `${item.key}|${item.url}|${item.title ?? ''}|${item.state ?? ''}|${item.source ?? ''}|${item.dismissible === false ? '0' : '1'}|${item.lastSeenSeq ?? 0}`,
  ).join('\0')
  lastEmittedPullRequestsCount = items.length
  if (sig === lastEmittedPullRequestsSig) return
  lastEmittedPullRequestsSig = sig
  emit('pull-requests-change', items)
}

async function refreshPullRequests(targetSessionID: string): Promise<void> {
  if (!targetSessionID || props.sideQuestion) return
  const api = props.api
  const agentName = props.name
  if (!agentName) return
  pullRequestsController?.abort()
  const controller = new AbortController()
  pullRequestsController = controller
  const seq = ++pullRequestsFetchSeq
  try {
    const items = await api.listSessionPullRequests(agentName, targetSessionID, controller.signal)
    if (seq !== pullRequestsFetchSeq || controller.signal.aborted || sessionID.value !== targetSessionID || props.name !== agentName) return
    emitPullRequests(items)
  } catch (error) {
    if (seq !== pullRequestsFetchSeq || controller.signal.aborted || (error as { name?: string })?.name === 'AbortError') return
    if (isNotFound(error) || (error instanceof ApiError && error.status === 501)) return
  } finally {
    if (pullRequestsController === controller) {
      pullRequestsController = null
    }
  }
}

const currentSubagents = computed(() => {
  chatVersion.value
  const state = chat.value
  return state && state.sessionID === sessionID.value ? subagentsOf(state) : []
})

function clearTransientState(): void {
  optimistic.value = []
  runIDs.value = new Map()
  approvalBusy.value = {}
  seenProjectMutationItems.clear()
  seenLiveUIMocks.clear()
  seenTerminalTurnIDs.clear()
  seenPendingRequestIDs.clear()
  locallyStartedTurnIDs.clear()
  lastEmittedProjectSessionID = ''
  lastEmittedHomeProject = ''
  lastEmittedTouchedSig = ''
  lastEmittedUISig = ''
  lastEmittedSubagentsSig = ''
  lastEmittedPullRequestsSig = null
  lastEmittedPullRequestsCount = 0
  lastEmittedTurnSig = ''
  pullRequestsFetchSeq++
  pullRequestsController?.abort()
  pullRequestsController = null
  hasEarlierMessages.value = false
  loadingEarlier.value = false
  earlierError.value = ''
}

function startFollow(api: ApiClient, name: string, id: string, state: ChatState, controller: AbortController): void {
  let sawReconnect = false
  void followSession({
    state,
    open: (after, signal, onOpen) => api.events(name, id, after, signal, onOpen),
    onChange: () => {
      if (follow !== controller) return
      chatVersion.value++
    },
    onStatus: (status, error) => {
      if (follow !== controller) return
      followStatus.value = status
      if (status === 'live') {
        loadError.value = ''
        if (sawReconnect) {
          sawReconnect = false
          void refreshPullRequests(id)
        }
      } else if (status === 'reconnecting') {
        sawReconnect = true
        if (error && !messagesHasSnapshot.value) loadError.value = (error as Error).message
      } else if (status === 'closed' && error) {
        if (isNotFound(error) || isForbidden(error)) {
          invalidateCachedThread(api.cluster, name, id)
        }
        loadError.value = (error as Error).message
      }
    },
    fatal: isFatalStreamError,
  }, controller.signal)
}

async function loadEarlierMessages(): Promise<void> {
  const api = props.api
  const name = props.name
  const state = chat.value
  const sid = state?.sessionID
  if (!state || !sid || sid !== sessionID.value || loadingEarlier.value || !hasEarlierMessages.value) return
  const before = oldestItemSeq(state)
  if (before <= 1) {
    hasEarlierMessages.value = false
    return
  }
  earlierController?.abort()
  const controller = new AbortController()
  earlierController = controller
  loadingEarlier.value = true
  earlierError.value = ''
  try {
    const page = await api.snapshot(name, { sessionID: sid, before, limit: SNAPSHOT_LIMIT }, controller.signal)
    if (earlierController !== controller || chat.value !== state || sessionID.value !== sid || props.name !== name) return
    const el = log.value
    const prevHeight = el?.scrollHeight ?? 0
    const prevTop = el?.scrollTop ?? 0
    const prevPendingRequestIDs = new Set(pendingRequests(state).map(r => r.id))
    atBottom.value = false
    applyHistoryPage(state, page)
    if (hasTriggeredTurns(page.turns ?? [])) void loadRunLinks(sid)
    for (const item of page.items) {
      if (item.type !== 'tool_call' || item.status !== 'completed') continue
      seenProjectMutationItems.add(item.id)
      seenLiveUIMocks.add(item.id)
    }
    for (const t of page.turns ?? []) {
      if ((t.status === 'completed' || t.status === 'failed') && !locallyStartedTurnIDs.has(t.id)) {
        seenTerminalTurnIDs.add(t.id)
      }
    }
    for (const req of pendingRequests(state)) {
      if (!prevPendingRequestIDs.has(req.id) && !locallyStartedTurnIDs.has(req.turnID)) {
        seenPendingRequestIDs.add(req.id)
      }
    }
    const nextOldest = oldestItemSeq(state)
    hasEarlierMessages.value = (typeof page.hasEarlier === 'boolean' ? page.hasEarlier : page.items.length >= SNAPSHOT_LIMIT) && nextOldest > 1 && nextOldest < before
    chatVersion.value++
    await nextTick()
    if (el && log.value === el && chat.value === state) {
      transcriptScroll.preserveScrollTop(el, prevTop + (el.scrollHeight - prevHeight))
    }
  } catch (error) {
    if (earlierController !== controller || controller.signal.aborted || chat.value !== state) return
    earlierError.value = `Could not load earlier messages: ${(error as Error).message}`
  } finally {
    if (earlierController === controller) {
      earlierController = null
      loadingEarlier.value = false
    }
  }
}

function openSession(id: string, opts?: { fresh?: boolean }): void {
  if (chat.value?.sessionID && chat.value.sessionID !== id) {
    persistCurrentThreadToCache()
  }
  closeFollow()
  loadError.value = ''
  sessionHydrated.value = false
  if (!id) {
    clearTransientState()
    selectingSessionID.value = ''
    chat.value = null
    sessionHydrated.value = true
    messagesHasSnapshot.value = true
    followStatus.value = 'closed'
    emitSessionProjects('', null, [])
    lastEmittedUISig = ''
    lastEmittedSubagentsSig = ''
    lastEmittedPullRequestsSig = null
    lastEmittedPullRequestsCount = 0
    lastEmittedTurnSig = ''
    emit('ui-artifacts-change', [])
    emit('subagents-change', [])
    emit('pull-requests-change', [])
    return
  }
  const api = props.api
  const name = props.name
  const cached = opts?.fresh ? undefined : getCachedThread(api.cluster, name, id)
  const listedSession = sessions.value.find(item => item.id === id)
  const propSession = props.selectedSession?.id === id ? props.selectedSession : undefined
  const fresherKnownSession = pickFresherSession(listedSession, propSession)
  const existingSession = fresherKnownSession
    ?? (chat.value?.session?.id === id ? chat.value.session : { id })
  const knownHome = resolveSessionProject(api.cluster, name, existingSession)
  const knownTouched = touchedProjectsFromSession(existingSession)
  if (!cached && !opts?.fresh) {
    emitSessionProjects(id, knownHome, knownTouched)
  }
  const controller = new AbortController()
  follow = controller
  followStatus.value = 'connecting'

  let eagerState: ChatState | null = null
  if (opts?.fresh) {
    clearTransientState()
    selectingSessionID.value = ''
    const state = emptyChatState(id)
    if (fresherKnownSession) {
      state.session = fresherKnownSession
    }
    emitSessionProjects(id, knownHome, knownTouched)
    emitUIArtifacts(uiArtifactsOf(state))
    emitSubagents(subagentsOf(state))
    emitPullRequests([])
    hasEarlierMessages.value = false
    chat.value = state
    sessionHydrated.value = true
    messagesHasSnapshot.value = true
    putCachedThread(api.cluster, name, id, {
      state,
      hasEarlierMessages: false,
      runIDs: new Map(runIDs.value),
      cachedAt: Date.now(),
    })
    chatVersion.value++
    startFollow(api, name, id, state, controller)
    return
  }
  if (cached) {
    clearTransientState()
    seedSeenSetsFromState(cached.state, opts)
    if (fresherKnownSession) {
      cached.state.session = cached.state.session
        ? mergeSessionMonotonic(cached.state.session, fresherKnownSession, { replaceActiveTurn: true })
        : fresherKnownSession
    }
    const pendingSnapshot = cached.prefetchedSnapshot
    if (pendingSnapshot) {
      cached.prefetchedSnapshot = undefined
      hydrateSnapshotMetadata(api, name, id, pendingSnapshot, { prefetched: true, resolvedSession: cached.state.session })
      putCachedThread(api.cluster, name, id, cached)
    } else {
      const effectiveCached = cached.state.session ?? existingSession
      const cachedHome = resolveSessionProject(api.cluster, name, effectiveCached)
      const cachedTouched = touchedProjectsFromSession(effectiveCached)
      const cachedKey = sessionAffinityKey(api.cluster, name, id)
      lastKnownHomeBySession.set(cachedKey, cachedHome)
      lastKnownTouchedCountBySession.set(cachedKey, cachedTouched.length)
      emitSessionProjects(id, cachedHome, cachedTouched)
    }
    emitUIArtifacts(uiArtifactsOf(cached.state))
    emitSubagents(subagentsOf(cached.state))
    void refreshPullRequests(id)
    hasEarlierMessages.value = cached.hasEarlierMessages
    runIDs.value = new Map(cached.runIDs)
    chat.value = cached.state
    selectingSessionID.value = ''
    sessionHydrated.value = true
    messagesHasSnapshot.value = true
    chatVersion.value++

    const knownSeq = 'eventSeq' in existingSession && typeof existingSession.eventSeq === 'number'
      ? existingSession.eventSeq
      : 0
    const behindBy = knownSeq > cached.state.lastSeq ? knownSeq - cached.state.lastSeq : 0
    if (cached.state.lastSeq > 0 && behindBy <= MAX_SSE_CATCHUP_EVENTS) {
      startFollow(api, name, id, cached.state, controller)
      if (hasTriggeredTurns(cached.state.turns.values()) && runIDs.value.size === 0) void loadRunLinks(id)
      return
    }
  } else {
    const keepPreviousVisible = Boolean(chat.value && chat.value.sessionID !== id)
    if (!keepPreviousVisible) {
      clearTransientState()
      selectingSessionID.value = ''
      eagerState = emptyChatState(id)
      chat.value = eagerState
      chatVersion.value++
      messagesHasSnapshot.value = false
    } else {
      selectingSessionID.value = id
      coldSkeletonTimer = setTimeout(() => {
        if (follow !== controller || controller.signal.aborted) return
        coldSkeletonTimer = null
        clearTransientState()
        eagerState = emptyChatState(id)
        chat.value = eagerState
        messagesHasSnapshot.value = false
        selectingSessionID.value = ''
        chatVersion.value++
      }, COLD_SKELETON_DELAY_MS)
    }
  }

  let joinedPrefetch = opts?.fresh ? null : takeOrJoinPrefetch(api.cluster, name, id, controller.signal)
  void loadWithRetry({
    load: signal => {
      if (joinedPrefetch) {
        const pending = joinedPrefetch
        joinedPrefetch = null
        return pending.catch(err => {
          if (signal.aborted || isFatalStreamError(err)) throw err
          return api.snapshot(name, { sessionID: id, limit: SNAPSHOT_LIMIT }, signal)
        })
      }
      return api.snapshot(name, { sessionID: id, limit: SNAPSHOT_LIMIT }, signal)
    },
    fatal: isFatalStreamError,
    onStatus: (status, error) => {
      if (follow !== controller) return
      followStatus.value = status
      if (error && (status === 'reconnecting' || status === 'closed')) {
        clearColdSkeletonTimer()
        const unavailable = status === 'closed' && (isNotFound(error) || isForbidden(error))
        if (unavailable || (!cached && !eagerState && chat.value?.sessionID !== id)) {
          clearTransientState()
          chat.value = emptyChatState(id)
          chatVersion.value++
        }
        if (unavailable || !cached) {
          messagesHasSnapshot.value = false
        }
        selectingSessionID.value = ''
        loadError.value = (error as Error).message
      }
    },
  }, controller.signal).then(
    snapshot => {
      if (follow !== controller) return
      clearColdSkeletonTimer()
      loadError.value = ''
      const state = eagerState && chat.value === eagerState ? eagerState : emptyChatState(id)
      if (!eagerState || chat.value !== eagerState) {
        clearTransientState()
      }
      applySnapshot(state, snapshot)
      const latestKnownSession = pickFresherSession(
        sessions.value.find(item => item.id === id),
        props.selectedSession?.id === id ? props.selectedSession : undefined,
      )
      if (latestKnownSession && state.session) {
        state.session = mergeSessionMonotonic(state.session, latestKnownSession, { replaceActiveTurn: true })
      }
      // Seed seen tool items BEFORE tail-only SSE starts so historical items
      // never fire live edit-session calls or creation toasts on reload.
      seedSeenSetsFromState(state, opts)
      emitUIArtifacts(uiArtifactsOf(state))
      emitSubagents(subagentsOf(state))
      void refreshPullRequests(id)
      const oldest = oldestItemSeq(state)
      hasEarlierMessages.value = (typeof snapshot.hasEarlier === 'boolean' ? snapshot.hasEarlier : snapshot.items.length >= SNAPSHOT_LIMIT) && oldest > 1
      hydrateSnapshotMetadata(api, name, id, snapshot, { fresh: opts?.fresh, resolvedSession: state.session })
      chat.value = state
      sessionHydrated.value = true
      messagesHasSnapshot.value = true
      selectingSessionID.value = ''
      putCachedThread(api.cluster, name, id, {
        state,
        hasEarlierMessages: hasEarlierMessages.value,
        runIDs: new Map(runIDs.value),
        cachedAt: Date.now(),
      })
      chatVersion.value++
      startFollow(api, name, id, state, controller)
      if (hasTriggeredTurns(state.turns.values())) void loadRunLinks(id)
    },
    error => {
      if (follow !== controller || controller.signal.aborted) return
      clearColdSkeletonTimer()
      const unavailable = isNotFound(error) || isForbidden(error)
      if (unavailable) {
        invalidateCachedThread(api.cluster, name, id)
      }
      if (unavailable || (!cached && !eagerState && chat.value?.sessionID !== id)) {
        clearTransientState()
        chat.value = emptyChatState(id)
        chatVersion.value++
      }
      if (unavailable || !cached) {
        messagesHasSnapshot.value = false
      }
      selectingSessionID.value = ''
      loadError.value = (error as Error).message
      followStatus.value = 'closed'
      // Gone, or not visible to this person (another's private chat): a host
      // that restored it from memory (the overlay) falls back to a new chat.
      if (isNotFound(error) || isForbidden(error)) emit('session-unavailable', id)
    },
  )
}

function hasTriggeredTurns(turns: Iterable<{ trigger?: string }>): boolean {
  for (const t of turns) if (t.trigger?.trim()) return true
  return false
}

// A turn a Run started (a schedule's, a trigger's, the run verb's) links to
// its Run.
async function loadRunLinks(id: string): Promise<void> {
  const authority = captureAuthority()
  try {
    const runs = await authority.api.listRuns({ agent: props.name })
    if (!authorityIsCurrent(authority) || sessionID.value !== id) return
    const map = new Map<string, string>()
    for (const run of runs) {
      if (run.status?.turn?.sessionID === id && run.status.turn.turnID) map.set(run.status.turn.turnID, run.metadata.name)
    }
    runIDs.value = map
  } catch {
    // Run links are a convenience; the conversation works without them.
  }
}

const loaded = computed(() => {
  chatVersion.value
  if (!sessionID.value) return true
  if (chat.value?.sessionID !== sessionID.value) return false
  return sessionHydrated.value || sessionLoaded(chat.value, activeSession.value, followStatus.value === 'live')
})
watch([loaded, chat], ([value]) => { if (value) messagesHasSnapshot.value = true }, { immediate: true })

const projected = computed<ChatMessage[]>(() => {
  chatVersion.value
  return chat.value ? project(chat.value, { runIDs: runIDs.value }) : []
})
const messages = computed<ChatMessage[]>(() => {
  const extra = handoffOptimistic.value && projected.value.length === 0 && optimistic.value.length === 0
    ? [handoffOptimistic.value]
    : optimistic.value
  const visibility = (chat.value?.session?.visibility ?? activeSession.value?.visibility) === 'shared'
    ? 'shared'
    : 'private'
  return mergeOptimistic(projected.value, extra, {
    turns: chat.value?.turns,
    user: currentUserWithRbac.value,
    visibility,
  })
})
// Resource citations resolve against the objects this conversation's tool
// calls read (their items' sources) and the add-ons' resource routes, which
// the console hands over: rendering reads nothing.
const threadReturnPath = computed<string | undefined>(() => {
  if (liveCtx.value?.overlay || !sessionID.value) return undefined
  const activeRoute = agentsRuntime?.route.value
  if (activeRoute?.kind === 'threads') {
    return `/addons/agents/${pathFor({ kind: 'threads', agent: props.name, threadID: sessionID.value })}`
  }
  if (activeRoute?.kind === 'agent') {
    return `/addons/agents/${pathFor({ kind: 'agent', name: props.name, tab: 'chat', threadID: sessionID.value })}`
  }
  return undefined
})
const routeCatalog = useResourceRouteCatalog(() => liveCtx.value)
const resourceCitations = computed<RenderResourceCitationsOptions>(() => {
  chatVersion.value
  return {
    index: indexCitedObjects(chat.value ? citedObjectsFromItems(chat.value.items.values()) : []),
    catalog: routeCatalog.value,
    ctx: liveCtx.value,
    returnTo: threadReturnPath.value,
  }
})
watch(projected, value => {
  if (optimistic.value.length) optimistic.value = settledOptimistic(value, optimistic.value)
})
const turn = computed(() => { chatVersion.value; return chat.value ? activeTurn(chat.value) : undefined })

// The session's title and server-authoritative project affinity follow the journal (session.updated).
watch(() => { chatVersion.value; return chat.value?.session }, session => {
  if (!session) return
  if (session.title?.trim()) clearPendingTitle(session.id)
  const index = sessions.value.findIndex(item => item.id === session.id)
  if (index >= 0) sessions.value.splice(index, 1, mergeSessionMonotonic(sessions.value[index], session))
  syncSessionProjectFromServer(props.api.cluster, props.name, session)
  const key = sessionAffinityKey(props.api.cluster, props.name, session.id)
  const prevHome = lastKnownHomeBySession.has(key) ? lastKnownHomeBySession.get(key) ?? null : undefined
  const prevTouchedCount = lastKnownTouchedCountBySession.get(key) ?? 0
  const nextHome = resolveSessionProject(props.api.cluster, props.name, session)
  const nextTouched = touchedProjectsFromSession(session)
  lastKnownHomeBySession.set(key, nextHome)
  lastKnownTouchedCountBySession.set(key, nextTouched.length)
  if (session.id === sessionID.value) {
    emitSessionProjects(session.id, nextHome, nextTouched)
    if (sessionHydrated.value && prevHome === null && nextHome && nextTouched.includes(nextHome) && nextTouched.length > prevTouchedCount) {
      emit('project-bound', nextHome)
      void props.store.refresh('projects')
      toast('ok', `Created project "${nextHome}" and enriched workbench.`)
    } else if (sessionHydrated.value && nextTouched.length > prevTouchedCount) {
      void props.store.refresh('projects')
    }
  }
})

async function setSessionProject(targetSessionID: string, projectName: string | null): Promise<void> {
  if (!targetSessionID) return
  const clean = projectName?.trim() || ''
  const agentName = props.name
  const cluster = props.api.cluster
  const index = sessions.value.findIndex(item => item.id === targetSessionID)
  const existing = (index >= 0 ? sessions.value[index] : undefined)
    ?? (chat.value?.session?.id === targetSessionID ? chat.value.session : undefined)
  const prevHome = existing ? projectFromSession(existing) : null
  const nextSettings: Record<string, unknown> = { ...(existing?.settings ?? {}) }
  if (clean) {
    nextSettings.project = clean
    delete nextSettings.projects
    delete nextSettings.projectUnlinked
  } else {
    delete nextSettings.project
    delete nextSettings.projects
    if (prevHome && Array.isArray(nextSettings.touchedProjects)) {
      const remainingTouched = normalizeProjectList(nextSettings.touchedProjects).filter(p => p !== prevHome)
      if (remainingTouched.length) nextSettings.touchedProjects = remainingTouched
      else delete nextSettings.touchedProjects
    }
    nextSettings.projectUnlinked = true
  }
  const nextTouched = Array.isArray(nextSettings.touchedProjects)
    ? normalizeProjectList(nextSettings.touchedProjects)
    : []
  const affinityKey = sessionAffinityKey(cluster, agentName, targetSessionID)
  setSessionProjectCache(cluster, agentName, targetSessionID, clean || null)
  lastKnownHomeBySession.set(affinityKey, clean || null)
  lastKnownTouchedCountBySession.set(affinityKey, nextTouched.length)
  if (existing && index >= 0) {
    sessions.value.splice(index, 1, { ...existing, settings: nextSettings })
  }
  if (chat.value?.session?.id === targetSessionID) {
    chat.value.session = { ...chat.value.session, settings: nextSettings }
  }
  if (targetSessionID === sessionID.value) {
    emitSessionProjects(targetSessionID, clean || null, nextTouched)
  }
  try {
    const updated = await props.api.editSession(agentName, {
      sessionID: targetSessionID,
      settings: nextSettings,
    })
    if (!clean) {
      settleSessionUnlinkCache(cluster, agentName, targetSessionID)
    }
    syncSessionProjectFromServer(cluster, agentName, updated)
    const updatedIdx = sessions.value.findIndex(item => item.id === targetSessionID)
    if (updatedIdx >= 0) {
      sessions.value.splice(
        updatedIdx,
        1,
        mergeSessionMonotonic(sessions.value[updatedIdx], updated, { replaceActiveTurn: true }),
      )
    }
    if (chat.value?.session?.id === targetSessionID) {
      chat.value.session = mergeSessionMonotonic(chat.value.session, updated, { replaceActiveTurn: true })
    }
    emit('session-updated', { agent: agentName, session: updated })
  } catch {
    // Keep local optimistic affinity even if edit-session fails transiently.
  }
}

watch([chatVersion, sessionID, activeSession], ([_ver, id, currentSession]) => {
  if (!id || !sessionHydrated.value) return
  const state = chat.value
  const effectiveSession = pickFresherSession(
    currentSession,
    state?.session?.id === id ? state.session : undefined,
  ) ?? { id }
  const homeProject = resolveSessionProject(props.api.cluster, props.name, effectiveSession)
  const touchedProjects = touchedProjectsFromSession(effectiveSession)
  emitSessionProjects(id, homeProject, touchedProjects)
  if (!state || state.sessionID !== id) return

  let mutatedAny = false
  const currentUI = uiArtifactsOf(state)
  emitUIArtifacts(currentUI)
  emitSubagents(subagentsOf(state))
  const uiByItemID = new Map(currentUI.map(ui => [ui.itemID, ui]))
  for (const item of state.items.values()) {
    if (item.type !== 'tool_call' || item.status !== 'completed') continue
    if (!seenLiveUIMocks.has(item.id)) {
      seenLiveUIMocks.add(item.id)
      const liveUI = uiByItemID.get(item.id)
      if (liveUI && liveUI.placement === 'workbench' && props.canOpenUiInWorkbench) {
        emit('open-ui', liveUI)
      }
    }
    if (seenProjectMutationItems.has(item.id)) continue
    seenProjectMutationItems.add(item.id)
    if (isProjectMutationToolItem(item)) mutatedAny = true
  }

  if (mutatedAny) {
    void props.store.refresh('projects')
    emit('project-updated', effectiveActiveProject.value || '')
  }

  const resolvedTitle = sessionLabel({
    id,
    title: (state.session?.id === id && state.session?.title) || currentSession?.title,
  })
  for (const t of state.turns.values()) {
    if ((t.status !== 'completed' && t.status !== 'failed' && t.status !== 'interrupted') || seenTerminalTurnIDs.has(t.id)) continue
    seenTerminalTurnIDs.add(t.id)
    if (locallyStartedTurnIDs.has(t.id)) {
      trackAddon(props.api.ctx, 'run_finished', { status: t.status, surface: props.compact ? 'overlay' : 'chat' })
    }
    if (t.status === 'interrupted') continue
    let detail: string | undefined
    if (t.status === 'failed') {
      detail = t.error?.message || undefined
    } else {
      for (const item of state.items.values()) {
        if (item.turnID === t.id && item.type === 'agent_message' && item.status === 'completed' && item.content?.trim()) {
          detail = item.content
        }
      }
    }
    emit('turn-notification', {
      agentName: props.name,
      sessionId: id,
      sessionTitle: resolvedTitle,
      turnId: t.id,
      kind: t.status,
      sideQuestion: Boolean(props.sideQuestion),
      detail,
    })
  }
  for (const req of pendingRequests(state)) {
    if (seenPendingRequestIDs.has(req.id)) continue
    seenPendingRequestIDs.add(req.id)
    emit('turn-notification', {
      agentName: props.name,
      sessionId: id,
      sessionTitle: resolvedTitle,
      turnId: req.turnID,
      requestId: req.id,
      kind: req.kind === 'input' ? 'question' : 'approval',
      sideQuestion: Boolean(props.sideQuestion),
      detail: req.prompt,
    })
  }
}, { immediate: true })
// A turn ending changes what the rail shows (its time) and may link a run.
watch(() => turn.value?.id, (current, previous) => {
  if (previous && !current) {
    workspaceFileRefreshTick.value++
    void loadSessions()
    if (sessionID.value && chat.value && hasTriggeredTurns(chat.value.turns.values())) void loadRunLinks(sessionID.value)
  }
})
const workspaceFileRefreshTick = ref(0)
const effectiveActiveProject = computed(() => {
  const direct = props.activeProject?.trim()
  if (direct) return direct
  const current = activeSession.value ?? (chat.value?.session?.id === sessionID.value ? chat.value?.session : undefined)
  if (!current) return ''
  return resolveSessionProject(props.api.cluster, props.name, current) || ''
})
const effectiveHasEdgeWorkspace = computed(() => {
  const current = activeSession.value ?? (chat.value?.session?.id === sessionID.value ? chat.value?.session : undefined)
  return Boolean(edgeWorkspaceFromSession(current))
})
const { fileLinkIndex } = useWorkspaceFileLinks({
  api: () => props.api,
  agent: () => props.name,
  sessionID: () => sessionID.value,
  activeProject: () => effectiveActiveProject.value,
  hasEdgeWorkspace: () => effectiveHasEdgeWorkspace.value,
  messages: () => messages.value,
  refreshToken: () => workspaceFileRefreshTick.value,
})
const activeRequestKind = computed<RequestKind | undefined>(() => {
  void chatVersion.value
  const state = chat.value
  if (!state) return undefined
  return activeRequestKindForTurn(turn.value, pendingRequests(state))
})
watch([() => chat.value?.sessionID ?? '', sessionHydrated, () => turn.value?.id ?? '', () => turn.value?.status ?? '', () => activeRequestKind.value ?? ''], ([id, hydrated, turnID, status, requestKind]) => {
  if (!id || id !== sessionID.value || !hydrated) return
  const nextID = turnID || undefined
  const nextStatus = (status || undefined) as TurnStatus | undefined
  const nextRequestKind = (nextStatus === 'waiting' && requestKind ? requestKind : undefined) as RequestKind | undefined
  const sig = `${props.name}:${id}:${nextID ?? ''}:${nextStatus ?? ''}:${nextRequestKind ?? ''}`
  if (sig !== lastEmittedTurnSig) {
    lastEmittedTurnSig = sig
    emit('session-turn-change', {
      id,
      agent: props.name,
      activeTurnID: nextID,
      activeTurnStatus: nextStatus,
      activeRequestKind: nextRequestKind,
    })
  }
  emit('turn-status', { agent: props.name, sessionId: id, turnId: nextID, status: nextStatus, requestKind: nextRequestKind })
  const index = sessions.value.findIndex(item => item.id === id)
  if (index < 0) return
  const current = sessions.value[index]
  if (current.activeTurnID === nextID && current.activeTurnStatus === nextStatus && current.activeRequestKind === nextRequestKind) return
  sessions.value.splice(index, 1, { ...current, activeTurnID: nextID, activeTurnStatus: nextStatus, activeRequestKind: nextRequestKind })
}, { immediate: true })

watch(
  () => {
    chatVersion.value
    const id = sessionID.value
    const state = chat.value
    if (!id || !state || state.sessionID !== id) return [id, 0, ''] as const
    return [id, state.pullRequestsVersion ?? 0, activeTurn(state)?.status ?? ''] as const
  },
  ([id, prVer, turnStatus], prev) => {
    if (!id || !sessionHydrated.value) return
    const [prevID, prevPRVer, prevTurnStatus] = prev ?? ['', 0, '']
    if (id !== prevID) return
    const prChanged = prVer > prevPRVer
    const state = chat.value
    const hasWorktreeWorkspace = edgeWorkspaceFromSession(state?.session)?.mode === 'worktree'
      || Boolean((state?.session?.runtimeState as { harness?: { folderWorkspace?: { branch?: string } } } | undefined)?.harness?.folderWorkspace?.branch)
    const turnSettled = (prevTurnStatus === 'running' || prevTurnStatus === 'queued') && turnStatus !== 'running' && turnStatus !== 'queued'
    if (prChanged || (turnSettled && (lastEmittedPullRequestsCount > 0 || hasWorktreeWorkspace))) {
      void refreshPullRequests(id)
    }
  },
)

// ---- the route ----------------------------------------------------------------

let firstSelection = true
const pendingQuoteDrafts: Array<{ quotes: AgentKitQuotePart[]; text?: string }> = []
watch(() => props.threadId, (id, prev) => {
  const next = id || ''
  if (next === sessionID.value && (chat.value || !next)) {
    if (next && chat.value?.sessionID === next) {
      lastEmittedSubagentsSig = ''
      emitSubagents(currentSubagents.value)
    }
    return
  }
  const returningToNewDraft = Boolean(prev) && !next
  sessionID.value = next
  if (returningToNewDraft && !pendingHandoff.value && !props.sideQuestion) {
    loadDraftModelPreference()
  }
  openSession(next)
}, { immediate: true })

watch(sessionsHasSnapshot, has => {
  // An agent opened without a chat continues its most recent one. It is
  // opened here, not by navigating to it: the agent may have been opened on
  // another tab (agents/<name>/config), which a chat address would close.
  if (!has || !firstSelection) return
  firstSelection = false
  if ((props.pendingProject || props.hideRail) && !props.threadId) {
    sessionID.value = ''
    openSession('')
  } else if (!props.threadId && !sessionID.value && sessions.value.length) {
    sessionID.value = sessions.value[0].id
    openSession(sessionID.value)
  }
  if (pendingQuoteDrafts.length > 0) {
    const queued = pendingQuoteDrafts.splice(0, pendingQuoteDrafts.length)
    void nextTick(() => {
      for (const entry of queued) appendDraftQuotes(entry.quotes, entry.text)
    })
  }
})

function selectConversation(id: string, mode: 'push' | 'replace' = 'push'): void {
  closeMobileRail()
  if (props.compact) emit('update:chatsOpen', false)
  firstSelection = false
  pendingQuoteDrafts.length = 0
  if (id !== sessionID.value) emit('navigate', { kind: 'agent', name: props.name, tab: 'chat', threadID: id || undefined }, mode)
  focusComposer()
}

function createConversation(): void {
  closeMobileRail()
  if (props.compact) emit('update:chatsOpen', false)
  firstSelection = false
  pendingQuoteDrafts.length = 0
  pendingAutoSend.value = false
  pendingAutoSendWaitsSkills.value = false
  pendingHandoff.value = null
  handoffOptimistic.value = null
  loadDraftModelPreference()
  modelSaveError.value = ''
  lastModelSaveAction.value = null
  draftVisibilityCustomized.value = false
  draftVisibility.value = defaultDraftVisibility.value
  visibilitySaveError.value = ''
  sessionID.value = ''
  openSession('')
  if (props.threadId && !props.sideQuestion) emit('navigate', { kind: 'agent', name: props.name, tab: 'chat' })
  focusComposer()
}

// ---- rail: pins, unread, rename, archive, delete -------------------------------

function isTurnSpinning(status?: TurnStatus): boolean {
  return status === 'queued' || status === 'running'
}

const sessionRailScope = computed(() => ['agents', props.api.cluster, user.value?.id || user.value?.email || '', props.name].join(':'))
const railGroups = computed<AIConversationGroup[]>(() => {
  const groups = new Map<string, AIConversationGroup>()
  const boundNames = new Set<string>()
  for (const s of sessions.value) {
    const pName = resolveSessionProject(props.api.cluster, props.name, s)
    if (pName) boundNames.add(pName)
  }
  if (props.pendingProject) boundNames.add(props.pendingProject)
  for (const project of props.projects ?? []) {
    if (!boundNames.has(project.name) && !(props.projects?.length)) continue
    const tag = projectStatusTag(project)
    groups.set(project.name, {
      key: project.name,
      label: project.name,
      status: tag.label,
      statusTone: tag.tone,
    })
  }
  for (const bound of boundNames) {
    if (!groups.has(bound)) {
      groups.set(bound, { key: bound, label: bound, status: 'DEV', statusTone: 'warning' })
    }
  }
  return Array.from(groups.values())
})
function sessionToConversationItem(
  session: Session,
  projectByName: Map<string, ProjectSummary>,
  snippet?: string,
): AIConversationItem {
  const projectKey = resolveSessionProject(props.api.cluster, props.name, session)
  const project = projectKey ? projectByName.get(projectKey) : undefined
  const tag = project ? projectStatusTag(project) : undefined
  const isLive = session.id === chat.value?.sessionID && sessionHydrated.value
  const effectiveStatus = isLive ? turn.value?.status : session.activeTurnStatus
  const effectiveRequestKind = isLive ? activeRequestKind.value : session.activeRequestKind
  return {
    id: session.id,
    title: sessionDisplayTitle(session),
    ...(snippet ? { snippet } : {}),
    status: isWaitingOnQuestion(effectiveStatus, effectiveRequestKind)
      ? 'waiting-question'
      : isTurnSpinning(effectiveStatus)
        ? 'active'
        : undefined,
    createdAt: session.createdAt,
    updatedAt: session.updatedAt,
    ...(projectKey ? {
      groupKey: projectKey,
      groupLabel: projectKey,
      groupStatus: tag?.label ?? 'DEV',
      groupStatusTone: tag?.tone ?? 'warning',
    } : {}),
  }
}

const railRemoteThreads = ref<AIConversationItem[] | null>(null)
const railSearching = ref(false)
let railSearchSerial = 0
let railSearchTimer: ReturnType<typeof setTimeout> | null = null
let railSearchAbort: AbortController | null = null

function resetRailSearch(): void {
  railSearchSerial += 1
  if (railSearchTimer) {
    clearTimeout(railSearchTimer)
    railSearchTimer = null
  }
  railSearchAbort?.abort()
  railSearchAbort = null
  railRemoteThreads.value = null
  railSearching.value = false
}

function handleRailSearchChange(rawQuery: string): void {
  const q = rawQuery.trim()
  resetRailSearch()
  if (!q || props.hideRail) return
  const serial = railSearchSerial
  const authority = captureAuthority()
  const name = props.name
  railSearching.value = true
  railSearchTimer = setTimeout(async () => {
    railSearchTimer = null
    const ac = new AbortController()
    railSearchAbort = ac
    try {
      const page = await authority.api.sessions(name, { query: q, limit: 50 }, ac.signal)
      if (serial !== railSearchSerial || ac.signal.aborted || !authorityIsCurrent(authority, { ignoreRoute: true }) || props.name !== name) return
      const projectByName = new Map((props.projects ?? []).map(p => [p.name, p]))
      railRemoteThreads.value = (page?.items ?? [])
        .filter(s => (!isSideQuestionSession(s) && s.settings?.kind !== 'subagent' && !isHiddenSession(s)) || s.id === props.threadId || s.id === sessionID.value)
        .map(s => sessionToConversationItem(s, projectByName, page?.matches?.[s.id]?.snippet))
    } catch {
      if (serial !== railSearchSerial || ac.signal.aborted) return
      railRemoteThreads.value = null
    } finally {
      if (serial === railSearchSerial) {
        railSearching.value = false
        if (railSearchAbort === ac) railSearchAbort = null
      }
    }
  }, 220)
}

const conversationItems = computed<AIConversationItem[]>(() => {
  const projectByName = new Map((props.projects ?? []).map(p => [p.name, p]))
  const items: AIConversationItem[] = sessions.value.map(session => sessionToConversationItem(session, projectByName))
  if (!sessionID.value) {
    const pKey = props.pendingProject
    const project = pKey ? projectByName.get(pKey) : undefined
    const tag = project ? projectStatusTag(project) : undefined
    items.unshift({
      id: '',
      title: pKey ? `New ${pKey} chat` : 'New chat',
      status: undefined,
      createdAt: '',
      updatedAt: '',
      ...(pKey ? {
        groupKey: pKey,
        groupLabel: pKey,
        groupStatus: tag?.label ?? 'DEV',
        groupStatusTone: tag?.tone ?? 'warning',
      } : {}),
    })
  }
  return items
})
function reconcileVisibleUnreadSessionIDs(): string[] {
  if (!sessionsHasSnapshot.value) return []
  const reconciled = reconcileAssistantThreadReadState(
    sessionRailScope.value,
    sessions.value.map(s => ({ id: s.id, updatedAt: s.updatedAt })),
    sessionID.value,
  )
  const runningIDs = new Set(
    sessions.value
      .filter(s => s.activeTurnStatus === 'running' || s.activeTurnStatus === 'queued')
      .map(s => s.id),
  )
  return runningIDs.size ? reconciled.filter(id => !runningIDs.has(id)) : reconciled
}
const unreadSessionIDs = ref<string[]>([])
watch([sessionRailScope, sessionID, () => sessions.value.map(s => `${s.id}:${s.updatedAt}:${s.activeTurnStatus ?? ''}`).join('|')], () => {
  unreadSessionIDs.value = reconcileVisibleUnreadSessionIDs()
})
function setSessionUnread(id: string, unread: boolean): void {
  const session = sessions.value.find(s => s.id === id)
  if (!session || id === sessionID.value) return
  const thread = { id, updatedAt: session.updatedAt }
  if (unread) markAssistantThreadUnread(sessionRailScope.value, thread)
  else markAssistantThreadRead(sessionRailScope.value, thread)
  unreadSessionIDs.value = reconcileVisibleUnreadSessionIDs()
}
const pinnedSessionIDs = ref<string[]>([])
watch(sessionRailScope, scope => { pinnedSessionIDs.value = readAssistantThreadPins(scope, []) }, { immediate: true })
function toggleSessionPin(id: string): void {
  if (!sessions.value.some(s => s.id === id)) return
  pinnedSessionIDs.value = toggleAssistantThreadPin(sessionRailScope.value, id, pinnedSessionIDs.value)
}
function forgetSession(id: string): void {
  invalidateCachedThread(props.api.cluster, props.name, id)
  if (chat.value?.sessionID === id) {
    sessionHydrated.value = false
  }
  clearPendingTitle(id)
  removeAssistantThreadReadState(sessionRailScope.value, id)
  removeAssistantThreadPin(sessionRailScope.value, id)
  pinnedSessionIDs.value = pinnedSessionIDs.value.filter(candidate => candidate !== id)
  unreadSessionIDs.value = unreadSessionIDs.value.filter(candidate => candidate !== id)
  sessions.value = sessions.value.filter(s => s.id !== id)
  if (sessionID.value !== id) return
  if (props.threadId && !props.sideQuestion) emit('navigate', { kind: 'agent', name: props.name, tab: 'chat' }, 'replace')
  else {
    sessionID.value = ''
    openSession('')
  }
}

const renameTarget = ref<{ id: string; title: string } | null>(null)
const inlineTitleEditing = ref(false)
const renameBusy = ref(false)
const renameError = ref('')
const canRenameActive = computed(() => {
  chatVersion.value
  if (!sessionID.value) return false
  return Boolean(activeSession.value || chat.value?.session?.id === sessionID.value)
})
watch([sessionID, () => props.name], () => {
  inlineTitleEditing.value = false
  renameError.value = ''
})
function startRename(id = sessionID.value): void {
  if (renameBusy.value) return
  const session = sessions.value.find(item => item.id === id)
    ?? (id && id === sessionID.value && chat.value?.session?.id === id ? chat.value.session : undefined)
  if (!session) return
  inlineTitleEditing.value = false
  renameTarget.value = { id, title: sessionDisplayTitle(session) }
  renameError.value = ''
}
function cancelRename(): void { renameTarget.value = null }
function startInlineTitleRename(): void {
  if (renameBusy.value || !canRenameActive.value) return
  renameTarget.value = null
  renameError.value = ''
  inlineTitleEditing.value = true
}
function cancelInlineTitleRename(): void {
  inlineTitleEditing.value = false
}
async function saveInlineTitleRename(nextTitle: string): Promise<void> {
  inlineTitleEditing.value = false
  const targetID = sessionID.value
  const clean = nextTitle.trim()
  const existing = sessions.value.find(item => item.id === targetID)
    ?? (chat.value?.session?.id === targetID ? chat.value.session : undefined)
  if (!targetID || !clean || clean === (existing?.title?.trim() || '') || renameBusy.value) return
  const authority = captureAuthority()
  const name = props.name
  const previousTitle = existing?.title
  const previousPendingTitle = pendingTitles.value[targetID]
  if (existing) applyUpdatedSessionRecord({ ...existing, title: clean })
  renameBusy.value = true
  renameError.value = ''
  try {
    const session = await authority.api.editSession(name, { sessionID: targetID, title: clean })
    if (!authorityIsCurrent(authority) || props.name !== name) return
    applyUpdatedSessionRecord(session)
  } catch (error) {
    if (authorityIsCurrent(authority) && props.name === name) {
      const current = sessions.value.find(item => item.id === targetID)
        ?? (chat.value?.session?.id === targetID ? chat.value.session : undefined)
      if (current?.title === clean) {
        if (previousPendingTitle && !previousTitle?.trim()) {
          pendingTitles.value = { ...pendingTitles.value, [targetID]: previousPendingTitle }
        }
        applyUpdatedSessionRecord({ ...current, title: previousTitle })
      }
      toast('error', `Could not rename thread: ${(error as Error).message}`)
    }
  } finally {
    renameBusy.value = false
  }
}
const titleControl = computed(() => ({
  title: activeSessionLabel.value,
  disabled: !canRenameActive.value,
  busy: renameBusy.value,
  editing: inlineTitleEditing.value,
  onStart: () => startInlineTitleRename(),
  onSave: (title: string) => { void saveInlineTitleRename(title) },
  onCancel: () => cancelInlineTitleRename(),
}))
async function saveRename(title: string, target = renameTarget.value): Promise<void> {
  if (!target || renameBusy.value || !title.trim()) return
  const authority = captureAuthority()
  const name = props.name
  renameBusy.value = true
  renameError.value = ''
  try {
    const session = await authority.api.editSession(name, { sessionID: target.id, title: title.trim() })
    if (!authorityIsCurrent(authority) || props.name !== name) return
    applyUpdatedSessionRecord(session)
    if (renameTarget.value === target) cancelRename()
  } catch (error) {
    if (authorityIsCurrent(authority) && renameTarget.value === target) renameError.value = `Could not rename chat: ${(error as Error).message}`
  } finally { renameBusy.value = false }
}

async function archiveSession(id: string): Promise<void> {
  if (!id || deletingSessionID.value) return
  const authority = captureAuthority()
  deletingSessionID.value = id
  try {
    await authority.api.editSession(props.name, { sessionID: id, archived: true })
    if (!authorityIsCurrent(authority)) return
    forgetSession(id)
    toast('ok', 'Chat archived.')
  } catch (error) {
    if (authorityIsCurrent(authority)) toast('error', `Could not archive chat: ${(error as Error).message}`)
  } finally { deletingSessionID.value = '' }
}

async function deleteSession(id = sessionID.value): Promise<void> {
  if (!id || deletingSessionID.value) return
  if (id === sessionID.value && turn.value) {
    toast('info', 'Stop the running turn before deleting this chat.')
    return
  }
  const target = sessions.value.find(item => item.id === id)
    ?? (id === sessionID.value ? effectiveActiveSession.value : undefined)
  const isShared = target?.visibility === 'shared'
  const authority = captureAuthority()
  const ok = await confirmDialog({
    title: 'Delete this chat?',
    message: isShared
      ? 'The transcript is removed for everyone in this workspace.'
      : 'This private chat and its transcript will be permanently deleted.',
    danger: true,
    confirmLabel: 'Delete',
  })
  if (!ok || !authorityIsCurrent(authority)) return
  deletingSessionID.value = id
  try {
    await authority.api.discardSession(props.name, id)
    if (!authorityIsCurrent(authority)) return
    forgetSession(id)
    toast('ok', 'Chat deleted.')
  } catch (error) {
    if (!authorityIsCurrent(authority)) return
    toast('error', error instanceof ApiError && error.code === 'turn_active'
      ? 'Stop the running turn before deleting this chat.'
      : `Could not delete chat: ${(error as Error).message}`)
  } finally { deletingSessionID.value = '' }
}

// ---- mobile and desktop rail -------------------------------------------------------

interface ConversationRailHandle { open?: () => void; openAndFocus?: () => void; toggle?: (returnFocus?: HTMLElement | null) => void; expanded?: boolean }
const mobileRailOpen = ref(false)
const mobileRailTrigger = ref<HTMLButtonElement | null>(null)
const conversationRail = ref<ConversationRailHandle | null>(null)
const conversationRailExpanded = computed(() => conversationRail.value?.expanded ?? true)
const mobileViewport = ref(
  typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    ? window.matchMedia('(max-width: 767px)').matches
    : false,
)
let mobileViewportQuery: MediaQueryList | null = null
function onMobileViewportChange(event: MediaQueryListEvent | MediaQueryList): void {
  mobileViewport.value = event.matches
}
onMounted(() => {
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    mobileViewportQuery = window.matchMedia('(max-width: 767px)')
    mobileViewport.value = mobileViewportQuery.matches
    mobileViewportQuery.addEventListener?.('change', onMobileViewportChange)
  }
})
onBeforeUnmount(() => {
  mobileViewportQuery?.removeEventListener?.('change', onMobileViewportChange)
})
const questionCollapsed = ref(false)

function isNarrowViewport(): boolean {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(max-width: 767px)').matches
}
function openMobileRail(): void {
  if (mobileRailOpen.value) return
  mobileRailOpen.value = true
  if (!isNarrowViewport()) return
  void nextTick(() => conversationRail.value?.openAndFocus?.())
}
function closeMobileRail(): void {
  if (!mobileRailOpen.value) return
  mobileRailOpen.value = false
  if (isNarrowViewport()) conversationRail.value?.toggle?.()
  void nextTick(() => mobileRailTrigger.value?.focus())
}
function toggleMobileRail(): void {
  if (mobileRailOpen.value) closeMobileRail()
  else openMobileRail()
}
function toggleDesktopRail(event: MouseEvent): void {
  const trigger = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
  conversationRail.value?.toggle?.(trigger)
  void nextTick(() => {
    if (trigger?.isConnected && !trigger.hasAttribute('disabled')) trigger.focus()
  })
}
function handleRailShellEscape(event: KeyboardEvent): void {
  if (props.compact && props.chatsOpen) {
    event.preventDefault()
    event.stopPropagation()
    emit('update:chatsOpen', false)
    focusComposer()
    return
  }
  if (!mobileRailOpen.value) return
  event.preventDefault()
  event.stopPropagation()
  closeMobileRail()
}
function syncMobileRailViewport(): void {
  if (mobileRailOpen.value && !isNarrowViewport()) mobileRailOpen.value = false
}

watch(
  [() => props.compact, () => props.chatsOpen, conversationRail],
  ([isCompact, open, rail]) => {
    if (isCompact && open && rail) rail.open?.()
  },
  { immediate: true, flush: 'post' },
)

// ---- per-thread model and reasoning effort ------------------------------------------

const modelSlice = computed(() => { revision.value; return props.store.models })
const modelProviderSlice = computed(() => { revision.value; return props.store.modelProviders })
const draftModel = ref('')
const draftReasoningEffortByModel = ref<Record<string, string>>({})
let draftModelCustomized = false
const modelSaving = ref(false)
const modelSaveError = ref('')
const lastModelSaveAction = ref<(() => Promise<void>) | null>(null)

const effectiveActiveSession = computed(() => {
  chatVersion.value
  const chatSession = chat.value?.session?.id === sessionID.value ? chat.value.session : undefined
  return chatSession ?? activeSession.value
})
const agentDefaultModelName = computed(() => {
  if (harnessBacked.value) return agent.value?.spec.runtime.harness?.defaultModel?.trim() || ''
  return agent.value?.spec.runtime.model?.modelRef?.name?.trim() || ''
})
const agentModelNames = computed<string[]>(() => {
  if (harnessBacked.value) return []
  const names: string[] = []
  const add = (raw?: string) => {
    const clean = (raw ?? '').trim()
    if (clean && !names.includes(clean)) names.push(clean)
  }
  const m = agent.value?.spec.runtime.model
  if (!m) return []
  add(m.modelRef?.name)
  add(m.background?.name)
  for (const f of m.fallbacks ?? []) add(f.name)
  return names
})
const sessionEffortMap = computed(() =>
  sessionID.value
    ? normalizeReasoningEffortMap(effectiveActiveSession.value?.settings?.reasoningEffortByModel)
    : draftReasoningEffortByModel.value,
)
const harnessEdgeCatalog = computed(() => {
  revision.value
  return harnessBacked.value ? edgeHarnessModelsForAgent(props.store, agent.value) : []
})
const menuModels = computed<AIModelMenuChoice[]>(() => {
  if (harnessBacked.value) {
    const h = agent.value?.spec.runtime.harness
    const providerType = providerTypeForHarness(h?.harness)
    const defaultName = agentDefaultModelName.value || harnessEdgeCatalog.value[0]?.id || ''
    const choices: AIModelMenuChoice[] = harnessEdgeCatalog.value.map(edgeEntry => {
      const effortOptions = (edgeEntry.reasoningEfforts ?? []).map(value => ({ value, label: reasoningEffortLabel(value) }))
      const effort = effectiveEffortForModel(sessionEffortMap.value, edgeEntry.id)
      const baseline = edgeEntry.defaultReasoningEffort || ''
      return {
        id: edgeEntry.id,
        name: edgeEntry.displayName?.trim() || edgeEntry.id,
        model: edgeEntry.id,
        brand: detectAIModelBrand({ providerType, modelID: edgeEntry.id, modelName: edgeEntry.id }),
        default: edgeEntry.id === defaultName,
        defaultEffortLabel: baseline ? reasoningEffortLabel(baseline) : '',
        effort,
        effortOptions,
        resetRequired: isUnsupportedReasoningEffort(effort, effortOptions),
      }
    })
    const fallbackIDs = (
      !sessionID.value && harnessEdgeCatalog.value.length === 0
        ? [agentDefaultModelName.value, draftModel.value.trim()]
        : [agentDefaultModelName.value, sessionID.value ? (effectiveActiveSession.value?.model ?? '').trim() : '']
    ).filter(Boolean)
    for (const id of fallbackIDs) {
      if (choices.some(c => c.id === id)) continue
      const effortOptions = reasoningOptionsForModel({ providerType, modelID: id })
      const effort = effectiveEffortForModel(sessionEffortMap.value, id)
      choices.push({
        id,
        name: id,
        model: id,
        brand: detectAIModelBrand({ providerType, modelID: id, modelName: id }),
        default: id === defaultName,
        defaultEffortLabel: '',
        effort,
        effortOptions,
        resetRequired: isUnsupportedReasoningEffort(effort, effortOptions),
      })
    }
    return choices
  }
  return agentModelNames.value.flatMap(id => {
    const modelCR = modelSlice.value.data.find(m => m.metadata.name === id)
    if (id === 'default' && !modelCR) return []
    const providerName = modelCR?.spec.providerRef?.name
    const provider = providerName ? modelProviderSlice.value.data.find(p => p.metadata.name === providerName) : undefined
    const modelID = modelCR?.spec.model || id
    const effortOptions = reasoningOptionsForModel({ providerType: provider?.spec.type, modelID })
    const effort = effectiveEffortForModel(sessionEffortMap.value, id)
    const baseline = modelCR?.spec.reasoningEffort?.trim() || ''
    const unreadyMessage = modelUnreadyMessage(modelCR)
    return [{
      id,
      name: modelCR?.spec.displayName?.trim() || id,
      model: modelID,
      brand: detectAIModelBrand({ providerType: provider?.spec.type, modelID, modelName: id }),
      default: id === agentDefaultModelName.value,
      defaultEffortLabel: baseline ? reasoningEffortLabel(baseline) : '',
      effort,
      effortOptions,
      resetRequired: isUnsupportedReasoningEffort(effort, effortOptions),
      ...(unreadyMessage !== undefined ? { ready: false, statusMessage: unreadyMessage } : {}),
    }]
  })
})
const showModelReasoningPicker = computed(() => menuModels.value.length > 0)
const showUnifiedModelMenu = computed(() => showModelReasoningPicker.value || Boolean(props.agentChoices?.length))
const hasComposerActions = computed(() => (
  Boolean(slots['composer-actions'])
  || showUnifiedModelMenu.value
  || (harnessBacked.value && !props.sideQuestion && acpToolbarOptions.value.length > 0)
))
const selectedModelID = computed(() => {
  const chosen = sessionID.value
    ? (effectiveActiveSession.value?.model ?? '').trim()
    : draftModel.value.trim()
  if (chosen && (harnessBacked.value || agentModelNames.value.includes(chosen))) {
    if (menuModels.value.some(m => m.id === chosen)) return chosen
  }
  return agentDefaultModelName.value || menuModels.value[0]?.id || ''
})
const harnessDisplayLabel = computed(() => {
  if (!harnessBacked.value) return ''
  return harnessLabelForName(agent.value?.spec.runtime.harness?.harness) || 'Harness'
})

const preferenceUserKey = computed(() => user.value?.id || user.value?.email || '')
const effectiveDefaultModelName = computed(() =>
  agentDefaultModelName.value || (harnessBacked.value ? harnessEdgeCatalog.value[0]?.id || '' : ''),
)

function persistModelPreference(modelID: string, effortMap: Record<string, string>): void {
  saveAgentModelPreference(props.api.cluster, props.name, {
    model: modelID === effectiveDefaultModelName.value ? '' : modelID,
    reasoningEffortByModel: effortMap,
  }, undefined, preferenceUserKey.value)
}

function loadDraftModelPreference(): void {
  const pref = loadAgentModelPreference(props.api.cluster, props.name, undefined, preferenceUserKey.value)
  draftModel.value = pref.model ?? ''
  draftReasoningEffortByModel.value = pref.reasoningEffortByModel ?? {}
  draftModelCustomized = false
}

function isAllowedSessionModel(clean: string): boolean {
  if (!clean) return false
  if (harnessBacked.value) return menuModels.value.some(m => m.id === clean)
  return agentModelNames.value.includes(clean)
}

function applyUpdatedSessionRecord(updated: Session): void {
  if (updated.title?.trim()) clearPendingTitle(updated.id)
  const idx = sessions.value.findIndex(item => item.id === updated.id)
  if (idx >= 0) sessions.value.splice(idx, 1, mergeSessionMonotonic(sessions.value[idx], updated))
  if (chat.value && chat.value.sessionID === updated.id) {
    chat.value.session = chat.value.session ? mergeSessionMonotonic(chat.value.session, updated) : updated
    chatVersion.value++
  }
}

async function selectSessionModel(modelID: string): Promise<void> {
  const clean = modelID.trim()
  if (!isAllowedSessionModel(clean)) return
  modelSaveError.value = ''
  if (!sessionID.value) {
    draftModel.value = clean === effectiveDefaultModelName.value ? '' : clean
    draftModelCustomized = true
    persistModelPreference(clean, sessionEffortMap.value)
    lastModelSaveAction.value = null
    return
  }
  const targetSessionID = sessionID.value
  const targetAgent = props.name
  const authority = captureAuthority()
  const effortSnapshot = sessionEffortMap.value
  lastModelSaveAction.value = () => selectSessionModel(clean)
  modelSaving.value = true
  try {
    const updated = await authority.api.editSession(targetAgent, {
      sessionID: targetSessionID,
      model: clean,
    })
    if (!authorityIsCurrent(authority) || props.name !== targetAgent || sessionID.value !== targetSessionID) return
    persistModelPreference(clean, effortSnapshot)
    applyUpdatedSessionRecord(updated)
    lastModelSaveAction.value = null
  } catch (error) {
    if (!authorityIsCurrent(authority) || props.name !== targetAgent || sessionID.value !== targetSessionID) return
    modelSaveError.value = `Could not change the model: ${(error as Error).message}`
  } finally {
    if (sessionID.value === targetSessionID && props.name === targetAgent) modelSaving.value = false
  }
}

async function selectModelAndEffort(detail: { modelID: string; effort: string }): Promise<void> {
  const cleanModel = detail.modelID.trim()
  if (!isAllowedSessionModel(cleanModel)) return
  const cleanEffort = detail.effort.trim()
  modelSaveError.value = ''
  const nextEffortMap = { ...sessionEffortMap.value }
  if (cleanEffort) nextEffortMap[cleanModel] = cleanEffort
  else delete nextEffortMap[cleanModel]
  const normalizedEfforts = normalizeReasoningEffortMap(nextEffortMap)
  if (!sessionID.value) {
    draftModel.value = cleanModel === effectiveDefaultModelName.value ? '' : cleanModel
    draftReasoningEffortByModel.value = normalizedEfforts
    draftModelCustomized = true
    persistModelPreference(cleanModel, normalizedEfforts)
    lastModelSaveAction.value = null
    return
  }
  const targetSessionID = sessionID.value
  const targetAgent = props.name
  const authority = captureAuthority()
  const nextSettings: Record<string, unknown> = { ...(effectiveActiveSession.value?.settings ?? {}) }
  if (Object.keys(normalizedEfforts).length) nextSettings.reasoningEffortByModel = normalizedEfforts
  else delete nextSettings.reasoningEffortByModel
  lastModelSaveAction.value = () => selectModelAndEffort({ modelID: cleanModel, effort: cleanEffort })
  modelSaving.value = true
  try {
    const updated = await authority.api.editSession(targetAgent, {
      sessionID: targetSessionID,
      model: cleanModel,
      settings: nextSettings,
    })
    if (!authorityIsCurrent(authority) || props.name !== targetAgent || sessionID.value !== targetSessionID) return
    persistModelPreference(cleanModel, normalizedEfforts)
    applyUpdatedSessionRecord(updated)
    lastModelSaveAction.value = null
  } catch (error) {
    if (!authorityIsCurrent(authority) || props.name !== targetAgent || sessionID.value !== targetSessionID) return
    modelSaveError.value = `Could not save model preferences: ${(error as Error).message}`
  } finally {
    if (sessionID.value === targetSessionID && props.name === targetAgent) modelSaving.value = false
  }
}

function retryModelSave(): void {
  const action = lastModelSaveAction.value
  if (action && !modelSaving.value) void action()
}

// ---- readiness: nobody types to an Agent until it can answer -------------------
//
// The composer stays where it is, disabled, with one line saying what the
// Agent waits for (readiness.ts): a draft typed earlier is kept. A missing
// model is one of those reasons (Validated / ModelUsable say so).

const readiness = computed<AgentReadiness>(() => props.readiness ?? agentReadiness(agent.value))
const agentReady = computed(() => readiness.value.ready)
const setupSteps = computed(() => agentSetupSteps(agent.value))
const modelsHref = computed(() => aiPageHref(props.api.ctx, 'models'))

const blockedRecovery = computed<BlockedAgentRecovery | null>(() => {
  revision.value
  return classifyBlockedAgent({
    agent: agent.value,
    readiness: readiness.value,
    store: props.store,
  })
})
const modelCatalogPending = computed(() => {
  revision.value
  return Boolean(
    agent.value
    && !agentReady.value
    && readiness.value.state === 'blocked'
    && readiness.value.condition === 'ModelUsable'
    && !harnessBacked.value
    && (readiness.value.reason === 'NotFound' || readiness.value.reason === 'InvalidSpec')
    && isModelCatalogPending(props.store),
  )
})
const showBlockedCard = computed(() =>
  Boolean(messagesHasSnapshot.value && messages.value.length === 0 && agent.value && !agentReady.value && readiness.value.state === 'blocked' && blockedRecovery.value),
)
const bannerReadySwitchModel = computed(() =>
  blockedRecovery.value?.kind === 'missing-model-switch' && blockedRecovery.value.availableModels[0]?.ready
    ? blockedRecovery.value.availableModels[0]
    : null,
)
const blockedHeaderBadge = computed<{ label: string; tone: 'warning' | 'danger' } | null>(() => {
  if (props.compact || !agent.value || agentReady.value || readiness.value.state !== 'blocked') return null
  const r = blockedRecovery.value
  if (!r) return null
  if (r.kind === 'no-workspace-models') return { label: 'Needs model', tone: 'warning' }
  if (r.kind === 'missing-model-switch') {
    return { label: r.missingModelName ? `${r.missingModelName} (missing)` : 'Needs model', tone: 'warning' }
  }
  if (r.kind === 'model-not-ready') {
    return { label: r.modelName ? `${r.modelName} (error)` : 'Model error', tone: 'danger' }
  }
  return { label: `${r.stepLabel} blocked`, tone: 'warning' }
})
const modelSwitching = ref(false)
const modelSwitchError = ref('')
let modelSwitchSerial = 0

function openConfig(): void {
  emit('navigate', { kind: 'agent', name: props.name, tab: 'config' })
}

function openAI(path: string, event?: MouseEvent): void {
  const clean = path.replace(/^\/+/, '')
  if (event) {
    followAddonLink(props.api.ctx, 'ai', clean, event)
    if (!event.defaultPrevented) return
  } else if (!props.api.ctx.navigateTo?.({ addon: 'ai', path: clean })) {
    return
  }
  if (props.compact) props.api.ctx.overlay?.close()
}

async function switchAgentModel(modelName: string): Promise<void> {
  const clean = modelName.trim()
  if (!clean || modelSwitching.value || !agent.value || harnessBacked.value) return
  const serial = ++modelSwitchSerial
  const authority = captureAuthority()
  const targetAgent = props.name
  modelSwitching.value = true
  modelSwitchError.value = ''
  try {
    await authority.api.patchAgent(targetAgent, {
      spec: {
        runtime: {
          model: {
            modelRef: { name: clean },
          },
        },
      },
    })
    if (!authorityIsCurrent(authority) || props.name !== targetAgent) return
    await props.store.refresh('agents')
    if (!authorityIsCurrent(authority) || props.name !== targetAgent) return
    pendingPrimedFocus.value = true
  } catch (error) {
    if (!authorityIsCurrent(authority) || props.name !== targetAgent) return
    modelSwitchError.value = isForbidden(error)
      ? 'You do not have permission to change this agent’s model.'
      : errorMessage(error)
  } finally {
    if (serial === modelSwitchSerial) modelSwitching.value = false
  }
}

function navigateForFailure(_target: FailureRecoveryTarget): void {
  // Models and their connections are the ai add-on's; the agent's choice of
  // one is its configuration.
  emit('navigate', { kind: 'agent', name: props.name, tab: 'config' })
}

// ---- per-thread visibility ---------------------------------------------------

const defaultDraftVisibility = computed<'private' | 'shared'>(() =>
  props.initialVisibility ?? (props.pendingProject ? 'shared' : 'private'),
)
const draftVisibility = ref<'private' | 'shared'>(defaultDraftVisibility.value)
const draftVisibilityCustomized = ref(false)
const visibilitySaving = ref(false)
const visibilitySaveError = ref('')

watch([defaultDraftVisibility, sessionID], ([nextDefault, id]) => {
  visibilitySaveError.value = ''
  if (!id && !draftVisibilityCustomized.value) {
    draftVisibility.value = nextDefault
  }
}, { immediate: true })

function selectDraftVisibility(next: 'private' | 'shared'): void {
  if (sessionID.value) return
  draftVisibility.value = next
  draftVisibilityCustomized.value = true
  visibilitySaveError.value = ''
}

const activeSessionKnown = computed(() =>
  !sessionID.value || Boolean(effectiveActiveSession.value),
)
const activeSessionVisibility = computed<'private' | 'shared'>(() => {
  if (props.sideQuestion && props.sideQuestionVisibility === 'shared') return 'shared'
  if (!sessionID.value) return draftVisibility.value
  return effectiveActiveSession.value?.visibility === 'shared' ? 'shared' : 'private'
})
const activeSessionCreatedBy = computed(() => (effectiveActiveSession.value?.createdBy ?? '').trim())
const activeSessionCreatedByLabel = computed(() => {
  const creator = activeSessionCreatedBy.value
  if (!creator) return ''
  return authorLabel(creator, currentUserWithRbac.value, directoryMembers.value)
})

function resolvePresenceDisplayName(actor: string, fallback: string): string {
  return directory.displayNameFor(actor, fallback)
}

const presenceTargetKey = computed(() => {
  if (!props.presenceActive) return ''
  if (activeSessionVisibility.value !== 'shared') return ''
  if (!sessionID.value || !props.name || props.drilledBreadcrumb) return ''
  return `${props.api.cluster}:${props.name}:${sessionID.value}`
})

const presence = useResourcePresence<TypingFocusPayload>({
  fetch: (url, init) => props.api.ctx.fetch(url, init),
  resourceKey: presenceTargetKey,
  getStreamUrl: () => (props.name && sessionID.value ? props.api.presenceStreamUrl(props.name) : null),
  getUpdateUrl: () => (props.name && sessionID.value ? props.api.presenceUrl(props.name) : null),
  getSelfUser: () => {
    const current = currentUserWithRbac.value
    if (!current) return null
    return {
      id: current.id,
      email: current.email,
      name: user.value?.displayName,
      rbacIdentity: current.rbacIdentity,
    }
  },
  extraPayload: () => ({ sessionID: sessionID.value }),
  resolveDisplayName: resolvePresenceDisplayName,
  parseFocus: parseTypingFocus,
  formatLocation: (focus, peer): string | undefined => (
    focus?.typing && activeTypistState.value.activeActorKeys.has(normalizeActorKey(peer.actor) || peer.peerId)
      ? 'Typing…'
      : undefined
  ),
  isJumpable: () => false,
  debounceMs: 0,
})

const typingTracker = createRemoteTypingTracker({
  getClockOffsetMs: () => presence.serverClockOffsetMs.value,
})
const typingExpiryTick = ref(0)
let typingExpiryTimer: ReturnType<typeof setTimeout> | null = null

function clearTypingExpiryTimer(): void {
  if (typingExpiryTimer !== null) {
    clearTimeout(typingExpiryTimer)
    typingExpiryTimer = null
  }
}

const activeTypistState = computed<{ names: string[]; activePeerIds: Set<string>; activeActorKeys: Set<string>; nextExpiryMs: number | null }>(() => {
  void typingExpiryTick.value
  if (!presenceTargetKey.value) return { names: [], activePeerIds: new Set<string>(), activeActorKeys: new Set<string>(), nextExpiryMs: null }
  return typingTracker.compute(presence.remotePeers.value, resolvePresenceDisplayName)
})
const activeTypistNames = computed(() => activeTypistState.value.names)

const presenceStatePayload = computed<{ viewers: PresenceViewer[]; state: PresenceState }>(() => {
  if (!presenceTargetKey.value) return { viewers: [], state: 'ready' }
  return {
    viewers: presence.remoteViewers.value,
    state: presence.state.value,
  }
})
watch(presenceStatePayload, (payload) => {
  emit('presence-state', payload)
}, { immediate: true })

watch(
  [presenceTargetKey, activeTypistState],
  ([key, state]) => {
    clearTypingExpiryTimer()
    if (!key) {
      typingTracker.clear()
      return
    }
    if (state.nextExpiryMs === null) return
    const delay = Math.max(0, state.nextExpiryMs - Date.now())
    typingExpiryTimer = setTimeout(() => {
      typingExpiryTimer = null
      typingExpiryTick.value += 1
    }, delay)
  },
  { immediate: true },
)

const typingController = createTypingBroadcastController({
  isActive: () => Boolean(presenceTargetKey.value),
  pushFocus: (focus) => presence.pushFocus(focus),
})

function onComposerFocusOut(event: FocusEvent): void {
  const current = event.currentTarget as HTMLElement | null
  const next = event.relatedTarget
  if (current && next instanceof Node && current.contains(next)) return
  typingController.clearNow()
}

watch(presenceTargetKey, () => {
  typingController.clearNow()
  typingTracker.clear()
  clearTypingExpiryTimer()
})
const canShareActiveSession = computed(() => {
  if (!sessionID.value || !effectiveActiveSession.value || activeSessionVisibility.value !== 'private') return false
  return isSessionCreator(activeSessionCreatedBy.value, currentUserWithRbac.value)
})
const activeSessionHasAttachments = computed(() =>
  messages.value.some(m => (m.attachments?.length ?? 0) > 0),
)

let lastSyncedSessionSig = ''
watch([sessionID, () => props.name], () => {
  lastSyncedSessionSig = ''
})
watch(
  () => {
    chatVersion.value
    const s = chat.value?.session
    if (!s || chat.value?.sessionID !== sessionID.value) return null
    return s
  },
  liveSession => {
    if (!liveSession || liveSession.id !== sessionID.value) return
    const sig = `${liveSession.id}|${liveSession.visibility}|${liveSession.title ?? ''}|${liveSession.archived ? 1 : 0}|${liveSession.updatedAt ?? ''}|${projectFromSession(liveSession) ?? ''}|${touchedProjectsFromSession(liveSession).join(',')}|${liveSession.settings?.projectUnlinked ? 1 : 0}`
    if (sig === lastSyncedSessionSig) return
    lastSyncedSessionSig = sig
    const idx = sessions.value.findIndex(item => item.id === liveSession.id)
    if (idx >= 0) {
      sessions.value.splice(idx, 1, mergeSessionMonotonic(sessions.value[idx], liveSession))
    }
    emit('session-updated', { agent: props.name, session: liveSession })
  },
)

const activeSessionShareUrl = computed(() => {
  if (!sessionID.value || activeSessionVisibility.value !== 'shared') return ''
  return buildThreadHref(props.api.ctx, props.name, sessionID.value)
})

const visibilityStatePayload = computed(() => ({
  visibility: activeSessionVisibility.value,
  persisted: Boolean(sessionID.value),
  ready: activeSessionKnown.value,
  sessionKey: sessionID.value || 'draft',
  canShare: canShareActiveSession.value,
  busy: visibilitySaving.value,
  createdBy: activeSessionCreatedByLabel.value,
  hasAttachments: activeSessionHasAttachments.value,
  error: visibilitySaveError.value,
  shareUrl: activeSessionShareUrl.value,
}))
watch(visibilityStatePayload, state => {
  emit('visibility-state', state)
}, { immediate: true })

async function shareActiveSession(): Promise<void> {
  const id = sessionID.value
  const targetAgent = props.name
  if (!id || !canShareActiveSession.value || visibilitySaving.value) return
  const authority = captureAuthority()
  visibilitySaving.value = true
  visibilitySaveError.value = ''
  try {
    const updated = await authority.api.editSession(targetAgent, {
      sessionID: id,
      visibility: 'shared',
    })
    if (!authorityIsCurrent(authority) || props.name !== targetAgent || sessionID.value !== id) return
    lastSyncedSessionSig = `${updated.id}|${updated.visibility}|${updated.title ?? ''}|${updated.archived ? 1 : 0}|${updated.updatedAt ?? ''}`
    applyUpdatedSessionRecord(updated)
    emit('session-updated', { agent: targetAgent, session: updated })
    toast('ok', 'Thread shared with workspace.')
  } catch (error) {
    if (!authorityIsCurrent(authority) || props.name !== targetAgent || sessionID.value !== id) return
    visibilitySaveError.value = `Could not share thread: ${(error as Error).message}`
  } finally {
    if (sessionID.value === id && props.name === targetAgent) visibilitySaving.value = false
  }
}

// ---- composer --------------------------------------------------------------------

const composer = ref<InstanceType<typeof AgentRichComposer> | null>(null)
const draft = ref('')
const contentParts = ref<AgentKitComposerPart[]>([])
const attachmentsPending = ref(false)
const sending = ref(false)
const stopping = ref(false)
// A new chat's session id, made here so files attached before the first
// message belong to the session that message creates.
const pendingSessionID = ref(newSessionID())
const draftScope = computed(() => sessionID.value || pendingSessionID.value)
const userKey = computed(() => user.value?.id || user.value?.email || '')
watch(userKey, next => {
  syncThreadCacheUser(next)
}, { immediate: true })
const composerOwnerKey = computed(() => JSON.stringify([props.api.cluster, userKey.value, props.name]))
const currentDraftKey = computed(() => draftKey(props.api.cluster, userKey.value, props.name, sessionID.value || props.draftScopeSuffix || ''))
let draftLoading = false
let skipNextDraftKeyLoad = false
let sendingDraftKey = ''
watch(currentDraftKey, key => {
  if (skipNextDraftKeyLoad) {
    skipNextDraftKeyLoad = false
    return
  }
  draftLoading = true
  const saved = readChatDraft(key)
  draft.value = saved.content
  contentParts.value = saved.contentParts
  attachmentsPending.value = false
  draftLoading = false
}, { immediate: true })
watch([draft, contentParts], () => {
  if (draftLoading || (sending.value && currentDraftKey.value === sendingDraftKey)) return
  writeChatDraft(currentDraftKey.value, { content: draft.value, contentParts: contentParts.value })
}, { deep: true })

// ---- attachments ---------------------------------------------------------------

// What the caller uploaded in this session (and their drafts), by id: the
// receipts a sent message's files are shown with. Someone else's upload is
// not listed; its message says a file was attached.
const receipts = ref(new Map<string, AgentKitAttachmentReceipt>())
const receiptsLoaded = ref(false)
const inputCapabilities = ref<InputCapabilities | undefined>(undefined)
// attachmentsUnavailable is why files cannot be attached here: no blob store
// (501), or what the agent's runtime says (e.g. an unconfigured harness).
const attachmentsUnavailable = ref('')
let attachmentSerial = 0
let attachmentController: AbortController | null = null

async function loadAttachments(scope = draftScope.value): Promise<void> {
  const serial = ++attachmentSerial
  attachmentController?.abort()
  const controller = new AbortController()
  attachmentController = controller
  const authority = captureAuthority()
  const name = props.name
  try {
    const list = await authority.api.listAttachments(name, scope, controller.signal)
    if (serial !== attachmentSerial || controller.signal.aborted || !authorityIsCurrent(authority, { ignoreRoute: true }) || props.name !== name || draftScope.value !== scope) return
    const map = new Map(receipts.value)
    for (const receipt of list.items) map.set(receipt.id, receipt)
    receipts.value = map
    receiptsLoaded.value = true
    inputCapabilities.value = list.inputCapabilities
    attachmentsUnavailable.value = list.inputCapabilities && !list.inputCapabilities.attachments
      ? (list.inputCapabilities.reason || 'This agent cannot receive files.')
      : ''
    // A saved draft's receipt that is no longer listed expired (a draft is
    // kept for a day) or was removed.
    const listed = new Set(list.items.map(receipt => receipt.id))
    const kept = contentParts.value.filter(part => part.type !== 'attachment' || listed.has(part.attachment.id))
    if (kept.length !== contentParts.value.length && !sending.value) {
      contentParts.value = kept
      toast('info', 'Some saved attachment drafts expired and were removed. Attach those files again to send them.')
    }
  } catch (error) {
    // Unread, whose files a message carries is unknown: none is called
    // someone else's.
    if (controller.signal.aborted || serial !== attachmentSerial || !authorityIsCurrent(authority, { ignoreRoute: true }) || props.name !== name || draftScope.value !== scope) return
    if (error instanceof ApiError && error.status === 501) {
      attachmentsUnavailable.value = 'File attachments are not available: the agents add-on has no attachment storage configured.'
    }
  } finally {
    if (attachmentController === controller) attachmentController = null
  }
}
watch([() => props.api, () => props.name], () => {
  receipts.value = new Map()
  receiptsLoaded.value = false
  inputCapabilities.value = undefined
  attachmentsUnavailable.value = ''
})
watch(draftScope, scope => { void loadAttachments(scope) }, { immediate: true })

// loadMcpApp opens a tool call's MCP App result view in this session.
function loadMcpApp(app: ToolApp, signal: AbortSignal): Promise<VerifiedMcpAppView> {
  return props.api.mcpAppView(props.name, sessionID.value, app, signal)
}
function loadChatAttachment(receipt: AgentKitAttachmentReceipt, signal: AbortSignal): Promise<Blob> {
  return props.api.attachmentBytes(props.name, draftScope.value, receipt.id, signal)
}
const loadChatAttachmentByID = computed(() => {
  const api = props.api
  const name = props.name
  const scope = draftScope.value
  return (id: string, signal: AbortSignal): Promise<Blob> => api.attachmentBytes(name, scope, id, signal)
})
function messageReceipts(message: ChatMessage): AgentKitAttachmentReceipt[] {
  return (message.attachments ?? []).flatMap(id => receipts.value.get(id) ?? [])
}
function foreignAttachments(message: ChatMessage): number {
  if (!receiptsLoaded.value) return 0
  const annotationAttachmentIDs = new Set(
    (message.annotations ?? [])
      .map(ann => ann.attachmentID)
      .filter((id): id is string => Boolean(id)),
  )
  return (message.attachments ?? []).filter(id => !receipts.value.has(id) && !annotationAttachmentIDs.has(id)).length
}

// ---- skills (enabled catalog + per-turn /skill selection) -------------------

const agentSkills = computed(() => (agent.value?.spec.skills ?? []).map(skill => skill.name))
const agentSkillsKey = computed(() => agentSkills.value.join(','))
const harnessBacked = computed(() => agent.value?.spec?.runtime?.type === 'Harness')

const skillCatalog = ref<AgentSkillCatalog | null>(null)
const skillCatalogAgent = ref('')
const skillCatalogSettled = ref(false)
let skillCatalogSerial = 0

async function loadSkillCatalog(): Promise<void> {
  const serial = ++skillCatalogSerial
  const authority = captureAuthority()
  const name = props.name
  if (!name) return
  const cluster = props.api.cluster || ''
  const cachedCatalog = getCachedSkillCatalog(cluster, name, agentSkillsKey.value)
  if (cachedCatalog) {
    skillCatalog.value = cachedCatalog
    skillCatalogAgent.value = name
    skillCatalogSettled.value = true
    return
  }
  try {
    const catalog = await loadOrDedupeSkillCatalog(cluster, name, agentSkillsKey.value, () => authority.api.skillCatalog(name))
    if (serial !== skillCatalogSerial || !authorityIsCurrent(authority, { ignoreRoute: true }) || props.name !== name) return
    skillCatalog.value = catalog
    skillCatalogAgent.value = name
    skillCatalogSettled.value = true
  } catch {
    if (serial !== skillCatalogSerial || props.name !== name) return
    skillCatalog.value = null
    skillCatalogAgent.value = ''
    skillCatalogSettled.value = true
  }
}

watch([() => props.api, () => props.name], () => {
  skillCatalog.value = null
  skillCatalogAgent.value = ''
  skillCatalogSettled.value = false
})
watch([() => props.api, () => props.name, agentSkillsKey], () => {
  void loadSkillCatalog()
}, { immediate: true })

const skillInputCapabilities = computed(() =>
  skillCatalogAgent.value === props.name ? skillCatalog.value?.inputCapabilities : undefined,
)
const skillsAvailable = computed(() =>
  skillInputCapabilities.value?.skills !== false,
)
const skillsUnavailableReason = computed(() =>
  (!skillsAvailable.value ? skillInputCapabilities.value?.reason : '') || '',
)
const composerAttachmentsUnavailableLabel = computed(() =>
  !skillsAvailable.value ? 'Files & skills' : 'Files',
)
const composerAttachmentsUnavailableReason = computed(() => {
  const fileReason = attachmentsUnavailable.value.trim()
  const skillReason = !skillsAvailable.value ? skillsUnavailableReason.value.trim() : ''
  if (fileReason && skillReason && skillReason !== fileReason) {
    return `${fileReason} ${skillReason}`
  }
  return fileReason || skillReason
})
const enabledComposerSkills = computed<AgentKitSkill[]>(() => {
  if (!skillsAvailable.value || skillCatalogAgent.value !== props.name) return []
  return (skillCatalog.value?.skills ?? [])
    .filter(skill => skill.enabled)
    .map(skill => ({
      id: skill.id,
      name: skill.name,
      description: skill.description || '',
      scope: skill.scope === 'system' || skill.scope === 'addon' ? skill.scope : 'workspace',
      enabled: true,
      ...(skill.tags?.length ? { tags: skill.tags } : {}),
      ...(skill.pinned ? { pinned: true } : {}),
    }))
})
const liveHarnessCommands = computed<readonly AvailableCommand[]>(() => {
  chatVersion.value
  return availableCommandsOf(chat.value)
})
const harnessCommands = computed<readonly AvailableCommand[]>(() => {
  if (liveHarnessCommands.value.length > 0) return liveHarnessCommands.value
  if (!harnessBacked.value || props.sideQuestion) return []
  return previewSessionMetaAgent.value === props.name && previewSessionMetaSessionID.value === sessionID.value.trim()
    ? (previewSessionMeta.value?.availableCommands ?? [])
    : []
})
const harnessCommandBadge = computed(() => {
  const previewName = previewSessionMetaAgent.value === props.name && previewSessionMetaSessionID.value === sessionID.value.trim()
    ? previewSessionMeta.value?.harness
    : ''
  return harnessLabelForName(agent.value?.spec.runtime.harness?.harness)
    || harnessLabelForName(previewName)
    || harnessDisplayLabel.value
    || 'Harness'
})
const composerCommands = computed<AgentKitSlashCommand[]>(() => {
  const cmds: AgentKitSlashCommand[] = []
  const seen = new Set<string>()
  const showPlanCmd = !props.sideQuestion && (!harnessBacked.value || Boolean(acpPlanBinding.value))
  if (showPlanCmd) {
    const active = harnessBacked.value ? acpPlanActive.value : sessionPlanMode.value
    cmds.push({
      id: 'plan',
      label: 'plan',
      description: active
        ? 'Exit plan mode and return to normal execution.'
        : 'Enter read-only plan mode to design before making changes.',
      action: true,
      inline: true,
      active,
      icon: 'plan',
      source: 'railgrid',
    })
    seen.add('plan')
  }
  if (props.allowBtw && !props.sideQuestion) {
    cmds.push({
      id: 'btw',
      label: 'btw',
      description: 'Ask a quick question without interrupting the main conversation.',
      action: true,
      icon: 'side-question',
      source: 'railgrid',
    })
    seen.add('btw')
  }
  if (skillsAvailable.value) {
    cmds.push({ id: 'skill', label: 'Skill', description: 'Attach an enabled skill to this turn' })
    seen.add('skill')
  }
  if (!props.sideQuestion) {
    const badge = harnessCommandBadge.value
    for (const cmd of harnessCommands.value) {
      const name = normalizeAgentKitCommandID(cmd.name)
      const key = name.toLowerCase()
      if (!name || seen.has(key)) continue
      seen.add(key)
      cmds.push({
        id: name,
        label: name,
        description: cmd.description || `Run /${name}`,
        action: true,
        inline: true,
        icon: 'harness',
        source: 'harness',
        group: badge,
        badge,
        ...(cmd.inputHint ? { inputHint: cmd.inputHint } : {}),
      })
    }
  }
  return cmds
})
async function handleComposerInvokeCommand(detail: { id: string; argument: string }): Promise<boolean> {
  if (detail.id === 'plan' && !props.sideQuestion && (!harnessBacked.value || acpPlanBinding.value)) {
    if (composerSteerMode.value || (harnessBacked.value && composerHasActiveRun.value)) {
      toast('info', 'Wait for the current turn to finish before changing plan mode.')
      return false
    }
    const arg = detail.argument.trim()
    const currentlyActive = harnessBacked.value ? acpPlanActive.value : sessionPlanMode.value
    if (arg) {
      if (!currentlyActive) {
        const ok = await setPlanMode(true)
        if (!ok) return false
      }
      return submitMessage(undefined, { directText: arg })
    }
    const ok = await setPlanMode(!currentlyActive)
    if (ok) toast('info', !currentlyActive ? 'Plan mode enabled.' : 'Plan mode disabled.')
    return ok
  }
  if (detail.id === 'btw' && props.allowBtw && !props.sideQuestion) {
    emit('invoke-btw', detail.argument)
    return true
  }
  if (!props.sideQuestion && harnessCommands.value.some(c => c.name.toLowerCase() === detail.id.toLowerCase())) {
    const arg = detail.argument.trim()
    return submitMessage(undefined, { directText: arg ? `/${detail.id} ${arg}` : `/${detail.id}` })
  }
  return false
}
const skillLabels = computed<Record<string, string>>(() => {
  if (skillCatalogAgent.value !== props.name || !skillCatalog.value) return {}
  const map: Record<string, string> = {}
  for (const skill of skillCatalog.value.skills) {
    map[skill.id] = skill.name
    if (!(skill.name in map)) map[skill.name] = skill.name
  }
  return map
})
const selectedComposerSkills = computed<AgentKitSkill[]>(() => {
  const byID = new Map(enabledComposerSkills.value.map(skill => [skill.id, skill]))
  return draftSkillIDs(contentParts.value).map(id => byID.get(id) ?? {
    id,
    name: skillLabels.value[id] || (id.includes(':') ? id.slice(id.indexOf(':') + 1) : id),
    description: '',
    scope: 'workspace',
    enabled: true,
  })
})

watch([() => props.name, skillCatalogAgent, skillCatalog, skillsAvailable, contentParts], () => {
  if (draftLoading || sending.value) return
  const ids = draftSkillIDs(contentParts.value)
  if (!ids.length) return
  if (skillInputCapabilities.value?.skills === false) {
    contentParts.value = contentParts.value.filter(part => part.type !== 'skill')
    toast('info', skillsUnavailableReason.value || 'Selected skills were removed because this agent does not support inline skill selection.')
    return
  }
  if (skillCatalogAgent.value !== props.name || !skillCatalog.value) return
  const enabled = new Set(enabledComposerSkills.value.map(skill => skill.id))
  const removed = ids.filter(id => !enabled.has(id))
  if (!removed.length) return
  const removedLabels = removed.map(id => skillLabels.value[id] || (id.includes(':') ? id.slice(id.indexOf(':') + 1) : id))
  contentParts.value = contentParts.value.filter(part => part.type !== 'skill' || enabled.has(part.skillID.trim()))
  toast('info', `Removed skill${removedLabels.length === 1 ? '' : 's'} not enabled for ${props.name}: ${removedLabels.join(', ')}`)
}, { deep: true })

const sessionInputReady = computed(() => !sessionID.value || (messagesHasSnapshot.value && !selectingSessionID.value && chat.value?.sessionID === sessionID.value))
const composerHasActiveRun = computed(() => !!turn.value)
const waitingOnQuestion = computed(() => isWaitingOnQuestion(turn.value?.status, activeRequestKind.value))
const waitingOnInteractiveQuestion = computed(() => waitingOnQuestion.value && !turn.value?.trigger)
const waitingOnRunQuestion = computed(() => waitingOnQuestion.value && Boolean(turn.value?.trigger))
const waitingOnApproval = computed(() => turn.value?.status === 'waiting' && activeRequestKind.value === 'approval')
// Interactive waiting questions start a new superseding turn rather than steering.
const composerSteerMode = computed(() => composerHasActiveRun.value && !waitingOnInteractiveQuestion.value)
const composerStopping = computed(() => stopping.value || !!turn.value?.cancelRequested)
const primaryActionState = computed<AIPrimaryActionState>(() => {
  if (!composerHasActiveRun.value) return 'send'
  return composerStopping.value ? 'stopping' : 'stop'
})
const composerHelp = computed(() => {
  if (waitingOnInteractiveQuestion.value) return 'Enter to send · replaces the open question above'
  if (waitingOnRunQuestion.value) return 'Enter to send · answers the question and resumes this run'
  if (waitingOnApproval.value) return 'Approve or deny above first — messages sent here apply once resumed.'
  if (composerHasActiveRun.value) {
    return effectiveSteerUnsupported.value ? 'Stop the current turn or wait for it to finish.' : 'Send to steer the agent while it works.'
  }
  return 'Enter to send · Shift+Enter for a new line'
})
const draftAttachments = computed(() => draftReceipts(contentParts.value))
const draftSkills = computed(() => draftSkillIDs(contentParts.value))
const draftCommands = computed(() => draftCommandIDs(contentParts.value))
const draftQuotes = computed(() => contentParts.value.filter(part => part.type === 'quote' && Boolean(part.text.trim())))
const annotationScope = computed(() => annotationKey(props.api.cluster, props.name, draftScope.value))
const pendingAnnotations = computed(() => threadAnnotations(annotationScope.value))
function removeDraftAnnotation(id: string): void {
  const scope = annotationScope.value
  const session = draftScope.value
  if (!scope) return
  removeDraftAnnotationAndCleanup(scope, id, (attachmentID) => {
    if (!session) return
    void props.api.deleteAttachment(props.name, session, attachmentID).catch(() => {})
  })
}
const composerHasContent = computed(() =>
  Boolean(draft.value.trim())
  || draftAttachments.value.length > 0
  || draftSkills.value.length > 0
  || draftCommands.value.length > 0
  || draftQuotes.value.length > 0
  || (!composerSteerMode.value && pendingAnnotations.value.drafts.length > 0),
)
const harnessProviderType = computed(() => {
  if (!harnessBacked.value) return ''
  return providerTypeForHarness(agent.value?.spec.runtime.harness?.harness) ?? ''
})
const steerSupported = computed(() => {
  if (!harnessBacked.value) return true
  if (typeof inputCapabilities.value?.steer === 'boolean') return inputCapabilities.value.steer
  if (typeof skillInputCapabilities.value?.steer === 'boolean') return skillInputCapabilities.value.steer
  if (harnessProviderType.value) return isHarnessProviderType(harnessProviderType.value)
  return false
})
// Unsupported harness turns (unknown provider or missing steer capability) cannot be steered mid-turn.
const steerUnsupported = computed(() => composerHasActiveRun.value && !steerSupported.value)
const effectiveSteerUnsupported = computed(() => steerUnsupported.value && composerSteerMode.value && !waitingOnRunQuestion.value)
const placeholder = computed(() => !agentReady.value
  ? readiness.value.state === 'blocked'
    ? (showBlockedCard.value ? 'Composer unlocks once resolved…' : `${agent.value?.spec.displayName?.trim() || props.name} cannot answer yet`)
    : `${agent.value?.spec.displayName?.trim() || props.name} is getting ready…`
  : waitingOnInteractiveQuestion.value
  ? `Reply to ${props.name} or answer above…`
  : waitingOnRunQuestion.value
  ? 'Answer above or reply here to resume this run…'
  : waitingOnApproval.value
  ? `Message ${props.name} after approval…`
  : composerHasActiveRun.value
  ? (effectiveSteerUnsupported.value ? `${props.name} is working…` : `Steer ${props.name}…`)
  : props.sideQuestion
  ? 'Ask a side question…'
  : props.compact ? `Ask ${props.name}…` : `Message ${props.name}…`)

function focusComposer(atEnd = false): void {
  void nextTick(() => composer.value?.focus(atEnd))
}

function handleQuoteSelection(quoteText: string): void {
  const clean = Array.from(quoteText.trim()).slice(0, MAX_AGENTKIT_QUOTE_CHARS).join('').trim()
  if (!clean || !sessionInputReady.value || !agentReady.value || sending.value || effectiveSteerUnsupported.value) return
  if (composer.value) {
    composer.value.insertQuote(clean)
    return
  }
  const quoteCount = contentParts.value.filter((part) => part.type === 'quote').length
  if (quoteCount >= MAX_AGENTKIT_QUOTE_CHIPS || contentParts.value.length >= MAX_AGENTKIT_COMPOSER_PARTS) return
  contentParts.value = [...contentParts.value, { type: 'quote', text: clean }, { type: 'text', text: ' ' }]
  draft.value = assistantComposerPlainContent(contentParts.value)
  focusComposer(true)
}

function handleSideQuestionSelection(quoteText: string): void {
  const clean = quoteText.trim()
  if (!clean || !props.allowBtw || props.sideQuestion || !sessionID.value) return
  emit('side-question-quote', clean)
}

// ---- local edge folder workspaces ----------------------------------------------
const edgeFolderCatalog = computed(() => {
  revision.value
  return harnessBacked.value ? edgeFolderCatalogForAgent(props.store, agent.value) : null
})
const pendingEdgeWorkspace = ref<EdgeWorkspaceSetting | null>(null)
const edgeWorkspaceInitializedKey = ref('')
const workspaceLocalProjects = computed(() => {
  revision.value
  return localProjectCatalogForEdges(props.store.edges?.data ?? [])
})
const hasConnectedEdge = computed(() => {
  revision.value
  return (props.store.edges?.data?.length ?? 0) > 0
})
const connectEdgeHref = computed(() => edgesPageHref(props.api.ctx, 'connect'))
function openConnectEdge(event: MouseEvent): void {
  followAddonLink(props.api.ctx, 'edges', 'connect', event)
}
const connectCodeHref = computed(() => codePageHref(props.api.ctx, 'connections'))
function openConnectCode(event: MouseEvent): void {
  followAddonLink(props.api.ctx, 'code', 'connections', event)
}
const edgeWorkspaceClient = computed<EdgeWorkspaceClient>(() =>
  createAgentsEdgeWorkspaceClient(props.api, props.store, { allowCreateHosted: true }),
)
const projectsAvailable = computed(() => {
  revision.value
  return props.store.projectsAvailable
})
const showEdgeWorkspaceTray = computed(() => Boolean(
  !sessionID.value && !props.sideQuestion && (
    (harnessBacked.value && edgeFolderCatalog.value)
    || (projectsAvailable.value && props.allowHostedProjectSwitch)
    || (props.projects?.length ?? 0) > 0
    || (props.canSwitchAgent && workspaceLocalProjects.value.length > 0)
  ),
))
watch(showEdgeWorkspaceTray, (show) => {
  if (show && props.store.edges && !props.store.edges.loaded && !props.store.edges.loading) {
    void props.store.ensure?.(['edges'])
  }
}, { immediate: true })
let lastAppliedEdgePreset: EdgeWorkspaceSetting | null = null
watch([() => props.pendingEdgeWorkspacePreset, () => sessionID.value], ([preset, sessID]) => {
  if (sessID || !preset || preset === lastAppliedEdgePreset) return
  lastAppliedEdgePreset = preset
  pendingEdgeWorkspace.value = preset
  const cat = edgeFolderCatalog.value
  if (cat) {
    edgeWorkspaceInitializedKey.value = `${props.api.ctx.cluster}:${cat.edgeKind}:${cat.edgeName}:${props.name}`
  }
  emit('edge-workspace-preset-consumed')
}, { immediate: true })
watch([() => props.name, () => sessionID.value, harnessBacked, edgeFolderCatalog], ([agentName, sessID, isHarness, cat]) => {
  if (isHarness && props.store.edges && !props.store.edges.loaded && !props.store.edges.loading) {
    void props.store.ensure?.(['edges'])
  }
  if (sessID || props.sideQuestion) return
  if (!cat || props.pendingEdgeWorkspacePreset || lastAppliedEdgePreset) return
  const key = `${props.api.ctx.cluster}:${cat.edgeKind}:${cat.edgeName}:${agentName}`
  if (edgeWorkspaceInitializedKey.value === key) return
  edgeWorkspaceInitializedKey.value = key
  pendingEdgeWorkspace.value = loadEdgeWorkspaceDefault(props.api.ctx.cluster, cat)
}, { immediate: true })
watch(() => props.name, () => {
  lastAppliedEdgePreset = null
  resetRailSearch()
})
watch(() => props.api.cluster, () => {
  resetRailSearch()
})
function updatePendingEdgeWorkspace(next: EdgeWorkspaceSetting | null): void {
  pendingEdgeWorkspace.value = next
  emit('edge-workspace-preset-consumed')
  const cat = edgeFolderCatalog.value
  if (cat) {
    saveEdgeWorkspaceDefault(props.api.ctx.cluster, cat.edgeName, next, cat.edgeKind)
  }
}

async function submitMessage(handoff?: PendingHandoff, options?: { directText?: string }): Promise<boolean> {
  const isHandoff = Boolean(handoff)
  const isDirect = options?.directText !== undefined
  const text = isDirect ? options.directText! : (handoff ? handoff.text : draft.value)
  const files = (isDirect || isHandoff) ? (handoff?.attachments ?? []) : draftAttachments.value
  const skills = isDirect ? [] : (handoff ? handoff.skills : draftSkills.value)
  const rawParts = isDirect
    ? (text ? [{ type: 'text' as const, text }] : [])
    : (handoff ? (handoff.contentParts ?? []) : contentParts.value)
  const hasPlanCommandChip = !isHandoff && !isDirect && !props.sideQuestion
    && rawParts.some(part => part.type === 'command' && isPlanCommandID(part.commandID))
  const promptParts = hasPlanCommandChip
    ? rawParts.filter(part => part.type !== 'command' || !isPlanCommandID(part.commandID))
    : rawParts
  const inlineParts = inlineMessageParts(promptParts)
  const labelForSkill = (skillID: string) =>
    skillLabels.value[skillID] || (skillID.includes(':') ? skillID.slice(skillID.indexOf(':') + 1) : skillID)
  let activeAnnScope = annotationScope.value
  const pendingAnns = (isHandoff || isDirect) ? emptyAnnotations() : pendingAnnotations.value
  const hasAnnotations = pendingAnns.drafts.length > 0
  const rawContent = inlineParts
    ? sendableInlineContent(promptParts, text, files, labelForSkill)
    : sendableContent(text, files, [])
  const content = rawContent || (hasAnnotations ? ANNOTATION_FALLBACK_PROMPT : '')
  if (hasPlanCommandChip) {
    if (sending.value || (!isDirect && attachmentsPending.value) || !sessionInputReady.value || !agentReady.value) return false
    if (composerSteerMode.value || (harnessBacked.value && composerHasActiveRun.value)) {
      toast('info', 'Wait for the current turn to finish before changing plan mode.')
      return false
    }
    if (harnessBacked.value && !acpPlanBinding.value) {
      toast('info', 'Plan mode is not available for this agent.')
      return false
    }
    if (!content) {
      const commandDraftKey = currentDraftKey.value
      const nextEnabled = !sessionPlanMode.value
      const ok = await setPlanMode(nextEnabled)
      if (ok) {
        writeChatDraft(commandDraftKey, { content: '', contentParts: [] })
        if (currentDraftKey.value === commandDraftKey) {
          draft.value = ''
          contentParts.value = []
          typingController.clearNow()
        }
        toast('info', nextEnabled ? 'Plan mode enabled.' : 'Plan mode disabled.')
      }
      return ok
    }
    if (!sessionPlanMode.value) {
      const ok = await setPlanMode(true)
      if (!ok) return false
    }
  }
  if (!content || sending.value || (!isDirect && attachmentsPending.value) || !sessionInputReady.value || !agentReady.value) return false
  if (hasAnnotations && capturesPending(pendingAnns)) {
    toast('info', 'Wait for the comment pictures to be taken, or remove those comments.')
    return false
  }
  if (
    !isHandoff
    && !isDirect
    && !props.sideQuestion
    && !files.length
    && !skills.length
    && !hasAnnotations
    && (!inlineParts || inlineParts.every(part => part.type === 'text'))
  ) {
    const cmd = parseAgentKitActionCommand(text, composerCommands.value, { includeInline: true })
    if (cmd?.id === 'plan') {
      const commandDraftKey = currentDraftKey.value
      const commandText = draft.value
      const commandSessionBefore = sessionID.value
      const commandAgentBefore = props.name
      const ok = await handleComposerInvokeCommand({ id: 'plan', argument: cmd.argument })
      if (ok) {
        const transitionedFromNewChat = !commandSessionBefore && Boolean(sessionID.value) && props.name === commandAgentBefore
        if (currentDraftKey.value !== commandDraftKey) {
          writeChatDraft(commandDraftKey, { content: '', contentParts: [] })
        }
        if (draft.value === commandText && (currentDraftKey.value === commandDraftKey || transitionedFromNewChat)) {
          draft.value = ''
          contentParts.value = []
          typingController.clearNow()
        }
      }
      return ok
    }
    if (cmd?.id === 'btw' && props.allowBtw) {
      draft.value = ''
      contentParts.value = []
      typingController.clearNow()
      emit('invoke-btw', cmd.argument)
      return true
    }
  }
  if (composerSteerMode.value) {
    if (isDirect) return false
    if (hasAnnotations) {
      toast('info', waitingOnRunQuestion.value
        ? 'Comments cannot be included when answering a run question. Send text only, or answer above.'
        : 'Comments are sent with a new message. Wait for the agent to finish, or stop it, then send.')
      return false
    }
    // A steer or run-question reply is text only: files and pinned skills wait for the next message.
    if (files.length) {
      toast('info', waitingOnRunQuestion.value
        ? 'Files cannot be attached when answering a run question. Send text only, or answer above.'
        : 'Files are sent with a new message. Wait for the agent to finish, or stop it, then send.')
      return false
    }
    if (skills.length) {
      toast('info', waitingOnRunQuestion.value
        ? 'Skills cannot be added when answering a run question. Send text only, or answer above.'
        : 'Skills cannot be added while steering an active turn. Wait for the agent to finish, or stop it, then send.')
      return false
    }
    const hasHarnessCommandChip = promptParts.some(
      part => part.type === 'command' && Boolean(normalizeAgentKitCommandID(part.commandID)) && !isPlanCommandID(part.commandID),
    )
    const typedCmd = !props.sideQuestion
      ? parseAgentKitActionCommand(text, composerCommands.value, { includeInline: true })
      : null
    const hasTypedHarnessCommand = Boolean(
      typedCmd && composerCommands.value.some(
        cmd => isHarnessSlashCommand(cmd) && cmd.id.toLowerCase() === typedCmd.id.toLowerCase(),
      ),
    )
    if (hasHarnessCommandChip || hasTypedHarnessCommand) {
      toast('info', waitingOnRunQuestion.value
        ? 'Commands cannot be run when answering a run question. Send text only, or answer above.'
        : 'Commands cannot be run while steering an active turn. Wait for the agent to finish, or stop it, then send.')
      return false
    }
    if (waitingOnRunQuestion.value && dockedQuestion.value) {
      const authority = captureAuthority()
      const name = props.name
      const session = sessionID.value
      const draftAtSend = currentDraftKey.value
      const prevDraft = draft.value
      const prevParts = contentParts.value
      draft.value = ''
      contentParts.value = []
      const ok = await resolveApproval(dockedQuestion.value.inboxID, 'answer', content)
      if (ok) {
        if (currentDraftKey.value !== draftAtSend || (!draft.value && !contentParts.value.length)) {
          writeChatDraft(draftAtSend, { content: '', contentParts: [] })
        }
        return true
      }
      if (
        authorityIsCurrent(authority)
        && props.name === name
        && sessionID.value === session
        && currentDraftKey.value === draftAtSend
        && !draft.value
        && !contentParts.value.length
      ) {
        draft.value = prevDraft
        contentParts.value = prevParts
        writeChatDraft(draftAtSend, { content: prevDraft, contentParts: prevParts })
      }
      return false
    }
    if (effectiveSteerUnsupported.value) return false
    await steer(content)
    return true
  }
  typingController.clearNow()
  const authority = captureAuthority()
  const name = props.name
  const requestID = newRequestID()
  const annPayload = hasAnnotations ? annotationTurnInput(pendingAnns) : { annotations: [], attachmentIDs: [], receipts: [] }
  const ids = [...new Set([...files.map(receipt => receipt.id), ...annPayload.attachmentIDs])]
  const allReceipts = [...files, ...annPayload.receipts]
  // The page context goes with the message, read now; the chat shows it as
  // a chip, not as text.
  const outgoing = content + (props.pageContext?.() ?? '')
  const skillTags = props.pageSkillTags?.() ?? []
  const pending: OptimisticMessage = {
    id: `u-${requestID}`,
    content: outgoing,
    createdAt: new Date().toISOString(),
    actorID: user.value?.email || user.value?.id,
    attachments: ids,
    ...(annPayload.annotations.length ? { annotations: annPayload.annotations } : {}),
    ...(skills.length ? { skills } : {}),
    ...(inlineParts?.length ? { contentParts: inlineParts } : {}),
  }
  const scope = draftScope.value
  const owner = composerOwnerKey.value
  const draftAtSend = currentDraftKey.value
  const requestComposer = composer.value
  sendingDraftKey = isDirect ? '' : draftAtSend
  sending.value = true
  handoffSending.value = isHandoff
  if (!isHandoff && !isDirect) {
    draft.value = ''
    if (hasAnnotations && activeAnnScope) setThreadAnnotations(activeAnnScope, emptyAnnotations())
  }
  atBottom.value = true
  let session = sessionID.value
  let newlyCreatedSession = false
  let turnContent = outgoing
  try {
    if (!session) {
      const initialSettings: Record<string, unknown> = {}
      const effectivePendingProject = handoff?.project || props.pendingProject || ''
      if (effectivePendingProject) initialSettings.project = effectivePendingProject
      if (props.pendingFolder) initialSettings.folder = props.pendingFolder
      let submittedEdgeWorkspace: EdgeWorkspaceSetting | undefined
      if (!props.sideQuestion && !effectivePendingProject) {
        const chosenEdgeWorkspace = handoff?.edgeWorkspace
          ?? (harnessBacked.value && edgeFolderCatalog.value ? pendingEdgeWorkspace.value : null)
        if (chosenEdgeWorkspace) {
          submittedEdgeWorkspace = chosenEdgeWorkspace
          initialSettings.edgeWorkspace = submittedEdgeWorkspace
        }
      }
      if (props.sideQuestion) {
        initialSettings.kind = 'side-question'
        initialSettings.parentSessionId = props.sideQuestion.parentSessionId
        initialSettings.parentItemSeq = props.sideQuestion.parentItemSeq
      } else if (harnessBacked.value && Object.keys(pendingConfigOptions.value).length) {
        initialSettings.configOptions = { ...pendingConfigOptions.value }
      } else if (!harnessBacked.value && pendingPlanMode.value) {
        initialSettings.mode = 'plan'
      }
      const draftEfforts = normalizeReasoningEffortMap(draftReasoningEffortByModel.value)
      if (Object.keys(draftEfforts).length) initialSettings.reasoningEffortByModel = draftEfforts
      const chosenModel = draftModel.value.trim()
      let initialModel = chosenModel && isAllowedSessionModel(chosenModel) ? chosenModel : ''
      if (!initialModel && harnessBacked.value && !agentDefaultModelName.value && effectiveDefaultModelName.value && draftEfforts[effectiveDefaultModelName.value]) {
        initialModel = effectiveDefaultModelName.value
      }
      const chosenVisibility: 'private' | 'shared' = props.sideQuestion
        ? (props.sideQuestionVisibility ?? 'private')
        : draftVisibility.value
      const createInput = (id: string) => ({
        id,
        visibility: chosenVisibility,
        ...(initialModel ? { model: initialModel } : {}),
        ...(Object.keys(initialSettings).length ? { settings: initialSettings } : {}),
      })
      const { created } = await createSessionForDraft(id => authority.api.createSession(name, createInput(id)), scope, {
        mint: () => {
          const fresh = newSessionID()
          if (pendingSessionID.value === scope) pendingSessionID.value = fresh
          return fresh
        },
        canRetry: () => !ids.length && authorityIsCurrent(authority),
      })
      // The draft's id is spent: the next new chat mints its own.
      if (pendingSessionID.value === scope || pendingSessionID.value === created.id) pendingSessionID.value = newSessionID()
      if (initialSettings.mode === 'plan') pendingPlanMode.value = false
      if (initialSettings.configOptions) pendingConfigOptions.value = {}
      if (!authorityIsCurrent(authority)) return false
      if (submittedEdgeWorkspace && pendingEdgeWorkspace.value === submittedEdgeWorkspace) {
        pendingEdgeWorkspace.value = stripTransientWorkspaceFields(submittedEdgeWorkspace)
      }
      draftVisibilityCustomized.value = false
      session = created.id
      newlyCreatedSession = true
      const previewTitle = firstLineTitlePreview(content)
      if (created.title?.trim()) {
        clearPendingTitle(session)
      } else if (previewTitle) {
        pendingTitles.value = { ...pendingTitles.value, [session]: previewTitle }
      }
      const createdAffinityKey = sessionAffinityKey(authority.api.cluster, name, session)
      if (effectivePendingProject) {
        syncSessionProjectFromServer(
          authority.api.cluster,
          name,
          projectFromSession(created) ? created : { id: session, settings: { project: effectivePendingProject } },
        )
        lastKnownHomeBySession.set(createdAffinityKey, effectivePendingProject)
        lastKnownTouchedCountBySession.set(createdAffinityKey, 0)
        emitSessionProjects(session, effectivePendingProject, [])
      } else {
        lastKnownHomeBySession.set(createdAffinityKey, null)
        lastKnownTouchedCountBySession.set(createdAffinityKey, 0)
      }
      if (props.pendingFolder) {
        setSessionFolderCache(authority.api.cluster, name, session, props.pendingFolder)
      }
      sessions.value = [created, ...sessions.value.filter(s => s.id !== created.id)]
      emit('session-created', {
        id: session,
        title: created.title?.trim() || previewTitle,
        agent: name,
        project: effectivePendingProject,
        folder: props.pendingFolder || '',
        visibility: created.visibility ?? chosenVisibility,
        createdBy: created.createdBy,
        ...(submittedEdgeWorkspace ? { edgeWorkspace: submittedEdgeWorkspace } : {}),
      })
      // Follow the new session before the turn starts, so nothing is missed.
      // Preserve any follow-up text typed while createSessionForDraft was in flight.
      skipNextDraftKeyLoad = true
      sessionID.value = session
      activeAnnScope = annotationScope.value
      sendingDraftKey = isDirect ? '' : currentDraftKey.value
      openSession(session, { fresh: true })
      firstSelection = false
      if (!props.sideQuestion) {
        emit('navigate', { kind: 'agent', name, tab: 'chat', threadID: session }, 'replace')
      }
    }
    const existingSession = sessions.value.find(s => s.id === session)
      ?? (chat.value?.session?.id === session ? chat.value.session : { id: session })
    const boundProjectForContext = resolveSessionProject(authority.api.cluster, name, existingSession)
      || (newlyCreatedSession ? (handoff?.project || props.pendingProject || '') : '')
    if (boundProjectForContext && !props.pageContext) {
      turnContent += pageContextEnvelope({
        workspace: authority.api.cluster,
        addon: 'agents',
        path: `/addons/agents/projects/${encodeURIComponent(boundProjectForContext)}`,
        view: `projects/${encodeURIComponent(boundProjectForContext)}`,
        resource: { group: 'apps.ai.railgrid.ai', version: 'v1alpha1', resource: 'projects', name: boundProjectForContext },
      })
    }
    // The sent message shows its files from their receipts.
    if (allReceipts.length) {
      const map = new Map(receipts.value)
      for (const receipt of allReceipts) map.set(receipt.id, receipt)
      receipts.value = map
    }
    handoffOptimistic.value = null
    pendingHandoff.value = null
    const optimisticOutgoing = turnContent === outgoing ? pending : { ...pending, content: turnContent }
    optimistic.value = [...optimistic.value, optimisticOutgoing]
    scrollToBottom()
    const turnData: Record<string, unknown> = {
      ...(inlineParts?.length ? { contentParts: inlineParts } : {}),
      ...(skillTags.length ? { skillTags } : {}),
      ...(annPayload.annotations.length ? { annotations: annPayload.annotations } : {}),
    }
    const { turn: started, item: startedItem } = await authority.api.turn(name, {
      sessionID: session,
      content: turnContent,
      clientRequestID: requestID,
      ...(ids.length ? { attachments: ids } : {}),
      ...(skills.length ? { skills } : {}),
      ...(Object.keys(turnData).length ? { data: turnData } : {}),
    })
    // Count only: no message content, agent name, attachment, or skill detail.
    trackAddon(authority.api.ctx, 'chat_message_sent', { surface: props.compact ? 'overlay' : 'chat' })
    if (props.name === name && sessionID.value === session) {
      locallyStartedTurnIDs.add(started.id)
    }
    if (props.api.cluster === authority.api.cluster) {
      emit('turn-status', { agent: name, sessionId: session, turnId: started.id, status: started.status })
    }
    if (authorityIsCurrent(authority, { ignoreRoute: true }) && props.name === name) {
      const idx = sessions.value.findIndex(item => item.id === session)
      if (idx >= 0) {
        sessions.value.splice(idx, 1, {
          ...sessions.value[idx],
          activeTurnID: started.id,
          activeTurnStatus: started.status,
          activeRequestKind: undefined,
        })
      }
    }
    // The turn took the files: they are the session's now, not the
    // composer's to delete.
    if (!isDirect) {
      requestComposer?.commitAttachments(ids, scope, owner)
      writeChatDraft(draftAtSend, { content: '', contentParts: [] })
    }
    if (!authorityIsCurrent(authority, { ignoreRoute: newlyCreatedSession }) || props.name !== name || sessionID.value !== session) return true
    if (!isHandoff && !isDirect) {
      contentParts.value = []
      attachmentsPending.value = false
    }
    optimistic.value = optimistic.value.map(m => m.id === pending.id ? { ...m, turnID: started.id } : m)
    if (chat.value) {
      if (startedItem) applyItems(chat.value, [startedItem])
      applyTurn(chat.value, started)
      chatVersion.value++
    }
    return true
  } catch (error) {
    if (newlyCreatedSession && session) clearPendingTitle(session)
    handoffOptimistic.value = null
    pendingHandoff.value = null
    // Not ready after all: the refusal takes the composer's line and the
    // page follows the Agent again; nothing failed, the message waits. The
    // console hands a new context when a first message's session is
    // navigated to, so this holds for the same agent, not the same client.
    if (isNotReadyAnswer(error) && props.name === name) {
      trackAddon(authority.api.ctx, 'chat_send_failed', { surface: props.compact ? 'overlay' : 'chat', reason: 'not_ready' })
      optimistic.value = optimistic.value.filter(m => m.id !== pending.id)
      if (!isDirect && !draft.value) {
        draft.value = text
        if (isHandoff) contentParts.value = rawParts
      }
      if (hasAnnotations && activeAnnScope && !threadAnnotations(activeAnnScope).drafts.length) {
        setThreadAnnotations(activeAnnScope, pendingAnns)
      }
      emit('not-ready', notReadyText(error))
      return false
    }
    if (!authorityIsCurrent(authority, { ignoreRoute: newlyCreatedSession }) || props.name !== name || (session && sessionID.value !== session)) return false
    trackAddon(authority.api.ctx, 'chat_send_failed', { surface: props.compact ? 'overlay' : 'chat', reason: failureReason(error) })
    optimistic.value = optimistic.value.filter(m => m.id !== pending.id)
    let restored = false
    if (!draft.value && (!isDirect || !contentParts.value.length)) {
      draft.value = text
      restored = true
      if (isHandoff) contentParts.value = rawParts
    }
    if (hasAnnotations && activeAnnScope && !threadAnnotations(activeAnnScope).drafts.length) {
      setThreadAnnotations(activeAnnScope, pendingAnns)
    }
    toast('error', error instanceof ApiError && error.code === 'turn_active'
      ? (restored
        ? 'The agent is already working in this chat. Your message is back in the composer.'
        : 'The agent is already working in this chat. Your message was not sent.')
      : `Could not send: ${(error as Error).message}`)
    return false
  } finally {
    sendingDraftKey = ''
    sending.value = false
    handoffSending.value = false
    const stillHere = authorityIsCurrent(authority, { ignoreRoute: newlyCreatedSession })
      && props.name === name
      && (!session ? currentDraftKey.value === draftAtSend : sessionID.value === session)
    if (stillHere && sessionID.value) {
      if (!isDirect) {
        writeChatDraft(currentDraftKey.value, { content: draft.value, contentParts: contentParts.value })
      }
    }
    if (stillHere) focusComposer()
  }
}

async function send(): Promise<void> {
  await submitMessage()
}

async function steer(content: string): Promise<void> {
  if (effectiveSteerUnsupported.value) return
  typingController.clearNow()
  const authority = captureAuthority()
  const name = props.name
  const session = sessionID.value
  const sentTurnID = turn.value?.id
  const draftAtSend = currentDraftKey.value
  const prevDraft = draft.value
  const prevParts = contentParts.value
  let fallbackMode: 'none' | 'draft' | 'direct' = 'none'
  let respondFallback: { requestID: string; answer: string } | null = null
  sendingDraftKey = draftAtSend
  sending.value = true
  draft.value = ''
  contentParts.value = []
  try {
    const item = await authority.api.steer(name, { sessionID: session, content, turnID: sentTurnID, clientRequestID: newRequestID() })
    if (currentDraftKey.value !== draftAtSend || (!draft.value && !contentParts.value.length)) {
      writeChatDraft(draftAtSend, { content: '', contentParts: [] })
    }
    if (!authorityIsCurrent(authority) || props.name !== name || sessionID.value !== session) return
    if (chat.value && item) {
      applyItems(chat.value, [item])
      chatVersion.value++
    }
    atBottom.value = true
    scrollToBottom()
  } catch (error) {
    if (!authorityIsCurrent(authority) || props.name !== name || sessionID.value !== session) return
    if (error instanceof ApiError && (error.code === 'no_active_turn' || error.code === 'turn_waiting_input')) {
      const waitingInputRace = error.code === 'turn_waiting_input'
      if (sentTurnID && chat.value && typeof authority.api.turnStatus === 'function') {
        try {
          const status = await authority.api.turnStatus(name, { sessionID: session, turnID: sentTurnID })
          if (authorityIsCurrent(authority) && props.name === name && sessionID.value === session && chat.value) {
            if (status?.turn) applyTurn(chat.value, status.turn)
            if (status?.requests?.length) applyRequests(chat.value, status.requests)
            chatVersion.value++
          }
        } catch {
          // Leave local turn state for the event stream to reconcile.
        }
      }
      if (!authorityIsCurrent(authority) || props.name !== name || sessionID.value !== session) return
      if (waitingInputRace && waitingOnRunQuestion.value) {
        const pendingReq = chat.value
          ? pendingRequests(chat.value).find(req => req.kind === 'input' && req.turnID === turn.value?.id)
          : undefined
        if (pendingReq?.id) {
          respondFallback = { requestID: pendingReq.id, answer: content }
          return
        }
      }
      if (!turn.value || (waitingInputRace && waitingOnInteractiveQuestion.value)) {
        if (
          !draft.value
          && !contentParts.value.length
          && !draftAttachments.value.length
          && !attachmentsPending.value
          && !pendingAnnotations.value.drafts.length
        ) {
          draft.value = prevDraft
          contentParts.value = prevParts
          fallbackMode = 'draft'
        } else {
          fallbackMode = 'direct'
        }
        return
      }
      if (!draft.value && !contentParts.value.length) {
        draft.value = prevDraft
        contentParts.value = prevParts
      }
      toast('info', waitingInputRace
        ? 'The agent is waiting for your answer above.'
        : 'That turn already finished. Send again to continue.')
      return
    }
    if (!draft.value && !contentParts.value.length) {
      draft.value = prevDraft
      contentParts.value = prevParts
    }
    if (isNotReadyAnswer(error)) {
      emit('not-ready', notReadyText(error))
      return
    }
    toast('error', `Could not send: ${(error as Error).message}`)
  } finally {
    sendingDraftKey = ''
    sending.value = false
    if (respondFallback) {
      if (authorityIsCurrent(authority) && props.name === name && sessionID.value === session) {
        const target = respondFallback
        void resolveApproval(target.requestID, 'answer', target.answer).then((ok) => {
          if (ok) {
            if (currentDraftKey.value !== draftAtSend || (!draft.value && !contentParts.value.length)) {
              writeChatDraft(draftAtSend, { content: '', contentParts: [] })
            }
            return
          }
          if (
            authorityIsCurrent(authority)
            && props.name === name
            && sessionID.value === session
            && currentDraftKey.value === draftAtSend
            && !draft.value
            && !contentParts.value.length
          ) {
            draft.value = prevDraft
            contentParts.value = prevParts
            writeChatDraft(draftAtSend, { content: prevDraft, contentParts: prevParts })
          }
        })
      }
    } else if (fallbackMode !== 'none') {
      if (authorityIsCurrent(authority) && props.name === name && sessionID.value === session && (!turn.value || waitingOnInteractiveQuestion.value)) {
        if (fallbackMode === 'draft') {
          void submitMessage()
        } else {
          void submitMessage(undefined, { directText: content })
        }
      }
    } else if (authorityIsCurrent(authority) && props.name === name && sessionID.value === session && currentDraftKey.value === draftAtSend) {
      writeChatDraft(currentDraftKey.value, { content: draft.value, contentParts: contentParts.value })
    }
  }
}

async function stopActiveRun(): Promise<void> {
  const active = turn.value
  const sid = chat.value?.sessionID
  if (!active || composerStopping.value || !sid || sid !== sessionID.value || selectingSessionID.value) return
  const authority = captureAuthority()
  stopping.value = true
  try {
    const result = await authority.api.interrupt(props.name, { sessionID: sid, turnID: active.id })
    if (authorityIsCurrent(authority) && chat.value?.sessionID === sid && result) {
      applyTurn(chat.value, result)
      chatVersion.value++
    }
  } catch (error) {
    if (authorityIsCurrent(authority) && !(error instanceof ApiError && error.code === 'no_active_turn')) {
      toast('error', `Could not stop: ${(error as Error).message}`)
    }
  } finally {
    stopping.value = false
  }
}

// ---- approvals and questions -------------------------------------------------------

const dockedInterrupt = computed(() => {
  const activeTurnID = turn.value?.id
  for (let i = messages.value.length - 1; i >= 0; i--) {
    const pending = messages.value[i].approval
    if (pending && !pending.resolved && (!activeTurnID || pending.turnID === activeTurnID)) return pending
  }
  return undefined
})
const dockedQuestion = computed(() => dockedInterrupt.value && pendingIsQuestion(dockedInterrupt.value) ? dockedInterrupt.value : undefined)
const dockedApproval = computed(() => dockedInterrupt.value && !pendingIsQuestion(dockedInterrupt.value) ? dockedInterrupt.value : undefined)
const hideComposerForMobileInterrupt = computed(() =>
  mobileViewport.value && (Boolean(dockedApproval.value) || (Boolean(dockedQuestion.value) && !questionCollapsed.value)),
)
watch(() => dockedQuestion.value?.inboxID, () => {
  questionCollapsed.value = false
})

const chatShellRef = ref<HTMLElement | null>(null)
function handleMobileBlockedFix(): void {
  const root = chatShellRef.value
  if (showBlockedCard.value) {
    const card = root?.querySelector('.agents-blocked-card')
    if (card) {
      atBottom.value = false
      card.scrollIntoView({ block: 'center', behavior: 'smooth' })
      return
    }
  }
  const recovery = blockedRecovery.value
  if (recovery?.kind === 'missing-model-switch' && !hideComposerForMobileInterrupt.value) {
    const trigger = root?.querySelector<HTMLButtonElement>('.k-ai-model-menu__trigger')
    if (trigger && !trigger.disabled) {
      trigger.click()
      return
    }
  }
  if (recovery?.kind === 'no-workspace-models' || recovery?.kind === 'model-not-ready') {
    if (props.api.ctx.navigateTo) {
      openAI('models')
      return
    }
  }
  openConfig()
}

async function resolveApproval(inboxID: string, decision: 'approve' | 'deny' | 'answer', response?: QuestionReply, optionID?: string): Promise<boolean> {
  const sid = chat.value?.sessionID
  if (approvalBusy.value[inboxID] || !sid || sid !== sessionID.value || selectingSessionID.value) return false
  const authority = captureAuthority()
  approvalBusy.value = { ...approvalBusy.value, [inboxID]: optionID || decision }
  try {
    const input = decision === 'answer'
      ? { sessionID: sid, requestID: inboxID, answer: replyText(response) }
      : { sessionID: sid, requestID: inboxID, approved: decision === 'approve', ...(optionID ? { optionID } : {}) }
    const request = await authority.api.respond(props.name, input)
    trackAddon(authority.api.ctx, 'approval_resolved', { decision, surface: props.compact ? 'overlay' : 'chat' })
    if (!authorityIsCurrent(authority) || sessionID.value !== sid) return true
    if (chat.value?.sessionID === sid && request) {
      applyRequests(chat.value, [request])
      chatVersion.value++
    }
    return true
  } catch (error) {
    if (!authorityIsCurrent(authority)) return false
    toast('error', error instanceof ApiError && error.code === 'already_resolved'
      ? 'This request was already answered.'
      : inboxResolutionFailureMessage(decision, (error as { status?: number }).status))
    return false
  } finally {
    const next = { ...approvalBusy.value }
    delete next[inboxID]
    approvalBusy.value = next
  }
}

// ---- plan mode & ACP configOptions ------------------------------------------------

const pendingPlanMode = ref(false)
const planModeSaving = ref(false)
const planCycleFloorMessageID = ref('')
let planModeRequestSerial = 0

const previewSessionMeta = ref<EdgeSessionMeta | null>(null)
const previewSessionMetaAgent = ref('')
const previewSessionMetaSessionID = ref('')
const pendingConfigOptions = ref<Record<string, string>>({})
const priorPlanOptionValues = ref<Record<string, string>>({})
const configOptionSaving = ref(false)
let previewSessionMetaSerial = 0
let configOptionRequestSerial = 0

const activePreviewFolderID = computed(() => {
  if (!harnessBacked.value || props.sideQuestion) return ''
  if (sessionID.value) {
    const ew = edgeWorkspaceFromSession(effectiveActiveSession.value)
    return ew?.primaryFolderId?.trim() || ''
  }
  return pendingEdgeWorkspace.value?.primaryFolderId?.trim() || ''
})

const previewConfigOptions = computed<readonly ConfigOption[]>(() =>
  previewSessionMetaAgent.value === props.name && previewSessionMetaSessionID.value === sessionID.value.trim()
    ? (previewSessionMeta.value?.configOptions ?? [])
    : [],
)
const liveAcpConfigOptions = computed<readonly ConfigOption[]>(() => {
  chatVersion.value
  return configOptionsOf(chat.value)
})
const savedAcpConfigOptions = computed<Record<string, string>>(() => {
  if (!sessionID.value) return pendingConfigOptions.value
  return savedConfigOptionsFromSettings(
    effectiveActiveSession.value?.settings as Record<string, unknown> | undefined,
  )
})
const acpComposerOptions = computed<ConfigOption[]>(() => {
  if (!harnessBacked.value || props.sideQuestion) return []
  return effectiveConfigOptions(liveAcpConfigOptions.value, previewConfigOptions.value, savedAcpConfigOptions.value)
})
const acpPlanBinding = computed(() => findPlanConfigOption(acpComposerOptions.value))
const acpPlanActive = computed(() => {
  const binding = acpPlanBinding.value
  return Boolean(binding && binding.option.currentValue.trim().toLowerCase() === 'plan')
})
const acpToolbarOptions = computed(() => {
  const planID = acpPlanBinding.value?.option.id
  return toolbarConfigOptions(acpComposerOptions.value, planID)
})

async function loadPreviewSessionMeta(agentName: string, folderID: string, activeSessionID: string): Promise<void> {
  if (!agentName || !harnessBacked.value || props.sideQuestion) {
    previewSessionMeta.value = null
    previewSessionMetaAgent.value = ''
    previewSessionMetaSessionID.value = ''
    return
  }
  if (activeSessionID && (sending.value || composerHasActiveRun.value || effectiveActiveSession.value?.archived)) {
    return
  }
  const authority = captureAuthority()
  const ensureFn = authority.api.ensureHarnessSession
  const sessionMetaFn = authority.api.getAgentEdgeSessionMeta
  if (typeof ensureFn !== 'function' && typeof sessionMetaFn !== 'function') return
  const serial = ++previewSessionMetaSerial
  const configSerialAtStart = configOptionRequestSerial
  const isStale = () =>
    serial !== previewSessionMetaSerial
    || configSerialAtStart !== configOptionRequestSerial
    || sending.value
    || !authorityIsCurrent(authority)
    || props.name !== agentName
    || sessionID.value.trim() !== activeSessionID
    || (!activeSessionID && activePreviewFolderID.value !== folderID)
  try {
    let res: EdgeSessionMeta
    let ensured = false
    if (activeSessionID && typeof ensureFn === 'function') {
      try {
        res = await ensureFn(agentName, activeSessionID)
        ensured = true
      } catch (err) {
        if (isStale()) return
        if (typeof sessionMetaFn !== 'function') throw err
        res = await sessionMetaFn(agentName, folderID || undefined)
      }
    } else if (typeof sessionMetaFn === 'function') {
      res = await sessionMetaFn(agentName, folderID || undefined)
    } else {
      return
    }
    if (isStale()) return
    const nextOpts = Array.isArray(res?.configOptions) ? res.configOptions : []
    const nextCmds = Array.isArray(res?.availableCommands) ? res.availableCommands : []
    previewSessionMeta.value = {
      ...(typeof res?.harness === 'string' && res.harness ? { harness: res.harness } : {}),
      configOptions: nextOpts,
      availableCommands: nextCmds,
    }
    previewSessionMetaAgent.value = agentName
    previewSessionMetaSessionID.value = activeSessionID
    if (ensured && nextOpts.length && !composerHasActiveRun.value && chat.value && chat.value.sessionID === activeSessionID) {
      chat.value.configOptions = nextOpts
      chatVersion.value++
    }
  } catch {
    if (isStale()) return
    previewSessionMeta.value = { configOptions: [], availableCommands: [] }
    previewSessionMetaAgent.value = agentName
    previewSessionMetaSessionID.value = activeSessionID
  }
}

watch(
  [() => props.name, harnessBacked, activePreviewFolderID, () => sessionID.value.trim()],
  ([agentName, isHarness, folderID, activeSessionID], prev, onCleanup) => {
    if (!isHarness || props.sideQuestion) {
      previewSessionMetaSerial++
      previewSessionMeta.value = null
      previewSessionMetaAgent.value = ''
      previewSessionMetaSessionID.value = ''
      return
    }
    const folderOnlyChange = Boolean(
      prev && prev[0] === agentName && prev[1] === isHarness && prev[2] !== folderID && prev[3] === activeSessionID,
    )
    if (activeSessionID && folderOnlyChange) {
      return
    }
    const sessionSwitch = Boolean(prev && prev[3] !== activeSessionID)
    if (sessionSwitch) {
      previewSessionMeta.value = null
      previewSessionMetaAgent.value = ''
      previewSessionMetaSessionID.value = ''
    }
    if (folderOnlyChange || (activeSessionID && sessionSwitch)) {
      const timer = setTimeout(() => {
        void loadPreviewSessionMeta(agentName, folderID, activeSessionID)
      }, 150)
      onCleanup(() => clearTimeout(timer))
      return
    }
    void loadPreviewSessionMeta(agentName, folderID, activeSessionID)
  },
  { immediate: true },
)

watch(composerHasActiveRun, (active, wasActive) => {
  if (wasActive && !active && harnessBacked.value && !props.sideQuestion && !chat.value?.configOptions?.length) {
    void loadPreviewSessionMeta(props.name, activePreviewFolderID.value, sessionID.value.trim())
  }
})

function configOptionDisplayValue(opt: ConfigOption, value: string): string {
  return opt.options?.find(entry => entry.value === value)?.name?.trim() || value
}

function configOptionMenuItems(opt: ConfigOption): ActionMenuItem[] {
  const current = opt.currentValue || opt.options?.[0]?.value || ''
  return (opt.options ?? []).map(choice => ({
    id: choice.value,
    label: choice.name || choice.value,
    description: choice.description,
    checked: choice.value === current,
  }))
}

async function setAcpConfigOption(configId: string, value: string, nextPrior?: Record<string, string>): Promise<boolean> {
  if (!harnessBacked.value || props.sideQuestion) return false
  const id = configId.trim()
  const val = value.trim()
  if (!id || !val) return false
  if (!sessionID.value) {
    pendingConfigOptions.value = { ...pendingConfigOptions.value, [id]: val }
    if (nextPrior) priorPlanOptionValues.value = nextPrior
    return true
  }
  const targetSessionID = sessionID.value
  const targetAgent = props.name
  const authority = captureAuthority()
  const serial = ++configOptionRequestSerial
  let prevLiveConfigOptions: ConfigOption[] | undefined
  configOptionSaving.value = true
  try {
    let appliedLive = false
    if (typeof authority.api.setSessionConfigOption === 'function') {
      const liveRes = await authority.api.setSessionConfigOption(targetAgent, targetSessionID, id, val)
      if (serial !== configOptionRequestSerial || !authorityIsCurrent(authority)) return false
      appliedLive = Boolean(liveRes?.appliedLive)
      if (appliedLive) {
        if (Array.isArray(liveRes?.configOptions) && liveRes.configOptions.length) {
          if (chat.value && chat.value.sessionID === targetSessionID) {
            chat.value.configOptions = liveRes.configOptions
            chatVersion.value++
          }
          if (previewSessionMetaAgent.value === targetAgent && previewSessionMetaSessionID.value === targetSessionID && previewSessionMeta.value) {
            previewSessionMeta.value = { ...previewSessionMeta.value, configOptions: liveRes.configOptions }
          }
        } else {
          if (chat.value && chat.value.sessionID === targetSessionID && Array.isArray(chat.value.configOptions)) {
            chat.value.configOptions = chat.value.configOptions.map(opt => (
              opt.id === id ? { ...opt, currentValue: val } : opt
            ))
            chatVersion.value++
          }
          if (previewSessionMetaAgent.value === targetAgent && previewSessionMetaSessionID.value === targetSessionID && previewSessionMeta.value) {
            previewSessionMeta.value = {
              ...previewSessionMeta.value,
              configOptions: previewSessionMeta.value.configOptions.map(opt => (
                opt.id === id ? { ...opt, currentValue: val } : opt
              )),
            }
          }
        }
      } else if (chat.value && chat.value.sessionID === targetSessionID && Array.isArray(chat.value.configOptions) && chat.value.configOptions.length) {
        // Fallback saved settings only take effect in effectiveConfigOptions
        // when stale live options don't mask them. Save for rollback if editSession fails.
        prevLiveConfigOptions = chat.value.configOptions
        chat.value.configOptions = []
        chatVersion.value++
      }
    }
    const curSettings = (effectiveActiveSession.value?.settings ?? {}) as Record<string, unknown>
    const hasSavedConfig = Boolean(curSettings.configOptions && typeof curSettings.configOptions === 'object') || curSettings.mode !== undefined
    if (appliedLive && !hasSavedConfig) {
      if (sessionID.value === targetSessionID && props.name === targetAgent) {
        if (nextPrior) priorPlanOptionValues.value = nextPrior
        persistCurrentThreadToCache()
        return true
      }
      return false
    }
    const nextSettings: Record<string, unknown> = { ...curSettings }
    if (appliedLive) {
      delete nextSettings.configOptions
    } else {
      const nextConfig = { ...savedConfigOptionsFromSettings(nextSettings), [id]: val }
      nextSettings.configOptions = nextConfig
    }
    delete nextSettings.mode
    const updated = await authority.api.editSession(targetAgent, {
      sessionID: targetSessionID,
      settings: nextSettings,
    })
    if (serial !== configOptionRequestSerial || !authorityIsCurrent(authority)) return false
    if (sessionID.value === targetSessionID && props.name === targetAgent) {
      if (nextPrior) priorPlanOptionValues.value = nextPrior
      applyUpdatedSessionRecord(updated)
      persistCurrentThreadToCache()
      return true
    }
    return false
  } catch (error) {
    if (prevLiveConfigOptions && chat.value && chat.value.sessionID === targetSessionID && (!Array.isArray(chat.value.configOptions) || !chat.value.configOptions.length)) {
      chat.value.configOptions = prevLiveConfigOptions
      chatVersion.value++
    }
    if (authorityIsCurrent(authority) && serial === configOptionRequestSerial) {
      toast('error', `Could not update ${id}: ${(error as Error).message}`)
    }
    return false
  } finally {
    if (serial === configOptionRequestSerial) configOptionSaving.value = false
  }
}

const sessionPlanMode = computed(() => {
  if (props.sideQuestion) return false
  if (harnessBacked.value) return acpPlanActive.value
  if (!sessionID.value) return pendingPlanMode.value
  return effectiveActiveSession.value?.settings?.mode === 'plan'
})
async function setPlanMode(enabled: boolean, options?: { restoreCycleFloor?: string }): Promise<boolean> {
  if (props.sideQuestion) return false
  if (harnessBacked.value) {
    const toggled = togglePlanConfigOption(acpComposerOptions.value, enabled, priorPlanOptionValues.value)
    if (!toggled) return false
    return setAcpConfigOption(toggled.configId, toggled.value, toggled.nextPriorValues)
  }
  if (!sessionID.value) {
    pendingPlanMode.value = enabled
    return true
  }
  const targetSessionID = sessionID.value
  const targetAgent = props.name
  const authority = captureAuthority()
  const serial = ++planModeRequestSerial
  const nextSettings: Record<string, unknown> = { ...(effectiveActiveSession.value?.settings ?? {}) }
  if (enabled) nextSettings.mode = 'plan'
  else delete nextSettings.mode
  planModeSaving.value = true
  try {
    const updated = await authority.api.editSession(targetAgent, {
      sessionID: targetSessionID,
      settings: nextSettings,
    })
    if (serial !== planModeRequestSerial || !authorityIsCurrent(authority)) return false
    if (sessionID.value === targetSessionID && props.name === targetAgent) {
      if (enabled) {
        planCycleFloorMessageID.value = options?.restoreCycleFloor !== undefined
          ? options.restoreCycleFloor
          : (messages.value[messages.value.length - 1]?.id ?? '')
      } else {
        planCycleFloorMessageID.value = ''
      }
      applyUpdatedSessionRecord(updated)
      persistCurrentThreadToCache()
      return true
    }
    return false
  } catch (error) {
    if (authorityIsCurrent(authority) && serial === planModeRequestSerial) {
      toast('error', `Could not update plan mode: ${(error as Error).message}`)
    }
    return false
  } finally {
    if (serial === planModeRequestSerial) planModeSaving.value = false
  }
}
const latestAssistantMessage = computed(() => {
  for (let i = messages.value.length - 1; i >= 0; i--) {
    const m = messages.value[i]
    if (m?.role === 'assistant') return m
  }
  return undefined
})
const PLAN_EXECUTION_MODES = new Set([
  'accept-edits', 'acceptedits', 'bypasspermissions', 'bypass',
  'agent-full-access', 'full-auto', 'code', 'agent',
])
const hasInlinePlanReviewInCurrentCycle = computed(() => {
  if (harnessBacked.value) return false
  for (let i = messages.value.length - 1; i >= 0; i--) {
    const m = messages.value[i]
    if (!m) continue
    if (planCycleFloorMessageID.value && m.id === planCycleFloorMessageID.value) return false
    if (m.role === 'assistant' && m.planReview) return true
    if (m.role === 'user' && m.content.trim() === 'Execute the plan above.') return false
    if (m.role === 'assistant') {
      const mode = m.progress?.mode?.trim().toLowerCase() ?? ''
      if (PLAN_EXECUTION_MODES.has(mode)) return false
      if (m.tools?.some(t => !t.pending && !t.error && /(?:^|__|[:./\s-])exit[_-]?plan[_-]?mode$/i.test(t.name.trim()))) return false
    }
  }
  return false
})
const latestPlanStepCount = computed(() => latestAssistantMessage.value?.progress?.plan?.steps?.length ?? 0)
const latestPlanSummary = computed(() => extractPlanSummary(
  latestAssistantMessage.value?.content ?? '',
  latestAssistantMessage.value?.progress?.plan?.steps,
))
const planExecuteOffered = computed(() => (
  !harnessBacked.value
  && sessionPlanMode.value
  && !composerHasActiveRun.value
  && !dockedInterrupt.value
  && !props.sideQuestion
  && latestAssistantMessage.value?.progress?.status === 'completed'
  && !latestAssistantMessage.value?.streaming
  && !latestAssistantMessage.value?.error
))
const activePlanReviewMessageID = computed(() => {
  if (!planExecuteOffered.value) return ''
  const latestTurnID = latestAssistantMessage.value?.turnID
  for (let i = messages.value.length - 1; i >= 0; i--) {
    const m = messages.value[i]
    if (!m) continue
    if (latestTurnID && m.turnID && m.turnID !== latestTurnID) break
    if (m.role === 'assistant' && m.planReview) return m.id
  }
  return ''
})
const showFallbackPlanDock = computed(() => (
  planExecuteOffered.value && !hasInlinePlanReviewInCurrentCycle.value
))
async function approveAndExecutePlan(): Promise<void> {
  if (
    !sessionPlanMode.value
    || planModeSaving.value
    || sending.value
    || composerHasActiveRun.value
    || !sessionInputReady.value
    || !agentReady.value
  ) return
  const targetSessionID = sessionID.value
  const targetAgent = props.name
  const prevCycleFloor = planCycleFloorMessageID.value
  const ok = await setPlanMode(false)
  if (!ok) return
  const sent = await submitMessage(undefined, { directText: 'Execute the plan above.' })
  if (!sent && !composerHasActiveRun.value && !sending.value && sessionID.value === targetSessionID && props.name === targetAgent) {
    await setPlanMode(true, { restoreCycleFloor: prevCycleFloor })
  }
}
watch([sessionID, () => props.name], ([nextSession, nextAgent], [prevSession, prevAgent]) => {
  planModeRequestSerial++
  configOptionRequestSerial++
  planModeSaving.value = false
  configOptionSaving.value = false
  planCycleFloorMessageID.value = ''
  priorPlanOptionValues.value = {}
  if ((prevSession && !nextSession) || nextAgent !== prevAgent) {
    pendingPlanMode.value = false
    pendingConfigOptions.value = {}
  }
})

// ---- status line ---------------------------------------------------------------------

const activeWaitingOn = computed<'question' | 'approval' | undefined>(() => {
  if (dockedInterrupt.value) {
    return pendingIsQuestion(dockedInterrupt.value) ? 'question' : 'approval'
  }
  if (activeRequestKind.value === 'input') return 'question'
  if (activeRequestKind.value === 'approval') return 'approval'
  return undefined
})
const runLinkMessageIDs = computed(() => {
  const owners = new Map<string, string>()
  for (const message of messages.value) {
    if (!message.runID) continue
    if (!owners.has(message.runID) || message.role === 'assistant') owners.set(message.runID, message.id)
  }
  return new Set(owners.values())
})

// ---- transcript scrolling --------------------------------------------------------------

const log = ref<HTMLElement | null>(null)
const atBottom = ref(true)
const transcriptScroll = createTranscriptScrollController({
  atBottom,
  getContainer: () => log.value,
  extraResizeTargets: () => [conversationColumn.value],
  onResize: syncHeroHazeCenter,
})

function onScroll(event: Event): void {
  transcriptScroll.onScroll(event)
}

function scrollToBottom(): void {
  transcriptScroll.scrollToBottom()
}

function returnToLatest(): void {
  atBottom.value = true
  transcriptScroll.resetForSession()
  scrollToBottom()
  log.value?.focus({ preventScroll: true })
}
function onComposerDraftUpdate(nextDraft: string): void {
  draft.value = nextDraft
  typingController.onDraftChange(nextDraft)
}
watch(() => activeTypistNames.value.length, (nextCount, prevCount) => {
  if (nextCount > (prevCount ?? 0) && atBottom.value) {
    scrollToBottom()
  }
}, { flush: 'post' })
watch(messages, scrollToBottom, { flush: 'post' })
watch(sessionID, () => {
  atBottom.value = true
  transcriptScroll.resetForSession()
  scrollToBottom()
})

// ---- empty state welcome -----------------------------------------------------------------

const welcomeFirstName = computed(() => extractWelcomeFirstName(user.value?.displayName, user.value?.email))
const welcomeProjectLabel = computed(() => {
  const projectName = (props.pendingProject ?? '').trim()
  if (!projectName) return ''
  const match = (props.projects ?? []).find(p => p.name === projectName)
  return match?.displayName?.trim() || projectName
})
const welcomeHeading = computed(() => {
  if (welcomeProjectLabel.value) return `What should we build in ${welcomeProjectLabel.value}?`
  if (welcomeFirstName.value) return `Hey ${welcomeFirstName.value}, what should we build today?`
  return 'What should we build today?'
})
const welcomeDescription = computed(() => agent.value?.spec.description?.trim() || '')

// A new chat after a sent one gets a fresh session id for its uploads.
watch(sessionID, (current, previous) => {
  modelSaveError.value = ''
  lastModelSaveAction.value = null
  if (!current && ((previous && pendingSessionID.value === previous) || sessions.value.some(s => s.id === pendingSessionID.value))) {
    pendingSessionID.value = newSessionID()
  }
})

// ---- welcome haze -----------------------------------------------------------------------

const showHeroWelcomeHaze = computed(() =>
  !props.compact
  && !props.sideQuestion
  && messagesHasSnapshot.value
  && messages.value.length === 0
  && !(showBlockedCard.value && blockedRecovery.value)
  && !modelCatalogPending.value
  && (!agent.value || agentReady.value),
)
const conversationColumn = ref<HTMLElement | null>(null)
const heroHazeStyle = ref<Record<string, string> | undefined>(undefined)

function syncHeroHazeCenter(): void {
  if (!showHeroWelcomeHaze.value) {
    heroHazeStyle.value = undefined
    return
  }
  const col = conversationColumn.value
  const hero = col?.querySelector<HTMLElement>('.agents-chat-welcome--hero .k-ai-welcome-hero')
    ?? col?.querySelector<HTMLElement>('.agents-chat-welcome--hero')
  if (!col || !hero) {
    heroHazeStyle.value = undefined
    return
  }
  const colRect = col.getBoundingClientRect()
  if (colRect.height <= 0 || colRect.width <= 0) return
  const mark = hero.querySelector<HTMLElement>('.k-ai-welcome-hero__mark, .agents-chat-welcome__mark')
  const heading = hero.querySelector<HTMLElement>('.k-ai-welcome-hero__heading, .agents-chat-welcome__heading')
  const heroRect = hero.getBoundingClientRect()
  const markRect = mark?.getBoundingClientRect()
  const headingRect = heading?.getBoundingClientRect()
  const top = markRect ? markRect.top : heroRect.top
  const bottom = headingRect ? headingRect.bottom : heroRect.bottom
  const xSource = markRect ?? heroRect
  const xPct = Math.max(20, Math.min(80, (((xSource.left + xSource.right) / 2 - colRect.left) / colRect.width) * 100))
  const yPct = Math.max(12, Math.min(80, (((top + bottom) / 2 - colRect.top) / colRect.height) * 100))
  const nextX = `${xPct.toFixed(2)}%`
  const nextY = `${yPct.toFixed(2)}%`
  const nextCoreY = `${Math.max(10, yPct - 2).toFixed(2)}%`
  const nextSecondaryY = `${Math.min(88, yPct + 7).toFixed(2)}%`
  const prev = heroHazeStyle.value
  if (
    prev
    && prev['--agents-haze-x'] === nextX
    && prev['--agents-haze-y'] === nextY
    && prev['--agents-haze-core-y'] === nextCoreY
    && prev['--agents-haze-secondary-y'] === nextSecondaryY
  ) {
    return
  }
  heroHazeStyle.value = {
    '--agents-haze-x': nextX,
    '--agents-haze-y': nextY,
    '--agents-haze-core-y': nextCoreY,
    '--agents-haze-secondary-y': nextSecondaryY,
  }
}

watch(
  [showHeroWelcomeHaze, () => props.pendingProject, welcomeHeading, welcomeDescription],
  () => { void nextTick(syncHeroHazeCenter) },
  { flush: 'post', immediate: true },
)

// ---- lifecycle -----------------------------------------------------------------------------

let loadedModelPrefScope = ''
watch([() => props.api, () => props.name], () => {
  const nextPrefScope = `${props.api.cluster}:${preferenceUserKey.value}:${props.name}`
  const prefScopeChanged = nextPrefScope !== loadedModelPrefScope
  sessions.value = []
  sessionsHasSnapshot.value = false
  pendingTitles.value = {}
  firstSelection = true
  pendingQuoteDrafts.length = 0
  if (prefScopeChanged) {
    loadedModelPrefScope = nextPrefScope
    if (!props.sideQuestion && !pendingHandoff.value) loadDraftModelPreference()
  }
  modelSaveError.value = ''
  lastModelSaveAction.value = null
  modelSwitchSerial += 1
  modelSwitching.value = false
  modelSwitchError.value = ''
  draftVisibilityCustomized.value = false
  draftVisibility.value = defaultDraftVisibility.value
  visibilitySaveError.value = ''
  void props.store.ensure?.(['models', 'modelProviders'])
  void loadSessions()
}, { immediate: true })

watch(preferenceUserKey, nextUser => {
  const nextPrefScope = `${props.api.cluster}:${nextUser}:${props.name}`
  if (nextPrefScope === loadedModelPrefScope) return
  loadedModelPrefScope = nextPrefScope
  if (!sessionID.value && !props.sideQuestion && !pendingHandoff.value && !draftModelCustomized) {
    loadDraftModelPreference()
  }
})

watch(sessionID, (current, previous) => {
  if (!current && previous && !props.sideQuestion && !pendingHandoff.value) {
    loadDraftModelPreference()
  }
})

watch([agentReady, () => blockedRecovery.value?.kind], ([ready]) => {
  if (ready || modelSwitchError.value) modelSwitchError.value = ''
})

// ---- handoff: a message left for this chat elsewhere in the console -------------
//
// The workspace home's Agents composer leaves its message for this agent
// (ctx.takeChatHandoff, taken once) and opens this page: it starts a new chat
// and is sent as soon as the Agent can answer, as if typed here. In the
// console's Agents overlay (compact) the message is an add-on page's
// askAssistant: it starts a new chat drafted with it, and the person sends
// it, since a page's code wrote it, not them.
const rawHandoffPayload = props.threadId || props.sideQuestion
  ? undefined
  : props.api.ctx.takeChatHandoffPayload?.(props.name)
let handoffPayload: {
  text: string
  skills: string[]
  contentParts?: Array<
    | { type: 'text'; text: string }
    | { type: 'skill'; skillID: string }
    | { type: 'command'; commandID: string; label?: string }
  >
  model?: string
  reasoningEffortByModel?: Record<string, string>
  project?: string
  edgeWorkspace?: EdgeWorkspaceSetting
  sessionID?: string
  attachments?: AgentKitAttachmentReceipt[]
} | undefined = rawHandoffPayload
  ? {
      text: rawHandoffPayload.text ?? '',
      skills: rawHandoffPayload.skills ?? [],
      ...(rawHandoffPayload.contentParts?.length ? { contentParts: rawHandoffPayload.contentParts } : {}),
      ...(rawHandoffPayload.model ? { model: rawHandoffPayload.model } : {}),
      ...(rawHandoffPayload.reasoningEffortByModel ? { reasoningEffortByModel: rawHandoffPayload.reasoningEffortByModel } : {}),
      ...(rawHandoffPayload.project ? { project: rawHandoffPayload.project } : {}),
      ...(rawHandoffPayload.edgeWorkspace ? { edgeWorkspace: rawHandoffPayload.edgeWorkspace } : {}),
      ...(rawHandoffPayload.sessionID ? { sessionID: rawHandoffPayload.sessionID } : {}),
      ...(rawHandoffPayload.attachments?.length ? { attachments: rawHandoffPayload.attachments } : {}),
    }
  : (() => {
    const legacy = props.threadId || props.sideQuestion
      ? undefined
      : (props.api.ctx.takeChatHandoff?.(props.name) || takeProjectPromptHandoff(props.api.cluster, props.pendingProject))
    return legacy ? { text: legacy, skills: [] } : undefined
  })()
const pendingAutoSend = ref(false)
const pendingAutoSendWaitsSkills = ref(false)
const pendingPrimedFocus = ref(false)
if (props.sideQuestion && !props.threadId) {
  firstSelection = false
  sessionID.value = ''
  draftModel.value = props.sideQuestion.initialModel ?? ''
  draftReasoningEffortByModel.value = props.sideQuestion.initialReasoningEffortByModel
    ? normalizeReasoningEffortMap(props.sideQuestion.initialReasoningEffortByModel)
    : {}
  const initialPrompt = (props.sideQuestion.initialPrompt ?? '').trim()
  if (initialPrompt) {
    pendingHandoff.value = { text: initialPrompt, skills: [] }
    handoffOptimistic.value = {
      id: 'u-side-question-pending',
      content: initialPrompt,
      createdAt: new Date().toISOString(),
      actorID: user.value?.email || user.value?.id,
      attachments: [],
    }
    pendingAutoSend.value = true
  } else if (props.sideQuestion.initialDraftParts?.length && !draft.value && !contentParts.value.length) {
    contentParts.value = props.sideQuestion.initialDraftParts
    draft.value = assistantComposerPlainContent(props.sideQuestion.initialDraftParts)
    pendingPrimedFocus.value = true
  }
}
if (handoffPayload) {
  firstSelection = false
  sessionID.value = ''
  if (rawHandoffPayload) {
    draftModel.value = handoffPayload.model ?? ''
    draftReasoningEffortByModel.value = handoffPayload.reasoningEffortByModel
      ? normalizeReasoningEffortMap(handoffPayload.reasoningEffortByModel)
      : {}
    draftModelCustomized = true
  } else {
    if (handoffPayload.model) draftModel.value = handoffPayload.model
    if (handoffPayload.reasoningEffortByModel) {
      draftReasoningEffortByModel.value = normalizeReasoningEffortMap(handoffPayload.reasoningEffortByModel)
    }
  }
  const handedProject = handoffPayload.project?.trim() || ''
  const handedEdgeWorkspace = !handedProject ? handoffPayload.edgeWorkspace : undefined
  if (handedProject) {
    emit('select-pending-project', handedProject)
  } else if (handedEdgeWorkspace) {
    pendingEdgeWorkspace.value = handedEdgeWorkspace
    lastAppliedEdgePreset = handedEdgeWorkspace
  }
  if (handoffPayload.sessionID) {
    pendingSessionID.value = handoffPayload.sessionID
  }
  const handedAttachments = handoffPayload.attachments ? [...handoffPayload.attachments] : []
  if (handedAttachments.length) {
    const map = new Map(receipts.value)
    for (const receipt of handedAttachments) map.set(receipt.id, receipt)
    receipts.value = map
  }
  const baseHandedParts: AgentKitComposerPart[] = handoffPayload.contentParts?.length
    ? [...handoffPayload.contentParts]
    : [
        ...handoffPayload.skills.map(skillID => ({ type: 'skill' as const, skillID })),
        ...(handoffPayload.text ? [{ type: 'text' as const, text: handoffPayload.text }] : []),
      ]
  const handedParts: AgentKitComposerPart[] = [
    ...baseHandedParts,
    ...handedAttachments.map(attachment => ({ type: 'attachment' as const, attachment })),
  ]
  if (props.compact) {
    draft.value = handoffPayload.text
    contentParts.value = handedParts
    handoffPayload = undefined
  } else {
    const handedSkills = [...handoffPayload.skills]
    const inlineHanded = inlineMessageParts(baseHandedParts)
    const fallbackContent = inlineHanded
      ? sendableInlineContent(
          baseHandedParts,
          handoffPayload.text,
          handedAttachments,
          id => (id.includes(':') ? id.slice(id.indexOf(':') + 1) : id),
        )
      : sendableContent(
          handoffPayload.text,
          handedAttachments,
          handedSkills.map(id => (id.includes(':') ? id.slice(id.indexOf(':') + 1) : id)),
        )
    pendingHandoff.value = {
      text: handoffPayload.text,
      skills: handedSkills,
      ...(handedAttachments.length ? { attachments: handedAttachments } : {}),
      contentParts: handedParts,
      ...(handedProject ? { project: handedProject } : {}),
      ...(handedEdgeWorkspace ? { edgeWorkspace: handedEdgeWorkspace } : {}),
    }
    handoffOptimistic.value = {
      id: 'u-handoff-pending',
      content: fallbackContent,
      createdAt: new Date().toISOString(),
      actorID: user.value?.email || user.value?.id,
      attachments: handedAttachments.map(receipt => receipt.id),
      ...(handedSkills.length ? { skills: handedSkills } : {}),
      ...(inlineHanded?.length ? { contentParts: inlineHanded } : {}),
    }
    pendingAutoSendWaitsSkills.value = handedSkills.length > 0
    pendingAutoSend.value = true
    handoffPayload = undefined
  }
}
if (!props.threadId && !props.sideQuestion && !pendingHandoff.value && !pendingAutoSend.value) {
  const primedDraft = takeAgentDraftHandoff(props.api.cluster, props.name)
  if (primedDraft) {
    firstSelection = false
    sessionID.value = ''
    draft.value = primedDraft
    contentParts.value = [{ type: 'text', text: primedDraft }]
    pendingPrimedFocus.value = true
  }
}
watch([() => readiness.value.state, pendingAutoSend], ([state]) => {
  if (state !== 'blocked') return
  pendingAutoSend.value = false
  pendingAutoSendWaitsSkills.value = false
  if (!pendingHandoff.value) return
  const stalled = pendingHandoff.value
  pendingHandoff.value = null
  handoffOptimistic.value = null
  if (!draft.value) {
    draft.value = stalled.text
    if (stalled.contentParts?.length) contentParts.value = stalled.contentParts
  }
}, { immediate: true })
watch([pendingAutoSend, pendingAutoSendWaitsSkills, skillCatalogSettled, agentReady, sessionInputReady, sending], ([pending, waitSkills, settled, ready, input, busy]) => {
  if (!pending || !ready || !input || busy) return
  if (waitSkills && !settled) return
  const payload = pendingHandoff.value
  pendingAutoSend.value = false
  pendingAutoSendWaitsSkills.value = false
  void submitMessage(payload ?? undefined)
}, { immediate: true })
watch([pendingPrimedFocus, agentReady, sessionInputReady], ([wantFocus, ready, input]) => {
  if (!wantFocus || !ready || !input) return
  pendingPrimedFocus.value = false
  focusComposer(true)
}, { immediate: true, flush: 'post' })
watch([sessionID, pendingAutoSend], ([id, armed], [prevID]) => {
  if (!id && (prevID || armed)) {
    draftVisibilityCustomized.value = false
    draftVisibility.value = defaultDraftVisibility.value
    visibilitySaveError.value = ''
  }
})

function applyDraft(text: string): void {
  if (props.compact) emit('update:chatsOpen', false)
  firstSelection = false
  pendingQuoteDrafts.length = 0
  pendingAutoSend.value = false
  attachmentsPending.value = false
  if (props.threadId && !props.sideQuestion) emit('navigate', { kind: 'agent', name: props.name, tab: 'chat' }, 'replace')
  if (sessionID.value) skipNextDraftKeyLoad = true
  sessionID.value = ''
  openSession('')
  draft.value = text
  contentParts.value = [{ type: 'text', text }]
  if (agentReady.value && sessionInputReady.value) {
    pendingPrimedFocus.value = false
    focusComposer(true)
  } else {
    pendingPrimedFocus.value = true
  }
}

function sendPrompt(text: string): void {
  if (props.compact) emit('update:chatsOpen', false)
  firstSelection = false
  pendingQuoteDrafts.length = 0
  attachmentsPending.value = false
  if (props.threadId && !props.sideQuestion) emit('navigate', { kind: 'agent', name: props.name, tab: 'chat' }, 'replace')
  if (sessionID.value) skipNextDraftKeyLoad = true
  sessionID.value = ''
  openSession('')
  draft.value = text
  contentParts.value = [{ type: 'text', text }]
  pendingAutoSend.value = true
}

function setDraft(text: string): void {
  pendingAutoSend.value = false
  attachmentsPending.value = false
  draft.value = text
  contentParts.value = [{ type: 'text', text }]
  if (agentReady.value && sessionInputReady.value) {
    pendingPrimedFocus.value = false
    focusComposer(true)
  } else {
    pendingPrimedFocus.value = true
  }
}

function appendTextPart(parts: AgentKitComposerPart[], chunk: string): boolean {
  if (!chunk) return false
  const prev = parts[parts.length - 1]
  if (prev?.type === 'text') {
    parts[parts.length - 1] = { type: 'text', text: prev.text + chunk }
    return true
  }
  if (parts.length >= MAX_AGENTKIT_COMPOSER_PARTS) return false
  parts.push({ type: 'text', text: chunk })
  return true
}

function mergeDraftQuotesIntoParts(
  baseParts: readonly AgentKitComposerPart[],
  quotes: readonly AgentKitQuotePart[],
  text?: string,
): { parts: AgentKitComposerPart[]; changed: boolean } {
  const nextParts: AgentKitComposerPart[] = [...baseParts]
  let quoteCount = nextParts.filter(part => part.type === 'quote').length
  let changed = false
  for (const quote of quotes) {
    if (nextParts.some(part => part.type === 'quote' && isSameAgentKitQuote(part, quote))) continue
    if (quoteCount >= MAX_AGENTKIT_QUOTE_CHIPS || nextParts.length >= MAX_AGENTKIT_COMPOSER_PARTS) break
    const prev = nextParts[nextParts.length - 1]
    if (prev && prev.type === 'text' && prev.text.length > 0 && !/\s$/.test(prev.text)) {
      appendTextPart(nextParts, ' ')
    }
    nextParts.push(quote)
    appendTextPart(nextParts, ' ')
    quoteCount++
    changed = true
  }
  if (text?.trim()) {
    const prev = nextParts[nextParts.length - 1]
    const needsSpace = Boolean(prev && prev.type === 'text' && prev.text.length > 0 && !/\s$/.test(prev.text))
    if (appendTextPart(nextParts, needsSpace ? ` ${text}` : text)) changed = true
  }
  return { parts: nextParts, changed }
}

function appendDraftQuotes(rawQuotes: readonly AgentKitQuoteInput[], text?: string): void {
  if (props.compact) emit('update:chatsOpen', false)
  const sanitized = rawQuotes
    .map(raw => sanitizeAgentKitQuotePart(raw))
    .filter((q): q is AgentKitQuotePart => q !== null)
  if (!sanitized.length && !text?.trim()) return

  // Wait for initial session list resolution before mutating drafts so an
  // auto-opened latest thread does not overwrite the queued quote chip.
  if (firstSelection && !sessionsHasSnapshot.value && !props.threadId && !sessionID.value && !(props.pendingProject || props.hideRail)) {
    pendingQuoteDrafts.push({
      quotes: sanitized,
      ...(text?.trim() ? { text } : {}),
    })
    pendingPrimedFocus.value = true
    return
  }

  const composerReady = Boolean(composer.value && sessionInputReady.value && agentReady.value && !sending.value && !effectiveSteerUnsupported.value)
  if (composerReady && composer.value && !text?.trim()) {
    let insertedAny = false
    for (const quote of sanitized) {
      if (composer.value.insertQuote(quote)) insertedAny = true
    }
    if (insertedAny) focusComposer(true)
    return
  }

  const merged = mergeDraftQuotesIntoParts(contentParts.value, sanitized, text)
  if (merged.changed) {
    contentParts.value = merged.parts
    draft.value = assistantComposerPlainContent(merged.parts)
  }
  if (agentReady.value && sessionInputReady.value) {
    pendingPrimedFocus.value = false
    focusComposer(true)
  } else {
    pendingPrimedFocus.value = true
  }
}

defineExpose({
  startNewChat: createConversation,
  startRename: () => startRename(),
  applyDraft,
  appendDraftQuotes,
  setDraft,
  sendPrompt,
  focusComposer,
  setSessionProject: (projectName: string | null) => setSessionProject(sessionID.value, projectName),
  applyExternalSessionUpdate: (updated: Session) => applyUpdatedSessionRecord(updated),
  selectDraftVisibility,
  shareActiveSession,
  latestItemSeq: () => {
    let maxSeq = chat.value?.session?.itemSeq ?? 0
    if (chat.value) {
      for (const item of chat.value.items.values()) {
        if (item.seq > maxSeq) maxSeq = item.seq
      }
    }
    return maxSeq
  },
  currentModel: () => selectedModelID.value,
  currentReasoningEffortByModel: () => ({ ...sessionEffortMap.value }),
  hasActiveTurn: () => Boolean(turn.value),
  draftScope,
})

// The providers behind the agent's configured models, and how much of each
// allowance is left. Asked when the thread opens, when the provider set
// changes, when the user clicks refresh, and quietly after a turn finishes;
// whatever goes wrong, the chat shows nothing.
const activeProviderName = computed(() => {
  if (harnessBacked.value) {
    return agent.value?.spec.runtime.harness?.providerRef?.name?.trim() ?? ''
  }
  return modelSlice.value.data.find(m => m.metadata.name === selectedModelID.value)?.spec.providerRef?.name?.trim() ?? ''
})
const usageProviderNames = computed(() => {
  const seen = new Set<string>()
  const names: string[] = []
  const providerListError = Boolean(modelProviderSlice.value.error)
  const add = (candidate: string | undefined, allowOnError = false) => {
    const clean = candidate?.trim() ?? ''
    if (!clean || seen.has(clean)) return
    const provider = modelProviderSlice.value.data.find(p => p.metadata.name === clean)
    if (!provider) {
      if (!allowOnError || !providerListError) return
    } else if (!mayReportProviderUsage(provider.spec.type)) {
      return
    }
    seen.add(clean)
    names.push(clean)
  }
  add(activeProviderName.value, true)
  for (const id of agentModelNames.value) {
    const model = modelSlice.value.data.find(m => m.metadata.name === id)
    add(model?.spec.providerRef?.name)
  }
  return names
})
const usageProviderNamesKey = computed(() => usageProviderNames.value.join('\0'))
const providerUsageEntries = shallowRef<AIProviderUsageEntry[]>([])
const providerUsageRefreshing = ref(false)
let providerUsageRequest = 0
let providerUsageInFlight = false
let lastProviderUsageLoadAt = 0

async function loadProviderUsage(options: { background?: boolean } = {}): Promise<void> {
  const request = ++providerUsageRequest
  const providers = usageProviderNames.value
  if (!providers.length) {
    providerUsageEntries.value = []
    providerUsageRefreshing.value = false
    providerUsageInFlight = false
    lastProviderUsageLoadAt = 0
    return
  }
  const providerSet = new Set(providers)
  const previousByProvider = new Map(
    providerUsageEntries.value
      .filter(entry => providerSet.has(entry.provider))
      .map(entry => [entry.provider, entry]),
  )
  providerUsageEntries.value = providerUsageEntries.value.filter(entry => providerSet.has(entry.provider))
  providerUsageInFlight = true
  lastProviderUsageLoadAt = Date.now()
  if (!options.background) providerUsageRefreshing.value = true
  try {
    const results = await Promise.all(
      providers.map(async (provider): Promise<AIProviderUsageEntry | null> => {
        try {
          const usage = await props.api.providerUsage(provider)
          if (usage) return { provider, usage }
          return options.background ? (previousByProvider.get(provider) ?? null) : null
        } catch {
          return options.background ? (previousByProvider.get(provider) ?? null) : null
        }
      }),
    )
    if (request !== providerUsageRequest) return
    providerUsageEntries.value = results.filter((entry): entry is AIProviderUsageEntry => entry !== null)
  } finally {
    if (request === providerUsageRequest) {
      providerUsageRefreshing.value = false
      providerUsageInFlight = false
    }
  }
}

const providerUsage = computed(() =>
  providerUsageEntries.value.find(entry => entry.provider === activeProviderName.value) ?? null,
)
watch([() => props.name, usageProviderNamesKey], () => {
  void loadProviderUsage()
}, { immediate: true })
watch([sessionID, composerHasActiveRun], ([nextSession, active], [prevSession, wasActive]) => {
  if (nextSession === prevSession && wasActive && !active && usageProviderNames.value.length > 0) {
    void loadProviderUsage({ background: true })
  }
})
function refreshUsageForInspection(): void {
  if (!composerHasActiveRun.value || !usageProviderNames.value.length || providerUsageInFlight) return
  if (Date.now() - lastProviderUsageLoadAt < 15_000) return
  void loadProviderUsage({ background: true })
}

function clearTypingNow(): void {
  typingController.clearNow()
}

function onDocumentVisibilityChange(): void {
  if (document.visibilityState !== 'visible') {
    typingController.clearNow()
  }
}

onMounted(() => {
  window.addEventListener('resize', syncMobileRailViewport)
  window.addEventListener('offline', clearTypingNow)
  window.addEventListener('pagehide', clearTypingNow)
  document.addEventListener('visibilitychange', onDocumentVisibilityChange)
  transcriptScroll.attach()
  syncHeroHazeCenter()
})
onBeforeUnmount(() => {
  clearTypingExpiryTimer()
  typingController.dispose()
  typingTracker.clear()
  emit('presence-state', { viewers: [], state: 'ready' })
  persistCurrentThreadToCache()
  resetRailSearch()
  closeFollow()
  attachmentController?.abort()
  attachmentController = null
  window.removeEventListener('resize', syncMobileRailViewport)
  window.removeEventListener('offline', clearTypingNow)
  window.removeEventListener('pagehide', clearTypingNow)
  document.removeEventListener('visibilitychange', onDocumentVisibilityChange)
  transcriptScroll.detach()
})
</script>

<template>
  <div ref="chatShellRef" class="agents-chat-shell" :class="{ 'agents-chat-shell--compact': compact, 'agents-chat-shell--mobile-details': hideDesktopHeaderActionsOnMobile }">
    <RenameChatDialog v-if="renameTarget" :title="renameTarget.title" :busy="renameBusy" :error="renameError" @save="saveRename($event)" @close="cancelRename" />
    <AIConversationHeader
      v-if="!compact"
      class="agents-chat-head"
      :class="{ 'agents-chat-head--agent': $slots.heading }"
      aria-label="Conversation controls"
    >
      <button
        v-if="!hideRail"
        ref="mobileRailTrigger"
        class="agents-mobile-rail-toggle"
        type="button"
        :aria-controls="domID('agents-conversation-rail')"
        :aria-label="$slots.heading ? 'Open conversations' : undefined"
        :aria-expanded="mobileRailOpen ? 'true' : 'false'"
        @click="toggleMobileRail"
      >
        <MessageSquare aria-hidden="true" />
        <template v-if="!$slots.heading">
          <span>Conversations</span>
          <span class="agents-mobile-rail-current">{{ activeSessionLabel }}</span>
        </template>
      </button>
      <button
        v-if="!hideRail"
        class="agents-desktop-rail-toggle"
        type="button"
        aria-label="Toggle conversation panel"
        title="Toggle conversation panel"
        :aria-expanded="conversationRailExpanded"
        :aria-controls="domID('agents-conversation-rail')"
        @click="toggleDesktopRail"
      >
        <PanelLeft aria-hidden="true" />
      </button>
      <slot name="leading" />
      <div v-if="drilledBreadcrumb" class="agents-drilled-header" data-testid="drilled-worker-header">
        <button
          type="button"
          class="agents-drilled-header__back"
          :title="`Back to ${drilledBreadcrumb.parentTitle}`"
          @click="emit('exit-drill')"
        >
          <ArrowLeft :size="14" :stroke-width="2" aria-hidden="true" />
          <span class="agents-drilled-header__parent">{{ drilledBreadcrumb.parentTitle }}</span>
        </button>
        <span class="agents-drilled-header__sep" aria-hidden="true">/</span>
        <span class="agents-drilled-header__role">{{ drilledBreadcrumb.role }}</span>
        <span class="agents-drilled-header__state" :class="`is-${drilledBreadcrumb.stateTone}`">{{ drilledBreadcrumb.stateLabel }}</span>
        <span class="agents-drilled-header__meta">
          <span>{{ drilledBreadcrumb.agentRef }}</span>
          <span v-if="drilledBreadcrumb.noParentChat" title="Runs independently without the parent conversation history.">· No parent chat</span>
        </span>
      </div>
      <slot v-else name="heading" :active-session-label="activeSessionLabel" :title-control="titleControl">
        <div class="agents-chat-title">
          <strong role="heading" aria-level="2" tabindex="-1">Conversation</strong>
          <ChatTitleControl v-bind="titleControl" />
        </div>
      </slot>
      <span v-if="renameError && !renameTarget && !mobileViewport" class="agents-chat-rename-error" role="alert">{{ renameError }}</span>
      <span v-if="sessionID && !messagesHasSnapshot && !loadError" class="muted agents-chat-head-loading" role="status">Loading conversation…</span>
      <span
        v-if="blockedHeaderBadge"
        class="agents-blocked-header-badge"
        :class="`is-${blockedHeaderBadge.tone}`"
        data-agent-header-badge
      >
        <TriangleAlert :size="12" :stroke-width="2" aria-hidden="true" />
        <span>{{ blockedHeaderBadge.label }}</span>
      </span>
      <div v-if="!sideQuestion || $slots.actions" class="agents-chat-actions agents-detail-actions" role="group" aria-label="Agent workspace actions">
        <PresenceStack
          v-if="!sideQuestion && !drilledBreadcrumb"
          :viewers="presence.remoteViewers.value"
          :state="presence.state.value"
          compact
          hide-when-empty
          heading="Also viewing"
          :max-visible="mobileViewport ? 2 : 3"
          :touch-target="mobileViewport"
        />
        <ThreadVisibilityControl
          v-if="!sideQuestion && !drilledBreadcrumb && activeSessionKnown"
          :visibility="activeSessionVisibility"
          :persisted="Boolean(sessionID)"
          :session-key="sessionID || 'draft'"
          :can-share="canShareActiveSession"
          :busy="visibilitySaving"
          :created-by="activeSessionCreatedByLabel"
          :side-question-count="sideQuestionCount"
          :has-attachments="activeSessionHasAttachments"
          :error="visibilitySaveError"
          :share-url="activeSessionShareUrl"
          @select-draft="selectDraftVisibility"
          @share="shareActiveSession"
        />
        <ThreadDockButtons v-if="!sideQuestion && !drilledBreadcrumb && sessionID" :ctx="liveCtx" />
        <slot name="actions" :has-draft="!!draft.trim()" :streaming="composerHasActiveRun" />
      </div>
      <div v-if="sessionID && !messagesHasSnapshot && !loadError" class="agents-chat-head-progress" aria-hidden="true" />
    </AIConversationHeader>
    <div
      v-if="!compact && blockedHeaderBadge && mobileViewport"
      class="agents-blocked-mobile-strip"
      :class="`is-${blockedHeaderBadge.tone}`"
      role="status"
      data-agent-mobile-blocked-strip
    >
      <TriangleAlert :size="14" :stroke-width="2" aria-hidden="true" />
      <span class="agents-blocked-mobile-strip__label">{{ blockedHeaderBadge.label }}</span>
      <button type="button" class="agents-blocked-mobile-strip__btn" @click="handleMobileBlockedFix">Fix</button>
    </div>

    <AIConversationLayout v-show="!conversationHidden" class="agents-chat" aria-label="Agent conversation">
      <slot name="rail" />
      <div
        v-if="!hideRail && (!compact || chatsOpen)"
        class="agents-conversation-rail-shell"
        :class="{ 'is-open': mobileRailOpen, 'agents-conversation-rail-shell--overlay': compact && chatsOpen }"
        @keydown.capture.esc="handleRailShellEscape"
      >
        <button
          v-if="!compact && mobileRailOpen"
          class="agents-mobile-rail-backdrop"
          type="button"
          aria-label="Close conversations"
          @click="closeMobileRail"
        ></button>
        <AIConversationRail
          ref="conversationRail"
          :panel-id="domID('agents-conversation-rail')"
          :threads="conversationItems"
          :groups="compact ? undefined : railGroups"
          :active-thread-i-d="sessionID"
          :selecting-thread-i-d="selectingSessionID"
          :loading="sessionsLoading && !sessionsHasSnapshot"
          :searching="railSearching"
          :remote-threads="railRemoteThreads"
          :actioning-thread-i-d="deletingSessionID"
          :capabilities="{ create: true, rename: true, pin: true, unread: true, archive: true, delete: true }"
          :pinned-thread-i-ds="pinnedSessionIDs"
          :unread-thread-i-ds="unreadSessionIDs"
          :storage-scope="compact ? '' : sessionRailScope"
          delete-label="Delete chat"
          @set-unread="setSessionUnread"
          @select="id => selectConversation(id)"
          @search-change="handleRailSearchChange"
          @create="createConversation"
          @create-in-group="projectKey => emit('create-in-project', projectKey)"
          @delete="deleteSession"
          @archive="archiveSession"
          @rename="startRename($event)"
          @toggle-pin="toggleSessionPin"
        />
      </div>

      <div v-show="hideRail || !(compact && chatsOpen)" class="agents-chat-main">
        <div class="agents-chat-workspace">
          <section
            ref="conversationColumn"
            class="agents-conversation-column"
            :class="{ 'agents-conversation-column--welcome-haze': showHeroWelcomeHaze }"
            :style="heroHazeStyle"
            aria-label="Conversation and composer"
          >
            <InlineNotification
              v-if="sessionsError"
              class="agents-chat-read-notice agents-chat-sessions-notice"
              :tone="sessionsHasSnapshot ? 'warning' : 'error'"
              :title="sessionsHasSnapshot ? 'Could not refresh conversations' : 'Could not load conversations'"
              :message="sessionsHasSnapshot ? `Showing the last loaded conversations. ${sessionsError}` : sessionsError"
              action-label="Retry"
              action-busy-label="Retrying…"
              :action-busy="sessionsLoading"
              @action="retrySessions"
            />

            <InlineNotification
              v-if="loadError"
              class="agents-chat-read-notice agents-chat-transcript-notice"
              :tone="messagesHasSnapshot ? 'warning' : 'error'"
              :title="messagesHasSnapshot ? 'Could not refresh this conversation' : 'Could not load this conversation'"
              :message="messagesHasSnapshot ? `Showing the last loaded transcript. ${loadError}` : loadError"
              action-label="Retry"
              action-busy-label="Retrying…"
              :action-busy="followStatus === 'connecting'"
              @action="openSession(sessionID)"
            />

            <div
              ref="log"
              class="agents-log k-ai-transcript-scroll"
              :class="{ 'is-pinned-bottom': atBottom }"
              :aria-busy="composerHasActiveRun"
              aria-label="Conversation transcript"
              role="region"
              tabindex="-1"
              @scroll="onScroll"
            >
              <AITranscript>
                <div v-if="hasEarlierMessages || earlierError" class="agents-load-earlier">
                  <button
                    v-if="hasEarlierMessages"
                    type="button"
                    class="k-btn k-btn--ghost k-btn--sm"
                    :disabled="loadingEarlier"
                    @click="loadEarlierMessages"
                  >
                    <Loader2 v-if="loadingEarlier" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
                    {{ loadingEarlier ? 'Loading earlier messages…' : 'Load earlier messages' }}
                  </button>
                  <p v-if="earlierError" class="agents-chat-rename-error" role="alert">{{ earlierError }}</p>
                </div>
                <template v-for="message in messages" :key="message.id">
                  <ChatMessageView
                    :message="message"
                    :is-self="message.role === 'user' && isOwnMessageAuthor(message.actorID, currentUserWithRbac, { visibility: activeSessionVisibility, optimistic: message.optimistic })"
                    :author-label="authorLabel(message.actorID, currentUserWithRbac, directoryMembers, { visibility: activeSessionVisibility, optimistic: message.optimistic })"
                    :announce="message.role === 'assistant' && message.streaming"
                    :show-run-link="runLinkMessageIDs.has(message.id)"
                    :approval-docked="!!dockedApproval && message.approval?.inboxID === dockedApproval.inboxID"
                    :question-docked="!!dockedQuestion && message.approval?.inboxID === dockedQuestion.inboxID"
                    :approval-busy="message.approval ? approvalBusy[message.approval.inboxID] : undefined"
                    :attachment-receipts="messageReceipts(message)"
                    :foreign-attachments="foreignAttachments(message)"
                    :skill-labels="skillLabels"
                    :skill-catalog="skillCatalog?.skills"
                    :load-attachment="loadChatAttachment"
                    :load-attachment-by-id="loadChatAttachmentByID"
                    :resource-citations="resourceCitations"
                    :load-mcp-app="loadMcpApp"
                    :app-theme="api.ctx.theme"
                    :can-open-ui-in-workbench="canOpenUiInWorkbench"
                    :can-open-project-in-workbench="canOpenProjectInWorkbench"
                    :can-open-attachment-in-workbench="canOpenAttachmentInWorkbench"
                    :can-open-skill="true"
                    :subagents="currentSubagents"
                    :file-links="fileLinkIndex"
                    :can-open-file="canOpenFileInWorkbench"
                    :plan-review-active="Boolean(activePlanReviewMessageID && message.id === activePlanReviewMessageID)"
                    :plan-review-busy="planModeSaving || sending"
                    :plan-review-disabled="!sessionInputReady || !agentReady"
                    :plan-review-shortcut-enabled="!composerHasContent && !dockedInterrupt && !conversationHidden"
                    :stopping="Boolean(message.streaming && composerStopping)"
                    :reconnecting="Boolean(message.streaming && followStatus === 'reconnecting')"
                    :waiting-on="message.streaming ? activeWaitingOn : undefined"
                    @approval="resolveApproval($event.inboxID, $event.decision, $event.response, $event.optionID)"
                    @plan-proceed="approveAndExecutePlan"
                    @plan-exit="setPlanMode(false)"
                    @view-run="emit('navigate', { kind: 'agent', name, tab: 'runs', runID: $event })"
                    @recovery="navigateForFailure"
                    @open-ui="emit('open-ui', $event)"
                    @open-project="emit('open-project', $event)"
                    @open-attachment="emit('open-attachment', { receipt: $event, sessionID: draftScope, agent: name })"
                    @open-skill="emit('open-skills', $event)"
                    @open-subagent="emit('open-subagent', $event)"
                    @open-file="emit('open-file', $event)"
                  />
                </template>
                <LoadingSkeleton v-if="sessionID && !messagesHasSnapshot && !loadError && messages.length === 0" label="Loading conversation…" />
                <AgentBlockedState
                  v-if="showBlockedCard && blockedRecovery"
                  :agent-name="agent?.spec.displayName || name"
                  :recovery="blockedRecovery"
                  :setup-steps="setupSteps"
                  :ctx="api.ctx"
                  :compact="compact"
                  :switching="modelSwitching"
                  :switch-error="modelSwitchError"
                  @switch-model="switchAgentModel($event)"
                  @open-config="openConfig"
                  @open-ai="openAI"
                />
                <LoadingSkeleton v-else-if="messagesHasSnapshot && messages.length === 0 && modelCatalogPending" label="Checking workspace models…" />
                <section
                  v-else-if="messagesHasSnapshot && messages.length === 0 && agent && !agentReady"
                  class="agents-chat-welcome agents-chat-setup-state"
                  :aria-labelledby="domID('agents-setup-title')"
                  data-agent-setup
                >
                  <h2 :id="domID('agents-setup-title')">Getting {{ agent.spec.displayName || name }} ready</h2>
                  <p class="muted">The composer opens by itself once the agent’s identity and permissions are in place.</p>
                  <ol class="agents-setup-steps" aria-label="Setup steps">
                    <li v-for="step in setupSteps" :key="step.type" :class="`is-${step.state}`">
                      <Check v-if="step.state === 'done'" :size="14" :stroke-width="2" aria-hidden="true" />
                      <Loader2 v-else-if="step.state === 'current'" class="k-spin" :size="14" :stroke-width="2" aria-hidden="true" />
                      <TriangleAlert v-else-if="step.state === 'blocked'" :size="14" :stroke-width="2" aria-hidden="true" />
                      <Circle v-else :size="14" :stroke-width="2" aria-hidden="true" />
                      <span class="agents-setup-step-label">{{ step.label }}</span>
                      <span class="sr-only">{{ step.state === 'done' ? 'done' : step.state === 'current' ? 'in progress' : step.state === 'blocked' ? 'needs attention' : 'not started' }}</span>
                    </li>
                  </ol>
                </section>
                <section
                  v-else-if="sideQuestion && messagesHasSnapshot && messages.length === 0"
                  class="agents-chat-welcome agents-chat-welcome--side-question"
                  aria-label="Start a side question"
                >
                  <MessageSquarePlus class="agents-chat-welcome__side-icon" :size="20" :stroke-width="1.6" aria-hidden="true" />
                  <p class="agents-chat-welcome__side-desc">Ask a side question without interrupting the main conversation</p>
                </section>
                <section
                  v-else-if="messagesHasSnapshot && messages.length === 0"
                  class="agents-chat-welcome agents-chat-welcome--hero"
                  aria-label="Start a conversation"
                >
                  <AIWelcomeHero
                    :heading="welcomeHeading"
                    heading-tag="h2"
                    :subtitle="welcomeDescription"
                    :compact="compact"
                  >
                    <slot name="empty-setup" />
                  </AIWelcomeHero>
                </section>
                <div v-if="handoffOptimistic && !turn" class="agents-msg assistant">
                  <AIConversationTurn class="agents-ai-message" role="assistant" aria-label="Assistant message">
                    <template #progress>
                      <AITurnProgress status="pending" focus="Starting…" :has-details="false" status-announcement="Starting…" />
                    </template>
                  </AIConversationTurn>
                </div>
                <AITypingIndicator :names="activeTypistNames" />
              </AITranscript>
              <AITextSelectionMenu
                :container="log"
                :can-quote="sessionInputReady && agentReady && !sending && !effectiveSteerUnsupported"
                :can-side-question="Boolean(allowBtw && !sideQuestion && sessionID)"
                @quote="handleQuoteSelection"
                @side-question="handleSideQuestionSelection"
              />
            </div>

            <div v-if="!atBottom && messages.length" class="agents-return-latest-anchor">
              <button
                type="button"
                class="k-btn k-btn--ghost agents-return-latest"
                aria-label="Return to latest"
                title="Return to latest"
                @click="returnToLatest"
              >
                <ArrowDown :size="18" :stroke-width="1.75" aria-hidden="true" />
              </button>
            </div>

            <div v-if="dockedQuestion" class="agents-question-dock k-ai-composer-dock">
              <AgentQuestionCard
                :question-id="dockedQuestion.inboxID"
                :prompt="dockedQuestion.question"
                :questions="dockedQuestion.questions"
                collapsible
                :busy="approvalBusy[dockedQuestion.inboxID] === 'answer'"
                :disabled="!!approvalBusy[dockedQuestion.inboxID]"
                @update:collapsed="questionCollapsed = $event"
                @answer="resolveApproval(dockedQuestion.inboxID, 'answer', $event)"
              />
            </div>
            <div v-if="dockedApproval" class="agents-approval-dock k-ai-composer-dock">
              <AgentApprovalCard
                :tool="dockedApproval.tool"
                :args="dockedApproval.args"
                :options="dockedApproval.options"
                :busy="approvalBusy[dockedApproval.inboxID]"
                :disabled="!!approvalBusy[dockedApproval.inboxID]"
                @decide="(decision, optionID) => resolveApproval(dockedApproval!.inboxID, decision, undefined, optionID)"
              />
            </div>
            <div v-if="showFallbackPlanDock" class="agents-plan-dock k-ai-composer-dock">
              <AgentPlanReviewCard
                :summary="latestPlanSummary"
                :step-count="latestPlanStepCount"
                :busy="planModeSaving || sending"
                :disabled="!sessionInputReady || !agentReady"
                :shortcut-enabled="!composerHasContent && !dockedInterrupt && !conversationHidden"
                @proceed="approveAndExecutePlan"
                @exit="setPlanMode(false)"
              />
            </div>
            <div v-if="!sessionInputReady && !loadError" class="k-ai-composer-dock">
              <p class="muted agents-composer-readiness" role="status" aria-live="polite">Loading conversation…</p>
            </div>
            <div
              v-if="!sessionID && !compact && !sideQuestion && !pendingProject && !showBlockedCard && agentReady && messagesHasSnapshot && messages.length === 0"
              class="k-ai-composer-dock agents-chat-actions-dock"
            >
              <WorkspaceActionsNav :ctx="liveCtx" />
            </div>
            <form v-show="!hideComposerForMobileInterrupt" class="agents-composer k-ai-composer-dock" @submit.prevent="send">
              <div
                v-if="agent && !agentReady && !showBlockedCard && readiness.state === 'blocked' && blockedRecovery"
                :id="domID('agents-composer-readiness')"
                class="agents-blocked-banner"
                role="status"
                aria-live="polite"
                data-agent-readiness
              >
                <div class="agents-blocked-banner__lead">
                  <TriangleAlert :size="14" :stroke-width="1.75" aria-hidden="true" />
                  <span v-if="blockedRecovery.kind === 'no-workspace-models'">
                    {{ blockedRecovery.hasProvider && blockedRecovery.hasReadyProvider
                      ? 'Your provider connection is ready, but no workspace models exist yet. Add a model to resume replying.'
                      : blockedRecovery.hasProvider
                        ? 'A provider connection is saved, but none is ready yet. Check its connection or add a model to resume replying.'
                        : 'No workspace chat models exist yet. Connect a provider to resume replying.' }}
                  </span>
                  <span v-else-if="blockedRecovery.kind === 'missing-model-switch'">
                    {{ blockedRecovery.missingModelName ? `Model "${blockedRecovery.missingModelName}" isn’t available.` : 'This agent has no active model.' }}
                    {{ bannerReadySwitchModel ? 'Switch inline to continue:' : 'No ready workspace models are available yet.' }}
                  </span>
                  <span v-else-if="blockedRecovery.kind === 'model-not-ready'">
                    {{ blockedRecovery.modelName || 'Model' }} is not responding: {{ blockedRecovery.detail }}
                  </span>
                  <span v-else>{{ blockedRecovery.detail }}</span>
                </div>
                <div class="agents-blocked-banner__actions">
                  <template v-if="blockedRecovery.kind === 'no-workspace-models'">
                    <a
                      v-if="aiPageHref(api.ctx, blockedRecovery.setup.path)"
                      :href="aiPageHref(api.ctx, blockedRecovery.setup.path)"
                      class="k-btn k-btn--primary k-btn--sm"
                      @click="openAI(blockedRecovery.setup.path, $event)"
                    >
                      <span>{{ blockedRecovery.setup.label }}</span>
                      <ArrowRight :size="13" :stroke-width="1.75" aria-hidden="true" />
                    </a>
                    <button
                      v-else
                      type="button"
                      class="k-btn k-btn--primary k-btn--sm"
                      @click="openAI(blockedRecovery.setup.path)"
                    >
                      <span>{{ blockedRecovery.setup.label }}</span>
                      <ArrowRight :size="13" :stroke-width="1.75" aria-hidden="true" />
                    </button>
                  </template>
                  <template v-else-if="blockedRecovery.kind === 'missing-model-switch'">
                    <button
                      v-if="bannerReadySwitchModel"
                      type="button"
                      class="k-btn k-btn--primary k-btn--sm"
                      :disabled="modelSwitching"
                      @click="switchAgentModel(bannerReadySwitchModel.name)"
                    >
                      {{ modelSwitching ? 'Updating…' : `Use ${bannerReadySwitchModel.name}` }}
                    </button>
                    <a
                      v-if="modelsHref"
                      :class="bannerReadySwitchModel ? 'k-btn k-btn--ghost k-btn--sm' : 'k-btn k-btn--primary k-btn--sm'"
                      :href="modelsHref"
                      @click="openAI('models', $event)"
                    >
                      {{ bannerReadySwitchModel ? 'Other models' : 'Manage models' }}
                    </a>
                    <button
                      v-else
                      type="button"
                      :class="bannerReadySwitchModel ? 'k-btn k-btn--ghost k-btn--sm' : 'k-btn k-btn--primary k-btn--sm'"
                      @click="openAI('models')"
                    >
                      {{ bannerReadySwitchModel ? 'Other models' : 'Manage models' }}
                    </button>
                  </template>
                  <template v-else-if="blockedRecovery.kind === 'model-not-ready'">
                    <a
                      v-if="aiPageHref(api.ctx, blockedRecovery.settingsPath)"
                      :href="aiPageHref(api.ctx, blockedRecovery.settingsPath)"
                      class="k-btn k-btn--primary k-btn--sm"
                      @click="openAI(blockedRecovery.settingsPath, $event)"
                    >
                      Check model settings
                    </a>
                    <button
                      v-else
                      type="button"
                      class="k-btn k-btn--primary k-btn--sm"
                      @click="openAI(blockedRecovery.settingsPath)"
                    >
                      Check model settings
                    </button>
                    <button
                      v-if="blockedRecovery.alternateReadyModels[0]"
                      type="button"
                      class="k-btn k-btn--ghost k-btn--sm"
                      :disabled="modelSwitching"
                      @click="switchAgentModel(blockedRecovery.alternateReadyModels[0].name)"
                    >
                      Use {{ blockedRecovery.alternateReadyModels[0].name }}
                    </button>
                  </template>
                  <template v-else>
                    <a v-if="blockedRecovery.fix === 'models' && modelsHref" class="k-btn k-btn--primary k-btn--sm" :href="modelsHref" @click="openAI('models', $event)">{{ blockedRecovery.fixLabel }}</a>
                    <button v-else-if="blockedRecovery.fix === 'models'" type="button" class="k-btn k-btn--primary k-btn--sm" @click="openAI('models')">{{ blockedRecovery.fixLabel }}</button>
                    <button v-else type="button" class="k-btn k-btn--primary k-btn--sm" @click="openConfig">{{ blockedRecovery.fixLabel }}</button>
                  </template>
                </div>
                <p v-if="modelSwitchError" class="agents-blocked-banner__error" role="alert">{{ modelSwitchError }}</p>
              </div>
              <p
                v-else-if="agent && !agentReady && !showBlockedCard && !modelCatalogPending && (readiness.state === 'blocked' || !handoffOptimistic)"
                :id="domID('agents-composer-readiness')"
                class="agents-composer-readiness agents-composer-waiting"
                :class="{ 'is-blocked': readiness.state === 'blocked' }"
                role="status"
                aria-live="polite"
                data-agent-readiness
              >
                <TriangleAlert v-if="readiness.state === 'blocked'" :size="14" :stroke-width="1.75" aria-hidden="true" />
                <Loader2 v-else class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
                <span>{{ readiness.line }}</span>
                <a v-if="readiness.fix === 'models'" class="k-btn k-btn--text k-btn--sm" :href="modelsHref" @click="openAI('models', $event)">{{ readiness.fixLabel }}</a>
                <button v-else-if="readiness.fix === 'config'" type="button" class="k-btn k-btn--text k-btn--sm" @click="openConfig">{{ readiness.fixLabel }}</button>
              </p>
              <p v-if="effectiveSteerUnsupported" class="agents-composer-warning" role="status">
                <TriangleAlert :size="14" :stroke-width="1.75" aria-hidden="true" />
                <span>This harness turn cannot be steered. Stop it, or wait for it to finish.</span>
              </p>
              <ProviderUsageHint v-if="providerUsage" :usage="providerUsage.usage" :provider="providerUsage.provider" />
              <AIComposer
                :compact="compact"
                class="agents-composer-surface"
                :class="{ 'k-ai-composer--adaptive': !hasComposerActions }"
                :disabled="!sessionInputReady || !agentReady"
              >
                <template v-if="showEdgeWorkspaceTray || pendingAnnotations.drafts.length" #tray>
                  <div class="agents-composer-tray-row">
                    <EdgeWorkspaceTray
                      v-if="showEdgeWorkspaceTray"
                      :client="edgeWorkspaceClient"
                      :agent-name="name"
                      :catalog="edgeFolderCatalog"
                      :hosted-projects="projects"
                      :selected-hosted-project="pendingProject || ''"
                      :allow-hosted-project-switch="allowHostedProjectSwitch"
                      :can-create-hosted-project="projectsAvailable && allowHostedProjectSwitch"
                      :connect-edge-href="connectEdgeHref"
                      :connect-code-href="connectCodeHref"
                      :has-connected-edge="hasConnectedEdge"
                      :all-local-projects="workspaceLocalProjects"
                      :can-switch-agent="canSwitchAgent"
                      :model-value="pendingEdgeWorkspace"
                      :disabled="sending || composerHasActiveRun"
                      @update:model-value="updatePendingEdgeWorkspace"
                      @select-hosted-project="emit('select-pending-project', $event)"
                      @imported-hosted-project="emit('imported-project', $event)"
                      @select-local-project-on-edge="emit('select-local-project-on-edge', $event)"
                      @connect-edge="openConnectEdge"
                      @connect-code="openConnectCode"
                    />
                    <PreviewAnnotationsList
                      v-if="pendingAnnotations.drafts.length"
                      class="agents-composer-comments"
                      :drafts="pendingAnnotations.drafts"
                      :load-attachment="loadChatAttachment"
                      @remove="removeDraftAnnotation"
                    />
                  </div>
                </template>
                <template #editor>
                  <AgentRichComposer
                    ref="composer"
                    :api="api"
                    :agent="name"
                    :owner-key="composerOwnerKey"
                    :draft-storage-key="currentDraftKey"
                    :draft-scope-key="draftScope"
                    :model-value="draft"
                    :content-parts="contentParts"
                    :attachments-available="!attachmentsUnavailable"
                    :attachments-unavailable-reason="composerAttachmentsUnavailableReason"
                    :attachments-unavailable-label="composerAttachmentsUnavailableLabel"
                    :skills="enabledComposerSkills"
                    :selected-skills="selectedComposerSkills"
                    :commands="composerCommands"
                    :manage-skills-label="skillsAvailable && !compact ? 'Manage skills' : undefined"
                    :can-open-skill="true"
                    :active-run="composerSteerMode"
                    :submitting="sending && !handoffSending"
                    :placeholder="placeholder"
                    :disabled="!sessionInputReady || !agentReady || effectiveSteerUnsupported"
                    @update:model-value="onComposerDraftUpdate"
                    @update:content-parts="contentParts = $event"
                    @update:attachments-pending="attachmentsPending = $event"
                    @attachment-unavailable="toast('info', $event)"
                    @manage-skills="emit('open-skills')"
                    @open-skill="emit('open-skills', $event)"
                    @invoke-command="handleComposerInvokeCommand"
                    @submit="send"
                    @focusout="onComposerFocusOut"
                  >
                    <template v-if="hasComposerActions" #actions>
                      <template v-if="harnessBacked && !sideQuestion">
                        <template v-for="opt in acpToolbarOptions" :key="opt.id">
                          <button
                            v-if="opt.type === 'boolean'"
                            type="button"
                            class="agents-acp-opt-toggle"
                            :class="{ 'is-on': opt.currentValue === 'true' }"
                            :disabled="configOptionSaving || sending || composerHasActiveRun"
                            :aria-pressed="opt.currentValue === 'true'"
                            :title="opt.name || opt.id"
                            @click="setAcpConfigOption(opt.id, opt.currentValue === 'true' ? 'false' : 'true')"
                          >
                            {{ opt.name || opt.id }}
                          </button>
                          <ActionMenu
                            v-else-if="opt.options?.length"
                            class="agents-acp-opt-menu"
                            :label="configOptionDisplayValue(opt, opt.currentValue || opt.options[0].value)"
                            :items="configOptionMenuItems(opt)"
                            :disabled="configOptionSaving || sending || composerHasActiveRun"
                            :busy="configOptionSaving"
                            show-label
                            quiet
                            align="end"
                            @select="setAcpConfigOption(opt.id, $event)"
                          />
                        </template>
                      </template>
                      <slot name="composer-actions" />
                      <AIAgentModelMenu
                        v-if="showUnifiedModelMenu"
                        :agents="agentChoices"
                        :selected-agent="agentChoices?.length ? name : ''"
                        :agent-label="agentChoices?.length ? (agent?.spec.displayName?.trim() || name) : ''"
                        :can-switch-agent="Boolean(canSwitchAgent && agentChoices?.length)"
                        :models="menuModels"
                        :selected-model-i-d="selectedModelID"
                        :harness-label="harnessBacked ? harnessDisplayLabel : ''"
                        :configure-label="!compact ? 'Configure agent' : ''"
                        :selection-disabled="sending || composerSteerMode"
                        :selection-disabled-reason="composerSteerMode ? 'Locked while turn is running' : sending ? 'Sending message…' : ''"
                        :models-disabled="!sessionInputReady || !agentReady"
                        :saving="modelSaving"
                        :save-error="modelSaveError"
                        :provider-usage="providerUsageEntries"
                        :active-provider="activeProviderName"
                        :usage-refreshing="providerUsageRefreshing"
                        @select-agent="emit('select-agent', $event)"
                        @select-model="selectSessionModel"
                        @select-model-effort="selectModelAndEffort"
                        @configure="openConfig"
                        @retry="retryModelSave"
                        @refresh-usage="loadProviderUsage()"
                        @inspect-usage="refreshUsageForInspection"
                      />
                    </template>
                  </AgentRichComposer>
                  <span :id="domID('agents-composer-help')" class="sr-only">{{ composerHelp }}</span>
                </template>
                <template #primary>
                  <AIPrimaryAction
                    v-if="composerHasActiveRun && !composerHasContent"
                    class="agents-composer-primary agents-stop is-stop"
                    :state="primaryActionState"
                    :aria-label="composerStopping ? 'Stop requested' : 'Stop turn'"
                    :title="composerStopping ? 'Stopping…' : 'Stop turn'"
                    type="button"
                    :disabled="composerStopping"
                    @click="stopActiveRun"
                  />
                  <AIPrimaryAction
                    v-else
                    class="agents-composer-primary"
                    state="send"
                    type="submit"
                    :aria-label="waitingOnInteractiveQuestion ? 'Send' : waitingOnRunQuestion ? 'Answer' : composerSteerMode ? 'Steer' : 'Send'"
                    :title="waitingOnInteractiveQuestion ? 'Send (replaces open question)' : waitingOnRunQuestion ? 'Answer the question and resume run' : composerSteerMode ? 'Send to the running turn' : 'Send'"
                    :disabled="!sessionInputReady || !agentReady || !composerHasContent || attachmentsPending || sending || effectiveSteerUnsupported"
                  />
                </template>
                <template v-if="showBlockedCard && composerHasContent" #footer>
                  <span class="agents-composer-draft-cue" data-agent-draft-cue>Draft saved — ready once resolved</span>
                </template>
              </AIComposer>
            </form>
          </section>
        </div>
      </div>
    </AIConversationLayout>
  </div>
</template>

<style scoped>
.agents-chat-rename-error { color: var(--color-text-error); font-size: 12px; }
.agents-plan-dock { padding-block: 8px 0; }
.agents-plan-dock + .agents-composer { padding-top: 8px; }
.agents-acp-opt-toggle {
  display: inline-flex;
  align-items: center;
  height: 28px;
  padding: 0 8px;
  border: 1px solid var(--color-border-subtle, rgba(255, 255, 255, 0.1));
  border-radius: 4px;
  background: var(--color-surface-raised, rgba(255, 255, 255, 0.04));
  color: var(--color-text-secondary, #a7a9c2);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  line-height: 1;
  cursor: pointer;
}
.agents-acp-opt-toggle.is-on {
  border-color: color-mix(in srgb, var(--color-accent, #8b6bff) 36%, transparent);
  background: var(--color-accent-subtle, rgba(139, 107, 255, 0.14));
  color: var(--color-accent-ink, #c2b2ff);
}
.agents-acp-opt-toggle:disabled {
  opacity: 0.4;
  cursor: not-allowed;
}
.agents-acp-opt-toggle:focus-visible {
  outline: 2px solid var(--color-accent, #8b6bff);
  outline-offset: 2px;
}
@media (pointer: coarse) {
  .agents-acp-opt-toggle {
    height: auto;
    min-height: 44px;
    padding: 0 10px;
  }
}
.agents-load-earlier { display: flex; flex-direction: column; align-items: center; gap: 4px; padding-block: 4px 8px; }
</style>
