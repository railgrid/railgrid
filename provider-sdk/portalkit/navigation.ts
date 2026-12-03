// Canonical portal URL contract. Navigation is separate from provider asset URLs.
export const UUID_PATTERN = '[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}'
export const ORGANIZATION_ROUTE = `/:orgID(${UUID_PATTERN})`
export const WORKSPACE_ROUTE = `${ORGANIZATION_ROUTE}/:workspaceID(${UUID_PATTERN})`
const scopePattern = new RegExp(`^/(${UUID_PATTERN})(?:/(${UUID_PATTERN}))?(?=/|$)`)

export interface NavigationScope {
  orgUUID: string | null
  workspaceUUID: string | null
}

/** Takes a router path (without /ui); global routes have no scope. */
export function parsePortalScope(path: string): NavigationScope | null {
  const match = scopePattern.exec(path)
  return match ? { orgUUID: match[1], workspaceUUID: match[2] ?? null } : null
}

export function portalRoutePath(path: string): string {
  return path.replace(scopePattern, '') || '/'
}

/** Builds a router path. No remembered/default workspace is inferred here. */
export function scopedPath(path: string, scope: NavigationScope): string {
  if (parsePortalScope(path) || /^\/(?:login|auth|organizations|bonkers)(?:[/?#]|$)/.test(path)) return path
  if (!scope.orgUUID) return '/organizations'
  const org = `/${encodeURIComponent(scope.orgUUID)}`
  if (!scope.workspaceUUID) {
    if (path === '/settings' || path.startsWith('/settings/')) return org + path
    return path === '/providers' ? org + path : org + '/workspaces'
  }
  return `${org}/${encodeURIComponent(scope.workspaceUUID)}${path === '/' ? '' : path}`
}

/** Native links use the current document's URL, never cross-tab localStorage. */
export function portalHref(path: string, scope?: Partial<NavigationScope> | null): string {
  const route = path.replace(/^\/ui(?=\/|$)/, '') || '/'
  const current = scope === undefined && typeof window !== 'undefined' && !!window.location?.pathname
    ? parsePortalScope(window.location.pathname.replace(/^\/ui(?=\/|$)/, ''))
    : scope
  return current ? '/ui' + scopedPath(route, { orgUUID: current.orgUUID ?? null, workspaceUUID: current.workspaceUUID ?? null }) : '/ui/'
}

export const AGENT_THREAD_ORIGIN_QUERY = 'fromAgentThread'
const agentThreadCoordinate = /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,252}$/

export function isAgentThreadID(value: string | null): value is string {
  return value !== null && agentThreadCoordinate.test(value)
}

/**
 * Tag a destination with the conversation it was opened from, so the host can
 * offer a way back. A message ID returns to that exact message.
 */
export function withAgentThreadOrigin(path: string, agent: string, threadID: string, messageID?: string): string {
  if (!agentThreadCoordinate.test(agent) || !isAgentThreadID(threadID)) return path
  const [pathname, search] = path.split('?', 2)
  const query = new URLSearchParams(search)
  const message = messageID && isAgentThreadID(messageID) ? `/${messageID}` : ''
  query.set(AGENT_THREAD_ORIGIN_QUERY, `${agent}/${threadID}${message}`)
  return `${pathname}?${query}`
}

/**
 * The query parameter naming the exact object (by UID) a destination was
 * opened to show. A resource citation sets it, and the host checks it against
 * the object on the page whichever way the page was opened, so a replaced or
 * deleted object is reported instead of silently shown.
 */
export const EXPECTED_UID_QUERY = 'expectedUID'
const objectUID = /^[0-9a-fA-F][0-9a-fA-F-]{10,62}[0-9a-fA-F]$/

export function isObjectUID(value: unknown): value is string {
  return typeof value === 'string' && objectUID.test(value)
}

/** Tag a destination with the UID of the object it is expected to show. */
export function withExpectedUID(path: string, uid: string): string {
  if (!isObjectUID(uid)) return path
  const [pathname, search] = path.split('?', 2)
  const query = new URLSearchParams(search)
  query.set(EXPECTED_UID_QUERY, uid)
  return `${pathname}?${query}`
}

/** Convert an origin coordinate into the only allowed workspace return route. */
export function agentThreadReturnPath(origin: unknown): string | null {
  if (typeof origin !== 'string') return null
  const [agent, threadID, messageID, extra] = origin.split('/')
  if (extra !== undefined || !agentThreadCoordinate.test(agent) || !threadID || !isAgentThreadID(threadID)) return null
  if (messageID !== undefined && !isAgentThreadID(messageID)) return null
  const message = messageID ? `&message=${encodeURIComponent(messageID)}` : ''
  return `/providers/agents/#/agents/${encodeURIComponent(agent)}/chat?thread=${encodeURIComponent(threadID)}${message}`
}

export interface RailgridNavigateDetail {
  path: string
  replace?: boolean
  /** 'self' (default) scopes to current provider; 'provider' targets detail.provider; 'portal' targets host workspace root. */
  target?: 'self' | 'provider' | 'portal'
  provider?: string
}

/** Kubernetes versions of the same group address the same resource identity. */
export function sameResourceAPIGroup(left: string, right: string): boolean {
  const group = (apiVersion: string) => apiVersion.includes('/') ? apiVersion.split('/')[0] : ''
  return group(left) === group(right)
}

export interface UIResourceRoute {
  apiVersion: string
  kind: string
  resource: string
  pathTemplate?: string
  label?: string
}

export interface NavigableProviderEntry {
  name: string
  displayName?: string
  ready?: boolean
  export?: { path?: string }
  serving?: {
    ui?: {
      resourceRoutes?: UIResourceRoute[]
    }
  }
}

export interface ResourceDestination {
  target: 'provider' | 'portal'
  provider?: string
  /** The kind the route serves, as the hub resolved it from the APIExport. */
  kind: string
  path: string
  href: string
  label: string
}

export const CORE_RESOURCE_ROUTES: readonly UIResourceRoute[] = [
  {
    apiVersion: 'railgrid.ai/v1alpha1',
    kind: 'MCPServer',
    resource: 'mcpservers',
    pathTemplate: 'mcp/{name}',
    label: 'MCP Server',
  },
]

export function isResourcePathTemplate(template: string): boolean {
  return template.includes('{name}') && template.replace(/\{name\}/g, 'name').split('/')
    .every(segment => segment.match(/^[a-zA-Z0-9_~-][a-zA-Z0-9._~-]*$/)?.[0] === segment)
}

function isResourcePathName(name: string): boolean {
  return !!name && name !== '.' && name !== '..' && !/[/%\\\x00-\x1f\x7f]/.test(name)
}

function expandPathTemplate(template: string, name: string): string | null {
  if (!isResourcePathTemplate(template) || !isResourcePathName(name)) return null
  return template.replace(/\{name\}/g, encodeURIComponent(name))
}

/** Check a path emitted by the resource linker against an advertised route. */
/**
 * The object name a route's path template addresses at path, or null when the
 * path is not that route's destination. The inverse of the template expansion
 * resolveResourceDestination performs.
 */
export function resourceRouteName(route: UIResourceRoute, path: string): string | null {
  const template = route.pathTemplate?.trim() || `${route.resource}/{name}`
  if (!isResourcePathTemplate(template)) return null
  // Periods are the only regex metacharacters allowed in template literals.
  const [first, ...suffixes] = template.split('{name}').map(part => part.replace(/\./g, '\\.'))
  const match = new RegExp(`^${first}([^/]+?)${suffixes.join('(?:\\1)')}$`).exec(path)
  if (!match || match[0] !== path) return null
  try {
    const name = decodeURIComponent(match[1])
    return expandPathTemplate(template, name) === path ? name : null
  } catch {
    return null
  }
}

export function matchesResourceRoutePath(route: UIResourceRoute, path: string): boolean {
  return resourceRouteName(route, path) !== null
}

/**
 * Resolve a Railgrid resource coordinate to a scoped portal href and
 * railgrid-navigate payload using the provider catalog's serving.ui.resourceRoutes
 * (defaulting pathTemplate to `<resource>/{name}`) plus core portal routes.
 */
export function resolveResourceDestination(
  ref: { provider?: string; apiVersion?: string; kind?: string; resource?: string; name: string },
  providers: readonly NavigableProviderEntry[],
  scope?: Partial<NavigationScope> | null,
): ResourceDestination | null {
  const name = ref.name.trim()
  if (!name) return null

  const coreMatch = CORE_RESOURCE_ROUTES.find(
    (entry) =>
      (!ref.provider || ref.provider === 'portal' || ref.provider === 'core') &&
      (!ref.kind || entry.kind === ref.kind) &&
      (!ref.apiVersion || sameResourceAPIGroup(entry.apiVersion, ref.apiVersion)) &&
      (!ref.resource || entry.resource === ref.resource),
  )
  if (coreMatch) {
    const path = expandPathTemplate(coreMatch.pathTemplate || `${coreMatch.resource}/{name}`, name)
    if (!path) return null
    return {
      target: 'portal',
      kind: coreMatch.kind,
      path,
      href: portalHref('/' + path, scope),
      label: coreMatch.label || coreMatch.kind,
    }
  }

  for (const provider of providers) {
    if (provider.ready === false) continue
    if (ref.provider && provider.name !== ref.provider) continue
    const routes = provider.serving?.ui?.resourceRoutes ?? []
    const match = routes.find(
      (entry) =>
        (!ref.kind || entry.kind === ref.kind) &&
        (!ref.apiVersion || sameResourceAPIGroup(entry.apiVersion, ref.apiVersion)) &&
        (!ref.resource || entry.resource === ref.resource),
    )
    if (!match) continue
    const template = match.pathTemplate?.trim() || `${match.resource}/{name}`
    const path = expandPathTemplate(template, name)
    if (!path) continue
    return {
      target: 'provider',
      provider: provider.name,
      kind: match.kind,
      path,
      href: portalHref(`/providers/${encodeURIComponent(provider.name)}/${path}`, scope),
      label: match.label || match.kind,
    }
  }
  return null
}
