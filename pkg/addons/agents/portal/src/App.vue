<script setup lang="ts">
// The agents add-on's shell: its sections as tabs (Agents, Activity,
// Channels, Webhooks: the ones the console's navigation lists below the
// add-on, assets/addon.yaml) and the routed pages. Models, skills and tool
// connections are the ai add-on's, reached from the console's navigation,
// not from here. Routing is the console's: the page reads ctx.subPath and
// moves with ctx.navigate (routes.ts).
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { Bot, Gauge, Megaphone, Webhook } from 'lucide-vue-next'
import ConfirmDialog from '@portal/portalkit/ConfirmDialog.vue'
import { provideAgentThreadReturn } from '@portal/portalkit/agentThreadReturn'
import { resolveConfirm } from '@portal/portalkit/confirm'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import Tabs, { type PortalTabItem } from '@portal/portalkit/Tabs.vue'
import ToastHost from '@portal/portalkit/ToastHost.vue'
import { ApiClient } from './api'
import { activeMenu, parseRoute, pathFor, type MenuKey, type Route } from './routes'
import { createStore, type AppStore, type SliceKey } from './store'
import type { RailgridContext } from './types'
import { provideAgentsRuntime } from './vue/runtime'
import { offerPendingProjectHandoff } from './projectAffinity'
import Activity from './views/Activity.vue'
import AgentCreate from './views/AgentCreate.vue'
import AgentManageView from './views/AgentManageView.vue'
import AgentsList from './views/AgentsList.vue'
import ProjectsList from './views/ProjectsList.vue'
import ProjectFullscreenView from './views/ProjectFullscreenView.vue'
import ThreadsWorkspace from './views/ThreadsWorkspace.vue'
import Automation from './views/Automation.vue'
import Channels from './views/Channels.vue'
import RunDetail from './views/RunDetail.vue'
import Webhooks from './views/Webhooks.vue'
import AgentOverlay from './views/AgentOverlay.vue'

const props = defineProps<{ ctx: RailgridContext | null; host?: HTMLElement }>()
provideAgentThreadReturn(() => props.ctx?.agentThreadReturn)

const contextUsable = computed(() => !!props.ctx?.cluster && typeof props.ctx.fetch === 'function')
const route = computed<Route>(() => parseRoute(props.ctx?.subPath))

// The client and the store belong to one workspace and one signed-in user;
// either changing is a new authority: new client, new store, every page
// remounted, an open confirmation refused.
const authorityEpoch = ref(0)
const api = shallowRef<ApiClient>(null as unknown as ApiClient)
const store = shallowRef<AppStore>(null as unknown as AppStore)
const ctxRef = shallowRef<RailgridContext | null>(null)
const hostRef = ref<HTMLElement | null>(props.host ?? null)
let authorityKey = ''
watch(
  [() => props.ctx?.cluster, () => props.ctx?.user?.id || props.ctx?.user?.email, () => props.ctx?.fetch] as const,
  () => {
    const ctx = props.ctx
    ctxRef.value = ctx
    if (!ctx?.cluster || typeof ctx.fetch !== 'function') return
    const key = JSON.stringify([ctx.cluster, ctx.user?.id || ctx.user?.email || ''])
    if (key === authorityKey && api.value) {
      // The same workspace and user with a new transport: keep the pages.
      api.value = new ApiClient(ctx)
      return
    }
    authorityKey = key
    resolveConfirm(false)
    api.value = new ApiClient(ctx)
    store.value = createStore(api.value)
    authorityEpoch.value += 1
  },
  { immediate: true, flush: 'sync' },
)
watch(() => props.ctx, ctx => { ctxRef.value = ctx })

provideAgentsRuntime({ store, api, ctx: ctxRef, route, authorityEpoch, host: hostRef })

// What each page reads, read whenever it is entered and then followed by
// watch while it is open (store.follow).
function slicesFor(r: Route): SliceKey[] {
  switch (r.kind) {
    case 'menu':
      switch (r.menu) {
        case 'agents': return ['agents', 'projects', 'models', 'modelProviders', 'inbox']
        case 'activity': return ['agents', 'inbox']
        case 'channels': return ['channels', 'agents']
        case 'webhooks': return ['webhooks', 'triggers', 'agents']
      }
      return []
    case 'projects-list':
    case 'project':
      return ['projects', 'agents']
    case 'threads':
      return ['agents', 'projects', 'models', 'modelProviders', 'edges']
    case 'agent':
    case 'automation':
      return ['agents', 'projects', 'models', 'modelProviders', 'toolConnections', 'skills', 'channels', 'schedules', 'triggers', 'webhooks', 'edges', 'inbox']
    case 'create':
      if (r.resource === 'agent') return ['agents', 'models', 'modelProviders', 'toolConnections', 'skills', 'channels', 'edges']
      if (r.resource === 'channel') return ['channels', 'agents']
      return ['webhooks']
    case 'edit':
      return r.resource === 'channel' ? ['channels', 'agents'] : ['webhooks', 'triggers', 'agents']
    case 'run':
      return ['agents']
  }
}

