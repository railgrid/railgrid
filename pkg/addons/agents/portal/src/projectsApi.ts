// Consolidated Studio bridge to apps.ai.railgrid.ai/v1alpha1 resources and
// verbs through the console's scoped fetch (ctx.fetch). Gracefully reports
// availability=false when the workspace has not bound the apps capability.

import {
  normalizeCodeConnections,
  readCreateProjectStream,
  registerExistingCodeRepository,
  type CodeConnectionObject,
  type CodeRepositoryObject,
} from '@portal/agentkit/projectImport'
import { createKubeClient, isKubeNotFound, kubeVerbPath, type KubeClient, type KubeObject, type KubeResourceRef } from '@portal/portalkit/kube'
import { compareTimestampsDesc } from '@portal/agentkit/thread/sessionFreshness'
import type { RailgridContext } from './types'

export const APPS_GROUP = 'apps.ai.railgrid.ai'
export const APPS_VERSION = 'v1alpha1'
export const STUDIO_NAME = 'studio'

export const APPS_R: { projects: KubeResourceRef; studios: KubeResourceRef } = {
  projects: { group: APPS_GROUP, version: APPS_VERSION, resource: 'projects' },
  studios: { group: APPS_GROUP, version: APPS_VERSION, resource: 'studios' },
}

export interface ProjectCommit {
  name?: string
  phase?: string
  branch?: string
  commitSHA?: string
  commitURL?: string
  shortSHA?: string
  message?: string
  author?: string
  fileCount?: number
  createdAt?: string
  completedAt?: string
  committedAt?: string
  status?: string
}

export interface ProjectThumbnail {
  available: boolean
  refreshing?: boolean
  commitSHA?: string
  previewRevision?: number
  revision?: string
}

export interface TemplateProvides {
  persistence: string[]
  compute: string[]
  userInterface: string[]
}

export interface DevelopmentTemplate {
  name: string
  displayName?: string
  description?: string
  category?: string
  browserPreview?: boolean
  provides?: TemplateProvides
}

export interface ProjectSummary {
  name: string
  uid?: string
  displayName: string
  description?: string
  phase?: string
  deleting?: boolean
  template?: string
  createdAt: string
  updatedAt?: string
  productionURL?: string
  previewURL?: string
  thumbnail?: ProjectThumbnail
}

export interface ProjectDevelopmentSpec {
  installCommand?: string
  startCommand?: string
  watchPaths?: string[]
}

export interface SourceWorkspaceView {
  name?: string
  branch?: string
  phase?: string
  synced?: boolean
  syncConflict?: boolean
  conflictPaths?: string[]
  headCommitSHA?: string
  upstreamCommitSHA?: string
  uncommittedPaths?: string[]
  pullRequestRef?: string
  pullRequestURL?: string
  attachedProjects?: string[]
}

export interface ProjectCR extends KubeObject {
  metadata: KubeObject['metadata'] & {
    name: string
    uid?: string
    creationTimestamp?: string
    deletionTimestamp?: string
  }
  spec?: {
    displayName?: string
    description?: string
    template?: { name?: string }
    sourceWorkspaceRef?: string
    repository?: {
      repositoryRef?: string
      name?: string
      connectionRef?: string
      branch?: string
      path?: string
      includePaths?: string[]
      workflowFile?: string
      packagePrefix?: string
      publishMode?: 'direct' | 'pullRequest' | string
      baseBranch?: string
    }
    development?: ProjectDevelopmentSpec
    sharing?: { visibility?: string; accessMode?: string }
    model?: string
  }
  status?: {
    phase?: string
    updatedAt?: string
    previewURL?: string
    productionURL?: string
    model?: string
    conditions?: Array<{ type: string; status: string; reason?: string; message?: string }>
  }
}

export interface ProjectDevelopmentAddon {
  request: string
  displayName: string
  addon?: string
  phase?: string
  binding?: string
  message?: string
  problem?: string
  kubeconfigSecret?: string
}

