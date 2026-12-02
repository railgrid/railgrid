import type { ProviderFetch } from './portalkit/tenant'
import type { AITurnProgressStatus } from './agentkit/conversation'
import type { AgentKitComposerPart, AgentKitContextResource, AgentKitSkill } from './agentkit/composer'

// Shared types for the agents micro-frontend.
//
// Read models (Agent, Connection, …) mirror the backend's K8s-shaped CR
// projections; only the fields the UI reads are declared. Write models are the
// pointer-patch DTOs the REST handlers decode — they are declared explicitly
// (rather than Record<string, unknown>) so a typo in a patch key is a compile
// error instead of a silently-ignored field.
//
// RailgridContext is the host↔element contract: the portal's ProviderFrame sets it
// as a JS property on <railgrid-provider-agents>.

// ---- host contract ---------------------------------------------------------

export interface HostCommandSummary {
  id: string
  title: string
  description?: string
  source: string
  keywords?: string[]
}

export interface AgentOverlayState {
  agent: string
  sessionID?: string
  composerOnly?: boolean
  hidden?: boolean
  // A host-curated navigation snapshot, attached only at send time.
  pageContext?: string
  commands?: HostCommandSummary[]
}

export interface RailgridContext {
  commands?: HostCommandSummary[]
  agentOverlay?: {
    selectedAgent: string | null
    settingsOpen: boolean
    followContext: boolean
    preferencesLoading?: boolean
    preferencesSaving?: boolean
    setSettingsOpen: (open: boolean) => void
    configure: (name: string | null, followContext: boolean) => void
    select: (name: string | null) => void
  }
  // fetch is the host-owned transport: it injects Authorization and the
  // tenant headers and refuses paths outside this provider's allow list.
  // Send every hub request through portalkit providerFetch(ctx).
  fetch?: ProviderFetch | null
  /** @deprecated Read-only fallback for older hosts; use fetch. */
  token?: string | null
  // track records a product-telemetry outcome (src/telemetry.ts). Absent on
  // an older host and when telemetry is off.
  track?: ((name: string, props?: Record<string, string>) => void) | null
  user?: { email?: string; sub?: string; userId?: string } | null
  // tenant is the kcp cluster name of the active workspace (host-side id).
  tenant?: string | null
  theme?: 'light' | 'dark' | 'system'
  navigationBasePath?: string
  basePath?: string
  // subPath is what the host router parsed after /providers/agents/. This
  // element routes on its own hash, so it is informational only today.
  subPath?: string
  // Sidebar-selected org/workspace. Authoritative over the localStorage copy
  // portalkit/tenant.ts reads — the host pushes these on every change.
  orgUUID?: string | null
  workspaceUUID?: string | null
}

// ---- entities --------------------------------------------------------------

// AgentChannel binds a logical channel role (primary/incidents/news) to a
// messaging Connection. Mirrors the backend spec.channels[] entries.
export interface AgentChannel {
  name: string
  connectionRef: string
  primary?: boolean
}

export interface ToolGrant {
  families?: string[]
  toolsets?: string[]
  connections?: string[]
  requireApproval?: string[]
}

export type Autonomy = 'suggest' | 'ask' | 'auto'

// ---- backend ---------------------------------------------------------------
//
// spec.backend says WHERE an agent's turns execute, and it replaced the former
// spec.models / spec.modelFallbacks, which could only describe the first of the
// two possibilities. Mirrors apis/v1alpha1/types_agent.go; the two blocks are
// mutually exclusive by CEL, so a writer that names one must clear the other.

export type AgentBackendType = 'model' | 'harness'

/** AGENT_BACKEND_MODEL is also the default: no spec.backend means model. */
export const AGENT_BACKEND_MODEL = 'model'
export const AGENT_BACKEND_HARNESS = 'harness'

/** PURPOSE_CHAT is the run purpose every other purpose falls back to. */
export const PURPOSE_CHAT = 'chat'

/**
 * HarnessEdgeKind is the edge kinds a harness can run on. A runner is a process
 * on a machine, so a KubernetesCluster edge can never host one — the CRD enum
 * says so and this type is the portal's half of that.
 */
export type HarnessEdgeKind = 'LinuxServer' | 'MacOSServer'
export const HARNESS_EDGE_KINDS: readonly HarnessEdgeKind[] = ['LinuxServer', 'MacOSServer']

export type HarnessWorkspace = 'persistent' | 'ephemeral'

/**
 * WORKSPACE_MODES is the working-directory choice, with the wording both the
 * create wizard and the config editor show. One list because it is one decision:
 * two views describing the same field differently is how a person ends up
 * thinking they are two fields.
 */
export const WORKSPACE_MODES: { id: HarnessWorkspace; label: string }[] = [
  { id: 'persistent', label: 'Persistent — one working directory across turns' },
  { id: 'ephemeral', label: 'Ephemeral — a fresh working directory per turn' },
]

/**
 * edgeKey is the one value a machine picker carries: "Kind/name".
 *
 * The kind travels WITH the name so the two cannot disagree — a separate kind
 * control could be left pointing at a LinuxServer while the name names a Mac,
 * and the API would refuse a pairing the person never intended to make.
 */
export function edgeKey(kind: string, name: string): string {
  return kind && name ? `${kind}/${name}` : ''
}

