// The chat's one line about the active model's provider: nothing until an
// allowance is nearly used, then how much is used and when it is back. The
// provider's own page (the AI add-on) shows the whole picture; this is only
// the warning. Nothing here reads a clock.

import { formatWait } from './failure-presentation'
import type { ProviderUsage, ProviderUsageWindow } from './types'

/** From this share of the limit on, the chat says so. */
const NEAR_LIMIT_RATIO = 0.8

export interface ProviderUsageHint {
  text: string
  spent: boolean
}

function quantity(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : undefined
}

interface WindowState {
  window: ProviderUsageWindow
  spent: boolean
  /** Share of the limit used, 0–1, when the limit is known. */
  ratio: number | null
}

function windowState(window: ProviderUsageWindow): WindowState {
  const limit = quantity(window.limit)
  let used = quantity(window.used)
  let remaining = quantity(window.remaining)
  if (used === undefined && limit !== undefined && remaining !== undefined) used = Math.max(0, limit - remaining)
  if (remaining === undefined && limit !== undefined && used !== undefined) remaining = Math.max(0, limit - used)
  const spent = remaining === 0 || (limit !== undefined && used !== undefined && used >= limit)
  const ratio = limit !== undefined && used !== undefined ? (limit > 0 ? Math.min(1, used / limit) : 1) : null
  return { window, spent, ratio }
}

/**
 * providerUsageHint is the line for the window closest to its limit, or null
 * while every window is under 80% used. provider names whose allowance it is.
 */
export function providerUsageHint(usage: ProviderUsage | null | undefined, nowMs: number, provider = ''): ProviderUsageHint | null {
  if (!usage?.supported || !Array.isArray(usage.windows)) return null
  const urgency = (state: WindowState) => (state.spent ? 2 : state.ratio ?? -1)
  const lead = usage.windows.map(windowState).reduce<WindowState | null>((best, state) => (best && urgency(best) >= urgency(state) ? best : state), null)
  if (!lead || (!lead.spent && (lead.ratio === null || lead.ratio < NEAR_LIMIT_RATIO))) return null

  const { window } = lead
  const what = window.name === 'credits' ? 'credits' : 'allowance'
  const resetMs = window.resetTime ? Date.parse(window.resetTime) : NaN
  const wait = Number.isFinite(resetMs) && resetMs > nowMs ? formatWait(resetMs - nowMs) : ''
  let next = ''
  if (wait && window.renewal === 'fixed') next = lead.spent ? `back in ${wait}` : `resets in ${wait}`
  else if (wait && window.renewal === 'continuous') next = `full again in ${wait}`

  // 100% is said only of an allowance that is spent.
  const state = lead.spent ? `${what} spent` : `${Math.min(99, Math.round((lead.ratio ?? 0) * 100))}% of the ${what} used`
  const line = next ? `${state} · ${next}` : state
  const name = provider.trim()
  return { text: name ? `${name}: ${line}` : line.charAt(0).toUpperCase() + line.slice(1), spent: lead.spent }
}
