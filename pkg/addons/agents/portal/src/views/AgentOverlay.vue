<script setup lang="ts">
// The console's Agents overlay (v1's overlay mode): one agent's chat, compact,
// in a panel the console opens over any page of the workspace
// (@portal/addons/overlayContext). The person picks the agent here and the
// console keeps the choice. A message carries the page it was sent from
// (ctx.overlay.pageContext). The overlay does not route: switching chats
// stays in the panel, and "Open in Agents" goes to the full chat page through
// the console's router, closing the panel.
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ArrowLeft, Check, ChevronDown, History, Maximize2, PanelRightClose, Pencil, SquarePen } from 'lucide-vue-next'
import { addonTargetHref, followAddonTarget } from '@portal/addons/addonLinks'
import type { AddonTarget } from '@portal/addons/addonContext'
import { formatPageContextLabel, pageContextEnvelope, pageSkillTags } from '@portal/addons/pageContext'
import { harnessLabelForName } from '@portal/agentkit/modelBrand'
import ActionMenu, { type ActionMenuItem } from '@portal/portalkit/ActionMenu.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import PresenceStack, { type PresenceState, type PresenceViewer } from '@portal/portalkit/PresenceStack.vue'
import type { ApiClient } from '../api'
import ThreadVisibilityControl from '../components/ThreadVisibilityControl.vue'
import ThreadsZeroAgentsState from '../components/ThreadsZeroAgentsState.vue'
import { latestSessionForProject } from '../projectAffinity'
import { forgetOverlayThread, readOverlayThread, writeOverlayThread } from '../overlayThreadMemory'
import { pickHealthyFallbackAgent, preferredAgentName } from '../readiness'
import { listSessionsWithTargetCount } from '../sessionPagination'
import { pathFor, type Route } from '../routes'
import type { AppStore } from '../store'
import type { Agent, RailgridContext } from '../types'
import { useAgentReadiness } from '../vue/agentReadiness'
import { useStoreRevision } from '../vue/runtime'
import { bootstrapWorkspaceAssistant } from '../workspaceBootstrap'
import AgentChat from './AgentChat.vue'

const props = defineProps<{ store: AppStore; api: ApiClient; ctx: RailgridContext }>()
const revision = useStoreRevision(() => props.store)

