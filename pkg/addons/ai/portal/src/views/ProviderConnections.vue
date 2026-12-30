<!-- Ported from v1's Models.vue "Provider connections" section: API-key
     provider connections and Edge CLI logins in one table, with the models each
     serves, readiness, and add model / edit / delete. -->
<script setup lang="ts">
import ActionMenu, { type ActionMenuItem } from '@portal/portalkit/ActionMenu.vue'
import FirstRunGuide from '@portal/portalkit/FirstRunGuide.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTableActionButton from '@portal/portalkit/ResourceTableActionButton.vue'
import ResourceTableDeleteButton from '@portal/portalkit/ResourceTableDeleteButton.vue'
import ResourceTableEditButton from '@portal/portalkit/ResourceTableEditButton.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { ArrowRight, KeyRound, Plus, Terminal } from 'lucide-vue-next'
import { computed, reactive, ref } from 'vue'
import { useReactiveTimestampNow } from '@portal/portalkit/timestampClock'
import { api, errorMessage } from '../api'
import ProviderUsageCell from '../components/ProviderUsageCell.vue'
import { presetFor } from '../conn-defs'
import { mayReportUsage } from '../provider-usage'
import { addonHref } from '../links'
import { isHarness, PROVIDER_TYPE_LABELS, type ModelProvider, type ProviderUsage } from '../types'
import { useRead } from '../useRead'

const emit = defineEmits<{ navigate: [subPath: string] }>()

const providers = useRead(() => api.listProviders(), list => list.some(p => p.ready === undefined), ['modelproviders'])
const models = useRead(() => api.listModels(), undefined, ['models'])
const deleting = ref<string | null>(null)
const actionError = ref<string | null>(null)

// statusLabel is the reconciler's verdict before anyone presses Test
// (v1's statusLabel).
function statusLabel(provider: ModelProvider): string {
  if (isHarness(provider.type)) {
    if (provider.ready === true) return provider.authMode === 'host' ? 'Host login configured' : 'Credential checked'
    if (provider.ready === false) return 'Needs attention'
    return 'Checking credential…'
  }
  if (provider.ready === true) return 'Ready'
  if (provider.ready === false) return provider.reason === 'SecretUnresolved' || provider.reason === 'SecretIncomplete' ? 'Needs credential' : 'Not reachable'
  return 'Checking…'
}
function statusTone(provider: ModelProvider): 'success' | 'danger' | 'muted' {
  return provider.ready === true ? 'success' : provider.ready === false ? 'danger' : 'muted'
}

// Usage is asked once per provider, by the row's cell when it is first shown
// and only for a ready provider of a type that can report it; an answer is kept for as long as
// the list is open. null is "nothing to show", which a failed call is too.
const usage = reactive<Record<string, ProviderUsage | null>>({})
const usageAsked = new Set<string>()
const usageKey = (provider: ModelProvider) => provider.uid ?? provider.name
async function requestUsage(provider: ModelProvider) {
  const key = usageKey(provider)
  if (usageAsked.has(key)) return
  usageAsked.add(key)
  usage[key] = await api.providerUsage(provider.name)
}
// "in 3h" moves on without asking again: the kit's clock, read every half minute.
const clock = useReactiveTimestampNow()
const now = computed(() => Math.floor(clock.value / 30_000) * 30_000)

const rows = computed(() => (providers.value.value ?? []).map(provider => ({
  id: provider.name,
  name: provider.name,
  type: isHarness(provider.type) ? `${PROVIDER_TYPE_LABELS[provider.type]} CLI login` : presetFor(provider).id === 'openrouter' ? 'OpenRouter' : `${PROVIDER_TYPE_LABELS[provider.type] ?? provider.type} connection`,
  endpoint: isHarness(provider.type) ? 'Edge machine' : provider.endpoint || 'Provider default',
  modelCount: isHarness(provider.type) ? null : (models.value.value ?? []).filter(m => m.provider === provider.name).length,
  discovered: provider.models.length,
  status: statusLabel(provider),
  statusTone: statusTone(provider),
  harness: isHarness(provider.type),
  reportsUsage: provider.ready === true && mayReportUsage(provider.type),
  provider,
})))
const asProvider = (row: Record<string, unknown>): ModelProvider => row.provider as ModelProvider
const showFirstRun = computed(() => providers.loaded.value && !rows.value.length)

const connectMenuItems: ActionMenuItem[] = [
  { id: 'api', label: 'API key', description: 'Paste a key from your AI provider', icon: KeyRound },
  { id: 'cli', label: 'Edge CLI login', description: 'Reuse a coding CLI signed in on your machine', icon: Terminal },
]

function handleConnectAction(id: string) {
  emit('navigate', id === 'cli' ? 'create/provider/harness' : 'create/provider')
}

function follow(event: MouseEvent, subPath: string) {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  emit('navigate', subPath)
}

async function remove(provider: ModelProvider) {
  const used = (models.value.value ?? []).filter(m => m.provider === provider.name).length
  const harness = isHarness(provider.type)
  const ok = await confirmDialog({
    title: `Delete ${harness ? 'Edge CLI login' : 'provider connection'} “${provider.name}”?`,
    message: harness
      ? 'Agents using this Edge CLI login will no longer be able to reference it.'
      : `${used ? `${used} model${used === 1 ? '' : 's'} on it stop working. ` : ''}Its key is deleted with it.`,
    confirmLabel: 'Delete',
    danger: true,
  })
  if (!ok) return
  deleting.value = provider.name
  try {
    await api.deleteProvider(provider.name)
    actionError.value = null
    toast('info', 'Provider connection deletion requested.')
    await providers.reload()
  } catch (e) {
    actionError.value = `Could not delete ${provider.name}: ${errorMessage(e)}`
  } finally {
    deleting.value = null
  }
}
</script>

