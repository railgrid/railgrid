// Every request of the add-on's pages: the Greetings of the workspace the
// page is open in, read and written through kcp with the console's fetch
// (ctx.fetch), which signs them as the person using the page. Nothing here
// calls the global fetch: ctx.fetch refuses anything outside the workspace
// and the bundle's own files, and adds the credential the bundle never sees.

import { createKubeClient, type KubeClient } from '@portal/portalkit/kube'
import type { WatchTarget } from '@portal/portalkit/watch'
import { greetings, type Greeting } from './addon'
import type { QuickstartContext } from './context'

export interface GreetResult {
  message: string
  to: string
}

export interface GreetingsAPI {
  kube: KubeClient
  list(): Promise<Greeting[]>
  get(name: string): Promise<Greeting>
  create(greeting: Greeting): Promise<Greeting>
  remove(name: string, uid?: string): Promise<void>
  // greet calls the add-on's verb on one Greeting:
  // POST /clusters/<cluster>/apis/<group>/<version>/greetings/<name>/greet
  greet(name: string): Promise<GreetResult>
  // watchTarget is the collection a page watches to know when to read again.
  watchTarget(name?: string): WatchTarget
}

export function greetingsAPI(ctx: Pick<QuickstartContext, 'fetch' | 'cluster'>): GreetingsAPI {
  const kube = createKubeClient({ fetch: ctx.fetch, cluster: ctx.cluster, fieldManager: 'quickstart-portal' })
  return {
    kube,
    list: () => kube.listAll<Greeting>(greetings),
    get: name => kube.get<Greeting>(greetings, name),
    create: greeting => kube.create<Greeting>(greetings, greeting),
    async remove(name, uid) {
      await kube.delete(greetings, name, uid ? { preconditions: { uid } } : {})
    },
    async greet(name) {
      const response = await ctx.fetch(kube.verbPath(greetings, name, 'greet'), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
        body: JSON.stringify({ input: {} }),
      })
      return verbResult<GreetResult>(response)
    },
    watchTarget: name => ({ cluster: ctx.cluster, ref: greetings, ...(name ? { fieldSelector: `metadata.name=${name}` } : {}) }),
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
