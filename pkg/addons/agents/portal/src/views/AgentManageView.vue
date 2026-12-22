<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  BookOpen,
  CalendarClock,
  Cpu,
  Gauge,
  MessageSquare,
  RefreshCw,
  ShieldCheck,
  SlidersHorizontal,
  Wrench,
} from 'lucide-vue-next'
import ActionMenu, { type ActionMenuItem } from '@portal/portalkit/ActionMenu.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourceDeleteFailure from '@portal/portalkit/ResourceDeleteFailure.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceStatCards, { type ResourceStatCard } from '@portal/portalkit/ResourceStatCards.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import Tabs, { type PortalTabItem } from '@portal/portalkit/Tabs.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { isHarnessAgent, runtimeSummary } from '../agent-config'
import type { ApiClient } from '../api'
import { mutate } from '../mutate'
import { pathFor, type AgentTab, type Route } from '../routes'
import type { AppStore } from '../store'
import { isReady } from '../types'
import { sameDeleteTarget } from '../vue/tableDeletion'
import { useAuthorityGuard, useStoreRevision } from '../vue/runtime'
import Activity from './Activity.vue'
import AgentConfigConsole from './AgentConfigConsole.vue'
import AgentSkillsConsole from './AgentSkillsConsole.vue'
import AgentToolsConsole from './AgentToolsConsole.vue'
import Automation from './Automation.vue'
import RunDetail from './RunDetail.vue'

type ManageTab = 'config' | 'tools' | 'automation' | 'runs' | 'skills'
type NavMode = 'push' | 'replace'

const MANAGE_TABS: readonly ManageTab[] = ['config', 'tools', 'automation', 'runs', 'skills']

const props = withDefaults(defineProps<{
  store: AppStore
  api: ApiClient
  name: string
  tab?: AgentTab
  runId?: string
  skillId?: string
  automationCreateOpen?: boolean
}>(), { tab: 'config' })

const emit = defineEmits<{ navigate: [route: Route, mode?: NavMode] }>()

const revision = useStoreRevision(() => props.store)
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)

const agent = computed(() => { revision.value; return props.store.agent(props.name) })
const slice = computed(() => { revision.value; return props.store.agents })
const title = computed(() => agent.value?.spec.displayName || agent.value?.metadata.name || props.name)
const subtitle = computed(() => agent.value?.spec.description || '')
const readError = computed(() => {
  if (!slice.value.error) return null
  return !slice.value.hasSnapshot ? `Could not load this agent. ${slice.value.error}` : slice.value.error
})

const deleting = computed(() => Boolean(agent.value?.metadata.deletionTimestamp))
const notReady = computed(() => {
  const a = agent.value
  const ready = a?.status?.conditions?.find(c => c.type === 'Ready')
  if (!a || !ready || isReady(a)) return ''
  if (ready.observedGeneration && a.metadata.generation && ready.observedGeneration < a.metadata.generation) return ''
  return ready.reason || 'Not ready'
})
const notReadyMessage = computed(() => agent.value?.status?.conditions?.find(c => c.type === 'Ready')?.message || '')

const statusLabel = computed(() => {
  if (deleteBusy.value || deleting.value) return 'Deleting'
  if (notReady.value) return notReady.value
  if (agent.value && isReady(agent.value)) return 'Ready'
  return 'Reconciling'
})
const statusTone = computed<'success' | 'warning' | 'muted'>(() => {
  if (deleteBusy.value || deleting.value || notReady.value) return 'warning'
  if (agent.value && isReady(agent.value)) return 'success'
  return 'muted'
})

const activeTab = computed<ManageTab>(() => {
  if (props.automationCreateOpen) return 'automation'
  return MANAGE_TABS.includes(props.tab as ManageTab) ? props.tab as ManageTab : 'config'
})

const runsMounted = ref(activeTab.value === 'runs')
const skillsMounted = ref(activeTab.value === 'skills')
const requestedSkill = ref<{ id: string; nonce: number } | null>(null)
let skillRequestNonce = 0
watch(activeTab, next => {
  if (next === 'runs') runsMounted.value = true
  if (next === 'skills') skillsMounted.value = true
}, { immediate: true })
watch(() => props.skillId, (next) => {
  requestedSkill.value = next ? { id: next, nonce: ++skillRequestNonce } : null
}, { immediate: true })

function href(route: Route): string {
  const base = (props.api.ctx.basePath ?? '').replace(/\/+$/, '')
  return `${base}/${pathFor(route)}`
}

