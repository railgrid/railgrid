// What the agent pages derive from the workspace's objects: which Models are
// chat models and which are harness credentials (a Model of a claude-code,
// codex, or antigravity ModelProvider), what an edge's harnesses say, and how
// an agent's runtime reads in one line. v1 had credentials of two families; in
// v2 both are ai.railgrid.ai Models, told apart by their provider's type.

import {
  declaredLocalProjectKeysForEdges,
  deriveFolderSlug,
  deriveProjectSlug,
  EDGE_CONFLICT_RETRY_MESSAGE,
  edgeFolderCatalogForEdge,
  formatEdgeMutationError,
  localProjectCatalogForEdges,
  localProjectGroupKey,
  removeLocalProjectFromSpec,
  type EdgeFolderCatalog,
  type EdgeFolderCatalogOptions,
  type EdgeWorkspaceClient,
  type LocalProjectEntry,
  type ReadyEdgeFolder,
  type RemoveLocalProjectSpecResult,
  type WorkspaceLocalProject,
} from '@portal/agentkit/edgeWorkspace'
import { harnessLabelForName, harnessNameForProvider, isHarnessProviderType, providerTypeForHarness } from '@portal/agentkit/modelBrand'
import { modelUnreadyMessage } from '@portal/agentkit/modelReadiness'
import type { ApiClient } from './api'
import {
  createProject,
  createProjectStream,
  discoverMonorepo,
  listCodeConnections,
  listDevelopmentTemplates,
  listImportRepositories,
  registerExistingRepository,
  setProjectTemplate,
  uploadProjectFiles,
} from './projectsApi'
import type { AppStore } from './store'
import { condition, type Agent, type Condition, type EdgeServer, type EdgeWorkspaceSetting, type HarnessModel, type HarnessStatus, type Model, type ModelProvider, type Session } from './types'

export {
  declaredLocalProjectKeysForEdges,
  deriveFolderSlug,
  deriveProjectSlug,
  EDGE_CONFLICT_RETRY_MESSAGE,
  edgeFolderCatalogForEdge,
  formatEdgeMutationError,
  localProjectCatalogForEdges,
  localProjectGroupKey,
  removeLocalProjectFromSpec,
  type EdgeFolderCatalog,
  type EdgeFolderCatalogOptions,
  type EdgeWorkspaceClient,
  type LocalProjectEntry,
  type ReadyEdgeFolder,
  type RemoveLocalProjectSpecResult,
  type WorkspaceLocalProject,
}

