// The ai add-on's client: every read and write is a plain Kubernetes request
// to the workspace, /clusters/<cluster>/apis/…, through the console's fetch,
// which acts as the signed-in user. The one verb, modelproviders/<name>/test,
// is a POST on the same path grammar.

import { providerTypeForHarness } from '@portal/agentkit/modelBrand'
import { createKubeClient, isKubeAlreadyExists, isKubeConflict, isKubeError, isKubeForbidden, isKubeNotFound, isKubeResourceUnavailable, type KubeClient, type KubeObject, type KubeResourceRef, type ProviderFetch } from '@portal/portalkit/kube'
import type { WatchTarget } from '@portal/portalkit/watch'
import { skillCatalogPath } from '@portal/addons/addonFetch'
import { createAddonTracker } from '@portal/portalkit/telemetry'
import { nextOverrides, readOverrides, skillCatalog, skillDetail, type SkillCatalog, type SkillDetail, type SkillOverride, type SkillView, withOverrides } from './skill-catalog'
import { grantsFor, useGrantName, useRole, withSubject, withoutSubject, USE_GRANT_LABEL, type ClusterRole, type ClusterRoleBinding, type Grant, type Subject, type UseResource } from './access'
import {
  isHarness,
  type ConditionInfo,
  type EdgeHarnessCatalog,
  type HarnessModelCatalogEntry,
  type Model,
  type ModelPrice,
  type ModelProvider,
  type ModelWire,
  type OAuthDiscoverResult,
  type OAuthStatusResult,
  type ProbeResult,
  type ProviderAuthMode,
  type ProviderType,
  type ProviderUsage,
  type Readiness,
  type Skill,
  type SkillResource,
  type ToolConnection,
  type ToolConnectionAuthMode,
  type ToolConnectionAuthSpec,
  type ToolConnectionHeader,
  type ToolConnectionOAuthAuth,
  type ToolConnectionType,
} from './types'

export type ToolConnectionAuthPatch =
  | ToolConnectionAuthSpec
  | {
    mode: ToolConnectionAuthMode
    oauth?: Omit<ToolConnectionOAuthAuth, 'clientID'> & { clientID?: string | null }
  }

const GROUP = 'ai.railgrid.ai'
const VERSION = 'v1alpha1'
const API_VERSION = `${GROUP}/${VERSION}`
// Every Secret the add-on reads is in this namespace, and carries this label:
// the add-on's claim on Secrets reaches only those.
const SECRET_NAMESPACE = 'default'
const OWNER_LABEL = 'railgrid.ai/owner'
const OWNER = 'ai'
const TOOL_CONNECTION_LABEL = 'ai.railgrid.ai/toolconnection'

// Kubernetes label values are capped at 63 characters while ToolConnection
// names may be longer. Omit the label above 63 characters so Secret writes do
// not fail; ownerReferences still identifies the owning ToolConnection.
function toolConnectionLabels(name: string): Record<string, string> {
  return name.length <= 63 ? { [TOOL_CONNECTION_LABEL]: name } : {}
}

const ref = (resource: string): KubeResourceRef => ({ group: GROUP, version: VERSION, resource })
const PROVIDERS = ref('modelproviders')
const MODELS = ref('models')
const SKILLS = ref('skills')
const SKILL_SETTINGS = ref('skillsettings')
// SKILL_SETTINGS_NAME names the workspace's one SkillSettings.
const SKILL_SETTINGS_NAME = 'default'
const ACCESS_REVIEWS: KubeResourceRef = { group: 'authorization.k8s.io', version: 'v1', resource: 'selfsubjectaccessreviews' }
const TOOL_CONNECTIONS = ref('toolconnections')
const SECRETS: KubeResourceRef = { group: '', version: 'v1', resource: 'secrets', namespaced: true }
const SERVICE_ACCOUNTS: KubeResourceRef = { group: '', version: 'v1', resource: 'serviceaccounts', namespaced: true }
const CLUSTER_ROLES: KubeResourceRef = { group: 'rbac.authorization.k8s.io', version: 'v1', resource: 'clusterroles' }
const CLUSTER_ROLE_BINDINGS: KubeResourceRef = { group: 'rbac.authorization.k8s.io', version: 'v1', resource: 'clusterrolebindings' }
const LINUX_SERVERS: KubeResourceRef = { group: 'edges.railgrid.ai', version: 'v1alpha1', resource: 'linuxservers' }
const MACOS_SERVERS: KubeResourceRef = { group: 'edges.railgrid.ai', version: 'v1alpha1', resource: 'macosservers' }
const WINDOWS_SERVERS: KubeResourceRef = { group: 'edges.railgrid.ai', version: 'v1alpha1', resource: 'windowsservers' }

let client: KubeClient | null = null
// verbFetch is the console's fetch, kept for the verb, whose body is the
// verb's own envelope rather than a Kubernetes object.
let verbFetch: ProviderFetch | null = null
let base: string | null = null
const telemetry = createAddonTracker()

// setContext points the client at the workspace the console shows.
export function setContext(
  fetch: ProviderFetch | undefined,
  cluster: string | undefined,
  track?: (name: string, props?: Record<string, string>) => void,
): void {
  client = fetch && cluster ? createKubeClient({ fetch, cluster, fieldManager: 'addon-ai' }) : null
  verbFetch = fetch && cluster ? fetch : null
  telemetry.set(track)
}

