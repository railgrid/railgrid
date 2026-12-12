// The agents add-on's view of the workspace: the agents.ai.railgrid.ai kinds
// as kcp serves them, the ai.railgrid.ai and edges.railgrid.ai kinds the
// pages pick from, the shapes of the add-on's own verbs, and the assistant
// engine's sessions, items, events and requests (pkg/addons/ai/assistant).

import type { AgentKitAttachmentReceipt, AgentKitComposerPart } from '@portal/agentkit/composer'
import type { AITurnProgressStatus } from '@portal/agentkit/conversation'
import type { AddonContext } from '@portal/addons/addonContext'

export type RailgridContext = AddonContext

// ---- kube basics -------------------------------------------------------------

export interface Condition {
  type: string
  status: 'True' | 'False' | 'Unknown' | string
  reason?: string
  message?: string
  lastTransitionTime?: string
  observedGeneration?: number
}

export interface ObjectMeta {
  name: string
  uid?: string
  resourceVersion?: string
  generation?: number
  creationTimestamp?: string
  deletionTimestamp?: string
  labels?: Record<string, string>
  annotations?: Record<string, string>
}

export interface KObject<S = unknown, T = unknown> {
  apiVersion?: string
  kind?: string
  metadata: ObjectMeta
  spec: S
  status?: T
}

export interface LocalRef {
  name: string
}

// ---- agents.ai.railgrid.ai ---------------------------------------------------

export type Autonomy = 'suggest' | 'ask' | 'auto'
export type RuntimeType = 'Model' | 'Harness'

export interface ToolGrant {
  connections?: LocalRef[]
  requireApproval?: string[]
}

export interface AgentChannelBinding {
  name: string
  channelRef: LocalRef
  primary?: boolean
}

export interface AgentSpec {
  displayName: string
  description?: string
  systemPrompt?: string
  runtime: {
    type: RuntimeType | string
    model?: { modelRef: LocalRef; background?: LocalRef; fallbacks?: LocalRef[] }
    harness?: {
      edgeRef: { kind: string; name: string }
      modelRef: LocalRef
      reasoningEffort?: string
      workspace?: string
      githubConnectionRef?: LocalRef
    }
  }
  skills?: LocalRef[]
  tools?: { interactive?: ToolGrant; background?: ToolGrant }
  // Whether the add-on binds the agent to the workspace's access role: reading
  // the workspace and calling the bound add-ons' tools. On unless false.
  workspaceAccess?: boolean
  memory?: { enabled?: boolean; maxNotes?: number }
  limits?: { maxToolTurns?: number; timeoutSeconds?: number; maxSpawnsPerRun?: number; maxConcurrentSpawns?: number }
  channels?: AgentChannelBinding[]
  autonomy?: Autonomy | string
  // The Agents this one may hand a task to (delegate, spawn and join).
  delegates?: LocalRef[]
  selfConfiguration?: AgentSelfConfiguration
}

export type SelfConfigScope = 'Prompt' | 'Triggers' | 'Memory'
export type SelfConfigApproval = 'Always' | 'Unattended' | 'Never'

// spec.selfConfiguration: what of itself the agent may change, and which
// changes wait for a person.
export interface AgentSelfConfiguration {
  enabled?: boolean
  scopes?: { name: SelfConfigScope }[]
  approval?: SelfConfigApproval
}

export interface AgentStatus {
  observedGeneration?: number
  serviceAccount?: { namespace: string; name: string }
  conditions?: Condition[]
}

export type Agent = KObject<AgentSpec, AgentStatus>

export type RunPhase = 'Pending' | 'Running' | 'PendingApproval' | 'Succeeded' | 'Failed' | 'Aborted'

