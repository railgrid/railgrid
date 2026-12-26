<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AgentRequestCard renders default interactive UI for pending assistant engine
  approval and input (ask-user / multi-question) requests, wired to respond().
-->
<script setup lang="ts">
import { computed, nextTick, ref, useId, watch } from 'vue'
import { ChevronLeft, ChevronRight, CircleHelp, CornerDownLeft, LoaderCircle, Pencil, ShieldCheck } from 'lucide-vue-next'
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
const hasOtherInvalidReply = computed(() => firstInvalidReply.value !== -1 && firstInvalidReply.value !== activeIndex.value)
const singleQuestion = computed(() => questionPresentation(props.approval.question))
const activePrompt = computed(() => (questions.value?.length ? activeQuestion.value?.prompt : undefined) ?? singleQuestion.value.prompt)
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

function focusCustomInput(event: MouseEvent): void {
  const target = event.target as HTMLElement | null
  if (target?.tagName === 'INPUT' || target?.closest('button')) return
  const container = event.currentTarget as HTMLElement | null
  container?.querySelector<HTMLInputElement>('input[type="text"]')?.focus()
}

function handleFormKeydown(
  event: KeyboardEvent,
  optionsCount: number,
  selectByIndex: (index: number) => void,
  onEnter: () => void,
): void {
  if (controlsDisabled.value) return
  if (event.metaKey || event.ctrlKey || event.altKey) return
  const target = event.target as HTMLElement | null
  const isTextInput = (target?.tagName === 'INPUT' && (target as HTMLInputElement).type === 'text')
    || target?.tagName === 'TEXTAREA'
    || target?.isContentEditable
  if (isTextInput) return
  if (event.key === 'Enter' && target?.tagName === 'INPUT' && (target as HTMLInputElement).type === 'radio') {
    event.preventDefault()
    onEnter()
    return
  }
  if (!/^[1-9]$/.test(event.key) || optionsCount < 1) return
  const num = Number(event.key)
  const form = event.currentTarget as HTMLElement | null
  if (num >= 1 && num <= optionsCount) {
    event.preventDefault()
    selectByIndex(num - 1)
    form?.querySelectorAll<HTMLInputElement>('input[type="radio"]')[num - 1]?.focus()
  } else if (num === optionsCount + 1) {
    event.preventDefault()
    form?.querySelector<HTMLInputElement>('input[type="text"]')?.focus()
  }
}

function handleMultiKeydown(event: KeyboardEvent): void {
  const options = activeQuestion.value?.options ?? []
  handleFormKeydown(
    event,
    options.length,
    index => {
      const option = options[index]
      if (option && activeQuestion.value) setReply(activeQuestion.value.id, option.label)
    },
    advanceGroup,
  )
}

