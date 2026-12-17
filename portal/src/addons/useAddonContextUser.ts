// Shared user-identity projection for host surfaces that construct AddonContext
// (AddonPage.vue and AgentsOverlay.vue). Keeps self-identity loading, email
// fallback/trimming, and optional displayName consistent across both hosts.
import { computed, watch, type ComputedRef } from 'vue'
import type { AddonContext } from './addonContext'

export interface AddonContextAuthSource {
  isAuthenticated?: boolean
  token?: string | null
  user?: { userId: string; email?: string | null } | null
  self?: { email?: string | null; displayName?: string | null } | null
  fetchSelf?: () => Promise<void> | void
}

export function useAddonContextUser(auth: AddonContextAuthSource): ComputedRef<AddonContext['user']> {
  watch([() => auth.isAuthenticated, () => auth.token] as const, ([authed, token]) => {
    if (authed || Boolean(token)) void auth.fetchSelf?.()
  }, { immediate: true })
  return computed<AddonContext['user']>(() => {
    if (!auth.user) return null
    const displayName = auth.self?.displayName?.trim()
    const email = auth.user.email?.trim() || auth.self?.email?.trim() || ''
    return {
      id: auth.user.userId,
      email,
      ...(displayName ? { displayName } : {}),
    }
  })
}
