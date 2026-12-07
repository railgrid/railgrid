<script setup lang="ts">
// The list: every Greeting of the workspace, kept current by a watch.
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@portal/portalkit/ResourceTableDeleteButton.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { useWatchedCollection } from '@portal/portalkit/useWatch'
import { Plus } from 'lucide-vue-next'
import { computed, ref } from 'vue'
import { errorMessage, type GreetingsAPI } from '../api'
import { greetingStatus, type Greeting } from '../addon'
import type { QuickstartContext } from '../context'
import { routePath } from '../routes'
import { askToDelete, remove as removeGreeting } from './remove'

const props = defineProps<{
  api: GreetingsAPI
  ctx: QuickstartContext
  href: (path: string) => string | undefined
  go: (path: string, event?: MouseEvent) => void
}>()

const { items, synced, error } = useWatchedCollection<Greeting>(() => ({ fetch: props.ctx.fetch, target: props.api.watchTarget() }))
const deleting = ref<Record<string, boolean>>({})
const deleteError = ref('')

const columns = [
  { key: 'name', label: 'Name', primary: true },
  { key: 'who', label: 'Greets' },
  { key: 'message', label: 'Message' },
  { key: 'status', label: 'Status' },
  { key: 'actions', label: '', ariaLabel: 'Actions' },
]
const rows = computed(() => items.value.map(greeting => ({
  name: greeting.metadata.name,
  uid: greeting.metadata.uid,
  who: greeting.spec?.name ?? '',
  message: greeting.status?.message ?? '',
  status: deleting.value[greeting.metadata.name] ? 'Deleting' : greetingStatus(greeting),
  actions: '',
})))

const detail = (name: unknown) => routePath({ page: 'detail', name: String(name) })

async function remove(row: Record<string, unknown>) {
  const name = String(row.name)
  if (!(await askToDelete(name))) return
  deleteError.value = ''
  deleting.value = { ...deleting.value, [name]: true }
  try {
    await removeGreeting(props.api, name, row.uid ? String(row.uid) : undefined)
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
    title="Greetings"
    subtitle="Each Greeting asks the add-on to greet someone. The add-on writes the message into its status."
    :loaded="synced"
    :error="error || null"
    :stale="synced && !!error"
  >
    <template #actions>
      <a class="k-btn k-btn--primary" :href="href('new')" @click="go('new', $event)">
        <Plus :size="14" aria-hidden="true" /> New greeting
      </a>
    </template>

    <InlineNotification v-if="deleteError" tone="error" :message="deleteError" dismissible @dismiss="deleteError = ''" />

    <ResourceTable
      :columns="columns"
      :rows="rows"
      aria-label="Greetings"
      row-key="name"
      searchable
      search-placeholder="Search greetings…"
      :loaded="synced"
      empty-text="No greetings yet. Create one to have the add-on greet someone."
      :row-aria-label="(row) => `Open greeting ${String(row.name)}`"
      @row-click="(row) => go(detail(row.name))"
    >
      <template #name="{ value }">
        <a class="k-btn k-btn--ghost k-table-resource-link" :href="href(detail(value))" @click.stop="go(detail(value), $event)">{{ value }}</a>
      </template>
      <template #message="{ value }">{{ value || '—' }}</template>
      <template #status="{ row }">
        <StatusBadge :status="String(row.status)" />
      </template>
      <template #actions="{ row }">
        <div class="qs-row-actions">
          <ResourceTableDeleteButton
            :label="`Delete greeting ${String(row.name)}`"
            :busy-label="`Deleting greeting ${String(row.name)}…`"
            :busy="!!deleting[String(row.name)]"
            :disabled="!!deleting[String(row.name)]"
            @click="remove(row)"
          />
        </div>
      </template>
    </ResourceTable>
  </ResourcePage>
</template>
