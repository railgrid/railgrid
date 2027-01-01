<script setup lang="ts">
// The workspace's agents: v1's card grid (and table layout), with each
// agent's runtime, what blocks it, its channel and automation, and pending
// approvals, and v1's template starters (the workspace's agent-template-list).
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceDeleteFailure from '@portal/portalkit/ResourceDeleteFailure.vue'
import { useTableDeletionFeedback } from '../vue/tableDeletion'
import { computed, nextTick, onMounted, ref, useId, watch } from 'vue'
import AgentTemplateCards from '../components/AgentTemplateCards.vue'
import type { AgentTemplate } from '../agent-template'
import { AlertCircle, Bot, History, Loader2, Megaphone, MessageSquare, Plus, Search } from 'lucide-vue-next'
import ActionMenu, { type ActionMenuItem } from '@portal/portalkit/ActionMenu.vue'
import LayoutSelector from '@portal/portalkit/LayoutSelector.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTableActionButton from '@portal/portalkit/ResourceTableActionButton.vue'
import ResourceTableDeleteButton from '@portal/portalkit/ResourceTableDeleteButton.vue'
import ResourceTableFilter from '@portal/portalkit/ResourceTableFilter.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { readLayoutPreference, writeLayoutPreference } from '@portal/portalkit/layoutPreference'
import { filterTableRows, type TableFilterDefinition, type TableFilterState } from '@portal/portalkit/table'
import { pathFor, type Route } from '../routes'
import { mutate } from '../mutate'
import type { ApiClient } from '../api'
import type { AppStore } from '../store'
import { isReady, type Agent } from '../types'
import { isHarnessAgent, runtimeSummary } from '../agent-config'
import { useAuthorityGuard, useStoreRevision } from '../vue/runtime'
import { isDeleting } from './hrefs'

const props = defineProps<{ store: AppStore; api: ApiClient }>()
const emit = defineEmits<{ navigate: [route: Route, mode?: 'push' | 'replace'] }>()
const cardDescriptionID = useId()
const deletingAgent = ref('')
const deletingAgentUID = ref('')
const requestedDeletes = ref<Record<string, string>>({})
watch(() => props.store, () => {
  deletingAgent.value = ''
  deletingAgentUID.value = ''
  requestedDeletes.value = {}
}, { flush: 'sync' })
const agentActions: readonly ActionMenuItem[] = [
  { id: 'chat', label: 'Chat in Threads' },
  { id: 'runs', label: 'View runs' },
  { id: 'delete', label: 'Delete agent', tone: 'danger' },
]
const layoutPreferenceKey = 'railgrid:agents:agents:layout'
const layout = ref(readLayoutPreference(layoutPreferenceKey))
const query = ref('')
const filterValues = ref<TableFilterState>({ backendType: '', configuration: '' })
watch(layout, value => writeLayoutPreference(layoutPreferenceKey, value))
const revision = useStoreRevision(() => props.store)
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)
const deleteFeedback = useTableDeletionFeedback(() => props.store)

const agents = computed(() => { revision.value; return props.store.agents })
watch(() => agents.value.data, list => {
  const current = requestedDeletes.value
  const keys = Object.keys(current)
  if (!keys.length) return
  const byName = new Map(list.map(agent => [agent.metadata.name, agent]))
  let next: Record<string, string> | null = null
  for (const name of keys) {
    const agent = byName.get(name)
    if (!agent || !matchesPendingUID(current[name], agent)) {
      if (!next) next = { ...current }
      delete next[name]
    }
  }
  if (next) requestedDeletes.value = next
})

function matchesPendingUID(expectedUID: string, agent: Agent): boolean {
  return !expectedUID || !agent.metadata.uid || expectedUID === agent.metadata.uid
}

