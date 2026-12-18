// How a provider's usage reads: one window of the usage verb's answer and
// "now" become the strings the detail page and the list show. Percent used
// leads wherever a limit is known, because the raw numbers are not always
// what they look like: Switchboard's tokens are weighted quota units. Nothing
// here reads a clock or a locale, so the same answer always reads the same.

import type { ProviderUsage, ProviderUsageWindow } from './types'

export type UsageTone = 'neutral' | 'warning' | 'danger'

/** From this share of the limit on, the window is shown as running low. */
const WARNING_RATIO = 0.8

export interface UsageWindowView {
  name: string
  /** "Allowance", "Credits". */
  label: string
  /** 0–100 when the limit is known, else null: no meter is drawn. */
  percent: number | null
  /** "62% used", or "380K tokens used" without a limit. */
  headline: string
  /** "380K of 1M tokens", "$3.20 of $10.00"; '' without a limit. */
  detail: string
  /** "Resets in 3h 12m", "Allowance spent · back in 3h 12m", … */
  renewal: string
  /** The reset this window still waits for, for showing the exact time. */
  resetTime?: string
  tone: UsageTone
  spent: boolean
  /** The list's cell: "62% · 3h". */
  short: string
}

export interface UsageExpiry {
  text: string
  expired: boolean
  time: string
}

export type ProviderUsageView =
  | { kind: 'windows'; windows: UsageWindowView[]; expiry: UsageExpiry | null }
  // The provider reports usage and could not be asked just now.
  | { kind: 'unavailable'; message: string; expiry: UsageExpiry | null }
  | { kind: 'unsupported' }

export interface UsageSummary {
  text: string
  title: string
  tone: UsageTone
}

/**
 * mayReportUsage is whether a provider of this type can report usage at all.
 * Today only an OpenAI-compatible endpoint can (Switchboard, OpenRouter); the
 * others would only ever answer "unsupported", so they are not asked.
 */
export function mayReportUsage(type: string | undefined): boolean {
  return type === 'openai-compatible'
}

function quantity(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : undefined
}

function instant(value: string | undefined): number | undefined {
  if (!value) return undefined
  const ms = Date.parse(value)
  return Number.isFinite(ms) ? ms : undefined
}

function trimZeros(text: string): string {
  return text.includes('.') ? text.replace(/\.?0+$/, '') : text
}

/** formatCount is a count in at most three significant digits: 950, 1.2K, 380K, 1.25M. */
export function formatCount(value: number): string {
  const units = ['', 'K', 'M', 'B', 'T']
  let scaled = Math.abs(value)
  let unit = 0
  const round = (n: number) => Number(n.toFixed(n < 10 ? 2 : n < 100 ? 1 : 0))
  while (unit < units.length - 1 && round(scaled) >= 1000) {
    scaled /= 1000
    unit++
  }
  const text = unit === 0 ? String(Math.round(scaled)) : trimZeros(scaled.toFixed(scaled < 10 ? 2 : scaled < 100 ? 1 : 0))
  return `${value < 0 ? '-' : ''}${text}${units[unit]}`
}

/** formatAmount is a quantity in its unit, without the unit's word: "380K", "$3.20". */
export function formatAmount(value: number, unit: string): string {
  if (unit !== 'usd') return formatCount(value)
  if (value >= 100_000) return `$${formatCount(value)}`
  const [whole, cents] = value.toFixed(2).split('.')
  return `$${whole.replace(/\B(?=(\d{3})+(?!\d))/g, ',')}.${cents}`
}

function unitWord(unit: string): string {
  return unit === 'usd' || !unit ? '' : ` ${unit}`
}

/** formatDuration is a span in at most two units: "3h 12m", "2d 4h", "40m". */
export function formatDuration(ms: number): string {
  const minutes = Math.floor(ms / 60_000)
  if (minutes < 1) return 'less than a minute'
  const days = Math.floor(minutes / 1440)
  const hours = Math.floor((minutes % 1440) / 60)
  const rest = minutes % 60
  if (days > 0) return hours ? `${days}d ${hours}h` : `${days}d`
  if (hours > 0) return rest ? `${hours}h ${rest}m` : `${hours}h`
  return `${rest}m`
}

/** formatShortDuration is the span's largest unit alone: "3h", "40m", "<1m". */
export function formatShortDuration(ms: number): string {
  const minutes = Math.floor(ms / 60_000)
  if (minutes < 1) return '<1m'
  if (minutes >= 1440) return `${Math.floor(minutes / 1440)}d`
  if (minutes >= 60) return `${Math.floor(minutes / 60)}h`
  return `${minutes}m`
}

function windowLabel(name: string): string {
  const words = name.trim().replace(/[-_]+/g, ' ')
  return words ? words.charAt(0).toUpperCase() + words.slice(1) : 'Usage'
}

/**
 * presentUsageWindow reads one window at nowMs. A quantity the provider left
 * out is worked out from the other two where it can be; a reset that has
 * already passed is "now", never a negative wait.
 */
