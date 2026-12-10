// Host-side registry for the active add-on page's live viewState
// (addons/pageContext.ts). One page at a time publishes its bounded editor
// state (selected elements, cursor/range, dirty/edits counters) so the Agents
// overlay can include it when the user sends a message over that page.

import type { PageViewState } from './pageContext'
import { sanitizePageViewState } from './pageContext'

export interface AddonViewScope {
  cluster: string
  addon: string
  view?: string | null
}

let active: { cluster: string; addon: string; view: string | null; state: PageViewState | null } | null = null

function matchesScope(current: NonNullable<typeof active>, scope: AddonViewScope, matchView: boolean): boolean {
  if (current.cluster !== scope.cluster || current.addon !== scope.addon) return false
  if (!matchView) return true
  return current.view === (scope.view ?? null)
}

export function setActiveAddonViewState(scope: AddonViewScope, state: PageViewState | null): void {
  if (!scope.cluster || !scope.addon) return
  const view = scope.view ?? null
  if (state === null) {
    if (active && matchesScope(active, scope, false)) active = null
    return
  }
  const sanitized = sanitizePageViewState(state)
  if (!sanitized) {
    if (active && matchesScope(active, scope, false)) active = null
    return
  }
  active = { cluster: scope.cluster, addon: scope.addon, view, state: sanitized }
}

export function getActiveAddonViewState(scope: { cluster?: string | null; addon?: string | null; view?: string | null }): PageViewState | undefined {
  if (!scope.cluster || !scope.addon || !active || !active.state) return undefined
  if (!matchesScope(active, { cluster: scope.cluster, addon: scope.addon, view: scope.view ?? null }, true)) return undefined
  return active.state
}

export function clearActiveAddonViewState(scope?: Partial<AddonViewScope>): void {
  if (!scope) {
    active = null
    return
  }
  if (!active) return
  if (scope.cluster && active.cluster !== scope.cluster) return
  if (scope.addon && active.addon !== scope.addon) return
  if (scope.view !== undefined && active.view !== (scope.view ?? null)) return
  active = null
}
