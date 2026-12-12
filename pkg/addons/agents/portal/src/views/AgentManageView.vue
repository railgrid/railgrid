<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  BookOpen,
  CalendarClock,
  Gauge,
  MessageSquare,
  SlidersHorizontal,
  Trash2,
  Wrench,
} from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourceDeleteFailure from '@portal/portalkit/ResourceDeleteFailure.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import Tabs, { type PortalTabItem } from '@portal/portalkit/Tabs.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { ensureAgentUIStyles } from '@portal/agentkit/styles'
import type { ApiClient } from '../api'
import { mutate } from '../mutate'
import { pathFor, type AgentTab, type Route } from '../routes'
import type { AppStore } from '../store'
import { isReady } from '../types'
import { sameDeleteTarget } from '../vue/tableDeletion'
import { useAgentDOMID, useAuthorityGuard, useStoreRevision } from '../vue/runtime'
import Activity from './Activity.vue'
import AgentConfig from './AgentConfig.vue'
import AgentSkillsWorkbench from './AgentSkillsWorkbench.vue'
import AgentWorkbench from './AgentWorkbench.vue'
import AgentsWorkbenchSection from './AgentsWorkbenchSection.vue'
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

ensureAgentUIStyles()

const domID = useAgentDOMID()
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

const notReady = computed(() => {
  const a = agent.value
  const ready = a?.status?.conditions?.find(c => c.type === 'Ready')
  if (!a || !ready || isReady(a)) return ''
  if (ready.observedGeneration && a.metadata.generation && ready.observedGeneration < a.metadata.generation) return ''
  return ready.reason || 'Not ready'
})
const notReadyMessage = computed(() => agent.value?.status?.conditions?.find(c => c.type === 'Ready')?.message || '')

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

const tabs = computed<PortalTabItem[]>(() => [
  { id: 'config', label: 'Config', icon: SlidersHorizontal, href: href({ kind: 'agent', name: props.name, tab: 'config' }) },
  { id: 'tools', label: 'Tools', icon: Wrench, href: href({ kind: 'agent', name: props.name, tab: 'tools' }) },
  { id: 'automation', label: 'Schedules & triggers', icon: CalendarClock, href: href({ kind: 'agent', name: props.name, tab: 'automation' }) },
  { id: 'runs', label: 'Runs', icon: Gauge, href: href({ kind: 'agent', name: props.name, tab: 'runs' }) },
  { id: 'skills', label: 'Skills', icon: BookOpen, href: href({ kind: 'agent', name: props.name, tab: 'skills' }) },
])

function selectTab(id: string): void {
  const next = MANAGE_TABS.includes(id as ManageTab) ? id as ManageTab : 'config'
  if (next === activeTab.value && !props.runId && !props.skillId && !props.automationCreateOpen) return
  emit('navigate', { kind: 'agent', name: props.name, tab: next })
}

function openChat(): void {
  emit('navigate', { kind: 'threads', agent: props.name })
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
const deleteButton = ref<HTMLButtonElement | null>(null)
const deleteFailure = ref('')
let deleteOperation = 0
watch([() => props.store, () => props.name], () => {
  deleteOperation++
  deleteBusy.value = false
  deleteFailure.value = ''
}, { flush: 'sync' })

async function remove(): Promise<void> {
  if (deleteBusy.value) return
  const target = agent.value
  if (!target) return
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
      <template #actions>
        <StatusBadge
          v-if="notReady"
          :status="notReady"
          tone="warning"
          :title="notReadyMessage || notReady"
        />
        <button
          v-if="agent"
          type="button"
          class="k-btn k-btn--primary"
          @click="openChat"
        >
          <MessageSquare :size="14" :stroke-width="1.75" aria-hidden="true" />
          Chat in Threads
        </button>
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
          <Tabs
            class="agents-manage-tabs"
            :tabs="tabs"
            :active="activeTab"
            aria-label="Agent configuration sections"
            @select="selectTab"
          />

          <div class="agents-manage-workbench">
            <AgentWorkbench :active="activeTab" :has-project="false">
              <template #config>
                <AgentConfig
                  :store="store"
                  :api="api"
                  :name="name"
                  workbench-sections
                  :automation-active="activeTab === 'automation'"
                  @navigate="handleChildNavigate"
                >
                  <template #destructive-actions>
                    <AgentsWorkbenchSection
                      class="agents-config-sec"
                      :heading-id="domID('agent-delete-heading')"
                      title="Delete agent"
                      description="Delete this agent, its chat history and its ServiceAccount."
                    >
                      <ResourceDeleteFailure
                        v-if="deleteFailure"
                        :title="`Could not delete agent ${name}`"
                        :message="deleteFailure"
                        :return-focus="deleteButton"
                        retry-hint="Use Delete agent to try again."
                        @dismiss="deleteFailure = ''"
                      />
                      <div class="agents-form-actions">
                        <button
                          ref="deleteButton"
                          class="k-btn k-btn--danger-solid"
                          type="button"
                          aria-label="Delete agent"
                          :aria-disabled="deleteBusy || undefined"
                          :aria-busy="deleteBusy ? 'true' : undefined"
                          @click="remove"
                        >
                          <Trash2 :stroke-width="1.75" aria-hidden="true" />
                          {{ deleteBusy ? 'Deleting agent…' : 'Delete agent' }}
                        </button>
                      </div>
                    </AgentsWorkbenchSection>
                  </template>
                </AgentConfig>
              </template>

              <template #runs>
                <Activity
                  v-if="runsMounted"
                  v-show="!runId"
                  :store="store"
                  :api="api"
                  :agent="name"
                  @navigate="handleChildNavigate"
                />
                <RunDetail
                  v-if="runsMounted && runId"
                  :key="runId"
                  :store="store"
                  :api="api"
                  :run-id="runId"
                  :embedded-agent="name"
                  @navigate="handleChildNavigate"
                />
              </template>

              <template #skills>
                <AgentSkillsWorkbench
                  v-if="skillsMounted"
                  :store="store"
                  :api="api"
                  :name="name"
                  :active="activeTab === 'skills'"
                  :requested-skill="requestedSkill"
                  @requested-skill-handled="nonce => { if (requestedSkill?.nonce === nonce) requestedSkill = null }"
                />
              </template>
            </AgentWorkbench>
          </div>
        </div>
      </template>
    </ResourcePage>
  </div>
</template>
