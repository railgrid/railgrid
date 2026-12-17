// What the Activity and Run pages show of a Run and of an inbox request,
// derived from the v2 objects: the Run kind (agents.ai.railgrid.ai), its
// turn's trace projected by chat/reducer.ts, and the assistant engine's
// requests as the add-on's inbox verb lists them.

import { applyEvent, applyItems, applyTurn, emptyChatState, pendingRequests, project, type ChatState } from './chat/reducer'
import { redactTechnicalSecrets, sanitizeTechnicalDiagnostic } from './failure-presentation'
import { runPreview } from './run-preview'
import type { AgentQuestion, InboxItem, QuestionReply, Run, RunPhase, RunTrace, ToolCall } from './types'

export type RunClass = 'interactive' | 'background'

// A channel message is a person talking to the agent; every other trigger
// (schedule, heartbeat, wakeup, event, api) is an unattended turn.
const INTERACTIVE_TRIGGERS = new Set(['channel'])

export interface RunSummary {
  id: string
  agent: string
  sessionID?: string
  trigger: string
  class: RunClass
  phase: RunPhase
  inputPreview?: string
  message?: string
  inputTokens: number
  outputTokens: number
  usdMicros: number
  createdAt: string
  startedAt?: string
  finishedAt?: string
  workedDurationMS?: number
  durationMS?: number
  harness: boolean
}

const PHASES_KNOWN = new Set<string>(['Pending', 'Running', 'PendingApproval', 'Succeeded', 'Failed', 'Aborted'])

export function runSummary(object: Run): RunSummary {
  const meta = object.metadata ?? ({} as Run['metadata'])
  const spec = object.spec ?? ({} as Run['spec'])
  const status = object.status ?? {}
  const usage = status.usage ?? {}
  const phase = PHASES_KNOWN.has(status.phase ?? '') ? status.phase as RunPhase : 'Pending'
  return {
    id: meta.name || '',
    agent: spec.agentRef || '',
    sessionID: status.turn?.sessionID || spec.sessionID || undefined,
    trigger: spec.trigger || '',
    class: INTERACTIVE_TRIGGERS.has(spec.trigger || '') ? 'interactive' : 'background',
    phase,
    inputPreview: spec.inputPreview,
    message: status.message,
    inputTokens: usage.inputTokens ?? 0,
    outputTokens: usage.outputTokens ?? 0,
    usdMicros: usage.usdMicros ?? 0,
    createdAt: meta.creationTimestamp || status.startedAt || '',
    startedAt: status.startedAt,
    finishedAt: status.finishedAt,
    durationMS: usage.durationMS,
    workedDurationMS: usage.workedDurationMS,
    // Only a harness run records harness settings; a run with none is not
    // marked either way.
    harness: !!spec.harnessSettings,
  }
}

export type PhaseMeta = { label: string; cls: string; tone: 'success' | 'warning' | 'danger' }

export const PHASE_META: Record<RunPhase, PhaseMeta> = {
  Pending: { label: 'Pending', cls: 'pending', tone: 'warning' },
  Running: { label: 'Running', cls: 'running', tone: 'warning' },
  PendingApproval: { label: 'Needs approval', cls: 'approval', tone: 'warning' },
  Succeeded: { label: 'Succeeded', cls: 'ok', tone: 'success' },
  Failed: { label: 'Failed', cls: 'failed', tone: 'danger' },
  Aborted: { label: 'Aborted', cls: 'aborted', tone: 'danger' },
}

export const PHASES: RunPhase[] = ['Pending', 'Running', 'PendingApproval', 'Succeeded', 'Failed', 'Aborted']
export const LIVE_PHASES = new Set<RunPhase>(['Pending', 'Running', 'PendingApproval'])

export function phaseMeta(phase: string): PhaseMeta {
  return PHASE_META[phase as RunPhase] || { label: phase, cls: 'pending', tone: 'warning' }
}

// ---- how a run went: what the waits and the run page say ----------------------

// runOutcome is the one line a finished or parked run is announced with;
// none for a run still working (a wait that timed out).
export function runOutcome(run: Run): { tone: 'ok' | 'error' | 'info'; text: string } | undefined {
  const phase = run.status?.phase
  const message = run.status?.message?.trim()
  switch (phase) {
    case 'Succeeded': return { tone: 'ok', text: 'finished.' }
    case 'Failed': return { tone: 'error', text: message ? `failed: ${message}` : 'failed.' }
    case 'Aborted': return { tone: 'error', text: 'was stopped.' }
    case 'PendingApproval': return { tone: 'info', text: 'is waiting for you.' }
    default: return undefined
  }
}

export interface RunCheck {
  type: string
  title: string
  tone: 'success' | 'warning' | 'danger' | 'muted'
  status: string
  message?: string
}