export function createAgentsEdgeWorkspaceClient(
  api: Pick<
    ApiClient,
    'ctx' | 'listAgentEdgeWorktrees' | 'listAgentEdgeBranches' | 'browseAgentEdgeFolders' | 'updateEdgeLocalProjects'
  >,
  store: Pick<AppStore, 'refresh'>,
  opts?: { allowCreateHosted?: boolean },
): EdgeWorkspaceClient {
  return {
    listWorktrees: (agentName, primaryFolderId, additionalFolderIds) =>
      api.listAgentEdgeWorktrees(agentName, primaryFolderId, additionalFolderIds),
    listBranches: (agentName, folderId) =>
      api.listAgentEdgeBranches(agentName, folderId),
    browseFolders: (agentName, dirPath) =>
      agentName
        ? api.browseAgentEdgeFolders(agentName, dirPath)
        : Promise.reject(new Error('No harness agent is configured for this edge to browse folders.')),
    updateLocalProjects: (edgeKind, edgeName, mutate) =>
      api.updateEdgeLocalProjects(edgeKind, edgeName, spec =>
        mutate({ folders: spec.folders ?? [], folderSets: spec.folderSets ?? [] }),
      ),
    refreshEdges: () => store.refresh('edges'),
    ...(opts?.allowCreateHosted
      ? {
          createHostedProject: async (input) => {
            const createOpts = typeof input === 'string' ? { displayName: input } : input
            const body = {
              ...(createOpts.displayName ? { displayName: createOpts.displayName } : {}),
              ...(createOpts.templateName ? { templateName: createOpts.templateName } : {}),
              ...(createOpts.existingRepositoryRef ? { existingRepositoryRef: createOpts.existingRepositoryRef } : {}),
              ...(createOpts.branch ? { branch: createOpts.branch } : {}),
              ...(createOpts.path ? { path: createOpts.path } : {}),
              ...(createOpts.includePaths?.length ? { includePaths: createOpts.includePaths } : {}),
              ...(createOpts.workflowFile ? { workflowFile: createOpts.workflowFile } : {}),
              ...(createOpts.packagePrefix ? { packagePrefix: createOpts.packagePrefix } : {}),
              ...(createOpts.publishMode ? { publishMode: createOpts.publishMode } : {}),
              ...(createOpts.baseBranch ? { baseBranch: createOpts.baseBranch } : {}),
              ...(createOpts.development ? { development: createOpts.development } : {}),
            }
            const view = createOpts.onStatus
              ? await createProjectStream(api.ctx, body, createOpts.onStatus, createOpts.signal)
              : await createProject(api.ctx, body)
            return { name: view.name, displayName: view.displayName || createOpts.displayName || view.name }
          },
          listDevelopmentTemplates: () => listDevelopmentTemplates(api.ctx),
          setHostedProjectTemplate: (projectName, input) => setProjectTemplate(api.ctx, projectName, input),
          listImportRepositories: () => listImportRepositories(api.ctx),
          discoverMonorepo: (input) => discoverMonorepo(api.ctx, input),
          listCodeConnections: () => listCodeConnections(api.ctx),
          registerExistingRepository: (input) => registerExistingRepository(api.ctx, input),
          uploadHostedProjectFiles: (projectName, files, uploadOpts) =>
            uploadProjectFiles(api.ctx, projectName, { files, ...uploadOpts }),
          refreshProjects: () => store.refresh('projects'),
        }
      : {}),
  }
}

export type HarnessName = 'claude' | 'codex' | 'antigravity'
export const HARNESS_NAMES: readonly HarnessName[] = ['claude', 'codex', 'antigravity']

export const MODEL_PROVIDER_CLAUDE_CODE = 'claude-code'
export const MODEL_PROVIDER_CODEX = 'codex'
export const MODEL_PROVIDER_ANTIGRAVITY = 'antigravity'

export { isHarnessProviderType }

export const WORKSPACE_MODES: { id: 'persistent' | 'ephemeral'; label: string }[] = [
  { id: 'persistent', label: 'Keep one working directory' },
  { id: 'ephemeral', label: 'Fresh directory per turn' },
]

export function providerTypeOf(store: AppStore, model: Model | undefined): string {
  if (!model) return ''
  return store.modelProviders.data.find(p => p.metadata.name === model.spec.providerRef?.name)?.spec.type ?? ''
}

export function providerAuthModeOf(store: AppStore, model: Model | undefined): string {
  if (!model) return ''
  return store.modelProviders.data.find(p => p.metadata.name === model.spec.providerRef?.name)?.spec.authMode ?? ''
}

// Until the providers are read, a Model is taken for a chat model: the
// pickers would otherwise be empty, and the reconciler rejects a mismatch.
export function chatModels(store: AppStore): Model[] {
  return store.models.data.filter(model => !isHarnessProviderType(providerTypeOf(store, model)))
}

export function chatModelProviders(store: AppStore): ModelProvider[] {
  return store.modelProviders.data.filter(provider => !isHarnessProviderType(provider.spec.type))
}

export function harnessProviders(store: AppStore): ModelProvider[] {
  return store.modelProviders.data.filter(provider => isHarnessProviderType(provider.spec.type))
}

export function harnessProvidersFor(store: AppStore, harness: string | undefined): ModelProvider[] {
  const wantType = providerTypeForHarness(harness)
  if (!wantType) return []
  return store.modelProviders.data.filter(provider => provider.spec.type === wantType)
}

export function harnessProviderType(harness: string | undefined): string {
  return providerTypeForHarness(harness) ?? ''
}

export function harnessDisplayName(harness: string | undefined): string {
  return harnessLabelForName(harness)
}

export function providerDiscoveredModels(provider: ModelProvider | undefined): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of provider?.status?.models ?? []) {
    const id = raw.trim()
    if (id && !seen.has(id)) {
      seen.add(id)
      out.push(id)
    }
  }
  return out
}

