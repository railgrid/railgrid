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

/**
 * The query parameter carrying the agents add-on thread path the viewer came
 * from, so the host can offer a "Back to agent thread" return link.
 */
export const AGENT_THREAD_ORIGIN_QUERY = 'fromThread'

const THREAD_RETURN_PATH =
  /^\/addons\/agents\/(?:threads\/(?:~agent\/[A-Za-z0-9._%-]+|[A-Za-z0-9._%-]+\/[A-Za-z0-9._%-]+)|agents\/[A-Za-z0-9._%-]+\/chat(?:\/[A-Za-z0-9._%-]+)?)(?:#msg-[A-Za-z0-9._%-]+)?$/

/**
 * Validate a thread return coordinate from query parameters: accepts only an
 * agents add-on thread or chat path without dot segments, whitespace, or schemes.
 */
export function agentThreadReturnPath(raw: unknown): string | null {
  const candidate = Array.isArray(raw) ? raw[0] : raw
  if (typeof candidate !== 'string' || !candidate || candidate.length > 512) return null
  if (/[\u0000-\u001f\u007f\\\s]/.test(candidate)) return null
  if (!THREAD_RETURN_PATH.test(candidate)) return null
  const [withoutHash] = candidate.split('#', 1)
  const segments = withoutHash.slice('/addons/agents/'.length).split('/')
  for (const segment of segments) {
    let decoded: string
    try {
      decoded = decodeURIComponent(segment)
    } catch {
      return null
    }
    if (!decoded || decoded === '.' || decoded === '..' || decoded.includes('/') || decoded.includes('\\')) return null
  }
  return candidate
}
