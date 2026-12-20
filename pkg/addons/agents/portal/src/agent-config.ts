// What the agent pages derive from the workspace's objects: which Models are
// chat models and which are harness credentials (a Model of a claude-code,
// codex, or antigravity ModelProvider), what an edge's harnesses say, and how
// an agent's runtime reads in one line. v1 had credentials of two families; in
// v2 both are ai.railgrid.ai Models, told apart by their provider's type.

import { harnessNameForProvider, isHarnessProviderType } from '@portal/agentkit/modelBrand'
import { modelUnreadyMessage } from '@portal/agentkit/modelReadiness'
import type { AppStore } from './store'
import { condition, type Agent, type Condition, type EdgeFolderSetSpec, type EdgeFolderSpec, type EdgeFolderStatus, type EdgeServer, type EdgeWorkspaceSetting, type HarnessModel, type HarnessStatus, type Model, type ModelProvider, type Session } from './types'

export const MODEL_PROVIDER_CLAUDE_CODE = 'claude-code'
export const MODEL_PROVIDER_CODEX = 'codex'
export const MODEL_PROVIDER_ANTIGRAVITY = 'antigravity'
export const MAX_HARNESS_MODELS = 16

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

export function harnessModels(store: AppStore): Model[] {
  return store.models.data.filter(model => isHarnessProviderType(providerTypeOf(store, model)))
}

export function chatModelProviders(store: AppStore): ModelProvider[] {
  return store.modelProviders.data.filter(provider => !isHarnessProviderType(provider.spec.type))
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

// harnessLabel names the harness a provider type drives.
export function harnessLabel(providerType: string | undefined): string {
  if (providerType === MODEL_PROVIDER_CLAUDE_CODE) return 'Claude Code'
  if (providerType === MODEL_PROVIDER_CODEX) return 'Codex'
  if (providerType === MODEL_PROVIDER_ANTIGRAVITY) return 'Antigravity'
  return ''
}

// harnessName is the name the edge reports the harness under
// (status.harnesses[].name of a LinuxServer or a MacOSServer).
export function harnessName(providerType: string | undefined): string {
  return harnessNameForProvider(providerType)
}

export function edgeHarness(edge: EdgeServer | undefined, name: string): HarnessStatus | undefined {
  return edge?.status?.harnesses?.find(h => h.name === name)
}

export function edgeHarnessModelsForAgent(store: AppStore, agent: Agent | undefined): HarnessModel[] {
  const h = agent?.spec.runtime?.harness
  if (!agent || !isHarnessAgent(agent) || !h?.edgeRef?.name) return []
  const kind = h.edgeRef.kind || 'LinuxServer'
  const edge = store.edges.data.find(e => e.metadata.name === h.edgeRef.name && (e.kind || 'LinuxServer') === kind)
  if (!edge) return []
  const primaryModel = store.models.data.find(m => m.metadata.name === h.modelRef?.name)
  const wantHarness = harnessName(providerTypeOf(store, primaryModel))
  if (!wantHarness) return []
  return edgeHarness(edge, wantHarness)?.models ?? []
}

export interface ReadyEdgeFolder extends EdgeFolderStatus {
  displayName?: string
  description?: string
}

export interface LocalProjectEntry {
  id: string
  kind: 'set' | 'folder'
  displayName: string
  primaryFolderId: string
  additionalFolderIds: string[]
  folders: ReadyEdgeFolder[]
  isGitProject: boolean
  allowDirectAll: boolean
  directBlockerName?: string
  defaultMode: 'worktree' | 'direct'
}

export interface EdgeFolderCatalog {
  edgeName: string
  edgeKind: string
  folders: ReadyEdgeFolder[]
  folderSets: EdgeFolderSetSpec[]
  projects: LocalProjectEntry[]
  allSpecFolders: EdgeFolderSpec[]
  allSpecFolderSets: EdgeFolderSetSpec[]
}

export interface WorkspaceLocalProject extends LocalProjectEntry {
  edgeName: string
  edgeKind: string
  key: string
}

export interface ResolvedSessionLocalProject {
  key: string
  projectId: string
  displayName: string
  edgeName: string
  edgeKind: string
  isSet: boolean
}

export function localProjectGroupKey(
  edgeName: string,
  projectId: string,
  kind: 'set' | 'folder' = 'folder',
  edgeKind = 'LinuxServer',
): string {
  return `lp:${edgeKind}:${edgeName}:${kind}:${projectId}`
}

export function edgeNameForAgent(agent: Agent | undefined): string {
  if (!agent || !isHarnessAgent(agent)) return ''
  return agent.spec.runtime?.harness?.edgeRef?.name ?? ''
}

export function edgeFolderCatalogForEdge(edge: EdgeServer): EdgeFolderCatalog {
  const kind = edge.kind || 'LinuxServer'
  const allSpecFolders = edge.spec.folders ?? []
  const allSpecFolderSets = edge.spec.folderSets ?? []
  const specByID = new Map<string, EdgeFolderSpec>(allSpecFolders.map(f => [f.id, f]))
  const readyFolders: ReadyEdgeFolder[] = (edge.status?.folders ?? [])
    .filter(f => f.ready)
    .map(f => {
      const sp = specByID.get(f.id)
      return {
        ...f,
        displayName: sp?.displayName,
        description: sp?.description,
      }
    })
  const readyByID = new Map(readyFolders.map(f => [f.id, f]))
  const validSets = allSpecFolderSets.filter(
    s => readyByID.has(s.primaryFolderId) && (s.additionalFolderIds ?? []).every(id => readyByID.has(id)),
  )

  const projects: LocalProjectEntry[] = []
  for (const s of validSets) {
    const seen = new Set<string>([s.primaryFolderId])
    const additionalIds: string[] = []
    for (const rawId of s.additionalFolderIds ?? []) {
      const id = rawId.trim()
      if (!id || seen.has(id)) continue
      seen.add(id)
      additionalIds.push(id)
    }
    const ids = [s.primaryFolderId, ...additionalIds]
    const memberFolders = ids.map(id => readyByID.get(id)!).filter(Boolean)
    const blocker = memberFolders.find(f => !f.allowDirect)
    const primary = readyByID.get(s.primaryFolderId)
    const allowDirectAll = !blocker
    const isGitProject = Boolean(primary?.isGitRepo)
    projects.push({
      id: s.id,
      kind: 'set',
      displayName: s.displayName?.trim() || s.id,
      primaryFolderId: s.primaryFolderId,
      additionalFolderIds: additionalIds,
      folders: memberFolders,
      isGitProject,
      allowDirectAll,
      ...(blocker ? { directBlockerName: blocker.displayName?.trim() || blocker.id } : {}),
      defaultMode: allowDirectAll && (!isGitProject || primary?.defaultMode === 'direct') ? 'direct' : 'worktree',
    })
  }
  for (const f of readyFolders) {
    const allowDirectAll = Boolean(f.allowDirect)
    const isGitProject = Boolean(f.isGitRepo)
    projects.push({
      id: f.id,
      kind: 'folder',
      displayName: f.displayName?.trim() || f.id,
      primaryFolderId: f.id,
      additionalFolderIds: [],
      folders: [f],
      isGitProject,
      allowDirectAll,
      ...(!allowDirectAll ? { directBlockerName: f.displayName?.trim() || f.id } : {}),
      defaultMode: allowDirectAll && (!isGitProject || f.defaultMode === 'direct') ? 'direct' : 'worktree',
    })
  }

  return {
    edgeName: edge.metadata.name,
    edgeKind: kind,
    folders: readyFolders,
    folderSets: validSets,
    projects,
    allSpecFolders,
    allSpecFolderSets,
  }
}

export function edgeFolderCatalogForAgent(store: AppStore, agent: Agent | undefined): EdgeFolderCatalog | null {
  const h = agent?.spec.runtime?.harness
  if (!agent || !isHarnessAgent(agent) || !h?.edgeRef?.name) return null
  const kind = h.edgeRef.kind || 'LinuxServer'
  const edge = store.edges.data.find(e => e.metadata.name === h.edgeRef.name && (e.kind || 'LinuxServer') === kind)
  if (!edge) return null
  return edgeFolderCatalogForEdge(edge)
}

export function localProjectCatalogForEdges(edges: readonly EdgeServer[]): WorkspaceLocalProject[] {
  const out: WorkspaceLocalProject[] = []
  for (const edge of edges) {
    const cat = edgeFolderCatalogForEdge(edge)
    for (const proj of cat.projects) {
      out.push({
        ...proj,
        edgeName: cat.edgeName,
        edgeKind: cat.edgeKind,
        key: localProjectGroupKey(cat.edgeName, proj.id, proj.kind, cat.edgeKind),
      })
    }
  }
  return out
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

export function deriveFolderSlug(rawPath: string): string {
  const trimmed = rawPath.trim().replace(/\/+$/, '')
  const base = trimmed.split('/').pop() ?? ''
  return base
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, '-')
    .replace(/^[^a-z0-9]+|[-_.]+$/g, '')
    .slice(0, 62)
}

export function deriveProjectSlug(rawName: string): string {
  return rawName
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, '-')
    .replace(/^[^a-z0-9]+|[-_.]+$/g, '')
    .slice(0, 62)
}