<template>
  <section class="k-resource-page k-resource-page--collection" aria-labelledby="provider-connections-title">
    <header class="k-resource-page__header">
      <div class="k-resource-page__heading">
        <h2 id="provider-connections-title" class="k-resource-page__title">Provider connections</h2>
        <p class="k-resource-page__subtitle">A provider connection can be used by multiple models. Edge CLI logins reuse coding CLIs signed in on your machine.</p>
      </div>
      <div v-if="(providers.loaded.value && !showFirstRun) || Boolean(providers.error.value)" class="k-resource-page__header-side">
        <div class="k-resource-page__actions">
          <ActionMenu
            label="Connect provider"
            :items="connectMenuItems"
            primary-menu
            show-label
            @select="handleConnectAction"
          />
        </div>
      </div>
    </header>
    <InlineNotification v-if="actionError" tone="error" :message="actionError" dismissible @dismiss="actionError = null" />
    <FirstRunGuide
      v-if="showFirstRun && !providers.error.value"
      title="Connect a model provider"
      description="Connect an API key to add chat models, or reuse a Claude Code, Codex, or Antigravity CLI login on an edge machine."
      :steps="[]"
    >
      <template #icon><KeyRound :stroke-width="1.75" aria-hidden="true" /></template>
      <template #actions>
        <a class="k-btn k-btn--primary" :href="addonHref('create/provider')" @click="follow($event, 'create/provider')">Connect provider <ArrowRight :stroke-width="1.75" aria-hidden="true" /></a>
        <a class="k-btn k-btn--ghost" :href="addonHref('create/provider/harness')" @click="follow($event, 'create/provider/harness')">Edge CLI login</a>
      </template>
    </FirstRunGuide>
    <ResourceTable
      v-else
      :columns="[{ key: 'name', label: 'Name', primary: true, sortable: true }, { key: 'type', label: 'Type', sortable: true }, { key: 'endpoint', label: 'Endpoint / machine', sortable: true }, { key: 'modelCount', label: 'Models', sortable: true }, { key: 'usage', label: 'Usage' }, { key: 'status', label: 'Readiness', sortable: true }, { key: 'actions', label: '', ariaLabel: 'Actions', align: 'end' }]"
      :rows="rows"
      row-key="id"
      aria-label="Provider connections and Edge CLI logins"
      :loaded="providers.loaded.value"
      :loading="providers.loading.value"
      :error="providers.error.value"
      :stale="providers.loaded.value && !!providers.error.value"
      retryable
      searchable
      search-placeholder="Search provider connections…"
      :search-keys="['name', 'type', 'endpoint']"
      :filters="[{ key: 'type', label: 'Type', allLabel: 'All types' }, { key: 'status', label: 'Readiness', allLabel: 'Any status' }]"
      empty-text="No provider connections yet."
      filter-empty-text="No provider connections match the active filters."
      search-empty-text="No provider connections match your search."
      paginated
      sort-preference-key="railgrid:ai:provider-connections:sort"
      :interactive="false"
      @retry="providers.reload"
    >
      <template #name="{ row }">
        <a class="k-btn k-btn--ghost k-table-resource-link" :href="addonHref(`providers/${encodeURIComponent(String(row.id))}`)" @click="follow($event, `providers/${encodeURIComponent(String(row.id))}`)">{{ row.name }}</a>
      </template>
      <template #endpoint="{ row }"><span class="ai-endpoint" :title="String(row.endpoint)">{{ row.endpoint }}</span></template>
      <template #modelCount="{ row }">
        <template v-if="row.modelCount === null">—</template>
        <template v-else>{{ row.modelCount }} model{{ row.modelCount === 1 ? '' : 's' }} <span class="ai-muted">· {{ row.discovered }} available</span></template>
      </template>
      <template #usage="{ row }">
        <ProviderUsageCell v-if="row.reportsUsage" :usage="usage[usageKey(asProvider(row))]" :now="now" @request="requestUsage(asProvider(row))" />
        <span v-else class="ai-muted">—</span>
      </template>
      <template #status="{ row }">
        <StatusBadge :status="String(row.status)" :tone="row.statusTone as 'success' | 'danger' | 'muted'" :title="asProvider(row).message || ''" />
      </template>
      <template #actions="{ row }">
        <ResourceTableActionButton v-if="!row.harness" :icon="Plus" :label="`Add model to ${row.name}`" :disabled="deleting !== null" @click="emit('navigate', `create/model/${encodeURIComponent(String(row.id))}`)" />
        <ResourceTableEditButton :label="row.harness ? `Edit ${row.name} Edge CLI login` : `Edit provider connection ${row.name}`" :disabled="deleting !== null" @click="emit('navigate', `providers/${encodeURIComponent(String(row.id))}`)" />
        <ResourceTableDeleteButton :label="row.harness ? `Delete ${row.name} Edge CLI login` : `Delete provider connection ${row.name}`" :busy="deleting === row.id" :disabled="deleting !== null" @click="remove(asProvider(row))" />
      </template>
    </ResourceTable>
  </section>
</template>
