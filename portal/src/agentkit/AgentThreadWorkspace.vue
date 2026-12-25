<script setup lang="ts">
// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import { computed, onScopeDispose, ref, useId, useSlots, watch } from 'vue'
import { Bot, PanelLeftClose, PanelLeftOpen } from 'lucide-vue-next'
import AIConversationDeleteDialog from './AIConversationDeleteDialog.vue'
import AIConversationHeader from './AIConversationHeader.vue'
import AIConversationIdentity from './AIConversationIdentity.vue'
import AIConversationLayout from './AIConversationLayout.vue'
import AIConversationRail from './AIConversationRail.vue'
import AIConversationRenameDialog from './AIConversationRenameDialog.vue'
import AgentPicker from './AgentPicker.vue'
import AgentThread from './AgentThread.vue'
import type { AIConversationItem, AIConversationRailCapabilities, AIConversationRailLabels } from './ai'
import type { CitedResource } from './resourceCitations'
import { ensureAgentUIStyles } from './styles'
import { activeRequestKindForTurn, isWaitingOnQuestion, sessionDisplayTitle, type AgentThreadController, type WorkspaceAgentInfo } from './thread'

const props = withDefaults(defineProps<{
  thread: AgentThreadController
  agents?: readonly WorkspaceAgentInfo[]
  agentName?: string
  agentsLoading?: boolean
  title?: string
  subtitle?: string
  showRail?: boolean
  defaultRailOpen?: boolean
  railStorageScope?: string
  showAgentPicker?: boolean
  allowRename?: boolean
  allowDelete?: boolean
  overlayTarget?: string
  placeholder?: string
  emptyTitle?: string
  emptyDescription?: string
  showComposer?: boolean
  showActivity?: boolean
  showReferences?: boolean
  showGenerativeUI?: boolean
  fullBleed?: boolean
  hideHostOverlay?: boolean
  theme?: 'light' | 'dark' | 'inherit'
  composerDisabled?: boolean
}>(), {
  agents: () => [],
  agentsLoading: false,
  title: 'Threads',
  showRail: true,
  defaultRailOpen: true,
  railStorageScope: '',
  showAgentPicker: true,
  allowRename: true,
  allowDelete: true,
  overlayTarget: 'body',
  showComposer: true,
  showActivity: true,
  showReferences: true,
  showGenerativeUI: true,
  fullBleed: true,
  hideHostOverlay: undefined,
  theme: undefined,
  composerDisabled: false,
})

const emit = defineEmits<{
  'update:agentName': [name: string]
  navigate: [reference: CitedResource, event: MouseEvent]
  'select-session': [id: string]
  'new-session': []
  'rename-session': [id: string, title: string]
  'delete-session': [id: string]
}>()

ensureAgentUIStyles()

const slots = useSlots()
const railRef = ref<InstanceType<typeof AIConversationRail> | null>(null)
const railPanelId = `k-ai-thread-workspace-rail-${useId()}`
const actioningThreadID = ref('')

const railSearchResults = ref<AIConversationItem[] | null>(null)
const railSearching = ref(false)
let searchSerial = 0
let searchTimer: ReturnType<typeof setTimeout> | null = null
let searchAbort: AbortController | null = null

function resetRailSearch(): void {
  searchSerial++
  if (searchTimer) {
    clearTimeout(searchTimer)
    searchTimer = null
  }
  searchAbort?.abort()
  searchAbort = null
  railSearchResults.value = null
  railSearching.value = false
}

function handleRailSearchChange(rawQuery: string): void {
  const q = rawQuery.trim()
  resetRailSearch()
  if (!q) return
  const serial = searchSerial
  railSearching.value = true
  searchTimer = setTimeout(async () => {
    searchTimer = null
    const ac = new AbortController()
    searchAbort = ac
    try {
      const { sessions, matches } = await props.thread.searchSessions(q, { limit: 50 }, ac.signal)
      if (serial !== searchSerial || ac.signal.aborted) return
      railSearchResults.value = sessions.map((session) => {
        const isLiveActive =
          session.id === props.thread.sessionID.value && Boolean(props.thread.activeTurn.value)
        const isTurnActive =
          session.activeTurnStatus === 'running'
          || session.activeTurnStatus === 'queued'
          || session.activeTurnStatus === 'waiting'
          || isLiveActive
        const snippet = matches[session.id]?.snippet
        return {
          id: session.id,
          title: sessionDisplayTitle(session),
          ...(snippet ? { snippet } : {}),
          createdAt: session.createdAt,
          updatedAt: session.updatedAt,
          status: isTurnActive ? 'active' : undefined,
        }
      })
    } catch {
      if (serial !== searchSerial || ac.signal.aborted) return
      railSearchResults.value = null
    } finally {
      if (serial === searchSerial) {
        railSearching.value = false
        if (searchAbort === ac) searchAbort = null
      }
    }
  }, 220)
}

