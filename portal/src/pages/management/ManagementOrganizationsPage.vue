<script setup lang="ts">
// Every organization on the platform, personal ones included. Expanding a
// row reads that organization's workspaces. Read-only.
import { computed, onMounted, ref, useId, watch } from 'vue'
import { useRoute } from 'vue-router'
import CopyValue from '@/portalkit/CopyValue.vue'
import ResourceTable from '@/portalkit/ResourceTable.vue'
import ResourceTableExpandButton from '@/portalkit/ResourceTableExpandButton.vue'
import ResourceTimestamp from '@/portalkit/ResourceTimestamp.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import { timestampSortValue } from '@/portalkit/timestamp'
import type { ManagementOrganizationRow, Readiness } from '@/lib/managementApi'
import { useManagementResourcesStore } from '@/stores/managementResources'
import ManagementSectionHeader from './ManagementSectionHeader.vue'
import { countLabel, matchingCount, queryParam } from './managementList'

const store = useManagementResourcesStore()
const route = useRoute()

// A link from another management page (a user's personal organization)
// arrives as ?q=<uuid> and starts the search there.
const query = ref(queryParam(route.query.q))
watch(() => route.query.q, value => { query.value = queryParam(value) })

const expanded = ref<string | null>(null)
const detailsPrefix = `management-organization-workspaces-${useId()}`

const searchKeys = ['displayName', 'uuid', 'kind', 'readiness', 'workspaceCreationLabel']
const columns = [
  { key: 'expand', label: '', ariaLabel: 'Workspaces' },
  { key: 'displayName', label: 'Organization', primary: true, sortable: true },
  { key: 'uuid', label: 'UUID', maxWidth: '40ch', fullValue: (row: Record<string, unknown>) => String(row.uuid) },
  { key: 'kind', label: 'Type', sortable: true },
  { key: 'workspaceCreationLabel', label: 'Workspace creation', sortable: true },
  { key: 'readiness', label: 'Status', sortable: true },
  { key: 'createdAt', label: 'Created', sortable: true, sortValue: (row: Record<string, unknown>) => timestampSortValue(String(row.createdAt ?? '')) },
]
const workspaceColumns = [
  { key: 'displayName', label: 'Workspace', primary: true },
  { key: 'uuid', label: 'UUID' },
  { key: 'type', label: 'Type' },
  { key: 'phase', label: 'Phase' },
  { key: 'clusterName', label: 'Cluster' },
]

const rows = computed(() => store.organizations.rows.map(org => ({
  ...org,
  displayName: org.displayName || 'Unnamed organization',
  kind: org.personal ? 'Personal' : 'Shared',
  workspaceCreationLabel: org.workspaceCreation === 'admin' ? 'Admins only' : 'All members',
}) as Record<string, unknown>))

const count = computed(() => countLabel(
  matchingCount(rows.value, query.value, searchKeys),
  rows.value.length,
  { one: 'organization', other: 'organizations' },
  store.organizations.loaded,
))

function readinessTone(value: unknown): 'success' | 'warning' | 'muted' {
  const status = value as Readiness
  return status === 'Ready' ? 'success' : status === 'Not ready' ? 'warning' : 'muted'
}

function toggle(row: Record<string, unknown>) {
  const uuid = String(row.uuid)
  expanded.value = expanded.value === uuid ? null : uuid
  if (expanded.value) void store.loadWorkspaces(uuid)
}

function workspaces(uuid: unknown) {
  return store.workspaces[String(uuid)]
}

function workspaceRows(row: Record<string, unknown>): Array<Record<string, unknown>> {
  return (workspaces(row.uuid)?.rows ?? []).map(ws => ({
    ...ws,
    displayName: ws.displayName || ws.uuid,
    isDefault: ws.uuid === (row as unknown as ManagementOrganizationRow).defaultWorkspace,
  }))
}

function refresh() {
  void store.loadOrganizations()
  if (expanded.value) void store.loadWorkspaces(expanded.value, { force: true })
}

onMounted(() => { void store.loadOrganizations() })
</script>

<template>
  <section aria-labelledby="management-organizations-title">
    <ManagementSectionHeader path="organizations" :count="count" :loading="store.organizations.loading" @refresh="refresh" />
    <ResourceTable
      v-model:query="query"
      :columns="columns"
      :rows="rows"
      aria-label="Organizations"
      row-key="uuid"
      :interactive="false"
      :loaded="store.organizations.loaded"
      :loading="store.organizations.loading"
      :error="store.organizations.error"
      :stale="store.organizations.loaded && !!store.organizations.error"
      retryable
      searchable
      search-placeholder="Search organizations…"
      :search-keys="searchKeys"
      paginated
      :page-size="25"
      :default-sort="{ key: 'displayName', direction: 'asc' }"
      sort-preference-key="railgrid:portal:management:organizations:sort"
      empty-text="No organizations on this platform yet."
      search-empty-text="No organizations match your search."
      @retry="store.loadOrganizations()"
    >
      <template #expand="{ row }">
        <ResourceTableExpandButton
          :expanded="expanded === row.uuid"
          :label="`Show workspaces of ${String(row.displayName)}`"
          :expanded-label="`Hide workspaces of ${String(row.displayName)}`"
          :controls="`${detailsPrefix}-${String(row.uuid)}`"
          @click="toggle(row)"
        />
      </template>
      <template #uuid="{ row }">
        <CopyValue :value="String(row.uuid)" :label="`Copy the UUID of ${String(row.displayName)}`" />
      </template>
      <template #kind="{ value }">
        <span class="k-badge k-badge--muted k-badge--label">{{ value }}</span>
      </template>
      <template #readiness="{ row }">
        <span :title="String(row.readinessMessage || '') || undefined">
          <StatusBadge :status="String(row.readiness)" :tone="readinessTone(row.readiness)" />
        </span>
      </template>
      <template #createdAt="{ row }">
        <ResourceTimestamp :value="String(row.createdAt || '') || null" label="Organization created" />
      </template>
      <template #after-row="{ row, columnCount }">
        <tr v-if="expanded === row.uuid" :id="`${detailsPrefix}-${String(row.uuid)}`" class="k-table__detail-row">
          <td :colspan="columnCount" class="k-table__detail-cell">
            <ResourceTable
              variant="simple"
              :columns="workspaceColumns"
              :rows="workspaceRows(row)"
              :aria-label="`Workspaces of ${String(row.displayName)}`"
              row-key="uuid"
              :interactive="false"
              :loaded="workspaces(row.uuid)?.loaded ?? false"
              :loading="workspaces(row.uuid)?.loading ?? false"
              :error="workspaces(row.uuid)?.error ?? null"
              :stale="!!workspaces(row.uuid)?.loaded && !!workspaces(row.uuid)?.error"
              retryable
              inline-empty
              empty-text="This organization has no workspaces."
              @retry="store.loadWorkspaces(String(row.uuid), { force: true })"
            >
              <template #displayName="{ row: ws }">
                <span>{{ ws.displayName }}</span>
                <span v-if="ws.isDefault" class="k-badge k-badge--muted k-badge--label ml-2">Default</span>
              </template>
              <template #uuid="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
              <template #phase="{ value }">
                <StatusBadge v-if="value" :status="String(value)" />
                <span v-else class="text-text-muted">—</span>
              </template>
              <template #clusterName="{ value }">
                <span v-if="value" class="k-cell-mono">{{ value }}</span>
                <span v-else class="text-text-muted">—</span>
              </template>
            </ResourceTable>
          </td>
        </tr>
      </template>
    </ResourceTable>
  </section>
</template>
