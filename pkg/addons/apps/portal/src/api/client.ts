// The wire of the apps add-on, as the pages speak it. Everything goes through
// the console's fetch (ctx.fetch), which adds the signed-in user's bearer and
// reaches only /clusters/<cluster>/ and this add-on's own files:
//
//   - the kinds, through the kube client on
//     /clusters/<cluster>/apis/apps.ai.railgrid.ai/v1alpha1/... (and the
//     ai.railgrid.ai Models and the RBAC kinds the pages read or write as the
//     user);
//   - the add-on's verbs on projects/{name}, studios/{name} and
//     sessions/{name}: App Studio's verbs with their v1 names, methods and
//     query parameters. A body is {"input": <v1 body>}; an answer is the
//     envelope {requestID, addon, verb, resourceRef, result|error}, except a
//     raw stream (development-logs, files-raw, thumbnail,
//     create-project-stream, events).
//
// This module is the shared base: the assistant (src/assistant/) and the
// pages' api (src/api/index.ts) both build on it.

import { createKubeClient, kubeVerbPath, type KubeClient, type KubeResourceRef } from '@portal/portalkit/kube'
import type { WatchTarget } from '@portal/portalkit/watch'
import { addonTargetHref, followAddonTarget } from '@portal/addons/addonLinks'
import type { RailgridContext } from '../types'

export const GROUP = 'apps.ai.railgrid.ai'
export const VERSION = 'v1alpha1'
export const AI_GROUP = 'ai.railgrid.ai'
export const RBAC_GROUP = 'rbac.authorization.k8s.io'
// STUDIO_NAME is the workspace's one Studio.
export const STUDIO_NAME = 'studio'

const ref = (group: string, version: string, resource: string): KubeResourceRef => ({ group, version, resource })

export const R = {
  projects: ref(GROUP, VERSION, 'projects'),
  sessions: ref(GROUP, VERSION, 'sessions'),
  studios: ref(GROUP, VERSION, 'studios'),
  models: ref(AI_GROUP, 'v1alpha1', 'models'),
  clusterroles: ref(RBAC_GROUP, 'v1', 'clusterroles'),
  clusterrolebindings: ref(RBAC_GROUP, 'v1', 'clusterrolebindings'),
} as const

export type VerbResource = 'projects' | 'sessions' | 'studios'

// ---- errors -------------------------------------------------------------------

// ProjectAPIRequestError is a failed call: the HTTP status, the server's
// message, and its code (the envelope's error.code, App Studio's reason).
export class ProjectAPIRequestError extends Error {
  readonly status: number
  readonly reason: string
  readonly retryable: boolean
  // details are the error's typed particulars, when the verb has them: a
  // refused working-copy write's conflict.
  readonly details?: VerbErrorDetails
  constructor(message: string, status: number, reason = '', retryable = false, details?: VerbErrorDetails) {
    super(message)
    this.name = 'ProjectAPIRequestError'
    this.status = status
    this.reason = reason
    this.retryable = retryable
    if (details) this.details = details
  }
}

// ProjectAPIInitializingError is App Studio not serving the workspace yet: the
// binding has not caught up, or the add-on is starting.
export class ProjectAPIInitializingError extends Error {
  constructor(message = 'App Studio is still initializing for this workspace. Try again shortly.') {
    super(message)
    this.name = 'ProjectAPIInitializingError'
  }
}

export function isProjectAPIInitializingError(err: unknown): err is ProjectAPIInitializingError {
  return err instanceof ProjectAPIInitializingError
}

export function isProjectAPINotFoundError(err: unknown): err is ProjectAPIRequestError {
  return err instanceof ProjectAPIRequestError && err.status === 404
}

export function errorMessage(e: unknown): string {
  if (e instanceof Error) return e.message
  return String(e)
}

// The envelope of every verb answer that is not a stream
// (pkg/addons/apps/virtual-workspaces/apps/verbs/wire.go).
export interface VerbError {
  code: string
  message: string
  retryable?: boolean
  details?: VerbErrorDetails
}

// VerbErrorDetails are what a client acts on beyond the code. conflict is
// a refused working-copy write: the workspace's code (target_exists,
// stale_source, target_not_found, workspace_conflict) and the paths that
// are not as the caller last read them, v1's conflict.
export interface VerbErrorDetails {
  conflict?: { code?: string; path?: string; changedFiles?: string[] }
}

