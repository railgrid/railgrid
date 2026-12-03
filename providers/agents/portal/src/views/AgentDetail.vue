<script setup lang="ts">
import ResourceDeleteFailure from '../portalkit/ResourceDeleteFailure.vue'
import StatusBadge from '../portalkit/StatusBadge.vue'
import ChatTitleControl from '../components/ChatTitleControl.vue'
import { computed, ref, watch } from 'vue'
import { Bot, PanelRight, Trash2 } from 'lucide-vue-next'
import type { ApiClient } from '../api'
import { mutate } from '../mutate'
import { confirmDialog } from '../portalkit/confirm'
import AIConversationIdentity from '../agentkit/AIConversationIdentity.vue'
import AIWorkspace from '../agentkit/AIWorkspace.vue'
import ResourceBackLink from '../portalkit/ResourceBackLink.vue'
import ResourcePage from '../portalkit/ResourcePage.vue'
import { hashFor, type AgentTab, type HashHistoryMode, type Route } from '../router'
import {
  activateAgentWorkbenchTab,
  closeAgentWorkbenchTab,
  createDefaultAgentWorkbenchState,
  openAgentWorkbenchLauncher,
  openAgentWorkbenchTab,
  reorderAgentWorkbenchTab,
  selectAgentWorkbenchLauncherTab,
  type AgentWorkbenchBuiltInTab,
  type AgentWorkbenchState,
  type AgentWorkbenchTabDropPlacement,
  type AgentWorkbenchTabKind,
} from '../agent-workbench'
import type { AppStore } from '../store'
import { sameDeleteTarget } from '../vue/tableDeletion'
import { useAgentDOMID, useAuthorityGuard, useStoreRevision } from '../vue/runtime'
import Activity from './Activity.vue'
import AgentChat from './AgentChat.vue'
import AgentConfig from './AgentConfig.vue'
import AgentWorkbench from './AgentWorkbench.vue'
import AgentWorkbenchHeader from './AgentWorkbenchHeader.vue'
import AgentWorkbenchLauncher from './AgentWorkbenchLauncher.vue'
import AgentSkillsWorkbench from './AgentSkillsWorkbench.vue'
import AgentsWorkbenchSection from './AgentsWorkbenchSection.vue'
import RunDetail from './RunDetail.vue'

type WorkbenchTab = AgentWorkbenchTabKind
type AIWorkspaceHandle = {
  open: (trigger?: HTMLElement | null) => void
  close: () => void
}

const domID = useAgentDOMID()

const props = defineProps<{
  store: AppStore
  api: ApiClient
  name: string
  tab: AgentTab
  automationCreateOpen?: boolean
  runId?: string
  sessionId?: string
  from?: 'threads'
  draft?: string
  authorityEpoch: number
  compact?: boolean
  composerOnly?: boolean
  overlay?: boolean
  overlayHidden?: boolean
  pageContext?: string
  hostCommands?: import('../types').HostCommandSummary[]
  focusNewComposer?: boolean
}>()
const emit = defineEmits<{ navigate: [route: Route, mode?: HashHistoryMode] }>()
const revision = useStoreRevision(() => props.store)
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)
const threadsHref = computed(() => {
  const navBase = props.api.context()?.navigationBasePath
  if (typeof navBase === 'string' && /\/providers\/agents\/?$/.test(navBase)) {
    return navBase.replace(/\/providers\/agents\/?$/, '/threads')
  }
  return '/threads'
})
function goBackToThreads(): void {
  if (typeof window !== 'undefined') window.location.assign(threadsHref.value)
}
const deleteBusy = ref(false)
const deleteButton = ref<HTMLButtonElement | null>(null)
const deleteFailure = ref('')
let deleteOperation = 0
watch([() => props.store, () => props.name, () => props.authorityEpoch], () => {
  deleteOperation++
  deleteBusy.value = false
  deleteFailure.value = ''
}, { flush: 'sync' })
const workspace = ref<AIWorkspaceHandle | null>(null)