export function uniqueModelName(modelId: string, existing: readonly Model[]): string {
  const base = modelId.toLowerCase().replace(/[^a-z0-9.-]+/g, '-').replace(/^[-.]+|[-.]+$/g, '').slice(0, 253).replace(/[-.]+$/g, '') || 'model'
  const taken = new Set(existing.map(m => m.metadata.name))
  if (!taken.has(base)) return base
  for (let i = 2; ; i++) {
    const candidate = `${base.slice(0, 250 - String(i).length)}-${i}`
    if (!taken.has(candidate)) return candidate
  }
}

export function modelReady(model: Model | undefined): boolean {
  return condition(model, 'Ready')?.status === 'True'
}

// Unlike modelReady (which treats a missing Ready condition as not ready),
// modelUnreadyMessage flags only an explicit non-"True" Ready condition.
export { modelUnreadyMessage }

export function modelLabel(model: Model): string {
  const name = model.spec.displayName?.trim() || model.metadata.name
  return model.spec.model && model.spec.model !== name ? `${name} (${model.spec.model})` : name
}

// harnessLabel names the harness a provider type or harness name drives.
export function harnessLabel(providerTypeOrHarness: string | undefined): string {
  return harnessLabelForName(providerTypeOrHarness)
}

// harnessName is the name the edge reports the harness under
// (status.harnesses[].name of a LinuxServer, MacOSServer, or WindowsServer).
export function harnessName(providerTypeOrHarness: string | undefined): string {
  const clean = (providerTypeOrHarness ?? '').trim().toLowerCase()
  if (clean === 'claude' || clean === 'codex' || clean === 'antigravity') return clean
  return harnessNameForProvider(providerTypeOrHarness)
}

export function edgeHarness(edge: EdgeServer | undefined, name: string): HarnessStatus | undefined {
  return edge?.status?.harnesses?.find(h => h.name === name)
}

export function edgeHarnessModelsForAgent(store: AppStore, agent: Agent | undefined): HarnessModel[] {
  const h = agent?.spec.runtime?.harness
  if (!agent || !isHarnessAgent(agent) || !h?.edgeRef?.name || !h.harness) return []
  const kind = h.edgeRef.kind || 'LinuxServer'
  const edge = store.edges.data.find(e => e.metadata.name === h.edgeRef.name && (e.kind || 'LinuxServer') === kind)
  if (!edge) return []
  return edgeHarness(edge, h.harness)?.models ?? []
}

export interface ResolvedSessionLocalProject {
  key: string
  projectId: string
  displayName: string
  edgeName: string
  edgeKind: string
  isSet: boolean
}

export function edgeNameForAgent(agent: Agent | undefined): string {
  if (!agent || !isHarnessAgent(agent)) return ''
  return agent.spec.runtime?.harness?.edgeRef?.name ?? ''
}

export function edgeFolderCatalogForAgent(store: AppStore, agent: Agent | undefined): EdgeFolderCatalog | null {
  const h = agent?.spec.runtime?.harness
  if (!agent || !isHarnessAgent(agent) || !h?.edgeRef?.name) return null
  const kind = h.edgeRef.kind || 'LinuxServer'
  const edge = store.edges.data.find(e => e.metadata.name === h.edgeRef.name && (e.kind || 'LinuxServer') === kind)
  if (!edge) return null
  return edgeFolderCatalogForEdge(edge)
}

