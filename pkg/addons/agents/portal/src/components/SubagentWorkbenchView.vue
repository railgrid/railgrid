<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Bot } from 'lucide-vue-next'
import AITranscript from '@portal/agentkit/AITranscript.vue'
import type { AITurnProgressStatus } from '@portal/agentkit/conversation'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { createTranscriptScrollController } from '../chat/transcriptScroll'
import ChatMessageView from '../views/ChatMessage.vue'
import {
  fmtDuration,
  type ChatMessage,
  type ChatTraceBlock,
  type SubagentCall,
  type SubagentStatus,
  type SubagentStep,
  type SubagentTurn,
  type ToolCall,
} from '../types'

const props = withDefaults(defineProps<{
  subagent: SubagentCall
  childSubagents?: readonly SubagentCall[]
  allSubagents?: readonly SubagentCall[]
}>(), { childSubagents: () => [], allSubagents: () => [] })

const emit = defineEmits<{ 'open-subagent': [subagentID: string] }>()

const log = ref<HTMLElement | null>(null)
const nearBottom = ref(true)
const transcriptScroll = createTranscriptScrollController({
  atBottom: nearBottom,
  getContainer: () => log.value,
})

function onScroll(event: Event): void {
  transcriptScroll.onScroll(event)
}

const statusBadge = computed<{ label: string; tone: 'success' | 'danger' | 'warning' | 'muted' | null }>(() => {
  switch (props.subagent.status) {
    case 'running': return { label: 'Running', tone: null }
    case 'completed': return { label: 'Completed', tone: 'success' }
    case 'failed': return { label: 'Failed', tone: 'danger' }
    case 'cancelled': return { label: 'Stopped', tone: 'muted' }
  }
})

function progressStatusFor(status: SubagentStatus): AITurnProgressStatus {
  switch (status) {
    case 'running': return 'running'
    case 'failed': return 'failed'
    case 'cancelled': return 'interrupted'
    default: return 'completed'
  }
}

function stepToToolCall(step: SubagentStep, turnRunning: boolean): ToolCall {
  const pending = step.status === 'in_progress' || (!step.status && turnRunning)
  const failed = Boolean(step.failed) || step.status === 'failed' || step.status === 'error'
  return {
    id: step.id,
    name: step.name || 'tool',
    args: step.args,
    result: pending ? undefined : (step.result ?? ''),
    error: failed ? (step.result || true) : undefined,
    exitCode: step.exitCode,
    durationMS: step.durationMS,
    pending,
  }
}

const turns = computed<readonly SubagentTurn[]>(() => {
  if (props.subagent.turns?.length) return props.subagent.turns
  return [{
    itemID: props.subagent.itemID || props.subagent.id,
    seq: props.subagent.seq,
    ...(props.subagent.turnID ? { turnID: props.subagent.turnID } : {}),
    ...(props.subagent.prompt ? { prompt: props.subagent.prompt } : {}),
    status: props.subagent.status,
    steps: props.subagent.steps,
    ...(props.subagent.final !== undefined ? { final: props.subagent.final } : {}),
    ...(props.subagent.error !== undefined ? { error: props.subagent.error } : {}),
    ...(props.subagent.inferred ? { inferred: true } : {}),
    ...(props.subagent.durationMS ? { durationMS: props.subagent.durationMS } : {}),
    ...(props.subagent.createdAt ? { createdAt: props.subagent.createdAt } : {}),
    ...(props.subagent.updatedAt ? { updatedAt: props.subagent.updatedAt } : {}),
  }]
})