let dialogEpoch = 0
const renameTarget = ref<{ id: string; title: string } | null>(null)
const renameBusy = ref(false)
const renameError = ref('')

const deleteTarget = ref<{ id: string; title: string } | null>(null)
const deleteBusy = ref(false)
const deleteError = ref('')

const resolvedAgentName = computed(() => props.agentName ?? props.thread.agentName.value)
const railExpanded = computed(() => railRef.value?.expanded ?? props.defaultRailOpen)

const resolvedRailStorageScope = computed(() => {
  const explicit = props.railStorageScope.trim()
  if (explicit) return explicit
  const ctx = props.thread.ctx.value
  if (!ctx?.cluster) return ''
  return [ctx.cluster, ctx.addon, ctx.user?.id || ctx.user?.email, 'agentkit-thread-workspace']
    .filter(Boolean)
    .join(':')
})

const railThreads = computed<AIConversationItem[]>(() =>
  props.thread.sessions.value.map((session) => {
    const isCurrent =
      session.id === props.thread.sessionID.value
      && !props.thread.loading.value
      && (!props.thread.error.value || Boolean(props.thread.activeTurn.value))
    const liveTurn = isCurrent ? props.thread.activeTurn.value : undefined
    const turnStatus = isCurrent ? liveTurn?.status : session.activeTurnStatus
    const requestKind = isCurrent
      ? activeRequestKindForTurn(liveTurn, props.thread.pendingRequests.value)
      : session.activeRequestKind
    const isWaitingQuestion = isWaitingOnQuestion(turnStatus, requestKind)
    const isTurnActive =
      turnStatus === 'running'
      || turnStatus === 'queued'
      || (turnStatus === 'waiting' && !isWaitingQuestion)
    return {
      id: session.id,
      title: sessionDisplayTitle(session),
      createdAt: session.createdAt,
      updatedAt: session.updatedAt,
      status: isWaitingQuestion ? 'waiting-question' : isTurnActive ? 'active' : undefined,
    }
  }),
)

const railCapabilities = computed<AIConversationRailCapabilities>(() => ({
  create: true,
  rename: props.allowRename,
  delete: props.allowDelete,
}))

const railLabels = computed<AIConversationRailLabels>(() => ({
  heading: props.title || 'Threads',
  create: 'New thread',
}))

const headerTitle = computed(() => {
  if (props.thread.session.value) {
    return sessionDisplayTitle(props.thread.session.value, props.title || 'New conversation')
  }
  return props.title || 'New conversation'
})

const hasAgentContext = computed(() => props.showAgentPicker && (props.agents.length > 0 || props.agentsLoading))

function toggleRail(event?: MouseEvent): void {
  const trigger = event?.currentTarget instanceof HTMLElement ? event.currentTarget : null
  railRef.value?.toggle(trigger)
}

function handleWorkspaceEscape(): void {
  if (renameTarget.value || deleteTarget.value) return
  if (props.showRail && railRef.value?.mobileOpen) {
    railRef.value.close()
  }
}

async function handleSelectSession(id: string): Promise<void> {
  if (id === props.thread.sessionID.value && !props.thread.error.value) {
    return
  }
  await props.thread.selectSession(id)
  if (props.thread.sessionID.value === id && !props.thread.error.value) {
    emit('select-session', id)
  }
}

function handleNewSession(): void {
  props.thread.newSession()
  emit('new-session')
}

function openRenameDialog(id: string): void {
  if (renameBusy.value || deleteBusy.value) return
  const existing = props.thread.sessions.value.find((item) => item.id === id)
  deleteTarget.value = null
  deleteError.value = ''
  renameError.value = ''
  renameTarget.value = { id, title: existing?.title?.trim() ?? '' }
}

function closeRenameDialog(): void {
  if (renameBusy.value) return
  renameTarget.value = null
  renameError.value = ''
}