/** splitEdgeKey is edgeKey's inverse. An unparseable value yields empties. */
export function splitEdgeKey(value: string): { kind: HarnessEdgeKind | ''; name: string } {
  const slash = value.indexOf('/')
  if (slash < 0) return { kind: '', name: '' }
  return { kind: value.slice(0, slash) as HarnessEdgeKind, name: value.slice(slash + 1) }
}

export interface AgentModelBackend {
  /** purpose → ModelCredential name; "chat" is what every purpose falls back to. */
  credentials?: Record<string, string>
  fallbacks?: string[]
}

export interface AgentHarnessEdgeRef {
  kind: HarnessEdgeKind
  name: string
}

/**
 * AgentHarnessBackend points an agent at a coding harness on an edge. There is
 * deliberately no harness field: which harness answers is DERIVED from
 * credentialRef's provider (claude-code → Claude Code, codex → Codex).
 */
export interface AgentHarnessBackend {
  reasoningEffort?: string
  edgeRef: AgentHarnessEdgeRef
  credentialRef: string
  model?: string
  workspace?: HarnessWorkspace
  /**
   * A github Connection whose token the harness runs with (GH_TOKEN for one
   * turn, never on the machine). What lets a reviewer post to a pull request.
   */
  githubConnectionRef?: string
}

export interface AgentBackend {
  type?: AgentBackendType
  model?: AgentModelBackend
  harness?: AgentHarnessBackend
}

/** KubeCondition is one metav1.Condition as kcp serves it. */
export interface KubeCondition {
  observedGeneration?: number
  type: string
  status: string
  reason?: string
  message?: string
  lastTransitionTime?: string
}

/** Condition types on an Agent. Mirrors apis/v1alpha1/conditions.go. */
export const CONDITION_BACKEND_READY = 'BackendReady'
export const CONDITION_VALIDATED = 'Validated'

/**
 * AgentBackendStatus is the resolved backend — what a run will execute on, as
 * the reconciler resolved it, so a reader need not resolve the chain itself.
 */
export interface AgentBackendStatus {
  type?: string
  /** The edges Service the harness is published as (<edge>-<harness>). */
  service?: string
  harness?: { name?: string; version?: string }
}

export interface Agent {
  metadata: { name: string; uid?: string; generation?: number; deletionTimestamp?: string }
  spec: {
    displayName?: string
    description?: string
    systemPrompt?: string
    autonomy?: string
    backend?: AgentBackend
    channels?: AgentChannel[]
    notifications?: AgentNotifications
    selfConfiguration?: AgentSelfConfiguration
    delegates?: string[]
    /** Explicit skills enabled for this agent; absent and empty both mean none. */
    skills?: Array<{ name: string }>
    budget?: { window?: string; usdLimit?: string; tokenLimit?: number }
    // 0 on any limit means "use the provider default".
    limits?: { maxToolTurns?: number; timeoutSeconds?: number; maxSpawnsPerRun?: number; maxConcurrentSpawns?: number }
    memory?: { enabled?: boolean; maxNotes?: number }
    tools?: { interactive?: ToolGrant; background?: ToolGrant }
  }
  status?: {
    phase?: string
    suspendedReason?: string
    backend?: AgentBackendStatus
    conditions?: KubeCondition[]
  }
}

// Backend accessors, mirroring the Go helpers on AgentSpec. They are functions
// rather than field reads for one reason: an object written before spec.backend
// existed has no type and IS a model-backed agent, so "absent means model" has
// to live in one place instead of at every call site.

/** agentBackendType defaults an absent spec.backend to the model backend. */
export function agentBackendType(agent: Agent | null | undefined): AgentBackendType {
  const type = (agent?.spec?.backend?.type || '').trim()
  return type === AGENT_BACKEND_HARNESS ? AGENT_BACKEND_HARNESS : AGENT_BACKEND_MODEL
}

/** agentHarnessBacked reports whether this agent's turns run on an edge harness. */
export function agentHarnessBacked(agent: Agent | null | undefined): boolean {
  return agentBackendType(agent) === AGENT_BACKEND_HARNESS
}

/**
 * agentHarness is the harness configuration, or undefined when the agent is not
 * harness-backed — including the shape where the type says harness and the
 * block is missing, which the CEL rule refuses on write.
 */
export function agentHarness(agent: Agent | null | undefined): AgentHarnessBackend | undefined {
  return agentHarnessBacked(agent) ? agent?.spec?.backend?.harness : undefined
}

/** agentModelCredentials is the purpose→ModelCredential map, or an empty one. */
export function agentModelCredentials(agent: Agent | null | undefined): Record<string, string> {
  return agent?.spec?.backend?.model?.credentials || {}
}

/**
 * agentModelCredential resolves one run purpose to a ModelCredential name,
 * falling back to the chat entry the way every reader of the old spec.models
 * did.
 */
export function agentModelCredential(agent: Agent | null | undefined, purpose: string = PURPOSE_CHAT): string {
  const credentials = agentModelCredentials(agent)
  return (credentials[purpose] || '').trim() || (credentials[PURPOSE_CHAT] || '').trim()
}

/** agentModelFallbacks is the ordered fallback credential list. */
export function agentModelFallbacks(agent: Agent | null | undefined): string[] {
  return agent?.spec?.backend?.model?.fallbacks || []
}

/** agentCondition finds one status condition by type. */
export function agentCondition(agent: Agent | null | undefined, type: string): KubeCondition | undefined {
  return (agent?.status?.conditions || []).find(condition => condition.type === type)
}

