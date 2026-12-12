// Where an add-on's page may send the person: another add-on's page, or one
// of a closed set of the console's own pages, always in the workspace the
// page is open in. The host resolves a target here (pages/AddonPage.vue's
// hrefFor and navigateTo); nothing else reaches the router through it.
//
// A target names a place, not a URL: an add-on by name and a path below its
// page, or a console page by name. A path is plain segments with an optional
// query and fragment; anything that could step out of the add-on's page
// (dot segments, empty segments, encoded or back slashes, a scheme, control
// characters) is refused, so the result is always below the workspace.
//
// An add-on the workspace has not bound (or that brings no pages) resolves to
// the workspace's add-on catalog (/addons) with ?addon=<name>, which says so, rather
// than to a page that cannot open.

import type { ConsolePage } from './addonContext'

export interface ResolvedTarget {
  // path is the router path below the workspace: "/addons/<name>/<path>",
  // "/addons", "/" or "/mcp". The host puts the workspace in front of it.
  path: string
  query: Record<string, string>
  hash: string
  // missing is the add-on asked for when the workspace has not bound it.
  missing?: string
}

const ADDON_NAME = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/
const CONSOLE_PAGES: Record<ConsolePage, string> = { home: '/', mcp: '/mcp' }
const SEGMENT = /^[A-Za-z0-9._~!$&'()*+,;=:@%-]+$/
const MAX_PATH = 2048

function isRecord(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value)
}

// splitPath checks an add-on's path and splits it. null means refused.
export function splitAddonPath(raw: unknown): { segments: string[]; query: Record<string, string>; hash: string } | null {
  if (raw === undefined || raw === null) return { segments: [], query: {}, hash: '' }
  if (typeof raw !== 'string' || raw.length > MAX_PATH) return null
  if (/[\u0000-\u001f\u007f\\\s]/.test(raw)) return null
  let rest = raw
  let hash = ''
  const hashAt = rest.indexOf('#')
  if (hashAt >= 0) {
    hash = rest.slice(hashAt)
    rest = rest.slice(0, hashAt)
  }
  let search = ''
  const queryAt = rest.indexOf('?')
  if (queryAt >= 0) {
    search = rest.slice(queryAt + 1)
    rest = rest.slice(0, queryAt)
  }
  // One leading slash is the path's start, not a root: it stays below the add-on.
  if (rest.startsWith('/')) rest = rest.slice(1)
  const segments = rest ? rest.split('/') : []
  for (const segment of segments) {
    if (!segment || !SEGMENT.test(segment)) return null
    let decoded: string
    try {
      decoded = decodeURIComponent(segment)
    } catch {
      return null
    }
    if (decoded === '.' || decoded === '..' || decoded.includes('/') || decoded.includes('\\')) return null
  }
  const query: Record<string, string> = {}
  try {
    for (const [key, value] of new URLSearchParams(search)) query[key] = value
  } catch {
    return null
  }
  return { segments, query, hash: hash === '#' ? '' : hash }
}

// resolveAddonTarget resolves a target against the add-ons the workspace has
// bound with pages. null means refused.
export function resolveAddonTarget(target: unknown, isBound: (addon: string) => boolean): ResolvedTarget | null {
  if (!isRecord(target)) return null
  const keys = Object.keys(target)
  if ('console' in target) {
    if (keys.some(key => key !== 'console')) return null
    const page = target.console
    if (typeof page !== 'string' || !Object.prototype.hasOwnProperty.call(CONSOLE_PAGES, page)) return null
    return { path: CONSOLE_PAGES[page as ConsolePage], query: {}, hash: '' }
  }
  if (keys.some(key => key !== 'addon' && key !== 'path')) return null
  const addon = target.addon
  if (typeof addon !== 'string' || !ADDON_NAME.test(addon)) return null
  const parts = splitAddonPath(target.path)
  if (!parts) return null
  if (!isBound(addon)) return { path: '/addons', query: { addon }, hash: '', missing: addon }
  const path = ['/addons', addon, ...parts.segments].join('/')
  return { path, query: parts.query, hash: parts.hash }
}

/** Map legacy `/addons/apps/...` URLs to `/addons/agents/projects/...` when `agents` is bound. */
export function legacyAppsRedirectPath(addonName: string, subPath: string, agentsBound: boolean): string | null {
  if (addonName !== 'apps' || !agentsBound) return null
  const parts = splitAddonPath(subPath)
  if (!parts) return '/addons/agents/projects'
  const [head, second] = parts.segments
  if (!head || head === '~projects') {
    return second ? `/addons/agents/projects/${second}` : '/addons/agents/projects'
  }
  if (!head.startsWith('~')) {
    return `/addons/agents/projects/${head}`
  }
  return '/addons/agents/projects'
}
