// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import type { AddonContext } from '../addons/addonContext'
import type { AIActivityRow, AIActivityStatus } from './activity'
import { citedObjectsFromItems, type CitedObject } from './resourceCitations'
import { parseSSEFrame, readSSE, type SSEFrame } from './thread/sse'
import type { Item, Request, SessionEvent } from './thread/types'

export type AgentTurnStatus = 'queued' | 'running' | 'waiting' | 'completed' | 'failed' | 'interrupted' | (string & {})
export type AgentRequestKind = 'approval' | 'input' | (string & {})

export type AgentItemType =
  | 'user_message'
  | 'agent_message'
  | 'reasoning'
  | 'tool_call'
  | 'approval'
  | 'input'
  | 'compaction'
  | 'notice'
  | (string & {})

export type AgentItemStatus = 'in_progress' | 'completed' | 'failed' | (string & {})

export interface AgentSessionMatch {
  matchedIn: 'title' | 'content' | 'both' | (string & {})
  snippet?: string
  itemSeq?: number
  itemType?: string
}

export interface AgentSessionsPage {
  items: AgentSession[]
  continue?: string
  matches?: Record<string, AgentSessionMatch>
}

export interface AgentSession {
  id: string
  createdBy?: string
  visibility?: 'private' | 'shared' | (string & {})
  title?: string
  runtime?: string
  model?: string
  archived?: boolean
  activeTurnID?: string
  activeTurnStatus?: AgentTurnStatus
  activeRequestKind?: AgentRequestKind
  eventSeq?: number
  itemSeq?: number
  createdAt?: string
  updatedAt?: string
}

export interface AgentItem {
  id: string
  sessionID?: string
  seq?: number
  turnID?: string
  type: AgentItemType
  role?: string
  status: AgentItemStatus
  phase?: 'commentary' | 'final' | (string & {})
  content?: string
  data?: unknown
  createdAt?: string
  updatedAt?: string
}

export interface AgentTurn {
  id: string
  sessionID?: string
  actor?: string
  clientRequestID?: string
  status: AgentTurnStatus
  error?: { message?: string } | null
  createdAt?: string
  startedAt?: string
  finishedAt?: string
  workedMS?: number
}

export interface AgentSessionEvent {
  sessionID?: string
  seq: number
  turnID?: string
  itemID?: string
  type: string
  data?: unknown
  createdAt?: string
}

export interface AgentSessionSnapshot {
  session?: AgentSession
  items: AgentItem[]
  turns: AgentTurn[]
  requests: unknown[]
  events?: AgentSessionEvent[]
  eventSeq: number
  hasEarlier?: boolean
  truncated?: boolean
}

export interface AgentToolActivity {
  id: string
  name: string
  status: AgentItemStatus
  args?: string
  output?: string
  error?: string
  durationMS?: number
  row: AIActivityRow
}

export interface AgentTurnView {
  id: string
  userItem?: AgentItem
  userText: string
  assistantItem?: AgentItem
  assistantText: string
  activities: AgentToolActivity[]
  sources: CitedObject[]
  status: AgentTurnStatus
  inProgress: boolean
}

export type AgentSSEFrame = SSEFrame
export { parseSSEFrame }

export class AgentChatError extends Error {
  readonly status: number
  readonly code: string

  constructor(status: number, message: string, code = '') {
    super(message)
    this.name = 'AgentChatError'
    this.status = status
    this.code = code
  }
}

interface Envelope<T> {
  result?: T
  error?: { code?: string; message?: string; retryable?: boolean }
  message?: string
  reason?: string
}

function record(value: unknown): Record<string, unknown> {
  return value && typeof value === 'object' && !Array.isArray(value)
    ? value as Record<string, unknown>
    : {}
}

/** Parse and pretty-print JSON strings or values for readable disclosure display. */
export function formatStructuredValue(value: unknown): string {
  if (value === undefined || value === null || value === '') return ''
  if (typeof value === 'string') {
    const trimmed = value.trim()
    if (!trimmed) return ''
    if (trimmed.startsWith('{') || trimmed.startsWith('[')) {
      try {
        return JSON.stringify(JSON.parse(trimmed), null, 2)
      } catch {
        return value
      }
    }
    return value
  }
  try {
    return JSON.stringify(value, null, 2)
  } catch {
    return String(value)
  }
}

