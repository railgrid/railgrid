// Shared types, pure catalog/storage helpers, and HTTP client factory for the
// unified Hosted + Local Project composer tray (EdgeWorkspaceTray.vue).
// Canonical home: portal/src/agentkit (used directly by Workspace Home and
// imported as @portal/agentkit/edgeWorkspace by the agents add-on bundle).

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

export interface HostedProjectOption {
  name: string
  displayName?: string
  description?: string
}

export interface EdgeServerLike {
  kind?: string
  metadata?: { name?: string }
  spec?: {
    folders?: EdgeFolderSpec[]
    folderSets?: EdgeFolderSetSpec[]
  }
  status?: {
    folders?: EdgeFolderStatus[]
  }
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

export interface ImportRepositoryOption {
  ref: string
  name?: string
  connectionRef?: string
  htmlURL?: string
}

export interface CodeConnectionOption {
  name: string
  owner?: string
  ready: boolean
}

export interface CreateHostedProjectInput {
  displayName?: string
  existingRepositoryRef?: string
  onStatus?: (message: string) => void
  signal?: AbortSignal
}

export interface ProjectUploadFilePayload {
  name: string
  content: string
  encoding?: 'base64'
}

export interface ProjectUploadConflict {
  code?: string
  path?: string
  changedFiles?: string[]
}

export interface ProjectUploadConflictError extends Error {
  status?: number
  conflict?: ProjectUploadConflict
}

export interface EdgeWorkspaceClient {
  listWorktrees(agentName: string, primaryFolderId: string, additionalFolderIds?: readonly string[]): Promise<FolderWorktreesResponse>
  listBranches(agentName: string, folderId: string): Promise<FolderBranchesResponse>
  browseFolders(agentName: string, dirPath?: string): Promise<FolderBrowseResponse>
  updateLocalProjects(
    edgeKind: string,
    edgeName: string,
    mutate: (spec: { folders: EdgeFolderSpec[]; folderSets: EdgeFolderSetSpec[] }) => {
      folders?: EdgeFolderSpec[] | null
      folderSets?: EdgeFolderSetSpec[] | null
    },
  ): Promise<void>
  refreshEdges(): Promise<void>
  createHostedProject?: (input: string | CreateHostedProjectInput) => Promise<{ name: string; displayName?: string }>
  listImportRepositories?: () => Promise<ImportRepositoryOption[]>
  listCodeConnections?: () => Promise<CodeConnectionOption[]>
  registerExistingRepository?: (input: { connectionRef: string; owner: string; repo: string }) => Promise<{ ref: string; name: string }>
  uploadHostedProjectFiles?: (
    projectName: string,
    files: readonly ProjectUploadFilePayload[],
    opts?: { dir?: string; overwrite?: boolean; expectedVersions?: Record<string, string> },
  ) => Promise<{ files: Array<{ path: string; size: number; version: string; binary?: boolean }> }>
  refreshProjects?: () => Promise<void>
}

export function localProjectGroupKey(
  edgeName: string,
  projectId: string,
  kind: 'set' | 'folder' = 'folder',
  edgeKind = 'LinuxServer',
): string {
  return `lp:${edgeKind}:${edgeName}:${kind}:${projectId}`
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

export function edgeFolderCatalogForEdge(edge: EdgeServerLike): EdgeFolderCatalog {
  const kind = edge.kind || 'LinuxServer'
  const edgeName = edge.metadata?.name ?? ''
  const allSpecFolders = edge.spec?.folders ?? []
  const allSpecFolderSets = edge.spec?.folderSets ?? []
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
    edgeName,
    edgeKind: kind,
    folders: readyFolders,
    folderSets: validSets,
    projects,
    allSpecFolders,
    allSpecFolderSets,
  }
}

export function localProjectCatalogForEdges(edges: readonly EdgeServerLike[]): WorkspaceLocalProject[] {
  const out: WorkspaceLocalProject[] = []
  for (const edge of edges) {
    if (!edge.metadata?.name) continue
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

/**
 * Return the group keys for every local folder and folder set declared in
 * `spec.folders` / `spec.folderSets`, regardless of `status.folders[].ready`.
 * Used to tell genuinely deleted projects apart from temporarily offline or
 * unready ones.
 */
export function declaredLocalProjectKeysForEdges(edges: readonly EdgeServerLike[]): Set<string> {
  const keys = new Set<string>()
  for (const edge of edges) {
    const edgeName = edge.metadata?.name?.trim()
    if (!edgeName) continue
    const edgeKind = edge.kind?.trim() || 'LinuxServer'
    for (const f of edge.spec?.folders ?? []) {
      const id = f.id?.trim()
      if (id) keys.add(localProjectGroupKey(edgeName, id, 'folder', edgeKind))
    }
    for (const s of edge.spec?.folderSets ?? []) {
      const id = s.id?.trim()
      if (id) keys.add(localProjectGroupKey(edgeName, id, 'set', edgeKind))
    }
  }
  return keys
}

const STORAGE_PREFIX = 'railgrid:edge-workspace:v1:'

function storageKey(cluster: string, edgeName: string, edgeKind = 'LinuxServer'): string {
  return `${STORAGE_PREFIX}${cluster}:${edgeKind}:${edgeName}`
}

export interface StoredEdgeWorkspaceDefault {
  folderSetId?: string
  primaryFolderId: string
  additionalFolderIds?: string[]
  mode?: EdgeFolderMode
}

export function saveEdgeWorkspaceDefault(
  cluster: string,
  edgeName: string,
  setting: EdgeWorkspaceSetting | null,
  edgeKind = 'LinuxServer',
): void {
  if (typeof localStorage === 'undefined' || !cluster || !edgeName) return
  const key = storageKey(cluster, edgeName, edgeKind)
  try {
    if (!setting) {
      localStorage.removeItem(key)
      return
    }
    // Strip one-off worktree reuse, external worktrees, and branch overrides so
    // every new thread starts cleanly on "New Worktree".
    const payload: StoredEdgeWorkspaceDefault = {
      primaryFolderId: setting.primaryFolderId,
      ...(setting.folderSetId ? { folderSetId: setting.folderSetId } : {}),
      ...(setting.additionalFolderIds?.length ? { additionalFolderIds: [...setting.additionalFolderIds] } : {}),
      mode: setting.mode === 'direct' ? 'direct' : 'worktree',
    }
    localStorage.setItem(key, JSON.stringify(payload))
  } catch {
    // Ignore storage quota/privacy errors.
  }
}

export function loadEdgeWorkspaceDefault(
  cluster: string,
  catalog: EdgeFolderCatalog | null,
): EdgeWorkspaceSetting | null {
  if (typeof localStorage === 'undefined' || !cluster || !catalog) return null
  const key = storageKey(cluster, catalog.edgeName, catalog.edgeKind)
  try {
    const raw = localStorage.getItem(key)
    if (!raw) return null
    const parsed = JSON.parse(raw) as Partial<StoredEdgeWorkspaceDefault>
    if (!parsed || typeof parsed !== 'object') return null

    if (parsed.folderSetId) {
      const set = catalog.projects.find(p => p.kind === 'set' && p.id === parsed.folderSetId)
      if (!set) return null
      const mode = set.allowDirectAll && (!set.isGitProject || parsed.mode === 'direct') ? 'direct' : 'worktree'
      return {
        folderSetId: set.id,
        primaryFolderId: set.primaryFolderId,
        ...(set.additionalFolderIds.length ? { additionalFolderIds: [...set.additionalFolderIds] } : {}),
        mode,
      }
    }

    const primaryId = typeof parsed.primaryFolderId === 'string' ? parsed.primaryFolderId.trim() : ''
    if (!primaryId) return null
    const readyByID = new Map(catalog.folders.map(f => [f.id, f]))
    const primaryFolder = readyByID.get(primaryId)
    if (!primaryFolder) return null
    const addIDs = Array.isArray(parsed.additionalFolderIds)
      ? Array.from(new Set(parsed.additionalFolderIds.filter(id => id !== primaryId && readyByID.has(id))))
      : []
    const allDirectOK = [primaryId, ...addIDs].every(id => readyByID.get(id)?.allowDirect)
    const mode = allDirectOK && (!primaryFolder.isGitRepo || parsed.mode === 'direct') ? 'direct' : 'worktree'
    return {
      primaryFolderId: primaryId,
      ...(addIDs.length ? { additionalFolderIds: addIDs } : {}),
      mode,
    }
  } catch {
    return null
  }
}

export function stripTransientWorkspaceFields(setting: EdgeWorkspaceSetting): EdgeWorkspaceSetting {
  return {
    primaryFolderId: setting.primaryFolderId,
    ...(setting.folderSetId ? { folderSetId: setting.folderSetId } : {}),
    ...(setting.additionalFolderIds?.length ? { additionalFolderIds: [...setting.additionalFolderIds] } : {}),
    mode: setting.mode === 'direct' ? 'direct' : 'worktree',
  }
}

export function normalizeEdgeWorkspaceSetting(raw: unknown): EdgeWorkspaceSetting | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined
  const ew = raw as Partial<EdgeWorkspaceSetting>
  const primaryFolderId = typeof ew.primaryFolderId === 'string' ? ew.primaryFolderId.trim() : ''
  const folderSetId = typeof ew.folderSetId === 'string' ? ew.folderSetId.trim() : ''
  if (!primaryFolderId && !folderSetId) return undefined
  const additionalFolderIds = Array.isArray(ew.additionalFolderIds)
    ? Array.from(new Set(
        ew.additionalFolderIds
          .filter((id): id is string => typeof id === 'string')
          .map(id => id.trim())
          .filter(id => id && id !== primaryFolderId),
      ))
    : []
  let baseRefs: Record<string, string> | undefined
  if (ew.baseRefs && typeof ew.baseRefs === 'object' && !Array.isArray(ew.baseRefs)) {
    const out: Record<string, string> = {}
    for (const [k, v] of Object.entries(ew.baseRefs)) {
      if (typeof v === 'string' && v.trim()) out[k] = v.trim()
    }
    if (Object.keys(out).length) baseRefs = out
  }
  let externalWorktreePaths: Record<string, string> | undefined
  if (ew.externalWorktreePaths && typeof ew.externalWorktreePaths === 'object' && !Array.isArray(ew.externalWorktreePaths)) {
    const out: Record<string, string> = {}
    for (const [k, v] of Object.entries(ew.externalWorktreePaths)) {
      if (typeof v === 'string' && v.trim()) out[k] = v.trim()
    }
    if (Object.keys(out).length) externalWorktreePaths = out
  }
  const baseRef = typeof ew.baseRef === 'string' && ew.baseRef.trim() ? ew.baseRef.trim() : undefined
  const reuseWorkspaceKey = typeof ew.reuseWorkspaceKey === 'string' && ew.reuseWorkspaceKey.trim() ? ew.reuseWorkspaceKey.trim() : undefined
  const worktreeLabel = typeof ew.worktreeLabel === 'string' && ew.worktreeLabel.trim() ? ew.worktreeLabel.trim() : undefined
  return {
    primaryFolderId,
    ...(additionalFolderIds.length ? { additionalFolderIds } : {}),
    ...(folderSetId ? { folderSetId } : {}),
    ...(ew.mode === 'direct' || ew.mode === 'worktree' ? { mode: ew.mode } : {}),
    ...(baseRef ? { baseRef } : {}),
    ...(baseRefs ? { baseRefs } : {}),
    ...(reuseWorkspaceKey ? { reuseWorkspaceKey } : {}),
    ...(externalWorktreePaths ? { externalWorktreePaths } : {}),
    ...(worktreeLabel ? { worktreeLabel } : {}),
  }
}

async function readFailure(response: Response): Promise<Error & { status?: number }> {
  let message = `Request failed (HTTP ${response.status})`
  try {
    const text = await response.text()
    if (text) {
      try {
        const parsed = JSON.parse(text) as { message?: string; error?: string }
        if (parsed.message) message = parsed.message
        else if (parsed.error) message = parsed.error
        else message = text.slice(0, 240)
      } catch {
        message = text.slice(0, 240)
      }
    }
  } catch {
    // Keep default HTTP status message.
  }
  const err = new Error(message) as Error & { status?: number }
  err.status = response.status
  return err
}

export function createClusterEdgeWorkspaceClient(
  clusterName: string,
  fetchFn: (input: string, init?: RequestInit) => Promise<Response>,
  refreshEdges: () => Promise<void>,
  refreshProjects?: () => Promise<void>,
): EdgeWorkspaceClient {
  const cluster = encodeURIComponent(clusterName)
  const agentWorkspaceBase = (agentName: string) =>
    `/clusters/${cluster}/apis/agents.ai.railgrid.ai/v1alpha1/agents/${encodeURIComponent(agentName)}/workspace/_edge`
  const appsBase = `/clusters/${cluster}/apis/apps.ai.railgrid.ai/v1alpha1`
  const codeBase = `/clusters/${cluster}/apis/code.railgrid.ai/v1alpha1`

  async function ensureStudioExists(): Promise<void> {
    try {
      const getStudio = await fetchFn(`${appsBase}/studios/studio`, {
        method: 'GET',
        headers: { Accept: 'application/json' },
      })
      if (getStudio.status === 404) {
        await fetchFn(`${appsBase}/studios`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
          body: JSON.stringify({
            apiVersion: 'apps.ai.railgrid.ai/v1alpha1',
            kind: 'Studio',
            metadata: { name: 'studio' },
            spec: {},
          }),
        }).catch(() => undefined)
      }
    } catch {
      // Proceed to the verb call so any real binding/readiness error surfaces cleanly.
    }
  }

  async function consumeCreateStream(
    response: Response,
    fallbackDisplayName: string,
    onStatus?: (message: string) => void,
  ): Promise<{ name: string; displayName?: string }> {
    const reader = response.body?.getReader()
    if (!reader) throw new Error('Project creation stream was unavailable.')
    const decoder = new TextDecoder()
    let buffer = ''
    let created: { name: string; displayName?: string } | null = null

    const processFrame = (rawFrame: string) => {
      let event = 'message'
      const dataLines: string[] = []
      for (const line of rawFrame.split('\n')) {
        if (line.startsWith('event:')) event = line.slice(6).trim()
        else if (line.startsWith('data:')) dataLines.push(line.slice(5).trim())
      }
      if (!dataLines.length) return
      const payload = JSON.parse(dataLines.join('\n')) as Record<string, unknown>
      if (event === 'status') {
        const msg = typeof payload.message === 'string' ? payload.message.trim() : ''
        if (msg) onStatus?.(msg)
      } else if (event === 'error') {
        const msg = typeof payload.message === 'string' ? payload.message.trim() : 'Could not create project.'
        throw new Error(msg)
      } else if (event === 'created') {
        const name = typeof payload.name === 'string' ? payload.name.trim() : ''
        if (!name) throw new Error('Project creation did not return a project name.')
        const returnedDisplayName = typeof payload.displayName === 'string' && payload.displayName.trim()
          ? payload.displayName.trim()
          : (fallbackDisplayName || name)
        created = { name, displayName: returnedDisplayName }
      }
    }

    for (;;) {
      const { value, done } = await reader.read()
      if (done) break
      buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, '\n')
      let boundary = buffer.indexOf('\n\n')
      while (boundary !== -1) {
        const frame = buffer.slice(0, boundary)
        buffer = buffer.slice(boundary + 2)
        if (frame.trim()) processFrame(frame)
        boundary = buffer.indexOf('\n\n')
      }
    }
    buffer += decoder.decode().replace(/\r\n/g, '\n')
    if (buffer.trim()) processFrame(buffer)
    if (!created) throw new Error('Project creation stream ended before returning a project.')
    return created
  }

