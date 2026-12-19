import { ALL_TIME_ZONES, knownTimeZone, validDigestCron } from './agent-digest-cron'
import { parseScheduleInstant } from './schedule-time'

export type ScheduleMode = 'cron' | 'wakeup' | 'heartbeat'
export type ScheduleCadence = 'interval' | 'daily' | 'weekly' | 'monthly' | 'cron'
export type QuickWakeupPreset = '1h' | 'tomorrow9' | 'nextmon9'

export interface ScheduleBuilderState {
  cadence: ScheduleCadence
  intervalExpr: string
  dailyTime: string
  weeklyTime: string
  weeklyDays: number[]
  monthlyDay: number
  monthlyTime: string
  rawCron: string
}

export const DEFAULT_SCHEDULE_CRON = '0 9 * * 1-5'

export const INTERVAL_PRESETS: readonly { value: string; label: string }[] = [
  { value: '*/15 * * * *', label: '15 minutes' },
  { value: '*/30 * * * *', label: '30 minutes' },
  { value: '0 * * * *', label: '1 hour' },
  { value: '0 */2 * * *', label: '2 hours' },
  { value: '0 */6 * * *', label: '6 hours' },
  { value: '0 */12 * * *', label: '12 hours' },
]

export const WEEKDAY_ITEMS: readonly { value: number; short: string; name: string }[] = [
  { value: 1, short: 'Mo', name: 'Monday' },
  { value: 2, short: 'Tu', name: 'Tuesday' },
  { value: 3, short: 'We', name: 'Wednesday' },
  { value: 4, short: 'Th', name: 'Thursday' },
  { value: 5, short: 'Fr', name: 'Friday' },
  { value: 6, short: 'Sa', name: 'Saturday' },
  { value: 0, short: 'Su', name: 'Sunday' },
]

export const POPULAR_TIME_ZONES: readonly string[] = [
  'UTC',
  'Europe/Vilnius',
  'Europe/London',
  'Europe/Dublin',
  'Europe/Paris',
  'Europe/Berlin',
  'Europe/Amsterdam',
  'Europe/Warsaw',
  'Europe/Helsinki',
  'Europe/Zurich',
  'America/New_York',
  'America/Chicago',
  'America/Denver',
  'America/Los_Angeles',
  'America/Toronto',
  'America/Sao_Paulo',
  'Asia/Tokyo',
  'Asia/Singapore',
  'Asia/Kolkata',
  'Asia/Dubai',
  'Australia/Sydney',
  'Pacific/Auckland',
]

const MONTH_NAMES = ['jan', 'feb', 'mar', 'apr', 'may', 'jun', 'jul', 'aug', 'sep', 'oct', 'nov', 'dec']
const DOW_NAMES = ['sun', 'mon', 'tue', 'wed', 'thu', 'fri', 'sat']
const DAY_SHORT_NAMES = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat']
const DAY_ORDER = [1, 2, 3, 4, 5, 6, 0]

const DESCRIPTOR_TO_CRON: Record<string, string> = {
  '@hourly': '0 * * * *',
  '@daily': '0 0 * * *',
  '@midnight': '0 0 * * *',
  '@weekly': '0 0 * * 0',
  '@monthly': '0 0 1 * *',
  '@yearly': '0 0 1 1 *',
  '@annually': '0 0 1 1 *',
}

const INTERVAL_SUMMARY: Record<string, string> = {
  '*/15 * * * *': 'Every 15 minutes',
  '*/30 * * * *': 'Every 30 minutes',
  '0 * * * *': 'Every hour',
  '0 */2 * * *': 'Every 2 hours',
  '0 */6 * * *': 'Every 6 hours',
  '0 */12 * * *': 'Every 12 hours',
}

export function ordinalDay(day: number): string {
  const suffixes = ['th', 'st', 'nd', 'rd']
  const mod = day % 100
  return `${day}${suffixes[(mod - 20) % 10] || suffixes[mod] || suffixes[0]}`
}

