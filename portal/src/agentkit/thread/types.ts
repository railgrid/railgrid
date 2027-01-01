// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Assistant engine wire types (pkg/addons/ai/assistant/types.go) and chat
// view-model types shared across agents and third-party add-ons.

import type { AgentKitAttachmentReceipt, AgentKitComposerPart } from '../composer'
import type { AIMarkdownPlanView, AIPlanView, AITurnProgressStatus } from '../conversation'
import type { PullRequestProvider, PullRequestState, TrackedPullRequest } from './pullRequests'

export type { PullRequestProvider, PullRequestState, TrackedPullRequest }

// ---- assistant engine (pkg/addons/ai/assistant/types.go) ----------------------

export type TurnStatus = 'queued' | 'running' | 'waiting' | 'completed' | 'failed' | 'interrupted'
export type RequestKind = 'approval' | 'input'
export type ItemType = 'user_message' | 'agent_message' | 'reasoning' | 'tool_call' | 'approval' | 'input' | 'compaction' | 'notice' | 'subagent'
export type ItemStatus = 'in_progress' | 'completed' | 'failed'

export interface Usage {
  inputTokens: number
  outputTokens: number
  usdMicros: number
  completeness?: string
  costBasis?: string
}

export interface Session {
  id: string
  createdBy: string
  visibility: 'private' | 'shared'
  title?: string
  runtime?: string
  model?: string
  settings?: { hidden?: boolean; project?: string; projects?: string[]; touchedProjects?: string[]; reasoningEffortByModel?: Record<string, string>; [key: string]: unknown }
  runtimeState?: Record<string, unknown>
  archived?: boolean
  activeTurnID?: string
  activeTurnStatus?: TurnStatus
  activeRequestKind?: RequestKind
  eventSeq: number
  itemSeq: number
  createdAt: string
  updatedAt: string
}

export interface SessionSnapshot {
  session?: Session
  items: Item[]
  turns: Turn[]
  requests: Request[]
  events?: SessionEvent[]
  eventSeq: number
  hasEarlier?: boolean
  truncated?: boolean
}

export interface Turn {
  id: string
  sessionID: string
  actor: string
  trigger?: string
  clientRequestID?: string
  mode?: string
  status: TurnStatus
  parentTurnID?: string
  revision?: number
  cancelRequested?: boolean
  usage?: Usage
  result?: unknown
  error?: { message?: string } | null
  createdAt: string
  startedAt?: string
  runningSince?: string
  finishedAt?: string
  workedMS?: number
}

export interface Item {
  sessionID: string
  seq: number
  id: string
  turnID?: string
  type: ItemType | string
  role?: string
  status: ItemStatus | string
  phase?: 'commentary' | 'final' | string
  content?: string
  data?: unknown
  through?: number
  createdAt: string
  updatedAt: string
}

export type EventType =
  | 'session.created' | 'session.updated'
  | 'turn.started' | 'turn.running' | 'turn.steered' | 'turn.continued' | 'turn.waiting' | 'turn.completed' | 'turn.failed' | 'turn.interrupted'
  | 'item.started' | 'item.delta' | 'item.updated' | 'item.completed'
  | 'approval.requested' | 'approval.resolved' | 'input.requested' | 'input.resolved'
  | 'usage'
  | string

export interface SessionEvent {
  sessionID: string
  seq: number
  turnID?: string
  itemID?: string
  type: EventType
  data?: unknown
  createdAt: string
}

export interface Request {
  id: string
  sessionID: string
  turnID: string
  kind: RequestKind
  callID?: string
  prompt?: string
  payload?: unknown
  state: 'pending' | 'resolved' | 'canceled'
  response?: { approved?: boolean; answer?: string; note?: string; superseded?: boolean } | null
  resolvedBy?: string
  createdAt: string
  resolvedAt?: string
}

// ---- chat view model (what the chat components render) -----------------------

export interface ToolLocation {
  readonly path: string
  readonly line?: number
}

export interface ToolDiff {
  readonly path: string
  readonly additions?: number
  readonly deletions?: number
}

