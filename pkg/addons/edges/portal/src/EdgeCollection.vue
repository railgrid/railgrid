<!-- The edges of the workspace, of every kind. -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowRight, Plus, RefreshCw, Server } from 'lucide-vue-next'
import { confirmDialog } from '@portal/portalkit/confirm'
import FirstRunGuide from '@portal/portalkit/FirstRunGuide.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceDeleteFailure from '@portal/portalkit/ResourceDeleteFailure.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@portal/portalkit/ResourceTableDeleteButton.vue'
import ResourceTimestamp from '@portal/portalkit/ResourceTimestamp.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { toast } from '@portal/portalkit/toast'
import { deleteEdge, edgeWatch, listEdges } from './api'
import { follow, href } from './links'
import { edgePath } from './routes'
import { EDGE_DELETE_MESSAGE, KINDS, KIND_ICONS, type Edge, type EdgesContext } from './types'
import { usePolled } from './useEdges'

const props = defineProps<{ ctx: EdgesContext }>()
const edges = usePolled(() => listEdges(props.ctx), list => list.every(edge => edge.connected && !edge.deleting), () => edgeWatch(props.ctx))

const columns = [
  { key: 'name', label: 'Name', primary: true },
  { key: 'typeLabel', label: 'Type' },
  { key: 'status', label: 'Status' },
  { key: 'agentVersion', label: 'Agent' },
  { key: 'lastHeartbeat', label: 'Last heartbeat' },
  { key: 'actions', label: '', ariaLabel: 'Actions' },
]
const rows = computed(() => (edges.value.value ?? []).map(edge => ({
  ...edge,
  typeLabel: KINDS[edge.kind].label,
  status: edge.deleting ? 'Deleting' : edge.connected ? 'Connected' : edge.phase || 'Disconnected',
  agentVersion: edge.agentVersion || '—',
  actions: '',
})))
const query = ref('')
const filters = ref<Record<string, string>>({ typeLabel: '', status: '' })
const filtering = computed(() => !!query.value.trim() || Object.values(filters.value).some(Boolean))
const firstRun = computed(() => edges.loaded.value && rows.value.length === 0 && !filtering.value)
const foreground = computed(() => edges.loading.value && edges.foreground.value)

const deleting = ref('')
const failures = ref<Record<string, { name: string; message: string }>>({})
function dismiss(key: string) {
  const next = { ...failures.value }
  delete next[key]
  failures.value = next
}

async function remove(edge: Edge) {
  if (deleting.value) return
  const label = `${KINDS[edge.kind].label} edge`
  if (!(await confirmDialog({ title: `Delete ${label} "${edge.name}"?`, message: EDGE_DELETE_MESSAGE, danger: true, confirmLabel: 'Delete' }))) return
  if (deleting.value) return
  deleting.value = edge.key
  try {
    await deleteEdge(props.ctx, edge.kind, edge.name)
    dismiss(edge.key)
    toast('info', `${label} deletion requested for ${edge.name}.`)
    await edges.refresh()
  } catch (e) {
    failures.value = { ...failures.value, [edge.key]: { name: edge.name, message: e instanceof Error ? e.message : 'The request failed.' } }
  } finally {
    deleting.value = ''
  }
}

function open(row: Record<string, unknown>) {
  const edge = row as unknown as Edge
  props.ctx.navigate(edgePath(edge.kind, edge.name))
}
function edgeHref(row: Record<string, unknown>): string {
  const edge = row as unknown as Edge
  return href(props.ctx, edgePath(edge.kind, edge.name))
}
</script>