// ---- model credential providers --------------------------------------------
//
// Two families, and they are not variants of each other (see
// apis/v1alpha1/types_modelcredential.go): CHAT ENDPOINTS, which llm.BuildModel
// turns into a chat model, and HARNESS IDENTITIES, which are the login a coding
// harness on an edge runs as. A model-backed agent can only use the first; a
// harness-backed one can only use the second, and the credential's provider is
// what picks WHICH harness.

export const MODEL_PROVIDER_OPENAI = 'openai'
export const MODEL_PROVIDER_OPENAI_COMPATIBLE = 'openai-compatible'
export const MODEL_PROVIDER_CLAUDE_CODE = 'claude-code'
export const MODEL_PROVIDER_CODEX = 'codex'

/** isHarnessProvider mirrors v1alpha1.IsHarnessProvider. */
export function isHarnessProvider(provider: string | undefined): boolean {
  return provider === MODEL_PROVIDER_CLAUDE_CODE || provider === MODEL_PROVIDER_CODEX
}

/**
 * isChatProvider is the complement. An absent provider counts as a chat
 * endpoint because the CRD defaults it to openai-compatible, so a credential
 * saved before the field existed is one.
 */
export function isChatProvider(provider: string | undefined): boolean {
  return !isHarnessProvider(provider)
}

/** harnessLabel names the harness a credential's provider selects. */
export function harnessLabel(provider: string | undefined): string {
  if (provider === MODEL_PROVIDER_CLAUDE_CODE) return 'Claude Code'
  if (provider === MODEL_PROVIDER_CODEX) return 'Codex'
  return ''
}

// ---- harness identity secret keys -------------------------------------------
//
// Mirrors v1alpha1's HarnessSecretKey* constants. For a harness identity the
// Secret KEY IS THE KIND DECLARATION, not spec.secretKey: an oauthToken and an
// apiKey are injected into Claude Code differently (CLAUDE_CODE_OAUTH_TOKEN vs
// ANTHROPIC_API_KEY), so the provider branches on which key is present — and
// refuses a Secret carrying both rather than picking one, because the two are
// different identities with different billing.

/** A `claude setup-token` value. */
export const HARNESS_SECRET_KEY_OAUTH_TOKEN = 'oauthToken'
/** An Anthropic API key. Same key name a chat credential uses, different meaning. */
export const HARNESS_SECRET_KEY_API_KEY = 'apiKey'
/** A Codex login session file, verbatim. */
export const HARNESS_SECRET_KEY_CODEX_AUTH = 'auth.json'

export type HarnessSecretKey =
  | typeof HARNESS_SECRET_KEY_OAUTH_TOKEN
  | typeof HARNESS_SECRET_KEY_API_KEY
  | typeof HARNESS_SECRET_KEY_CODEX_AUTH

/**
 * harnessSecretKeys are the Secret keys a harness provider accepts, in the
 * order a form should offer them. claude-code takes exactly ONE of two; codex
 * takes the one it takes, which is why it is a list either way rather than a
 * flag.
 */
export function harnessSecretKeys(provider: string | undefined): HarnessSecretKey[] {
  if (provider === MODEL_PROVIDER_CLAUDE_CODE) return [HARNESS_SECRET_KEY_OAUTH_TOKEN, HARNESS_SECRET_KEY_API_KEY]
  if (provider === MODEL_PROVIDER_CODEX) return [HARNESS_SECRET_KEY_CODEX_AUTH]
  return []
}

/**
 * isJSONObject reports whether text parses as a JSON OBJECT — the check
 * llm.ReadHarnessSecret makes on auth.json, tightened by one notch. The
 * provider accepts any valid JSON; a bare string or an array is still a
 * half-pasted login file, and catching it here is several minutes and one
 * machine closer to whoever pasted it.
 */
export function isJSONObject(text: string): boolean {
  try {
    const parsed: unknown = JSON.parse(text)
    return typeof parsed === 'object' && parsed !== null && !Array.isArray(parsed)
  } catch {
    return false
  }
}

/**
 * Credential is the portal's view of a ModelCredential object.
 *
 * The API key is not on it and never was: the object points at a Secret
 * (secretRef) and the key lives there. What IS new is the verdict — the
 * provider's reconciler resolves the Secret and calls the endpoint, so
 * `ready` is an observed fact rather than "somebody typed a key once", and
 * `discovered` is what that endpoint actually served.
 */
export interface Credential {
  uid?: string
  deleting?: boolean
  generation?: number
  connectionRef?: string
  connectionName?: string
  displayName?: string
  isConnection?: boolean
  /** Sent only to api.anthropic.com. */
  anthropicWorkspaceID?: string
  name: string
  provider?: string
  baseURL?: string
  model?: string
  /** The Secret holding the API key, in namespace default. */
  secretRef?: string
  /** The key inside that Secret. */
  secretKey?: string
  /** Ready condition: the Secret resolved AND the endpoint answered. */
  /** spec.default: the workspace's default chat model. */
  default?: boolean
  ready?: boolean
  /** SecretResolved condition on its own, so the UI can say which half failed. */
  secretResolved?: boolean
  /** Referenced provider connection is missing, invalid, or deleting. */
  connectionUnavailable?: boolean
  /** The first unmet condition's message — what to fix. */
  statusMessage?: string
  /** status.models: the ids the endpoint served on the last successful probe. */
  discovered?: string[]
}