export const trackEvent = telemetry.track

export function currentCluster(): string | null {
  return client?.cluster ?? null
}

// WatchedKind is a collection a page can follow by watch (useRead).
export type WatchedKind = 'modelproviders' | 'models' | 'skills' | 'skillsettings' | 'toolconnections' | 'clusterroles' | 'clusterrolebindings' | 'workloadidentities'

// watchSource is what useRead watches for kinds: the console's fetch and the
// workspace's collections, the same ones the reads list.
export function watchSource(kinds: WatchedKind[]): { fetch: ProviderFetch; targets: WatchTarget[] } | null {
  if (!verbFetch || !client) return null
  const cluster = client.cluster
  const target = (kind: WatchedKind): WatchTarget => {
    switch (kind) {
      case 'modelproviders': return { cluster, ref: PROVIDERS }
      case 'models': return { cluster, ref: MODELS }
      case 'skills': return { cluster, ref: SKILLS }
      case 'skillsettings': return { cluster, ref: SKILL_SETTINGS }
      case 'toolconnections': return { cluster, ref: TOOL_CONNECTIONS }
      case 'clusterroles': return { cluster, ref: CLUSTER_ROLES }
      case 'clusterrolebindings': return { cluster, ref: CLUSTER_ROLE_BINDINGS }
      case 'workloadidentities': return { cluster, ref: SERVICE_ACCOUNTS, namespace: SECRET_NAMESPACE, labelSelector: OWNER_LABEL }
    }
  }
  return { fetch: verbFetch, targets: kinds.map(target) }
}

// setBasePath remembers the console's page for this add-on (ctx.basePath).
export function setBasePath(path: string | undefined): void {
  base = path || null
}

export function basePath(): string | null {
  return base
}

function kube(): KubeClient {
  if (!client) throw new Error('the console has not said which workspace this is yet')
  return client
}

// errorMessage is what a failure says, for a person.
export function errorMessage(e: unknown): string {
  if (isKubeError(e)) return e.body?.message || e.message
  return e instanceof Error ? e.message : String(e)
}

interface Raw extends KubeObject {
  spec?: Record<string, any>
  status?: { observedGeneration?: number; conditions?: ConditionInfo[] } & Record<string, any>
}

function meta(raw: Raw) {
  return {
    name: raw.metadata!.name!,
    uid: raw.metadata?.uid,
    resourceVersion: raw.metadata?.resourceVersion,
    generation: raw.metadata?.generation,
    observedGeneration: raw.status?.observedGeneration,
    creationTimestamp: raw.metadata?.creationTimestamp,
    conditions: raw.status?.conditions ?? [],
  }
}

// readiness is the Ready condition for the current spec; one written for an
// older generation says nothing yet.
function readiness(raw: Raw): Readiness {
  const ready = (raw.status?.conditions ?? []).find(c => c.type === 'Ready')
  const generation = raw.metadata?.generation
  const observed = raw.status?.observedGeneration
  if (!ready || (generation !== undefined && observed !== generation)) return {}
  return { ready: ready.status === 'True', reason: ready.reason, message: ready.message }
}

export const DEFAULT_BASE_URL: Partial<Record<ProviderType, string>> = {
  openai: 'https://api.openai.com/v1',
  anthropic: 'https://api.anthropic.com/v1',
  google: 'https://generativelanguage.googleapis.com',
}

// defaultSecretKey is the Secret entry a chat provider reads when its
// secretRef names none.
export function defaultSecretKey(_type: string): string {
  return 'apiKey'
}

function provider(raw: Raw): ModelProvider {
  const spec = raw.spec ?? {}
  const type = spec.type as ProviderType
  const authMode = spec.authMode === 'host' ? 'host' : spec.authMode === 'secret' ? 'secret' : undefined
  const host = authMode === 'host'
  return {
    ...meta(raw),
    ...readiness(raw),
    type,
    authMode,
    baseURL: spec.baseURL,
    endpoint: spec.baseURL || DEFAULT_BASE_URL[type] || '',
    secretName: host ? '' : (spec.secretRef?.name ?? ''),
    secretKey: host ? '' : (spec.secretRef?.key || defaultSecretKey(type)),
    models: raw.status?.models ?? [],
    lastProbeTime: raw.status?.lastProbeTime,
  }
}

function model(raw: Raw): Model {
  const spec = raw.spec ?? {}
  const def = (raw.status?.conditions ?? []).find(c => c.type === 'Default')
  return {
    ...meta(raw),
    ...readiness(raw),
    provider: spec.providerRef?.name ?? '',
    model: spec.model ?? '',
    displayName: spec.displayName || undefined,
    reasoningEffort: spec.reasoningEffort || undefined,
    markedDefault: !!spec.default,
    isDefault: def?.status === 'True',
    defaultMessage: def?.status === 'False' ? def.message : undefined,
    wire: spec.wire || undefined,
    contextWindow: spec.contextWindow || undefined,
    maxOutputTokens: spec.maxOutputTokens || undefined,
    price: spec.price || undefined,
  }
}

function skill(raw: Raw): Skill {
  return { name: raw.metadata!.name!, uid: raw.metadata?.uid, resourceVersion: raw.metadata?.resourceVersion, document: raw.spec?.document ?? '', resources: raw.spec?.resources ?? [] }
}

