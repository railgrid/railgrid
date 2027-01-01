<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AgentThread composes AgentKit's native transcript, activity disclosure,
  citations, request cards, Generative UI, and composer with scoped slots at
  every boundary so third-party add-ons can customize any layer while sharing
  the platform's single state engine.
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useSlots, watch } from 'vue'
import { CircleHelp } from 'lucide-vue-next'
import type { AddonContext } from '../addons/addonContext'
import { followAddonTarget } from '../addons/addonLinks'
import { createAgentChatClient } from './agentClient'
import AIComposer from './AIComposer.vue'
import AIConversationTurn from './AIConversationTurn.vue'
import AIExecutionDetails from './AIExecutionDetails.vue'
import AIPrimaryAction from './AIPrimaryAction.vue'
import AIResourceReferences from './AIResourceReferences.vue'
import AITranscript from './AITranscript.vue'
import AITranscriptActivity from './AITranscriptActivity.vue'
import AITurnProgress from './AITurnProgress.vue'
import AgentGenerativeUIView from './AgentGenerativeUIView.vue'
import AgentMarkdown from './AgentMarkdown.vue'
import AgentRequestCard from './AgentRequestCard.vue'
import {
  aiTurnProgressLifecycleOverride,
  formatAIWorkedDuration,
  isAITurnProgressActive,
  isAITurnProgressTerminal,
  type AITurnProgressStatus,
  type AITurnWaitingOn,
} from './conversation'
import { renderAssistantReply } from './markdown'
import { CITATION_LINK_PREFIX, stripResourceCitations, type CitedObject, type CitedResource, type ResourceCitationContext } from './resourceCitations'
import type { AddonResourceRoutes } from '../addons/addonResourceRoutes'
import { ensureAgentUIStyles } from './styles'
import { toolCallToActivityRow, toolCallToExecutionView } from './thread/activity'
import { formatSubagentWaitingFocus, isSyntheticSubagentWaitFocus } from './thread/subagentFocus'
import { isWaitingOnQuestion, pendingIsQuestion, type ChatMessage, type QuestionReply, type ToolCall } from './thread/types'
import type { AgentThreadController } from './thread/useAgentThread'
import { enrichUserWithDirectory, isOwnMessageAuthor } from './thread/view'
import { useWorkspaceDirectory } from '../portalkit/workspaceDirectory'
import { useResourceRouteCatalog } from './useResourceRouteCatalog'

const props = withDefaults(defineProps<{
  thread: AgentThreadController
  placeholder?: string
  emptyTitle?: string
  emptyDescription?: string
  showComposer?: boolean
  showActivity?: boolean
  showReferences?: boolean
  showGenerativeUI?: boolean
  framed?: boolean
  fullBleed?: boolean
  hideHostOverlay?: boolean
  theme?: 'light' | 'dark'
  composerDisabled?: boolean
}>(), {
  placeholder: 'Ask a question…',
  emptyTitle: 'Start a conversation',
  emptyDescription: '',
  showComposer: true,
  showActivity: true,
  showReferences: true,
  showGenerativeUI: true,
  framed: true,
  fullBleed: false,
  hideHostOverlay: undefined,
  theme: undefined,
  composerDisabled: false,
})

const emit = defineEmits<{
  navigate: [reference: CitedResource, event: MouseEvent]
}>()

ensureAgentUIStyles()

const slots = useSlots()
const scrollEl = ref<HTMLElement | null>(null)
const draft = ref('')
const pinnedToBottom = ref(true)
const expandedProgress = ref<Record<string, boolean>>({})
const expandedToolKeys = ref<Record<string, string[]>>({})
const catalog = useResourceRouteCatalog(() => props.thread.ctx.value)
const directory = useWorkspaceDirectory(() => props.thread.ctx.value)
const currentUserWithRbac = computed(() =>
  enrichUserWithDirectory(props.thread.ctx.value?.user ?? null, directory.members.value),
)
const activeSessionVisibility = computed<'private' | 'shared' | undefined>(() => {
  const sess = props.thread.session.value
  if (!sess) return undefined
  return sess.visibility === 'shared' ? 'shared' : 'private'
})
const loadAttachmentByID = computed(() => {
  const ctx = props.thread.ctx.value
  const agentName = props.thread.agentName.value
  const sid = props.thread.sessionID.value
  if (!ctx?.fetch || !ctx?.cluster || !agentName || !sid) return undefined
  const client = createAgentChatClient(ctx, agentName)
  return (id: string, signal: AbortSignal): Promise<Blob> => client.attachmentBytes(sid, id, signal)
})

