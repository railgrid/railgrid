// Pure helpers for AgentKit's iMessage-style typing indicator.
// Uses only relative/built-in imports so portal tests and add-on bundles share it cleanly.

export const TYPING_EXPIRY_MS = 6_000

export interface TypingSummary {
  names: string[]
  label: string
  ariaLabel: string
}

export interface TypingPeerLike {
  peerId: string
  actor?: string
  displayName?: string
  focus?: { typing?: boolean } | null
  updatedAt?: string
  /** True when the latest update arrived via a live delta frame rather than an initial snapshot. */
  isLive?: boolean
}

export interface TypingReceiptEntry {
  updatedAt: string
  seenAtMs: number
  isLive?: boolean
}

/** Trim, drop blanks, and deduplicate typist display names while preserving order. */
export function normalizeTypistNames(rawNames: readonly string[]): string[] {
  const seen = new Set<string>()
  const result: string[] = []
  for (const raw of rawNames) {
    const trimmed = typeof raw === 'string' ? raw.trim() : ''
    if (!trimmed) continue
    const key = trimmed.toLowerCase()
    if (seen.has(key)) continue
    seen.add(key)
    result.push(trimmed)
  }
  return result
}

/**
 * Format typist names into plain metadata text and accessible status label.
 *
 * - 1 typist:  "Alex Chen"              / "Alex Chen is typing"
 * - 2 typists: "Alex Chen, Sam Rivera"  / "Alex Chen and Sam Rivera are typing"
 * - 3+ typists:"Alex Chen, Sam Rivera +1" / "Alex Chen, Sam Rivera and 1 more are typing"
 */
export function formatTypingSummary(rawNames: readonly string[]): TypingSummary {
  const names = normalizeTypistNames(rawNames)
  if (names.length === 0) {
    return { names: [], label: '', ariaLabel: '' }
  }
  if (names.length === 1) {
    return {
      names,
      label: names[0],
      ariaLabel: `${names[0]} is typing`,
    }
  }
  if (names.length === 2) {
    return {
      names,
      label: `${names[0]}, ${names[1]}`,
      ariaLabel: `${names[0]} and ${names[1]} are typing`,
    }
  }
  const rest = names.length - 2
  return {
    names,
    label: `${names[0]}, ${names[1]} +${rest}`,
    ariaLabel: `${names[0]}, ${names[1]} and ${rest} more are typing`,
  }
}

/** Accept only `{ typing: true }`; strip everything else so idle focus stays null. */
export function parseTypingFocus(raw: unknown): { typing: true } | null {
  if (!raw || typeof raw !== 'object') return null
  return (raw as { typing?: unknown }).typing === true ? { typing: true } : null
}

/**
 * Compute whether a typing peer is still fresh within `expiryMs`.
 * Live delta updates always expire at `seenAtMs + expiryMs` so browser/server
 * clock skew never drops or flickers typing bubbles. Initial snapshot entries
 * apply `clockOffsetMs` when available so stale snapshot rows stay rejected.
 */
export function resolveTypingExpiryAtMs(
  peer: TypingPeerLike,
  nowMs: number,
  receipts: Map<string, TypingReceiptEntry>,
  expiryMs = TYPING_EXPIRY_MS,
  clockOffsetMs = 0,
): number {
  const key = peer.peerId
  const stamp = typeof peer.updatedAt === 'string' ? peer.updatedAt : ''
  const prev = receipts.get(key)
  let entry: TypingReceiptEntry
  if (!prev || prev.updatedAt !== stamp) {
    // A changed timestamp on an already-tracked peer is a live refresh unless
    // explicitly marked as a snapshot entry (isLive === false).
    const isLive = peer.isLive === true || (peer.isLive === undefined && Boolean(prev))
    entry = { updatedAt: stamp, seenAtMs: nowMs, isLive }
    receipts.set(key, entry)
  } else {
    entry = prev.isLive || !peer.isLive ? prev : { ...prev, isLive: true }
    if (entry !== prev) receipts.set(key, entry)
  }
  if (entry.isLive) {
    return entry.seenAtMs + expiryMs
  }
  const parsed = stamp ? Date.parse(stamp) : Number.NaN
  const serverSeenAtMs = entry.seenAtMs + clockOffsetMs
  if (Number.isFinite(parsed) && parsed <= serverSeenAtMs + 5_000) {
    return Math.min(entry.seenAtMs, parsed - clockOffsetMs) + expiryMs
  }
  return entry.seenAtMs + expiryMs
}

/**
 * Return sorted, deduplicated display names for peers actively typing at `nowMs`,
 * pruning stale receipt entries along the way. Also reports `nextExpiryMs` so
 * callers can schedule a single timeout instead of polling.
 */
function normalizeTypistActorKey(raw: string | undefined): string {
  const trimmed = typeof raw === 'string' ? raw.trim().toLowerCase() : ''
  if (!trimmed) return ''
  return trimmed.startsWith('railgrid:') ? trimmed.slice('railgrid:'.length).trim() : trimmed
}

export function getActiveTypists(
  peers: readonly TypingPeerLike[],
  options: {
    nowMs: number
    receipts: Map<string, TypingReceiptEntry>
    resolveDisplayName?: (actor: string, fallback: string) => string
    expiryMs?: number
    clockOffsetMs?: number
  },
): { names: string[]; activePeerIds: Set<string>; activeActorKeys: Set<string>; nextExpiryMs: number | null } {
  const { nowMs, receipts, resolveDisplayName, expiryMs = TYPING_EXPIRY_MS, clockOffsetMs = 0 } = options
  const presentTypingKeys = new Set<string>()
  const activePeerIds = new Set<string>()
  const activeActorKeys = new Set<string>()
  const names: string[] = []
  let nextExpiryMs: number | null = null

  for (const peer of peers) {
    if (!peer.focus?.typing) continue
    presentTypingKeys.add(peer.peerId)
    const expiresAt = resolveTypingExpiryAtMs(peer, nowMs, receipts, expiryMs, clockOffsetMs)
    if (expiresAt <= nowMs) continue
    activePeerIds.add(peer.peerId)
    activeActorKeys.add(normalizeTypistActorKey(peer.actor) || peer.peerId)
    if (nextExpiryMs === null || expiresAt < nextExpiryMs) {
      nextExpiryMs = expiresAt
    }
    const actor = peer.actor || peer.peerId
    const fallback = (peer.displayName ?? '').trim() || actor
    const resolved = resolveDisplayName ? resolveDisplayName(actor, fallback).trim() : fallback
    names.push(resolved || fallback)
  }

  for (const key of receipts.keys()) {
    if (!presentTypingKeys.has(key)) {
      receipts.delete(key)
    }
  }

  const uniqueNames = normalizeTypistNames(names).sort((a, b) => a.localeCompare(b))
  return { names: uniqueNames, activePeerIds, activeActorKeys, nextExpiryMs }
}
