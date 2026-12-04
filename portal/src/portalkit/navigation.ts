// Canonical portal URL contract.
export const UUID_PATTERN = '[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}'
export const ORGANIZATION_ROUTE = `/:orgID(${UUID_PATTERN})`
// A workspace is named by a UUID; an add-on workspace by "addon-" and a UUID.
export const WORKSPACE_PATTERN = `(?:addon-)?${UUID_PATTERN}`
// vue-router reads a param's pattern up to the first ")", so it cannot hold a
// group. This spells the optional prefix without one; it lets a few misspelt
// prefixes through to the hub, which knows no such workspace.
export const WORKSPACE_ROUTE = `${ORGANIZATION_ROUTE}/:workspaceID([adon]{0,5}-?${UUID_PATTERN})`
const scopePattern = new RegExp(`^/(${UUID_PATTERN})(?:/(${WORKSPACE_PATTERN}))?(?=/|$)`)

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
  if (parsePortalScope(path) || /^\/(?:login|auth|organizations)(?:[/?#]|$)/.test(path)) return path
  if (!scope.orgUUID) return '/organizations'
  const org = `/${encodeURIComponent(scope.orgUUID)}`
  if (!scope.workspaceUUID) {
    if (path === '/settings' || path.startsWith('/settings/')) return org + path
    return org + '/workspaces'
  }
  return `${org}/${encodeURIComponent(scope.workspaceUUID)}${path === '/' ? '' : path}`
}