export function slugifyScheduleName(raw: string): string {
  return raw
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, '-')
    .replace(/-+/g, '-')
    .replace(/^-|-$/g, '')
    .slice(0, 63)
    .replace(/-+$/, '')
}

export function detectLocalTimeZone(): string {
  try {
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone
    if (tz && knownTimeZone(tz) && isIntlTimeZone(tz)) return tz
  } catch {
    // Fallback to UTC when Intl cannot resolve the local zone.
  }
  return 'UTC'
}

export function tzOffsetString(tz: string, date: Date = new Date()): string {
  const zone = tz.trim()
  if (!zone || zone === 'UTC') return 'Z'
  try {
    const parts = new Intl.DateTimeFormat('en-US', {
      timeZone: zone,
      timeZoneName: 'longOffset',
    }).formatToParts(date)
    const raw = parts.find(part => part.type === 'timeZoneName')?.value || 'GMT'
    if (raw === 'GMT' || raw === 'UTC') return '+00:00'
    const match = /([+-]\d{2}:\d{2})/.exec(raw)
    return match ? match[1] : '+00:00'
  } catch {
    return '+00:00'
  }
}

export function tzOffsetLabel(tz: string, date: Date = new Date()): string {
  const offset = tzOffsetString(tz, date)
  return offset === 'Z' ? 'UTC+00:00' : `UTC${offset}`
}

const intlTimeZoneCache = new Map<string, boolean>()

export function isIntlTimeZone(tz: string): boolean {
  const zone = tz.trim()
  if (!zone || zone === 'UTC') return true
  const cached = intlTimeZoneCache.get(zone)
  if (cached !== undefined) return cached
  let supported = false
  try {
    new Intl.DateTimeFormat('en-US', { timeZone: zone })
    supported = true
  } catch {
    supported = false
  }
  intlTimeZoneCache.set(zone, supported)
  return supported
}

export function effectiveCronTimeZone(expr: string, fallbackTimeZone: string): string {
  const tzMatch = /^(?:CRON_)?TZ=([^\s]+) +(.+)$/.exec(expr.trim())
  if (tzMatch && knownTimeZone(tzMatch[1])) return tzMatch[1]
  return fallbackTimeZone.trim() || 'UTC'
}

export function filterTimeZones(
  query: string,
  allZones: readonly string[] = ALL_TIME_ZONES,
  limit = 40,
): string[] {
  const trimmed = query.trim().toLowerCase()
  if (!trimmed) {
    const local = detectLocalTimeZone()
    const base = POPULAR_TIME_ZONES.filter(zone => isIntlTimeZone(zone))
    if (local !== 'UTC' && isIntlTimeZone(local) && !base.includes(local)) {
      base.splice(1, 0, local)
    }
    return base.slice(0, limit)
  }
  const seen = new Set<string>()
  const matches: string[] = []
  const candidates = ['UTC', ...allZones]
  for (const zone of candidates) {
    if (seen.has(zone)) continue
    seen.add(zone)
    if (!isIntlTimeZone(zone)) continue
    if (zone.toLowerCase().includes(trimmed)) {
      matches.push(zone)
      if (matches.length >= limit) break
    }
  }
  return matches
}

function isValidTimeInput(time: string): boolean {
  const match = /^(\d{1,2}):(\d{2})$/.exec(time.trim())
  if (!match) return false
  const hour = Number(match[1])
  const minute = Number(match[2])
  return hour >= 0 && hour <= 23 && minute >= 0 && minute <= 59
}

function normalizeTime(time: string): { hour: number; minute: number; formatted: string } {
  const match = /^(\d{1,2}):(\d{2})$/.exec(time.trim())
  const hour = match ? Math.min(23, Math.max(0, Number(match[1]))) : 9
  const minute = match ? Math.min(59, Math.max(0, Number(match[2]))) : 0
  return {
    hour,
    minute,
    formatted: `${String(hour).padStart(2, '0')}:${String(minute).padStart(2, '0')}`,
  }
}

