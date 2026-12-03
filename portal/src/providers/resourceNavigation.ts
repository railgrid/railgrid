import {
  AGENT_THREAD_ORIGIN_QUERY,
  CORE_RESOURCE_ROUTES,
  EXPECTED_UID_QUERY,
  agentThreadReturnPath,
  isObjectUID,
  matchesResourceRoutePath,
  resourceRouteName,
  type NavigableProviderEntry,
  type RailgridNavigateDetail,
  type UIResourceRoute,
} from '../portalkit/navigation'
import type { ObjectIdentityState } from '../portalkit/kube'

interface WorkspaceProviders {
  isEnabled(name: string): boolean
  workspaceProvider(name: string): NavigableProviderEntry | undefined
}

/** Route a provider event within the current workspace. The caller owns history. */
export function providerNavigatePath(
  detail: RailgridNavigateDetail | null | undefined,
  providers: WorkspaceProviders,
  sourceProvider?: string,
): string | null {
  if (typeof detail?.path !== 'string') return null
  const { path, target = 'self' } = detail
  if (target === 'self') {
    return sourceProvider ? `/providers/${encodeURIComponent(sourceProvider)}/${path.replace(/^\/+/, '')}` : null
  }
  if (target !== 'portal' && target !== 'provider') return null

  const [pathname, search, extra] = path.split('?')
  if (!pathname || path.includes('#') || extra !== undefined) return null
  if (search !== undefined && !acceptedDestinationQuery(search)) return null

  if (target === 'portal') {
    return CORE_RESOURCE_ROUTES.some(route => matchesResourceRoutePath(route, pathname)) ? '/' + path : null
  }
  const name = typeof detail.provider === 'string' ? detail.provider.trim() : ''
  if (!name || !providers.isEnabled(name)) return null
  const provider = providers.workspaceProvider(name)
  if (provider?.name !== name || provider.ready === false) return null
  const routes = provider.serving?.ui?.resourceRoutes ?? []
  return routes.some(route => matchesResourceRoutePath(route, pathname))
    ? `/providers/${encodeURIComponent(name)}/${path}`
    : null
}

/**
 * A cross-provider destination may carry only the return-to-conversation
 * origin and the expected object UID, each at most once and well formed.
 */
function acceptedDestinationQuery(search: string): boolean {
  const query = [...new URLSearchParams(search)]
  if (query.length === 0) return false
  const seen = new Set<string>()
  for (const [key, value] of query) {
    if (seen.has(key)) return false
    seen.add(key)
    if (key === AGENT_THREAD_ORIGIN_QUERY ? !agentThreadReturnPath(value)
      : key === EXPECTED_UID_QUERY ? !isObjectUID(value)
        : true) return false
  }
  return true
}

/** The object a page was opened expecting, located by its declared route. */
export interface ExpectedObject {
  /** Stable for one page + object, so one page view makes one read. */
  key: string
  group: string
  version: string
  resource: string
  name: string
  uid: string
  label: string
}

/**
 * Find the object a page shows when its URL names an expected UID: match the
 * unscoped route path against the serving provider's declared resource routes
 * (or the portal's core routes). Without a valid UID or a matching route there
 * is nothing to check.
 */
export function expectedObjectForPage(
  routePath: string,
  expectedUID: unknown,
  providers: Pick<WorkspaceProviders, 'workspaceProvider'>,
): ExpectedObject | null {
  if (!isObjectUID(expectedUID)) return null
  const provider = /^\/providers\/([^/]+)\/(.+)$/.exec(routePath)
  let routes: readonly UIResourceRoute[]
  let subPath: string
  if (provider) {
    const entry = providers.workspaceProvider(decodeURIComponent(provider[1]))
    routes = entry?.serving?.ui?.resourceRoutes ?? []
    subPath = provider[2]
  } else {
    routes = CORE_RESOURCE_ROUTES
    subPath = routePath.replace(/^\/+/, '')
  }
  for (const route of routes) {
    const name = resourceRouteName(route, subPath)
    if (name === null) continue
    const slash = route.apiVersion.indexOf('/')
    return {
      key: JSON.stringify([routePath, expectedUID]),
      group: slash > 0 ? route.apiVersion.slice(0, slash) : '',
      version: slash > 0 ? route.apiVersion.slice(slash + 1) : route.apiVersion,
      resource: route.resource,
      name,
      uid: expectedUID,
      label: route.label?.trim() || route.kind,
    }
  }
  return null
}

export interface ExpectedObjectNotice {
  tone: 'warning' | 'error'
  title: string
  message: string
}

/** Copy for an object that is no longer the one the page was opened for. */
export function expectedObjectNotice(object: ExpectedObject, state: ObjectIdentityState): ExpectedObjectNotice | null {
  const { label, name } = object
  switch (state) {
    case 'replaced':
      return {
        tone: 'warning',
        title: `This ${label} was replaced`,
        message: `The ${label} named ${name} that this link pointed to was deleted. You are viewing a different ${label} that now has the same name.`,
      }
    case 'missing':
      return {
        tone: 'warning',
        title: `${name} no longer exists`,
        message: `The ${label} this link pointed to was deleted.`,
      }
    case 'forbidden':
      return {
        tone: 'error',
        title: `You can’t view ${name}`,
        message: `You don’t have access to the ${label} this link points to.`,
      }
    default:
      return null
  }
}