export interface ToolCall {
  id: string
  name: string
  title?: string
  kind?: string
  locations?: readonly ToolLocation[]
  diffs?: readonly ToolDiff[]
  args?: string
  result?: string
  error?: string | boolean
  // A harness's shell commands report these; the model runtime's tools do not.
  exitCode?: number
  outcomeUnknown?: boolean
  durationMS?: number
  // pending until the call's item settles.
  pending: boolean
  // The MCP App the call's tool names, as its item recorded it (mcp-apps/).
  app?: ToolApp
  // The Generative UI widget/mock emitted by render_ui (generative-ui/).
  ui?: ToolUI
  // Persisted tool-generated images (e.g. screenshots) linked to the attachment store.
  images?: AgentKitAttachmentReceipt[]
}

// ToolApp is the app receipt of a tool item (ai/assistant/tools AppReceipt)
// and the item it is on: what the mcp-app verb is asked about, and what its
// answer is checked against.
export interface ToolApp {
  itemID: string
  seq: number
  connection: string
  resourceUri: string
  resultSha256: string
}

export type ToolUIPlacement = 'inline' | 'workbench'

// ToolUI is the rendered UI receipt of a settled render_ui tool item.
export interface ToolUI {
  itemID: string
  seq: number
  id: string
  title: string
  placement: ToolUIPlacement
  summary?: string
  html: string
}

export type SubagentStatus = 'running' | 'completed' | 'failed' | 'cancelled'

export interface SubagentStep {
  readonly id: string
  readonly kind: 'tool' | 'message' | 'reasoning'
  readonly phase?: string
  readonly text?: string
  readonly name?: string
  readonly args?: string
  readonly status?: string
  readonly result?: string
  readonly failed?: boolean
  readonly exitCode?: number
  readonly durationMS?: number
}

export interface SubagentTurn {
  readonly itemID: string
  readonly seq: number
  readonly turnID?: string
  readonly prompt?: string
  readonly status: SubagentStatus
  readonly steps: readonly SubagentStep[]
  readonly final?: string
  readonly error?: string
  readonly inferred?: boolean
  readonly durationMS?: number
  readonly createdAt?: string
  readonly updatedAt?: string
}

export interface SubagentCall {
  readonly itemID: string
  readonly seq: number
  readonly turnID?: string
  readonly id: string
  readonly parentSubagentID?: string
  readonly callID?: string
  readonly conversationID?: string
  readonly role: string
  readonly agentType?: string
  readonly model?: string
  readonly prompt?: string
  readonly status: SubagentStatus
  readonly steps: readonly SubagentStep[]
  readonly turns?: readonly SubagentTurn[]
  readonly final?: string
  readonly error?: string
  readonly inferred?: boolean
  readonly durationMS?: number
  readonly createdAt?: string
  readonly updatedAt?: string
}

export type ChatTraceBlock =
  | { readonly id: string; readonly kind: 'commentary'; readonly content: string; readonly createdAt?: string }
  | { readonly id: string; readonly kind: 'reasoning'; readonly content: string; readonly pending?: boolean; readonly createdAt?: string; readonly updatedAt?: string; readonly durationMS?: number }
  | { readonly id: string; readonly kind: 'tool'; readonly tool: ToolCall; readonly createdAt?: string }
  | { readonly id: string; readonly kind: 'permission'; readonly decision: 'approved' | 'denied'; readonly tool: string; readonly args: string }
  | { readonly id: string; readonly kind: 'delegation'; readonly delegation: DelegatedCall; readonly tool: ToolCall; readonly createdAt?: string }
  | { readonly id: string; readonly kind: 'subagent'; readonly subagent: SubagentCall; readonly createdAt?: string }

// DelegatedCall is a delegate, spawn or join call as the chat shows it: who
// was handed what, and the Runs it started or collected, by name.
export interface DelegatedCall {
  readonly tool: 'delegate' | 'spawn' | 'join'
  readonly agent?: string
  readonly task?: string
  readonly runs: readonly { readonly name: string; readonly agent: string; readonly phase: string }[]
  readonly pending: boolean
  readonly error?: string
}

export interface ConfigOptionValue {
  readonly value: string
  readonly name?: string
  readonly description?: string
}

export interface ConfigOption {
  readonly id: string
  readonly name?: string
  readonly category?: string
  readonly type?: string
  readonly currentValue: string
  readonly options?: readonly ConfigOptionValue[]
}

export interface AvailableCommand {
  readonly name: string
  readonly description?: string
  readonly inputHint?: string
}

export interface ContextUsage {
  readonly used: number
  readonly size: number
  readonly inputTokens?: number
  readonly outputTokens?: number
}

