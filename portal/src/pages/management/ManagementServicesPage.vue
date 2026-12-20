<script setup lang="ts">
// The platform services that are not add-ons. Each has a workspace of its
// own, where its installer puts its API and where it is configured; a seed
// then gives that API to every team workspace. Expanding a row shows the
// service's kubeconfig and its own objects.
import { computed, onMounted, ref, useId, watch } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import { Download, Loader2, Plus } from 'lucide-vue-next'
import { authFetch } from '@/auth/session'
import CopyValue from '@/portalkit/CopyValue.vue'
import ResourceTable from '@/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@/portalkit/ResourceTableDeleteButton.vue'
import ResourceTableExpandButton from '@/portalkit/ResourceTableExpandButton.vue'
import ResourceTimestamp from '@/portalkit/ResourceTimestamp.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import { confirmDialog } from '@/portalkit/confirm'
import { timestampSortValue } from '@/portalkit/timestamp'
import { toast } from '@/portalkit/toast'
import { seedsOfService, serviceKubeconfigURL, systemWorkspacesURL, type Readiness } from '@/lib/managementApi'
import { useManagementResourcesStore } from '@/stores/managementResources'
import ManagementSectionHeader from './ManagementSectionHeader.vue'
import ManagementServiceObjects from './ManagementServiceObjects.vue'
import ManagementServiceTenantObjects from './ManagementServiceTenantObjects.vue'
import Tabs from '@/portalkit/Tabs.vue'
import { countLabel, matchingCount, queryParam } from './managementList'
import { nameProblem, serviceManifest, statusMessage } from './managementPlatform'

const store = useManagementResourcesStore()
const UNREACHABLE = 'Could not reach the hub. Check your connection and try again.'

// A link from the Seeds page arrives as ?q=<service>.
const route = useRoute()
const query = ref(queryParam(route.query.q))
watch(() => route.query.q, value => { query.value = queryParam(value) })
const expanded = ref<string | null>(null)

// What an expanded service shows of its objects: its own workspace's (what it
// is configured with) or the team workspaces' (what its APIs hold there).
type ObjectTab = 'workspace' | 'tenants'
const objectTab = ref<ObjectTab>('workspace')
const objectTabs = [
  { id: 'workspace', label: 'Objects in the workspace' },
  { id: 'tenants', label: 'In team workspaces' },
] as const
watch(expanded, () => { objectTab.value = 'workspace' })
const detailsPrefix = `management-service-${useId()}`

const name = ref('')
const displayName = ref('')
const creating = ref(false)
const deleting = ref('')
const downloading = ref('')

const problem = computed(() => nameProblem(name.value.trim()))
const canCreate = computed(() => !!name.value.trim() && !problem.value && !creating.value)

const searchKeys = ['name', 'displayName', 'workspacePath', 'readiness']
const columns = [
  { key: 'expand', label: '', ariaLabel: 'Details' },
  { key: 'name', label: 'Service', primary: true, sortable: true },
  { key: 'displayName', label: 'Display name', sortable: true },
  { key: 'readiness', label: 'Status', sortable: true },
  { key: 'seedCount', label: 'Seeds', align: 'end' as const, sortable: true },
  { key: 'createdAt', label: 'Created', sortable: true, sortValue: (row: Record<string, unknown>) => timestampSortValue(String(row.createdAt ?? '')) },
  { key: 'actions', label: '', ariaLabel: 'Actions' },
]

const rows = computed(() => store.services.rows.map(service => {
  const seeds = seedsOfService(service, store.seeds.rows)
  return { ...service, seeds, seedCount: seeds.length } as Record<string, unknown>
}))

const count = computed(() => countLabel(
  matchingCount(rows.value, query.value, searchKeys),
  rows.value.length,
  { one: 'service', other: 'services' },
  store.services.loaded,
))

function tone(row: Record<string, unknown>): 'success' | 'warning' | 'muted' {
  if (row.deleting) return 'muted'
  const status = row.readiness as Readiness
  return status === 'Ready' ? 'success' : status === 'Not ready' ? 'warning' : 'muted'
}

function statusLabel(row: Record<string, unknown>): string {
  if (row.deleting) return 'Deleting'
  return row.readiness === 'Unknown' ? 'Provisioning' : String(row.readiness)
}

