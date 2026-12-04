<!-- One edge: where it stands, how its agent joins, and what it reports. -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowLeft, RefreshCw, Trash2 } from 'lucide-vue-next'
import { confirmDialog } from '@portal/portalkit/confirm'
import CopyValue from '@portal/portalkit/CopyValue.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceTimestamp from '@portal/portalkit/ResourceTimestamp.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { toast } from '@portal/portalkit/toast'
import { deleteEdge, getEdge } from './api'
import { follow, href } from './links'
import { KINDS, type EdgeKind, type EdgesContext } from './types'
import { usePolled } from './useEdges'

const props = defineProps<{ ctx: EdgesContext; kind: EdgeKind; name: string }>()
const read = usePolled(() => getEdge(props.ctx, props.kind, props.name))
const edge = computed(() => read.value.value ?? null)
const missing = computed(() => read.loaded.value && edge.value === null)
const info = computed(() => KINDS[props.kind])

const facts = computed(() => {
  const e = edge.value
  if (!e) return []
  return [
    { label: 'Type', value: info.value.label },
    { label: 'Hostname', value: e.hostname || '—' },
    { label: 'Agent', value: e.agentVersion || '—' },
  ]
})

const deleting = ref(false)
async function remove() {
  if (deleting.value || !edge.value) return
  const confirmed = await confirmDialog({
    title: `Delete ${props.name}?`,
    message: `The ${info.value.label} is disconnected and its agent's access to this workspace ends.`,
    confirmLabel: 'Delete',
    danger: true,
    irreversibleMessage: 'This cannot be undone.',
  })
  if (!confirmed || deleting.value) return
  deleting.value = true
  try {
    await deleteEdge(props.ctx, props.kind, props.name)
    toast('ok', `${props.name} is being deleted.`)
    props.ctx.navigate('', { replace: true })
  } catch (e) {
    toast('error', e instanceof Error ? e.message : `Could not delete ${props.name}.`)
    deleting.value = false
  }
}
</script>

<template>
  <a class="edges-back" :href="href(ctx, '')" @click="follow(ctx, '', $event)">
    <ArrowLeft :size="14" aria-hidden="true" /> Edges
  </a>

  <div v-if="missing" class="edges-missing">
    <h1>There is no {{ info.label }} named {{ name }}</h1>
    <p>It may have been deleted, or it is in another workspace.</p>
    <a class="k-btn k-btn--ghost" :href="href(ctx, '')" @click="follow(ctx, '', $event)">Back to edges</a>
  </div>
  <InlineNotification
    v-else-if="!edge && read.error.value"
    tone="error"
    title="Could not load the edge"
    :message="read.error.value"
    action-label="Retry"
    :action-busy="read.loading.value"
    @action="read.refresh()"
  />
  <p v-else-if="!edge" class="edges-help" role="status">Loading…</p>
  <template v-else>
    <header class="edges-header">
      <div>
        <h1>{{ edge.name }} <StatusBadge :status="edge.status" /></h1>
        <p>{{ info.label }}</p>
      </div>
      <div class="edges-actions">
        <button type="button" class="k-btn k-btn--ghost" :aria-busy="read.loading.value || undefined" @click="read.refresh()">
          <RefreshCw :size="14" :class="{ 'k-spin': read.loading.value && read.foreground.value }" aria-hidden="true" /> Refresh
        </button>
        <button type="button" class="k-btn k-btn--danger" :disabled="deleting || edge.deleting" @click="remove">
          <Trash2 :size="14" aria-hidden="true" /> Delete
        </button>
      </div>
    </header>

    <InlineNotification
      v-if="read.error.value"
      tone="warning"
      message="The edge could not be refreshed. Showing what was last read."
      action-label="Retry"
      :action-busy="read.loading.value"
      @action="read.refresh()"
    />

    <section v-if="edge.joinToken" class="k-card edges-section" aria-labelledby="edges-join-title">
      <h2 id="edges-join-title">Waiting for its agent</h2>
      <p class="edges-help">
        The agent that runs on the {{ info.label }} joins with this token. It is shown until the agent has
        registered, and it lets whoever holds it connect as this edge: hand it over like a password.
      </p>
      <dl class="edges-facts">
        <div class="edges-facts__wide">
          <dt class="k-eyebrow">Join token</dt>
          <dd><CopyValue :value="edge.joinToken" label="Copy join token" /></dd>
        </div>
      </dl>
    </section>

    <section class="k-card edges-section" aria-labelledby="edges-facts-title">
      <h2 id="edges-facts-title">Connection</h2>
      <dl class="edges-facts">
        <div v-for="fact in facts" :key="fact.label">
          <dt class="k-eyebrow">{{ fact.label }}</dt>
          <dd>{{ fact.value }}</dd>
        </div>
        <div>
          <dt class="k-eyebrow">Last heartbeat</dt>
          <dd><ResourceTimestamp v-if="edge.lastHeartbeat" :value="edge.lastHeartbeat" label="Last heartbeat" /><template v-else>—</template></dd>
        </div>
        <div>
          <dt class="k-eyebrow">Created</dt>
          <dd><ResourceTimestamp v-if="edge.created" :value="edge.created" label="Created" /><template v-else>—</template></dd>
        </div>
        <div v-if="edge.url" class="edges-facts__wide">
          <dt class="k-eyebrow">Address</dt>
          <dd><CopyValue :value="edge.url" label="Copy address" /></dd>
        </div>
      </dl>
    </section>

    <section v-if="edge.conditions.length" class="k-card edges-section" aria-labelledby="edges-conditions-title">
      <h2 id="edges-conditions-title">Conditions</h2>
      <table class="k-table edges-conditions">
        <thead>
          <tr><th scope="col">Condition</th><th scope="col">Status</th><th scope="col">Reason</th><th scope="col">Message</th><th scope="col">Since</th></tr>
        </thead>
        <tbody>
          <tr v-for="condition in edge.conditions" :key="condition.type">
            <th scope="row" class="edges-condition">{{ condition.type }}</th>
            <td>{{ condition.status }}</td>
            <td>{{ condition.reason || '—' }}</td>
            <td>{{ condition.message || '—' }}</td>
            <td><ResourceTimestamp :value="condition.lastTransitionTime ?? null" label="Since" /></td>
          </tr>
        </tbody>
      </table>
    </section>
  </template>
</template>