export interface RunSpec {
  agentRef: string
  trigger: string
  sessionID?: string
  delivery?: { kind?: string; sourceName?: string; replyTarget?: string; notifyChannel?: string }
  idempotencyKey?: string
  inputPreview?: string
  harnessSettings?: { model?: string; reasoningEffort?: string }
  repository?: RunRepository
  // The turn of another agent that handed this run over (trigger delegation).
  parentRunRef?: RunParentRef
}

// RunParentRef is the turn that handed a delegated run over: name is its
// Run, empty for a chat turn.
export interface RunParentRef {
  name?: string
  agentRef: string
  sessionID: string
  turnID: string
  callID: string
}

// A repository run's block (README, Repository runs): a code Repository at
// an approved commit, where the result is published, and what files it
// hands back.
export interface RunRepository {
  repositoryRef: string
  baseCommit: string
  environmentID?: string
  commitMessage?: string
  branch?: string
  pullRequest?: { title: string; body?: string; base?: string; draft?: boolean }
  artifacts?: { name: string; path: string; mediaType?: string }[]
  verification?: { names?: string[]; commands?: string[] }
  requiredToolchains?: string[]
}

// What a repository run produced (Run status.result).
export interface RunResult {
  baseCommit: string
  commit?: string
  tree?: string
  noChanges?: boolean
  resultDigest?: string
  bundleDigest?: string
  bundleSize?: number
  snapshotRef?: string
  branch?: string
  pullRequest?: { number: number; url?: string; base?: string }
}

// The receipt of one file a repository run handed back: on the Run, and
// what runs/{name}/artifacts lists.
export interface RunArtifactReceipt {
  name: string
  digest: string
  size: number
  mediaType?: string
  createdAt?: string
}

// One artifact, as runs/{name}/artifact answers: its bytes base64.
export interface RunArtifactData extends RunArtifactReceipt {
  data: string
}

export interface RunStatus {
  phase?: RunPhase | string
  message?: string
  startedAt?: string
  finishedAt?: string
  turn?: { sessionID: string; turnID: string }
  usage?: {
    inputTokens?: number
    outputTokens?: number
    usdMicros?: number
    durationMS?: number
    workedDurationMS?: number
    completeness?: string
    costBasis?: string
  }
  output?: string
  result?: RunResult
  artifacts?: RunArtifactReceipt[]
  delivered?: boolean
  conditions?: Condition[]
}

export type Run = KObject<RunSpec, RunStatus>

export type ScheduleType = 'cron' | 'wakeup' | 'heartbeat'

export interface ScheduleSpec {
  agentRef: string
  type: ScheduleType | string
  schedule?: string
  timeZone?: string
  runAt?: string
  task?: string
  channelRef?: string
  checklist?: string
  suspend?: boolean
}

export interface ScheduleStatus {
  observedGeneration?: number
  nextRun?: string
  lastRun?: string
  lastRunName?: string
  disabledReason?: string
  conditions?: Condition[]
}

export type Schedule = KObject<ScheduleSpec, ScheduleStatus>

export interface DeliverySummary {
  time: string
  outcome: string
  reason?: string
  deliveryID?: string
  routed?: number
  fired?: number
}

export interface WebhookSpec {
  source: 'webhook' | 'github' | string
  displayName?: string
  deliveryRetention?: number
  recordBodies?: boolean
}

export interface WebhookStatus {
  url?: string
  lastReceived?: string
  lastDelivery?: DeliverySummary
  routes?: { name: string }[]
  conditions?: Condition[]
}

export type Webhook = KObject<WebhookSpec, WebhookStatus>

export interface TriggerSpec {
  agentRef: string
  webhookRef: string
  filter?: Record<string, string>
  task?: string
  channelRef?: string
  suspend?: boolean
}

export interface TriggerStatus {
  lastFired?: string
  lastRunName?: string
  lastReceived?: string
  lastDelivery?: DeliverySummary
  conditions?: Condition[]
}

export type Trigger = KObject<TriggerSpec, TriggerStatus>

export type ChannelType = 'telegram' | 'slack' | 'discord' | 'smtp'