const agent = computed(() => {
  revision.value
  return props.store.agent(props.name)
})
const slice = computed(() => {
  revision.value
  return { ...props.store.agents }
})
const title = computed(() => agent.value?.spec.displayName || agent.value?.metadata.name || props.name)
const subtitle = computed(() => agent.value?.spec.description || '')
const readError = computed(() => {
  if (!slice.value.error) return null
  return !slice.value.hasSnapshot
    ? `Could not load this agent. ${slice.value.error}`
    : slice.value.error
})
function isMobileViewport(): boolean {
  if (typeof window === 'undefined') return false
  if (typeof window.matchMedia === 'function') return window.matchMedia('(max-width: 767px)').matches
  return window.innerWidth <= 767
}

// Layout choices are local to this browser, caller, workspace, and agent.
const workbenchStorageKey = computed(() => {
  const tenantKey = props.api.tenantKey()
  const user = props.api.context()?.user
  const userKey = user?.sub || user?.userId || user?.email || ''
  return `railgrid:agents:workbench:${encodeURIComponent(JSON.stringify([tenantKey, userKey, props.name]))}:keep-open:v2`
})
function preferredWorkbenchOpen(): boolean {
  try { return localStorage.getItem(workbenchStorageKey.value) === '1' }
  catch { return false }
}
const keepWorkbenchOpen = ref(preferredWorkbenchOpen())
function setKeepWorkbenchOpen(event: Event): void {
  keepWorkbenchOpen.value = (event.target as HTMLInputElement).checked
  try {
    localStorage.setItem(workbenchStorageKey.value, keepWorkbenchOpen.value ? '1' : '0')
  } catch { /* Storage may be unavailable. */ }
}

const workbenchExplicitlyOpened = ref(props.tab !== 'chat')
const workspaceCompact = ref(isMobileViewport())
function initialWorkbenchOpen(): boolean {
  return !props.compact && (props.tab !== 'chat' ||
    (!props.focusNewComposer && !workspaceCompact.value && keepWorkbenchOpen.value))
}
const workspaceOpen = ref(initialWorkbenchOpen())
let inspectionActive = false
let inspectionWorkspaceOpen: boolean | null = null
let workbenchIntentVersion = 0
let inspectionIntentVersion = 0
watch(() => props.compact, () => {
  workbenchIntentVersion += 1
  workbenchExplicitlyOpened.value = props.tab !== 'chat'
  workspaceOpen.value = initialWorkbenchOpen()
  if (workspaceOpen.value) ensureWorkbenchSurfaceMounted(workbench.value.activeTabID)
})
const initialWorkbenchState = props.tab === 'chat'
  ? createDefaultAgentWorkbenchState()
  : openAgentWorkbenchTab(createDefaultAgentWorkbenchState(), props.tab)
const workbench = ref<AgentWorkbenchState>(initialWorkbenchState)
const configMounted = ref(props.tab === 'config' || props.tab === 'tools' || props.tab === 'automation' || (props.tab === 'chat' && workspaceOpen.value))
const runsMounted = ref(props.tab === 'runs')
const skillsMounted = ref(props.tab === 'skills')
const workbenchTab = computed(() => workbench.value.activeTabID)

watch(workbenchStorageKey, () => {
  keepWorkbenchOpen.value = preferredWorkbenchOpen()
  workspaceOpen.value = initialWorkbenchOpen()
  if (workspaceOpen.value) ensureWorkbenchSurfaceMounted(workbench.value.activeTabID)
})

function navigate(route: Route, mode?: HashHistoryMode): void { emit('navigate', route, mode) }

function ensureWorkbenchSurfaceMounted(tab: AgentWorkbenchTabKind): void {
  if (tab === 'config' || tab === 'tools' || tab === 'automation') configMounted.value = true
  if (tab === 'runs') runsMounted.value = true
  if (tab === 'skills') skillsMounted.value = true
}

watch([() => props.tab, () => props.automationCreateOpen], ([tab, createOpen], [previousTab]) => {
  // The launcher can stay selected at the Automation URL. Entering its
  // create route explicitly selects Automation even when the tab prop is unchanged.
  if (tab === previousTab && !createOpen) return
  if (inspectionActive) workbenchIntentVersion += 1
  workbenchExplicitlyOpened.value = tab !== 'chat'
  if (tab !== 'chat') {
    workbench.value = openAgentWorkbenchTab(workbench.value, tab)
    workspaceOpen.value = true
    ensureWorkbenchSurfaceMounted(tab)
  } else {
    // Chat is also the route used by an explicit workbench close and by
    // browser Back. Keep that close authoritative until the user reopens it.
    workspaceOpen.value = false
  }
})

