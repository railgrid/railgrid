// useRead keeps one read of the workspace current while its page is shown:
// read on mount, and again whenever a collection it reads from changes, as a
// watch on the workspace tells it (@portal/portalkit/watch). A read that
// names no collection, and every read while its watch is failing, falls back
// to reading on a timer: every few seconds while something is still settling
// (a status the add-on has not written yet), slower otherwise. A read that
// fails keeps the last good value and says so.

import { onMounted, onUnmounted, ref, shallowRef, type Ref, type ShallowRef } from 'vue'
import { watchChanges } from '@portal/portalkit/watch'
import { errorMessage, watchSource, type WatchedKind } from './api'

const SETTLING_MS = 3000
const STABLE_MS = 15000

export interface Read<T> {
  value: ShallowRef<T | null>
  loaded: Ref<boolean>
  loading: Ref<boolean>
  error: Ref<string | null>
  reload: () => Promise<void>
}

export function useRead<T>(read: () => Promise<T>, settling: (value: T) => boolean = () => false, watching: WatchedKind[] = []): Read<T> {
  const value = shallowRef<T | null>(null)
  const loaded = ref(false)
  const loading = ref(false)
  const error = ref<string | null>(null)
  let timer: number | undefined
  let mounted = false
  let latest = 0
  let stopWatching: (() => void) | null = null
  // watched is true while a watch is telling this read about changes.
  let watched = false

  async function reload(): Promise<void> {
    const id = ++latest
    window.clearTimeout(timer)
    loading.value = true
    try {
      const next = await read()
      if (!mounted || id !== latest) return
      value.value = next
      loaded.value = true
      error.value = null
    } catch (e) {
      if (!mounted || id !== latest) return
      error.value = errorMessage(e)
    } finally {
      if (mounted && id === latest) {
        loading.value = false
        // Watched, only a read that failed is tried again on the timer.
        if (!watched || error.value !== null) {
          const soon = error.value !== null || (value.value !== null && settling(value.value))
          timer = window.setTimeout(() => void reload(), soon ? SETTLING_MS : STABLE_MS)
        }
      }
    }
  }

  onMounted(() => {
    mounted = true
    const source = watching.length ? watchSource(watching) : null
    if (source) {
      watched = true
      stopWatching = watchChanges(source.fetch, source.targets, () => void reload(), {
        onError: failing => {
          watched = !failing
          if (!mounted) return
          // A failing watch says nothing: read on the timer until it is back,
          // and once more then, for what it missed.
          if (failing) timer = window.setTimeout(() => void reload(), SETTLING_MS)
          else void reload()
        },
      })
    }
    void reload()
  })
  onUnmounted(() => {
    mounted = false
    window.clearTimeout(timer)
    stopWatching?.()
    stopWatching = null
  })
  return { value, loaded, loading, error, reload }
}
