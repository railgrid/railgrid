// The workbench's state, fed by the session's journal (the sessions/{name}
// `events` verb, whose tool items carry the action feed's payloads) and
// projected onto App Studio's view model: per turn the person's message, then
// the assistant's answer with its work (commentary, reasoning, action rows)
// as the progress trace above it.
//
// The journal is the shared engine's (pkg/addons/ai/assistant/types.go):
//
//   turn.started|running|continued|waiting|completed|failed|interrupted  {turn}
//   turn.steered                                               {item}
//   item.started|completed                                     {item}
//   item.delta                                                 {delta}   (itemID on the event)
//   approval.requested|resolved, input.requested|resolved      {request}
//   usage                                                      {usage}   (turnID on the event)
//   session.created|updated                                    {session}
//   x.apps.plan                                                {steps}   (turnID on the event)
//
// applyEvent folds one event into the state; project() draws the
// conversation. Neither does I/O, so a session replays from any point (an
// `items` page, then the journal after afterSequence) to the same view.

import { annotationsOf, type PreviewAnnotation } from '../annotations'
import type { AITurnProgressStatus } from '@portal/agentkit/conversation'
import { actionOfItem, isRecord } from './actionFeed'
import { parseAssistantExecDisclosure } from './execDisclosure'
import { parseAssistantPlan } from './plan'
import type {
  ActionRow, ExecDisclosure, Item, PendingRequest, Plan, Request, Session, SessionEvent, SessionSnapshot, TraceBlock, Turn, TurnStatus, Usage, ViewMessage,
} from './types'

export const PLAN_EVENT = 'x.apps.plan'

export interface AssistantState {
  sessionID: string
  // lastSeq is the highest journal sequence applied: where a dropped stream
  // resumes (afterSequence).
  lastSeq: number
  session?: Session
  items: Map<string, Item>
  turns: Map<string, Turn>
  requests: Map<string, Request>
  // plans is each turn's latest plan.
  plans: Map<string, Plan>
  // version changes on every applied change, for a view holding the state
  // in a shallowRef.
  version: number
}

export function emptyState(sessionID: string): AssistantState {
  return { sessionID, lastSeq: 0, items: new Map(), turns: new Map(), requests: new Map(), plans: new Map(), version: 0 }
}

function record(value: unknown): Record<string, unknown> {
  return isRecord(value) ? value : {}
}

function dropEmpty<T extends object>(value: T): Partial<T> {
  const out: Partial<T> = {}
  for (const [k, v] of Object.entries(value)) if (v !== undefined && v !== null && v !== '') (out as Record<string, unknown>)[k] = v
  return out
}

function upsertItem(state: AssistantState, item: Item): void {
  const prev = state.items.get(item.id)
  // A settled item never goes back to in progress: a replayed item.started
  // after its item.completed changes nothing.
  if (prev && prev.status !== 'in_progress' && item.status === 'in_progress') return
  const next: Item = prev ? { ...prev, ...dropEmpty(item) } : item
  if (!next.seq && prev?.seq) next.seq = prev.seq
  state.items.set(item.id, next)
  const request = requestOfItem(next)
  if (request) upsertRequest(state, request)
}

function isTerminalTurnStatus(status: TurnStatus | undefined): boolean {
  return status === 'completed' || status === 'failed' || status === 'interrupted'
}

function upsertTurn(state: AssistantState, turn: Turn): void {
  const prev = state.turns.get(turn.id)
  if (prev) {
    if (typeof prev.revision === 'number' && typeof turn.revision === 'number' && prev.revision > 0 && turn.revision > 0 && turn.revision < prev.revision) {
      return
    }
    if (isTerminalTurnStatus(prev.status) && !isTerminalTurnStatus(turn.status)) {
      return
    }
  }
  state.turns.set(turn.id, prev ? { ...prev, ...dropEmpty(turn) } : turn)
}

function upsertRequest(state: AssistantState, request: Request): void {
  const prev = state.requests.get(request.id)
  // A request leaves pending exactly once.
  if (prev && prev.state !== 'pending' && request.state === 'pending') return
  state.requests.set(request.id, prev ? { ...prev, ...dropEmpty(request) } : request)
}

// An approval or input item carries its request as its data.
function requestOfItem(item: Item): Request | null {
  if (item.type !== 'approval' && item.type !== 'input') return null
  const data = record(item.data)
  if (typeof data.id !== 'string' || !data.id) return null
  return data as unknown as Request
}