  return {
    async listBranches(agentName: string, folderId: string): Promise<FolderBranchesResponse> {
      const query = new URLSearchParams({ folderId })
      const response = await fetchFn(`${agentWorkspaceBase(agentName)}/branches?${query.toString()}`, {
        method: 'GET',
        headers: { Accept: 'application/json' },
      })
      if (!response.ok) throw await readFailure(response)
      return (await response.json()) as FolderBranchesResponse
    },
    async listWorktrees(
      agentName: string,
      primaryFolderId: string,
      additionalFolderIds: readonly string[] = [],
    ): Promise<FolderWorktreesResponse> {
      const query = new URLSearchParams({ primaryFolderId })
      if (additionalFolderIds.length) query.set('additionalFolderIds', additionalFolderIds.join(','))
      const response = await fetchFn(`${agentWorkspaceBase(agentName)}/worktrees?${query.toString()}`, {
        method: 'GET',
        headers: { Accept: 'application/json' },
      })
      if (!response.ok) throw await readFailure(response)
      return (await response.json()) as FolderWorktreesResponse
    },
    async browseFolders(agentName: string, dirPath?: string): Promise<FolderBrowseResponse> {
      const query = new URLSearchParams()
      if (dirPath && dirPath.trim()) query.set('path', dirPath.trim())
      const suffix = query.toString() ? `?${query.toString()}` : ''
      const response = await fetchFn(`${agentWorkspaceBase(agentName)}/browse${suffix}`, {
        method: 'GET',
        headers: { Accept: 'application/json' },
      })
      if (!response.ok) throw await readFailure(response)
      return (await response.json()) as FolderBrowseResponse
    },
    async updateLocalProjects(edgeKind, edgeName, mutate): Promise<void> {
      const resource = edgeKind === 'MacOSServer'
        ? 'macosservers'
        : edgeKind === 'WindowsServer'
          ? 'windowsservers'
          : 'linuxservers'
      const url = `/clusters/${cluster}/apis/edges.railgrid.ai/v1alpha1/${resource}/${encodeURIComponent(edgeName)}`
      const getRes = await fetchFn(url, { method: 'GET', headers: { Accept: 'application/json' } })
      if (!getRes.ok) throw await readFailure(getRes)
      const current = (await getRes.json()) as {
        metadata: Record<string, unknown> & { name: string }
        spec?: { folders?: EdgeFolderSpec[]; folderSets?: EdgeFolderSetSpec[]; [key: string]: unknown }
      }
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
      const putRes = await fetchFn(url, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
        body: JSON.stringify({ ...current, spec }),
      })
      if (!putRes.ok) throw await readFailure(putRes)
    },
    async createHostedProject(input: string | CreateHostedProjectInput): Promise<{ name: string; displayName?: string }> {
      const opts: CreateHostedProjectInput = typeof input === 'string' ? { displayName: input } : input
      const cleanName = (opts.displayName ?? '').trim()
      const existingRepositoryRef = (opts.existingRepositoryRef ?? '').trim()
      if (!cleanName && !existingRepositoryRef) throw new Error('Display name is required.')
      await ensureStudioExists()
      const bodyInput: Record<string, unknown> = {}
      if (cleanName) bodyInput.displayName = cleanName
      if (existingRepositoryRef) bodyInput.existingRepositoryRef = existingRepositoryRef

      if (opts.onStatus) {
        const response = await fetchFn(`${appsBase}/studios/studio/create-project-stream`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream' },
          body: JSON.stringify({ input: bodyInput }),
          signal: opts.signal,
        })
        if (!response.ok) {
          throw await readFailure(response)
        }
        return consumeCreateStream(response, cleanName, opts.onStatus)
      }

