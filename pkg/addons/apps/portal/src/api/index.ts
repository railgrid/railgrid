// The pages' data module: v1 App Studio's `api`, method for method, on the
// v2 wire (./client.ts). The pages ported from v1 call it as they did; what
// changed is underneath:
//
//   - a verb's body is {"input": <v1 body>} and its answer the envelope, so a
//     method returns the envelope's result;
//   - every success is 200 (v1's 201 and 204 are gone): files-content writes
//     say whether they created the file in `created`;
//   - files-upload is JSON with each file base64, not multipart;
//   - files-content's PUT body is {"content","encoding"}, its preconditions
//     still If-Match / If-None-Match;
//   - `plan` runs on the Studio's model (the workspace's default when the
//     Studio names none), and the caller must hold use on it;
//   - sharing, publishing and Railgrid Auth are sharing.ts's, which writes
//     the grants as the person signed in; integrations are integrations.ts's.
//     Not here: attachments, model discovery and test, spend. Model settings
//     are the ai add-on's pages.

import { isKubeNotFound, type KubeObject } from '@portal/portalkit/kube'
import type {
  DevelopmentTemplate,
  ImportRepository,
  Project,
  ProjectAssistantSkill,
  ProjectAssistantSkillDetail,
  ProjectAssistantSkillExport,
  ProjectAssistantSkillPackage,
  ProjectAssistantSkillResource,
  ProjectAssistantSkillsResponse,
  ProjectCheckpoints,
  ProjectFileContent,
  ProjectFileList,
  ProjectFileWriteResult,
  ProjectMemory,
  ProjectPlan,
  ProjectPreviewAccess,
  ProjectPromoteResult,
  ProjectPromotionReadiness,
  ProjectRelease,
  ProjectReleasesResponse,
  ProjectRestoreResult,
  RailgridContext,
} from '../types'
import type { ProjectCreateReadiness } from '../createReadiness'
import {
  classifyProjectFileError,
  projectFileErrorMessage,
  type ProjectFileErrorReason,
  type ProjectFileWriteIntent,
} from '../projectFiles'
import {
  GROUP,
  ProjectAPIInitializingError,
  ProjectAPIRequestError,
  R,
  STUDIO_NAME,
  VERSION,
  ensureStudio,
  kubeClient,
  parseFailure,
  projectVerb,
  projectVerbPath,
  rawVerb,
  readSSE,
  studioVerb,
  unwrapEnvelope,
  type VerbErrorDetails,
} from './client'

export {
  ProjectAPIInitializingError,
  ProjectAPIRequestError,
  isProjectAPIInitializingError,
  isProjectAPINotFoundError,
  errorMessage,
} from './client'

// ---- file errors ---------------------------------------------------------------

/** A workspace file request failed; reason drives recovery (overwrite, refresh). */
// Its reason is the file reason v1's pages switch on (exists, changed,
// busy, ...); the server's own code is in code.
export class ProjectFileRequestError extends ProjectAPIRequestError {
  declare readonly reason: ProjectFileErrorReason
  readonly code: string
  readonly detail: string
  readonly changedFiles: string[]
  constructor(message: string, status: number, reason: ProjectFileErrorReason, detail: string, changedFiles: string[] = [], code = '', details?: VerbErrorDetails) {
    super(message, status, reason, false, details)
    this.name = 'ProjectFileRequestError'
    this.code = code
    this.detail = detail
    this.changedFiles = changedFiles
  }
}

export function isProjectFileRequestError(err: unknown): err is ProjectFileRequestError {
  return err instanceof ProjectFileRequestError
}

// projectFileError reads a failed file answer: the envelope's error, its
// status and code, classified as v1 did (exists, stale, conflict, ...).
export function projectFileError(status: number, text: string, intent: ProjectFileWriteIntent, statusText = ''): Error {
  const failure = parseFailure(status, text, statusText)
  if (failure instanceof ProjectAPIInitializingError) return failure
  const detail = failure.message
  const code = failure instanceof ProjectAPIRequestError ? failure.reason : ''
  // The conflict detail is v1's conflict {code, changedFiles}: the
  // workspace's code and the paths that changed under the caller.
  const conflict = failure instanceof ProjectAPIRequestError ? failure.details?.conflict : undefined
  const changedFiles = conflict?.changedFiles ?? []
  const fileReason = classifyProjectFileError(status, detail, intent, { code: conflict?.code, changedFiles })
  return new ProjectFileRequestError(projectFileErrorMessage(fileReason, detail), status, fileReason, detail, changedFiles, code,
    failure instanceof ProjectAPIRequestError ? failure.details : undefined)
}

function exactProjectFileVersion(version: string | undefined): string | null {
  const exact = version?.trim() ?? ''
  if (!exact || exact === '*' || exact.startsWith('W/') || exact.includes(',')) return null
  return exact
}

// ---- file bodies -----------------------------------------------------------------

const BASE64_CHUNK = 0x8000