function activityStatusForTool(item: AgentItem, failed: boolean): AIActivityStatus {
  if (failed) return 'failed'
  if (item.status === 'in_progress') return 'running'
  if (item.status === 'completed') return 'succeeded'
  return item.status || 'idle'
}

function toolActivityFromItem(item: AgentItem): AgentToolActivity {
  const data = record(item.data)
  const failed = item.status === 'failed' || data.error === true
  const name = typeof data.name === 'string' && data.name ? data.name : 'tool'
  const id = typeof data.callID === 'string' && data.callID ? data.callID : item.id
  const args = formatStructuredValue(data.arguments ?? data.args)
  const output = item.status === 'in_progress'
    ? ''
    : (formatStructuredValue(item.content) || formatStructuredValue(data.result) || formatStructuredValue(data.output))
  const error = failed ? (output || 'Tool call failed') : undefined
  const durationMS = typeof data.durationMS === 'number' ? data.durationMS : undefined
  const status = activityStatusForTool(item, failed)

  const row: AIActivityRow = {
    id,
    title: name,
    status,
    busy: item.status === 'in_progress',
    error: failed,
    expandable: Boolean(args || output),
  }

  return {
    id,
    name,
    status: item.status,
    ...(args ? { args } : {}),
    ...(output && !failed ? { output } : {}),
    ...(error ? { error } : {}),
    ...(durationMS !== undefined ? { durationMS } : {}),
    row,
  }
}

function unwrapSessionsPage(result: unknown): AgentSessionsPage {
  if (Array.isArray(result)) return { items: result as AgentSession[] }
  const bag = record(result)
  const items = Array.isArray(bag.items) ? bag.items as AgentSession[] : []
  const cont = typeof bag.continue === 'string' && bag.continue ? bag.continue : undefined
  const matches = bag.matches && typeof bag.matches === 'object' && !Array.isArray(bag.matches)
    ? bag.matches as Record<string, AgentSessionMatch>
    : undefined
  return {
    items,
    ...(cont ? { continue: cont } : {}),
    ...(matches ? { matches } : {}),
  }
}

function unwrapSessions(result: unknown): AgentSession[] {
  return unwrapSessionsPage(result).items
}

function unwrapSnapshot(result: unknown): AgentSessionSnapshot {
  const bag = record(result)
  return {
    session: bag.session && typeof bag.session === 'object' ? bag.session as AgentSession : undefined,
    items: Array.isArray(bag.items) ? bag.items as AgentItem[] : [],
    turns: Array.isArray(bag.turns) ? bag.turns as AgentTurn[] : [],
    requests: Array.isArray(bag.requests) ? bag.requests : [],
    events: Array.isArray(bag.events) ? bag.events as AgentSessionEvent[] : undefined,
    eventSeq: typeof bag.eventSeq === 'number' ? bag.eventSeq : 0,
    ...(typeof bag.hasEarlier === 'boolean' ? { hasEarlier: bag.hasEarlier } : {}),
    ...(typeof bag.truncated === 'boolean' ? { truncated: bag.truncated } : {}),
  }
}

function findLastItem<T>(list: readonly T[], predicate: (value: T) => boolean): T | undefined {
  for (let i = list.length - 1; i >= 0; i--) {
    const candidate = list[i]
    if (candidate !== undefined && predicate(candidate)) return candidate
  }
  return undefined
}

/**
 * Group assistant-engine items into per-turn views:
 * - associates user text, tool calls, and settled assistant answer by `turnID`;
 * - filters out empty tool-dispatch commentary `agent_message` items;
 * - collects cited object evidence (`data.sources`) across all `tool_call` items
 *   in the turn so `#resource=o_...` references in the final reply resolve.
 */
