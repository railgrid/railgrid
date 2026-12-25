// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import type { Component } from 'vue'

/** Neutral roles understood by the shared conversation presentation. */
export type AIMessageRole = 'user' | 'assistant'

/** Status values used by action rows. Providers may add an opaque value. */
export type AIActionStatus =
  | 'idle'
  | 'running'
  | 'waiting'
  | 'succeeded'
  | 'skipped'
  | 'failed'
  | 'rejected'
  | 'canceled'
  | 'retrying'
  | 'recovered'
  | 'stopping'
  | (string & {})

/** Provider-neutral action presentation data. Execution details stay in a slot. */
export interface AIActionView {
  id: string
  title: string
  status?: AIActionStatus
  statusLabel?: string
  target?: string
  outcome?: string
  busy?: boolean
  attention?: boolean
  error?: boolean
  canceled?: boolean
  expandable?: boolean
  expanded?: boolean
  detailsId?: string
}

/**
 * Provider-neutral workbench tab presentation. Providers retain ownership of
 * tab admission, selection, persistence, and drag/reorder state; this view
 * only describes the state needed by the shared tab strip.
 */
export type AIWorkbenchTabDropPlacement = 'before' | 'after'

export interface AIWorkbenchTabView {
  /** Stable provider-owned identity returned by tab events. */
  readonly id: string
  /** DOM id for the tab control. Keep this distinct from `id` when needed. */
  readonly controlId: string
  /** Panel controlled by the tab, or an empty string when the host handles it. */
  readonly controls: string
  readonly title: string
  readonly selected: boolean
  readonly tabindex: number
  readonly dataTabId?: string
  readonly active?: boolean
  readonly dragged?: boolean
  readonly dragOver?: boolean
  readonly dropPlacement?: AIWorkbenchTabDropPlacement
  readonly draggable?: boolean
  readonly disabled?: boolean
  readonly closeable?: boolean
}

/** Neutral card data for the workbench launcher. Filtering stays provider-owned. */
export interface AIWorkbenchLauncherItemView {
  readonly id: string
  readonly title: string
  readonly subtitle?: string
  readonly meta?: string
  readonly shortcut?: string
  readonly trailing?: 'chevron' | 'external' | 'none'
  readonly iconURL?: string
  readonly icon?: Component
  readonly iconClass?: string
  readonly iconTone?: 'default' | 'accent' | 'success' | 'warning' | 'danger' | 'muted'
  readonly badge?: string
  readonly badgeTone?: 'accent' | 'muted' | 'success' | 'warning' | 'danger'
  readonly badgeSrPrefix?: string
  readonly ariaLabel?: string
  /** Optional task group. Omit to retain the single suggested section (or ungrouped top list in palette variant). */
  readonly group?: string
  readonly groupBadge?: string | number
  readonly indent?: number
  /** Quiet disclosure row styling (e.g., "Show all N"). */
  readonly subtle?: boolean
}

/** Group metadata for project-grouped threads in the conversation rail. */
export interface AIConversationGroup {
  key: string
  label: string
  status?: string
  statusTone?: 'success' | 'warning' | 'neutral'
}

/** Search match metadata returned alongside a session listing query. */
export interface AIConversationSearchMatch {
  matchedIn: 'title' | 'content' | 'both' | (string & {})
  snippet?: string
  itemSeq?: number
  itemType?: string
}

/** One plain-text segment for XSS-safe search-term highlighting. */
export interface HighlightSegment {
  text: string
  match: boolean
}

/**
 * Splits text into plain and matched segments for safe `<mark>` rendering.
 * Uses alphanumeric prefix matching (mirroring Postgres `simple` FTS) when
 * query contains letters/numbers, or literal case-insensitive substring match
 * for punctuation-only queries.
 */
export function splitSearchHighlights(text: string, query: string): HighlightSegment[] {
  if (!text) return []
  const trimmed = query.trim()
  if (!trimmed) return [{ text, match: false }]

  const rawTokens = trimmed
    .toLocaleLowerCase()
    .split(/[^\p{L}\p{N}]+/u)
    .filter(Boolean)
  const tokens: string[] = []
  const seen = new Set<string>()
  for (const tok of rawTokens) {
    if (seen.has(tok)) continue
    seen.add(tok)
    tokens.push(tok)
    if (tokens.length >= 12) break
  }

  const spans: Array<[number, number]> = []
  if (tokens.length > 0) {
    const wordRe = /[\p{L}\p{N}]+/gu
    let m: RegExpExecArray | null
    while ((m = wordRe.exec(text)) !== null) {
      const word = m[0].toLocaleLowerCase()
      let bestLen = 0
      for (const tok of tokens) {
        if (word.startsWith(tok) && tok.length > bestLen) {
          bestLen = tok.length
        }
      }
      if (bestLen > 0) {
        // Guard against rare Unicode case-folding length changes by clamping to the word.
        const end = Math.min(m.index + m[0].length, m.index + bestLen)
        spans.push([m.index, end])
      }
    }
  } else {
    const lowerText = text.toLocaleLowerCase()
    const lowerQuery = trimmed.toLocaleLowerCase()
    let from = 0
    while (from <= lowerText.length - lowerQuery.length) {
      const idx = lowerText.indexOf(lowerQuery, from)
      if (idx === -1) break
      spans.push([idx, idx + lowerQuery.length])
      from = idx + Math.max(1, lowerQuery.length)
    }
  }

  if (!spans.length) return [{ text, match: false }]

  const segments: HighlightSegment[] = []
  let cursor = 0
  for (const [start, end] of spans) {
    if (start < cursor || end <= start) continue
    if (start > cursor) segments.push({ text: text.slice(cursor, start), match: false })
    segments.push({ text: text.slice(start, end), match: true })
    cursor = end
  }
  if (cursor < text.length) segments.push({ text: text.slice(cursor), match: false })
  return segments
}

/** Minimum identity used by the conversation rail. */
export interface AIConversationItem {
  id: string
  title?: string
  /** Optional plain-text excerpt shown beneath the title for content search matches. */
  snippet?: string
  /** A caller-supplied reason makes Rename unavailable for this item. */
  renameDisabledReason?: string
  status?: string
  createdAt?: string
  updatedAt?: string
  /** Optional project/group affinity for thread-first grouping. */
  groupKey?: string
  groupLabel?: string
  groupStatus?: string
  groupStatusTone?: 'success' | 'warning' | 'neutral'
}

export interface AIConversationRailCapabilities {
  create?: boolean
  rename?: boolean
  pin?: boolean
  unread?: boolean
  archive?: boolean
  /** Delete is deliberately separate from archive; callers own its confirmation. */
  delete?: boolean
}

/** Copy-neutral labels let a host preserve its established accessibility copy. */
export interface AIConversationRailLabels {
  heading?: string
  create?: string
  createDisabled?: string
  search?: string
  loading?: string
  list?: string
  unread?: string
  waitingQuestion?: string
  updating?: string
  pin?: string
  unpin?: string
  archive?: string
  pinned?: string
  threads?: string
  chats?: string
  byProject?: string
  createInGroup?: string
  pinMenu?: string
  unpinMenu?: string
  markRead?: string
  markUnread?: string
  archiveMenu?: string
  resize?: string
  empty?: string
  emptySearch?: string
  searching?: string
}

export type AIInterruptKind = 'approval' | 'follow-up'
export type AIInterruptStatus = 'pending' | 'busy' | 'resolved' | 'failed'
export type AIPrimaryActionState = 'send' | 'stop' | 'stopping'