const transcriptMessages = computed<ChatMessage[]>(() => {
  const list = turns.value
  const turnIDToIndex = new Map<string, number>()
  list.forEach((turn, idx) => {
    if (turn.turnID) turnIDToIndex.set(turn.turnID, idx)
  })
  const childrenByTurn = list.map(() => [] as SubagentCall[])
  if (list.length > 0) {
    for (const child of props.childSubagents) {
      const targetIdx = child.turnID && turnIDToIndex.has(child.turnID)
        ? turnIDToIndex.get(child.turnID)!
        : list.length - 1
      childrenByTurn[targetIdx].push(child)
    }
  }
  const out: ChatMessage[] = []

  list.forEach((turn, idx) => {
    if (turn.prompt?.trim()) {
      out.push({
        id: `${turn.itemID}-prompt`,
        role: 'user',
        content: turn.prompt,
        createdAt: turn.createdAt,
        turnID: turn.turnID,
        tools: [],
      })
    }

    const trace: ChatTraceBlock[] = []
    const tools: ToolCall[] = []
    const turnRunning = turn.status === 'running'
    const finalTrimmed = turn.final?.trim() ?? ''
    let lastToolIdx = -1
    for (let i = turn.steps.length - 1; i >= 0; i--) {
      if (turn.steps[i].kind === 'tool') {
        lastToolIdx = i
        break
      }
    }

    turn.steps.forEach((step, stepIdx) => {
      if (step.kind === 'reasoning') {
        const text = (step.text ?? '').trim()
        if (!text) return
        trace.push({
          id: step.id,
          kind: 'reasoning',
          content: step.text ?? text,
          createdAt: turn.updatedAt || turn.createdAt,
        })
        return
      }
      if (step.kind === 'message') {
        const text = (step.text ?? '').trim()
        if (!text) return
        if (finalTrimmed && stepIdx > lastToolIdx && text === finalTrimmed) return
        trace.push({
          id: step.id,
          kind: 'commentary',
          content: step.text ?? text,
          createdAt: turn.updatedAt || turn.createdAt,
        })
        return
      }
      const tool = stepToToolCall(step, turnRunning)
      tools.push(tool)
      trace.push({
        id: step.id,
        kind: 'tool',
        tool,
        createdAt: turn.updatedAt || turn.createdAt,
      })
    })

    for (const child of childrenByTurn[idx] ?? []) {
      trace.push({
        id: child.itemID || child.id,
        kind: 'subagent',
        subagent: child,
        createdAt: child.createdAt,
      })
    }

    out.push({
      id: `${turn.itemID}-reply`,
      role: 'assistant',
      content: turn.final ?? '',
      createdAt: turn.updatedAt || turn.createdAt,
      turnID: turn.turnID,
      tools,
      streaming: turnRunning,
      ...(turn.status === 'failed' ? { error: turn.error || 'Subagent execution failed.' } : {}),
      progress: {
        status: progressStatusFor(turn.status),
        startedAt: turn.createdAt,
        ...(turn.durationMS !== undefined && turn.durationMS > 0 ? { durationMS: turn.durationMS } : {}),
        trace,
      },
    })
  })

  return out
})

const showInferredNote = computed(() => {
  const last = turns.value[turns.value.length - 1]
  return Boolean(last && last.status === 'completed' && last.inferred && last.steps.length === 0 && !last.final)
})

const subagentTargets = computed(() => props.allSubagents.length ? props.allSubagents : [props.subagent, ...props.childSubagents])

watch(
  () => `${props.subagent.id}:${props.subagent.steps.length}:${props.subagent.status}:${props.subagent.final ?? ''}`,
  () => {
    transcriptScroll.scrollToBottom()
  },
  { flush: 'post' },
)
onMounted(() => {
  transcriptScroll.attach()
})
onBeforeUnmount(() => {
  transcriptScroll.detach()
})
</script>

<template>
  <div class="agents-subagent-view" data-subagent-workbench-view>
    <header class="agents-subagent-view__head">
      <div class="agents-subagent-view__title-row">
        <Bot :size="16" :stroke-width="1.75" class="agents-subagent-view__icon" aria-hidden="true" />
        <h2 class="agents-subagent-view__title">{{ subagent.role }}</h2>
        <span v-if="subagent.agentType" class="agents-subagent-view__pill">{{ subagent.agentType }}</span>
        <span v-if="subagent.model" class="agents-subagent-view__pill mono">{{ subagent.model }}</span>
      </div>
      <div class="agents-subagent-view__meta-row">
        <StatusBadge :tone="statusBadge.tone" :status="statusBadge.label" />
        <span v-if="subagent.durationMS" class="muted">{{ fmtDuration(subagent.durationMS) }}</span>
      </div>
    </header>

    <div
      ref="log"
      class="agents-log k-ai-transcript-scroll agents-subagent-view__log"
      :class="{ 'is-pinned-bottom': nearBottom }"
      :aria-busy="subagent.status === 'running'"
      role="region"
      aria-label="Subagent conversation transcript"
      tabindex="-1"
      @scroll="onScroll"
    >
      <AITranscript>
        <ChatMessageView
          v-for="message in transcriptMessages"
          :key="message.id"
          :message="message"
          author-label="Parent agent"
          :announce="message.role === 'assistant' && Boolean(message.streaming)"
          :show-run-link="false"
          :subagents="subagentTargets"
          @open-subagent="emit('open-subagent', $event)"
        />
        <p v-if="showInferredNote" class="agents-subagent-view__note">
          Completed with parent turn — this harness did not stream individual subagent steps.
        </p>
      </AITranscript>
    </div>
  </div>
</template>
