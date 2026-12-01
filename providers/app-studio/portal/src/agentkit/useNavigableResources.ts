// CANONICAL SOURCE — provider-sdk/agentkit-vue. Run make sync-portalkit to distribute.

import { onScopeDispose, shallowRef } from 'vue'
import { createNavigableResourceDiscovery, type NavigableResourceEntry, type ResourceDiscoveryContext } from '../agentkit/resourceReferences'
import type { NavigableProviderEntry } from '../portalkit/navigation'

const retryDelays = [1_000, 3_000, 10_000]

export function useNavigableResources(
  context: () => ResourceDiscoveryContext | null | undefined,
  catalog?: () => readonly NavigableProviderEntry[],
) {
  const resources = shallowRef<NavigableResourceEntry[]>([])
  const discovery = createNavigableResourceDiscovery()
  let serial = 0
  let retryTimer: ReturnType<typeof setTimeout> | undefined

  async function refresh(attempt = 0): Promise<void> {
    const request = ++serial
    clearTimeout(retryTimer)
    const ctx = context()
    if (!ctx?.tenant || !ctx.fetch) {
      reset()
      return
    }
    const result = await discovery.read(ctx, catalog?.())
    if (request !== serial || !result) return
    resources.value = result.entries
    if (result.retryable && attempt < retryDelays.length) {
      retryTimer = setTimeout(() => { void refresh(attempt + 1) }, retryDelays[attempt])
    }
  }

  function reset(): void {
    serial++
    clearTimeout(retryTimer)
    discovery.reset()
    resources.value = []
  }

  onScopeDispose(reset)
  return { resources, refresh, reset }
}
