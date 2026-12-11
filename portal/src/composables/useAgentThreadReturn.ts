import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { AGENT_THREAD_ORIGIN_QUERY, agentThreadReturnPath, parsePortalScope } from '@/portalkit/navigation'
import { useTenantStore } from '@/stores/tenant'

/**
 * Validated return path back to the agent thread message that opened the
 * current add-on page (`?fromThread=`). Scoped to the active workspace.
 */
export function useAgentThreadReturn() {
  const route = useRoute()
  const tenant = useTenantStore()
  const { scopePath } = useScopedNavigation()
  return computed(() => {
    if (route.name !== 'addon') return null
    const scope = parsePortalScope(route.path)
    if (!scope?.workspaceUUID || scope.orgUUID !== tenant.orgUUID || scope.workspaceUUID !== tenant.workspaceUUID) return null
    const path = agentThreadReturnPath(route.query[AGENT_THREAD_ORIGIN_QUERY])
    if (!path) return null
    const addon = String(route.params.addon ?? '')
    const rest = route.params.subPath
    const subPath = (Array.isArray(rest) ? rest : rest ? [rest] : []).join('/')
    // Don't offer "Back to agent thread" when already on an agents thread/chat route.
    if (addon === 'agents' && /^(?:threads(?:\/|$)|agents\/[^/]+\/chat(?:\/|$))/.test(subPath)) return null
    return scopePath(path)
  })
}