export interface ChannelSpec {
  type: ChannelType | string
  displayName?: string
  secretRef?: LocalRef
  target?: string
  config?: Record<string, string>
}

export interface ChannelStatus {
  observedGeneration?: number
  inboundURL?: string
  agentRef?: string
  conditions?: Condition[]
}

export type Channel = KObject<ChannelSpec, ChannelStatus>

// ---- ai.railgrid.ai (read only here) ----------------------------------------

export interface ModelSpec {
  providerRef: LocalRef
  model: string
  displayName?: string
  reasoningEffort?: string
  default?: boolean
  contextWindow?: number
  maxOutputTokens?: number
}

export type Model = KObject<ModelSpec, { conditions?: Condition[] }>

export interface ModelProviderSpec {
  type: string
  authMode?: 'secret' | 'host' | string
  baseURL?: string
}

export type ModelProvider = KObject<ModelProviderSpec, { conditions?: Condition[]; models?: string[] }>

export type ToolConnection = KObject<{ type: string; displayName?: string; url?: string }, { conditions?: Condition[] }>

export type Skill = KObject<{ description?: string; document: string; resources?: { name: string; content: string }[] }, unknown>

// ---- edges.railgrid.ai (read only here) -------------------------------------

export interface HarnessStatus {
  name: string
  detected: boolean
  enabled: boolean
  ready: boolean
  hostAuth?: 'disabled' | 'login_required' | 'ready' | string
  version?: string
  reasons?: string[]
}

export type LinuxServer = KObject<
  { displayName?: string; harness?: { mode?: string; hostAuthHarnesses?: string[] } },
  { harnesses?: HarnessStatus[]; conditions?: Condition[] }
>

// EdgeServer is a machine a harness agent runs on: a LinuxServer or a
// MacOSServer, which have the same shape. kind says which (edges.ts).
export type EdgeServer = LinuxServer

// ---- the add-on's own verbs (plain JSON, the v1 shapes) ---------------------

export interface RunVerbResult {
  runId: string
  phase: string
  reused: boolean
  // run is the Run when it settled within the call's wait.
  run?: Run
}

// What a message to the agent may carry (the attachments and skill-catalog
// verbs say it); reason says why not, for a harness agent.
export interface InputCapabilities {
  attachments: boolean
  skills: boolean
  resources: boolean
  reason?: string
}

export interface AttachmentList {
  items: AgentKitAttachmentReceipt[]
  inputCapabilities?: InputCapabilities
}

export interface AgentSkillResource {
  path: string
  size: number
  digest?: string
  content?: string
}

// One Skill of the workspace as the agent's skill catalog lists it. id is
// the catalog's (its qualified name); packagePath is the Skill's name, which
// the agent's spec.skills names.
export interface AgentSkill {
  id: string
  name: string
  description: string
  scope: string
  packagePath: string
  packageName: string
  enabled: boolean
  editable: boolean
  version?: string
  digest?: string
  contentDigest?: string
  resources?: AgentSkillResource[]
}

export interface AgentSkillCatalog {
  skills: AgentSkill[]
  catalogDigest?: string
  warnings?: string[]
  inputCapabilities?: InputCapabilities
}

export interface AgentSkillDetail extends AgentSkill {
  instructions: string
}

export interface SkillResourceRange {
  path: string
  content: string
  size: number
  nextOffset?: number
  truncated: boolean
}

export interface InboxItem {
  id: string
  agentName: string
  runID?: string
  sessionID: string
  turnID: string
  kind: 'approval' | 'question' | string
  state: 'pending' | 'resolved' | 'canceled' | string
  prompt: string
  payload?: { tool?: string; callID?: string; args?: unknown; reason?: string; [k: string]: unknown }
  response?: unknown
  createdAt: string
  resolvedAt?: string
  resolvedBy?: string
}