/** Discovery failure alone does not prove a model cannot answer inference. */
export function credentialUnavailable(credential: Credential | undefined): boolean {
  return !credential || credential.secretResolved === false || credential.connectionUnavailable === true
}

export interface Schedule {
  metadata: { name: string; uid?: string; deletionTimestamp?: string }
  spec: {
    agentRef: string
    type: string
    schedule?: string
    runAt?: string
    timeZone?: string
    task?: string
    checklist?: string
    suspend?: boolean
    channelRef?: string
  }
  status?: { nextRun?: string; lastRun?: string; lastRunID?: string; disabledReason?: string }
}

export interface Trigger {
  metadata: { name: string; uid?: string; deletionTimestamp?: string }
  spec: {
    agentRef: string
    // webhookRef names the workspace Webhook this trigger routes from. One
    // Webhook (one inbound URL) feeds many triggers, each with its own filter.
    webhookRef: string
    filter?: Record<string, string>
    task?: string
    suspend?: boolean
    channelRef?: string
  }
  // lastReceived/lastDelivery summarise the newest delivery the trigger's
  // webhook routed to it, fired or not, so a trigger whose filter drops
  // everything can be told from one nobody calls without opening the log.
  status?: {
    lastFired?: string
    lastRunID?: string
    disabledReason?: string
    lastReceived?: string
    lastDelivery?: TriggerDeliverySummary
    conditions?: KubeCondition[]
  }
}

/** What became of one delivery for one routed trigger. */
export type TriggerRouteOutcome = 'fired' | 'filtered' | 'suspended' | 'disabled' | 'noTask' | 'failed'

export interface TriggerDeliverySummary {
  time: string
  outcome: TriggerRouteOutcome | string
  reason?: string
  deliveryID?: string
}

export type WebhookSource = 'webhook' | 'github'

/**
 * Webhook is a workspace-level inbound endpoint: one URL and one delivery
 * sink. Triggers route from it by spec.webhookRef, so the URL is configured on
 * the sender once however many agents react to what it sends.
 */
export interface Webhook {
  metadata: { name: string; uid?: string; deletionTimestamp?: string }
  spec: {
    // source says who sends: `github` makes the trigger form offer GitHub's
    // event catalog, `webhook` is any sender that POSTs JSON.
    source: WebhookSource | string
    displayName?: string
    // deliveryRetention is how many recent deliveries the sink keeps; unset
    // means the provider default, 0 keeps none.
    deliveryRetention?: number
    // recordBodies says whether the sink keeps each delivery's payload; unset
    // means true. false keeps headers and every route's verdict but no body,
    // for a sender whose payloads must not sit in the sink.
    recordBodies?: boolean
  }
  // webhookPath embeds the webhook's secret token; the portal shows it so the
  // operator can paste the full URL into GitHub (or any webhook sender).
  status?: {
    webhookPath?: string
    lastReceived?: string
    lastDelivery?: WebhookDeliverySummary
    routes?: { name: string }[]
    conditions?: KubeCondition[]
  }
}

export interface WebhookDeliverySummary {
  time: string
  outcome: WebhookDeliveryOutcome | string
  reason?: string
  deliveryID?: string
  routed: number
  fired: number
}

/**
 * The rollup over a delivery's routes: fired if any route fired, failed if any
 * failed, unrouted when no trigger routes from the webhook, else filtered.
 */
export type WebhookDeliveryOutcome = 'fired' | 'filtered' | 'unrouted' | 'failed'

export interface WebhookDeliveryRoute {
  trigger: string
  outcome: TriggerRouteOutcome | string
  reason?: string
  runID?: string
}

/**
 * WebhookDelivery is one entry of a webhook's delivery sink (the `deliveries`
 * verb): an authenticated POST to its URL and what each routed trigger made
 * of it. A list entry carries the first bytes of the body as `body` with
 * `bodySize` saying how long the stored body is; reading one by id returns it
 * whole.
 */
export interface WebhookDelivery {
  id: string
  webhookName: string
  deliveryID?: string
  receivedAt: string
  outcome: WebhookDeliveryOutcome | string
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
  // retention is the sink cap in effect for this webhook.
  retention: number
}

export interface WebhookDeliveryQuery {
  limit?: number
  outcome?: string
  trigger?: string
}

/**
 * The webhook `run` verb: replay a recorded delivery to every routed trigger,
 * or inject a spelled-out sample as if the sender had POSTed it.
 */
export type WebhookRunBody =
  | { deliveryID: string }
  | { headers?: Record<string, string>; body?: string }

export interface WebhookRunResult {
  deliveryID: string
  status: WebhookDeliveryOutcome | string
  reason?: string
  routes: WebhookDeliveryRoute[]
}

/** One filter key's verdict from the `evaluate` verb. */
export interface TriggerFilterKeyVerdict {
  key: string
  want: string
  got?: string
  matched: boolean
  // known is false for a key the matcher ignores (a typo, or a future source).
  known: boolean
  reason?: string
}

export interface TriggerFilterVerdict {
  matched: boolean
  reason?: string
  keys: TriggerFilterKeyVerdict[]
  extracted: { eventType?: string; action?: string; repository?: string }
  deliveryID?: string
  filter: Record<string, string>
}

export interface TriggerFilterEvaluateBody {
  filter?: Record<string, string>
  // deliveryID names a row of the trigger's webhook sink.
  deliveryID?: string
  request?: { headers?: Record<string, string>; body?: string }
}

