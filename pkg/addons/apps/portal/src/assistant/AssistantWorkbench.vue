<script setup lang="ts">
// The project assistant: App Studio's conversation pane (v1 App.vue's thread
// rail, transcript and composer dock), on the shared engine's session
// journal. README.md in this directory has the contract with the shell.
import { computed, nextTick, onBeforeUnmount, onMounted, provide, ref, shallowRef, useId, watch } from 'vue'
import { ArrowRight, Check, History, Lightbulb, Loader2, RotateCcw, TriangleAlert } from 'lucide-vue-next'
import AIAttachmentReceipts from '@portal/agentkit/AIAttachmentReceipts.vue'
import AIComposer from '@portal/agentkit/AIComposer.vue'
import AIConversationComposer, { type AgentKitAttachmentTransport } from '@portal/agentkit/AIConversationComposer.vue'
import AIConversationLayout from '@portal/agentkit/AIConversationLayout.vue'
import AIConversationRail from '@portal/agentkit/AIConversationRail.vue'
import AIConversationRenameDialog from '@portal/agentkit/AIConversationRenameDialog.vue'
import AIConversationStatus from '@portal/agentkit/AIConversationStatus.vue'
import AIConversationTurn from '@portal/agentkit/AIConversationTurn.vue'
import AIModelReasoningPicker from '@portal/agentkit/AIModelReasoningPicker.vue'
import AIPlanDisclosure from '@portal/agentkit/AIPlanDisclosure.vue'
import AIPrimaryAction from '@portal/agentkit/AIPrimaryAction.vue'
import AITimestamp from '@portal/agentkit/AITimestamp.vue'
import AITranscript from '@portal/agentkit/AITranscript.vue'
import AITurnProgress from '@portal/agentkit/AITurnProgress.vue'
import type { AIConversationItem } from '@portal/agentkit/ai'
import type { AgentKitAttachmentReceipt, AgentKitComposerPart, AgentKitComposerState, AgentKitSkill, AgentKitSlashCommand } from '@portal/agentkit/composer'
import { formatAIMessageAuthor, formatAIWorkedDuration, optimisticAIMessageActor } from '@portal/agentkit/conversation'
import { readAssistantThreadPins, removeAssistantThreadPin, toggleAssistantThreadPin } from '@portal/agentkit/threadPins'
import { isValidTimestamp } from '@portal/agentkit/timestamp'
import { useTurnWorkDuration } from '@portal/agentkit/turn-work-duration'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { addonPageHref, errorMessage, followAddonLink, ProjectAPIRequestError } from '../api/client'
import { heldMessageDue, initialMessageStep, isNotReadyAnswer, MAX_HELD_REFUSALS, notReadyText, type ProjectReadiness } from '../projectReadiness'
import ApprovalModePicker from './ApprovalModePicker.vue'
import AssistantAnnotations from './AssistantAnnotations.vue'
import { annotationKey, capturesPending, projectAnnotations, removeAnnotation, setProjectAnnotations, turnInput, type AnnotationState, type PreviewAnnotation } from '../annotations'
import AssistantTrace from './AssistantTrace.vue'
import AssistantMessageQueue from './AssistantMessageQueue.vue'
import { agentKitReceipt, ATTACHMENT_LOADER, isAttachmentReceipt, receiptsOf } from './attachments'
import ReviewRequest from './ReviewRequest.vue'
import AssistantReply from './AssistantReply.vue'
import { citedObjectsFromItems, indexCitedObjects, type RenderResourceCitationsOptions } from '@portal/agentkit/resourceCitations'
import { useResourceRouteCatalog } from '@portal/agentkit/useResourceRouteCatalog'
import { createAssistantClient, newClientID, type AssistantClient } from './client'
import { followSession, loadWithRetry, type FollowStatus } from './follow'
import { renderUserText } from './markdown'
import {
  activePlan, activeTurn, applyHistoryPage, applySnapshot, applyTurn, canContinue, changedPaths, emptyState, latestTurn, mergeOptimistic,
  oldestItemSeq, pendingRequests, pendingRequestView, project as projectState, settledOptimistic, workingLabel, type AssistantState,
  type OptimisticMessage,
} from './reducer'
import {
  ASSISTANT_MESSAGE_QUEUE_MAX_CONTENT_LENGTH, ASSISTANT_MESSAGE_QUEUE_MAX_ITEMS, readQueueingEnabled, writeQueueingEnabled,
  type QueuedAssistantMessage,
} from './queue'
import type { ApprovalMode, AssistantContext, AttachmentReceipt, Item, ModelObject, PendingRequest, ResponseMode, Session, SessionEvent, TurnStatus, Usage, ViewMessage } from './types'

const props = defineProps<{
  // project is the Project's name.
  project: string
  ctx: AssistantContext | null
  // initialMessage is sent once, as the first turn of a new thread, when the
  // workbench is ready: the request a project was created from (v1's).
  initialMessage?: string
  // readiness is the Project's (projectReadiness.ts), as the shell follows
  // it: the composer, the model picker and the initial message wait for it.
  // Without it the workbench takes the project as ready.
  readiness?: ProjectReadiness
  // projectModel is the Model the controller assigned the project
  // (status.model): what a thread with no model of its own runs on.
  projectModel?: string
}>()

const emit = defineEmits<{
  // not-ready: a turn was refused as not ready (409); the shell follows the
  // Project again and the message is the readiness line meanwhile.
  'not-ready': [message: string]
  // open-settings: the person asked to change the project's model.
  'open-settings': []
  // file-changed: a turn changed these working-copy paths (a settled file
  // tool call whose mutation changed something), seen live.
  'file-changed': [paths: string[]]
  // open-file: the person asked to see a file an action touched.
  'open-file': [path: string]
  // open-preview: the person asked to see the development preview.
  'open-preview': []
  // initial-message: the workbench took initialMessage (sent it, or put it
  // in the composer when it could not), so the shell drops it.
  'initial-message': []
}>()

const overlayID = `apps-assistant-overlay-${useId().replace(/[^a-zA-Z0-9_-]/g, '')}`
const overlayTarget = `#${overlayID}`
// The overlay root is this component's own element, so what teleports into
// it renders once it is in the document.
const overlayReady = ref(false)
onMounted(() => { overlayReady.value = true })

// The console pushes a new context object on every navigation and theme
// change; the client reads the current one on each call, and is rebuilt only
// for another workspace or project.
const liveCtx = new Proxy({} as AssistantContext, { get: (_target, key) => (props.ctx as unknown as Record<PropertyKey, unknown> | null)?.[key] })
const clientKey = computed(() => props.ctx?.cluster && typeof props.ctx.fetch === 'function' && props.project ? `${props.ctx.cluster}/${props.project}` : '')
const client = shallowRef<AssistantClient | null>(null)
const userScope = computed(() => props.ctx?.user?.id || props.ctx?.user?.email || 'anon')
const scopeKey = computed(() => `${props.ctx?.cluster ?? ''}/${userScope.value}/${props.project}`)
const threadRailRef = ref<InstanceType<typeof AIConversationRail> | null>(null)

// ---- sessions (the thread rail) ----------------------------------------------

const sessions = ref<Session[]>([])
const sessionsLoading = ref(false)
const activeSessionID = ref('')
const selectingThreadID = ref('')
const threadActioningID = ref('')
const threadMutationBusy = ref(false)
const threadError = ref('')
const pinnedThreadIDs = ref<string[]>([])
const renameTarget = ref<Session | null>(null)
const renameBusy = ref(false)
const renameError = ref('')

function isTurnSpinning(status?: TurnStatus): boolean {
  return status === 'queued' || status === 'running'
}

const activeSession = computed(() => sessions.value.find(session => session.id === activeSessionID.value))
const threads = computed<AIConversationItem[]>(() => [...sessions.value]
  .sort((a, b) => (b.updatedAt || '').localeCompare(a.updatedAt || ''))
  .map(session => ({
    id: session.id,
    title: session.title?.trim() || 'New thread',
    createdAt: session.createdAt,
    updatedAt: session.updatedAt,
    status: (session.id === assistant.value?.sessionID
      ? isTurnSpinning(activeTurnNow.value?.status)
      : isTurnSpinning(session.activeTurnStatus))
      ? 'active'
      : 'idle',
  })))

function focusKey(): string {
  return `railgrid:apps:assistant-focus:v1:${scopeKey.value}`
}
function readFocus(): string {
  try { return globalThis.sessionStorage?.getItem(focusKey()) ?? '' } catch { return '' }
}
function writeFocus(id: string): void {
  try {
    if (id) globalThis.sessionStorage?.setItem(focusKey(), id)
    else globalThis.sessionStorage?.removeItem(focusKey())
  } catch { /* storage blocked */ }
}

const sessionsLoaded = ref(false)

async function loadSessions(): Promise<void> {
  const api = client.value
  if (!api) return
  sessionsLoading.value = true
  threadError.value = ''
  try {
    const out: Session[] = []
    let cursor: string | undefined
    for (let page = 0; page < 20; page++) {
      const result = await api.listSessions({ limit: 100, continue: cursor })
      out.push(...result.items)
      cursor = result.continue
      if (!cursor) break
    }
    if (client.value !== api) return
    sessions.value = out
    pinnedThreadIDs.value = readAssistantThreadPins(scopeKey.value, out.map(s => s.id))
    const remembered = readFocus()
    const next = out.find(s => s.id === activeSessionID.value)?.id
      || out.find(s => s.id === remembered)?.id
      || [...out].sort((a, b) => (b.updatedAt || '').localeCompare(a.updatedAt || ''))[0]?.id
      || ''
    if (next !== activeSessionID.value || !assistant.value) selectSession(next)
  } catch (err) {
    threadError.value = `Could not load threads: ${errorMessage(err)}`
  } finally {
    sessionsLoading.value = false
    if (client.value === api) sessionsLoaded.value = true
  }
}

