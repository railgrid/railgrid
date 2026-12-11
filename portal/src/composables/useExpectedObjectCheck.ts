import { computed, shallowRef, watch, type Ref } from 'vue'
import { useRoute } from 'vue-router'
import { resourceRouteCatalog } from '@/addons/addonResourceRoutes'
import { expectedObjectForAddonPage, expectedObjectNotice } from '@/addons/expectedObject'
import { EXPECTED_UID_QUERY } from '@/agentkit/resourceCitations'
import { authFetch } from '@/auth/session'
import { checkObjectIdentity, createKubeClient, type ObjectIdentityState } from '@/portalkit/kube'
import { parsePortalScope } from '@/portalkit/navigation'
import { useAddonsStore } from '@/stores/addons'
import { useTenantStore } from '@/stores/tenant'

/**
 * Host-owned check that the object an add-on page opened to show still
 * matches `?expectedUID=`. Runs as the signed-in user via `authFetch`, so an
 * add-on bundle cannot suppress or spoof the result.
 */
export function useExpectedObjectCheck(enabled: Ref<boolean> = computed(() => true)) {
  const route = useRoute()
  const tenant = useTenantStore()
  const addons = useAddonsStore()

  const addonName = computed(() => (route.name === 'addon' ? String(route.params.addon ?? '') : ''))
  const subPath = computed(() => {
    const rest = route.params.subPath
    return (Array.isArray(rest) ? rest : rest ? [rest] : []).join('/')
  })
  const cluster = computed(() => tenant.activeWorkspace?.clusterName ?? '')

  const expected = computed(() => {
    if (!enabled.value || route.name !== 'addon') return null
    const scope = parsePortalScope(route.path)
    if (!scope?.workspaceUUID || scope.orgUUID !== tenant.orgUUID || scope.workspaceUUID !== tenant.workspaceUUID) return null
    if (!addons.loaded || addons.scope !== `${tenant.orgUUID}:${tenant.workspaceUUID}`) return null
    return expectedObjectForAddonPage(addonName.value, subPath.value, route.query[EXPECTED_UID_QUERY], resourceRouteCatalog(addons.withPages))
  })

  const result = shallowRef<{ key: string; cluster: string; state: ObjectIdentityState } | null>(null)
  let serial = 0

  watch(
    () => {
      const object = expected.value
      return object && cluster.value ? JSON.stringify([object.key, cluster.value]) : ''
    },
    async key => {
      const request = ++serial
      const object = expected.value
      const targetCluster = cluster.value
      if (!key || !object || !targetCluster) {
        result.value = null
        return
      }
      if (result.value?.key === object.key && result.value.cluster === targetCluster) return
      result.value = null
      const client = createKubeClient({
        fetch: (input, init) => authFetch(String(input), init ?? {}),
        cluster: targetCluster,
      })
      const state = await checkObjectIdentity(
        client,
        { group: object.group, version: object.version, resource: object.resource },
        object.name,
        object.uid,
      )
      if (request === serial) result.value = { key: object.key, cluster: targetCluster, state }
    },
    { immediate: true },
  )

  return computed(() => {
    const object = expected.value
    const checked = result.value
    if (!object || !checked || checked.key !== object.key || checked.cluster !== cluster.value) return null
    return expectedObjectNotice(object, checked.state)
  })
}
