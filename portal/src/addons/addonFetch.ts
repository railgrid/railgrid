// The fetch the host hands an add-on's micro-frontend.
//
// An add-on's bundle runs as trusted code in this document (see
// pages/AddonPage.vue), so this is not a sandbox. What it does is keep the
// user's token out of the bundle's hands: the bundle calls ctx.fetch, and the
// host adds Authorization itself, for the places a bundle has business
// with. A request anywhere else fails here, loudly, before it is sent.
//
//   /clusters/<cluster>/                 the workspace the page is open in, in
//                                        kcp: the add-on's kinds there, and the
//                                        verbs it serves on them. On the API
//                                        origin (lib/apiOrigin.ts).
//   /services/mcp/clusters/<cluster>/skills
//                                        that workspace's skill catalog, as
//                                        the hub's MCP service answers it in
//                                        JSON: one path, read as the user.
//                                        On the API origin.
//   /services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/<cluster>/directory
//                                        that workspace's read-only member
//                                        directory (GET only). On the API
//                                        origin.
//   /addons/<add-on>/                    the bundle's own files: a core
//                                        add-on's. On the console's origin,
//                                        where the hub serves them.
//   /organization-addons/<organization>/<add-on>/
//                                        an organization's own add-on's
//                                        (main.js alone, at a granted
//                                        address: addonScript.ts)
//
// A relative path is resolved against the origin its place is on: one below
// /addons or /organization-addons against the console's, any other against
// the API's. So a bundle reaches its workspace with the paths it always
// used, and its own files (the code add-on's oauth-config) with theirs.

// A relative import: this file is built into the add-ons' micro-frontends
// too, through their @portal alias, where the console's @ alias does not
// exist.
import { apiOrigin } from '../lib/apiOrigin.ts'

// Where the hub serves the bundles' files on the console's origin: the same
// as addonScript.ts CORE_ADDONS_UI and ORGANIZATION_ADDONS_UI (repeated so
// this module stands alone; a test keeps them equal).
const CORE_ADDONS_UI = '/addons'
const ORGANIZATION_ADDONS_UI = '/organization-addons'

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
  // onUnauthorized notifies the host when a current request returns HTTP 401.
  onUnauthorized?: () => void
  // isCurrent turns false once the host has replaced the context.
  isCurrent?: () => boolean
  // ended aborts with the context: every request still open then (a watch,
  // a streamed body) is cut, not only the ones that start afterwards.
  ended?: AbortSignal
  // origins are where the two places are: the API origin for the workspace,
  // the console's for the bundle's files. Default: lib/apiOrigin.ts and the
  // document's own origin.
  origins?: Partial<AddonFetchOrigins>
  fetchImpl?: typeof fetch
}

// AddonFetchOrigins are the two origins an add-on's fetch may reach.
export interface AddonFetchOrigins {
  api: string
  console: string
}

function defaultOrigins(given: Partial<AddonFetchOrigins> | undefined): AddonFetchOrigins {
  const console = given?.console ?? (typeof window !== 'undefined' ? window.location.origin : '')
  return { api: given?.api ?? apiOrigin() ?? console, console }
}

export class AddonFetchDeniedError extends Error {
  readonly code = 'ADDON_FETCH_DENIED'

  constructor(addon: string, url: string) {
    super(`add-on "${addon}" may not fetch ${url}: outside its workspace and its own files`)
    this.name = 'AddonFetchDeniedError'
  }
}

// addonFetchPrefixes are the path prefixes one add-on may reach in one
// workspace: the workspace's, on the API origin, then the bundle's files, on
// the console's. Each ends in "/", so a prefix never matches a sibling.
export function addonFetchPrefixes(addon: string, cluster: string, organization = ''): string[] {
  return [workspacePrefix(cluster), filesPrefix(addon, organization)]
}

function workspacePrefix(cluster: string): string {
  return `/clusters/${encodeURIComponent(cluster)}/`
}

// skillCatalogPath is the workspace's skill catalog on the hub's MCP service
// (lib/mcpApi.ts MCP_API, repeated so this module stands alone).
export function skillCatalogPath(cluster: string): string {
  return `/services/mcp/clusters/${encodeURIComponent(cluster)}/skills`
}

// workspaceDirectoryPath is the workspace's read-only effective member
// directory on the tenancy service (lib/tenancyApi.ts, repeated so this module
// stands alone). Strictly GET-only.
export function workspaceDirectoryPath(cluster: string): string {
  return `/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/${encodeURIComponent(cluster)}/directory`
}

function filesPrefix(addon: string, organization: string): string {
  return organization
    ? `${ORGANIZATION_ADDONS_UI}/${encodeURIComponent(organization)}/${encodeURIComponent(addon)}/`
    : `${CORE_ADDONS_UI}/${encodeURIComponent(addon)}/`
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

// isAddonFetchAllowed says whether url is one of the places: the workspace,
// its skill catalog, or its read-only member directory (GET only) on the API
// origin, or the bundle's files on the console's. origins
// may be one origin, which is then both (the standalone dev server).
export function isAddonFetchAllowed(url: URL, origins: string | AddonFetchOrigins, addon: string, cluster: string, organization = '', method = 'GET'): boolean {
  if (!addon || !cluster) return false
  const { api, console } = typeof origins === 'string' ? { api: origins, console: origins } : origins
  const pathname = plainPathname(url)
  if (pathname === null) return false
  const verb = (method || 'GET').toUpperCase()
  if (url.origin === api) {
    if (pathname.startsWith(workspacePrefix(cluster)) || pathname === skillCatalogPath(cluster)) return true
    if (pathname === workspaceDirectoryPath(cluster) && verb === 'GET') return true
  }
  return url.origin === console && pathname.startsWith(filesPrefix(addon, organization))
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

// isConsolePath says whether a relative path is one the hub serves on the
// console's origin: the bundles' files. Everything else is on the API's.
function isConsolePath(path: string): boolean {
  const pathname = path.split(/[?#]/, 1)[0]
  return [CORE_ADDONS_UI, ORGANIZATION_ADDONS_UI].some(prefix => pathname === prefix || pathname.startsWith(prefix + '/'))
}

// requestURL is the request's absolute URL. A Request's is already absolute;
// a relative string or URL is resolved against the origin its path is on.
function requestURL(input: RequestInfo | URL, origins: AddonFetchOrigins): URL {
  if (typeof Request !== 'undefined' && input instanceof Request) return new URL(input.url, origins.api)
  const given = input instanceof URL ? input.href : String(input)
  return new URL(given, isConsolePath(given) ? origins.console : origins.api)
}

export function createAddonFetch(options: AddonFetchOptions): AddonFetch {
  const origins = defaultOrigins(options.origins)
  const fetchImpl = options.fetchImpl ?? ((input, init) => fetch(input, init))
  const assertCurrent = () => {
    if (options.isCurrent?.() === false) throw new DOMException('The workspace has changed', 'AbortError')
  }
  return async (input, init) => {
    assertCurrent()
    const isRequest = typeof Request !== 'undefined' && input instanceof Request
    const method = (init?.method ?? (isRequest ? (input as Request).method : 'GET')).toUpperCase()
    const url = requestURL(input, origins)
    if (!isAddonFetchAllowed(url, origins, options.addon, options.cluster, options.organization, method)) {
      throw new AddonFetchDeniedError(options.addon, url.toString())
    }
    // A refresh is a round trip; the workspace may have changed under it.
    const token = await options.getToken()
    assertCurrent()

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
    if (response.status === 401) options.onUnauthorized?.()
    return response
  }
}
