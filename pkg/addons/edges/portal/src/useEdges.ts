// Reading what the page shows, and reading it again: an edge's state moves
// without the page doing anything (an agent connects, a tunnel drops), so
// the page reads again whenever a watch on the edges says one changed
// (@portal/portalkit/watch). Without a watch, or while it is failing, it asks
// again every few seconds while it is visible.

import { onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, type Ref } from 'vue'
import { watchChanges, type WatchTarget } from '@portal/portalkit/watch'
import { isStale } from './api'
import type { EdgesContext } from './types'

// Something still settling (an agent about to connect) is asked about
// sooner than something that has.
const FAST_MS = 3_000
const STABLE_MS = 10_000

export interface Polled<T> {
  value: Ref<T | undefined>
  // loaded says value is an answer, not a blank.
  loaded: Ref<boolean>
  loading: Ref<boolean>
  // foreground says the read in flight is one the user asked for.
  foreground: Ref<boolean>
  error: Ref<string>
  refresh: () => Promise<void>
}

// settled says whether what was read is expected to stay as it is. watching
// is the collections read (api.ts edgeWatch).
export function usePolled<T>(
  read: () => Promise<T>,
  settled: (value: T) => boolean = () => true,
  watching?: () => { fetch: EdgesContext['fetch']; targets: WatchTarget[] },
): Polled<T> {
  const value = ref<T>() as Ref<T | undefined>
  const loaded = ref(false)
  const loading = ref(false)
  const foreground = ref(true)
  const error = ref('')
  let generation = 0
  let timer: ReturnType<typeof setTimeout> | undefined
  let active = false
  let stopWatching: (() => void) | null = null
  // watched is true while a watch is telling this read about changes.
  let watched = false

  function startWatching() {
    if (!watching || stopWatching) return
    const source = watching()
    watched = true
    stopWatching = watchChanges(source.fetch, source.targets, () => { if (active) void run(false) }, {
      onError: failing => {
        watched = !failing
        if (!active) return
        // Failing, read on the timer; back, read once for what it missed.
        if (failing) schedule()
        else void run(false)
      },
    })
  }

  async function run(asked: boolean) {
    const revision = ++generation
    loading.value = true
    foreground.value = asked
    try {
      const next = await read()
      if (revision !== generation) return
      value.value = next
      loaded.value = true
      error.value = ''
    } catch (e) {
      if (revision !== generation || isStale(e)) return
      error.value = e instanceof Error ? e.message : 'The request failed.'
    } finally {
      if (revision === generation) {
        loading.value = false
        schedule()
      }
    }
  }

  function schedule() {
    clearTimeout(timer)
    // Watched, only a read that failed is tried again on the timer.
    if (!active || (watched && !error.value)) return
    const quiet = loaded.value && !error.value && value.value !== undefined && settled(value.value)
    timer = setTimeout(() => {
      if (document.visibilityState === 'visible') void run(false)
      else schedule()
    }, quiet ? STABLE_MS : FAST_MS)
  }

  function stop() {
    active = false
    generation++
    clearTimeout(timer)
    loading.value = false
    stopWatching?.()
    stopWatching = null
    watched = false
  }

  onMounted(() => {
    active = true
    startWatching()
    void run(true)
  })
  // Kept alive behind another page, it stops asking; back in front, it asks
  // at once and keeps what it showed meanwhile.
  onDeactivated(stop)
  onActivated(() => {
    if (active) return
    active = true
    startWatching()
    void run(!loaded.value)
  })
  onBeforeUnmount(stop)

  return { value, loaded, loading, foreground, error, refresh: () => run(true) }
}
