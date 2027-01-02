// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// The chat's state, fed by the assistant engine's session journal (the
// `events` verb) and projected onto the messages the chat components render.
//
// v1 spoke its own chat grammar (tool_start, tool_end, approval frames…); v2
// has one journal for every add-on (pkg/addons/ai/assistant/types.go):
//
//   turn.started|running|continued|waiting|completed|failed|interrupted  {turn}
//   turn.steered                                               {item}
//   item.started|completed                                     {item}
//   item.delta                                                 {delta}   (itemID on the event)
//   approval.requested|resolved, input.requested|resolved      {request}
//   usage                                                      {usage}   (turnID on the event)
//   session.created|updated                                    {session}
//
// applyEvent folds one event into a ChatState; project() turns the state
// into ChatMessage[]. Neither does any I/O, so a session can be replayed from
// any point and the result tested.

import type {
  AgentQuestion, AvailableCommand, ChatMessage, ChatProgress, ChatTraceBlock, ConfigOption, ConfigOptionValue, ContextUsage, DelegatedCall, Item, PendingApproval, PlanReviewCard, PreviewAnnotation, Request, Session, SessionEvent, SessionSnapshot, SubagentCall, SubagentStatus, SubagentStep, SubagentTurn, ToolCall, ToolDiff, ToolLocation, ToolUI, Turn,
  TurnStatus, Usage,
} from './types'
import { MAX_AGENTKIT_QUOTE_CHIPS, normalizeAgentKitCommandID, sanitizeAgentKitCommandPart, sanitizeAgentKitQuotePart, type AgentKitComposerPart } from '../composer'
import { isAITurnProgressActive, type AIMarkdownPlanView, type AIPlanStepStatus, type AIPlanStepView, type AIPlanView, type AITurnProgressStatus } from '../conversation'
import { compareTimestamps, isTimestampNewer } from './sessionFreshness'
import { questionPresentation } from './question'

export interface ChatState {
  sessionID: string
  // lastSeq is the highest event sequence applied: where a dropped stream
  // resumes (afterSequence).
  lastSeq: number
  session?: Session
  // sessionMetadataVersion increments only on session.created / session.updated
  // events so consumers can distinguish server session replacements from
  // monotonic updatedAt/eventSeq advancement on non-session events.
  sessionMetadataVersion?: number
  // pullRequestsVersion increments on x.agents.pull_requests ephemeral events
  // so the UI re-fetches server-tracked PRs without scanning items locally.
  pullRequestsVersion?: number
  items: Map<string, Item>
  turns: Map<string, Turn>
  requests: Map<string, Request>
  plans: Map<string, AIPlanView>
  markdownPlans: Map<string, Map<string, AIMarkdownPlanView>>
  modes: Map<string, string>
  focuses: Map<string, string>
  focusMeta?: Map<string, { eventSeq?: number; updatedAt?: string }>
  subagentLifecycleMeta?: Map<string, { eventSeq?: number; updatedAt?: string }>
  configOptions?: ConfigOption[]
  availableCommands?: AvailableCommand[]
  contextUsage?: ContextUsage
  // version changes on every applied change, for a view that holds the state
  // in a shallowRef.
  version: number
  // Ephemeral live-only items carry seq 0 so durable pagination cursors ignore
  // them; their display placement is anchored here by (afterSeq, ordinal).
  ephemeralOrder?: Map<string, { afterSeq: number; ordinal: number }>
  ephemeralCounter?: number
  // Ephemeral live-only subagent reasoning steps keyed by subagent itemID -> stepID.
  ephemeralSubagentReasoning?: Map<string, Map<string, { id: string; text: string; afterStepID: string; ordinal: number }>>
}

export {
  formatPullRequestNumber,
  openPullRequestExternal,
  pullRequestStateLabel,
} from './pullRequests'

export function emptyChatState(sessionID: string): ChatState {
  return {
    sessionID,
    lastSeq: 0,
    items: new Map(),
    turns: new Map(),
    requests: new Map(),
    plans: new Map(),
    markdownPlans: new Map(),
    modes: new Map(),
    focuses: new Map(),
    focusMeta: new Map(),
    subagentLifecycleMeta: new Map(),
    version: 0,
    ephemeralOrder: new Map(),
    ephemeralCounter: 0,
    ephemeralSubagentReasoning: new Map(),
  }
}

function record(value: unknown): Record<string, unknown> {
  return value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : {}
}

function upsertItem(state: ChatState, item: Item): void {
  const prev = state.items.get(item.id)
  // A settled item never goes back to in progress: a replayed item.started
  // after its item.completed changes nothing.
  if (prev && prev.status !== 'in_progress' && item.status === 'in_progress') return
  // The store's UpdateItem may leave out what it did not change, while
  // subagent items carry their complete snapshot in data and content.
  let next: Item
  if (prev) {
    const merged: Item = { ...prev, ...dropUndefined(item) }
    if (item.type === 'subagent') {
      if (item.data !== undefined) merged.data = item.data
      if (item.content !== undefined) merged.content = item.content
    }
    next = merged
  } else {
    next = item
  }
  if (!next.seq && prev?.seq) next.seq = prev.seq
  if (!next.seq) {
    state.ephemeralOrder ??= new Map()
    if (!state.ephemeralOrder.has(next.id)) {
      const meta = record(next.data)
      let afterSeq: number
      if (typeof meta.afterSeq === 'number' && Number.isFinite(meta.afterSeq) && meta.afterSeq >= 0) {
        afterSeq = meta.afterSeq
      } else {
        let maxTurnSeq = 0
        let maxAllSeq = 0
        for (const existing of state.items.values()) {
          if (existing.seq > 0 && Number.isInteger(existing.seq)) {
            if (existing.seq > maxAllSeq) maxAllSeq = existing.seq
            if (next.turnID && existing.turnID === next.turnID && existing.seq > maxTurnSeq) {
              maxTurnSeq = existing.seq
            }
          }
        }
        afterSeq = next.turnID && maxTurnSeq > 0 ? maxTurnSeq : maxAllSeq
      }
      const ordinal = (state.ephemeralCounter ?? 0) + 1
      state.ephemeralCounter = ordinal
      state.ephemeralOrder.set(next.id, { afterSeq, ordinal })
    }
  }
  state.items.set(item.id, next)
  const request = requestOfItem(next)
  if (request) upsertRequest(state, request)
}

function dropUndefined<T extends object>(value: T): Partial<T> {
  const out: Partial<T> = {}
  for (const [k, v] of Object.entries(value)) if (v !== undefined && v !== null && v !== '') (out as Record<string, unknown>)[k] = v
  return out
}

function isTerminalTurnStatus(status: TurnStatus | undefined): boolean {
  return status === 'completed' || status === 'failed' || status === 'interrupted'
}

function upsertTurn(state: ChatState, turn: Turn): void {
  const prev = state.turns.get(turn.id)
  if (prev) {
    if (typeof prev.revision === 'number' && typeof turn.revision === 'number' && prev.revision > 0 && turn.revision > 0 && turn.revision < prev.revision) {
      return
    }
    if (isTerminalTurnStatus(prev.status) && !isTerminalTurnStatus(turn.status)) {
      return
    }
  }
  const next = prev ? { ...prev, ...dropUndefined(turn) } : turn
  state.turns.set(turn.id, next)
  if (isTerminalTurnStatus(next.status)) {
    settleEphemeralReasoningForTurn(state, next.id, next.status)
  }
}

function upsertRequest(state: ChatState, request: Request): void {
  const prev = state.requests.get(request.id)
  // A request leaves pending exactly once.
  if (prev && prev.state !== 'pending' && request.state === 'pending') return
  state.requests.set(request.id, prev ? { ...prev, ...dropUndefined(request) } : request)
}

// The approval and input items carry their request as data.
function requestOfItem(item: Item): Request | null {
  if (item.type !== 'approval' && item.type !== 'input') return null
  const data = record(item.data)
  if (typeof data.id !== 'string' || !data.id) return null
  return data as unknown as Request
}

// applyItems folds transcript items (the `item-list` verb, or a run's trace) into
// the state.
export function applyItems(state: ChatState, items: readonly Item[]): ChatState {
  for (const item of items) upsertItem(state, item)
  if (items.length) state.version++
  return state
}

export function applyTurn(state: ChatState, turn: Turn): ChatState {
  upsertTurn(state, turn)
  state.version++
  return state
}

export function applyRequests(state: ChatState, requests: readonly Request[]): ChatState {
  for (const request of requests) upsertRequest(state, request)
  if (requests.length) state.version++
  return state
}

function settleEphemeralReasoningForTurn(state: ChatState, turnID: string, status: TurnStatus): void {
  if (!turnID || !isTerminalTurnStatus(status)) return
  const nextStatus = status === 'failed' ? 'failed' : 'completed'
  for (const [id, item] of state.items.entries()) {
    if (!item.seq && item.turnID === turnID && item.type === 'reasoning' && item.status === 'in_progress') {
      state.items.set(id, { ...item, status: nextStatus })
    }
  }
}

function itemSortKey(state: ChatState, item: Item): [number, number] {
  if (item.seq > 0) return [item.seq, 0]
  const entry = state.ephemeralOrder?.get(item.id)
  return entry ? [entry.afterSeq, entry.ordinal] : [0, 0]
}

function compareItems(state: ChatState, a: Item, b: Item): number {
  const [aSeq, aOrd] = itemSortKey(state, a)
  const [bSeq, bOrd] = itemSortKey(state, b)
  return aSeq - bSeq || aOrd - bOrd
}

// oldestItemSeq is the lowest item sequence in state, or 0 if none.
export function oldestItemSeq(state: ChatState): number {
  let minSeq = 0
  for (const item of state.items.values()) {
    if (item.seq > 0 && Number.isInteger(item.seq) && (minSeq === 0 || item.seq < minSeq)) minSeq = item.seq
  }
  return minSeq
}

// applyHistoryPage folds an older snapshot page (`before=<seq>`) without
// touching lastSeq, pending requests, or session metadata so concurrent live
// SSE events remain intact.
export function applyHistoryPage(state: ChatState, snapshot: SessionSnapshot): ChatState {
  const turns = snapshot.turns ?? []
  const items = snapshot.items ?? []
  for (const turn of turns) upsertTurn(state, turn)
  for (const item of items) upsertItem(state, item)
  if (turns.length || items.length) state.version++
  return state
}

function parsePlanData(raw: Record<string, unknown>): AIPlanView | undefined {
  const list = Array.isArray(raw.steps) ? raw.steps : (Array.isArray(raw.entries) ? raw.entries : undefined)
  if (!list) return undefined
  const steps: AIPlanStepView[] = []
  for (const entry of list.slice(0, 32)) {
    const obj = record(entry)
    const content = typeof obj.content === 'string' ? obj.content.trim() : ''
    if (!content) continue
    const rawStatus = typeof obj.status === 'string' ? obj.status.trim().toLowerCase() : 'pending'
    const status: AIPlanStepStatus = rawStatus === 'in_progress' ? 'in_progress' : rawStatus === 'completed' ? 'completed' : 'pending'
    const activeForm = typeof obj.activeForm === 'string' && obj.activeForm.trim() ? obj.activeForm.trim() : undefined
    steps.push({ content, status, ...(activeForm ? { activeForm } : {}) })
  }
  const id = typeof raw.planId === 'string' && raw.planId.trim() ? raw.planId.trim() : undefined
  return steps.length ? { ...(id ? { id } : {}), steps } : undefined
}

function parseModeData(raw: Record<string, unknown>): string | undefined {
  const mode = typeof raw.mode === 'string' ? raw.mode.trim() : ''
  return mode || undefined
}

