<script setup lang="ts">
// A platform service's own objects, in its workspace: what it is configured
// with. The hub does not know these kinds; the workspace's discovery names
// them, and each object is read and written as its manifest.
import { computed, onMounted, ref, useId, watch } from 'vue'
import { Plus } from 'lucide-vue-next'
import { authFetch } from '@/auth/session'
import FormSelect from '@/portalkit/FormSelect.vue'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import ResourceTable from '@/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@/portalkit/ResourceTableDeleteButton.vue'
import ResourceTableEditButton from '@/portalkit/ResourceTableEditButton.vue'
import ResourceTimestamp from '@/portalkit/ResourceTimestamp.vue'
import { confirmDialog } from '@/portalkit/confirm'
import { toast } from '@/portalkit/toast'
import { serviceProxyURL } from '@/lib/managementApi'
import ManagementYamlEditor from './ManagementYamlEditor.vue'
import {
  collectionPath,
  objectPath,
  objectTemplate,
  resourceKey,
  resourceLabel,
  resourcesFrom,
  sortResources,
  statusMessage,
  withoutManagedFields,
  type ServiceResource,
} from './managementPlatform'

const props = defineProps<{ service: string }>()

const UNREACHABLE = 'Could not reach the hub. Check your connection and try again.'
const YAML = { Accept: 'application/yaml' }

const resources = ref<ServiceResource[]>([])
const discovering = ref(false)
const discoveryError = ref('')
const selected = ref('')
const selectId = useId()

const resource = computed(() => resources.value.find(r => resourceKey(r) === selected.value) ?? null)
const options = computed(() => resources.value.map(r => ({ value: resourceKey(r), label: resourceLabel(r) })))

interface ObjectRow { key: string; name: string; namespace: string; createdAt: string }
const rows = ref<ObjectRow[]>([])
const loading = ref(false)
const loaded = ref(false)
const listError = ref<string | null>(null)

// The manifest being written: a new object, or one being edited.
const editing = ref<{ creating: boolean; namespace: string; name: string } | null>(null)
const manifest = ref('')
const namespace = ref('default')
const saving = ref(false)
const saveError = ref('')
const deleting = ref('')

function proxy(path: string): string {
  return serviceProxyURL(props.service, path)
}

async function json(path: string): Promise<unknown> {
  const resp = await authFetch(proxy(path))
  if (!resp.ok) throw new Error(await statusMessage(resp, 'Could not read the workspace\'s API'))
  return resp.json()
}

// discover reads which resources the workspace serves: the core group, and
// the preferred version of every other one.
async function discover() {
  discovering.value = true
  discoveryError.value = ''
  try {
    const groups = (await json('/apis')) as { groups?: Array<{ name?: string; preferredVersion?: { version?: string } }> }
    const versions = (groups.groups ?? [])
      .filter(group => group?.name && group.preferredVersion?.version)
      .map(group => ({ group: group.name as string, version: group.preferredVersion?.version as string }))
    const documents = await Promise.all([
      json('/api/v1').then(document => resourcesFrom('', 'v1', document as never)),
      // A group that does not answer leaves the others listed.
      ...versions.map(v => json(`/apis/${v.group}/${v.version}`).then(document => resourcesFrom(v.group, v.version, document as never)).catch(() => [])),
    ])
    resources.value = sortResources(documents.flat())
    if (!resource.value) selected.value = resources.value.length ? resourceKey(resources.value[0]) : ''
  } catch (err) {
    discoveryError.value = err instanceof Error && err.message ? err.message : UNREACHABLE
  } finally {
    discovering.value = false
  }
}

async function loadObjects() {
  const current = resource.value
  if (!current) return
  loading.value = true
  try {
    const resp = await authFetch(proxy(collectionPath(current)))
    if (resource.value !== current) return
    if (!resp.ok) {
      listError.value = await statusMessage(resp, `Could not list ${current.resource}`)
      return
    }
    const list = (await resp.json()) as { items?: Array<{ metadata?: { name?: string; namespace?: string; creationTimestamp?: string } }> }
    if (resource.value !== current) return
    rows.value = (list.items ?? []).map(item => ({
      key: `${item.metadata?.namespace ?? ''}/${item.metadata?.name ?? ''}`,
      name: item.metadata?.name ?? '',
      namespace: item.metadata?.namespace ?? '',
      createdAt: item.metadata?.creationTimestamp ?? '',
    }))
    loaded.value = true
    listError.value = null
  } catch {
    if (resource.value === current) listError.value = UNREACHABLE
  } finally {
    if (resource.value === current) loading.value = false
  }
}

watch(resource, () => {
  rows.value = []
  loaded.value = false
  listError.value = null
  editing.value = null
  void loadObjects()
})

const columns = computed(() => [
  { key: 'name', label: 'Name', primary: true, sortable: true },
  ...(resource.value?.namespaced ? [{ key: 'namespace', label: 'Namespace', sortable: true }] : []),
  { key: 'createdAt', label: 'Created' },
  { key: 'actions', label: '', ariaLabel: 'Actions' },
])
const tableRows = computed(() => rows.value as unknown as Array<Record<string, unknown>>)

function startCreate() {
  if (!resource.value) return
  saveError.value = ''
  manifest.value = objectTemplate(resource.value, namespace.value)
  editing.value = { creating: true, namespace: namespace.value, name: '' }
}

