// The workbench's calls, on the add-on's shared base (../api/client.ts):
//
//   - on projects/{name}, the shared assistant verbs that know about more
//     than one session: `sessions`, `create-session` and `edit-session` (the
//     model and the title). They answer on the shared engine's wire, whose
//     envelope names its verb `action`.
//   - on sessions/{name}, App Studio's v1-named aliases: `turn`, `review`,
//     `steer`, `interrupt`, `continue`, `approval`, `input`, `items`,
//     `events`, `active-turn`, `turn-status`, `edit`, `discard`,
//     `approval-mode`. `items` and `events` are read here because only they
//     carry the action feed's payloads on tool items.
//   - on projects/{name}, App Studio's `attachments`: the caller's uploads
//     (multipart in, an envelope with the receipt out) and their bytes.
//   - the ai.railgrid.ai Models and the Studio's default, with the kube client.

import type { PreviewAnnotation } from '../annotations'
import {
  R, kubeClient, parseFailure, projectVerbPath, rawVerb, readSSE, requireFetch, sessionVerb, STUDIO_NAME, ProjectAPIRequestError, unwrapEnvelope,
} from '../api/client'
import type {
  ApprovalMode, AssistantContext, AttachmentReceipt, CatalogSkill, Item, ModelObject, Request, Session, SessionEvent, SessionSnapshot, Turn,
} from './types'

// ATTACHMENTS is App Studio's attachments verb on projects.
export const ATTACHMENTS = 'attachments'
// ATTACHMENT_ID_RE is what the server takes as a client attachment id.
const ATTACHMENT_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/

// The shared wire's envelope carries `action` where the apps wire carries
// `verb`; the base client recognizes only the latter.
async function sharedVerb<T>(ctx: AssistantContext, project: string, verb: string, input: unknown): Promise<T> {
  const response = await rawVerb(ctx, 'projects', project, verb, { method: 'POST', input })
  const text = await response.text()
  if (!response.ok) throw parseFailure(response.status, text, response.statusText)
  let body: unknown
  try { body = text ? JSON.parse(text) : {} } catch { throw new ProjectAPIRequestError('the answer is not JSON', 502) }
  if (body && typeof body === 'object' && ('result' in body || 'error' in body)) {
    const env = body as { result?: T; error?: { message?: string } }
    if (env.error) throw parseFailure(500, text)
    return env.result as T
  }
  return body as T
}

export interface SessionsPage {
  items: Session[]
  continue?: string
}

export interface TurnView {
  turn: Turn | null
  requests: Request[]
}

export interface AssistantClient {
  listSessions(opts?: { archived?: boolean; limit?: number; continue?: string }): Promise<SessionsPage>
  createSession(input: { title?: string; model?: string; settings?: { approvalMode?: ApprovalMode } }): Promise<Session>
  setSessionModel(sessionID: string, model: string): Promise<Session>
  renameSession(sessionID: string, title: string): Promise<Session>
  archiveSession(sessionID: string): Promise<Session>
  discardSession(sessionID: string): Promise<void>
  items(sessionID: string, opts?: { after?: number; before?: number; limit?: number }): Promise<Item[]>
  snapshot(sessionID: string, opts?: { after?: number; before?: number; limit?: number; signal?: AbortSignal }): Promise<SessionSnapshot>
  events(sessionID: string, afterSequence: number, signal: AbortSignal, onOpen?: () => void): AsyncGenerator<SessionEvent>
  activeTurn(sessionID: string): Promise<TurnView>
  turn(sessionID: string, input: { content: string; clientUserMessageID: string; collaborationMode?: 'default' | 'plan'; skills?: string[]; attachments?: string[]; annotations?: PreviewAnnotation[] }): Promise<Turn>
  review(sessionID: string, input: { instructions: string; clientUserMessageID: string; skills?: string[] }): Promise<Turn>
  steer(sessionID: string, input: { turnID?: string; content: string; clientUserMessageID: string }): Promise<Item>
  interrupt(sessionID: string, turnID?: string): Promise<Turn>
  continueTurn(sessionID: string, input: { turnID: string; content?: string; clientUserMessageID: string }): Promise<Turn>
  approve(sessionID: string, input: { turnID?: string; requestID?: string; approved: boolean; note?: string }): Promise<Request>
  answer(sessionID: string, input: { turnID?: string; requestID?: string; answer: string }): Promise<Request>
  approvalMode(sessionID: string): Promise<ApprovalMode>
  setApprovalMode(sessionID: string, mode: ApprovalMode): Promise<ApprovalMode>
  models(): Promise<ModelObject[]>
  defaultModel(): Promise<string>
  skills(): Promise<CatalogSkill[]>
  // The caller's uploads to the project: drafts and the ones messages took.
  listAttachments(signal?: AbortSignal): Promise<AttachmentReceipt[]>
  // uploadAttachment keeps one file as a draft; a retry with the same
  // clientID answers the receipt the first one made.
  uploadAttachment(file: File, signal?: AbortSignal, clientID?: string): Promise<AttachmentReceipt>
  // deleteAttachment removes a draft no message took.
  deleteAttachment(id: string): Promise<void>
  // attachmentBytes reads one of the caller's attachments, a preview capture
  // among them.
  attachmentBytes(id: string, signal?: AbortSignal): Promise<Blob>
}