// applyItems folds a transcript page (the `items` verb) into the state.
export function applyItems(state: AssistantState, items: readonly Item[]): AssistantState {
  for (const item of items) upsertItem(state, item)
  if (items.length) state.version++
  return state
}

// applyTurn folds a turn the turn-status or active-turn verb answered.
export function applyTurn(state: AssistantState, turn: Turn, requests: readonly Request[] = []): AssistantState {
  upsertTurn(state, turn)
  for (const request of requests) upsertRequest(state, request)
  state.version++
  return state
}

// oldestItemSeq is the lowest item sequence in state, or 0 if none.
export function oldestItemSeq(state: AssistantState): number {
  let minSeq = 0
  for (const item of state.items.values()) {
    if (item.seq > 0 && (minSeq === 0 || item.seq < minSeq)) minSeq = item.seq
  }
  return minSeq
}

// applyHistoryPage folds an older snapshot page (`before=<seq>`) without
// touching lastSeq, active requests, plans, or session metadata so concurrent
// live SSE events remain intact.
export function applyHistoryPage(state: AssistantState, snapshot: SessionSnapshot): AssistantState {
  const turns = snapshot.turns ?? []
  const items = snapshot.items ?? []
  for (const turn of turns) upsertTurn(state, turn)
  for (const item of items) upsertItem(state, item)
  if (turns.length || items.length) state.version++
  return state
}

// applySnapshot folds an atomic session snapshot (session, items, turns,
// pending requests, active-turn extension events, and eventSeq) in one pass.
export function applySnapshot(state: AssistantState, snapshot: SessionSnapshot): AssistantState {
  if (snapshot.session) state.session = snapshot.session
  for (const turn of snapshot.turns ?? []) upsertTurn(state, turn)
  for (const item of snapshot.items ?? []) upsertItem(state, item)
  for (const request of snapshot.requests ?? []) upsertRequest(state, request)
  for (const event of snapshot.events ?? []) {
    if (event.type === PLAN_EVENT) {
      const plan = parseAssistantPlan(record(event.data))
      const turnID = event.turnID || activeTurn(state)?.id
      if (plan && turnID) state.plans.set(turnID, plan)
    }
  }
  if (typeof snapshot.eventSeq === 'number' && snapshot.eventSeq > state.lastSeq) {
    state.lastSeq = snapshot.eventSeq
  }
  state.version++
  return state
}

// applyEvent folds one journal event in. An event at or below lastSeq was
// already applied (a stream resumed with an overlap) and is ignored, as is
// another add-on's x.<addon>.<name> event.
export function applyEvent(state: AssistantState, event: SessionEvent): AssistantState {
  if (event.seq && event.seq <= state.lastSeq) return state
  if (event.sessionID && event.sessionID !== state.sessionID) return state
  const data = record(event.data)
  switch (event.type) {
    case 'session.created':
    case 'session.updated':
      if (isRecord(data.session)) state.session = data.session as unknown as Session
      break
    case 'turn.started':
    case 'turn.running':
    case 'turn.continued':
    case 'turn.waiting':
    case 'turn.completed':
    case 'turn.failed':
    case 'turn.interrupted':
      if (isRecord(data.turn)) upsertTurn(state, data.turn as unknown as Turn)
      if (isRecord(data.request)) upsertRequest(state, data.request as unknown as Request)
      break
    case 'turn.steered':
    case 'item.started':
    case 'item.completed':
      if (isRecord(data.item)) upsertItem(state, data.item as unknown as Item)
      break
    case 'item.delta': {
      const item = event.itemID ? state.items.get(event.itemID) : undefined
      const delta = typeof data.delta === 'string' ? data.delta : ''
      // A delta after its item settled is already in the settled content.
      if (item && item.status === 'in_progress' && delta) state.items.set(item.id, { ...item, content: (item.content ?? '') + delta })
      break
    }
    case 'approval.requested':
    case 'approval.resolved':
    case 'input.requested':
    case 'input.resolved':
      if (isRecord(data.request)) upsertRequest(state, data.request as unknown as Request)
      break
    case 'usage': {
      const turn = event.turnID ? state.turns.get(event.turnID) : undefined
      if (turn && isRecord(data.usage)) state.turns.set(turn.id, { ...turn, usage: data.usage as unknown as Usage })
      break
    }
    case PLAN_EVENT: {
      const plan = parseAssistantPlan(data)
      const turnID = event.turnID || activeTurn(state)?.id
      if (plan && turnID) state.plans.set(turnID, plan)
      break
    }
    default:
      break
  }
  if (event.seq) state.lastSeq = Math.max(state.lastSeq, event.seq)
  state.version++
  return state
}

