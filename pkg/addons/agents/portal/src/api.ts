// The agents add-on's one data module. Everything goes through the console's
// fetch (railgridContext.fetch), which adds the signed-in user's bearer and
// reaches only /clusters/<cluster>/ and this add-on's own files:
//
//   - the kinds, through the kube client on
//     /clusters/<cluster>/apis/agents.ai.railgrid.ai/v1alpha1/... (and the
//     ai.railgrid.ai, edges.railgrid.ai and RBAC kinds the pages read or
//     write as the user);
//   - the add-on's own verbs (run, inbox, cancel, trace, ...), plain JSON in
//     and out, a Status on failure;
//   - the assistant engine's chat verbs mounted on agents/{name}: POST
//     {"input": …} answered with an envelope, and `events`, a GET that streams
//     the session's journal as server-sent events.

import { EDGE_RESOURCES, LINUX_SERVER, MACOS_SERVER, WINDOWS_SERVER, edgeRefOf, isEdgeKind } from './edges'
import { createKubeClient, isKubeNotFound, kubeResourcePath, kubeVerbPath, type KubeClient, type KubeResourceRef } from '@portal/portalkit/kube'
import {
  APP_BUILDER_ROLE,
  WORKSPACE_TOOLS_ROLE,
  agentAppBuilderGrantName,
  agentServiceAccountName,
  agentWorkspaceRoleGrantName,
  type WorkspaceRoleName,
} from '@portal/portalkit/agentIdentity'
import { addonTargetHref, followAddonTarget } from '@portal/addons/addonLinks'
import { buildAttachmentUploadForm } from '@portal/agentkit/attachmentTransport'
import type { AgentSessionMatch } from '@portal/agentkit/agentClient'
import type { AgentKitAttachmentReceipt } from '@portal/agentkit/composer'
import type { PreviewAnnotationTarget } from '@portal/agentkit/thread/types'
import { parseSupportedProviderUsage } from '@portal/agentkit/providerUsage'
import type { AgentTemplate } from './agent-template'
import type {
  Agent, AgentSkillCatalog, AgentSkillDetail, AttachmentList, AvailableCommand, Channel, ConfigOption, EdgeServer, FolderBranchesResponse, FolderBrowseResponse, FolderWorktreesResponse, InboxItem, Item, LinuxServer, Model, ModelProvider, ProviderUsage,
  Request, Run, RunArtifactData, RunArtifactReceipt, RunRepository, RunTrace, RunVerbResult, RunVerbTarget, Schedule, Session, SessionEvent, SessionSnapshot, SessionWorkspaceGitStatus, Skill, SkillResourceRange, SubagentChildEntry, ToolConnection, TrackedPullRequest, Trigger,
  TriggerFilterVerdict, Turn, Webhook, WebhookDelivery, WebhookDeliveryPage, WebhookRunResult, WorkspaceFileContent, WorkspaceFileList, WorkspaceFileResolveResponse, WorkspaceGitDiff, RailgridContext,
} from './types'
import { readSSE } from './chat/sse'
import { fetchMcpAppView } from './mcp-apps/attended'
import type { ToolApp } from './types'
import { agentModels, agentToolConnections } from './agent-config'
import {
  grantsFor, sameSubject, serviceAccountSubject, useGrantName, useRole, withSubject, withoutSubject, OWNER_LABEL, USE_GRANT_LABEL,
  type ClusterRole, type ClusterRoleBinding, type Grant, type Subject, type UseResource,
} from './access'

export const GROUP = 'agents.ai.railgrid.ai'
export const VERSION = 'v1alpha1'
export const AI_GROUP = 'ai.railgrid.ai'
export const EDGES_GROUP = 'edges.railgrid.ai'

const ref = (group: string, version: string, resource: string): KubeResourceRef => ({ group, version, resource })

export const R = {
  agents: ref(GROUP, VERSION, 'agents'),
  runs: ref(GROUP, VERSION, 'runs'),
  schedules: ref(GROUP, VERSION, 'schedules'),
  triggers: ref(GROUP, VERSION, 'triggers'),
  webhooks: ref(GROUP, VERSION, 'webhooks'),
  channels: ref(GROUP, VERSION, 'channels'),
  models: ref(AI_GROUP, 'v1alpha1', 'models'),
  modelproviders: ref(AI_GROUP, 'v1alpha1', 'modelproviders'),
  toolconnections: ref(AI_GROUP, 'v1alpha1', 'toolconnections'),
  skills: ref(AI_GROUP, 'v1alpha1', 'skills'),
  linuxservers: ref(EDGES_GROUP, 'v1alpha1', 'linuxservers'),
  macosservers: ref(EDGES_GROUP, 'v1alpha1', 'macosservers'),
  windowsservers: ref(EDGES_GROUP, 'v1alpha1', 'windowsservers'),
  secrets: { group: '', version: 'v1', resource: 'secrets' } as KubeResourceRef,
  clusterroles: ref('rbac.authorization.k8s.io', 'v1', 'clusterroles'),
  clusterrolebindings: ref('rbac.authorization.k8s.io', 'v1', 'clusterrolebindings'),
} as const

export const RUN_AGENT_LABEL = 'agents.ai.railgrid.ai/agent'
// Every assistant credential carries this label: the exports claim Secrets
// with this selector (pkg/addons/agents README, Credentials).
export const CREDENTIAL_LABEL = { 'railgrid.ai/owner': 'ai' }
export const CREDENTIAL_NAMESPACE = 'default'

// ApiError is a failed call, with the message the server gave.
export class ApiError extends Error {
  readonly status: number
  readonly code: string
  constructor(status: number, message: string, code = '') {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
  }
}

export function errorMessage(e: unknown): string {
  if (e instanceof Error) return e.message
  return String(e)
}

export function isNotFound(e: unknown): boolean {
  return (e instanceof ApiError && e.status === 404) || isKubeNotFound(e)
}

export function isForbidden(e: unknown): boolean {
  return (e instanceof ApiError && e.status === 403) || (e as { status?: number } | null)?.status === 403
}

// isSessionIDConflict is create-session refusing an id that already names a
// session: the engine's 409 "conflict" (store.ErrExists), not a turn or
// readiness conflict, which carry their own codes.
export function isSessionIDConflict(e: unknown): boolean {
  return e instanceof ApiError && e.status === 409 && e.code === 'conflict'
}

async function failure(response: Response): Promise<ApiError> {
  const text = await response.text().catch(() => '')
  let message = ''
  let code = ''
  try {
    const body = JSON.parse(text) as { message?: string; reason?: string; error?: { code?: string; message?: string } }
    if (body.error && typeof body.error === 'object') {
      message = body.error.message ?? ''
      code = body.error.code ?? ''
    } else {
      message = body.message ?? ''
      code = body.reason ?? ''
    }
  } catch {
    message = text.trim()
  }
  return new ApiError(response.status, message || `HTTP ${response.status}`, code)
}

// The envelope of an engine chat verb (pkg/addons/ai/assistant/verbs/wire.go).
interface Envelope<T> {
  result?: T
  error?: { code: string; message: string; retryable?: boolean }
}

export type SessionSearchMatch = AgentSessionMatch

export interface SessionsPage {
  items: Session[]
  continue?: string
  matches?: Record<string, SessionSearchMatch>
}

export interface CaptureAnnotationInput {
  projectName: string
  annotationID?: string
  sessionID?: string
  pagePath: string
  viewport: { width: number; height: number }
  target: PreviewAnnotationTarget
}