function toolConnection(raw: Raw): ToolConnection {
  const spec = raw.spec ?? {}
  const auth: ToolConnectionAuthSpec = spec.auth ?? { mode: 'none' }
  const secretKey = auth.mode === 'bearer' ? (auth.bearer?.secretKey || 'token') : undefined
  return {
    ...meta(raw),
    ...readiness(raw),
    type: spec.type,
    displayName: spec.displayName || undefined,
    url: spec.url || undefined,
    auth,
    headers: Array.isArray(spec.headers) ? spec.headers : undefined,
    secretName: spec.secretRef?.name,
    secretKey,
    oauthAuthorized: raw.status?.oauthAuthorized,
    authorizedUsers: raw.status?.authorizedUsers,
    tokenExpiresAt: raw.status?.tokenExpiresAt || undefined,
  }
}

// writeSecret writes the Secret holding a credential, labelled so the add-on
// can read it and owned by the object naming it, so it goes with that object.
// It replaces the whole Secret: a rotated key leaves no stale entry behind.
async function writeSecret(name: string, owner: Raw, kind: string, data: Record<string, string>): Promise<void> {
  await kube().apply(SECRETS, {
    apiVersion: 'v1',
    kind: 'Secret',
    metadata: {
      name,
      namespace: SECRET_NAMESPACE,
      labels: { [OWNER_LABEL]: OWNER },
      ownerReferences: [{ apiVersion: API_VERSION, kind, name: owner.metadata!.name!, uid: owner.metadata!.uid! }],
    },
    type: 'Opaque',
    stringData: data,
  } as KubeObject, { namespace: SECRET_NAMESPACE, force: true })
}

// mergeSecret updates or creates a Secret without dropping unrelated keys
// (such as stored OAuth access/refresh tokens when updating custom headers).
async function mergeSecret(
  name: string,
  owner: Raw,
  kind: string,
  data: Record<string, string>,
  extraLabels: Record<string, string> = {},
): Promise<void> {
  const labels = { [OWNER_LABEL]: OWNER, ...extraLabels }
  try {
    await kube().patch(SECRETS, name, { metadata: { labels }, stringData: data }, { namespace: SECRET_NAMESPACE, type: 'merge' })
  } catch (e) {
    if (!isKubeNotFound(e)) throw e
    await kube().create(SECRETS, {
      apiVersion: 'v1',
      kind: 'Secret',
      metadata: {
        name,
        namespace: SECRET_NAMESPACE,
        labels,
        ownerReferences: [{ apiVersion: API_VERSION, kind, name: owner.metadata!.name!, uid: owner.metadata!.uid! }],
      },
      type: 'Opaque',
      stringData: data,
    } as KubeObject, { namespace: SECRET_NAMESPACE })
  }
}

// ---- providers ------------------------------------------------------------

export interface ProviderDraft {
  type: ProviderType
  authMode?: ProviderAuthMode
  baseURL?: string
  // secretKey is the Secret entry for chat providers (defaults to apiKey).
  secretKey?: string
  credential?: string
}

export interface ModelSettings {
  displayName?: string
  reasoningEffort?: string
  default?: boolean
  wire?: ModelWire | ''
  contextWindow?: number
  maxOutputTokens?: number
  price?: ModelPrice
}

function modelSpec(settings: ModelSettings): Record<string, unknown> {
  const spec: Record<string, unknown> = {}
  if (settings.displayName) spec.displayName = settings.displayName
  if (settings.reasoningEffort) spec.reasoningEffort = settings.reasoningEffort
  if (settings.default) spec.default = true
  if (settings.wire) spec.wire = settings.wire
  if (settings.contextWindow) spec.contextWindow = settings.contextWindow
  if (settings.maxOutputTokens) spec.maxOutputTokens = settings.maxOutputTokens
  const price: Record<string, string> = {}
  if (settings.price?.inputPerMillion) price.inputPerMillion = settings.price.inputPerMillion
  if (settings.price?.outputPerMillion) price.outputPerMillion = settings.price.outputPerMillion
  if (Object.keys(price).length) spec.price = price
  return spec
}

const EFFORT_ORDER = ['minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra']

function mergeEfforts(existing: string[] | undefined, incoming: string[] | undefined): string[] | undefined {
  const combined = [...(existing ?? []), ...(incoming ?? [])].map(e => e.trim()).filter(Boolean)
  if (!combined.length) return undefined
  const seen = new Set(combined)
  const sorted: string[] = []
  for (const level of EFFORT_ORDER) {
    if (seen.has(level)) {
      sorted.push(level)
      seen.delete(level)
    }
  }
  for (const extra of seen) sorted.push(extra)
  return sorted
}