async function submitRename(nextTitle: string): Promise<void> {
  const target = renameTarget.value
  if (!target || renameBusy.value || deleteBusy.value) return
  const epochAtStart = dialogEpoch
  renameBusy.value = true
  renameError.value = ''
  actioningThreadID.value = target.id
  try {
    const updated = await props.thread.renameSession(target.id, nextTitle)
    if (epochAtStart !== dialogEpoch || renameTarget.value !== target) return
    if (!updated) {
      renameError.value = 'Could not rename thread.'
      return
    }
    renameTarget.value = null
    emit('rename-session', target.id, updated.title ?? nextTitle)
  } catch (err) {
    if (epochAtStart !== dialogEpoch || renameTarget.value !== target) return
    renameError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (epochAtStart === dialogEpoch) {
      renameBusy.value = false
      if (actioningThreadID.value === target.id) {
        actioningThreadID.value = ''
      }
    }
  }
}

function openDeleteDialog(id: string): void {
  if (renameBusy.value || deleteBusy.value) return
  const existing = props.thread.sessions.value.find((item) => item.id === id)
  renameTarget.value = null
  renameError.value = ''
  deleteError.value = ''
  deleteTarget.value = { id, title: sessionDisplayTitle(existing) }
}

function closeDeleteDialog(): void {
  if (deleteBusy.value) return
  deleteTarget.value = null
  deleteError.value = ''
}

async function submitDelete(): Promise<void> {
  const target = deleteTarget.value
  if (!target || deleteBusy.value || renameBusy.value) return
  const epochAtStart = dialogEpoch
  deleteBusy.value = true
  deleteError.value = ''
  actioningThreadID.value = target.id
  try {
    const ok = await props.thread.deleteSession(target.id)
    if (epochAtStart !== dialogEpoch || deleteTarget.value !== target) return
    if (!ok) {
      deleteError.value = 'Could not delete thread.'
      return
    }
    deleteTarget.value = null
    emit('delete-session', target.id)
  } catch (err) {
    if (epochAtStart !== dialogEpoch || deleteTarget.value !== target) return
    deleteError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (epochAtStart === dialogEpoch) {
      deleteBusy.value = false
      if (actioningThreadID.value === target.id) {
        actioningThreadID.value = ''
      }
    }
  }
}

watch(
  [() => props.thread.agentName.value, () => props.thread.ctx.value?.cluster],
  () => {
    resetRailSearch()
    dialogEpoch++
    actioningThreadID.value = ''
    renameTarget.value = null
    renameBusy.value = false
    renameError.value = ''
    deleteTarget.value = null
    deleteBusy.value = false
    deleteError.value = ''
  },
)

onScopeDispose(() => {
  resetRailSearch()
  dialogEpoch++
})
</script>