export function buildCronFromDays(time: string, days: readonly number[]): string {
  const { hour, minute } = normalizeTime(time)
  const uniqueSorted = [...new Set(days.filter(day => day >= 0 && day <= 6))].sort((a, b) => a - b)
  if (!uniqueSorted.length) return `${minute} ${hour} * * 1-5`
  if (uniqueSorted.length === 7) return `${minute} ${hour} * * *`
  if (uniqueSorted.length === 5 && [1, 2, 3, 4, 5].every(day => uniqueSorted.includes(day))) {
    return `${minute} ${hour} * * 1-5`
  }
  const ranges: string[] = []
  let start = uniqueSorted[0]
  let end = uniqueSorted[0]
  for (let i = 1; i < uniqueSorted.length; i++) {
    if (uniqueSorted[i] === end + 1) {
      end = uniqueSorted[i]
    } else {
      ranges.push(start === end ? `${start}` : `${start}-${end}`)
      start = uniqueSorted[i]
      end = uniqueSorted[i]
    }
  }
  ranges.push(start === end ? `${start}` : `${start}-${end}`)
  return `${minute} ${hour} * * ${ranges.join(',')}`
}

export function buildCronFromBuilderState(state: ScheduleBuilderState): string {
  switch (state.cadence) {
    case 'interval':
      return state.intervalExpr
    case 'daily': {
      if (!isValidTimeInput(state.dailyTime)) return ''
      const { hour, minute } = normalizeTime(state.dailyTime)
      return `${minute} ${hour} * * *`
    }
    case 'weekly':
      if (!isValidTimeInput(state.weeklyTime)) return ''
      return buildCronFromDays(state.weeklyTime, state.weeklyDays)
    case 'monthly': {
      if (!isValidTimeInput(state.monthlyTime)) return ''
      const { hour, minute } = normalizeTime(state.monthlyTime)
      const day = Math.min(28, Math.max(1, Math.trunc(state.monthlyDay || 1)))
      return `${minute} ${hour} ${day} * *`
    }
    case 'cron':
      return state.rawCron.trim()
  }
}

export function defaultBuilderState(): ScheduleBuilderState {
  return {
    cadence: 'weekly',
    intervalExpr: '*/30 * * * *',
    dailyTime: '09:00',
    weeklyTime: '09:00',
    weeklyDays: [1, 2, 3, 4, 5],
    monthlyDay: 1,
    monthlyTime: '09:00',
    rawCron: DEFAULT_SCHEDULE_CRON,
  }
}

function parseNumericDowList(dow: string): number[] | null {
  const days = new Set<number>()
  for (const part of dow.split(',')) {
    if (!/^[0-6](-[0-6])?$/.test(part)) return null
    const [startText, endText] = part.split('-')
    const start = Number(startText)
    const end = endText === undefined ? start : Number(endText)
    if (end < start) return null
    for (let day = start; day <= end; day++) days.add(day)
  }
  return days.size ? [...days].sort((a, b) => a - b) : null
}

export function parseCronToBuilderState(expr: string): ScheduleBuilderState {
  const base = defaultBuilderState()
  const trimmed = expr.trim()
  if (!trimmed) return base

  base.rawCron = trimmed

  if (INTERVAL_PRESETS.some(preset => preset.value === trimmed)) {
    base.cadence = 'interval'
    base.intervalExpr = trimmed
    return base
  }

  const fields = trimmed.split(/\s+/)
  if (fields.length === 5) {
    const [minute, hour, dom, month, dow] = fields
    const isSimpleTime = /^\d{1,2}$/.test(minute) && /^\d{1,2}$/.test(hour) && Number(minute) <= 59 && Number(hour) <= 23
    if (isSimpleTime && month === '*') {
      const formattedTime = `${hour.padStart(2, '0')}:${minute.padStart(2, '0')}`
      if (dom === '*' && dow === '*') {
        base.cadence = 'daily'
        base.dailyTime = formattedTime
        base.weeklyTime = formattedTime
        base.weeklyDays = [0, 1, 2, 3, 4, 5, 6]
        return base
      }
      if (dom === '*' && dow !== '*') {
        const parsedDays = parseNumericDowList(dow)
        if (parsedDays) {
          base.cadence = 'weekly'
          base.weeklyTime = formattedTime
          base.weeklyDays = parsedDays
          base.dailyTime = formattedTime
          return base
        }
      }
      if (/^\d{1,2}$/.test(dom) && dow === '*') {
        const dayOfMonth = Number(dom)
        if (dayOfMonth >= 1 && dayOfMonth <= 28) {
          base.cadence = 'monthly'
          base.monthlyDay = dayOfMonth
          base.monthlyTime = formattedTime
          return base
        }
      }
    }
  }

  base.cadence = 'cron'
  return base
}