function handleInspectionOpen(open: boolean): void {
  if (open) {
    if (inspectionActive) return
    inspectionActive = true
    inspectionWorkspaceOpen = workspaceOpen.value
    inspectionIntentVersion = workbenchIntentVersion
    if (workspaceOpen.value) workspaceOpen.value = false
    return
  }
  if (!inspectionActive) return
  inspectionActive = false
  const shouldRestore = inspectionWorkspaceOpen === true && workbenchIntentVersion === inspectionIntentVersion
  inspectionWorkspaceOpen = null
  if (shouldRestore) {
    workspaceOpen.value = true
    ensureWorkbenchSurfaceMounted(workbench.value.activeTabID)
  }
}
function toggleWorkbench(event: MouseEvent): void {
  workbenchIntentVersion += 1
  const trigger = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
  if (workspaceOpen.value) {
    workspace.value?.close()
    return
  }
  workbenchExplicitlyOpened.value = true
  workspace.value?.open(trigger)
  workspaceOpen.value = true
  ensureWorkbenchSurfaceMounted(workbench.value.activeTabID)
  if (workbench.value.activeTabID !== 'launcher') {
    navigate({ kind: 'agent', name: props.name, tab: workbench.value.activeTabID })
  }
}

function openAgentConfig(event: MouseEvent): void {
  const trigger = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
  workspace.value?.open(trigger)
  workbench.value = openAgentWorkbenchTab(workbench.value, 'config')
  selectWorkbenchTab('config')
}

function onWorkspaceCompactChange(compact: boolean): void {
  workspaceCompact.value = compact
  if (compact && !workbenchExplicitlyOpened.value) {
    workspaceOpen.value = false
    if (inspectionActive) workbenchIntentVersion += 1
  }
}

function closeWorkbench(): void {
  workbenchIntentVersion += 1
  workbenchExplicitlyOpened.value = false
  workspaceOpen.value = false
  navigate({ kind: 'agent', name: props.name, tab: 'chat' })
}

function selectWorkbenchTab(tab: WorkbenchTab): void {
  workbenchIntentVersion += 1
  workbenchExplicitlyOpened.value = true
  workbench.value = activateAgentWorkbenchTab(workbench.value, tab)
  workspaceOpen.value = true
  ensureWorkbenchSurfaceMounted(tab)
  if (tab !== 'launcher') navigate({ kind: 'agent', name: props.name, tab })
}

function openWorkbenchLauncherTab(): void {
  workbenchIntentVersion += 1
  workbenchExplicitlyOpened.value = true
  workspace.value?.open()
  workspaceOpen.value = true
  workbench.value = openAgentWorkbenchLauncher(workbench.value)
}

function selectWorkbenchLauncherTab(tab: AgentWorkbenchBuiltInTab): void {
  workbenchIntentVersion += 1
  workbenchExplicitlyOpened.value = true
  workbench.value = selectAgentWorkbenchLauncherTab(workbench.value, tab)
  workspaceOpen.value = true
  ensureWorkbenchSurfaceMounted(tab)
  navigate({ kind: 'agent', name: props.name, tab })
}

function closeWorkbenchTab(tab: WorkbenchTab): void {
  workbenchIntentVersion += 1
  workbenchExplicitlyOpened.value = true
  const wasActive = workbench.value.activeTabID === tab
  workbench.value = closeAgentWorkbenchTab(workbench.value, tab)
  if (wasActive && workbench.value.activeTabID !== 'launcher') {
    workspaceOpen.value = true
    navigate({ kind: 'agent', name: props.name, tab: workbench.value.activeTabID })
  }
}

function reorderWorkbenchTabs(
  draggedTab: WorkbenchTab,
  targetTab: WorkbenchTab,
  placement: AgentWorkbenchTabDropPlacement,
): void {
  workbench.value = reorderAgentWorkbenchTab(workbench.value, draggedTab, targetTab, placement)
}

function handleChildNavigate(route: Route, mode?: HashHistoryMode): void {
  workbenchIntentVersion += 1
  if (route.kind === 'run') {
    navigate({ kind: 'agent', name: props.name, tab: 'runs', runID: route.id }, mode)
    return
  }
  if (route.kind === 'agent' && route.name === props.name) {
    if (route.tab !== 'chat') workbench.value = openAgentWorkbenchTab(workbench.value, route.tab)
    navigate({ kind: 'agent', name: props.name, tab: route.tab, ...(route.tab === 'runs' && route.runID ? { runID: route.runID } : {}) }, mode)
    return
  }
  navigate(route, mode)
}

