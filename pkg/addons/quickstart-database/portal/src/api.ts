// Every request of the add-on's pages, through kcp with the console's fetch
// (ctx.fetch), which signs them as the person using the page:
//
//   - the Guestbooks of the workspace, objects in kcp, with the kube client;
//   - their entries, rows of the add-on's database, with the add-on's verbs
//     on one book: POST .../guestbooks/<name>/sign and
//     GET .../guestbooks/<name>/entries.
//
// Nothing here calls the global fetch: ctx.fetch refuses anything outside the
// workspace and the bundle's own files, and adds the credential the bundle
// never sees.
import { createKubeClient, type KubeClient } from '@portal/portalkit/kube'
import type { WatchTarget } from '@portal/portalkit/watch'
import { guestbooks, type EntriesPage, type Entry, type Guestbook } from './addon'
import type { QuickstartContext } from './context'

export interface GuestbooksAPI {
  kube: KubeClient
  list(): Promise<Guestbook[]>
  get(name: string): Promise<Guestbook>
  create(book: Guestbook): Promise<Guestbook>
  setClosed(name: string, closed: boolean): Promise<Guestbook>
  remove(name: string, uid?: string): Promise<void>
  // sign adds the person's signature to the book (the sign verb).
  sign(name: string, message: string): Promise<Entry>
  // entries reads a page of the book's entries, newest first (the entries
  // verb); before is the last entry of the page shown, for older ones.
  entries(name: string, options?: { before?: number; limit?: number }): Promise<EntriesPage>
  // watchTarget is the collection a page watches to know when to read again.
  watchTarget(name?: string): WatchTarget
}

export function guestbooksAPI(ctx: Pick<QuickstartContext, 'fetch' | 'cluster'>): GuestbooksAPI {
  const kube = createKubeClient({ fetch: ctx.fetch, cluster: ctx.cluster, fieldManager: 'guestbook-portal' })
  const verb = async <T>(name: string, verbName: string, init: RequestInit, query?: Record<string, number | undefined>): Promise<T> => {
    const response = await ctx.fetch(kube.verbPath(guestbooks, name, verbName, { query }), {
      ...init,
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
    })
    return verbResult<T>(response)
  }
  return {
    kube,
    list: () => kube.listAll<Guestbook>(guestbooks),
    get: name => kube.get<Guestbook>(guestbooks, name),
    create: book => kube.create<Guestbook>(guestbooks, book),
    setClosed: (name, closed) => kube.patch<Guestbook>(guestbooks, name, { spec: { closed } }),
    async remove(name, uid) {
      await kube.delete(guestbooks, name, uid ? { preconditions: { uid } } : {})
    },
    sign: (name, message) => verb<Entry>(name, 'sign', { method: 'POST', body: JSON.stringify({ input: { message } }) }),
    entries: (name, options = {}) => verb<EntriesPage>(name, 'entries', { method: 'GET' }, { before: options.before, limit: options.limit }),
    watchTarget: name => ({ cluster: ctx.cluster, ref: guestbooks, ...(name ? { fieldSelector: `metadata.name=${name}` } : {}) }),
  }
}

// verbResult reads the envelope every add-on verb answers with:
// {"result": ...} or {"error": {"code", "message"}} (addon.Result and
// addon.Fail in the SDK). kcp's own refusals are a Kubernetes Status.
export async function verbResult<T>(response: Response): Promise<T> {
  const text = await response.text()
  let body: { result?: T; error?: { code?: string; message?: string }; message?: string } = {}
  try {
    body = text ? JSON.parse(text) : {}
  } catch {
    // Not JSON: the status line says what went wrong.
  }
  if (!response.ok || body.error) {
    const message = body.error?.message || body.message || `${response.status} ${response.statusText}`.trim()
    throw new Error(message)
  }
  return body.result as T
}

// errorMessage is what a page shows of a failure.
export function errorMessage(error: unknown): string {
  if (error instanceof Error) return error.message
  return String(error)
}
