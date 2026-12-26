<script setup lang="ts">
import { computed, nextTick, ref, useId, watch } from 'vue'
import { ChevronDown, ChevronLeft, ChevronRight, ChevronUp, CircleHelp, CornerDownLeft, LoaderCircle, Pencil, X } from 'lucide-vue-next'
import type { AgentQuestion, QuestionAnswers, QuestionReply } from '../types'
import { questionPresentation, skippedQuestionResponse } from '../question-presentation'

const props = withDefaults(defineProps<{
  questionId: string
  prompt?: string
  questions?: AgentQuestion[]
  blocking?: boolean
  busy?: boolean
  disabled?: boolean
  collapsible?: boolean
  resolved?: 'answered' | 'dismissed'
}>(), { blocking: true, collapsible: false })
const emit = defineEmits<{ answer: [response: QuestionReply]; 'update:collapsed': [collapsed: boolean] }>()
const id = useId()
const draft = ref('')
const choice = ref('')
const collapsed = ref(false)
const confirmingDismiss = ref(false)
const answerByteLimit = 8192
const utf8 = new TextEncoder()
const replies = ref<QuestionAnswers>({})
const customDrafts = ref<Record<string, string>>({})
const activeIndex = ref(0)
const questionHeading = ref<HTMLElement>()
const activeQuestion = computed(() => props.questions?.[activeIndex.value])
const lastQuestion = computed(() => activeIndex.value === (props.questions?.length ?? 0) - 1)
const firstInvalidReply = computed(() => props.questions?.findIndex(entry => !validReply(entry.id)) ?? -1)
const hasOtherInvalidReply = computed(() => firstInvalidReply.value !== -1 && firstInvalidReply.value !== activeIndex.value)

function replyTooLong(questionID: string): boolean {
  const reply = replies.value[questionID]
  return typeof reply === 'string' && utf8.encode(reply.trim()).length > answerByteLimit
}

function validReply(questionID: string): boolean {
  const reply = replies.value[questionID]
  return reply === null || (typeof reply === 'string' && !!reply.trim() && !replyTooLong(questionID))
}

function goTo(index: number): void {
  if (!props.questions?.[index] || index === activeIndex.value) return
  activeIndex.value = index
  void nextTick(() => questionHeading.value?.focus())
}

function setReply(questionID: string, value: string | null, custom = false): void {
  customDrafts.value = { ...customDrafts.value, [questionID]: custom ? value ?? '' : '' }
  replies.value = { ...replies.value, [questionID]: value }
}
function advanceGroup(): void {
  const entry = activeQuestion.value
  if (!entry || !validReply(entry.id) || props.disabled || props.busy) return
  if (!lastQuestion.value) goTo(activeIndex.value + 1)
  else if (firstInvalidReply.value !== -1) goTo(firstInvalidReply.value)
  else emit('answer', replies.value)
}

function skipQuestion(): void {
  const entry = activeQuestion.value
  if (!entry) return
  setReply(entry.id, null)
  if ((props.questions?.length ?? 0) === 1) {
    emit('answer', replies.value)
    return
  }
  if (!lastQuestion.value) goTo(activeIndex.value + 1)
}

function requestDismissQuestion(): void {
  if (props.disabled || props.busy || props.resolved) return
  if (props.questions && props.questions.length > 1 && !confirmingDismiss.value) {
    confirmingDismiss.value = true
    return
  }
  dismissQuestion()
}

function dismissQuestion(): void {
  if (props.disabled || props.busy || props.resolved) return
  confirmingDismiss.value = false
  if (props.questions?.length) {
    const skipped: QuestionAnswers = {}
    for (const entry of props.questions) skipped[entry.id] = null
    replies.value = skipped
    customDrafts.value = {}
    emit('answer', skipped)
    return
  }
  emit('answer', skippedQuestionResponse)
}
const question = computed(() => questionPresentation(props.prompt))
const activePrompt = computed(() => activeQuestion.value?.prompt ?? question.value.prompt)
const isCollapsed = computed(() => collapsed.value && props.collapsible && !props.resolved)
const response = computed(() => choice.value || draft.value.trim())
const canSend = computed(() => !!response.value && !props.disabled && !props.busy && !props.resolved)
watch(collapsed, value => { emit('update:collapsed', value) })
watch(() => props.questionId, () => { draft.value = ''; choice.value = ''; collapsed.value = false; confirmingDismiss.value = false; replies.value = {}; customDrafts.value = {}; activeIndex.value = 0 })
watch(() => props.resolved, value => { if (value) { collapsed.value = false; confirmingDismiss.value = false } })