function detectTheme(): 'light' | 'dark' {
  if (typeof document === 'undefined') return 'light'
  return document.documentElement.classList.contains('dark') ? 'dark' : 'light'
}

const observedTheme = ref<'light' | 'dark'>(detectTheme())
const resolvedTheme = computed(() => props.theme ?? observedTheme.value)
let themeObserver: MutationObserver | null = null

const isStreaming = computed(() => Boolean(props.thread.activeTurn.value))
const isStopping = computed(() => Boolean(props.thread.activeTurn.value?.cancelRequested))
const activePendingRequest = computed(() => {
  const tid = props.thread.activeTurn.value?.id
  return tid ? props.thread.pendingRequests.value.find(r => r.turnID === tid) : undefined
})
const waitingOnQuestion = computed(() =>
  isWaitingOnQuestion(props.thread.activeTurn.value?.status, activePendingRequest.value?.kind),
)
const waitingOnInteractiveQuestion = computed(() =>
  waitingOnQuestion.value && !props.thread.activeTurn.value?.trigger,
)
const waitingOnRunQuestion = computed(() =>
  waitingOnQuestion.value && Boolean(props.thread.activeTurn.value?.trigger),
)
const waitingOnApproval = computed(() =>
  props.thread.activeTurn.value?.status === 'waiting' && activePendingRequest.value?.kind === 'approval',
)
const effectivePlaceholder = computed(() => {
  if (waitingOnInteractiveQuestion.value) {
    const name = props.thread.agentName.value
    return name ? `Reply to ${name} or answer above…` : 'Reply or answer above…'
  }
  if (waitingOnRunQuestion.value) return 'Answer above or reply here to resume this run…'
  if (waitingOnApproval.value) {
    const name = props.thread.agentName.value
    return name ? `Message ${name} after approval…` : 'Message after approval…'
  }
  return props.placeholder
})
const isEmpty = computed(() => !props.thread.messages.value.length && !props.thread.loading.value)
const isFramed = computed(() => (props.fullBleed ? false : props.framed))
const shouldHideHostOverlay = computed(() => props.hideHostOverlay ?? props.fullBleed)
const overlayHiddenByHost = computed(() =>
  Boolean(shouldHideHostOverlay.value && props.thread.ctx.value?.setAssistantOverlay && !props.thread.ctx.value?.overlay),
)
const canSubmit = computed(() => Boolean(draft.value.trim()) && !props.composerDisabled && !props.thread.sending.value)

let cachedRefIndex: ReadonlyMap<string, CitedObject | null> | undefined
let cachedRefCatalog: readonly AddonResourceRoutes[] | undefined
let cachedRefCtx: ResourceCitationContext | null | undefined
let cachedRefReturnTo: string | undefined
const cachedRefsByMessage = new Map<string, { content: string; refs: CitedResource[] }>()

function sameCitationIndex(
  a: ReadonlyMap<string, CitedObject | null> | undefined,
  b: ReadonlyMap<string, CitedObject | null>,
): boolean {
  if (a === b) return true
  if (!a || a.size !== b.size) return false
  for (const [k, v] of b) {
    if (!a.has(k)) return false
    const prev = a.get(k) ?? null
    if (prev === null || v === null) {
      if (prev !== v) return false
    } else if (
      prev.uid !== v.uid ||
      prev.name !== v.name ||
      (prev.label ?? '') !== (v.label ?? '') ||
      prev.resource !== v.resource ||
      prev.version !== v.version ||
      (prev.group ?? '') !== (v.group ?? '') ||
      (prev.namespace ?? '') !== (v.namespace ?? '')
    ) {
      return false
    }
  }
  return true
}