const backHref = computed(() => href({ kind: 'menu', menu: 'agents' }))

const interactiveToolCount = computed(() => {
  const a = agent.value
  if (!a || isHarnessAgent(a)) return undefined
  const names = new Set<string>([
    ...(a.spec.tools?.interactive?.connections || []).map(c => c.name),
    ...(a.spec.tools?.background?.connections || []).map(c => c.name),
  ])
  return names.size || undefined
})
const scheduleCount = computed(() => {
  revision.value
  return props.store.schedules.data.filter(s => s.spec.agentRef === props.name).length
})
const triggerCount = computed(() => {
  revision.value
  return props.store.triggers.data.filter(t => t.spec.agentRef === props.name).length
})
const automationCount = computed(() => (scheduleCount.value + triggerCount.value) || undefined)
const enabledSkillsCount = computed(() => agent.value?.spec.skills?.length || undefined)
const pendingReviewCount = computed(() => {
  revision.value
  return props.store.pendingInbox().filter(item => item.agentName === props.name).length
})

const summaryCards = computed<ResourceStatCard[]>(() => {
  const a = agent.value
  if (!a) return []
  const harness = isHarnessAgent(a)
  const runtime = runtimeSummary(props.store, a)
  const runtimeValue = runtime.label || a.spec.runtime?.model?.modelRef?.name || 'Not configured'
  const sa = a.status?.serviceAccount
  const workspacePermissions = a.spec.workspacePermissions || 'Write'
  const channelCount = a.spec.channels?.length ?? 0
  const autoTotal = scheduleCount.value + triggerCount.value
  return [
    {
      id: 'runtime',
      label: 'Runtime & model',
      value: runtimeValue,
      detail: runtime.blocker || (harness ? 'Coding harness' : 'Model runtime'),
      icon: Cpu,
      tone: runtime.blocker ? 'warning' : 'default',
      mono: !harness && Boolean(runtime.label),
    },
    {
      id: 'access',
      label: 'Identity & access',
      value: workspacePermissions === 'None' ? 'Scoped grants only' : `Workspace ${workspacePermissions.toLowerCase()} access`,
      detail: sa?.name ? `${sa.namespace || 'default'}/${sa.name}` : 'Provisioning ServiceAccount…',
      icon: ShieldCheck,
      tone: sa?.name ? 'success' : 'default',
    },
    {
      id: 'automation',
      label: 'Channels & automation',
      value: `${channelCount} ${channelCount === 1 ? 'channel' : 'channels'} · ${autoTotal} ${autoTotal === 1 ? 'automation' : 'automations'}`,
      detail: pendingReviewCount.value > 0
        ? `${pendingReviewCount.value} pending review`
        : `${enabledSkillsCount.value ?? 0} workspace ${(enabledSkillsCount.value ?? 0) === 1 ? 'skill' : 'skills'} configured`,
      icon: CalendarClock,
      tone: pendingReviewCount.value > 0 ? 'warning' : 'default',
    },
  ]
})

const tabs = computed<PortalTabItem[]>(() => [
  { id: 'config', label: 'Config', icon: SlidersHorizontal, href: href({ kind: 'agent', name: props.name, tab: 'config' }) },
  { id: 'tools', label: 'Tools', icon: Wrench, count: interactiveToolCount.value, href: href({ kind: 'agent', name: props.name, tab: 'tools' }) },
  { id: 'automation', label: 'Schedules & triggers', icon: CalendarClock, count: automationCount.value, href: href({ kind: 'agent', name: props.name, tab: 'automation' }) },
  { id: 'runs', label: 'Runs', icon: Gauge, count: pendingReviewCount.value || undefined, href: href({ kind: 'agent', name: props.name, tab: 'runs' }) },
  { id: 'skills', label: 'Skills', icon: BookOpen, count: enabledSkillsCount.value, href: href({ kind: 'agent', name: props.name, tab: 'skills' }) },
])

function selectTab(id: string): void {
  const next = MANAGE_TABS.includes(id as ManageTab) ? id as ManageTab : 'config'
  if (next === activeTab.value && !props.runId && !props.skillId && !props.automationCreateOpen) return
  emit('navigate', { kind: 'agent', name: props.name, tab: next })
}

function openChat(): void {
  emit('navigate', { kind: 'threads', agent: props.name })
}