function verbErrorDetails(value: unknown): VerbErrorDetails | undefined {
  if (!value || typeof value !== 'object') return undefined
  const conflict = (value as { conflict?: unknown }).conflict
  if (!conflict || typeof conflict !== 'object') return undefined
  const c = conflict as { code?: unknown; path?: unknown; changedFiles?: unknown }
  return {
    conflict: {
      ...(typeof c.code === 'string' ? { code: c.code } : {}),
      ...(typeof c.path === 'string' ? { path: c.path } : {}),
      ...(Array.isArray(c.changedFiles) ? { changedFiles: c.changedFiles.filter((p): p is string => typeof p === 'string') } : {}),
    },
  }
}

export interface Envelope<T> {
  requestID?: string
  addon?: string
  verb?: string
  action?: string
  resourceRef?: { apiVersion: string; kind: string; resource: string; name: string }
  result?: T
  error?: VerbError
}

function initializing(status: number, reason: string, message: string): boolean {
  const normalized = message.toLowerCase()
  return (
    (status === 503 && reason === 'ServiceUnavailable' && normalized.includes('app studio')) ||
    normalized.includes('server could not find the requested resource')
  )
}

// parseFailure turns a failed answer's text into the error a page sees: the
// envelope's error when the add-on answered, else kcp's Status (it refused
// before the add-on saw the request), else the text.
export function parseFailure(status: number, text: string, statusText = ''): Error {
  let message = text.trim() || statusText || `HTTP ${status}`
  let reason = ''
  let retryable = false
  let details: VerbErrorDetails | undefined
  try {
    const body = JSON.parse(text) as Envelope<unknown> & { message?: string; reason?: string }
    if (body.error && typeof body.error === 'object') {
      message = body.error.message || message
      reason = body.error.code || ''
      retryable = !!body.error.retryable
      details = verbErrorDetails(body.error.details)
    } else {
      if (body.message) message = body.message
      if (body.reason) reason = body.reason
    }
  } catch {
    // plain text
  }
  if (initializing(status, reason, message)) return new ProjectAPIInitializingError(message)
  return new ProjectAPIRequestError(message, status, reason, retryable, details)
}

// unwrapEnvelope reads a verb's answer: the result on success, the error
// (thrown) otherwise. A 2xx answer that is not an envelope is returned as it
// is, so a verb that answers plain JSON still reads.
export function unwrapEnvelope<T>(status: number, text: string, statusText = ''): T {
  if (status < 200 || status >= 300) throw parseFailure(status, text, statusText)
  if (!text.trim()) return undefined as T
  let body: unknown
  try {
    body = JSON.parse(text)
  } catch {
    throw new ProjectAPIRequestError('the answer is not JSON', 502)
  }
  // App Studio's verbs name themselves `verb`; the shared assistant engine's
  // (pkg/addons/ai/assistant) name themselves `action`. Both are envelopes.
  if (body && typeof body === 'object' && !Array.isArray(body) && ('result' in body || 'error' in body) && ('verb' in body || 'action' in body)) {
    const env = body as Envelope<T>
    if (env.error) throw parseFailure(status >= 400 ? status : 500, text)
    return env.result as T
  }
  return body as T
}

// ---- the client ---------------------------------------------------------------

export interface VerbRequestOptions {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'
  // input is sent as {"input": input}; undefined sends no body.
  input?: unknown
  query?: Record<string, string | number | boolean | undefined>
  tail?: string
  component?: string
  headers?: Record<string, string>
  signal?: AbortSignal
  // timeoutMS aborts the request after that long (408 to the caller).
  timeoutMS?: number
  timeoutMessage?: string
}

export function requireCluster(ctx: RailgridContext | null | undefined): string {
  const cluster = ctx?.cluster?.trim() ?? ''
  if (!cluster) throw new Error('select an organization and workspace first')
  return cluster
}

export function requireFetch(ctx: RailgridContext | null | undefined): RailgridContext['fetch'] {
  if (!ctx || typeof ctx.fetch !== 'function') throw new Error('select an organization and workspace first')
  return ctx.fetch
}

// kubeClient is the kube client on the workspace, as the signed-in user.
export function kubeClient(ctx: RailgridContext | null | undefined): KubeClient {
  return createKubeClient({ fetch: requireFetch(ctx), cluster: requireCluster(ctx), fieldManager: 'railgrid-apps-portal' })
}

// verbPath is the address of a verb on one object of the add-on's kinds.
export function verbPath(
  ctx: RailgridContext | null | undefined,
  resource: VerbResource,
  name: string,
  verb: string,
  opts: { tail?: string; query?: Record<string, string | number | boolean | undefined>; component?: string } = {},
): string {
  return kubeVerbPath(requireCluster(ctx), R[resource], name, verb, opts)
}