<template>
  <div class="edges-app">
    <header class="edges-header">
      <div>
        <h2 tabindex="-1">Edges</h2>
        <p>Kubernetes clusters, Linux hosts, Macs, and Windows hosts connected to this workspace.</p>
      </div>
      <div v-if="(edges.loaded.value || edges.error.value) && !firstRun" class="header-actions">
        <button
          type="button"
          class="k-btn k-btn--ghost"
          aria-label="Refresh edges"
          :aria-disabled="foreground || undefined"
          :aria-busy="foreground || undefined"
          @click="foreground || edges.refresh()"
        >
          <RefreshCw :size="14" :class="{ 'k-spin': foreground }" aria-hidden="true" /> {{ foreground ? 'Refreshing…' : 'Refresh' }}
        </button>
        <a class="k-btn k-btn--primary" :href="href(ctx, 'connect')" @click="follow(ctx, 'connect', $event)">
          <Plus :size="14" aria-hidden="true" /> Connect edge
        </a>
      </div>
    </header>

    <ResourceDeleteFailure
      v-for="(failure, key) in failures"
      :key="key"
      :title="`Could not delete edge ${failure.name}`"
      :message="failure.message"
      @dismiss="dismiss(String(key))"
    />
    <InlineNotification
      v-if="firstRun && edges.error.value"
      tone="warning"
      message="Edges could not be refreshed. Showing the last successful empty result."
      action-label="Retry"
      action-busy-label="Retrying…"
      :action-busy="edges.loading.value"
      @action="edges.refresh()"
    />
    <FirstRunGuide
      v-if="firstRun"
      title="Connect your first edge"
      description="Connect a Kubernetes cluster, a Linux server, a Mac, or a Windows host. The Railgrid agent dials out, so the target needs no inbound firewall rule, VPN, or public IP."
      primary-label="Connect edge"
      :steps="[]"
    >
      <template #icon><Server aria-hidden="true" /></template>
      <template #actions>
        <a class="k-btn k-btn--primary" :href="href(ctx, 'connect')" @click="follow(ctx, 'connect', $event)">
          Connect edge <ArrowRight :stroke-width="1.75" aria-hidden="true" />
        </a>
      </template>
    </FirstRunGuide>

    <ResourceTable
      v-else
      v-model:query="query"
      v-model:filter-values="filters"
      :columns="columns"
      :rows="rows"
      aria-label="Edges"
      row-key="key"
      :row-aria-label="row => `Open ${String(row.typeLabel)} edge ${String(row.name)}`"
      :loaded="edges.loaded.value"
      :loading="edges.loading.value"
      :refresh-mode="edges.foreground.value ? 'foreground' : 'background'"
      :error="edges.error.value || null"
      :stale="edges.loaded.value && !!edges.error.value"
      retryable
      searchable
      search-placeholder="Search edges…"
      :filters="[{ key: 'typeLabel', label: 'Type' }, { key: 'status', label: 'Status', allLabel: 'Any status' }]"
      paginated
      :page-size="10"
      empty-text="No edges connected yet. Connect an edge to get started."
      @retry="edges.refresh()"
      @row-click="open"
    >
      <template #name="{ value, row }">
        <a class="k-btn k-btn--ghost k-table-resource-link" :href="edgeHref(row)" @click.stop="follow(ctx, edgePath((row as unknown as Edge).kind, String(value)), $event)">{{ value }}</a>
      </template>
      <template #typeLabel="{ value, row }">
        <span class="k-badge k-badge--muted k-badge--label"><component :is="KIND_ICONS[(row as unknown as Edge).kind]" :size="12" aria-hidden="true" />{{ value }}</span>
      </template>
      <template #status="{ value }"><StatusBadge :status="String(value)" /></template>
      <template #agentVersion="{ value }"><span class="mono muted">{{ value }}</span></template>
      <template #lastHeartbeat="{ value }"><ResourceTimestamp :value="value ? String(value) : null" label="Last heartbeat" /></template>
      <template #actions="{ row }">
        <div class="row-actions">
          <ResourceTableDeleteButton
            :label="`Delete edge ${String(row.name)}`"
            :disabled="!!deleting || !!row.deleting"
            :busy="deleting === row.key || !!row.deleting"
            @click="remove(row as unknown as Edge)"
          />
        </div>
      </template>
    </ResourceTable>
  </div>
</template>