export function collectEdgeHarnessCatalog(edges: ReadonlyArray<{ status?: Record<string, any> }>): EdgeHarnessCatalog {
  const byProvider: Record<string, Map<string, HarnessModelCatalogEntry>> = {}
  const settlingProviders = new Set<string>()
  for (const edge of edges) {
    const harnesses = Array.isArray(edge.status?.harnesses) ? edge.status.harnesses : []
    for (const h of harnesses as Array<{ name?: string; enabled?: boolean; ready?: boolean; hostAuth?: string; models?: HarnessModelCatalogEntry[] }>) {
      if (!h?.name) continue
      const providerType = providerTypeForHarness(h.name)
      if (!providerType) continue
      if (h.enabled && (h.hostAuth === 'login_required' || !h.ready)) {
        settlingProviders.add(providerType)
      }
      if (!h.ready || !Array.isArray(h.models)) continue
      const map = byProvider[providerType] ?? (byProvider[providerType] = new Map())
      for (const m of h.models) {
        const id = (m?.id ?? '').trim()
        if (!id) continue
        const prev = map.get(id)
        const displayName = m.displayName?.trim() || prev?.displayName
        const defaultReasoningEffort = m.defaultReasoningEffort?.trim() || prev?.defaultReasoningEffort
        const reasoningEfforts = mergeEfforts(prev?.reasoningEfforts, Array.isArray(m.reasoningEfforts) ? m.reasoningEfforts : undefined)
        map.set(id, {
          id,
          ...(displayName ? { displayName } : {}),
          ...(reasoningEfforts?.length ? { reasoningEfforts } : {}),
          ...(defaultReasoningEffort ? { defaultReasoningEffort } : {}),
        })
      }
    }
  }
  const models: Record<string, HarnessModelCatalogEntry[]> = {}
  for (const [providerType, map] of Object.entries(byProvider)) {
    models[providerType] = Array.from(map.values())
  }
  return {
    models,
    settlingProviders: Array.from(settlingProviders),
  }
}

export interface EdgeHarnessSummary {
  totalEdges: number
  byProvider: Record<string, { readyEdges: string[]; loginRequiredEdges: string[]; notReadyEdges: string[] }>
}

export function summarizeEdgeHarnesses(edges: ReadonlyArray<{ metadata?: { name?: string }; status?: Record<string, any> }>): EdgeHarnessSummary {
  const byProvider = new Map<string, { ready: Set<string>; loginRequired: Set<string>; notReady: Set<string> }>()
  for (let index = 0; index < edges.length; index++) {
    const edge = edges[index]
    const edgeName = edge.metadata?.name?.trim() || `edge-${index + 1}`
    const harnesses = Array.isArray(edge.status?.harnesses) ? edge.status.harnesses : []
    for (const h of harnesses as Array<{ name?: string; enabled?: boolean; ready?: boolean; hostAuth?: string }>) {
      if (!h?.name) continue
      const providerType = providerTypeForHarness(h.name)
      if (!providerType) continue
      let entry = byProvider.get(providerType)
      if (!entry) {
        entry = { ready: new Set(), loginRequired: new Set(), notReady: new Set() }
        byProvider.set(providerType, entry)
      }
      if (h.ready === true && h.hostAuth !== 'login_required') {
        entry.ready.add(edgeName)
        entry.loginRequired.delete(edgeName)
        entry.notReady.delete(edgeName)
      } else if (h.hostAuth === 'login_required' && !entry.ready.has(edgeName)) {
        entry.loginRequired.add(edgeName)
        entry.notReady.delete(edgeName)
      } else if (h.enabled && !h.ready && !entry.ready.has(edgeName) && !entry.loginRequired.has(edgeName)) {
        entry.notReady.add(edgeName)
      }
    }
  }
  const summary: EdgeHarnessSummary['byProvider'] = {}
  for (const [providerType, entry] of byProvider.entries()) {
    summary[providerType] = {
      readyEdges: Array.from(entry.ready),
      loginRequiredEdges: Array.from(entry.loginRequired),
      notReadyEdges: Array.from(entry.notReady),
    }
  }
  return { totalEdges: edges.length, byProvider: summary }
}

export function collectEdgeHarnessModels(edges: ReadonlyArray<{ status?: Record<string, any> }>): Record<string, HarnessModelCatalogEntry[]> {
  return collectEdgeHarnessCatalog(edges).models
}

async function listEdgeServers(): Promise<Raw[]> {
  const [linux, mac, win] = await Promise.all([
    kube().listAll<Raw>(LINUX_SERVERS).catch(() => [] as Raw[]),
    kube().listAll<Raw>(MACOS_SERVERS).catch(() => [] as Raw[]),
    kube().listAll<Raw>(WINDOWS_SERVERS).catch(() => [] as Raw[]),
  ])
  return [...linux, ...mac, ...win]
}