export const projectVerbPath = (ctx: RailgridContext | null | undefined, project: string, verb: string, opts: Parameters<typeof verbPath>[4] = {}) =>
  verbPath(ctx, 'projects', project, verb, opts)
export const studioVerbPath = (ctx: RailgridContext | null | undefined, verb: string, opts: Parameters<typeof verbPath>[4] = {}) =>
  verbPath(ctx, 'studios', STUDIO_NAME, verb, opts)
export const sessionVerbPath = (ctx: RailgridContext | null | undefined, session: string, verb: string, opts: Parameters<typeof verbPath>[4] = {}) =>
  verbPath(ctx, 'sessions', session, verb, opts)

// rawVerb sends one verb request and answers the Response as it is: for the
// streams and the raw bodies. A body is wrapped as {"input": …}.
export async function rawVerb(
  ctx: RailgridContext | null | undefined,
  resource: VerbResource,
  name: string,
  verb: string,
  opts: VerbRequestOptions = {},
): Promise<Response> {
  const fetcher = requireFetch(ctx)
  const path = verbPath(ctx, resource, name, verb, { tail: opts.tail, query: opts.query, component: opts.component })
  const method = opts.method ?? (opts.input === undefined ? 'GET' : 'POST')
  const headers: Record<string, string> = { Accept: 'application/json', ...opts.headers }
  let body: string | undefined
  if (opts.input !== undefined && method !== 'GET') {
    headers['Content-Type'] = 'application/json'
    body = JSON.stringify({ input: opts.input ?? null })
  }
  const controller = new AbortController()
  const onAbort = () => controller.abort(opts.signal?.reason)
  if (opts.signal) {
    if (opts.signal.aborted) controller.abort(opts.signal.reason)
    else opts.signal.addEventListener('abort', onAbort, { once: true })
  }
  let timedOut = false
  const timer = opts.timeoutMS && opts.timeoutMS > 0
    ? setTimeout(() => { timedOut = true; controller.abort() }, opts.timeoutMS)
    : null
  try {
    return await fetcher(path, { method, headers, body, signal: controller.signal, cache: 'no-store' })
  } catch (err) {
    if (timedOut) throw new ProjectAPIRequestError(opts.timeoutMessage || 'request timed out', 408)
    throw err
  } finally {
    if (timer) clearTimeout(timer)
    opts.signal?.removeEventListener('abort', onAbort)
  }
}

// verb sends one verb request and answers its envelope's result.
export async function verb<T>(
  ctx: RailgridContext | null | undefined,
  resource: VerbResource,
  name: string,
  verbName: string,
  opts: VerbRequestOptions = {},
): Promise<T> {
  const response = await rawVerb(ctx, resource, name, verbName, opts)
  const text = await response.text()
  return unwrapEnvelope<T>(response.status, text, response.statusText)
}

export const projectVerb = <T>(ctx: RailgridContext | null | undefined, project: string, verbName: string, opts: VerbRequestOptions = {}) =>
  verb<T>(ctx, 'projects', project, verbName, opts)
export const sessionVerb = <T>(ctx: RailgridContext | null | undefined, session: string, verbName: string, opts: VerbRequestOptions = {}) =>
  verb<T>(ctx, 'sessions', session, verbName, opts)

// studioVerb is a verb on the workspace's Studio. A verb is authorized
// against the object it is on, so the Studio is created first when the
// workspace has none (ensureStudio).
export async function studioVerb<T>(ctx: RailgridContext | null | undefined, verbName: string, opts: VerbRequestOptions = {}): Promise<T> {
  await ensureStudio(ctx)
  return verb<T>(ctx, 'studios', STUDIO_NAME, verbName, opts)
}

const studioEnsured = new Map<string, Promise<void>>()

// ensureStudio creates the workspace's Studio when it is missing: a verb on
// studios/studio is a GET of the object first, so a workspace that never
// made a project has nothing to authorize a studio verb against. Already
// there, or already being created, is success.
export async function ensureStudio(ctx: RailgridContext | null | undefined): Promise<void> {
  const key = requireCluster(ctx)
  const pending = studioEnsured.get(key)
  if (pending) return pending
  const attempt = (async () => {
    const client = kubeClient(ctx)
    try {
      await client.get(R.studios, STUDIO_NAME)
      return
    } catch {
      // fall through to create
    }
    try {
      await client.create(R.studios, {
        apiVersion: `${GROUP}/${VERSION}`,
        kind: 'Studio',
        metadata: { name: STUDIO_NAME },
        spec: {},
      } as never)
    } catch {
      // A concurrent create, or a binding that has not caught up: the verb
      // reports the real reason, and the next call tries again.
      studioEnsured.delete(key)
    }
  })()
  studioEnsured.set(key, attempt)
  return attempt
}

