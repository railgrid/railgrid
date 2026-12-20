<script setup lang="ts">
// Metering, as its platform managers see it: every organization's plan, its
// usage against the limits in force, and the overrides a manager gives it.
//
// Metering is a platform service with its own workspace. Everything here is
// read from that workspace's API through the services passthrough, and a
// change is a merge patch of the organization's Entitlement there. Plans are
// listed, each opening to what it allows; they are written as objects of the
// service, on the Services page.
import { computed, onMounted, ref, useId } from 'vue'
import { RouterLink } from 'vue-router'
import { authFetch } from '@/auth/session'
import MeteringUsageList from '@/components/MeteringUsageList.vue'
import CopyValue from '@/portalkit/CopyValue.vue'
import FormSelect from '@/portalkit/FormSelect.vue'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import ResourceTable from '@/portalkit/ResourceTable.vue'
import ResourceTableEditButton from '@/portalkit/ResourceTableEditButton.vue'
import ResourceTableExpandButton from '@/portalkit/ResourceTableExpandButton.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import Tabs from '@/portalkit/Tabs.vue'
import { toast } from '@/portalkit/toast'
import {
  METERING_SERVICE,
  effectiveLimits,
  entitlementPatchRequest,
  limitsError,
  meterResources,
  meteringURL,
  organizationRows,
  planOptions,
  planRows,
  sameLimits,
  stateTone,
  type MeteringLimit,
  type MeteringOrganizationRow,
  type MeteringPlanRow,
  type MeteringState,
} from '@/lib/meteringApi'
import { useManagementResourcesStore } from '@/stores/managementResources'
import ManagementMeteringDialog from './ManagementMeteringDialog.vue'
import ManagementMeteringLimitsEditor from './ManagementMeteringLimitsEditor.vue'
import ManagementMeteringPlanDetail from './ManagementMeteringPlanDetail.vue'
import ManagementSectionHeader from './ManagementSectionHeader.vue'
import { managementIcons } from './managementIcons'
import { countLabel, matchingCount } from './managementList'
import { statusMessage } from './managementPlatform'

const store = useManagementResourcesStore()
const UNREACHABLE = 'Could not reach the hub. Check your connection and try again.'

const tab = ref<'organizations' | 'plans'>('organizations')
const query = ref('')
const planQuery = ref('')
const expanded = ref<string | null>(null)
const expandedPlan = ref<string | null>(null)
const detailsPrefix = `management-metering-${useId()}`
const formId = `management-metering-entitlement-${useId()}`

// ===== what is installed ====================================================

const service = computed(() => store.meteringService)
// Metering is installed once a manager has created its platform service. Its
// API is served only when the hub has provisioned the workspace.
const installed = computed(() => !!service.value)
const serviceReady = computed(() => service.value?.readiness === 'Ready' && !service.value.deleting)

const lists = computed(() => [store.meteringAccounts, store.meteringPlans, store.meteringEntitlements])
const loaded = computed(() => lists.value.every(list => list.loaded))
const loading = computed(() => store.services.loading || lists.value.some(list => list.loading))
const error = computed(() => lists.value.find(list => list.error)?.error ?? null)

async function refresh() {
  await store.loadServices()
  // Only to name the organizations; their UUIDs show until then.
  void store.ensureOrganizations()
  if (store.meteringService?.readiness === 'Ready') await store.loadMetering()
}

// ===== rows =================================================================

const plans = computed(() => planRows(store.meteringPlans.rows, store.meteringEntitlements.rows))
const organizations = computed(() => organizationRows(
  store.meteringAccounts.rows,
  store.meteringEntitlements.rows,
  plans.value,
  store.organizationNames,
))