/** The trigger `run` verb's answer when replaying one webhook delivery through it. */
export interface TriggerReplayResult {
  deliveryID?: string
  status: TriggerRouteOutcome | string
  reason?: string
  runID?: string
}

export interface Connection {
  metadata: { name: string; uid?: string; deletionTimestamp?: string }
  // config carries the type-specific non-secret settings the backend stores on
  // spec.config — for websearch it is {provider: "searxng"|"brave"}, which is
  // what tells the UI a connection is the self-hosted flavour.
  spec: {
    type: string
    displayName?: string
    baseURL?: string
    channel?: string
    auth?: string
    config?: Record<string, string>
  }
  status?: { phase?: string; webhookPath?: string; oauthConnected?: boolean }
}

// Capabilities is GET /api/capabilities: which providers the tenant's hub
// aggregate MCP endpoint federates into every interactive run's tool surface.
// `unavailable` means we could not probe the endpoint at all — distinct from
// "probed, and the provider is not enabled", so optional UI can hide itself
// quietly instead of claiming a capability is missing.
export interface Capabilities {
  providers: string[]
  unavailable?: boolean
  message?: string
}

/**
 * Edge is one host edge a harness-backed agent can run on, projected from the
 * edges provider's LinuxServer / MacOSServer objects. Those are a FOREIGN group
 * (edges.railgrid.ai) this provider claims read access to; the portal reads them
 * with the same kube client it reads its own CRs with — see resources.listEdges.
 *
 * KubernetesCluster is deliberately absent: a runner is a process on a machine,
 * so a cluster edge can never host one and must never be offerable.
 */
export interface Edge {
  kind: HarnessEdgeKind
  name: string
  /** status.connected — informational only; readiness is the agent's condition. */
  connected?: boolean
  phase?: string
}

export interface Toolset {
  metadata: { name: string; uid?: string; deletionTimestamp?: string }
  spec: { displayName?: string; description?: string; families?: string[]; connections?: string[]; requireApproval?: string[] }
  status?: { usedBy?: number }
}

export interface AgentQuestion {
  id: string
  prompt: string
  options?: { label: string; description?: string }[]
}

export type QuestionAnswers = Record<string, string | null>
export type QuestionReply = string | QuestionAnswers

export interface InboxItem {
  id: string
  agentName: string
  runID?: string
  kind: string
  state: string
  prompt: string
  payload?: { tool?: string; args?: string; questions?: AgentQuestion[]; answers?: QuestionAnswers; [k: string]: unknown }
  response?: string
  createdAt: string
  updatedAt?: string
}

// ---- runs (Activity + trace viewer) ----------------------------------------

export type RunPhase = 'Pending' | 'Running' | 'PendingApproval' | 'Succeeded' | 'Failed' | 'Aborted'
export type RunClass = 'interactive' | 'background'

/**
 * KubeRun is the Run custom resource as kcp serves it — the projection of one
 * agent execution. It carries the run's identity, phase, timings and cost; its
 * transcript and step-level tool trace are Postgres rows reached through the
 * `trace` verb (see providers/agents/apis/v1alpha1/types_run.go).
 */
export interface KubeRun {
  apiVersion?: string
  kind?: string
  metadata: { name: string; creationTimestamp?: string; labels?: Record<string, string>; deletionTimestamp?: string }
  spec: {
    agentRef: string
    trigger: string
    sessionID?: string
    parentRunRef?: string
    sourceName?: string
    idempotencyKey?: string
    inputPreview?: string
  }
  status?: {
    phase?: string
    message?: string
    owner?: string
    startedAt?: string
    finishedAt?: string
    deadlineAt?: string
    transcriptRef?: { sessionID?: string; messages?: number; toolCalls?: number }
    usage?: {
      inputTokens?: number
      outputTokens?: number
      usdMicros?: number
      usd?: string
      durationMS?: number
      workedDurationMS?: number
    }
  }
}

export interface RunSummary {
  id: string
  agent: string
  sessionID?: string
  trigger: string
  class: RunClass
  parentRunID?: string
  phase: RunPhase
  attempt?: number
  inputPreview?: string
  message?: string
  inputTokens: number
  outputTokens: number
  usdMicros: number
  createdAt: string
  startedAt?: string
  finishedAt?: string
  /** Measured model/tool time; unlike durationMS, this excludes idle pauses. */
  workedDurationMS?: number
  durationMS?: number
  /**
   * Where this run's turn executed. Absent on a row written before an agent
   * could have a backend: such a row recorded nothing, so it must not be
   * labelled "model" — read it with runHarnessBacked rather than comparing.
   */
  backend?: AgentBackendType
}

/**
 * runHarnessBacked reports that this run's turn ran on an edge harness, which
 * only a row that said so can be. Unlike agentBackendType, an absent value is
 * deliberately NOT defaulted here: the agent spec has a default, a historical
 * run has only what it recorded.
 */
export function runHarnessBacked(run: RunSummary | null | undefined): boolean {
  return run?.backend === AGENT_BACKEND_HARNESS
}

export type StepOutcome = 'ok' | 'error' | 'pending_approval' | string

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
  at: string
}

/**
 * RunHarnessInfo is the edge-side identity of one harness-backed run: the
 * coordinates to look the turn up with on the machine that ran it. Either id
 * can be missing while the harness has not reported yet.
 */