function isAgentDeleting(agent: Agent): boolean {
  if (isDeleting(agent)) return true
  const name = agent.metadata.name
  if (deletingAgent.value === name && matchesPendingUID(deletingAgentUID.value, agent)) return true
  if (Object.prototype.hasOwnProperty.call(requestedDeletes.value, name)) {
    return matchesPendingUID(requestedDeletes.value[name], agent)
  }
  return false
}
const showAgentCards = computed(() => layout.value === 'grid' || !agents.value.data.length)
const agentTemplates = ref<AgentTemplate[]>([])
const templatesLoading = ref(true)
const templatesFailed = ref(false)
async function loadTemplates(): Promise<void> {
  const api = props.api
  templatesLoading.value = true
  templatesFailed.value = false
  try {
    const out = await api.agentTemplates()
    if (api === props.api) agentTemplates.value = out.templates
  } catch {
    if (api === props.api) templatesFailed.value = true
  } finally {
    if (api === props.api) templatesLoading.value = false
  }
}
onMounted(loadTemplates)
watch(() => props.api, () => { void loadTemplates() })

const filters: TableFilterDefinition[] = [
  { key: 'backendType', label: 'Backend', allLabel: 'All backends', options: [
    { value: 'model', label: 'Model' },
    { value: 'harness', label: 'Coding harness' },
  ] },
  { key: 'configuration', label: 'Configuration', allLabel: 'Any setup', options: [
    { value: 'configured', label: 'Configured' },
    { value: 'needs-setup', label: 'Needs setup' },
  ] },
]

function navigate(route: Route): void { emit('navigate', route) }

function href(route: Route): string {
  const base = (props.api.ctx.basePath ?? '').replace(/\/+$/, '')
  return `${base}/${pathFor(route)}`
}

function followLink(route: Route, event: MouseEvent): void {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  navigate(route)
}

async function selectAgentAction(name: string, action: string): Promise<void> {
  const existing = props.store.agent(name)
  if (existing && isAgentDeleting(existing)) return
  if (action === 'chat') {
    navigate({ kind: 'threads', agent: name })
    return
  }
  if (action === 'runs') {
    navigate({ kind: 'agent', name, tab: 'runs' })
    return
  }
  if (action !== 'delete') return
  if (deletingAgent.value) return
  const authority = captureAuthority()
  const agent = authority.store.agent(name)
  if (!agent || isAgentDeleting(agent)) return
  const label = agent.spec?.displayName || name
  const key = agent.metadata.uid ?? name
  // Let the menu return focus to its trigger before the dialog captures it.
  await nextTick()
  if (!authorityIsCurrent(authority) || deletingAgent.value) return
  const ok = await confirmDialog({
    title: `Delete agent “${label}”?`,
    message: 'This also deletes its chat history and its ServiceAccount.',
    danger: true,
    confirmLabel: 'Delete agent',
  })
  const current = authority.store.agent(name)
  if (!ok || !authorityIsCurrent(authority) || deletingAgent.value || !current || isAgentDeleting(current) ||
      (agent.metadata.uid ? current.metadata.uid !== agent.metadata.uid : current !== agent)) return

  deletingAgent.value = name
  deletingAgentUID.value = agent.metadata.uid ?? ''
  try {
    const done = await mutate(authority.store, {
      run: async () => {
        await authority.api.deleteAgent(name, agent.metadata.uid)
        if (authorityIsCurrent(authority)) {
          requestedDeletes.value = { ...requestedDeletes.value, [name]: agent.metadata.uid ?? '' }
        }
        return true
      },
      success: `Agent deletion requested for ${label}.`,
      failure: 'Delete failed',
      reload: ['agents'],
      awaitReload: true,
      onFailure: e => !authorityIsCurrent(authority) || deleteFeedback.fail(key, 'agent', label, (e as Error).message || 'The request failed.'),
    })
    if (done && authorityIsCurrent(authority)) deleteFeedback.clear(key)
  } finally {
    if (authorityIsCurrent(authority)) {
      deletingAgent.value = ''
      deletingAgentUID.value = ''
    }
  }
}

function scheduleCount(agent: Agent): number {
  return props.store.schedules.data.filter(schedule => schedule.spec.agentRef === agent.metadata.name).length
}

function triggerCount(agent: Agent): number {
  return props.store.triggers.data.filter(trigger => trigger.spec.agentRef === agent.metadata.name).length
}

function pendingCount(agent: Agent): number {
  return props.store.pendingInbox().filter(item => item.agentName === agent.metadata.name).length
}

function primaryChannel(agent: Agent): string {
  const channels = agent.spec?.channels || []
  const primary = channels.find(channel => channel.primary) || channels[0]
  return primary ? primary.channelRef.name + (channels.length > 1 ? ` +${channels.length - 1}` : '') : ''
}

