// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Reactive Vue composable wrapping Railgrid's session/turn/events assistant engine.
// Handles session lifecycle, atomic snapshots, SSE reconnects with lastSeq
// resumption, optimistic user messages, Approval/Input request responses, and
// real-time resource-citation & Generative UI extraction.

import {
  computed,
  onScopeDispose,
  ref,
  shallowRef,
  toValue,
  triggerRef,
  watch,
  type ComputedRef,
  type MaybeRefOrGetter,
  type Ref,
  type ShallowRef,
} from 'vue'
import type { AddonContext } from '../../addons/addonContext'
import { failureReason, trackAddon } from '../../portalkit/telemetry'
import { AgentChatError, createAgentChatClient, type AgentChatClient, type AgentSessionMatch } from '../agentClient'
import { citedObjectsFromItems, indexCitedObjects, type CitedObject } from '../resourceCitations'
import { followSession, loadWithRetry, type FollowStatus } from './follow'
import {
  activeTurn as findActiveTurn,
  applyItems,
  applyRequests,
  applySnapshot,
  applyTurn,
  emptyChatState,
  latestTurn as findLatestTurn,
  pendingRequests as findPendingRequests,
  project,
  subagentsOf,
  uiArtifactsOf,
  type ChatState,
} from './reducer'
import type {
  ChatMessage,
  Item,
  QuestionReply,
  Request,
  Session,
  SessionSnapshot,
  SubagentCall,
  ToolUI,
  Turn,
} from './types'
import {
  defaultSessionTitle,
  mergeOptimistic,
  newRequestID,
  newSessionID,
  replyText,
  settledOptimistic,
  workingLabel as formatWorkingLabel,
  type OptimisticMessage,
} from './view'
import { compareTimestamps } from './sessionFreshness'

export interface UseAgentThreadOptions {
  /** Target Agent metadata.name (reactive ref, getter, or static string). */
  agent: MaybeRefOrGetter<string>
  /** Optional controlled/initial session ID to follow. */
  sessionID?: MaybeRefOrGetter<string | undefined>
  /** Load existing sessions automatically when context + agent are ready (default true). */
  autoLoadSessions?: boolean
  /** Automatically select the newest existing session when no sessionID is specified (default false). */
  autoSelectLatest?: boolean
  /** Maximum items fetched on initial snapshot (default 100). */
  snapshotLimit?: number
  /** Extra defaults merged into create-session requests (title, model, settings, visibility). */
  newSessionInput?: MaybeRefOrGetter<{
    title?: string
    visibility?: 'private' | 'shared'
    model?: string
    settings?: Record<string, unknown>
  } | undefined>
  /** Route path passed through as `fromThread` on clicked resource citations. */
  returnTo?: MaybeRefOrGetter<string | undefined>
  /** Optional filter applied when projecting sessions loaded by loadSessions(). */
  sessionFilter?: (session: Session) => boolean
  /** Invoked when send() lazily creates a brand-new session. */
  onSessionCreated?: (session: Session) => void
}

export type ThreadRespondVerdict =
  | { approved: boolean; note?: string }
  | { answer: QuestionReply; note?: string }

export interface AgentThreadController {
  readonly ctx: ComputedRef<AddonContext | null | undefined>
  readonly agentName: ComputedRef<string>
  readonly sessionID: Ref<string>
  readonly session: ComputedRef<Session | undefined>
  readonly returnTo: ComputedRef<string | undefined>
  readonly sessions: Ref<Session[]>
  readonly sessionsLoading: Ref<boolean>
  readonly sessionsError: Ref<string>
  readonly state: ShallowRef<ChatState>
  readonly messages: ComputedRef<ChatMessage[]>
  readonly turns: ComputedRef<Turn[]>
  readonly activeTurn: ComputedRef<Turn | undefined>
  readonly latestTurn: ComputedRef<Turn | undefined>
  readonly pendingRequests: ComputedRef<Request[]>
  readonly pendingRequest: ComputedRef<Request | undefined>
  readonly citedObjects: ComputedRef<CitedObject[]>
  readonly citationIndex: ComputedRef<Map<string, CitedObject | null>>
  readonly uiArtifacts: ComputedRef<ToolUI[]>
  readonly subagents: ComputedRef<SubagentCall[]>
  readonly status: Ref<FollowStatus>
  readonly workingLabel: ComputedRef<string>
  readonly loading: Ref<boolean>
  readonly sending: Ref<boolean>
  readonly responding: Ref<boolean>
  readonly busy: ComputedRef<boolean>
  readonly error: Ref<string>
  loadSessions: () => Promise<Session[]>
  searchSessions: (
    query: string,
    opts?: { limit?: number; archived?: boolean },
    signal?: AbortSignal,
  ) => Promise<{ sessions: Session[]; matches: Record<string, AgentSessionMatch> }>
  selectSession: (id: string) => Promise<void>
  newSession: () => void
  renameSession: (id: string, title: string) => Promise<Session | undefined>
  deleteSession: (id: string) => Promise<boolean>
  send: (content: string, opts?: { skills?: string[]; data?: Record<string, unknown>; title?: string }) => Promise<Turn | undefined>
  steer: (content: string) => Promise<void>
  interrupt: () => Promise<void>
  respond: (requestID: string, verdict: ThreadRespondVerdict) => Promise<void>
  disconnect: () => void
}

