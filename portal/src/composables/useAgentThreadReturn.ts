import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { AGENT_THREAD_ORIGIN_QUERY, agentThreadReturnPath, parsePortalScope } from '@/portalkit/navigation'
import { useTenantStore } from '@/stores/tenant'

export function useAgentThreadReturn() {
  const route = useRoute()
  const tenant = useTenantStore()
  const { routePath, scopePath } = useScopedNavigation()
  return computed(() => {
    if (!/^\/(?:providers\/[^/]+\/|mcp\/)/.test(routePath.value)) return null
    const scope = parsePortalScope(route.path)
    if (!scope?.workspaceUUID || scope.orgUUID !== tenant.orgUUID || scope.workspaceUUID !== tenant.workspaceUUID) return null
    const path = agentThreadReturnPath(route.query[AGENT_THREAD_ORIGIN_QUERY])
    return path ? scopePath(path) : null
  })
}