<template>
  <div class="k-ai-thread-workspace" :class="{ 'k-ai-thread-workspace--full-bleed': fullBleed }" @keydown.esc="handleWorkspaceEscape">
    <AIConversationHeader :aria-label="headerTitle">
      <slot v-if="slots.header" name="header" :rail-expanded="railExpanded" :toggle-rail="toggleRail" />
      <template v-else>
        <div class="k-ai-thread-workspace__header-start">
          <button
            v-if="showRail"
            type="button"
            class="k-ai-thread-workspace__rail-toggle"
            :aria-expanded="railExpanded"
            :aria-controls="railRef?.panelID || railPanelId"
            :aria-label="railExpanded ? 'Hide threads sidebar' : 'Show threads sidebar'"
            :title="railExpanded ? 'Hide threads sidebar' : 'Show threads sidebar'"
            @click="toggleRail($event)"
          >
            <PanelLeftClose v-if="railExpanded" :size="16" :stroke-width="1.8" aria-hidden="true" />
            <PanelLeftOpen v-else :size="16" :stroke-width="1.8" aria-hidden="true" />
          </button>
          <span v-if="showRail" class="k-ai-conversation-header__divider" aria-hidden="true" />

          <AIConversationIdentity>
            <template #icon>
              <slot name="icon">
                <Bot :size="16" :stroke-width="1.8" aria-hidden="true" />
              </slot>
            </template>
            <template #title>
              <slot name="title">
                <span class="k-ai-thread-workspace__title">{{ headerTitle }}</span>
              </slot>
            </template>
            <template v-if="slots.context || hasAgentContext || subtitle" #context>
              <slot name="context">
                <AgentPicker
                  v-if="hasAgentContext"
                  :agents="agents"
                  :model-value="resolvedAgentName"
                  :loading="agentsLoading"
                  @update:model-value="emit('update:agentName', $event)"
                />
                <span v-else-if="subtitle" class="k-ai-thread-workspace__subtitle">{{ subtitle }}</span>
              </slot>
            </template>
          </AIConversationIdentity>
        </div>

        <div v-if="slots['header-actions']" class="k-ai-thread-workspace__header-actions">
          <slot name="header-actions" />
        </div>
      </template>
    </AIConversationHeader>

    <AIConversationLayout>
      <AIConversationRail
        v-if="showRail"
        ref="railRef"
        :panelId="railPanelId"
        :threads="railThreads"
        :activeThreadID="thread.sessionID.value"
        :selectingThreadID="thread.loading.value ? thread.sessionID.value : ''"
        :loading="thread.sessionsLoading.value"
        :searching="railSearching"
        :remoteThreads="railSearchResults"
        :busy="thread.busy.value"
        :actioningThreadID="actioningThreadID"
        :capabilities="railCapabilities"
        :labels="railLabels"
        :storageScope="resolvedRailStorageScope"
        :defaultAnchored="defaultRailOpen"
        :overlayTarget="overlayTarget"
        @select="handleSelectSession"
        @search-change="handleRailSearchChange"
        @create="handleNewSession"
        @rename="openRenameDialog"
        @delete="openDeleteDialog"
      />

      <button
        v-if="showRail && railRef?.mobileOpen"
        type="button"
        class="k-ai-thread-workspace__backdrop"
        aria-label="Close threads sidebar"
        @click="railRef?.close()"
      />

      <div class="k-ai-thread-workspace__main">
        <div class="k-ai-thread-workspace__body">
          <AgentThread
            :thread="thread"
            :placeholder="placeholder"
            :empty-title="emptyTitle"
            :empty-description="emptyDescription"
            :show-composer="showComposer"
            :show-activity="showActivity"
            :show-references="showReferences"
            :show-generative-u-i="showGenerativeUI"
            :framed="false"
            :full-bleed="fullBleed"
            :hide-host-overlay="hideHostOverlay"
            :theme="theme === 'inherit' ? undefined : theme"
            :composer-disabled="composerDisabled"
            @navigate="(ref, event) => emit('navigate', ref, event)"
          >
            <template v-if="slots.empty" #empty="slotProps">
              <slot name="empty" v-bind="slotProps ?? {}" />
            </template>
            <template v-if="slots.turn" #turn="slotProps">
              <slot name="turn" v-bind="slotProps ?? {}" />
            </template>
            <template v-if="slots['user-message']" #user-message="slotProps">
              <slot name="user-message" v-bind="slotProps ?? {}" />
            </template>
            <template v-if="slots['tool-call']" #tool-call="slotProps">
              <slot name="tool-call" v-bind="slotProps ?? {}" />
            </template>
            <template v-if="slots['tool-details']" #tool-details="slotProps">
              <slot name="tool-details" v-bind="slotProps ?? {}" />
            </template>
            <template v-if="slots['assistant-message']" #assistant-message="slotProps">
              <slot name="assistant-message" v-bind="slotProps ?? {}" />
            </template>
            <template v-if="slots['tool-ui']" #tool-ui="slotProps">
              <slot name="tool-ui" v-bind="slotProps ?? {}" />
            </template>
            <template v-if="slots.request" #request="slotProps">
              <slot name="request" v-bind="slotProps ?? {}" />
            </template>
            <template v-if="slots['message-actions']" #message-actions="slotProps">
              <slot name="message-actions" v-bind="slotProps ?? {}" />
            </template>
            <template v-if="slots['composer-before']" #composer-before="slotProps">
              <slot name="composer-before" v-bind="slotProps ?? {}" />
            </template>
            <template v-if="slots.composer" #composer="slotProps">
              <slot name="composer" v-bind="slotProps ?? {}" />
            </template>
            <template v-if="slots['composer-actions']" #composer-actions="slotProps">
              <slot name="composer-actions" v-bind="slotProps ?? {}" />
            </template>
          </AgentThread>
        </div>
      </div>
    </AIConversationLayout>

    <AIConversationRenameDialog
      v-if="renameTarget"
      :key="renameTarget.id"
      :title="renameTarget.title"
      :busy="renameBusy"
      :error="renameError"
      :overlay-target="overlayTarget"
      @save="submitRename"
      @close="closeRenameDialog"
    />

    <AIConversationDeleteDialog
      v-if="deleteTarget"
      :key="deleteTarget.id"
      :item-title="deleteTarget.title"
      :busy="deleteBusy"
      :error="deleteError"
      :overlay-target="overlayTarget"
      @confirm="submitDelete"
      @close="closeDeleteDialog"
    />
  </div>
</template>
