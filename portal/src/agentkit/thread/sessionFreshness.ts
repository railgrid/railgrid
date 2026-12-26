// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Pure chronological RFC3339Nano timestamp comparison and monotonic Session
// merge helpers. Go marshals time.Time using RFC3339Nano, omitting trailing
// zeros and the decimal point on whole seconds (so "…32Z" vs "…32.5Z" mis-sort
// under raw string/localeCompare).

import type { Session } from './types'

const RFC3339_RE = /^(\d{4}-\d{2}-\d{2}[Tt ]\d{2}:\d{2}:\d{2})(?:\.(\d+))?([Zz]|[+-]\d{2}:?\d{2})$/

interface ParsedTimestamp {
  sec: number
  nanos: number
}

function parseTimestamp(value?: string | null): ParsedTimestamp | null {
  if (!value) return null
  const trimmed = value.trim()
  if (!trimmed) return null
  const match = RFC3339_RE.exec(trimmed)
  if (match) {
    const baseMs = Date.parse(`${match[1]}${match[3]}`)
    if (!Number.isFinite(baseMs)) return null
    const frac = match[2] ?? ''
    const nanos = frac ? Number(frac.slice(0, 9).padEnd(9, '0')) : 0
    return { sec: Math.trunc(baseMs / 1000), nanos }
  }
  const ms = Date.parse(trimmed)
  if (!Number.isFinite(ms)) return null
  const sec = Math.floor(ms / 1000)
  const remMs = ms - sec * 1000
  return { sec, nanos: Math.round(remMs * 1_000_000) }
}

/**
 * Compare two RFC3339/RFC3339Nano timestamps chronologically (ascending).
 * Returns < 0 if a < b, 0 if equal, > 0 if a > b.
 * Valid timestamps sort after missing/unparseable strings.
 */
export function compareTimestamps(a?: string | null, b?: string | null): number {
  const pa = parseTimestamp(a)
  const pb = parseTimestamp(b)
  if (pa && pb) {
    if (pa.sec !== pb.sec) return pa.sec - pb.sec
    return pa.nanos - pb.nanos
  }
  if (pa && !pb) return 1
  if (!pa && pb) return -1
  return (a?.trim() || '').localeCompare(b?.trim() || '')
}

/** Compare two timestamps chronologically in descending order (newest first). */
export function compareTimestampsDesc(a?: string | null, b?: string | null): number {
  return compareTimestamps(b, a)
}

/**
 * Return true iff `candidate` is chronologically strictly newer than `baseline`.
 * Unparseable non-empty strings never displace a valid timestamp.
 */
export function isTimestampNewer(candidate?: string | null, baseline?: string | null): boolean {
  const cleanCandidate = candidate?.trim()
  if (!cleanCandidate) return false
  const parsedCandidate = parseTimestamp(cleanCandidate)
  if (parsedCandidate) {
    return compareTimestamps(cleanCandidate, baseline) > 0
  }
  return !baseline?.trim()
}

/** Return the chronologically newer of two timestamp strings. */
export function newerTimestamp(a?: string | null, b?: string | null): string {
  if (isTimestampNewer(b, a)) return b!.trim()
  return a?.trim() || b?.trim() || ''
}

function hasServerProgress(session: Pick<Session, 'eventSeq' | 'itemSeq'>): boolean {
  return (session.eventSeq ?? 0) > 0 || (session.itemSeq ?? 0) > 0
}

export function compareSessionFreshness(
  a: Pick<Session, 'updatedAt' | 'eventSeq' | 'itemSeq'>,
  b: Pick<Session, 'updatedAt' | 'eventSeq' | 'itemSeq'>,
): number {
  const aHasProgress = hasServerProgress(a)
  const bHasProgress = hasServerProgress(b)
  if (aHasProgress !== bHasProgress) return aHasProgress ? 1 : -1
  const tsCmp = compareTimestamps(a.updatedAt, b.updatedAt)
  if (tsCmp !== 0) return tsCmp
  const seqCmp = (a.eventSeq ?? 0) - (b.eventSeq ?? 0)
  if (seqCmp !== 0) return seqCmp
  return (a.itemSeq ?? 0) - (b.itemSeq ?? 0)
}

