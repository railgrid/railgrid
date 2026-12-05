// useRead keeps one read of the workspace current while its page is shown:
// read on mount, again every few seconds while something is still settling
// (a status the add-on has not written yet), slower otherwise. A read that
// fails keeps the last good value and says so.

import { onMounted, onUnmounted, ref, shallowRef, type Ref, type ShallowRef } from 'vue'
import { errorMessage } from './api'

const SETTLING_MS = 3000
const STABLE_MS = 15000

export interface Read<T> {
  value: ShallowRef<T | null>
  loaded: Ref<boolean>
  loading: Ref<boolean>
  error: Ref<string | null>
  reload: () => Promise<void>
}

export function useRead<T>(read: () => Promise<T>, settling: (value: T) => boolean = () => false): Read<T> {
  const value = shallowRef<T | null>(null)
  const loaded = ref(false)
  const loading = ref(false)
  const error = ref<string | null>(null)
  let timer: number | undefined
  let mounted = false
  let latest = 0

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
        const soon = error.value !== null || (value.value !== null && settling(value.value))
        timer = window.setTimeout(() => void reload(), soon ? SETTLING_MS : STABLE_MS)
      }
    }
  }

  onMounted(() => {
    mounted = true
    void reload()
  })
  onUnmounted(() => {
    mounted = false
    window.clearTimeout(timer)
  })
  return { value, loaded, loading, error, reload }
}
