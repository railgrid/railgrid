// Every request of the add-on's pages, through kcp with the console's fetch
// (ctx.fetch), which signs them as the person using the page:
//
//   - the Rotas of the workspace, objects in kcp, with the kube client;
//   - the add-on's backend: its endpoints, workspace resources of its API
//     (GET .../shifts, GET .../on-call[/<rota>]), which kcp forwards to the
//     add-on and the add-on answers from its database.
//
// Nothing here calls the global fetch: ctx.fetch refuses anything outside the
// workspace and the bundle's own files, and adds the credential the bundle
// never sees.
import { createKubeClient, kubeResourcePath, type KubeClient, type KubeResourceRef } from '@portal/portalkit/kube'
import type { WatchTarget } from '@portal/portalkit/watch'
import { onCallEndpoint, rotas, shiftsEndpoint, type Rota, type Shift } from './addon'
import type { QuickstartContext } from './context'

export interface ShiftsQuery {
  from?: Date
  to?: Date
  rota?: string
  person?: string
}

export interface OncallAPI {
  kube: KubeClient
  list(): Promise<Rota[]>
  get(name: string): Promise<Rota>
  create(rota: Rota): Promise<Rota>
  remove(name: string, uid?: string): Promise<void>
  // shifts asks the backend for the shifts in a window (from now, a week,
  // unset), of every Rota or one, of everyone or one person.
  shifts(query?: ShiftsQuery): Promise<{ from: string; to: string; shifts: Shift[] }>
  // onCall asks the backend who is on call now, on every Rota or one.
  onCall(rota?: string): Promise<{ at: string; onCall: Shift[] }>
  // watchTarget is the collection a page watches to know when to read again.
  watchTarget(name?: string): WatchTarget
}

export function oncallAPI(ctx: Pick<QuickstartContext, 'fetch' | 'cluster'>): OncallAPI {
  const kube = createKubeClient({ fetch: ctx.fetch, cluster: ctx.cluster, fieldManager: 'oncall-portal' })
  // endpoint GETs one of the add-on's endpoints, or one object of it, and
  // reads the answer as a verb's: the same envelope.
  const endpoint = async <T>(ref: KubeResourceRef, name: string | undefined, query: Record<string, string | undefined>): Promise<T> => {
    const params = new URLSearchParams()
    for (const [key, value] of Object.entries(query)) if (value) params.set(key, value)
    const qs = params.toString()
    const path = kubeResourcePath(ctx.cluster, ref, { name }) + (qs ? `?${qs}` : '')
    return endpointResult<T>(await ctx.fetch(path, { method: 'GET', headers: { Accept: 'application/json' } }))
  }
  const time = (d?: Date) => (d ? d.toISOString().replace(/\.\d{3}Z$/, 'Z') : undefined)
  return {
    kube,
    list: () => kube.listAll<Rota>(rotas),
    get: name => kube.get<Rota>(rotas, name),
    create: rota => kube.create<Rota>(rotas, rota),
    async remove(name, uid) {
      await kube.delete(rotas, name, uid ? { preconditions: { uid } } : {})
    },
    shifts: (query = {}) => endpoint(shiftsEndpoint, undefined, { from: time(query.from), to: time(query.to), rota: query.rota, person: query.person }),
    onCall: rota => endpoint(onCallEndpoint, rota, {}),
    watchTarget: name => ({ cluster: ctx.cluster, ref: rotas, ...(name ? { fieldSelector: `metadata.name=${name}` } : {}) }),
  }
}

// endpointResult reads the envelope the add-on's endpoints answer with, the
// one its verbs answer with too: {"result": ...} or {"error": {"code",
// "message"}} (addon.Result and addon.Fail in the SDK). kcp's own refusals
// are a Kubernetes Status.
export async function endpointResult<T>(response: Response): Promise<T> {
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