function parseFocusData(raw: Record<string, unknown>): string | undefined {
  const focus = typeof raw.focus === 'string' ? raw.focus.trim() : ''
  return focus || undefined
}

function parseMarkdownPlanData(raw: Record<string, unknown>): AIMarkdownPlanView | undefined {
  const content = typeof raw.content === 'string' ? raw.content : ''
  if (!content.trim()) return undefined
  const id = typeof raw.planId === 'string' && raw.planId.trim() ? raw.planId.trim() : 'default'
  const title = typeof raw.title === 'string' && raw.title.trim() ? raw.title.trim() : undefined
  const path = typeof raw.path === 'string' && raw.path.trim() ? raw.path.trim() : undefined
  return {
    id,
    content,
    ...(title ? { title } : {}),
    ...(path ? { path } : {}),
  }
}

function parseConfigOptionsData(raw: Record<string, unknown>): ConfigOption[] | undefined {
  const list = Array.isArray(raw.options) ? raw.options : undefined
  if (!list) return undefined
  const out: ConfigOption[] = []
  for (const entry of list.slice(0, 32)) {
    const obj = record(entry)
    const id = typeof obj.id === 'string' ? obj.id.trim() : ''
    const currentValue = typeof obj.currentValue === 'string' ? obj.currentValue.trim() : ''
    if (!id) continue
    const name = typeof obj.name === 'string' && obj.name.trim() ? obj.name.trim() : undefined
    const category = typeof obj.category === 'string' && obj.category.trim() ? obj.category.trim() : undefined
    const type = typeof obj.type === 'string' && obj.type.trim() ? obj.type.trim() : undefined
    const rawValues = Array.isArray(obj.options) ? obj.options : undefined
    const options: ConfigOptionValue[] | undefined = rawValues
      ? rawValues.slice(0, 64).flatMap(item => {
        const opt = record(item)
        const value = typeof opt.value === 'string' ? opt.value.trim() : ''
        if (!value) return []
        const optName = typeof opt.name === 'string' && opt.name.trim() ? opt.name.trim() : undefined
        const description = typeof opt.description === 'string' && opt.description.trim() ? opt.description.trim() : undefined
        return [{ value, ...(optName ? { name: optName } : {}), ...(description ? { description } : {}) }]
      })
      : undefined
    out.push({
      id,
      currentValue,
      ...(name ? { name } : {}),
      ...(category ? { category } : {}),
      ...(type ? { type } : {}),
      ...(options?.length ? { options } : {}),
    })
  }
  return out.length ? out : undefined
}

function parseAvailableCommandsData(raw: Record<string, unknown>): AvailableCommand[] | undefined {
  const list = Array.isArray(raw.commands) ? raw.commands : undefined
  if (!list) return undefined
  const out: AvailableCommand[] = []
  const seen = new Set<string>()
  for (const entry of list.slice(0, 64)) {
    const obj = record(entry)
    const name = normalizeAgentKitCommandID(obj.name)
    if (!name || seen.has(name.toLowerCase())) continue
    seen.add(name.toLowerCase())
    const description = typeof obj.description === 'string' && obj.description.trim() ? obj.description.trim() : undefined
    const inputHint = typeof obj.inputHint === 'string' && obj.inputHint.trim() ? obj.inputHint.trim() : undefined
    out.push({ name, ...(description ? { description } : {}), ...(inputHint ? { inputHint } : {}) })
  }
  return out
}

function parseContextUsageData(raw: Record<string, unknown>): ContextUsage | undefined {
  const used = typeof raw.used === 'number' && Number.isFinite(raw.used) && raw.used >= 0 ? Math.trunc(raw.used) : undefined
  const size = typeof raw.size === 'number' && Number.isFinite(raw.size) && raw.size >= 0 ? Math.trunc(raw.size) : undefined
  if (used === undefined && size === undefined) return undefined
  const inputTokens = typeof raw.inputTokens === 'number' && Number.isFinite(raw.inputTokens) && raw.inputTokens >= 0 ? Math.trunc(raw.inputTokens) : undefined
  const outputTokens = typeof raw.outputTokens === 'number' && Number.isFinite(raw.outputTokens) && raw.outputTokens >= 0 ? Math.trunc(raw.outputTokens) : undefined
  return {
    used: used ?? 0,
    size: size ?? 0,
    ...(inputTokens !== undefined ? { inputTokens } : {}),
    ...(outputTokens !== undefined ? { outputTokens } : {}),
  }
}

export function configOptionsOf(state: ChatState | null | undefined): readonly ConfigOption[] {
  return state?.configOptions ?? []
}

export function availableCommandsOf(state: ChatState | null | undefined): readonly AvailableCommand[] {
  return state?.availableCommands ?? []
}

export function contextUsageOf(state: ChatState | null | undefined): ContextUsage | undefined {
  return state?.contextUsage
}

function applyTurnMetaEvent(state: ChatState, event: SessionEvent): void {
  const data = record(event.data)
  if (event.type === 'x.agents.config_options') {
    const options = parseConfigOptionsData(data)
    if (options) state.configOptions = options
    return
  }
  if (event.type === 'x.agents.available_commands' || event.type === 'x.agents.commands') {
    const commands = parseAvailableCommandsData(data)
    if (commands) state.availableCommands = commands
    return
  }
  if (event.type === 'x.agents.context_usage') {
    const cu = parseContextUsageData(data)
    if (cu) state.contextUsage = cu
    return
  }
  const turnID = event.turnID?.trim()
  if (!turnID) return
  if (event.type === 'x.agents.plan' || event.type === 'x.apps.plan') {
    const planType = typeof data.planType === 'string' ? data.planType.trim().toLowerCase() : ''
    const hasSteps = Array.isArray(data.steps) || Array.isArray(data.entries)
    if (planType === 'markdown' || (!hasSteps && typeof data.content === 'string' && data.content.trim())) {
      const md = parseMarkdownPlanData(data)
      if (md) {
        if (!state.markdownPlans) state.markdownPlans = new Map()
        let byID = state.markdownPlans.get(turnID)
        if (!byID) {
          byID = new Map()
          state.markdownPlans.set(turnID, byID)
        }
        byID.set(md.id, md)
      }
    } else if (hasSteps) {
      const plan = parsePlanData(data)
      if (plan) state.plans.set(turnID, plan)
      else state.plans.delete(turnID)
    }
  } else if (event.type === 'x.agents.plan_removed') {
    const planID = typeof data.planId === 'string' ? data.planId.trim() : ''
    if (planID) {
      const byID = state.markdownPlans?.get(turnID)
      if (byID) {
        byID.delete(planID)
        if (byID.size === 0) state.markdownPlans.delete(turnID)
      }
      if (state.plans.get(turnID)?.id === planID) {
        state.plans.delete(turnID)
      }
    } else {
      state.plans.delete(turnID)
      state.markdownPlans?.delete(turnID)
    }
  } else if (event.type === 'x.agents.mode') {
    const mode = parseModeData(data)
    if (mode) state.modes.set(turnID, mode)
  } else if (event.type === 'x.agents.focus') {
    if (data.clear === true) {
      state.focuses?.delete(turnID)
      state.focusMeta?.delete(turnID)
    } else {
      const focus = parseFocusData(data)
      if (focus) {
        if (!state.focuses) state.focuses = new Map()
        state.focuses.set(turnID, focus)
        state.focusMeta ??= new Map()
        state.focusMeta.set(turnID, {
          ...(event.seq > 0 ? { eventSeq: event.seq } : {}),
          ...(event.createdAt ? { updatedAt: event.createdAt } : {}),
        })
      }
    }
  }
}

// applySnapshot folds an atomic session snapshot (session, turns, items,
// pending requests, active-turn extension events, and eventSeq) in one pass.
export function applySnapshot(state: ChatState, snapshot: SessionSnapshot): ChatState {
  if (snapshot.session) state.session = snapshot.session
  for (const turn of snapshot.turns ?? []) upsertTurn(state, turn)
  for (const item of snapshot.items ?? []) upsertItem(state, item)
  for (const request of snapshot.requests ?? []) upsertRequest(state, request)
  for (const event of snapshot.events ?? []) applyTurnMetaEvent(state, event)
  if (typeof snapshot.eventSeq === 'number' && snapshot.eventSeq > state.lastSeq) {
    state.lastSeq = snapshot.eventSeq
  }
  state.version++
  return state
}

// applyEvent folds one journal event into the state. An event at or below
// lastSeq was already applied (a stream resumed with an overlap) and is
// ignored; an unknown type is ignored too (x.<addon>.<name> events are an
// add-on's own).
export function applyEvent(state: ChatState, event: SessionEvent): ChatState {
  if (event.seq && event.seq <= state.lastSeq) return state
  if (event.sessionID && event.sessionID !== state.sessionID) return state
  const isNewSeq = Boolean(event.seq && event.seq > state.lastSeq)
  const data = record(event.data)
  switch (event.type) {
    case 'session.created':
    case 'session.updated':
      if (data.session) {
        state.session = data.session as Session
        state.sessionMetadataVersion = (state.sessionMetadataVersion ?? 0) + 1
      }
      break
    case 'turn.started':
    case 'turn.running':
    case 'turn.continued':
    case 'turn.waiting':
    case 'turn.completed':
    case 'turn.failed':
    case 'turn.interrupted':
      if (data.turn) upsertTurn(state, data.turn as Turn)
      if (data.request) upsertRequest(state, data.request as Request)
      break
    case 'turn.steered':
    case 'item.started':
    case 'item.updated':
    case 'item.completed':
      if (data.item) {
        const incoming = data.item as Item
        if (event.type === 'item.started' && !incoming.seq && incoming.type === 'reasoning' && incoming.turnID) {
          const turn = state.turns.get(incoming.turnID)
          if (turn && isTerminalTurnStatus(turn.status)) break
        }
        const prevItem = state.items.get(incoming.id)
        const ignoredReplay = Boolean(prevItem && prevItem.status !== 'in_progress' && incoming.status === 'in_progress')
        upsertItem(state, incoming)
        if (!ignoredReplay && incoming.type === 'subagent' && incoming.turnID && (event.type === 'item.started' || event.type === 'item.completed')) {
          state.subagentLifecycleMeta ??= new Map()
          const prev = state.subagentLifecycleMeta.get(incoming.turnID)
          const nextSeq = event.seq > 0 ? Math.max(prev?.eventSeq ?? 0, event.seq) : prev?.eventSeq
          const candAt = event.createdAt || incoming.updatedAt || incoming.createdAt
          const nextAt = candAt && (!prev?.updatedAt || isTimestampNewer(candAt, prev.updatedAt)) ? candAt : prev?.updatedAt
          state.subagentLifecycleMeta.set(incoming.turnID, {
            ...(nextSeq !== undefined && nextSeq > 0 ? { eventSeq: nextSeq } : {}),
            ...(nextAt ? { updatedAt: nextAt } : {}),
          })
        }
      }
      break
    case 'item.delta': {
      const id = event.itemID
      const delta = typeof data.delta === 'string' ? data.delta : ''
      if (id && delta && data.type === 'subagent_reasoning' && typeof data.stepID === 'string' && data.stepID) {
        if (event.turnID) {
          const turn = state.turns.get(event.turnID)
          if (turn && isTerminalTurnStatus(turn.status)) break
        }
        const existingItem = state.items.get(id)
        if (existingItem && existingItem.status !== 'in_progress') break
        state.ephemeralSubagentReasoning ??= new Map()
        let byStep = state.ephemeralSubagentReasoning.get(id)
        if (!byStep) {
          byStep = new Map()
          state.ephemeralSubagentReasoning.set(id, byStep)
        }
        const stepID = data.stepID
        const prev = byStep.get(stepID)
        const afterStepID = typeof data.afterStepID === 'string' ? data.afterStepID : (prev?.afterStepID ?? '')
        if (prev && data.replace !== true) {
          byStep.set(stepID, { ...prev, text: prev.text + delta, afterStepID })
        } else {
          const ordinal = prev?.ordinal ?? ((state.ephemeralCounter ?? 0) + 1)
          if (!prev) state.ephemeralCounter = ordinal
          byStep.set(stepID, { id: stepID, text: delta, afterStepID, ordinal })
        }
        break
      }
      let item = id ? state.items.get(id) : undefined
      if (!item && id && delta && data.type === 'reasoning' && event.turnID) {
        const turn = state.turns.get(event.turnID)
        if (turn && isTerminalTurnStatus(turn.status)) break
        const afterSeq = typeof data.afterSeq === 'number' && Number.isFinite(data.afterSeq) && data.afterSeq >= 0
          ? data.afterSeq
          : undefined
        upsertItem(state, {
          sessionID: event.sessionID || state.sessionID,
          seq: 0,
          id,
          turnID: event.turnID,
          type: 'reasoning',
          role: 'assistant',
          status: 'in_progress',
          content: '',
          ...(afterSeq !== undefined ? { data: { afterSeq } } : {}),
          createdAt: event.createdAt || '',
          updatedAt: event.createdAt || '',
        })
        item = state.items.get(id)
      }
      // A delta after its item settled is already in the settled content.
      if (item && item.status === 'in_progress' && delta) {
        state.items.set(item.id, { ...item, content: (item.content ?? '') + delta })
      }
      break
    }
    case 'approval.requested':
    case 'approval.resolved':
    case 'input.requested':
    case 'input.resolved':
      if (data.request) upsertRequest(state, data.request as Request)
      break
    case 'usage': {
      const turn = event.turnID ? state.turns.get(event.turnID) : undefined
      if (turn && data.usage) state.turns.set(turn.id, { ...turn, usage: data.usage as Usage })
      break
    }
    case 'x.agents.plan':
    case 'x.agents.plan_removed':
    case 'x.apps.plan':
    case 'x.agents.mode':
    case 'x.agents.focus':
    case 'x.agents.config_options':
    case 'x.agents.available_commands':
    case 'x.agents.commands':
    case 'x.agents.context_usage':
      applyTurnMetaEvent(state, event)
      break
    case 'x.agents.pull_requests':
      state.pullRequestsVersion = (state.pullRequestsVersion ?? 0) + 1
      break
    default:
      break
  }
  if (isNewSeq && state.session) {
    const nextUpdatedAt = isTimestampNewer(event.createdAt, state.session.updatedAt)
      ? event.createdAt
      : state.session.updatedAt
    const nextEventSeq = Math.max(state.session.eventSeq ?? 0, event.seq)
    if (nextUpdatedAt !== state.session.updatedAt || nextEventSeq !== state.session.eventSeq) {
      state.session = {
        ...state.session,
        updatedAt: nextUpdatedAt,
        eventSeq: nextEventSeq,
      }
    }
  }
  if (event.seq) state.lastSeq = Math.max(state.lastSeq, event.seq)
  state.version++
  return state
}

