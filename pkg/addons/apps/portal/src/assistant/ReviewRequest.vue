<script setup lang="ts">
// The approval or question a turn waits on, docked above the composer:
// App Studio's ReviewRequest on AgentKit's AIInterrupt. The request is the
// engine's (an approval's call, an ask_user question) rather than v1's
// interrupt envelope; the presentation is v1's.
import { computed, ref, watch } from 'vue'
import { Check, Loader2, Send, X } from 'lucide-vue-next'
import AIInterrupt from '@portal/agentkit/AIInterrupt.vue'
import AssistantExecDetails from './AssistantExecDetails.vue'
import { toolLabel } from './reducer'
import type { FollowUpQuestion, PendingRequest } from './types'

const props = defineProps<{
  request: PendingRequest
  answers?: Record<string, string>
  busy?: boolean | 'allow' | 'deny'
  error?: string
}>()

const emit = defineEmits<{
  answer: [request: PendingRequest, questionID: string, value: string]
  submit: [request: PendingRequest]
  decide: [request: PendingRequest, decision: 'allow' | 'deny']
}>()

const followUp = computed(() => props.request.kind === 'follow_up')
const execInvalid = computed(() => !followUp.value && Boolean(props.request.execDisclosureInvalid))
const questions = computed(() => props.request.questions ?? [])
// A follow-up with one free-text question asks it as the card's own text.
const singleQuestion = computed(() => followUp.value && questions.value.length === 1 && !questions.value[0].options?.length ? questions.value[0] : undefined)
const description = computed(() => singleQuestion.value?.question || props.request.description)
const customAnswers = ref(new Set<string>())
watch(() => props.request.requestID, () => { customAnswers.value = new Set() })

function isSelected(question: FollowUpQuestion, label: string): boolean {
  return !customAnswers.value.has(question.id) && props.answers?.[question.id] === label
}
function otherAnswer(question: FollowUpQuestion): string {
  const answer = props.answers?.[question.id] || ''
  return !customAnswers.value.has(question.id) && question.options?.some(option => option.label === answer) ? '' : answer
}
function chooseOption(questionID: string, value: string): void {
  const next = new Set(customAnswers.value)
  next.delete(questionID)
  customAnswers.value = next
  emit('answer', props.request, questionID, value)
}
function updateOther(questionID: string, event: Event): void {
  customAnswers.value = new Set(customAnswers.value).add(questionID)
  emit('answer', props.request, questionID, (event.target as HTMLInputElement).value)
}
const answered = computed(() => questions.value.every(question => (props.answers?.[question.id] ?? '').trim()))
function submit(): void {
  if (!props.busy && answered.value) emit('submit', props.request)
}
function decide(decision: 'allow' | 'deny'): void {
  if (props.busy) return
  if (decision === 'allow' && execInvalid.value) return
  emit('decide', props.request, decision)
}
</script>

<template>
  <AIInterrupt
    :kind="followUp ? 'follow-up' : 'approval'"
    :busy="Boolean(busy)"
    :title="request.title"
    :description="description"
    :error="error || ''"
    :aria-label="request.title"
  >
    <div v-if="followUp && questions.length" class="grid gap-3">
      <fieldset
        v-for="question in questions"
        :key="question.id"
        class="min-w-0 border-0 p-0"
        :class="singleQuestion ? '' : 'border-t border-border-subtle pt-3'"
      >
        <legend class="sr-only">{{ question.question }}</legend>
        <template v-if="!singleQuestion">
          <div v-if="question.header" class="text-[10px] font-semibold uppercase tracking-wide text-text-muted">{{ question.header }}</div>
          <div aria-hidden="true" class="mt-1 text-[12px] font-medium leading-5 text-text-primary">{{ question.question }}</div>
        </template>
        <div v-if="question.options?.length" class="mt-2 grid gap-2">
          <button
            v-for="option in question.options"
            :key="option.label"
            type="button"
            class="app-studio-touch-target rounded-md border px-3 py-2 text-left transition"
            :aria-pressed="isSelected(question, option.label)"
            :class="isSelected(question, option.label) ? 'border-accent bg-accent-subtle' : 'border-border-subtle bg-surface-raised hover:border-accent/40 hover:bg-surface-hover'"
            :disabled="Boolean(busy)"
            @click="chooseOption(question.id, option.label)"
          >
            <div class="text-[12px] font-medium text-text-primary">{{ option.label }}</div>
            <div v-if="option.description" class="mt-0.5 text-[11px] leading-4 text-text-secondary">{{ option.description }}</div>
          </button>
        </div>
        <input
          v-if="question.isOther !== false"
          class="app-studio-touch-target k-input mt-2 w-full"
          :aria-label="singleQuestion ? question.question : `${question.question} Other answer`"
          :placeholder="question.options?.length ? 'Other...' : 'Your answer'"
          :value="otherAnswer(question)"
          :disabled="Boolean(busy)"
          @input="updateOther(question.id, $event)"
          @keydown.enter.prevent="submit"
        />
      </fieldset>
    </div>
    <AssistantExecDetails v-else-if="!followUp && request.exec" :exec="request.exec" variant="approval" />
    <div v-else-if="execInvalid" class="rounded-md border border-danger/30 bg-danger-subtle px-2.5 py-2 text-[12px] text-danger" role="alert">
      Command details are missing or invalid. Deny this request and ask the assistant to try again.
    </div>
    <div v-else-if="!followUp && request.tool" class="flex min-w-0 items-center gap-2 text-[12px] text-text-secondary">
      <span class="font-medium text-text-primary">{{ toolLabel(request.tool) }}</span>
      <span v-if="request.target" class="min-w-0 truncate font-mono text-[11px] text-text-muted" :title="request.target">{{ request.target }}</span>
    </div>
    <template #actions>
      <button
        v-if="followUp"
        type="button"
        class="k-btn k-btn--primary"
        :disabled="!answered"
        :aria-disabled="Boolean(busy) || undefined"
        :aria-busy="Boolean(busy) || undefined"
        @click="submit"
      >
        <Loader2 v-if="busy" class="h-3.5 w-3.5 animate-spin" :stroke-width="1.75" aria-hidden="true" />
        <Send v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        Continue
      </button>
      <template v-else>
        <button
          type="button"
          class="k-btn k-btn--primary"
          :disabled="busy === 'deny' || execInvalid"
          :aria-disabled="(busy === true || busy === 'allow' || execInvalid) || undefined"
          :aria-busy="(busy === true || busy === 'allow') || undefined"
          :title="execInvalid ? 'Command details are missing or invalid' : 'Allow'"
          @click="decide('allow')"
        >
          <Loader2 v-if="busy === 'allow'" class="h-3.5 w-3.5 animate-spin" :stroke-width="1.75" aria-hidden="true" />
          <Check v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
          Allow
        </button>
        <button
          type="button"
          class="k-btn k-btn--ghost"
          :disabled="busy === 'allow'"
          :aria-disabled="(busy === true || busy === 'deny') || undefined"
          :aria-busy="(busy === true || busy === 'deny') || undefined"
          @click="decide('deny')"
        >
          <Loader2 v-if="busy === 'deny'" class="h-3.5 w-3.5 animate-spin" :stroke-width="1.75" aria-hidden="true" />
          <X v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
          Deny
        </button>
      </template>
    </template>
  </AIInterrupt>
</template>
