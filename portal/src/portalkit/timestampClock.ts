import { onBeforeUnmount, onMounted, readonly, ref, watch, type Ref } from 'vue'

const CLOCK_INTERVAL_MS = 1_000
const now = ref(Date.now())
const readonlyNow: Readonly<Ref<number>> = readonly(now)

let subscribers = 0
let intervalHandle: ReturnType<typeof setInterval> | undefined

function refresh(): void {
  now.value = Date.now()
}

function start(): void {
  if (intervalHandle !== undefined || typeof globalThis.setInterval !== 'function') return
  intervalHandle = globalThis.setInterval(refresh, CLOCK_INTERVAL_MS)
}

function stop(): void {
  if (intervalHandle === undefined) return
  globalThis.clearInterval(intervalHandle)
  intervalHandle = undefined
}

/**
 * Return the shared wall clock used by mounted timestamp components. Importing
 * or rendering during SSR starts no timer; Vue mount hooks own its lifecycle.
 */
export function useReactiveTimestampNow(enabled: () => boolean = () => true): Readonly<Ref<number>> {
  let subscribed = false

  function setSubscribed(active: boolean): void {
    if (subscribed === active) return
    subscribed = active
    if (active) {
      subscribers += 1
      refresh()
      if (subscribers === 1) start()
    } else {
      subscribers -= 1
      if (subscribers === 0) stop()
    }
  }

  onMounted(() => { watch(enabled, setSubscribed, { immediate: true }) })
  onBeforeUnmount(() => setSubscribed(false))

  return readonlyNow
}