function selectSession(id: string): void {
  const prev = activeSessionID.value
  if (prev !== id) {
    saveThreadDraft(prev)
    expandedTurns.value = new Set()
  }
  activeSessionID.value = id
  writeFocus(id)
  if (prev !== id) restoreThreadDraft(id)
  openSession(id)
}

function selectThread(id: string): void {
  if (id === activeSessionID.value) return
  selectingThreadID.value = id
  selectSession(id)
}

// createThread opens a new, empty thread: the session is created with its
// first message, as v1 created a thread on its first send.
function createThread(): void {
  selectSession('')
  void nextTick(() => composerRef.value?.focus())
}

function upsertSession(session: Session): void {
  const index = sessions.value.findIndex(s => s.id === session.id)
  if (index < 0) sessions.value = [session, ...sessions.value]
  else sessions.value = sessions.value.map(s => s.id === session.id ? { ...s, ...session } : s)
}

function renameThread(id: string): void {
  renameError.value = ''
  renameTarget.value = sessions.value.find(s => s.id === id) ?? null
}

async function saveRename(title: string): Promise<void> {
  const api = client.value
  const target = renameTarget.value
  if (!api || !target) return
  const targetID = target.id
  renameBusy.value = true
  renameError.value = ''
  try {
    upsertSession(await api.renameSession(targetID, title))
    renameTarget.value = null
    void nextTick(() => threadRailRef.value?.focusThread?.(targetID))
  } catch (err) {
    renameError.value = errorMessage(err)
  } finally {
    renameBusy.value = false
  }
}

function closeRenameDialog(): void {
  const targetID = renameTarget.value?.id
  renameTarget.value = null
  if (targetID) void nextTick(() => threadRailRef.value?.focusThread?.(targetID))
}

async function archiveThread(id: string): Promise<void> {
  const api = client.value
  if (!api) return
  threadActioningID.value = id
  threadMutationBusy.value = true
  threadError.value = ''
  try {
    await api.archiveSession(id)
    deleteThreadDraft(id)
    dropSession(id)
    toast('ok', 'Thread archived.')
    void nextTick(() => {
      if (activeSessionID.value) threadRailRef.value?.focusThread?.(activeSessionID.value)
    })
  } catch (err) {
    threadError.value = `Could not archive the thread: ${errorMessage(err)}`
    void nextTick(() => threadRailRef.value?.focusThread?.(id))
  } finally {
    threadActioningID.value = ''
    threadMutationBusy.value = false
  }
}

async function discardThread(id: string): Promise<void> {
  const api = client.value
  if (!api) return
  const session = sessions.value.find(s => s.id === id)
  const ok = await confirmDialog({
    title: 'Discard thread?',
    message: `“${session?.title?.trim() || 'New thread'}” and its conversation are deleted. This cannot be undone.`,
    confirmLabel: 'Discard',
    danger: true,
  })
  if (!ok) return
  threadActioningID.value = id
  threadMutationBusy.value = true
  threadError.value = ''
  try {
    await api.discardSession(id)
    deleteThreadDraft(id)
    dropSession(id)
    toast('ok', 'Thread discarded.')
    void nextTick(() => {
      if (activeSessionID.value) threadRailRef.value?.focusThread?.(activeSessionID.value)
    })
  } catch (err) {
    threadError.value = `Could not discard the thread: ${errorMessage(err)}`
    void nextTick(() => threadRailRef.value?.focusThread?.(id))
  } finally {
    threadActioningID.value = ''
    threadMutationBusy.value = false
  }
}

function dropSession(id: string): void {
  sessions.value = sessions.value.filter(s => s.id !== id)
  removeAssistantThreadPin(scopeKey.value, id)
  pinnedThreadIDs.value = pinnedThreadIDs.value.filter(pin => pin !== id)
  if (activeSessionID.value === id) {
    const next = [...sessions.value].sort((a, b) => (b.updatedAt || '').localeCompare(a.updatedAt || ''))[0]?.id ?? ''
    selectSession(next)
  }
}

function togglePin(id: string): void {
  pinnedThreadIDs.value = toggleAssistantThreadPin(scopeKey.value, id, pinnedThreadIDs.value)
}

// ---- the open session's journal ---------------------------------------------

const assistant = shallowRef<AssistantState | null>(null)
// Resource citations resolve against the objects this conversation's tool
// calls read (their items' sources) and the add-ons' resource routes, which
// the console hands over: rendering reads nothing.
const routeCatalog = useResourceRouteCatalog(() => props.ctx)
const resourceCitations = computed<RenderResourceCitationsOptions | undefined>(() => {
  version.value
  const ctx = props.ctx
  if (!ctx) return undefined
  return {
    index: indexCitedObjects(assistant.value ? citedObjectsFromItems(assistant.value.items.values()) : []),
    catalog: routeCatalog.value,
    ctx,
  }
})
const version = ref(0)
const followStatus = ref<FollowStatus>('closed')
const loadError = ref('')
const optimistic = ref<OptimisticMessage[]>([])
// openedAtSeq is how far the journal went when the session was opened:
// events past it are live, the ones before a replay.
const SNAPSHOT_LIMIT = 1000
let openedAtSeq = 0
let follow: AbortController | null = null
let earlierController: AbortController | null = null
const sessionHydrated = ref(false)
const openTargetSeq = ref(0)
const hasEarlierMessages = ref(false)
const loadingEarlier = ref(false)
const earlierError = ref('')

const isFatalStreamError = (error: unknown): boolean =>
  error instanceof ProjectAPIRequestError && (error.status === 404 || error.status === 403 || error.status === 400)

function closeFollow(): void {
  follow?.abort()
  follow = null
  earlierController?.abort()
  earlierController = null
  loadingEarlier.value = false
}

function clearTransientSessionState(): void {
  optimistic.value = []
  loadError.value = ''
  earlierError.value = ''
  hasEarlierMessages.value = false
  loadingEarlier.value = false
  requestError.value = ''
  requestAnswers.value = {}
  stopRequested.value = false
  stopError.value = ''
  queue.value = []
}

function startFollow(api: AssistantClient, id: string, state: AssistantState, controller: AbortController): void {
  void followSession({
    state,
    open: (after, signal, onOpen) => watchLive(api.events(id, after, signal, onOpen), state),
    onChange: () => {
      if (follow === controller) version.value++
    },
    onStatus: (status, error) => {
      if (follow !== controller) return
      followStatus.value = status
      if (status === 'live') loadError.value = ''
      else if (status === 'closed' || !sessionHydrated.value) {
        if (error) loadError.value = errorMessage(error)
      }
    },
    fatal: isFatalStreamError,
  }, controller.signal)
}

async function loadEarlierMessages(): Promise<void> {
  const api = client.value
  const state = assistant.value
  const sid = state?.sessionID
  if (!api || !state || !sid || sid !== activeSessionID.value || loadingEarlier.value || !hasEarlierMessages.value) return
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
    const page = await api.snapshot(sid, { before, limit: SNAPSHOT_LIMIT, signal: controller.signal })
    if (earlierController !== controller || assistant.value !== state || activeSessionID.value !== sid) return
    const el = messagesRef.value
    const prevHeight = el?.scrollHeight ?? 0
    const prevTop = el?.scrollTop ?? 0
    stickToBottom = false
    applyHistoryPage(state, page)
    const nextOldest = oldestItemSeq(state)
    hasEarlierMessages.value = page.items.length >= SNAPSHOT_LIMIT && nextOldest > 1 && nextOldest < before
    version.value++
    await nextTick()
    if (el && messagesRef.value === el && assistant.value === state) {
      el.scrollTop = prevTop + (el.scrollHeight - prevHeight)
    }
  } catch (err) {
    if (earlierController !== controller || controller.signal.aborted || assistant.value !== state) return
    earlierError.value = `Could not load earlier messages: ${errorMessage(err)}`
  } finally {
    if (earlierController === controller) {
      earlierController = null
      loadingEarlier.value = false
    }
  }
}