export function isTurnActive(turn: Turn | undefined): boolean {
  return !!turn && (turn.status === 'queued' || turn.status === 'running' || turn.status === 'waiting')
}

// activeTurn is the session's one active turn, if any.
export function activeTurn(state: AssistantState): Turn | undefined {
  let found: Turn | undefined
  for (const turn of state.turns.values()) {
    if (isTurnActive(turn) && (!found || turn.createdAt > found.createdAt)) found = turn
  }
  return found
}

// latestTurn is the most recent turn: the one `continue` resumes.
export function latestTurn(state: AssistantState): Turn | undefined {
  let found: Turn | undefined
  for (const turn of state.turns.values()) if (!found || turn.createdAt > found.createdAt) found = turn
  return found
}

// canContinue: the latest turn was stopped or failed and nothing runs.
export function canContinue(state: AssistantState): Turn | undefined {
  if (activeTurn(state)) return undefined
  const latest = latestTurn(state)
  return latest && (latest.status === 'interrupted' || latest.status === 'failed') ? latest : undefined
}

// activePlan is the plan of the turn in flight: v1 showed the plan only
// while its run was live.
export function activePlan(state: AssistantState): { turnID: string; plan: Plan } | undefined {
  const turn = activeTurn(state)
  const plan = turn ? state.plans.get(turn.id) : undefined
  return turn && plan ? { turnID: turn.id, plan } : undefined
}

export function progressStatus(status: TurnStatus | undefined, cancelRequested?: boolean): AITurnProgressStatus {
  switch (status) {
    case 'queued': return cancelRequested ? 'stopping' : 'pending'
    case 'running': return cancelRequested ? 'stopping' : 'running'
    case 'waiting': return cancelRequested ? 'stopping' : 'waiting'
    case 'completed': return 'completed'
    case 'failed': return 'failed'
    case 'interrupted': return 'interrupted'
    default: return 'pending'
  }
}

// ---- requests ---------------------------------------------------------------

interface ApprovalPayload {
  tool: string
  args: Record<string, unknown>
  reason: string
}

function approvalPayload(request: Request): ApprovalPayload {
  const payload = record(request.payload)
  let args: Record<string, unknown> = {}
  if (isRecord(payload.args)) args = payload.args
  else if (typeof payload.args === 'string') {
    try { args = record(JSON.parse(payload.args)) } catch { args = {} }
  }
  return {
    tool: typeof payload.tool === 'string' ? payload.tool : '',
    args,
    reason: typeof payload.reason === 'string' ? payload.reason : '',
  }
}

function baseTool(name: string): string {
  const i = name.lastIndexOf('.')
  return i >= 0 ? name.slice(i + 1) : name
}

// execOfApproval is the exec disclosure an exec_command approval shows, from
// the call it would authorize, validated as strictly as a served one.
function execOfApproval(p: ApprovalPayload): ExecDisclosure | undefined {
  if (baseTool(p.tool) !== 'exec_command') return undefined
  const { argv, component, workdir, timeoutSeconds } = p.args
  return parseAssistantExecDisclosure({
    ...(Array.isArray(argv) ? { argv } : {}),
    ...(typeof component === 'string' && component ? { component } : {}),
    ...(typeof workdir === 'string' ? { workdir } : {}),
    ...(typeof timeoutSeconds === 'number' && timeoutSeconds > 0 ? { timeoutSeconds } : {}),
    status: 'permission_required',
  })
}

function targetOfApproval(p: ApprovalPayload): string {
  for (const key of ['path', 'file', 'target', 'component']) {
    const value = p.args[key]
    if (typeof value === 'string' && value.trim() && value.length <= 240) return value.trim()
  }
  return ''
}

// toolLabel is a tool name as a person reads it: read_file -> Read file.
export function toolLabel(name: string): string {
  const base = baseTool(name).replace(/[_-]+/g, ' ').trim()
  return base ? base[0].toUpperCase() + base.slice(1) : 'Tool'
}

