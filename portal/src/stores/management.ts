// Whether the signed-in caller is a platform manager. The account menu shows
// its Management entry from this, and the route guard admits /management on
// it, so the area never mounts for anyone else.
import { defineStore } from 'pinia'
import { ref, watch } from 'vue'
import { authFetch } from '@/auth/session'
import { MANAGEMENT_API } from '@/lib/constants'
import { useAuthStore } from './auth'

export const useManagementStore = defineStore('management', () => {
  // null = not asked yet for this identity; true/false once the hub answered.
  const isManager = ref<boolean | null>(null)
  const auth = useAuthStore()
  let identityRevision = 0
  let request: Promise<boolean> | null = null

  // Forget the answer synchronously on logout and account changes, before a
  // route or menu can reuse the previous identity's access.
  watch(() => JSON.stringify(auth.user), () => {
    identityRevision++
    request = null
    isManager.value = null
  }, { flush: 'sync' })

  // checkAccess asks the hub once per identity; concurrent callers share the
  // request. Only a 200 is a yes. It never throws, so a session that is not a
  // platform manager stays quiet.
  function checkAccess(): Promise<boolean> {
    if (isManager.value !== null) return Promise.resolve(isManager.value)
    if (request) return request
    const revision = identityRevision
    const probe: Promise<boolean> = (async () => {
      let ok = false
      try {
        ok = (await authFetch(`${MANAGEMENT_API}/access`)).status === 200
      } catch {
        ok = false
      }
      // An answer for an identity that has since changed says nothing about
      // the current one.
      if (revision !== identityRevision) return false
      isManager.value = ok
      request = null
      return ok
    })()
    request = probe
    return probe
  }

  return { isManager, checkAccess }
})