const agents = computed(() => { revision.value; return props.store.agents.data })
const projectsList = computed(() => { revision.value; return props.store.projects?.data ?? [] })
const loaded = computed(() => { revision.value; return props.store.agents.hasSnapshot || props.store.agents.loaded })
const overlay = computed(() => props.ctx.overlay)
const activeProject = computed(() => overlay.value?.project || '')
const pendingProjectOverride = ref<string | null>(null)
const effectivePendingProject = computed(() =>
  pendingProjectOverride.value !== null ? pendingProjectOverride.value : activeProject.value,
)
const latchedDefaultAgent = ref('')
watch(
  [agents, () => props.api?.cluster ?? '', () => overlay.value?.agent],
  ([list, cluster, chosen], prev) => {
    if (prev && cluster !== prev[1]) {
      latchedDefaultAgent.value = ''
    }
    if (chosen && list.some(a => a.metadata.name === chosen)) {
      latchedDefaultAgent.value = ''
      return
    }
    if (latchedDefaultAgent.value && !list.some(a => a.metadata.name === latchedDefaultAgent.value)) {
      latchedDefaultAgent.value = ''
    }
    if (!latchedDefaultAgent.value && list.length) {
      latchedDefaultAgent.value = pickHealthyFallbackAgent(list) || preferredAgentName(list)
    }
  },
  { immediate: true },
)
// The chosen agent while it exists; otherwise default with the same rule as
// Threads (ready preferred agent → preferred agent → first agent) and latch it
// so an agent becoming Ready mid-conversation never unmounts <AgentChat>.
const agent = computed(() => {
  const chosen = overlay.value?.agent
  if (chosen && agents.value.some(a => a.metadata.name === chosen)) return chosen
  if (latchedDefaultAgent.value && agents.value.some(a => a.metadata.name === latchedDefaultAgent.value)) {
    return latchedDefaultAgent.value
  }
  return pickHealthyFallbackAgent(agents.value) || preferredAgentName(agents.value)
})
const agentDisplayName = computed(() => {
  if (!agent.value) return 'Agents'
  const found = agents.value.find(a => a.metadata.name === agent.value)
  return found?.spec.displayName || found?.metadata.name || agent.value
})
const { readiness, rearm: rearmReadiness } = useAgentReadiness(() => props.store, () => props.api, () => agent.value)
// The chat last open here for this workspace, person and agent
// (overlayThreadMemory.ts): reopening continues it. A project overlay finds
// its project's chat instead, and a draft or home send starts a new one.
const memoryUserKey = computed(() => props.ctx?.user?.id || props.ctx?.user?.email || '')
const isFreshTextDraft = (draft: { quotes?: readonly unknown[] } | null | undefined) => Boolean(draft && !draft.quotes?.length)
function rememberedThread(name: string): string | undefined {
  if (!name || activeProject.value || overlay.value?.pendingSend || isFreshTextDraft(overlay.value?.pendingDraft)) return undefined
  return readOverlayThread(props.api?.cluster ?? '', memoryUserKey.value, name) || undefined
}
function rememberThread(name: string, id: string): void {
  writeOverlayThread(props.api?.cluster ?? '', memoryUserKey.value, name, id)
}
const threadID = ref<string | undefined>(rememberedThread(agent.value))
const activeSessionTitle = ref('')
const chatsOpen = ref(false)
const agentMenuOpen = ref(false)
const agentPickerRef = ref<HTMLElement | null>(null)
const agentTriggerRef = ref<HTMLButtonElement | null>(null)
const agentMenuRef = ref<HTMLElement | null>(null)
const chatRef = ref<InstanceType<typeof AgentChat> | null>(null)
const bootstrappingAgent = ref(false)
const bootstrapError = ref('')
const pendingBootstrapPrompt = ref('')
const chatVisibilityState = ref<{
  visibility: 'private' | 'shared'
  persisted: boolean
  ready: boolean
  sessionKey: string
  canShare: boolean
  busy: boolean
  createdBy: string
  hasAttachments: boolean
  error: string
  shareUrl: string
}>({
  visibility: 'private',
  persisted: false,
  ready: true,
  sessionKey: 'draft',
  canShare: false,
  busy: false,
  createdBy: '',
  hasAttachments: false,
  error: '',
  shareUrl: '',
})
const overlayPresence = ref<{ viewers: PresenceViewer[]; state: PresenceState }>({
  viewers: [],
  state: 'ready',
})
let bootstrapSeq = 0
let unmounted = false
let projectLookupSeq = 0
let projectLookupPromise: Promise<void> | null = null
watch(agent, nextAgent => {
  threadID.value = rememberedThread(nextAgent)
  activeSessionTitle.value = ''
  chatsOpen.value = false
  agentMenuOpen.value = false
  if (!nextAgent) {
    overlayPresence.value = { viewers: [], state: 'ready' }
    chatVisibilityState.value = {
      visibility: 'private',
      persisted: false,
      ready: true,
      sessionKey: 'draft',
      canShare: false,
      busy: false,
      createdBy: '',
      hasAttachments: false,
      error: '',
      shareUrl: '',
    }
  }
})
watch(activeProject, () => {
  pendingProjectOverride.value = null
  threadID.value = rememberedThread(agent.value)
  activeSessionTitle.value = ''
  chatsOpen.value = false
  agentMenuOpen.value = false
})
watch(agent, () => {
  pendingProjectOverride.value = null
})
watch(
  [() => props.api?.cluster ?? '', memoryUserKey],
  ([cluster, user], [prevCluster, prevUser]) => {
    if (cluster === prevCluster && user === prevUser) return
    if (!cluster && !user) return
    if (threadID.value || chatVisibilityState.value.persisted || chatVisibilityState.value.busy || chatVisibilityState.value.hasAttachments) return
    if (activeProject.value || overlay.value?.pendingSend || isFreshTextDraft(overlay.value?.pendingDraft)) return
    const remembered = rememberedThread(agent.value)
    if (remembered) threadID.value = remembered
  },
)
watch(chatsOpen, () => {
  agentMenuOpen.value = false
})
watch(
  [activeProject, agent],
  ([projectName, currentAgent]) => {
    const seq = ++projectLookupSeq
    const cluster = props.api?.cluster
    if (!projectName || !currentAgent || typeof props.api?.sessions !== 'function') {
      projectLookupPromise = null
      return
    }
    const run = (async () => {
      try {
        const page = await listSessionsWithTargetCount(props.api, currentAgent, {
          targetPrimaryCount: 100,
          pageSize: 100,
          shouldContinue: () => seq === projectLookupSeq && props.api?.cluster === cluster && activeProject.value === projectName && agent.value === currentAgent,
        })
        if (seq !== projectLookupSeq || props.api?.cluster !== cluster || activeProject.value !== projectName || agent.value !== currentAgent) return
        if (overlay.value?.pendingSend || isFreshTextDraft(overlay.value?.pendingDraft) || threadID.value) return
        const latestID = latestSessionForProject(cluster, currentAgent, projectName, page.items)
        if (latestID) {
          const latest = page.items.find(item => item.id === latestID)
          threadID.value = latestID
          activeSessionTitle.value = latest?.title || latestID
        }
      } catch {
        // Best-effort project thread resolution; new chat stays ready.
      } finally {
        if (seq === projectLookupSeq) projectLookupPromise = null
      }
    })()
    projectLookupPromise = run
    return run
  },
  { immediate: true },
)