export function pendingRequestView(request: Request): PendingRequest {
  if (request.kind === 'input') {
    const prompt = request.prompt?.trim() || 'The assistant needs more information.'
    const payload = record(request.payload)
    const rawQuestions = Array.isArray(payload.questions) ? payload.questions : []
    const parsedQuestions: NonNullable<PendingRequest['questions']> = []
    for (let index = 0; index < rawQuestions.length; index++) {
      const q = record(rawQuestions[index])
      const text = typeof q.question === 'string' ? q.question.trim() : ''
      if (!text) continue
      const id = typeof q.id === 'string' && q.id.trim() ? q.id.trim() : `q${index + 1}`
      const header = typeof q.header === 'string' && q.header.trim() ? q.header.trim() : undefined
      const options = Array.isArray(q.options)
        ? q.options
          .map(o => record(o))
          .filter(o => typeof o.label === 'string' && o.label.trim())
          .map(o => ({
            label: (o.label as string).trim(),
            ...(typeof o.description === 'string' && o.description.trim() ? { description: o.description.trim() } : {}),
          }))
        : undefined
      parsedQuestions.push({
        id,
        ...(header ? { header } : {}),
        question: text,
        ...(options?.length ? { options } : {}),
        ...(typeof q.isOther === 'boolean' ? { isOther: q.isOther } : { isOther: true }),
      })
    }
    return {
      requestID: request.id, turnID: request.turnID, kind: 'follow_up',
      title: 'Clarification needed',
      description: 'App Studio needs a little more information before continuing.',
      questions: parsedQuestions.length ? parsedQuestions : [{ id: 'answer', question: prompt, isOther: true }],
    }
  }
  const p = approvalPayload(request)
  const exec = execOfApproval(p)
  const execDisclosureInvalid = baseTool(p.tool) === 'exec_command' && !exec
  const target = targetOfApproval(p)
  return {
    requestID: request.id, turnID: request.turnID, kind: 'permission',
    title: 'Approval required',
    description: p.reason || (p.tool ? `${toolLabel(p.tool)}${target ? ` · ${target}` : ''}` : request.prompt || 'Review this action before it runs.'),
    ...(p.tool ? { tool: p.tool } : {}),
    ...(target ? { target } : {}),
    ...(exec ? { exec } : {}),
    ...(execDisclosureInvalid ? { execDisclosureInvalid: true } : {}),
  }
}

// pendingRequests are the approvals and questions the session waits on now,
// oldest first.
export function pendingRequests(state: AssistantState): Request[] {
  return [...state.requests.values()]
    .filter(request => request.state === 'pending' && isTurnActive(state.turns.get(request.turnID) ?? inferredTurn(state, request.turnID)))
    .sort((a, b) => a.createdAt.localeCompare(b.createdAt))
}

function inferredTurn(state: AssistantState, turnID: string): Turn {
  const items = [...state.items.values()].filter(item => item.turnID === turnID)
  const active = items.some(item => item.status === 'in_progress')
  return { id: turnID, sessionID: state.sessionID, actor: '', status: active ? 'running' : 'completed', createdAt: items[0]?.createdAt ?? '' }
}

// ---- the projection -----------------------------------------------------------

interface Segment {
  id: string
  trace: TraceBlock[]
  // messages are the segment's agent messages not yet known to be
  // commentary: the last of them is the answer unless more work follows.
  messages: Item[]
  createdAt?: string
}

function newSegment(id: string): Segment {
  return { id, trace: [], messages: [] }
}

function pushProgress(segment: Segment, item: Item): void {
  if (item.content?.trim()) segment.trace.push({ kind: 'progress', key: item.id, message: item.content })
}

function pushAction(segment: Segment, row: ActionRow): void {
  const last = segment.trace[segment.trace.length - 1]
  if (last?.kind === 'actions') last.items.push(row)
  else segment.trace.push({ kind: 'actions', key: `actions-${row.itemID}`, items: [row] })
}

// settleMessages moves the segment's messages so far into the trace: the
// model kept working after them, so they were commentary.
function settleMessages(segment: Segment): void {
  for (const item of segment.messages) pushProgress(segment, item)
  segment.messages = []
}

function isSteer(item: Item): boolean {
  return record(item.data).steer === true
}

// attachmentsOf is the uploads a user message carried: the engine names
// them under its data's "attachments".
export function attachmentsOf(item: Item): string[] {
  const ids = record(item.data).attachments
  return Array.isArray(ids) ? ids.filter((id): id is string => typeof id === 'string' && id !== '') : []
}