function handleSingleKeydown(event: KeyboardEvent): void {
  const options = singleQuestion.value.options
  handleFormKeydown(
    event,
    options.length,
    index => {
      const option = options[index]
      if (option) selectSingleChoice(option.label)
    },
    submitSingle,
  )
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
    class="k-ai-request-card k-ai-request-card--question"
    :aria-labelledby="`${id}-question-heading`"
    :aria-busy="busy || undefined"
  >
    <div class="k-ai-request-card__heading">
      <span :id="`${id}-question-heading`" class="k-ai-request-card__heading-title">
        <CircleHelp :size="15" :stroke-width="1.75" class="k-ai-request-card__icon" aria-hidden="true" />
        <span
          ref="questionHeading"
          :id="questions?.length ? undefined : `${id}-single-prompt`"
          class="k-ai-request-card__prompt"
          role="heading"
          aria-level="3"
          tabindex="-1"
        >{{ activePrompt }}</span>
      </span>
      <div
        v-if="questions && questions.length > 1 && !approval.resolved"
        class="k-ai-request-card__nav"
        role="group"
        aria-label="Question navigation"
      >
        <button
          type="button"
          class="k-btn k-btn--text k-ai-request-card__nav-btn"
          aria-label="Previous question"
          :disabled="activeIndex === 0 || controlsDisabled"
          @click="goToQuestion(activeIndex - 1)"
        >
          <ChevronLeft :size="14" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <span aria-live="polite">{{ activeIndex + 1 }} of {{ questions.length }}</span>
        <button
          type="button"
          class="k-btn k-btn--text k-ai-request-card__nav-btn"
          aria-label="Next question"
          :disabled="lastQuestion || controlsDisabled"
          @click="goToQuestion(activeIndex + 1)"
        >
          <ChevronRight :size="14" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </div>
    </div>

    <template v-if="questions?.length">
      <p v-if="approval.resolved" class="k-ai-request-card__status" role="status">Answers sent.</p>
      <form v-else-if="activeQuestion" class="k-ai-request-card__form" @submit.prevent="advanceGroup" @keydown="handleMultiKeydown">
        <fieldset class="k-ai-request-card__group" :disabled="controlsDisabled">
          <legend class="k-sr-only">{{ activeQuestion.prompt }}</legend>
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
              <span class="k-ai-request-card__choice-text">
                <span class="k-ai-request-card__option-label">{{ option.label }}</span>
                <span
                  v-if="option.description && option.description !== option.label"
                  class="k-ai-request-card__description"
                > — {{ option.description }}</span>
              </span>
            </label>
          </fieldset>
          <p v-if="replyTooLong(activeQuestion.id)" :id="`${id}-reply-error`" class="k-ai-request-card__error" role="alert">
            This reply exceeds the 8,192-byte limit. Shorten it to continue.
          </p>
        </fieldset>

        <div class="k-ai-request-card__footer">
          <div
            class="k-ai-request-card__custom"
            :class="{
              'is-active': Boolean(customDrafts[activeQuestion.id]),
              'k-ai-request-card__custom--plain': !activeQuestion.options?.length,
            }"
            @click="focusCustomInput"
          >
            <span v-if="activeQuestion.options?.length" class="k-ai-request-card__number" aria-hidden="true">{{ activeQuestion.options.length + 1 }}</span>
            <Pencil v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
            <input
              type="text"
              class="k-input k-ai-request-card__input"
              :aria-label="`Your answer to ${activeQuestion.prompt}`"
              :aria-invalid="replyTooLong(activeQuestion.id) || undefined"
              :aria-describedby="replyTooLong(activeQuestion.id) ? `${id}-reply-error` : undefined"
              :value="customDrafts[activeQuestion.id] ?? ''"
              :placeholder="activeQuestion.options?.length ? 'Other (write your answer)' : 'Write your answer…'"
              maxlength="8192"
              :disabled="controlsDisabled"
              @input="setReply(activeQuestion.id, ($event.target as HTMLInputElement).value, true)"
            />
          </div>
          <div class="k-ai-request-card__actions">
            <span v-if="(questions?.length ?? 0) > 1 && replies[activeQuestion.id] === null" class="k-ai-request-card__skipped" role="status">
              Skipped
            </span>
            <button
              type="button"
              class="k-btn k-btn--text k-btn--sm k-ai-request-card__action k-ai-request-card__skip"
              :disabled="controlsDisabled"
              @click="skipCurrentQuestion"
            >
              Skip
            </button>
            <button
              type="submit"
              class="k-btn k-btn--primary k-btn--sm k-ai-request-card__action k-ai-request-card__submit"
              :disabled="!validReply(activeQuestion.id) || controlsDisabled"
            >
              <LoaderCircle v-if="busy" :size="12" class="k-spin" aria-hidden="true" />
              <span>{{ busy ? 'Sending…' : !lastQuestion ? 'Next' : hasOtherInvalidReply ? 'Review replies' : 'Submit' }}</span>
              <CornerDownLeft v-if="!busy && lastQuestion && !hasOtherInvalidReply" :size="12" :stroke-width="2" aria-hidden="true" />
            </button>
          </div>
        </div>
      </form>
    </template>

    <template v-else>
      <p v-if="approval.resolved" class="k-ai-request-card__status" role="status">Answer sent.</p>
      <form v-else class="k-ai-request-card__form" @submit.prevent="submitSingle" @keydown="handleSingleKeydown">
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
            <span class="k-ai-request-card__choice-text">
              <span class="k-ai-request-card__option-label">{{ option.label }}</span>
              <span v-if="option.description !== option.label" class="k-ai-request-card__description"> — {{ option.description }}</span>
            </span>
          </label>
        </fieldset>

        <div class="k-ai-request-card__footer">
          <div
            class="k-ai-request-card__custom"
            :class="{
              'is-active': Boolean(draft),
              'k-ai-request-card__custom--plain': !singleQuestion.options.length,
            }"
            @click="focusCustomInput"
          >
            <span v-if="singleQuestion.options.length" class="k-ai-request-card__number" aria-hidden="true">{{ singleQuestion.options.length + 1 }}</span>
            <Pencil v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
            <input
              v-model="draft"
              type="text"
              class="k-input k-ai-request-card__input"
              aria-label="Your answer"
              :placeholder="singleQuestion.options.length ? 'Other (write your answer)' : 'Write your answer…'"
              maxlength="8192"
              :disabled="controlsDisabled"
              @input="choice = ''"
            />
          </div>
          <div class="k-ai-request-card__actions">
            <button
              type="button"
              class="k-btn k-btn--text k-btn--sm k-ai-request-card__action k-ai-request-card__skip"
              :disabled="controlsDisabled"
              @click="skipSingle"
            >
              Skip
            </button>
            <button
              type="submit"
              class="k-btn k-btn--primary k-btn--sm k-ai-request-card__action k-ai-request-card__submit"
              :disabled="!canSendSingle"
              aria-label="Submit answer"
            >
              <LoaderCircle v-if="busy" :size="12" class="k-spin" aria-hidden="true" />
              <span>{{ busy ? 'Sending…' : 'Submit' }}</span>
              <CornerDownLeft v-if="!busy" :size="12" :stroke-width="2" aria-hidden="true" />
            </button>
          </div>
        </div>
      </form>
    </template>
  </section>
</template>