function closeAgentMenu(restoreFocus = false): void {
  if (!agentMenuOpen.value) return
  agentMenuOpen.value = false
  if (restoreFocus) agentTriggerRef.value?.focus()
}

function agentMenuItems(): HTMLButtonElement[] {
  return agentMenuRef.value
    ? [...agentMenuRef.value.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')]
    : []
}

function openAgentMenu(focusLast = false): void {
  if (!agents.value.length || agentMenuOpen.value) return
  agentMenuOpen.value = true
  void nextTick(() => {
    const items = agentMenuItems()
    if (!items.length) return
    if (focusLast) {
      items[items.length - 1]?.focus()
      return
    }
    const current = items.findIndex(item => item.getAttribute('aria-checked') === 'true')
    items[current >= 0 ? current : 0]?.focus()
  })
}

function toggleAgentMenu(): void {
  if (agentMenuOpen.value) closeAgentMenu()
  else openAgentMenu()
}

function selectAgentChoice(name: string): void {
  if (name) overlay.value?.selectAgent(name)
  closeAgentMenu(true)
}

function agentModelHint(candidate: Agent): string {
  return candidate.spec?.runtime?.model?.modelRef?.name?.trim()
    || candidate.spec?.runtime?.harness?.defaultModel?.trim()
    || harnessLabelForName(candidate.spec?.runtime?.harness?.harness)
    || candidate.spec?.runtime?.harness?.harness?.trim()
    || ''
}

function onAgentTriggerKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && agentMenuOpen.value) {
    event.preventDefault()
    event.stopPropagation()
    closeAgentMenu(true)
    return
  }
  if (!agentMenuOpen.value && event.key === 'ArrowUp') {
    event.preventDefault()
    openAgentMenu(true)
    return
  }
  if (!agentMenuOpen.value && (event.key === 'ArrowDown' || event.key === 'Enter' || event.key === ' ')) {
    event.preventDefault()
    openAgentMenu()
  }
}

function onAgentMenuKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    closeAgentMenu(true)
    return
  }
  if (event.key === 'Tab') {
    closeAgentMenu()
    return
  }
  const items = agentMenuItems()
  if (!items.length) return
  const current = items.indexOf(document.activeElement as HTMLButtonElement)
  if (event.key === 'ArrowDown') {
    event.preventDefault()
    items[current < 0 ? 0 : (current + 1) % items.length]?.focus()
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    items[current < 0 ? items.length - 1 : (current - 1 + items.length) % items.length]?.focus()
  } else if (event.key === 'Home') {
    event.preventDefault()
    items[0]?.focus()
  } else if (event.key === 'End') {
    event.preventDefault()
    items[items.length - 1]?.focus()
  }
}

function onDocumentPointerDown(event: PointerEvent): void {
  if (!agentMenuOpen.value) return
  const target = event.target as Node | null
  if (target && agentPickerRef.value?.contains(target)) return
  closeAgentMenu()
}

