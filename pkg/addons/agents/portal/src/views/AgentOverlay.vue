<script setup lang="ts">
// The console's Agents overlay (v1's overlay mode): one agent's chat, compact,
// in a panel the console opens over any page of the workspace
// (@portal/addons/overlayContext). The person picks the agent here and the
// console keeps the choice. A message carries the page it was sent from
// (ctx.overlay.pageContext). The overlay does not route: switching chats
// stays in the panel, and "Open in Agents" goes to the full chat page through
// the console's router, closing the panel.
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { ArrowLeft, MessageSquare, PanelRightClose, SquarePen } from 'lucide-vue-next'
import { addonTargetHref, followAddonTarget } from '@portal/addons/addonLinks'
import type { AddonTarget } from '@portal/addons/addonContext'
import { pageContextEnvelope } from '@portal/addons/pageContext'
import ActionMenu, { type ActionMenuItem } from '@portal/portalkit/ActionMenu.vue'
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
const agentDisplayName = computed(() => {
  if (!agent.value) return 'Agents'
  const found = agents.value.find(a => a.metadata.name === agent.value)
  return found?.spec.displayName || found?.metadata.name || agent.value
})
const threadID = ref<string>()
const activeSessionTitle = ref('')
const chatsOpen = ref(false)
const chatRef = ref<InstanceType<typeof AgentChat> | null>(null)
watch(agent, () => {
  threadID.value = undefined
  activeSessionTitle.value = ''
  chatsOpen.value = false
})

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
const aiModelsTarget: AddonTarget = { addon: 'ai', path: 'models' }
const fullHref = computed(() => addonTargetHref(props.ctx, fullTarget.value))
const createHref = computed(() => addonTargetHref(props.ctx, { addon: 'agents', path: 'create/agent' }))

const menuItems = computed<ActionMenuItem[]>(() => [
  ...(agent.value && fullHref.value ? [{ id: 'open-agents', label: 'Open in Agents' }] : []),
  ...(props.ctx.hrefFor?.(aiModelsTarget) ? [{ id: 'ai-models', label: 'Models & AI settings' }] : []),
])

function leave(target: AddonTarget, event?: MouseEvent): void {
  if (event) {
    followAddonTarget(props.ctx, target, event)
    if (!event.defaultPrevented) return
  } else if (!props.ctx.navigateTo?.(target)) {
    return
  }
  overlay.value?.close()
}

function selectMenu(id: string): void {
  if (id === 'open-agents') {
    leave(fullTarget.value)
    return
  }
  if (id === 'ai-models') {
    leave(aiModelsTarget)
  }
}

function startNewChat(): void {
  chatsOpen.value = false
  threadID.value = undefined
  chatRef.value?.startNewChat()
}

function onSessionChange(info: { id: string; title: string }): void {
  activeSessionTitle.value = info.id ? info.title : ''
  threadID.value = info.id || undefined
}

// Consume live drafts (askAssistant) and home-composer sends without remounting.
watch(
  [() => overlay.value?.pendingDraft, () => overlay.value?.pendingSend, agent, chatRef],
  async ([draft, send, currentAgent, chat]) => {
    if (!currentAgent || !chat) return
    if (send && (!send.agent || send.agent === currentAgent)) {
      overlay.value?.consumeSend?.(send.id)
      chatsOpen.value = false
      threadID.value = undefined
      await nextTick()
      if (agent.value !== currentAgent) return
      chatRef.value?.sendPrompt(send.text)
    } else if (draft) {
      overlay.value?.consumeDraft?.(draft.id)
      chatsOpen.value = false
      threadID.value = undefined
      await nextTick()
      if (agent.value !== currentAgent) return
      chatRef.value?.applyDraft(draft.text)
    }
  },
  { immediate: true, flush: 'post' },
)

// The chat's own navigation: another chat of the agent stays here; any other
// page (the agent's settings, a run) is the full page.
function onNavigate(route: Route): void {
  if (route.kind === 'agent' && route.tab === 'chat' && route.name === agent.value) {
    threadID.value = route.threadID
    chatsOpen.value = false
    return
  }
  leave({ addon: 'agents', path: pathFor(route) })
}

function onOverlayKeydown(event: KeyboardEvent): void {
  if (!chatsOpen.value || event.defaultPrevented) return
  if (event.target instanceof Element && event.target.closest('[role="dialog"], [role="alertdialog"], dialog, [role="menu"], [role="listbox"]')) return
  event.preventDefault()
  event.stopPropagation()
  chatsOpen.value = false
}
</script>

<template>
  <section class="agents-overlay" aria-label="Agents" @keydown.esc="onOverlayKeydown">
    <header class="agents-overlay__header">
      <button
        v-if="agent"
        type="button"
        class="k-btn k-btn--text agents-overlay__icon-btn"
        :title="chatsOpen ? 'Back to chat' : 'Chats'"
        :aria-label="chatsOpen ? 'Back to chat' : 'Show chats'"
        :aria-expanded="chatsOpen"
        @click="chatsOpen = !chatsOpen"
      >
        <ArrowLeft v-if="chatsOpen" :size="16" aria-hidden="true" />
        <MessageSquare v-else :size="16" aria-hidden="true" />
      </button>

      <div class="agents-overlay__identity">
        <label v-if="agents.length > 1" class="agents-overlay__agent">
          <span class="sr-only">Agent</span>
          <select class="k-input agents-overlay__select" :value="agent" :disabled="!agents.length" @change="choose">
            <option v-if="!agent" value="" disabled>Choose an agent</option>
            <option v-for="a in agents" :key="a.metadata.name" :value="a.metadata.name">{{ a.spec.displayName || a.metadata.name }}</option>
          </select>
        </label>
        <strong v-else class="agents-overlay__title">{{ agentDisplayName }}</strong>
        <span v-if="agent" class="agents-overlay__subtitle">{{ chatsOpen ? 'Chats' : (activeSessionTitle || 'New chat') }}</span>
      </div>

      <button
        v-if="agent"
        type="button"
        class="k-btn k-btn--text agents-overlay__new-chat"
        title="New chat"
        @click="startNewChat"
      >
        <SquarePen :size="14" aria-hidden="true" />
        <span>New chat</span>
      </button>
      <ActionMenu v-if="menuItems.length" label="Chat options" :items="menuItems" @select="selectMenu" />
      <button
        type="button"
        class="k-btn k-btn--text agents-overlay__icon-btn"
        title="Close chat panel"
        aria-label="Close chat panel"
        @click="overlay?.close()"
      >
        <PanelRightClose :size="16" aria-hidden="true" />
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
      ref="chatRef"
      :key="agent"
      v-model:chats-open="chatsOpen"
      class="agents-overlay__chat"
      :store="store"
      :api="api"
      :name="agent"
      :thread-id="threadID"
      compact
      :page-context="pageContext"
      @session-change="onSessionChange"
      @navigate="onNavigate"
    />
  </section>
</template>