export function presentUsageWindow(window: ProviderUsageWindow, nowMs: number): UsageWindowView {
  const unit = window.unit || ''
  const limit = quantity(window.limit)
  let used = quantity(window.used)
  let remaining = quantity(window.remaining)
  if (used === undefined && limit !== undefined && remaining !== undefined) used = Math.max(0, limit - remaining)
  if (remaining === undefined && limit !== undefined && used !== undefined) remaining = Math.max(0, limit - used)

  const spent = remaining === 0 || (limit !== undefined && used !== undefined && used >= limit)
  const ratio = limit !== undefined && used !== undefined ? (limit > 0 ? Math.min(1, used / limit) : 1) : null
  // 100% is said only of an allowance that is spent, and 0% only of one
  // nothing was taken from.
  const percent = ratio === null ? null : spent ? 100 : Math.min(99, Math.round(ratio * 100))
  const underOne = percent === 0 && (used ?? 0) > 0
  const tone: UsageTone = spent ? 'danger' : ratio !== null && ratio >= WARNING_RATIO ? 'warning' : 'neutral'

  let headline = ''
  let detail = ''
  let figure = ''
  if (percent !== null && limit !== undefined && used !== undefined) {
    figure = underOne ? '<1%' : `${percent}%`
    headline = underOne ? 'Less than 1% used' : `${percent}% used`
    detail = `${formatAmount(used, unit)} of ${formatAmount(limit, unit)}${unitWord(unit)}`
  } else if (used !== undefined) {
    figure = `${formatAmount(used, unit)} used`
    headline = `${formatAmount(used, unit)}${unitWord(unit)} used`
  } else if (remaining !== undefined) {
    figure = `${formatAmount(remaining, unit)} left`
    headline = `${formatAmount(remaining, unit)}${unitWord(unit)} left`
  }

  const label = windowLabel(window.name || '')
  const resetMs = instant(window.resetTime)
  const wait = resetMs !== undefined && resetMs > nowMs ? resetMs - nowMs : null
  const passed = resetMs !== undefined && wait === null
  const period = quantity(window.periodSeconds)
  const every = period ? `every ${formatDuration(period * 1000)}` : ''

  let renewal = ''
  if (spent) {
    let next = ''
    if (window.renewal === 'fixed') next = wait !== null ? `back in ${formatDuration(wait)}` : passed ? 'resets now' : every ? `resets ${every}` : ''
    else if (window.renewal === 'continuous') next = wait !== null ? `refilling, full again in ${formatDuration(wait)}` : `refilling, ${unit === 'tokens' ? 'next tokens' : 'more'} shortly`
    else if (window.renewal === 'none') next = window.name === 'credits' ? 'add credits to continue' : 'raise the allowance to continue'
    renewal = next ? `${label} spent · ${next}` : `${label} spent`
  } else if (window.renewal === 'fixed') {
    renewal = wait !== null ? `Resets in ${formatDuration(wait)}` : passed ? 'Resets now' : every ? `Resets ${every}` : ''
  } else if (window.renewal === 'continuous') {
    // No time to wait for is a full allowance, unless the numbers say some
    // of it is out: then only how it comes back is known.
    renewal = wait !== null ? `Refills continuously · full again in ${formatDuration(wait)}` : (used ?? 0) > 0 ? 'Refills continuously' : 'Full'
  } else if (window.renewal === 'none') {
    renewal = 'Does not renew'
  }

  const lead = spent ? 'Spent' : figure
  const short = lead && wait !== null ? `${lead} · ${formatShortDuration(wait)}` : lead

  return {
    name: window.name || '',
    label,
    percent,
    headline,
    detail,
    renewal,
    resetTime: wait !== null ? window.resetTime : undefined,
    tone,
    spent,
    short,
  }
}

/** presentExpiry is when the key itself stops working: "Key expires in 3d 4h". */
export function presentExpiry(expiresAt: string | undefined, nowMs: number): UsageExpiry | null {
  const ms = instant(expiresAt)
  if (ms === undefined || !expiresAt) return null
  if (ms <= nowMs) return { text: 'Key expired', expired: true, time: expiresAt }
  return { text: `Key expires in ${formatDuration(ms - nowMs)}`, expired: false, time: expiresAt }
}

/**
 * presentProviderUsage sorts the answer into what the page draws: windows, a
 * provider that could not be asked, or one that reports nothing. Windows that
 * say nothing at all are dropped, so a meter is never drawn empty.
 */
export function presentProviderUsage(usage: ProviderUsage, nowMs: number): ProviderUsageView {
  if (!usage.supported) return { kind: 'unsupported' }
  const windows = (usage.windows ?? []).map(window => presentUsageWindow(window, nowMs)).filter(view => view.headline)
  const expiry = presentExpiry(usage.expiresAt, nowMs)
  if (!windows.length) return { kind: 'unavailable', message: (usage.message ?? '').trim() || 'Usage could not be read just now.', expiry }
  return { kind: 'windows', windows, expiry }
}

function urgency(view: UsageWindowView): number {
  return view.spent ? 101 : view.percent ?? -1
}

/**
 * summarizeProviderUsage is the list's one cell: the window closest to its
 * limit, as "62% · 3h". Null is a provider with nothing to show ("—").
 */
export function summarizeProviderUsage(usage: ProviderUsage | null | undefined, nowMs: number): UsageSummary | null {
  if (!usage) return null
  const view = presentProviderUsage(usage, nowMs)
  if (view.kind !== 'windows') return null
  const lead = view.windows.filter(window => window.short).reduce<UsageWindowView | null>((best, window) => (best && urgency(best) >= urgency(window) ? best : window), null)
  if (!lead) return null
  const title = [`${lead.label}: ${lead.headline}`, lead.detail, lead.renewal].filter(Boolean).join(' · ')
  return { text: lead.short, title, tone: lead.tone }
}
