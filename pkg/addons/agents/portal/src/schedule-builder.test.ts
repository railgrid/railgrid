import { describe, expect, it } from 'vitest'
import {
  parseGoDurationNs,
  parseStandardCronFields,
  splitCronTimeZonePrefix,
} from './agent-digest-cron'
import {
  buildCronFromBuilderState,
  buildCronFromDays,
  buildWakeupRFC3339,
  computeNextCronRuns,
  computeQuickWakeup,
  describeCronPlain,
  effectiveCronTimeZone,
  filterTimeZones,
  formatRelativeFromNow,
  formatRunTimestamp,
  isIntlTimeZone,
  parseCronToBuilderState,
  parseRunAtToLocal,
  slugifyScheduleName,
} from './schedule-builder'
import { parseScheduleInstant } from './schedule-time'

describe('slugifyScheduleName', () => {
  it('normalizes uppercase, spaces, and punctuation into DNS-1123 slugs', () => {
    expect(slugifyScheduleName('Daily PR Digest')).toBe('daily-pr-digest')
    expect(slugifyScheduleName('  _Team: Weekly_Report!  ')).toBe('team-weekly-report')
    expect(slugifyScheduleName('already-valid-123')).toBe('already-valid-123')
  })

  it('returns empty string for blank or symbol-only input, caps at 63 chars, and never ends with a hyphen', () => {
    expect(slugifyScheduleName('   ')).toBe('')
    expect(slugifyScheduleName('!!!')).toBe('')
    expect(slugifyScheduleName('a'.repeat(80))).toHaveLength(63)
    const hyphenAt63 = `${'a'.repeat(62)}-b`
    const result = slugifyScheduleName(hyphenAt63)
    expect(result.endsWith('-')).toBe(false)
    expect(result).toBe('a'.repeat(62))
  })
})

describe('cron builder round-trips', () => {
  it('builds compact weekday expressions', () => {
    expect(buildCronFromDays('09:00', [1, 2, 3, 4, 5])).toBe('0 9 * * 1-5')
    expect(buildCronFromDays('08:30', [0, 1, 2, 3, 4, 5, 6])).toBe('30 8 * * *')
    expect(buildCronFromDays('14:15', [1, 3, 5])).toBe('15 14 * * 1,3,5')
    expect(buildCronFromDays('10:00', [0, 2, 3, 4])).toBe('0 10 * * 0,2-4')
  })

  it('round-trips interval, daily, weekly, monthly, and exotic raw expressions', () => {
    const cases = [
      { expr: '*/15 * * * *', cadence: 'interval' },
      { expr: '*/30 * * * *', cadence: 'interval' },
      { expr: '0 */6 * * *', cadence: 'interval' },
      { expr: '30 7 * * *', cadence: 'daily' },
      { expr: '0 9 * * 1-5', cadence: 'weekly' },
      { expr: '45 16 * * 1,3,5', cadence: 'weekly' },
      { expr: '15 10 15 * *', cadence: 'monthly' },
      { expr: '@every 45m', cadence: 'cron' },
      { expr: '0 9 1-15 * *', cadence: 'cron' },
      { expr: 'TZ=America/New_York 0 9 * * 1-5', cadence: 'cron' },
    ] as const

    for (const { expr, cadence } of cases) {
      const parsed = parseCronToBuilderState(expr)
      expect(parsed.cadence).toBe(cadence)
      expect(buildCronFromBuilderState(parsed)).toBe(expr)
    }
  })

  it('defaults empty expression to weekdays at 09:00', () => {
    const parsed = parseCronToBuilderState('')
    expect(parsed.cadence).toBe('weekly')
    expect(parsed.weeklyTime).toBe('09:00')
    expect(parsed.weeklyDays).toEqual([1, 2, 3, 4, 5])
    expect(buildCronFromBuilderState(parsed)).toBe('0 9 * * 1-5')
  })
})