function onDocumentFocusIn(event: FocusEvent): void {
  if (!agentMenuOpen.value) return
  const target = event.target as Node | null
  if (target && agentPickerRef.value?.contains(target)) return
  closeAgentMenu()
}

onMounted(() => {
  void props.store.refreshAll(['agents', 'projects', 'models', 'modelProviders', 'toolConnections', 'skills', 'edges'])
  if (typeof document !== 'undefined') {
    document.addEventListener('pointerdown', onDocumentPointerDown, true)
    document.addEventListener('focusin', onDocumentFocusIn)
  }
})
onBeforeUnmount(() => {
  unmounted = true
  projectLookupSeq += 1
  overlay.value?.reportSession?.(null)
  if (typeof document !== 'undefined') {
    document.removeEventListener('pointerdown', onDocumentPointerDown, true)
    document.removeEventListener('focusin', onDocumentFocusIn)
  }
})

watch(() => props.api.cluster, () => {
  bootstrapSeq += 1
  bootstrappingAgent.value = false
  bootstrapError.value = ''
  pendingBootstrapPrompt.value = ''
})

async function sendFromZeroAgents(prompt: string): Promise<void> {
  if (!prompt || bootstrappingAgent.value) return
  const seq = ++bootstrapSeq
  const targetCluster = props.api.cluster
  const targetStore = props.store
  const isCurrent = () =>
    !unmounted && seq === bootstrapSeq && props.api.cluster === targetCluster && props.store === targetStore

  bootstrappingAgent.value = true
  bootstrapError.value = ''
  if (overlay.value?.pendingDraft) {
    overlay.value.consumeDraft?.(overlay.value.pendingDraft.id)
  }
  try {
    const name = await bootstrapWorkspaceAssistant(props.api, props.store)
    if (!isCurrent()) return
    overlay.value?.selectAgent(name)
    pendingBootstrapPrompt.value = prompt
  } catch (err) {
    if (isCurrent()) {
      bootstrapError.value = err instanceof Error ? err.message : 'Could not create Workspace Assistant.'
    }
  } finally {
    if (isCurrent()) bootstrappingAgent.value = false
  }
}

watch(
  [agent, chatRef, pendingBootstrapPrompt],
  async ([currentAgent, chat, prompt]) => {
    if (!currentAgent || !chat || !prompt) return
    pendingBootstrapPrompt.value = ''
    await nextTick()
    if (unmounted || agent.value !== currentAgent) return
    chatRef.value?.sendPrompt(prompt)
  },
  { flush: 'post' },
)

watch(
  [agent, threadID, activeSessionTitle],
  ([currentAgent, currentThreadID, currentTitle]) => {
    const cleanAgent = currentAgent?.trim() ?? ''
    if (!cleanAgent) {
      overlay.value?.reportSession?.(null)
      return
    }
    const cleanThreadID = currentThreadID?.trim() ?? ''
    const cleanTitle = currentTitle?.trim() ?? ''
    overlay.value?.reportSession?.({
      agent: cleanAgent,
      ...(cleanThreadID ? { threadID: cleanThreadID } : {}),
      ...(cleanTitle ? { title: cleanTitle } : {}),
    })
  },
  { immediate: true },
)

function pageContext(): string {
  try {
    return pageContextEnvelope(overlay.value?.pageContext())
  } catch {
    return ''
  }
}

// pageTags are the skill tags the page in view wants, sent as the turn's
// data.skillTags beside the envelope.
function pageTags(): string[] {
  try {
    return pageSkillTags(overlay.value?.pageContext())
  } catch {
    return []
  }
}

const livePageContext = computed(() => {
  try {
    return overlay.value?.pageContext?.() ?? null
  } catch {
    return null
  }
})
const livePageContextLabel = computed(() => formatPageContextLabel(livePageContext.value))
const contextBadgeLabel = computed(() => activeProject.value || livePageContextLabel.value)
const contextBadgeTitle = computed(() => {
  if (activeProject.value) {
    return livePageContextLabel.value
      ? `Project: ${activeProject.value} · Page context: ${livePageContextLabel.value}`
      : `Project: ${activeProject.value}`
  }
  return `Page context sent with your message: ${contextBadgeLabel.value}`
})
const showContextStrip = computed(() => Boolean(agent.value && (chatsOpen.value || threadID.value || contextBadgeLabel.value)))

