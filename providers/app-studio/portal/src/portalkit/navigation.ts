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

export function withAgentThreadOrigin(path: string, agent: string, threadID: string): string {
  if (!agentThreadCoordinate.test(agent) || !isAgentThreadID(threadID)) return path
  const [pathname, search] = path.split('?', 2)
  const query = new URLSearchParams(search)
  query.set(AGENT_THREAD_ORIGIN_QUERY, `${agent}/${threadID}`)
  return `${pathname}?${query}`
}

/** Convert an origin coordinate into the only allowed workspace return route. */
export function agentThreadReturnPath(origin: unknown): string | null {
  if (typeof origin !== 'string') return null
  const [agent, threadID, extra] = origin.split('/')
  if (extra !== undefined || !agentThreadCoordinate.test(agent) || !threadID || !isAgentThreadID(threadID)) return null
  return `/providers/agents/#/agents/${encodeURIComponent(agent)}/chat?thread=${encodeURIComponent(threadID)}`
}

export interface RailgridNavigateDetail {
  path: string
  replace?: boolean
  /** 'self' (default) scopes to current provider; 'provider' targets detail.provider; 'portal' targets host workspace root. */
  target?: 'self' | 'provider' | 'portal'
  provider?: string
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
  serving?: {
    ui?: {
      resourceRoutes?: UIResourceRoute[]
    }
  }
}

export interface ResourceDestination {
  target: 'provider' | 'portal'
  provider?: string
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

function expandPathTemplate(template: string, name: string): string | null {
  const trimmed = template.trim().replace(/^\/+/, '')
  if (!trimmed || trimmed.includes('..') || trimmed.includes('://') || /[?#\\]/.test(trimmed)) return null
  return trimmed.replace(/\{name\}/g, encodeURIComponent(name))
}

/**
 * Resolve a Railgrid resource coordinate to a scoped portal href and
 * railgrid-navigate payload using the provider catalog's serving.ui.resourceRoutes
 * (defaulting pathTemplate to `<resource>/{name}`) plus core portal routes.
 */
export function resolveResourceDestination(
  ref: { provider?: string; apiVersion?: string; kind: string; resource?: string; name: string },
  providers: readonly NavigableProviderEntry[],
  scope?: Partial<NavigationScope> | null,
): ResourceDestination | null {
  const name = ref.name.trim()
  if (!name) return null

  const coreMatch = CORE_RESOURCE_ROUTES.find(
    (entry) =>
      (!ref.provider || ref.provider === 'portal' || ref.provider === 'core') &&
      entry.kind === ref.kind &&
      (!ref.apiVersion || entry.apiVersion === ref.apiVersion) &&
      (!ref.resource || entry.resource === ref.resource),
  )
  if (coreMatch) {
    const path = expandPathTemplate(coreMatch.pathTemplate || `${coreMatch.resource}/{name}`, name)
    if (!path) return null
    return {
      target: 'portal',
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
        entry.kind === ref.kind &&
        (!ref.apiVersion || entry.apiVersion === ref.apiVersion) &&
        (!ref.resource || entry.resource === ref.resource),
    )
    if (!match) continue
    const template = match.pathTemplate?.trim() || `${match.resource}/{name}`
    const path = expandPathTemplate(template, name)
    if (!path) continue
    return {
      target: 'provider',
      provider: provider.name,
      path,
      href: portalHref(`/providers/${encodeURIComponent(provider.name)}/${path}`, scope),
      label: match.label || match.kind,
    }
  }
  return null
}