async function startEdit(row: Record<string, unknown>) {
  const current = resource.value
  if (!current) return
  saveError.value = ''
  try {
    const resp = await authFetch(proxy(objectPath(current, String(row.namespace), String(row.name))), { headers: YAML })
    if (!resp.ok) {
      toast('error', await statusMessage(resp, `Could not read ${String(row.name)}`))
      return
    }
    manifest.value = withoutManagedFields(await resp.text())
    editing.value = { creating: false, namespace: String(row.namespace), name: String(row.name) }
  } catch {
    toast('error', UNREACHABLE)
  }
}

async function save() {
  const current = resource.value
  const target = editing.value
  if (!current || !target || saving.value) return
  saving.value = true
  saveError.value = ''
  try {
    const path = target.creating ? collectionPath(current, namespace.value.trim()) : objectPath(current, target.namespace, target.name)
    const resp = await authFetch(proxy(path), {
      method: target.creating ? 'POST' : 'PUT',
      headers: { 'Content-Type': 'application/yaml' },
      body: manifest.value,
    })
    if (!resp.ok) {
      saveError.value = await statusMessage(resp, 'The workspace refused the manifest')
      return
    }
    toast('ok', target.creating ? `Created in ${props.service}'s workspace.` : `${target.name} is saved.`)
    editing.value = null
    await loadObjects()
  } catch {
    saveError.value = UNREACHABLE
  } finally {
    saving.value = false
  }
}

async function remove(row: Record<string, unknown>) {
  const current = resource.value
  if (!current || deleting.value) return
  const name = String(row.name)
  const confirmed = await confirmDialog({
    title: `Delete ${name}?`,
    message: `${current.kind || current.resource} ${name} is removed from ${props.service}'s workspace. The service stops using it.`,
    confirmLabel: 'Delete',
    danger: true,
    irreversibleMessage: 'This cannot be undone.',
  })
  if (!confirmed || deleting.value) return
  deleting.value = String(row.key)
  try {
    const resp = await authFetch(proxy(objectPath(current, String(row.namespace), name)), { method: 'DELETE' })
    if (!resp.ok && resp.status !== 404) {
      toast('error', await statusMessage(resp, `Could not delete ${name}`))
      return
    }
    toast('ok', `${name} is deleted.`)
    await loadObjects()
  } catch {
    toast('error', UNREACHABLE)
  } finally {
    deleting.value = ''
  }
}

onMounted(() => { void discover() })
</script>

<template>
  <div class="flex min-w-0 flex-col gap-3">
    <InlineNotification
      v-if="discoveryError"
      tone="error"
      title="The workspace's API could not be read"
      :message="discoveryError"
      action-label="Try again"
      :action-busy="discovering"
      @action="discover"
    />
    <template v-else>
      <div class="flex flex-wrap items-end gap-3">
        <div class="min-w-[16rem] flex-1 sm:max-w-md">
          <span :id="selectId" class="k-eyebrow">Resource</span>
          <FormSelect
            v-model="selected"
            class="mt-1"
            :options="options"
            :labelledby="selectId"
            :disabled="discovering || options.length === 0"
            :placeholder="discovering ? 'Reading the workspace\'s API…' : 'Nothing is served here yet'"
          />
        </div>
        <button v-if="resource?.writable && !editing" type="button" class="k-btn k-btn--ghost text-[12px]" @click="startCreate">
          <Plus class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
          New {{ resource.kind || 'object' }}
        </button>
      </div>

      <div v-if="editing" class="flex min-w-0 flex-col gap-2">
        <label v-if="editing.creating && resource?.namespaced" class="block sm:max-w-xs">
          <span class="k-eyebrow">Namespace</span>
          <input v-model="namespace" class="k-input mt-1 w-full font-mono text-[12px]" autocomplete="off" spellcheck="false" />
        </label>
        <ManagementYamlEditor
          v-model="manifest"
          :label="editing.creating ? `New ${resource?.kind || 'object'}` : editing.name"
          :save-label="editing.creating ? 'Create' : 'Save'"
          :busy="saving"
          :error="saveError"
          :rows="16"
          @save="save"
          @cancel="editing = null"
        />
      </div>

      <ResourceTable
        v-else-if="resource"
        variant="simple"
        :columns="columns"
        :rows="tableRows"
        :aria-label="`${resource.resource} in the workspace of ${service}`"
        row-key="key"
        sort-preference-key="railgrid:portal:management:service-objects:sort"
        :interactive="false"
        :loaded="loaded"
        :loading="loading"
        :error="listError"
        :stale="loaded && !!listError"
        retryable
        inline-empty
        :empty-text="`No ${resource.resource} in this workspace.`"
        @retry="loadObjects"
      >
        <template #name="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
        <template #namespace="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
        <template #createdAt="{ row }">
          <ResourceTimestamp :value="String(row.createdAt || '') || null" label="Created" />
        </template>
        <template #actions="{ row }">
          <div class="flex justify-end gap-1">
            <ResourceTableEditButton :label="`Edit ${String(row.name)}`" @click="startEdit(row)" />
            <ResourceTableDeleteButton :label="`Delete ${String(row.name)}`" :busy="deleting === row.key" @click="remove(row)" />
          </div>
        </template>
      </ResourceTable>
    </template>
  </div>
</template>