// ---- server-sent events ---------------------------------------------------------

export interface SSEFrame {
  id?: string
  event?: string
  data: string
}

// parseSSEFrame reads one frame (the text between two blank lines). A frame
// of comments only (a keepalive) is null.
export function parseSSEFrame(raw: string): SSEFrame | null {
  let id: string | undefined
  let event: string | undefined
  const data: string[] = []
  let sawField = false
  for (const line of raw.split(/\r?\n/)) {
    if (line === '' || line.startsWith(':')) continue
    const colon = line.indexOf(':')
    const field = colon < 0 ? line : line.slice(0, colon)
    let value = colon < 0 ? '' : line.slice(colon + 1)
    if (value.startsWith(' ')) value = value.slice(1)
    sawField = true
    if (field === 'id') id = value
    else if (field === 'event') event = value
    else if (field === 'data') data.push(value)
  }
  if (!sawField) return null
  return { id, event, data: data.join('\n') }
}

// readSSE yields the frames of a text/event-stream body until it ends.
export async function* readSSE(body: ReadableStream<Uint8Array>, signal?: AbortSignal): AsyncGenerator<SSEFrame> {
  const reader = body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  const onAbort = () => { void reader.cancel().catch(() => {}) }
  signal?.addEventListener('abort', onAbort, { once: true })
  try {
    for (;;) {
      if (signal?.aborted) return
      const { value, done } = await reader.read()
      if (done) break
      buffer += decoder.decode(value, { stream: true })
      for (;;) {
        const match = /\r?\n\r?\n/.exec(buffer)
        if (!match) break
        const raw = buffer.slice(0, match.index)
        buffer = buffer.slice(match.index + match[0].length)
        const frame = parseSSEFrame(raw)
        if (frame) yield frame
      }
    }
    buffer += decoder.decode()
    const last = parseSSEFrame(buffer)
    if (last) yield last
  } finally {
    signal?.removeEventListener('abort', onAbort)
    try { reader.releaseLock() } catch { /* already released */ }
  }
}

// ---- console links ---------------------------------------------------------------

// addonPageHref is the console address of another add-on's page (the ai
// add-on's models, say), as the console resolves it (ctx.hrefFor: the add-on
// catalog when the workspace has not bound that add-on). A plain click on it
// goes through the console's router (followAddonLink).
export function addonPageHref(ctx: RailgridContext | null | undefined, addon: string, subPath = ''): string {
  return addonTargetHref(ctx, { addon, path: subPath.replace(/^\/+/, '') }) ?? ''
}

// followAddonLink takes over a plain click on a link to another add-on's
// page (or, with no addon, the workspace's page), so the console goes there
// without reloading. A link with target="_blank" is left to open its tab.
export function followAddonLink(ctx: RailgridContext | null | undefined, addon: string | null, subPath: string, event: MouseEvent): void {
  followAddonTarget(ctx, addon ? { addon, path: subPath.replace(/^\/+/, '') } : { console: 'home' }, event)
}

// workspaceHref is the console address of the workspace's own page, where
// its add-ons are bound.
export function workspaceHref(ctx: RailgridContext | null | undefined): string {
  return addonTargetHref(ctx, { console: 'home' }) || '/'
}

// projectsWatch is what a page watches to know when to read projects again:
// the workspace's Projects (one, by name, or all), by watch
// (@portal/portalkit/watch), or null without a context.
export function projectsWatch(ctx: RailgridContext | null | undefined, name?: string): { fetch: RailgridContext['fetch']; targets: WatchTarget[] } | null {
  if (!ctx?.fetch || !ctx.cluster) return null
  return {
    fetch: ctx.fetch,
    targets: [{ cluster: ctx.cluster, ref: R.projects, ...(name ? { fieldSelector: `metadata.name=${name}` } : {}) }],
  }
}

// collectionsWatch is the same for whole collections of R's kinds.
export function collectionsWatch(ctx: RailgridContext | null | undefined, resources: Array<keyof typeof R>): { fetch: RailgridContext['fetch']; targets: WatchTarget[] } | null {
  if (!ctx?.fetch || !ctx.cluster) return null
  const cluster = ctx.cluster
  return { fetch: ctx.fetch, targets: resources.map(resource => ({ cluster, ref: R[resource] })) }
}
