// Shared, framework-free helpers for project import SSE streaming and
// code.railgrid.ai Connection/Repository registration.
// Canonical home: portal/src/agentkit (imported directly by the console and
// as @portal/agentkit/projectImport by add-on bundles).

import { readSSE } from './thread/sse'

export interface CodeConnectionObject {
  metadata?: { name?: string; deletionTimestamp?: string }
  spec?: { owner?: string }
  status?: { login?: string; conditions?: Array<{ type?: string; status?: string }> }
}

export interface CodeConnectionSummary {
  name: string
  owner?: string
  ready: boolean
}

export interface CodeRepositoryObject {
  metadata?: { name?: string; labels?: Record<string, string>; deletionTimestamp?: string }
  spec?: { connectionRef?: string; owner?: string; name?: string }
  status?: { htmlURL?: string }
}

export interface CodeRepositoryManifest {
  apiVersion: 'code.railgrid.ai/v1alpha1'
  kind: 'Repository'
  metadata: {
    name: string
    annotations: { 'code.railgrid.ai/existing-only': 'true' }
  }
  spec: { connectionRef: string; owner: string; name: string }
}

export interface RegisterExistingCodeRepositoryTransport {
  listRepositories: () => Promise<readonly CodeRepositoryObject[]>
  createRepository: (manifest: CodeRepositoryManifest) => Promise<CodeRepositoryObject>
}

export const EXISTING_ONLY_REPO_ANNOTATION = 'code.railgrid.ai/existing-only'
// Retained for dev add-on diagnostics and legacy compatibility; registerExistingCodeRepository allows N:1 sharing.
export const PROJECT_CLAIM_LABEL = 'apps.ai.railgrid.ai/project'

/** Normalize and sort code.railgrid.ai Connection objects (ready first, then alphabetical). */
export function normalizeCodeConnections(items: readonly CodeConnectionObject[]): CodeConnectionSummary[] {
  const out: CodeConnectionSummary[] = []
  for (const item of items) {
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
}

/** Normalize an owner or repository segment into a Kubernetes-safe lowercase slug. */
export function slugifyRepositoryResourceName(value: string): string {
  return value.toLowerCase().replace(/[^a-z0-9-]+/g, '-').replace(/^-+|-+$/g, '')
}

/** Pick a unique Repository resource name, preferring repo, then owner-repo, then a short random suffix. */
export function pickRepositoryResourceName(
  owner: string,
  repo: string,
  existingNames: ReadonlySet<string>,
  randomSuffix: () => string = () => Math.random().toString(36).slice(2, 8),
): string {
  const baseSlug = slugifyRepositoryResourceName(repo).slice(0, 52) || 'repo'
  const pairSlug = slugifyRepositoryResourceName(`${owner}-${repo}`).slice(0, 56) || baseSlug
  let resourceName = !existingNames.has(baseSlug) ? baseSlug : pairSlug
  if (existingNames.has(resourceName)) {
    resourceName = `${resourceName.slice(0, 55)}-${randomSuffix()}`
  }
  return resourceName
}

function normalizeRepoHTMLURL(raw?: string): string {
  return (raw ?? '')
    .trim()
    .toLowerCase()
    .replace(/[?#].*$/, '')
    .replace(/\/+$/, '')
    .replace(/\.git$/i, '')
}

/**
 * Reuse an existing Repository CR matching (connectionRef, owner, repo) across
 * Projects (N:1 monorepo sharing), or register a new existing-only Repository CR
 * with a collision-safe resource name.
 */
export async function registerExistingCodeRepository(
  transport: RegisterExistingCodeRepositoryTransport,
  input: { connectionRef: string; owner: string; repo: string; connectionOwner?: string },
  opts?: { randomSuffix?: () => string },
): Promise<{ ref: string; name: string }> {
  const connectionRef = input.connectionRef.trim()
  const owner = input.owner.trim()
  const repo = input.repo.trim()
  const connectionOwner = input.connectionOwner?.trim() || ''
  if (!connectionRef || !owner || !repo) {
    throw new Error('GitHub connection, owner, and repository name are required.')
  }

  const ownerLower = owner.toLowerCase()
  const repoLower = repo.toLowerCase()
  const expectedPathSuffix = `/${ownerLower}/${repoLower}`

  const existingNames = new Set<string>()
  try {
    const items = await transport.listRepositories()
    for (const item of items) {
      const itemName = item.metadata?.name?.trim()
      if (itemName) existingNames.add(itemName)
      if (item.metadata?.deletionTimestamp || !itemName) continue
      if (item.spec?.connectionRef !== connectionRef) continue
      const specNameLower = (item.spec?.name ?? '').trim().toLowerCase()
      if (specNameLower !== repoLower) continue
      const specOwnerLower = (item.spec?.owner ?? '').trim().toLowerCase()
      const htmlURL = normalizeRepoHTMLURL(item.status?.htmlURL)
      const ownerMatches = specOwnerLower === ownerLower
        || (Boolean(htmlURL) && htmlURL.endsWith(expectedPathSuffix))
        || (!specOwnerLower && !htmlURL && Boolean(connectionOwner) && connectionOwner.toLowerCase() === ownerLower)
      if (ownerMatches) {
        return { ref: itemName, name: repo }
      }
    }
  } catch {
    // Proceed to create so any RBAC or API failure surfaces clearly.
  }

  const resourceName = pickRepositoryResourceName(owner, repo, existingNames, opts?.randomSuffix)
  const created = await transport.createRepository({
    apiVersion: 'code.railgrid.ai/v1alpha1',
    kind: 'Repository',
    metadata: {
      name: resourceName,
      annotations: { [EXISTING_ONLY_REPO_ANNOTATION]: 'true' },
    },
    spec: { connectionRef, owner, name: repo },
  })
  return {
    ref: created.metadata?.name?.trim() || resourceName,
    name: created.spec?.name?.trim() || repo,
  }
}

/**
 * Consume a create-project-stream SSE response using the shared readSSE parser.
 * Comment keepalives and unrelated event types are skipped safely, and throwing
 * on an error event cancels the underlying stream reader via readSSE's finally.
 */
export async function readCreateProjectStream<T = Record<string, unknown>>(
  body: ReadableStream<Uint8Array> | null | undefined,
  opts?: {
    onStatus?: (message: string) => void
    signal?: AbortSignal
    defaultErrorMessage?: string
    mapCreated?: (payload: Record<string, unknown>) => T
  },
): Promise<T> {
  if (!body) throw new Error('Project creation stream was unavailable.')
  let created: T | null = null

  for await (const frame of readSSE(body, opts?.signal)) {
    const event = frame.event || 'message'
    if (event !== 'status' && event !== 'error' && event !== 'created') continue
    if (!frame.data) continue
    const payload = JSON.parse(frame.data) as Record<string, unknown>
    if (event === 'status') {
      const msg = typeof payload.message === 'string' ? payload.message.trim() : ''
      if (msg) opts?.onStatus?.(msg)
    } else if (event === 'error') {
      const msg = typeof payload.message === 'string' ? payload.message.trim() : ''
      throw new Error(msg || opts?.defaultErrorMessage || 'Project creation failed.')
    } else if (event === 'created') {
      created = opts?.mapCreated ? opts.mapCreated(payload) : (payload as unknown as T)
    }
  }

  if (!created) throw new Error('Project creation stream ended before returning a project.')
  return created
}