export function isTurnActive(turn: Turn | undefined): boolean {
  return !!turn && (turn.status === 'queued' || turn.status === 'running' || turn.status === 'waiting')
}

// activeTurn is the session's one active turn, if any.
export function activeTurn(state: ChatState): Turn | undefined {
  let found: Turn | undefined
  for (const turn of state.turns.values()) {
    if (isTurnActive(turn) && (!found || compareTimestamps(turn.createdAt, found.createdAt) > 0)) found = turn
  }
  return found
}

// latestTurn is the most recent turn in the session.
export function latestTurn(state: ChatState): Turn | undefined {
  let found: Turn | undefined
  for (const turn of state.turns.values()) if (!found || compareTimestamps(turn.createdAt, found.createdAt) > 0) found = turn
  return found
}

// pendingRequests are the approvals and questions the session waits on now.
export function pendingRequests(state: ChatState): Request[] {
  return [...state.requests.values()]
    .filter(request => request.state === 'pending' && !turnEnded(state, request.turnID))
    .sort((a, b) => compareTimestamps(a.createdAt, b.createdAt))
}

function turnEnded(state: ChatState, turnID: string): boolean {
  const turn = state.turns.get(turnID)
  return !!turn && !isTurnActive(turn)
}

export function progressStatus(status: TurnStatus | undefined, cancelRequested?: boolean): AITurnProgressStatus {
  switch (status) {
    case 'queued': return 'pending'
    case 'running': return cancelRequested ? 'stopping' : 'running'
    case 'waiting': return cancelRequested ? 'stopping' : 'waiting'
    case 'completed': return 'completed'
    case 'failed': return 'failed'
    case 'interrupted': return 'interrupted'
    default: return 'running'
  }
}

function argsText(value: unknown): string {
  if (value === undefined || value === null || value === '') return ''
  if (typeof value === 'string') return value
  try { return JSON.stringify(value) } catch { return String(value) }
}

function parseToolLocations(raw: unknown): ToolLocation[] | undefined {
  if (!Array.isArray(raw)) return undefined
  const out: ToolLocation[] = []
  for (const entry of raw.slice(0, 8)) {
    const obj = record(entry)
    const path = typeof obj.path === 'string' ? obj.path.trim() : ''
    if (!path) continue
    const line = typeof obj.line === 'number' && Number.isFinite(obj.line) && obj.line > 0 ? Math.trunc(obj.line) : undefined
    out.push({ path, ...(line !== undefined ? { line } : {}) })
  }
  return out.length ? out : undefined
}

function parseToolDiffs(raw: unknown): ToolDiff[] | undefined {
  if (!Array.isArray(raw)) return undefined
  const out: ToolDiff[] = []
  for (const entry of raw.slice(0, 16)) {
    const obj = record(entry)
    const path = typeof obj.path === 'string' ? obj.path.trim() : ''
    if (!path) continue
    const additions = typeof obj.additions === 'number' && Number.isFinite(obj.additions) && obj.additions >= 0 ? Math.trunc(obj.additions) : undefined
    const deletions = typeof obj.deletions === 'number' && Number.isFinite(obj.deletions) && obj.deletions >= 0 ? Math.trunc(obj.deletions) : undefined
    out.push({ path, ...(additions !== undefined ? { additions } : {}), ...(deletions !== undefined ? { deletions } : {}) })
  }
  return out.length ? out : undefined
}

function toolOf(item: Item): ToolCall {
  const data = record(item.data)
  const failed = item.status === 'failed' || data.error === true
  const title = typeof data.title === 'string' && data.title.trim() ? data.title.trim() : undefined
  const kind = typeof data.kind === 'string' && data.kind.trim() ? data.kind.trim().toLowerCase() : undefined
  const locations = parseToolLocations(data.locations)
  const diffs = parseToolDiffs(data.diffs)
  const exitCode = typeof data.exitCode === 'number' && Number.isSafeInteger(data.exitCode) ? data.exitCode : undefined
  const outcomeUnknown = data.outcomeUnknown === true ? true : undefined
  const durationMS = typeof data.durationMS === 'number' && Number.isFinite(data.durationMS) && data.durationMS > 0 ? data.durationMS : undefined
  return {
    id: typeof data.callID === 'string' && data.callID ? data.callID : item.id,
    name: typeof data.name === 'string' ? data.name : 'tool',
    ...(title ? { title } : {}),
    ...(kind ? { kind } : {}),
    ...(locations ? { locations } : {}),
    ...(diffs ? { diffs } : {}),
    ...(exitCode !== undefined ? { exitCode } : {}),
    ...(outcomeUnknown ? { outcomeUnknown } : {}),
    ...(durationMS !== undefined ? { durationMS } : {}),
    args: argsText(data.arguments),
    result: item.status === 'in_progress' ? undefined : item.content ?? '',
    error: failed ? (item.content || true) : undefined,
    pending: item.status === 'in_progress',
    ...appOf(item, data, failed),
    ...uiOf(item, data, failed),
    ...imagesOf(item, data, failed),
  }
}

// imagesOf extracts persisted tool-generated image receipts from a settled, successful tool item.
function imagesOf(item: Item, data: Record<string, unknown>, failed: boolean): { images?: ToolCall['images'] } {
  if (failed || item.status !== 'completed') return {}
  const list = data.images
  if (!Array.isArray(list) || !list.length) return {}
  const out: NonNullable<ToolCall['images']> = []
  for (const raw of list) {
    const img = record(raw)
    const id = typeof img.id === 'string' ? img.id.trim() : ''
    const filename = typeof img.filename === 'string' ? img.filename.trim() : ''
    const contentType = typeof img.contentType === 'string' ? img.contentType.trim() : ''
    const sha256 = typeof img.sha256 === 'string' ? img.sha256.trim() : ''
    const sizeBytes = typeof img.sizeBytes === 'number' && Number.isFinite(img.sizeBytes) && img.sizeBytes >= 0 ? img.sizeBytes : -1
    const createdAt = typeof img.createdAt === 'string' && img.createdAt ? img.createdAt : (item.updatedAt || item.createdAt || '')
    if (!id || !filename || !contentType || !sha256 || sizeBytes < 0) continue
    out.push({ id, filename, contentType, sizeBytes, sha256, createdAt })
  }
  return out.length ? { images: out } : {}
}

// uiOf is the Generative UI receipt of a settled, successful render_ui item.
function uiOf(item: Item, data: Record<string, unknown>, failed: boolean): { ui?: ToolUI } {
  const ui = record(data.ui)
  if (failed || item.status !== 'completed' || !item.seq) return {}
  const id = typeof ui.id === 'string' ? ui.id.trim() : ''
  const title = typeof ui.title === 'string' ? ui.title.trim() : ''
  const html = typeof ui.html === 'string' ? ui.html : ''
  if (!id || !title || !html.trim()) return {}
  const placement = ui.placement === 'inline' ? 'inline' : 'workbench'
  const summary = typeof ui.summary === 'string' && ui.summary.trim() ? ui.summary.trim() : undefined
  return {
    ui: {
      itemID: item.id,
      seq: item.seq,
      id,
      title,
      placement,
      ...(summary ? { summary } : {}),
      html,
    },
  }
}

// uiArtifactsOf returns the latest settled Generative UI receipt for each id in state,
// ordered newest first.
export function uiArtifactsOf(state: ChatState): ToolUI[] {
  const byID = new Map<string, ToolUI>()
  const items = Array.from(state.items.values()).sort((a, b) => a.seq - b.seq)
  for (const item of items) {
    if (item.type !== 'tool_call') continue
    const data = record(item.data)
    const failed = item.status === 'failed' || data.error === true
    const { ui } = uiOf(item, data, failed)
    if (ui) byID.set(ui.id, ui)
  }
  return Array.from(byID.values()).sort((a, b) => b.seq - a.seq)
}

// appOf is the MCP App receipt of a settled, successful tool item
// (ai/assistant/tools AppReceipt): which view the mcp-app verb may be asked
// for. It grants nothing; the add-on checks everything again.
function appOf(item: Item, data: Record<string, unknown>, failed: boolean): { app?: ToolCall['app'] } {
  const app = record(data.app)
  if (failed || item.status !== 'completed' || !item.seq) return {}
  const { connection, resourceUri, resultSha256 } = app
  if (typeof connection !== 'string' || typeof resourceUri !== 'string' || typeof resultSha256 !== 'string' || !connection || !resourceUri) return {}
  return { app: { itemID: item.id, seq: item.seq, connection, resourceUri, resultSha256 } }
}