export function edgeWorkspaceFromSession(session?: Pick<Session, 'settings'> | null): EdgeWorkspaceSetting | null {
  const raw = (session?.settings as Record<string, unknown> | undefined)?.edgeWorkspace
  if (!raw || typeof raw !== 'object') return null
  const ew = raw as Partial<EdgeWorkspaceSetting>
  const primaryFolderId = typeof ew.primaryFolderId === 'string' ? ew.primaryFolderId.trim() : ''
  const folderSetId = typeof ew.folderSetId === 'string' ? ew.folderSetId.trim() : ''
  if (!primaryFolderId && !folderSetId) return null
  const additionalFolderIds = Array.isArray(ew.additionalFolderIds)
    ? Array.from(new Set(
        ew.additionalFolderIds
          .filter((id): id is string => typeof id === 'string')
          .map(id => id.trim())
          .filter(id => id && id !== primaryFolderId),
      ))
    : []
  return {
    primaryFolderId,
    ...(additionalFolderIds.length ? { additionalFolderIds } : {}),
    ...(folderSetId ? { folderSetId } : {}),
    ...(ew.mode === 'direct' || ew.mode === 'worktree' ? { mode: ew.mode } : {}),
    ...(ew.baseRef ? { baseRef: ew.baseRef } : {}),
    ...(ew.baseRefs && typeof ew.baseRefs === 'object' && !Array.isArray(ew.baseRefs) ? { baseRefs: ew.baseRefs } : {}),
    ...(ew.reuseWorkspaceKey ? { reuseWorkspaceKey: ew.reuseWorkspaceKey } : {}),
    ...(ew.externalWorktreePaths && typeof ew.externalWorktreePaths === 'object' && !Array.isArray(ew.externalWorktreePaths) ? { externalWorktreePaths: ew.externalWorktreePaths } : {}),
    ...(ew.worktreeLabel ? { worktreeLabel: ew.worktreeLabel } : {}),
  }
}

export function localProjectIdentityForSession(
  entry: { agentName: string; session: Pick<Session, 'settings'> },
  agents: readonly Agent[],
  localProjects: readonly WorkspaceLocalProject[],
): ResolvedSessionLocalProject | null {
  const ew = edgeWorkspaceFromSession(entry.session)
  if (!ew) return null
  const agent = agents.find(a => a.metadata.name === entry.agentName)
  const agentEdge = edgeNameForAgent(agent)
  const agentEdgeKind = agentEdge ? (agent?.spec.runtime?.harness?.edgeRef?.kind || 'LinuxServer') : ''
  const projectId = ew.folderSetId || ew.primaryFolderId
  const matchPredicate = (p: WorkspaceLocalProject) =>
    ew.folderSetId
      ? p.kind === 'set' && p.id === ew.folderSetId
      : p.kind === 'folder' && p.primaryFolderId === ew.primaryFolderId
  let matched: WorkspaceLocalProject | undefined
  if (agentEdge) {
    matched = localProjects.find(p => p.edgeName === agentEdge && p.edgeKind === agentEdgeKind && matchPredicate(p))
  } else {
    const matches = localProjects.filter(matchPredicate)
    if (matches.length === 1) matched = matches[0]
  }
  const resolvedEdge = matched?.edgeName || agentEdge
  const resolvedEdgeKind = matched?.edgeKind || agentEdgeKind || (matched ? matched.edgeKind : '')
  const isSet = Boolean(ew.folderSetId || matched?.kind === 'set')
  const displayName = matched?.displayName || (ew.folderSetId ? ew.folderSetId : ew.primaryFolderId)
  return {
    key: localProjectGroupKey(resolvedEdge, projectId, isSet ? 'set' : 'folder', resolvedEdgeKind || 'LinuxServer'),
    projectId,
    displayName,
    edgeName: resolvedEdge,
    edgeKind: resolvedEdgeKind || 'LinuxServer',
    isSet,
  }
}

// edgeHarnessSummary is what an edge offers, for its option label.
export function edgeHarnessSummary(edge: EdgeServer): string {
  const harnesses = edge.status?.harnesses ?? []
  if (!harnesses.length) return 'no harness reported'
  return harnesses.map(h => `${h.name} ${h.ready ? 'ready' : h.enabled ? 'not ready' : h.detected ? 'off' : 'not installed'}`).join(', ')
}

function nativeLoginCommand(name: string): string {
  if (name === 'claude') return 'claude auth login'
  if (name === 'codex') return 'codex login'
  if (name === 'antigravity') return 'agy acp --login'
  return name
}