export function bytesToBase64(bytes: Uint8Array): string {
  let binary = ''
  for (let i = 0; i < bytes.length; i += BASE64_CHUNK) {
    binary += String.fromCharCode(...bytes.subarray(i, i + BASE64_CHUNK))
  }
  return btoa(binary)
}

// fileContentBody is a file's bytes as a v2 body carries them: UTF-8 text as
// it is, anything else base64.
export async function fileContentBody(body: Blob | string): Promise<{ content: string; encoding?: 'base64' }> {
  if (typeof body === 'string') return { content: body }
  const bytes = new Uint8Array(await body.arrayBuffer())
  try {
    const text = new TextDecoder('utf-8', { fatal: true }).decode(bytes)
    if (!text.includes('\u0000')) return { content: text }
  } catch {
    // not UTF-8
  }
  return { content: bytesToBase64(bytes), encoding: 'base64' }
}

function projectFileWriteResult(value: unknown, path: string): ProjectFileWriteResult & { created?: boolean } {
  const v = (value && typeof value === 'object' ? value : {}) as Partial<ProjectFileWriteResult> & { created?: unknown }
  return {
    path: typeof v.path === 'string' ? v.path : path,
    size: typeof v.size === 'number' ? v.size : 0,
    ...(typeof v.version === 'string' ? { version: v.version } : {}),
    ...(typeof v.binary === 'boolean' ? { binary: v.binary } : {}),
    ...(typeof v.created === 'boolean' ? { created: v.created } : {}),
  }
}

// ---- skills (v1's normalizers, kept) ----------------------------------------------

function normalizeAssistantSkill(value: ProjectAssistantSkill): ProjectAssistantSkill {
  const raw = (value && typeof value === 'object' ? value : {}) as ProjectAssistantSkill & Record<string, unknown>
  const scope = typeof raw.scope === 'string' ? raw.scope : typeof raw.source === 'string' ? raw.source : ''
  const packageName = typeof raw.packageName === 'string' && raw.packageName
    ? raw.packageName
    : typeof raw.packagePath === 'string'
      ? raw.packagePath
      : typeof raw.id === 'string' && raw.id.includes(':')
        ? raw.id.slice(raw.id.indexOf(':') + 1)
        : ''
  const id = typeof raw.id === 'string' && raw.id.trim() ? raw.id : `${scope || 'project'}:${packageName}`
  const digest = typeof raw.digest === 'string'
    ? raw.digest
    : typeof raw.sha256 === 'string'
      ? raw.sha256
      : typeof raw.contentDigest === 'string'
        ? raw.contentDigest
        : ''
  const contentDigest = typeof raw.contentDigest === 'string' ? raw.contentDigest : digest
  const resources = Array.isArray(raw.resources)
    ? raw.resources
      .filter((resource) => !!resource && typeof resource === 'object')
      .map((resource) => {
        const item = resource as ProjectAssistantSkillResource & Record<string, unknown>
        return {
          path: typeof item.path === 'string' ? item.path : '',
          ...(typeof item.size === 'number' ? { size: item.size } : {}),
          ...(typeof item.digest === 'string' ? { digest: item.digest } : {}),
        }
      })
      .filter((resource) => resource.path)
    : undefined
  return {
    id,
    name: typeof raw.name === 'string' ? raw.name : packageName || id,
    description: typeof raw.description === 'string' ? raw.description : '',
    scope,
    ...(typeof raw.enabled === 'boolean' ? { enabled: raw.enabled } : {}),
    ...(typeof raw.editable === 'boolean' ? { editable: raw.editable } : { editable: scope === 'project' }),
    ...(packageName ? { packageName } : {}),
    ...(typeof raw.version === 'string' ? { version: raw.version } : typeof raw.packageVersion === 'string' ? { version: raw.packageVersion } : {}),
    ...(digest ? { digest } : {}),
    ...(contentDigest ? { contentDigest } : {}),
    ...(resources?.length ? { resources } : {}),
    ...(typeof raw.status === 'string' ? { status: raw.status } : {}),
  }
}

function normalizeAssistantSkillDetail(value: ProjectAssistantSkillDetail | ProjectAssistantSkill): ProjectAssistantSkillDetail {
  const raw = (value && typeof value === 'object' ? value : {}) as ProjectAssistantSkillDetail & Record<string, unknown>
  const normalized = normalizeAssistantSkill(raw)
  const instructions = typeof raw.instructions === 'string'
    ? raw.instructions
    : typeof raw.content === 'string'
      ? raw.content
      : typeof raw.body === 'string'
        ? raw.body
        : typeof raw.authorInstructions === 'string'
          ? raw.authorInstructions
          : ''
  const resources = Array.isArray(raw.resources)
    ? raw.resources
      .filter((resource) => !!resource && typeof resource === 'object')
      .map((resource) => {
        const item = resource as ProjectAssistantSkillResource & Record<string, unknown>
        return {
          path: typeof item.path === 'string' ? item.path : '',
          ...(typeof item.size === 'number' ? { size: item.size } : {}),
          ...(typeof item.digest === 'string' ? { digest: item.digest } : {}),
          ...(typeof item.content === 'string' ? { content: item.content } : {}),
        }
      })
      .filter((resource) => resource.path)
    : undefined
  return {
    ...normalized,
    ...(instructions ? { instructions } : {}),
    ...(resources?.length ? { resources } : {}),
    ...(typeof raw.content === 'string' ? { content: raw.content } : {}),
    ...(typeof raw.authorInstructions === 'string' ? { authorInstructions: raw.authorInstructions } : {}),
  }
}