function isFatalChatError(err: unknown): boolean {
  return err instanceof AgentChatError && (err.status === 400 || err.status === 401 || err.status === 403 || err.status === 404)
}

function errorMessage(err: unknown): string {
  if (err instanceof Error && err.message) return err.message
  if (typeof err === 'string' && err) return err
  return 'Request failed'
}

export function useAgentThread(
  context: MaybeRefOrGetter<AddonContext | null | undefined>,
  options: UseAgentThreadOptions,
): AgentThreadController {
  const ctx = computed(() => toValue(context))
  const agentName = computed(() => (toValue(options.agent) || '').trim())
  const cluster = computed(() => (ctx.value?.cluster || '').trim())
  const returnTo = computed(() => {
    const raw = toValue(options.returnTo)
    return raw ? raw.trim() : undefined
  })

  const snapshotLimit = options.snapshotLimit ?? 100
  const autoLoadSessions = options.autoLoadSessions ?? true
  const autoSelectLatest = options.autoSelectLatest ?? false

  const sessionID = ref('')
  const sessions = ref<Session[]>([])
  const sessionsLoading = ref(false)
  const sessionsError = ref('')

  const state = shallowRef<ChatState>(emptyChatState(''))
  const optimistic = ref<OptimisticMessage[]>([])
  const status = ref<FollowStatus>('closed')
  const loading = ref(false)
  const sending = ref(false)
  const responding = ref(false)
  const error = ref('')

  let disposed = false
  let scopeEpoch = 0
  let followEpoch = 0
  let followAbort: AbortController | null = null
  let sessionsEpoch = 0
  let sessionsAbort: AbortController | null = null
  let sendEpoch = 0
  let respondEpoch = 0
  let respondInFlight = 0
  let initializedEpoch = 0
  let renameStartSeq = 0
  let renameCommitSeq = 0
  let deleteCommitSeq = 0
  let inFlightFetches = 0
  const deletedSessionSeq = new Map<string, number>()
  const renamedSessionTitles = new Map<string, { seq: number; title: string; updatedAt?: string }>()
  const latestRenameSeqByID = new Map<string, number>()
  const pendingDeletes = new Map<string, Promise<boolean>>()

  function resetInFlightActions(): void {
    sendEpoch++
    respondEpoch++
    sending.value = false
    responding.value = false
    respondInFlight = 0
  }

  function abortSessions(): void {
    sessionsEpoch++
    sessionsAbort?.abort()
    sessionsAbort = null
    sessionsLoading.value = false
  }

  function abortFollow(): void {
    followEpoch++
    followAbort?.abort()
    followAbort = null
    loading.value = false
  }

  function disconnect(): void {
    abortFollow()
    status.value = 'closed'
  }

  function sameSession(scopeAtStart: number, followAtStart: number, sid: string): boolean {
    return !disposed && scopeEpoch === scopeAtStart && followEpoch === followAtStart && sessionID.value === sid
  }

  function currentClient(): AgentChatClient | null {
    const c = ctx.value
    const name = agentName.value
    if (!c || !c.cluster || !name) return null
    return createAgentChatClient(c, name)
  }

  function settleFromState(chatState: ChatState): void {
    if (!optimistic.value.length) return
    const projected = project(chatState)
    optimistic.value = settledOptimistic(projected, optimistic.value)
  }

  function hasValidTimestamp(iso?: string): boolean {
    if (!iso?.trim()) return false
    return Number.isFinite(Date.parse(iso.trim()))
  }

  function applyLocalSessionOverlay(item: Session, seqCutoff: number, pruneFresh = false): Session {
    const localRename = renamedSessionTitles.get(item.id)
    if (!localRename) return item
    if (localRename.seq <= seqCutoff) {
      if (pruneFresh) renamedSessionTitles.delete(item.id)
      return item
    }
    if (item.title === localRename.title) return item
    return { ...item, title: localRename.title }
  }

  function syncSessionIntoList(updated?: Session): void {
    if (!updated?.id) return
    if (deletedSessionSeq.has(updated.id) && !sessions.value.some((item) => item.id === updated.id)) return
    let changed = false
    const mapped = sessions.value.map((item) => {
      if (item.id !== updated.id) return item
      if (
        item.title === updated.title
        && item.updatedAt === updated.updatedAt
        && item.activeTurnStatus === updated.activeTurnStatus
        && item.activeTurnID === updated.activeTurnID
        && item.activeRequestKind === updated.activeRequestKind
      ) {
        return item
      }
      changed = true
      return {
        ...item,
        ...updated,
        id: item.id,
        activeTurnID: updated.activeTurnID,
        activeTurnStatus: updated.activeTurnStatus,
        activeRequestKind: updated.activeRequestKind,
      }
    })
    if (changed) {
      sessions.value = mapped
    }
  }

  function startFollow(client: AgentChatClient, sid: string, epoch: number, ac: AbortController): void {
    if (disposed || epoch !== followEpoch || ac.signal.aborted) return
    let prevSessionMetaVersion = state.value.sessionMetadataVersion ?? 0
    void followSession(
      {
        state: state.value,
        open: (afterSequence, signal, onOpen) => client.events(sid, afterSequence, signal, onOpen),
        onChange: (nextState) => {
          if (disposed || epoch !== followEpoch || ac.signal.aborted) return
          const nextMetaVersion = nextState.sessionMetadataVersion ?? 0
          const replacedByEvent = nextMetaVersion !== prevSessionMetaVersion
          prevSessionMetaVersion = nextMetaVersion
          if (replacedByEvent && nextState.session?.id === sid) {
            const localRename = renamedSessionTitles.get(sid)
            if (localRename) {
              const incomingAt = nextState.session.updatedAt
              if (
                hasValidTimestamp(incomingAt)
                && hasValidTimestamp(localRename.updatedAt)
                && compareTimestamps(incomingAt, localRename.updatedAt) < 0
              ) {
                nextState.session = { ...nextState.session, title: localRename.title }
              } else if (inFlightFetches > 0) {
                renamedSessionTitles.set(sid, {
                  seq: ++renameCommitSeq,
                  title: nextState.session.title ?? localRename.title,
                  updatedAt: hasValidTimestamp(incomingAt) ? incomingAt : localRename.updatedAt,
                })
              } else {
                renamedSessionTitles.delete(sid)
              }
            }
          }
          if (nextState.session?.id === sid) {
            syncSessionIntoList(nextState.session)
          }
          settleFromState(nextState)
          triggerRef(state)
        },
        onStatus: (nextStatus, err) => {
          if (disposed || epoch !== followEpoch || ac.signal.aborted) return
          status.value = nextStatus
          if (err && isFatalChatError(err)) {
            error.value = errorMessage(err)
          }
        },
        fatal: isFatalChatError,
      },
      ac.signal,
    ).finally(() => {
      if (followAbort === ac) followAbort = null
    })
  }

  async function loadSessions(): Promise<Session[]> {
    if (disposed) return []
    const client = currentClient()
    if (!client) {
      abortSessions()
      sessions.value = []
      return []
    }
    abortSessions()
    const reqEpoch = sessionsEpoch
    const epoch = scopeEpoch
    const renameSeqAtStart = renameCommitSeq
    const deleteSeqAtStart = deleteCommitSeq
    const ac = new AbortController()
    sessionsAbort = ac
    sessionsLoading.value = true
    sessionsError.value = ''
    inFlightFetches++
    try {
      const list = (await client.listSessions(undefined, ac.signal)) as unknown as Session[]
      if (disposed || epoch !== scopeEpoch || reqEpoch !== sessionsEpoch || ac.signal.aborted) return []
      const canPrune = inFlightFetches === 1
      const visible = list
        .filter((item) => (deletedSessionSeq.get(item.id) ?? 0) <= deleteSeqAtStart)
        .map((item) => applyLocalSessionOverlay(item, renameSeqAtStart, canPrune))
      const filtered = options.sessionFilter ? visible.filter(options.sessionFilter) : visible
      const activeSession = state.value.session
      if (
        activeSession &&
        (deletedSessionSeq.get(activeSession.id) ?? 0) <= deleteSeqAtStart &&
        sessionID.value === activeSession.id &&
        !filtered.some(item => item.id === activeSession.id) &&
        (!options.sessionFilter || options.sessionFilter(activeSession))
      ) {
        sessions.value = [applyLocalSessionOverlay(activeSession, renameSeqAtStart), ...filtered]
      } else {
        sessions.value = filtered
      }
      return sessions.value
    } catch (err) {
      if (!disposed && epoch === scopeEpoch && reqEpoch === sessionsEpoch && !ac.signal.aborted) {
        sessionsError.value = errorMessage(err)
      }
      return []
    } finally {
      inFlightFetches = Math.max(0, inFlightFetches - 1)
      if (epoch === scopeEpoch && reqEpoch === sessionsEpoch) {
        sessionsLoading.value = false
        if (sessionsAbort === ac) sessionsAbort = null
      }
    }
  }

  async function searchSessions(
    query: string,
    opts: { limit?: number; archived?: boolean } = {},
    signal?: AbortSignal,
  ): Promise<{ sessions: Session[]; matches: Record<string, AgentSessionMatch> }> {
    const trimmed = query.trim()
    if (disposed || !trimmed) return { sessions: [], matches: {} }
    const client = currentClient()
    if (!client) return { sessions: [], matches: {} }
    const epoch = scopeEpoch
    const renameSeqAtStart = renameCommitSeq
    const deleteSeqAtStart = deleteCommitSeq
    const page = await client.searchSessions(
      {
        query: trimmed,
        ...(opts.limit ? { limit: opts.limit } : {}),
        ...(opts.archived ? { archived: true } : {}),
      },
      signal,
    )
    if (disposed || epoch !== scopeEpoch || signal?.aborted) {
      return { sessions: [], matches: {} }
    }
    const items = (page.items as unknown as Session[])
      .filter((item) => (deletedSessionSeq.get(item.id) ?? 0) <= deleteSeqAtStart)
      .map((item) => applyLocalSessionOverlay(item, renameSeqAtStart, false))
    const filtered = options.sessionFilter ? items.filter(options.sessionFilter) : items
    return { sessions: filtered, matches: page.matches ?? {} }
  }

  async function selectSession(id: string): Promise<void> {
    if (disposed) return
    const sid = (id || '').trim()
    if (!sid) {
      newSession()
      return
    }
    if (deletedSessionSeq.has(sid) && !sessions.value.some((s) => s.id === sid)) return
    const client = currentClient()
    if (!client) return

    abortFollow()
    resetInFlightActions()
    const scopeAtStart = scopeEpoch
    const epoch = followEpoch
    const renameSeqAtStart = renameCommitSeq
    const deleteSeqAtStart = deleteCommitSeq
    const ac = new AbortController()
    followAbort = ac

    sessionID.value = sid
    optimistic.value = []
    error.value = ''
    state.value = emptyChatState(sid)
    triggerRef(state)
    loading.value = true
    status.value = 'connecting'
    inFlightFetches++

    try {
      const snap = await loadWithRetry(
        {
          load: (signal) => client.getSnapshot(sid, { limit: snapshotLimit }, signal),
          fatal: isFatalChatError,
          onStatus: (nextStatus) => {
            if (!disposed && scopeEpoch === scopeAtStart && epoch === followEpoch && !ac.signal.aborted) {
              status.value = nextStatus
            }
          },
        },
        ac.signal,
      )
      if (disposed || scopeEpoch !== scopeAtStart || epoch !== followEpoch || ac.signal.aborted) return
      if ((deletedSessionSeq.get(sid) ?? 0) > deleteSeqAtStart) {
        newSession()
        return
      }
      applySnapshot(state.value, snap as unknown as SessionSnapshot)
      if (state.value.session?.id === sid) {
        state.value.session = applyLocalSessionOverlay(state.value.session, renameSeqAtStart, inFlightFetches === 1)
        syncSessionIntoList(state.value.session)
      }
      triggerRef(state)
      loading.value = false
      startFollow(client, sid, epoch, ac)
    } catch (err) {
      if (followAbort === ac) followAbort = null
      if (disposed || scopeEpoch !== scopeAtStart || epoch !== followEpoch || ac.signal.aborted) return
      loading.value = false
      error.value = errorMessage(err)
    } finally {
      inFlightFetches = Math.max(0, inFlightFetches - 1)
    }
  }

  function newSession(): void {
    abortFollow()
    resetInFlightActions()
    sessionID.value = ''
    optimistic.value = []
    error.value = ''
    state.value = emptyChatState('')
    triggerRef(state)
    status.value = 'closed'
  }

  async function send(
    content: string,
    opts: { skills?: string[]; data?: Record<string, unknown>; title?: string } = {},
  ): Promise<Turn | undefined> {
    if (disposed || sending.value) return undefined
    const trimmed = content.trim()
    if (!trimmed) return undefined
    const client = currentClient()
    const c = ctx.value
    if (!client || !c) {
      error.value = 'Select an agent before sending a message.'
      return undefined
    }

    const epochAtStart = scopeEpoch
    const sendAtStart = ++sendEpoch
    let expectedFollowEpoch = followEpoch
    sending.value = true
    error.value = ''

    const clientRequestID = newRequestID()
    const optID = `opt-${clientRequestID}`
    let sid = sessionID.value

    try {
      if (!sid) {
        const draftID = newSessionID()
        const defaults = toValue(options.newSessionInput) ?? {}
        const title = opts.title?.trim() || defaults.title?.trim() || defaultSessionTitle(trimmed)
        const baseSettings = defaults.settings ?? {}
        const settings = c.addon && c.addon !== 'agents' && baseSettings.sourceAddon === undefined
          ? { ...baseSettings, sourceAddon: c.addon }
          : (defaults.settings ? { ...baseSettings } : undefined)
        const created = (await client.createSession({
          id: draftID,
          ...defaults,
          ...(title ? { title } : {}),
          ...(settings ? { settings } : {}),
        })) as unknown as Session
        if (disposed || epochAtStart !== scopeEpoch || expectedFollowEpoch !== followEpoch || sessionID.value) {
          return undefined
        }

        sid = created.id
        deletedSessionSeq.delete(sid)
        renamedSessionTitles.delete(sid)
        sessionID.value = sid
        abortFollow()
        expectedFollowEpoch = followEpoch
        const epoch = followEpoch
        const ac = new AbortController()
        followAbort = ac

        optimistic.value = []
        state.value = emptyChatState(sid)
        state.value.session = created
        triggerRef(state)
        sessions.value = [created, ...sessions.value.filter(item => item.id !== sid)]
        startFollow(client, sid, epoch, ac)
        options.onSessionCreated?.(created)
        if (!sameSession(epochAtStart, expectedFollowEpoch, sid)) {
          return undefined
        }
      }

      const actorID = c.user?.email || c.user?.id || undefined
      const opt: OptimisticMessage = {
        id: optID,
        content: trimmed,
        createdAt: new Date().toISOString(),
        actorID,
        ...(opts.skills?.length ? { skills: opts.skills } : {}),
      }
      optimistic.value = [...optimistic.value, opt]

      const turnOpts = {
        clientRequestID,
        skills: opts.skills,
        data: opts.data,
      }
      let turn: Turn
      let openingItem: Item | undefined
      if (client.sendTurnWithItem) {
        const res = await client.sendTurnWithItem(sid, trimmed, turnOpts)
        turn = res.turn as Turn
        openingItem = res.item
      } else {
        turn = (await client.sendTurn(sid, trimmed, turnOpts)) as Turn
      }
      // Count only: no message content, agent name, or skill detail.
      trackAddon(c, 'chat_message_sent', { surface: 'embedded' })

      if (!sameSession(epochAtStart, expectedFollowEpoch, sid)) return turn
      if (turn?.id) {
        optimistic.value = optimistic.value.map(entry =>
          entry.id === optID ? { ...entry, turnID: turn.id } : entry,
        )
        if (openingItem) applyItems(state.value, [openingItem])
        applyTurn(state.value, turn)
        settleFromState(state.value)
        triggerRef(state)
      }
      if (status.value === 'closed' && !followAbort && sameSession(epochAtStart, expectedFollowEpoch, sid)) {
        const epoch = followEpoch
        const ac = new AbortController()
        followAbort = ac
        startFollow(client, sid, epoch, ac)
      }
      return turn
    } catch (err) {
      trackAddon(c, 'chat_send_failed', { surface: 'embedded', reason: failureReason(err) })
      if (!disposed && epochAtStart === scopeEpoch && expectedFollowEpoch === followEpoch && (!sid || sessionID.value === sid)) {
        optimistic.value = optimistic.value.filter(entry => entry.id !== optID)
        error.value = errorMessage(err)
      }
      return undefined
    } finally {
      if (sendEpoch === sendAtStart) {
        sending.value = false
      }
    }
  }

  async function steer(content: string): Promise<void> {
    if (disposed) return
    const trimmed = content.trim()
    const sid = sessionID.value
    if (!trimmed || !sid) return
    const client = currentClient()
    if (!client) return
    const scopeAtStart = scopeEpoch
    const followAtStart = followEpoch
    error.value = ''
    try {
      const item = await client.steer(sid, trimmed, {
        turnID: activeTurn.value?.id,
        clientRequestID: newRequestID(),
      })
      if (!sameSession(scopeAtStart, followAtStart, sid)) return
      if (item?.id) {
        applyItems(state.value, [item])
        triggerRef(state)
      }
    } catch (err) {
      if (!sameSession(scopeAtStart, followAtStart, sid)) return
      if (err instanceof AgentChatError && err.code === 'turn_waiting_input') {
        let curTurn = activeTurn.value
        let curReq = curTurn ? pendingRequests.value.find(r => r.kind === 'input' && r.turnID === curTurn?.id) : undefined
        if ((!curTurn || curTurn.status !== 'waiting' || !curReq) && typeof client.getSnapshot === 'function') {
          try {
            const snap = await client.getSnapshot(sid, { limit: 10 })
            if (!sameSession(scopeAtStart, followAtStart, sid)) return
            if (snap?.turns?.length) {
              for (const t of snap.turns) applyTurn(state.value, t as unknown as Turn)
            }
            if (snap?.requests?.length) {
              applyRequests(state.value, snap.requests as unknown as Request[])
            }
            triggerRef(state)
            curTurn = activeTurn.value
            curReq = curTurn ? pendingRequests.value.find(r => r.kind === 'input' && r.turnID === curTurn?.id) : undefined
          } catch {
            // Fall through using existing local state or surface original error.
          }
        }
        if (!sameSession(scopeAtStart, followAtStart, sid)) return
        if (curTurn?.status === 'waiting' && curReq?.kind === 'input') {
          if (curTurn.trigger) {
            await respond(curReq.id, { answer: trimmed })
            return
          }
          await send(trimmed)
          return
        }
        if (!curTurn) {
          await send(trimmed)
          return
        }
      }
      error.value = errorMessage(err)
    }
  }

  async function interrupt(): Promise<void> {
    if (disposed) return
    const sid = sessionID.value
    if (!sid) return
    const client = currentClient()
    if (!client) return
    const scopeAtStart = scopeEpoch
    const followAtStart = followEpoch
    try {
      await client.interrupt(sid, activeTurn.value?.id)
    } catch (err) {
      if (sameSession(scopeAtStart, followAtStart, sid)) {
        error.value = errorMessage(err)
      }
    }
  }

  async function respond(requestID: string, verdict: ThreadRespondVerdict): Promise<void> {
    if (disposed) return
    const sid = sessionID.value
    if (!sid || !requestID) return
    const client = currentClient()
    if (!client) return
    const scopeAtStart = scopeEpoch
    const followAtStart = followEpoch
    const respondAtStart = respondEpoch
    respondInFlight++
    responding.value = true
    error.value = ''
    try {
      const payload = 'approved' in verdict
        ? { requestID, approved: verdict.approved, note: verdict.note }
        : { requestID, answer: replyText(verdict.answer), note: verdict.note }
      const updated = await client.respond(sid, payload)
      if (!sameSession(scopeAtStart, followAtStart, sid)) return
      if (updated?.id) {
        applyRequests(state.value, [updated])
        triggerRef(state)
      }
    } catch (err) {
      if (sameSession(scopeAtStart, followAtStart, sid)) {
        error.value = errorMessage(err)
      }
    } finally {
      if (respondEpoch === respondAtStart) {
        respondInFlight = Math.max(0, respondInFlight - 1)
        responding.value = respondInFlight > 0
      }
    }
  }

  const session = computed(() => {
    void state.value.version
    return state.value.session ?? sessions.value.find(item => item.id === sessionID.value)
  })

  const turns = computed(() => {
    void state.value.version
    return [...state.value.turns.values()].sort((a, b) => compareTimestamps(a.createdAt, b.createdAt))
  })

  const activeTurn = computed(() => {
    void state.value.version
    return findActiveTurn(state.value)
  })

  const latestTurn = computed(() => {
    void state.value.version
    return findLatestTurn(state.value)
  })

  const pendingRequests = computed(() => {
    void state.value.version
    return findPendingRequests(state.value)
  })

  const pendingRequest = computed(() => pendingRequests.value[0])

  const messages = computed(() => {
    void state.value.version
    return mergeOptimistic(project(state.value), optimistic.value, {
      turns: state.value.turns,
      user: ctx.value?.user,
      visibility: state.value.session?.visibility,
    })
  })

  const citedObjects = computed(() => {
    void state.value.version
    return citedObjectsFromItems(state.value.items.values())
  })

  let lastCitationIndex = new Map<string, ReturnType<typeof indexCitedObjects> extends Map<string, infer V> ? V : never>()

  const citationIndex = computed(() => {
    const next = indexCitedObjects(citedObjects.value)
    if (next.size === lastCitationIndex.size) {
      let identical = true
      for (const [k, v] of next) {
        if (!lastCitationIndex.has(k)) {
          identical = false
          break
        }
        const prev = lastCitationIndex.get(k) ?? null
        if (prev === null || v === null) {
          if (prev !== v) {
            identical = false
            break
          }
        } else if (
          prev.uid !== v.uid ||
          prev.name !== v.name ||
          prev.resource !== v.resource ||
          prev.version !== v.version ||
          (prev.group ?? '') !== (v.group ?? '') ||
          (prev.namespace ?? '') !== (v.namespace ?? '')
        ) {
          identical = false
          break
        }
      }
      if (identical) return lastCitationIndex
    }
    lastCitationIndex = next
    return next
  })

  const uiArtifacts = computed(() => {
    void state.value.version
    return uiArtifactsOf(state.value)
  })

  const subagents = computed(() => {
    void state.value.version
    return subagentsOf(state.value)
  })

  const waitingOn = computed<'approval' | 'question' | undefined>(() => {
    const req = pendingRequest.value
    if (!req) return undefined
    return req.kind === 'input' ? 'question' : 'approval'
  })

  const workingLabel = computed(() => formatWorkingLabel(activeTurn.value, {
    reconnecting: status.value === 'reconnecting',
    waitingOn: waitingOn.value,
  }))

  const busy = computed(() => Boolean(sending.value || activeTurn.value))

  watch(
    [cluster, agentName],
    async () => {
      if (disposed) return
      scopeEpoch++
      const epoch = scopeEpoch
      renameStartSeq = 0
      renameCommitSeq = 0
      deleteCommitSeq = 0
      deletedSessionSeq.clear()
      renamedSessionTitles.clear()
      latestRenameSeqByID.clear()
      pendingDeletes.clear()
      abortSessions()
      resetInFlightActions()
      newSession()
      sessions.value = []
      sessionsError.value = ''

      if (!cluster.value || !agentName.value) {
        initializedEpoch = epoch
        return
      }

      const followBeforeLoad = followEpoch
      if (autoLoadSessions) {
        await loadSessions()
        if (disposed || epoch !== scopeEpoch) return
      }

      initializedEpoch = epoch
      const requestedID = (toValue(options.sessionID) || '').trim()
      if (requestedID) {
        if (requestedID !== sessionID.value) {
          await selectSession(requestedID)
        }
      } else if (autoSelectLatest && !sending.value && !sessionID.value && followEpoch === followBeforeLoad && sessions.value.length > 0) {
        const first = sessions.value[0]
        if (first?.id) await selectSession(first.id)
      }
    },
    { immediate: true },
  )

  if (options.sessionID !== undefined) {
    watch(
      () => (toValue(options.sessionID) || '').trim(),
      (nextID, prevID) => {
        if (disposed || initializedEpoch !== scopeEpoch) return
        if (!cluster.value || !agentName.value) return
        if (nextID && nextID !== sessionID.value) {
          void selectSession(nextID)
        } else if (!nextID && prevID) {
          newSession()
        }
      },
    )
  }

  async function renameSession(id: string, title: string): Promise<Session | undefined> {
    if (disposed) return undefined
    const sid = id.trim()
    const nextTitle = title.trim()
    if (!sid || !nextTitle || (deletedSessionSeq.has(sid) && !sessions.value.some((s) => s.id === sid))) {
      return undefined
    }
    const client = currentClient()
    if (!client) return undefined
    const scopeAtStart = scopeEpoch
    const deleteSeqAtStart = deleteCommitSeq
    const myStartSeq = ++renameStartSeq
    latestRenameSeqByID.set(sid, myStartSeq)
    const rawUpdated = (await client.editSession(sid, { title: nextTitle })) as unknown as Session
    if (
      disposed
      || scopeEpoch !== scopeAtStart
      || (deletedSessionSeq.get(sid) ?? 0) > deleteSeqAtStart
      || latestRenameSeqByID.get(sid) !== myStartSeq
    ) {
      return undefined
    }
    const resolvedTitle = rawUpdated.title?.trim() || nextTitle
    const commitSeq = ++renameCommitSeq
    renamedSessionTitles.set(sid, {
      seq: commitSeq,
      title: resolvedTitle,
      updatedAt: hasValidTimestamp(rawUpdated.updatedAt) ? rawUpdated.updatedAt : undefined,
    })
    const existing = sessions.value.find((item) => item.id === sid)
      ?? (state.value.session?.id === sid ? state.value.session : undefined)
    const sanitizedUpdated: Record<string, unknown> = {}
    for (const [k, v] of Object.entries(rawUpdated as unknown as Record<string, unknown>)) {
      if (v !== undefined) sanitizedUpdated[k] = v
    }
    const reconciled = {
      ...(existing ?? {}),
      ...sanitizedUpdated,
      id: sid,
      title: resolvedTitle,
    } as Session
    sessions.value = sessions.value.map((item) =>
      item.id === sid ? reconciled : item,
    )
    if (state.value.session?.id === sid || (sessionID.value === sid && !state.value.session)) {
      state.value.session = reconciled
      state.value.version += 1
      triggerRef(state)
    }
    return reconciled
  }

  async function deleteSession(id: string): Promise<boolean> {
    if (disposed) return false
    const sid = id.trim()
    if (!sid) return false
    if (deletedSessionSeq.has(sid) && !sessions.value.some((s) => s.id === sid) && sessionID.value !== sid) {
      return true
    }
    const client = currentClient()
    if (!client) return false
    const scopeAtStart = scopeEpoch
    const key = `${scopeAtStart}:${sid}`
    const existing = pendingDeletes.get(key)
    if (existing) return existing

    const run = (async (): Promise<boolean> => {
      await client.discardSession(sid)
      if (disposed || scopeEpoch !== scopeAtStart) return false
      deletedSessionSeq.set(sid, ++deleteCommitSeq)
      renamedSessionTitles.delete(sid)
      latestRenameSeqByID.delete(sid)
      sessions.value = sessions.value.filter((item) => item.id !== sid)
      if (sessionID.value === sid) {
        newSession()
      }
      return true
    })().finally(() => {
      if (pendingDeletes.get(key) === run) {
        pendingDeletes.delete(key)
      }
    })

    pendingDeletes.set(key, run)
    return run
  }

  onScopeDispose(() => {
    disposed = true
    scopeEpoch++
    deletedSessionSeq.clear()
    renamedSessionTitles.clear()
    latestRenameSeqByID.clear()
    pendingDeletes.clear()
    abortSessions()
    resetInFlightActions()
    disconnect()
  })

  return {
    ctx,
    agentName,
    sessionID,
    session,
    returnTo,
    sessions,
    sessionsLoading,
    sessionsError,
    state,
    messages,
    turns,
    activeTurn,
    latestTurn,
    pendingRequests,
    pendingRequest,
    citedObjects,
    citationIndex,
    uiArtifacts,
    subagents,
    status,
    workingLabel,
    loading,
    sending,
    responding,
    busy,
    error,
    loadSessions,
    searchSessions,
    selectSession,
    newSession,
    renameSession,
    deleteSession,
    send,
    steer,
    interrupt,
    respond,
    disconnect,
  }
}
