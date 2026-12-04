<!-- The edges of the workspace, of both kinds. -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowRight, Boxes, Plus, RefreshCw, Server } from 'lucide-vue-next'
import { confirmDialog } from '@portal/portalkit/confirm'
import FirstRunGuide from '@portal/portalkit/FirstRunGuide.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@portal/portalkit/ResourceTableDeleteButton.vue'
import ResourceTimestamp from '@portal/portalkit/ResourceTimestamp.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { toast } from '@portal/portalkit/toast'
import { deleteEdge, listEdges } from './api'
import { follow, href } from './links'
import { edgePath } from './routes'
import { KINDS, type Edge, type EdgesContext } from './types'
import { usePolled } from './useEdges'

const props = defineProps<{ ctx: EdgesContext }>()
const edges = usePolled(() => listEdges(props.ctx))

const columns = [
  { key: 'name', label: 'Name', primary: true },
  { key: 'type', label: 'Type' },
  { key: 'status', label: 'Status' },
  { key: 'agentVersion', label: 'Agent' },
  { key: 'lastHeartbeat', label: 'Last heartbeat' },
  { key: 'actions', label: '', ariaLabel: 'Actions' },
]
const rows = computed(() => (edges.value.value ?? []).map(edge => ({
  ...edge,
  type: KINDS[edge.kind].label,
  agentVersion: edge.agentVersion || '—',
  actions: '',
})))
const empty = computed(() => edges.loaded.value && rows.value.length === 0)

const deleting = ref('')
async function remove(edge: Edge) {
  if (deleting.value) return
  const confirmed = await confirmDialog({
    title: `Delete ${edge.name}?`,
    message: `The ${KINDS[edge.kind].label} is disconnected and its agent's access to this workspace ends.`,
    confirmLabel: 'Delete',
    danger: true,
    irreversibleMessage: 'This cannot be undone.',
  })
  if (!confirmed || deleting.value) return
  deleting.value = edge.key
  try {
    await deleteEdge(props.ctx, edge.kind, edge.name)
    toast('ok', `${edge.name} is being deleted.`)
    await edges.refresh()
  } catch (e) {
    toast('error', e instanceof Error ? e.message : `Could not delete ${edge.name}.`)
  } finally {
    deleting.value = ''
  }
}

function open(row: Record<string, unknown>) {
  const edge = row as unknown as Edge
  props.ctx.navigate(edgePath(edge.kind, edge.name))
}
</script>

<template>
  <header class="edges-header">
    <div>
      <h1>Edges</h1>
      <p>Kubernetes clusters and Linux servers connected to this workspace.</p>
    </div>
    <div v-if="!empty" class="edges-actions">
      <button type="button" class="k-btn k-btn--ghost" :aria-busy="edges.loading.value || undefined" @click="edges.refresh()">
        <RefreshCw :size="14" :class="{ 'k-spin': edges.loading.value && edges.foreground.value }" aria-hidden="true" /> Refresh
      </button>
      <a class="k-btn k-btn--primary" :href="href(ctx, 'connect')" @click="follow(ctx, 'connect', $event)">
        <Plus :size="14" aria-hidden="true" /> Connect edge
      </a>
    </div>
  </header>

  <FirstRunGuide
    v-if="empty"
    title="Connect your first edge"
    description="Connect a Kubernetes cluster or a Linux server. Its agent dials out, so the edge needs no inbound firewall rule, VPN or public address."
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
    :columns="columns"
    :rows="rows"
    aria-label="Edges"
    row-key="key"
    :row-aria-label="row => `Open ${String(row.type)} ${String(row.name)}`"
    :loaded="edges.loaded.value"
    :loading="edges.loading.value"
    :refresh-mode="edges.foreground.value ? 'foreground' : 'background'"
    :error="edges.error.value || null"
    :stale="edges.loaded.value && !!edges.error.value"
    retryable
    searchable
    search-placeholder="Search edges…"
    :filters="[{ key: 'type', label: 'Type' }, { key: 'status', label: 'Status', allLabel: 'Any status' }]"
    paginated
    :page-size="10"
    @retry="edges.refresh()"
    @row-click="open"
  >
    <template #name="{ value, row }">
      <a
        class="k-btn k-btn--ghost k-table-resource-link"
        :href="href(ctx, edgePath((row as unknown as Edge).kind, String(value)))"
        @click.stop="follow(ctx, edgePath((row as unknown as Edge).kind, String(value)), $event)"
      >{{ value }}</a>
    </template>
    <template #type="{ value, row }">
      <span class="k-badge k-badge--muted k-badge--label">
        <component :is="row.kind === 'server' ? Server : Boxes" :size="12" aria-hidden="true" />{{ value }}
      </span>
    </template>
    <template #status="{ value }"><StatusBadge :status="String(value)" /></template>
    <template #agentVersion="{ value }"><span class="edges-mono">{{ value }}</span></template>
    <template #lastHeartbeat="{ value }"><ResourceTimestamp :value="value ? String(value) : null" label="Last heartbeat" /></template>
    <template #actions="{ row }">
      <ResourceTableDeleteButton
        :label="`Delete edge ${String(row.name)}`"
        :disabled="!!deleting || !!row.deleting"
        :busy="deleting === row.key || !!row.deleting"
        @click="remove(row as unknown as Edge)"
      />
    </template>
  </ResourceTable>
</template>
