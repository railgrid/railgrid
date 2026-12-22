<script setup lang="ts">
// What every team workspace gets without anyone binding it: the APIs bound
// into it and the objects created there. A seed is written as its manifest;
// the hub says whether it applies it.
import { computed, onMounted, ref, useId, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { Plus } from 'lucide-vue-next'
import { authFetch } from '@/auth/session'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import ResourceTable from '@/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@/portalkit/ResourceTableDeleteButton.vue'
import ResourceTableEditButton from '@/portalkit/ResourceTableEditButton.vue'
import ResourceTableExpandButton from '@/portalkit/ResourceTableExpandButton.vue'
import ResourceTimestamp from '@/portalkit/ResourceTimestamp.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import { confirmDialog } from '@/portalkit/confirm'
import { timestampSortValue } from '@/portalkit/timestamp'
import { toast } from '@/portalkit/toast'
import { SERVICE_WORKSPACE_PREFIX, workspaceSeedsURL, type ManagementSeedRow, type SeedStatus } from '@/lib/managementApi'
import { useManagementResourcesStore } from '@/stores/managementResources'
import ManagementSectionHeader from './ManagementSectionHeader.vue'
import ManagementYamlEditor from './ManagementYamlEditor.vue'
import { countLabel, matchingCount, queryParam } from './managementList'
import { starterSeed, statusMessage } from './managementPlatform'

const store = useManagementResourcesStore()
const route = useRoute()
const router = useRouter()
const UNREACHABLE = 'Could not reach the hub. Check your connection and try again.'

// A link from the Services page arrives as ?q=<seed> or ?new=<service>.
const query = ref(queryParam(route.query.q))
watch(() => route.query.q, value => { query.value = queryParam(value) })

const expanded = ref<string | null>(null)
const detailsPrefix = `management-seed-${useId()}`

// The manifest being written: a new seed ('' as its name) or an existing one.
const editing = ref<string | null>(null)
const manifest = ref('')
const saving = ref(false)
const saveError = ref('')
const deleting = ref('')

const searchKeys = ['name', 'scopeLabel', 'status', 'exports', 'addonsText']
const columns = [
  { key: 'expand', label: '', ariaLabel: 'Details' },
  { key: 'name', label: 'Seed', primary: true, sortable: true },
  { key: 'scopeLabel', label: 'Scope', sortable: true },
  { key: 'addonCount', label: 'Add-ons', align: 'end' as const, sortable: true },
  { key: 'bindingCount', label: 'Bindings', align: 'end' as const, sortable: true },
  { key: 'objectCount', label: 'Objects', align: 'end' as const, sortable: true },
  { key: 'status', label: 'Status', sortable: true },
  { key: 'createdAt', label: 'Created', sortable: true, sortValue: (row: Record<string, unknown>) => timestampSortValue(String(row.createdAt ?? '')) },
  { key: 'actions', label: '', ariaLabel: 'Actions' },
]
const bindingColumns = [
  { key: 'name', label: 'Binding', primary: true },
  { key: 'exportPath', label: 'Export workspace' },
  { key: 'exportName', label: 'Export' },
  { key: 'tenantAccess', label: 'Member access' },
  { key: 'claims', label: 'Claims', align: 'end' as const },
]
const objectColumns = [
  { key: 'name', label: 'Object', primary: true },
  { key: 'kind', label: 'Kind' },
  { key: 'namespace', label: 'Namespace' },
  { key: 'gated', label: 'Created' },
]

const rows = computed(() => store.seeds.rows.map(seed => ({
  ...seed,
  scopeLabel: seed.initialWorkspacesOnly ? 'Starter workspaces' : 'Every workspace',
  addonCount: seed.addons.length,
  addonsText: seed.addons.join(' '),
  bindingCount: seed.bindings.length,
  objectCount: seed.objects.length,
  exports: seed.exportPaths.join(' '),
}) as Record<string, unknown>))

const count = computed(() => countLabel(
  matchingCount(rows.value, query.value, searchKeys),
  rows.value.length,
  { one: 'seed', other: 'seeds' },
  store.seeds.loaded,
))

function tone(status: unknown): 'success' | 'warning' | 'muted' {
  return (status as SeedStatus) === 'Accepted' ? 'success' : (status as SeedStatus) === 'Refused' ? 'warning' : 'muted'
}

function seed(row: Record<string, unknown>): ManagementSeedRow {
  return row as unknown as ManagementSeedRow
}

function table<T>(items: T[]): Array<Record<string, unknown>> {
  return items as unknown as Array<Record<string, unknown>>
}

// serviceOf names the platform service whose workspace a path is, or ''.
function serviceOf(path: unknown): string {
  const value = String(path ?? '')
  return value.startsWith(SERVICE_WORKSPACE_PREFIX) ? value.slice(SERVICE_WORKSPACE_PREFIX.length) : ''
}

function toggle(row: Record<string, unknown>) {
  const name = String(row.name)
  expanded.value = expanded.value === name ? null : name
}

function refresh() {
  void store.loadSeeds()
}

function startCreate(service = '') {
  saveError.value = ''
  manifest.value = starterSeed(service)
  editing.value = ''
}

async function startEdit(row: Record<string, unknown>) {
  const name = String(row.name)
  saveError.value = ''
  try {
    const resp = await authFetch(workspaceSeedsURL(name), { headers: { Accept: 'application/yaml' } })
    if (!resp.ok) {
      toast('error', await statusMessage(resp, `Could not read ${name}`))
      return
    }
    manifest.value = await resp.text()
    editing.value = name
  } catch {
    toast('error', UNREACHABLE)
  }
}

function cancel() {
  editing.value = null
  if (route.query.new !== undefined) void router.replace({ query: { ...route.query, new: undefined } })
}

async function save() {
  if (editing.value === null || saving.value) return
  const name = editing.value
  saving.value = true
  saveError.value = ''
  try {
    const resp = await authFetch(workspaceSeedsURL(name), {
      method: name ? 'PUT' : 'POST',
      headers: { 'Content-Type': 'application/yaml' },
      body: manifest.value,
    })
    if (!resp.ok) {
      saveError.value = await statusMessage(resp, 'The hub refused the seed')
      return
    }
    const saved = await resp.clone().json().catch(() => null) as { spec?: { initialWorkspacesOnly?: boolean } } | null
    const scopeText = saved?.spec?.initialWorkspacesOnly
      ? "once to each new organization's starter workspace."
      : 'to every team workspace.'
    toast('ok', name ? `${name} is saved. The hub applies it ${scopeText}` : `The seed is created. The hub applies it ${scopeText}`)
    cancel()
    await store.loadSeeds()
    // The hub's verdict follows within a moment.
    window.setTimeout(() => { void store.loadSeeds() }, 2000)
  } catch {
    saveError.value = UNREACHABLE
  } finally {
    saving.value = false
  }
}

async function remove(row: Record<string, unknown>) {
  const name = String(row.name)
  if (deleting.value) return
  const message = row.initialWorkspacesOnly
    ? 'New organizations no longer get what this seed declares. Add-ons and objects already created in existing starter workspaces stay there.'
    : 'What this seed bound and created is removed from every team workspace before the seed is deleted.'
  const confirmed = await confirmDialog({
    title: `Delete ${name}?`,
    message,
    confirmLabel: 'Delete',
    danger: true,
  })
  if (!confirmed || deleting.value) return
  deleting.value = name
  try {
    const resp = await authFetch(workspaceSeedsURL(name), { method: 'DELETE' })
    if (!resp.ok && resp.status !== 404) {
      toast('error', await statusMessage(resp, `Could not delete ${name}`))
      return
    }
    toast('ok', `${name} is deleted.`)
    if (expanded.value === name) expanded.value = null
    await store.loadSeeds()
  } catch {
    toast('error', UNREACHABLE)
  } finally {
    deleting.value = ''
  }
}

onMounted(() => {
  refresh()
  if (route.query.new !== undefined) startCreate(queryParam(route.query.new))
})
</script>

<template>
  <section aria-labelledby="management-seeds-title">
    <ManagementSectionHeader path="seeds" :count="count" :loading="store.seeds.loading" @refresh="refresh" />

    <div v-if="editing !== null" class="mb-4">
      <ManagementYamlEditor
        v-model="manifest"
        :label="editing ? `WorkspaceSeed ${editing}` : 'New WorkspaceSeed'"
        :save-label="editing ? 'Save seed' : 'Create seed'"
        :busy="saving"
        :error="saveError"
        :rows="26"
        @save="save"
        @cancel="cancel"
      />
    </div>
    <div v-else class="mb-4 flex flex-wrap items-center gap-3">
      <button type="button" class="k-btn k-btn--primary text-[12px]" @click="startCreate()">
        <Plus class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        New seed
      </button>
      <p class="min-w-0 flex-1 text-[11px] text-text-muted">
        A seed applies to every team workspace, or once to each new organization's starter workspace when initialWorkspacesOnly is set.
      </p>
    </div>

    <ResourceTable
      v-model:query="query"
      :columns="columns"
      :rows="rows"
      aria-label="Workspace seeds"
      row-key="name"
      :interactive="false"
      :loaded="store.seeds.loaded"
      :loading="store.seeds.loading"
      :error="store.seeds.error"
      :stale="store.seeds.loaded && !!store.seeds.error"
      retryable
      searchable
      search-placeholder="Search seeds…"
      :search-keys="searchKeys"
      :default-sort="{ key: 'name', direction: 'asc' }"
      sort-preference-key="railgrid:portal:management:seeds:sort"
      empty-text="No seeds yet. Team workspaces hold only what their members bind."
      search-empty-text="No seeds match your search."
      @retry="store.loadSeeds()"
    >
      <template #expand="{ row }">
        <ResourceTableExpandButton
          :expanded="expanded === row.name"
          :label="`Show what ${String(row.name)} declares`"
          :expanded-label="`Hide what ${String(row.name)} declares`"
          :controls="`${detailsPrefix}-${String(row.name)}`"
          @click="toggle(row)"
        />
      </template>
      <template #name="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
      <template #scopeLabel="{ value }">
        <span class="k-badge k-badge--muted k-badge--label">{{ value }}</span>
      </template>
      <template #addonCount="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
      <template #bindingCount="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
      <template #objectCount="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
      <template #status="{ row }">
        <span :title="String(row.statusMessage || '') || undefined">
          <StatusBadge :status="String(row.status)" :tone="tone(row.status)" />
        </span>
      </template>
      <template #createdAt="{ row }">
        <ResourceTimestamp :value="String(row.createdAt || '') || null" label="Seed created" />
      </template>
      <template #actions="{ row }">
        <div class="flex justify-end gap-1">
          <ResourceTableEditButton :label="`Edit ${String(row.name)}`" :disabled="editing !== null" @click="startEdit(row)" />
          <ResourceTableDeleteButton :label="`Delete ${String(row.name)}`" :busy="deleting === row.name" @click="remove(row)" />
        </div>
      </template>
      <template #after-row="{ row, columnCount }">
        <tr v-if="expanded === row.name" :id="`${detailsPrefix}-${String(row.name)}`" class="k-table__detail-row">
          <td :colspan="columnCount" class="k-table__detail-cell">
            <div class="flex min-w-0 flex-col gap-4">
              <InlineNotification
                v-if="row.status === 'Refused'"
                tone="warning"
                title="The hub does not apply this seed"
                :message="String(row.statusMessage || 'Its spec is not valid.')"
              />
              <div v-if="seed(row).initialWorkspacesOnly || seed(row).addons.length > 0" class="min-w-0">
                <h3 class="k-eyebrow mb-2">Add-ons bound in new starter workspaces</h3>
                <div v-if="seed(row).addons.length > 0" class="flex flex-wrap gap-2">
                  <RouterLink
                    v-for="addon in seed(row).addons"
                    :key="addon"
                    class="k-badge k-badge--muted k-cell-mono normal-case tracking-normal text-accent hover:underline"
                    :to="{ path: '/management/addons', query: { q: addon } }"
                  >{{ addon }}</RouterLink>
                </div>
                <p v-else class="text-[12px] text-text-muted">This seed binds no add-ons.</p>
              </div>
              <div class="min-w-0">
                <h3 class="k-eyebrow mb-2">{{ seed(row).initialWorkspacesOnly ? 'Bound in new starter workspaces' : 'Bound into every team workspace' }}</h3>
                <ResourceTable
                  variant="simple"
                  :columns="bindingColumns"
                  :rows="table(seed(row).bindings)"
                  :aria-label="`Bindings of ${String(row.name)}`"
                  row-key="name"
                  :interactive="false"
                  loaded
                  inline-empty
                  empty-text="This seed binds nothing."
                >
                  <template #name="{ value }"><span class="k-cell-mono">seed-{{ value }}</span></template>
                  <template #exportPath="{ value }">
                    <RouterLink v-if="serviceOf(value)" class="k-cell-mono text-accent hover:underline" :to="{ path: '/management/services', query: { q: serviceOf(value) } }">{{ value }}</RouterLink>
                    <span v-else class="k-cell-mono">{{ value }}</span>
                  </template>
                  <template #exportName="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
                  <template #tenantAccess="{ value }">
                    <span class="k-badge k-badge--muted k-badge--label">{{ value === 'ReadOnly' ? 'Read only' : value === 'None' ? 'None' : 'Read and write' }}</span>
                  </template>
                  <template #claims="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
                </ResourceTable>
              </div>
              <div class="min-w-0">
                <h3 class="k-eyebrow mb-2">{{ seed(row).initialWorkspacesOnly ? 'Created once in new starter workspaces' : 'Created in every team workspace' }}</h3>
                <ResourceTable
                  variant="simple"
                  :columns="objectColumns"
                  :rows="table(seed(row).objects)"
                  :aria-label="`Objects of ${String(row.name)}`"
                  row-key="name"
                  :interactive="false"
                  loaded
                  inline-empty
                  empty-text="This seed creates nothing."
                >
                  <template #name="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
                  <template #namespace="{ value }">
                    <span v-if="value" class="k-cell-mono">{{ value }}</span>
                    <span v-else class="text-text-muted">—</span>
                  </template>
                  <template #gated="{ value }">
                    <span class="text-text-secondary">{{ value ? 'Where its add-on is bound' : seed(row).initialWorkspacesOnly ? 'New starter workspaces' : 'Everywhere' }}</span>
                  </template>
                </ResourceTable>
              </div>
            </div>
          </td>
        </tr>
      </template>
    </ResourceTable>
  </section>
</template>

<style scoped>
:deep(.k-table__heading) {
  white-space: nowrap;
}
</style>
