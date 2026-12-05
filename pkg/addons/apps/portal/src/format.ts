// Small presentation helpers the v1 pages shared out of App.vue.

export function formatRelativeTime(value?: string | null, numeric: Intl.RelativeTimeFormatNumeric = 'auto'): string {
  if (!value) return ''
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ''
  const elapsedSeconds = Math.round((date.getTime() - Date.now()) / 1000)
  if (numeric === 'always' && Math.abs(elapsedSeconds) < 45) return 'just now'
  const units: Array<[Intl.RelativeTimeFormatUnit, number]> = [
    ['year', 60 * 60 * 24 * 365],
    ['month', 60 * 60 * 24 * 30],
    ['week', 60 * 60 * 24 * 7],
    ['day', 60 * 60 * 24],
    ['hour', 60 * 60],
    ['minute', 60],
    ['second', 1],
  ]
  const formatter = new Intl.RelativeTimeFormat(undefined, { numeric })
  for (const [unit, secondsInUnit] of units) {
    if (Math.abs(elapsedSeconds) >= secondsInUnit || unit === 'second') {
      return formatter.format(Math.round(elapsedSeconds / secondsInUnit), unit)
    }
  }
  return ''
}

export const MISSING_CODE_CONNECTION_ERROR = 'You need to connect to a Git account before you can continue'

export function isMissingCodeConnectionError(message: string | null | undefined): boolean {
  return !!message && message.includes(MISSING_CODE_CONNECTION_ERROR)
}

// contextFingerprint is the authority a page's answers belong to: the
// workspace and the signed-in user. A change makes in-flight answers stale.
export function contextFingerprint(ctx: { cluster?: string; user?: { id?: string; email?: string } | null } | null | undefined): string {
  return JSON.stringify([ctx?.cluster ?? '', ctx?.user?.id ?? '', ctx?.user?.email ?? ''])
}

export function errorText(e: unknown, fallback = 'Something went wrong.'): string {
  if (e instanceof Error && e.message) return e.message
  if (typeof e === 'string' && e) return e
  return fallback
}
