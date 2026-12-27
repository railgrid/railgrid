<script setup lang="ts">
// Every user account on the platform. Platform managers may delete non-manager
// accounts (with server-side sole-admin and billing guards).
import { computed, onMounted, ref } from 'vue'
import { authFetch } from '@/auth/session'
import ResourceTable from '@/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@/portalkit/ResourceTableDeleteButton.vue'
import ResourceTimestamp from '@/portalkit/ResourceTimestamp.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import { confirmDialog } from '@/portalkit/confirm'
import { timestampSortValue } from '@/portalkit/timestamp'
import { toast } from '@/portalkit/toast'
import { usersURL } from '@/lib/managementApi'
import { useManagementResourcesStore } from '@/stores/managementResources'
import ManagementSectionHeader from './ManagementSectionHeader.vue'
import { countLabel, matchingCount } from './managementList'
import { statusMessage } from './managementPlatform'

const store = useManagementResourcesStore()
const UNREACHABLE = 'Could not reach the hub. Check your connection and try again.'
const query = ref('')
const deleting = ref('')

const searchKeys = ['email', 'displayName', 'rbacIdentity', 'name', 'personalOrg', 'personalOrgName', 'status']
const columns = [
  { key: 'email', label: 'Email', primary: true, sortable: true },
  { key: 'displayName', label: 'Name', sortable: true },
  { key: 'rbacIdentity', label: 'RBAC identity' },
  { key: 'status', label: 'Status', sortable: true },
  { key: 'lastLogin', label: 'Last login', sortable: true, sortValue: (row: Record<string, unknown>) => timestampSortValue(String(row.lastLogin ?? '')) },
  { key: 'quota', label: 'Organization quota', sortable: true, sortValue: (row: Record<string, unknown>) => row.organizationQuota as number | null },
  { key: 'personalOrg', label: 'Personal organization' },
  { key: 'createdAt', label: 'Created', sortable: true, sortValue: (row: Record<string, unknown>) => timestampSortValue(String(row.createdAt ?? '')) },
  { key: 'actions', label: '', ariaLabel: 'Actions' },
]

const rows = computed(() => store.users.rows.map(user => ({
  ...user,
  status: user.deleting ? 'Deleting' : user.active ? 'Active' : 'Inactive',
  quota: user.organizationQuota === null ? 'Default' : String(user.organizationQuota),
  personalOrgName: user.personalOrg ? store.organizationNames.get(user.personalOrg) ?? '' : '',
}) as Record<string, unknown>))

const count = computed(() => countLabel(
  matchingCount(rows.value, query.value, searchKeys),
  rows.value.length,
  { one: 'user', other: 'users' },
  store.users.loaded,
))

function userLabel(row: Record<string, unknown>): string {
  return String(row.email || row.name)
}

function deleteLabel(row: Record<string, unknown>): string {
  const label = userLabel(row)
  if (row.manager) return `Platform manager ${label} cannot be deleted here`
  if (row.deleting) return `${label} is already being deleted`
  return `Delete ${label}`
}

function refresh() {
  void store.loadUsers()
}

async function remove(row: Record<string, unknown>) {
  const name = String(row.name)
  if (deleting.value || row.manager || row.deleting) return
  const label = userLabel(row)
  const confirmed = await confirmDialog({
    title: `Delete ${label}?`,
    message: 'Users who are the sole admin of a shared organization or have an active personal-organization subscription cannot be deleted until resolved.',
    confirmLabel: 'Delete',
    danger: true,
    verificationText: label,
    verificationLabel: row.email ? "the user's email" : "the user's name",
    irreversibleMessage: 'The user account, their personal organization, all workspaces inside it, and all shared-organization memberships are permanently removed. This cannot be undone.',
  })
  if (!confirmed || deleting.value) return
  deleting.value = name
  try {
    const resp = await authFetch(usersURL(name), { method: 'DELETE' })
    if (!resp.ok && resp.status !== 404) {
      toast('error', await statusMessage(resp, `Could not delete ${label}`))
      return
    }
    toast('ok', `${label} is being deleted.`)
    await Promise.all([store.loadUsers(), store.loadOrganizations()])
  } catch {
    toast('error', UNREACHABLE)
  } finally {
    deleting.value = ''
  }
}

onMounted(() => {
  void store.loadUsers()
  // Only to name personal organizations; their UUIDs show until then.
  void store.ensureOrganizations()
})
</script>

<template>
  <section aria-labelledby="management-users-title">
    <ManagementSectionHeader path="users" :count="count" :loading="store.users.loading" @refresh="refresh" />
    <ResourceTable
      v-model:query="query"
      :columns="columns"
      :rows="rows"
      aria-label="Users"
      row-key="name"
      :interactive="false"
      :loaded="store.users.loaded"
      :loading="store.users.loading"
      :error="store.users.error"
      :stale="store.users.loaded && !!store.users.error"
      retryable
      searchable
      search-placeholder="Search users…"
      :search-keys="searchKeys"
      paginated
      :page-size="25"
      sort-preference-key="railgrid:portal:management:users:sort"
      empty-text="No users on this platform yet."
      search-empty-text="No users match your search."
      @retry="store.loadUsers()"
    >
      <!-- Accounts that sign in with a static token have no email. -->
      <template #email="{ value }">
        <span v-if="value">{{ value }}</span>
        <span v-else class="text-text-muted">—<span class="sr-only">No email</span></span>
      </template>
      <template #displayName="{ value }">
        <span v-if="value">{{ value }}</span>
        <span v-else class="text-text-muted">—</span>
      </template>
      <template #rbacIdentity="{ value }">
        <span v-if="value" class="k-cell-mono">{{ value }}</span>
        <span v-else class="text-text-muted">—</span>
      </template>
      <template #status="{ value }">
        <StatusBadge :status="String(value)" :tone="value === 'Active' ? 'success' : 'muted'" />
      </template>
      <template #lastLogin="{ value }">
        <ResourceTimestamp v-if="value" :value="String(value)" label="Last login" />
        <span v-else class="text-text-muted">Never</span>
      </template>
      <template #quota="{ row }">
        <span v-if="row.organizationQuota === null" class="text-text-muted">Default</span>
        <span v-else class="k-cell-mono">{{ row.organizationQuota }}</span>
      </template>
      <template #personalOrg="{ row }">
        <router-link
          v-if="row.personalOrg"
          :to="{ path: '/management/organizations', query: { q: String(row.personalOrg) } }"
          class="text-accent hover:text-accent-hover"
          :aria-label="`Show personal organization ${String(row.personalOrgName || row.personalOrg)}`"
        >
          <span v-if="row.personalOrgName">{{ row.personalOrgName }}</span>
          <span v-else class="k-cell-mono">{{ row.personalOrg }}</span>
        </router-link>
        <span v-else class="text-text-muted">—</span>
      </template>
      <template #createdAt="{ value }">
        <ResourceTimestamp :value="String(value || '') || null" label="User created" />
      </template>
      <template #actions="{ row }">
        <div class="flex justify-end">
          <ResourceTableDeleteButton
            :label="deleteLabel(row)"
            :busy="deleting === row.name"
            :disabled="Boolean(row.manager) || Boolean(row.deleting)"
            @click="remove(row)"
          />
        </div>
      </template>
    </ResourceTable>
  </section>
</template>
