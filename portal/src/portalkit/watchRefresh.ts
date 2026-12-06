// createWatchedRefreshTimer is refresh.ts's AdaptiveRefreshTimer driven by a
// watch (watch.ts) instead of a clock: the same schedule / cancel / stop, so a
// page that polled with createAdaptiveRefreshTimer swaps one call.
//
//   schedule()  makes sure the watch is open. While it is healthy no timer
//               runs; a change to any watched collection calls read. A
//               failing watch, or a read that failed (options.failed), falls
//               back to the adaptive timer until the watch is well again,
//               and then reads once for what it missed.
//   cancel()    closes the watch and the timer (the page went out of view);
//               the next schedule() opens it again.
//   stop()      closes both for good.

import type { ProviderFetch } from './kube'
import { createAdaptiveRefreshTimer, type AdaptiveRefreshTimer } from './refresh'
import { watchChanges, type WatchTarget } from './watch'

export interface WatchedRefreshSource {
  fetch: ProviderFetch
  targets: WatchTarget[]
}

export interface WatchedRefreshOptions {
  // failed says the last read failed: retried on the timer even while the
  // watch is healthy, since nothing may change to set it off.
  failed?: () => boolean
  debounceMs?: number
}

export function createWatchedRefreshTimer(
  read: () => void,
  cadence: () => number,
  watching: () => WatchedRefreshSource | null,
  options: WatchedRefreshOptions = {},
): AdaptiveRefreshTimer {
  const fallback = createAdaptiveRefreshTimer(read, cadence)
  let stopWatch: (() => void) | null = null
  let healthy = false
  let stopped = false

  function open() {
    if (stopWatch || stopped) return
    const source = watching()
    if (!source || !source.targets.length) return
    healthy = true
    stopWatch = watchChanges(source.fetch, source.targets, () => {
      if (!stopped && stopWatch) read()
    }, {
      debounceMs: options.debounceMs,
      onError: failing => {
        if (stopped || !stopWatch) return
        healthy = !failing
        if (failing) {
          fallback.schedule()
          return
        }
        fallback.cancel()
        read()
      },
    })
  }

  function close() {
    stopWatch?.()
    stopWatch = null
    healthy = false
  }

  return {
    schedule() {
      if (stopped) return
      open()
      if (!healthy || options.failed?.()) fallback.schedule()
      else fallback.cancel()
    },
    cancel() {
      fallback.cancel()
      close()
    },
    stop() {
      stopped = true
      fallback.stop()
      close()
    },
  }
}
