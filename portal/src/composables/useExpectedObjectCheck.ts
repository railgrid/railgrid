import { computed, shallowRef, watch } from 'vue'
import { useRoute } from 'vue-router'
import { authFetch } from '@/auth/session'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { checkObjectIdentity, createKubeClient, type ObjectIdentityState } from '@/portalkit/kube'
import { EXPECTED_UID_QUERY, parsePortalScope } from '@/portalkit/navigation'
import { expectedObjectForPage, expectedObjectNotice } from '@/providers/resourceNavigation'
import { useAuthStore } from '@/stores/auth'
import { useProvidersStore } from '@/stores/providers'
import { useTenantStore } from '@/stores/tenant'

/**
 * Check, once per page view, that the object a page shows is the one its URL
 * says it was opened for (`?expectedUID=`, set by resource citations). The
 * host owns this so it covers every provider page and every way the page was
 * opened: a click, a new tab, a copied link or a bookmark. A provider cannot
 * claim or suppress the result.
 *
 * Returns the notice to show, or null while checking, when the object is the
 * expected one, or when the read fails for a reason that proves nothing.
 */
export function useExpectedObjectCheck() {
  const route = useRoute()
  const auth = useAuthStore()
  const tenant = useTenantStore()
  const providers = useProvidersStore()
  const { routePath } = useScopedNavigation()

  const expected = computed(() => {
    const scope = parsePortalScope(route.path)
    if (!scope?.workspaceUUID || scope.orgUUID !== tenant.orgUUID || scope.workspaceUUID !== tenant.workspaceUUID) return null
    return expectedObjectForPage(routePath.value, route.query[EXPECTED_UID_QUERY], providers)
  })

  const result = shallowRef<{ key: string; cluster: string; state: ObjectIdentityState } | null>(null)
  let serial = 0

  watch(() => {
    const object = expected.value
    return object && auth.clusterName ? JSON.stringify([object.key, auth.clusterName]) : ''
  }, async (key) => {
    const request = ++serial
    const object = expected.value
    const cluster = auth.clusterName
    if (!key || !object || !cluster) {
      result.value = null
      return
    }
    if (result.value?.key === object.key && result.value.cluster === cluster) return
    result.value = null
    const client = createKubeClient({
      fetch: (input, init) => authFetch(String(input), init ?? {}),
      cluster,
    })
    const state = await checkObjectIdentity(
      client,
      { group: object.group, version: object.version, resource: object.resource },
      object.name,
      object.uid,
    )
    if (request === serial) result.value = { key: object.key, cluster, state }
  }, { immediate: true })

  return computed(() => {
    const object = expected.value
    const checked = result.value
    if (!object || !checked || checked.key !== object.key || checked.cluster !== auth.clusterName) return null
    return expectedObjectNotice(object, checked.state)
  })
}