function toggle(row: Record<string, unknown>) {
  const service = String(row.name)
  expanded.value = expanded.value === service ? null : service
}

function refresh() {
  void store.loadServices()
  void store.loadSeeds()
}

async function create() {
  if (!canCreate.value) return
  creating.value = true
  const service = name.value.trim()
  try {
    const resp = await authFetch(systemWorkspacesURL(), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: serviceManifest(service, displayName.value),
    })
    if (!resp.ok) {
      toast('error', await statusMessage(resp, `Could not create ${service}`))
      return
    }
    toast('ok', `${service} is being provisioned.`)
    name.value = ''
    displayName.value = ''
    expanded.value = service
    await store.loadServices()
    // The hub provisions the workspace within a few seconds.
    window.setTimeout(() => { void store.loadServices() }, 3000)
  } catch {
    toast('error', UNREACHABLE)
  } finally {
    creating.value = false
  }
}

async function remove(row: Record<string, unknown>) {
  const service = String(row.name)
  if (deleting.value) return
  const confirmed = await confirmDialog({
    title: `Delete ${service}?`,
    message: `The workspace ${String(row.workspacePath || service)} is deleted with everything in it: the service's APIs, its configuration and its credentials.`,
    confirmLabel: 'Delete',
    danger: true,
    verificationText: service,
    verificationLabel: 'Type the service\'s name to confirm',
    irreversibleMessage: 'This cannot be undone.',
  })
  if (!confirmed || deleting.value) return
  deleting.value = service
  try {
    const resp = await authFetch(systemWorkspacesURL(service), { method: 'DELETE' })
    if (!resp.ok && resp.status !== 404) {
      toast('error', await statusMessage(resp, `Could not delete ${service}`))
      return
    }
    toast('ok', `${service} is being deleted.`)
    if (expanded.value === service) expanded.value = null
    await store.loadServices()
  } catch {
    toast('error', UNREACHABLE)
  } finally {
    deleting.value = ''
  }
}

// The kubeconfig is a credential: it is fetched with the manager's session
// and handed to the browser as a file, never shown.
async function downloadKubeconfig(service: string) {
  if (downloading.value) return
  downloading.value = service
  try {
    const resp = await authFetch(serviceKubeconfigURL(service))
    if (!resp.ok) {
      toast('error', await statusMessage(resp, `Could not read the kubeconfig of ${service}`))
      return
    }
    const url = URL.createObjectURL(await resp.blob())
    const link = document.createElement('a')
    link.href = url
    link.download = `${service}-kubeconfig.yaml`
    link.click()
    URL.revokeObjectURL(url)
  } catch {
    toast('error', UNREACHABLE)
  } finally {
    downloading.value = ''
  }
}

onMounted(refresh)
</script>