function formatDaysCompact(days: readonly number[]): string {
  const daySet = new Set(days)
  if (daySet.size === 7) return 'every day'
  if (daySet.size === 5 && [1, 2, 3, 4, 5].every(day => daySet.has(day))) return 'Mon–Fri'
  if (daySet.size === 2 && daySet.has(0) && daySet.has(6)) return 'Sat–Sun'
  return DAY_ORDER.filter(day => daySet.has(day)).map(day => DAY_SHORT_NAMES[day]).join(', ')
}

export function describeCronPlain(
  expr: string,
  timeZone: string,
  builder?: ScheduleBuilderState,
): string {
  const trimmed = expr.trim()
  const activeZone = timeZone.trim() || 'UTC'
  const tzSuffix = ` (${activeZone})`

  if (builder) {
    if (builder.cadence === 'interval') {
      return `${INTERVAL_SUMMARY[trimmed] || `Cron ${trimmed}`}${tzSuffix}`
    }
    if (builder.cadence === 'daily') {
      if (!isValidTimeInput(builder.dailyTime)) return 'Pick a time'
      return `Every day at ${normalizeTime(builder.dailyTime).formatted}${tzSuffix}`
    }
    if (builder.cadence === 'weekly') {
      if (!isValidTimeInput(builder.weeklyTime)) return 'Pick a time'
      const compact = formatDaysCompact(builder.weeklyDays)
      const prefix = compact === 'every day' ? 'Every day' : `Every ${compact}`
      return `${prefix} at ${normalizeTime(builder.weeklyTime).formatted}${tzSuffix}`
    }
    if (builder.cadence === 'monthly') {
      if (!isValidTimeInput(builder.monthlyTime)) return 'Pick a time'
      const day = Math.min(28, Math.max(1, Math.trunc(builder.monthlyDay || 1)))
      return `Monthly on the ${ordinalDay(day)} at ${normalizeTime(builder.monthlyTime).formatted}${tzSuffix}`
    }
  }

  if (!trimmed || !validDigestCron(trimmed)) return 'Invalid cron expression'

  const tzMatch = /^(?:CRON_)?TZ=([^\s]+) +(.+)$/.exec(trimmed)
  const displayZone = tzMatch ? tzMatch[1] : activeZone
  const core = tzMatch ? tzMatch[2].trim() : trimmed
  const suffix = ` (${displayZone})`

  if (INTERVAL_SUMMARY[core]) return `${INTERVAL_SUMMARY[core]}${suffix}`

  const descriptorLabels: Record<string, string> = {
    '@hourly': 'Every hour on the hour',
    '@daily': 'Every day at 00:00',
    '@midnight': 'Every day at 00:00',
    '@weekly': 'Every Sunday at 00:00',
    '@monthly': 'Monthly on the 1st at 00:00',
    '@yearly': 'Yearly on Jan 1 at 00:00',
    '@annually': 'Yearly on Jan 1 at 00:00',
  }
  if (descriptorLabels[core]) return `${descriptorLabels[core]}${suffix}`
  if (core.startsWith('@every ')) return `Every ${core.slice('@every '.length).trim()}${suffix}`

  const fields = core.split(/\s+/)
  if (fields.length === 5 && /^\d{1,2}$/.test(fields[0]) && /^\d{1,2}$/.test(fields[1]) && fields[3] === '*') {
    const time = `${fields[1].padStart(2, '0')}:${fields[0].padStart(2, '0')}`
    if (fields[2] === '*' && fields[4] === '*') return `Every day at ${time}${suffix}`
    if (fields[2] === '*' && fields[4] !== '*') {
      const days = parseNumericDowList(fields[4])
      if (days) {
        const compact = formatDaysCompact(days)
        return `${compact === 'every day' ? 'Every day' : `Every ${compact}`} at ${time}${suffix}`
      }
    }
    if (/^\d{1,2}$/.test(fields[2]) && fields[4] === '*') {
      return `Monthly on the ${ordinalDay(Number(fields[2]))} at ${time}${suffix}`
    }
  }
  return `Custom cron${suffix}`
}

