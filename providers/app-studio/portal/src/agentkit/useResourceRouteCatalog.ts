// CANONICAL SOURCE — provider-sdk/agentkit-vue. Run make sync-portalkit to distribute.

import { onScopeDispose, shallowRef, watch } from 'vue'
import { fetchResourceRouteCatalog, type ResourceCitationContext } from '../agentkit/resourceCitations'
import type { NavigableProviderEntry } from '../portalkit/navigation'

const retryDelays = [1_000, 3_000, 10_000]

/**
 * The provider routes resource citations resolve against, read once per
 * workspace scope. It lists providers, never resources: the cost does not grow
 * with what the workspace holds or how long a conversation stays open.
 */
export function useResourceRouteCatalog(context: () => ResourceCitationContext | null | undefined) {
  const providers = shallowRef<readonly NavigableProviderEntry[]>([])
  let serial = 0
  let loadedKey = ''
  let retry: ReturnType<typeof setTimeout> | undefined

  function scopeKey(ctx: ResourceCitationContext | null | undefined): string {
    return ctx?.tenant && ctx.fetch ? JSON.stringify([ctx.tenant, ctx.orgUUID ?? '', ctx.workspaceUUID ?? '']) : ''
  }

  async function load(attempt = 0): Promise<void> {
    clearTimeout(retry)
    const ctx = context()
    const key = scopeKey(ctx)
    if (!key || !ctx) return
    if (key !== loadedKey) providers.value = []
    const request = ++serial
    try {
      const next = await fetchResourceRouteCatalog(ctx)
      if (request !== serial) return
      providers.value = next
      loadedKey = key
    } catch {
      if (request !== serial || attempt >= retryDelays.length) return
      retry = setTimeout(() => { void load(attempt + 1) }, retryDelays[attempt])
    }
  }

  watch(() => scopeKey(context()), key => {
    if (key && key !== loadedKey) void load()
  }, { immediate: true })

  onScopeDispose(() => {
    serial++
    clearTimeout(retry)
  })
  return { providers, refresh: () => load() }
}