export interface ProjectView extends ProjectSummary {
  sourceRevision?: number
  sourceWorkspaceRef?: string
  sourceWorkspace?: SourceWorkspaceView
  development?: ProjectDevelopmentSpec
  developmentAddon?: ProjectDevelopmentAddon
  setup?: {
    state?: string
    line?: string
    condition?: string
  }
  repository?: {
    canRetryCreation?: boolean
    ref?: string
    name?: string
    connectionRef?: string
    htmlURL?: string
    branch?: string
    path?: string
    includePaths?: string[]
    workflowFile?: string
    packagePrefix?: string
    publishMode?: 'direct' | 'pullRequest' | string
    baseBranch?: string
    status?: string
    message?: string
    ready?: boolean
    commits?: ProjectCommit[]
    commitsError?: string
  }
  sharing?: {
    preview?: { mode?: string }
    publishing?: { mode?: string }
    visibility?: string
    accessMode?: string
    publicURL?: string
  }
  thumbnail?: ProjectThumbnail
}

export type ProjectFileOwnership = 'owned' | 'shared' | 'sibling' | 'workspace'

export interface ProjectFileEntry {
  path: string
  name?: string
  dir?: boolean
  size?: number
  version?: string
  ownership?: ProjectFileOwnership
  ownerProject?: string
}

export interface ProjectFileList {
  files: ProjectFileEntry[]
  truncated?: boolean
  limit?: number
  scope?: string
}

export interface ProjectFileContent {
  path: string
  content: string
  encoding?: string
  size?: number
  version?: string
  binary?: boolean
  truncated?: boolean
}

export interface ProjectRestoreResult {
  commitSHA?: string
  written?: string[]
  deleted?: string[]
}

export interface ProjectRelease {
  id: string
  commitSHA?: string
  version?: string
  live?: boolean
  createdAt?: string
  status?: string
}

export interface ProjectPromotion {
  template?: string
  production?: {
    url?: string
    status?: string
    outputs?: { url?: string }
  }
  customDomain?: string
  edgeAvailable?: boolean
  commitSHA?: string
}

export interface ProjectAuthenticationEnvironment {
  environment: string
  instance: string
  runtimeExists: boolean
  configured: boolean
  runtimeReady: boolean
  reason?: string
  message?: string
}

export interface ProjectAuthentication {
  enabled: boolean
  supported: boolean
  supportReason: string
  supportMessage?: string
  environments?: ProjectAuthenticationEnvironment[]
  applicationVerified?: boolean
  message?: string
  appId?: string
}

export interface ProjectAuthenticationView {
  badge: { label: string; tone: 'success' | 'warning' | 'muted' }
  subtitle: string
  canToggle: boolean
}

export function describeProjectAuthentication(
  auth: ProjectAuthentication | null,
  opts: { loading: boolean; error: string; toggling: boolean },
): ProjectAuthenticationView {
  let badge: { label: string; tone: 'success' | 'warning' | 'muted' }
  const envs = auth?.environments ?? []
  if (!auth) {
    badge = { label: opts.loading ? 'LOADING' : 'UNKNOWN', tone: 'muted' }
  } else if (auth.enabled) {
    if (envs.some(env => env.runtimeExists && Boolean(env.message))) {
      badge = { label: 'ATTENTION', tone: 'warning' }
    } else if (envs.some(env => env.runtimeExists && !env.runtimeReady)) {
      badge = { label: 'CONFIGURING', tone: 'warning' }
    } else {
      badge = { label: 'ENABLED', tone: 'success' }
    }
  } else if (!auth.supported) {
    badge = { label: 'UNAVAILABLE', tone: 'muted' }
  } else {
    badge = { label: 'OFF', tone: 'muted' }
  }

  let subtitle = 'Sign users in through Railgrid and forward verified identity headers to app routes.'
  if (opts.error) {
    subtitle = opts.error
  } else if (!auth) {
    subtitle = 'Checking Railgrid Auth status…'
  } else if (!auth.enabled && !auth.supported) {
    subtitle = auth.supportMessage || 'This project template does not support Railgrid Auth.'
  } else if (auth.enabled) {
    const blocked = envs.find(env => env.runtimeExists && Boolean(env.message))
    if (blocked?.message) {
      subtitle = blocked.message
    } else if (envs.some(env => env.runtimeExists && !env.runtimeReady)) {
      subtitle = 'Railgrid Auth is enabled; updating runtime configuration…'
    }
  }

  const canToggle = Boolean(auth && !opts.toggling && (auth.enabled || auth.supported))
  return { badge, subtitle, canToggle }
}

