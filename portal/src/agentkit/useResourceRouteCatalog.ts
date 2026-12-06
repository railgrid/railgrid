// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import { computed, type ComputedRef } from 'vue'
import type { AddonResourceRoutes } from '../addons/addonResourceRoutes'
import type { ResourceCitationContext } from './resourceCitations'

/**
 * The add-on routes resource citations resolve against: the catalog the host
 * already holds, handed over in the add-on's context. It lists add-ons, never
 * resources, and costs no request: the cost does not grow with what the
 * workspace holds or how long a conversation stays open. An older host
 * without resourceRoutes gives none, and citations render as plain names.
 */
export function useResourceRouteCatalog(context: () => ResourceCitationContext | null | undefined): ComputedRef<readonly AddonResourceRoutes[]> {
  return computed(() => {
    const ctx = context()
    try {
      return ctx?.resourceRoutes?.() ?? []
    } catch {
      return []
    }
  })
}