function openSession(id: string): void {
  closeFollow()
  sessionHydrated.value = false
  openTargetSeq.value = 0
  loadError.value = ''
  if (!id) {
    selectingThreadID.value = ''
    clearTransientSessionState()
    assistant.value = null
    followStatus.value = 'closed'
    version.value++
    approvalMode.value = draftApprovalMode.value
    return
  }
  const api = client.value
  if (!api) {
    selectingThreadID.value = ''
    return
  }
  const controller = new AbortController()
  follow = controller
  // When starting from empty (or a new thread created on first send), create
  // the session state synchronously so concurrent startTurn writes attach to it.
  // When switching between existing threads, keep the previous thread mounted
  // until the snapshot lands to avoid blank/flicker frames.
  const keepPreviousVisible = Boolean(assistant.value && assistant.value.sessionID !== id)
  let eagerState: AssistantState | null = null
  if (!keepPreviousVisible) {
    clearTransientSessionState()
    eagerState = emptyState(id)
    assistant.value = eagerState
    version.value++
  }
  void loadApprovalMode(id)
  void loadWithRetry({
    load: signal => api.snapshot(id, { limit: SNAPSHOT_LIMIT, signal }),
    fatal: isFatalStreamError,
    onStatus: (status, error) => {
      if (follow !== controller) return
      followStatus.value = status
      if (error && (status === 'reconnecting' || status === 'closed')) {
        if (!eagerState && assistant.value?.sessionID !== id) {
          clearTransientSessionState()
          assistant.value = emptyState(id)
          version.value++
        }
        loadError.value = errorMessage(error)
      }
    },
  }, controller.signal).then(
    snapshot => {
      if (follow !== controller) return
      loadError.value = ''
      const state = eagerState && assistant.value === eagerState ? eagerState : emptyState(id)
      if (!eagerState || assistant.value !== eagerState) {
        clearTransientSessionState()
      }
      applySnapshot(state, snapshot)
      const oldest = oldestItemSeq(state)
      hasEarlierMessages.value = snapshot.items.length >= SNAPSHOT_LIMIT && oldest > 1
      if (snapshot.session?.id) {
        upsertSession({
          ...snapshot.session,
          activeTurnID: snapshot.session.activeTurnID || undefined,
          activeTurnStatus: snapshot.session.activeTurnStatus || undefined,
        })
      }
      openedAtSeq = snapshot.eventSeq
      openTargetSeq.value = snapshot.eventSeq
      assistant.value = state
      sessionHydrated.value = true
      version.value++
      startFollow(api, id, state, controller)
    },
    error => {
      if (follow !== controller || controller.signal.aborted) return
      if (!eagerState && assistant.value?.sessionID !== id) {
        clearTransientSessionState()
        assistant.value = emptyState(id)
      }
      loadError.value = errorMessage(error)
      followStatus.value = 'closed'
      version.value++
    },
  )
}

// watchLive passes the journal through, telling the shell about working-copy
// changes as they happen (not the ones a replay brings back).
async function* watchLive(events: AsyncIterable<SessionEvent>, state: AssistantState): AsyncGenerator<SessionEvent> {
  for await (const event of events) {
    if (event.type === 'item.completed' && event.seq > Math.max(openedAtSeq, state.lastSeq)) {
      const data = event.data as { item?: Item } | undefined
      const paths = data?.item ? changedPaths(data.item) : []
      if (paths.length) emit('file-changed', paths)
    }
    // A replayed session event is older than the listed session.
    if ((event.type === 'session.updated' || event.type === 'session.created') && event.seq > openedAtSeq) {
      const session = (event.data as { session?: Session } | undefined)?.session
      if (session?.id) upsertSession(session)
    }
    yield event
  }
}

const messages = computed<ViewMessage[]>(() => {
  version.value
  const state = assistant.value
  const projected = state ? projectState(state) : []
  return mergeOptimistic(projected, optimistic.value)
})
watch(messages, value => {
  const settled = settledOptimistic(value, optimistic.value)
  if (settled.length !== optimistic.value.length) optimistic.value = settled
})

const loaded = computed(() => {
  version.value
  if (!activeSessionID.value) return true
  const state = assistant.value
  if (!state || state.sessionID !== activeSessionID.value) return false
  if (sessionHydrated.value) return true
  return followStatus.value === 'live' && (openTargetSeq.value === 0 || state.lastSeq >= openTargetSeq.value)
})
const showTranscriptLoading = computed(() => !loaded.value && !loadError.value && (!assistant.value || assistant.value.sessionID === activeSessionID.value))
watch([loaded, activeSessionID, loadError], ([isLoaded, currentID, err]) => {
  if (!selectingThreadID.value) return
  if (isLoaded || currentID !== selectingThreadID.value || err) {
    selectingThreadID.value = ''
  }
})

const activeTurnNow = computed(() => { version.value; return assistant.value ? activeTurn(assistant.value) : undefined })
const continuable = computed(() => { version.value; return assistant.value ? canContinue(assistant.value) : undefined })
const plan = computed(() => { version.value; return assistant.value ? activePlan(assistant.value) : undefined })
const pending = computed<PendingRequest | undefined>(() => {
  version.value
  const first = assistant.value ? pendingRequests(assistant.value)[0] : undefined
  return first ? pendingRequestView(first) : undefined
})
const messageStreaming = computed(() => !!activeTurnNow.value)
const stopping = computed(() => stopRequested.value || Boolean(activeTurnNow.value?.cancelRequested))
const conversationWorkingLabel = computed(() => workingLabel(activeTurnNow.value, {
  stopping: stopping.value,
  reconnecting: followStatus.value === 'reconnecting',
  waitingOn: pending.value ? (pending.value.kind === 'permission' ? 'approval' : 'input') : undefined,
}))

// When a turn ends the queue sends its next message, and a stop is done.
watch(() => activeTurnNow.value?.id, (now, before) => {
  if (now) return
  stopRequested.value = false
  if (before && queue.value.length && !sending.value) void sendQueued()
})
watch([() => assistant.value?.sessionID ?? '', sessionHydrated, () => activeTurnNow.value?.id ?? '', () => activeTurnNow.value?.status ?? ''], ([id, hydrated, turnID, status]) => {
  if (!id || id !== activeSessionID.value || !hydrated) return
  const idx = sessions.value.findIndex(s => s.id === id)
  if (idx < 0) return
  const current = sessions.value[idx]
  const nextID = turnID || undefined
  const nextStatus = (status || undefined) as TurnStatus | undefined
  if (current.activeTurnID === nextID && current.activeTurnStatus === nextStatus) return
  sessions.value = sessions.value.map((item, i) => i === idx ? { ...item, activeTurnID: nextID, activeTurnStatus: nextStatus } : item)
})

// ---- scrolling ------------------------------------------------------------------

const messagesRef = ref<HTMLElement | null>(null)
let stickToBottom = true
function onScroll(): void {
  const el = messagesRef.value
  if (el) stickToBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 96
}
watch([messages, () => pending.value?.requestID], () => {
  if (!stickToBottom) return
  void nextTick(() => {
    const el = messagesRef.value
    if (el) el.scrollTop = el.scrollHeight
  })
}, { flush: 'post' })
watch(activeSessionID, () => { stickToBottom = true })

// ---- models, skills, approval mode -----------------------------------------------

const models = ref<ModelObject[]>([])
const defaultModel = ref('')
const draftModel = ref('')
const modelSaving = ref(false)
const modelError = ref('')
const skills = ref<AgentKitSkill[]>([])
const modelsLoaded = ref(false)

// The project's own model (status.model) is the default a thread runs on;
// the Studio's default stands in only where the shell names none.
const projectDefaultModel = computed(() => props.projectModel?.trim() || defaultModel.value)
const pickerModels = computed(() => models.value.map(model => ({
  id: model.metadata.name,
  name: model.spec?.displayName?.trim() || model.metadata.name,
  model: model.spec?.model || model.metadata.name,
  default: model.metadata.name === projectDefaultModel.value,
})))
const selectedModelID = computed(() => (activeSessionID.value ? activeSession.value?.model : draftModel.value) || projectDefaultModel.value)
const modelConfigured = computed(() => !!selectedModelID.value)

// ---- readiness ------------------------------------------------------------------------

const readiness = computed<ProjectReadiness>(() => props.readiness ?? { ready: true, state: 'ready', line: '' })
const projectReady = computed(() => readiness.value.ready)
const modelsHref = computed(() => addonPageHref(props.ctx, 'ai', 'models'))

async function loadModels(): Promise<void> {
  const api = client.value
  if (!api) return
  const [list, fallback, skillList] = await Promise.allSettled([api.models(), api.defaultModel(), api.skills()])
  if (client.value !== api) return
  if (list.status === 'fulfilled') models.value = list.value
  if (fallback.status === 'fulfilled') defaultModel.value = fallback.value
  skills.value = skillList.status === 'fulfilled' ? skillList.value : []
  if (pendingDraftSkillIDs.length) {
    const resolved = skills.value.filter(skill => pendingDraftSkillIDs.includes(skill.id))
    selectedSkills.value = resolved
    pendingDraftSkillIDs = []
    if (resolved.length) {
      const nonSkillParts = composerParts.value.filter(part => part.type !== 'skill')
      composerParts.value = [...nonSkillParts, ...resolved.map(skill => ({ type: 'skill' as const, skillID: skill.id }))]
    }
  }
  modelsLoaded.value = true
}

async function selectModel(id: string): Promise<void> {
  modelError.value = ''
  if (!activeSessionID.value) {
    draftModel.value = id
    return
  }
  const api = client.value
  if (!api) return
  modelSaving.value = true
  try {
    upsertSession(await api.setSessionModel(activeSessionID.value, id))
  } catch (err) {
    modelError.value = `Could not change the model: ${errorMessage(err)}`
  } finally {
    modelSaving.value = false
  }
}

const approvalMode = ref<ApprovalMode>('on_request')
const draftApprovalMode = ref<ApprovalMode>('on_request')
const approvalModeLoading = ref(false)
const approvalModeSaving = ref(false)
const approvalModeError = ref('')

async function loadApprovalMode(id: string): Promise<void> {
  const api = client.value
  if (!api) return
  const fromList = sessions.value.find(s => s.id === id)?.settings?.approvalMode
  if (fromList) approvalMode.value = fromList
  approvalModeLoading.value = true
  approvalModeError.value = ''
  try {
    const mode = await api.approvalMode(id)
    if (activeSessionID.value === id) approvalMode.value = mode
  } catch (err) {
    if (activeSessionID.value === id) approvalModeError.value = `Could not load the approval mode: ${errorMessage(err)}`
  } finally {
    approvalModeLoading.value = false
  }
}