export interface ChatProgress {
  readonly stoppedByViewer?: boolean
  readonly status: AITurnProgressStatus
  /** Set on settled earlier segments while the enclosing turn is still active,
   * so still-running parallel tools are not misclassified as outcome-unknown. */
  readonly turnActive?: boolean
  readonly startedAt?: string
  readonly runningSince?: string
  readonly durationMS?: number
  readonly focus?: string
  readonly focusBeforeSubagents?: boolean
  readonly plan?: AIPlanView
  readonly markdownPlans?: readonly AIMarkdownPlanView[]
  readonly mode?: string
  readonly trace: readonly ChatTraceBlock[]
}

export interface TurnUsage {
  inputTokens: number
  outputTokens: number
  usdMicros: number
}

// PermissionOptionView is one ceiling-filtered ACP permission option offered
// on a pending approval (e.g. Claude's ExitPlanMode choices).
export interface PermissionOptionView {
  optionId: string
  name: string
  kind: string
}

// PendingApproval is what a turn waits on: a GATE (a tool call, resolved by a
// verdict) or a QUESTION (ask_user or a harness prompt, resolved by an
// answer). inboxID is the engine request's id, which `respond` takes.
export interface PendingApproval {
  runID?: string
  turnID: string
  inboxID: string
  kind: 'approval' | 'question'
  tool: string
  args: string
  options?: PermissionOptionView[]
  question?: string
  // A harness may ask several questions at once (its payload's questions).
  questions?: AgentQuestion[]
  resolved?: 'approve' | 'deny' | 'answer'
}

export function pendingIsQuestion(pending: PendingApproval | null | undefined): boolean {
  return pending?.kind === 'question'
}

export interface PlanReviewCard {
  title: string
  summary: string
  steps?: string[]
}

export function activeRequestKindForTurn(
  turn: Pick<Turn, 'id' | 'status'> | null | undefined,
  pending: readonly Pick<Request, 'turnID' | 'kind'>[],
): RequestKind | undefined {
  if (!turn || turn.status !== 'waiting') return undefined
  const matching = pending.filter(request => request.turnID === turn.id)
  return (matching[matching.length - 1] ?? pending[pending.length - 1])?.kind
}

export function isWaitingOnQuestion(
  status: TurnStatus | string | undefined,
  requestKind: RequestKind | string | undefined,
): boolean {
  return status === 'waiting' && requestKind === 'input'
}

export interface PreviewAnnotationRect {
  x: number
  y: number
  width: number
  height: number
}

export interface PreviewAnnotationTarget {
  tag?: string
  role?: string
  name?: string
  text?: string
  locator?: string
  locatorStrategy?: string
  ancestors?: string[]
  rect?: PreviewAnnotationRect
}

export interface PreviewAnnotation {
  id: string
  projectName?: string
  comment: string
  documentID: string
  pagePath: string
  viewport: { width: number; height: number }
  target: PreviewAnnotationTarget
  anchor?: { x: number; y: number }
  attachmentID?: string
}

export interface AddonEventMeta {
  source?: string
  summary: string
  tone?: 'info' | 'success' | 'warning' | 'danger'
}

export interface ChatMessage {
  actorID?: string
  questionPrompt?: string
  questions?: AgentQuestion[]
  supersededQuestions?: readonly string[]
  addonEvent?: AddonEventMeta
  id: string
  role: 'user' | 'assistant'
  content: string
  contentParts?: AgentKitComposerPart[]
  // attachments are the ids of the files a person's message carried (the
  // user message item's data.attachments).
  attachments?: string[]
  // annotations are the preview element annotations a person's message carried
  // (the user message item's data.annotations).
  annotations?: PreviewAnnotation[]
  // skills are the ids/names of the skills pinned to a user turn
  // (the user message item's data.skills).
  skills?: string[]
  createdAt?: string
  error?: string
  stopReason?: string
  turnID?: string
  runID?: string
  steer?: boolean
  optimistic?: boolean
  tools: ToolCall[]
  usage?: TurnUsage
  approval?: PendingApproval
  planReview?: PlanReviewCard
  streaming?: boolean
  progress?: ChatProgress
}

export interface AgentQuestion {
  id: string
  prompt: string
  options?: { label: string; description?: string }[]
}

export type QuestionAnswers = Record<string, string | null>
// A reply is the answer text; a harness asking several questions at once is
// answered with each one's answer, sent to respond as JSON.
export type QuestionReply = string | QuestionAnswers