function expandCronField(field: string, min: number, max: number, names: readonly string[] = []): Set<number> {
  const result = new Set<number>()
  const parseNum = (value: string): number => {
    const idx = names.indexOf(value.toLowerCase())
    if (idx >= 0) return idx + min
    return Number(value)
  }
  for (const part of field.split(',')) {
    const [range, stepText] = part.split('/')
    const step = stepText ? Number(stepText) : 1
    let start = min
    let end = max
    if (range !== '*' && range !== '?') {
      const [first, last] = range.split('-')
      start = parseNum(first)
      end = last !== undefined ? parseNum(last) : (stepText !== undefined ? max : start)
    }
    for (let value = start; value <= end; value += step) {
      if (value >= min && value <= max) result.add(value)
    }
  }
  return result
}

interface ZonedParts {
  year: number
  month: number
  day: number
  hour: number
  minute: number
  dow: number
}

const DOW_INDEX: Record<string, number> = { Sun: 0, Mon: 1, Tue: 2, Wed: 3, Thu: 4, Fri: 5, Sat: 6 }

const MONTH_MAX_DAYS = [31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31]

function getZonedParts(
  date: Date,
  timeZone: string,
  formatter?: Intl.DateTimeFormat,
): ZonedParts {
  const fmt = formatter ?? new Intl.DateTimeFormat('en-US', {
    timeZone: timeZone || 'UTC',
    year: 'numeric',
    month: 'numeric',
    day: 'numeric',
    hour: 'numeric',
    minute: 'numeric',
    weekday: 'short',
    hourCycle: 'h23',
  })
  const parts = fmt.formatToParts(date)
  const map: Record<string, string> = {}
  for (const part of parts) map[part.type] = part.value
  return {
    year: Number(map.year),
    month: Number(map.month),
    day: Number(map.day),
    hour: Number(map.hour) % 24,
    minute: Number(map.minute),
    dow: DOW_INDEX[map.weekday] ?? 0,
  }
}

function parseEveryDurationMs(duration: string): number | null {
  const trimmed = duration.trim()
  if (!trimmed || trimmed.startsWith('-')) return null
  const clean = trimmed.startsWith('+') ? trimmed.slice(1) : trimmed
  if (!clean) return null
  const unitMs: Record<string, number> = {
    ns: 1e-6,
    us: 1e-3,
    'µs': 1e-3,
    'μs': 1e-3,
    ms: 1,
    s: 1000,
    m: 60_000,
    h: 3_600_000,
  }
  let total = 0
  let consumed = 0
  for (const match of clean.matchAll(/(\d*(?:\.\d*)?)(ns|us|µs|μs|ms|s|m|h)/gy)) {
    const [full, amount, unit] = match
    if (!amount || amount === '.') return null
    total += Number(amount) * unitMs[unit]
    consumed += full.length
  }
  if (consumed !== clean.length || total <= 0) return null
  return Math.max(1000, Math.round(total))
}