describe('describeCronPlain', () => {
  it('formats human-readable summaries for all cadences', () => {
    expect(describeCronPlain('0 9 * * 1-5', 'Europe/Vilnius', parseCronToBuilderState('0 9 * * 1-5')))
      .toBe('Every Mon–Fri at 09:00 (Europe/Vilnius)')
    expect(describeCronPlain('*/30 * * * *', 'UTC', parseCronToBuilderState('*/30 * * * *')))
      .toBe('Every 30 minutes (UTC)')
    expect(describeCronPlain('0 9 1 * *', 'America/New_York', parseCronToBuilderState('0 9 1 * *')))
      .toBe('Monthly on the 1st at 09:00 (America/New_York)')
    expect(describeCronPlain('0 8 * * *', 'UTC', parseCronToBuilderState('0 8 * * *')))
      .toBe('Every day at 08:00 (UTC)')
    expect(describeCronPlain('not-a-cron', 'UTC')).toBe('Invalid cron expression')
  })
})

describe('computeNextCronRuns', () => {
  it('computes upcoming runs in UTC and offset zones', () => {
    const now = new Date('2026-12-18T10:00:00Z') // Friday
    const weekdayRuns = computeNextCronRuns('0 9 * * 1-5', 'UTC', 2, now)
    expect(weekdayRuns.map(d => d.toISOString())).toEqual([
      '2026-12-21T09:00:00.000Z',
      '2026-12-22T09:00:00.000Z',
    ])

    // In Europe/Vilnius (UTC+02:00 in December), 09:00 local = 07:00 UTC
    const vilniusRuns = computeNextCronRuns('0 9 * * 1-5', 'Europe/Vilnius', 2, now)
    expect(vilniusRuns.map(d => d.toISOString())).toEqual([
      '2026-12-21T07:00:00.000Z',
      '2026-12-22T07:00:00.000Z',
    ])
  })

  it('supports @hourly and @every descriptors and returns [] for invalid inputs', () => {
    const now = new Date('2026-12-18T10:15:00Z')
    expect(computeNextCronRuns('@hourly', 'UTC', 2, now).map(d => d.toISOString())).toEqual([
      '2026-12-18T11:00:00.000Z',
      '2026-12-18T12:00:00.000Z',
    ])
    expect(computeNextCronRuns('@every 30m', 'UTC', 2, now).map(d => d.toISOString())).toEqual([
      '2026-12-18T10:45:00.000Z',
      '2026-12-18T11:15:00.000Z',
    ])
    expect(computeNextCronRuns('bad cron', 'UTC', 2, now)).toEqual([])
    expect(computeNextCronRuns('0 9 * * *', 'Mars/Olympus', 2, now)).toEqual([])
  })
})

describe('wakeup RFC3339 & quick presets', () => {
  it('builds valid RFC3339 instants for UTC and offset zones', () => {
    const utc = buildWakeupRFC3339('2026-12-20', '14:00', 'UTC')
    expect(utc).toBe('2026-12-20T14:00:00Z')
    expect(parseScheduleInstant(utc)).toBe('2026-12-20T14:00:00.000Z')

    const vilniusWinter = buildWakeupRFC3339('2026-12-20', '14:00', 'Europe/Vilnius')
    expect(vilniusWinter).toBe('2026-12-20T14:00:00+02:00')
    expect(parseScheduleInstant(vilniusWinter)).toBe('2026-12-20T12:00:00.000Z')

    const vilniusSummer = buildWakeupRFC3339('2026-07-20', '14:00', 'Europe/Vilnius')
    expect(vilniusSummer).toBe('2026-07-20T14:00:00+03:00')
    expect(parseScheduleInstant(vilniusSummer)).toBe('2026-07-20T11:00:00.000Z')
  })

  it('round-trips runAt into local date/time fields', () => {
    const parsedUtc = parseRunAtToLocal('2026-12-20T14:00:00Z')
    expect(parsedUtc).toEqual({ date: '2026-12-20', time: '14:00', timeZone: 'UTC' })

    const parsedZone = parseRunAtToLocal('2026-12-20T12:00:00Z', 'Europe/Vilnius')
    expect(parsedZone).toEqual({ date: '2026-12-20', time: '14:00', timeZone: 'Europe/Vilnius' })
  })

  it('computes quick wakeup presets and relative countdowns', () => {
    const now = new Date('2026-12-18T10:12:00Z') // Friday
    expect(computeQuickWakeup('1h', 'UTC', now)).toEqual({ date: '2026-12-18', time: '11:15' })
    expect(computeQuickWakeup('tomorrow9', 'UTC', now)).toEqual({ date: '2026-12-19', time: '09:00' })
    expect(computeQuickWakeup('nextmon9', 'UTC', now)).toEqual({ date: '2026-12-21', time: '09:00' })

    expect(formatRelativeFromNow('2026-12-18T10:57:00Z', now)).toBe('in 45 min')
    expect(formatRelativeFromNow('2026-12-19T00:32:00Z', now)).toBe('in 14h 20m')
    expect(formatRelativeFromNow('2026-12-21T10:12:00Z', now)).toBe('in 3 days')
    expect(formatRelativeFromNow('2026-12-18T09:00:00Z', now)).toBe('in the past')
  })

  it('rejects invalid and pseudo time zones in buildWakeupRFC3339 instead of falling back to UTC', () => {
    expect(buildWakeupRFC3339('2026-12-20', '14:00', 'Mars/Olympus')).toBe('')
    expect(buildWakeupRFC3339('2026-12-20', '14:00', 'Local')).toBe('')
    expect(buildWakeupRFC3339('2026-12-20', '14:00', 'Factory')).toBe('')
  })
})

