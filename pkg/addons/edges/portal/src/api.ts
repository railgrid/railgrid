// The edges API, as the page reaches it: the KubernetesCluster, LinuxServer
// and MacOSServer objects of the workspace, in kcp, through the console's fetch.
// kcp authorizes every call as the signed-in user.

import type { WatchTarget } from '@portal/portalkit/watch'
import { KINDS, edgeFrom, type Edge, type EdgeKind, type EdgeObject, type EdgesContext } from './types'

const API = 'apis/edges.railgrid.ai/v1alpha1'

// edgeWatch is what to watch to know when listEdges (no kind) or getEdge
// (kind and name) would read something new: the same collections, by watch
// (@portal/portalkit/watch).
export function edgeWatch(ctx: EdgesContext, kind?: EdgeKind, name?: string): { fetch: EdgesContext['fetch']; targets: WatchTarget[] } {
  const kinds = kind ? [kind] : (Object.keys(KINDS) as EdgeKind[])
  return {
    fetch: ctx.fetch,
    targets: kinds.map(each => ({
      cluster: ctx.cluster,
      ref: { group: 'edges.railgrid.ai', version: 'v1alpha1', resource: KINDS[each].resource },
      ...(name ? { fieldSelector: `metadata.name=${name}` } : {}),
    })),
  }
}

export class APIError extends Error {
  constructor(message: string, readonly status: number, readonly reason: string) {
    super(message)
    this.name = 'APIError'
  }
}

function url(ctx: EdgesContext, kind: EdgeKind, name?: string): string {
  const base = `/clusters/${encodeURIComponent(ctx.cluster)}/${API}/${KINDS[kind].resource}`
  return name ? `${base}/${encodeURIComponent(name)}` : base
}

// failure reads the Status a Kubernetes API answers an error with.
async function failure(response: Response, what: string): Promise<APIError> {
  let message = ''
  let reason = ''
  try {
    const status = (await response.json()) as { message?: string; reason?: string }
    message = status.message ?? ''
    reason = status.reason ?? ''
  } catch {
    // Not a Status: the HTTP code is all there is.
  }
  return new APIError(message || `${what} failed (HTTP ${response.status}).`, response.status, reason)
}

async function listKind(ctx: EdgesContext, kind: EdgeKind): Promise<Edge[]> {
  const response = await ctx.fetch(url(ctx, kind))
  if (!response.ok) throw await failure(response, `Listing ${KINDS[kind].label} edges`)
  const list = (await response.json()) as { items?: EdgeObject[] }
  return (list.items ?? []).map(object => edgeFrom(kind, object))
}

// listEdges is every edge of the workspace, of every kind, by name.
export async function listEdges(ctx: EdgesContext): Promise<Edge[]> {
  const lists = await Promise.all((Object.keys(KINDS) as EdgeKind[]).map(kind => listKind(ctx, kind)))
  return lists.flat().sort((a, b) => a.name.localeCompare(b.name) || a.kind.localeCompare(b.kind))
}

// getEdge is one edge, or null when there is none of that name.
export async function getEdge(ctx: EdgesContext, kind: EdgeKind, name: string): Promise<Edge | null> {
  const response = await ctx.fetch(url(ctx, kind, name))
  if (response.status === 404) return null
  if (!response.ok) throw await failure(response, `Reading ${name}`)
  return edgeFrom(kind, (await response.json()) as EdgeObject)
}

export async function createEdge(ctx: EdgesContext, kind: EdgeKind, name: string): Promise<Edge> {
  const response = await ctx.fetch(url(ctx, kind), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ apiVersion: 'edges.railgrid.ai/v1alpha1', kind: KINDS[kind].kind, metadata: { name }, spec: {} }),
  })
  if (!response.ok) throw await failure(response, `Creating ${name}`)
  return edgeFrom(kind, (await response.json()) as EdgeObject)
}

export async function patchEdge(ctx: EdgesContext, kind: EdgeKind, name: string, patch: Record<string, unknown>): Promise<Edge> {
  const response = await ctx.fetch(url(ctx, kind, name), {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/merge-patch+json' },
    body: JSON.stringify(patch),
  })
  if (!response.ok) throw await failure(response, `Updating ${name}`)
  return edgeFrom(kind, (await response.json()) as EdgeObject)
}

// deleteEdge deletes an edge; one already gone is deleted.
export async function deleteEdge(ctx: EdgesContext, kind: EdgeKind, name: string): Promise<void> {
  const response = await ctx.fetch(url(ctx, kind, name), { method: 'DELETE' })
  if (!response.ok && response.status !== 404) throw await failure(response, `Deleting ${name}`)
}

// isStale says a call failed only because the page moved to another
// workspace under it: nothing to show.
export function isStale(error: unknown): boolean {
  return error instanceof DOMException && error.name === 'AbortError'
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

export async function browseEdgeFolders(
  ctx: EdgesContext,
  kind: EdgeKind,
  name: string,
  harnessName: string,
  dirPath?: string,
): Promise<FolderBrowseResponse> {
  const query = new URLSearchParams()
  if (dirPath && dirPath.trim()) query.set('path', dirPath.trim())
  const suffix = query.toString() ? `?${query.toString()}` : ''
  const path = `/clusters/${encodeURIComponent(ctx.cluster)}/${API}/${KINDS[kind].resource}/${encodeURIComponent(name)}/harness/${encodeURIComponent(harnessName)}/runner/v1/folders/browse${suffix}`
  const response = await ctx.fetch(path, { method: 'GET', headers: { Accept: 'application/json' } })
  if (!response.ok) throw await failure(response, 'Browsing host folders')
  return (await response.json()) as FolderBrowseResponse
}