export const api = {
  // ---- edge harness catalog -----------------------------------------------
  async listEdgeHarnessModels(): Promise<EdgeHarnessCatalog> {
    return collectEdgeHarnessCatalog(await listEdgeServers())
  },

  async listEdgeSummary(): Promise<EdgeHarnessSummary> {
    return summarizeEdgeHarnesses(await listEdgeServers())
  },

  // ---- providers ------------------------------------------------------------
  async listProviders(): Promise<ModelProvider[]> {
    return (await kube().listAll<Raw>(PROVIDERS)).map(provider)
  },
  async getProvider(name: string): Promise<ModelProvider> {
    return provider(await kube().get<Raw>(PROVIDERS, name))
  },
  // createProvider creates the ModelProvider, then the Secret it names, in
  // that order so the Secret can be owned by it.
  async createProvider(name: string, draft: ProviderDraft): Promise<ModelProvider> {
    if (isHarness(draft.type)) {
      const spec: Record<string, unknown> = { type: draft.type, authMode: 'host' }
      const created = await kube().create<Raw>(PROVIDERS, { apiVersion: API_VERSION, kind: 'ModelProvider', metadata: { name }, spec } as Raw)
      return provider(created)
    }
    const secretName = `${name}-key`
    const secretKey = draft.secretKey || defaultSecretKey(draft.type)
    const spec: Record<string, unknown> = { type: draft.type, secretRef: { name: secretName, key: secretKey } }
    if (draft.authMode) spec.authMode = draft.authMode
    if (draft.baseURL) spec.baseURL = draft.baseURL
    const created = await kube().create<Raw>(PROVIDERS, { apiVersion: API_VERSION, kind: 'ModelProvider', metadata: { name }, spec } as Raw)
    await writeSecret(secretName, created, 'ModelProvider', { [secretKey]: draft.credential ?? '' })
    return provider(created)
  },
  // updateProvider changes the endpoint and, with a credential, replaces the
  // key in the provider's Secret. The type stays: a different kind of key is
  // a different provider.
  async updateProvider(current: ModelProvider, change: { authMode?: ProviderAuthMode; baseURL?: string; secretKey?: string; credential?: string }): Promise<void> {
    if (isHarness(current.type)) {
      await kube().patch<Raw>(PROVIDERS, current.name, { spec: { baseURL: null, authMode: 'host', secretRef: null } })
      if (current.secretName) {
        try {
          const existing = await kube().get<Raw>(SECRETS, current.secretName, { namespace: SECRET_NAMESPACE })
          const owners = existing?.metadata?.ownerReferences ?? []
          const owned = owners.some(o => o.kind === 'ModelProvider' && o.name === current.name)
          if (owned) {
            await kube().delete(SECRETS, current.secretName, { namespace: SECRET_NAMESPACE })
          }
        } catch {
          // Secret cleanup is best-effort after the provider is already switched to host auth.
        }
      }
      return
    }
    const secretName = current.secretName || `${current.name}-key`
    const secretKey = change.secretKey || current.secretKey || defaultSecretKey(current.type)
    const spec: Record<string, unknown> = { baseURL: change.baseURL || null }
    if (change.authMode) spec.authMode = change.authMode
    if (secretKey !== current.secretKey || !current.secretName || change.authMode === 'secret') {
      spec.secretRef = { name: secretName, key: secretKey }
    }
    const updated = await kube().patch<Raw>(PROVIDERS, current.name, { spec })
    if (change.credential) {
      await writeSecret(secretName, updated, 'ModelProvider', { [secretKey]: change.credential })
    }
  },
  async deleteProvider(name: string): Promise<void> {
    await kube().delete(PROVIDERS, name)
  },
  // testProvider runs the test verb: the saved provider when draft is
  // omitted, else the draft's settings and key. A failure is an answer, not
  // an exception: it is shown as v1 showed a failed probe.
  async testProvider(name: string, draft?: ProviderDraft): Promise<ProbeResult> {
    const input = draft
      ? isHarness(draft.type)
        ? {
            type: draft.type,
            authMode: 'host' as const,
            baseURL: undefined,
            secretKey: undefined,
            apiKey: undefined,
          }
        : {
            type: draft.type,
            authMode: draft.authMode || undefined,
            baseURL: draft.baseURL || undefined,
            secretKey: draft.secretKey || undefined,
            apiKey: draft.credential,
          }
      : {}
    return fetchVerb(kube().verbPath(PROVIDERS, name, 'test'), input)
  },
  // providerUsage runs the usage verb on the saved provider. Usage is an
  // extra, never the reason a page fails: an add-on older than this portal
  // has no such verb, so a call that does not answer is null, which the
  // pages show as nothing at all.
  async providerUsage(name: string): Promise<ProviderUsage | null> {
    try {
      const out = await callVerb<ProviderUsage>(kube().verbPath(PROVIDERS, name, 'usage'), {})
      if (!out.ok || typeof out.result !== 'object') return null
      return { ...out.result, supported: out.result.supported === true, windows: Array.isArray(out.result.windows) ? out.result.windows : [] }
    } catch {
      return null
    }
  },

  // ---- models -------------------------------------------------------------
  async listModels(): Promise<Model[]> {
    return (await kube().listAll<Raw>(MODELS)).map(model)
  },
  async getModel(name: string): Promise<Model> {
    return model(await kube().get<Raw>(MODELS, name))
  },
  async createModel(name: string, providerName: string, id: string, settings: ModelSettings): Promise<Model> {
    const spec = { providerRef: { name: providerName }, model: id, ...modelSpec(settings) }
    return model(await kube().create<Raw>(MODELS, { apiVersion: API_VERSION, kind: 'Model', metadata: { name }, spec } as Raw))
  },
  // updateModel writes the editable settings; a cleared one is removed.
  async updateModel(name: string, id: string, settings: ModelSettings): Promise<void> {
    const set = modelSpec(settings)
    const spec: Record<string, unknown> = { model: id }
    for (const key of ['displayName', 'reasoningEffort', 'wire', 'contextWindow', 'maxOutputTokens', 'price']) spec[key] = set[key] ?? null
    await kube().patch(MODELS, name, { spec })
  },
  // setDefault marks name the default and unmarks every other Model, so it
  // is the one honoured.
  async setDefault(name: string, models: Model[]): Promise<void> {
    await kube().patch(MODELS, name, { spec: { default: true } })
    for (const other of models) {
      if (other.name !== name && other.markedDefault) await kube().patch(MODELS, other.name, { spec: { default: null } })
    }
  },
  async unsetDefault(name: string): Promise<void> {
    await kube().patch(MODELS, name, { spec: { default: null } })
  },
  async deleteModel(name: string): Promise<void> {
    await kube().delete(MODELS, name)
  },

  // ---- skills -------------------------------------------------------------
  // skillCatalog is every skill the workspace has, of the three sources, the
  // disabled ones too: the hub's MCP service answers it, as the caller.
  async skillCatalog(): Promise<SkillCatalog> {
    return skillCatalog(await getJSON(skillCatalogURL()))
  },
  // skillDetail is one skill of the catalog with its instructions and its
  // files' names and sizes.
  async skillDetail(id: string): Promise<SkillDetail> {
    const detail = skillDetail(await getJSON(`${skillCatalogURL()}?id=${encodeURIComponent(id)}`))
    if (!detail) throw new Error(`the catalog answered without skill ${id}`)
    return detail
  },
  // canSetSkillEnabled asks kcp whether the caller may write the workspace's
  // SkillSettings. A review that cannot be made says yes: the write itself is
  // refused then, and says so.
  async canSetSkillEnabled(): Promise<boolean> {
    try {
      const review = await kube().create<Raw>(ACCESS_REVIEWS, {
        apiVersion: 'authorization.k8s.io/v1',
        kind: 'SelfSubjectAccessReview',
        spec: { resourceAttributes: { group: GROUP, resource: 'skillsettings', verb: 'update', name: SKILL_SETTINGS_NAME } },
      } as unknown as Raw)
      return review.status?.allowed !== false
    } catch {
      return true
    }
  },
  // setSkillEnabled writes the skill's override to SkillSettings/default,
  // which is created when the workspace has none, and drops it when enabled
  // is the skill's default again. It is tried once more when another write
  // got there first.
  async setSkillEnabled(skill: Pick<SkillView, 'id' | 'defaultEnabled' | 'overrides'>, enabled: boolean): Promise<void> {
    for (let attempt = 0; ; attempt++) {
      let current: Raw | null = null
      try {
        current = await kube().get<Raw>(SKILL_SETTINGS, SKILL_SETTINGS_NAME)
      } catch (e) {
        if (!isKubeNotFound(e) || isKubeResourceUnavailable(e)) throw e
      }
      const overrides: SkillOverride[] = nextOverrides(readOverrides(current?.spec?.overrides), skill, enabled)
      try {
        if (current) {
          await kube().update(SKILL_SETTINGS, { ...withOverrides(current, overrides), apiVersion: API_VERSION, kind: 'SkillSettings' } as Raw)
        } else if (overrides.length) {
          await kube().create(SKILL_SETTINGS, { apiVersion: API_VERSION, kind: 'SkillSettings', metadata: { name: SKILL_SETTINGS_NAME }, spec: { overrides } } as Raw)
        }
        return
      } catch (e) {
        if (attempt >= 2 || !(isKubeConflict(e) || isKubeAlreadyExists(e))) throw e
      }
    }
  },
  async listSkills(): Promise<Skill[]> {
    return (await kube().listAll<Raw>(SKILLS)).map(skill)
  },
  async getSkill(name: string): Promise<Skill> {
    return skill(await kube().get<Raw>(SKILLS, name))
  },
  async createSkill(name: string, document: string, resources: SkillResource[]): Promise<void> {
    await kube().create(SKILLS, { apiVersion: API_VERSION, kind: 'Skill', metadata: { name }, spec: { document, resources } } as Raw)
  },
  // updateSkill replaces the document and files of the version read, and
  // fails with a conflict when someone else saved in between.
  async updateSkill(current: Skill, document: string, resources: SkillResource[]): Promise<void> {
    await kube().update(SKILLS, { apiVersion: API_VERSION, kind: 'Skill', metadata: { name: current.name, resourceVersion: current.resourceVersion }, spec: { document, resources } } as Raw)
  },
  async deleteSkill(current: Skill): Promise<void> {
    await kube().delete(SKILLS, current.name, { preconditions: { uid: current.uid, resourceVersion: current.resourceVersion } })
  },

  // ---- tool connections ---------------------------------------------------
  async listToolConnections(): Promise<ToolConnection[]> {
    return (await kube().listAll<Raw>(TOOL_CONNECTIONS)).map(toolConnection)
  },
  async getToolConnection(name: string): Promise<ToolConnection> {
    return toolConnection(await kube().get<Raw>(TOOL_CONNECTIONS, name))
  },
  // createToolConnection creates the connection and, when needed, the
  // Secret holding its credential/header entries.
  async createToolConnection(name: string, input: {
    type: ToolConnectionType
    displayName?: string
    url?: string
    auth: ToolConnectionAuthSpec
    headers?: ToolConnectionHeader[]
    secretData?: Record<string, string>
  }): Promise<void> {
    const spec: Record<string, unknown> = { type: input.type, auth: input.auth }
    if (input.displayName) spec.displayName = input.displayName
    if (input.url) spec.url = input.url
    if (input.headers?.length) spec.headers = input.headers
    const secretData = Object.fromEntries(Object.entries(input.secretData ?? {}).filter(([, v]) => v !== ''))
    const hasSecretData = Object.keys(secretData).length > 0
    const needsSecret = hasSecretData
      || input.auth.mode === 'bearer'
      || (input.auth.mode === 'oauth' && input.auth.oauth?.scope === 'workspace')
      || Boolean(input.auth.oauth?.clientSecretKey)
      || Boolean(input.headers?.some(h => h.secretKey))
    const secretName = `${name}-secret`
    if (needsSecret) spec.secretRef = { name: secretName }
    const created = await kube().create<Raw>(TOOL_CONNECTIONS, { apiVersion: API_VERSION, kind: 'ToolConnection', metadata: { name }, spec } as Raw)
    if (hasSecretData) {
      try {
        await mergeSecret(secretName, created, 'ToolConnection', secretData, toolConnectionLabels(created.metadata!.name!))
      } catch (err) {
        try {
          await kube().delete(TOOL_CONNECTIONS, created.metadata!.name!)
        } catch {
          // ignore cleanup failure; surface the Secret error
        }
        throw err
      }
    }
  },
  // updateToolConnection updates metadata, endpoint, headers, and optional
  // Secret entries (merging without clobbering existing OAuth tokens).
  async updateToolConnection(current: ToolConnection, change: {
    displayName?: string
    url?: string
    auth?: ToolConnectionAuthPatch
    headers?: ToolConnectionHeader[] | null
    secretData?: Record<string, string>
  }): Promise<void> {
    const secretData = Object.fromEntries(Object.entries(change.secretData ?? {}).filter(([, v]) => v !== ''))
    const hasSecretData = Object.keys(secretData).length > 0
    const auth = change.auth ?? current.auth
    const headers = change.headers === undefined ? current.headers : (change.headers ?? undefined)
    const needsSecret = hasSecretData
      || auth.mode === 'bearer'
      || (auth.mode === 'oauth' && auth.oauth?.scope === 'workspace')
      || Boolean(auth.oauth?.clientSecretKey)
      || Boolean(headers?.some(h => h.secretKey))
    const secretName = current.secretName || `${current.name}-secret`
    const spec: Record<string, unknown> = {
      displayName: change.displayName || null,
      url: change.url || null,
    }
    if (change.auth) spec.auth = change.auth
    if (change.headers !== undefined) spec.headers = change.headers?.length ? change.headers : null
    if (needsSecret && !current.secretName) spec.secretRef = { name: secretName }
    const updated = await kube().patch<Raw>(TOOL_CONNECTIONS, current.name, { spec })
    if (hasSecretData) {
      await mergeSecret(secretName, updated, 'ToolConnection', secretData, toolConnectionLabels(updated.metadata!.name!))
    }
  },
  async discoverToolConnectionOAuth(name: string, input: {
    url: string
    redirectURI?: string
    clientID?: string
    scopes?: string[]
  }): Promise<OAuthDiscoverResult> {
    const out = await postVerb<OAuthStatusResult>(kube().verbPath(TOOL_CONNECTIONS, name, 'oauth'), { action: 'discover', ...input })
    if (!out.discovery) throw new Error(out.message || 'OAuth discovery returned no metadata.')
    return out.discovery
  },
  async exchangeToolConnectionOAuth(name: string, input: {
    code: string
    codeVerifier: string
    redirectURI?: string
    clientID?: string
  }): Promise<OAuthStatusResult> {
    return postVerb<OAuthStatusResult>(kube().verbPath(TOOL_CONNECTIONS, name, 'oauth'), { action: 'exchange', ...input })
  },
  async getToolConnectionOAuthStatus(name: string): Promise<OAuthStatusResult> {
    return postVerb<OAuthStatusResult>(kube().verbPath(TOOL_CONNECTIONS, name, 'oauth'), { action: 'status' })
  },
  async disconnectToolConnectionOAuth(name: string): Promise<OAuthStatusResult> {
    return postVerb<OAuthStatusResult>(kube().verbPath(TOOL_CONNECTIONS, name, 'oauth'), { action: 'disconnect' })
  },
  async deleteToolConnection(name: string): Promise<void> {
    await kube().delete(TOOL_CONNECTIONS, name)
  },

  // ---- who may use a Model or a ToolConnection -----------------------------
  async listUseGrants(resource: UseResource, name: string): Promise<Grant[]> {
    const [roles, bindings] = await Promise.all([
      kube().listAll<KubeObject>(CLUSTER_ROLES),
      kube().listAll<KubeObject>(CLUSTER_ROLE_BINDINGS),
    ])
    return grantsFor(roles as unknown as ClusterRole[], bindings as unknown as ClusterRoleBinding[], resource, name)
  },
  // listWorkloadIdentities is the ServiceAccounts in default that an add-on
  // keeps for its objects (agents, projects): what is usually granted.
  async listWorkloadIdentities(): Promise<Array<{ name: string; owner: string }>> {
    const accounts = await kube().listAll<KubeObject>(SERVICE_ACCOUNTS, { namespace: SECRET_NAMESPACE, labelSelector: OWNER_LABEL })
    return accounts.map(sa => ({ name: sa.metadata.name!, owner: sa.metadata.labels?.[OWNER_LABEL] ?? '' })).sort((a, b) => a.name.localeCompare(b.name))
  },
  // grantUse lets subject use resource/name: the object's role, created if
  // missing, and the subject added to its binding.
  async grantUse(resource: UseResource, name: string, subject: Subject): Promise<void> {
    const grantName = useGrantName(resource, name)
    try {
      await kube().get(CLUSTER_ROLES, grantName)
    } catch (e) {
      if (!isKubeNotFound(e)) throw e
      await kube().create(CLUSTER_ROLES, useRole(resource, name) as unknown as KubeObject)
    }
    let current: ClusterRoleBinding | null = null
    try {
      current = await kube().get<KubeObject>(CLUSTER_ROLE_BINDINGS, grantName) as unknown as ClusterRoleBinding
    } catch (e) {
      if (!isKubeNotFound(e)) throw e
    }
    if (!current) {
      await kube().create(CLUSTER_ROLE_BINDINGS, {
        apiVersion: 'rbac.authorization.k8s.io/v1',
        kind: 'ClusterRoleBinding',
        metadata: { name: grantName, labels: { [USE_GRANT_LABEL]: 'true' } },
        roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: grantName },
        subjects: [subject],
      } as unknown as KubeObject)
      return
    }
    await kube().update(CLUSTER_ROLE_BINDINGS, { ...current, apiVersion: 'rbac.authorization.k8s.io/v1', kind: 'ClusterRoleBinding', subjects: withSubject(current.subjects, subject) } as unknown as KubeObject)
  },
  // revokeUse removes subject from binding. The page's own binding and role
  // go when nobody is left on them.
  async revokeUse(resource: UseResource, name: string, bindingName: string, subject: Subject): Promise<void> {
    const current = await kube().get<KubeObject>(CLUSTER_ROLE_BINDINGS, bindingName) as unknown as ClusterRoleBinding
    const subjects = withoutSubject(current.subjects, subject)
    const managed = bindingName === useGrantName(resource, name)
    if (managed && !subjects.length) {
      await kube().delete(CLUSTER_ROLE_BINDINGS, bindingName, { preconditions: { resourceVersion: current.metadata.resourceVersion } })
      await kube().delete(CLUSTER_ROLES, bindingName).catch(e => { if (!isKubeNotFound(e)) throw e })
      return
    }
    await kube().update(CLUSTER_ROLE_BINDINGS, { ...current, apiVersion: 'rbac.authorization.k8s.io/v1', kind: 'ClusterRoleBinding', subjects } as unknown as KubeObject)
  },
}

