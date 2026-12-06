<script setup lang="ts">
// The console's Agents overlay (v1's overlay mode): one agent's chat, compact,
// in a panel the console opens over any page of the workspace
// (@portal/addons/overlayContext). The person picks the agent here and the
// console keeps the choice. A message carries the page it was sent from
// (ctx.overlay.pageContext). The overlay does not route: switching chats
// stays in the panel, and "Open in Agents" goes to the full chat page through
// the console's router, closing the panel.
import { computed, onMounted, ref, watch } from 'vue'
import { Maximize2, X } from 'lucide-vue-next'
import { addonTargetHref, followAddonTarget } from '@portal/addons/addonLinks'
import type { AddonTarget } from '@portal/addons/addonContext'
import { pageContextEnvelope } from '@portal/addons/pageContext'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import type { ApiClient } from '../api'
import { pathFor, type Route } from '../routes'
import type { AppStore } from '../store'
import type { RailgridContext } from '../types'
import AgentChat from './AgentChat.vue'

const props = defineProps<{ store: AppStore; api: ApiClient; ctx: RailgridContext }>()

const agents = computed(() => props.store.agents.data)
const loaded = computed(() => props.store.agents.hasSnapshot || props.store.agents.loaded)
const overlay = computed(() => props.ctx.overlay)
// The chosen agent, while it exists; else the only agent there is.
const agent = computed(() => {
  const chosen = overlay.value?.agent
  if (chosen && agents.value.some(a => a.metadata.name === chosen)) return chosen
  return agents.value.length === 1 ? agents.value[0].metadata.name : ''
})
const threadID = ref<string>()
watch(agent, () => { threadID.value = undefined })

onMounted(() => {
  void props.store.refreshAll(['agents', 'models', 'modelProviders', 'toolConnections', 'skills'])
})

function choose(event: Event): void {
  const name = (event.target as HTMLSelectElement).value
  if (name) overlay.value?.selectAgent(name)
}

function pageContext(): string {
  try {
    return pageContextEnvelope(overlay.value?.pageContext())
  } catch {
    return ''
  }
}

// Where "Open in Agents" leads: this chat on the agent's page.
const fullTarget = computed<AddonTarget>(() => ({
  addon: 'agents',
  path: agent.value ? pathFor({ kind: 'agent', name: agent.value, tab: 'chat', threadID: threadID.value }) : '',
}))
const fullHref = computed(() => addonTargetHref(props.ctx, fullTarget.value))
const createHref = computed(() => addonTargetHref(props.ctx, { addon: 'agents', path: 'create/agent' }))

function leave(target: AddonTarget, event?: MouseEvent): void {
  if (event) {
    followAddonTarget(props.ctx, target, event)
    if (!event.defaultPrevented) return
  } else if (!props.ctx.navigateTo?.(target)) {
    return
  }
  overlay.value?.close()
}

// The chat's own navigation: another chat of the agent stays here; any other
// page (the agent's settings, a run) is the full page.
function onNavigate(route: Route): void {
  if (route.kind === 'agent' && route.tab === 'chat' && route.name === agent.value) {
    threadID.value = route.threadID
    return
  }
  leave({ addon: 'agents', path: pathFor(route) })
}
</script>

<template>
  <section class="agents-overlay" aria-label="Agents">
    <header class="agents-overlay__header">
      <label class="agents-overlay__agent">
        <span class="sr-only">Agent</span>
        <select class="k-input agents-overlay__select" :value="agent" :disabled="!agents.length" @change="choose">
          <option v-if="!agent" value="" disabled>Choose an agent</option>
          <option v-for="a in agents" :key="a.metadata.name" :value="a.metadata.name">{{ a.spec.displayName || a.metadata.name }}</option>
        </select>
      </label>
      <a
        v-if="agent && fullHref"
        class="k-btn k-btn--ghost agents-overlay__action"
        :href="fullHref"
        title="Open this chat in Agents"
        @click="leave(fullTarget, $event)"
      >
        <Maximize2 :size="14" aria-hidden="true" />
        <span>Open in Agents</span>
      </a>
      <button type="button" class="k-btn k-btn--ghost agents-overlay__close" aria-label="Close the Agents panel" @click="overlay?.close()">
        <X :size="16" aria-hidden="true" />
      </button>
    </header>
    <LoadingSkeleton v-if="!loaded" label="Loading agents…" />
    <div v-else-if="!agents.length" class="agents-overlay__empty">
      <p class="muted">This workspace has no agents yet.</p>
      <a v-if="createHref" class="k-btn k-btn--primary" :href="createHref" @click="leave({ addon: 'agents', path: 'create/agent' }, $event)">Create an agent</a>
    </div>
    <div v-else-if="!agent" class="agents-overlay__empty">
      <p class="muted">Choose the agent to talk to. Your choice is kept for this workspace.</p>
    </div>
    <AgentChat
      v-else
      :key="agent"
      class="agents-overlay__chat"
      :store="store"
      :api="api"
      :name="agent"
      :thread-id="threadID"
      compact
      :page-context="pageContext"
      @navigate="onNavigate"
    />
  </section>
</template>
