// The assistant workbench's types: the shared engine's wire objects
// (pkg/addons/ai/assistant/types.go), the action-feed payloads the apps
// add-on adds to tool items (pkg/addons/apps/assistant/actionfeed), and the
// view model the ported App Studio renderers draw.

import type { PreviewAnnotation } from '../annotations'
import type { AITurnProgressStatus } from '@portal/agentkit/conversation'
import type { AddonContext } from '@portal/addons/addonContext'

export type AssistantContext = AddonContext

// ---- the engine's objects -------------------------------------------------

export type TurnStatus = 'queued' | 'running' | 'waiting' | 'completed' | 'failed' | 'interrupted'
export type ApprovalMode = 'on_request' | 'always_ask' | 'never'
export type ResponseMode = 'default' | 'plan' | 'review'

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
  settings?: { approvalMode?: ApprovalMode } & Record<string, unknown>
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

export type ItemType = 'user_message' | 'agent_message' | 'reasoning' | 'tool_call' | 'approval' | 'input' | 'compaction' | 'notice'

export interface Item {
  sessionID: string
  seq: number
  id: string
  turnID?: string
  type: ItemType | string
  role?: string
  status: 'in_progress' | 'completed' | 'failed' | string
  phase?: 'commentary' | 'final' | string
  content?: string
  data?: unknown
  through?: number
  createdAt: string
  updatedAt: string
}

export interface SessionEvent {
  sessionID: string
  seq: number
  turnID?: string
  itemID?: string
  type: string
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

// An ai.railgrid.ai Model, as the picker reads it.
export interface ModelObject {
  metadata: { name: string; uid?: string }
  spec?: { model?: string; displayName?: string; providerRef?: { name?: string } }
}

// One entry of the project's skill catalog (projects/{name}/skills).
// CatalogSkill is a skill of the project's catalog a message can pick: its
// id is qualified (system:project-summary, workspace:deploy).
export interface CatalogSkill {
  id: string
  name: string
  description: string
  scope: string
  enabled: boolean
  editable?: boolean
  packagePath?: string
  digest?: string
}

// ---- the action feed's payloads (actionfeed package doc) ------------------

export type ActionKind = 'inspect' | 'clarify' | 'edit' | 'run' | 'commit' | 'plan' | 'other'
export type ActionStatus = 'running' | 'waiting' | 'succeeded' | 'skipped' | 'failed' | 'rejected' | 'canceled' | 'retrying' | 'recovered'
export type ActionSeverity = 'normal' | 'attention' | 'error'
export type DiagnosticCategory = 'configuration' | 'permission' | 'timeout' | 'validation' | 'runtime' | 'provider' | 'unknown'

export interface ActionDiagnostic {
  category: DiagnosticCategory
  message: string
  referenceID: string
  code?: string
  operation?: string
  path?: string
  guidance?: string
}

export interface ExecDisclosure {
  component?: string
  argv?: string[]
  workdir?: string
  timeoutSeconds?: number
  authorityProfile?: string
  networkProfile?: string
  writebackPolicy?: string
  sourceRevision?: number
  sourceDigest?: string
  syncStatus?: string
  status?: string
  summary?: string
  sourceStale?: boolean
  exitCode?: number | null
  durationMs?: number
  stdout?: string[]
  stderr?: string[]
  outputTruncated?: boolean
  detail?: string
  detailURL?: string
}

export interface ActionFeedItem {
  id: string
  kind: ActionKind
  mediaKind?: 'image'
  status: ActionStatus
  title: string
  target?: string
  outcome?: string
  count?: number
  severity: ActionSeverity
  groupKey?: string
  groupTitle?: string
  sequence: number
  recoveryOf?: string
  diagnostic?: ActionDiagnostic
  exec?: ExecDisclosure
}

export interface Mutation {
  operation?: string
  changed: boolean
  path?: string
  previousPath?: string
  paths?: string[]
  additions?: number
  deletions?: number
  replacements?: number
  diff?: string
  diffTruncated?: boolean
  recoveryOf?: string
}

export interface PreviewInspection {
  failureKind?: string
  assertionCount?: number
  failedAssertionCount?: number
  interaction?: boolean
  interactionStepCount?: number
  appliedInteractionStepCount?: number
}

export interface ToolCallPayload {
  id?: string
  name: string
  status?: string
  arguments?: string
  summary?: string
  error?: string
  mutation?: Mutation
  previewInspection?: PreviewInspection
  failureDiagnostic?: ActionDiagnostic
  sequence?: number
}

// AttachmentReceipt is an upload as the attachments verb answers it: the
// shared receipt, with the kind a model sees it as and whether a message has
// taken it yet (App Studio's receipt).
export interface AttachmentReceipt {
  id: string
  filename: string
  contentType: string
  kind?: 'image' | 'text' | 'file'
  sizeBytes: number
  sha256: string
  createdAt: string
  draft?: boolean
  expiresAt?: string
}

export interface Capture {
  attachmentID?: string
  mimeType?: string
  sha256?: string
  bytes?: number
  error?: string
}

// ---- the view model -------------------------------------------------------

// ActionRow is one action of a turn: the action row the server presented,
// with the typed details its renderers draw.
export interface ActionRow extends ActionFeedItem {
  itemID: string
  tool: string
  mutation?: Mutation
  previewInspection?: PreviewInspection
  capture?: Capture
}

export type TraceBlock =
  | { kind: 'progress'; key: string; message: string }
  | { kind: 'reasoning'; key: string; message: string }
  | { kind: 'actions'; key: string; items: ActionRow[] }

export interface PlanStep {
  content: string
  activeForm?: string
  status: 'pending' | 'in_progress' | 'completed'
}

export interface Plan {
  steps: PlanStep[]
}

export interface FollowUpQuestion {
  id: string
  header?: string
  question: string
  options?: { label: string; description?: string }[]
  isOther?: boolean
}

// PendingRequest is an approval or a question the turn waits on, as the
// docked request card shows it.
export interface PendingRequest {
  requestID: string
  turnID: string
  kind: 'permission' | 'follow_up'
  title: string
  description: string
  tool?: string
  target?: string
  exec?: ExecDisclosure
  execDisclosureInvalid?: boolean
  questions?: FollowUpQuestion[]
}

export interface ViewMessage {
  id: string
  role: 'user' | 'assistant'
  turnID?: string
  content: string
  createdAt?: string
  actorID?: string
  // user: a message sent into a running turn.
  steer?: boolean
  // user: the answer to the question the turn asked.
  questionPrompt?: string
  // user: sent and not yet in the journal.
  optimistic?: boolean
  // user: the uploads the message carried, by id.
  attachments?: string[]
  // user: the preview annotations the message carried (../annotations.ts).
  annotations?: PreviewAnnotation[]
  // assistant
  status?: AITurnProgressStatus
  streaming?: boolean
  final?: boolean
  trace?: TraceBlock[]
  error?: string
  usage?: Usage
  workedMS?: number
  startedAt?: string
  mode?: string
}