// skillCatalogURL is the workspace's skill catalog on the hub's MCP service
// (@portal/addons/addonFetch skillCatalogPath): beside its MCP endpoint, and
// like it on the API origin, where the console's fetch sends it as the user.
function skillCatalogURL(): string {
  return skillCatalogPath(kube().cluster)
}

// getJSON reads a JSON answer through the console's fetch. A refusal's
// message is the Status it came with, or its text.
async function getJSON(path: string): Promise<unknown> {
  if (!verbFetch) throw new Error('the console has not said which workspace this is yet')
  const res = await verbFetch(path, { method: 'GET', credentials: 'same-origin', headers: { Accept: 'application/json' } })
  const text = await res.text()
  let body: unknown = null
  try {
    body = text ? JSON.parse(text) : null
  } catch {
    if (res.ok) throw new Error('the skill catalog answered with something that is not JSON')
  }
  if (!res.ok) {
    const message = body && typeof body === 'object' ? ((body as { message?: string; error?: { message?: string } }).message || (body as { error?: { message?: string } }).error?.message) : ''
    throw new Error(message || text.slice(0, 300) || `the skill catalog answered ${res.status}`)
  }
  return body
}

// isForbidden says a failure is kcp refusing the caller.
export function isForbidden(e: unknown): boolean {
  return isKubeForbidden(e)
}