// harnessProblem says why the chosen harness cannot run on the chosen edge,
// or '' when it can (or there is nothing to judge yet).
export function harnessProblem(edge: EdgeServer | undefined, providerType: string, hostAuth = false): string {
  const name = harnessName(providerType)
  if (!edge || !name) return ''
  const status = edgeHarness(edge, name)
  const label = harnessLabel(providerType)
  if (!status) return `${edge.metadata.name} does not report ${label}.`
  if (!status.ready) {
    if (!status.detected) return `${label} is not installed on ${edge.metadata.name}.`
    if (!status.enabled) return `${label} is not enabled on ${edge.metadata.name} (spec.harness).`
    return `${label} is not ready on ${edge.metadata.name}${status.reasons?.length ? `: ${status.reasons.join('; ')}` : '.'}`
  }
  if (hostAuth) {
    if (status.hostAuth === 'ready') return ''
    if (status.hostAuth === 'login_required') {
      return `${label} is not signed in on ${edge.metadata.name}; run "${nativeLoginCommand(name)}" on that machine.`
    }
    return `${label} host login is disabled on ${edge.metadata.name}; enable it under Coding harnesses on the edge page.`
  }
  return ''
}

export function isHarnessAgent(agent: Agent | undefined): boolean {
  return agent?.spec?.runtime?.type === 'Harness'
}

export function agentModelName(agent: Agent | undefined): string {
  return agent?.spec?.runtime?.model?.modelRef?.name ?? ''
}

// agentModels is every Model CR the agent names, once each (AgentSpec.Models).
// Harness agents do not reference Model CRs.
export function agentModels(agent: Agent): string[] {
  const out: string[] = []
  const add = (name?: string) => { const n = name?.trim(); if (n && !out.includes(n)) out.push(n) }
  const m = agent.spec.runtime?.model
  if (m) {
    add(m.modelRef?.name)
    add(m.background?.name)
    for (const f of m.fallbacks ?? []) add(f.name)
  }
  return out
}

// agentToolConnections is every ToolConnection the agent names, once each.
export function agentToolConnections(agent: Agent): string[] {
  const out: string[] = []
  const refs = [...(agent.spec.tools?.interactive?.connections ?? []), ...(agent.spec.tools?.background?.connections ?? [])]
  const gh = agent.spec.runtime?.harness?.githubConnectionRef
  if (gh) refs.push(gh)
  for (const ref of refs) { const n = ref.name?.trim(); if (n && !out.includes(n)) out.push(n) }
  return out
}

// runtimeSummary is the agent's backend in one line, and what blocks it.
export function runtimeSummary(store: AppStore, agent: Agent): { label: string; blocker?: string } {
  if (isHarnessAgent(agent)) {
    const h = agent.spec.runtime.harness
    if (!h?.edgeRef?.name) return { label: 'Coding harness', blocker: 'Choose a machine in Config' }
    if (!h.harness) return { label: 'Coding harness', blocker: 'Choose a harness in Config' }
    const provName = h.providerRef?.name?.trim()
    if (provName && store.modelProviders.hasSnapshot && !store.modelProviders.data.some(p => p.metadata.name === provName)) {
      return { label: `${harnessDisplayName(h.harness) || 'Coding harness'} on ${h.edgeRef.name}`, blocker: 'Replace the missing harness provider in Config' }
    }
    return { label: `${harnessDisplayName(h.harness) || 'Coding harness'} on ${h.edgeRef.name}` }
  }
  const ref = agentModelName(agent)
  if (!ref) return { label: '', blocker: 'Set a default model in Config' }
  const model = store.models.data.find(m => m.metadata.name === ref)
  if (store.models.hasSnapshot && !model) return { label: '', blocker: 'Replace the missing model in Config' }
  return { label: model ? modelLabel(model) : ref }
}

// The conditions the agent reconciler reports (conditions.go), in the order
// the detail page lists them.
export const AGENT_CONDITIONS = [
  'Ready', 'Validated', 'IdentityReady', 'ModelUsable', 'ToolConnectionsUsable', 'SkillsResolved', 'ChannelsResolved', 'BackendReady',
] as const

export function orderedConditions(conditions: Condition[] | undefined): Condition[] {
  const list = conditions ?? []
  const rank = (type: string) => {
    const i = (AGENT_CONDITIONS as readonly string[]).indexOf(type)
    return i < 0 ? AGENT_CONDITIONS.length : i
  }
  return [...list].sort((a, b) => rank(a.type) - rank(b.type))
}