// The reconciler's verdict, when it has one for this generation: a ready
// agent, or the reason it is not.
function readiness(agent: Agent): string {
  const ready = agent.status?.conditions?.find(c => c.type === 'Ready')
  if (!ready || isReady(agent)) return ''
  if (ready.observedGeneration && agent.metadata.generation && ready.observedGeneration < agent.metadata.generation) return ''
  return ready.message || ready.reason || 'Not ready'
}

const agentRows = computed(() => {
  revision.value
  return agents.value.data.map(agent => {
    const name = agent.metadata.name
    const backend = runtimeSummary(props.store, agent)
    const harness = isHarnessAgent(agent)
    const schedules = scheduleCount(agent)
    const triggers = triggerCount(agent)
    const channel = primaryChannel(agent) || 'No channel'
    const notReady = backend.blocker ? '' : readiness(agent)
    const pending = pendingCount(agent)
    return {
      id: name,
      resourceName: name,
      agent,
      name: agent.spec?.displayName || name,
      backendType: harness ? 'harness' : 'model',
      backendKind: harness ? 'Coding harness' : 'Model',
      backend: backend.label,
      blocker: backend.blocker || '',
      notReady,
      pending,
      deleting: isAgentDeleting(agent),
      configuration: backend.blocker ? 'needs-setup' : 'configured',
      configurationLabel: backend.blocker ? 'Needs setup' : 'Configured',
      channel,
      automation: [
        schedules ? `${schedules} schedule${schedules === 1 ? '' : 's'}` : '',
        triggers ? `${triggers} trigger${triggers === 1 ? '' : 's'}` : '',
      ].filter(Boolean).join(' · '),
    }
  })
})

const searchKeys = ['name', 'resourceName', 'backendKind', 'backend', 'blocker', 'channel', 'automation', 'configurationLabel']
const filteredAgents = computed(() => filterTableRows(agentRows.value, query.value, searchKeys, filterValues.value) as typeof agentRows.value)
const hasFilters = computed(() => Object.values(filterValues.value).some(Boolean))
const cardEmptyText = computed(() => query.value.trim() && hasFilters.value
  ? 'No agents match your search and filters.'
  : hasFilters.value ? 'No agents match your filters.' : 'No agents match your search.')
const cardSearch = ref<HTMLInputElement | null>(null)
const collectionRef = ref<InstanceType<typeof ResourcePage> | null>(null)
function deletionFocus() {
  return collectionRef.value?.$el.querySelector('.k-resource-page__title') as HTMLElement | null
}
function clearCardConstraints(): void {
  query.value = ''
  filterValues.value = { backendType: '', configuration: '' }
  nextTick(() => cardSearch.value?.focus())
}

function openAgentRow(row: Record<string, unknown>): void {
  if (row.deleting || deletingAgent.value === row.resourceName) return
  navigate({ kind: 'agent', name: String(row.resourceName), tab: 'config' })
}
</script>