export function createAssistantClient(ctx: AssistantContext, project: string): AssistantClient {
  return {
    listSessions: async (opts = {}) => {
      const page = await sharedVerb<SessionsPage>(ctx, project, 'sessions', opts)
      return { items: page?.items ?? [], continue: page?.continue }
    },
    createSession: input => sharedVerb<Session>(ctx, project, 'create-session', input),
    setSessionModel: (sessionID, model) => sharedVerb<Session>(ctx, project, 'edit-session', { sessionID, model }),
    renameSession: async (sessionID, title) =>
      (await sessionVerb<{ session: Session }>(ctx, sessionID, 'edit', { input: { title } })).session,
    archiveSession: async sessionID =>
      (await sessionVerb<{ session: Session }>(ctx, sessionID, 'edit', { input: { archived: true } })).session,
    discardSession: async sessionID => { await sessionVerb(ctx, sessionID, 'discard', { input: {} }) },
    snapshot: async (sessionID, opts = {}) => {
      const res = await sessionVerb<Partial<SessionSnapshot>>(ctx, sessionID, 'items', {
        query: { after: opts.after || undefined, before: opts.before || undefined, limit: opts.limit || undefined },
        signal: opts.signal,
      })
      return {
        session: res?.session,
        items: res?.items ?? [],
        turns: res?.turns ?? [],
        requests: res?.requests ?? [],
        events: res?.events ?? [],
        eventSeq: typeof res?.eventSeq === 'number' ? res.eventSeq : 0,
      }
    },
    items: async (sessionID, opts = {}) =>
      (await sessionVerb<{ items?: Item[] }>(ctx, sessionID, 'items', {
        query: { after: opts.after || undefined, before: opts.before || undefined, limit: opts.limit || undefined },
      }))?.items ?? [],
    async *events(sessionID, afterSequence, signal, onOpen) {
      const response = await rawVerb(ctx, 'sessions', sessionID, 'events', {
        query: { afterSequence: afterSequence > 0 ? afterSequence : undefined },
        headers: { Accept: 'text/event-stream' },
        signal,
      })
      if (!response.ok) throw parseFailure(response.status, await response.text().catch(() => ''), response.statusText)
      if (!response.body) throw new ProjectAPIRequestError('the events stream has no body', response.status)
      onOpen?.()
      for await (const frame of readSSE(response.body, signal)) {
        if (!frame.data) continue
        let event: SessionEvent
        try { event = JSON.parse(frame.data) as SessionEvent } catch { continue }
        if (typeof event.seq !== 'number' && frame.id) event.seq = Number(frame.id)
        if (!event.type && frame.event) event.type = frame.event
        yield event
      }
    },
    activeTurn: async sessionID => {
      const view = await sessionVerb<TurnView>(ctx, sessionID, 'active-turn')
      return { turn: view?.turn ?? null, requests: view?.requests ?? [] }
    },
    turn: async (sessionID, input) => (await sessionVerb<{ turn: Turn }>(ctx, sessionID, 'turn', { input })).turn,
    review: async (sessionID, { instructions, clientUserMessageID, skills }) =>
      (await sessionVerb<{ turn: Turn }>(ctx, sessionID, 'review', {
        input: { target: { type: 'current_workspace', instructions }, clientUserMessageID, ...(skills?.length ? { skills } : {}) },
      })).turn,
    steer: async (sessionID, input) => (await sessionVerb<{ item: Item }>(ctx, sessionID, 'steer', { input })).item,
    interrupt: async (sessionID, turnID) => (await sessionVerb<{ turn: Turn }>(ctx, sessionID, 'interrupt', { input: turnID ? { turnID } : {} })).turn,
    continueTurn: async (sessionID, input) => (await sessionVerb<{ turn: Turn }>(ctx, sessionID, 'continue', { input })).turn,
    approve: async (sessionID, input) => (await sessionVerb<{ request: Request }>(ctx, sessionID, 'approval', { input })).request,
    answer: async (sessionID, input) => (await sessionVerb<{ request: Request }>(ctx, sessionID, 'input', { input })).request,
    approvalMode: async sessionID => (await sessionVerb<{ mode: ApprovalMode }>(ctx, sessionID, 'approval-mode')).mode,
    setApprovalMode: async (sessionID, mode) =>
      (await sessionVerb<{ mode: ApprovalMode }>(ctx, sessionID, 'approval-mode', { method: 'POST', input: { mode } })).mode,
    listAttachments: async signal => {
      const response = await rawVerb(ctx, 'projects', project, ATTACHMENTS, { method: 'GET', signal })
      const out = unwrapEnvelope<{ items?: AttachmentReceipt[] }>(response.status, await response.text(), response.statusText)
      return out?.items ?? []
    },
    uploadAttachment: async (file, signal, clientID) => {
      const form = new FormData()
      form.set('draft', 'true')
      if (clientID && ATTACHMENT_ID_RE.test(clientID)) form.set('clientAttachmentID', clientID)
      form.set('file', file, file.name)
      // The browser writes the multipart boundary: no Content-Type here.
      const response = await requireFetch(ctx)(projectVerbPath(ctx, project, ATTACHMENTS), {
        method: 'POST', headers: { Accept: 'application/json' }, body: form, signal, cache: 'no-store',
      })
      return unwrapEnvelope<AttachmentReceipt>(response.status, await response.text(), response.statusText)
    },
    deleteAttachment: async id => {
      const response = await rawVerb(ctx, 'projects', project, ATTACHMENTS, { method: 'DELETE', tail: id })
      if (!response.ok) throw parseFailure(response.status, await response.text().catch(() => ''), response.statusText)
    },
    attachmentBytes: async (id, signal) => {
      const response = await rawVerb(ctx, 'projects', project, ATTACHMENTS, { method: 'GET', tail: id, signal, headers: { Accept: '*/*' } })
      if (!response.ok) throw parseFailure(response.status, await response.text().catch(() => ''), response.statusText)
      return response.blob()
    },
    models: () => kubeClient(ctx).listAll(R.models) as unknown as Promise<ModelObject[]>,
    defaultModel: async () => {
      try {
        const studio = await kubeClient(ctx).get(R.studios, STUDIO_NAME) as unknown as { spec?: { defaultModel?: string } }
        return studio.spec?.defaultModel?.trim() ?? ''
      } catch {
        return ''
      }
    },
    // A turn's `skills` are qualified ids of the project's catalog (the
    // `skills` verb): the bundled skills it has on and the workspace's
    // skills it turned on, as v1's picker listed them.
    skills: async () => {
      const response = await rawVerb(ctx, 'projects', project, 'skills', { method: 'GET' })
      const out = unwrapEnvelope<{ skills?: CatalogEntry[] }>(response.status, await response.text(), response.statusText)
      return (out?.skills ?? [])
        .filter(skill => skill.enabled && typeof skill.id === 'string' && skill.id.includes(':'))
        .map(skill => ({
          id: skill.id,
          name: skill.name || skill.id,
          description: (skill.description ?? '').slice(0, 200),
          scope: skill.scope ?? '',
          enabled: true,
          ...(skill.editable !== undefined ? { editable: skill.editable } : {}),
          ...(skill.packagePath ? { packagePath: skill.packagePath } : {}),
          ...(skill.digest ? { digest: skill.digest } : {}),
        }))
    },
  }
}

// CatalogEntry is one skill of the project's catalog, as the skills verb
// lists it.
interface CatalogEntry {
  id: string
  name?: string
  description?: string
  scope?: string
  enabled?: boolean
  editable?: boolean
  packagePath?: string
  digest?: string
}

// newClientID names one send, so a retried request starts nothing twice.
export function newClientID(): string {
  const random = typeof crypto !== 'undefined' && 'randomUUID' in crypto ? crypto.randomUUID() : `${Date.now()}-${Math.random().toString(36).slice(2)}`
  return `msg-${random}`
}