// The run verb's input (README, Verbs): the task, and what an API caller
// asks beyond it. wait is seconds, at most 120.
export interface RunAgentInput {
  task: string
  sessionId?: string
  idempotencyKey?: string
  expectedAgentUID?: string
  model?: string
  reasoningEffort?: string
  wait?: number
  callback?: { url: string; secret?: string }
  resultSchema?: unknown
  // repository makes it a repository run of a harness agent (README,
  // Repository runs).
  repository?: RunRepository
}

export interface ListRunsOptions {
  agent?: string
  limit?: number
}

// What the detail page offers to grant an agent's ServiceAccount: the `use`
// of the Models and ToolConnections it names (README, Identity).
export interface AccessGrant {
  models: string[]
  toolConnections: string[]
  // edge is the machine a harness agent runs on, as edges.ts keys it (a
  // LinuxServer's name, or "MacOSServer/<name>"): get on it and
  // get/create/update on its harness verb.
  edge?: string
}

// The hub-kept roles the agents add-on binds an agent to off
// spec.workspacePermissions (README, Identity): Read is reading the workspace
// and calling the other add-ons' tools, Write (WORKSPACE_TOOLS_ROLE) every
// verb of them. Shown, never written here.
export const WORKSPACE_ACCESS_ROLE = 'railgrid:workspace-access'
export {
  APP_BUILDER_ROLE,
  WORKSPACE_TOOLS_ROLE,
  agentAppBuilderGrantName,
  agentServiceAccountName,
  type WorkspaceRoleName,
}

// The agent's own binding to its machine.
export function agentEdgeGrantName(agent: string): string {
  return `agent-${agent}-edge`.slice(0, 253)
}

// One Model or ToolConnection the agent names, and the grants through which
// its ServiceAccount may use it (none: it may not).
export interface UseGrant {
  resource: UseResource
  name: string
  grants: Grant[]
}

export interface AgentAccess {
  uses: UseGrant[]
  edge: boolean
  // edgeManagedBy is the add-on whose own role grants the agent its machine.
  edgeManagedBy: string
  // workspaceAccess and workspaceTools are whether the agent is bound to the
  // workspace-access (Read) and workspace-tools (Write) roles
  // (spec.workspacePermissions, reconciled by the add-on).
  workspaceAccess: boolean
  workspaceTools: boolean
  appBuilder: boolean
  appBuilderBindings: string[]
}

export class ApiClient {
  readonly ctx: RailgridContext
  readonly kube: KubeClient

  constructor(ctx: RailgridContext) {
    this.ctx = ctx
    this.kube = createKubeClient({ fetch: ctx.fetch, cluster: ctx.cluster, fieldManager: 'railgrid-agents-portal' })
  }

  get cluster(): string {
    return this.ctx.cluster
  }

  // ---- the kinds --------------------------------------------------------------

  listAgents = () => this.kube.listAll(R.agents) as unknown as Promise<Agent[]>
  getAgent = (name: string) => this.kube.get(R.agents, name) as unknown as Promise<Agent>
  createAgent = (agent: Agent) => this.kube.create(R.agents, { apiVersion: `${GROUP}/${VERSION}`, kind: 'Agent', ...agent } as never) as unknown as Promise<Agent>
  // updateAgent replaces the spec, guarded by the resourceVersion it was read at.
  updateAgent = (agent: Agent) => this.kube.update(R.agents, { apiVersion: `${GROUP}/${VERSION}`, kind: 'Agent', ...agent } as never) as unknown as Promise<Agent>
  patchAgent = (name: string, patch: unknown) => this.kube.patch(R.agents, name, patch, { type: 'merge' }) as unknown as Promise<Agent>
  deleteAgent = (name: string, uid?: string) => this.kube.delete(R.agents, name, uid ? { preconditions: { uid } } : {}).then(() => undefined)

  listRuns = async (opts: ListRunsOptions = {}): Promise<Run[]> => {
    const items = await this.kube.listAll(R.runs, opts.agent ? { labelSelector: `${RUN_AGENT_LABEL}=${opts.agent}` } : {}) as unknown as Run[]
    // A long agent name is cut to fit a label value; the spec says it whole.
    const filtered = opts.agent ? items.filter(run => run.spec.agentRef === opts.agent) : items
    filtered.sort((a, b) => runTime(b).localeCompare(runTime(a)))
    return opts.limit ? filtered.slice(0, opts.limit) : filtered
  }
  getRun = (name: string) => this.kube.get(R.runs, name) as unknown as Promise<Run>
  deleteRun = (name: string) => this.kube.delete(R.runs, name).then(() => undefined)

  listSchedules = () => this.kube.listAll(R.schedules) as unknown as Promise<Schedule[]>
  createSchedule = (s: Schedule) => this.kube.create(R.schedules, { apiVersion: `${GROUP}/${VERSION}`, kind: 'Schedule', ...s } as never) as unknown as Promise<Schedule>
  updateSchedule = (s: Schedule) => this.kube.update(R.schedules, { apiVersion: `${GROUP}/${VERSION}`, kind: 'Schedule', ...s } as never) as unknown as Promise<Schedule>
  deleteSchedule = (name: string, uid?: string) => this.kube.delete(R.schedules, name, uid ? { preconditions: { uid } } : {}).then(() => undefined)

  listTriggers = () => this.kube.listAll(R.triggers) as unknown as Promise<Trigger[]>
  createTrigger = (t: Trigger) => this.kube.create(R.triggers, { apiVersion: `${GROUP}/${VERSION}`, kind: 'Trigger', ...t } as never) as unknown as Promise<Trigger>
  updateTrigger = (t: Trigger) => this.kube.update(R.triggers, { apiVersion: `${GROUP}/${VERSION}`, kind: 'Trigger', ...t } as never) as unknown as Promise<Trigger>
  deleteTrigger = (name: string, uid?: string) => this.kube.delete(R.triggers, name, uid ? { preconditions: { uid } } : {}).then(() => undefined)

  listWebhooks = () => this.kube.listAll(R.webhooks) as unknown as Promise<Webhook[]>
  getWebhook = (name: string) => this.kube.get(R.webhooks, name) as unknown as Promise<Webhook>
  createWebhook = (w: Webhook) => this.kube.create(R.webhooks, { apiVersion: `${GROUP}/${VERSION}`, kind: 'Webhook', ...w } as never) as unknown as Promise<Webhook>
  updateWebhook = (w: Webhook) => this.kube.update(R.webhooks, { apiVersion: `${GROUP}/${VERSION}`, kind: 'Webhook', ...w } as never) as unknown as Promise<Webhook>
  deleteWebhook = (name: string, uid?: string) => this.kube.delete(R.webhooks, name, uid ? { preconditions: { uid } } : {}).then(() => undefined)

  listChannels = () => this.kube.listAll(R.channels) as unknown as Promise<Channel[]>
  getChannel = (name: string) => this.kube.get(R.channels, name) as unknown as Promise<Channel>
  createChannel = (c: Channel) => this.kube.create(R.channels, { apiVersion: `${GROUP}/${VERSION}`, kind: 'Channel', ...c } as never) as unknown as Promise<Channel>
  updateChannel = (c: Channel) => this.kube.update(R.channels, { apiVersion: `${GROUP}/${VERSION}`, kind: 'Channel', ...c } as never) as unknown as Promise<Channel>
  deleteChannel = (name: string, uid?: string) => this.kube.delete(R.channels, name, uid ? { preconditions: { uid } } : {}).then(() => undefined)

  // writeCredential creates or replaces a Secret in namespace default with
  // the assistant credential label, so the add-on's export may read it.
  writeCredential = async (name: string, data: Record<string, string>): Promise<void> => {
    const stringData: Record<string, string> = {}
    for (const [k, v] of Object.entries(data)) if (v !== '') stringData[k] = v
    const body = {
      apiVersion: 'v1', kind: 'Secret', type: 'Opaque',
      metadata: { name, namespace: CREDENTIAL_NAMESPACE, labels: { ...CREDENTIAL_LABEL } },
      stringData,
    }
    await this.kube.apply(R.secrets, body as never, { namespace: CREDENTIAL_NAMESPACE, force: true })
  }