// runChecks are the run's retry, deadline, structured-result and callback
// conditions, as the person reads them.
export function runChecks(run: Run): RunCheck[] {
  const out: RunCheck[] = []
  const conditions = run.status?.conditions ?? []
  const find = (type: string) => conditions.find(c => c.type === type)
  const started = find('TurnStarted')
  if (started?.reason === 'RetryScheduled') {
    out.push({ type: 'TurnStarted', title: 'Retry', tone: 'warning', status: 'Retry scheduled', message: started.message })
  } else if (started?.reason === 'RetriesExhausted' || (run.status?.phase === 'Failed' && conditions.some(c => c.reason === 'RetriesExhausted'))) {
    const c = started?.reason === 'RetriesExhausted' ? started : conditions.find(c => c.reason === 'RetriesExhausted')
    out.push({ type: 'TurnStarted', title: 'Retry', tone: 'danger', status: 'Retries exhausted', message: c?.message })
  }
  const deadline = find('DeadlineExceeded')
  if (deadline && deadline.status === 'True') {
    out.push({ type: 'DeadlineExceeded', title: 'Time limit', tone: 'danger', status: 'Deadline exceeded', message: deadline.message })
  }
  const result = find('StructuredResult')
  if (result) {
    const valid = result.reason === 'Valid' || result.status === 'True'
    out.push({ type: 'StructuredResult', title: 'Structured result', tone: valid ? 'success' : 'danger', status: valid ? 'Valid' : (result.reason || 'Invalid'), message: result.message })
  }
  const callback = find('CallbackDelivered')
  if (callback) {
    const delivered = callback.status === 'True'
    out.push({ type: 'CallbackDelivered', title: 'Callback', tone: delivered ? 'success' : callback.status === 'False' ? 'danger' : 'muted', status: delivered ? 'Delivered' : (callback.reason || 'Not delivered'), message: callback.message })
  }
  return out
}

// ---- inbox requests ----------------------------------------------------------

function jsonText(value: unknown): string {
  if (value === undefined || value === null || value === '') return ''
  if (typeof value === 'string') return value
  try { return JSON.stringify(value) } catch { return '' }
}

// requestTool and requestArgs read an approval's disclosure: the engine's
// {tool, args}, or a harness's {tool, input}. Args go to the approval card as
// JSON text, which is what it validates.
export function requestTool(payload: unknown): string {
  const p = (payload && typeof payload === 'object' ? payload : {}) as Record<string, unknown>
  return typeof p.tool === 'string' ? p.tool : ''
}

export function requestArgs(payload: unknown): string {
  const p = (payload && typeof payload === 'object' ? payload : {}) as Record<string, unknown>
  return jsonText(p.args !== undefined ? p.args : p.input)
}

// requestQuestions are a harness's several questions at once; ask_user asks
// one, in the prompt.
export function requestQuestions(payload: unknown): AgentQuestion[] | undefined {
  const p = (payload && typeof payload === 'object' ? payload : {}) as Record<string, unknown>
  if (!Array.isArray(p.questions)) return undefined
  const out: AgentQuestion[] = []
  p.questions.forEach((raw, index) => {
    const q = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
    const prompt = typeof q.prompt === 'string' ? q.prompt : typeof q.question === 'string' ? q.question : ''
    if (!prompt) return
    const options = Array.isArray(q.options)
      ? q.options.flatMap(o => {
        const opt = (o && typeof o === 'object' ? o : {}) as Record<string, unknown>
        return typeof opt.label === 'string' ? [{ label: opt.label, ...(typeof opt.description === 'string' ? { description: opt.description } : {}) }] : []
      })
      : undefined
    out.push({ id: typeof q.id === 'string' && q.id ? q.id : String(index), prompt, ...(options?.length ? { options } : {}) })
  })
  return out.length ? out : undefined
}

export function inboxIsQuestion(item: Pick<InboxItem, 'kind'>): boolean {
  return item.kind === 'question' || item.kind === 'input'
}

// replyAnswer is the text `respond` takes: an answer as written, several
// answers as JSON.
export function replyAnswer(reply: QuestionReply | undefined): string {
  if (reply === undefined) return ''
  return typeof reply === 'string' ? reply.trim() : JSON.stringify(reply)
}

// ---- a run's trace -------------------------------------------------------------

export type StepOutcome = 'ok' | 'error' | 'pending' | 'approved' | 'denied'

export interface RunStep {
  id: string
  tool: string
  args?: string
  result?: string
  outcome: StepOutcome
  error?: string
  exitCode?: number
  outcomeUnknown?: boolean
  durationMS?: number
  at?: string
  call?: ToolCall
}

export interface PendingRequest {
  inboxID: string
  kind: 'approval' | 'question'
  tool: string
  args: string
  question?: string
  questions?: AgentQuestion[]
}

