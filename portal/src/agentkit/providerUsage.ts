// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Shared presentation and fetching helpers for provider quota / usage inside
// AIAgentModelMenu. Pure TypeScript with zero runtime dependencies so both
// portal and add-on portals share one formatting contract and node:test can
// load it directly.

export interface AIProviderUsageWindow {
  name: 'allowance' | 'credits' | (string & {})
  unit: 'tokens' | 'usd' | (string & {})
  limit?: number
  used?: number
  remaining?: number
  renewal: 'none' | 'fixed' | 'continuous' | (string & {})
  periodSeconds?: number
  resetTime?: string
}

export interface AIProviderUsage {
  supported: boolean
  source?: 'switchboard' | 'openrouter' | '' | (string & {})
  message?: string
  observedTime?: string
  windows?: AIProviderUsageWindow[]
  expiresAt?: string
}

export interface AIProviderUsageEntry {
  provider: string
  label?: string
  usage: AIProviderUsage
}

export interface AIResolvedUsageWindowNumbers {
  limit?: number
  used?: number
  remaining?: number
  spent: boolean
}

export type AIUsageTone = 'healthy' | 'warning' | 'danger'

export interface AIUsageWindowDisplay {
  key: string
  label: string
  remainingPercent: number | null
  percentText: string
  resetText: string
  resetTime?: string
  tone: AIUsageTone
  spent: boolean
}

export interface AIUsageGroupDisplay {
  provider: string
  label: string
  windows: AIUsageWindowDisplay[]
}

export interface AIUsageIndicator {
  tone: AIUsageTone
  remainingPercent: number | null
  tooltip: string
}

const LOW_REMAINING_RATIO = 0.2
const AI_GROUP = 'ai.railgrid.ai'
const AI_VERSION = 'v1alpha1'

/**
 * mayReportProviderUsage is whether a provider type can report usage today
 * (OpenAI-compatible endpoints such as Switchboard and OpenRouter).
 */
export function mayReportProviderUsage(providerType: string | undefined): boolean {
  return providerType === 'openai-compatible'
}

/** usageQuantity returns value when it is a finite non-negative number. */
export function usageQuantity(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : undefined
}

/** parseUsageInstant parses an RFC 3339 / ISO timestamp into epoch milliseconds. */
export function parseUsageInstant(value: string | undefined): number | undefined {
  if (!value) return undefined
  const ms = Date.parse(value)
  return Number.isFinite(ms) ? ms : undefined
}

function trimZeros(text: string): string {
  return text.includes('.') ? text.replace(/\.?0+$/, '') : text
}

