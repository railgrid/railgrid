<script setup lang="ts">
// The list: every Rota of the workspace, kept current by a watch. The rotas
// are objects in kcp; their shifts are planned into the add-on's database and
// shown on each rota's page and on the on-call page.
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@portal/portalkit/ResourceTableDeleteButton.vue'
import ResourceTimestamp from '@portal/portalkit/ResourceTimestamp.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { useWatchedCollection } from '@portal/portalkit/useWatch'
import { Plus } from 'lucide-vue-next'
import { computed, ref } from 'vue'
import { errorMessage, type OncallAPI } from '../api'
import { rotaStatus, type Rota } from '../addon'
import type { QuickstartContext } from '../context'
import { routePath } from '../routes'
import { askToDelete, remove as removeRota } from './remove'

const props = defineProps<{
  api: OncallAPI
  ctx: QuickstartContext
  href: (path: string) => string | undefined
  go: (path: string, event?: MouseEvent) => void
}>()

const { items, synced, error } = useWatchedCollection<Rota>(() => ({ fetch: props.ctx.fetch, target: props.api.watchTarget() }))
const deleting = ref<Record<string, boolean>>({})
const deleteError = ref('')

const columns = [
  { key: 'name', label: 'Name', primary: true },
  { key: 'members', label: 'Members' },
  { key: 'shifts', label: 'Shifts planned' },
  { key: 'until', label: 'Until' },
  { key: 'status', label: 'Status' },
  { key: 'actions', label: '', ariaLabel: 'Actions' },
]
const rows = computed(() => items.value.map(rota => ({
  name: rota.metadata.name,
  uid: rota.metadata.uid,
  members: (rota.spec?.members ?? []).map(m => m.name).join(', '),
  shifts: rota.status?.shifts ?? 0,
  until: rota.status?.until ?? '',
  status: deleting.value[rota.metadata.name] ? 'Deleting' : rotaStatus(rota),
  actions: '',
})))

const detail = (name: unknown) => routePath({ page: 'detail', name: String(name) })

async function remove(row: Record<string, unknown>) {
  const name = String(row.name)
  if (!(await askToDelete(name))) return
  deleteError.value = ''
  deleting.value = { ...deleting.value, [name]: true }
  try {
    await removeRota(props.api, name, row.uid ? String(row.uid) : undefined)
  } catch (e) {
    deleteError.value = `Could not delete ${name}: ${errorMessage(e)}`
  } finally {
    const next = { ...deleting.value }
    delete next[name]
    deleting.value = next
  }
}
</script>

<template>
  <ResourcePage
    variant="collection"
    title="Rotas"
    subtitle="Each Rota says who takes turns being on call. The add-on plans its shifts into its database whenever the Rota changes."
    :loaded="synced"
    :error="error || null"
    :stale="synced && !!error"
  >
    <template #actions>
      <a class="k-btn k-btn--primary" :href="href('new')" @click="go('new', $event)">
        <Plus :size="14" aria-hidden="true" /> New rota
      </a>
    </template>

    <InlineNotification v-if="deleteError" tone="error" :message="deleteError" dismissible @dismiss="deleteError = ''" />

    <ResourceTable
      :columns="columns"
      :rows="rows"
      aria-label="Rotas"
      row-key="name"
      searchable
      search-placeholder="Search rotas…"
      :loaded="synced"
      empty-text="No rotas yet. Create one to plan who is on call."
      :row-aria-label="(row) => `Open rota ${String(row.name)}`"
      @row-click="(row) => go(detail(row.name))"
    >
      <template #name="{ value }">
        <a class="k-btn k-btn--ghost k-table-resource-link" :href="href(detail(value))" @click.stop="go(detail(value), $event)">{{ value }}</a>
      </template>
      <template #until="{ value }">
        <ResourceTimestamp v-if="value" :value="String(value)" label="Planned until" />
        <span v-else>—</span>
      </template>
      <template #status="{ row }">
        <StatusBadge :status="String(row.status)" />
      </template>
      <template #actions="{ row }">
        <div class="qs-row-actions">
          <ResourceTableDeleteButton
            :label="`Delete rota ${String(row.name)}`"
            :busy-label="`Deleting rota ${String(row.name)}…`"
            :busy="!!deleting[String(row.name)]"
            :disabled="!!deleting[String(row.name)]"
            @click="remove(row)"
          />
        </div>
      </template>
    </ResourceTable>
  </ResourcePage>
</template>