const refreshing = ref(false)
let refreshOperation = 0
watch([() => props.store, () => props.name], () => {
  refreshOperation++
  refreshing.value = false
}, { flush: 'sync' })
async function refreshAll(): Promise<void> {
  if (refreshing.value) return
  const operation = ++refreshOperation
  refreshing.value = true
  try {
    await props.store.refreshAll(['agents', 'models', 'modelProviders', 'toolConnections', 'channels', 'schedules', 'triggers', 'edges', 'inbox'])
  } finally {
    if (operation === refreshOperation) refreshing.value = false
  }
}

function handleChildNavigate(route: Route, mode?: NavMode): void {
  if (route.kind === 'agent' && route.tab === 'chat') {
    emit('navigate', { kind: 'threads', agent: route.name, ...(route.threadID ? { threadID: route.threadID } : {}) }, mode)
    return
  }
  if (route.kind === 'run') {
    emit('navigate', { kind: 'agent', name: props.name, tab: 'runs', runID: route.id }, mode)
    return
  }
  emit('navigate', route, mode)
}

const deleteBusy = ref(false)
const deleteFailure = ref('')
let deleteOperation = 0
watch([() => props.store, () => props.name], () => {
  deleteOperation++
  deleteBusy.value = false
  deleteFailure.value = ''
}, { flush: 'sync' })

const actionItems = computed<ActionMenuItem[]>(() => [
  { id: 'copy-name', label: 'Copy resource name', disabled: !agent.value },
  {
    id: 'delete',
    label: (deleteBusy.value || deleting.value) ? 'Deleting agent…' : 'Delete agent',
    tone: 'danger',
    disabled: !agent.value || deleteBusy.value || deleting.value,
    busy: deleteBusy.value || deleting.value,
  },
])

async function copyResourceName(): Promise<void> {
  const resourceName = agent.value?.metadata.name || props.name
  const clipboard = typeof navigator !== 'undefined' ? navigator.clipboard : undefined
  if (!clipboard?.writeText) {
    toast('error', `Could not copy ${resourceName}.`)
    return
  }
  try {
    await clipboard.writeText(resourceName)
    toast('ok', `Copied ${resourceName}.`)
  } catch {
    toast('error', `Could not copy ${resourceName}.`)
  }
}

function selectHeaderAction(id: string): void {
  if (id === 'copy-name') {
    void copyResourceName()
    return
  }
  if (id === 'delete') void remove()
}

async function remove(): Promise<void> {
  if (deleteBusy.value) return
  const target = agent.value
  if (!target || deleting.value) return
  const authority = captureAuthority()
  const name = props.name
  const ok = await confirmDialog({
    title: `Delete agent “${name}”?`,
    message: 'This also deletes its chat history and its ServiceAccount.',
    danger: true,
    confirmLabel: 'Delete agent',
  })
  if (
    !ok
    || !authorityIsCurrent(authority)
    || name !== props.name
    || deleteBusy.value
    || deleting.value
    || !sameDeleteTarget(target, agent.value ?? undefined, item => item.metadata.uid)
  ) return
  const operation = ++deleteOperation
  const isCurrent = () => operation === deleteOperation && authorityIsCurrent(authority) && name === props.name
  deleteBusy.value = true
  try {
    const result = await mutate(authority.store, {
      run: async () => { await authority.api.deleteAgent(name, target.metadata.uid); return true },
      success: `Agent deletion requested for ${name}.`,
      failure: 'Delete failed',
      reload: ['agents'],
      awaitReload: true,
      onFailure: e => {
        if (isCurrent()) deleteFailure.value = (e as Error).message || 'The request failed.'
        return true
      },
    })
    if (result && isCurrent()) {
      deleteFailure.value = ''
      emit('navigate', { kind: 'menu', menu: 'agents' })
    }
  } finally {
    if (operation === deleteOperation) deleteBusy.value = false
  }
}
</script>