export function cleanSubagentFinal(raw: string): { text: string; conversationID?: string; durationMS?: number } {
  let s = raw.replace(/\r\n/g, '\n')
  const agentMatch = s.match(/^\s*agentId:\s*([A-Za-z0-9._-]+)(?:\s+\([^\n]*\))?\s*$/m)
  const conversationID = agentMatch?.[1]?.trim() || undefined
  const usageMatch = s.match(/<usage>([\s\S]*?)<\/usage>/)
  let durationMS: number | undefined
  if (usageMatch?.[1]) {
    const durMatch = usageMatch[1].match(/^\s*duration_ms:\s*(\d+)\s*$/m)
    if (durMatch?.[1]) {
      const parsed = Number.parseInt(durMatch[1], 10)
      if (Number.isFinite(parsed) && parsed > 0) durationMS = parsed
    }
  }
  s = s.replace(/<tools-used-before-summary>[\s\S]*?<\/tools-used-before-summary>/g, '')
  s = s.replace(/<usage>[\s\S]*?<\/usage>/g, '')
  s = s.replace(/^\s*agentId:\s*[A-Za-z0-9._-]+(?:\s+\([^\n]*\))?\s*$/gm, '')
  if (s.includes('[Subagent hand-back]')) {
    const marker = 'The report follows:'
    const idx = s.indexOf(marker)
    if (idx >= 0) {
      let body = s.slice(idx + marker.length)
      if (body.startsWith('\n')) body = body.slice(1)
      s = body.split('\n').map(line => line.replace(/^ {2}/, '')).join('\n')
    }
  }
  const text = s.trim()
  return {
    text,
    ...(conversationID ? { conversationID } : {}),
    ...(durationMS !== undefined ? { durationMS } : {}),
  }
}

function lastMessageStepText(steps: readonly SubagentStep[]): string | undefined {
  for (let i = steps.length - 1; i >= 0; i--) {
    if (steps[i].kind === 'message' && steps[i].text?.trim()) return steps[i].text!.trim()
  }
  return undefined
}

function isGenericSubagentRole(role: string | undefined): boolean {
  const clean = (role ?? '').trim().toLowerCase()
  return !clean || clean === 'subagent'
}

function mergeEphemeralSubagentReasoning(steps: SubagentStep[], itemID: string, state?: ChatState): SubagentStep[] {
  const byStep = state?.ephemeralSubagentReasoning?.get(itemID)
  if (!byStep || byStep.size === 0) return steps
  const durableIDs = new Set(steps.map(s => s.id))
  const pending = [...byStep.values()]
    .filter(entry => entry.text.trim() && !durableIDs.has(entry.id))
    .sort((a, b) => a.ordinal - b.ordinal)
  if (pending.length === 0) return steps

  const toStep = (entry: { id: string; text: string }): SubagentStep => ({
    id: entry.id,
    kind: 'reasoning',
    text: entry.text,
  })
  const leading: SubagentStep[] = []
  const byAnchor = new Map<string, SubagentStep[]>()
  for (const entry of pending) {
    if (!entry.afterStepID) {
      leading.push(toStep(entry))
      continue
    }
    if (!durableIDs.has(entry.afterStepID)) continue
    let list = byAnchor.get(entry.afterStepID)
    if (!list) {
      list = []
      byAnchor.set(entry.afterStepID, list)
    }
    list.push(toStep(entry))
  }
  const merged: SubagentStep[] = [...leading]
  for (const step of steps) {
    merged.push(step)
    const anchored = byAnchor.get(step.id)
    if (anchored) merged.push(...anchored)
  }
  for (const entry of pending) {
    if (entry.afterStepID && !durableIDs.has(entry.afterStepID)) {
      merged.push(toStep(entry))
    }
  }
  return merged
}

export function subagentOf(item: Item, state?: ChatState): SubagentCall | null {
  if (item.type !== 'subagent') return null
  const data = record(item.data)
  const id = typeof data.id === 'string' && data.id.trim() ? data.id.trim() : item.id
  const rawStatus = typeof data.status === 'string' ? data.status.trim().toLowerCase() : ''
  let status: SubagentStatus = 'running'
  if (rawStatus === 'completed' || rawStatus === 'failed' || rawStatus === 'cancelled') {
    status = rawStatus
  } else if (item.status === 'completed') {
    status = 'completed'
  } else if (item.status === 'failed') {
    status = 'failed'
  }
  const rawSteps = Array.isArray(data.steps) ? data.steps : []
  const durableSteps: SubagentStep[] = []
  for (const entry of rawSteps) {
    const step = record(entry)
    const stepID = typeof step.id === 'string' ? step.id : ''
    const kind = step.kind === 'message' ? 'message' : step.kind === 'reasoning' ? 'reasoning' : step.kind === 'tool' ? 'tool' : ''
    if (!stepID || !kind) continue
    const text = typeof step.text === 'string'
      ? step.text
      : (typeof step.content === 'string' ? step.content : undefined)
    const durationMS = typeof step.durationMs === 'number'
      ? step.durationMs
      : (typeof step.durationMS === 'number' ? step.durationMS : undefined)
    const exitCode = typeof step.exitCode === 'number' ? step.exitCode : undefined
    durableSteps.push({
      id: stepID,
      kind,
      ...(typeof step.phase === 'string' && step.phase ? { phase: step.phase } : {}),
      ...(text !== undefined ? { text } : {}),
      ...(typeof step.name === 'string' && step.name ? { name: step.name } : {}),
      ...(typeof step.args === 'string' && step.args ? { args: step.args } : {}),
      ...(typeof step.status === 'string' && step.status ? { status: step.status } : {}),
      ...(typeof step.result === 'string' && step.result ? { result: step.result } : {}),
      ...(step.failed === true ? { failed: true } : {}),
      ...(exitCode !== undefined ? { exitCode } : {}),
      ...(durationMS !== undefined && durationMS > 0 ? { durationMS } : {}),
    })
  }
  const steps = mergeEphemeralSubagentReasoning(durableSteps, item.id, state)
  const rawFinal = typeof data.final === 'string' && data.final
    ? data.final
    : (status === 'completed' && typeof item.content === 'string' && item.content ? item.content : undefined)
  const cleanedFinal = rawFinal ? cleanSubagentFinal(rawFinal) : undefined
  const final = cleanedFinal ? (cleanedFinal.text || lastMessageStepText(steps)) : undefined
  const error = typeof data.error === 'string' && data.error
    ? data.error
    : (status === 'failed' && typeof item.content === 'string' && item.content ? item.content : undefined)
  const explicitDurationMS = typeof data.durationMs === 'number'
    ? data.durationMs
    : (typeof data.durationMS === 'number' ? data.durationMS : undefined)
  const durationMS = (explicitDurationMS !== undefined && explicitDurationMS > 0)
    ? explicitDurationMS
    : cleanedFinal?.durationMS
  const explicitConvID = typeof data.conversationID === 'string' && data.conversationID ? data.conversationID : undefined
  const conversationID = explicitConvID || cleanedFinal?.conversationID
  const prompt = typeof data.prompt === 'string' && data.prompt ? data.prompt : undefined
  const inferred = data.inferred === true
  const role = typeof data.role === 'string' && data.role.trim()
    ? data.role.trim()
    : (typeof data.agentType === 'string' && data.agentType.trim() ? data.agentType.trim() : 'Subagent')
  const turnEntry: SubagentTurn = {
    itemID: item.id,
    seq: item.seq,
    ...(item.turnID ? { turnID: item.turnID } : {}),
    ...(prompt ? { prompt } : {}),
    status,
    steps,
    ...(final !== undefined ? { final } : {}),
    ...(error !== undefined ? { error } : {}),
    ...(inferred ? { inferred: true } : {}),
    ...(durationMS !== undefined && durationMS > 0 ? { durationMS } : {}),
    ...(item.createdAt ? { createdAt: item.createdAt } : {}),
    ...(item.updatedAt ? { updatedAt: item.updatedAt } : {}),
  }
  return {
    itemID: item.id,
    seq: item.seq,
    ...(item.turnID ? { turnID: item.turnID } : {}),
    id,
    ...(typeof data.parentSubagentID === 'string' && data.parentSubagentID ? { parentSubagentID: data.parentSubagentID } : {}),
    ...(typeof data.callID === 'string' && data.callID ? { callID: data.callID } : {}),
    ...(conversationID ? { conversationID } : {}),
    role,
    ...(typeof data.agentType === 'string' && data.agentType ? { agentType: data.agentType } : {}),
    ...(typeof data.model === 'string' && data.model ? { model: data.model } : {}),
    ...(prompt ? { prompt } : {}),
    status,
    steps,
    turns: [turnEntry],
    ...(final !== undefined ? { final } : {}),
    ...(error !== undefined ? { error } : {}),
    ...(inferred ? { inferred: true } : {}),
    ...(durationMS !== undefined && durationMS > 0 ? { durationMS } : {}),
    ...(item.createdAt ? { createdAt: item.createdAt } : {}),
    ...(item.updatedAt ? { updatedAt: item.updatedAt } : {}),
  }
}

export function subagentsOf(state: ChatState): SubagentCall[] {
  const out: SubagentCall[] = []
  const aliasToCanonical = new Map<string, string>()
  const items = Array.from(state.items.values()).sort((a, b) => a.seq - b.seq)
  for (const item of items) {
    const sub = subagentOf(item, state)
    if (!sub) continue
    const canonicalByAlias = aliasToCanonical.get(sub.id)
      ?? (sub.conversationID ? aliasToCanonical.get(sub.conversationID) : undefined)
    const existingIndex = out.findIndex(entry =>
      entry.id === sub.id
      || entry.id === canonicalByAlias
      || entry.id === sub.conversationID
      || (entry.conversationID !== undefined && (entry.conversationID === sub.conversationID || entry.conversationID === sub.id)),
    )
    if (existingIndex < 0) {
      out.push(sub)
      aliasToCanonical.set(sub.id, sub.id)
      if (sub.conversationID) aliasToCanonical.set(sub.conversationID, sub.id)
      continue
    }
    const existing = out[existingIndex]
    aliasToCanonical.set(sub.id, existing.id)
    if (sub.conversationID) aliasToCanonical.set(sub.conversationID, existing.id)
    if (existing.conversationID) aliasToCanonical.set(existing.conversationID, existing.id)
    const mergedTurns: SubagentTurn[] = [...(existing.turns ?? []), ...(sub.turns ?? [])]
    const totalDurationMS = mergedTurns.reduce((sum, turn) => sum + (turn.durationMS ?? 0), 0)
    const role = !isGenericSubagentRole(existing.role)
      ? existing.role
      : (!isGenericSubagentRole(sub.role) ? sub.role : existing.role)
    const final = sub.final !== undefined ? sub.final : existing.final
    const error = sub.status === 'failed' ? sub.error : undefined
    const parentSubagentID = existing.parentSubagentID || sub.parentSubagentID
    const callID = existing.callID || sub.callID
    const conversationID = existing.conversationID || sub.conversationID
    const agentType = existing.agentType || sub.agentType
    const model = existing.model || sub.model
    const prompt = existing.prompt || sub.prompt
    const createdAt = existing.createdAt || sub.createdAt
    const updatedAt = sub.updatedAt || existing.updatedAt
    out[existingIndex] = {
      id: existing.id,
      seq: existing.seq,
      itemID: existing.itemID,
      ...(sub.turnID || existing.turnID ? { turnID: sub.turnID || existing.turnID } : {}),
      ...(parentSubagentID ? { parentSubagentID } : {}),
      ...(callID ? { callID } : {}),
      ...(conversationID ? { conversationID } : {}),
      role,
      ...(agentType ? { agentType } : {}),
      ...(model ? { model } : {}),
      ...(prompt ? { prompt } : {}),
      status: sub.status,
      steps: [...existing.steps, ...sub.steps],
      turns: mergedTurns,
      ...(final !== undefined ? { final } : {}),
      ...(error !== undefined ? { error } : {}),
      ...(sub.inferred ? { inferred: true } : {}),
      ...(totalDurationMS > 0 ? { durationMS: totalDurationMS } : {}),
      ...(createdAt ? { createdAt } : {}),
      ...(updatedAt ? { updatedAt } : {}),
    }
  }
  for (let i = 0; i < out.length; i++) {
    const parent = out[i].parentSubagentID
    if (!parent) continue
    const canonicalParent = aliasToCanonical.get(parent)
    if (canonicalParent && canonicalParent !== parent) {
      out[i] = { ...out[i], parentSubagentID: canonicalParent }
    }
  }
  return out
}