  // ---- what the pages pick from ----------------------------------------------

  listModels = () => this.kube.listAll(R.models) as unknown as Promise<Model[]>
  createModel = (name: string, providerName: string, model: string, opts: { displayName?: string; default?: boolean } = {}) =>
    this.kube.create(R.models, {
      apiVersion: `${AI_GROUP}/v1alpha1`,
      kind: 'Model',
      metadata: { name },
      spec: {
        providerRef: { name: providerName },
        model,
        ...(opts.displayName ? { displayName: opts.displayName } : {}),
        ...(opts.default ? { default: true } : {}),
      },
    } as never) as unknown as Promise<Model>
  listModelProviders = () => this.kube.listAll(R.modelproviders) as unknown as Promise<ModelProvider[]>
  listToolConnections = () => this.kube.listAll(R.toolconnections) as unknown as Promise<ToolConnection[]>
  listSkills = () => this.kube.listAll(R.skills) as unknown as Promise<Skill[]>
  listLinuxServers = () => this.kube.listAll(R.linuxservers) as unknown as Promise<LinuxServer[]>
  // listEdgeServers is every machine a harness agent can run on, each with
  // its kind: the LinuxServers, MacOSServers, and WindowsServers.
  listEdgeServers = async (): Promise<EdgeServer[]> => {
    const [linux, mac, windows] = await Promise.allSettled([
      this.kube.listAll(R.linuxservers) as unknown as Promise<EdgeServer[]>,
      this.kube.listAll(R.macosservers) as unknown as Promise<EdgeServer[]>,
      this.kube.listAll(R.windowsservers) as unknown as Promise<EdgeServer[]>,
    ])
    const out: EdgeServer[] = []
    let firstError: unknown
    let succeeded = 0
    for (const [res, kind] of [
      [linux, LINUX_SERVER],
      [mac, MACOS_SERVER],
      [windows, WINDOWS_SERVER],
    ] as const) {
      if (res.status === 'fulfilled') {
        succeeded += 1
        out.push(...res.value.map(edge => ({ ...edge, kind })))
      } else if (firstError === undefined) {
        firstError = res.reason
      }
    }
    if (succeeded === 0 && firstError !== undefined) throw firstError
    return out
  }

  // ---- the add-on's own verbs (plain JSON) ------------------------------------

  private async verb<T>(resource: keyof typeof R, name: string, verb: string, init: { method?: 'GET' | 'POST'; body?: unknown; query?: Record<string, string | number | undefined>; tail?: string; signal?: AbortSignal } = {}): Promise<T> {
    const path = this.kube.verbPath(R[resource], name, verb, { query: init.query, tail: init.tail })
    const method = init.method ?? (init.body === undefined ? 'GET' : 'POST')
    const response = await this.ctx.fetch(path, {
      method,
      headers: method === 'POST' ? { 'Content-Type': 'application/json', Accept: 'application/json' } : { Accept: 'application/json' },
      body: method === 'POST' ? JSON.stringify(init.body ?? {}) : undefined,
      signal: init.signal,
    })
    if (!response.ok) throw await failure(response)
    const text = await response.text()
    return (text ? JSON.parse(text) : {}) as T
  }

  runAgent = (name: string, body: RunAgentInput) => this.verb<RunVerbResult>('agents', name, 'run', { body })

  // providerUsage asks the AI add-on's usage verb how much of a provider's
  // allowance is left. It feeds a hint, never a failure: a member who may not
  // use the verb (403), an add-on without it, or a provider that reports
  // nothing is null, and the chat shows nothing.
  providerUsage = async (name: string): Promise<ProviderUsage | null> => {
    try {
      const out = await this.verb<{ result?: unknown }>('modelproviders', name, 'usage', { body: { input: {} } })
      return parseSupportedProviderUsage(out.result)
    } catch {
      return null
    }
  }

  // waitRun answers the Run once it ended or waits on a person, or as it is
  // after timeoutSeconds (the server's default 60, at most 300).
  waitRun = (name: string, timeoutSeconds?: number, signal?: AbortSignal) =>
    this.verb<Run>('runs', name, 'wait', { query: { timeoutSeconds }, signal })

  // ---- attachments (agents/{name}/attachments) --------------------------------

  // listAttachments is the caller's uploads of the session (its drafts and
  // the ones its messages carry), and what a message to the agent may carry.
  listAttachments = async (agent: string, sessionID: string, signal?: AbortSignal): Promise<AttachmentList> => {
    const out = await this.verb<Partial<AttachmentList>>('agents', agent, 'attachments', { query: { sessionID }, signal })
    return { items: out.items ?? [], inputCapabilities: out.inputCapabilities }
  }

  // uploadAttachment keeps one file as a draft of the session: multipart, the
  // browser writes the boundary. A retry with the same clientID answers the
  // receipt the first one made.
  uploadAttachment = async (agent: string, sessionID: string, file: File, signal?: AbortSignal, clientID?: string): Promise<AgentKitAttachmentReceipt> => {
    const form = buildAttachmentUploadForm(sessionID, file, clientID)
    const response = await this.ctx.fetch(this.kube.verbPath(R.agents, agent, 'attachments'), {
      method: 'POST', headers: { Accept: 'application/json' }, body: form, signal,
    })
    if (!response.ok) throw await failure(response)
    return await response.json() as AgentKitAttachmentReceipt
  }

  // attachmentBytes reads one of the caller's attachments.
  attachmentBytes = async (agent: string, sessionID: string, id: string, signal?: AbortSignal): Promise<Blob> => {
    const response = await this.ctx.fetch(this.kube.verbPath(R.agents, agent, 'attachments', { tail: id, query: { sessionID } }), {
      method: 'GET', headers: { Accept: '*/*' }, signal,
    })
    if (!response.ok) throw await failure(response)
    return await response.blob()
  }

  // deleteAttachment removes a draft no message took.
  deleteAttachment = async (agent: string, sessionID: string, id: string): Promise<void> => {
    const response = await this.ctx.fetch(this.kube.verbPath(R.agents, agent, 'attachments', { tail: id, query: { sessionID } }), {
      method: 'DELETE', headers: { Accept: 'application/json' },
    })
    if (!response.ok && response.status !== 404) throw await failure(response)
  }

  // captureAnnotation takes a cropped PNG screenshot of an annotated element
  // in a project's development preview and keeps it as a caller draft on the agent.
  captureAnnotation = async (
    agent: string,
    input: CaptureAnnotationInput,
    signal?: AbortSignal,
  ): Promise<AgentKitAttachmentReceipt> => {
    const response = await this.ctx.fetch(this.kube.verbPath(R.agents, agent, 'annotation-capture'), {
      method: 'POST',
      headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
      body: JSON.stringify(input),
      signal,
    })
    if (!response.ok) throw await failure(response)
    return await response.json() as AgentKitAttachmentReceipt
  }

  // ---- skills (agents/{name}/skill-catalog, skill-detail) ----------------------

  skillCatalog = async (agent: string, signal?: AbortSignal): Promise<AgentSkillCatalog> => {
    const out = await this.verb<Partial<AgentSkillCatalog>>('agents', agent, 'skill-catalog', { signal })
    return { skills: out.skills ?? [], catalogDigest: out.catalogDigest, warnings: out.warnings ?? [], inputCapabilities: out.inputCapabilities }
  }
  skillDetail = (agent: string, skillID: string, signal?: AbortSignal) =>
    this.verb<AgentSkillDetail>('agents', agent, 'skill-detail', { query: { skillID }, signal })
  skillResource = (agent: string, skillID: string, resource: string, range: { offset?: number; limit?: number } = {}) =>
    this.verb<SkillResourceRange>('agents', agent, 'skill-detail', { query: { skillID, resource, offset: range.offset, limit: range.limit } })