export interface ProjectPromoteResult {
  releaseID?: string
  url?: string
  status?: string
}

export interface ProjectPreviewAccess {
  mode: 'private' | 'public' | 'restricted' | string
  previewURL?: string
  productionURL?: string
}

export interface DevelopmentPreviewAuthorization {
  ready?: boolean
  previewURL?: string
  message?: string
  reason?: string
}

export function projectSummaryFromCR(cr: ProjectCR): ProjectSummary {
  return {
    name: cr.metadata.name,
    uid: cr.metadata.uid,
    displayName: cr.spec?.displayName?.trim() || cr.metadata.name,
    description: cr.spec?.description,
    phase: cr.status?.phase,
    deleting: Boolean(cr.metadata.deletionTimestamp),
    template: cr.spec?.template?.name,
    createdAt: cr.metadata.creationTimestamp ?? '',
    updatedAt: cr.status?.updatedAt,
    previewURL: cr.status?.previewURL,
    productionURL: cr.status?.productionURL,
  }
}

export function projectStatusTag(project: Pick<ProjectSummary, 'phase' | 'productionURL' | 'deleting'>): { label: string; tone: 'success' | 'warning' | 'neutral' } {
  if (project.deleting) return { label: 'DELETING', tone: 'warning' }
  if (project.productionURL || project.phase?.toLowerCase() === 'live' || project.phase?.toLowerCase() === 'ready') {
    return project.productionURL ? { label: 'LIVE', tone: 'success' } : { label: 'DEV', tone: 'warning' }
  }
  return { label: 'DEV', tone: 'warning' }
}

function appsClient(ctx: RailgridContext): KubeClient {
  return createKubeClient({ fetch: ctx.fetch, cluster: ctx.cluster, fieldManager: 'railgrid-agents-studio' })
}

export interface ProjectVerbConflict {
  code?: string
  path?: string
  ownerProject?: string
  message?: string
  changedFiles?: string[]
}

interface Envelope<T> {
  result?: T
  error?: {
    code?: string
    message?: string
    details?: { conflict?: ProjectVerbConflict }
    conflict?: ProjectVerbConflict
  }
}

export function parseVerbResponse<T>(status: number, text: string, statusText = ''): T {
  let body: (Envelope<T> & { message?: string }) | undefined
  if (text.trim()) {
    try {
      body = JSON.parse(text) as Envelope<T> & { message?: string }
    } catch {
      if (status < 200 || status >= 300) {
        throw Object.assign(new Error(text.trim() || statusText || `HTTP ${status}`), { status })
      }
      throw new Error('Unexpected non-JSON response from apps API')
    }
  }
  const conflict = body?.error?.details?.conflict ?? body?.error?.conflict
  if (status < 200 || status >= 300) {
    throw Object.assign(
      new Error(body?.error?.message || body?.message || text.trim() || statusText || `HTTP ${status}`),
      { status, ...(conflict ? { conflict } : {}) },
    )
  }
  if (body && typeof body === 'object' && ('result' in body || 'error' in body)) {
    if (body.error) {
      throw Object.assign(
        new Error(body.error.message || body.error.code || 'Apps request failed'),
        { status, ...(conflict ? { conflict } : {}) },
      )
    }
    return body.result as T
  }
  return body as T
}

