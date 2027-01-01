// The agents add-on's view of the workspace: the agents.ai.railgrid.ai kinds
// as kcp serves them, the ai.railgrid.ai and edges.railgrid.ai kinds the
// pages pick from, the shapes of the add-on's own verbs, and the assistant
// engine's sessions, items, events and requests (pkg/addons/ai/assistant).

import type { AgentKitAttachmentReceipt } from '@portal/agentkit/composer'
import type { Item, Session, SessionEvent, Turn } from '@portal/agentkit/thread/types'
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

export type WorkspacePermissions = 'None' | 'Read' | 'Write'

export interface AgentSpec {
  displayName: string
  description?: string
  systemPrompt?: string
  runtime: {
    type: RuntimeType | string
    model?: { modelRef: LocalRef; background?: LocalRef; fallbacks?: LocalRef[] }
    harness?: {
      edgeRef: { kind: string; name: string }
      harness: 'claude' | 'codex' | 'antigravity' | string
      providerRef?: LocalRef
      defaultModel?: string
      backgroundModel?: string
      workspace?: string
      githubConnectionRef?: LocalRef
    }
  }
  skills?: LocalRef[]
  tools?: { interactive?: ToolGrant; background?: ToolGrant }
  // Which hub-kept workspace role the add-on binds the agent to: Write
  // (railgrid:workspace-tools, the default), Read (railgrid:workspace-access)
  // or None.
  workspacePermissions?: WorkspacePermissions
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

export interface RunSessionSettings {
  title?: string
  folder?: string
  project?: string
  hidden?: boolean
  kind?: 'subagent' | string
  parentSessionId?: string
  parentAgentRef?: string
  parentItemSeq?: number
  visibility?: 'private' | 'shared'
  owner?: string
  subagent?: RunSubagentSettings
}

export interface RunResourceRef {
  group: string
  resource: string
  name: string
  label?: string
}

export interface RunVerbTarget {
  group: string
  version: string
  resource: string
  name: string
  verb: string
}

export interface RunSubagentBadge {
  label: string
  tone?: 'neutral' | 'info' | 'success' | 'warning' | 'danger'
  href?: string
  resourceRef?: RunResourceRef
}

export interface RunSubagentMetaItem {
  label: string
  value: string
  mono?: boolean
}

export interface RunSubagentGroupStatus {
  label: string
  tone?: 'neutral' | 'info' | 'success' | 'warning' | 'danger'
  actionable?: boolean
  badges?: RunSubagentBadge[]
  updatedAt?: string
}

export interface RunSubagentGroupActions {
  detach?: RunVerbTarget
  cancel?: RunVerbTarget
}

export interface RunSubagentSettings {
  groupId: string
  groupTitle?: string
  kindLabel: string
  addon: string
  role: string
  roleKind: 'worker' | 'reviewer' | 'planner' | 'custom' | string
  contextMode: 'parent-snapshot' | 'artifacts-only' | 'none' | string
  workerState?: 'working' | 'waiting' | 'blocked' | 'done' | 'failed' | string
  summary?: string
  model?: string
  groupStatus?: RunSubagentGroupStatus
  groupActions?: RunSubagentGroupActions
  metadata?: RunSubagentMetaItem[]
}

export interface SubagentPendingRequest {
  id: string
  turnId: string
  kind: 'approval' | 'input' | string
  prompt: string
  payload?: Record<string, unknown>
  createdAt: string
}

export interface SubagentChildEntry {
  agentRef: string
  sessionId: string
  title: string
  visibility: 'private' | 'shared'
  createdBy?: string
  parentSessionId: string
  parentAgentRef?: string
  parentItemSeq: number
  subagent: RunSubagentSettings
  activeTurnId?: string
  activeTurnState?: string
  workspaceKey?: string
  branch?: string
  pendingRequests?: SubagentPendingRequest[]
  createdAt: string
  updatedAt: string
}

export interface RunSpec {
  agentRef: string
  trigger: string
  sessionID?: string
  session?: RunSessionSettings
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
// what runs/{name}/artifact-list lists.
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
  session?: RunSessionSettings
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
  session?: RunSessionSettings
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

// What the AI add-on's usage verb answers for a ModelProvider: one window per
// limit the provider keeps on the credential.
export type {
  AIProviderUsage as ProviderUsage,
  AIProviderUsageWindow as ProviderUsageWindow,
} from '@portal/agentkit/providerUsage'

export type ToolConnection = KObject<
  {
    type: string
    displayName?: string
    url?: string
    auth?: { mode?: 'none' | 'bearer' | 'oauth'; oauth?: { scope?: 'workspace' | 'user' } }
  },
  { conditions?: Condition[]; oauthAuthorized?: boolean; authorizedUsers?: number }
>

export type Skill = KObject<{ description?: string; document: string; resources?: { name: string; content: string }[] }, unknown>

// ---- edges.railgrid.ai (read only here) -------------------------------------

export interface HarnessModel {
  id: string
  displayName?: string
  reasoningEfforts?: string[]
  defaultReasoningEffort?: string
}

export interface HarnessStatus {
  name: string
  detected: boolean
  enabled: boolean
  ready: boolean
  hostAuth?: 'disabled' | 'login_required' | 'ready' | string
  version?: string
  reasons?: string[]
  models?: HarnessModel[]
}

export type HarnessPermissionMode = 'acceptEdits' | 'bypassPermissions'

export type EdgeFolderMode = 'worktree' | 'direct'

export interface EdgeFolderSpec {
  id: string
  displayName?: string
  path: string
  defaultMode?: EdgeFolderMode
  allowDirect?: boolean
  description?: string
}

export interface EdgeFolderSetSpec {
  id: string
  displayName?: string
  primaryFolderId: string
  additionalFolderIds?: string[]
}

export interface EdgeFolderStatus {
  id: string
  path?: string
  ready: boolean
  isGitRepo?: boolean
  defaultBranch?: string
  currentBranch?: string
  allowDirect?: boolean
  defaultMode?: EdgeFolderMode | ''
  reason?: string
}

export interface EdgeWorkspaceSetting {
  primaryFolderId: string
  additionalFolderIds?: string[]
  folderSetId?: string
  mode?: EdgeFolderMode
  baseRef?: string
  baseRefs?: Record<string, string>
  reuseWorkspaceKey?: string
  externalWorktreePaths?: Record<string, string>
  worktreeLabel?: string
}

export interface BrowseEntry {
  name: string
  path: string
  isGitRepo?: boolean
}

export interface FolderBrowseResponse {
  roots: string[]
  path: string
  parent?: string
  entries: BrowseEntry[]
}

export interface FolderBranch {
  name: string
  current?: boolean
  remote?: boolean
}

export interface FolderBranchesResponse {
  folderId: string
  currentBranch?: string
  defaultBranch?: string
  defaultBaseRef?: string
  branches: FolderBranch[]
}

export interface WorktreeSummary {
  name: string
  branch?: string
  path: string
  managed: boolean
  external: boolean
  busy?: boolean
  workspaceKey?: string
  externalPaths?: Record<string, string>
  updatedAt?: string
}

export interface FolderWorktreesResponse {
  worktrees: WorktreeSummary[]
}

export interface WorkspaceGitFile {
  path: string
  status: string
  staged?: boolean
  additions?: number
  deletions?: number
  binary?: boolean
}

export interface WorkspaceGitStatus {
  folderId: string
  path: string
  mode: string
  external?: boolean
  branch?: string
  baseCommit?: string
  headCommit?: string
  ahead?: number
  behind?: number
  clean: boolean
  files?: WorkspaceGitFile[]
  truncated?: boolean
}

export interface SessionWorkspaceGitStatus {
  workspaceKey: string
  mode: string
  external?: boolean
  primaryFolderId: string
  folders: WorkspaceGitStatus[]
}

export interface WorkspaceGitDiff {
  folderId: string
  path?: string
  scope: string
  unifiedDiff: string
  binary?: boolean
  truncated?: boolean
}

export interface WorkspaceFileEntry {
  name: string
  path: string
  dir?: boolean
  size?: number
}

export interface WorkspaceFileList {
  folderId: string
  path: string
  entries: WorkspaceFileEntry[]
  truncated?: boolean
}

export interface WorkspaceFileContent {
  folderId: string
  path: string
  content?: string
  size: number
  binary?: boolean
  truncated?: boolean
}

export interface WorkspaceFileResolveMatch {
  input: string
  folderId: string
  path: string
  hostPath?: string
}

export interface WorkspaceFileResolveResponse {
  matches: WorkspaceFileResolveMatch[]
}

export interface CodeFileOpenRequest {
  nonce: number
  path: string
  folderId?: string
  startLine?: number
  endLine?: number
}

export type LinuxServer = KObject<
  {
    displayName?: string
    harness?: { mode?: string; permissionMode?: HarnessPermissionMode | string; disabledHostAuthHarnesses?: string[] }
    folders?: EdgeFolderSpec[]
    folderSets?: EdgeFolderSetSpec[]
  },
  {
    harnesses?: HarnessStatus[]
    folders?: EdgeFolderStatus[]
    conditions?: Condition[]
  }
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
  steer?: boolean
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
  tags?: string[]
  pinned?: boolean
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
  visibility?: 'private' | 'shared'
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

// ---- assistant engine & chat view model (promoted to @portal/agentkit) ----

export { activeRequestKindForTurn, isWaitingOnQuestion, pendingIsQuestion } from '@portal/agentkit/thread/types'
export type {
  AddonEventMeta, AgentQuestion, AvailableCommand, ChatMessage, ChatProgress, ChatTraceBlock, ConfigOption, ConfigOptionValue, ContextUsage, DelegatedCall,
  EventType, Item, ItemStatus, ItemType, PendingApproval, PullRequestProvider, PullRequestState,
  QuestionAnswers, QuestionReply, Request, RequestKind, Session, SessionEvent, SessionSnapshot, SubagentCall,
  SubagentStatus, SubagentStep, SubagentTurn, ToolApp, ToolCall, ToolUI, ToolUIPlacement,
  TrackedPullRequest, Turn, TurnStatus, TurnUsage, Usage,
} from '@portal/agentkit/thread/types'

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