function normalizeAssistantSkillPackage(value: ProjectAssistantSkillPackage): ProjectAssistantSkillPackage {
  return {
    packageName: value.packageName.trim(),
    name: value.name.trim(),
    description: value.description.trim(),
    instructions: value.instructions,
    resources: (value.resources ?? [])
      .filter((resource) => resource && typeof resource.path === 'string')
      .map((resource) => ({ path: resource.path.trim(), content: resource.content ?? '' }))
      .filter((resource) => resource.path),
  }
}

function normalizeExportPackage(value: unknown, fallback?: Record<string, unknown>): ProjectAssistantSkillPackage | undefined {
  if (!value || typeof value !== 'object') return undefined
  const raw = value as Record<string, unknown>
  const packageName = typeof raw.packageName === 'string'
    ? raw.packageName
    : typeof fallback?.packageName === 'string' ? fallback.packageName : ''
  const name = typeof raw.name === 'string' ? raw.name : typeof fallback?.name === 'string' ? fallback.name : packageName
  const description = typeof raw.description === 'string' ? raw.description : typeof fallback?.description === 'string' ? fallback.description : ''
  const instructions = typeof raw.instructions === 'string'
    ? raw.instructions
    : typeof raw.content === 'string'
      ? raw.content
      : typeof fallback?.instructions === 'string' ? fallback.instructions : ''
  const resourcesValue = Array.isArray(raw.resources)
    ? raw.resources
    : Array.isArray(raw.files) ? raw.files : Array.isArray(fallback?.files) ? fallback.files : []
  const resources = (resourcesValue as unknown[])
    .filter((resource) => !!resource && typeof resource === 'object')
    .map((resource) => {
      const item = resource as Record<string, unknown>
      return {
        path: typeof item.path === 'string' ? item.path.trim() : '',
        content: typeof item.content === 'string' ? item.content : '',
      }
    })
    .filter((resource) => resource.path)
  if (!packageName && !name && !description && !instructions && resources.length === 0) return undefined
  return normalizeAssistantSkillPackage({ packageName, name, description, instructions, resources })
}

function normalizeAssistantSkillExport(value: Record<string, unknown>): ProjectAssistantSkillExport {
  const nested = value.package && typeof value.package === 'object' ? value.package : null
  const packageValue = nested ?? value
  const packageData = normalizeExportPackage(packageValue, nested ? undefined : value)
  return {
    ...(typeof value.filename === 'string' ? { filename: value.filename } : {}),
    ...(typeof value.content === 'string' ? { content: value.content } : {}),
    ...(packageData ? { package: packageData } : {}),
  }
}

// ---- the kinds ---------------------------------------------------------------------

// ProjectCR is the Project as kcp serves it. The list needs only what the
// object carries; the joined view (repository, commits, source revision,
// thumbnail) is the `view` verb.
export interface ProjectCR extends KubeObject {
  spec?: {
    displayName?: string
    description?: string
    template?: { name?: string }
    repository?: { repositoryRef?: string; name?: string; connectionRef?: string; adopted?: boolean }
    memory?: ProjectMemory
    sharing?: Project['sharing']
    environments?: unknown[]
    // model is a person's choice of the ai.railgrid.ai Model the project's
    // assistant runs on; empty, the controller picks one (status.model).
    model?: string
  }
  status?: {
    phase?: string
    updatedAt?: string
    serviceAccount?: { namespace: string; name: string }
    // model is the Model the controller assigned: spec.model, else the
    // Studio's default, else the workspace's default, else the first Ready.
    model?: string
    conditions?: Array<{ type: string; status: string; reason?: string; message?: string; observedGeneration?: number }>
  }
}

export function projectFromCR(object: ProjectCR): Project {
  return {
    name: object.metadata.name,
    uid: object.metadata.uid,
    displayName: object.spec?.displayName ?? object.metadata.name,
    description: object.spec?.description,
    phase: object.status?.phase,
    deleting: Boolean(object.metadata.deletionTimestamp),
    template: object.spec?.template?.name,
    sharing: object.spec?.sharing,
    createdAt: object.metadata.creationTimestamp ?? '',
    updatedAt: object.status?.updatedAt,
  }
}

export interface StudioService {
  disabled?: boolean
  size?: string
}

export interface StudioCR extends KubeObject {
  spec?: { search?: StudioService; browser?: StudioService; defaultModel?: string }
  status?: {
    phase?: string
    search?: { instance?: string; phase?: string; reason?: string }
    browser?: { instance?: string; phase?: string; reason?: string }
    updatedAt?: string
    conditions?: Array<{ type: string; status: string; reason?: string; message?: string; lastTransitionTime?: string }>
  }
}