<template>
  <section aria-labelledby="management-services-title">
    <ManagementSectionHeader path="services" :count="count" :loading="store.services.loading" @refresh="refresh" />

    <form class="mb-4 grid gap-3 sm:grid-cols-[1fr_2fr_auto] sm:items-end" aria-label="New service" @submit.prevent="create">
      <label class="block min-w-0">
        <span class="k-eyebrow">Name</span>
        <input v-model="name" class="k-input mt-1 w-full font-mono text-[12px]" placeholder="switchboard" autocomplete="off" spellcheck="false" :aria-invalid="!!problem || undefined" />
      </label>
      <label class="block min-w-0">
        <span class="k-eyebrow">Display name</span>
        <input v-model="displayName" class="k-input mt-1 w-full text-[12px]" placeholder="Switchboard" maxlength="128" />
      </label>
      <button type="submit" class="k-btn k-btn--primary text-[12px]" :disabled="!canCreate">
        <Loader2 v-if="creating" class="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
        <Plus v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        Create service
      </button>
      <p v-if="problem" class="text-[11px] text-danger sm:col-span-3" role="alert">{{ problem }}</p>
    </form>

    <ResourceTable
      v-model:query="query"
      :columns="columns"
      :rows="rows"
      aria-label="Platform services"
      row-key="name"
      :interactive="false"
      :loaded="store.services.loaded"
      :loading="store.services.loading"
      :error="store.services.error"
      :stale="store.services.loaded && !!store.services.error"
      retryable
      searchable
      search-placeholder="Search services…"
      :search-keys="searchKeys"
      :default-sort="{ key: 'name', direction: 'asc' }"
      sort-preference-key="railgrid:portal:management:services:sort"
      empty-text="No platform services yet. Create one to give a service that is not an add-on a workspace of its own."
      search-empty-text="No services match your search."
      @retry="store.loadServices()"
    >
      <template #expand="{ row }">
        <ResourceTableExpandButton
          :expanded="expanded === row.name"
          :label="`Show details of ${String(row.name)}`"
          :expanded-label="`Hide details of ${String(row.name)}`"
          :controls="`${detailsPrefix}-${String(row.name)}`"
          @click="toggle(row)"
        />
      </template>
      <template #name="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
      <template #displayName="{ value }">
        <span v-if="value">{{ value }}</span>
        <span v-else class="text-text-muted">—</span>
      </template>
      <template #readiness="{ row }">
        <span :title="String(row.readinessMessage || '') || undefined">
          <StatusBadge :status="statusLabel(row)" :tone="tone(row)" />
        </span>
      </template>
      <template #seedCount="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
      <template #createdAt="{ row }">
        <ResourceTimestamp :value="String(row.createdAt || '') || null" label="Service created" />
      </template>
      <template #actions="{ row }">
        <div class="flex justify-end">
          <ResourceTableDeleteButton
            :label="Number(row.seedCount) > 0 ? `${String(row.name)} is referenced by a seed and cannot be deleted` : `Delete ${String(row.name)}`"
            :busy="deleting === row.name"
            :disabled="Number(row.seedCount) > 0 || !!row.deleting"
            @click="remove(row)"
          />
        </div>
      </template>
      <template #after-row="{ row, columnCount }">
        <tr v-if="expanded === row.name" :id="`${detailsPrefix}-${String(row.name)}`" class="k-table__detail-row">
          <td :colspan="columnCount" class="k-table__detail-cell">
            <div class="flex min-w-0 flex-col gap-4">
              <p v-if="row.readiness !== 'Ready'" class="text-[12px] text-text-secondary" role="status">
                {{ String(row.readinessMessage || '') || 'The hub is provisioning the workspace. Refresh in a moment.' }}
              </p>
              <template v-else>
                <div class="min-w-0">
                  <h3 class="k-eyebrow mb-1">Workspace</h3>
                  <CopyValue :value="String(row.workspacePath)" :label="`Copy the workspace path of ${String(row.name)}`" />
                  <p class="mt-1 text-[11px] text-text-muted">A seed names this path as the workspace of the service's exports.</p>
                </div>
                <div class="flex flex-wrap items-center gap-x-4 gap-y-2">
                  <button type="button" class="k-btn k-btn--ghost text-[12px]" :disabled="downloading === row.name" @click="downloadKubeconfig(String(row.name))">
                    <Loader2 v-if="downloading === row.name" class="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
                    <Download v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                    Download kubeconfig
                  </button>
                  <p class="min-w-0 flex-1 text-[11px] text-text-muted">
                    It administers this workspace and nothing else, and does not expire. The service's installer runs with it.
                  </p>
                </div>
                <div class="text-[12px] text-text-secondary">
                  <template v-if="(row.seeds as string[]).length">
                    Given to every team workspace by
                    <template v-for="(seed, index) in (row.seeds as string[])" :key="seed">
                      <RouterLink class="text-accent hover:underline" :to="{ path: '/management/seeds', query: { q: seed } }">{{ seed }}</RouterLink><span v-if="index < (row.seeds as string[]).length - 1">, </span>
                    </template>.
                  </template>
                  <template v-else>
                    No seed gives this service to team workspaces yet.
                    <RouterLink class="text-accent hover:underline" :to="{ path: '/management/seeds', query: { new: String(row.name) } }">Write one</RouterLink>.
                  </template>
                </div>
                <div class="min-w-0">
                  <Tabs
                    :tabs="objectTabs"
                    :active="objectTab"
                    variant="secondary"
                    :aria-label="`Objects of ${String(row.name)}`"
                    @select="(id) => { objectTab = id as ObjectTab }"
                  />
                  <div class="mt-3">
                    <ManagementServiceObjects v-if="objectTab === 'workspace'" :service="String(row.name)" />
                    <ManagementServiceTenantObjects v-else :service="String(row.name)" />
                  </div>
                </div>
              </template>
            </div>
          </td>
        </tr>
      </template>
    </ResourceTable>
  </section>
</template>