const delegationTools = new Set(['delegate', 'spawn', 'join'])

// delegationOf is a delegate, spawn or join call as a delegated-call row:
// the agent and task it was asked for, and the Runs its result names. The
// add-on opens every Run's part of the result with
// "run <name> (agent <agent>): <phase>" (engine/delegation.go).
export function delegationOf(tool: ToolCall): DelegatedCall | null {
  if (!delegationTools.has(tool.name)) return null
  let args: Record<string, unknown> = {}
  try { args = record(JSON.parse(tool.args || '{}')) } catch { /* the model's arguments as they came */ }
  const runs: { name: string; agent: string; phase: string }[] = []
  const pattern = /^run (\S+) \(agent (\S+)\): (\w+)/gm
  for (const match of (tool.result ?? '').matchAll(pattern)) {
    if (!runs.some(run => run.name === match[1])) runs.push({ name: match[1], agent: match[2], phase: match[3] })
  }
  const call: DelegatedCall = {
    tool: tool.name as DelegatedCall['tool'],
    runs,
    pending: tool.pending,
    ...(typeof args.agent === 'string' && args.agent ? { agent: args.agent } : {}),
    ...(typeof args.task === 'string' && args.task ? { task: args.task } : {}),
    ...(tool.error ? { error: typeof tool.error === 'string' ? tool.error : 'The call failed.' } : {}),
  }
  return call
}

// The request an approval/input item is about, as the state knows it now.
function currentRequest(state: ChatState, item: Item): Request | null {
  const fromItem = requestOfItem(item)
  if (!fromItem) return null
  return state.requests.get(fromItem.id) ?? fromItem
}

function approvalPayload(request: Request): { tool: string; args: string; options?: { optionId: string; name: string; kind: string }[] } {
  const payload = record(request.payload)
  // A tool gate carries args; a harness permission prompt carries input.
  const rawOptions = Array.isArray(payload.options) ? payload.options : undefined
  const seenOptionIDs = new Set<string>()
  const options = rawOptions
    ? rawOptions.slice(0, 8).flatMap(entry => {
      const opt = record(entry)
      const optionId = typeof opt.optionId === 'string' ? opt.optionId.trim() : ''
      const name = typeof opt.name === 'string' ? opt.name.trim() : ''
      const kind = typeof opt.kind === 'string' ? opt.kind.trim() : ''
      if (!optionId || !name || seenOptionIDs.has(optionId)) return []
      seenOptionIDs.add(optionId)
      return [{ optionId, name, kind }]
    })
    : undefined
  return {
    tool: typeof payload.tool === 'string' ? payload.tool : '',
    args: argsText(payload.args ?? payload.input),
    ...(options?.length ? { options } : {}),
  }
}

// A harness question may come as several (payload.questions).
function questionsOf(request: Request): AgentQuestion[] | undefined {
  const list = record(request.payload).questions
  if (!Array.isArray(list)) return undefined
  const out: AgentQuestion[] = []
  list.forEach((raw, index) => {
    const q = record(raw)
    const prompt = typeof q.prompt === 'string' && q.prompt.trim()
      ? q.prompt.trim()
      : typeof q.question === 'string' && q.question.trim()
        ? q.question.trim()
        : ''
    if (!prompt) return
    const id = typeof q.id === 'string' && q.id.trim() ? q.id.trim() : String(index)
    const options = Array.isArray(q.options)
      ? q.options.flatMap(entry => {
        const opt = record(entry)
        const label = typeof opt.label === 'string' ? opt.label.trim() : ''
        if (!label) return []
        const description = typeof opt.description === 'string' ? opt.description.trim() : ''
        return [{ label, ...(description && description !== label ? { description } : {}) }]
      })
      : undefined
    out.push({ id, prompt, ...(options?.length ? { options } : {}) })
  })
  return out.length ? out : undefined
}

function isSteer(item: Item): boolean {
  return record(item.data).steer === true
}

// attachmentsOf is the files a person's message carried: the engine puts
// their ids on the user message's data as "attachments".
export function attachmentsOf(item: Item): string[] | undefined {
  const list = record(item.data).attachments
  if (!Array.isArray(list)) return undefined
  const ids = list.filter((id): id is string => typeof id === 'string' && id.length > 0)
  return ids.length ? ids : undefined
}

// skillsOf extracts the skill ids a person's message carried in data.skills.
export function skillsOf(item: Item): string[] | undefined {
  const list = record(item.data).skills
  if (!Array.isArray(list)) return undefined
  const seen = new Set<string>()
  const ids: string[] = []
  for (const entry of list) {
    if (typeof entry !== 'string') continue
    const trimmed = entry.trim()
    if (!trimmed || seen.has(trimmed)) continue
    seen.add(trimmed)
    ids.push(trimmed)
    if (ids.length >= 8) break
  }
  return ids.length ? ids : undefined
}

// contentPartsOf extracts validated inline text, skill, non-plan command, and
// quote parts recorded on data.contentParts so sent user bubbles preserve inline
// chip positions.
export function contentPartsOf(item: Item): AgentKitComposerPart[] | undefined {
  const list = record(item.data).contentParts
  if (!Array.isArray(list)) return undefined
  const seenSkills = new Set<string>()
  let seenCommand = false
  let quoteCount = 0
  const out: AgentKitComposerPart[] = []
  for (const entry of list.slice(0, 64)) {
    if (!entry || typeof entry !== 'object') continue
    const candidate = entry as Record<string, unknown>
    if (candidate.type === 'text' && typeof candidate.text === 'string' && candidate.text.length > 0) {
      const prev = out[out.length - 1]
      if (prev?.type === 'text') prev.text += candidate.text
      else out.push({ type: 'text', text: candidate.text })
      continue
    }
    if (candidate.type === 'skill' && typeof candidate.skillID === 'string') {
      const skillID = candidate.skillID.trim()
      if (!skillID || seenSkills.has(skillID) || seenSkills.size >= 8) continue
      seenSkills.add(skillID)
      out.push({ type: 'skill', skillID })
      continue
    }
    if (candidate.type === 'command') {
      if (seenCommand) continue
      const cmd = sanitizeAgentKitCommandPart(candidate)
      if (!cmd) continue
      seenCommand = true
      out.push(cmd)
      continue
    }
    if (candidate.type === 'quote' && typeof candidate.text === 'string') {
      const quote = sanitizeAgentKitQuotePart(candidate)
      if (!quote || quoteCount >= MAX_AGENTKIT_QUOTE_CHIPS) continue
      quoteCount++
      out.push(quote)
    }
  }
  return out.some(part => part.type === 'skill' || part.type === 'quote' || part.type === 'command') ? out : undefined
}

// annotationsOf extracts validated preview element annotations carried on
// the user message's data.annotations (bounded to 8 entries).
export function annotationsOf(item: Item): PreviewAnnotation[] | undefined {
  const list = record(item.data).annotations
  if (!Array.isArray(list)) return undefined
  const out: PreviewAnnotation[] = []
  const seen = new Set<string>()
  for (const entry of list.slice(0, 8)) {
    if (!entry || typeof entry !== 'object') continue
    const a = entry as Partial<PreviewAnnotation>
    if (
      typeof a.id !== 'string' || !a.id.trim()
      || seen.has(a.id)
      || typeof a.comment !== 'string' || !a.comment.trim()
      || typeof a.pagePath !== 'string' || !a.pagePath.startsWith('/')
      || !a.target || typeof a.target !== 'object'
      || !a.viewport || typeof a.viewport.width !== 'number' || typeof a.viewport.height !== 'number'
    ) continue
    seen.add(a.id)
    out.push({
      id: a.id,
      ...(typeof a.projectName === 'string' && a.projectName.trim() ? { projectName: a.projectName.trim() } : {}),
      comment: a.comment,
      documentID: typeof a.documentID === 'string' ? a.documentID : '',
      pagePath: a.pagePath,
      viewport: { width: a.viewport.width, height: a.viewport.height },
      target: a.target,
      ...(a.anchor && typeof a.anchor.x === 'number' && typeof a.anchor.y === 'number' ? { anchor: { x: a.anchor.x, y: a.anchor.y } } : {}),
      ...(typeof a.attachmentID === 'string' && a.attachmentID.trim() ? { attachmentID: a.attachmentID.trim() } : {}),
    })
  }
  return out.length ? out : undefined
}

function addonEventOf(item: Item): ChatMessage['addonEvent'] {
  if (!item.data || typeof item.data !== 'object') return undefined
  const raw = (item.data as { addonEvent?: unknown }).addonEvent
  if (!raw || typeof raw !== 'object') return undefined
  const ev = raw as { source?: unknown; summary?: unknown; tone?: unknown }
  const summary = typeof ev.summary === 'string' ? ev.summary.trim() : ''
  if (!summary) return undefined
  const source = typeof ev.source === 'string' && ev.source.trim() ? ev.source.trim() : undefined
  const rawTone = typeof ev.tone === 'string' ? ev.tone.trim() : ''
  const tone = rawTone === 'info' || rawTone === 'success' || rawTone === 'warning' || rawTone === 'danger' ? rawTone : undefined
  return { ...(source ? { source } : {}), summary, ...(tone ? { tone } : {}) }
}

function userMessage(item: Item, fields: Omit<ChatMessage, 'id' | 'role' | 'content' | 'createdAt' | 'tools'>): ChatMessage {
  const message: ChatMessage = { id: item.id, role: 'user', content: item.content ?? '', createdAt: item.createdAt, tools: [], ...fields }
  const addonEvent = addonEventOf(item)
  if (addonEvent) message.addonEvent = addonEvent
  const attachments = attachmentsOf(item)
  if (attachments) message.attachments = attachments
  const annotations = annotationsOf(item)
  if (annotations) message.annotations = annotations
  const skills = skillsOf(item)
  if (skills) message.skills = skills
  const contentParts = contentPartsOf(item)
  if (contentParts) message.contentParts = contentParts
  return message
}

interface PreparedSegment {
  fallbackFocus?: string
  planReview?: PlanReviewCard
}

interface Segment {
  id: string
  trace: ChatTraceBlock[]
  tools: ToolCall[]
  messages: Item[]
  cancelledTools: Set<ToolCall>
  supersededQuestions: string[]
  approval?: PendingApproval
  createdAt?: string
  metaFocusSeq?: number
  metaFocusAt?: string
  prepared?: PreparedSegment
}

function newSegment(id: string): Segment {
  return { id, trace: [], tools: [], messages: [], cancelledTools: new Set(), supersededQuestions: [] }
}

function isSupersededInputRequest(request: Request): boolean {
  return request.kind === 'input' && request.state === 'canceled' && Boolean(request.response?.superseded)
}