// project is the conversation, oldest first.
export function project(state: AssistantState): ViewMessage[] {
  const byTurn = new Map<string, Item[]>()
  const order: { key: string; seq: number; at: string }[] = []
  const loose: Item[] = []
  for (const item of [...state.items.values()].sort((a, b) => a.seq - b.seq)) {
    if (!item.turnID) {
      loose.push(item)
      continue
    }
    let list = byTurn.get(item.turnID)
    if (!list) {
      list = []
      byTurn.set(item.turnID, list)
      order.push({ key: item.turnID, seq: item.seq, at: item.createdAt })
    }
    list.push(item)
  }
  // A turn the journal announced before any of its items arrived.
  for (const turn of state.turns.values()) {
    if (!byTurn.has(turn.id)) {
      byTurn.set(turn.id, [])
      order.push({ key: turn.id, seq: Number.MAX_SAFE_INTEGER, at: turn.createdAt })
    }
  }
  order.sort((a, b) => a.seq - b.seq || a.at.localeCompare(b.at))

  const out: ViewMessage[] = []
  for (const item of loose) {
    if (item.type === 'user_message' && item.content) out.push({ id: item.id, role: 'user', content: item.content, createdAt: item.createdAt, ...withAttachments(item) })
  }
  for (const { key } of order) out.push(...projectTurn(state, key, byTurn.get(key) ?? []))
  return out
}

function projectTurn(state: AssistantState, turnID: string, items: Item[]): ViewMessage[] {
  const turn = state.turns.get(turnID) ?? inferredTurn(state, turnID)
  const out: ViewMessage[] = []
  let segment = newSegment(`turn:${turnID}`)
  let segments = 0
  let sawInput = false
  const rotate = (id: string) => {
    const message = flush(segment, turn, false)
    if (message) out.push(message)
    segments++
    segment = newSegment(`turn:${turnID}:${segments}:${id}`)
  }

  for (const item of items) {
    switch (item.type) {
      case 'user_message':
        if (isSteer(item)) {
          // Steering splits the answer where it arrived, as v1 rotated the
          // assistant segment while keeping the turn.
          rotate(item.id)
          out.push({ id: item.id, role: 'user', content: item.content ?? '', createdAt: item.createdAt, turnID, steer: true, actorID: turn.actor })
        } else if (!sawInput) {
          sawInput = true
          const attached = withAttachments(item)
          if (item.content || attached.attachments || attached.annotations) out.push({ id: item.id, role: 'user', content: item.content ?? '', createdAt: item.createdAt, turnID, actorID: turn.actor, ...attached })
        }
        break
      case 'agent_message':
        segment.createdAt ??= item.createdAt
        if (item.phase === 'commentary') pushProgress(segment, item)
        else if (item.content || item.status === 'in_progress') segment.messages.push(item)
        break
      case 'reasoning':
        segment.createdAt ??= item.createdAt
        if (item.content?.trim()) segment.trace.push({ kind: 'reasoning', key: item.id, message: item.content })
        break
      case 'tool_call':
      case 'approval': {
        // An approval's row is the feed's, as the request stands: waiting,
        // refused or canceled, and none once approved (the call's own row
        // follows).
        segment.createdAt ??= item.createdAt
        settleMessages(segment)
        const row = actionOfItem(item)
        if (row) pushAction(segment, row)
        break
      }
      case 'notice':
        pushProgress(segment, item)
        break
      case 'input': {
        const request = state.requests.get(record(item.data).id as string) ?? requestOfItem(item)
        if (!request) break
        settleMessages(segment)
        if (request.state === 'resolved') {
          // The answer splits the turn, as v1's transcript did.
          rotate(item.id)
          out.push({
            id: `answer:${item.id}`, role: 'user', content: request.response?.answer ?? '', questionPrompt: request.prompt || item.content || '',
            createdAt: request.resolvedAt || item.updatedAt, turnID, actorID: request.resolvedBy,
          })
        } else if (request.state === 'pending') {
          pushAction(segment, {
            id: `input-${request.id}`, itemID: item.id, tool: 'ask_user', kind: 'clarify', status: 'waiting', severity: 'attention',
            title: 'Waiting for your answer', sequence: item.seq,
          })
        }
        break
      }
      default:
        // compaction is the model's bookkeeping, not the conversation's.
        break
    }
  }
  const last = flush(segment, turn, true)
  if (last) out.push(last)
  return out
}