export function projectAgentTurns(
  items: readonly AgentItem[],
  turns: readonly AgentTurn[] = [],
): AgentTurnView[] {
  const turnMeta = new Map<string, AgentTurn>()
  for (const t of turns) {
    if (t?.id) turnMeta.set(t.id, t)
  }

  const order: string[] = []
  const buckets = new Map<string, AgentItem[]>()
  let syntheticSeq = 0

  for (const item of items) {
    if (!item) continue
    let key = item.turnID
    if (!key) {
      if (item.type === 'user_message' || order.length === 0) {
        syntheticSeq++
        key = `turn-${syntheticSeq}`
      } else {
        key = order[order.length - 1]!
      }
    }
    let list = buckets.get(key)
    if (!list) {
      list = []
      buckets.set(key, list)
      order.push(key)
    }
    list.push(item)
  }

  const out: AgentTurnView[] = []
  for (const id of order) {
    const turnItems = buckets.get(id) ?? []
    const meta = turnMeta.get(id)
    const userItem = turnItems.find(item => item.type === 'user_message')
    const userText = (userItem?.content ?? '').trim()

    const activities: AgentToolActivity[] = []
    for (const item of turnItems) {
      if (item.type === 'tool_call') activities.push(toolActivityFromItem(item))
    }

    const messages = turnItems.filter(item =>
      item.type === 'agent_message' || (!item.type && item.role === 'assistant'),
    )
    const nonEmptyMessages = messages.filter(item => Boolean((item.content ?? '').trim()))
    const assistantItem =
      findLastItem(nonEmptyMessages, item => item.phase === 'final')
      ?? nonEmptyMessages[nonEmptyMessages.length - 1]
      ?? findLastItem(messages, item => item.status === 'in_progress')

    const assistantText = (assistantItem?.content ?? '').trim()
    const inProgress = Boolean(
      meta?.status === 'running'
      || meta?.status === 'queued'
      || meta?.status === 'waiting'
      || turnItems.some(item => item.status === 'in_progress'),
    )
    const status: AgentTurnStatus = meta?.status
      ?? (inProgress ? 'running' : 'completed')

    // Deduplicate provenance objects collected across completed tool calls.
    const sourcesByUID = new Map<string, CitedObject>()
    for (const cited of citedObjectsFromItems(turnItems)) {
      if (!sourcesByUID.has(cited.uid)) sourcesByUID.set(cited.uid, cited)
    }

    out.push({
      id,
      ...(userItem ? { userItem } : {}),
      userText,
      ...(assistantItem ? { assistantItem } : {}),
      assistantText,
      activities,
      sources: [...sourcesByUID.values()],
      status,
      inProgress,
    })
  }
  return out
}

