<script setup lang="ts">
// Every add-on on the platform: the platform's own and those organizations
// publish from their add-on workspaces. Read-only.
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import ResourceTable from '@/portalkit/ResourceTable.vue'
import { addonOwner } from '@/lib/managementApi'
import { useManagementResourcesStore } from '@/stores/managementResources'
import ManagementSectionHeader from './ManagementSectionHeader.vue'
import { countLabel, matchingCount, queryParam } from './managementList'

const store = useManagementResourcesStore()
const route = useRoute()
const query = ref(queryParam(route.query.q))
watch(() => route.query.q, value => { query.value = queryParam(value) })

const searchKeys = ['displayName', 'name', 'description', 'release', 'exportName', 'owner', 'organization', 'workspace']
const columns = [
  { key: 'displayName', label: 'Add-on', primary: true, sortable: true },
  { key: 'name', label: 'Name', sortable: true },
  { key: 'description', label: 'Description' },
  { key: 'release', label: 'Version', sortable: true },
  { key: 'exportName', label: 'Export' },
  { key: 'owner', label: 'Owner', sortable: true },
  { key: 'bindings', label: 'Bindings', align: 'end' as const, sortable: true },
]

const rows = computed(() => store.addons.rows.map(addon => ({
  ...addon,
  owner: addonOwner(addon, store.organizationNames),
}) as Record<string, unknown>))

const count = computed(() => countLabel(
  matchingCount(rows.value, query.value, searchKeys),
  rows.value.length,
  { one: 'add-on', other: 'add-ons' },
  store.addons.loaded,
))

function refresh() {
  void store.loadAddons()
}

onMounted(() => {
  void store.loadAddons()
  // Only to name owning organizations; their UUIDs show until then.
  void store.ensureOrganizations()
})
</script>

<template>
  <section aria-labelledby="management-addons-title">
    <ManagementSectionHeader path="addons" :count="count" :loading="store.addons.loading" @refresh="refresh" />
    <ResourceTable
      v-model:query="query"
      :columns="columns"
      :rows="rows"
      aria-label="Add-ons"
      row-key="key"
      :interactive="false"
      :loaded="store.addons.loaded"
      :loading="store.addons.loading"
      :error="store.addons.error"
      :stale="store.addons.loaded && !!store.addons.error"
      retryable
      searchable
      search-placeholder="Search add-ons…"
      :search-keys="searchKeys"
      paginated
      :page-size="25"
      :default-sort="{ key: 'displayName', direction: 'asc' }"
      sort-preference-key="railgrid:portal:management:addons:sort"
      empty-text="No add-ons on this platform yet."
      search-empty-text="No add-ons match your search."
      @retry="store.loadAddons()"
    >
      <template #name="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
      <template #description="{ value }">
        <span v-if="value" class="text-text-secondary">{{ value }}</span>
        <span v-else class="text-text-muted">—</span>
      </template>
      <!-- A build that carries no version ("dev") reports none. -->
      <template #release="{ value }">
        <span v-if="value" class="k-cell-mono">{{ value }}</span>
        <span v-else class="text-text-muted">—<span class="sr-only">No version</span></span>
      </template>
      <template #exportName="{ value }">
        <span v-if="value" class="k-cell-mono">{{ value }}</span>
        <span v-else class="text-text-muted">—</span>
      </template>
      <template #owner="{ row }">
        <span v-if="!row.organization" class="k-badge k-badge--muted k-badge--label">Platform</span>
        <span v-else-if="row.owner !== row.organization" :title="String(row.organization)">{{ row.owner }}</span>
        <span v-else class="k-cell-mono">{{ row.organization }}</span>
      </template>
      <!-- The hub may not count bindings; then there is no number to show. -->
      <template #bindings="{ value }">
        <span v-if="typeof value === 'number'" class="k-cell-mono">{{ value }}</span>
        <span v-else class="text-text-muted">—<span class="sr-only">Not reported</span></span>
      </template>
    </ResourceTable>
  </section>
</template>