async function selectApprovalMode(mode: ApprovalMode): Promise<void> {
  approvalModeError.value = ''
  if (!activeSessionID.value) {
    draftApprovalMode.value = mode
    approvalMode.value = mode
    return
  }
  const api = client.value
  if (!api) return
  const id = activeSessionID.value
  const previous = approvalMode.value
  approvalMode.value = mode
  approvalModeSaving.value = true
  try {
    const saved = await api.setApprovalMode(id, mode)
    if (activeSessionID.value === id) approvalMode.value = saved
  } catch (err) {
    if (activeSessionID.value === id) {
      approvalMode.value = previous
      approvalModeError.value = `Could not save the approval mode: ${errorMessage(err)}`
    }
  } finally {
    approvalModeSaving.value = false
  }
}

// ---- the composer -----------------------------------------------------------------

const composerRef = ref<InstanceType<typeof AIConversationComposer> | null>(null)
const prompt = ref('')
const composerParts = ref<AgentKitComposerPart[]>([])
const selectedSkills = ref<AgentKitSkill[]>([])
const responseMode = ref<ResponseMode>('default')
const sending = ref(false)
const composerError = ref('')
const stopRequested = ref(false)
const stopError = ref('')
const continueBusy = ref(false)

interface ThreadDraft {
  prompt: string
  selectedSkillIDs: string[]
  responseMode: ResponseMode
}

const threadDrafts = new Map<string, ThreadDraft>()
let pendingDraftSkillIDs: string[] = []
let restoringDraft = false

function draftKey(sessionID: string): string {
  return `railgrid:apps:assistant-draft:v1:${scopeKey.value}:${sessionID || 'new'}`
}

function readThreadDraft(sessionID: string): ThreadDraft | null {
  const key = draftKey(sessionID)
  const cached = threadDrafts.get(key)
  if (cached) return cached
  try {
    const raw = globalThis.sessionStorage?.getItem(key)
    if (!raw) return null
    const parsed = JSON.parse(raw) as Partial<ThreadDraft>
    const mode: ResponseMode = parsed.responseMode === 'plan' || parsed.responseMode === 'review' ? parsed.responseMode : 'default'
    const draft: ThreadDraft = {
      prompt: typeof parsed.prompt === 'string' ? parsed.prompt : '',
      selectedSkillIDs: Array.isArray(parsed.selectedSkillIDs) ? parsed.selectedSkillIDs.filter((id): id is string => typeof id === 'string') : [],
      responseMode: mode,
    }
    threadDrafts.set(key, draft)
    return draft
  } catch {
    return null
  }
}

function deleteThreadDraft(sessionID: string): void {
  const key = draftKey(sessionID)
  threadDrafts.delete(key)
  try { globalThis.sessionStorage?.removeItem(key) } catch { /* storage blocked */ }
}

function saveThreadDraft(sessionID: string): void {
  const skillIDs = pendingDraftSkillIDs.length ? [...pendingDraftSkillIDs] : selectedSkills.value.map(skill => skill.id)
  if (!prompt.value && !skillIDs.length && responseMode.value === 'default') {
    deleteThreadDraft(sessionID)
    return
  }
  const key = draftKey(sessionID)
  const draft: ThreadDraft = { prompt: prompt.value, selectedSkillIDs: skillIDs, responseMode: responseMode.value }
  threadDrafts.set(key, draft)
  try { globalThis.sessionStorage?.setItem(key, JSON.stringify(draft)) } catch { /* storage blocked */ }
}

function restoreThreadDraft(sessionID: string): void {
  restoringDraft = true
  try {
    const draft = readThreadDraft(sessionID)
    const nextPrompt = draft?.prompt ?? ''
    prompt.value = nextPrompt
    responseMode.value = draft?.responseMode ?? 'default'
    const skillIDs = draft?.selectedSkillIDs ?? []
    let resolvedSkills: AgentKitSkill[] = []
    if (skillIDs.length && skills.value.length) {
      resolvedSkills = skills.value.filter(skill => skillIDs.includes(skill.id))
      selectedSkills.value = resolvedSkills
      pendingDraftSkillIDs = []
    } else {
      selectedSkills.value = []
      pendingDraftSkillIDs = [...skillIDs]
    }
    const attachmentParts = composerParts.value.filter(part => part.type === 'attachment')
    const textParts: AgentKitComposerPart[] = nextPrompt ? [{ type: 'text', text: nextPrompt }] : []
    const skillParts: AgentKitComposerPart[] = resolvedSkills.map(skill => ({ type: 'skill', skillID: skill.id }))
    composerParts.value = [...textParts, ...skillParts, ...attachmentParts]
  } finally {
    void nextTick(() => { restoringDraft = false })
  }
}

watch([prompt, () => selectedSkills.value.map(skill => skill.id).join(','), responseMode], () => {
  if (restoringDraft) return
  saveThreadDraft(activeSessionID.value)
})

const commands: AgentKitSlashCommand[] = [
  { id: 'skill', label: 'Skill', description: 'Attach a project skill to this turn' },
  { id: 'plan', label: 'Plan', description: 'Plan without changing the project' },
  { id: 'review', label: 'Review', description: 'Review the current workspace' },
  { id: 'default', label: 'Default', description: 'Use the standard response mode' },
]

// ---- attachments (v1's composer attachments) ---------------------------------------
//
// A file picked, pasted or dropped is uploaded at once as a draft of the
// project (the attachments verb); a message carries the ready ones by id,
// and a sent one stays with its session. The drafts belong to the project,
// not a thread, so they survive a thread switch and the thread a first
// message creates.

const attachmentsPending = ref(false)
// receipts are the viewer's uploads to the project, by id: what a sent
// message shows of the files it carried.
const receipts = ref(new Map<string, AttachmentReceipt>())
const attachmentDraftScope = computed(() => `apps-assistant:${scopeKey.value}`)

// The files a sent message carried arrive with their receipts, after the
// message: they grow it, so the transcript follows them down.
watch(receipts, () => {
  if (!stickToBottom) return
  void nextTick(() => {
    const el = messagesRef.value
    if (el) el.scrollTop = el.scrollHeight
  })
}, { flush: 'post' })

function rememberReceipts(list: readonly AttachmentReceipt[]): void {
  if (!list.length) return
  const next = new Map(receipts.value)
  for (const receipt of list) next.set(receipt.id, receipt)
  receipts.value = next
}

async function loadReceipts(): Promise<void> {
  const api = client.value
  if (!api) return
  try {
    const list = await api.listAttachments()
    if (client.value !== api) return
    rememberReceipts(list)
    // Drafts no message took come back to an empty composer: an upload
    // outlives a reload for the day the server keeps it.
    const drafts = list.filter(receipt => receipt.draft)
    if (drafts.length && !prompt.value && composerParts.value.length === 0) {
      composerParts.value = drafts.slice(0, 8).map(receipt => ({ type: 'attachment' as const, attachment: agentKitReceipt(receipt) }))
    }
  } catch {
    // The messages show their text; the files are shown once a list loads.
  }
}

const attachmentTransport = computed<AgentKitAttachmentTransport | null>(() => {
  const api = client.value
  if (!api) return null
  return {
    upload: async (file, signal, clientID) => {
      const receipt = await api.uploadAttachment(file, signal, clientID)
      if (!isAttachmentReceipt(receipt)) throw new Error('The upload answered no receipt.')
      rememberReceipts([receipt])
      return receipt
    },
    delete: id => api.deleteAttachment(id),
    isNotFoundError: error => error instanceof ProjectAPIRequestError && error.status === 404,
  }
})

function composerAttachments(): AgentKitAttachmentReceipt[] {
  return composerParts.value
    .filter((part): part is Extract<AgentKitComposerPart, { type: 'attachment' }> => part.type === 'attachment')
    .map(part => part.attachment)
}

function messageAttachments(message: ViewMessage): AgentKitAttachmentReceipt[] {
  return receiptsOf(message.attachments, receipts.value)
}

const loadAttachment = (id: string, signal: AbortSignal): Promise<Blob> => {
  const api = client.value
  if (!api) return Promise.reject(new Error('The project is not open.'))
  return api.attachmentBytes(id, signal)
}
provide(ATTACHMENT_LOADER, loadAttachment)

// ---- preview annotations (v1's) ------------------------------------------------------
//
// The preview pane adds them (PreviewPane.vue); the next message carries
// them, each with its element's picture among the message's attachments.

const annotationScope = computed(() => annotationKey(props.ctx?.cluster, props.project))
const annotations = computed<AnnotationState>(() => projectAnnotations(annotationScope.value))

function setAnnotations(state: AnnotationState): void {
  setProjectAnnotations(annotationScope.value, state)
}

const queue = ref<QueuedAssistantMessage[]>([])
const queueingEnabled = ref(readQueueingEnabled())
const steeringID = ref('')

const canSend = computed(() => !!client.value && projectReady.value && modelConfigured.value && loaded.value && !loadError.value && !selectingThreadID.value && !sending.value && !threadMutationBusy.value && !attachmentsPending.value)
const hasComposerContent = computed(() => Boolean(prompt.value.trim() || (!messageStreaming.value && (annotations.value.drafts.length > 0 || composerAttachments().length > 0))))
const composerShowsStop = computed(() => messageStreaming.value && (stopping.value || !prompt.value.trim()))
const placeholder = computed(() => !projectReady.value ? (readiness.value.state === 'blocked' ? 'The assistant cannot answer yet' : 'The project is getting ready…') : messageStreaming.value ? 'Add a follow-up…' : 'Message this project')

function selectResponseMode(mode: string): void {
  responseMode.value = mode === 'plan' || mode === 'review' ? mode : 'default'
}

function updateSelectedSkills(value: AgentKitSkill[]): void {
  pendingDraftSkillIDs = []
  selectedSkills.value = value
}