export interface RunTrace {
  runId: string
  sessionID: string
  turnID: string
  turn?: Turn
  items: Item[]
  events: SessionEvent[]
  next?: number
}

// What one routed Trigger made of one delivery (store.WebhookRoute).
export interface WebhookDeliveryRoute {
  trigger: string
  // fired, filtered, suspended, noTask or failed.
  outcome: string
  reason?: string
  // runName is the Run a fired route created.
  runName?: string
}

// WebhookDelivery is one entry of a webhook's delivery record (the
// `deliveries` verb, store.WebhookDelivery): a listing carries the first
// bytes of the body, reading one by id returns it whole.
export interface WebhookDelivery {
  id: string
  webhookName: string
  webhookUID?: string
  deliveryID?: string
  receivedAt: string
  // The rollup over routes: fired, filtered, unrouted or failed.
  outcome: string
  reason?: string
  eventType?: string
  action?: string
  repository?: string
  contentType?: string
  headers?: Record<string, string>
  body?: string
  bodySize: number
  bodyTruncated?: boolean
  replayOf?: string
  routes: WebhookDeliveryRoute[]
}

export interface WebhookDeliveryPage {
  items: WebhookDelivery[]
  // retention is the record's cap in effect for this webhook.
  retention?: number
}

// The webhook `run` verb's answer (webhooks.Result).
export interface WebhookRunResult {
  deliveryID?: string
  status: string
  reason?: string
  routes: WebhookDeliveryRoute[]
}

// The trigger `run` verb's answer when replaying one delivery through it.
export interface TriggerReplayResult {
  deliveryID?: string
  status: string
  reason?: string
  runID?: string
}

// One filter key's verdict (triggerfilter.Key).
export interface TriggerFilterKeyVerdict {
  key: string
  want: string
  got?: string
  matched: boolean
  // known is false for a key the matcher ignores.
  known: boolean
  reason?: string
}

// The `evaluate` verb's answer: triggerfilter.Verdict, the delivery it was
// judged on and the filter used.
export interface TriggerFilterVerdict {
  matched: boolean
  reason?: string
  keys: TriggerFilterKeyVerdict[]
  extracted: { eventType?: string; action?: string; repository?: string }
  deliveryID?: string
  filter: Record<string, string>
}

// ---- assistant engine (pkg/addons/ai/assistant/types.go) ----------------------

export type TurnStatus = 'queued' | 'running' | 'waiting' | 'completed' | 'failed' | 'interrupted'
export type ItemType = 'user_message' | 'agent_message' | 'reasoning' | 'tool_call' | 'approval' | 'input' | 'compaction' | 'notice'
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
  settings?: { project?: string; reasoningEffortByModel?: Record<string, string>; [key: string]: unknown }
  archived?: boolean
  activeTurnID?: string
  activeTurnStatus?: TurnStatus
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
  | 'item.started' | 'item.delta' | 'item.completed'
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
  kind: 'approval' | 'input'
  callID?: string
  prompt?: string
  payload?: unknown
  state: 'pending' | 'resolved' | 'canceled'
  response?: { approved?: boolean; answer?: string; note?: string } | null
  resolvedBy?: string
  createdAt: string
  resolvedAt?: string
}

// ---- chat view model (what the v1 chat components render) --------------------