// edgeHarnessSummary is what an edge offers, for its option label.
export function edgeHarnessSummary(edge: EdgeServer): string {
  const harnesses = edge.status?.harnesses ?? []
  if (!harnesses.length) return 'no harness reported'
  return harnesses.map(h => `${h.name} ${h.ready ? 'ready' : h.enabled ? 'not ready' : h.detected ? 'off' : 'not installed'}`).join(', ')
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
      return `${label} host login is enabled on ${edge.metadata.name} but not signed in; run "railgrid-agent harness login ${name}" on that machine.`
    }
    return `${label} host login is disabled on ${edge.metadata.name}; enable it under Harness host logins on the edge page.`
  }
  return ''
}

export function isHarnessAgent(agent: Agent | undefined): boolean {
  return agent?.spec?.runtime?.type === 'Harness'
}

export function agentModelName(agent: Agent | undefined): string {
  return agent?.spec?.runtime?.model?.modelRef?.name ?? ''
}

// agentModels is every Model the agent names, once each (AgentSpec.Models).
export function agentModels(agent: Agent): string[] {
  const out: string[] = []
  const add = (name?: string) => { const n = name?.trim(); if (n && !out.includes(n)) out.push(n) }
  const m = agent.spec.runtime?.model
  if (m) {
    add(m.modelRef?.name)
    add(m.background?.name)
    for (const f of m.fallbacks ?? []) add(f.name)
  }
  add(agent.spec.runtime?.harness?.modelRef?.name)
  add(agent.spec.runtime?.harness?.background?.name)
  for (const m of agent.spec.runtime?.harness?.models ?? []) add(m.name)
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
    if (!h.modelRef?.name) return { label: 'Coding harness', blocker: 'Choose a harness credential in Config' }
    const model = store.models.data.find(m => m.metadata.name === h.modelRef.name)
    if (store.models.hasSnapshot && !model) return { label: 'Coding harness', blocker: 'Replace the missing harness credential in Config' }
    return { label: `${harnessLabel(providerTypeOf(store, model)) || 'Coding harness'} on ${h.edgeRef.name}` }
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
