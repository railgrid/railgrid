// Predicts whether an add-on route expects full-bleed viewport layout before
// the micro-frontend bundle mounts, using declarative metadata from
// AddonSpec.UI (`pages[].fullBleed` and `resourceRoutes[].fullBleed`).

import type { AddonRow } from '../lib/extensionsApi'

const AGENTS_ADDON = 'agents'

function normalizePath(path: string): string {
  return path.split(/[?#]/, 1)[0].replace(/^\/+|\/+$/g, '')
}

function escapeRegex(value: string): string {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

function matchesAgentsLegacyFullBleed(norm: string): boolean {
  const [head, second] = norm.split('/').filter(Boolean)
  return head === 'threads' || (head === 'projects' && Boolean(second))
}

function matchesResourceRoute(template: string, norm: string): boolean {
  const cleanTemplate = template.trim().replace(/^\/+|\/+$/g, '')
  if (!cleanTemplate.includes('{name}')) return false
  const parts = cleanTemplate.split('{name}')
  if (parts.length !== 2) return false
  const [prefix, suffix] = parts
  const pattern = new RegExp(`^${escapeRegex(prefix)}[^/]+${escapeRegex(suffix)}(?:/.*)?$`)
  return pattern.test(norm)
}

export function expectsAddonFullBleed(
  addonName: string,
  path: string,
  addon: Partial<Pick<AddonRow, 'pages' | 'resourceRoutes'>> | null | undefined,
): boolean {
  const norm = normalizePath(path)

  // Preserve the built-in agents fallback before the catalog loads and until
  // agents declares fullBleed on its own UI manifest.
  if (addonName === AGENTS_ADDON && matchesAgentsLegacyFullBleed(norm)) {
    return true
  }
  if (!addon) return false

  const pages = addon.pages ?? []
  // An exact non-fullBleed AddonPage takes precedence over resourceRoute {name}
  // wildcards so routes such as "<resource>/new" do not flash a workbench skeleton.
  for (const page of pages) {
    if (!page || page.fullBleed) continue
    if (normalizePath(page.path) === norm) return false
  }
  for (let i = 0; i < pages.length; i++) {
    const page = pages[i]
    if (!page?.fullBleed) continue
    const pagePath = normalizePath(page.path)
    if (!pagePath) continue
    if (norm === pagePath || norm.startsWith(`${pagePath}/`)) return true
    if (norm === '' && i === 0) return true
  }

  for (const route of addon.resourceRoutes ?? []) {
    if (!route?.fullBleed || !route.resource) continue
    const template = route.pathTemplate?.trim() || `${route.resource}/{name}`
    if (matchesResourceRoute(template, norm)) return true
  }

  return false
}