async function callVerb<T>(
  ctx: RailgridContext,
  resource: 'projects' | 'studios',
  name: string,
  verbName: string,
  opts: { method?: 'GET' | 'POST'; input?: unknown; query?: Record<string, string | number | boolean | undefined> } = {},
): Promise<T> {
  const path = kubeVerbPath(ctx.cluster, APPS_R[resource], name, verbName, { query: opts.query })
  const method = opts.method ?? (opts.input === undefined ? 'GET' : 'POST')
  const headers: Record<string, string> = { Accept: 'application/json' }
  let body: string | undefined
  if (opts.input !== undefined && method !== 'GET') {
    headers['Content-Type'] = 'application/json'
    body = JSON.stringify({ input: opts.input })
  }
  const res = await ctx.fetch(path, { method, headers, body, cache: 'no-store' })
  const text = await res.text()
  return parseVerbResponse<T>(res.status, text, res.statusText)
}

const ensuredStudios = new Set<string>()

export async function ensureStudio(ctx: RailgridContext): Promise<void> {
  if (!ctx?.cluster || ensuredStudios.has(ctx.cluster)) return
  const client = appsClient(ctx)
  try {
    await client.get(APPS_R.studios, STUDIO_NAME)
    ensuredStudios.add(ctx.cluster)
    return
  } catch {
    // Try creating when absent.
  }
  try {
    await client.create(APPS_R.studios, {
      apiVersion: `${APPS_GROUP}/${APPS_VERSION}`,
      kind: 'Studio',
      metadata: { name: STUDIO_NAME },
      spec: {},
    } as never)
    ensuredStudios.add(ctx.cluster)
  } catch {
    // Verb call below surfaces binding/readiness errors if still unavailable.
  }
}

export function isAppsUnavailableError(err: unknown): boolean {
  const status = (err as { status?: number } | null)?.status
  if (status === 404 || status === 503 || isKubeNotFound(err)) return true
  const msg = (err instanceof Error ? err.message : String(err)).toLowerCase()
  return (
    msg.includes('could not find the requested resource') ||
    msg.includes('no matches for kind') ||
    msg.includes('404') ||
    msg.includes('serviceunavailable')
  )
}

export async function listProjects(ctx: RailgridContext): Promise<{ items: ProjectSummary[]; available: boolean }> {
  try {
    const crList = await appsClient(ctx).listAll<ProjectCR>(APPS_R.projects)
    const items = crList
      .map(projectSummaryFromCR)
      .sort((a, b) => compareTimestampsDesc(a.updatedAt || a.createdAt, b.updatedAt || b.createdAt))
    return { items, available: true }
  } catch (err) {
    if (isAppsUnavailableError(err)) return { items: [], available: false }
    throw err
  }
}

export async function getProjectObject(ctx: RailgridContext, name: string): Promise<ProjectCR> {
  return appsClient(ctx).get<ProjectCR>(APPS_R.projects, name)
}

export async function getProjectView(ctx: RailgridContext, name: string): Promise<ProjectView> {
  return callVerb<ProjectView>(ctx, 'projects', name, 'view')
}

export async function listDevelopmentTemplates(ctx: RailgridContext): Promise<DevelopmentTemplate[]> {
  await ensureStudio(ctx)
  const body = await callVerb<{ templates?: DevelopmentTemplate[] }>(ctx, 'studios', STUDIO_NAME, 'development-template-list')
  return body?.templates ?? []
}

export interface SetProjectTemplateResult {
  template: string
  components?: Record<string, string>
  source?: 'inferred' | 'fallback' | string
  reason?: string
}

export async function setProjectTemplate(
  ctx: RailgridContext,
  name: string,
  input: { template?: string; auto?: boolean },
): Promise<SetProjectTemplateResult> {
  return callVerb<SetProjectTemplateResult>(ctx, 'projects', name, 'set-template', {
    method: 'POST',
    input,
  })
}