export interface RunHarnessInfo {
  /** The runner/v1 attempt this run is, looked up on the runner. */
  attemptID?: string
  /** The harness session the turn ran in; consecutive turns share it. */
  sessionID?: string
}

export interface RunDetail extends RunSummary {
  /** Presentation overlay for an executing run; stable transcript row IDs. */
  progress?: TranscriptMessage[]
  harnessSettings?: { model?: string; reasoningEffort?: string }
  input?: string
  // The run's answer, kept on the run record so a reader doesn't have to go to
  // the session transcript for it.
  output?: string
  sources?: string[]
  /**
   * pending mirrors PendingApproval: kind "approval" names a tool and args and
   * takes a verdict; kind "question" carries the question and takes an answer.
   * Rows written before the distinction have no kind and are approvals.
   */
  pending?: { inboxID: string; kind?: 'approval' | 'question'; tool: string; args: string; question?: string; questions?: AgentQuestion[] }
  steps: RunStep[]
  children?: RunSummary[]
  /** Present only for a harness-backed run that has reported coordinates. */
  harness?: RunHarnessInfo
}

// ---- chat ------------------------------------------------------------------

export interface ToolCall {
  id: string
  name: string
  args?: string
  result?: string
  error?: string | boolean
  exitCode?: number
  outcomeUnknown?: boolean
  durationMS?: number
  /** Exact MCP receipt identity for one readable saved result. */
  toolCallID?: string
  /** Backend-attested source references for citation and reauthorization. */
  sources?: AgentArtifactSource[]
  /** True only when the tool advertised a validated MCP App resource. */
  hasMcpApp?: boolean
  /** Server-attested citation returned by open_analysis_artifact. */
  savedCapture?: SavedCaptureCitation
  // pending until the matching tool_end arrives.
  pending: boolean
}

/** One ordered, server-classified detail in an assistant turn. */
export type ChatTraceBlock =
  | {
      readonly id: string
      readonly kind: 'commentary'
      readonly content: string
      readonly createdAt?: string
    }
  | {
      readonly id: string
      readonly kind: 'tool'
      readonly tool: ToolCall
      readonly createdAt?: string
    }
  | {
      readonly id: string
      readonly kind: 'permission'
      readonly decision: 'approved' | 'denied'
      readonly tool: string
      readonly args: string
    }

/** Provider-owned turn progress projected for AgentKit presentation. */
export interface ChatProgress {
  /** Viewer-specific attribution computed by the authenticated backend. */
  readonly stoppedByViewer?: boolean
  /** Server-measured elapsed turn time at termination, distinct from worked time. */
  readonly stoppedAfterMS?: number
  readonly status: AITurnProgressStatus
  readonly startedAt?: string
  /** Active model/tool milliseconds; waiting/recovery time is excluded. */
  readonly durationMS?: number
  readonly trace: readonly ChatTraceBlock[]
}

export interface TurnUsage {
  inputTokens: number
  outputTokens: number
  usdMicros: number
}

/**
 * PendingApproval is why a run is waiting on a person, and there are two
 * reasons that are not variants of each other.
 *
 * A GATE is a tool call the provider wrapped: it names a tool and arguments,
 * and a verdict resolves it. A QUESTION is the turn asking something — what a
 * coding harness does when it cannot proceed — and it names no tool at all; an
 * answer resolves it. Rendering the second as the first produced an approval
 * card reading "tool unavailable" above an Approve button that could not mean
 * anything.
 */
export interface PendingApproval {
  runID: string
  runTrigger: string
  inboxID: string
  /** "approval" or "question". Absent on rows written before the distinction. */
  kind?: 'approval' | 'question'
  tool: string
  args: string
  /** The text to put to the person, for a question. */
  question?: string
  questions?: AgentQuestion[]
  // resolved is set once the user approves/denies/answers so the card stops
  // offering controls without needing a full reload.
  resolved?: 'approve' | 'deny' | 'answer'
  answerInThread?: boolean
}

/** pendingIsQuestion: absent kind with no tool is a question too. */
export function pendingIsQuestion(pending: PendingApproval | null | undefined): boolean {
  if (!pending) return false
  if (pending.kind) return pending.kind === 'question'
  return !String(pending.tool || '').trim()
}

export interface ChatMessage {
  actorID?: string
  questionPrompt?: string
  questions?: AgentQuestion[]
  answers?: QuestionAnswers
  // id is stable across Vue's keyed re-renders so DOM nodes (and browser text
  // selection) survive while a reply streams in.
  id: string
  role: 'user' | 'assistant'
  content: string
  /** Structured references submitted with a user turn. */
  contentParts?: AgentKitComposerPart[]
  contextResources?: AgentKitContextResource[]
  skillRefs?: Array<{ id: string; sha256: string }>
  skillViews?: AgentKitSkill[]
  /** Server-created timestamp for persisted messages; absent on optimistic rows. */
  createdAt?: string
  error?: string
  runID?: string
  tools: ToolCall[]
  usage?: TurnUsage
  approval?: PendingApproval
  streaming?: boolean
  progress?: ChatProgress
}

