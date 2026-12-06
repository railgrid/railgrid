<script setup lang="ts">
import { computed } from 'vue'
import { Building2, Settings } from 'lucide-vue-next'
import AddonContract from '@/components/AddonContract.vue'
import AppLayout from '@/components/AppLayout.vue'
import DashboardAgentComposer from '@/components/DashboardAgentComposer.vue'
import DashboardUsageTile from '@/components/DashboardUsageTile.vue'
import WorkspaceControlHeader from '@/components/WorkspaceControlHeader.vue'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { useTenantStore } from '@/stores/tenant'

const tenant = useTenantStore()
const { scopePath } = useScopedNavigation()

const workspace = computed(() => tenant.activeWorkspace)
const isAddon = computed(() => workspace.value?.type === 'Addon')
// Display names only: the raw IDs live in Workspace and Organization settings.
const workspaceName = computed(() => workspace.value?.displayName?.trim() || (isAddon.value ? 'Add-on' : 'Workspace'))
const organizationName = computed(() => tenant.activeOrg?.displayName?.trim() || 'Organization')
</script>

<template>
  <AppLayout>
    <div class="space-y-5">
      <WorkspaceControlHeader
        :workspace-name="workspaceName"
        :organization-name="organizationName"
        :status="workspace?.clusterName ? 'Ready' : 'Provisioning'"
        :status-tone="workspace?.clusterName ? 'success' : 'warning'"
      >
        <template #actions>
          <router-link :to="scopePath('/settings/workspaces')" class="k-btn k-btn--ghost text-[12px]">
            <Settings class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
            Workspace settings
          </router-link>
          <router-link :to="scopePath('/settings/organizations')" class="k-btn k-btn--ghost text-[12px]">
            <Building2 class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
            Organization settings
          </router-link>
        </template>
      </WorkspaceControlHeader>

      <!-- The Agents composer, where the workspace has bound the agents add-on. -->
      <DashboardAgentComposer v-if="workspace && !isAddon" />
      <!-- The organization's usage against its plan, where the platform meters it. -->
      <DashboardUsageTile v-if="workspace && !isAddon" />
      <AddonContract v-if="workspace && tenant.orgUUID && isAddon" :orgUUID="tenant.orgUUID" :workspace="workspace" />
    </div>
  </AppLayout>
</template>