const activeSlices = computed<SliceKey[]>(() => (
  props.ctx?.overlay
    ? ['agents', 'projects', 'models', 'modelProviders', 'toolConnections', 'skills', 'edges']
    : slicesFor(route.value)
))
const activeSlicesKey = computed(() => activeSlices.value.join(','))

// The inbox is each agent's verb, not an object, so it alone is read on a
// slow timer; so is everything while a watch is failing.
const POLL_MS = 30_000
let poll: ReturnType<typeof setInterval> | null = null
let unfollow: (() => void) | null = null
let watchFailing = false
function stopFollowing() {
  if (poll) clearInterval(poll)
  poll = null
  unfollow?.()
  unfollow = null
}
watch(
  () => [authorityEpoch.value, activeSlicesKey.value] as const,
  () => {
    stopFollowing()
    if (!contextUsable.value || !store.value) return
    const current = store.value
    const keys = activeSlices.value
    void current.refreshAll(keys)
    watchFailing = false
    unfollow = current.follow(keys, failing => { watchFailing = failing })
    poll = setInterval(() => {
      if (document.visibilityState !== 'visible') return
      if (watchFailing) void current.refreshAll(keys)
      else if (keys.includes('inbox')) void current.refresh('inbox')
    }, POLL_MS)
  },
  { immediate: true },
)
onBeforeUnmount(() => {
  stopFollowing()
  props.ctx?.setFullBleed?.(false)
  props.ctx?.setAssistantOverlay?.('default')
})

function go(next: Route, mode: 'push' | 'replace' = 'push') {
  props.ctx?.navigate(pathFor(next), mode === 'replace' ? { replace: true } : undefined)
}

const active = computed(() => activeMenu(route.value))

const tabs = computed<PortalTabItem[]>(() => [
  { id: 'agents', label: 'Agents', icon: Bot, count: store.value?.agents.data.length || undefined, href: href({ kind: 'menu', menu: 'agents' }) },
  { id: 'activity', label: 'Activity', icon: Gauge, count: store.value?.pendingInbox().length || undefined, href: href({ kind: 'menu', menu: 'activity' }) },
  { id: 'channels', label: 'Channels', icon: Megaphone, href: href({ kind: 'menu', menu: 'channels' }) },
  { id: 'webhooks', label: 'Webhooks', icon: Webhook, href: href({ kind: 'menu', menu: 'webhooks' }) },
])

function href(r: Route): string {
  const base = (props.ctx?.basePath ?? '').replace(/\/+$/, '')
  return `${base}/${pathFor(r)}`
}

function selectMenu(id: string) {
  go({ kind: 'menu', menu: id as MenuKey })
}

const automationCreateRoute = computed(() => {
  const current = route.value
  return current.kind === 'automation' && current.action === 'create' ? current : null
})
const workspaceRoute = computed(() => {
  const current = route.value
  if (current.kind === 'agent' && current.tab !== 'chat') return { ...current, initialProject: undefined }
  if (automationCreateRoute.value) {
    return {
      kind: 'agent' as const,
      name: automationCreateRoute.value.agent,
      tab: 'automation' as const,
      runID: undefined,
      skillID: undefined,
      threadID: undefined,
      newProject: undefined,
      initialProject: undefined,
    }
  }
  return null
})
const workspaceActive = computed(() => (
  contextUsable.value
  && !props.ctx?.overlay
  && (route.value.kind === 'threads' || route.value.kind === 'project')
))
const threadsOverlaySuppressed = computed(() => (
  contextUsable.value
  && !props.ctx?.overlay
  && route.value.kind === 'threads'
))
watch(
  () => [props.ctx, workspaceActive.value] as const,
  ([currentCtx, active]) => { currentCtx?.setFullBleed?.(active) },
  { immediate: true, flush: 'sync' },
)
watch(
  () => [props.ctx, threadsOverlaySuppressed.value] as const,
  ([currentCtx, hidden]) => { currentCtx?.setAssistantOverlay?.(hidden ? 'hidden' : 'default') },
  { immediate: true, flush: 'sync' },
)
watch(
  () => [contextUsable.value, pathFor(route.value)] as const,
  ([usable]) => {
    if (!usable) return
    const current = route.value
    if (current.kind === 'agent' && current.tab === 'chat') {
      if (current.newProject && api.value?.cluster) {
        offerPendingProjectHandoff(api.value.cluster, current.newProject)
      }
      go({ kind: 'threads', agent: current.name, ...(current.threadID ? { threadID: current.threadID } : {}) }, 'replace')
    }
  },
  { immediate: true },
)

