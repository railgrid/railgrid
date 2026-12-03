<script setup lang="ts">
import { computed } from 'vue'
import { Blocks, Building2, Settings } from 'lucide-vue-next'
import AppLayout from '@/components/AppLayout.vue'
import WorkspaceControlHeader from '@/components/WorkspaceControlHeader.vue'
import CopyValue from '@/portalkit/CopyValue.vue'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { useTenantStore } from '@/stores/tenant'

const tenant = useTenantStore()
const { scopePath } = useScopedNavigation()

const workspace = computed(() => tenant.activeWorkspace)
const workspaceName = computed(() => workspace.value?.displayName?.trim() || workspace.value?.uuid || 'Workspace')
const organizationName = computed(() => tenant.activeOrg?.displayName?.trim() || tenant.orgUUID || 'Organization')
const identifiers = computed(() => [
  { label: 'Workspace ID', value: workspace.value?.uuid },
  { label: 'Organization ID', value: tenant.orgUUID },
  { label: 'Cluster', value: workspace.value?.clusterName },
].filter((row): row is { label: string; value: string } => !!row.value))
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
        <template #details>
          <dl class="grid gap-3 sm:grid-cols-3">
            <div v-for="row in identifiers" :key="row.label" class="min-w-0">
              <dt class="k-eyebrow">{{ row.label }}</dt>
              <dd class="mt-1 min-w-0">
                <CopyValue :value="row.value" :label="`Copy ${row.label.toLowerCase()}`" />
              </dd>
            </div>
          </dl>
        </template>
      </WorkspaceControlHeader>

      <section class="rounded-lg border border-dashed border-border-default px-4 py-10 text-center" aria-labelledby="workspace-empty-title">
        <Blocks class="mx-auto h-6 w-6 text-text-muted" :stroke-width="1.5" aria-hidden="true" />
        <h2 id="workspace-empty-title" class="mt-3 text-[13px] font-semibold text-text-primary">No add-ons yet</h2>
        <p class="mx-auto mt-1 max-w-sm text-[12px] text-text-secondary">
          This workspace is ready. Manage who can access it in workspace settings.
        </p>
      </section>
    </div>
  </AppLayout>
</template>