function promptsOfInputRequest(request: Request, fallbackContent?: string): string[] {
  const questions = questionsOf(request)
  if (questions?.length) {
    return questions.map(q => q.prompt.trim()).filter(Boolean)
  }
  return [questionPresentation(request.prompt || fallbackContent || '').prompt]
}

export interface ProjectOptions {
  // runIDs maps a turn to the Run that started it, for the run link.
  runIDs?: ReadonlyMap<string, string>
}

// project is the conversation as ChatMessage[], oldest first: per turn the
// person's message, then the assistant's answer with the work it did (tool
// calls, commentary, approval decisions) as its trace. A question the turn
// asked and the person answered, or a steering message sent while the turn
// worked, splits the answer around the user message in chronological order.
export function project(state: ChatState, opts: ProjectOptions = {}): ChatMessage[] {
  const byTurn = new Map<string, Item[]>()
  const order: { key: string; seq: number; ordinal: number; at: string }[] = []
  const loose: Item[] = []
  for (const item of [...state.items.values()].sort((a, b) => compareItems(state, a, b))) {
    if (!item.turnID) {
      loose.push(item)
      continue
    }
    let list = byTurn.get(item.turnID)
    if (!list) {
      list = []
      byTurn.set(item.turnID, list)
      const [seq, ordinal] = itemSortKey(state, item)
      order.push({ key: item.turnID, seq: seq || Number.MAX_SAFE_INTEGER, ordinal, at: item.createdAt })
    }
    list.push(item)
  }
  // A turn the journal announced before any of its items arrived.
  for (const turn of state.turns.values()) {
    if (!byTurn.has(turn.id)) {
      byTurn.set(turn.id, [])
      order.push({ key: turn.id, seq: Number.MAX_SAFE_INTEGER, ordinal: 0, at: turn.createdAt })
    }
  }
  order.sort((a, b) => a.seq - b.seq || a.ordinal - b.ordinal || a.at.localeCompare(b.at))

  const out: ChatMessage[] = []
  for (const item of loose) {
    if (item.type === 'user_message' && (item.content || addonEventOf(item) || attachmentsOf(item) || annotationsOf(item) || skillsOf(item))) out.push(userMessage(item, {}))
  }
  const knownSubagents: Array<{ id: string; conversationID?: string; role: string; agentType?: string; model?: string; aliases: Set<string> }> = []
  for (const { key: turnID } of order) {
    out.push(...projectTurn(state, turnID, byTurn.get(turnID) ?? [], opts, knownSubagents))
  }
  return out
}

function projectTurn(
  state: ChatState,
  turnID: string,
  items: Item[],
  opts: ProjectOptions,
  knownSubagents: Array<{ id: string; conversationID?: string; role: string; agentType?: string; model?: string; aliases: Set<string> }> = [],
): ChatMessage[] {
  const turn = state.turns.get(turnID)
  const runID = opts.runIDs?.get(turnID)
  const out: ChatMessage[] = []
  let segment = newSegment(`turn:${turnID}`)
  let sawInput = false
  const effectiveActive = turn ? isTurnActive(turn) : items.some(it => it.status === 'in_progress')

  const knownSubagentIDs = new Set<string>()
  for (const k of knownSubagents) {
    for (const alias of k.aliases) knownSubagentIDs.add(alias)
    knownSubagentIDs.add(k.id)
    if (k.conversationID) knownSubagentIDs.add(k.conversationID)
  }
  for (const item of items) {
    if (item.type === 'subagent') {
      const sub = subagentOf(item, state)
      if (sub) {
        knownSubagentIDs.add(sub.id)
        if (sub.conversationID) knownSubagentIDs.add(sub.conversationID)
      }
    }
  }
  for (let i = 0; i < items.length; i++) {
    const item = items[i]
    switch (item.type) {
      case 'user_message':
        if (isSteer(item)) {
          const hasLaterAssistant = hasVisibleAssistantItemAfter(state, items, i, effectiveActive, knownSubagentIDs)
          let carriedAnswer: Item | undefined
          if (!hasLaterAssistant) {
            const answers = segment.messages.filter(m => m.phase !== 'commentary')
            const concluding = answers[answers.length - 1]
            if (concluding && (concluding.phase === 'final' || !effectiveActive)) {
              carriedAnswer = concluding
              for (const m of segment.messages) {
                if (m !== concluding && m.content) {
                  segment.trace.push({ id: m.id, kind: 'commentary', content: m.content, createdAt: m.createdAt })
                }
              }
              segment.messages = []
            }
          }
          const carriedApproval = segment.approval
          segment.approval = undefined
          out.push(...flush(state, [segment], turn, turnID, runID, false))
          const rawSteerActor = record(item.data).actor
          const steerActor = typeof rawSteerActor === 'string' && rawSteerActor.trim() ? rawSteerActor.trim() : undefined
          out.push(userMessage(item, { turnID, runID, steer: true, actorID: steerActor ?? turn?.actor }))
          segment = newSegment(`turn:${turnID}:${item.id}`)
          if (carriedAnswer) {
            segment.createdAt = carriedAnswer.createdAt
            segment.messages.push(carriedAnswer)
          }
          if (carriedApproval) {
            segment.approval = carriedApproval
          }
        } else if (!sawInput) {
          sawInput = true
          if (item.content || addonEventOf(item) || attachmentsOf(item) || annotationsOf(item) || skillsOf(item)) out.push(userMessage(item, { turnID, runID, actorID: turn?.actor }))
        }
        break
      case 'agent_message':
        segment.createdAt ??= item.createdAt
        if (item.content || item.status === 'in_progress') segment.messages.push(item)
        break
      case 'tool_call': {
        segment.createdAt ??= item.createdAt
        const tool = toolOf(item)
        if (isMetaFocusTool(tool.name) && parseFocusArg(tool.args)) {
          if (item.seq > 0) segment.metaFocusSeq = item.seq
          if (item.createdAt) segment.metaFocusAt = item.createdAt
        }
        if (!isMetaFocusTool(tool.name) && !isMetaStepsTool(tool.name)) {
          settleMessages(segment)
        }
        if (item.status === 'cancelled') {
          segment.cancelledTools.add(tool)
        }
        segment.tools.push(tool)
        const delegation = delegationOf(tool)
        if (delegation) segment.trace.push({ id: item.id, kind: 'delegation', delegation, tool, createdAt: item.createdAt })
        else segment.trace.push({ id: item.id, kind: 'tool', tool, createdAt: item.createdAt })
        break
      }
      case 'notice':
        if (item.content) segment.trace.push({ id: item.id, kind: 'commentary', content: item.content, createdAt: item.createdAt })
        break
      case 'reasoning':
        if (item.content?.trim()) {
          segment.createdAt ??= item.createdAt
          settleMessages(segment)
          let durationMS: number | undefined
          if (item.status !== 'in_progress' && item.createdAt && item.updatedAt) {
            const start = Date.parse(item.createdAt)
            const end = Date.parse(item.updatedAt)
            if (Number.isFinite(start) && Number.isFinite(end) && end > start) {
              durationMS = end - start
            }
          }
          segment.trace.push({
            id: item.id,
            kind: 'reasoning',
            content: item.content,
            ...(item.status === 'in_progress' && !(turn && !isTurnActive(turn)) ? { pending: true } : {}),
            createdAt: item.createdAt,
            ...(item.updatedAt ? { updatedAt: item.updatedAt } : {}),
            ...(durationMS !== undefined ? { durationMS } : {}),
          })
        }
        break
      case 'subagent': {
        let subagent = subagentOf(item, state)
        if (subagent) {
          const prior = knownSubagents.find(k =>
            k.aliases.has(subagent!.id)
            || k.id === subagent!.id
            || (subagent!.conversationID !== undefined && (k.aliases.has(subagent!.conversationID) || k.conversationID === subagent!.conversationID)),
          )
          if (prior) {
            prior.aliases.add(subagent.id)
            if (subagent.conversationID) prior.aliases.add(subagent.conversationID)
            knownSubagentIDs.add(subagent.id)
            if (subagent.conversationID) knownSubagentIDs.add(subagent.conversationID)
            subagent = {
              ...subagent,
              id: prior.id,
              ...(isGenericSubagentRole(subagent.role) && !isGenericSubagentRole(prior.role) ? { role: prior.role } : {}),
              ...(!subagent.agentType && prior.agentType ? { agentType: prior.agentType } : {}),
              ...(!subagent.model && prior.model ? { model: prior.model } : {}),
              ...(!subagent.conversationID && prior.conversationID ? { conversationID: prior.conversationID } : {}),
            }
            if (isGenericSubagentRole(prior.role) && !isGenericSubagentRole(subagent.role)) prior.role = subagent.role
            if (!prior.agentType && subagent.agentType) prior.agentType = subagent.agentType
            if (!prior.model && subagent.model) prior.model = subagent.model
            if (!prior.conversationID && subagent.conversationID) prior.conversationID = subagent.conversationID
          } else {
            const aliases = new Set<string>([subagent.id])
            if (subagent.conversationID) aliases.add(subagent.conversationID)
            knownSubagents.push({
              id: subagent.id,
              ...(subagent.conversationID ? { conversationID: subagent.conversationID } : {}),
              role: subagent.role,
              ...(subagent.agentType ? { agentType: subagent.agentType } : {}),
              ...(subagent.model ? { model: subagent.model } : {}),
              aliases,
            })
            knownSubagentIDs.add(subagent.id)
            if (subagent.conversationID) knownSubagentIDs.add(subagent.conversationID)
          }
          if (!subagent.parentSubagentID || !knownSubagentIDs.has(subagent.parentSubagentID)) {
            segment.createdAt ??= item.createdAt
            settleMessages(segment)
            segment.trace.push({ id: item.id, kind: 'subagent', subagent, createdAt: item.createdAt })
          }
        }
        break
      }
      case 'approval': {
        const request = currentRequest(state, item)
        if (!request) break
        const { tool, args, options } = approvalPayload(request)
        if (request.state === 'resolved') {
          settleMessages(segment)
          segment.trace.push({ id: item.id, kind: 'permission', decision: request.response?.approved ? 'approved' : 'denied', tool, args })
        } else if (request.state === 'pending' && isTurnActive(turn ?? inferredTurn(turnID, items))) {
          segment.approval = { turnID, runID, inboxID: request.id, kind: 'approval', tool, args, ...(options?.length ? { options } : {}) }
        }
        break
      }
      case 'input': {
        const request = currentRequest(state, item)
        if (!request) break
        const prompt = request.prompt || item.content || ''
        const questions = questionsOf(request)
        if (request.state === 'resolved') {
          out.push(...flush(state, [segment], turn, turnID, runID, false))
          out.push({
            id: item.id, role: 'user', content: request.response?.answer ?? '', questionPrompt: prompt,
            ...(questions ? { questions } : {}),
            createdAt: request.resolvedAt || item.updatedAt, turnID, runID, tools: [], actorID: request.resolvedBy,
          })
          segment = newSegment(`turn:${turnID}:${item.id}`)
        } else if (request.state === 'pending' && isTurnActive(turn ?? inferredTurn(turnID, items))) {
          segment.approval = { turnID, runID, inboxID: request.id, kind: 'question', tool: '', args: '', question: prompt }
          if (questions) segment.approval.questions = questions
        } else if (isSupersededInputRequest(request)) {
          segment.supersededQuestions.push(...promptsOfInputRequest(request, item.content))
        }
        break
      }
      default:
        // compaction is the model's, not the conversation's.
        break
    }
  }
  const priorAssistant = findLastAssistant(out)
  const trailingPrepared = prepareSegment(segment)
  const trailingEmpty = !segmentHasVisibleContent(segment)
  const priorRunning = priorAssistant !== undefined && isAITurnProgressActive(priorAssistant.progress?.status)
  const completedTurn = turn ? turn.status === 'completed' : !effectiveActive
  if (trailingEmpty && priorAssistant && effectiveActive && priorRunning) {
    if (isTurnActive(turn)) priorAssistant.streaming = true
    const plan = state.plans?.get(turnID)
    const mdMap = state.markdownPlans?.get(turnID)
    const markdownPlans = mdMap && mdMap.size > 0 ? [...mdMap.values()] : undefined
    const mode = state.modes?.get(turnID)
    const eventFocus = state.focuses?.get(turnID)
    const focus = eventFocus || trailingPrepared.fallbackFocus || priorAssistant.progress?.focus
    const focusBeforeSubagents = eventFocus
      ? isFocusBeforeSubagents(state, turnID, priorAssistant.progress!.trace, true)
      : (trailingPrepared.fallbackFocus
          ? isFocusBeforeSubagents(state, turnID, priorAssistant.progress!.trace, false, segment.metaFocusSeq, segment.metaFocusAt)
          : Boolean(priorAssistant.progress?.focusBeforeSubagents))
    const startedAt = turn?.startedAt || turn?.createdAt || priorAssistant.progress!.startedAt
    const { focusBeforeSubagents: _prevFocusStale, ...restPriorProgress } = priorAssistant.progress!
    priorAssistant.progress = {
      ...restPriorProgress,
      ...(startedAt ? { startedAt } : {}),
      ...(turn?.runningSince ? { runningSince: turn.runningSince } : {}),
      ...(turn?.workedMS !== undefined ? { durationMS: turn.workedMS } : {}),
      ...(focus ? { focus } : {}),
      ...(focusBeforeSubagents ? { focusBeforeSubagents: true } : {}),
      ...(plan ? { plan } : {}),
      ...(markdownPlans ? { markdownPlans } : {}),
      ...(mode ? { mode } : {}),
    }
    settleEarlierActiveAssistants(out, priorAssistant, true)
    return out
  }
  if (trailingEmpty && priorAssistant && completedTurn && !effectiveActive) {
    const plan = state.plans?.get(turnID)
    const mdMap = state.markdownPlans?.get(turnID)
    const markdownPlans = mdMap && mdMap.size > 0 ? [...mdMap.values()] : undefined
    const mode = state.modes?.get(turnID)
    if (priorAssistant.progress && (plan || markdownPlans || mode || (turn?.status === 'completed' && turn.workedMS !== undefined))) {
      priorAssistant.progress = {
        ...priorAssistant.progress,
        ...(turn?.status === 'completed' && turn.workedMS !== undefined ? { durationMS: turn.workedMS } : {}),
        ...(plan ? { plan } : {}),
        ...(markdownPlans ? { markdownPlans } : {}),
        ...(mode ? { mode } : {}),
      }
    }
    if (turn?.status === 'completed' && turn.usage && (turn.usage.inputTokens || turn.usage.outputTokens || turn.usage.usdMicros)) {
      priorAssistant.usage = { inputTokens: turn.usage.inputTokens, outputTokens: turn.usage.outputTokens, usdMicros: turn.usage.usdMicros }
    }
    return out
  }
  const trailing = flush(state, [segment], turn, turnID, runID, true)
  settleEarlierActiveAssistants(out, undefined, effectiveActive)
  out.push(...trailing)
  return out
}