// ModelCR is an ai.railgrid.ai Model, as far as these pages read it.
export interface ModelCR extends KubeObject {
  spec?: { displayName?: string; providerRef?: { name?: string }; model?: string; reasoningEffort?: string; [key: string]: unknown }
  status?: { phase?: string; conditions?: Array<{ type: string; status: string; reason?: string; message?: string }> }
}

export interface ProjectCreateBody {
  name?: string
  displayName?: string
  description?: string
  prompt?: string
  templateName?: string
  connectionRef?: string
  repositoryMode?: 'auto' | 'none' | 'create'
  existingRepositoryRef?: string
}


export const api = {
  // ---- projects ---------------------------------------------------------------

  // Projects are bound objects: listing them is a kube read, authorized by
  // kcp as the signed-in user.
  async listProjects(ctx: RailgridContext | null): Promise<Project[]> {
    const items = await kubeClient(ctx).listAll<ProjectCR>(R.projects)
    return items.map(projectFromCR)
  },

  async getProjectObject(ctx: RailgridContext | null, name: string): Promise<ProjectCR> {
    return kubeClient(ctx).get<ProjectCR>(R.projects, name)
  },

  async getProject(ctx: RailgridContext | null, name: string, options: { timeoutMS?: number; timeoutMessage?: string } = {}): Promise<Project> {
    return projectVerb<Project>(ctx, name, 'view', options)
  },

  async getProjectThumbnail(ctx: RailgridContext | null, name: string, revision = '', signal?: AbortSignal): Promise<Blob> {
    const res = await rawVerb(ctx, 'projects', name, 'thumbnail', { query: { revision: revision || undefined }, signal, headers: { Accept: 'image/*' } })
    if (!res.ok) throw parseFailure(res.status, await res.text().catch(() => ''), res.statusText || 'project thumbnail is unavailable')
    return res.blob()
  },

  async getCheckpoints(ctx: RailgridContext | null, name: string): Promise<ProjectCheckpoints> {
    return projectVerb<ProjectCheckpoints>(ctx, name, 'checkpoints')
  },

  // updateProjectDetails writes spec.displayName / spec.description on the
  // Project with a merge patch guarded by its UID, then reads the view back.
  async updateProjectDetails(ctx: RailgridContext | null, name: string, details: { displayName: string; description?: string }, uid: string): Promise<Project> {
    await kubeClient(ctx).patch(R.projects, name, {
      metadata: { uid },
      spec: { displayName: details.displayName, description: details.description ?? '' },
    }, { type: 'merge' })
    return api.getProject(ctx, name)
  },

  // updateProjectMemory writes spec.memory (goals, requirements, constraints).
  async updateProjectMemory(ctx: RailgridContext | null, name: string, memory: Required<ProjectMemory>, uid: string): Promise<Project> {
    await kubeClient(ctx).patch(R.projects, name, { metadata: { uid }, spec: { memory } }, { type: 'merge' })
    return api.getProject(ctx, name)
  },

  // setProjectModel writes spec.model, the Model the project's assistant runs
  // on; an empty one clears it, and the controller assigns one itself.
  async setProjectModel(ctx: RailgridContext | null, name: string, model: string, uid: string): Promise<ProjectCR> {
    return kubeClient(ctx).patch<ProjectCR>(R.projects, name, { metadata: { uid }, spec: { model: model.trim() || null } }, { type: 'merge' })
  },

  // deleteProject deletes the Project; its finalizer tears the rest down.
  // deleteRepository asks the finalizer to delete a repository App Studio
  // created (an adopted one never is).
  async deleteProject(ctx: RailgridContext | null, name: string, uid: string, options: { deleteRepository?: boolean } = {}): Promise<void> {
    const expectedUID = uid.trim()
    if (!expectedUID) throw new ProjectAPIRequestError('project UID is required before deleting', 400)
    const client = kubeClient(ctx)
    if (options.deleteRepository) {
      await client.patch(R.projects, name, { metadata: { annotations: { [`${GROUP}/delete-repository`]: 'true' } } }, { type: 'merge' })
    }
    await client.delete(R.projects, name, { preconditions: { uid: expectedUID } })
  },

  // awaitProjectDeleted polls until the Project is gone or replaced.
  async awaitProjectDeleted(ctx: RailgridContext | null, name: string, uid: string, options: { timeoutMS?: number; intervalMS?: number } = {}): Promise<boolean> {
    const expectedUID = uid.trim()
    const client = kubeClient(ctx)
    const deadline = Date.now() + (options.timeoutMS ?? 30_000)
    const intervalMS = options.intervalMS ?? 500
    for (;;) {
      try {
        const current = await client.get<KubeObject>(R.projects, name)
        if (expectedUID && current.metadata?.uid && current.metadata.uid !== expectedUID) return true
      } catch (e) {
        if (isKubeNotFound(e)) return true
        throw e
      }
      if (Date.now() >= deadline) return false
      await new Promise((resolve) => setTimeout(resolve, intervalMS))
    }
  },

  // ---- creating ---------------------------------------------------------------

  async getProjectCreateReadiness(ctx: RailgridContext | null): Promise<ProjectCreateReadiness> {
    return studioVerb<ProjectCreateReadiness>(ctx, 'create-readiness')
  },

  async listDevelopmentTemplates(ctx: RailgridContext | null): Promise<DevelopmentTemplate[]> {
    const body = await studioVerb<{ templates?: DevelopmentTemplate[] }>(ctx, 'development-templates')
    return body?.templates ?? []
  },

  async listImportRepositories(ctx: RailgridContext | null): Promise<ImportRepository[]> {
    const body = await studioVerb<{ repositories?: ImportRepository[] }>(ctx, 'import-repositories')
    return body?.repositories ?? []
  },

  // planProject is what a project would be, planned from a request by a
  // model (a proposed name, the recommended template, whether starter code is
  // attached), created from nothing: the wizard's confirm step.
  async planProject(ctx: RailgridContext | null, body: { prompt?: string; templateName?: string }): Promise<ProjectPlan> {
    return studioVerb<ProjectPlan>(ctx, 'plan', { method: 'POST', input: body })
  },

  async createProject(ctx: RailgridContext | null, body: ProjectCreateBody): Promise<Project> {
    return studioVerb<Project>(ctx, 'create-project', { method: 'POST', input: body })
  },

  // createProjectStream creates a project over SSE, reporting each step
  // (status) to onStatus, and resolves with the created project's view.
  async createProjectStream(ctx: RailgridContext | null, body: ProjectCreateBody, onStatus: (message: string) => void, signal?: AbortSignal): Promise<Project> {
    await ensureStudio(ctx)
    const res = await rawVerb(ctx, 'studios', STUDIO_NAME, 'create-project-stream', {
      method: 'POST', input: body, signal, headers: { Accept: 'text/event-stream' },
    })
    if (!res.ok) throw parseFailure(res.status, await res.text().catch(() => ''), res.statusText)
    if (!res.body) throw new ProjectAPIRequestError('project create stream has no body', 502)
    let state = createStreamInitialState()
    for await (const frame of readSSE(res.body, signal)) {
      const next = reduceCreateStream(state, frame.event ?? 'message', frame.data)
      if (next.statuses.length > state.statuses.length) onStatus(next.lastStatus)
      state = next
    }
    if (state.failure) throw new Error(state.failure)
    if (!state.created) throw new Error('project creation stream ended without a project')
    return state.created
  },

  // captureAnnotation takes the picture of an annotated preview element in
  // the Studio's browser, kept as the caller's draft image attachment: the
  // annotation's attachmentID on the next message.
  async captureAnnotation(ctx: RailgridContext | null, name: string, input: { pagePath: string; viewport: { width: number; height: number }; target: Record<string, unknown> }): Promise<{ id: string; filename: string; contentType: string }> {
    return projectVerb(ctx, name, 'annotation-capture', { method: 'POST', input, timeoutMS: 60_000 })
  },

  async connectProjectRepository(ctx: RailgridContext | null, project: string, connectionRef: string, retry?: { retryRepositoryRef: string; projectUID: string }): Promise<Project> {
    return projectVerb<Project>(ctx, project, 'set-repository', { method: 'POST', input: { connectionRef, ...retry } })
  },

  async setProjectTemplate(ctx: RailgridContext | null, name: string, template: string): Promise<{ template: string; components: Record<string, string> }> {
    return projectVerb(ctx, name, 'set-template', { method: 'POST', input: { template } })
  },

  async reseedScaffold(ctx: RailgridContext | null, name: string): Promise<{ template: string; scaffold: { repository: string; ref?: string }; seeded: number }> {
    return projectVerb(ctx, name, 'scaffold', { method: 'POST', input: {} })
  },

  async hydrateWorkspace(ctx: RailgridContext | null, name: string, ref = ''): Promise<{ repositoryRef: string; ref?: string; commitSHA?: string; written?: string[]; sourceRevision?: number; skipped?: string[] }> {
    return projectVerb(ctx, name, 'hydrate-workspace', { method: 'POST', input: ref ? { ref } : {} })
  },

  async restoreWorkspace(ctx: RailgridContext | null, name: string, commitSHA: string, expectedSourceRevision: number): Promise<ProjectRestoreResult> {
    return projectVerb<ProjectRestoreResult>(ctx, name, 'restore-workspace', { method: 'POST', input: { commitSHA, expectedSourceRevision } })
  },

  // ---- files ------------------------------------------------------------------

  async listProjectFiles(ctx: RailgridContext | null, name: string): Promise<ProjectFileList> {
    return projectVerb<ProjectFileList>(ctx, name, 'files')
  },

  async readProjectFile(ctx: RailgridContext | null, name: string, path: string): Promise<ProjectFileContent> {
    const res = await rawVerb(ctx, 'projects', name, 'files-content', { query: { path } })
    const text = await res.text()
    if (!res.ok) throw projectFileError(res.status, text, {}, res.statusText)
    const body = unwrapEnvelope<ProjectFileContent>(res.status, text)
    return { ...body, size: typeof body?.size === 'number' ? body.size : new TextEncoder().encode(body?.content ?? '').byteLength }
  },

  // rawProjectFileURL is the files-raw address. It is for the console's
  // fetch only, never an <img src> or <a href>: auth is the bearer the fetch
  // adds. Use fetchProjectFileRaw and an object URL.
  rawProjectFileURL(ctx: RailgridContext | null, name: string, path: string, options: { download?: boolean } = {}): string {
    return projectVerbPath(ctx, name, 'files-raw', { query: { path, download: options.download ? '1' : undefined } })
  },

  async fetchProjectFileRaw(ctx: RailgridContext | null, name: string, path: string, options: { download?: boolean; signal?: AbortSignal } = {}): Promise<Blob> {
    const res = await rawVerb(ctx, 'projects', name, 'files-raw', {
      query: { path, download: options.download ? '1' : undefined }, signal: options.signal, headers: { Accept: '*/*' },
    })
    if (!res.ok) throw projectFileError(res.status, await res.text().catch(() => ''), {}, res.statusText)
    return res.blob()
  },

  // putProjectFile creates or replaces one file. createOnly (no ifMatch) is
  // If-None-Match: * (412 when the path exists); ifMatch replaces only the
  // exact version read (412 when it changed).
  async putProjectFile(ctx: RailgridContext | null, name: string, path: string, body: Blob | string, options: { ifMatch?: string; createOnly?: boolean } = {}): Promise<ProjectFileWriteResult & { created?: boolean }> {
    if (options.createOnly && options.ifMatch !== undefined) throw new Error('Create-only and versioned replacement cannot be combined.')
    const headers: Record<string, string> = {}
    if (options.ifMatch !== undefined) {
      const version = exactProjectFileVersion(options.ifMatch)
      if (!version) throw new Error('Replacing a file requires one exact version returned by the file read.')
      headers['If-Match'] = version
    } else {
      headers['If-None-Match'] = '*'
    }
    const res = await rawVerb(ctx, 'projects', name, 'files-content', {
      method: 'PUT', query: { path }, headers, input: await fileContentBody(body),
    })
    const text = await res.text()
    if (!res.ok) throw projectFileError(res.status, text, options, res.statusText)
    return projectFileWriteResult(unwrapEnvelope(res.status, text), path)
  },

  async deleteProjectFile(ctx: RailgridContext | null, name: string, path: string, options: { ifMatch: string }): Promise<void> {
    const version = exactProjectFileVersion(options.ifMatch)
    if (!version) throw new Error('Deleting a file requires one exact version returned by the file read.')
    const res = await rawVerb(ctx, 'projects', name, 'files-content', { method: 'DELETE', query: { path }, headers: { 'If-Match': version } })
    if (!res.ok) throw projectFileError(res.status, await res.text().catch(() => ''), options, res.statusText)
  },

  // uploadProjectFiles writes files into dir ("" is the root) in one
  // transaction: each file's bytes base64 in JSON. Without overwrite an
  // existing path fails the whole upload.
  async uploadProjectFiles(
    ctx: RailgridContext | null,
    name: string,
    files: File[],
    options: { dir?: string; overwrite?: boolean; expectedVersions?: Record<string, string>; signal?: AbortSignal } = {},
  ): Promise<ProjectFileWriteResult[]> {
    if (options.overwrite && options.expectedVersions) {
      for (const [path, expectedVersion] of Object.entries(options.expectedVersions)) {
        if (!exactProjectFileVersion(expectedVersion)) throw new Error(`Replacing ${path} requires the exact version returned by the file read.`)
      }
    }
    const encoded = await Promise.all(files.map(async (file) => ({
      name: file.name || 'upload',
      content: bytesToBase64(new Uint8Array(await file.arrayBuffer())),
      encoding: 'base64' as const,
    })))
    const res = await rawVerb(ctx, 'projects', name, 'files-upload', {
      method: 'POST',
      signal: options.signal,
      input: {
        dir: options.dir ?? '',
        ...(options.overwrite ? { overwrite: true } : {}),
        ...(options.expectedVersions ? { expectedVersions: options.expectedVersions } : {}),
        files: encoded,
      },
    })
    const text = await res.text()
    if (!res.ok) throw projectFileError(res.status, text, { upload: !options.overwrite, expectedVersions: options.expectedVersions }, res.statusText)
    const value = unwrapEnvelope<{ files?: unknown[] }>(res.status, text)
    const entries = Array.isArray(value?.files) ? value.files : []
    return entries
      .filter((entry): entry is ProjectFileWriteResult => !!entry && typeof entry === 'object' && typeof (entry as { path?: unknown }).path === 'string')
      .map((entry) => ({ ...entry, size: typeof entry.size === 'number' ? entry.size : 0 }))
  },

  // ---- development --------------------------------------------------------------

  async syncDevelopment(ctx: RailgridContext | null, name: string): Promise<unknown> {
    return projectVerb<unknown>(ctx, name, 'sync-development', { method: 'POST', input: {} })
  },

  async restartDevelopment(ctx: RailgridContext | null, name: string, component = ''): Promise<Record<string, unknown>> {
    return projectVerb(ctx, name, 'restart-development', { method: 'POST', input: {}, query: { component: component || undefined } })
  },

  async getDevelopmentStatus(ctx: RailgridContext | null, name: string): Promise<Record<string, unknown> | null> {
    return projectVerb<Record<string, unknown> | null>(ctx, name, 'development-status')
  },

  async authorizeDevelopmentPreview(ctx: RailgridContext | null, name: string): Promise<DevelopmentPreviewAuthorization> {
    return projectVerb<DevelopmentPreviewAuthorization>(ctx, name, 'authorize-development-preview', { method: 'POST', input: {} })
  },

  // streamDevelopmentLogs reads one component's log stream (the first when
  // component is empty) and hands each chunk of text to onText until the
  // stream ends or signal aborts.
  async streamDevelopmentLogs(ctx: RailgridContext | null, name: string, component: string, onText: (text: string) => void, signal?: AbortSignal): Promise<void> {
    const res = await rawVerb(ctx, 'projects', name, 'development-logs', { query: { component: component || undefined }, signal, headers: { Accept: 'text/plain, */*' } })
    if (!res.ok) throw parseFailure(res.status, await res.text().catch(() => ''), res.statusText)
    if (!res.body) return
    const reader = res.body.getReader()
    const decoder = new TextDecoder()
    const onAbort = () => { void reader.cancel().catch(() => {}) }
    signal?.addEventListener('abort', onAbort, { once: true })
    try {
      for (;;) {
        const { value, done } = await reader.read()
        if (done) break
        const text = decoder.decode(value, { stream: true })
        if (text) onText(text)
      }
      const tail = decoder.decode()
      if (tail) onText(tail)
    } finally {
      signal?.removeEventListener('abort', onAbort)
      try { reader.releaseLock() } catch { /* released */ }
    }
  },

  // Preview visibility: 'private' (restricted) or 'public'.
  async getPreviewAccess(ctx: RailgridContext | null, name: string): Promise<ProjectPreviewAccess> {
    return projectVerb<ProjectPreviewAccess>(ctx, name, 'preview')
  },

  async setPreviewAccess(ctx: RailgridContext | null, name: string, mode: 'private' | 'public' | 'restricted'): Promise<ProjectPreviewAccess> {
    return projectVerb<ProjectPreviewAccess>(ctx, name, 'preview', { method: 'POST', input: { mode } })
  },

  async resetPreviewAccess(ctx: RailgridContext | null, name: string): Promise<ProjectPreviewAccess> {
    return projectVerb<ProjectPreviewAccess>(ctx, name, 'preview', { method: 'DELETE' })
  },

  // ---- release --------------------------------------------------------------------

  async getPromotion(ctx: RailgridContext | null, name: string): Promise<ProjectPromotionReadiness> {
    return projectVerb<ProjectPromotionReadiness>(ctx, name, 'promotion')
  },

  async listReleases(ctx: RailgridContext | null, name: string): Promise<ProjectRelease[]> {
    const body = await projectVerb<ProjectReleasesResponse>(ctx, name, 'releases')
    return body?.items ?? []
  },

  async promoteProject(ctx: RailgridContext | null, name: string, values?: Record<string, unknown>, commitSHA?: string, releaseID?: string): Promise<ProjectPromoteResult> {
    const input: { values?: Record<string, unknown>; commitSHA?: string; releaseID?: string } = {}
    if (values) input.values = values
    if (commitSHA?.trim()) input.commitSHA = commitSHA.trim()
    if (releaseID?.trim()) input.releaseID = releaseID.trim()
    return projectVerb<ProjectPromoteResult>(ctx, name, 'promote', { method: 'POST', input })
  },

  // ---- skills -----------------------------------------------------------------------

  async listAssistantSkills(ctx: RailgridContext | null, name: string): Promise<ProjectAssistantSkillsResponse> {
    const body = await projectVerb<ProjectAssistantSkillsResponse>(ctx, name, 'skills')
    return {
      skills: (body?.skills ?? []).map(normalizeAssistantSkill),
      ...(body?.catalogDigest ? { catalogDigest: body.catalogDigest } : {}),
      ...(body?.warnings ? { warnings: body.warnings } : {}),
    }
  },

  async getAssistantSkill(ctx: RailgridContext | null, name: string, packageName: string): Promise<ProjectAssistantSkillDetail> {
    return normalizeAssistantSkillDetail(await projectVerb<ProjectAssistantSkillDetail>(ctx, name, 'skill', { tail: packageName }))
  },

  async getAssistantSkillDetail(ctx: RailgridContext | null, name: string, id: string): Promise<ProjectAssistantSkillDetail> {
    return normalizeAssistantSkillDetail(await projectVerb<ProjectAssistantSkillDetail>(ctx, name, 'skill-detail', { query: { id } }))
  },

  async createAssistantSkill(ctx: RailgridContext | null, name: string, body: ProjectAssistantSkillPackage): Promise<ProjectAssistantSkillDetail> {
    return normalizeAssistantSkillDetail(await projectVerb<ProjectAssistantSkillDetail>(ctx, name, 'skills-create', { method: 'POST', input: normalizeAssistantSkillPackage(body) }))
  },

  async importAssistantSkill(ctx: RailgridContext | null, name: string, body: ProjectAssistantSkillPackage): Promise<ProjectAssistantSkillDetail> {
    return normalizeAssistantSkillDetail(await projectVerb<ProjectAssistantSkillDetail>(ctx, name, 'skills-import', { method: 'POST', input: normalizeAssistantSkillPackage(body) }))
  },

  async updateAssistantSkill(ctx: RailgridContext | null, name: string, packageName: string, body: ProjectAssistantSkillPackage, expectedDigest: string): Promise<ProjectAssistantSkillDetail> {
    return normalizeAssistantSkillDetail(await projectVerb<ProjectAssistantSkillDetail>(ctx, name, 'skill', {
      method: 'PUT', tail: packageName, input: { ...normalizeAssistantSkillPackage(body), expectedDigest },
    }))
  },

  async setAssistantSkillActivation(ctx: RailgridContext | null, name: string, id: string, enabled: boolean): Promise<ProjectAssistantSkillDetail | ProjectAssistantSkill> {
    return normalizeAssistantSkillDetail(await projectVerb<ProjectAssistantSkillDetail>(ctx, name, 'skills-activation', { method: 'POST', input: { id, enabled } }))
  },

  async exportAssistantSkill(ctx: RailgridContext | null, name: string, packageName: string): Promise<ProjectAssistantSkillExport> {
    return normalizeAssistantSkillExport((await projectVerb<Record<string, unknown>>(ctx, name, 'skill-export', { tail: packageName })) ?? {})
  },

  async deleteAssistantSkill(ctx: RailgridContext | null, name: string, packageName: string, expectedDigest: string): Promise<void> {
    await projectVerb<unknown>(ctx, name, 'skill', { method: 'DELETE', tail: packageName, query: { expectedDigest } })
  },

  // ---- the Studio and the models it picks from -----------------------------------

  async getStudio(ctx: RailgridContext | null): Promise<StudioCR | null> {
    try {
      return await kubeClient(ctx).get<StudioCR>(R.studios, STUDIO_NAME)
    } catch (e) {
      if (isKubeNotFound(e)) return null
      throw e
    }
  },

  // saveStudio writes the Studio's spec (search, browser, default model),
  // creating the Studio when the workspace has none. It is guarded by the
  // resourceVersion it was read at.
  async saveStudio(ctx: RailgridContext | null, current: StudioCR | null, spec: NonNullable<StudioCR['spec']>): Promise<StudioCR> {
    const client = kubeClient(ctx)
    if (!current) {
      return client.create<StudioCR>(R.studios, { apiVersion: `${GROUP}/${VERSION}`, kind: 'Studio', metadata: { name: STUDIO_NAME }, spec } as StudioCR)
    }
    return client.update<StudioCR>(R.studios, { ...current, apiVersion: `${GROUP}/${VERSION}`, kind: 'Studio', spec } as StudioCR)
  },

  async listModels(ctx: RailgridContext | null): Promise<ModelCR[]> {
    return kubeClient(ctx).listAll<ModelCR>(R.models)
  },
}