  // ---- agent templates (the workspace's agent-template-list resource) ------------

  agentTemplates = async (): Promise<{ templates: AgentTemplate[]; note?: string }> => {
    const path = kubeResourcePath(this.cluster, ref(GROUP, VERSION, 'agent-template-list'))
    const response = await this.ctx.fetch(path, { method: 'GET', headers: { Accept: 'application/json' } })
    if (!response.ok) throw await failure(response)
    const out = await response.json() as { templates?: AgentTemplate[]; note?: string }
    return { templates: out.templates ?? [], note: out.note }
  }

  // inbox lists one agent's requests from the assistant store.
  inbox = async (agent: string, state: 'pending' | 'resolved' | 'canceled' | 'all' = 'pending'): Promise<InboxItem[]> => {
    const out = await this.verb<{ items?: InboxItem[] }>('agents', agent, 'inbox-item-list', { query: { state } })
    return out.items ?? []
  }

  // What a repository run handed back: the receipts, and one file (base64).
  runArtifacts = async (name: string): Promise<RunArtifactReceipt[]> =>
    (await this.verb<{ items?: RunArtifactReceipt[] }>('runs', name, 'artifact-list')).items ?? []
  runArtifact = (name: string, artifact: string) =>
    this.verb<RunArtifactData>('runs', name, 'artifact', { method: 'POST', body: { name: artifact } })
  // mcpAppView is a tool call's MCP App result view (agents/{name}/mcp-app),
  // its digests checked again here before anything of it is shown.
  mcpAppView = (agent: string, sessionID: string, app: ToolApp, signal?: AbortSignal) =>
    fetchMcpAppView(this.ctx.fetch, this.kube.verbPath(R.agents, agent, 'mcp-app'), { sessionID, itemID: app.itemID, seq: app.seq }, app, signal)
  cancelRun = (name: string) => this.verb<{ runId: string; phase: string; cancelRequested?: boolean }>('runs', name, 'cancel', { method: 'POST', body: {} })
  runTrace = (name: string, opts: { after?: number; limit?: number } = {}) =>
    this.verb<RunTrace>('runs', name, 'trace', { query: { after: opts.after || undefined, limit: opts.limit } })

  runSchedule = (name: string) => this.verb<{ runId: string }>('schedules', name, 'run', { method: 'POST', body: {} })
  enableSchedule = (name: string, enabled: boolean) => this.verb<{ name: string; enabled: boolean }>('schedules', name, 'enable', { body: { enabled } })

  runTrigger = (name: string, deliveryID?: string) =>
    this.verb<{ runId?: string; deliveryID?: string; status?: string; reason?: string; runID?: string }>('triggers', name, 'run', { body: deliveryID ? { deliveryID } : {} })
  enableTrigger = (name: string, enabled: boolean) => this.verb<{ name: string; enabled: boolean }>('triggers', name, 'enable', { body: { enabled } })
  evaluateTrigger = (name: string, body: { filter?: Record<string, string>; deliveryID?: string; request?: { headers?: Record<string, string>; body?: string } }) =>
    this.verb<TriggerFilterVerdict>('triggers', name, 'evaluate', { body })

  webhookDeliveries = (name: string, query: { outcome?: string; trigger?: string; limit?: number } = {}) =>
    this.verb<WebhookDeliveryPage>('webhooks', name, 'deliveries', { query })
  webhookDelivery = (name: string, id: string) => this.verb<WebhookDelivery>('webhooks', name, 'deliveries', { tail: id })
  runWebhook = (name: string, body: { deliveryID?: string; headers?: Record<string, string>; body?: unknown }) =>
    this.verb<WebhookRunResult>('webhooks', name, 'run', { body })

  testChannel = (name: string, text?: string) => this.verb<{ ok: boolean; message: string }>('channels', name, 'test', { body: text ? { text } : {} })
  enableInbound = (name: string) => this.verb<{ webhookURL: string; registered: boolean; note: string }>('channels', name, 'enable-inbound', { method: 'POST', body: {} })
  // authorizeChannel is where a person signs in to connect a Slack channel with
  // OAuth; the add-on's public listener writes the token into its Secret.
  authorizeChannel = (name: string) => this.verb<{ authorizeURL: string }>('channels', name, 'authorize', { method: 'POST', body: {} })

  // ---- the engine's chat verbs on agents/{name} --------------------------------

