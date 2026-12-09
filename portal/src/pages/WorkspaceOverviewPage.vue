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
    <div v-if="workspace && isAddon" class="space-y-5">
      <WorkspaceControlHeader
        :workspace-name="workspaceName"
        :organization-name="organizationName"
        :status="workspace.clusterName ? 'Ready' : 'Provisioning'"
        :status-tone="workspace.clusterName ? 'success' : 'warning'"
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

      <AddonContract v-if="tenant.orgUUID" :orgUUID="tenant.orgUUID" :workspace="workspace" />
    </div>

    <div v-else-if="workspace" class="space-y-6">
      <DashboardAgentComposer />
      <!-- The organization's usage against its plan, where the platform meters it. -->
      <div class="mx-auto w-full max-w-[42.5rem]">
        <DashboardUsageTile />
      </div>
    </div>
  </AppLayout>
</template>
