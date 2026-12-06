<script setup lang="ts">
// The agents add-on's shell, v1's App.vue on the v2 console: the top tabs
// (Agents, Activity, Setup), Setup's sections (this add-on's Channels and
// Webhooks; Models, Skills and Tool connections are the ai add-on's pages,
// linked), and the routed pages. Routing is the console's: the page reads
// ctx.subPath and moves with ctx.navigate (routes.ts).
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { Bot, Gauge, Settings } from 'lucide-vue-next'
import ConfirmDialog from '@portal/portalkit/ConfirmDialog.vue'
import { resolveConfirm } from '@portal/portalkit/confirm'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import Tabs, { type PortalTabItem } from '@portal/portalkit/Tabs.vue'
import ToastHost from '@portal/portalkit/ToastHost.vue'
import { ApiClient, aiPageHref } from './api'
import { activeMenu, parseRoute, pathFor, type MenuKey, type Route } from './routes'
import { createStore, type AppStore, type SliceKey } from './store'
import type { RailgridContext } from './types'
import { provideAgentsRuntime } from './vue/runtime'
import Activity from './views/Activity.vue'
import AgentCreate from './views/AgentCreate.vue'
import AgentDetail from './views/AgentDetail.vue'
import AgentsList from './views/AgentsList.vue'
import Automation from './views/Automation.vue'
import Channels from './views/Channels.vue'
import RunDetail from './views/RunDetail.vue'
import Webhooks from './views/Webhooks.vue'
import AgentOverlay from './views/AgentOverlay.vue'

const props = defineProps<{ ctx: RailgridContext | null; host?: HTMLElement }>()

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
  () => [props.ctx?.cluster, props.ctx?.user?.id || props.ctx?.user?.email, props.ctx?.fetch] as const,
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
        case 'agents': return ['agents', 'models', 'inbox']
        case 'activity': return ['agents', 'inbox']
        case 'channels': return ['channels', 'agents']
        case 'webhooks': return ['webhooks', 'triggers', 'agents']
      }
      return []
    case 'agent':
    case 'automation':
      return ['agents', 'models', 'modelProviders', 'toolConnections', 'skills', 'channels', 'schedules', 'triggers', 'webhooks', 'edges']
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
  () => [authorityEpoch.value, pathFor(route.value)] as const,
  () => {
    stopFollowing()
    if (!contextUsable.value || !store.value) return
    const current = store.value
    const keys = slicesFor(route.value)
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
onBeforeUnmount(stopFollowing)

function go(next: Route, mode: 'push' | 'replace' = 'push') {
  props.ctx?.navigate(pathFor(next), mode === 'replace' ? { replace: true } : undefined)
}

const active = computed(() => activeMenu(route.value))
const setupMenus: MenuKey[] = ['channels', 'webhooks']
const setupActive = computed(() => setupMenus.includes(active.value))

const tabs = computed<PortalTabItem[]>(() => [
  { id: 'agents', label: 'Agents', icon: Bot, count: store.value?.agents.data.length || undefined, href: href({ kind: 'menu', menu: 'agents' }) },
  { id: 'activity', label: 'Activity', icon: Gauge, count: store.value?.pendingInbox().length || undefined, href: href({ kind: 'menu', menu: 'activity' }) },
  { id: 'setup', label: 'Setup', icon: Settings, href: href({ kind: 'menu', menu: 'channels' }) },
])

// Setup: this add-on's own kinds, and the ai add-on's, which agents only
// pick from here and which are managed on that add-on's pages.
const setupTabs = computed<PortalTabItem[]>(() => [
  { id: 'channels', label: 'Channels', href: href({ kind: 'menu', menu: 'channels' }) },
  { id: 'webhooks', label: 'Webhooks', href: href({ kind: 'menu', menu: 'webhooks' }) },
  { id: 'ai:models', label: 'Models', href: aiPageHref(props.ctx, 'models') },
  { id: 'ai:skills', label: 'Skills library', href: aiPageHref(props.ctx, 'skills') },
  { id: 'ai:tools', label: 'Tool connections', href: aiPageHref(props.ctx, 'tools') },
])

function href(r: Route): string {
  const base = (props.ctx?.basePath ?? '').replace(/\/+$/, '')
  return `${base}/${pathFor(r)}`
}

function selectMenu(id: string) {
  if (id === 'setup') return go({ kind: 'menu', menu: 'channels' })
  if (id.startsWith('ai:')) {
    // Another add-on's page: the console's router goes there (an older host
    // has no navigateTo, and the browser does).
    const path = id.slice('ai:'.length)
    if (props.ctx?.navigateTo?.({ addon: 'ai', path })) return
    const tab = setupTabs.value.find(t => t.id === id)
    if (tab?.href) window.location.assign(tab.href)
    return
  }
  go({ kind: 'menu', menu: id as MenuKey })
}

// Creating a schedule or trigger keeps the agent's workspace underneath.
const automationCreateRoute = computed(() => {
  const current = route.value
  return current.kind === 'automation' && current.action === 'create' ? current : null
})
const workspaceRoute = computed(() => {
  const current = route.value
  if (current.kind === 'agent') return current
  if (automationCreateRoute.value) return { kind: 'agent' as const, name: automationCreateRoute.value.agent, tab: 'automation' as const, runID: undefined, threadID: undefined }
  return null
})

const routeSurfaceKey = computed(() => {
  const current = route.value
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
  <div v-else class="agents-app" :class="{ 'agents-app--workspace': !!workspaceRoute }">
    <div v-if="route.kind === 'menu'" class="agents-nav-wrap">
      <Tabs class="agents-nav" :tabs="tabs" :active="setupActive ? 'setup' : active" aria-label="Agents sections" @select="selectMenu" />
    </div>

    <div class="agents-view">
      <section v-if="route.kind === 'menu' && setupActive" class="k-resource-page k-resource-page--collection">
        <header class="k-resource-page__header">
          <div class="k-resource-page__heading">
            <h2 class="k-resource-page__title" data-agents-setup-title>Setup</h2>
            <p class="k-resource-page__subtitle">Manage the channels and webhooks your agents use. Models, skills and tool connections are managed with the AI add-on.</p>
          </div>
        </header>
        <Tabs class="k-tabs--compact agents-setup-tabs" :tabs="setupTabs" :active="active" aria-label="Setup sections" @select="selectMenu" />
      </section>

      <AgentsList v-if="route.kind === 'menu' && route.menu === 'agents'" :key="routeSurfaceKey" :store="store" :api="api" @navigate="go" />
      <Activity
        v-else-if="route.kind === 'menu' && route.menu === 'activity'"
        :key="routeSurfaceKey" :store="store" :api="api" :activity-tab="route.activityTab" @navigate="go"
      />
      <Channels v-else-if="route.kind === 'menu' && route.menu === 'channels'" :key="routeSurfaceKey" :store="store" :api="api" @navigate="go" />
      <Webhooks v-else-if="route.kind === 'menu' && route.menu === 'webhooks'" :key="routeSurfaceKey" :store="store" :api="api" @navigate="go" />
      <AgentDetail
        v-else-if="workspaceRoute"
        :key="routeSurfaceKey" :store="store" :api="api"
        :name="workspaceRoute.name" :tab="workspaceRoute.tab" :run-id="workspaceRoute.runID" :thread-id="workspaceRoute.threadID"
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