function select(label: string): void {
  choice.value = label
  draft.value = ''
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
  if (props.disabled || props.busy || props.resolved) return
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
  const options = question.value.options
  handleFormKeydown(
    event,
    options.length,
    index => {
      const option = options[index]
      if (option) select(option.label)
    },
    send,
  )
}

function send(): void {
  if (canSend.value) emit('answer', response.value)
}
</script>

<template>
  <section
    class="agents-question-card k-card"
    :class="{ 'is-collapsed': isCollapsed }"
    :aria-labelledby="`${id}-question`"
    :aria-busy="busy || undefined"
  >
    <div class="agents-question-card__header" :class="{ 'agents-question-card__header--plain': !questions?.length, 'is-collapsed': isCollapsed }">
      <div
        class="agents-question-card__title-row"
        :class="{ 'is-expandable': isCollapsed }"
        @click="isCollapsed && (collapsed = false)"
      >
        <span class="agents-question-card__icon">
          <CircleHelp :size="15" :stroke-width="1.75" aria-hidden="true" />
          <span v-if="!resolved && blocking !== false" class="agents-question-card__dot" aria-hidden="true" />
        </span>
        <h3 ref="questionHeading" :id="`${id}-question`" class="agents-question-card__prompt" :class="{ 'is-collapsed': isCollapsed }" tabindex="-1">{{ activePrompt }}</h3>
      </div>
      <div v-if="!resolved" class="agents-question-card__header-actions">
        <div v-if="questions && questions.length > 1 && !isCollapsed" class="agents-question-card__navigation" role="group" aria-label="Question navigation">
          <button class="k-btn k-btn--text agents-question-card__header-btn agents-question-card__arrow" type="button" aria-label="Previous question" title="Previous question"
            :disabled="activeIndex === 0 || disabled || busy" @click="goTo(activeIndex - 1)"><ChevronLeft :size="14" :stroke-width="1.75" aria-hidden="true" /></button>
          <span aria-live="polite">{{ activeIndex + 1 }} of {{ questions.length }}</span>
          <button class="k-btn k-btn--text agents-question-card__header-btn agents-question-card__arrow" type="button" aria-label="Next question" title="Next question"
            :disabled="lastQuestion || disabled || busy" @click="goTo(activeIndex + 1)"><ChevronRight :size="14" :stroke-width="1.75" aria-hidden="true" /></button>
        </div>
        <span v-else-if="questions && questions.length > 1 && isCollapsed" class="agents-question-card__collapsed-count">{{ activeIndex + 1 }} of {{ questions.length }}</span>
        <button
          v-if="collapsible"
          class="k-btn k-btn--text agents-question-card__header-btn agents-question-card__collapse"
          type="button"
          :aria-expanded="isCollapsed ? 'false' : 'true'"
          :aria-label="isCollapsed ? 'Expand question' : 'Collapse question'"
          :title="isCollapsed ? 'Expand question' : 'Collapse question'"
          @click="collapsed = !collapsed"
        >
          <ChevronUp v-if="isCollapsed" :size="14" :stroke-width="1.75" aria-hidden="true" />
          <ChevronDown v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <button
          class="k-btn k-btn--text agents-question-card__header-btn agents-question-card__dismiss"
          type="button"
          :disabled="disabled || busy"
          aria-label="Dismiss question"
          title="Dismiss question"
          @click="requestDismissQuestion"
        >
          <X :size="14" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </div>
    </div>
    <div v-if="confirmingDismiss && !resolved && questions && questions.length > 1" class="agents-question-card__confirm" role="alertdialog" aria-label="Confirm dismissing questions">
      <p class="agents-question-card__confirm-text">Discard {{ questions.length }} unanswered questions?</p>
      <div class="agents-question-card__confirm-actions">
        <button class="k-btn k-btn--ghost k-btn--sm agents-question-card__action" type="button" @click="confirmingDismiss = false">Keep</button>
        <button class="k-btn k-btn--primary k-btn--sm agents-question-card__action" type="button" @click="dismissQuestion">Discard</button>
      </div>
    </div>
    <template v-if="questions?.length">
      <p v-if="resolved" class="agents-question-card__status" role="status">{{ resolved === 'answered' ? 'Answers sent' : 'Questions dismissed' }}</p>
      <form v-else-if="activeQuestion" v-show="!isCollapsed" class="agents-question-card__form" @submit.prevent="advanceGroup" @keydown="handleMultiKeydown">
        <div class="agents-question-card__questions">
          <fieldset :key="activeQuestion.id" class="agents-question-card__group"
            :disabled="disabled || busy">
            <!-- The prompt is the card's heading; the legend names the group for
                 assistive tech only. Its own visually-hidden class: the card is
                 also docked outside .k-ai-message, where the shared .sr-only
                 rule does not reach and the prompt would show twice. -->
            <legend class="agents-question-card__sr-only">{{ activeQuestion.prompt }}</legend>
            <fieldset v-if="activeQuestion.options?.length" class="agents-question-card__choices" :disabled="disabled || busy">
              <label v-for="(option, index) in activeQuestion.options" :key="option.label" class="agents-question-card__choice"
                :class="{ 'is-selected': !customDrafts[activeQuestion.id] && replies[activeQuestion.id] === option.label }">
                <input class="agents-question-card__radio" type="radio" :name="`${id}-${activeIndex}`"
                  :checked="!customDrafts[activeQuestion.id] && replies[activeQuestion.id] === option.label"
                  @change="setReply(activeQuestion.id, option.label)">
                <span class="agents-question-card__number" aria-hidden="true">{{ index + 1 }}</span>
                <span class="agents-question-card__choice-text"><span class="agents-question-card__option-label">{{ option.label }}</span><span v-if="option.description && option.description !== option.label" class="agents-question-card__description"> — {{ option.description }}</span></span>
              </label>
            </fieldset>
            <p v-if="replyTooLong(activeQuestion.id)" :id="`${id}-reply-error`" class="agents-question-card__error" role="alert">
              This reply exceeds the 8,192-byte limit. Shorten it to continue.
            </p>
          </fieldset>
        </div>
        <div class="agents-question-card__footer">
          <div
            class="agents-question-card__custom"
            :class="{
              'is-active': Boolean(customDrafts[activeQuestion.id]),
              'agents-question-card__custom--plain': !activeQuestion.options?.length,
            }"
            @click="focusCustomInput"
          >
            <span v-if="activeQuestion.options?.length" class="agents-question-card__number" aria-hidden="true">{{ activeQuestion.options.length + 1 }}</span>
            <Pencil v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
            <input class="k-input agents-question-card__input" type="text" :aria-label="`Your answer to ${activeQuestion.prompt}`"
              :value="customDrafts[activeQuestion.id] ?? ''"
              :aria-invalid="replyTooLong(activeQuestion.id) || undefined"
              :aria-describedby="replyTooLong(activeQuestion.id) ? `${id}-reply-error` : undefined"
              :placeholder="activeQuestion.options?.length ? 'Other (write your answer)' : 'Write your answer…'" maxlength="8192"
              :disabled="disabled || busy"
              @input="setReply(activeQuestion.id, ($event.target as HTMLInputElement).value, true)">
          </div>
          <div class="agents-question-card__actions">
            <span v-if="replies[activeQuestion.id] === null && (questions?.length ?? 0) > 1" class="agents-question-card__skipped" role="status">Skipped</span>
            <button class="k-btn k-btn--text k-btn--sm agents-question-card__action agents-question-card__skip" type="button" :disabled="disabled || busy" title="Resume without an answer" @click="skipQuestion">Skip</button>
            <button class="k-btn k-btn--primary k-btn--sm agents-question-card__action agents-question-card__send" type="submit" :disabled="!validReply(activeQuestion.id) || disabled || busy">
              <LoaderCircle v-if="busy" :size="12" class="k-spin" aria-hidden="true" />
              <span>{{ busy ? 'Sending…' : !lastQuestion ? 'Next' : hasOtherInvalidReply ? 'Review replies' : 'Submit' }}</span>
              <CornerDownLeft v-if="!busy && lastQuestion && !hasOtherInvalidReply" :size="12" :stroke-width="2" aria-hidden="true" />
            </button>
          </div>
        </div>
      </form>
    </template>
    <template v-else>
    <p v-if="resolved" class="agents-question-card__status" role="status">{{ resolved === 'answered' ? 'Answer sent' : 'Question dismissed' }}</p>
    <form v-else v-show="!isCollapsed" class="agents-question-card__form" @submit.prevent="send" @keydown="handleSingleKeydown">
      <fieldset v-if="question.options.length" class="agents-question-card__choices" :disabled="disabled || busy" :aria-labelledby="`${id}-question`">
        <label v-for="(option, index) in question.options" :key="option.label" class="agents-question-card__choice" :class="{ 'is-selected': choice === option.label }">
          <input class="agents-question-card__radio" type="radio" :name="`${id}-choice`" :checked="choice === option.label" :value="option.label" @change="select(option.label)">
          <span class="agents-question-card__number" aria-hidden="true">{{ index + 1 }}</span>
          <span class="agents-question-card__choice-text"><span class="agents-question-card__option-label">{{ option.label }}</span><span v-if="option.description !== option.label" class="agents-question-card__description"> — {{ option.description }}</span></span>
        </label>
      </fieldset>
      <div class="agents-question-card__footer">
        <div
          class="agents-question-card__custom"
          :class="{
            'is-active': Boolean(draft),
            'agents-question-card__custom--plain': !question.options.length,
          }"
          @click="focusCustomInput"
        >
          <span v-if="question.options.length" class="agents-question-card__number" aria-hidden="true">{{ question.options.length + 1 }}</span>
          <Pencil v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
          <input v-model="draft" class="k-input agents-question-card__input" type="text" aria-label="Your answer" :placeholder="question.options.length ? 'Other (write your answer)' : 'Write your answer…'" :disabled="disabled || busy" maxlength="8192" @input="choice = ''">
        </div>
        <div class="agents-question-card__actions">
          <button class="k-btn k-btn--text k-btn--sm agents-question-card__action agents-question-card__skip" type="button" :disabled="disabled || busy" title="Resume without an answer" @click="emit('answer', skippedQuestionResponse)">Skip</button>
          <button class="k-btn k-btn--primary k-btn--sm agents-question-card__action agents-question-card__send" type="submit" :disabled="!canSend" aria-label="Submit answer">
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