/** formatUsageCount formats a count in at most three significant digits: 950, 1.2K, 380K, 1.25M. */
export function formatUsageCount(value: number): string {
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

/** formatUsageAmount formats a quantity in its unit, without the unit word: "380K", "$3.20". */
export function formatUsageAmount(value: number, unit: string): string {
  if (unit !== 'usd') return formatUsageCount(value)
  if (value >= 100_000) return `$${formatUsageCount(value)}`
  const [whole, cents] = value.toFixed(2).split('.')
  return `$${whole.replace(/\B(?=(\d{3})+(?!\d))/g, ',')}.${cents}`
}

/** formatUsageDuration formats a duration span in at most two units: "3h 12m", "2d 4h", "40m". */
export function formatUsageDuration(ms: number, underOneMinute = 'less than a minute'): string {
  const minutes = Math.floor(ms / 60_000)
  if (minutes < 1) return underOneMinute
  const days = Math.floor(minutes / 1440)
  const hours = Math.floor((minutes % 1440) / 60)
  const rest = minutes % 60
  if (days > 0) return hours ? `${days}d ${hours}h` : `${days}d`
  if (hours > 0) return rest ? `${hours}h ${rest}m` : `${hours}h`
  return `${rest}m`
}

/** formatUsageWait formats a compact wait span: "11h 31m", "5d 4h", "40m", "<1m". */
export function formatUsageWait(ms: number): string {
  return formatUsageDuration(ms, '<1m')
}

/** resolveUsageWindowNumbers normalizes a window's numeric fields and derives any missing one. */
export function resolveUsageWindowNumbers(window: AIProviderUsageWindow): AIResolvedUsageWindowNumbers {
  const limit = usageQuantity(window.limit)
  let used = usageQuantity(window.used)
  let remaining = usageQuantity(window.remaining)
  if (used === undefined && limit !== undefined && remaining !== undefined) used = Math.max(0, limit - remaining)
  if (remaining === undefined && limit !== undefined && used !== undefined) remaining = Math.max(0, limit - used)
  const spent = remaining === 0 || (limit !== undefined && used !== undefined && used >= limit)
  return { limit, used, remaining, spent }
}

/** parseSupportedProviderUsage validates a usage verb result payload. */
export function parseSupportedProviderUsage(raw: unknown): AIProviderUsage | null {
  if (!raw || typeof raw !== 'object') return null
  const result = raw as AIProviderUsage
  if (result.supported !== true || !Array.isArray(result.windows)) return null
  return result
}

/** usageWindowLabel turns a window name/period into a short display label. */
export function usageWindowLabel(window: AIProviderUsageWindow): string {
  const name = (window.name || '').trim().toLowerCase()
  const period = usageQuantity(window.periodSeconds)
  if ((!name || name === 'allowance') && period && period > 0) {
    if (period === 604_800) return 'Weekly limit'
    if (period === 2_592_000) return 'Monthly limit'
    if (period === 86_400) return 'Daily limit'
    if (period < 86_400 && period % 3_600 === 0) return `${period / 3_600}h limit`
    if (period > 86_400 && period % 86_400 === 0) return `${period / 86_400}d limit`
    return 'Allowance'
  }
  const words = (window.name || '').trim().replace(/[-_]+/g, ' ')
  return words ? words.charAt(0).toUpperCase() + words.slice(1) : 'Usage'
}

/** presentUsageWindow converts one raw usage window into display strings and tone at nowMs. */
export function presentUsageWindow(
  window: AIProviderUsageWindow,
  nowMs: number,
  index = 0,
): AIUsageWindowDisplay | null {
  const unit = window.unit || ''
  const { limit, used, remaining, spent } = resolveUsageWindowNumbers(window)
  if (limit === undefined && used === undefined && remaining === undefined) return null
  if (used === undefined && remaining === undefined) return null

  let remainingPercent: number | null = null
  let percentText = ''
  let tone: AIUsageTone = spent ? 'danger' : 'healthy'

  if (limit !== undefined && remaining !== undefined) {
    const remainingRatio = limit > 0 ? Math.max(0, Math.min(1, remaining / limit)) : 0
    if (spent) {
      remainingPercent = 0
      percentText = '0% left'
      tone = 'danger'
    } else if (used === 0 || remaining >= limit) {
      remainingPercent = 100
      percentText = '100% left'
      tone = 'healthy'
    } else {
      remainingPercent = Math.max(1, Math.min(99, Math.round(remainingRatio * 100)))
      percentText = remainingPercent === 1 && remainingRatio < 0.005 ? '<1% left' : `${remainingPercent}% left`
      tone = remainingRatio <= LOW_REMAINING_RATIO ? 'warning' : 'healthy'
    }
  } else if (remaining !== undefined) {
    const suffix = unit === 'usd' || !unit ? '' : ` ${unit}`
    percentText = `${formatUsageAmount(remaining, unit)}${suffix} left`
  } else if (used !== undefined) {
    const suffix = unit === 'usd' || !unit ? '' : ` ${unit}`
    percentText = `${formatUsageAmount(used, unit)}${suffix} used`
  }

  let resetText = ''
  let activeResetTime: string | undefined
  if (remainingPercent !== 100) {
    const resetMs = parseUsageInstant(window.resetTime)
    const wait = resetMs !== undefined && resetMs > nowMs ? resetMs - nowMs : null
    const period = usageQuantity(window.periodSeconds)
    if (wait !== null) {
      activeResetTime = window.resetTime
      if (window.renewal === 'continuous') {
        resetText = spent ? `Refills in ${formatUsageWait(wait)}` : `Full again in ${formatUsageWait(wait)}`
      } else {
        resetText = `Resets in ${formatUsageWait(wait)}`
      }
    } else if (resetMs !== undefined && resetMs <= nowMs) {
      resetText = 'Resets now'
    } else if (window.renewal === 'continuous' && (used ?? 0) > 0) {
      resetText = 'Refills continuously'
    } else if (window.renewal === 'none') {
      resetText = 'Does not renew'
    } else if (window.renewal === 'fixed' && period && period > 0) {
      resetText = `Resets every ${formatUsageWait(period * 1000)}`
    }
  }

  return {
    key: `${window.name || 'window'}-${index}`,
    label: usageWindowLabel(window),
    remainingPercent,
    percentText,
    resetText,
    resetTime: activeResetTime,
    tone,
    spent,
  }
}

/** presentProviderUsageGroups returns only supported provider entries with at least one valid window. */
export function presentProviderUsageGroups(
  entries: readonly AIProviderUsageEntry[],
  nowMs: number,
): AIUsageGroupDisplay[] {
  const groups: AIUsageGroupDisplay[] = []
  for (const entry of entries) {
    if (!entry?.usage?.supported || !Array.isArray(entry.usage.windows)) continue
    const windows: AIUsageWindowDisplay[] = []
    entry.usage.windows.forEach((raw, index) => {
      const view = presentUsageWindow(raw, nowMs, index)
      if (view) windows.push(view)
    })
    if (!windows.length) continue
    const provider = entry.provider.trim()
    groups.push({
      provider,
      label: entry.label?.trim() || provider,
      windows,
    })
  }
  return groups
}

function windowUrgency(win: AIUsageWindowDisplay): number {
  if (win.spent) return 200
  if (win.remainingPercent !== null) return 100 - win.remainingPercent
  return -1
}

/** summarizeUsageIndicator summarizes the active provider's most urgent window for the trigger gauge icon. */
export function summarizeUsageIndicator(
  entries: readonly AIProviderUsageEntry[],
  activeProvider: string,
  nowMs: number,
): AIUsageIndicator | null {
  const target = activeProvider.trim()
  if (!target) return null
  const group = presentProviderUsageGroups(entries, nowMs).find(g => g.provider === target)
  if (!group || !group.windows.length) return null
  const lead = group.windows.reduce((best, win) => (windowUrgency(best) >= windowUrgency(win) ? best : win), group.windows[0])
  const tooltip = [`${group.label}: ${lead.percentText}`, lead.resetText].filter(Boolean).join(' · ')
  return {
    tone: lead.tone,
    remainingPercent: lead.remainingPercent,
    tooltip,
  }
}

/** worstUsageTone returns the most urgent tone across all displayed usage groups. */
export function worstUsageTone(groups: readonly AIUsageGroupDisplay[]): AIUsageTone {
  let tone: AIUsageTone = 'healthy'
  for (const group of groups) {
    for (const win of group.windows) {
      if (win.tone === 'danger') return 'danger'
      if (win.tone === 'warning') tone = 'warning'
    }
  }
  return tone
}

/**
 * fetchClusterProviderUsage calls the AI add-on's modelproviders/{name}/usage verb.
 * Any failure, unsupported provider, or empty window list resolves to null.
 */
export async function fetchClusterProviderUsage(
  fetchImpl: (path: string, init?: RequestInit) => Promise<Response>,
  clusterName: string,
  providerName: string,
): Promise<AIProviderUsage | null> {
  const cluster = clusterName.trim()
  const provider = providerName.trim()
  if (!cluster || !provider) return null
  try {
    const path = `/clusters/${encodeURIComponent(cluster)}/apis/${AI_GROUP}/${AI_VERSION}/modelproviders/${encodeURIComponent(provider)}/usage`
    const response = await fetchImpl(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify({ input: {} }),
    })
    if (!response.ok) return null
    const body = await response.json() as { result?: unknown }
    return parseSupportedProviderUsage(body?.result)
  } catch {
    return null
  }
}