function isVisibleAssistantTurnItem(
  state: ChatState,
  item: Item,
  effectiveActive: boolean,
  knownSubagentIDs: ReadonlySet<string>,
): boolean {
  switch (item.type) {
    case 'tool_call': {
      const name = typeof record(item.data).name === 'string' ? (record(item.data).name as string) : ''
      return !isMetaFocusTool(name) && !isMetaStepsTool(name)
    }
    case 'agent_message':
      return Boolean(item.content || item.status === 'in_progress')
    case 'notice':
      return Boolean(item.content)
    case 'reasoning':
      return Boolean(item.content?.trim())
    case 'subagent': {
      const sub = subagentOf(item, state)
      return Boolean(sub && (!sub.parentSubagentID || !knownSubagentIDs.has(sub.parentSubagentID)))
    }
    case 'approval':
    case 'input': {
      const request = currentRequest(state, item)
      return Boolean(request && (request.state === 'resolved' || (request.state === 'pending' && effectiveActive) || isSupersededInputRequest(request)))
    }
    default:
      return false
  }
}

function hasVisibleAssistantItemAfter(
  state: ChatState,
  items: readonly Item[],
  index: number,
  effectiveActive: boolean,
  knownSubagentIDs: ReadonlySet<string>,
): boolean {
  for (let j = index + 1; j < items.length; j++) {
    if (isVisibleAssistantTurnItem(state, items[j], effectiveActive, knownSubagentIDs)) return true
  }
  return false
}

function segmentHasInFlightWork(segment: Segment): boolean {
  return segment.tools.some(tool => tool.pending)
    || segment.messages.some(message => message.status === 'in_progress')
    || segment.trace.some(block =>
      (block.kind === 'reasoning' && block.pending === true)
      || (block.kind === 'subagent' && block.subagent.status === 'running'),
    )
}

function prepareSegment(segment: Segment): PreparedSegment {
  if (segment.prepared) return segment.prepared
  dedupeRenderUI(segment)
  const fallbackFocus = extractMetaTools(segment)
  const planReview = extractPresentPlan(segment)
  segment.prepared = { fallbackFocus, planReview }
  return segment.prepared
}

function segmentHasVisibleContent(segment: Segment): boolean {
  const { planReview } = prepareSegment(segment)
  return Boolean(
    segment.approval
    || planReview
    || segment.trace.length > 0
    || segment.supersededQuestions.length > 0
    || segment.messages.some(message => Boolean(message.content)),
  )
}

function settleEarlierActiveAssistants(messages: ChatMessage[], keepActive?: ChatMessage, turnActive = false): void {
  for (const msg of messages) {
    if (msg.role !== 'assistant' || msg === keepActive || !msg.progress) continue
    if (isAITurnProgressActive(msg.progress.status)) {
      msg.streaming = false
      msg.progress = {
        ...(msg.progress.stoppedByViewer !== undefined ? { stoppedByViewer: msg.progress.stoppedByViewer } : {}),
        status: 'completed',
        ...(msg.progress.plan ? { plan: msg.progress.plan } : {}),
        ...(msg.progress.mode ? { mode: msg.progress.mode } : {}),
        ...(turnActive ? { turnActive: true } : {}),
        trace: msg.progress.trace,
      }
    } else if (turnActive && !msg.progress.turnActive && msg.tools.some(tool => tool.pending)) {
      msg.progress = { ...msg.progress, turnActive: true }
    }
  }
}

function findLastAssistant(messages: readonly ChatMessage[]): ChatMessage | undefined {
  for (let i = messages.length - 1; i >= 0; i--) {
    if (messages[i].role === 'assistant') return messages[i]
  }
  return undefined
}

function inFlightSegmentStatus(turn: Turn | undefined, segment: Segment): AITurnProgressStatus {
  if (turn?.cancelRequested) return 'stopping'
  if (turn?.status === 'waiting' && segment.tools.some(tool => tool.pending)) return 'waiting'
  return 'running'
}

// A turn the state has no record of: active while any of its items is.
function inferredTurn(turnID: string, items: Item[]): Turn {
  const active = items.some(item => item.status === 'in_progress')
  return { id: turnID, sessionID: '', actor: '', status: active ? 'running' : 'completed', createdAt: items[0]?.createdAt ?? '' }
}

// settleMessages moves every non-final message of the segment so far into the
// trace: the model kept working after it, so it was commentary, not the answer.
// Explicitly finalized messages stay retained so a trailing tool call with a
// higher seq cannot hide a completed answer.
function settleMessages(segment: Segment): void {
  const retained: Item[] = []
  for (const item of segment.messages) {
    if (item.phase === 'final') {
      retained.push(item)
      continue
    }
    if (item.content) segment.trace.push({ id: item.id, kind: 'commentary', content: item.content, createdAt: item.createdAt })
  }
  segment.messages = retained
}

function isPlatformRenderUIToolName(name: string, args?: string): boolean {
  const trimmed = name.trim()
  if (
    trimmed === 'render_ui'
    || trimmed === 'Run render_ui'
    || trimmed === 'mcp__platform__render_ui'
    || trimmed === 'platform: render_ui'
    || trimmed === 'platform:render_ui'
    || trimmed === 'platform/render_ui'
    || trimmed === 'platform.render_ui'
    || trimmed === 'platform__render_ui'
  ) {
    return true
  }
  if (trimmed === 'MCP Tool render_ui' && args) {
    try {
      const parsed = JSON.parse(args) as Record<string, unknown> | null
      const server = parsed && (parsed.ServerName ?? parsed.serverName)
      return server === 'platform'
    } catch {
      return false
    }
  }
  return false
}

function normalizeRenderUIID(raw: string): string {
  return raw.trim().toLowerCase().replace(/[^a-z0-9_-]+/g, '-').replace(/^-+|-+$/g, '')
}

function parseRenderUIArgID(args?: string): string {
  if (!args) return ''
  try {
    let parsed: unknown = JSON.parse(args)
    for (let depth = 0; depth < 3 && parsed && typeof parsed === 'object'; depth++) {
      const obj = parsed as Record<string, unknown>
      const nestedArgs = obj.arguments ?? obj.Arguments
      if (typeof nestedArgs === 'string') {
        parsed = JSON.parse(nestedArgs)
        continue
      }
      if (nestedArgs && typeof nestedArgs === 'object') {
        parsed = nestedArgs
        continue
      }
      if (typeof obj.id === 'string' && obj.id.trim()) return normalizeRenderUIID(obj.id)
      break
    }
  } catch {
    return ''
  }
  return ''
}

function dedupeRenderUI(segment: Segment): void {
  const uiIDCounts = new Map<string, number>()
  let unmatchedReceipts = 0
  for (const t of segment.tools) {
    if (!t.ui) continue
    unmatchedReceipts++
    const id = normalizeRenderUIID(t.ui.id)
    if (id) uiIDCounts.set(id, (uiIDCounts.get(id) ?? 0) + 1)
  }
  if (unmatchedReceipts === 0) return
  const drop = new Set<ToolCall>()
  const unparsed: ToolCall[] = []
  for (const t of segment.tools) {
    if (t.ui || t.pending || t.error || segment.cancelledTools.has(t) || !isPlatformRenderUIToolName(t.name, t.args)) continue
    const argID = parseRenderUIArgID(t.args)
    if (argID) {
      const count = uiIDCounts.get(argID) ?? 0
      if (count > 0) {
        uiIDCounts.set(argID, count - 1)
        unmatchedReceipts--
        drop.add(t)
      }
    } else {
      unparsed.push(t)
    }
  }
  for (const t of unparsed) {
    if (unmatchedReceipts <= 0) break
    unmatchedReceipts--
    drop.add(t)
  }
  if (drop.size === 0) return
  segment.tools = segment.tools.filter(t => !drop.has(t))
  segment.trace = segment.trace.filter(entry => entry.kind !== 'tool' || !drop.has(entry.tool))
}

export function normalizeMetaToolName(name: string): string {
  return name.trim().replace(/^(?:run|mcp tool)\s+/i, '').trim().toLowerCase()
}

export function isMetaFocusTool(name: string): boolean {
  const n = normalizeMetaToolName(name)
  return n === 'update_focus' || n.endsWith(':update_focus') || n.endsWith(': update_focus') || n.endsWith('.update_focus') || n.endsWith('__update_focus')
}