// TranscriptMessage is one persisted store.Message. Tool turns are stored as
// role "tool" with the call metadata alongside the result in `content`, which
// is what lets a reloaded session rebuild the same tool cards the live stream
// produced. `metadata.args` is already redacted server-side.
export interface TranscriptMessage {
  id: string
  role: 'user' | 'assistant' | 'tool' | 'system' | string
  content: string
  runID?: string
  metadata?: {
    actorID?: string
    questionPrompt?: string
    questions?: AgentQuestion[]
    answers?: QuestionAnswers
    contentParts?: AgentKitComposerPart[]
    contextResources?: AgentKitContextResource[]
    skillRefs?: Array<{ id: string; sha256: string }>
    tool?: string
    args?: string
    error?: string | boolean
    exitCode?: number
    outcomeUnknown?: boolean
    durationMS?: number
    turnPhase?: string
    turnStatus?: string
    permissionDecision?: 'approved' | 'denied'
    startedAt?: string
    segmentDurationMS?: number
    turnError?: string
    stoppedByViewer?: boolean
    stoppedAfterMS?: number
    /** Structured history row with no user-visible assistant prose. */
    modelOnly?: boolean
    toolCallID?: string
    pending?: boolean
    sources?: AgentArtifactSource[]
    hasMcpApp?: boolean
    savedCapture?: SavedCaptureCitation
  }
  createdAt?: string
}

/** Owner-visible capture metadata. Source-bound bytes are returned only by an
 * attended MCP read that rechecks current access. */
export interface AgentArtifact {
  id: string
  agentName: string
  agentUID: string
  owner: string
  runID: string
  sessionID: string
  toolCallID: string
  toolName: string
  title: string
  mediaType: string
  digest: string
  /** SHA-256 of the exact UTF-8 bytes in `input`, when the backend supplies it. */
  inputDigest?: string
  size: number
  sources: AgentArtifactSource[]
  evidenceStatus: string
  createdAt: string
  data?: string
  input?: string
  /** Backend-verified provider/app pin, separate from the MCP `_meta` HTML. */
  appIdentity?: AgentArtifactAppIdentity
  providerPresentation?: { mcpApp?: AgentArtifactMcpApp }
}

export interface AgentArtifactAppIdentity {
  provider: string
  resourceUri: string
  sha256: string
}

/** Frozen UI resource returned separately in attended MCP result metadata. */
export interface AgentArtifactMcpApp {
  resourceUri: string
  mimeType: 'text/html;profile=mcp-app'
  html: string
  sha256: string
}

export interface AgentArtifactSource {
  label?: string
  object: {
    group?: string
    version: string
    resource: string
    namespace?: string
    name: string
    uid: string
  }
  access: Array<{
    group?: string
    version: string
    resource: string
    subresource?: string
    namespace?: string
    name?: string
    verb: string
  }>
}

export interface SavedCaptureCitation {
  artifactID: string
  digest: string
  selection?: { rowIndices: number[]; fields: string[] }
}

// SessionMeta mirrors the backend store.Session summary for the session picker.
export interface SessionMeta {
  id: string
  /** Generated asynchronously from the first user message, when available. */
  title?: string
  preview?: string
  messageCount: number
  createdAt: string
  lastActivity: string
}

/** Durable session feed item; it is separate from transcript/model context. */
export const sessionLabel = (s: SessionMeta): string =>
  s.title?.trim() || s.preview?.trim() || 'New chat'

// ---- models dashboard ------------------------------------------------------

export interface ModelInfo {
  recommended?: boolean
  id: string
  family: string
  label?: string
  contextWindow?: number
  inputPer1M: number
  outputPer1M: number
  vision?: boolean
  toolCall?: boolean
  reasoning?: boolean
}

export interface UsageBucket {
  key: string
  runs: number
  errors: number
  inputTokens: number
  outputTokens: number
  usdMicros: number
  unpricedRuns?: number
  latencyP50MS: number
  latencyP95MS: number
}

export interface UsagePoint {
  date: string
  runs: number
  inputTokens: number
  outputTokens: number
  usdMicros: number
  unpricedRuns?: number
}

export interface UsageResponse {
  windowDays: number
  total: UsageBucket
  byAgent: UsageBucket[]
  byModel: UsageBucket[]
  series: UsagePoint[]
  /** Agent names whose usage verb could not be read during the workspace fan-out. */
  unavailableAgents?: string[]
}

export interface CredentialTestResult {
  ok: boolean
  latencyMS: number
  error?: string
  /** Sanitized supporting detail for an explicit disclosure, never a toast. */
  technicalDiagnostic?: string
  models?: string[]
}

// ---- write DTOs (mirror the backend request structs) -----------------------

export interface AgentCreate {
  name: string
  displayName?: string
  description?: string
  systemPrompt?: string
  autonomy?: string
  /** Absent means the model backend, exactly as an absent spec.backend does. */
  backendType?: AgentBackendType
  /** Required when backendType is "harness", rejected otherwise. */
  harness?: AgentHarnessBackend
  modelCredential?: string
  modelFallbacks?: string[]
  budgetTokens?: number
  budgetUSD?: string
  channels?: AgentChannel[]
  skills?: Array<{ name: string }>
  // Tool families granted at creation, so a preset hands over a usable agent
  // instead of one the user still has to wire up.
  interactiveFamilies?: string[]
  backgroundFamilies?: string[]
}

// AgentPatch is the pointer-patch DTO of PUT /api/agents/{name}: every key is
// optional and only the present ones are written, so a section save never
// clobbers a field another section owns.
// What an agent posts to its channels unprompted. Mirrors
// spec.notifications; an unset runOutput means Always.
export type AgentRunOutput = 'Always' | 'OnFailure' | 'Never'
export interface AgentNotifications {
  runOutput?: AgentRunOutput
}

