import timeZoneNames from './agent-digest-time-zones.txt?raw'

// The schedule controller uses robfig/cron's standard five fields. Validate
// before creating the Agent, since its Schedule is written separately.
const months = ['jan', 'feb', 'mar', 'apr', 'may', 'jun', 'jul', 'aug', 'sep', 'oct', 'nov', 'dec']
const weekdays = ['sun', 'mon', 'tue', 'wed', 'thu', 'fri', 'sat']
const maxInt64 = (1n << 63n) - 1n
const descriptors = new Set(['@yearly', '@annually', '@monthly', '@weekly', '@daily', '@midnight', '@hourly'])
// Go looks up zone names case-sensitively, including IANA aliases. Refresh this
// list from the Go toolchain with unzip -Z1 "$(go env GOROOT)/lib/time/zoneinfo.zip" | LC_ALL=C sort.
const bundledTimeZones = timeZoneNames.trim().split('\n').map(zone => zone.trim()).filter(Boolean)
export const ALL_TIME_ZONES: readonly string[] = bundledTimeZones
const timeZones = new Set(['Local', ...bundledTimeZones])
const durationUnits: Record<string, bigint> = {
  ns: 1n, us: 1_000n, 'µs': 1_000n, 'μs': 1_000n, ms: 1_000_000n,
  s: 1_000_000_000n, m: 60_000_000_000n, h: 3_600_000_000_000n,
}

export interface StandardCronFields {
  minutes: Set<number>
  hours: Set<number>
  doms: Set<number>
  months: Set<number>
  dows: Set<number>
  domWild: boolean
  dowWild: boolean
}

export interface CronTimeZonePrefix {
  timeZone?: string
  expression: string
  invalidPrefix: boolean
}

function fractionalNanoseconds(digits: string, unit: bigint): bigint {
  let value = 0n
  let scale = 1
  // Match time.ParseDuration's bounded fractional precision and truncation.
  for (const digit of digits) {
    const next = value * 10n + BigInt(digit)
    if (next > maxInt64 + 1n) break
    value = next
    scale *= 10
  }
  return BigInt(Math.trunc(Number(value) * (Number(unit) / scale)))
}

// Parses a Go time.ParseDuration string and returns signed nanoseconds, or null if invalid.
export function parseGoDurationNs(raw: string): bigint | null {
  const negative = raw.startsWith('-')
  const limit = negative ? maxInt64 + 1n : maxInt64
  const duration = raw.replace(/^[+-]/, '')
  if (duration === '0') return 0n
  let total = 0n
  let consumed = 0
  for (const [part, whole, fraction = '', unitName] of duration.matchAll(/(\d*)(?:\.(\d*))?(ns|us|µs|μs|ms|s|m|h)/gy)) {
    if (!whole && !fraction) return null
    const unit = durationUnits[unitName]
    total += BigInt(whole || '0') * unit + fractionalNanoseconds(fraction, unit)
    if (total > limit) return null
    consumed += part.length
  }
  if (consumed === 0 || consumed !== duration.length) return null
  return negative ? -total : total
}

// Validates and expands a single standard cron field into its matching integer values.
export function parseCronField(
  field: string,
  min: number,
  max: number,
  names: readonly string[] = [],
): Set<number> | null {
  function number(value: string): number {
    const named = names.indexOf(value.toLowerCase())
    if (named >= 0) return named + min
    return /^\+?\d+$/.test(value) ? Number(value) : NaN
  }

  const values = new Set<number>()
  const span = BigInt(max - min + 1)

  for (const part of field.split(',')) {
    const [range, step, extra] = part.split('/')
    if (extra !== undefined) return null
    let stepAmount = 1n
    if (step !== undefined) {
      if (!/^\+?\d+$/.test(step)) return null
      stepAmount = BigInt(step)
      if (stepAmount < 1n || stepAmount > maxInt64) return null
    }
    let start = min
    let end = max
    if (range !== '*' && range !== '?') {
      const [first, last, extraRange] = range.split('-')
      if (extraRange !== undefined) return null
      start = number(first)
      end = last !== undefined ? number(last) : (step !== undefined ? max : start)
      if (!(min <= start && start <= end && end <= max)) return null
    }
    if (stepAmount > span) {
      values.add(start)
      continue
    }
    const numericStep = Number(stepAmount)
    for (let value = start; value <= end; value += numericStep) {
      values.add(value)
    }
  }

  return values
}

// Parses a 5-field standard cron expression (without any TZ= prefix).
export function parseStandardCronFields(expression: string): StandardCronFields | null {
  const fields = expression.split(/\s+/)
  if (fields.length !== 5) return null
  const minutes = parseCronField(fields[0], 0, 59)
  const hours = parseCronField(fields[1], 0, 23)
  const doms = parseCronField(fields[2], 1, 31)
  const parsedMonths = parseCronField(fields[3], 1, 12, months)
  const dows = parseCronField(fields[4], 0, 6, weekdays)
  if (!minutes || !hours || !doms || !parsedMonths || !dows) return null
  return {
    minutes,
    hours,
    doms,
    months: parsedMonths,
    dows,
    domWild: fields[2] === '*' || fields[2] === '?',
    dowWild: fields[4] === '*' || fields[4] === '?',
  }
}

// Strips and validates an optional leading TZ= or CRON_TZ= prefix.
export function splitCronTimeZonePrefix(raw: string): CronTimeZonePrefix {
  const trimmed = raw.trim()
  if (!/^(?:CRON_)?TZ=/.test(trimmed)) {
    return { expression: trimmed, invalidPrefix: false }
  }
  const match = /^(?:CRON_)?TZ=([^\s]+) +(.+)$/.exec(trimmed)
  if (!match || !knownTimeZone(match[1])) {
    return { expression: '', invalidPrefix: true }
  }
  return { timeZone: match[1], expression: match[2].trim(), invalidPrefix: false }
}

// Mirrors the bundled Go time-zone database used by digest cron validation.
export function knownTimeZone(raw: string): boolean {
  return timeZones.has(raw.trim())
}

export function validDigestCron(raw: string): boolean {
  const trimmed = raw.trim()
  if (trimmed.length > 253) return false
  const { expression, invalidPrefix } = splitCronTimeZonePrefix(trimmed)
  if (invalidPrefix) return false
  if (descriptors.has(expression)) return true
  if (expression.startsWith('@every ')) {
    return parseGoDurationNs(expression.slice('@every '.length)) !== null
  }
  return parseStandardCronFields(expression) !== null
}