// What authorize-development-preview answers.
export interface DevelopmentPreviewAuthorization {
  target?: { Name?: string; Components?: Record<string, unknown>; previewAccessModes?: string[] }
  ready: boolean
  previewURL?: string
  message?: string
  reason?: string
  desiredAccess?: string
  observedAccess?: string
  accessConverged: boolean
}

// ---- the creation stream ----------------------------------------------------------

export interface CreateStreamState {
  statuses: string[]
  lastStatus: string
  created: Project | null
  failure: string | null
}

export function createStreamInitialState(): CreateStreamState {
  return { statuses: [], lastStatus: '', created: null, failure: null }
}

// reduceCreateStream folds one create-project-stream event into the state:
// `status` appends a step, `created` is the project's view, `error` the
// failure. An event after the first failure or the project changes nothing;
// a frame that is not JSON is ignored.
export function reduceCreateStream(state: CreateStreamState, event: string, data: string): CreateStreamState {
  if (state.failure || state.created) return state
  let parsed: unknown
  try {
    parsed = data ? JSON.parse(data) : null
  } catch {
    return state
  }
  const message = parsed && typeof parsed === 'object' && typeof (parsed as { message?: unknown }).message === 'string'
    ? (parsed as { message: string }).message
    : ''
  switch (event) {
    case 'status':
      if (!message) return state
      return { ...state, statuses: [...state.statuses, message], lastStatus: message }
    case 'created':
      if (!parsed || typeof parsed !== 'object' || typeof (parsed as { name?: unknown }).name !== 'string') {
        return { ...state, failure: 'project creation returned an invalid project' }
      }
      return { ...state, created: parsed as Project }
    case 'error':
      return { ...state, failure: message || 'project creation failed' }
    default:
      return state
  }
}
