// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// followSession keeps a ChatState in step with a session's journal: it reads
// the `events` stream from the state's last sequence, folds every event in,
// and when the stream drops (a proxy timeout, a replica going away, the
// laptop sleeping) opens it again after the last sequence it saw, so nothing
// is missed and nothing is applied twice.

import type { SessionEvent } from './types'
import { applyEvent, type ChatState } from './reducer'

export type FollowStatus = 'connecting' | 'live' | 'reconnecting' | 'closed'

export interface FollowOptions {
  state: ChatState
  // open streams the journal after a sequence; it is api.events bound to the
  // agent and session.
  open: (afterSequence: number, signal: AbortSignal, onOpen: () => void) => AsyncIterable<SessionEvent>
  onChange: (state: ChatState) => void
  onStatus?: (status: FollowStatus, error?: unknown) => void
  // fatal reports an error that reconnecting will not fix (the session is
  // gone or not the viewer's): the loop stops.
  fatal?: (error: unknown) => boolean
  // delays between attempts, in ms; the last repeats.
  backoff?: number[]
  sleep?: (ms: number, signal: AbortSignal) => Promise<void>
}

const DEFAULT_BACKOFF = [250, 1000, 2000, 5000, 10000]

function defaultSleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise(resolve => {
    if (signal.aborted) return resolve()
    const timer = setTimeout(done, ms)
    function done() {
      clearTimeout(timer)
      signal.removeEventListener('abort', done)
      resolve()
    }
    signal.addEventListener('abort', done, { once: true })
  })
}

// Coalesce burst events at ~60Hz with setTimeout rather than requestAnimationFrame
// so background tabs keep flushing terminal events and status transitions.
function scheduleFrame(fn: () => void): () => void {
  const id = setTimeout(fn, 16)
  return () => clearTimeout(id)
}

export interface LoadRetryOptions<T> {
  load: (signal: AbortSignal) => Promise<T>
  onStatus?: (status: FollowStatus, error?: unknown) => void
  fatal?: (error: unknown) => boolean
  backoff?: number[]
  sleep?: (ms: number, signal: AbortSignal) => Promise<void>
}

// loadWithRetry retries transient snapshot/initial fetch failures with the same
// backoff and fatal predicate as followSession, stopping immediately on abort
// or fatal errors (400/403/404).
export async function loadWithRetry<T>(opts: LoadRetryOptions<T>, signal: AbortSignal): Promise<T> {
  const backoff = opts.backoff?.length ? opts.backoff : DEFAULT_BACKOFF
  const sleep = opts.sleep ?? defaultSleep
  let attempt = 0
  opts.onStatus?.('connecting')
  while (!signal.aborted) {
    try {
      return await opts.load(signal)
    } catch (error) {
      if (signal.aborted) throw error
      if (opts.fatal?.(error)) {
        opts.onStatus?.('closed', error)
        throw error
      }
      opts.onStatus?.('reconnecting', error)
      await sleep(backoff[Math.min(attempt, backoff.length - 1)], signal)
      attempt++
    }
  }
  throw signal.reason ?? new Error('aborted')
}

// followSession runs until signal aborts or a fatal error.
export async function followSession(opts: FollowOptions, signal: AbortSignal): Promise<void> {
  const backoff = opts.backoff?.length ? opts.backoff : DEFAULT_BACKOFF
  const sleep = opts.sleep ?? defaultSleep
  let attempt = 0
  let dirty = false
  let cancelScheduled: (() => void) | null = null
  const flush = () => {
    if (cancelScheduled) {
      cancelScheduled()
      cancelScheduled = null
    }
    if (!dirty || signal.aborted) return
    dirty = false
    opts.onChange(opts.state)
  }
  const scheduleNotify = () => {
    dirty = true
    if (cancelScheduled) return
    cancelScheduled = scheduleFrame(() => {
      cancelScheduled = null
      flush()
    })
  }
  opts.onStatus?.('connecting')
  try {
    while (!signal.aborted) {
      try {
        const onOpen = () => {
          attempt = 0
          opts.onStatus?.('live')
        }
        for await (const event of opts.open(opts.state.lastSeq, signal, onOpen)) {
          const before = opts.state.version
          applyEvent(opts.state, event)
          if (opts.state.version !== before) scheduleNotify()
        }
        flush()
        if (signal.aborted) break
        // The server ended the stream: open it again at once the first time.
        opts.onStatus?.('reconnecting')
      } catch (error) {
        flush()
        if (signal.aborted) break
        if (opts.fatal?.(error)) {
          opts.onStatus?.('closed', error)
          return
        }
        opts.onStatus?.('reconnecting', error)
      }
      await sleep(backoff[Math.min(attempt, backoff.length - 1)], signal)
      attempt++
    }
    opts.onStatus?.('closed')
  } finally {
    if (cancelScheduled) {
      cancelScheduled()
      cancelScheduled = null
    }
    dirty = false
  }
}