export async function getProjectThumbnail(
  ctx: RailgridContext,
  name: string,
  revision = '',
  signal?: AbortSignal,
): Promise<Blob> {
  const path = kubeVerbPath(ctx.cluster, APPS_R.projects, name, 'thumbnail', {
    query: { revision: revision || undefined },
  })
  const res = await ctx.fetch(path, {
    method: 'GET',
    headers: { Accept: 'image/*' },
    signal,
    cache: 'no-store',
  })
  if (!res.ok) {
    const msg = await res.text().catch(() => '')
    throw Object.assign(new Error(msg.trim() || res.statusText || `HTTP ${res.status}`), { status: res.status })
  }
  if (res.status === 204) {
    throw new Error('Project thumbnail is empty (HTTP 204).')
  }
  const contentType = (res.headers.get('content-type') || '').toLowerCase()
  if (!contentType.startsWith('image/')) {
    throw new Error(`Unexpected thumbnail content type: ${contentType || 'unknown'}`)
  }
  const blob = await res.blob()
  if (blob.size <= 0) {
    throw new Error('Project thumbnail response was empty.')
  }
  return blob
}

export interface ImportRepositoryProjectRef {
  name: string
  displayName?: string
  path?: string
  branch?: string
}

export interface ImportRepositoryOption {
  ref: string
  name?: string
  connectionRef?: string
  htmlURL?: string
  defaultBranch?: string
  projectCount?: number
  projects?: ImportRepositoryProjectRef[]
}

export interface MonorepoCandidateProject {
  path: string
  suggestedName: string
  displayName: string
  suggestedTemplate?: string
  includePaths?: string[]
  kind?: string
  existingProject?: string
  markers?: string[]
}

export interface MonorepoExistingProject {
  name: string
  displayName?: string
  path: string
  branch?: string
}

export interface MonorepoDiscoveryResult {
  repositoryRef: string
  branch?: string
  workspaceFiles?: string[]
  candidates: MonorepoCandidateProject[]
  existingProjects?: MonorepoExistingProject[]
}

export interface CreateProjectBody {
  name?: string
  displayName?: string
  description?: string
  prompt?: string
  templateName?: string
  existingRepositoryRef?: string
  branch?: string
  path?: string
  includePaths?: string[]
  workflowFile?: string
  packagePrefix?: string
  publishMode?: 'direct' | 'pullRequest' | string
  baseBranch?: string
  development?: ProjectDevelopmentSpec
}

export interface CodeConnectionOption {
  name: string
  owner?: string
  ready: boolean
}

export async function listImportRepositories(ctx: RailgridContext): Promise<ImportRepositoryOption[]> {
  await ensureStudio(ctx)
  const body = await callVerb<{ repositories?: ImportRepositoryOption[] }>(ctx, 'studios', STUDIO_NAME, 'import-repository-list')
  return body?.repositories ?? []
}

export async function discoverMonorepo(
  ctx: RailgridContext,
  input: { existingRepositoryRef: string; branch?: string },
): Promise<MonorepoDiscoveryResult> {
  await ensureStudio(ctx)
  const payload: Record<string, unknown> = {
    existingRepositoryRef: input.existingRepositoryRef.trim(),
  }
  if (input.branch?.trim()) payload.branch = input.branch.trim()
  const body = await callVerb<MonorepoDiscoveryResult>(ctx, 'studios', STUDIO_NAME, 'discover-monorepo', {
    method: 'POST',
    input: payload,
  })
  return {
    repositoryRef: body?.repositoryRef ?? input.existingRepositoryRef,
    ...(body?.branch ? { branch: body.branch } : {}),
    ...(body?.workspaceFiles ? { workspaceFiles: body.workspaceFiles } : {}),
    candidates: body?.candidates ?? [],
    ...(body?.existingProjects ? { existingProjects: body.existingProjects } : {}),
  }
}

const CODE_R = {
  connections: { group: 'code.railgrid.ai', version: 'v1alpha1', resource: 'connections' } as KubeResourceRef,
  repositories: { group: 'code.railgrid.ai', version: 'v1alpha1', resource: 'repositories' } as KubeResourceRef,
}

