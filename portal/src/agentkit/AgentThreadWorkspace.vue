<script setup lang="ts">
// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import { computed, ref, useSlots } from 'vue'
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
import { sessionDisplayTitle, type AgentThreadController, type WorkspaceAgentInfo } from './thread'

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
  railStorageScope: 'agentkit-thread-workspace',
  showAgentPicker: true,
  allowRename: true,
  allowDelete: true,
  showComposer: true,
  showActivity: true,
  showReferences: true,
  showGenerativeUI: true,
  fullBleed: true,
  hideHostOverlay: true,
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
const actioningThreadID = ref('')

const renameTarget = ref<{ id: string; title: string } | null>(null)
const renameBusy = ref(false)
const renameError = ref('')

const deleteTarget = ref<{ id: string; title: string } | null>(null)
const deleteBusy = ref(false)
const deleteError = ref('')

const resolvedAgentName = computed(() => props.agentName ?? props.thread.agentName.value)
const railExpanded = computed(() => railRef.value?.expanded ?? props.defaultRailOpen)

const railThreads = computed<AIConversationItem[]>(() =>
  props.thread.sessions.value.map((session) => ({
    id: session.id,
    title: sessionDisplayTitle(session),
    createdAt: session.createdAt,
    updatedAt: session.updatedAt,
    status: session.activeTurnStatus === 'running' || session.activeTurnStatus === 'queued' ? 'active' : undefined,
  })),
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

function toggleRail(): void {
  railRef.value?.toggle()
}

async function handleSelectSession(id: string): Promise<void> {
  await props.thread.selectSession(id)
  emit('select-session', id)
}

function handleNewSession(): void {
  props.thread.newSession()
  emit('new-session')
}

function openRenameDialog(id: string): void {
  const existing = props.thread.sessions.value.find((item) => item.id === id)
  renameError.value = ''
  renameTarget.value = { id, title: existing?.title?.trim() ?? '' }
}

async function submitRename(nextTitle: string): Promise<void> {
  const target = renameTarget.value
  if (!target || renameBusy.value) return
  renameBusy.value = true
  renameError.value = ''
  actioningThreadID.value = target.id
  const updated = await props.thread.renameSession(target.id, nextTitle)
  renameBusy.value = false
  actioningThreadID.value = ''
  if (!updated) {
    renameError.value = props.thread.error.value || 'Could not rename thread.'
    return
  }
  renameTarget.value = null
  emit('rename-session', target.id, updated.title ?? nextTitle)
}

function openDeleteDialog(id: string): void {
  const existing = props.thread.sessions.value.find((item) => item.id === id)
  deleteError.value = ''
  deleteTarget.value = { id, title: sessionDisplayTitle(existing) }
}

async function submitDelete(): Promise<void> {
  const target = deleteTarget.value
  if (!target || deleteBusy.value) return
  deleteBusy.value = true
  deleteError.value = ''
  actioningThreadID.value = target.id
  const ok = await props.thread.deleteSession(target.id)
  deleteBusy.value = false
  actioningThreadID.value = ''
  if (!ok) {
    deleteError.value = props.thread.error.value || 'Could not delete thread.'
    return
  }
  deleteTarget.value = null
  emit('delete-session', target.id)
}
</script>

<template>
  <div class="k-ai-thread-workspace" :class="{ 'k-ai-thread-workspace--full-bleed': fullBleed }">
    <AIConversationLayout>
      <AIConversationRail
        v-if="showRail"
        ref="railRef"
        :threads="railThreads"
        :activeThreadID="thread.sessionID.value"
        :loading="thread.sessionsLoading.value"
        :busy="thread.busy.value"
        :actioningThreadID="actioningThreadID"
        :capabilities="railCapabilities"
        :labels="railLabels"
        :storageScope="railStorageScope"
        :defaultAnchored="defaultRailOpen"
        @select="handleSelectSession"
        @create="handleNewSession"
        @rename="openRenameDialog"
        @delete="openDeleteDialog"
      />

      <div class="k-ai-thread-workspace__main">
        <AIConversationHeader :aria-label="headerTitle">
          <slot v-if="slots.header" name="header" :rail-expanded="railExpanded" :toggle-rail="toggleRail" />
          <template v-else>
            <div class="k-ai-thread-workspace__header-start">
              <button
                v-if="showRail"
                type="button"
                class="k-ai-thread-workspace__rail-toggle"
                :aria-expanded="railExpanded"
                :aria-controls="railRef?.panelID"
                :aria-label="railExpanded ? 'Hide threads sidebar' : 'Show threads sidebar'"
                :title="railExpanded ? 'Hide threads sidebar' : 'Show threads sidebar'"
                @click="toggleRail"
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
      :title="renameTarget.title"
      :busy="renameBusy"
      :error="renameError"
      @save="submitRename"
      @close="renameTarget = null"
    />

    <AIConversationDeleteDialog
      v-if="deleteTarget"
      :item-title="deleteTarget.title"
      :busy="deleteBusy"
      :error="deleteError"
      @confirm="submitDelete"
      @close="deleteTarget = null"
    />
  </div>
</template>
