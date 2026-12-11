// Pure helpers for Workspace Home's no-Agents empty states and dependency-ordered binding.

import type { AddonRow } from '@/lib/extensionsApi'

export type HomeEmptyMode = 'bare' | 'fresh' | 'launcher'

const FEATURED_STARTER_PRIORITY = ['worksuite', 'edges', 'code', 'infrastructure']

/**
 * Returns unique required add-on names (transitively) needed by `targetName`
 * that do not exist in `addons` (undeployed on the cluster). Cycle-safe.
 */
export function missingCatalogRequires(addons: readonly AddonRow[], targetName: string): string[] {
  const byName = new Map(addons.map(addon => [addon.name, addon]))
  const target = byName.get(targetName)
  if (!target) return []

  const visiting = new Set<string>()
  const visited = new Set<string>()
  const missing: string[] = []
  const missingSet = new Set<string>()

  function visit(name: string) {
    if (visited.has(name) || visiting.has(name)) return
    const addon = byName.get(name)
    if (!addon) {
      if (!missingSet.has(name)) {
        missingSet.add(name)
        missing.push(name)
      }
      return
    }
    visiting.add(name)
    for (const req of addon.requires) {
      visit(req)
    }
    visiting.delete(name)
    visited.add(name)
  }

  visit(targetName)
  return missing
}

/**
 * Returns the topological bind order (all unbound transitive `requires` present
 * in `addons`, followed by `targetName`) or `[]` if `targetName` is missing,
 * already bound, or has undeployed required add-ons. Cycle-safe.
 */
export function resolveBindOrder(addons: readonly AddonRow[], targetName: string): string[] {
  const byName = new Map(addons.map(addon => [addon.name, addon]))
  const target = byName.get(targetName)
  if (!target || target.bound) return []
  if (missingCatalogRequires(addons, targetName).length > 0) return []

  const order: string[] = []
  const visiting = new Set<string>()
  const visited = new Set<string>()

  function visit(name: string) {
    if (visited.has(name) || visiting.has(name)) return
    const addon = byName.get(name)
    if (!addon || addon.bound) return
    visiting.add(name)
    for (const req of addon.requires) {
      visit(req)
    }
    visiting.delete(name)
    visited.add(name)
    order.push(name)
  }

  visit(targetName)
  return order
}

/**
 * Determines which empty-state mode Workspace Home should render when Agents is not bound.
 */
export function homeEmptyMode(
  allAddons: readonly AddonRow[],
  boundUIAddons: readonly AddonRow[],
): HomeEmptyMode {
  if (!allAddons.length) return 'bare'
  if (boundUIAddons.length > 0) return 'launcher'
  return 'fresh'
}

/**
 * Picks up to `limit` unbound catalog add-ons (excluding `'agents'`) to highlight
 * on a fresh workspace, ordered by starter priority then display name.
 */
export function featuredStarterAddons(allAddons: readonly AddonRow[], limit = 3): AddonRow[] {
  if (limit <= 0) return []
  const priorityIndex = new Map(FEATURED_STARTER_PRIORITY.map((name, idx) => [name, idx]))
  return allAddons
    .filter(addon => !addon.bound && addon.name !== 'agents')
    .slice()
    .sort((a, b) => {
      const pa = priorityIndex.get(a.name) ?? Number.MAX_SAFE_INTEGER
      const pb = priorityIndex.get(b.name) ?? Number.MAX_SAFE_INTEGER
      if (pa !== pb) return pa - pb
      return a.displayName.localeCompare(b.displayName)
    })
    .slice(0, limit)
}