type VerbOutcome<T> =
  | { ok: true; result: T }
  | { ok: false; status: number; statusText: string; message: string; rawText: string; parseError: boolean }

// callVerb posts {"input": input} to a custom subresource verb and parses its envelope.
async function callVerb<T>(path: string, input: unknown): Promise<VerbOutcome<T>> {
  if (!verbFetch) throw new Error('the console has not said which workspace this is yet')
  const res = await verbFetch(path, {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
    body: JSON.stringify({ input }),
  })
  const text = await res.text()
  let envelope: { result?: T; error?: { message?: string }; message?: string } = {}
  try {
    envelope = text ? JSON.parse(text) : {}
  } catch {
    return {
      ok: false,
      status: res.status,
      statusText: res.statusText,
      message: text.slice(0, 300) || `request failed with ${res.status}`,
      rawText: text,
      parseError: true,
    }
  }
  if (!res.ok || !envelope.result) {
    return {
      ok: false,
      status: res.status,
      statusText: res.statusText,
      message: envelope.error?.message || envelope.message || `request failed with ${res.status}`,
      rawText: text,
      parseError: false,
    }
  }
  return { ok: true, result: envelope.result }
}

// postVerb posts {"input": input} to a custom subresource verb and returns result.
async function postVerb<T>(path: string, input: unknown): Promise<T> {
  const out = await callVerb<T>(path, input)
  if (!out.ok) throw new Error(out.message)
  return out.result
}

// fetchVerb posts {"input": input} to the test verb and returns a ProbeResult.
async function fetchVerb(path: string, input: unknown): Promise<ProbeResult> {
  const out = await callVerb<{ models?: string[]; message?: string }>(path, input)
  if (!out.ok) {
    if (out.parseError) {
      return { ok: false, models: [], error: `the test answered ${out.status}`, technicalDiagnostic: out.rawText.slice(0, 500) || out.statusText }
    }
    const message = out.message === `request failed with ${out.status}` ? `the test answered ${out.status}` : out.message
    return { ok: false, models: [], error: message, technicalDiagnostic: message }
  }
  return { ok: true, models: out.result.models ?? [], message: out.result.message ?? '' }
}
