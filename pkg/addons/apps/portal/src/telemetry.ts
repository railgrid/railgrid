// App Studio's product-telemetry seam, kept from v1 so the ported pages call
// it as they did. The v2 console hands an add-on no telemetry reporter
// (portal/src/addons/addonContext.ts), so track reports nothing. Names are
// lower_snake_case and labels FIXED strings; never a name, prompt, URL, ID or
// error message.

export type FailureReason = 'forbidden' | 'conflict' | 'validation' | 'limit' | 'error'

// track would report one event through the host; v2 has none.
export function track(
  _ctx: unknown,
  _name: string,
  _labels?: Record<string, string>,
): void {
  // No reporter in v2.
}

// failureReason maps an error onto the closed reason vocabulary using only its
// HTTP status. The message is never read: it routinely quotes tenant names.
export function failureReason(err: unknown): FailureReason {
  const status = typeof err === 'object' && err !== null ? (err as { status?: unknown }).status : undefined
  switch (status) {
    case 401:
    case 403:
      return 'forbidden'
    case 409:
      return 'conflict'
    case 400:
    case 422:
      return 'validation'
    case 402:
    case 429:
      return 'limit'
    default:
      return 'error'
  }
}

// closedLabel returns value only when it is one of the allowed fixed strings,
// so a label can never carry anything but a value written in this codebase.
export function closedLabel(value: unknown, allowed: readonly string[], fallback = 'other'): string {
  return typeof value === 'string' && allowed.includes(value) ? value : fallback
}

// oncePerKey reports whether key is new for this page lifetime. The keys stay
// in memory and are never sent; they only stop a polled observation (a preview
// becoming ready) from being reported on every poll.
export function oncePerKey(seen: Set<string>, key: string): boolean {
  if (seen.has(key)) return false
  seen.add(key)
  return true
}