// Where "Open in Threads" leads: this conversation in the cross-agent Threads view.
const fullTarget = computed<AddonTarget>(() => ({
  addon: 'agents',
  path: pathFor({
    kind: 'threads',
    ...(agent.value ? { agent: agent.value } : {}),
    ...(threadID.value ? { threadID: threadID.value } : {}),
  }),
}))
const agentSettingsTarget = computed<AddonTarget>(() => ({
  addon: 'agents',
  path: agent.value ? pathFor({ kind: 'agent', name: agent.value, tab: 'config' }) : '',
}))
const aiModelsTarget: AddonTarget = { addon: 'ai', path: 'models' }
const fullHref = computed(() => addonTargetHref(props.ctx, fullTarget.value))

const menuItems = computed<ActionMenuItem[]>(() => {
  const primary: ActionMenuItem[] = [
    ...(agent.value && threadID.value && !chatsOpen.value ? [{ id: 'rename-chat', label: 'Rename chat' }] : []),
    ...(agent.value && fullHref.value ? [{ id: 'open-threads', label: 'Open in Threads' }] : []),
  ]
  const settings: ActionMenuItem[] = [
    ...(agent.value && addonTargetHref(props.ctx, agentSettingsTarget.value) ? [{ id: 'open-agent-settings', label: 'Agent settings' }] : []),
    ...(props.ctx.hrefFor?.(aiModelsTarget) ? [{ id: 'ai-models', label: 'Models & AI settings' }] : []),
  ]
  if (primary.length && settings.length) {
    settings[0] = { ...settings[0], separatorBefore: true }
  }
  return [...primary, ...settings]
})

function leave(target: AddonTarget, event?: MouseEvent): void {
  if (event) {
    followAddonTarget(props.ctx, target, event)
    if (!event.defaultPrevented) return
  } else if (!props.ctx.navigateTo?.(target)) {
    return
  }
  overlay.value?.close()
}

function startRenameChat(): void {
  if (!threadID.value) return
  chatRef.value?.startRename?.()
}

function toggleChats(): void {
  agentMenuOpen.value = false
  chatsOpen.value = !chatsOpen.value
}

function selectMenu(id: string): void {
  if (id === 'rename-chat') {
    startRenameChat()
    return
  }
  if (id === 'open-threads') {
    leave(fullTarget.value)
    return
  }
  if (id === 'open-agent-settings') {
    leave(agentSettingsTarget.value)
    return
  }
  if (id === 'ai-models') {
    leave(aiModelsTarget)
  }
}

function onProjectUpdated(): void {
  void props.store.refresh?.('projects')
}

function startNewChat(): void {
  projectLookupSeq += 1
  chatsOpen.value = false
  agentMenuOpen.value = false
  threadID.value = undefined
  activeSessionTitle.value = ''
  if (agent.value) rememberThread(agent.value, '')
  chatRef.value?.startNewChat()
}

function onSessionChange(info: { id: string; title: string }): void {
  activeSessionTitle.value = info.id ? info.title : ''
  threadID.value = info.id || undefined
  if (info.id && agent.value) rememberThread(agent.value, info.id)
}

// The chat could not be opened: deleted, or not visible to this person. A
// remembered chat is forgotten and the overlay starts a new one.
function onSessionUnavailable(id: string): void {
  if (agent.value) forgetOverlayThread(props.api?.cluster ?? '', memoryUserKey.value, agent.value, id)
  if (threadID.value !== id) return
  threadID.value = undefined
  activeSessionTitle.value = ''
}

