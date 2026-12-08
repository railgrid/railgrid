// The fetch the host hands an add-on's micro-frontend.
//
// An add-on's bundle runs as trusted code in this document (see
// pages/AddonPage.vue), so this is not a sandbox. What it does is keep the
// user's token out of the bundle's hands: the bundle calls ctx.fetch, and the
// host adds Authorization itself, for the two places a bundle has business
// with. A request anywhere else fails here, loudly, before it is sent.
//
//   /clusters/<cluster>/                 the workspace the page is open in, in
//                                        kcp: the add-on's kinds there, and the
//                                        verbs it serves on them
//   /services/portal/addons/<add-on>/    the bundle's own files: a core
//                                        add-on's
//   /services/portal/organization-addons/<organization>/<add-on>/
//                                        an organization's own add-on's
//                                        (main.js alone, at a granted
//                                        address: addonScript.ts)

export type AddonFetch = (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>

export interface AddonFetchOptions {
  addon: string
  // organization is set for an organization's own add-on: its files are
  // below that organization's address, not the core add-ons'.
  organization?: string
  // cluster is the kcp logical cluster of the workspace the context was made
  // for. A context is for one workspace; switching makes a new one.
  cluster: string
  // getToken resolves the bearer for one request, refreshing it when expired.
  getToken: () => Promise<string | null>
  // isCurrent turns false once the host has replaced the context.
  isCurrent?: () => boolean
  // ended aborts with the context: every request still open then (a watch,
  // a streamed body) is cut, not only the ones that start afterwards.
  ended?: AbortSignal
  origin?: string
  fetchImpl?: typeof fetch
}

export class AddonFetchDeniedError extends Error {
  readonly code = 'ADDON_FETCH_DENIED'

  constructor(addon: string, url: string) {
    super(`add-on "${addon}" may not fetch ${url}: outside its workspace and its own files`)
    this.name = 'AddonFetchDeniedError'
  }
}

// addonFetchPrefixes are the path prefixes one add-on may reach in one
// workspace. Each ends in "/", so a prefix never matches a sibling.
export function addonFetchPrefixes(addon: string, cluster: string, organization = ''): string[] {
  const files = organization
    ? `/services/portal/organization-addons/${encodeURIComponent(organization)}/${encodeURIComponent(addon)}/`
    : `/services/portal/addons/${encodeURIComponent(addon)}/`
  return [`/clusters/${encodeURIComponent(cluster)}/`, files]
}

// plainPathname is the URL's path, or null for one whose segments could mean
// something else to the server than they compare as here: empty segments, dot
// segments, encoded separators.
function plainPathname(url: URL): string | null {
  const pathname = url.pathname
  if (pathname.includes('//') || pathname.includes('\\')) return null
  for (const segment of pathname.split('/').slice(1)) {
    let decoded: string
    try {
      decoded = decodeURIComponent(segment)
    } catch {
      return null
    }
    if (decoded === '.' || decoded === '..' || decoded.includes('/') || decoded.includes('\\')) return null
  }
  return pathname
}

export function isAddonFetchAllowed(url: URL, origin: string, addon: string, cluster: string, organization = ''): boolean {
  if (!addon || !cluster || url.origin !== origin) return false
  const pathname = plainPathname(url)
  return pathname !== null && addonFetchPrefixes(addon, cluster, organization).some(prefix => pathname.startsWith(prefix))
}

// joinSignals is one signal that aborts when any of signals does. It is
// AbortSignal.any where the browser has it (which lets go of a finished
// request's signal); elsewhere, listeners that live as long as the context.
function joinSignals(signals: (AbortSignal | null | undefined)[]): AbortSignal | undefined {
  const present = signals.filter((signal): signal is AbortSignal => !!signal)
  if (present.length <= 1) return present[0]
  const any = (AbortSignal as unknown as { any?: (signals: AbortSignal[]) => AbortSignal }).any
  if (typeof any === 'function') return any.call(AbortSignal, present)
  const controller = new AbortController()
  for (const signal of present) {
    if (signal.aborted) {
      controller.abort(signal.reason)
      break
    }
    signal.addEventListener('abort', () => { if (!controller.signal.aborted) controller.abort(signal.reason) }, { once: true })
  }
  return controller.signal
}

function requestURL(input: RequestInfo | URL, origin: string): URL {
  if (typeof Request !== 'undefined' && input instanceof Request) return new URL(input.url, origin)
  if (input instanceof URL) return new URL(input.href, origin)
  return new URL(String(input), origin)
}

export function createAddonFetch(options: AddonFetchOptions): AddonFetch {
  const origin = options.origin ?? window.location.origin
  const fetchImpl = options.fetchImpl ?? ((input, init) => fetch(input, init))
  const assertCurrent = () => {
    if (options.isCurrent?.() === false) throw new DOMException('The workspace has changed', 'AbortError')
  }
  return async (input, init) => {
    assertCurrent()
    const url = requestURL(input, origin)
    if (!isAddonFetchAllowed(url, origin, options.addon, options.cluster, options.organization)) {
      throw new AddonFetchDeniedError(options.addon, url.toString())
    }
    // A refresh is a round trip; the workspace may have changed under it.
    const token = await options.getToken()
    assertCurrent()

    const isRequest = typeof Request !== 'undefined' && input instanceof Request
    const headers = new Headers(init?.headers ?? (isRequest ? (input as Request).headers : undefined))
    if (token) headers.set('Authorization', `Bearer ${token}`)
    else headers.delete('Authorization')
    // The host's headers and credentials mode go last: they are not the
    // bundle's to set. The context's end aborts the request with the bundle's
    // own signal.
    const signal = joinSignals([init?.signal ?? (isRequest ? (input as Request).signal : undefined), options.ended])
    const next: RequestInit = { ...init, credentials: 'same-origin', headers, ...(signal ? { signal } : {}) }
    const response = isRequest ? await fetchImpl(new Request(input as Request, next)) : await fetchImpl(url.toString(), next)
    assertCurrent()
    return response
  }
}
