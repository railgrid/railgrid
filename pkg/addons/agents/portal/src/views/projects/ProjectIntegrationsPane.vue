<script setup lang="ts">
import { computed } from 'vue'
import { Link2 } from 'lucide-vue-next'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import type { ApiClient } from '../../api'
import type { AppStore } from '../../store'
import { useStoreRevision } from '../../vue/runtime'

const props = defineProps<{ store: AppStore; api: ApiClient; projectName: string }>()
const revision = useStoreRevision(() => props.store)
const toolConnections = computed(() => { revision.value; return props.store.toolConnections.data })
</script>

<template>
  <div class="agents-project-pane">
    <div class="agents-project-toolbar">
      <div class="agents-project-toolbar__url">
        <Link2 :size="14" :stroke-width="1.75" aria-hidden="true" />
        <span>Project Integrations</span>
      </div>
    </div>

    <div class="agents-project-pane__scroll agents-project-cards">
      <section class="k-card agents-publish-card">
        <div class="agents-publish-card__head">
          <div>
            <h3>Railgrid SSO Identity</h3>
            <p class="muted">Forwards workspace user identity headers to {{ projectName }} routes.</p>
          </div>
          <StatusBadge status="ACTIVE" tone="success" />
        </div>
      </section>

      <section class="k-card agents-publish-card">
        <div class="agents-publish-card__head">
          <div>
            <h3>Workspace Tool Connections ({{ toolConnections.length }})</h3>
            <p class="muted">Tenant-scoped connectors available to {{ projectName }} and its bound agent threads.</p>
          </div>
        </div>
        <div v-if="toolConnections.length === 0" class="muted">No additional tool connections configured yet.</div>
        <ul v-else class="agents-integrations-list">
          <li v-for="conn in toolConnections" :key="conn.metadata.name" class="agents-integrations-item">
            <code>{{ conn.metadata.name }}</code>
            <StatusBadge status="CONNECTED" tone="success" />
          </li>
        </ul>
      </section>
    </div>
  </div>
</template>