const searchKeys = ['displayName', 'name', 'planDisplayName', 'plan', 'state', 'subscription']
const columns = [
  { key: 'expand', label: '', ariaLabel: 'Details' },
  { key: 'displayName', label: 'Organization', primary: true, sortable: true },
  { key: 'planDisplayName', label: 'Plan', sortable: true },
  { key: 'state', label: 'Status', sortable: true },
  { key: 'usage', label: 'Usage', maxWidth: '28rem' },
  { key: 'actions', label: '', ariaLabel: 'Actions' },
]
const planSearchKeys = ['displayName', 'name']
const planColumns = [
  { key: 'expand', label: '', ariaLabel: 'Details' },
  { key: 'displayName', label: 'Plan', primary: true, sortable: true },
  { key: 'name', label: 'Name', sortable: true },
  { key: 'limits', label: 'Limits', maxWidth: '28rem' },
  { key: 'organizations', label: 'Organizations', align: 'end' as const, sortable: true },
]

const rows = computed(() => organizations.value as unknown as Array<Record<string, unknown>>)
const planTableRows = computed(() => plans.value as unknown as Array<Record<string, unknown>>)
const organization = (row: Record<string, unknown>) => row as unknown as MeteringOrganizationRow
const plan = (row: Record<string, unknown>) => row as unknown as MeteringPlanRow
// What each meter counts at admission; null while the configs are not read,
// which only makes a plan's detail say less.
const resources = computed(() => store.meteringConfigs.loaded ? meterResources(store.meteringConfigs.rows) : null)
const planOrganizations = (name: string) => organizations.value.filter(row => row.plan === name)

const tabs = computed(() => [
  { id: 'organizations', label: 'Organizations', count: loaded.value ? organizations.value.length : undefined },
  { id: 'plans', label: 'Plans', count: loaded.value ? plans.value.length : undefined },
])

const count = computed(() => tab.value === 'plans'
  ? countLabel(matchingCount(planTableRows.value, planQuery.value, planSearchKeys), plans.value.length, { one: 'plan', other: 'plans' }, loaded.value)
  : countLabel(matchingCount(rows.value, query.value, searchKeys), organizations.value.length, { one: 'organization', other: 'organizations' }, loaded.value))

function selectTab(id: string) {
  tab.value = id === 'plans' ? 'plans' : 'organizations'
}

function toggle(row: Record<string, unknown>) {
  const name = String(row.name)
  expanded.value = expanded.value === name ? null : name
}

function togglePlan(row: Record<string, unknown>) {
  const name = String(row.name)
  expandedPlan.value = expandedPlan.value === name ? null : name
}

const stateTitles: Record<MeteringState, string> = {
  'Over hard limit': 'Usage is over a hard limit: creates that count against it are denied.',
  'Over soft limit': 'Usage is over a soft limit: nothing is blocked.',
  'Within limits': 'Usage is within every limit in force.',
  Applying: 'Metering has not resolved the latest plan or overrides yet.',
  'No entitlement': 'The hub has not placed this organization on a plan yet.',
}

// ===== changing an organization's plan and overrides ========================

interface Draft { name: string; displayName: string; plan: string; overrides: MeteringLimit[] }
const draft = ref<Draft | null>(null)
const original = ref<{ plan: string; overrides: MeteringLimit[] } | null>(null)
const saving = ref(false)
const saveError = ref('')

const draftPlans = computed(() => planOptions(plans.value, original.value?.plan ?? ''))
const dirty = computed(() => !!draft.value && !!original.value &&
  (draft.value.plan !== original.value.plan || !sameLimits(draft.value.overrides, original.value.overrides)))
const validation = computed(() => {
  if (!draft.value) return null
  if (!plans.value.some(plan => plan.name === draft.value?.plan)) return 'Choose a plan.'
  return limitsError(draft.value.overrides)
})
const preview = computed(() => effectiveLimits(
  plans.value.find(plan => plan.name === draft.value?.plan)?.limits ?? [],
  draft.value?.overrides ?? [],
))

function edit(row: Record<string, unknown>) {
  const target = organization(row)
  if (!target.hasEntitlement) return
  const overrides = target.overrides.map(limit => ({ ...limit }))
  original.value = { plan: target.plan, overrides }
  draft.value = { name: target.name, displayName: target.displayName, plan: target.plan, overrides: overrides.map(limit => ({ ...limit })) }
  saveError.value = ''
}

