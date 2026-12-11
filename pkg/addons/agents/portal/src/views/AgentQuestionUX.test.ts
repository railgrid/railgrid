import ts from 'typescript'
import { computed, nextTick, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import questionCardSource from '../components/AgentQuestionCard.vue?raw'
import chatMessageSource from './ChatMessage.vue?raw'
import { skippedQuestionResponse, questionPresentation } from '../question-presentation'

const cardScript = questionCardSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledCard = ts.transpileModule(
  cardScript
    .replace(/^import .*$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

const replySlice = chatMessageSource.match(
  /\/\/ A reply to several questions at once[\s\S]*?(?=\n\/\/ A message sent from)/,
)?.[0] ?? ''
const compiledReply = ts.transpileModule(replySlice, { compilerOptions: { target: ts.ScriptTarget.ES2020 } }).outputText

function setupQuestionCard(questions: Array<{ id: string; prompt: string; options?: Array<{ label: string; description?: string }> }>) {
  const props = {
    questionId: 'q-req-1',
    prompt: questions.map(q => q.prompt).join('\n'),
    questions,
    blocking: true,
    busy: false,
    disabled: false,
  }
  const emit = vi.fn()
  const state = new Function(
    'computed', 'nextTick', 'ref', 'useId', 'watch',
    'questionPresentation', 'skippedQuestionResponse',
    'withDefaults', 'defineProps', 'defineEmits',
    `${compiledCard}
    return { replies, customDrafts, activeIndex, activeQuestion, skipQuestion, setReply, advanceGroup }`,
  )(
    computed, nextTick, ref, () => 'qid', watch,
    questionPresentation, skippedQuestionResponse,
    <T,>(p: T) => p, () => props, () => emit,
  )
  return { emit, ...state }
}

function evalQuestionReplies(message: { id: string; content: string; questionPrompt?: string; questions?: Array<{ id: string; prompt: string }> }) {
  const props = { message }
  const res = new Function(
    'computed', 'props', 'questionPresentation', 'skippedQuestionResponse',
    `${compiledReply}
    return questionReplies.value`,
  )(computed, props, questionPresentation, skippedQuestionResponse)
  return res as Array<{ id: string; prompt: string; answer: string | null }>
}

describe('AgentQuestionCard structured multi-choice UX', () => {
  it('renders numbered multi-choice pills and pencil custom input for structured questions', () => {
    expect(questionCardSource).toContain("questions && questions.length > 1 ? 'Waiting for your answers' : 'Waiting for your answer'")
    expect(questionCardSource).toContain('<span class="agents-question-card__number" aria-hidden="true">{{ index + 1 }}</span>')
    expect(questionCardSource).toContain('<Pencil :size="16" :stroke-width="1.75" aria-hidden="true" />')
  })

  it('submits skip immediately in one click for a single structured question', () => {
    const card = setupQuestionCard([
      {
        id: 'q1',
        prompt: 'Which temperature unit should the app use?',
        options: [{ label: 'Fahrenheit' }, { label: 'Celsius' }],
      },
    ])
    card.skipQuestion()
    expect(card.emit).toHaveBeenCalledWith('answer', { q1: null })
  })

  it('marks skipped and advances through multi-question groups before sending', () => {
    const card = setupQuestionCard([
      { id: 'unit', prompt: 'Which unit?', options: [{ label: 'Fahrenheit' }, { label: 'Celsius' }] },
      { id: 'theme', prompt: 'Which theme?', options: [{ label: 'Light' }, { label: 'Dark' }] },
    ])
    card.skipQuestion()
    expect(card.emit).not.toHaveBeenCalled()
    expect(card.replies.value).toEqual({ unit: null })
    expect(card.activeIndex.value).toBe(1)

    card.setReply('theme', 'Dark')
    card.advanceGroup()
    expect(card.emit).toHaveBeenCalledWith('answer', { unit: null, theme: 'Dark' })
  })
})

describe('ChatMessage Q&A transcript bubble and prompt resolution', () => {
  it('enables user message bubble when questionPrompt is set and flattens Q&A inline without details', () => {
    expect(chatMessageSource).toContain(':bubble="message.role === \'user\' && (userHasBubbleContent || message.questionPrompt !== undefined)"')
    const questionBlock = chatMessageSource.match(/v-else-if="message\.role === 'user' && message\.questionPrompt !== undefined"[\s\S]*?<\/dl>/)?.[0] ?? ''
    expect(questionBlock).toContain('<div class="agents-question-history">')
    expect(questionBlock).toContain("'is-skipped': reply.answer === null")
    expect(questionBlock).not.toContain('<details')
  })

  it('resolves prompt text from message.questions for structured JSON answers and handles skipped entries', () => {
    const rows = evalQuestionReplies({
      id: 'm1',
      questionPrompt: 'Which unit?\nWhich theme?',
      questions: [
        { id: 'unit', prompt: 'Which temperature unit?' },
        { id: 'theme', prompt: 'Preferred theme?' },
      ],
      content: JSON.stringify({ unit: 'Celsius', theme: null }),
    })
    expect(rows).toEqual([
      { id: 'unit', prompt: 'Which temperature unit?', answer: 'Celsius' },
      { id: 'theme', prompt: 'Preferred theme?', answer: null },
    ])

    const singleJson = evalQuestionReplies({
      id: 'm2',
      questionPrompt: 'Which branch?',
      content: JSON.stringify({ q1: skippedQuestionResponse }),
    })
    expect(singleJson).toEqual([
      { id: 'q1', prompt: 'Which branch?', answer: null },
    ])
  })
})
