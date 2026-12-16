<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { Bot } from 'lucide-vue-next'
import AITranscript from '@portal/agentkit/AITranscript.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import ChatMessageView from '../views/ChatMessage.vue'
import { projectSubagentTranscriptMessages } from '../chat/subagentTranscript'
import {
  fmtDuration,
  type ChatMessage,
  type SubagentCall,
  type SubagentTurn,
} from '../types'

const props = withDefaults(defineProps<{
  subagent: SubagentCall
  childSubagents?: readonly SubagentCall[]
  allSubagents?: readonly SubagentCall[]
}>(), { childSubagents: () => [], allSubagents: () => [] })

const emit = defineEmits<{ 'open-subagent': [subagentID: string] }>()

const log = ref<HTMLElement | null>(null)
const nearBottom = ref(true)

function onScroll(): void {
  const el = log.value
  if (!el) return
  nearBottom.value = el.scrollHeight - el.scrollTop - el.clientHeight < 48
}

const statusBadge = computed<{ label: string; tone: 'success' | 'danger' | 'warning' | 'muted' | null }>(() => {
  switch (props.subagent.status) {
    case 'running': return { label: 'Running', tone: null }
    case 'completed': return { label: 'Completed', tone: 'success' }
    case 'failed': return { label: 'Failed', tone: 'danger' }
    case 'cancelled': return { label: 'Stopped', tone: 'muted' }
  }
})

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

const transcriptMessages = computed<ChatMessage[]>(() =>
  projectSubagentTranscriptMessages(turns.value, props.childSubagents),
)

const showInferredNote = computed(() => {
  const last = turns.value[turns.value.length - 1]
  return Boolean(last && last.status === 'completed' && last.inferred && last.steps.length === 0 && !last.final)
})

const subagentTargets = computed(() => props.allSubagents.length ? props.allSubagents : [props.subagent, ...props.childSubagents])

watch(
  () => `${props.subagent.id}:${props.subagent.steps.length}:${props.subagent.status}:${props.subagent.final ?? ''}`,
  () => {
    if (!nearBottom.value) return
    void nextTick(() => {
      const el = log.value
      if (el) el.scrollTop = el.scrollHeight
    })
  },
)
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