describe('regression guards (Intl zones, empty times, step ranges, DST, impossible dates)', () => {
  it('filters out Go-only pseudo zones not supported by Intl.DateTimeFormat', () => {
    expect(isIntlTimeZone('Local')).toBe(false)
    expect(isIntlTimeZone('Factory')).toBe(false)
    expect(isIntlTimeZone('Europe/Vilnius')).toBe(true)
    expect(filterTimeZones('factory')).toEqual([])
  })

  it('returns empty cron and Pick a time prompt when time input is cleared', () => {
    const daily = { ...parseCronToBuilderState('0 9 * * *'), dailyTime: '' }
    expect(buildCronFromBuilderState(daily)).toBe('')
    expect(describeCronPlain('', 'UTC', daily)).toBe('Pick a time')

    const weekly = { ...parseCronToBuilderState('0 9 * * 1-5'), weeklyTime: '' }
    expect(buildCronFromBuilderState(weekly)).toBe('')
    expect(describeCronPlain('', 'UTC', weekly)).toBe('Pick a time')

    const monthly = { ...parseCronToBuilderState('0 9 1 * *'), monthlyTime: '' }
    expect(buildCronFromBuilderState(monthly)).toBe('')
    expect(describeCronPlain('', 'UTC', monthly)).toBe('Pick a time')
  })

  it('expands step-on-single-value expressions like 5/15', () => {
    const now = new Date('2026-12-18T10:00:00Z')
    const runs = computeNextCronRuns('5/15 * * * *', 'UTC', 4, now)
    expect(runs.map(d => d.toISOString())).toEqual([
      '2026-12-18T10:05:00.000Z',
      '2026-12-18T10:20:00.000Z',
      '2026-12-18T10:35:00.000Z',
      '2026-12-18T10:50:00.000Z',
    ])
  })

  it('does not overshoot 00:00 after a DST spring-forward 23-hour day', () => {
    // Europe/Vilnius springs forward on Sunday 2026-03-29 (03:00 -> 04:00).
    // Next Monday 2026-03-30 00:00 EEST (UTC+03:00) is 2026-03-29T21:00:00Z.
    const now = new Date('2026-03-28T23:00:00Z')
    const runs = computeNextCronRuns('0 0 * * 1', 'Europe/Vilnius', 1, now)
    expect(runs.map(d => d.toISOString())).toEqual(['2026-03-29T21:00:00.000Z'])
  })

  it('short-circuits impossible dates and non-Intl TZ prefixes', () => {
    const now = new Date('2026-12-18T10:00:00Z')
    expect(computeNextCronRuns('0 9 31 2 *', 'UTC', 2, now)).toEqual([])
    expect(computeNextCronRuns('TZ=Local 0 9 * * *', 'UTC', 2, now)).toEqual([])
  })

  it('falls back safely to UTC in parseRunAtToLocal and computeQuickWakeup for non-Intl zones', () => {
    const now = new Date('2026-12-18T10:12:00Z')
    expect(parseRunAtToLocal('2026-12-20T14:00:00Z', 'Factory')).toEqual({
      date: '2026-12-20',
      time: '14:00',
      timeZone: 'UTC',
    })
    expect(parseRunAtToLocal('2026-12-20T14:00:00Z', 'Local')).toEqual({
      date: '2026-12-20',
      time: '14:00',
      timeZone: 'UTC',
    })
    expect(computeQuickWakeup('tomorrow9', 'Factory', now)).toEqual({ date: '2026-12-19', time: '09:00' })
    expect(computeQuickWakeup('1h', 'Local', now)).toEqual({ date: '2026-12-18', time: '11:15' })
  })

  it('prefers TZ= and CRON_TZ= prefixes in effectiveCronTimeZone', () => {
    expect(effectiveCronTimeZone('TZ=America/New_York 0 9 * * 1-5', 'Europe/Vilnius')).toBe('America/New_York')
    expect(effectiveCronTimeZone('CRON_TZ=Asia/Tokyo 0 9 * * *', 'UTC')).toBe('Asia/Tokyo')
    expect(effectiveCronTimeZone('0 9 * * *', 'Europe/Vilnius')).toBe('Europe/Vilnius')
    expect(effectiveCronTimeZone('0 9 * * *', '')).toBe('UTC')
  })

  it('supports leading + in @every durations and rejects bare decimal dots', () => {
    const now = new Date('2026-12-18T10:00:00Z')
    expect(computeNextCronRuns('@every +30m', 'UTC', 2, now).map(d => d.toISOString())).toEqual([
      '2026-12-18T10:30:00.000Z',
      '2026-12-18T11:00:00.000Z',
    ])
    expect(computeNextCronRuns('@every .m', 'UTC', 2, now)).toEqual([])
  })

  it('formats midnight as 00:00 using hourCycle h23 instead of 24:00', () => {
    const midnight = new Date('2026-12-21T00:00:00Z')
    const formatted = formatRunTimestamp(midnight, 'UTC')
    expect(formatted).toContain('00:00')
    expect(formatted).not.toContain('24:00')
  })

  it('shares Go duration, standard cron field, and TZ prefix parsing with agent-digest-cron', () => {
    expect(parseGoDurationNs('30m')).toBe(1_800_000_000_000n)
    expect(parseGoDurationNs('+30m')).toBe(1_800_000_000_000n)
    expect(parseGoDurationNs('-30m')).toBe(-1_800_000_000_000n)
    expect(parseGoDurationNs('.m')).toBeNull()
    expect(parseGoDurationNs('0')).toBe(0n)

    const now = new Date('2026-12-18T10:00:00Z')
    expect(computeNextCronRuns('@every -30m', 'UTC', 2, now)).toEqual([])
    expect(computeNextCronRuns('@every 0', 'UTC', 2, now)).toEqual([])

    const hugeStep = parseStandardCronFields('5/999999999999 * * * *')
    expect(hugeStep).not.toBeNull()
    expect([...hugeStep!.minutes]).toEqual([5])

    expect(splitCronTimeZonePrefix('TZ=Europe/Vilnius 0 9 * * 1-5')).toEqual({
      timeZone: 'Europe/Vilnius',
      expression: '0 9 * * 1-5',
      invalidPrefix: false,
    })
    expect(splitCronTimeZonePrefix('TZ=Mars/Olympus 0 9 * * *')).toEqual({
      expression: '',
      invalidPrefix: true,
    })
    expect(splitCronTimeZonePrefix('0 9 * * *')).toEqual({
      expression: '0 9 * * *',
      invalidPrefix: false,
    })
  })
})

describe('filterTimeZones', () => {
  it('returns curated list when query is empty and filters bundled zones when typing', () => {
    const defaults = filterTimeZones('')
    expect(defaults).toContain('UTC')
    expect(defaults).toContain('Europe/Vilnius')

    const filtered = filterTimeZones('vilnius')
    expect(filtered).toEqual(['Europe/Vilnius'])
    expect(filterTimeZones('tokyo')).toContain('Asia/Tokyo')
  })
})