function withAttachments(item: Item): { attachments?: string[]; annotations?: PreviewAnnotation[] } {
  const ids = attachmentsOf(item)
  const annotations = annotationsOf(item.data)
  return { ...(ids.length ? { attachments: ids } : {}), ...(annotations.length ? { annotations } : {}) }
}

function flush(segment: Segment, turn: Turn, final: boolean): ViewMessage | undefined {
  const answers = segment.messages
  const answer = answers[answers.length - 1]
  for (const item of answers) if (item !== answer) pushProgress(segment, item)
  const active = isTurnActive(turn)
  if (!final && !answer && segment.trace.length === 0) return undefined
  if (final && !active && !answer && segment.trace.length === 0 && turn.status === 'completed') return undefined
  const status = final ? progressStatus(turn.status, turn.cancelRequested) : 'completed'
  const message: ViewMessage = {
    id: segment.id,
    role: 'assistant',
    turnID: turn.id,
    content: answer?.content ?? '',
    createdAt: segment.createdAt || turn.createdAt,
    status,
    streaming: final && active,
    final,
    trace: segment.trace,
    startedAt: turn.startedAt || turn.createdAt,
    mode: turn.mode,
  }
  if (final) {
    if (turn.workedMS !== undefined) message.workedMS = turn.workedMS
    if (turn.status === 'failed') message.error = turn.error?.message || 'The turn failed.'
    const usage = turn.usage
    if (usage && (usage.inputTokens || usage.outputTokens || usage.usdMicros)) message.usage = usage
  }
  return message
}

// ---- optimistic messages ----------------------------------------------------

// OptimisticMessage is a message sent and not yet in the journal; turnID is
// set once the verb answered.
export interface OptimisticMessage {
  id: string
  content: string
  createdAt: string
  actorID?: string
  turnID?: string
  steer?: boolean
  attachments?: string[]
  annotations?: PreviewAnnotation[]
}

function delivered(messages: readonly ViewMessage[]): Set<string> {
  const ids = new Set<string>()
  for (const m of messages) {
    if (m.role !== 'user' || !m.turnID) continue
    ids.add(m.steer ? `steer:${m.content}` : m.turnID)
  }
  return ids
}

function isDelivered(ids: Set<string>, message: OptimisticMessage): boolean {
  if (message.steer) return ids.has(`steer:${message.content}`)
  return !!message.turnID && ids.has(message.turnID)
}

// mergeOptimistic appends the sent messages the journal does not show yet.
export function mergeOptimistic(messages: readonly ViewMessage[], pending: readonly OptimisticMessage[]): ViewMessage[] {
  const ids = delivered(messages)
  const out = [...messages]
  for (const message of pending) {
    if (isDelivered(ids, message)) continue
    out.push({
      id: message.id, role: 'user', content: message.content, createdAt: message.createdAt, actorID: message.actorID, steer: message.steer, optimistic: true,
      ...(message.attachments?.length ? { attachments: message.attachments } : {}),
      ...(message.annotations?.length ? { annotations: message.annotations } : {}),
    })
  }
  return out
}

// settledOptimistic drops the optimistic messages the journal now shows.
export function settledOptimistic(messages: readonly ViewMessage[], pending: readonly OptimisticMessage[]): OptimisticMessage[] {
  const ids = delivered(messages)
  return pending.filter(message => !isDelivered(ids, message))
}

// workingLabel is the line under the transcript while a turn holds the
// session (v1's conversationWorkingLabel).
export function workingLabel(turn: Turn | undefined, opts: { stopping?: boolean; reconnecting?: boolean; waitingOn?: 'approval' | 'input' } = {}): string {
  if (!turn || !isTurnActive(turn)) return ''
  if (opts.stopping || turn.cancelRequested) return 'Stopping…'
  if (opts.reconnecting) return 'Reconnecting'
  if (opts.waitingOn === 'approval') return 'Waiting for approval'
  if (opts.waitingOn === 'input') return 'Waiting for your answer'
  return 'Running'
}

// changedPaths are the working-copy paths a settled tool item changed.
export function changedPaths(item: Item): string[] {
  if (item.type !== 'tool_call' || item.status === 'in_progress') return []
  const row = actionOfItem(item)
  const m = row?.mutation
  if (!m?.changed) return []
  const paths = new Set<string>()
  for (const p of [m.path, m.previousPath, ...(m.paths ?? [])]) if (p) paths.add(p)
  return [...paths]
}