const routeSurfaceKey = computed(() => {
  const current = route.value
  if (current.kind === 'threads') return `${authorityEpoch.value}:threads`
  if (current.kind === 'project') return `${authorityEpoch.value}:project:${current.name}`
  if (workspaceRoute.value) return `${authorityEpoch.value}:agent:${workspaceRoute.value.name}`
  if (current.kind === 'automation') return `${authorityEpoch.value}:automation:${current.agent}:${current.resource}:${current.action}`
  if (current.kind === 'run') return `${authorityEpoch.value}:run:${current.id}`
  return `${authorityEpoch.value}:${pathFor(current)}`
})
</script>

<template>
  <LoadingSkeleton v-if="!ctx" label="Connecting…" />
  <div v-else-if="!contextUsable" class="k-card agents-empty">
    <p class="muted" role="status">Select an organization and workspace to use your agents.</p>
  </div>
  <!-- Mounted as the console's Agents overlay: one agent's chat, no pages. -->
  <AgentOverlay v-else-if="ctx.overlay" :key="authorityEpoch" :store="store" :api="api" :ctx="ctx" />
  <div v-else class="agents-app" :class="{ 'agents-app--workspace': workspaceActive }">
    <div v-if="route.kind === 'menu'" class="agents-nav-wrap">
      <Tabs class="agents-nav" :tabs="tabs" :active="active" aria-label="Agents sections" @select="selectMenu" />
    </div>

    <div class="agents-view">
      <AgentsList v-if="route.kind === 'menu' && route.menu === 'agents'" :key="routeSurfaceKey" :store="store" :api="api" @navigate="go" />
      <ProjectsList v-else-if="route.kind === 'projects-list'" :key="routeSurfaceKey" :store="store" :api="api" @navigate="go" />
      <ThreadsWorkspace
        v-else-if="route.kind === 'threads'"
        :key="routeSurfaceKey" :store="store" :api="api" :agent="route.agent" :thread-id="route.threadID" @navigate="go"
      />
      <ProjectFullscreenView
        v-else-if="route.kind === 'project'"
        :key="routeSurfaceKey" :store="store" :api="api" :name="route.name" :tab="route.tab" @navigate="go"
      />
      <Activity
        v-else-if="route.kind === 'menu' && route.menu === 'activity'"
        :key="routeSurfaceKey" :store="store" :api="api" :activity-tab="route.activityTab" @navigate="go"
      />
      <Channels v-else-if="route.kind === 'menu' && route.menu === 'channels'" :key="routeSurfaceKey" :store="store" :api="api" @navigate="go" />
      <Webhooks v-else-if="route.kind === 'menu' && route.menu === 'webhooks'" :key="routeSurfaceKey" :store="store" :api="api" @navigate="go" />
      <AgentManageView
        v-else-if="workspaceRoute"
        :key="routeSurfaceKey" :store="store" :api="api"
        :name="workspaceRoute.name" :tab="workspaceRoute.tab" :run-id="workspaceRoute.runID"
        :skill-id="workspaceRoute.skillID"
        :automation-create-open="!!automationCreateRoute"
        @navigate="go"
      />
      <RunDetail v-else-if="route.kind === 'run'" :key="routeSurfaceKey" :store="store" :api="api" :run-id="route.id" @navigate="go" />
      <AgentCreate v-else-if="route.kind === 'create' && route.resource === 'agent'" :key="routeSurfaceKey" :store="store" :api="api" :initial-template="route.type || ''" @navigate="go" />
      <Channels
        v-else-if="route.kind === 'create' && route.resource === 'channel'"
        :key="routeSurfaceKey" :store="store" :api="api" create-route :create-type="route.type || ''" @navigate="go"
      />
      <Webhooks v-else-if="route.kind === 'create' && route.resource === 'webhook'" :key="routeSurfaceKey" :store="store" :api="api" create-route @navigate="go" />
      <Channels v-else-if="route.kind === 'edit' && route.resource === 'channel'" :key="routeSurfaceKey" :store="store" :api="api" :edit-name="route.name" @navigate="go" />
      <Webhooks v-else-if="route.kind === 'edit' && route.resource === 'webhook'" :key="routeSurfaceKey" :store="store" :api="api" :edit-name="route.name" @navigate="go" />
      <Automation
        v-else-if="route.kind === 'automation' && route.action === 'edit'"
        :key="routeSurfaceKey" :store="store" :api="api"
        :kind="route.resource" :agent="route.agent" :edit-name="route.name"
        @navigate="go($event, 'replace')"
      />
      <!-- v1: creating a schedule or trigger is a dialog over the agent. -->
      <Automation
        v-if="automationCreateRoute"
        :key="`${authorityEpoch}:automation-create:${automationCreateRoute.agent}:${automationCreateRoute.resource}`"
        :store="store" :api="api"
        :kind="automationCreateRoute.resource" :agent="automationCreateRoute.agent"
        create-route create-modal
        @navigate="go($event, 'replace')"
      />
    </div>
    <ConfirmDialog />
    <ToastHost owner="fallback" />
  </div>
</template>
