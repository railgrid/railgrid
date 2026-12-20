<script setup lang="ts">
// A platform service's objects in the tenants' workspaces: what its APIs
// hold wherever a workspace binds them, read through the export's virtual
// workspace on every shard. The kinds and their columns come from the
// server (discovery and printer columns), so any service renders. Objects
// are edited and deleted here, never created: a tenant or a seed makes them.
import { computed, onMounted, ref, useId, watch } from 'vue'
import { authFetch } from '@/auth/session'
import FormSelect from '@/portalkit/FormSelect.vue'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import ResourceTable from '@/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@/portalkit/ResourceTableDeleteButton.vue'
import ResourceTableEditButton from '@/portalkit/ResourceTableEditButton.vue'
import { confirmDialog } from '@/portalkit/confirm'
import { toast } from '@/portalkit/toast'
import { organizationsURL, serviceExportURL, serviceExportsURL, workspacesURL } from '@/lib/managementApi'
import ManagementYamlEditor from './ManagementYamlEditor.vue'
import {
  TABLE,
  collectionPath,
  exportsFrom,
  objectPath,
  ownResources,
  resourceKey,
  resourceLabel,
  resourcesFrom,
  sortResources,
  statusMessage,
  tableColumns,
  tableRows,
  withoutManagedFields,
  workspaceNames,
  type ServiceExport,
  type ServiceResource,
  type TableColumn,
  type TenantObjectRow,
} from './managementPlatform'

const props = defineProps<{ service: string }>()

const UNREACHABLE = 'Could not reach the hub. Check your connection and try again.'
const YAML = { Accept: 'application/yaml' }

const exports = ref<ServiceExport[]>([])
const exportName = ref('')
const exportsLoaded = ref(false)
const exportsError = ref('')
const exportSelectId = useId()
const resourceSelectId = useId()

const currentExport = computed(() => exports.value.find(e => e.name === exportName.value) ?? null)
const exportOptions = computed(() => exports.value.map(e => ({ value: e.name, label: e.name })))

const resources = ref<ServiceResource[]>([])
const discovering = ref(false)
const discoveryError = ref('')
const selected = ref('')
const resource = computed(() => resources.value.find(r => resourceKey(r) === selected.value) ?? null)
const resourceOptions = computed(() => resources.value.map(r => ({ value: resourceKey(r), label: resourceLabel(r) })))

const rows = ref<TenantObjectRow[]>([])
const printerColumns = ref<TableColumn[]>([])
const loading = ref(false)
const loaded = ref(false)
const listError = ref<string | null>(null)
const names = ref<Record<string, string>>({})

const editing = ref<TenantObjectRow | null>(null)
const manifest = ref('')
const saving = ref(false)
const saveError = ref('')
const deleting = ref('')

function url(endpoint: number, cluster: string, apiPath: string): string {
  return serviceExportURL(props.service, exportName.value, endpoint, cluster, apiPath)
}

async function json(path: string): Promise<unknown> {
  const resp = await authFetch(url(0, '*', path))
  if (!resp.ok) throw new Error(await statusMessage(resp, 'Could not read the export\'s API'))
  return resp.json()
}

async function loadExports() {
  exportsError.value = ''
  try {
    const resp = await authFetch(serviceExportsURL(props.service))
    if (!resp.ok) {
      exportsError.value = await statusMessage(resp, 'Could not list the service\'s exports')
      return
    }
    exports.value = exportsFrom((await resp.json()) as never)
    if (!currentExport.value) exportName.value = exports.value.find(e => e.endpoints > 0)?.name ?? exports.value[0]?.name ?? ''
    exportsLoaded.value = true
  } catch {
    exportsError.value = UNREACHABLE
  }
}

// loadNames reads which organization and workspace each logical cluster is,
// for the Workspace column. Without it the column shows the cluster.
async function loadNames() {
  try {
    const resp = await authFetch(organizationsURL())
    if (!resp.ok) return
    const orgs = ((await resp.json()) as { items?: Array<{ metadata?: { name?: string }; spec?: { displayName?: string } }> }).items ?? []
    const workspaces: Record<string, never[]> = {}
    await Promise.all(orgs.map(async org => {
      const name = org.metadata?.name
      if (!name) return
      const r = await authFetch(workspacesURL(name)).catch(() => null)
      if (r?.ok) workspaces[name] = (((await r.json()) as { items?: never[] }).items ?? [])
    }))
    names.value = workspaceNames(orgs, workspaces)
  } catch {
    // The column falls back to the cluster.
  }
}