<template>
  <div class="agents-manage-page">
    <ResourceBackLink
      :href="backHref"
      :disabled="deleteBusy"
      @back="emit('navigate', { kind: 'menu', menu: 'agents' })"
    >
      Agents
    </ResourceBackLink>
    <ResourcePage
      :title="title"
      kind="Agent"
      :subtitle="subtitle"
      :loaded="slice.hasSnapshot"
      :loading="slice.loading"
      :error="readError"
      :stale="slice.hasSnapshot && !!slice.error"
      retryable
      @retry="store.refresh('agents')"
    >
      <template v-if="agent" #meta>
        <template v-if="agent.spec.displayName && agent.spec.displayName !== agent.metadata.name">
          <code>{{ agent.metadata.name }}</code>
          <span class="k-resource-page__separator" aria-hidden="true">·</span>
        </template>
        <span>{{ isHarnessAgent(agent) ? 'Coding harness runtime' : 'Model runtime' }}</span>
      </template>

      <template v-if="agent" #status>
        <StatusBadge
          :status="statusLabel"
          :tone="statusTone"
          :title="notReadyMessage || statusLabel"
        />
      </template>

      <template #actions>
        <button
          v-if="agent"
          type="button"
          class="k-btn k-btn--primary"
          @click="openChat"
        >
          <MessageSquare :size="14" :stroke-width="1.75" aria-hidden="true" />
          Chat in Threads
        </button>
        <button
          v-if="agent"
          type="button"
          class="k-btn k-btn--ghost"
          aria-label="Refresh agent"
          :disabled="deleteBusy"
          :aria-busy="refreshing || undefined"
          @click="refreshAll"
        >
          <RefreshCw :size="14" :class="{ 'k-spin': refreshing }" :stroke-width="1.75" aria-hidden="true" />
          {{ refreshing ? 'Refreshing…' : 'Refresh' }}
        </button>
        <ActionMenu
          v-if="agent"
          label="More agent actions"
          :items="actionItems"
          :busy="deleteBusy"
          busy-label="Deleting agent…"
          :disabled="!agent || deleteBusy"
          @select="selectHeaderAction"
        />
      </template>

      <template v-if="agent" #summary>
        <ResourceStatCards :cards="summaryCards" density="compact" aria-label="Agent summary" />
      </template>

      <template #body>
        <LoadingSkeleton v-if="!agent && !slice.hasSnapshot" label="Loading agent…" />
        <InlineNotification
          v-else-if="!agent"
          tone="warning"
          :title="`No agent named “${name}”`"
          :message="`Could not find “${name}” in ${slice.error ? 'the last loaded workspace snapshot' : 'this workspace'}.`"
          action-label="Back to Agents"
          @action="emit('navigate', { kind: 'menu', menu: 'agents' })"
        />
        <div v-else class="agents-manage-body">
          <ResourceDeleteFailure
            v-if="deleteFailure"
            :title="`Could not delete agent ${name}`"
            :message="deleteFailure"
            retry-hint="Use More agent actions → Delete agent to try again."
            @dismiss="deleteFailure = ''"
          />
          <InlineNotification
            v-if="notReady"
            tone="warning"
            :title="`Agent not ready (${notReady})`"
            :message="notReadyMessage || 'Review Runtime configuration and Health conditions below.'"
          />

          <Tabs
            class="agents-manage-tabs"
            :tabs="tabs"
            :active="activeTab"
            aria-label="Agent configuration sections"
            @select="selectTab"
          />

          <div class="agents-manage-content">
            <AgentConfigConsole
              v-show="activeTab === 'config'"
              :store="store"
              :api="api"
              :name="name"
              @navigate="handleChildNavigate"
            />
            <AgentToolsConsole
              v-if="activeTab === 'tools'"
              :store="store"
              :api="api"
              :name="name"
            />
            <div v-if="activeTab === 'automation'" class="agents-manage-stack">
              <Automation
                :store="store"
                :api="api"
                kind="schedule"
                :agent="name"
                :workbench="false"
                :workbench-active="true"
                @navigate="handleChildNavigate"
              />
              <Automation
                :store="store"
                :api="api"
                kind="trigger"
                :agent="name"
                :workbench="false"
                :workbench-active="true"
                @navigate="handleChildNavigate"
              />
            </div>
            <div v-if="runsMounted" v-show="activeTab === 'runs'">
              <Activity
                v-show="!runId"
                :store="store"
                :api="api"
                :agent="name"
                :workbench="false"
                @navigate="handleChildNavigate"
              />
              <RunDetail
                v-if="runId"
                :key="runId"
                :store="store"
                :api="api"
                :run-id="runId"
                :embedded-agent="name"
                @navigate="handleChildNavigate"
              />
            </div>
            <div v-if="skillsMounted" v-show="activeTab === 'skills'">
              <AgentSkillsConsole
                :store="store"
                :api="api"
                :name="name"
                :active="activeTab === 'skills'"
                :requested-skill="requestedSkill"
                @requested-skill-handled="nonce => { if (requestedSkill?.nonce === nonce) requestedSkill = null }"
              />
            </div>
          </div>
        </div>
      </template>
    </ResourcePage>
  </div>
</template>