export interface ToolCall {
  id: string
  name: string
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

export type ChatTraceBlock =
  | { readonly id: string; readonly kind: 'commentary'; readonly content: string; readonly createdAt?: string }
  | { readonly id: string; readonly kind: 'tool'; readonly tool: ToolCall; readonly createdAt?: string }
  | { readonly id: string; readonly kind: 'permission'; readonly decision: 'approved' | 'denied'; readonly tool: string; readonly args: string }
  | { readonly id: string; readonly kind: 'delegation'; readonly delegation: DelegatedCall; readonly tool: ToolCall; readonly createdAt?: string }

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

export interface ChatProgress {
  readonly stoppedByViewer?: boolean
  readonly status: AITurnProgressStatus
  readonly startedAt?: string
  readonly durationMS?: number
  readonly trace: readonly ChatTraceBlock[]
}

export interface TurnUsage {
  inputTokens: number
  outputTokens: number
  usdMicros: number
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
  question?: string
  // A harness may ask several questions at once (its payload's questions).
  questions?: AgentQuestion[]
  resolved?: 'approve' | 'deny' | 'answer'
}

export function pendingIsQuestion(pending: PendingApproval | null | undefined): boolean {
  return pending?.kind === 'question'
}

export interface ChatMessage {
  actorID?: string
  questionPrompt?: string
  questions?: AgentQuestion[]
  id: string
  role: 'user' | 'assistant'
  content: string
  contentParts?: AgentKitComposerPart[]
  // attachments are the ids of the files a person's message carried (the
  // user message item's data.attachments).
  attachments?: string[]
  // skills are the ids/names of the skills pinned to a user turn
  // (the user message item's data.skills).
  skills?: string[]
  createdAt?: string
  error?: string
  turnID?: string
  runID?: string
  steer?: boolean
  tools: ToolCall[]
  usage?: TurnUsage
  approval?: PendingApproval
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

// ---- formatting (the v1 helpers) ---------------------------------------------

export function fmtTime(iso: string | undefined): string {
  if (!iso) return '—'
  const d = new Date(iso)
  if (isNaN(d.getTime())) return iso
  const diff = d.getTime() - Date.now()
  const abs = Math.abs(diff)
  const s = Math.round(abs / 1000)
  if (s < 60) return diff > 0 ? `in ${s}s` : `${s}s ago`
  const m = Math.round(abs / 60000)
  if (m < 60) return diff > 0 ? `in ${m}m` : `${m}m ago`
  const h = Math.round(m / 60)
  if (h < 48) return diff > 0 ? `in ${h}h` : `${h}h ago`
  return d.toLocaleDateString()
}

export function fmtDuration(ms: number | undefined): string {
  if (!ms && ms !== 0) return '—'
  if (ms < 1000) return `${ms}ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`
  const m = Math.floor(ms / 60_000)
  const s = Math.round((ms % 60_000) / 1000)
  return `${m}m ${s}s`
}

export function fmtUSD(micros: number): string {
  const usd = micros / 1e6
  if (usd === 0) return '$0'
  if (usd < 0.01) return '$' + usd.toFixed(4)
  if (usd < 100) return '$' + usd.toFixed(2)
  return '$' + Math.round(usd).toLocaleString()
}

export function fmtTokens(n: number): string {
  if (n >= 1e9) return (n / 1e9).toFixed(1) + 'B'
  if (n >= 1e6) return (n / 1e6).toFixed(1) + 'M'
  if (n >= 1e3) return (n / 1e3).toFixed(1) + 'k'
  return String(n)
}

// prettyJSON formats a tool-call args/result payload for the expandable trace
// panels, falling back to the raw string when it isn't JSON (results are often
// plain text).
export function prettyJSON(s: string | undefined): string {
  if (!s) return ''
  try {
    return JSON.stringify(JSON.parse(s), null, 2)
  } catch {
    return s
  }
}

export function condition(obj: { status?: { conditions?: Condition[] } } | null | undefined, type: string): Condition | undefined {
  return obj?.status?.conditions?.find(c => c.type === type)
}

export function isReady(obj: { status?: { conditions?: Condition[] } } | null | undefined): boolean {
  return condition(obj, 'Ready')?.status === 'True'
}

export function agentLabel(agent: Agent | null | undefined): string {
  return agent?.spec?.displayName?.trim() || agent?.metadata?.name || ''
}

export function sessionLabel(s: Pick<Session, 'title' | 'id'>): string {
  return s.title?.trim() || 'New chat'
}