// discover reads which of the service's own resources the export serves.
async function discover() {
  const exp = currentExport.value
  resources.value = []
  selected.value = ''
  discoveryError.value = ''
  if (!exp || exp.endpoints === 0) return
  discovering.value = true
  try {
    const groups = (await json('/apis')) as { groups?: Array<{ name?: string; preferredVersion?: { version?: string } }> }
    const versions = (groups.groups ?? [])
      .filter(group => group?.name && group.preferredVersion?.version)
      .map(group => ({ group: group.name as string, version: group.preferredVersion?.version as string }))
    const documents = await Promise.all(
      versions.map(v => json(`/apis/${v.group}/${v.version}`).then(document => resourcesFrom(v.group, v.version, document as never)).catch(() => [])),
    )
    if (currentExport.value !== exp) return
    resources.value = sortResources(ownResources(documents.flat()))
    selected.value = resources.value.length ? resourceKey(resources.value[0]) : ''
  } catch (err) {
    discoveryError.value = err instanceof Error && err.message ? err.message : UNREACHABLE
  } finally {
    discovering.value = false
  }
}

// loadObjects lists the resource in every workspace, on every shard.
async function loadObjects() {
  const current = resource.value
  const exp = currentExport.value
  if (!current || !exp) return
  loading.value = true
  try {
    const tables = await Promise.all(Array.from({ length: exp.endpoints }, async (_, endpoint) => {
      const resp = await authFetch(url(endpoint, '*', collectionPath(current)), { headers: { Accept: TABLE } })
      if (!resp.ok) throw new Error(await statusMessage(resp, `Could not list ${current.resource}`))
      return { endpoint, table: (await resp.json()) as never }
    }))
    if (resource.value !== current) return
    printerColumns.value = tableColumns(tables[0]?.table ?? null)
    rows.value = tables.flatMap(({ endpoint, table }) => tableRows(table, endpoint))
    loaded.value = true
    listError.value = null
  } catch (err) {
    if (resource.value === current) listError.value = err instanceof Error && err.message ? err.message : UNREACHABLE
  } finally {
    if (resource.value === current) loading.value = false
  }
}

watch(currentExport, () => { void discover() })
watch(resource, () => {
  rows.value = []
  printerColumns.value = []
  loaded.value = false
  listError.value = null
  editing.value = null
  void loadObjects()
})

function workspaceOf(cluster: string): string {
  return names.value[cluster] ?? cluster
}

const columns = computed(() => [
  { key: 'workspace', label: 'Workspace', primary: true, sortable: true },
  ...(resource.value?.namespaced ? [{ key: 'namespace', label: 'Namespace', sortable: true }] : []),
  { key: 'name', label: 'Name', sortable: true },
  ...printerColumns.value.map(c => ({ key: c.key, label: c.label, sortable: true })),
  { key: 'actions', label: '', ariaLabel: 'Actions' },
])
const sortPreferenceKey = computed(() => selected.value
  ? `railgrid:portal:management:service-tenant-objects:${encodeURIComponent(selected.value)}:sort`
  : undefined)
const tableData = computed(() => rows.value.map(row => ({
  ...row.cells,
  key: row.key,
  workspace: workspaceOf(row.cluster),
  cluster: row.cluster,
  namespace: row.namespace,
  name: row.name,
})) as Array<Record<string, unknown>>)

function rowOf(record: Record<string, unknown>): TenantObjectRow | null {
  return rows.value.find(row => row.key === record.key) ?? null
}

async function startEdit(record: Record<string, unknown>) {
  const current = resource.value
  const row = rowOf(record)
  if (!current || !row) return
  saveError.value = ''
  try {
    const resp = await authFetch(url(row.endpoint, row.cluster, objectPath(current, row.namespace, row.name)), { headers: YAML })
    if (!resp.ok) {
      toast('error', await statusMessage(resp, `Could not read ${row.name}`))
      return
    }
    manifest.value = withoutManagedFields(await resp.text())
    editing.value = row
  } catch {
    toast('error', UNREACHABLE)
  }
}

async function save() {
  const current = resource.value
  const row = editing.value
  if (!current || !row || saving.value) return
  saving.value = true
  saveError.value = ''
  try {
    const resp = await authFetch(url(row.endpoint, row.cluster, objectPath(current, row.namespace, row.name)), {
      method: 'PUT',
      headers: { 'Content-Type': 'application/yaml' },
      body: manifest.value,
    })
    if (!resp.ok) {
      saveError.value = await statusMessage(resp, 'The workspace refused the manifest')
      return
    }
    toast('ok', `${row.name} in ${workspaceOf(row.cluster)} is saved.`)
    editing.value = null
    await loadObjects()
  } catch {
    saveError.value = UNREACHABLE
  } finally {
    saving.value = false
  }
}