// What an agent may change about its own configuration. Mirrors
// spec.selfConfiguration: empty scopes means every scope, an unset approval
// means Unattended.
export type SelfConfigScope = 'Prompt' | 'Triggers' | 'Memory'
export type SelfConfigApproval = 'Always' | 'Unattended' | 'Never'
export interface AgentSelfConfiguration {
  enabled?: boolean
  scopes?: { name: SelfConfigScope }[]
  approval?: SelfConfigApproval
}

export interface AgentPatch {
  /**
   * backendType switches which backend the agent uses. Because the two blocks
   * are mutually exclusive, naming this is what authorizes the writer to clear
   * the other one — a model-credential-only patch leaves the type alone.
   */
  backendType?: AgentBackendType
  /** The harness block, written together with backendType: "harness". */
  harness?: AgentHarnessBackend
  modelCredential?: string
  modelFallbacks?: string[]
  systemPrompt?: string
  description?: string
  autonomy?: string
  budgetTokens?: number
  budgetUSD?: string
  // 0 = provider default for both.
  maxToolTurns?: number
  timeoutSeconds?: number
  channels?: AgentChannel[]
  /** Explicit skill library references enabled for this agent. */
  skills?: Array<{ name: string }>
  /** Which unattended runs post their output; 'Always' clears the setting. */
  runOutput?: AgentRunOutput
  /** Written whole; a disabled block keeps its scopes and approval for next time. */
  selfConfiguration?: AgentSelfConfiguration
  delegates?: string[]
  displayName?: string
  interactiveFamilies?: string[]
  backgroundFamilies?: string[]
  interactiveToolsets?: string[]
  backgroundToolsets?: string[]
  interactiveConnections?: string[]
  backgroundConnections?: string[]
}

export interface AgentSkillResource {
  path: string
  size?: number
  digest?: string
  content?: string
}

export interface AgentSkill {
  id: string
  name: string
  description: string
  scope: string
  packagePath?: string
  packageName?: string
  enabled: boolean
  editable: boolean
  version?: string
  digest?: string
  contentDigest?: string
  resources?: AgentSkillResource[]
  instructions?: string
}

export interface AgentSkillCatalog {
  skills: AgentSkill[]
  catalogDigest?: string
  warnings?: string[]
  inputCapabilities?: AgentInputCapabilities
}

export interface AgentInputCapabilities {
  attachments: boolean
  skills: boolean
  resources: boolean
  reason?: string
}

export interface AgentSkillDetail extends AgentSkill {
  instructions: string
  /** Kubernetes identity of the workspace record that supplied this detail. */
  sourceUID?: string
  /** Original library source retained for lossless workspace editing/export. */
  document?: string
  resources?: Array<AgentSkillResource & { content?: string }>
}

export interface SchedulePatch {
  type?: string
  schedule?: string
  runAt?: string
  timeZone?: string
  task?: string
  suspend?: boolean
  channelRef?: string
}
export interface ScheduleCreate extends SchedulePatch {
  name: string
  agentRef: string
}

export interface TriggerPatch {
  webhookRef?: string
  // filter is sent as a JSON merge patch fragment: a null value removes that
  // key from spec.filter, so an edit can drop a key without a full replace.
  filter?: Record<string, string | null>
  task?: string
  suspend?: boolean
  channelRef?: string
}
export interface TriggerCreate extends TriggerPatch {
  name: string
  agentRef: string
  webhookRef: string
}

export interface WebhookPatch {
  source?: string
  displayName?: string
  // deliveryRetention: a number sets the sink cap, null restores the provider
  // default (removes the field).
  deliveryRetention?: number | null
}
export interface WebhookCreate extends WebhookPatch {
  name: string
  source: string
}

export interface ToolsetWrite {
  name?: string
  displayName?: string
  description?: string
  families?: string[]
  connections?: string[]
  requireApproval?: string[]
}

export interface ConnectionWrite {
  type?: string
  name?: string
  displayName?: string
  baseURL?: string
  channel?: string
  secret?: string
  // signingSecret is the Slack app signing secret used to verify inbound
  // Events API requests (write-only). Telegram secret tokens are generated.
  signingSecret?: string
  auth?: string
  oauthProvider?: string
  clientID?: string
  clientSecret?: string
  oauthScopes?: string[]
  config?: Record<string, string>
}

export interface CredentialWrite {
  connectionRef?: string
  displayName?: string
  /** A new provider connection to persist before its first model binding. */
  newConnection?: CredentialWrite
  /** Empty clears the saved Anthropic workspace selection. */
  anthropicWorkspaceID?: string
  name: string
  provider?: string
  baseURL?: string
  /**
   * The default model id. Optional on a first save: the endpoint has not been
   * asked what it serves yet, and that question needs a saved credential to
   * ask it of. An empty string clears it.
   */
  model?: string
  /** Write-only. Omitted on an edit that does not retype the key. */
  apiKey?: string
  /**
   * A harness identity's login. Write-only, and omitted on an edit that does
   * not retype it — a blank input keeps the stored Secret.
   *
   * The KEY travels with the value instead of going on spec.secretKey because
   * for this family the key IS the kind declaration (see harnessSecretKeys).
   */
  harnessSecret?: { key: HarnessSecretKey; value: string }
}

// ---- formatting ------------------------------------------------------------

// fmtTime renders an ISO timestamp as a compact relative string ("in 5m",
// "2h ago"), falling back to a locale date for anything beyond ~2 days.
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