<style scoped>
.agents-question-card__navigation {
  display: flex;
  align-items: center;
  gap: 2px;
  white-space: nowrap;
  color: var(--color-text-muted);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}
.agents-question-card__error {
  margin: 0;
  padding: 0 8px;
  color: var(--color-danger);
  font-size: 12px;
  line-height: 1.45;
}
.agents-question-card__sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  margin: -1px;
  padding: 0;
  overflow: hidden;
  clip: rect(0 0 0 0);
  clip-path: inset(50%);
  white-space: nowrap;
  border: 0;
}
.agents-question-card__skipped {
  align-self: center;
  margin-inline-end: 4px;
  color: var(--color-text-muted);
  font-size: 12px;
}
.agents-question-card__questions {
  display: grid;
  gap: 6px;
  min-width: 0;
}
.agents-question-dock .agents-question-card__questions {
  max-block-size: 40dvh;
  overflow-y: auto;
  padding: 0;
}
.agents-question-card__group {
  display: grid;
  gap: 4px;
  min-width: 0;
  margin: 0;
  padding: 0;
  border: 0;
}

.agents-question-card {
  display: grid;
  gap: 8px;
  min-width: 0;
  padding: 12px 14px;
  border: 1px solid var(--color-border-default);
  border-radius: 6px;
  background: var(--color-surface-raised);
}
.agents-question-card.is-collapsed {
  gap: 0;
  padding: 9px 14px;
}
.agents-question-card__header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 10px;
  min-width: 0;
}
.agents-question-card__title-row {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  min-width: 0;
  flex: 1 1 auto;
}
.agents-question-card__title-row.is-expandable {
  cursor: pointer;
}
.agents-question-card__icon {
  position: relative;
  display: inline-flex;
  flex: none;
  margin-top: 2px;
  color: var(--color-text-secondary);
}
.agents-question-card__dot {
  position: absolute;
  top: -1px;
  right: -2px;
  width: 5px;
  height: 5px;
  border-radius: 3px;
  background: var(--color-accent);
}
.agents-question-card__header-actions {
  display: flex;
  align-items: center;
  gap: 2px;
  flex: none;
  margin-top: -2px;
}
.agents-question-card__collapsed-count {
  padding-inline: 2px;
  color: var(--color-text-muted);
  font-size: 12px;
  white-space: nowrap;
  font-variant-numeric: tabular-nums;
}
.agents-question-card__header-btn {
  display: grid;
  place-items: center;
  min-width: 24px;
  min-height: 24px;
  width: 24px;
  height: 24px;
  padding: 0;
  border-radius: 4px;
  color: var(--color-text-secondary);
}
.agents-question-card__header-btn:hover:not(:disabled) {
  background: var(--color-surface-hover);
  color: var(--color-text-primary);
}
.agents-question-card__prompt {
  max-width: min(100%, 72ch);
  margin: 0;
  padding: 0;
  color: var(--color-text-primary);
  font-size: 14px;
  font-weight: 550;
  line-height: 1.45;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.agents-question-card__prompt.is-collapsed {
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.agents-question-card__form {
  display: grid;
  gap: 2px;
  min-width: 0;
}
.agents-question-card__choices {
  display: grid;
  gap: 2px;
  min-width: 0;
  border: 0;
  padding: 0;
  margin: 0;
}
.agents-question-card label.agents-question-card__choice {
  position: relative;
  display: grid;
  grid-template-columns: 20px minmax(0, 1fr);
  align-items: start;
  gap: 10px;
  box-sizing: border-box;
  min-height: 30px;
  padding: 5px 8px;
  border: 1px solid transparent;
  border-radius: 4px;
  color: var(--color-text-primary);
  font-size: 13px;
  font-weight: 400;
  line-height: 1.5;
  cursor: pointer;
  overflow-wrap: anywhere;
  transition: background-color 0.12s ease, border-color 0.12s ease;
}
.agents-question-card__choice:hover {
  background: color-mix(in srgb, var(--color-surface-hover) 65%, transparent);
}
.agents-question-card__choice:focus-within {
  outline: 2px solid var(--color-accent);
  outline-offset: -2px;
}
.agents-question-card__choice.is-selected {
  border-color: color-mix(in srgb, var(--color-accent) 45%, transparent);
  background: var(--color-accent-subtle);
}
.agents-question-card__choices:disabled .agents-question-card__choice {
  cursor: default;
}
.agents-question-card__radio {
  position: absolute;
  width: 1px;
  height: 1px;
  opacity: 0;
}
.agents-question-card__number {
  display: grid;
  place-items: center;
  box-sizing: border-box;
  width: 20px;
  height: 20px;
  border: 1px solid var(--color-border-subtle);
  border-radius: 3px;
  background: var(--color-surface-overlay);
  color: var(--color-text-muted);
  font-size: 11px;
  font-weight: 500;
  line-height: 1;
  font-variant-numeric: tabular-nums;
}
.agents-question-card__choice.is-selected .agents-question-card__number,
.agents-question-card__custom.is-active .agents-question-card__number {
  border-color: color-mix(in srgb, var(--color-accent) 40%, transparent);
  background: var(--color-accent-subtle);
  color: var(--color-accent-ink);
}
.agents-question-card__choice-text {
  min-width: 0;
}
.agents-question-card__option-label {
  color: var(--color-text-primary);
  font-weight: 400;
}
.agents-question-card__description {
  color: var(--color-text-secondary);
  font-weight: 400;
}
.agents-question-card__status {
  margin: 0;
  color: var(--color-text-secondary);
  font-size: 13px;
}
.agents-question-card__footer {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-end;
  gap: 6px 8px;
}
.agents-question-card__custom {
  display: grid;
  grid-template-columns: 20px minmax(0, 1fr);
  flex: 1 1 200px;
  align-items: center;
  gap: 10px;
  box-sizing: border-box;
  min-width: 0;
  min-height: 30px;
  padding: 5px 8px;
  border: 1px solid transparent;
  border-radius: 4px;
  background: transparent;
  color: var(--color-text-muted);
  cursor: text;
  transition: background-color 0.12s ease, border-color 0.12s ease, box-shadow 0.12s ease;
}
.agents-question-card__custom:hover {
  background: color-mix(in srgb, var(--color-surface-hover) 65%, transparent);
}
.agents-question-card__custom.is-active {
  border-color: color-mix(in srgb, var(--color-accent) 45%, transparent);
  background: var(--color-accent-subtle);
  color: var(--color-text-primary);
}
.agents-question-card__custom--plain {
  grid-template-columns: 14px minmax(0, 1fr);
  gap: 8px;
  padding: 5px 10px;
  border-color: var(--color-border-default);
  background: var(--color-surface);
}
.agents-question-card__custom:focus-within {
  border-color: var(--color-accent);
  background: var(--color-surface);
  box-shadow: 0 0 0 2px var(--color-accent-subtle);
  outline: none;
}
.agents-question-card__custom:has([aria-invalid="true"]) {
  border-color: var(--color-danger);
}
.agents-question-card__custom:has([aria-invalid="true"]):focus-within {
  border-color: var(--color-danger);
  box-shadow: 0 0 0 2px var(--color-danger-subtle);
}
.agents-question-card__input,
.agents-question-card__input:focus {
  width: 100%;
  min-width: 0;
  height: 20px;
  min-height: 20px;
  padding: 0;
  border: 0;
  border-color: transparent;
  border-radius: 0;
  background: transparent;
  color: var(--color-text-primary);
  box-shadow: none;
  outline: none;
  font-size: 13px;
  font-weight: 400;
  line-height: 20px;
}
.agents-question-card__input::placeholder {
  color: var(--color-text-muted);
}
.agents-question-card__actions {
  display: flex;
  flex: none;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-end;
  gap: 4px;
}
.agents-question-card__action {
  min-height: 28px;
  padding: 4px 10px;
  border-radius: 4px;
  font-size: 12px;
  line-height: 1;
}
.agents-question-card__skip {
  padding-inline: 8px;
  color: var(--color-text-secondary);
  font-weight: 500;
}
.agents-question-card__skip:hover:not(:disabled) {
  background: var(--color-surface-hover);
  color: var(--color-text-primary);
}
.agents-question-card__send {
  gap: 5px;
  font-weight: 550;
}
.agents-question-card__send:disabled {
  box-shadow: none;
}
.agents-question-card__confirm {
  display: grid;
  gap: 8px;
  padding: 10px 12px;
  border: 1px solid color-mix(in srgb, var(--color-danger, #ff5d5d) 40%, var(--color-border-default));
  border-radius: 6px;
  background: var(--color-danger-subtle, rgba(255, 93, 93, 0.12));
}
.agents-question-card__confirm-text {
  margin: 0;
  font-size: 13px;
  font-weight: 600;
  color: var(--color-text-primary);
}
.agents-question-card__confirm-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}
@media (max-width: 767px) {
  .agents-question-card__header:not(.is-collapsed) {
    flex-direction: column-reverse;
    align-items: stretch;
    gap: 6px;
  }
  .agents-question-card__header:not(.is-collapsed) .agents-question-card__header-actions {
    width: 100%;
    justify-content: space-between;
  }
  .agents-question-card__confirm-actions .agents-question-card__action {
    flex: 1;
    min-height: 44px;
  }
  .agents-question-card__input {
    height: 22px;
    min-height: 22px;
    font-size: 16px;
    line-height: 22px;
  }
}
@media (pointer: coarse) {
  .agents-question-card label.agents-question-card__choice,
  .agents-question-card__custom,
  .agents-question-card__action,
  .agents-question-card__header-btn { min-height: 44px; }
  .agents-question-card__header-btn {
    min-width: 44px;
    width: 44px;
    height: 44px;
  }
  .agents-question-card__input {
    height: 22px;
    min-height: 22px;
    font-size: 16px;
    line-height: 22px;
  }
}
</style>