const referencesByMessageID = computed(() => {
  const map = new Map<string, CitedResource[]>()
  if (!props.showReferences) {
    cachedRefsByMessage.clear()
    cachedRefIndex = undefined
    return map
  }
  const index = props.thread.citationIndex.value
  const ctx = props.thread.ctx.value
  const returnTo = props.thread.returnTo.value
  const currentCatalog = catalog.value
  if (!index.size) {
    cachedRefsByMessage.clear()
    cachedRefIndex = undefined
    return map
  }
  if (
    !sameCitationIndex(cachedRefIndex, index) ||
    currentCatalog !== cachedRefCatalog ||
    ctx !== cachedRefCtx ||
    returnTo !== cachedRefReturnTo
  ) {
    cachedRefsByMessage.clear()
    cachedRefCatalog = currentCatalog
    cachedRefCtx = ctx
    cachedRefReturnTo = returnTo
  }
  cachedRefIndex = index
  const activeIDs = new Set<string>()
  for (const message of props.thread.messages.value) {
    if (message.role !== 'assistant' || !message.content) continue
    if (!message.content.includes(CITATION_LINK_PREFIX)) continue
    activeIDs.add(message.id)
    const cached = cachedRefsByMessage.get(message.id)
    if (cached && cached.content === message.content) {
      if (cached.refs.length) map.set(message.id, cached.refs)
      continue
    }
    const rendered = renderAssistantReply(message.content, {
      index,
      catalog: currentCatalog,
      ctx,
      returnTo,
    })
    cachedRefsByMessage.set(message.id, { content: message.content, refs: rendered.references })
    if (rendered.references.length) map.set(message.id, rendered.references)
  }
  for (const id of cachedRefsByMessage.keys()) {
    if (!activeIDs.has(id)) cachedRefsByMessage.delete(id)
  }
  return map
})

function refsFor(message: ChatMessage): CitedResource[] {
  return referencesByMessageID.value.get(message.id) ?? []
}

function progressStatusFor(message: ChatMessage): AITurnProgressStatus {
  const base = message.progress?.status ?? (message.streaming ? 'running' : 'completed')
  if (message.streaming && isStopping.value && isAITurnProgressActive(base)) return 'stopping'
  return base
}

function progressDurationFor(message: ChatMessage): string | undefined {
  const ms = message.progress?.durationMS
  return typeof ms === 'number' && ms > 0 ? formatAIWorkedDuration(ms) : undefined
}

function waitingOnFor(message: ChatMessage): AITurnWaitingOn {
  if (message.streaming && props.thread.pendingRequest.value) {
    return props.thread.pendingRequest.value.kind === 'input' ? 'question' : 'approval'
  }
  return pendingIsQuestion(message.approval) ? 'question' : 'approval'
}

function progressLifecycleFor(message: ChatMessage) {
  if (!message.streaming) return { announcement: '' }
  return aiTurnProgressLifecycleOverride(progressStatusFor(message), {
    reconnecting: props.thread.status.value === 'reconnecting',
    waitingOn: waitingOnFor(message),
  })
}

function progressLabelFor(message: ChatMessage): string | undefined {
  return progressLifecycleFor(message).label
}

function progressFocusFor(message: ChatMessage): string | undefined {
  const status = progressStatusFor(message)
  if (!message.streaming || isAITurnProgressTerminal(status)) return undefined
  const override = progressLifecycleFor(message).focus
  if (override !== undefined) return override || undefined
  const explicit = message.progress?.focus?.trim()
  const allSubs = (message.progress?.trace ?? [])
    .filter((block): block is Extract<NonNullable<ChatMessage['progress']>['trace'][number], { kind: 'subagent' }> => block.kind === 'subagent')
    .map(block => block.subagent)
  const runningSubs = allSubs.filter(sub => sub.status === 'running')
  const staleAfterFinish = runningSubs.length === 0
    && allSubs.length > 0
    && isSyntheticSubagentWaitFocus(explicit, allSubs)
  if (
    runningSubs.length > 0
    && !message.tools.some(t => t.pending)
    && (!explicit || message.progress?.focusBeforeSubagents || /^Waiting on\b/i.test(explicit))
  ) {
    return formatSubagentWaitingFocus(runningSubs) || undefined
  }
  if (explicit && !staleAfterFinish) return explicit
  if (props.showActivity) {
    for (let i = message.tools.length - 1; i >= 0; i--) {
      const tool = message.tools[i]
      if (tool.pending) {
        const label = tool.title?.trim() || tool.name
        if (label) return label
      }
    }
    if (message.tools.length > 0) {
      const last = message.tools[message.tools.length - 1]
      const label = last.title?.trim() || last.name
      if (label) return label
    }
  }
  return message.content.trim() ? undefined : 'Thinking…'
}