function closeDraft() {
  draft.value = null
  original.value = null
  saveError.value = ''
}

async function save() {
  const target = draft.value
  if (!target || saving.value || validation.value || !dirty.value) return
  saving.value = true
  saveError.value = ''
  let resp: Response
  try {
    resp = await authFetch(meteringURL('entitlements', target.name), entitlementPatchRequest(target.plan, target.overrides))
    if (!resp.ok) {
      saveError.value = await statusMessage(resp, `Could not change the entitlement of ${target.displayName}`)
      return
    }
  } catch {
    saveError.value = UNREACHABLE
    return
  } finally {
    saving.value = false
  }
  // The entitlement is written. What follows only shows it.
  const plan = plans.value.find(row => row.name === target.plan)?.displayName || target.plan
  closeDraft()
  await store.loadMetering()
  toast('ok', `${target.displayName} is on ${plan}. Metering applies the limits within a minute.`)
}

onMounted(refresh)
</script>

<template>
  <section aria-labelledby="management-metering-title">
    <ManagementSectionHeader path="metering" :count="installed ? count : ''" :loading="loading" @refresh="refresh" />

    <InlineNotification
      v-if="store.services.error && !store.services.loaded"
      tone="error"
      title="The platform services could not be read"
      :message="store.services.error"
      action-label="Try again"
      :action-busy="store.services.loading"
      @action="refresh"
    />
    <p v-else-if="!store.services.loaded" class="text-[12px] text-text-secondary" role="status">Reading the platform services…</p>

    <div v-else-if="!installed" class="rounded-lg border border-dashed border-border-default px-4 py-10 text-center">
      <component :is="managementIcons.metering" class="mx-auto h-6 w-6 text-text-muted" :stroke-width="1.5" aria-hidden="true" />
      <h3 class="mt-3 text-[13px] font-semibold text-text-primary">Metering is not installed</h3>
      <p class="mx-auto mt-1 max-w-md text-[12px] text-text-secondary">
        Nothing is counted or limited on this platform. Metering runs as the platform service
        <span class="k-cell-mono">{{ METERING_SERVICE }}</span>: create it under Services, then install metering into its workspace.
      </p>
      <RouterLink class="k-btn k-btn--ghost mt-4 text-[12px]" :to="{ path: '/management/services', query: { q: METERING_SERVICE } }">Open Services</RouterLink>
    </div>

    <template v-else>
      <div class="mb-4 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2 text-[12px] text-text-secondary">
        <span :title="service?.readinessMessage || undefined">
          <StatusBadge :status="serviceReady ? 'Installed' : service?.deleting ? 'Deleting' : 'Provisioning'" :tone="serviceReady ? 'success' : 'muted'" />
        </span>
        <template v-if="service?.workspacePath">
          <span>Workspace</span>
          <CopyValue :value="service.workspacePath" label="Copy the workspace path of metering" />
        </template>
        <RouterLink class="text-accent hover:underline" :to="{ path: '/management/services', query: { q: METERING_SERVICE } }">Service and objects</RouterLink>
      </div>

      <p v-if="!serviceReady" class="text-[12px] text-text-secondary" role="status">
        {{ service?.readinessMessage || 'The hub is provisioning metering\'s workspace. Refresh in a moment.' }}
      </p>

      <template v-else>
        <Tabs class="mb-4" variant="secondary" :tabs="tabs" :active="tab" aria-label="Metering views" @select="selectTab" />

        <ResourceTable
          v-if="tab === 'organizations'"
          v-model:query="query"
          :columns="columns"
          :rows="rows"
          aria-label="Organizations' plans and usage"
          row-key="name"
          :interactive="false"
          :loaded="loaded"
          :loading="loading"
          :error="error"
          :stale="loaded && !!error"
          retryable
          searchable
          search-placeholder="Search organizations…"
          :search-keys="searchKeys"
          paginated
          :page-size="25"
          :default-sort="{ key: 'displayName', direction: 'asc' }"
          sort-preference-key="railgrid:portal:management:metering-organizations:sort"
          empty-text="Metering has no accounts yet. The hub gives every organization one."
          search-empty-text="No organizations match your search."
          @retry="store.loadMetering()"
        >
          <template #expand="{ row }">
            <ResourceTableExpandButton
              :expanded="expanded === row.name"
              :label="`Show limits and usage of ${String(row.displayName)}`"
              :expanded-label="`Hide limits and usage of ${String(row.displayName)}`"
              :controls="`${detailsPrefix}-${String(row.name)}`"
              @click="toggle(row)"
            />
          </template>
          <template #planDisplayName="{ row }">
            <span v-if="row.plan" class="k-badge k-badge--muted k-badge--label">{{ row.planDisplayName }}</span>
            <span v-else class="text-text-muted">—<span class="sr-only">No plan</span></span>
          </template>
          <template #state="{ row }">
            <span :title="stateTitles[organization(row).state]">
              <StatusBadge :status="String(row.state)" :tone="stateTone(organization(row).state)" />
            </span>
          </template>
          <template #usage="{ row }">
            <MeteringUsageList variant="summary" :limits="organization(row).limits" :usage="organization(row).usage" :window="organization(row).window" />
          </template>
          <template #actions="{ row }">
            <div class="flex justify-end">
              <ResourceTableEditButton
                :label="row.hasEntitlement ? `Change the plan and overrides of ${String(row.displayName)}` : `${String(row.displayName)} has no entitlement to change yet`"
                :disabled="!row.hasEntitlement || !!error"
                @click="edit(row)"
              />
            </div>
          </template>
          <template #after-row="{ row, columnCount }">
            <tr v-if="expanded === row.name" :id="`${detailsPrefix}-${String(row.name)}`" class="k-table__detail-row">
              <td :colspan="columnCount" class="k-table__detail-cell">
                <div class="flex min-w-0 flex-col gap-4">
                  <div class="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 text-[12px] text-text-secondary">
                    <CopyValue :value="String(row.name)" :label="`Copy the UUID of ${String(row.displayName)}`" />
                    <span v-if="organization(row).members !== null">{{ organization(row).members }} member {{ organization(row).members === 1 ? 'workspace' : 'workspaces' }}</span>
                    <span v-if="row.subscription">Subscription: {{ String(row.subscription).replace(/_/g, ' ') }}</span>
                  </div>
                  <div class="min-w-0">
                    <h3 class="k-eyebrow mb-1">Limits in force and usage</h3>
                    <MeteringUsageList variant="grid" :limits="organization(row).limits" :usage="organization(row).usage" :window="organization(row).window" />
                  </div>
                  <div class="min-w-0">
                    <h3 class="k-eyebrow mb-1">Overrides</h3>
                    <MeteringUsageList v-if="organization(row).overrides.length" variant="grid" :limits="organization(row).overrides" />
                    <p v-else class="text-[12px] text-text-secondary">None. The limits are the plan's.</p>
                  </div>
                </div>
              </td>
            </tr>
          </template>
        </ResourceTable>

        <template v-else>
          <p class="mb-3 text-[12px] text-text-secondary">
            Plans are objects in metering's workspace. Write them on the
            <RouterLink class="text-accent hover:underline" :to="{ path: '/management/services', query: { q: METERING_SERVICE } }">Services page</RouterLink>, under the service's objects.
          </p>
          <ResourceTable
            v-model:query="planQuery"
            :columns="planColumns"
            :rows="planTableRows"
            aria-label="Plans"
            row-key="name"
            :interactive="false"
            :loaded="loaded"
            :loading="loading"
            :error="error"
            :stale="loaded && !!error"
            retryable
            searchable
            search-placeholder="Search plans…"
            :search-keys="planSearchKeys"
            :default-sort="{ key: 'displayName', direction: 'asc' }"
            sort-preference-key="railgrid:portal:management:metering-plans:sort"
            empty-text="No plans yet. Without a plan, no organization has limits."
            search-empty-text="No plans match your search."
            @retry="store.loadMetering()"
          >
            <template #expand="{ row }">
              <ResourceTableExpandButton
                :expanded="expandedPlan === row.name"
                :label="`Show what ${String(row.displayName)} allows`"
                :expanded-label="`Hide what ${String(row.displayName)} allows`"
                :controls="`${detailsPrefix}-plan-${String(row.name)}`"
                @click="togglePlan(row)"
              />
            </template>
            <template #displayName="{ row }">
              <span>{{ row.displayName }}</span>
              <StatusBadge v-if="row.archived" class="ml-2" status="Archived" tone="muted" />
              <span v-if="row.sellable" class="k-badge k-badge--muted k-badge--label ml-2">Sold</span>
            </template>
            <template #name="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
            <template #limits="{ row }"><MeteringUsageList variant="summary" :limits="(row.limits as MeteringLimit[])" /></template>
            <template #organizations="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
            <template #after-row="{ row, columnCount }">
              <tr v-if="expandedPlan === row.name" :id="`${detailsPrefix}-plan-${String(row.name)}`" class="k-table__detail-row">
                <td :colspan="columnCount" class="k-table__detail-cell">
                  <ManagementMeteringPlanDetail :plan="plan(row)" :organizations="planOrganizations(String(row.name))" :resources="resources" />
                </td>
              </tr>
            </template>
          </ResourceTable>
        </template>
      </template>
    </template>

    <ManagementMeteringDialog v-if="draft" title="Change plan and overrides" :busy="saving" :dirty="dirty" @close="closeDraft">
      <template #context>
        <p class="mt-1 break-words text-sm font-medium text-text-primary">{{ draft.displayName }}</p>
        <p class="mt-1 break-all font-mono text-[11px] text-text-muted">{{ draft.name }}</p>
      </template>
      <form :id="formId" class="flex min-w-0 flex-col gap-5" @submit.prevent="save">
        <InlineNotification v-if="saveError" tone="error" title="The entitlement was not changed" :message="saveError" />
        <div class="min-w-0">
          <label :id="`${formId}-plan-label`" :for="`${formId}-plan`" class="block text-sm font-medium text-text-primary">Plan</label>
          <FormSelect
            :id="`${formId}-plan`"
            v-model="draft.plan"
            class="mt-1 w-full min-w-0"
            :options="draftPlans.map((p) => ({ value: p.name, label: `${p.displayName}${p.archived ? ' (archived)' : ''}` }))"
            :disabled="saving"
            :labelledby="`${formId}-plan-label`"
            required
          />
          <p class="mt-1 text-xs text-text-muted">A subscription the organization bought can move it again when the payment provider next reports.</p>
        </div>
        <div class="min-w-0">
          <h3 class="mb-1 text-sm font-medium text-text-primary">Overrides</h3>
          <p class="mb-3 text-xs text-text-muted">An override replaces the plan's limit for one meter, and stays when the plan changes.</p>
          <ManagementMeteringLimitsEditor v-model="draft.overrides" row-label="Override" :id-prefix="`${formId}-override`" :disabled="saving" />
          <p v-if="validation && draft.overrides.length" class="mt-3 text-xs text-danger" role="alert">{{ validation }}</p>
        </div>
        <div class="min-w-0">
          <h3 class="mb-1 text-sm font-medium text-text-primary">Limits after the change</h3>
          <MeteringUsageList :limits="preview" />
        </div>
      </form>
      <template #submit>
        <button type="submit" :form="formId" class="k-btn k-btn--primary" :disabled="saving || !!validation || !dirty">{{ saving ? 'Saving…' : 'Save' }}</button>
      </template>
    </ManagementMeteringDialog>
  </section>
</template>