async function remove(): Promise<void> {
  if (deleteBusy.value) return
  const target = agent.value
  if (!target) return
  const authority = captureAuthority()
  const name = props.name
  const ok = await confirmDialog({
    title: `Delete agent “${name}”?`,
    message: 'This also deletes its chat history.',
    danger: true,
    confirmLabel: 'Delete agent',
  })
  if (!ok || !authorityIsCurrent(authority) || name !== props.name || deleteBusy.value ||
      !sameDeleteTarget(target, agent.value ?? undefined, item => item.metadata.uid)) return
  const operation = ++deleteOperation
  const isCurrent = () => operation === deleteOperation && authorityIsCurrent(authority) && name === props.name
  deleteBusy.value = true
  try {
    const result = await mutate(authority.store, {
      run: async () => { await authority.store.deleteAgent(name, target.metadata.uid); return true },
      success: `Agent deletion requested for ${name}.`,
      failure: 'Delete failed',
      onFailure: () => {
        if (isCurrent()) deleteFailure.value = 'The request failed.'
        return true
      },
      telemetry: { ok: 'agent_deleted', failed: 'agent_delete_failed' },
    })
    if (result && isCurrent()) {
      deleteFailure.value = ''
      navigate({ kind: 'menu', menu: 'agents' })
    }
  } finally {
    if (operation === deleteOperation) deleteBusy.value = false
  }
}

</script>