export async function listCodeConnections(ctx: RailgridContext): Promise<CodeConnectionOption[]> {
  const client = createKubeClient({ fetch: ctx.fetch, cluster: ctx.cluster, fieldManager: 'railgrid-agents-studio' })
  const items = await client.listAll<KubeObject & CodeConnectionObject>(CODE_R.connections)
  return normalizeCodeConnections(items)
}

export async function registerExistingRepository(
  ctx: RailgridContext,
  input: { connectionRef: string; owner: string; repo: string; connectionOwner?: string },
): Promise<{ ref: string; name: string }> {
  const client = createKubeClient({ fetch: ctx.fetch, cluster: ctx.cluster, fieldManager: 'railgrid-agents-studio' })
  return registerExistingCodeRepository({
    listRepositories: () => client.listAll<KubeObject & CodeRepositoryObject>(CODE_R.repositories),
    createRepository: manifest => client.create<KubeObject & CodeRepositoryObject>(CODE_R.repositories, manifest as never),
  }, input)
}

export async function createProject(
  ctx: RailgridContext,
  body: CreateProjectBody,
): Promise<ProjectView> {
  await ensureStudio(ctx)
  return callVerb<ProjectView>(ctx, 'studios', STUDIO_NAME, 'create-project', {
    method: 'POST',
    input: body,
  })
}

export async function createProjectStream(
  ctx: RailgridContext,
  body: CreateProjectBody,
  onStatus?: (message: string) => void,
  signal?: AbortSignal,
): Promise<ProjectView> {
  await ensureStudio(ctx)
  const path = kubeVerbPath(ctx.cluster, APPS_R.studios, STUDIO_NAME, 'create-project-stream')
  const res = await ctx.fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream' },
    body: JSON.stringify({ input: body }),
    signal,
    cache: 'no-store',
  })
  if (!res.ok) {
    const text = await res.text().catch(() => '')
    parseVerbResponse<ProjectView>(res.status, text, res.statusText)
  }
  return readCreateProjectStream<ProjectView>(res.body, {
    onStatus,
    signal,
    defaultErrorMessage: 'Project creation failed.',
  })
}

export interface ProjectUploadResultFile {
  path: string
  size: number
  version: string
  binary?: boolean
}

export async function uploadProjectFiles(
  ctx: RailgridContext,
  projectName: string,
  body: {
    dir?: string
    overwrite?: boolean
    expectedVersions?: Record<string, string>
    files: ReadonlyArray<{ name: string; content: string; encoding?: 'base64' }>
  },
): Promise<{ files: ProjectUploadResultFile[] }> {
  const input: Record<string, unknown> = { files: body.files }
  if (body.dir) input.dir = body.dir
  if (body.overwrite) input.overwrite = true
  if (body.expectedVersions && Object.keys(body.expectedVersions).length) {
    input.expectedVersions = body.expectedVersions
  }
  return callVerb<{ files: ProjectUploadResultFile[] }>(ctx, 'projects', projectName, 'files-upload', {
    method: 'POST',
    input,
  })
}

export interface ProjectMonorepoPatch {
  branch?: string | null
  path?: string | null
  includePaths?: string[] | null
  workflowFile?: string | null
  packagePrefix?: string | null
  publishMode?: 'direct' | 'pullRequest' | string | null
  baseBranch?: string | null
  development?: {
    installCommand?: string | null
    startCommand?: string | null
    watchPaths?: string[] | null
  } | null
}

