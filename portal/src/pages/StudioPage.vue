<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ensureWorkspaceAgent, syncWorkspaceAssistantModel } from '@/addons/studioAgentBootstrap'
import AppLayout from '@/components/AppLayout.vue'
import StudioAddonSurface from '@/components/StudioAddonSurface.vue'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { useAddonsStore } from '@/stores/addons'
import { useAgentsOverlayStore } from '@/stores/agentsOverlay'
import { useTenantStore } from '@/stores/tenant'

const route = useRoute()
const router = useRouter()
const addons = useAddonsStore()
const overlay = useAgentsOverlayStore()
const tenant = useTenantStore()
const { scopePath } = useScopedNavigation()

const fullBleed = ref(false)
const bootstrappedCluster = ref('')

const cluster = computed(() => tenant.activeWorkspace?.clusterName ?? '')
const scope = computed(() => (tenant.orgUUID && tenant.workspaceUUID ? `${tenant.orgUUID}:${tenant.workspaceUUID}` : ''))

const rawSubPath = computed(() => {
  const raw = route.params.section
  const list = Array.isArray(raw) ? raw : raw ? [raw] : []
  return list
    .map(seg => {
      try {
        return decodeURIComponent(seg)
      } catch {
        return seg
      }
    })
    .filter(Boolean)
    .join('/')
})

const defaultAgentName = computed(() => {
  const chosen = overlay.agent
  if (chosen && overlay.agents.some(a => a.name === chosen)) return chosen
  return overlay.agents.find(a => a.name === 'workspace-assistant')?.name || overlay.agents[0]?.name || 'workspace-assistant'
})

// Zero wrapper chrome: clicking Studio (/studio) opens the consolidated provider
// landing page (Agents | Projects | Activity | Channels | Webhooks), while Home
// composer submissions route directly to agents/<defaultAgent>/chat.
const subPath = computed(() => rawSubPath.value)

watch(
  [cluster, scope, () => addons.loaded],
  async ([currentCluster, currentScope, loaded]) => {
    if (!loaded || !currentCluster || !currentScope || bootstrappedCluster.value === currentScope) return
    bootstrappedCluster.value = currentScope
    try {
      await overlay.loadAgents()
      await ensureWorkspaceAgent(currentCluster, overlay.agents, defaultAgentName.value)
      await syncWorkspaceAssistantModel(currentCluster)
      void overlay.loadAgents()
    } catch {
      // Underlying agent surface still mounts and surfaces readiness guidance cleanly.
    }
  },
  { immediate: true },
)

function handleSurfaceNavigate(nextSubPath: string, replace: boolean): void {
  const clean = nextSubPath.replace(/^\/+/, '')
  const target = scopePath(clean ? `/studio/${clean}` : '/studio')
  void (replace ? router.replace(target) : router.push(target))
}
</script>

<template>
  <AppLayout :full-bleed="fullBleed">
    <StudioAddonSurface
      addon-name="agents"
      :sub-path="subPath"
      @navigate="handleSurfaceNavigate"
      @full-bleed="fullBleed = $event"
    />
  </AppLayout>
</template>