<template>
  <ResourcePage title="Agents" ref="collectionRef" variant="collection">
    <template #actions>
      <button v-if="!showAgentCards" class="k-btn k-btn--primary" type="button" @click="navigate({ kind: 'create', resource: 'agent' })">
        <Plus aria-hidden="true" /> New agent
      </button>
    </template>
    <div class="agents-menu">
    <ResourceDeleteFailure
      v-for="(failure, key) in deleteFeedback.failures.value"
      :key="key"
      v-bind="failure"
      :return-focus="deletionFocus()"
      @dismiss="deleteFeedback.clear(String(key))"
    />
    <div v-if="agents.error && !agents.hasSnapshot" class="k-card agents-state agents-state-error" role="alert">
      <AlertCircle aria-hidden="true" />
      <span>{{ agents.error }}</span>
      <button class="k-btn k-btn--ghost" type="button" :disabled="agents.loading" @click="store.refresh('agents')">
        {{ agents.loading ? 'Retrying…' : 'Retry' }}
      </button>
    </div>
    <LoadingSkeleton v-else-if="!agents.loaded" label="Loading agents…" />
    <template v-else>
      <div v-if="agents.error" class="agents-stale" role="status">
        <AlertCircle aria-hidden="true" /> Showing the last loaded agents. {{ agents.error }}
        <button class="k-btn k-btn--ghost" type="button" :disabled="agents.loading" @click="store.refresh('agents')">Retry</button>
      </div>
      <div v-if="agents.data.length && showAgentCards" class="agents-layout-toolbar">
        <label class="agents-layout-search">
          <Search :size="16" :stroke-width="1.75" aria-hidden="true" />
          <input ref="cardSearch" v-model="query" type="search" class="k-input" aria-label="Search agents" placeholder="Search agents…" autocomplete="off">
        </label>
        <ResourceTableFilter v-for="filter in filters" :key="filter.key" v-model="filterValues[filter.key]" :definition="filter" :options="filter.options || []" />
        <span class="agents-layout-count" role="status">
          {{ filteredAgents.length }}{{ query.trim() || hasFilters ? ` of ${agentRows.length}` : '' }} agent{{ agentRows.length === 1 ? '' : 's' }}
        </span>
        <LayoutSelector v-model="layout" aria-label="Agent layout" grid-label="Cards" />
      </div>
      <template v-if="showAgentCards">
        <div class="agents-grid">
          <button class="k-card agents-starter-card agents-new-agent" type="button" aria-labelledby="agents-new-agent-label" aria-describedby="agents-new-agent-description" @click="navigate({ kind: 'create', resource: 'agent' })">
            <span class="agents-card-glyph"><Plus aria-hidden="true" /></span>
            <span id="agents-new-agent-label" class="agents-starter-name">New agent</span>
            <span id="agents-new-agent-description" class="agents-starter-description">Start with a name, a model, and your own instructions.</span>
          </button>
          <article
            v-for="row in filteredAgents"
            :key="row.resourceName"
            class="agents-card k-card"
            :class="{ 'agents-card--deleting': row.deleting }"
            :aria-busy="row.deleting || undefined"
          >
            <component
              :is="row.deleting ? 'div' : 'a'"
              class="agents-card-link"
              :href="row.deleting ? undefined : href({ kind: 'agent', name: row.resourceName, tab: 'config' })"
              :aria-label="row.deleting ? undefined : `Configure agent ${row.name}`"
              :aria-describedby="row.deleting || row.blocker || row.notReady ? `${cardDescriptionID}-${row.resourceName}` : undefined"
              @click="row.deleting ? undefined : followLink({ kind: 'agent', name: row.resourceName, tab: 'config' }, $event)"
            >
              <div class="agents-card-glyph"><Bot aria-hidden="true" /></div>
              <div class="agents-card-body">
                <h3>{{ row.name }}</h3>
                <div v-if="row.blocker" :id="row.deleting ? undefined : `${cardDescriptionID}-${row.resourceName}`" class="agents-backend-blocker">
                  <StatusBadge status="Needs setup" tone="warning" />
                  <p class="agents-card-model">{{ row.blocker }}</p>
                </div>
                <template v-else>
                  <p class="agents-card-model">{{ row.backend }}</p>
                  <div v-if="row.notReady" :id="row.deleting ? undefined : `${cardDescriptionID}-${row.resourceName}`" class="agents-backend-blocker">
                    <StatusBadge status="Not ready" tone="warning" />
                    <p class="agents-card-model">{{ row.notReady }}</p>
                  </div>
                </template>
              </div>
              <div v-if="row.automation || row.channel !== 'No channel' || row.pending" class="agents-card-foot">
                <span v-if="row.pending"><StatusBadge :status="`${row.pending} waiting`" tone="warning" /></span>
                <span v-if="row.automation">{{ row.automation }}</span>
                <span v-if="row.channel !== 'No channel'"><Megaphone aria-hidden="true" /> {{ row.channel }}</span>
              </div>
            </component>
            <ActionMenu
              class="agents-card-menu"
              :disabled="!!deletingAgent || row.deleting"
              :busy="row.deleting"
              :busy-label="`Deleting agent ${row.name}…`"
              :label="`More actions for ${row.name}`"
              :items="agentActions"
              @select="(action: string) => selectAgentAction(row.resourceName, action)"
            />
            <div
              v-if="row.deleting"
              :id="`${cardDescriptionID}-${row.resourceName}`"
              class="agents-card__deleting"
              role="status"
              aria-live="polite"
              aria-atomic="true"
            >
              <Loader2 class="k-spin" :size="18" :stroke-width="1.75" aria-hidden="true" />
              <span class="is-label">Deleting {{ row.name }}…</span>
              <span class="is-sub">Cleanup continues in the background.</span>
            </div>
          </article>
        </div>
        <div v-if="agentRows.length && !filteredAgents.length" class="agents-layout-empty" role="status">{{ cardEmptyText }} <button type="button" class="k-btn k-btn--ghost" @click="clearCardConstraints">Clear search and filters</button></div>
      </template>
      <ResourceTable
        v-else
        v-model:query="query"
        v-model:filter-values="filterValues"
        :rows="agentRows"
        :columns="[
          { key: 'name', label: 'Name', primary: true },
          { key: 'backend', label: 'Backend' },
          { key: 'channel', label: 'Channel' },
          { key: 'automation', label: 'Automation' },
          { key: 'actions', label: '', ariaLabel: 'Actions' },
        ]"
        row-key="resourceName"
        aria-label="Agents"
        :loaded="agents.hasSnapshot"
        :loading="agents.loading"
        searchable
        search-placeholder="Search agents…"
        :search-keys="searchKeys"
        :filters="filters"
        filter-empty-text="No agents match your filters."
        search-empty-text="No agents match your search."
        combined-filter-empty-text="No agents match your search and filters."
        paginated
        :page-size="25"
        :page-size-options="[25, 50, 100]"
        interactive
        :row-aria-label="(row: Record<string, unknown>) => `Open agent ${String(row.name)}`"
        :row-interactive="(row: Record<string, unknown>) => !row.deleting"
        @row-click="openAgentRow"
      >
        <template v-if="agents.data.length" #toolbar-end>
          <LayoutSelector v-model="layout" aria-label="Agent layout" grid-label="Cards" />
        </template>
        <template #name="{ row }">
          <template v-if="row.deleting">
            <span>{{ row.name }}</span>
            <StatusBadge status="Deleting" tone="warning" />
          </template>
          <a v-else class="k-table-resource-link" tabindex="-1" :href="href({ kind: 'agent', name: String(row.resourceName), tab: 'config' })" @click="followLink({ kind: 'agent', name: String(row.resourceName), tab: 'config' }, $event)">{{ row.name }}</a>
        </template>
        <template #backend="{ row }">
          <div v-if="row.blocker" class="agents-backend-blocker">
            <StatusBadge status="Needs setup" tone="warning" />
            <span class="agents-card-model">{{ row.blocker }}</span>
          </div>
          <span v-else>{{ row.backend }}</span>
        </template>
        <template #actions="{ row }">
          <ResourceTableActionButton
            :icon="MessageSquare"
            :label="`Chat with ${row.name} in Threads`"
            :disabled="!!deletingAgent || Boolean(row.deleting)"
            @click="selectAgentAction(String(row.resourceName), 'chat')"
          />
          <ResourceTableActionButton
            :icon="History"
            :label="`View runs for ${row.name}`"
            :disabled="!!deletingAgent || Boolean(row.deleting)"
            @click="selectAgentAction(String(row.resourceName), 'runs')"
          />
          <ResourceTableDeleteButton
            :label="`Delete agent ${row.name}`"
            :busy-label="`Deleting agent ${row.name}…`"
            :busy="Boolean(row.deleting)"
            :disabled="!!deletingAgent || Boolean(row.deleting)"
            @click="selectAgentAction(String(row.resourceName), 'delete')"
          />
        </template>
      </ResourceTable>
    </template>

    <section class="agents-template-starters" aria-labelledby="agents-templates-heading">
      <h2 id="agents-templates-heading">Start from a template</h2>
      <LoadingSkeleton v-if="templatesLoading" label="Loading templates…" compact />
      <div v-else-if="templatesFailed" class="agents-stale" role="status">
        <AlertCircle aria-hidden="true" /> Could not load agent templates.
        <button class="k-btn k-btn--ghost" type="button" @click="loadTemplates">Retry</button>
      </div>
      <AgentTemplateCards v-else-if="agentTemplates.length" :templates="agentTemplates" @select="type => emit('navigate', { kind: 'create', resource: 'agent', type })" />
      <p v-else class="agents-layout-empty">No templates are available.</p>
    </section>
    </div>
  </ResourcePage>
</template>