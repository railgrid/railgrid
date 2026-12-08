<script setup lang="ts">
// The list: every Guestbook of the workspace, kept current by a watch. The
// books are objects in kcp; their entries are in the add-on's database and
// shown on each book's page.
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@portal/portalkit/ResourceTableDeleteButton.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { useWatchedCollection } from '@portal/portalkit/useWatch'
import { Plus } from 'lucide-vue-next'
import { computed, ref } from 'vue'
import { errorMessage, type GuestbooksAPI } from '../api'
import { guestbookStatus, statusTone, type Guestbook } from '../addon'
import type { QuickstartContext } from '../context'
import { routePath } from '../routes'
import { askToDelete, remove as removeGuestbook } from './remove'

const props = defineProps<{
  api: GuestbooksAPI
  ctx: QuickstartContext
  href: (path: string) => string | undefined
  go: (path: string, event?: MouseEvent) => void
}>()

const { items, synced, error } = useWatchedCollection<Guestbook>(() => ({ fetch: props.ctx.fetch, target: props.api.watchTarget() }))
const deleting = ref<Record<string, boolean>>({})
const deleteError = ref('')

const columns = [
  { key: 'name', label: 'Name', primary: true },
  { key: 'title', label: 'Title' },
  { key: 'status', label: 'Status' },
  { key: 'actions', label: '', ariaLabel: 'Actions' },
]
const rows = computed(() => items.value.map(book => ({
  name: book.metadata.name,
  uid: book.metadata.uid,
  title: book.spec?.title ?? '',
  status: deleting.value[book.metadata.name] ? 'Deleting' : guestbookStatus(book),
  actions: '',
})))

const detail = (name: unknown) => routePath({ page: 'detail', name: String(name) })

async function remove(row: Record<string, unknown>) {
  const name = String(row.name)
  if (!(await askToDelete(name))) return
  deleteError.value = ''
  deleting.value = { ...deleting.value, [name]: true }
  try {
    await removeGuestbook(props.api, name, row.uid ? String(row.uid) : undefined)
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
    title="Guestbooks"
    subtitle="Each Guestbook is a book people sign. The book is an object of the workspace; its entries are kept in the add-on's database."
    :loaded="synced"
    :error="error || null"
    :stale="synced && !!error"
  >
    <template #actions>
      <a class="k-btn k-btn--primary" :href="href('new')" @click="go('new', $event)">
        <Plus :size="14" aria-hidden="true" /> New guestbook
      </a>
    </template>

    <InlineNotification v-if="deleteError" tone="error" :message="deleteError" dismissible @dismiss="deleteError = ''" />

    <ResourceTable
      :columns="columns"
      :rows="rows"
      aria-label="Guestbooks"
      row-key="name"
      searchable
      search-placeholder="Search guestbooks…"
      :loaded="synced"
      empty-text="No guestbooks yet. Create one and ask people to sign it."
      :row-aria-label="(row) => `Open guestbook ${String(row.name)}`"
      @row-click="(row) => go(detail(row.name))"
    >
      <template #name="{ value }">
        <a class="k-btn k-btn--ghost k-table-resource-link" :href="href(detail(value))" @click.stop="go(detail(value), $event)">{{ value }}</a>
      </template>
      <template #status="{ row }">
        <StatusBadge :status="String(row.status)" :tone="statusTone(String(row.status))" />
      </template>
      <template #actions="{ row }">
        <div class="qs-row-actions">
          <ResourceTableDeleteButton
            :label="`Delete guestbook ${String(row.name)}`"
            :busy-label="`Deleting guestbook ${String(row.name)}…`"
            :busy="!!deleting[String(row.name)]"
            :disabled="!!deleting[String(row.name)]"
            @click="remove(row)"
          />
        </div>
      </template>
    </ResourceTable>
  </ResourcePage>
</template>