      const response = await fetchFn(`${appsBase}/studios/studio/create-project`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
        body: JSON.stringify({ input: bodyInput }),
        signal: opts.signal,
      })
      const text = await response.text().catch(() => '')
      let parsed: Record<string, unknown> | null = null
      if (text) {
        try {
          parsed = JSON.parse(text) as Record<string, unknown>
        } catch {
          parsed = null
        }
      }
      if (!response.ok) {
        const errObj = parsed && typeof parsed.error === 'object' && parsed.error ? parsed.error as { message?: string; code?: string } : null
        const msg = errObj?.message || errObj?.code || (typeof parsed?.message === 'string' ? parsed.message : '') || text.slice(0, 240) || `Request failed (HTTP ${response.status})`
        const err = new Error(msg) as Error & { status?: number }
        err.status = response.status
        throw err
      }
      let result = parsed
      if (parsed && ('result' in parsed || 'error' in parsed)) {
        const errObj = parsed.error && typeof parsed.error === 'object' ? parsed.error as { message?: string; code?: string } : null
        if (errObj) throw new Error(errObj.message || errObj.code || 'Could not create project.')
        result = parsed.result && typeof parsed.result === 'object' ? parsed.result as Record<string, unknown> : null
      }
      const name = typeof result?.name === 'string' ? result.name.trim() : ''
      if (!name) throw new Error('Project creation did not return a project name.')
      const returnedDisplayName = typeof result?.displayName === 'string' && result.displayName.trim()
        ? result.displayName.trim()
        : (cleanName || name)
      return { name, displayName: returnedDisplayName }
    },
    async listImportRepositories(): Promise<ImportRepositoryOption[]> {
      await ensureStudioExists()
      const response = await fetchFn(`${appsBase}/studios/studio/import-repositories`, {
        method: 'GET',
        headers: { Accept: 'application/json' },
      })
      if (!response.ok) throw await readFailure(response)
      const parsed = (await response.json()) as {
        result?: { repositories?: ImportRepositoryOption[] }
        repositories?: ImportRepositoryOption[]
        error?: { message?: string; code?: string }
      }
      if (parsed.error) throw new Error(parsed.error.message || parsed.error.code || 'Could not load repositories.')
      return parsed.result?.repositories ?? parsed.repositories ?? []
    },
    async listCodeConnections(): Promise<CodeConnectionOption[]> {
      const response = await fetchFn(`${codeBase}/connections`, {
        method: 'GET',
        headers: { Accept: 'application/json' },
      })
      if (!response.ok) throw await readFailure(response)
      const parsed = (await response.json()) as {
        items?: Array<{
          metadata?: { name?: string; deletionTimestamp?: string }
          spec?: { owner?: string }
          status?: { login?: string; conditions?: Array<{ type?: string; status?: string }> }
        }>
      }
      const out: CodeConnectionOption[] = []
      for (const item of parsed.items ?? []) {
        const name = item.metadata?.name?.trim()
        if (!name || item.metadata?.deletionTimestamp) continue
        const ready = Boolean(item.status?.conditions?.some(c =>
          (c.type === 'Validated' || c.type === 'Ready') && c.status === 'True',
        ))
        const owner = item.spec?.owner?.trim() || item.status?.login?.trim() || undefined
        out.push({ name, ...(owner ? { owner } : {}), ready })
      }
      out.sort((a, b) => Number(b.ready) - Number(a.ready) || a.name.localeCompare(b.name))
      return out
    },
    async registerExistingRepository(input: { connectionRef: string; owner: string; repo: string }): Promise<{ ref: string; name: string }> {
      const connectionRef = input.connectionRef.trim()
      const owner = input.owner.trim()
      const repo = input.repo.trim()
      if (!connectionRef || !owner || !repo) {
        throw new Error('GitHub connection, owner, and repository name are required.')
      }
      const listRes = await fetchFn(`${codeBase}/repositories`, {
        method: 'GET',
        headers: { Accept: 'application/json' },
      })
      const existingNames = new Set<string>()
      if (listRes.ok) {
        const list = (await listRes.json()) as {
          items?: Array<{
            metadata?: { name?: string; labels?: Record<string, string>; deletionTimestamp?: string }
            spec?: { connectionRef?: string; owner?: string; name?: string }
          }>
        }
        for (const item of list.items ?? []) {
          const itemName = item.metadata?.name?.trim()
          if (itemName) existingNames.add(itemName)
          if (item.metadata?.deletionTimestamp || !itemName) continue
          const claimed = Boolean(item.metadata?.labels?.['apps.ai.railgrid.ai/project']?.trim())
          if (
            !claimed
            && item.spec?.connectionRef === connectionRef
            && (item.spec?.owner ?? '').toLowerCase() === owner.toLowerCase()
            && (item.spec?.name ?? '').toLowerCase() === repo.toLowerCase()
          ) {
            return { ref: itemName, name: repo }
          }
        }
      }
      const baseSlug = deriveProjectSlug(repo).replace(/[^a-z0-9-]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 52) || 'repo'
      const pairSlug = deriveProjectSlug(`${owner}-${repo}`).replace(/[^a-z0-9-]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 56) || baseSlug
      let resourceName = !existingNames.has(baseSlug) ? baseSlug : pairSlug
      if (existingNames.has(resourceName)) {
        const suffix = Math.random().toString(36).slice(2, 8)
        resourceName = `${resourceName.slice(0, 55)}-${suffix}`
      }
      const createRes = await fetchFn(`${codeBase}/repositories`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
        body: JSON.stringify({
          apiVersion: 'code.railgrid.ai/v1alpha1',
          kind: 'Repository',
          metadata: {
            name: resourceName,
            annotations: { 'code.railgrid.ai/existing-only': 'true' },
          },
          spec: {
            connectionRef,
            owner,
            name: repo,
          },
        }),
      })
      if (!createRes.ok) throw await readFailure(createRes)
      const created = (await createRes.json()) as { metadata?: { name?: string }; spec?: { name?: string } }
      return { ref: created.metadata?.name?.trim() || resourceName, name: created.spec?.name?.trim() || repo }
    },
    async uploadHostedProjectFiles(
      projectName: string,
      files: readonly ProjectUploadFilePayload[],
      opts: { dir?: string; overwrite?: boolean; expectedVersions?: Record<string, string> } = {},
    ): Promise<{ files: Array<{ path: string; size: number; version: string; binary?: boolean }> }> {
      const payload: Record<string, unknown> = { files }
      if (opts.dir) payload.dir = opts.dir
      if (opts.overwrite) payload.overwrite = true
      if (opts.expectedVersions && Object.keys(opts.expectedVersions).length) {
        payload.expectedVersions = opts.expectedVersions
      }
      const response = await fetchFn(`${appsBase}/projects/${encodeURIComponent(projectName)}/files-upload`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
        body: JSON.stringify({ input: payload }),
      })
      const text = await response.text().catch(() => '')
      let parsed: {
        result?: { files?: Array<{ path: string; size: number; version: string; binary?: boolean }> }
        error?: { message?: string; code?: string; conflict?: ProjectUploadConflict }
        message?: string
      } | null = null
      if (text) {
        try {
          parsed = JSON.parse(text)
        } catch {
          parsed = null
        }
      }
      if (!response.ok || parsed?.error) {
        const msg = parsed?.error?.message || parsed?.error?.code || parsed?.message || text.slice(0, 240) || `Upload failed (HTTP ${response.status})`
        const err = new Error(msg) as ProjectUploadConflictError
        err.status = response.status
        if (parsed?.error?.conflict) err.conflict = parsed.error.conflict
        throw err
      }
      return { files: parsed?.result?.files ?? [] }
    },
    refreshEdges,
    ...(refreshProjects ? { refreshProjects } : {}),
  }
}