function submitComposer(state?: AgentKitComposerState, intent: 'queue' | 'steer' = 'queue'): void {
  if (state) {
    prompt.value = state.content
    pendingDraftSkillIDs = []
    selectedSkills.value = state.skills
  }
  void sendMessage(intent)
}

// primaryAction is the stop button's: as a send button it submits the form.
function primaryAction(): void {
  if (composerShowsStop.value) void stopTurn()
}

function clearComposer(): void {
  prompt.value = ''
  composerParts.value = []
  selectedSkills.value = []
  pendingDraftSkillIDs = []
  attachmentsPending.value = false
  deleteThreadDraft(activeSessionID.value)
}

function actor(): string {
  return optimisticAIMessageActor(props.ctx?.user ? { email: props.ctx.user.email, userId: props.ctx.user.id } : null)
}

async function sendMessage(intent: 'queue' | 'steer' = 'queue'): Promise<boolean> {
  const pendingAnnotations = annotations.value
  const files = composerAttachments()
  // A message of annotations or attachments alone supplies a concise fallback text.
  const content = prompt.value.trim()
    || (pendingAnnotations.drafts.length ? 'Address my preview annotations.' : (!activeTurnNow.value && files.length ? 'See attached files.' : ''))
  const api = client.value
  if (!api || !content || sending.value || !projectReady.value) return false
  composerError.value = ''
  if (attachmentsPending.value) {
    composerError.value = 'Wait for the attachments to finish uploading, or remove the ones that failed.'
    return false
  }
  if (capturesPending(pendingAnnotations)) {
    composerError.value = 'Wait for the annotation pictures to be taken, or remove those annotations.'
    return false
  }
  const running = activeTurnNow.value
  if (running && pendingAnnotations.drafts.length) {
    composerError.value = 'Annotations are sent with a new message. Wait for the current response to finish, or stop it, then send.'
    return false
  }
  if (running) {
    // A queued or steered message is text only, as in v1: the files wait
    // for the next message.
    if (files.length) {
      composerError.value = 'Files are sent with a new message. Wait for the current response to finish, or stop it, then send.'
      return false
    }
    if (intent === 'queue' && queueingEnabled.value) {
      if (selectedSkills.value.length) {
        composerError.value = 'Skills can be attached after the current response finishes. Follow-up queue messages are text only.'
        return false
      }
      if (queue.value.length >= ASSISTANT_MESSAGE_QUEUE_MAX_ITEMS) {
        composerError.value = `The follow-up queue is limited to ${ASSISTANT_MESSAGE_QUEUE_MAX_ITEMS} messages.`
        return false
      }
      queue.value = [...queue.value, { id: newClientID(), content: content.slice(0, ASSISTANT_MESSAGE_QUEUE_MAX_CONTENT_LENGTH), createdAt: new Date().toISOString() }]
      clearComposer()
      return true
    }
    return steer(content, running.id)
  }
  if (!modelConfigured.value) {
    composerError.value = 'Choose a model before sending: the workspace’s Studio names no default model.'
    return false
  }
  const skillNames = selectedSkills.value.map(skill => skill.id)
  const mode = responseMode.value
  if (files.length && mode === 'review') {
    composerError.value = 'A review looks at the workspace: send the files with an ordinary message.'
    return false
  }
  const parts = composerParts.value
  // The message takes the files: the composer must not delete them as drafts
  // when it empties. One the send fails to carry stays a draft on the
  // server, for the day drafts are kept.
  if (pendingAnnotations.drafts.length && mode === 'review') {
    composerError.value = 'A review looks at the workspace: send the annotations with an ordinary message.'
    return false
  }
  if (files.length) composerRef.value?.commitAttachments(files.map(file => file.id), attachmentDraftScope.value, props.project)
  clearComposer()
  setAnnotations({ drafts: [] })
  return startTurn(content, mode, skillNames, files, parts, pendingAnnotations)
}

async function ensureSession(api: AssistantClient): Promise<string> {
  if (activeSessionID.value) return activeSessionID.value
  const session = await api.createSession({
    ...(draftModel.value ? { model: draftModel.value } : {}),
    settings: { approvalMode: draftApprovalMode.value },
  })
  upsertSession(session)
  draftModel.value = ''
  deleteThreadDraft('')
  selectSession(session.id)
  return session.id
}

async function startTurn(
  content: string, mode: ResponseMode, skillNames: string[],
  files: readonly AgentKitAttachmentReceipt[] = [], parts: AgentKitComposerPart[] = [],
  annotated: AnnotationState = { drafts: [] },
): Promise<boolean> {
  const api = client.value
  if (!api) return false
  sending.value = true
  const clientID = newClientID()
  const marked = turnInput(annotated)
  const ids = [...new Set([...files.map(file => file.id), ...marked.attachments])]
  const sentAnnotations: PreviewAnnotation[] = marked.annotations
  const optimisticMessage: OptimisticMessage = {
    id: `optimistic-${clientID}`, content, createdAt: new Date().toISOString(), actorID: actor(),
    ...(ids.length ? { attachments: ids } : {}),
    ...(sentAnnotations.length ? { annotations: sentAnnotations } : {}),
  }
  try {
    const sessionID = await ensureSession(api)
    optimistic.value = [...optimistic.value, optimisticMessage]
    stickToBottom = true
    const turn = mode === 'review'
      ? await api.review(sessionID, { instructions: content, clientUserMessageID: clientID, skills: skillNames })
      : await api.turn(sessionID, {
        content, clientUserMessageID: clientID, collaborationMode: mode,
        ...(skillNames.length ? { skills: skillNames } : {}),
        ...(ids.length ? { attachments: ids } : {}),
        ...(sentAnnotations.length ? { annotations: sentAnnotations } : {}),
      })
    optimistic.value = optimistic.value.map(m => m.id === optimisticMessage.id ? { ...m, turnID: turn.id } : m)
    if (assistant.value?.sessionID === sessionID) {
      applyTurn(assistant.value, turn)
      version.value++
    }
    return true
  } catch (err) {
    optimistic.value = optimistic.value.filter(m => m.id !== optimisticMessage.id)
    if (!prompt.value) {
      // The files stay drafts: give the message back with them.
      composerParts.value = files.length ? parts : []
      prompt.value = content
    }
    // So do the annotations, unless new ones were made meanwhile.
    if (annotated.drafts.length && !annotations.value.drafts.length) setAnnotations(annotated)
    // Not ready after all: the message waits in the composer, the refusal
    // is the readiness line, and the shell follows the Project again.
    if (isNotReadyAnswer(err)) {
      lastTurnNotReady = true
      emit('not-ready', notReadyText(err))
      return false
    }
    composerError.value = errorMessage(err)
    return false
  } finally {
    sending.value = false
  }
}

async function steer(content: string, turnID: string): Promise<boolean> {
  const api = client.value
  const sessionID = activeSessionID.value
  if (!api || !sessionID) return false
  if (selectedSkills.value.length) {
    composerError.value = 'Steer messages are text only. Attach skills after the current response finishes.'
    return false
  }
  sending.value = true
  const clientID = newClientID()
  const optimisticMessage: OptimisticMessage = { id: `optimistic-${clientID}`, content, createdAt: new Date().toISOString(), actorID: actor(), steer: true }
  optimistic.value = [...optimistic.value, optimisticMessage]
  clearComposer()
  try {
    await api.steer(sessionID, { turnID, content, clientUserMessageID: clientID })
    return true
  } catch (err) {
    optimistic.value = optimistic.value.filter(m => m.id !== optimisticMessage.id)
    if (!prompt.value) prompt.value = content
    composerError.value = errorMessage(err)
    return false
  } finally {
    sending.value = false
  }
}

async function steerQueued(message: QueuedAssistantMessage): Promise<void> {
  const running = activeTurnNow.value
  if (!running) {
    queue.value = queue.value.filter(m => m.id !== message.id)
    await startTurn(message.content, 'default', [])
    return
  }
  steeringID.value = message.id
  try {
    if (await steer(message.content, running.id)) queue.value = queue.value.filter(m => m.id !== message.id)
  } finally {
    steeringID.value = ''
  }
}

async function sendQueued(): Promise<void> {
  const [next, ...rest] = queue.value
  if (!next) return
  queue.value = rest
  if (!(await startTurn(next.content, 'default', []))) queue.value = [next, ...queue.value]
}

function editQueued(message: QueuedAssistantMessage, content: string): void {
  queue.value = queue.value.map(m => m.id === message.id ? { ...m, content } : m)
}

function toggleQueueing(): void {
  queueingEnabled.value = !queueingEnabled.value
  writeQueueingEnabled(queueingEnabled.value)
}

async function stopTurn(): Promise<void> {
  const api = client.value
  const turn = activeTurnNow.value
  const sid = assistant.value?.sessionID
  if (!api || !turn || stopping.value || !sid || sid !== activeSessionID.value || selectingThreadID.value) return
  stopRequested.value = true
  stopError.value = ''
  try {
    const updated = await api.interrupt(sid, turn.id)
    if (assistant.value?.sessionID === sid) {
      applyTurn(assistant.value, updated)
      version.value++
    }
  } catch (err) {
    stopRequested.value = false
    stopError.value = `Could not stop the assistant: ${errorMessage(err)}`
  }
}

async function continueTurn(): Promise<void> {
  const api = client.value
  const turn = continuable.value
  const sid = assistant.value?.sessionID
  if (!api || !turn || continueBusy.value || !sid || sid !== activeSessionID.value || selectingThreadID.value) return
  continueBusy.value = true
  composerError.value = ''
  try {
    const next = await api.continueTurn(sid, { turnID: turn.id, clientUserMessageID: newClientID() })
    if (assistant.value?.sessionID === sid) {
      applyTurn(assistant.value, next)
      version.value++
    }
    stickToBottom = true
  } catch (err) {
    composerError.value = `Could not continue: ${errorMessage(err)}`
  } finally {
    continueBusy.value = false
  }
}