export function computeNextCronRuns(
  expr: string,
  timeZone: string,
  count = 2,
  now: Date = new Date(),
): Date[] {
  const trimmed = expr.trim()
  const zoneInput = timeZone.trim()
  if (!trimmed || !validDigestCron(trimmed)) return []
  if (zoneInput && !knownTimeZone(zoneInput)) return []

  const activeZone = effectiveCronTimeZone(trimmed, zoneInput)
  if (!isIntlTimeZone(activeZone)) return []

  let core = trimmed
  const tzPrefix = /^(?:CRON_)?TZ=([^\s]+) +(.+)$/.exec(core)
  if (tzPrefix) {
    core = tzPrefix[2].trim()
  }

  if (core.startsWith('@every ')) {
    const ms = parseEveryDurationMs(core.slice('@every '.length))
    if (!ms) return []
    return Array.from({ length: count }, (_, idx) => new Date(now.getTime() + ms * (idx + 1)))
  }

  if (DESCRIPTOR_TO_CRON[core]) core = DESCRIPTOR_TO_CRON[core]

  const fields = core.split(/\s+/)
  if (fields.length !== 5) return []

  const mins = expandCronField(fields[0], 0, 59)
  const hours = expandCronField(fields[1], 0, 23)
  const doms = expandCronField(fields[2], 1, 31)
  const mons = expandCronField(fields[3], 1, 12, MONTH_NAMES)
  const dows = expandCronField(fields[4], 0, 6, DOW_NAMES)
  const domWild = fields[2] === '*' || fields[2] === '?'
  const dowWild = fields[4] === '*' || fields[4] === '?'

  // Short-circuit impossible (month, day-of-month) combinations such as Feb 31.
  if (!domWild && dowWild) {
    let anyValidDate = false
    for (const month of mons) {
      const maxDay = MONTH_MAX_DAYS[month - 1] ?? 0
      for (const day of doms) {
        if (day <= maxDay) {
          anyValidDate = true
          break
        }
      }
      if (anyValidDate) break
    }
    if (!anyValidDate) return []
  }

  const formatter = new Intl.DateTimeFormat('en-US', {
    timeZone: activeZone,
    year: 'numeric',
    month: 'numeric',
    day: 'numeric',
    hour: 'numeric',
    minute: 'numeric',
    weekday: 'short',
    hourCycle: 'h23',
  })

  const results: Date[] = []
  const cursor = new Date(now.getTime())
  cursor.setSeconds(0, 0)
  cursor.setMinutes(cursor.getMinutes() + 1)

  const maxTime = now.getTime() + 1463 * 86_400_000
  const maxIterations = 12_000
  for (let i = 0; i < maxIterations && cursor.getTime() <= maxTime && results.length < count; i++) {
    const parts = getZonedParts(cursor, activeZone, formatter)
    if (!mons.has(parts.month)) {
      const advance = parts.hour < 23 ? (23 - parts.hour) * 60 - parts.minute : 60 - parts.minute
      cursor.setMinutes(cursor.getMinutes() + Math.max(1, advance))
      continue
    }
    const domMatch = doms.has(parts.day)
    const dowMatch = dows.has(parts.dow)
    const dayOk = (!domWild && !dowWild) ? (domMatch || dowMatch) : (domMatch && dowMatch)
    if (!dayOk) {
      const advance = parts.hour < 23 ? (23 - parts.hour) * 60 - parts.minute : 60 - parts.minute
      cursor.setMinutes(cursor.getMinutes() + Math.max(1, advance))
      continue
    }
    if (!hours.has(parts.hour)) {
      cursor.setMinutes(cursor.getMinutes() + (60 - parts.minute))
      continue
    }
    if (mins.has(parts.minute)) {
      results.push(new Date(cursor.getTime()))
    }
    cursor.setMinutes(cursor.getMinutes() + 1)
  }

  return results
}

export function formatRunTimestamp(date: Date, timeZone: string): string {
  const zone = timeZone.trim() || 'UTC'
  try {
    return new Intl.DateTimeFormat('en-US', {
      timeZone: zone,
      weekday: 'short',
      month: 'short',
      day: 'numeric',
      hour: '2-digit',
      minute: '2-digit',
      hourCycle: 'h23',
    }).format(date)
  } catch {
    return `${date.toISOString().slice(0, 16).replace('T', ' ')} UTC`
  }
}

