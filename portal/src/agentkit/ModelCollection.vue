<!-- Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/... -->
<script setup lang="ts" generic="T extends { id: string; name: string; model: string; endpoint: string; status: string; configured: boolean; default?: boolean; tone?: 'success' | 'warning' | 'danger' | 'muted' }">
import { computed, ref, watch } from 'vue'
import { Search } from 'lucide-vue-next'
import LayoutSelector from '../portalkit/LayoutSelector.vue'
import ResourceTable from '../portalkit/ResourceTable.vue'
import StatusBadge from '../portalkit/StatusBadge.vue'
import { readLayoutPreference, writeLayoutPreference } from '../portalkit/layoutPreference'
import { ensureAgentUIStyles } from '../agentkit/styles'

const props = defineProps<{ rows: T[]; preferenceKey: string; tableOnly?: boolean; showProviderConnection?: boolean; endpointLabel?: string; showReasoning?: boolean }>()
ensureAgentUIStyles()
const layout = ref(readLayoutPreference(props.preferenceKey))
const query = ref('')
watch(layout, value => writeLayoutPreference(props.preferenceKey, value))
const filtered = computed(() => {
  const needle = query.value.trim().toLowerCase()
  return props.rows.filter(row => [row.name, row.model, row.endpoint, row.status].some(value => value.toLowerCase().includes(needle)))
})
const tableRows = computed(() => props.rows.map(row => ({ ...row, status: row.configured ? row.status : 'Needs credential' })))
const endpointColumnLabel = computed(() => props.endpointLabel || 'Endpoint / runtime')
const tableFilters = computed(() => [
  { key: props.showProviderConnection ? 'providerConnection' : 'endpoint', label: props.showProviderConnection ? 'Provider connection' : endpointColumnLabel.value },
  { key: 'status', label: 'Status' },
])
const connectionColumn = computed(() => props.showProviderConnection
  ? { key: 'providerConnection', label: 'Provider connection' }
  : { key: 'endpoint', label: endpointColumnLabel.value })
const columns = computed(() => [
  { key: 'name', label: 'Name', primary: true },
  { key: 'model', label: 'Model' },
  connectionColumn.value,
  ...(props.showReasoning ? [{ key: 'reasoning', label: 'Reasoning' }] : []),
  { key: 'status', label: 'Status', fullValue: (row: Record<string, unknown>) => row.configured ? String(row.status) : 'Needs credential' },
  { key: 'actions', label: 'Actions', align: 'end' as const },
])
const searchKeys = computed(() => ['name', 'model', connectionColumn.value.key, 'status'])
</script>

<template>
  <div class="k-model-collection">
    <div v-if="!tableOnly && (layout === 'grid' || rows.length === 0)" class="k-model-collection__toolbar">
      <label v-if="layout === 'grid'" class="k-model-collection__search">
        <Search :size="16" :stroke-width="1.75" aria-hidden="true" />
        <input v-model="query" type="search" class="k-input" aria-label="Search models" placeholder="Search models…" />
      </label>
      <span v-if="layout === 'grid'" class="k-model-collection__count" role="status">{{ filtered.length }}{{ query.trim() ? ` of ${rows.length}` : '' }} model{{ rows.length === 1 ? '' : 's' }}</span>
      <span v-else class="k-model-collection__count" role="status">0 models</span>
      <LayoutSelector v-model="layout" aria-label="Model layout" grid-label="Cards" />
    </div>
    <template v-if="!tableOnly && layout === 'grid'">
      <div v-if="filtered.length" class="k-model-grid"><slot name="cards" :rows="filtered" /></div>
      <p v-else class="k-model-collection__empty">No models match your search.</p>
    </template>
    <ResourceTable v-else v-model:query="query" :rows="tableRows" :interactive="false" searchable search-placeholder="Search models…" :search-keys="searchKeys" :filters="tableFilters" search-empty-text="No models match your search." :columns="columns" row-key="id" aria-label="Models" :loaded="true" empty-text="No models match your search.">
      <template v-if="!tableOnly && rows.length > 0" #toolbar-end>
        <LayoutSelector v-model="layout" aria-label="Model layout" grid-label="Cards" />
      </template>
      <template #name="{ row }">
        <slot name="name-prefix" :row="row as T" />
        <slot name="name" :row="row as T">{{ row.name }}</slot>
        <span v-if="row.default" class="k-badge k-badge--muted k-badge--label">Default</span>
      </template>
      <template #model="{ row }"><slot name="model" :row="row as T"><code>{{ row.model }}</code></slot></template>
      <template #endpoint="{ row }"><slot name="endpoint" :row="row as T">{{ row.endpoint }}</slot></template>
      <template #reasoning="{ row }"><slot name="reasoning" :row="row as T" /></template>
      <template #providerConnection="{ row }"><slot name="provider-connection" :row="row as T">{{ row.providerConnection }}</slot></template>
      <template #status="{ row }">
        <StatusBadge :status="row.configured ? String(row.status) : 'Needs credential'" :tone="row.configured ? (row as T).tone || 'muted' : 'warning'" />
        <slot name="details" :row="row as T" />
      </template>
      <template #actions="{ row }"><slot name="actions" :row="row as T" /></template>
      <template #after-row="{ row, columnCount }">
        <slot name="after-row" :row="row as T" :column-count="columnCount" />
      </template>
    </ResourceTable>
  </div>
</template>