function progressAnnouncementFor(message: ChatMessage): string {
  return progressLifecycleFor(message).announcement
}

function isProgressExpanded(message: ChatMessage): boolean {
  const manual = expandedProgress.value[message.id]
  if (manual !== undefined) return manual
  return false
}

function toggleProgress(messageID: string, next: boolean): void {
  expandedProgress.value = { ...expandedProgress.value, [messageID]: next }
}

function activityRowsFor(tools: readonly ToolCall[]) {
  return tools.map(toolCallToActivityRow)
}

function toggleToolRow(messageID: string, rowID: string): void {
  const current = expandedToolKeys.value[messageID] ?? []
  const next = current.includes(rowID)
    ? current.filter(id => id !== rowID)
    : [...current, rowID]
  expandedToolKeys.value = { ...expandedToolKeys.value, [messageID]: next }
}

function toolByID(tools: readonly ToolCall[], id: string): ToolCall | undefined {
  return tools.find(tool => tool.id === id)
}

function uiToolsFor(message: ChatMessage): ToolCall[] {
  if (!props.showGenerativeUI) return []
  return message.tools.filter(tool => Boolean(tool.ui))
}

function hasAssistantContent(message: ChatMessage): boolean {
  if (slots['assistant-message'] || slots['message-actions']) return true
  if (message.streaming || message.content || message.error || message.approval || message.supersededQuestions?.length) return true
  if (props.showActivity && message.tools.length) return true
  if (uiToolsFor(message).length) return true
  if (props.showReferences && refsFor(message).length) return true
  return false
}

function onScroll(): void {
  const el = scrollEl.value
  if (!el) return
  pinnedToBottom.value = el.scrollHeight - el.scrollTop - el.clientHeight < 48
}

function scrollToBottom(): void {
  const el = scrollEl.value
  if (el) el.scrollTop = el.scrollHeight
}

watch(
  () => [props.thread.state.value.version, props.thread.messages.value.length, props.thread.workingLabel.value] as const,
  async () => {
    if (!pinnedToBottom.value) return
    await nextTick()
    scrollToBottom()
  },
  { flush: 'post' },
)

watch(
  () => props.thread.sessionID.value,
  async () => {
    pinnedToBottom.value = true
    await nextTick()
    scrollToBottom()
  },
  { flush: 'post' },
)

function setDraft(value: string): void {
  draft.value = value
}

async function sendFromSlot(
  content: string,
  opts?: { skills?: string[]; data?: Record<string, unknown>; title?: string },
): Promise<void> {
  if (props.composerDisabled || props.thread.sending.value) return
  const trimmed = content.trim()
  if (!trimmed) return
  pinnedToBottom.value = true
  if (waitingOnInteractiveQuestion.value) {
    await props.thread.send(trimmed, opts)
  } else if (waitingOnRunQuestion.value && activePendingRequest.value) {
    await props.thread.respond(activePendingRequest.value.id, { answer: trimmed })
  } else if (isStreaming.value) {
    await props.thread.steer(trimmed)
  } else {
    await props.thread.send(trimmed, opts)
  }
}