export async function updateProjectMonorepoConfig(
  ctx: RailgridContext,
  name: string,
  patch: ProjectMonorepoPatch,
  uid?: string,
): Promise<ProjectCR> {
  const repositoryPatch: Record<string, unknown> = {}
  if ('branch' in patch) repositoryPatch.branch = patch.branch?.trim() || null
  if ('path' in patch) repositoryPatch.path = patch.path?.trim() || '.'
  if ('includePaths' in patch) {
    const clean = (patch.includePaths ?? []).map(p => p.trim()).filter(Boolean)
    repositoryPatch.includePaths = clean.length ? clean : null
  }
  if ('workflowFile' in patch) repositoryPatch.workflowFile = patch.workflowFile?.trim() || null
  if ('packagePrefix' in patch) repositoryPatch.packagePrefix = patch.packagePrefix?.trim() || null
  if ('publishMode' in patch) repositoryPatch.publishMode = patch.publishMode?.trim() || null
  if ('baseBranch' in patch) repositoryPatch.baseBranch = patch.baseBranch?.trim() || null

  const spec: Record<string, unknown> = {}
  if (Object.keys(repositoryPatch).length) spec.repository = repositoryPatch
  if ('development' in patch) {
    if (!patch.development) {
      spec.development = null
    } else {
      const devPatch: Record<string, unknown> = {}
      if ('installCommand' in patch.development) devPatch.installCommand = patch.development.installCommand?.trim() || null
      if ('startCommand' in patch.development) devPatch.startCommand = patch.development.startCommand?.trim() || null
      if ('watchPaths' in patch.development) {
        const clean = (patch.development.watchPaths ?? []).map(p => p.trim()).filter(Boolean)
        devPatch.watchPaths = clean.length ? clean : null
      }
      if (Object.keys(devPatch).length) spec.development = devPatch
    }
  }

  return appsClient(ctx).patch<ProjectCR>(APPS_R.projects, name, {
    ...(uid ? { metadata: { uid } } : {}),
    spec,
  }, { type: 'merge' })
}

export async function updateProjectDetails(
  ctx: RailgridContext,
  name: string,
  details: { displayName: string; description?: string },
  uid?: string,
): Promise<ProjectCR> {
  return appsClient(ctx).patch<ProjectCR>(APPS_R.projects, name, {
    ...(uid ? { metadata: { uid } } : {}),
    spec: { displayName: details.displayName, description: details.description ?? '' },
  }, { type: 'merge' })
}

export async function deleteProject(ctx: RailgridContext, name: string, uid?: string): Promise<void> {
  await appsClient(ctx).delete(APPS_R.projects, name, uid ? { preconditions: { uid } } : undefined)
}

export async function authorizeDevelopmentPreview(ctx: RailgridContext, name: string): Promise<DevelopmentPreviewAuthorization> {
  return callVerb<DevelopmentPreviewAuthorization>(ctx, 'projects', name, 'authorize-development-preview', {
    method: 'POST',
    input: {},
  })
}

export async function requestDevelopmentAddon(ctx: RailgridContext, name: string): Promise<ProjectDevelopmentAddon> {
  return callVerb<ProjectDevelopmentAddon>(ctx, 'projects', name, 'request-development-addon', {
    method: 'POST',
    input: {},
  })
}

// DevelopmentProcess is one sandbox component's process, from
// development-status: whether the code in a Ready sandbox actually runs.
export interface DevelopmentProcess {
  configured: boolean
  running: boolean
  portReachable: boolean
  attempt?: number
  logTail?: string
  error?: string
}

export async function getDevelopmentProcesses(ctx: RailgridContext, name: string): Promise<Record<string, DevelopmentProcess>> {
  const body = await callVerb<{ developmentProcesses?: Record<string, DevelopmentProcess> }>(ctx, 'projects', name, 'development-status')
  return body?.developmentProcesses ?? {}
}

export async function getPreviewAccess(ctx: RailgridContext, name: string): Promise<ProjectPreviewAccess> {
  return callVerb<ProjectPreviewAccess>(ctx, 'projects', name, 'preview')
}

export async function setPreviewAccess(
  ctx: RailgridContext,
  name: string,
  mode: 'private' | 'public' | 'restricted',
): Promise<ProjectPreviewAccess> {
  return callVerb<ProjectPreviewAccess>(ctx, 'projects', name, 'preview', {
    method: 'POST',
    input: { mode },
  })
}