  private async chat<T>(agent: string, verb: string, input: unknown, signal?: AbortSignal): Promise<T> {
    const path = this.kube.verbPath(R.agents, agent, verb)
    const response = await this.ctx.fetch(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify({ input: input ?? null }),
      signal,
    })
    const text = await response.text()
    let envelope: Envelope<T> | null = null
    try { envelope = text ? JSON.parse(text) as Envelope<T> : null } catch { envelope = null }
    if (!response.ok || envelope?.error) {
      if (envelope?.error) throw new ApiError(response.status, envelope.error.message, envelope.error.code)
      // Not an envelope: kcp refused before the add-on saw it (a Status).
      let message = text.trim()
      try { message = (JSON.parse(text) as { message?: string }).message || message } catch { /* plain text */ }
      throw new ApiError(response.status, message || `HTTP ${response.status}`)
    }
    return (envelope?.result ?? ({} as T)) as T
  }

  sessions = (agent: string, opts: { archived?: boolean; query?: string; limit?: number; continue?: string } = {}, signal?: AbortSignal) =>
    this.chat<SessionsPage>(agent, 'session-list', opts, signal)
  createSession = (agent: string, input: { id?: string; title?: string; visibility?: 'private' | 'shared'; model?: string; settings?: Record<string, unknown> } = {}) =>
    this.chat<Session>(agent, 'create-session', input)
  editSession = (agent: string, input: { sessionID: string; title?: string; visibility?: 'private' | 'shared'; model?: string; settings?: Record<string, unknown>; archived?: boolean }) =>
    this.chat<Session>(agent, 'edit-session', input)
  discardSession = (agent: string, sessionID: string) => this.chat<Record<string, never>>(agent, 'discard-session', { sessionID })
  sessionWorkspaceGitStatus = async (agent: string, sessionID: string): Promise<SessionWorkspaceGitStatus> => {
    const path = `${this.kube.verbPath(R.agents, agent, 'workspace')}/${encodeURIComponent(sessionID)}/git/status`
    const response = await this.ctx.fetch(path, { method: 'GET', headers: { Accept: 'application/json' } })
    if (!response.ok) throw await failure(response)
    return (await response.json()) as SessionWorkspaceGitStatus
  }
  sessionWorkspaceGitDiff = async (
    agent: string,
    sessionID: string,
    params: { folderId?: string; path?: string; scope?: 'working' | 'staged' | 'branch' } = {},
  ): Promise<WorkspaceGitDiff> => {
    const query = new URLSearchParams()
    if (params.folderId) query.set('folderId', params.folderId)
    if (params.path) query.set('path', params.path)
    if (params.scope) query.set('scope', params.scope)
    const qs = query.toString()
    const path = `${this.kube.verbPath(R.agents, agent, 'workspace')}/${encodeURIComponent(sessionID)}/git/diff${qs ? `?${qs}` : ''}`
    const response = await this.ctx.fetch(path, { method: 'GET', headers: { Accept: 'application/json' } })
    if (!response.ok) throw await failure(response)
    return (await response.json()) as WorkspaceGitDiff
  }
  sessionWorkspaceFilesList = async (
    agent: string,
    sessionID: string,
    params: { folderId?: string; path?: string } = {},
  ): Promise<WorkspaceFileList> => {
    const query = new URLSearchParams()
    if (params.folderId) query.set('folderId', params.folderId)
    if (params.path) query.set('path', params.path)
    const qs = query.toString()
    const path = `${this.kube.verbPath(R.agents, agent, 'workspace')}/${encodeURIComponent(sessionID)}/files/list${qs ? `?${qs}` : ''}`
    const response = await this.ctx.fetch(path, { method: 'GET', headers: { Accept: 'application/json' } })
    if (!response.ok) throw await failure(response)
    return (await response.json()) as WorkspaceFileList
  }
  sessionWorkspaceFileRead = async (
    agent: string,
    sessionID: string,
    params: { folderId?: string; path: string },
  ): Promise<WorkspaceFileContent> => {
    const query = new URLSearchParams({ path: params.path })
    if (params.folderId) query.set('folderId', params.folderId)
    const path = `${this.kube.verbPath(R.agents, agent, 'workspace')}/${encodeURIComponent(sessionID)}/files/read?${query.toString()}`
    const response = await this.ctx.fetch(path, { method: 'GET', headers: { Accept: 'application/json' } })
    if (!response.ok) throw await failure(response)
    return (await response.json()) as WorkspaceFileContent
  }
  ensureHarnessSession = async (
    agent: string,
    sessionID: string,
  ): Promise<EdgeSessionMeta & { sessionId?: string; currentMode?: string; warm?: boolean }> => {
    const path = `${this.kube.verbPath(R.agents, agent, 'workspace')}/${encodeURIComponent(sessionID)}/session`
    const response = await this.ctx.fetch(path, { method: 'POST', headers: { Accept: 'application/json' } })
    if (!response.ok) throw await failure(response)
    const payload = (await response.json()) as Partial<EdgeSessionMeta & { sessionId: string; currentMode: string; warm: boolean }>
    return {
      ...(typeof payload.sessionId === 'string' && payload.sessionId ? { sessionId: payload.sessionId } : {}),
      ...(typeof payload.harness === 'string' && payload.harness ? { harness: payload.harness } : {}),
      ...(typeof payload.currentMode === 'string' && payload.currentMode ? { currentMode: payload.currentMode } : {}),
      ...(typeof payload.warm === 'boolean' ? { warm: payload.warm } : {}),
      configOptions: Array.isArray(payload.configOptions) ? payload.configOptions : [],
      availableCommands: Array.isArray(payload.availableCommands) ? payload.availableCommands : [],
    }
  }
  getAgentEdgeSessionMeta = async (agent: string, folderID?: string): Promise<EdgeSessionMeta> => {
    const query = new URLSearchParams()
    const trimmedFolder = folderID?.trim()
    if (trimmedFolder) query.set('folderId', trimmedFolder)
    const qs = query.toString()
    const path = `${this.kube.verbPath(R.agents, agent, 'workspace')}/_edge/session-meta${qs ? `?${qs}` : ''}`
    const response = await this.ctx.fetch(path, { method: 'GET', headers: { Accept: 'application/json' } })
    if (!response.ok) throw await failure(response)
    const payload = (await response.json()) as Partial<EdgeSessionMeta>
    return {
      ...(typeof payload.harness === 'string' && payload.harness ? { harness: payload.harness } : {}),
      configOptions: Array.isArray(payload.configOptions) ? payload.configOptions : [],
      availableCommands: Array.isArray(payload.availableCommands) ? payload.availableCommands : [],
    }
  }
  setSessionConfigOption = async (
    agent: string,
    sessionID: string,
    configId: string,
    value: string,
  ): Promise<{ appliedLive: boolean; configOptions?: ConfigOption[] }> => {
    const path = `${this.kube.verbPath(R.agents, agent, 'workspace')}/${encodeURIComponent(sessionID)}/config`
    const response = await this.ctx.fetch(path, {
      method: 'POST',
      headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
      body: JSON.stringify({ configId, value }),
    })
    if (!response.ok) throw await failure(response)
    return (await response.json()) as { appliedLive: boolean; configOptions?: ConfigOption[] }
  }
  sessionWorkspaceFilesResolve = async (
    agent: string,
    sessionID: string,
    paths: readonly string[],
  ): Promise<WorkspaceFileResolveResponse> => {
    const path = `${this.kube.verbPath(R.agents, agent, 'workspace')}/${encodeURIComponent(sessionID)}/files/resolve`
    const response = await this.ctx.fetch(path, {
      method: 'POST',
      headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
      body: JSON.stringify({ paths }),
    })
    if (!response.ok) throw await failure(response)
    return (await response.json()) as WorkspaceFileResolveResponse
  }
  discardSessionWorkspace = async (agent: string, sessionID: string): Promise<void> => {
    const path = `${this.kube.verbPath(R.agents, agent, 'workspace')}/${encodeURIComponent(sessionID)}`
    const response = await this.ctx.fetch(path, { method: 'DELETE' })
    if (!response.ok) throw await failure(response)
  }
  browseAgentEdgeFolders = async (agent: string, dirPath?: string): Promise<FolderBrowseResponse> => {
    const query = new URLSearchParams()
    if (dirPath && dirPath.trim()) query.set('path', dirPath.trim())
    const suffix = query.toString() ? `?${query.toString()}` : ''
    const path = `${this.kube.verbPath(R.agents, agent, 'workspace')}/_edge/browse${suffix}`
    const response = await this.ctx.fetch(path, { method: 'GET', headers: { Accept: 'application/json' } })
    if (!response.ok) throw await failure(response)
    return (await response.json()) as FolderBrowseResponse
  }
  listAgentEdgeBranches = async (agent: string, folderId: string): Promise<FolderBranchesResponse> => {
    const query = new URLSearchParams({ folderId })
    const path = `${this.kube.verbPath(R.agents, agent, 'workspace')}/_edge/branches?${query.toString()}`
    const response = await this.ctx.fetch(path, { method: 'GET', headers: { Accept: 'application/json' } })
    if (!response.ok) throw await failure(response)
    return (await response.json()) as FolderBranchesResponse
  }
  listAgentEdgeWorktrees = async (agent: string, primaryFolderId: string, additionalFolderIds: readonly string[] = []): Promise<FolderWorktreesResponse> => {
    const query = new URLSearchParams({ primaryFolderId })
    if (additionalFolderIds.length) query.set('additionalFolderIds', additionalFolderIds.join(','))
    const path = `${this.kube.verbPath(R.agents, agent, 'workspace')}/_edge/worktrees?${query.toString()}`
    const response = await this.ctx.fetch(path, { method: 'GET', headers: { Accept: 'application/json' } })
    if (!response.ok) throw await failure(response)
    return (await response.json()) as FolderWorktreesResponse
  }
  updateEdgeLocalProjects = async (
    kind: string,
    edgeName: string,
    mutate: (spec: { folders: NonNullable<EdgeServer['spec']>['folders']; folderSets: NonNullable<EdgeServer['spec']>['folderSets'] }) => {
      folders?: NonNullable<EdgeServer['spec']>['folders'] | null
      folderSets?: NonNullable<EdgeServer['spec']>['folderSets'] | null
    },
  ): Promise<void> => {
    const ref = kind === 'MacOSServer'
      ? R.macosservers
      : kind === 'WindowsServer'
        ? R.windowsservers
        : R.linuxservers
    const current = await this.kube.get(ref, edgeName) as unknown as EdgeServer & { metadata: Record<string, unknown> & { name: string } }
    const spec = { ...(current.spec ?? {}) }
    const patch = mutate({
      folders: spec.folders ? [...spec.folders] : [],
      folderSets: spec.folderSets ? [...spec.folderSets] : [],
    })
    if ('folders' in patch && patch.folders !== undefined) {
      if (patch.folders && patch.folders.length) spec.folders = patch.folders
      else delete spec.folders
    }
    if ('folderSets' in patch && patch.folderSets !== undefined) {
      if (patch.folderSets && patch.folderSets.length) spec.folderSets = patch.folderSets
      else delete spec.folderSets
    }
    await this.kube.update(ref, { ...current, spec })
  }
  // snapshot fetches an atomic session snapshot (the newest `limit` items when
  // neither `after` nor `before` is set, or cursor-paged in ascending order).
  snapshot = async (agent: string, input: { sessionID: string; after?: number; before?: number; limit?: number }, signal?: AbortSignal): Promise<SessionSnapshot> => {
    let limit = input.limit
    let halved = false
    for (;;) {
      try {
        const req = limit !== undefined ? { ...input, limit } : input
        const res = await this.chat<Partial<SessionSnapshot>>(agent, 'item-list', req, signal)
        const items = res?.items ?? []
        const hasEarlier = typeof res?.hasEarlier === 'boolean' ? res.hasEarlier : undefined
        const truncated = typeof res?.truncated === 'boolean' ? res.truncated : undefined
        const snap: SessionSnapshot = {
          session: res?.session,
          items,
          turns: res?.turns ?? [],
          requests: res?.requests ?? [],
          events: res?.events ?? [],
          eventSeq: typeof res?.eventSeq === 'number' ? res.eventSeq : 0,
          ...(hasEarlier !== undefined ? { hasEarlier } : {}),
          ...(truncated !== undefined ? { truncated } : {}),
        }
        if (
          halved
          && hasEarlier === undefined
          && !input.after
          && items.length >= (limit ?? 0)
          && (items[0]?.seq ?? 0) > 1
        ) {
          return { ...snap, hasEarlier: true, truncated: true }
        }
        return snap
      } catch (err) {
        if (err instanceof ApiError && err.code === 'result_limit' && !signal?.aborted) {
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
  }
  turn = async (agent: string, input: { sessionID: string; content: string; clientRequestID?: string; attachments?: string[]; skills?: string[]; data?: Record<string, unknown> }): Promise<{ turn: Turn; item?: Item }> => {
    const { skills, data, ...rest } = input
    const mergedData = skills?.length ? { ...data, skills } : data
    return await this.chat<{ turn: Turn; item?: Item }>(agent, 'turn', mergedData ? { ...rest, data: mergedData } : rest)
  }
  steer = async (agent: string, input: { sessionID: string; content: string; turnID?: string; clientRequestID?: string }) =>
    (await this.chat<{ item: Item }>(agent, 'steer', input)).item
  interrupt = async (agent: string, input: { sessionID: string; turnID?: string }) =>
    (await this.chat<{ turn: Turn }>(agent, 'interrupt', input)).turn
  respond = async (agent: string, input: { sessionID: string; requestID: string; approved?: boolean; optionID?: string; answer?: string; note?: string }) =>
    (await this.chat<{ request: Request }>(agent, 'respond', input)).request
  turnStatus = (agent: string, input: { sessionID: string; turnID?: string }) =>
    this.chat<{ turn: Turn; requests: Request[] }>(agent, 'turn-status', input)
  presenceStreamUrl = (agent: string): string =>
    this.kube.verbPath(R.agents, agent, 'presence-stream')
  presenceUrl = (agent: string): string =>
    this.kube.verbPath(R.agents, agent, 'presence')

  // events streams the session's journal after afterSequence until the
  // stream ends or signal aborts. Each frame carries the event's sequence as
  // its id.
  async *events(agent: string, sessionID: string, afterSequence: number, signal: AbortSignal, onOpen?: () => void): AsyncGenerator<SessionEvent> {
    const path = this.kube.verbPath(R.agents, agent, 'events', { query: { sessionID, afterSequence: afterSequence > 0 ? afterSequence : undefined } })
    const response = await this.ctx.fetch(path, { method: 'GET', headers: { Accept: 'text/event-stream' }, signal })
    if (!response.ok) throw await failure(response)
    if (!response.body) throw new ApiError(response.status, 'the events stream has no body')
    onOpen?.()
    for await (const frame of readSSE(response.body, signal)) {
      if (!frame.data) continue
      let event: SessionEvent
      try {
        event = JSON.parse(frame.data) as SessionEvent
      } catch {
        continue
      }
      if (typeof event.seq !== 'number' && frame.id) event.seq = Number(frame.id)
      if (!event.type && frame.event) event.type = frame.event
      yield event
    }
  }

  // ---- identity ---------------------------------------------------------------
  //
  // The use of a Model or a ToolConnection is granted the ai add-on's way
  // (access.ts): the object's shared role and binding, the agent's
  // ServiceAccount added to or removed from the binding, as the signed-in
  // user, so kcp's escalation check applies. The machine a harness agent runs
  // on is the agent's own binding, owned by the Agent so it goes with it.
  // The workspace-access and workspace-tools roles are the add-on's to bind,
  // off spec.workspacePermissions.

  // agentAccess is what the agent's ServiceAccount holds now, read from the
  // workspace's ClusterRoles and ClusterRoleBindings.
  agentAccess = async (agent: Agent): Promise<AgentAccess> => {
    const sa = agent.status?.serviceAccount
    const saName = sa?.name
      || (agent.metadata.uid ? await agentServiceAccountName(agent.metadata.name, agent.metadata.uid) : '')
    const [roles, bindings] = await Promise.all([
      this.kube.listAll(R.clusterroles) as unknown as Promise<ClusterRole[]>,
      this.kube.listAll(R.clusterrolebindings) as unknown as Promise<ClusterRoleBinding[]>,
    ])
    const subject = saName ? serviceAccountSubject(sa?.namespace || 'default', saName) : null
    const held = (list: Grant[]) => subject ? list.filter(grant => sameSubject(grant.subject, subject)) : []
    const uses: UseGrant[] = [
      ...agentModels(agent).map(name => ({ resource: 'models' as const, name, grants: held(grantsFor(roles, bindings, 'models', name)) })),
      ...agentToolConnections(agent).map(name => ({ resource: 'toolconnections' as const, name, grants: held(grantsFor(roles, bindings, 'toolconnections', name)) })),
    ]
    const bound = (name: string) => !!subject && bindings.some(binding => binding.metadata.name === name && (binding.subjects ?? []).some(item => sameSubject(item, subject)))
    // The add-on's own role for the agent (labelled railgrid.ai/owner) grants
    // its machine too: shown as managed, never revoked.
    const edgeRef = agent.spec.runtime?.type === 'Harness' ? agent.spec.runtime.harness?.edgeRef : undefined
    const edgeName = edgeRef?.name || ''
    const edgeResource = EDGE_RESOURCES[isEdgeKind(edgeRef?.kind) ? edgeRef.kind : LINUX_SERVER]
    const ownedEdgeRoles = new Map(roles
      .filter(role => role.metadata.labels?.[OWNER_LABEL] && (role.rules ?? []).some(rule =>
        rule.apiGroups?.includes(EDGES_GROUP) && rule.resources?.includes(edgeResource) && (!rule.resourceNames?.length || rule.resourceNames.includes(edgeName))))
      .map(role => [role.metadata.name, role.metadata.labels![OWNER_LABEL]]))
    const edgeManagedBy = !subject || !edgeName ? '' : bindings.find(binding => binding.roleRef.kind === 'ClusterRole' && ownedEdgeRoles.has(binding.roleRef.name) &&
      binding.metadata.labels?.[OWNER_LABEL] === ownedEdgeRoles.get(binding.roleRef.name) && (binding.subjects ?? []).some(item => sameSubject(item, subject)))?.metadata.labels?.[OWNER_LABEL] ?? ''
    const findRoleBindings = (roleName: string, preferredName: string): string[] => {
      if (!subject) return []
      const matching = bindings.filter(binding =>
        binding.roleRef.kind === 'ClusterRole' &&
        binding.roleRef.name === roleName &&
        (binding.subjects ?? []).some(item => sameSubject(item, subject)),
      )
      const names = matching.map(b => b.metadata.name)
      if (!preferredName) return names
      return names.sort((a, b) => (a === preferredName ? -1 : b === preferredName ? 1 : 0))
    }
    // The workspace roles spec.workspacePermissions asks for are the add-on's
    // own bindings (labelled with its owner label); a binding a person made
    // is theirs, and does not say whether the spec is in force.
    const addonBound = (roleName: string): boolean => bindings.some(binding =>
      Boolean(binding.metadata.labels?.[OWNER_LABEL]) &&
      binding.roleRef.kind === 'ClusterRole' &&
      binding.roleRef.name === roleName &&
      Boolean(subject) && (binding.subjects ?? []).some(item => sameSubject(item, subject!)))
    const appBuilderBindings = findRoleBindings(APP_BUILDER_ROLE, agentAppBuilderGrantName(agent.metadata.name))
    return {
      uses,
      edge: bound(agentEdgeGrantName(agent.metadata.name)),
      edgeManagedBy,
      workspaceAccess: addonBound(WORKSPACE_ACCESS_ROLE),
      workspaceTools: addonBound(WORKSPACE_TOOLS_ROLE),
      appBuilder: appBuilderBindings.length > 0,
      appBuilderBindings,
    }
  }

  grantWorkspaceRole = async (agent: Agent, role: WorkspaceRoleName): Promise<void> => {
    const saNamespace = agent.status?.serviceAccount?.namespace || 'default'
    const saName = agent.status?.serviceAccount?.name
      || (agent.metadata.uid ? await agentServiceAccountName(agent.metadata.name, agent.metadata.uid) : '')
    if (!saName) throw new Error('The agent has no ServiceAccount yet: wait for IdentityReady.')
    const subject = serviceAccountSubject(saNamespace, saName)
    const name = agentWorkspaceRoleGrantName(agent.metadata.name, role)
    const owner = agent.metadata.uid
      ? [{ apiVersion: `${GROUP}/${VERSION}`, kind: 'Agent', name: agent.metadata.name, uid: agent.metadata.uid }]
      : undefined
    const agentLabel = agent.metadata.name.slice(0, 63).replace(/[-_.]+$/, '')
    const labels = agentLabel ? { [RUN_AGENT_LABEL]: agentLabel } : undefined
    await this.kube.apply(R.clusterrolebindings, {
      apiVersion: 'rbac.authorization.k8s.io/v1',
      kind: 'ClusterRoleBinding',
      metadata: {
        name,
        ...(labels ? { labels } : {}),
        ...(owner ? { ownerReferences: owner } : {}),
      },
      roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: role },
      subjects: [subject],
    } as never, { force: true })
  }

  revokeWorkspaceRole = async (agent: Agent, role: WorkspaceRoleName, bindingNames?: string | string[]): Promise<void> => {
    const saNamespace = agent.status?.serviceAccount?.namespace || 'default'
    const saName = agent.status?.serviceAccount?.name
      || (agent.metadata.uid ? await agentServiceAccountName(agent.metadata.name, agent.metadata.uid) : '')
    const ownName = agentWorkspaceRoleGrantName(agent.metadata.name, role)
    const rawTargets = Array.isArray(bindingNames)
      ? bindingNames
      : bindingNames
        ? [bindingNames]
        : [ownName]
    const targets = Array.from(new Set(rawTargets.filter(Boolean)))
    if (!targets.length) targets.push(ownName)
    if (!saName) {
      await this.kube.delete(R.clusterrolebindings, ownName).catch(e => { if (!isKubeNotFound(e)) throw e })
      return
    }
    const subject = serviceAccountSubject(saNamespace, saName)
    for (const targetName of targets) {
      let current: ClusterRoleBinding
      try {
        current = await this.kube.get(R.clusterrolebindings, targetName) as unknown as ClusterRoleBinding
      } catch (e) {
        if (isKubeNotFound(e)) continue
        throw e
      }
      const subjects = withoutSubject(current.subjects, subject)
      if (targetName === ownName && !subjects.length) {
        await this.kube.delete(R.clusterrolebindings, targetName, current.metadata.resourceVersion
          ? { preconditions: { resourceVersion: current.metadata.resourceVersion } }
          : {}).catch(e => { if (!isKubeNotFound(e)) throw e })
        continue
      }
      if (subjects.length === (current.subjects ?? []).length) continue
      await this.kube.update(R.clusterrolebindings, {
        ...current,
        apiVersion: 'rbac.authorization.k8s.io/v1',
        kind: 'ClusterRoleBinding',
        subjects,
      } as never)
    }
  }

  // grantUse lets subject use resource/name: the object's role, created if
  // missing, and the subject added to its binding (the ai add-on's grantUse).
  grantUse = async (resource: UseResource, name: string, subject: Subject): Promise<void> => {
    const grantName = useGrantName(resource, name)
    try {
      await this.kube.get(R.clusterroles, grantName)
    } catch (e) {
      if (!isKubeNotFound(e)) throw e
      await this.kube.create(R.clusterroles, useRole(resource, name) as never)
    }
    let current: ClusterRoleBinding | null = null
    try {
      current = await this.kube.get(R.clusterrolebindings, grantName) as unknown as ClusterRoleBinding
    } catch (e) {
      if (!isKubeNotFound(e)) throw e
    }
    if (!current) {
      await this.kube.create(R.clusterrolebindings, {
        apiVersion: 'rbac.authorization.k8s.io/v1', kind: 'ClusterRoleBinding',
        metadata: { name: grantName, labels: { [USE_GRANT_LABEL]: 'true' } },
        roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: grantName },
        subjects: [subject],
      } as never)
      return
    }
    if ((current.subjects ?? []).some(item => sameSubject(item, subject))) return
    await this.kube.update(R.clusterrolebindings, { ...current, apiVersion: 'rbac.authorization.k8s.io/v1', kind: 'ClusterRoleBinding', subjects: withSubject(current.subjects, subject) } as never)
  }

  // revokeUse removes subject from binding. The shared binding and role go
  // when nobody is left on them (the ai add-on's revokeUse).
  revokeUse = async (resource: UseResource, name: string, bindingName: string, subject: Subject): Promise<void> => {
    const current = await this.kube.get(R.clusterrolebindings, bindingName) as unknown as ClusterRoleBinding
    const subjects = withoutSubject(current.subjects, subject)
    const managed = bindingName === useGrantName(resource, name)
    if (managed && !subjects.length) {
      await this.kube.delete(R.clusterrolebindings, bindingName, { preconditions: { resourceVersion: current.metadata.resourceVersion } })
      await this.kube.delete(R.clusterroles, bindingName).catch(e => { if (!isKubeNotFound(e)) throw e })
      return
    }
    await this.kube.update(R.clusterrolebindings, { ...current, apiVersion: 'rbac.authorization.k8s.io/v1', kind: 'ClusterRoleBinding', subjects } as never)
  }

  // grantAccess grants what the agent's spec needs: the use of each of its
  // Models and ToolConnections, and its machine for a harness agent.
  grantAccess = async (agent: Agent, grant: AccessGrant): Promise<string[]> => {
    const sa = agent.status?.serviceAccount
    if (!sa?.name) throw new Error('The agent has no ServiceAccount yet: wait for IdentityReady.')
    const subject = serviceAccountSubject(sa.namespace || 'default', sa.name)
    const written: string[] = []
    for (const model of grant.models) {
      await this.grantUse('models', model, subject)
      written.push(useGrantName('models', model))
    }
    for (const connection of grant.toolConnections) {
      await this.grantUse('toolconnections', connection, subject)
      written.push(useGrantName('toolconnections', connection))
    }
    const owner = agent.metadata.uid
      ? [{ apiVersion: `${GROUP}/${VERSION}`, kind: 'Agent', name: agent.metadata.name, uid: agent.metadata.uid }]
      : undefined
    const labels = { [RUN_AGENT_LABEL]: agent.metadata.name.slice(0, 63) }
    if (grant.edge) {
      const edge = edgeRefOf(grant.edge)
      const name = agentEdgeGrantName(agent.metadata.name)
      await this.kube.apply(R.clusterroles, {
        apiVersion: 'rbac.authorization.k8s.io/v1', kind: 'ClusterRole',
        metadata: { name, labels, ownerReferences: owner },
        rules: [
          { apiGroups: [EDGES_GROUP], resources: [EDGE_RESOURCES[edge.kind]], verbs: ['get'], resourceNames: [edge.name] },
          { apiGroups: [EDGES_GROUP], resources: [`${EDGE_RESOURCES[edge.kind]}/harness`], verbs: ['get', 'create', 'update'], resourceNames: [edge.name] },
        ],
      } as never, { force: true })
      await this.kube.apply(R.clusterrolebindings, {
        apiVersion: 'rbac.authorization.k8s.io/v1', kind: 'ClusterRoleBinding',
        metadata: { name, labels, ownerReferences: owner },
        roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name },
        subjects: [subject],
      } as never, { force: true })
      written.push(name)
    }
    return written
  }

  // revokeEdge removes the agent's own binding to its machine.
  revokeEdge = async (agent: string): Promise<void> => {
    const name = agentEdgeGrantName(agent)
    await this.kube.delete(R.clusterrolebindings, name).catch(e => { if (!isKubeNotFound(e)) throw e })
    await this.kube.delete(R.clusterroles, name).catch(e => { if (!isKubeNotFound(e)) throw e })
  }

  // listSubagentChildren lists delegated subagent child sessions linked to a parent session.
  listSubagentChildren = async (agent: string, parentSessionId: string, groupId?: string): Promise<SubagentChildEntry[]> => {
    const params = new URLSearchParams({ parentSessionId })
    if (groupId?.trim()) params.set('groupId', groupId.trim())
    const path = `${kubeResourcePath(this.cluster, R.agents, { name: agent })}/child-list?${params.toString()}`
    const res = await this.ctx.fetch(path, { method: 'GET' })
    if (!res.ok) throw await failure(res)
    const body = await res.json() as { items?: SubagentChildEntry[] }
    return Array.isArray(body.items) ? body.items : []
  }

  // listSessionPullRequests fetches server-tracked pull requests for a session.
  listSessionPullRequests = async (agent: string, sessionID: string, signal?: AbortSignal): Promise<TrackedPullRequest[]> => {
    const path = this.kube.verbPath(R.agents, agent, 'pull-requests', { query: { sessionId: sessionID } })
    const response = await this.ctx.fetch(path, { method: 'GET', headers: { Accept: 'application/json' }, signal })
    if (!response.ok) throw await failure(response)
    const payload = (await response.json()) as { items?: TrackedPullRequest[]; canDismiss?: boolean }
    const items = Array.isArray(payload.items) ? payload.items : []
    if (payload.canDismiss === false) {
      return items.map(item => ({ ...item, dismissible: false }))
    }
    return items
  }

  // dismissSessionPullRequest records a tombstone hiding a pull request from a session.
  dismissSessionPullRequest = async (agent: string, sessionID: string, key: string): Promise<void> => {
    const path = this.kube.verbPath(R.agents, agent, 'pull-requests', { query: { sessionId: sessionID, key } })
    const response = await this.ctx.fetch(path, { method: 'DELETE', headers: { Accept: 'application/json' } })
    if (!response.ok) throw await failure(response)
  }

  // callVerbTarget invokes a generic RunVerbTarget on any bound add-on.
  callVerbTarget = async (target: RunVerbTarget): Promise<unknown> => {
    const path = buildVerbTargetPath(this.cluster, target)
    const res = await this.ctx.fetch(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    })
    if (!res.ok) throw await failure(res)
    const text = await res.text()
    if (!text) return {}
    try {
      return JSON.parse(text)
    } catch {
      return { text }
    }
  }
}

