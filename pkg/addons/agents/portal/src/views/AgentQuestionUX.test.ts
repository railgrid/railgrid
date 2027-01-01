import ts from 'typescript'
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import questionCardSource from '../components/AgentQuestionCard.vue?raw'
import chatMessageSource from './ChatMessage.vue?raw'
import { focusQuestionCustomInput, handleQuestionKeydown, skippedQuestionResponse, questionPresentation } from '../question-presentation'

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

function setupQuestionCard(
  questions?: Array<{ id: string; prompt: string; options?: Array<{ label: string; description?: string }> }>,
  promptOverride?: string,
) {
  const props = reactive({
    questionId: 'q-req-1',
    prompt: promptOverride ?? (questions?.map(q => q.prompt).join('\n') ?? ''),
    questions,
    blocking: true,
    busy: false,
    disabled: false,
    collapsible: true,
    resolved: undefined as 'answered' | 'dismissed' | undefined,
  })
  const emit = vi.fn()
  const state = new Function(
    'computed', 'nextTick', 'ref', 'useId', 'watch',
    'focusQuestionCustomInput', 'handleQuestionKeydown', 'questionPresentation', 'skippedQuestionResponse',
    'withDefaults', 'defineProps', 'defineEmits',
    `${compiledCard}
    return { choice, draft, replies, customDrafts, activeIndex, activeQuestion, hasOtherInvalidReply, collapsed, isCollapsed, confirmingDismiss, skipQuestion, requestDismissQuestion, dismissQuestion, setReply, advanceGroup, handleCardKeydown }`,
  )(
    computed, nextTick, ref, () => 'qid', watch,
    focusQuestionCustomInput, handleQuestionKeydown, questionPresentation, skippedQuestionResponse,
    <T,>(p: T) => p, () => props, () => emit,
  )
  return { emit, props, ...state }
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
  it('renders single-row header with borderless controls, unbolded numbered options, inline Other input, and Submit button', () => {
    expect(questionCardSource).toContain('class="agents-question-card__header"')
    expect(questionCardSource).toContain('class="agents-question-card__dot"')
    expect(questionCardSource).toContain('class="k-btn k-btn--text agents-question-card__header-btn agents-question-card__arrow"')
    expect(questionCardSource).toContain('class="k-btn k-btn--text agents-question-card__header-btn agents-question-card__collapse"')
    expect(questionCardSource).toContain('class="k-btn k-btn--text agents-question-card__header-btn agents-question-card__dismiss"')
    expect(questionCardSource).toContain("hasOtherInvalidReply ? 'Review replies' : 'Submit'")
    expect(questionCardSource).toContain('aria-label="Submit answer"')
    expect(questionCardSource).toContain(':has([aria-invalid="true"])')
    expect(questionCardSource).not.toContain('.agents-question-card__group .agents-question-card__input')
    expect(questionCardSource).not.toContain('<strong>')
    expect(questionCardSource).toContain('<span class="agents-question-card__number" aria-hidden="true">{{ index + 1 }}</span>')
    expect(questionCardSource).toContain('Other (write your answer)')
    expect(questionCardSource).toContain('<Pencil v-else :size="14" :stroke-width="1.75" aria-hidden="true" />')
  })

  it('reuses shared keyboard helpers on the root section and supports multi, single, and disabled states', () => {
    expect(questionCardSource).toMatch(/import\s+\{[^}]*\bfocusQuestionCustomInput\b[^}]*\bhandleQuestionKeydown\b[^}]*\}\s+from\s+'\.\.\/question-presentation'/)
    expect(questionCardSource).toContain('@keydown="handleCardKeydown"')
    expect(questionCardSource).not.toMatch(/<form[^>]*@keydown=/)

    const focusRadio = vi.fn()
    const focusText = vi.fn()
    const fakeSection = {
      querySelectorAll: () => [{ focus: focusRadio }, { focus: focusRadio }],
      querySelector: () => ({ focus: focusText }),
    }
    const keyEvent = (key: string, overrides: Record<string, unknown> = {}) => ({
      key,
      metaKey: false,
      ctrlKey: false,
      altKey: false,
      target: { tagName: 'DIV' },
      currentTarget: fakeSection,
      preventDefault: vi.fn(),
      ...overrides,
    })

    // Multi-question flow across Next, including heading focus outside <form>
    const multi = setupQuestionCard([
      { id: 'unit', prompt: 'Which unit?', options: [{ label: 'Fahrenheit' }, { label: 'Celsius' }] },
      { id: 'theme', prompt: 'Which theme?', options: [{ label: 'Light' }, { label: 'Dark' }] },
    ])
    const fromInput = keyEvent('2', { target: { tagName: 'INPUT', type: 'text' } })
    multi.handleCardKeydown(fromInput)
    expect(fromInput.preventDefault).not.toHaveBeenCalled()
    expect(multi.replies.value).toEqual({})

    const withMeta = keyEvent('1', { metaKey: true })
    multi.handleCardKeydown(withMeta)
    expect(withMeta.preventDefault).not.toHaveBeenCalled()

    const q1Pick = keyEvent('1')
    multi.handleCardKeydown(q1Pick)
    expect(q1Pick.preventDefault).toHaveBeenCalled()
    expect(multi.replies.value).toEqual({ unit: 'Fahrenheit' })
    expect(focusRadio).toHaveBeenCalledTimes(1)

    const q1Next = keyEvent('Enter', { target: { tagName: 'INPUT', type: 'radio' } })
    multi.handleCardKeydown(q1Next)
    expect(q1Next.preventDefault).toHaveBeenCalled()
    expect(multi.activeIndex.value).toBe(1)

    // Focus moved to <h3 ref="questionHeading"> outside <form>; shortcut still works on section
    const q2Pick = keyEvent('2', { target: { tagName: 'H3' } })
    multi.handleCardKeydown(q2Pick)
    expect(q2Pick.preventDefault).toHaveBeenCalled()
    expect(multi.replies.value).toEqual({ unit: 'Fahrenheit', theme: 'Dark' })

    const q2Other = keyEvent('3', { target: { tagName: 'H3' } })
    multi.handleCardKeydown(q2Other)
    expect(q2Other.preventDefault).toHaveBeenCalled()
    expect(focusText).toHaveBeenCalledTimes(1)

    const q2Submit = keyEvent('Enter', { target: { tagName: 'INPUT', type: 'radio' } })
    multi.handleCardKeydown(q2Submit)
    expect(q2Submit.preventDefault).toHaveBeenCalled()
    expect(multi.emit).toHaveBeenCalledWith('answer', { unit: 'Fahrenheit', theme: 'Dark' })

    // Single-question flow (select + custom focus + send)
    const single = setupQuestionCard(undefined, 'Pick one\nOptions:\n- Plan feature: Plan first\n- Fix bug: Debug now')
    const singlePick = keyEvent('2')
    single.handleCardKeydown(singlePick)
    expect(singlePick.preventDefault).toHaveBeenCalled()
    expect(single.choice.value).toBe('Fix bug')

    const singleOther = keyEvent('3')
    single.handleCardKeydown(singleOther)
    expect(singleOther.preventDefault).toHaveBeenCalled()
    expect(focusText).toHaveBeenCalledTimes(2)

    const singleEnter = keyEvent('Enter', { target: { tagName: 'INPUT', type: 'radio' } })
    single.handleCardKeydown(singleEnter)
    expect(singleEnter.preventDefault).toHaveBeenCalled()
    expect(single.emit).toHaveBeenCalledWith('answer', 'Fix bug')

    // Early returns when disabled, busy, resolved, collapsed, or confirmingDismiss
    for (const mutate of [
      (c: typeof single) => { c.props.disabled = true },
      (c: typeof single) => { c.props.busy = true },
      (c: typeof single) => { c.props.resolved = 'answered' },
      (c: typeof single) => { c.collapsed.value = true },
      (c: typeof single) => { c.confirmingDismiss.value = true },
    ]) {
      const card = setupQuestionCard(undefined, 'Pick one\nOptions:\n- Alpha: First\n- Beta: Second')
      mutate(card)
      const digit = keyEvent('1')
      const enter = keyEvent('Enter', { target: { tagName: 'INPUT', type: 'radio' } })
      card.handleCardKeydown(digit)
      card.handleCardKeydown(enter)
      expect(digit.preventDefault).not.toHaveBeenCalled()
      expect(enter.preventDefault).not.toHaveBeenCalled()
      expect(card.choice.value).toBe('')
      expect(card.emit).not.toHaveBeenCalled()
    }
  })

  it('does not show Review replies when only the active single or final question is unanswered', () => {
    const single = setupQuestionCard([
      {
        id: 'q1',
        prompt: 'What kind of project do you most enjoy coding?',
        options: [{ label: 'Web apps' }, { label: 'Games' }],
      },
    ])
    expect(single.hasOtherInvalidReply.value).toBe(false)

    const multi = setupQuestionCard([
      { id: 'unit', prompt: 'Which unit?', options: [{ label: 'Fahrenheit' }, { label: 'Celsius' }] },
      { id: 'theme', prompt: 'Which theme?', options: [{ label: 'Light' }, { label: 'Dark' }] },
    ])
    expect(multi.hasOtherInvalidReply.value).toBe(false)
    multi.activeIndex.value = 1
    expect(multi.hasOtherInvalidReply.value).toBe(true)
    multi.setReply('unit', 'Celsius')
    expect(multi.hasOtherInvalidReply.value).toBe(false)
    multi.setReply('unit', null)
    expect(multi.hasOtherInvalidReply.value).toBe(false)
  })

  it('resets collapsed state when resolved or when questionId changes', async () => {
    const card = setupQuestionCard([
      { id: 'q1', prompt: 'Which branch?', options: [{ label: 'main' }, { label: 'dev' }] },
    ])
    expect(card.collapsed.value).toBe(false)
    expect(card.isCollapsed.value).toBe(false)

    card.collapsed.value = true
    expect(card.isCollapsed.value).toBe(true)

    card.props.resolved = 'answered'
    expect(card.isCollapsed.value).toBe(false)
    await nextTick()
    expect(card.collapsed.value).toBe(false)

    card.props.resolved = undefined
    card.collapsed.value = true
    expect(card.isCollapsed.value).toBe(true)

    card.props.questionId = 'q-req-2'
    await nextTick()
    expect(card.collapsed.value).toBe(false)
    expect(card.isCollapsed.value).toBe(false)
  })

  it('dismisses single plain and multi-question cards in one click', () => {
    const plain = setupQuestionCard([])
    plain.dismissQuestion()
    expect(plain.emit).toHaveBeenCalledWith('answer', skippedQuestionResponse)

    const multi = setupQuestionCard([
      { id: 'unit', prompt: 'Which unit?', options: [{ label: 'Fahrenheit' }, { label: 'Celsius' }] },
      { id: 'theme', prompt: 'Which theme?', options: [{ label: 'Light' }, { label: 'Dark' }] },
    ])
    multi.dismissQuestion()
    expect(multi.replies.value).toEqual({ unit: null, theme: null })
    expect(multi.emit).toHaveBeenCalledWith('answer', { unit: null, theme: null })
  })

  it('requires confirmation via requestDismissQuestion for multi-question cards and emits update:collapsed', async () => {
    const single = setupQuestionCard([
      { id: 'q1', prompt: 'Pick one', options: [{ label: 'A' }, { label: 'B' }] },
    ])
    single.collapsed.value = true
    await nextTick()
    expect(single.emit).toHaveBeenCalledWith('update:collapsed', true)
    single.requestDismissQuestion()
    expect(single.confirmingDismiss.value).toBe(false)
    expect(single.emit).toHaveBeenCalledWith('answer', { q1: null })

    const multi = setupQuestionCard([
      { id: 'unit', prompt: 'Which unit?', options: [{ label: 'Fahrenheit' }, { label: 'Celsius' }] },
      { id: 'theme', prompt: 'Which theme?', options: [{ label: 'Light' }, { label: 'Dark' }] },
    ])
    multi.requestDismissQuestion()
    expect(multi.confirmingDismiss.value).toBe(true)
    expect(multi.emit).not.toHaveBeenCalled()
    multi.requestDismissQuestion()
    expect(multi.confirmingDismiss.value).toBe(false)
    expect(multi.emit).toHaveBeenCalledWith('answer', { unit: null, theme: null })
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

describe('AgentQuestionCard prompt shown once', () => {
  it('shows the question prompt once visibly, even when docked outside a chat message', () => {
    const template = questionCardSource.slice(questionCardSource.indexOf('<template>'), questionCardSource.lastIndexOf('</template>'))
    const style = questionCardSource.slice(questionCardSource.indexOf('<style scoped>'))
    // The visible copy is the heading; the group's legend is for assistive
    // tech only and must not rely on the shared .sr-only rule, which only
    // applies inside .k-ai-message (the docked card is not inside one).
    expect(template).toContain('{{ activePrompt }}</h3>')
    const legends = [...template.matchAll(/<legend class="([^"]+)">\{\{ activeQuestion\.prompt \}\}<\/legend>/g)].map(m => m[1])
    expect(legends).toEqual(['agents-question-card__sr-only'])
    expect(template).not.toMatch(/<legend class="sr-only"/)
    expect(style).toMatch(/\.agents-question-card__sr-only \{[^}]*position: absolute;[^}]*clip: rect\(0 0 0 0\);/)
  })
})

describe('ChatMessage superseded question record', () => {
  it('renders a compact muted block outside the v-if/v-else-if chain when supersededQuestions is set', () => {
    expect(chatMessageSource).toContain('data-testid="superseded-question"')
    expect(chatMessageSource).toContain('Asked earlier · replied in chat')
    expect(chatMessageSource).toContain('v-if="message.role === \'assistant\' && message.supersededQuestions?.length"')
    expect(chatMessageSource).toContain('CircleHelp')
  })
})

describe('AgentChat waiting question safety guards', () => {
  const fsSpec = ['node', 'fs'].join(':')
  it('restores draft on failed waitingOnRunQuestion reply, scopes dockedInterrupt to active turn, and locks harness ACP toggles and /plan while parked', async () => {
    const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }
    const agentChatSource = readFileSync(new URL('./AgentChat.vue', import.meta.url), 'utf8')

    // Finding #3: submitMessage behavioral test for failed waitingOnRunQuestion resolveApproval
    const runQBlock = agentChatSource.match(/if \(waitingOnRunQuestion\.value && dockedQuestion\.value\) \{[\s\S]*?\n    \}/)?.[0] ?? ''
    expect(runQBlock).toContain('const ok = await resolveApproval(dockedQuestion.value.inboxID, \'answer\', content)')
    const draft = ref('keep me')
    const contentParts = ref([{ type: 'text', text: 'keep me' }])
    const written: Array<{ key: string; val: { content: string; contentParts: unknown[] } }> = []
    const runFn = new Function(
      'waitingOnRunQuestion', 'dockedQuestion', 'captureAuthority', 'props', 'sessionID',
      'currentDraftKey', 'draft', 'contentParts', 'resolveApproval', 'content',
      'writeChatDraft', 'authorityIsCurrent',
      `return (async () => {\n${ts.transpileModule(runQBlock, { compilerOptions: { target: ts.ScriptTarget.ES2020 } }).outputText}\n})()`,
    )
    const result = await runFn(
      ref(true), ref({ inboxID: 'q-99' }), () => ({}), { name: 'a' }, ref('s-1'),
      ref('d-1'), draft, contentParts, async () => false, 'keep me',
      (key: string, val: { content: string; contentParts: unknown[] }) => { written.push({ key, val }) },
      () => true,
    )
    expect(result).toBe(false)
    expect(draft.value).toBe('keep me')
    expect(contentParts.value).toEqual([{ type: 'text', text: 'keep me' }])
    expect(written).toEqual([{ key: 'd-1', val: { content: 'keep me', contentParts: [{ type: 'text', text: 'keep me' }] } }])

    // Finding #5: dockedInterrupt ignores stale unresolved approvals from an earlier turn
    const dockedSlice = agentChatSource.match(/const dockedInterrupt = computed\(\(\) => \{[\s\S]*?\n\}\)/)?.[0] ?? ''
    expect(dockedSlice).toContain('pending.turnID === activeTurnID')
    const turn = ref<{ id: string } | undefined>({ id: 't-2' })
    const messages = ref([
      { id: 'm-1', approval: { inboxID: 'q-1', turnID: 't-1', kind: 'question' } },
    ])
    const dockedInterrupt = new Function(
      'computed', 'turn', 'messages',
      `${ts.transpileModule(dockedSlice, { compilerOptions: { target: ts.ScriptTarget.ES2020 } }).outputText}; return dockedInterrupt`,
    )(computed, turn, messages) as { value: unknown }
    expect(dockedInterrupt.value).toBeUndefined()
    turn.value = { id: 't-1' }
    expect(dockedInterrupt.value).toEqual({ inboxID: 'q-1', turnID: 't-1', kind: 'question' })

    // Finding #5: activeRequestKind cleared when applying newly started turn
    expect(agentChatSource).toContain('activeTurnID: started.id,\n          activeTurnStatus: started.status,\n          activeRequestKind: undefined,')

    // Finding #6: harness ACP toggles and harness /plan stay locked during composerHasActiveRun
    expect(agentChatSource).toContain(':disabled="configOptionSaving || sending || composerHasActiveRun"')
    expect(agentChatSource).toContain('if (composerSteerMode.value || (harnessBacked.value && composerHasActiveRun.value))')
  })
})