async function remove(record: Record<string, unknown>) {
  const current = resource.value
  const row = rowOf(record)
  if (!current || !row || deleting.value) return
  const confirmed = await confirmDialog({
    title: `Delete ${row.name}?`,
    message: `${current.kind || current.resource} ${row.name} is removed from ${workspaceOf(row.cluster)}. A seed that made it may make it again.`,
    confirmLabel: 'Delete',
    danger: true,
    irreversibleMessage: 'This cannot be undone.',
  })
  if (!confirmed || deleting.value) return
  deleting.value = row.key
  try {
    const resp = await authFetch(url(row.endpoint, row.cluster, objectPath(current, row.namespace, row.name)), { method: 'DELETE' })
    if (!resp.ok && resp.status !== 404) {
      toast('error', await statusMessage(resp, `Could not delete ${row.name}`))
      return
    }
    toast('ok', `${row.name} is deleted.`)
    await loadObjects()
  } catch {
    toast('error', UNREACHABLE)
  } finally {
    deleting.value = ''
  }
}

onMounted(() => {
  void loadNames()
  void loadExports()
})
</script>

<template>
  <div class="flex min-w-0 flex-col gap-3">
    <InlineNotification
      v-if="exportsError"
      tone="error"
      title="The service's exports could not be read"
      :message="exportsError"
      action-label="Try again"
      @action="loadExports"
    />
    <p v-else-if="exportsLoaded && exports.length === 0" class="text-[12px] text-text-secondary">
      The service exports no API yet, so no team workspace holds its objects.
    </p>
    <template v-else>
      <div class="flex flex-wrap items-end gap-3">
        <div class="min-w-[14rem] flex-1 sm:max-w-xs">
          <span :id="exportSelectId" class="k-eyebrow">Export</span>
          <FormSelect
            v-model="exportName"
            class="mt-1"
            :options="exportOptions"
            :labelledby="exportSelectId"
            :disabled="exportOptions.length < 2"
            placeholder="Reading the exports…"
          />
        </div>
        <div class="min-w-[16rem] flex-1 sm:max-w-md">
          <span :id="resourceSelectId" class="k-eyebrow">Resource</span>
          <FormSelect
            v-model="selected"
            class="mt-1"
            :options="resourceOptions"
            :labelledby="resourceSelectId"
            :disabled="discovering || resourceOptions.length === 0"
            :placeholder="discovering ? 'Reading the export\'s API…' : 'Nothing is served yet'"
          />
        </div>
      </div>

      <p v-if="currentExport && currentExport.endpoints === 0" class="text-[12px] text-text-secondary" role="status">
        kcp has not published an endpoint for {{ currentExport.name }} yet.
      </p>
      <InlineNotification
        v-else-if="discoveryError"
        tone="error"
        title="The export's API could not be read"
        :message="discoveryError"
        action-label="Try again"
        :action-busy="discovering"
        @action="discover"
      />

      <ManagementYamlEditor
        v-else-if="editing"
        v-model="manifest"
        :label="`${editing.name} in ${workspaceOf(editing.cluster)}`"
        save-label="Save"
        :busy="saving"
        :error="saveError"
        :rows="16"
        @save="save"
        @cancel="editing = null"
      />

      <ResourceTable
        v-else-if="resource"
        variant="simple"
        :columns="columns"
        :rows="tableData"
        :aria-label="`${resource.resource} in the team workspaces`"
        row-key="key"
        :sort-preference-key="sortPreferenceKey"
        :interactive="false"
        :loaded="loaded"
        :loading="loading"
        :error="listError"
        :stale="loaded && !!listError"
        retryable
        inline-empty
        :empty-text="`No team workspace holds ${resource.resource}.`"
        @retry="loadObjects"
      >
        <template #workspace="{ row }">
          <span :title="String(row.cluster)">{{ row.workspace }}</span>
        </template>
        <template #name="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
        <template #namespace="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
        <template #actions="{ row }">
          <div class="flex justify-end gap-1">
            <ResourceTableEditButton :label="`Edit ${String(row.name)} in ${String(row.workspace)}`" @click="startEdit(row)" />
            <ResourceTableDeleteButton :label="`Delete ${String(row.name)} in ${String(row.workspace)}`" :busy="deleting === row.key" @click="remove(row)" />
          </div>
        </template>
      </ResourceTable>
    </template>
  </div>
</template>