<template>
  <div class="agents-detail agents-detail--workspace">
    <ResourcePage
      class="agents-resource-page"
      :title="title"
      fill
      :show-header="!agent || !slice.hasSnapshot"
      kind="Agent"
      :subtitle="subtitle"
      :loaded="slice.hasSnapshot"
      :loading="slice.loading"
      :error="readError"
      :stale="slice.hasSnapshot && !!slice.error"
      retryable
      @retry="store.load('agents')"
    >
      <template #body>
        <div v-if="!agent" class="k-card agents-state agents-state-empty" role="status">
          No agent named “{{ name }}” in {{ slice.error ? 'the last loaded workspace snapshot' : 'this workspace' }}.
        </div>
        <div v-else class="agents-resource-body agents-resource-body--workspace">
          <AIWorkspace
            ref="workspace"
            :id="domID('agents-workbench')"
            class="agents-workspace"
            data-agent-workspace
            :open="workspaceOpen && !compact"
            :mobile-breakpoint="767"
            aria-label="Agent workspace"
            conversation-label="Agent conversation"
            workbench-label="Agent workbench"
            @compact-change="onWorkspaceCompactChange"
            @close="closeWorkbench"
          >
            <template #conversation>
              <AgentChat
                class="agents-conversation-page"
                :store="store"
                :api="api"
                :name="name"
                :compact="compact"
                :overlay="overlay"
                :overlay-hidden="overlayHidden"
                :conversation-hidden="workspaceOpen && workspaceCompact && !compact"
                :composer-only="composerOnly"
                :focus-new-composer="focusNewComposer"
                :page-context="pageContext"
                :host-commands="hostCommands"
                :initial-session-id="sessionId"
                :initial-draft="draft"
                @navigate="handleChildNavigate"
                @inspection-open="handleInspectionOpen"
              >
                <template #leading>
                  <ResourceBackLink
                    v-if="!overlay && from === 'threads'"
                    class="k-ai-conversation-back"
                    :href="threadsHref"
                    aria-label="Back to Threads"
                    title="Back to Threads"
                    @back="goBackToThreads"
                  >Threads</ResourceBackLink>
                  <ResourceBackLink
                    v-else-if="!overlay"
                    class="k-ai-conversation-back"
                    icon-only
                    :href="hashFor({ kind: 'menu', menu: 'agents' })"
                    :disabled="deleteBusy"
                    aria-label="Back to agents"
                    title="Back to agents"
                    @back="navigate({ kind: 'menu', menu: 'agents' })"
                  />
                  <span v-if="!overlay" class="k-ai-conversation-header__divider" aria-hidden="true" />
                </template>
                <template #heading="{ titleControl }">
                  <AIConversationIdentity class="agents-agent-heading">
                    <template #icon>
                      <Bot :size="16" :stroke-width="1.75" aria-hidden="true" />
                    </template>
                    <template #title>
                      <ChatTitleControl v-bind="titleControl" />
                    </template>
                    <template #context>
                      <h1 data-agent-workspace-title :title="title">{{ title }}</h1>
                    </template>
                  </AIConversationIdentity>
                </template>
                <template #actions>
                  <StatusBadge v-if="agent.status?.suspendedReason" class="agents-agent-status" :status="agent.status.suspendedReason" tone="warning" :title="agent.status.suspendedReason" />
                  <button
                    v-if="!compact"
                    class="k-icon-action agents-workbench-toggle"
                    type="button"
                    :aria-controls="domID('agents-workbench')"
                    data-agent-workbench-toggle
                    :aria-expanded="workspaceOpen ? 'true' : 'false'"
                    :aria-label="workspaceOpen ? 'Hide workbench' : 'Show workbench'"
                    :title="workspaceOpen ? 'Hide workbench' : 'Show workbench'"
                    @click="toggleWorkbench"
                  >
                    <PanelRight :stroke-width="1.75" aria-hidden="true" />
                  </button>
                </template>
                <template v-if="!compact" #empty-setup>
                  <button
                    v-show="!workspaceOpen"
                    class="k-ai-launcher__card agents-chat-starter agents-chat-setup"
                    type="button"
                    :aria-labelledby="domID('agents-chat-setup-title')"
                    :aria-describedby="domID('agents-chat-setup-description')"
                    @click="openAgentConfig"
                  >
                    <span>
                      <strong :id="domID('agents-chat-setup-title')">Configure agent</strong>
                      <span :id="domID('agents-chat-setup-description')">Edit instructions, tools, and automation in the Workbench.</span>
                    </span>
                    <PanelRight :size="16" :stroke-width="1.75" aria-hidden="true" />
                  </button>
                </template>
              </AgentChat>
            </template>
            <template #workbench-header>
              <AgentWorkbenchHeader
                :tabs="workbench.tabs"
                :active="workbenchTab"
                @select="selectWorkbenchTab"
                @close="closeWorkbenchTab"
                @reorder="reorderWorkbenchTabs"
                @new-tab="openWorkbenchLauncherTab"
              />
            </template>
            <template #workbench>
              <AgentWorkbench :active="workbenchTab">
                <template #config>
                  <AgentConfig v-if="configMounted" :store="store" :api="api" :name="name" :authority-epoch="authorityEpoch" workbench-sections :automation-active="workspaceOpen && !compact && workbenchTab === 'automation'" @navigate="handleChildNavigate">
                    <template #destructive-actions>
                      <AgentsWorkbenchSection v-if="!workspaceCompact" class="agents-config-sec" :heading-id="domID('agent-layout-heading')" title="Layout">
                        <label class="agents-check k-checkbox-hit">
                          <input class="k-checkbox" type="checkbox" data-keep-workbench-open :checked="keepWorkbenchOpen" @change="setKeepWorkbenchOpen" />
                          Keep the workbench open on desktop
                        </label>
                      </AgentsWorkbenchSection>
                      <AgentsWorkbenchSection class="agents-config-sec" :heading-id="domID('agent-delete-heading')" title="Delete agent" description="Delete this agent and its chat history.">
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
                  <Activity v-if="runsMounted" v-show="!runId" :store="store" :api="api" :agent="name" :authority-epoch="authorityEpoch" @navigate="handleChildNavigate" />
                  <RunDetail v-if="runsMounted && runId" :store="store" :api="api" :run-id="runId" :embedded-agent="name" :authority-epoch="authorityEpoch" @navigate="handleChildNavigate" />
                </template>
                <template #skills>
                  <AgentSkillsWorkbench v-if="skillsMounted" :store="store" :api="api" :name="name" :authority-epoch="authorityEpoch" :active="workspaceOpen && !compact && workbenchTab === 'skills'" @navigate="handleChildNavigate" />
                </template>
                <template #launcher>
                  <AgentWorkbenchLauncher :tabs="workbench.tabs" :active="workbenchTab === 'launcher'" @select="selectWorkbenchLauncherTab" />
                </template>
              </AgentWorkbench>
            </template>
          </AIWorkspace>
        </div>
      </template>
    </ResourcePage>
  </div>
</template>
