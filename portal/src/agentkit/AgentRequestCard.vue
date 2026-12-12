<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AgentRequestCard renders default interactive UI for pending assistant engine
  approval and input (ask-user / multi-question) requests, wired to respond().
-->
<script setup lang="ts">
import { computed, nextTick, ref, useId, watch } from 'vue'
import { ChevronLeft, ChevronRight, CircleHelp, LoaderCircle, Pencil, ShieldCheck } from 'lucide-vue-next'
import { ensureAgentUIStyles } from './styles'
import { APPROVAL_DISCLOSURE_ERROR, approvalDisclosure } from './thread/approval'
import { questionPresentation, skippedQuestionResponse } from './thread/question'
import type { PendingApproval, QuestionAnswers, QuestionReply } from './thread/types'

const props = withDefaults(defineProps<{
  approval: PendingApproval
  busy?: boolean
  disabled?: boolean
}>(), {
  busy: false,
  disabled: false,
})

const emit = defineEmits<{
  approve: [inboxID: string]
  deny: [inboxID: string]
  answer: [inboxID: string, reply: QuestionReply]
}>()

ensureAgentUIStyles()

const id = useId()
const isQuestion = computed(() => props.approval.kind === 'question')
const controlsDisabled = computed(() => props.disabled || props.busy || Boolean(props.approval.resolved))

// ---- Tool approval state ----
const disclosure = computed(() => approvalDisclosure(props.approval.tool, props.approval.args))
const requestArgs = computed<Record<string, unknown>>(() =>
  disclosure.value.valid ? JSON.parse(props.approval.args) as Record<string, unknown> : {},
)
const commandPreview = computed(() => {
  const value = requestArgs.value.command
  if (typeof value === 'string') return value
  if (Array.isArray(value) && value.length && value.every(arg => typeof arg === 'string')) {
    return value.map(arg => JSON.stringify(arg)).join(' ')
  }
  return ''
})
const directory = computed(() => typeof requestArgs.value.cwd === 'string' ? requestArgs.value.cwd : '')
const reason = computed(() => typeof requestArgs.value.reason === 'string' ? requestArgs.value.reason : '')

function decideApproval(decision: 'approve' | 'deny'): void {
  if (controlsDisabled.value) return
  if (decision === 'approve') {
    if (!disclosure.value.valid) return
    emit('approve', props.approval.inboxID)
  } else {
    emit('deny', props.approval.inboxID)
  }
}

// ---- Question / multi-question state ----
const answerByteLimit = 8192
const utf8 = new TextEncoder()
const draft = ref('')
const choice = ref('')
const replies = ref<QuestionAnswers>({})
const customDrafts = ref<Record<string, string>>({})
const activeIndex = ref(0)
const questionHeading = ref<HTMLElement | null>(null)

const questions = computed(() => props.approval.questions)
const activeQuestion = computed(() => questions.value?.[activeIndex.value])
const lastQuestion = computed(() => activeIndex.value === (questions.value?.length ?? 0) - 1)
const firstInvalidReply = computed(() => questions.value?.findIndex(entry => !validReply(entry.id)) ?? -1)
const singleQuestion = computed(() => questionPresentation(props.approval.question))
const singleResponse = computed(() => choice.value || draft.value.trim())
const canSendSingle = computed(() => Boolean(singleResponse.value) && !controlsDisabled.value)

watch(() => props.approval.inboxID, () => {
  draft.value = ''
  choice.value = ''
  replies.value = {}
  customDrafts.value = {}
  activeIndex.value = 0
})

function replyTooLong(questionID: string): boolean {
  const reply = replies.value[questionID]
  return typeof reply === 'string' && utf8.encode(reply.trim()).length > answerByteLimit
}

function validReply(questionID: string): boolean {
  const reply = replies.value[questionID]
  return reply === null || (typeof reply === 'string' && Boolean(reply.trim()) && !replyTooLong(questionID))
}

function goToQuestion(index: number): void {
  if (!questions.value?.[index] || index === activeIndex.value) return
  activeIndex.value = index
  void nextTick(() => questionHeading.value?.focus())
}

function setReply(questionID: string, value: string | null, custom = false): void {
  customDrafts.value = { ...customDrafts.value, [questionID]: custom ? (value ?? '') : '' }
  replies.value = { ...replies.value, [questionID]: value }
}

function advanceGroup(): void {
  const entry = activeQuestion.value
  if (!entry || !validReply(entry.id) || controlsDisabled.value) return
  if (!lastQuestion.value) {
    goToQuestion(activeIndex.value + 1)
  } else if (firstInvalidReply.value !== -1) {
    goToQuestion(firstInvalidReply.value)
  } else {
    emit('answer', props.approval.inboxID, { ...replies.value })
  }
}

function skipCurrentQuestion(): void {
  const entry = activeQuestion.value
  if (!entry || controlsDisabled.value) return
  setReply(entry.id, null)
  if ((questions.value?.length ?? 0) === 1) {
    emit('answer', props.approval.inboxID, { ...replies.value })
    return
  }
  if (!lastQuestion.value) goToQuestion(activeIndex.value + 1)
}