function nextClientRequestID(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID()
  }
  return `req-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
}

export interface AgentChatClient {
  listSessions(input?: { limit?: number; archived?: boolean; query?: string; continue?: string }, signal?: AbortSignal): Promise<AgentSession[]>
  searchSessions(input: { query: string; limit?: number; archived?: boolean; continue?: string }, signal?: AbortSignal): Promise<AgentSessionsPage>
  createSession(input?: { id?: string; title?: string; visibility?: 'private' | 'shared'; model?: string; settings?: Record<string, unknown> }): Promise<AgentSession>
  editSession(sessionID: string, input: { title?: string; model?: string; settings?: Record<string, unknown>; archived?: boolean }, signal?: AbortSignal): Promise<AgentSession>
  discardSession(sessionID: string, signal?: AbortSignal): Promise<void>
  getSnapshot(sessionID: string, input?: { after?: number; before?: number; limit?: number }, signal?: AbortSignal): Promise<AgentSessionSnapshot>
  attachmentBytes(sessionID: string, id: string, signal?: AbortSignal): Promise<Blob>
  sendTurn(sessionID: string, content: string, opts?: { clientRequestID?: string; attachments?: string[]; skills?: string[]; data?: Record<string, unknown> }): Promise<AgentTurn | unknown>
  sendTurnWithItem?(sessionID: string, content: string, opts?: { clientRequestID?: string; attachments?: string[]; skills?: string[]; data?: Record<string, unknown> }): Promise<{ turn: AgentTurn; item?: Item }>
  steer(sessionID: string, content: string, opts?: { turnID?: string; clientRequestID?: string }): Promise<Item>
  respond(sessionID: string, input: { requestID: string; approved?: boolean; optionID?: string; answer?: string; note?: string }): Promise<Request>
  interrupt(sessionID: string, turnID?: string): Promise<unknown>
  events(
    sessionID: string,
    afterSequence: number,
    signal?: AbortSignal,
    onOpen?: () => void,
  ): AsyncGenerator<SessionEvent>
  subscribeEvents(
    sessionID: string,
    afterSequence: number,
    onEvent: (ev: AgentSessionEvent) => void,
    options?: { signal?: AbortSignal; onOpen?: () => void; onError?: (err: unknown) => void },
  ): Promise<void>
}

export function createAgentChatClient(
  ctx: Pick<AddonContext, 'fetch' | 'cluster'>,
  agentName: string,
): AgentChatClient {
  const cluster = encodeURIComponent(ctx.cluster)
  const agent = encodeURIComponent(agentName)
  const verbURL = (verb: string, query?: Record<string, string | number | undefined>) => {
    const base = `/clusters/${cluster}/apis/agents.ai.railgrid.ai/v1alpha1/agents/${agent}/${verb}`
    if (!query) return base
    const params = new URLSearchParams()
    for (const [k, v] of Object.entries(query)) {
      if (v !== undefined && v !== '') params.set(k, String(v))
    }
    const qs = params.toString()
    return qs ? `${base}?${qs}` : base
  }

  async function postVerb<T>(verb: string, input: unknown, signal?: AbortSignal): Promise<T> {
    const response = await ctx.fetch(verbURL(verb), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify({ input: input ?? {} }),
      signal,
    })
    const text = await response.text()
    let parsed: unknown = null
    let parseFailed = false
    if (text.trim()) {
      try {
        parsed = JSON.parse(text) as unknown
      } catch {
        parseFailed = true
      }
    }
    const envelope = typeof parsed === 'object' && parsed !== null && !Array.isArray(parsed)
      ? parsed as Envelope<T>
      : null
    if (!response.ok || envelope?.error) {
      const msg = envelope?.error?.message || envelope?.message || text.trim() || `HTTP ${response.status}`
      const code = envelope?.error?.code || envelope?.reason || ''
      throw new AgentChatError(response.status, msg, code)
    }
    if (parseFailed || (text.trim() && !envelope) || (response.status !== 204 && !text.trim())) {
      throw new AgentChatError(response.status, 'Response was not a valid JSON object', 'INVALID_JSON')
    }
    if (envelope && 'result' in envelope) {
      return (envelope.result ?? ({} as T)) as T
    }
    if (response.status === 204) {
      return {} as T
    }
    throw new AgentChatError(response.status, 'Response did not include a result field', 'INVALID_RESPONSE')
  }

  function requireAgentSession(res: unknown, action: string): AgentSession {
    const bag = record(res)
    if (typeof bag.id !== 'string' || !bag.id.trim()) {
      throw new AgentChatError(200, `${action} returned an invalid session response`, 'INVALID_RESPONSE')
    }
    return res as AgentSession
  }

  const sendTurnWithItem = async (
    sessionID: string,
    content: string,
    opts: { clientRequestID?: string; attachments?: string[]; skills?: string[]; data?: Record<string, unknown> } = {},
  ): Promise<{ turn: AgentTurn; item?: Item }> => {
    const payload: Record<string, unknown> = {
      sessionID,
      content,
      clientRequestID: opts.clientRequestID ?? nextClientRequestID(),
    }
    if (opts.attachments?.length) payload.attachments = opts.attachments
    if (opts.skills?.length || opts.data) {
      payload.data = opts.skills?.length ? { ...opts.data, skills: opts.skills } : opts.data
    }
    const res = await postVerb<{ turn?: AgentTurn; item?: Item }>('turn', payload)
    return {
      turn: (res?.turn ?? res) as AgentTurn,
      ...(res?.item ? { item: res.item } : {}),
    }
  }

  return {
    async listSessions(input = {}, signal) {
      const res = await postVerb<unknown>('session-list', input, signal)
      return unwrapSessions(res)
    },

    async searchSessions(input, signal) {
      const res = await postVerb<unknown>('session-list', input, signal)
      return unwrapSessionsPage(res)
    },

    async createSession(input = {}) {
      const res = await postVerb<unknown>('create-session', input)
      return requireAgentSession(res, 'createSession')
    },

    async editSession(sessionID, input, signal) {
      const sid = sessionID.trim()
      if (!sid) throw new AgentChatError(0, 'editSession requires a sessionID')
      const res = await postVerb<unknown>('edit-session', { ...input, sessionID: sid }, signal)
      return requireAgentSession(res, 'editSession')
    },

    async discardSession(sessionID, signal) {
      const sid = sessionID.trim()
      if (!sid) throw new AgentChatError(0, 'discardSession requires a sessionID')
      await postVerb<unknown>('discard-session', { sessionID: sid }, signal)
    },

    async getSnapshot(sessionID, input = {}, signal) {
      let limit = input.limit
      let halved = false
      for (;;) {
        try {
          const payload = limit !== undefined ? { sessionID, ...input, limit } : { sessionID, ...input }
          const snap = unwrapSnapshot(await postVerb<unknown>('item-list', payload, signal))
          if (
            halved
            && typeof snap.hasEarlier !== 'boolean'
            && !input.after
            && snap.items.length >= (limit ?? 0)
            && (snap.items[0]?.seq ?? 0) > 1
          ) {
            return { ...snap, hasEarlier: true, truncated: true }
          }
          return snap
        } catch (err) {
          if (err instanceof AgentChatError && err.code === 'result_limit' && !signal?.aborted) {
            const current = limit && limit > 0 ? limit : 100
            const nextLimit = Math.floor(current / 2)
            if (nextLimit >= 1) {
              limit = nextLimit
              halved = true
              continue
            }
          }
          throw err
        }
      }
    },

    async attachmentBytes(sessionID, id, signal) {
      const sid = sessionID.trim()
      const attID = encodeURIComponent(id.trim())
      if (!sid || !attID) throw new AgentChatError(0, 'attachmentBytes requires sessionID and id')
      const url = verbURL(`attachments/${attID}`, { sessionID: sid })
      const response = await ctx.fetch(url, { method: 'GET', headers: { Accept: '*/*' }, signal })
      if (!response.ok) {
        const text = await response.text().catch(() => '')
        throw new AgentChatError(response.status, text.trim() || `HTTP ${response.status}`)
      }
      return await response.blob()
    },

    sendTurnWithItem,

    async sendTurn(sessionID, content, opts = {}) {
      const res = await sendTurnWithItem(sessionID, content, opts)
      return res.turn
    },

    async steer(sessionID, content, opts = {}) {
      const payload: Record<string, unknown> = {
        sessionID,
        content,
        clientRequestID: opts.clientRequestID ?? nextClientRequestID(),
      }
      if (opts.turnID) payload.turnID = opts.turnID
      const res = await postVerb<{ item?: Item }>('steer', payload)
      return res?.item ?? (res as unknown as Item)
    },

    async respond(sessionID, input) {
      const res = await postVerb<{ request?: Request }>('respond', { sessionID, ...input })
      return res?.request ?? (res as unknown as Request)
    },

    async interrupt(sessionID, turnID) {
      return await postVerb('interrupt', turnID ? { sessionID, turnID } : { sessionID })
    },

    async *events(sessionID, afterSequence, signal, onOpen) {
      const response = await ctx.fetch(
        verbURL('events', { sessionID, afterSequence: afterSequence > 0 ? afterSequence : undefined }),
        { method: 'GET', headers: { Accept: 'text/event-stream' }, signal },
      )
      if (!response.ok) {
        const text = await response.text().catch(() => '')
        let envelope: Envelope<unknown> | null = null
        try {
          envelope = text ? JSON.parse(text) as Envelope<unknown> : null
        } catch {
          envelope = null
        }
        const msg = envelope?.error?.message || envelope?.message || text.trim() || `HTTP ${response.status}`
        const code = envelope?.error?.code || envelope?.reason || ''
        throw new AgentChatError(response.status, msg, code)
      }
      if (!response.body) {
        throw new AgentChatError(response.status, 'the events stream has no body')
      }
      if (signal?.aborted) {
        void response.body.cancel().catch(() => {})
        return
      }
      onOpen?.()
      for await (const frame of readSSE(response.body, signal)) {
        if (signal?.aborted) break
        if (!frame.data) continue
        let raw: unknown
        try {
          raw = JSON.parse(frame.data)
        } catch {
          continue
        }
        if (!raw || typeof raw !== 'object' || Array.isArray(raw)) continue
        const parsed = raw as SessionEvent
        if (typeof parsed.seq !== 'number' && frame.id) {
          const parsedID = Number(frame.id)
          if (Number.isFinite(parsedID)) parsed.seq = parsedID
        }
        if (!parsed.type && frame.event) parsed.type = frame.event
        yield parsed
      }
    },

    async subscribeEvents(sessionID, afterSequence, onEvent, options = {}) {
      const { signal, onOpen, onError } = options
      try {
        for await (const parsed of this.events(sessionID, afterSequence, signal, onOpen)) {
          if (signal?.aborted) break
          onEvent(parsed)
        }
      } catch (err) {
        if (signal?.aborted) return
        if (onError) onError(err)
        else throw err
      }
    },
  }
}
