// Host-side registry for the active add-on page's live viewState
// (addons/pageContext.ts). One page at a time publishes its bounded editor
// state (selected elements, cursor/range, dirty/edits counters) so the Agents
// overlay can include it when the user sends a message over that page.

import type { PageViewState } from './pageContext'
import { sanitizePageViewState } from './pageContext'

let active: { addon: string; state: PageViewState | null } | null = null

export function setActiveAddonViewState(addon: string, state: PageViewState | null): void {
  if (!addon) return
  if (state === null) {
    if (active?.addon === addon) active = null
    return
  }
  const sanitized = sanitizePageViewState(state)
  if (!sanitized) {
    if (active?.addon === addon) active = null
    return
  }
  active = { addon, state: sanitized }
}

export function getActiveAddonViewState(addon: string | null | undefined): PageViewState | undefined {
  if (!addon || !active || active.addon !== addon || !active.state) return undefined
  return active.state
}

export function clearActiveAddonViewState(addon?: string): void {
  if (!addon || active?.addon === addon) active = null
}