async function submitDraft(): Promise<void> {
  if (!canSubmit.value) return
  const text = draft.value.trim()
  draft.value = ''
  pinnedToBottom.value = true
  if (waitingOnInteractiveQuestion.value) {
    const turn = await props.thread.send(text)
    if ((!turn || props.thread.error.value) && !draft.value) draft.value = text
  } else if (waitingOnRunQuestion.value && activePendingRequest.value) {
    await props.thread.respond(activePendingRequest.value.id, { answer: text })
    if (props.thread.error.value && !draft.value) draft.value = text
  } else if (isStreaming.value) {
    await props.thread.steer(text)
    if (props.thread.error.value && !draft.value) draft.value = text
  } else {
    const turn = await props.thread.send(text)
    if ((!turn || props.thread.error.value) && !draft.value) draft.value = text
  }
}

function onTextareaKeydown(event: KeyboardEvent): void {
  if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) {
    event.preventDefault()
    void submitDraft()
  }
}

function onApprove(inboxID: string): void {
  void props.thread.respond(inboxID, { approved: true })
}

function onDeny(inboxID: string): void {
  void props.thread.respond(inboxID, { approved: false })
}

function onAnswer(inboxID: string, reply: QuestionReply): void {
  void props.thread.respond(inboxID, { answer: reply })
}

function onCitationNavigate(reference: CitedResource, event: MouseEvent): void {
  emit('navigate', reference, event)
  followAddonTarget(props.thread.ctx.value, reference.target, event)
}

function createContextToggle<T>(
  getSetter: (ctx: AddonContext) => ((value: T) => void) | undefined,
  resetValue: T,
) {
  let active = false
  let activeSetter: ((value: T) => void) | undefined
  return {
    sync(ctx: AddonContext | null | undefined, enabled: boolean, activeValue: T): void {
      const nextSetter = ctx && !ctx.overlay ? getSetter(ctx) : undefined
      if (active && activeSetter && activeSetter !== nextSetter) {
        activeSetter(resetValue)
        active = false
        activeSetter = undefined
      }
      if (enabled && nextSetter) {
        nextSetter(activeValue)
        active = true
        activeSetter = nextSetter
      } else if (active) {
        activeSetter?.(resetValue)
        active = false
        activeSetter = undefined
      }
    },
    release(): void {
      if (!active) return
      activeSetter?.(resetValue)
      active = false
      activeSetter = undefined
    },
  }
}

const fullBleedNegotiator = createContextToggle<boolean>(ctx => ctx.setFullBleed, false)
const overlayNegotiator = createContextToggle<'hidden' | 'default'>(ctx => ctx.setAssistantOverlay, 'default')

watch(
  () => [props.thread.ctx.value, props.fullBleed] as const,
  ([ctx, enabled]) => {
    fullBleedNegotiator.sync(ctx, enabled, true)
  },
  { immediate: true, flush: 'sync' },
)

watch(
  () => [props.thread.ctx.value, shouldHideHostOverlay.value] as const,
  ([ctx, hide]) => {
    overlayNegotiator.sync(ctx, hide, 'hidden')
  },
  { immediate: true, flush: 'sync' },
)

onMounted(() => {
  if (typeof MutationObserver !== 'undefined' && typeof document !== 'undefined') {
    themeObserver = new MutationObserver(() => {
      observedTheme.value = detectTheme()
    })
    themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })
  }
  if (props.thread.messages.value.length > 0) {
    void nextTick(scrollToBottom)
  }
})

onBeforeUnmount(() => {
  themeObserver?.disconnect()
  themeObserver = null
  fullBleedNegotiator.release()
  overlayNegotiator.release()
})
</script>