export interface RunTraceView {
  sessionID: string
  // input is the person's or the source's whole message, where the trace
  // has it; output the turn's answer.
  input?: string
  output?: string
  steps: RunStep[]
  pending?: PendingRequest
  error?: string
}

// traceState folds a trace response into a ChatState; a later page of the
// same run's trace is folded into the state it returns.
export function traceState(trace: RunTrace, state?: ChatState): ChatState {
  const s = state && state.sessionID === trace.sessionID ? state : emptyChatState(trace.sessionID)
  for (const event of trace.events ?? []) applyEvent(s, event)
  applyItems(s, trace.items ?? [])
  if (trace.turn) applyTurn(s, trace.turn)
  return s
}

export function traceView(state: ChatState, turnID?: string): RunTraceView {
  const messages = project(state).filter(m => !turnID || m.turnID === turnID)
  const steps: RunStep[] = []
  let input: string | undefined
  let output: string | undefined
  let error: string | undefined
  for (const message of messages) {
    if (message.role === 'user') {
      if (!message.questionPrompt && !message.steer && input === undefined) input = message.content
      continue
    }
    if (message.content) output = message.content
    if (message.error) error = message.error
    for (const block of message.progress?.trace ?? []) {
      if (block.kind === 'tool') {
        const tool = block.tool
        steps.push({
          id: block.id,
          tool: tool.name,
          args: tool.args || undefined,
          result: tool.result || undefined,
          outcome: tool.pending ? 'pending' : tool.error ? 'error' : 'ok',
          error: typeof tool.error === 'string' ? tool.error : undefined,
          exitCode: tool.exitCode,
          outcomeUnknown: tool.outcomeUnknown,
          durationMS: tool.durationMS,
          at: block.createdAt,
          call: tool,
        })
      } else if (block.kind === 'permission') {
        steps.push({ id: block.id, tool: block.tool || 'approval', args: block.args || undefined, outcome: block.decision })
      } else if (block.kind === 'subagent') {
        const sub = block.subagent
        steps.push({
          id: block.id,
          tool: `Subagent: ${sub.role}`,
          args: sub.prompt || undefined,
          result: sub.final || sub.error || undefined,
          outcome: sub.status === 'running' ? 'pending' : sub.status === 'failed' || sub.status === 'cancelled' ? 'error' : 'ok',
          error: sub.status === 'failed' ? (sub.error || 'Subagent failed') : undefined,
          durationMS: sub.durationMS,
          at: block.createdAt,
        })
      }
    }
  }
  const request = pendingRequests(state).filter(r => !turnID || r.turnID === turnID).at(-1)
  let pending: PendingRequest | undefined
  if (request) {
    pending = request.kind === 'input'
      ? { inboxID: request.id, kind: 'question', tool: '', args: '', question: request.prompt, questions: requestQuestions(request.payload) }
      : { inboxID: request.id, kind: 'approval', tool: requestTool(request.payload), args: requestArgs(request.payload) }
  }
  return { sessionID: state.sessionID, input, output, steps, pending, error }
}

/** Shorten a Git object ID for display while preserving the full value for copy/hover. */
export function shortSha(sha: string | undefined, length = 8): string {
  const trimmed = (sha ?? '').trim()
  if (!trimmed || length <= 0) return ''
  return trimmed.length > length ? trimmed.slice(0, length) : trimmed
}

/** Derive a scannable run heading from its request text, falling back to the agent name. */
export function runDisplayTitle(
  run: { input?: string; inputPreview?: string; agent?: string } | null | undefined,
  maxChars = 96,
): string {
  const raw = run?.input?.trim() ? run.input : run?.inputPreview
  const summary = raw ? runPreview(redactTechnicalSecrets(raw), maxChars) : ''
  if (summary) return summary
  return run?.agent?.trim() || 'Run'
}

/** Suppress repository publish messages that only repeat the commit, branch, or no-change state already shown. */
export function distinctPublishMessage(
  message: string | undefined,
  result?: { commit?: string; branch?: string; noChanges?: boolean; pullRequest?: { number: number } },
): string | undefined {
  const trimmed = (message ?? '').trim()
  if (!trimmed) return undefined
  const lower = trimmed.toLowerCase()
  if (result?.noChanges && lower === 'the attempt changed nothing') return undefined
  const commit = (result?.commit ?? '').trim()
  if (commit) {
    const lowerCommit = commit.toLowerCase()
    if (lower === lowerCommit) return undefined
    const branch = (result?.branch ?? '').trim().toLowerCase()
    if (branch) {
      if (lower === `${lowerCommit} on ${branch}`) return undefined
      if (result?.pullRequest && lower === `${lowerCommit} on ${branch}, pull request #${result.pullRequest.number}`) {
        return undefined
      }
    }
  }
  return sanitizeTechnicalDiagnostic(trimmed) || undefined
}