export async function listProjectFiles(
  ctx: RailgridContext,
  name: string,
  opts?: { scope?: 'closure' | 'workspace' },
): Promise<ProjectFileList> {
  return callVerb<ProjectFileList>(ctx, 'projects', name, 'file-list', {
    query: opts?.scope === 'workspace' ? { scope: 'workspace' } : undefined,
  })
}

export async function readProjectFile(ctx: RailgridContext, name: string, path: string): Promise<ProjectFileContent> {
  return callVerb<ProjectFileContent>(ctx, 'projects', name, 'files-content', { query: { path } })
}

export async function readProjectFileVersion(ctx: RailgridContext, name: string, filePath: string): Promise<string> {
  const path = kubeVerbPath(ctx.cluster, APPS_R.projects, name, 'files-raw', { query: { path: filePath } })
  const res = await ctx.fetch(path, { method: 'HEAD', cache: 'no-store' })
  if (!res.ok) {
    throw Object.assign(
      new Error(res.statusText || `HTTP ${res.status}`),
      { status: res.status },
    )
  }
  const raw = (res.headers.get('etag') ?? '').trim()
  return raw.replace(/^W\//, '').replace(/^"+|"+$/g, '').trim()
}

export async function readProjectFileBlob(
  ctx: RailgridContext,
  name: string,
  filePath: string,
  signal?: AbortSignal,
): Promise<{ blob: Blob; size: number; contentType: string }> {
  const path = kubeVerbPath(ctx.cluster, APPS_R.projects, name, 'files-raw', { query: { path: filePath } })
  const res = await ctx.fetch(path, { method: 'GET', signal, cache: 'no-store' })
  if (!res.ok) {
    const msg = await res.text().catch(() => '')
    throw Object.assign(
      new Error(msg.trim() || res.statusText || `HTTP ${res.status}`),
      { status: res.status },
    )
  }
  const blob = await res.blob()
  const contentLength = res.headers.get('content-length')
  const parsedLength = contentLength ? Number(contentLength) : NaN
  return {
    blob,
    size: Number.isFinite(parsedLength) ? parsedLength : blob.size,
    contentType: res.headers.get('content-type') || blob.type || '',
  }
}

export async function restoreProjectCheckpoint(
  ctx: RailgridContext,
  name: string,
  commitSHA: string,
  expectedSourceRevision: number,
): Promise<ProjectRestoreResult> {
  return callVerb<ProjectRestoreResult>(ctx, 'projects', name, 'restore-workspace', {
    method: 'POST',
    input: { commitSHA, expectedSourceRevision },
  })
}

export async function getPromotion(ctx: RailgridContext, name: string): Promise<ProjectPromotion> {
  return callVerb<ProjectPromotion>(ctx, 'projects', name, 'promotion')
}

export async function listReleases(ctx: RailgridContext, name: string): Promise<ProjectRelease[]> {
  const res = await callVerb<{ items?: ProjectRelease[] }>(ctx, 'projects', name, 'release-list')
  return res?.items ?? []
}

export async function promoteProject(ctx: RailgridContext, name: string, commitSHA?: string): Promise<ProjectPromoteResult> {
  const input: Record<string, unknown> = {}
  if (commitSHA?.trim()) input.commitSHA = commitSHA.trim()
  return callVerb<ProjectPromoteResult>(ctx, 'projects', name, 'promote', {
    method: 'POST',
    input,
  })
}

export async function getProjectAuthentication(ctx: RailgridContext, name: string): Promise<ProjectAuthentication> {
  return callVerb<ProjectAuthentication>(ctx, 'projects', name, 'authentication')
}

export async function setProjectAuthentication(
  ctx: RailgridContext,
  name: string,
  enabled: boolean,
): Promise<ProjectAuthentication> {
  return callVerb<ProjectAuthentication>(ctx, 'projects', name, 'authentication', {
    method: 'POST',
    input: { enabled },
  })
}