export interface MergeSessionMonotonicOptions {
  /**
   * When true and `incoming` is not older than `current`, overwrite activeTurnID,
   * activeTurnStatus, and activeRequestKind from `incoming` (clearing them when omitted).
   */
  replaceActiveTurn?: boolean
}

/**
 * Merge `incoming` onto `current` without ever regressing server-backed
 * `updatedAt`, `eventSeq`, or `itemSeq`. Optimistic client placeholders
 * (`eventSeq === 0 && itemSeq === 0`) never block incoming server metadata even
 * when the client clock runs ahead of the server; once an incoming record has
 * server progress (`eventSeq > 0 || itemSeq > 0`), its server `updatedAt`
 * replaces the optimistic client-clock timestamp.
 */
export function mergeSessionMonotonic(
  current: Session,
  incoming: Session,
  opts?: MergeSessionMonotonicOptions,
): Session {
  const currentIsOptimistic = !hasServerProgress(current)
  const incomingHasProgress = hasServerProgress(incoming)

  const updatedAt = currentIsOptimistic && incomingHasProgress && incoming.updatedAt?.trim()
    ? incoming.updatedAt
    : (isTimestampNewer(incoming.updatedAt, current.updatedAt)
        ? incoming.updatedAt
        : (current.updatedAt || incoming.updatedAt))
  const eventSeq = Math.max(current.eventSeq ?? 0, incoming.eventSeq ?? 0)
  const itemSeq = Math.max(current.itemSeq ?? 0, incoming.itemSeq ?? 0)

  const hasIncomingTs = Boolean(incoming.updatedAt?.trim())
  const hasCurrentTs = Boolean(current.updatedAt?.trim())
  const tsCmp = hasIncomingTs && hasCurrentTs ? compareTimestamps(incoming.updatedAt, current.updatedAt) : 0
  const hasBothEventSeq = typeof incoming.eventSeq === 'number' && typeof current.eventSeq === 'number'
  const seqCmp = hasBothEventSeq ? incoming.eventSeq - current.eventSeq : 0
  const hasBothItemSeq = typeof incoming.itemSeq === 'number' && typeof current.itemSeq === 'number'
  const itemCmp = hasBothItemSeq ? incoming.itemSeq - current.itemSeq : 0
  const incomingAdvancedSeq = seqCmp > 0 || itemCmp > 0
  const incomingIsOlder = !currentIsOptimistic
    && !incomingAdvancedSeq
    && (
      tsCmp < 0
      || (tsCmp === 0 && seqCmp < 0)
      || (tsCmp === 0 && seqCmp === 0 && itemCmp < 0)
    )

  if (incomingIsOlder) {
    return {
      ...incoming,
      ...current,
      id: current.id || incoming.id,
      updatedAt,
      eventSeq,
      itemSeq,
      activeTurnID: current.activeTurnID,
      activeTurnStatus: current.activeTurnStatus,
      activeRequestKind: current.activeRequestKind,
    }
  }

  const merged: Session = {
    ...current,
    ...incoming,
    id: current.id || incoming.id,
    updatedAt,
    eventSeq,
    itemSeq,
  }
  if (opts?.replaceActiveTurn) {
    merged.activeTurnID = incoming.activeTurnID || undefined
    merged.activeTurnStatus = incoming.activeTurnStatus || undefined
    merged.activeRequestKind = incoming.activeRequestKind || undefined
  }
  return merged
}

/**
 * Pick and monotonically reconcile the fresher of two candidate Session records.
 * On equal freshness, prefers `secondary` (e.g., props.selectedSession over a
 * potentially stale local list entry).
 */
export function pickFresherSession(primary?: Session, secondary?: Session): Session | undefined {
  if (!primary) return secondary
  if (!secondary) return primary
  if (compareSessionFreshness(secondary, primary) >= 0) {
    return mergeSessionMonotonic(primary, secondary, { replaceActiveTurn: true })
  }
  return mergeSessionMonotonic(secondary, primary, { replaceActiveTurn: true })
}