export function buildWakeupRFC3339(date: string, time: string, timeZone: string): string {
  const d = date.trim()
  const t = time.trim()
  if (!/^\d{4}-\d{2}-\d{2}$/.test(d) || !/^\d{2}:\d{2}$/.test(t)) return ''
  const zone = timeZone.trim() || 'UTC'
  if (zone === 'UTC') return `${d}T${t}:00Z`
  if (!knownTimeZone(zone) || !isIntlTimeZone(zone)) return ''

  // Two-pass offset lookup resolves DST transitions accurately for the target local time.
  const naiveUtc = new Date(`${d}T${t}:00Z`)
  if (Number.isNaN(naiveUtc.getTime())) return ''
  const firstOffset = tzOffsetString(zone, naiveUtc)
  const adjusted = new Date(`${d}T${t}:00${firstOffset}`)
  const finalOffset = Number.isNaN(adjusted.getTime()) ? firstOffset : tzOffsetString(zone, adjusted)
  return `${d}T${t}:00${finalOffset}`
}

export function parseRunAtToLocal(
  runAt: string,
  preferredTimeZone?: string,
): { date: string; time: string; timeZone: string } {
  const canonical = parseScheduleInstant(runAt)
  if (!canonical) {
    return { date: '', time: '09:00', timeZone: preferredTimeZone?.trim() || 'UTC' }
  }
  const hasZ = runAt.trim().endsWith('Z')
  const candidateZone = preferredTimeZone?.trim()
  const timeZone = candidateZone && knownTimeZone(candidateZone) && isIntlTimeZone(candidateZone)
    ? candidateZone
    : hasZ ? 'UTC' : detectLocalTimeZone()
  const parts = getZonedParts(new Date(canonical), timeZone)
  const pad = (value: number) => String(value).padStart(2, '0')
  return {
    date: `${parts.year}-${pad(parts.month)}-${pad(parts.day)}`,
    time: `${pad(parts.hour)}:${pad(parts.minute)}`,
    timeZone,
  }
}

export function computeQuickWakeup(
  preset: QuickWakeupPreset,
  timeZone: string,
  now: Date = new Date(),
): { date: string; time: string } {
  const candidate = timeZone.trim()
  const zone = candidate && knownTimeZone(candidate) && isIntlTimeZone(candidate) ? candidate : 'UTC'
  const pad = (value: number) => String(value).padStart(2, '0')

  if (preset === '1h') {
    const target = new Date(now.getTime() + 60 * 60_000)
    const parts = getZonedParts(target, zone)
    const roundedMin = Math.ceil(parts.minute / 5) * 5
    const finalDate = new Date(target.getTime() + (roundedMin - parts.minute) * 60_000)
    const finalParts = getZonedParts(finalDate, zone)
    return {
      date: `${finalParts.year}-${pad(finalParts.month)}-${pad(finalParts.day)}`,
      time: `${pad(finalParts.hour)}:${pad(finalParts.minute)}`,
    }
  }

  const today = getZonedParts(now, zone)
  const baseUtc = new Date(Date.UTC(today.year, today.month - 1, today.day))
  if (preset === 'tomorrow9') {
    baseUtc.setUTCDate(baseUtc.getUTCDate() + 1)
  } else {
    const daysUntilMon = ((8 - today.dow) % 7) || 7
    baseUtc.setUTCDate(baseUtc.getUTCDate() + daysUntilMon)
  }
  return {
    date: `${baseUtc.getUTCFullYear()}-${pad(baseUtc.getUTCMonth() + 1)}-${pad(baseUtc.getUTCDate())}`,
    time: '09:00',
  }
}

export function formatRelativeFromNow(iso: string, now: Date = new Date()): string {
  const canonical = parseScheduleInstant(iso)
  if (!canonical) return ''
  const ms = Date.parse(canonical) - now.getTime()
  if (ms <= 0) return 'in the past'
  const mins = Math.round(ms / 60_000)
  if (mins < 60) return `in ${mins} min`
  const hours = Math.floor(mins / 60)
  const remMins = mins % 60
  if (hours < 48) return remMins ? `in ${hours}h ${remMins}m` : `in ${hours}h`
  const days = Math.floor(hours / 24)
  return `in ${days} day${days === 1 ? '' : 's'}`
}
