// Vue on top of watch.ts: a live collection as refs, and a "read again when
// it changes" hook for pages that keep their own loading. Both follow their
// source (a getter): a new fetch or target closes the old stream and opens
// the new one, and leaving the component's scope closes it.

import { onScopeDispose, ref, shallowRef, watch, type Ref, type ShallowRef } from 'vue'
import type { KubeObject, ProviderFetch } from './kube'
import { watchChanges, watchCollection, watchKey, type WatchChangesOptions, type WatchPhase, type WatchTarget } from './watch'

export interface WatchSource {
  fetch: ProviderFetch
  target: WatchTarget
}

export interface WatchedCollection<T extends KubeObject> {
  // items is the collection as the stream has it, a new array per change.
  items: ShallowRef<T[]>
  // synced turns true at the first list and stays true across reconnects.
  synced: Ref<boolean>
  // error is the failure the stream is retrying past, '' when there is none.
  error: Ref<string>
  phase: Ref<WatchPhase>
}

function sameSource(a: WatchSource | null, b: WatchSource | null): boolean {
  if (!a || !b) return a === b
  return a.fetch === b.fetch && watchKey(a.target) === watchKey(b.target)
}

// useWatchedCollection keeps items current with source's collection. A null
// source closes the stream and empties the collection.
export function useWatchedCollection<T extends KubeObject = KubeObject>(source: () => WatchSource | null): WatchedCollection<T> {
  const items = shallowRef<T[]>([])
  const synced = ref(false)
  const error = ref('')
  const phase = ref<WatchPhase>('connecting')
  let current: WatchSource | null = null
  let stop: (() => void) | null = null

  function follow(next: WatchSource | null) {
    if (sameSource(current, next)) return
    stop?.()
    stop = null
    current = next
    items.value = []
    synced.value = false
    error.value = ''
    phase.value = 'connecting'
    if (!next) return
    stop = watchCollection<T>(next.fetch, next.target, {
      onSync: list => { items.value = list; synced.value = true },
      onEvent: (_event, list) => { items.value = list },
      onError: failure => { error.value = failure?.message ?? '' },
      onPhase: value => { phase.value = value },
    })
  }

  watch(source, follow, { immediate: true })
  onScopeDispose(() => follow(null))
  return { items, synced, error, phase }
}

// useWatchRefresh calls onChange (debounced) whenever any of source's
// collections changes after its first list: the page's own read, run again
// by a change instead of by a timer.
export function useWatchRefresh(source: () => { fetch: ProviderFetch; targets: WatchTarget[] } | null, onChange: () => void, options: WatchChangesOptions = {}): void {
  let key = ''
  let fetch: ProviderFetch | null = null
  let stop: (() => void) | null = null
  watch(source, next => {
    const nextKey = next ? JSON.stringify(next.targets.map(watchKey)) : ''
    if (next && nextKey === key && next.fetch === fetch && stop) return
    stop?.()
    stop = null
    key = nextKey
    fetch = next?.fetch ?? null
    if (next && next.targets.length) stop = watchChanges(next.fetch, next.targets, onChange, options)
  }, { immediate: true })
  onScopeDispose(() => { stop?.(); stop = null })
}