<template>
  <div
    class="k-ai-thread"
    :class="{
      'k-ai-thread--framed': isFramed,
      'k-ai-thread--full-bleed': fullBleed,
      'k-ai-thread--overlay-hidden': overlayHiddenByHost,
      'k-ai-thread--empty': isEmpty,
    }"
  >
    <header v-if="slots.header" class="k-ai-thread__header">
      <slot name="header" :thread="thread" :busy="thread.busy.value" :streaming="isStreaming" />
    </header>
    <div ref="scrollEl" class="k-ai-thread__scroll" @scroll="onScroll">
      <AITranscript>
        <div
          v-if="isEmpty"
          class="k-ai-thread__empty-wrap"
        >
          <slot name="empty" :send="sendFromSlot" :busy="thread.busy.value" :disabled="composerDisabled">
            <section class="k-ai-thread__empty">
              <h2 class="k-ai-thread__empty-title">{{ emptyTitle }}</h2>
              <p v-if="emptyDescription" class="k-ai-thread__empty-desc">{{ emptyDescription }}</p>
            </section>
          </slot>
        </div>

        <template v-for="(message, index) in thread.messages.value" :key="message.id">
          <slot
            name="turn"
            :message="message"
            :index="index"
            :thread="thread"
            :citation-index="thread.citationIndex.value"
          >
            <AIConversationTurn
              v-if="message.role === 'user'"
              role="user"
              :turn-id="message.id"
              bubble
              :self="isOwnMessageAuthor(message.actorID, currentUserWithRbac, { visibility: activeSessionVisibility, optimistic: message.optimistic })"
              :copy-text="message.content"
            >
              <slot name="user-message" :message="message" :index="index">
                <div v-if="message.questionPrompt" class="k-ai-thread__question-prompt">
                  {{ message.questionPrompt }}
                </div>
                <div class="k-ai-thread__user-text">{{ message.content }}</div>
              </slot>
            </AIConversationTurn>

            <AIConversationTurn
              v-else-if="hasAssistantContent(message)"
              role="assistant"
              :turn-id="message.id"
              :copy-text="stripResourceCitations(message.content)"
            >
              <template v-if="message.streaming || (showActivity && message.tools.length)" #progress>
                <div v-if="showActivity && slots['tool-call'] && message.tools.length" class="k-ai-thread__tool-slot-list">
                  <template v-for="tool in message.tools" :key="tool.id">
                    <slot
                      name="tool-call"
                      :tool="tool"
                      :message="message"
                      :row="toolCallToActivityRow(tool)"
                    />
                  </template>
                </div>
                <AITurnProgress
                  v-else
                  :turn-id="message.id"
                  :status="progressStatusFor(message)"
                  :duration="progressDurationFor(message)"
                  :label="progressLabelFor(message)"
                  :focus="progressFocusFor(message)"
                  :status-announcement="progressAnnouncementFor(message)"
                  :has-details="showActivity ? message.tools.length > 0 : false"
                  :expanded="showActivity && isProgressExpanded(message)"
                  @toggle="toggleProgress(message.id, $event)"
                >
                  <template v-if="showActivity && message.tools.length" #details>
                    <AITranscriptActivity
                      flat
                      :panel-id="`k-ai-thread-${message.id}`"
                      :rows="activityRowsFor(message.tools)"
                      :expanded-row-keys="expandedToolKeys[message.id] ?? []"
                      @toggle-row="toggleToolRow(message.id, $event)"
                    >
                      <template #details="{ row }">
                        <template v-for="tool in [toolByID(message.tools, row.id)]" :key="row.id">
                          <slot
                            v-if="tool"
                            name="tool-details"
                            :tool="tool"
                            :row="row"
                            :message="message"
                          >
                            <AIExecutionDetails :execution="toolCallToExecutionView(tool)" variant="activity" />
                          </slot>
                        </template>
                      </template>
                    </AITranscriptActivity>
                  </template>
                </AITurnProgress>
              </template>

              <template #output>
                <slot
                  name="assistant-message"
                  :message="message"
                  :citation-index="thread.citationIndex.value"
                  :ctx="thread.ctx.value"
                  :return-to="thread.returnTo.value"
                >
                  <AgentMarkdown
                    v-if="message.content"
                    :content="message.content"
                    :citation-index="thread.citationIndex.value"
                    :ctx="thread.ctx.value"
                    :return-to="thread.returnTo.value"
                    :show-references="false"
                    :load-attachment-by-id="loadAttachmentByID"
                    @navigate="(refObj, ev) => emit('navigate', refObj, ev)"
                  />
                </slot>

                <div
                  v-if="message.supersededQuestions?.length"
                  class="k-ai-superseded-question"
                  data-testid="superseded-question"
                >
                  <div class="k-ai-superseded-question__label">
                    <CircleHelp :size="13" :stroke-width="1.75" aria-hidden="true" />
                    <span>Asked earlier · replied in chat</span>
                  </div>
                  <ul v-if="message.supersededQuestions.length > 1" class="k-ai-superseded-question__list">
                    <li v-for="(q, idx) in message.supersededQuestions" :key="idx">{{ q }}</li>
                  </ul>
                  <p v-else class="k-ai-superseded-question__prompt">{{ message.supersededQuestions[0] }}</p>
                </div>

                <template v-for="tool in uiToolsFor(message)" :key="`ui:${tool.ui!.itemID}:${tool.ui!.seq}`">
                  <slot name="tool-ui" :ui="tool.ui!" :tool="tool" :message="message">
                    <AgentGenerativeUIView :ui="tool.ui!" :theme="resolvedTheme" mode="inline" />
                  </slot>
                </template>

                <div v-if="message.error" class="k-ai-thread__turn-error" role="alert">
                  {{ message.error }}
                </div>
              </template>

              <template v-if="message.approval" #interrupt>
                <slot
                  name="request"
                  :approval="message.approval"
                  :busy="thread.responding.value"
                  :approve="onApprove"
                  :deny="onDeny"
                  :answer="onAnswer"
                >
                  <AgentRequestCard
                    :approval="message.approval"
                    :busy="thread.responding.value"
                    @approve="onApprove"
                    @deny="onDeny"
                    @answer="onAnswer"
                  />
                </slot>
              </template>

              <template v-if="(showReferences && refsFor(message).length) || slots['message-actions']" #after>
                <AIResourceReferences
                  v-if="showReferences && refsFor(message).length"
                  :references="refsFor(message)"
                  @navigate="onCitationNavigate"
                />
                <div v-if="slots['message-actions']" class="k-ai-thread__message-actions">
                  <slot
                    name="message-actions"
                    :message="message"
                    :references="refsFor(message)"
                    :citation-index="thread.citationIndex.value"
                  />
                </div>
              </template>
            </AIConversationTurn>
          </slot>
        </template>
      </AITranscript>
    </div>

    <div v-if="thread.error.value" class="k-ai-thread__notice" role="alert">
      <span>{{ thread.error.value }}</span>
    </div>

    <footer v-if="showComposer" class="k-ai-thread__footer">
      <div class="k-ai-thread__composer-inner">
        <slot name="composer-before" :draft="draft" :send="sendFromSlot" :busy="thread.busy.value" :disabled="composerDisabled" />
        <slot
          name="composer"
          :draft="draft"
          :set-draft="setDraft"
          :send="sendFromSlot"
          :steer="thread.steer"
          :interrupt="thread.interrupt"
          :busy="thread.busy.value"
          :streaming="isStreaming && !waitingOnInteractiveQuestion"
          :disabled="composerDisabled"
          :placeholder="effectivePlaceholder"
        >
          <AIComposer :disabled="composerDisabled">
            <template #editor>
              <textarea
                v-model="draft"
                :placeholder="effectivePlaceholder"
                :disabled="composerDisabled"
                rows="2"
                aria-label="Message"
                @keydown="onTextareaKeydown"
              />
            </template>
            <template #primary>
              <div class="k-ai-thread__composer-controls">
                <AIPrimaryAction
                  v-if="isStreaming"
                  :state="isStopping ? 'stopping' : 'stop'"
                  :disabled="isStopping"
                  :title="isStopping ? 'Stopping response…' : 'Stop response'"
                  :aria-label="isStopping ? 'Stopping response' : 'Stop response'"
                  @click="!isStopping && thread.interrupt()"
                />
                <AIPrimaryAction
                  v-if="!isStreaming || draft.trim()"
                  state="send"
                  :disabled="!canSubmit"
                  :title="isStreaming ? 'Send while working' : 'Send message'"
                  aria-label="Send message"
                  @click="submitDraft"
                />
              </div>
            </template>
            <template v-if="slots['composer-actions']" #footer>
              <div class="k-ai-thread__composer-footer">
                <slot
                  name="composer-actions"
                  :draft="draft"
                  :busy="thread.busy.value"
                  :streaming="isStreaming"
                />
              </div>
            </template>
          </AIComposer>
        </slot>
      </div>
    </footer>
  </div>
</template>