function selectSingleChoice(label: string): void {
  choice.value = label
  draft.value = ''
}

function submitSingle(): void {
  if (!canSendSingle.value) return
  emit('answer', props.approval.inboxID, singleResponse.value)
}

function skipSingle(): void {
  if (controlsDisabled.value) return
  emit('answer', props.approval.inboxID, skippedQuestionResponse)
}
</script>

<template>
  <section
    v-if="!isQuestion"
    class="k-ai-request-card"
    :aria-labelledby="`${id}-approval-heading`"
    :aria-busy="busy || undefined"
  >
    <div :id="`${id}-approval-heading`" class="k-ai-request-card__heading">
      <ShieldCheck :size="16" :stroke-width="1.75" aria-hidden="true" />
      <span>Permission required</span>
      <span v-if="!approval.resolved" class="k-ai-request-card__muted">· Waiting for your approval</span>
    </div>
    <h3 class="k-ai-request-card__prompt">Allow this action?</h3>

    <div v-if="commandPreview" class="k-ai-request-card__detail-group">
      <span class="k-ai-request-card__label">{{ disclosure.tool || 'command' }} · Command</span>
      <pre class="k-ai-request-card__code">{{ commandPreview }}</pre>
      <p v-if="directory" class="k-ai-request-card__meta">Directory: <code>{{ directory }}</code></p>
      <p v-if="reason" class="k-ai-request-card__meta">{{ reason }}</p>
      <details v-if="disclosure.argsAvailable" class="k-ai-request-card__details">
        <summary>Full request</summary>
        <pre class="k-ai-request-card__code">{{ disclosure.formattedArgs }}</pre>
      </details>
    </div>

    <div v-else class="k-ai-request-card__detail-group">
      <span class="k-ai-request-card__label">{{ disclosure.tool || 'tool unavailable' }}</span>
      <pre v-if="disclosure.argsAvailable" class="k-ai-request-card__code">{{ disclosure.formattedArgs }}</pre>
    </div>

    <p v-if="!disclosure.valid" class="k-ai-request-card__error" role="alert">
      {{ APPROVAL_DISCLOSURE_ERROR }}
    </p>

    <p v-if="approval.resolved" class="k-ai-request-card__status" role="status">
      {{ approval.resolved === 'approve' ? 'Approved — resuming run.' : 'Denied.' }}
    </p>
    <div v-else class="k-ai-request-card__actions" role="group" aria-label="Permission decision">
      <button
        type="button"
        class="k-btn k-btn--ghost"
        :disabled="controlsDisabled"
        @click="decideApproval('deny')"
      >
        Deny
      </button>
      <button
        type="button"
        class="k-btn k-btn--primary"
        :disabled="controlsDisabled || !disclosure.valid"
        @click="decideApproval('approve')"
      >
        <LoaderCircle v-if="busy" :size="14" class="k-spin" aria-hidden="true" />
        {{ busy ? 'Sending…' : 'Approve' }}
      </button>
    </div>
  </section>

  <section
    v-else
    class="k-ai-request-card"
    :aria-labelledby="`${id}-question-heading`"
    :aria-busy="busy || undefined"
  >
    <div class="k-ai-request-card__heading">
      <span :id="`${id}-question-heading`" class="k-ai-request-card__heading-title">
        <CircleHelp :size="16" :stroke-width="1.75" aria-hidden="true" />
        <span>Question</span>
        <span v-if="!approval.resolved" class="k-ai-request-card__muted">
          · {{ questions && questions.length > 1 ? 'Waiting for your answers' : 'Waiting for your answer' }}
        </span>
      </span>
      <div
        v-if="questions && questions.length > 1 && !approval.resolved"
        class="k-ai-request-card__nav"
        role="group"
        aria-label="Question navigation"
      >
        <button
          type="button"
          class="k-btn k-btn--ghost"
          aria-label="Previous question"
          :disabled="activeIndex === 0 || controlsDisabled"
          @click="goToQuestion(activeIndex - 1)"
        >
          <ChevronLeft :size="14" aria-hidden="true" />
        </button>
        <span aria-live="polite">{{ activeIndex + 1 }} of {{ questions.length }}</span>
        <button
          type="button"
          class="k-btn k-btn--ghost"
          aria-label="Next question"
          :disabled="lastQuestion || controlsDisabled"
          @click="goToQuestion(activeIndex + 1)"
        >
          <ChevronRight :size="14" aria-hidden="true" />
        </button>
      </div>
    </div>

    <template v-if="questions?.length">
      <p v-if="approval.resolved" class="k-ai-request-card__status" role="status">Answers sent.</p>
      <form v-else-if="activeQuestion" class="k-ai-request-card__form" @submit.prevent="advanceGroup">
        <fieldset class="k-ai-request-card__group" :disabled="controlsDisabled">
          <legend ref="questionHeading" class="k-ai-request-card__prompt" tabindex="-1">
            {{ activeQuestion.prompt }}
          </legend>
          <fieldset v-if="activeQuestion.options?.length" class="k-ai-request-card__choices" :disabled="controlsDisabled">
            <label
              v-for="(option, index) in activeQuestion.options"
              :key="option.label"
              class="k-ai-request-card__choice"
              :class="{ 'is-selected': !customDrafts[activeQuestion.id] && replies[activeQuestion.id] === option.label }"
            >
              <input
                type="radio"
                class="k-ai-request-card__radio"
                :name="`${id}-${activeIndex}`"
                :checked="!customDrafts[activeQuestion.id] && replies[activeQuestion.id] === option.label"
                @change="setReply(activeQuestion.id, option.label)"
              />
              <span class="k-ai-request-card__number" aria-hidden="true">{{ index + 1 }}</span>
              <span>
                <strong>{{ option.label }}</strong>
                <span
                  v-if="option.description && option.description !== option.label"
                  class="k-ai-request-card__description"
                > — {{ option.description }}</span>
              </span>
            </label>
          </fieldset>
          <p v-if="(questions?.length ?? 0) > 1 && replies[activeQuestion.id] === null" class="k-ai-request-card__skipped" role="status">
            Skipped
          </p>
          <p v-if="replyTooLong(activeQuestion.id)" :id="`${id}-reply-error`" class="k-ai-request-card__error" role="alert">
            This reply exceeds the 8,192-byte limit. Shorten it to continue.
          </p>
        </fieldset>

        <div class="k-ai-request-card__footer">
          <div class="k-ai-request-card__custom">
            <Pencil :size="15" :stroke-width="1.75" aria-hidden="true" />
            <input
              type="text"
              class="k-input"
              :aria-label="`Your answer to ${activeQuestion.prompt}`"
              :aria-invalid="replyTooLong(activeQuestion.id) || undefined"
              :aria-describedby="replyTooLong(activeQuestion.id) ? `${id}-reply-error` : undefined"
              :value="customDrafts[activeQuestion.id] ?? ''"
              :placeholder="activeQuestion.options?.length ? 'Or write your own response…' : 'Write your answer…'"
              maxlength="8192"
              :disabled="controlsDisabled"
              @input="setReply(activeQuestion.id, ($event.target as HTMLInputElement).value, true)"
            />
          </div>
          <div class="k-ai-request-card__actions">
            <button
              type="button"
              class="k-btn k-btn--ghost"
              :disabled="controlsDisabled"
              @click="skipCurrentQuestion"
            >
              Skip
            </button>
            <button
              type="submit"
              class="k-btn k-btn--primary"
              :disabled="!validReply(activeQuestion.id) || controlsDisabled"
            >
              <LoaderCircle v-if="busy" :size="14" class="k-spin" aria-hidden="true" />
              {{ busy ? 'Sending…' : !lastQuestion ? 'Next' : firstInvalidReply !== -1 ? 'Review replies' : 'Send' }}
            </button>
          </div>
        </div>
      </form>
    </template>

    <template v-else>
      <h3 :id="`${id}-single-prompt`" class="k-ai-request-card__prompt">{{ singleQuestion.prompt }}</h3>
      <p v-if="approval.resolved" class="k-ai-request-card__status" role="status">Answer sent.</p>
      <form v-else class="k-ai-request-card__form" @submit.prevent="submitSingle">
        <fieldset v-if="singleQuestion.options.length" class="k-ai-request-card__choices" :aria-labelledby="`${id}-single-prompt`" :disabled="controlsDisabled">
          <label
            v-for="(option, index) in singleQuestion.options"
            :key="option.label"
            class="k-ai-request-card__choice"
            :class="{ 'is-selected': choice === option.label }"
          >
            <input
              type="radio"
              class="k-ai-request-card__radio"
              :name="`${id}-choice`"
              :checked="choice === option.label"
              :value="option.label"
              @change="selectSingleChoice(option.label)"
            />
            <span class="k-ai-request-card__number" aria-hidden="true">{{ index + 1 }}</span>
            <span>
              <strong>{{ option.label }}</strong>
              <span v-if="option.description !== option.label" class="k-ai-request-card__description"> — {{ option.description }}</span>
            </span>
          </label>
        </fieldset>

        <div class="k-ai-request-card__footer">
          <div class="k-ai-request-card__custom">
            <Pencil :size="15" :stroke-width="1.75" aria-hidden="true" />
            <input
              v-model="draft"
              type="text"
              class="k-input"
              aria-label="Your answer"
              :placeholder="singleQuestion.options.length ? 'Or write your own response…' : 'Write your answer…'"
              maxlength="8192"
              :disabled="controlsDisabled"
              @input="choice = ''"
            />
          </div>
          <div class="k-ai-request-card__actions">
            <button
              type="button"
              class="k-btn k-btn--ghost"
              :disabled="controlsDisabled"
              @click="skipSingle"
            >
              Skip
            </button>
            <button
              type="submit"
              class="k-btn k-btn--primary"
              :disabled="!canSendSingle"
            >
              <LoaderCircle v-if="busy" :size="14" class="k-spin" aria-hidden="true" />
              {{ busy ? 'Sending…' : 'Send' }}
            </button>
          </div>
        </div>
      </form>
    </template>
  </section>
</template>