function applyStarterPrompt(text: string): void {
  composerParts.value = []
  prompt.value = text
  void nextTick(() => composerRef.value?.focus())
}

const starterPrompts = [
  'Summarize this project and suggest the next best step.',
  'Identify the biggest risk or missing piece in this project.',
  'Draft three concrete tasks that would move this project forward this week.',
]

// ---- requests -----------------------------------------------------------------------

const requestAnswers = ref<Record<string, string>>({})
const requestBusy = ref<boolean | 'allow' | 'deny'>(false)
const requestError = ref('')
watch(() => pending.value?.requestID, () => {
  requestAnswers.value = {}
  requestError.value = ''
})

function updateAnswer(_request: PendingRequest, questionID: string, value: string): void {
  requestAnswers.value = { ...requestAnswers.value, [questionID]: value }
}

async function submitAnswer(request: PendingRequest): Promise<void> {
  const api = client.value
  const sid = assistant.value?.sessionID
  if (!api || requestBusy.value || !sid || sid !== activeSessionID.value || selectingThreadID.value) return
  const questions = request.questions ?? []
  const answer = questions.length === 1
    ? (requestAnswers.value[questions[0].id] ?? '').trim()
    : JSON.stringify(Object.fromEntries(questions.map(q => [q.id, requestAnswers.value[q.id] ?? ''])))
  requestBusy.value = true
  requestError.value = ''
  try {
    await api.answer(sid, { turnID: request.turnID, requestID: request.requestID, answer })
  } catch (err) {
    requestError.value = errorMessage(err)
  } finally {
    requestBusy.value = false
  }
}

async function decideRequest(request: PendingRequest, decision: 'allow' | 'deny'): Promise<void> {
  const api = client.value
  const sid = assistant.value?.sessionID
  if (!api || requestBusy.value || !sid || sid !== activeSessionID.value || selectingThreadID.value) return
  requestBusy.value = decision
  requestError.value = ''
  try {
    await api.approve(sid, { turnID: request.turnID, requestID: request.requestID, approved: decision === 'allow' })
  } catch (err) {
    requestError.value = errorMessage(err)
  } finally {
    requestBusy.value = false
  }
}

// ---- the transcript's presentation (v1's helpers) ---------------------------------------

const activeWorkDuration = useTurnWorkDuration(() => {
  const turn = activeTurnNow.value
  const message = [...messages.value].reverse().find(m => m.role === 'assistant' && m.final && m.turnID === turn?.id)
  return turn && message ? { id: turn.id, status: message.status ?? 'running', measuredMs: turn.workedMS } : undefined
})

function ownsActiveTurn(message: ViewMessage): boolean {
  return !!message.final && !!message.turnID && message.turnID === activeTurnNow.value?.id
}

function progressClosed(message: ViewMessage): boolean {
  return !['pending', 'running', 'waiting', 'stopping'].includes(message.status ?? '')
}

function progressHeaderVisible(message: ViewMessage): boolean {
  return Boolean(message.trace?.length || (ownsActiveTurn(message) && !progressClosed(message)))
}

function workedLabel(message: ViewMessage): string {
  const status = message.status
  if (status === 'pending' || status === 'waiting') return ''
  const ms = ownsActiveTurn(message) ? activeWorkDuration.value : message.workedMS
  return ms === undefined ? '' : formatAIWorkedDuration(ms)
}

const expandedTurns = ref(new Set<string>())
function toggleTurnDetails(id: string, expanded: boolean): void {
  const next = new Set(expandedTurns.value)
  if (expanded) next.add(id)
  else next.delete(id)
  expandedTurns.value = next
}

function hasResponse(message: ViewMessage): boolean {
  return message.content.trim().length > 0
}

function userLabel(actorID: string | undefined): string {
  const actorName = (actorID ?? '').trim()
  const email = props.ctx?.user?.email?.trim()
  if (!actorName) return email || 'You'
  if (email && (actorName === email || actorName.endsWith(`:${email}`))) return email
  return actorName
}

function usageLabel(usage: Usage | undefined): string {
  if (!usage) return ''
  const tokens = (n: number) => n >= 1000 ? `${(n / 1000).toFixed(n >= 10_000 ? 0 : 1)}k` : String(n)
  const parts = [`${tokens(usage.inputTokens)} in`, `${tokens(usage.outputTokens)} out`]
  if (usage.usdMicros) parts.push(`$${(usage.usdMicros / 1_000_000).toFixed(usage.usdMicros < 10_000 ? 4 : 2)}`)
  return parts.join(' · ')
}

function canImplementPlan(message: ViewMessage): boolean {
  const last = messages.value[messages.value.length - 1]
  return message.role === 'assistant' && last?.id === message.id && message.mode === 'plan' && message.status === 'completed'
    && !messageStreaming.value && !sending.value
}

async function implementPlan(): Promise<void> {
  responseMode.value = 'default'
  composerParts.value = []
  prompt.value = 'Implement the plan above.'
  await nextTick()
  await sendMessage()
}

const lastTurnFailed = computed(() => { version.value; return assistant.value ? latestTurn(assistant.value)?.status === 'failed' : false })

// ---- the first message ------------------------------------------------------------------
//
// v1 created a project and sent the request it was created from as the
// first turn of a new thread. Once the threads and the model are known, the
// workbench opens a new thread and holds the request, shown in the
// (disabled) composer, until the Project is Ready; then it sends it
// (projectReadiness.ts). A send refused as not ready puts it back on hold;
// after MAX_HELD_REFUSALS, or without a model, it is left in the composer
// with the reason, so nothing the person wrote is lost. The shell drops
// initialMessage only once the workbench is done with it.

let initialTaken = false
const heldInitial = ref('')
let heldRefusals = 0
let lastTurnNotReady = false

function releaseInitial(): void {
  heldInitial.value = ''
  emit('initial-message')
}

watch([() => props.initialMessage, () => sessionsLoaded.value && modelsLoaded.value && !!client.value, () => projectReady.value] as const, ([message, loaded, ready]) => {
  if (initialMessageStep({ message, taken: initialTaken, loaded, ready }) === 'idle') return
  const content = message?.trim() ?? ''
  initialTaken = true
  selectSession('')
  heldInitial.value = content
  composerParts.value = []
  prompt.value = content
}, { immediate: true })

async function sendHeldInitial(content: string): Promise<void> {
  if (!modelConfigured.value) {
    composerError.value = 'Choose a model to send your request: the project has no model yet.'
    releaseInitial()
    return
  }
  if (activeSessionID.value) selectSession('')
  if (prompt.value.trim() === content) clearComposer()
  lastTurnNotReady = false
  const sent = await startTurn(content, 'default', [])
  if (sent) {
    releaseInitial()
    return
  }
  if (lastTurnNotReady && ++heldRefusals < MAX_HELD_REFUSALS) return
  // Left in the composer (startTurn put it back) for the person to send.
  releaseInitial()
}

watch([() => heldInitial.value, () => projectReady.value, () => sending.value] as const, ([held, ready, busy]) => {
  if (heldMessageDue({ held, ready, sending: busy, refusals: heldRefusals })) void sendHeldInitial(held)
}, { immediate: true })

// ---- lifecycle ------------------------------------------------------------------------

watch(clientKey, key => {
  closeFollow()
  sessions.value = []
  assistant.value = null
  activeSessionID.value = ''
  selectingThreadID.value = ''
  sessionHydrated.value = false
  loadError.value = ''
  followStatus.value = 'closed'
  expandedTurns.value = new Set()
  threadDrafts.clear()
  pendingDraftSkillIDs = []
  restoreThreadDraft('')
  client.value = key ? createAssistantClient(liveCtx, props.project) : null
  if (!client.value) return
  receipts.value = new Map()
  sessionsLoaded.value = false
  modelsLoaded.value = false
  void loadSessions()
  void loadModels()
  void loadReceipts()
}, { immediate: true })

onBeforeUnmount(closeFollow)

defineExpose({
  toggleThreadPanel: () => threadRailRef.value?.toggle(),
  closeThreadPanel: () => threadRailRef.value?.close(),
  previewThreadPanel: () => threadRailRef.value?.previewEnter(),
  closeThreadPanelPreview: () => threadRailRef.value?.previewLeave(),
  threadRailExpanded: computed(() => Boolean(threadRailRef.value?.expanded)),
  threadRailLayoutWidth: computed(() => Number(threadRailRef.value?.layoutWidth ?? 0)),
  activeThreadTitle: computed(() => activeSession.value?.title?.trim() || 'New thread'),
  canRenameActiveThread: computed(() => Boolean(activeSession.value) && !threadMutationBusy.value),
  renameActiveThread: () => { if (activeSession.value) renameThread(activeSession.value.id) },
  busy: computed(() => messageStreaming.value || sending.value),
})
</script>