export function isMetaStepsTool(name: string): boolean {
  const n = normalizeMetaToolName(name)
  return n === 'update_steps' || n.endsWith(':update_steps') || n.endsWith(': update_steps') || n.endsWith('.update_steps') || n.endsWith('__update_steps')
}

export function isMetaTurnTool(name: string): boolean {
  return isMetaFocusTool(name) || isMetaStepsTool(name)
}

function parseFocusArg(args?: string): string | undefined {
  if (!args) return undefined
  try {
    let parsed: unknown = JSON.parse(args)
    for (let depth = 0; depth < 3 && parsed && typeof parsed === 'object'; depth++) {
      const obj = parsed as Record<string, unknown>
      const raw = typeof obj.focus === 'string' ? obj.focus : (typeof obj.Focus === 'string' ? obj.Focus : '')
      const clean = raw.replace(/\s+/g, ' ').trim()
      if (clean) return clean
      const nested = obj.arguments ?? obj.Arguments
      if (typeof nested === 'string') parsed = JSON.parse(nested)
      else if (nested && typeof nested === 'object') parsed = nested
      else break
    }
    return undefined
  } catch {
    return undefined
  }
}

function extractMetaTools(segment: Segment): string | undefined {
  const drop = new Set<ToolCall>()
  let fallbackFocus: string | undefined
  for (const t of segment.tools) {
    if (isMetaFocusTool(t.name)) {
      const f = parseFocusArg(t.args)
      if (f) fallbackFocus = f
      drop.add(t)
    } else if (isMetaStepsTool(t.name)) {
      drop.add(t)
    }
  }
  if (drop.size > 0) {
    segment.tools = segment.tools.filter(t => !drop.has(t))
    segment.trace = segment.trace.filter(entry => entry.kind !== 'tool' || !drop.has(entry.tool))
  }
  return fallbackFocus
}

function isPresentPlanToolName(name: string, args?: string): boolean {
  const trimmed = name.trim()
  if (
    trimmed === 'present_plan'
    || trimmed === 'Run present_plan'
    || trimmed === 'mcp__platform__present_plan'
    || trimmed === 'platform: present_plan'
    || trimmed === 'platform:present_plan'
    || trimmed === 'platform/present_plan'
    || trimmed === 'platform.present_plan'
    || trimmed === 'platform__present_plan'
  ) {
    return true
  }
  if (trimmed === 'MCP Tool present_plan' && args) {
    try {
      const parsed = JSON.parse(args) as Record<string, unknown> | null
      const server = parsed && (parsed.ServerName ?? parsed.serverName)
      return server === 'platform'
    } catch {
      return false
    }
  }
  return false
}

function clampText(raw: string, maxChars: number): string {
  const trimmed = raw.trim()
  if (trimmed.length <= maxChars) return trimmed
  return `${trimmed.slice(0, maxChars - 1).trimEnd()}…`
}

function parsePlanReviewObject(raw: unknown, requireType: boolean): PlanReviewCard | undefined {
  if (!raw || typeof raw !== 'object') return undefined
  const obj = raw as Record<string, unknown>
  if (requireType && obj.type !== 'railgrid.plan_review') return undefined
  const summary = typeof obj.summary === 'string' ? clampText(obj.summary, 600) : ''
  if (!summary) return undefined
  const title = typeof obj.title === 'string' && obj.title.trim() ? clampText(obj.title, 80) : 'Implementation Plan'
  const steps = Array.isArray(obj.steps)
    ? obj.steps
      .filter((s): s is string => typeof s === 'string' && s.trim().length > 0)
      .slice(0, 16)
      .map(s => clampText(s, 200))
    : undefined
  return {
    title,
    summary,
    ...(steps?.length ? { steps } : {}),
  }
}

function parsePlanReviewFromResult(raw: unknown, depth = 0): PlanReviewCard | undefined {
  if (depth > 8 || raw == null) return undefined
  if (typeof raw === 'string') {
    try {
      return parsePlanReviewFromResult(JSON.parse(raw), depth + 1)
    } catch {
      return undefined
    }
  }
  if (Array.isArray(raw)) {
    for (const entry of raw) {
      const card = parsePlanReviewFromResult(entry, depth + 1)
      if (card) return card
    }
    return undefined
  }
  if (typeof raw === 'object') {
    const direct = parsePlanReviewObject(raw, true)
    if (direct) return direct
    const obj = raw as Record<string, unknown>
    if (obj.type === 'text' && typeof obj.text === 'string') {
      return parsePlanReviewFromResult(obj.text, depth + 1)
    }
    if (obj.content != null) {
      return parsePlanReviewFromResult(obj.content, depth + 1)
    }
  }
  return undefined
}

function parsePlanReview(tool: ToolCall): PlanReviewCard | undefined {
  if (tool.result) {
    return parsePlanReviewFromResult(tool.result)
  }
  if (tool.args) {
    try {
      let parsed: unknown = JSON.parse(tool.args)
      for (let depth = 0; depth < 3 && parsed && typeof parsed === 'object'; depth++) {
        const obj = parsed as Record<string, unknown>
        const card = parsePlanReviewObject(obj, false)
        if (card) return card
        const nested = obj.arguments ?? obj.Arguments
        if (typeof nested === 'string') parsed = JSON.parse(nested)
        else if (nested && typeof nested === 'object') parsed = nested
        else break
      }
    } catch {
      return undefined
    }
  }
  return undefined
}

function extractPresentPlan(segment: Segment): PlanReviewCard | undefined {
  const drop = new Set<ToolCall>()
  let card: PlanReviewCard | undefined
  for (const t of segment.tools) {
    if (t.pending || t.error || segment.cancelledTools.has(t) || !isPresentPlanToolName(t.name, t.args)) continue
    const parsed = parsePlanReview(t)
    if (!parsed) continue
    card = parsed
    drop.add(t)
  }
  if (drop.size > 0) {
    segment.tools = segment.tools.filter(t => !drop.has(t))
    segment.trace = segment.trace.filter(entry => entry.kind !== 'tool' || !drop.has(entry.tool))
  }
  return card
}

function isFocusBeforeSubagents(
  state: ChatState,
  turnID: string,
  trace: readonly ChatTraceBlock[],
  usesEventFocus: boolean,
  metaFocusSeq?: number,
  metaFocusAt?: string,
): boolean {
  const subagentBlocks = trace.filter((b): b is Extract<ChatTraceBlock, { kind: 'subagent' }> => b.kind === 'subagent')
  if (!subagentBlocks.some(b => b.subagent.status === 'running')) return false
  let latestSubAt: string | undefined
  let maxSubSeq = 0
  for (const block of subagentBlocks) {
    const sub = block.subagent
    if (sub.seq > maxSubSeq) maxSubSeq = sub.seq
    const createdAt = sub.createdAt || block.createdAt
    if (createdAt && (!latestSubAt || isTimestampNewer(createdAt, latestSubAt))) latestSubAt = createdAt
    if (sub.status !== 'running' && sub.updatedAt && (!latestSubAt || isTimestampNewer(sub.updatedAt, latestSubAt))) {
      latestSubAt = sub.updatedAt
    }
  }
  if (!usesEventFocus) {
    if (metaFocusSeq && maxSubSeq > 0) return metaFocusSeq < maxSubSeq
    if (metaFocusAt && latestSubAt) return compareTimestamps(metaFocusAt, latestSubAt) < 0
    return false
  }
  const fMeta = state.focusMeta?.get(turnID)
  const sMeta = state.subagentLifecycleMeta?.get(turnID)
  if (fMeta?.eventSeq && sMeta?.eventSeq) {
    return fMeta.eventSeq < sMeta.eventSeq
  }
  if (sMeta?.updatedAt && (!latestSubAt || isTimestampNewer(sMeta.updatedAt, latestSubAt))) {
    latestSubAt = sMeta.updatedAt
  }
  if (fMeta?.updatedAt && latestSubAt) {
    return compareTimestamps(fMeta.updatedAt, latestSubAt) < 0
  }
  return false
}

function flush(state: ChatState, segments: Segment[], turn: Turn | undefined, turnID: string, runID: string | undefined, last: boolean): ChatMessage[] {
  const out: ChatMessage[] = []
  segments.forEach((segment, index) => {
    const { fallbackFocus, planReview } = prepareSegment(segment)
    const final = last && index === segments.length - 1
    // Of the messages still in the segment, commentary-phase ones are trace;
    // the last of the rest is the answer.
    const answers = segment.messages.filter(item => item.phase !== 'commentary')
    const answer = answers[answers.length - 1]
    for (const item of segment.messages) {
      if (item !== answer && item.content) segment.trace.push({ id: item.id, kind: 'commentary', content: item.content, createdAt: item.createdAt })
    }
    if (!final && !answer?.content && !planReview && segment.trace.length === 0 && segment.supersededQuestions.length === 0) return
    const status = final
      ? progressStatus(turn?.status, turn?.cancelRequested)
      : ((!turn || isTurnActive(turn)) && segmentHasInFlightWork(segment)
          ? inFlightSegmentStatus(turn, segment)
          : 'completed')
    const active = final && isTurnActive(turn)
    const plan = final ? state.plans?.get(turnID) : undefined
    const mdMap = final ? state.markdownPlans?.get(turnID) : undefined
    const markdownPlans = mdMap && mdMap.size > 0 ? [...mdMap.values()] : undefined
    const mode = final ? state.modes?.get(turnID) : undefined
    const statusActive = isAITurnProgressActive(status)
    const eventFocus = final ? state.focuses?.get(turnID) : undefined
    const focus = final
      ? (eventFocus || fallbackFocus)
      : (statusActive ? fallbackFocus : undefined)
    const focusBeforeSubagents = Boolean(
      statusActive
      && focus
      && isFocusBeforeSubagents(
        state,
        turnID,
        segment.trace,
        Boolean(eventFocus),
        segment.metaFocusSeq,
        segment.metaFocusAt,
      ),
    )
    const progress: ChatProgress = {
      status,
      ...(final || statusActive ? { startedAt: turn?.startedAt || turn?.createdAt } : {}),
      ...(final && turn?.runningSince ? { runningSince: turn.runningSince } : {}),
      durationMS: final ? turn?.workedMS : undefined,
      ...(focus ? { focus } : {}),
      ...(focusBeforeSubagents ? { focusBeforeSubagents: true } : {}),
      ...(plan ? { plan } : {}),
      ...(markdownPlans ? { markdownPlans } : {}),
      ...(mode ? { mode } : {}),
      trace: segment.trace,
    }
    const message: ChatMessage = {
      id: segment.id,
      role: 'assistant',
      content: answer?.content ?? '',
      createdAt: segment.createdAt || turn?.createdAt,
      turnID,
      runID,
      tools: segment.tools,
      streaming: active,
      progress,
    }
    if (planReview) message.planReview = planReview
    if (segment.supersededQuestions.length) message.supersededQuestions = [...segment.supersededQuestions]
    if (segment.approval) message.approval = segment.approval
    const stopReason = typeof record(answer?.data).stopReason === 'string' ? (record(answer?.data).stopReason as string).trim() : ''
    if (stopReason) message.stopReason = stopReason
    if (final && turn?.status === 'failed') message.error = turn.error?.message || 'The turn failed.'
    if (final && !active && turn?.usage && (turn.usage.inputTokens || turn.usage.outputTokens || turn.usage.usdMicros)) {
      message.usage = { inputTokens: turn.usage.inputTokens, outputTokens: turn.usage.outputTokens, usdMicros: turn.usage.usdMicros }
    }
    out.push(message)
  })
  return out
}
