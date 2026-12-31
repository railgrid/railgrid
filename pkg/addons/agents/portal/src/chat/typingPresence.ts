// Typing indicator broadcast controller + 6s client-side remote expiry tracker
// for shared agent threads.

import {
  TYPING_EXPIRY_MS,
  getActiveTypists,
  parseTypingFocus,
  type TypingPeerLike,
  type TypingReceiptEntry,
} from '@portal/agentkit/typingIndicator'

export { TYPING_EXPIRY_MS, parseTypingFocus }

export const TYPING_DEBOUNCE_MS = 200
export const TYPING_REFRESH_MS = 3_500

export interface TypingFocusPayload {
  typing?: boolean
  /** Monotonic local timestamp so periodic refreshes bypass equality dedupe and keep remote 6s expiry alive. */
  at?: number
}

export interface TypingBroadcastOptions {
  isActive: () => boolean
  pushFocus: (focus: TypingFocusPayload | null) => void
  debounceMs?: number
  refreshMs?: number
  idleStopMs?: number
  now?: () => number
  setTimer?: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>
  clearTimer?: (id: ReturnType<typeof setTimeout>) => void
}

export interface TypingBroadcastController {
  onDraftChange(text: string): void
  clearNow(): void
  dispose(): void
}

export function createTypingBroadcastController(
  options: TypingBroadcastOptions,
): TypingBroadcastController {
  const debounceMs = options.debounceMs ?? TYPING_DEBOUNCE_MS
  const refreshMs = options.refreshMs ?? TYPING_REFRESH_MS
  const idleStopMs = options.idleStopMs ?? TYPING_EXPIRY_MS
  const now = options.now ?? (() => Date.now())
  const setTimer = options.setTimer ?? ((fn, ms) => setTimeout(fn, ms))
  const clearTimer = options.clearTimer ?? ((id) => clearTimeout(id))

  let debounceTimer: ReturnType<typeof setTimeout> | null = null
  let refreshTimer: ReturnType<typeof setTimeout> | null = null
  let typingActive = false
  let lastEditAt = 0
  let lastSentAt = 0
  let disposed = false

  function cancelDebounce(): void {
    if (debounceTimer !== null) {
      clearTimer(debounceTimer)
      debounceTimer = null
    }
  }

  function cancelRefresh(): void {
    if (refreshTimer !== null) {
      clearTimer(refreshTimer)
      refreshTimer = null
    }
  }

  function nextAt(): number {
    const current = now()
    lastSentAt = current > lastSentAt ? current : lastSentAt + 1
    return lastSentAt
  }

  function scheduleRefresh(): void {
    cancelRefresh()
    refreshTimer = setTimer(() => {
      refreshTimer = null
      if (disposed || !typingActive) return
      if (!options.isActive()) {
        clearNow()
        return
      }
      if (now() - lastEditAt >= idleStopMs) {
        clearNow()
        return
      }
      options.pushFocus({ typing: true, at: nextAt() })
      scheduleRefresh()
    }, refreshMs)
  }

  function emitTyping(): void {
    if (disposed) return
    if (!options.isActive()) {
      clearNow()
      return
    }
    typingActive = true
    options.pushFocus({ typing: true, at: nextAt() })
    scheduleRefresh()
  }

  function clearNow(): void {
    cancelDebounce()
    cancelRefresh()
    if (typingActive) {
      typingActive = false
      options.pushFocus(null)
    }
  }

  return {
    onDraftChange(text: string): void {
      if (disposed) return
      if (!options.isActive() || !text.trim()) {
        clearNow()
        return
      }
      lastEditAt = now()
      if (typingActive || debounceTimer !== null) {
        // Leading debounce already armed or typing already broadcast; keep the
        // refresh loop alive via updated lastEditAt.
        return
      }
      debounceTimer = setTimer(() => {
        debounceTimer = null
        emitTyping()
      }, debounceMs)
    },
    clearNow,
    dispose(): void {
      clearNow()
      disposed = true
    },
  }
}

export interface RemoteTypingTracker {
  compute(
    peers: readonly TypingPeerLike[],
    resolveDisplayName?: (actor: string, fallback: string) => string,
  ): { names: string[]; activePeerIds: Set<string>; activeActorKeys: Set<string>; nextExpiryMs: number | null }
  clear(): void
}

export function createRemoteTypingTracker(
  options: { now?: () => number; expiryMs?: number; getClockOffsetMs?: () => number } = {},
): RemoteTypingTracker {
  const now = options.now ?? (() => Date.now())
  const expiryMs = options.expiryMs ?? TYPING_EXPIRY_MS
  const getClockOffsetMs = options.getClockOffsetMs ?? (() => 0)
  const receipts = new Map<string, TypingReceiptEntry>()

  return {
    compute(peers, resolveDisplayName) {
      return getActiveTypists(peers, {
        nowMs: now(),
        receipts,
        resolveDisplayName,
        expiryMs,
        clockOffsetMs: getClockOffsetMs(),
      })
    },
    clear() {
      receipts.clear()
    },
  }
}
