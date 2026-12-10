// What every page shares with the shell: the store, the API client, the
// route and the authority epoch (which changes when the workspace or the
// signed-in user does), as v1's runtime provided them.

import {
  computed,
  inject,
  onBeforeUnmount,
  onMounted,
  provide,
  type InjectionKey,
  type Ref,
  type ShallowRef,
} from 'vue'
import type { ApiClient } from '../api'
import { pathFor, type Route } from '../routes'
import type { AppStore } from '../store'
import type { RailgridContext } from '../types'

export interface AgentsRuntime {
  domPrefix?: string
  store: ShallowRef<AppStore>
  api: ShallowRef<ApiClient>
  ctx: ShallowRef<RailgridContext | null>
  route: Ref<Route>
  authorityEpoch: Ref<number>
  host: Ref<HTMLElement | null>
}

const AGENTS_RUNTIME: InjectionKey<AgentsRuntime> = Symbol('agents-runtime')

export function provideAgentsRuntime(runtime: AgentsRuntime): void {
  provide(AGENTS_RUNTIME, runtime)
}

export function useAgentsRuntime(): AgentsRuntime | null {
  return inject(AGENTS_RUNTIME, null)
}

// v1's store was an EventTarget and pages read a revision to re-render on its
// changes. The v2 store is reactive, so the revision is only the store's
// identity; reading it keeps ported views' dependencies explicit.
export function useStoreRevision(getStore: () => AppStore): Ref<number> {
  let n = 0
  let last: AppStore | null = null
  return computed(() => {
    const store = getStore()
    if (store !== last) {
      last = store
      n += 1
    }
    return n
  }) as unknown as Ref<number>
}

// Scope DOM ids to their owning surface.
export function useAgentDOMID(): (id: string) => string {
  const prefix = useAgentsRuntime()?.domPrefix || ''
  return id => `${prefix}${id}`
}

export interface AuthoritySnapshot {
  readonly store: AppStore
  readonly api: ApiClient
  readonly epoch: number
  readonly routeKey: string
}

// Confirmations and multi-step writes may resolve after the page that opened
// them is gone, or after the workspace changed: a continuation checks that
// what it captured is still current before it writes or shows anything.
export function useAuthorityGuard(
  getStore: () => AppStore,
  getApi: () => ApiClient,
): {
  captureAuthority: () => AuthoritySnapshot
  authorityIsCurrent: (snapshot: AuthoritySnapshot, options?: { ignoreRoute?: boolean }) => boolean
} {
  const runtime = useAgentsRuntime()
  let mounted = false
  onMounted(() => { mounted = true })
  onBeforeUnmount(() => { mounted = false })

  const captureAuthority = (): AuthoritySnapshot => ({
    store: getStore(),
    api: getApi(),
    epoch: runtime?.authorityEpoch.value ?? 0,
    routeKey: runtime ? pathFor(runtime.route.value) : '',
  })

  const authorityIsCurrent = (snapshot: AuthoritySnapshot, options?: { ignoreRoute?: boolean }): boolean => {
    if (!mounted || getStore() !== snapshot.store || getApi() !== snapshot.api) return false
    if (!runtime) return true
    return (
      runtime.store.value === snapshot.store &&
      runtime.api.value === snapshot.api &&
      runtime.authorityEpoch.value === snapshot.epoch &&
      (options?.ignoreRoute || pathFor(runtime.route.value) === snapshot.routeKey)
    )
  }

  return { captureAuthority, authorityIsCurrent }
}