<template>
  <div class="app-studio-assistant relative flex h-full min-h-0 flex-col">
    <AIConversationRenameDialog
      v-if="renameTarget && overlayReady"
      :title="renameTarget.title || ''"
      :busy="renameBusy"
      :error="renameError"
      heading="Rename thread"
      input-label="Thread title"
      :overlay-target="overlayTarget"
      @save="saveRename"
      @close="closeRenameDialog"
    />
    <AIConversationLayout v-if="overlayReady" class="relative flex min-h-0 flex-1 flex-col overflow-hidden md:flex-row">
      <AIConversationRail
        ref="threadRailRef"
        :default-anchored="false"
        :threads="threads"
        :active-thread-i-d="activeSessionID"
        :pinned-thread-i-ds="pinnedThreadIDs"
        :loading="sessionsLoading"
        :selecting-thread-i-d="selectingThreadID"
        :actioning-thread-i-d="threadActioningID"
        :disabled="threadMutationBusy"
        :busy="threadMutationBusy"
        :capabilities="{ create: true, rename: true, pin: true, archive: !messageStreaming, delete: !messageStreaming }"
        :labels="{
          heading: 'Threads',
          create: 'New thread',
          createDisabled: 'Please wait while the conversation loads',
          search: 'Search threads',
          loading: 'Loading threads',
          list: 'Assistant threads',
          updating: 'Updating thread',
          pin: 'Pin thread',
          unpin: 'Unpin thread',
          archive: 'Archive thread',
          pinned: 'Pinned',
          threads: 'Threads',
          pinMenu: 'Pin thread',
          unpinMenu: 'Unpin thread',
          archiveMenu: 'Archive thread',
          resize: 'Resize thread panel',
          empty: 'No threads yet.',
          emptySearch: 'No threads match this search.',
        }"
        delete-label="Discard thread"
        :storage-scope="`apps-assistant:${scopeKey}`"
        :overlay-target="overlayTarget"
        panel-id="app-studio-thread-rail"
        aria-label="Project conversation threads"
        @select="selectThread"
        @create="createThread"
        @archive="archiveThread"
        @rename="renameThread"
        @toggle-pin="togglePin"
        @delete="discardThread"
      />
      <section class="flex min-h-[360px] min-w-0 flex-1 flex-col md:min-h-0 md:min-w-[360px]">
        <div
          v-if="threadError || loadError"
          class="mx-3 mt-3 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-danger/30 bg-danger-subtle p-3 text-[12px] text-danger"
          role="alert"
          aria-live="assertive"
          aria-atomic="true"
        >
          <span>{{ threadError || loadError }}</span>
          <button
            v-if="loadError && !threadError && activeSessionID"
            type="button"
            class="app-studio-touch-target shrink-0 rounded-md border border-danger/30 bg-surface px-2.5 py-1 text-[11px] font-medium text-danger transition hover:bg-danger/10"
            @click="openSession(activeSessionID)"
          >
            Retry
          </button>
        </div>
        <div class="relative min-h-0 flex-1">
          <div
            ref="messagesRef"
            class="k-ai-transcript-scroll h-full"
            :aria-busy="messageStreaming || !loaded"
            aria-label="Conversation transcript"
            role="region"
            tabindex="-1"
            @scroll.passive="onScroll"
          >
            <div v-if="followStatus === 'reconnecting' && loaded" class="sticky top-0 z-10 mb-3 flex items-center gap-2 rounded-lg border border-border-subtle bg-surface-overlay/90 px-3 py-2 text-[11px] text-text-muted" role="status" aria-live="polite">
              <History class="h-3.5 w-3.5 text-accent" :stroke-width="1.75" aria-hidden="true" />
              Reconnecting to the conversation…
            </div>
            <LoadingSkeleton v-if="showTranscriptLoading" class="mx-auto w-full max-w-[720px] py-6" label="Loading conversation history…" />
            <div v-else-if="!loaded && loadError" class="min-h-full" />
            <div v-else-if="messages.length === 0" class="flex min-h-full items-center justify-center py-6">
              <div class="w-full max-w-[720px] rounded-lg border border-border-subtle bg-surface-raised/70 p-4">
                <div v-if="!projectReady" class="flex items-start gap-3" data-app-studio-setup>
                  <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-md border border-border-subtle bg-surface" :class="readiness.state === 'blocked' ? 'text-warning' : 'text-accent'">
                    <TriangleAlert v-if="readiness.state === 'blocked'" class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
                    <Loader2 v-else class="k-spin h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
                  </div>
                  <div class="min-w-0 flex-1">
                    <h2 class="text-[13px] font-semibold text-text-primary">{{ readiness.state === 'blocked' ? 'The project needs attention' : 'Setting up the project' }}</h2>
                    <p class="mt-1 max-w-2xl text-[12px] leading-5 text-text-muted">
                      {{ heldInitial
                        ? 'Your request is kept and sent as soon as the project is ready.'
                        : readiness.state === 'blocked'
                          ? 'The assistant cannot answer until this is fixed. Files and the preview stay available.'
                          : 'The assistant opens once the project’s identity, model and permissions are in place. Files and the preview stay available.' }}
                    </p>
                  </div>
                </div>
                <div v-else class="flex items-start gap-3">
                  <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-md border border-border-subtle bg-surface" :class="modelConfigured ? 'text-success' : 'text-accent'">
                    <Check v-if="modelConfigured" class="h-4 w-4" :stroke-width="1.75" />
                    <Lightbulb v-else class="h-4 w-4" :stroke-width="1.75" />
                  </div>
                  <div class="min-w-0 flex-1">
                    <div class="text-[13px] font-semibold text-text-primary">{{ modelConfigured ? 'Ready to start' : 'Choose a model to start chatting' }}</div>
                    <p class="mt-1 max-w-2xl text-[12px] leading-5 text-text-muted">
                      {{ modelConfigured
                        ? 'The project is ready. Try a starter prompt or write your own message below.'
                        : 'The project has no model yet. Pick one in the composer’s model menu, or choose the project’s model in Project Settings.' }}
                    </p>
                  </div>
                </div>
                <div v-if="projectReady" class="mt-4 border-t border-border-subtle pt-4">
                  <div class="mb-2 text-[11px] font-semibold uppercase text-text-muted">Starter prompts</div>
                  <div class="app-studio-starter-prompts grid gap-2">
                    <button
                      v-for="starterPrompt in starterPrompts"
                      :key="starterPrompt"
                      type="button"
                      class="app-studio-touch-target flex min-h-[72px] items-start justify-between gap-3 rounded-md border border-border-subtle bg-surface px-3 py-2 text-left text-[12px] text-text-secondary transition hover:border-accent/30 hover:bg-surface-hover hover:text-text-primary"
                      @click="applyStarterPrompt(starterPrompt)"
                    >
                      <span>{{ starterPrompt }}</span>
                      <ArrowRight class="mt-0.5 h-3.5 w-3.5 shrink-0 text-text-muted" :stroke-width="1.75" />
                    </button>
                  </div>
                </div>
              </div>
            </div>
            <AITranscript v-else>
              <div v-if="hasEarlierMessages || earlierError" class="flex flex-col items-center gap-1 pb-2">
                <button
                  v-if="hasEarlierMessages"
                  type="button"
                  class="app-studio-touch-target inline-flex items-center gap-1.5 rounded-md border border-border-subtle bg-surface-raised px-3 py-1 text-[12px] font-medium text-text-secondary transition hover:border-accent/30 hover:text-text-primary disabled:cursor-wait disabled:opacity-60"
                  :disabled="loadingEarlier"
                  @click="loadEarlierMessages"
                >
                  <Loader2 v-if="loadingEarlier" class="k-spin h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                  {{ loadingEarlier ? 'Loading earlier messages…' : 'Load earlier messages' }}
                </button>
                <p v-if="earlierError" class="text-[11px] text-danger" role="alert">{{ earlierError }}</p>
              </div>
              <AIConversationTurn
                v-for="message in messages"
                :key="message.id"
                :turn-id="message.id"
                :role="message.role"
                :copy-text="message.content"
                :bubble="message.role === 'user' && (message.content.trim().length > 0 || messageAttachments(message).length > 0)"
                :aria-label="message.role === 'user' ? `Message from ${formatAIMessageAuthor(userLabel(message.actorID))}` : 'Assistant message'"
              >
                <template v-if="message.role === 'user' && (message.questionPrompt || message.steer)" #before>
                  <div class="flex max-w-full justify-end">
                    <span class="inline-flex max-w-full items-center gap-1 text-[11px] text-text-muted">
                      <template v-if="message.questionPrompt">Answer to: <span class="truncate text-text-secondary">{{ message.questionPrompt }}</span></template>
                      <template v-else>Steered the running turn</template>
                    </span>
                  </div>
                </template>
                <template v-if="message.role === 'assistant' && progressHeaderVisible(message)" #progress>
                  <AITurnProgress
                    class="k-ai-turn-progress--divided"
                    :turn-id="message.id"
                    :status="message.status"
                    :duration="workedLabel(message)"
                    :interrupted="message.status === 'interrupted'"
                    :expanded="expandedTurns.has(message.id)"
                    @toggle="toggleTurnDetails(message.id, $event)"
                  >
                    <!-- A finished turn's work stays one click away: v1 hid it. -->
                    <template v-if="progressClosed(message) && message.trace?.length" #details>
                      <AssistantTrace :message-id="message.id" :blocks="message.trace" @open-file="emit('open-file', $event)" @open-preview="emit('open-preview')" />
                    </template>
                  </AITurnProgress>
                  <div
                    v-if="!progressClosed(message) && message.trace?.length"
                    class="k-ai-turn-progress k-ai-turn-progress__content"
                    role="log"
                    aria-live="polite"
                    aria-relevant="additions"
                  >
                    <AssistantTrace
                      :message-id="message.id"
                      :blocks="message.trace"
                      :stopping="message.status === 'stopping'"
                      @open-file="emit('open-file', $event)"
                      @open-preview="emit('open-preview')"
                    />
                  </div>
                </template>
                <template v-if="hasResponse(message) || message.error || canImplementPlan(message) || messageAttachments(message).length || message.annotations?.length" #default>
                  <div v-if="message.role === 'user'">
                    <div v-if="hasResponse(message)" v-html="renderUserText(message.content)" />
                    <AssistantAnnotations v-if="message.annotations?.length" class="mt-2" :annotations="message.annotations" />
                    <AIAttachmentReceipts
                      v-if="messageAttachments(message).length"
                      :class="hasResponse(message) ? 'mt-2' : ''"
                      :attachments="messageAttachments(message)"
                      :load-attachment="(receipt, signal) => loadAttachment(receipt.id, signal)"
                    />
                  </div>
                  <div v-else>
                    <AssistantReply
                      v-if="hasResponse(message)"
                      :content="message.content"
                      :streaming="message.streaming"
                      :resource-citations="resourceCitations"
                    />
                    <div v-if="message.error" class="mt-3 rounded-lg border border-danger/30 bg-danger-subtle px-3 py-2 text-[12px] leading-5 text-danger" role="alert">
                      {{ message.error }}
                    </div>
                    <button
                      v-if="canImplementPlan(message)"
                      type="button"
                      class="app-studio-touch-target mt-3 inline-flex items-center gap-1.5 rounded-md border border-accent/30 bg-accent-subtle px-3 py-1.5 text-[12px] font-medium text-accent transition hover:bg-accent/15 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40"
                      @click="implementPlan"
                    >
                      Implement plan
                      <ArrowRight class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                    </button>
                  </div>
                </template>
                <template #interrupt>
                  <div
                    v-if="message.role === 'assistant' && message.status === 'interrupted' && !progressHeaderVisible(message)"
                    class="mt-2 inline-flex items-center gap-1 text-[11px] font-medium text-text-muted"
                    role="status"
                    aria-live="polite"
                    aria-atomic="true"
                    title="The assistant stopped before completing this turn"
                  >
                    <TriangleAlert class="h-3 w-3 text-warning/80" :stroke-width="2" aria-hidden="true" />
                    Interrupted
                  </div>
                </template>
                <template v-if="message.role === 'user'" #after>
                  <span class="k-ai-message-metadata k-ai-message-author">{{ formatAIMessageAuthor(userLabel(message.actorID)) }}</span>
                  <AITimestamp v-if="isValidTimestamp(message.createdAt)" :value="message.createdAt" />
                </template>
                <template v-else-if="message.role === 'assistant' && progressClosed(message)" #after>
                  <AITimestamp v-if="isValidTimestamp(message.createdAt)" :value="message.createdAt" />
                  <span v-if="message.usage" class="k-ai-message-metadata" :title="`Input ${message.usage.inputTokens} tokens · output ${message.usage.outputTokens} tokens`">{{ usageLabel(message.usage) }}</span>
                </template>
              </AIConversationTurn>
              <div v-if="continuable && !messageStreaming" class="flex flex-wrap items-center gap-2 text-[12px] text-text-muted" role="group" aria-label="Resume the conversation">
                <span>{{ lastTurnFailed ? 'The assistant could not finish this turn.' : 'The assistant was stopped before it finished.' }}</span>
                <button
                  type="button"
                  class="app-studio-touch-target inline-flex items-center gap-1.5 rounded-md border border-border-subtle bg-surface-raised px-2.5 py-1 text-[12px] font-medium text-text-secondary transition hover:border-accent/30 hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40 disabled:cursor-wait disabled:opacity-60"
                  :disabled="continueBusy"
                  @click="continueTurn"
                >
                  <RotateCcw class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                  {{ lastTurnFailed ? 'Retry' : 'Continue' }}
                </button>
              </div>
              <AIConversationStatus :label="conversationWorkingLabel" />
            </AITranscript>
          </div>
        </div>

        <form class="k-ai-composer-dock" @submit.prevent="sendMessage(queueingEnabled ? 'queue' : 'steer')">
          <ReviewRequest
            v-if="pending"
            class="mb-2"
            :request="pending"
            :answers="requestAnswers"
            :busy="requestBusy"
            :error="requestError"
            @answer="updateAnswer"
            @submit="submitAnswer"
            @decide="decideRequest"
          />
          <div v-if="approvalModeError" class="mb-2 text-[11px] leading-4 text-danger" role="alert">{{ approvalModeError }}</div>
          <div v-if="stopError" class="mb-2 text-[11px] leading-4 text-danger" role="alert">{{ stopError }}</div>
          <div v-if="composerError || modelError" class="mb-2 text-[11px] leading-4 text-danger" role="alert">{{ composerError || modelError }}</div>
          <p
            v-if="!projectReady"
            class="mb-2 flex flex-wrap items-center gap-x-2 gap-y-1 text-[12px] leading-5 text-text-secondary"
            role="status"
            aria-live="polite"
            data-app-studio-readiness
          >
            <TriangleAlert v-if="readiness.state === 'blocked'" class="h-3.5 w-3.5 shrink-0 text-warning" :stroke-width="1.75" aria-hidden="true" />
            <Loader2 v-else class="k-spin h-3.5 w-3.5 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
            <span class="min-w-0 flex-[1_1_12rem] break-words">{{ readiness.line }}<template v-if="heldInitial && readiness.state !== 'blocked'"> Your request is sent when it is ready.</template></span>
            <a v-if="readiness.fix === 'models'" :href="modelsHref" class="font-medium text-accent underline underline-offset-2" @click="followAddonLink(props.ctx, 'ai', 'models', $event)">{{ readiness.fixLabel }}</a>
            <button v-else-if="readiness.fix === 'settings'" type="button" class="app-studio-touch-target font-medium text-accent underline underline-offset-2" @click="emit('open-settings')">{{ readiness.fixLabel }}</button>
          </p>
          <AssistantMessageQueue
            :messages="queue"
            :steering-i-d="steeringID"
            :queueing-enabled="queueingEnabled"
            @steer="steerQueued"
            @remove="message => (queue = queue.filter(m => m.id !== message.id))"
            @edit="editQueued"
            @toggle-queueing="toggleQueueing"
          />
          <div v-if="plan" class="mb-2 flex justify-end">
            <AIPlanDisclosure :plan="plan.plan" :turn-id="plan.turnID" aria-label="" />
          </div>
          <AssistantAnnotations
            v-if="annotations.drafts.length"
            class="mb-2"
            :drafts="annotations.drafts"
            @remove="id => setAnnotations(removeAnnotation(annotations, id))"
          />
          <AIComposer class="k-ai-composer--adaptive" :has-queued-messages="queue.length > 0" :disabled="!client || !projectReady">
            <template #editor>
              <AIConversationComposer
                ref="composerRef"
                v-model="prompt"
                :response-mode="responseMode"
                :content-parts="composerParts"
                :draft-scope-key="attachmentDraftScope"
                :attachment-owner-key="project"
                :attachment-transport="attachmentTransport"
                :skills="skills"
                :selected-skills="selectedSkills"
                :commands="commands"
                :disabled="!client || threadMutationBusy || Boolean(selectingThreadID) || !loaded || Boolean(loadError) || !projectReady"
                :submitting="sending"
                :active-run="messageStreaming"
                :queueing-enabled="queueingEnabled"
                :placeholder="placeholder"
                @update:content-parts="composerParts = $event"
                @update:selected-skills="updateSelectedSkills"
                @update:attachments-pending="attachmentsPending = $event"
                @submit="submitComposer"
                @select-mode="selectResponseMode"
              >
                <template #controls>
                  <ApprovalModePicker
                    :mode="approvalMode"
                    :busy="approvalModeLoading || approvalModeSaving"
                    :disabled="messageStreaming || sending || !projectReady"
                    :overlay-target="overlayTarget"
                    @select="selectApprovalMode"
                  />
                </template>
                <template #actions>
                  <AIModelReasoningPicker
                    compact
                    :models="pickerModels"
                    :selected-i-d="selectedModelID"
                    effort=""
                    :effort-options="[]"
                    :disabled="messageStreaming || sending || modelSaving || !projectReady"
                    reasoning-disabled
                    :saving="modelSaving"
                    @select="selectModel"
                  />
                </template>
              </AIConversationComposer>
            </template>
            <template #primary>
              <AIPrimaryAction
                :state="composerShowsStop ? (stopping ? 'stopping' : 'stop') : 'send'"
                :type="composerShowsStop ? 'button' : 'submit'"
                :disabled="composerShowsStop ? stopping : !canSend || !hasComposerContent"
                :title="composerShowsStop
                  ? stopping ? 'Stop requested' : 'Stop generating'
                  : !projectReady ? 'Send (the project is getting ready)'
                  : !modelConfigured ? 'Choose a model before sending'
                  : messageStreaming
                    ? queueingEnabled ? 'Queue message · Command+Enter to steer now' : 'Steer now · Queueing is off'
                    : 'Send'"
                :aria-label="composerShowsStop
                  ? stopping ? 'Stop requested' : 'Stop generating'
                  : !projectReady ? 'Send (the project is getting ready)'
                  : !modelConfigured ? 'Choose a model before sending'
                  : messageStreaming ? queueingEnabled ? 'Queue message' : 'Steer now'
                  : 'Send'"
                @click="primaryAction"
              />
            </template>
          </AIComposer>
        </form>
      </section>
    </AIConversationLayout>
    <!-- Overlays (menus, dialogs) are teleported here after the rail/workspace
         so equal-layer overlays never paint beneath the thread rail.
         overlayReady turns true on mount after this target is in the DOM. -->
    <div :id="overlayID" class="app-studio-assistant-overlay" />
  </div>
</template>
