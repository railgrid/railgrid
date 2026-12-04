// Reading what the page shows, and reading it again: an edge's state moves
// without the page doing anything (an agent connects, a tunnel drops), so
// the page asks again every few seconds while it is visible.

import { onBeforeUnmount, onMounted, ref, type Ref } from 'vue'
import { isStale } from './api'

const REFRESH_MS = 5_000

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

export function usePolled<T>(read: () => Promise<T>): Polled<T> {
  const value = ref<T>() as Ref<T | undefined>
  const loaded = ref(false)
  const loading = ref(false)
  const foreground = ref(true)
  const error = ref('')
  let generation = 0
  let timer: ReturnType<typeof setInterval> | undefined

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
      if (revision === generation) loading.value = false
    }
  }

  onMounted(() => {
    void run(true)
    timer = setInterval(() => {
      if (document.visibilityState === 'visible' && !loading.value) void run(false)
    }, REFRESH_MS)
  })
  onBeforeUnmount(() => {
    generation++
    clearInterval(timer)
  })

  return { value, loaded, loading, foreground, error, refresh: () => run(true) }
}