// Consume live drafts (askAssistant) and home-composer sends without remounting.
watch(
  [() => overlay.value?.pendingDraft, () => overlay.value?.pendingSend, agent, chatRef],
  async ([draft, send, currentAgent, chat]) => {
    if (!currentAgent || !chat) return
    if (send && (!send.agent || send.agent === currentAgent)) {
      projectLookupSeq += 1
      projectLookupPromise = null
      overlay.value?.consumeSend?.(send.id)
      chatsOpen.value = false
      threadID.value = undefined
      await nextTick()
      if (agent.value !== currentAgent) return
      chatRef.value?.sendPrompt(send.text)
    } else if (draft) {
      overlay.value?.consumeDraft?.(draft.id)
      chatsOpen.value = false
      if (draft.quotes?.length) {
        // Wait for any in-flight project-thread lookup so quotes append into
        // the resolved project session instead of a blank draft that gets replaced.
        const pendingLookup = projectLookupPromise
        if (pendingLookup) await pendingLookup
        await nextTick()
        if (agent.value !== currentAgent) return
        chatRef.value?.appendDraftQuotes(draft.quotes, draft.text)
      } else {
        projectLookupSeq += 1
        projectLookupPromise = null
        threadID.value = undefined
        await nextTick()
        if (agent.value !== currentAgent) return
        chatRef.value?.applyDraft(draft.text)
      }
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
  if (event.defaultPrevented) return
  if (agentMenuOpen.value) {
    event.preventDefault()
    event.stopPropagation()
    closeAgentMenu(true)
    return
  }
  if (!chatsOpen.value) return
  if (event.target instanceof Element && event.target.closest('[role="dialog"], [role="alertdialog"], dialog, [role="menu"], [role="listbox"]')) return
  event.preventDefault()
  event.stopPropagation()
  chatsOpen.value = false
}
</script>

<template>
  <section class="agents-overlay" aria-label="Agents" @keydown.esc="onOverlayKeydown">
    <header class="agents-overlay__header">
      <div class="agents-overlay__identity">
        <div v-if="agents.length > 1" ref="agentPickerRef" class="agents-overlay__agent-wrap">
          <button
            ref="agentTriggerRef"
            type="button"
            class="agents-overlay__agent-trigger"
            aria-haspopup="menu"
            :aria-expanded="agentMenuOpen"
            aria-label="Switch agent"
            @click="toggleAgentMenu"
            @keydown="onAgentTriggerKeydown"
          >
            <span class="agents-overlay__agent-label">{{ agentDisplayName }}</span>
            <ChevronDown
              :size="13"
              :stroke-width="1.85"
              class="agents-overlay__agent-chev"
              :class="{ 'is-open': agentMenuOpen }"
              aria-hidden="true"
            />
          </button>
          <div
            v-if="agentMenuOpen"
            ref="agentMenuRef"
            class="k-menu agents-overlay__agent-menu"
            role="menu"
            aria-label="Workspace agents"
            @keydown="onAgentMenuKeydown"
          >
            <button
              v-for="a in agents"
              :key="a.metadata.name"
              type="button"
              class="k-menu-item agents-overlay__agent-option"
              role="menuitemradio"
              :aria-checked="agent === a.metadata.name"
              @click="selectAgentChoice(a.metadata.name)"
            >
              <span class="agents-overlay__agent-option-copy">
                <span class="agents-overlay__agent-option-name">{{ a.spec.displayName || a.metadata.name }}</span>
                <span v-if="agentModelHint(a)" class="agents-overlay__agent-model">{{ agentModelHint(a) }}</span>
              </span>
              <Check v-if="agent === a.metadata.name" :size="14" :stroke-width="2" class="agents-overlay__agent-check" aria-hidden="true" />
            </button>
          </div>
        </div>
        <strong v-else class="agents-overlay__title">{{ agentDisplayName }}</strong>
      </div>

      <div class="agents-overlay__actions">
        <PresenceStack
          v-if="agent && !chatsOpen"
          :viewers="overlayPresence.viewers"
          :state="overlayPresence.state"
          compact
          hide-when-empty
          heading="Also viewing"
          :max-visible="2"
        />
        <ThreadVisibilityControl
          v-if="agent && !chatsOpen && chatVisibilityState.ready"
          :visibility="chatVisibilityState.visibility"
          :persisted="chatVisibilityState.persisted"
          :session-key="chatVisibilityState.sessionKey"
          :can-share="chatVisibilityState.canShare"
          :busy="chatVisibilityState.busy"
          :created-by="chatVisibilityState.createdBy"
          :has-attachments="chatVisibilityState.hasAttachments"
          :error="chatVisibilityState.error"
          :share-url="chatVisibilityState.shareUrl"
          @select-draft="chatRef?.selectDraftVisibility($event)"
          @share="chatRef?.shareActiveSession()"
        />
        <button
          v-if="agent"
          type="button"
          class="agents-overlay__icon-btn agents-overlay__new-chat"
          title="New chat"
          aria-label="New chat"
          @click="startNewChat"
        >
          <SquarePen :size="15" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <button
          v-if="agent"
          type="button"
          class="agents-overlay__icon-btn"
          :class="{ 'is-active': chatsOpen }"
          :title="chatsOpen ? 'Back to chat' : 'Chat history'"
          :aria-label="chatsOpen ? 'Back to chat' : 'Show chats'"
          :aria-expanded="chatsOpen"
          @click="toggleChats"
        >
          <ArrowLeft v-if="chatsOpen" :size="15" :stroke-width="1.75" aria-hidden="true" />
          <History v-else :size="15" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <button
          v-if="agent && fullHref"
          type="button"
          class="agents-overlay__icon-btn agents-overlay__expand-btn"
          title="Open in Threads"
          aria-label="Open in Threads"
          @click="leave(fullTarget)"
        >
          <Maximize2 :size="14" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <ActionMenu v-if="menuItems.length" class="agents-overlay__more" label="Chat options" quiet :items="menuItems" @select="selectMenu" />
        <span class="agents-overlay__divider" aria-hidden="true" />
        <button
          type="button"
          class="agents-overlay__icon-btn"
          title="Close chat panel"
          aria-label="Close chat panel"
          @click="overlay?.close()"
        >
          <PanelRightClose :size="15" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </div>
    </header>
    <div v-if="showContextStrip" class="agents-overlay__context-strip">
      <button
        v-if="chatsOpen"
        type="button"
        class="agents-overlay__strip-back"
        @click="chatsOpen = false"
      >
        <ArrowLeft :size="13" :stroke-width="1.75" aria-hidden="true" />
        <span>Back to chat</span>
      </button>
      <button
        v-else-if="threadID"
        type="button"
        class="agents-overlay__thread-btn"
        :title="`Rename chat: ${activeSessionTitle || 'New chat'}`"
        aria-label="Rename chat"
        @click="startRenameChat"
      >
        <span class="agents-overlay__thread-label">{{ activeSessionTitle || 'New chat' }}</span>
        <Pencil :size="12" :stroke-width="1.75" class="agents-overlay__thread-pencil" aria-hidden="true" />
      </button>
      <span v-else class="agents-overlay__strip-label">New chat</span>

      <span v-if="chatsOpen" class="agents-overlay__strip-meta">Chats</span>
      <span
        v-else-if="contextBadgeLabel"
        class="agents-overlay__context-tag"
        :title="contextBadgeTitle"
      >
        <span class="agents-overlay__context-dot" aria-hidden="true" />
        <span class="agents-overlay__context-text">{{ contextBadgeLabel }}</span>
      </span>
    </div>
    <LoadingSkeleton v-if="!loaded" label="Loading agents…" />
    <ThreadsZeroAgentsState
      v-else-if="!agents.length"
      compact
      :store="store"
      :api="api"
      :submitting="bootstrappingAgent"
      :error="bootstrapError"
      @send="sendFromZeroAgents"
      @create-agent="leave({ addon: 'agents', path: 'create/agent' })"
      @open-models="(path, event) => leave({ addon: 'ai', path }, event)"
    />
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
      :pending-project="effectivePendingProject || undefined"
      :projects="projectsList"
      :readiness="readiness"
      compact
      initial-visibility="private"
      :presence-active="overlay?.open !== false && !chatsOpen"
      :page-context="pageContext"
      :page-skill-tags="pageTags"
      @not-ready="rearmReadiness"
      @select-pending-project="pendingProjectOverride = $event"
      @session-change="onSessionChange"
      @session-unavailable="onSessionUnavailable"
      @visibility-state="chatVisibilityState = $event"
      @presence-state="overlayPresence = $event"
      @project-updated="onProjectUpdated"
      @navigate="onNavigate"
      @open-skills="onNavigate({ kind: 'agent', name: agent, tab: 'skills', ...($event ? { skillID: $event } : {}) })"
    />
  </section>
</template>