const verbTargetGroupRe = /^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$/i
const verbTargetIdentRe = /^[a-z0-9][a-z0-9_-]*$/i
const verbTargetNameRe = /^[a-z0-9](?:[a-z0-9._-]*[a-z0-9])?$/i

function assertSafeSegment(value: string, label: string, pattern: RegExp): string {
  const trimmed = value.trim()
  if (!trimmed || trimmed === '.' || trimmed === '..' || trimmed.includes('..') || /[/\\?#%\s]/.test(trimmed) || !pattern.test(trimmed)) {
    throw new Error(`Invalid action target ${label}.`)
  }
  return trimmed
}

export function buildVerbTargetPath(cluster: string, target: RunVerbTarget): string {
  const group = assertSafeSegment(target.group ?? '', 'group', verbTargetGroupRe)
  const version = assertSafeSegment((target.version ?? '').trim() || 'v1alpha1', 'version', verbTargetIdentRe)
  const resource = assertSafeSegment(target.resource ?? '', 'resource', verbTargetIdentRe)
  const name = assertSafeSegment(target.name ?? '', 'name', verbTargetNameRe)
  const verb = assertSafeSegment(target.verb ?? '', 'verb', verbTargetIdentRe)
  return kubeVerbPath(cluster, { group, version, resource }, name, verb)
}

function runTime(run: Run): string {
  return run.status?.startedAt || run.metadata.creationTimestamp || ''
}

// aiPageHref is the console address of one of the ai add-on's pages (its
// models, skills, tools), as the console resolves it (ctx.hrefFor: the add-on
// catalog when the workspace has not bound ai). A plain click on it goes
// through the console's router (followAddonLink).
export function aiPageHref(ctx: RailgridContext | null | undefined, subPath = ''): string {
  return addonTargetHref(ctx, { addon: 'ai', path: subPath.replace(/^\/+/, '') }) ?? ''
}

export function edgesPageHref(ctx: RailgridContext | null | undefined, subPath = ''): string {
  return addonTargetHref(ctx, { addon: 'edges', path: subPath.replace(/^\/+/, '') }) ?? ''
}

export function codePageHref(ctx: RailgridContext | null | undefined, subPath = ''): string {
  return addonTargetHref(ctx, { addon: 'code', path: subPath.replace(/^\/+/, '') }) ?? ''
}

// followAddonLink takes over a plain click on a link to another add-on's
// page, so the console goes there without reloading.
export function followAddonLink(ctx: RailgridContext | null | undefined, addon: string, subPath: string, event: MouseEvent): void {
  followAddonTarget(ctx, { addon, path: subPath.replace(/^\/+/, '') }, event)
}

export interface EdgeSessionMeta {
  harness?: string
  configOptions: ConfigOption[]
  availableCommands: AvailableCommand[]
}

// The detail address of a channel credential's Secret: one per Channel.
export function channelSecretName(channel: string): string {
  return `channel-${channel}`.slice(0, 253)
}
