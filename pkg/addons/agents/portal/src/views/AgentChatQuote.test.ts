import ts from 'typescript'
import { nextTick, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import {
  assistantComposerPlainContent,
  isSameAgentKitQuote,
  MAX_AGENTKIT_COMPOSER_PARTS,
  MAX_AGENTKIT_QUOTE_CHARS,
  MAX_AGENTKIT_QUOTE_CHIPS,
  sanitizeAgentKitQuotePart,
  type AgentKitComposerPart,
  type AgentKitQuoteInput,
  type AgentKitQuotePart,
} from '@portal/agentkit/composer'
import { ApiError } from '../api'

const fsSpec = ['node', 'fs'].join(':')
const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }

const agentChatSource = readFileSync(new URL('./AgentChat.vue', import.meta.url), 'utf8')
const styleSource = readFileSync(new URL('../style.css', import.meta.url), 'utf8')

function extractBlock(source: string, startMarker: string): string {
  const start = source.indexOf(startMarker)
  if (start < 0) throw new Error(`missing block marker: ${startMarker}`)
  let idx = source.indexOf('{', start)
  if (idx < 0) throw new Error(`missing opening brace for: ${startMarker}`)
  let depth = 0
  let i = idx
  while (i < source.length) {
    const ch = source[i]
    if (ch === '{') depth++
    else if (ch === '}') {
      depth--
      if (depth === 0) {
        const rest = source.slice(i + 1)
        const elseMatch = /^\s*else(?=\s|{|\s+if\b)/.exec(rest)
        if (elseMatch) {
          const nextBrace = source.indexOf('{', i + 1 + elseMatch[0].length)
          if (nextBrace >= 0) {
            i = nextBrace
            continue
          }
        }
        return source.slice(start, i + 1)
      }
    }
    i++
  }
  throw new Error(`unterminated block for: ${startMarker}`)
}

function compileTS<T>(body: string, argNames: string[], ...args: unknown[]): T {
  const { outputText } = ts.transpileModule(body, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const fn = new Function(...argNames, outputText)
  return fn(...args) as T
}

const handleQuoteSource = extractBlock(agentChatSource, 'function handleQuoteSelection(quoteText: string): void {')
const handleSideQuestionSource = extractBlock(agentChatSource, 'function handleSideQuestionSelection(quoteText: string): void {')
const appendTextPartSource = extractBlock(agentChatSource, 'function appendTextPart(')
const mergeDraftQuotesStart = agentChatSource.indexOf('function mergeDraftQuotesIntoParts(')
const appendDraftQuotesStart = agentChatSource.indexOf('function appendDraftQuotes(')
if (mergeDraftQuotesStart < 0 || appendDraftQuotesStart <= mergeDraftQuotesStart) {
  throw new Error('missing mergeDraftQuotesIntoParts/appendDraftQuotes block in AgentChat.vue')
}
const mergeDraftQuotesSource = agentChatSource.slice(mergeDraftQuotesStart, appendDraftQuotesStart)
const appendDraftQuotesSource = extractBlock(agentChatSource, 'function appendDraftQuotes(')
const watchSessionsSnapshotSource = `${extractBlock(agentChatSource, 'watch(sessionsHasSnapshot, has => {')})`
const hydrateSideQuestionSource = extractBlock(agentChatSource, 'const initialPrompt = (props.sideQuestion.initialPrompt ?? \'\').trim()')
const steerSource = extractBlock(agentChatSource, 'async function steer(content: string): Promise<void> {')

function createDraftQuotesHarness(overrides: {
  sessionsHasSnapshot?: boolean
  firstSelection?: boolean
  sessions?: Array<{ id: string }>
  threadId?: string
  sessionID?: string
  pendingProject?: string
  hideRail?: boolean
  compact?: boolean
  sessionInputReady?: boolean
  agentReady?: boolean
  sending?: boolean
  steerUnsupported?: boolean
  composer?: { insertQuote: (quote: AgentKitQuoteInput) => boolean; focus: (atEnd?: boolean) => void } | null
  contentParts?: AgentKitComposerPart[]
  draft?: string
} = {}) {
  const props = reactive({
    threadId: overrides.threadId ?? '',
    pendingProject: overrides.pendingProject ?? '',
    hideRail: overrides.hideRail ?? false,
    compact: overrides.compact ?? true,
  })
  const sessionsHasSnapshot = ref(overrides.sessionsHasSnapshot ?? false)
  const sessions = ref(overrides.sessions ?? [{ id: 'latest-1' }])
  const sessionID = ref(overrides.sessionID ?? '')
  const sessionInputReady = ref(overrides.sessionInputReady ?? true)
  const agentReady = ref(overrides.agentReady ?? true)
  const sending = ref(overrides.sending ?? false)
  const steerUnsupported = ref(overrides.steerUnsupported ?? false)
  const pendingPrimedFocus = ref(false)
  const composer = ref(overrides.composer === undefined ? null : overrides.composer)
  const contentParts = ref<AgentKitComposerPart[]>(overrides.contentParts ?? [])
  const draft = ref(overrides.draft ?? '')
  const pendingQuoteDrafts: Array<{ quotes: AgentKitQuotePart[]; text?: string }> = []
  const emit = vi.fn()
  const openSession = vi.fn()
  const focusComposer = vi.fn((atEnd = false) => {
    composer.value?.focus(atEnd)
  })
  const firstSelection = overrides.firstSelection ?? true

  const handlers = compileTS<{
    appendTextPart: (parts: AgentKitComposerPart[], chunk: string) => boolean
    mergeDraftQuotesIntoParts: (baseParts: readonly AgentKitComposerPart[], quotes: readonly AgentKitQuotePart[], text?: string) => { parts: AgentKitComposerPart[]; changed: boolean }
    appendDraftQuotes: (rawQuotes: readonly AgentKitQuoteInput[], text?: string) => void
  }>(
    `let firstSelection = initialFirstSelection\n${watchSessionsSnapshotSource}\n${appendTextPartSource}\n${mergeDraftQuotesSource}\n${appendDraftQuotesSource}\nreturn { appendTextPart, mergeDraftQuotesIntoParts, appendDraftQuotes }`,
    [
      'watch',
      'nextTick',
      'props',
      'sessionsHasSnapshot',
      'sessions',
      'sessionID',
      'sessionInputReady',
      'agentReady',
      'sending',
      'steerUnsupported',
      'pendingPrimedFocus',
      'pendingQuoteDrafts',
      'composer',
      'contentParts',
      'draft',
      'emit',
      'openSession',
      'focusComposer',
      'initialFirstSelection',
      'MAX_AGENTKIT_COMPOSER_PARTS',
      'MAX_AGENTKIT_QUOTE_CHIPS',
      'assistantComposerPlainContent',
      'isSameAgentKitQuote',
      'sanitizeAgentKitQuotePart',
    ],
    watch,
    nextTick,
    props,
    sessionsHasSnapshot,
    sessions,
    sessionID,
    sessionInputReady,
    agentReady,
    sending,
    steerUnsupported,
    pendingPrimedFocus,
    pendingQuoteDrafts,
    composer,
    contentParts,
    draft,
    emit,
    openSession,
    focusComposer,
    firstSelection,
    MAX_AGENTKIT_COMPOSER_PARTS,
    MAX_AGENTKIT_QUOTE_CHIPS,
    assistantComposerPlainContent,
    isSameAgentKitQuote,
    sanitizeAgentKitQuotePart,
  )

  return {
    ...handlers,
    props,
    sessionsHasSnapshot,
    sessions,
    sessionID,
    pendingPrimedFocus,
    pendingQuoteDrafts,
    contentParts,
    draft,
    emit,
    openSession,
    focusComposer,
  }
}

function createSelectionHarness(overrides: {
  sessionInputReady?: boolean
  agentReady?: boolean
  sending?: boolean
  steerUnsupported?: boolean
  allowBtw?: boolean
  sideQuestion?: Record<string, unknown> | undefined
  sessionID?: string
  composer?: { insertQuote: (text: string) => boolean; focus: (atEnd?: boolean) => void } | null
  contentParts?: AgentKitComposerPart[]
  draft?: string
} = {}) {
  const sessionInputReady = { value: overrides.sessionInputReady ?? true }
  const agentReady = { value: overrides.agentReady ?? true }
  const sending = { value: overrides.sending ?? false }
  const steerUnsupported = { value: overrides.steerUnsupported ?? false }
  const sessionID = { value: overrides.sessionID ?? 'sess-1' }
  const composer = { value: overrides.composer === undefined ? null : overrides.composer }
  const contentParts = { value: overrides.contentParts ?? [] }
  const draft = { value: overrides.draft ?? '' }
  const props = {
    allowBtw: overrides.allowBtw ?? true,
    sideQuestion: overrides.sideQuestion,
  }
  const emit = vi.fn()
  const focusComposer = vi.fn((atEnd = false) => {
    composer.value?.focus(atEnd)
  })

  const handlers = compileTS<{
    handleQuoteSelection: (quoteText: string) => void
    handleSideQuestionSelection: (quoteText: string) => void
  }>(
    `${handleQuoteSource}\n${handleSideQuestionSource}\nreturn { handleQuoteSelection, handleSideQuestionSelection }`,
    [
      'MAX_AGENTKIT_QUOTE_CHARS',
      'MAX_AGENTKIT_QUOTE_CHIPS',
      'MAX_AGENTKIT_COMPOSER_PARTS',
      'assistantComposerPlainContent',
      'sessionInputReady',
      'agentReady',
      'sending',
      'steerUnsupported',
      'effectiveSteerUnsupported',
      'composer',
      'contentParts',
      'draft',
      'focusComposer',
      'props',
      'sessionID',
      'emit',
    ],
    MAX_AGENTKIT_QUOTE_CHARS,
    MAX_AGENTKIT_QUOTE_CHIPS,
    MAX_AGENTKIT_COMPOSER_PARTS,
    assistantComposerPlainContent,
    sessionInputReady,
    agentReady,
    sending,
    steerUnsupported,
    steerUnsupported,
    composer,
    contentParts,
    draft,
    focusComposer,
    props,
    sessionID,
    emit,
  )

  return {
    ...handlers,
    sessionInputReady,
    agentReady,
    sending,
    steerUnsupported,
    sessionID,
    composer,
    contentParts,
    draft,
    focusComposer,
    emit,
  }
}

describe('AgentChat quote selection and side-question behavior', () => {
  it('routes quotes through mounted composer and respects composer refusal without mutating draft fallback', () => {
    const insertQuote = vi.fn(() => true)
    const h1 = createSelectionHarness({
      composer: { insertQuote, focus: vi.fn() },
      contentParts: [{ type: 'text', text: 'existing' }],
      draft: 'existing',
    })
    h1.handleQuoteSelection('  quoted text  ')
    expect(insertQuote).toHaveBeenCalledWith('quoted text')
    expect(h1.contentParts.value).toEqual([{ type: 'text', text: 'existing' }])
    expect(h1.focusComposer).not.toHaveBeenCalled()

    // Even when composer.insertQuote returns false (e.g., over quote chip limit or submitting),
    // AgentChat must not bypass the refusal by appending directly to contentParts.
    const refusingInsert = vi.fn(() => false)
    const h2 = createSelectionHarness({
      composer: { insertQuote: refusingInsert, focus: vi.fn() },
      contentParts: [{ type: 'text', text: 'kept' }],
      draft: 'kept',
    })
    h2.handleQuoteSelection('should not bypass composer refusal')
    expect(refusingInsert).toHaveBeenCalledWith('should not bypass composer refusal')
    expect(h2.contentParts.value).toEqual([{ type: 'text', text: 'kept' }])
    expect(h2.draft.value).toBe('kept')
  })

  it('blocks quoting while sending, unready, unsupported, or blank', () => {
    const insertQuote = vi.fn(() => true)
    for (const overrides of [
      { sending: true },
      { sessionInputReady: false },
      { agentReady: false },
      { steerUnsupported: true },
    ]) {
      const h = createSelectionHarness({
        ...overrides,
        composer: { insertQuote, focus: vi.fn() },
      })
      h.handleQuoteSelection('valid selection')
      expect(insertQuote).not.toHaveBeenCalled()
      expect(h.contentParts.value).toEqual([])
    }

    const hBlank = createSelectionHarness({ composer: { insertQuote, focus: vi.fn() } })
    hBlank.handleQuoteSelection('   \n\t  ')
    expect(insertQuote).not.toHaveBeenCalled()
  })

  it('defers appendDraftQuotes until sessionsHasSnapshot resolves and flushes onto the auto-opened session', async () => {
    const h = createDraftQuotesHarness({
      sessionsHasSnapshot: false,
      firstSelection: true,
      sessions: [{ id: 'latest-1' }],
    })
    h.appendDraftQuotes([{ text: '\tAlpha\tBeta', label: 'Sheet1!A1:B1', source: 'Model' }])
    expect(h.pendingQuoteDrafts).toHaveLength(1)
    expect(h.contentParts.value).toEqual([])
    expect(h.pendingPrimedFocus.value).toBe(true)

    h.sessionsHasSnapshot.value = true
    await nextTick()
    await nextTick()

    expect(h.openSession).toHaveBeenCalledWith('latest-1')
    expect(h.pendingQuoteDrafts).toHaveLength(0)
    expect(h.contentParts.value).toEqual([
      { type: 'quote', text: '\tAlpha\tBeta', label: 'Sheet1!A1:B1', source: 'Model' },
      { type: 'text', text: ' ' },
    ])
  })

  it('flushes queued quotes even when pendingProject becomes truthy before sessionsHasSnapshot settles', async () => {
    const h = createDraftQuotesHarness({
      sessionsHasSnapshot: false,
      firstSelection: true,
      pendingProject: '',
      sessions: [{ id: 'latest-1' }],
    })
    h.appendDraftQuotes([{ text: 'Revenue doubled', label: 'Q4 Summary', source: 'Deck' }])
    expect(h.pendingQuoteDrafts).toHaveLength(1)

    h.props.pendingProject = 'proj-a'
    h.sessionsHasSnapshot.value = true
    await nextTick()
    await nextTick()

    expect(h.openSession).toHaveBeenCalledWith('')
    expect(h.pendingQuoteDrafts).toHaveLength(0)
    expect(h.contentParts.value).toEqual([
      { type: 'quote', text: 'Revenue doubled', label: 'Q4 Summary', source: 'Deck' },
      { type: 'text', text: ' ' },
    ])
  })

  it('deduplicates repeated quotes and merges adjacent text parts without consecutive text entries', () => {
    const h = createDraftQuotesHarness({
      sessionsHasSnapshot: true,
      firstSelection: false,
      sessionID: 'sess-1',
    })
    const quote = { text: 'Key metric rose 12%', label: 'Slide 2', source: 'Board Deck' }
    h.appendDraftQuotes([quote])
    h.appendDraftQuotes([quote])
    expect(h.contentParts.value.filter(part => part.type === 'quote')).toHaveLength(1)

    h.appendDraftQuotes([], 'Explain this trend.')
    h.appendDraftQuotes([], 'Keep it brief.')
    expect(h.contentParts.value).toEqual([
      { type: 'quote', text: 'Key metric rose 12%', label: 'Slide 2', source: 'Board Deck' },
      { type: 'text', text: ' Explain this trend. Keep it brief.' },
    ])
  })

  it('enforces quote character, chip count, and part count caps in unmounted fallback', () => {
    const h = createSelectionHarness({ composer: null })
    const longQuote = 'a'.repeat(MAX_AGENTKIT_QUOTE_CHARS + 250)
    h.handleQuoteSelection(`  ${longQuote}  `)
    expect(h.contentParts.value).toEqual([
      { type: 'quote', text: 'a'.repeat(MAX_AGENTKIT_QUOTE_CHARS) },
      { type: 'text', text: ' ' },
    ])
    expect(h.draft.value).toBe(' ')
    expect(h.focusComposer).toHaveBeenCalledWith(true)

    const atMaxChips = Array.from({ length: MAX_AGENTKIT_QUOTE_CHIPS }, (_, i) => ({
      type: 'quote' as const,
      text: `q-${i}`,
    }))
    const hChipCap = createSelectionHarness({ composer: null, contentParts: atMaxChips })
    hChipCap.handleQuoteSelection('extra quote')
    expect(hChipCap.contentParts.value).toHaveLength(MAX_AGENTKIT_QUOTE_CHIPS)

    const atMaxParts = Array.from({ length: MAX_AGENTKIT_COMPOSER_PARTS }, (_, i) => ({
      type: 'text' as const,
      text: `t-${i}`,
    }))
    const hPartCap = createSelectionHarness({ composer: null, contentParts: atMaxParts })
    hPartCap.handleQuoteSelection('extra quote')
    expect(hPartCap.contentParts.value).toHaveLength(MAX_AGENTKIT_COMPOSER_PARTS)
  })

  it('gates handleSideQuestionSelection by allowBtw, main-session context, sessionID, and non-empty text', () => {
    const h = createSelectionHarness()
    h.handleSideQuestionSelection('  explain this error  ')
    expect(h.emit).toHaveBeenCalledWith('side-question-quote', 'explain this error')

    for (const overrides of [
      { allowBtw: false },
      { sideQuestion: { initialPrompt: '' } },
      { sessionID: '' },
    ]) {
      const blocked = createSelectionHarness(overrides)
      blocked.handleSideQuestionSelection('explain this error')
      expect(blocked.emit).not.toHaveBeenCalled()
    }

    const blank = createSelectionHarness()
    blank.handleSideQuestionSelection('   ')
    expect(blank.emit).not.toHaveBeenCalled()
  })

  it('hydrates sideQuestion.initialDraftParts only when draft is empty and initialPrompt is absent', () => {
    const runHydration = (opts: {
      initialPrompt?: string
      initialDraftParts?: AgentKitComposerPart[]
      draft?: string
      contentParts?: AgentKitComposerPart[]
    }) => {
      const props = {
        sideQuestion: {
          initialPrompt: opts.initialPrompt,
          initialDraftParts: opts.initialDraftParts,
        },
      }
      const pendingHandoff = { value: null as null | { text: string; skills: string[] } }
      const handoffOptimistic = { value: null as null | Record<string, unknown> }
      const pendingAutoSend = { value: false }
      const pendingPrimedFocus = { value: false }
      const draft = { value: opts.draft ?? '' }
      const contentParts = { value: opts.contentParts ?? [] }
      const user = { value: { email: 'dev@railgrid.io', id: 'u-1' } }

      compileTS<void>(
        hydrateSideQuestionSource,
        [
          'props',
          'pendingHandoff',
          'handoffOptimistic',
          'pendingAutoSend',
          'pendingPrimedFocus',
          'draft',
          'contentParts',
          'user',
          'assistantComposerPlainContent',
        ],
        props,
        pendingHandoff,
        handoffOptimistic,
        pendingAutoSend,
        pendingPrimedFocus,
        draft,
        contentParts,
        user,
        assistantComposerPlainContent,
      )
      return { pendingHandoff, pendingAutoSend, pendingPrimedFocus, draft, contentParts }
    }

    const parts: AgentKitComposerPart[] = [{ type: 'quote', text: 'selected snippet' }, { type: 'text', text: ' why?' }]
    const primed = runHydration({ initialDraftParts: parts })
    expect(primed.contentParts.value).toEqual(parts)
    expect(primed.draft.value).toBe(' why?')
    expect(primed.pendingPrimedFocus.value).toBe(true)
    expect(primed.pendingAutoSend.value).toBe(false)

    // Non-empty draft is never clobbered by initialDraftParts.
    const existing = runHydration({ initialDraftParts: parts, draft: 'user already typed' })
    expect(existing.draft.value).toBe('user already typed')
    expect(existing.contentParts.value).toEqual([])
    expect(existing.pendingPrimedFocus.value).toBe(false)

    // Non-empty initialPrompt wins and primes pendingAutoSend instead of initialDraftParts.
    const autoSend = runHydration({ initialPrompt: '  explain  ', initialDraftParts: parts })
    expect(autoSend.pendingAutoSend.value).toBe(true)
    expect(autoSend.pendingHandoff.value).toEqual({ text: 'explain', skills: [] })
    expect(autoSend.contentParts.value).toEqual([])
  })

  it('steer clears and restores quoted contentParts cleanly across success, error, and mid-flight typing', async () => {
    const runSteer = async (opts: {
      steerUnsupported?: boolean
      steerImpl?: () => Promise<unknown>
      turnStatusImpl?: () => Promise<{ turn: { id: string; status: string; trigger?: string }; requests?: unknown[] }>
    waitingOnInteractiveQuestion?: { value: boolean }
    waitingOnRunQuestion?: { value: boolean }
    pendingRequests?: () => Array<{ id: string; kind: string; turnID: string }>
    resolveApproval?: ReturnType<typeof vi.fn>
      draftAttachments?: unknown[]
      attachmentsPending?: boolean
      pendingAnnotations?: { drafts: unknown[] }
      whileInFlight?: (state: { draft: { value: string }; contentParts: { value: AgentKitComposerPart[] } }) => void
    }) => {
      const steerUnsupported = { value: opts.steerUnsupported ?? false }
      const sessionID = { value: 'sess-1' }
      const draft = { value: 'follow up' }
      const contentParts = { value: [{ type: 'quote', text: 'quoted' }, { type: 'text', text: 'follow up' }] as AgentKitComposerPart[] }
      const draftAttachments = { value: opts.draftAttachments ?? [] }
      const attachmentsPending = { value: opts.attachmentsPending ?? false }
      const pendingAnnotations = { value: opts.pendingAnnotations ?? { drafts: [] } }
      const sending = { value: false }
      const turn = { value: { id: 'turn-1' } as { id: string } | undefined }
      const currentDraftKey = { value: 'draft-key' }
      const chat = { value: { id: 'chat-1' } }
      const chatVersion = { value: 0 }
      const props = { name: 'agent-1' }
      const apiSteer = vi.fn(async () => {
        opts.whileInFlight?.({ draft, contentParts })
        return await (opts.steerImpl ? opts.steerImpl() : Promise.resolve({ id: 'item-1' }))
      })
      const apiTurnStatus = vi.fn(async () =>
        opts.turnStatusImpl ? opts.turnStatusImpl() : { turn: { id: 'turn-1', status: 'completed' } },
      )
      const writeChatDraft = vi.fn()
      const applyItems = vi.fn()
      const applyTurn = vi.fn((_state: unknown, nextTurn: { id: string; status: string }) => {
        if (nextTurn.status === 'completed' || nextTurn.status === 'failed' || nextTurn.status === 'interrupted') {
          turn.value = undefined
        }
      })
      const submitMessage = vi.fn(async () => true)
      const atBottom = { value: false }
      const scrollToBottom = vi.fn()
      const emit = vi.fn()
      const toast = vi.fn()

      const steerFn = compileTS<(content: string) => Promise<void>>(
        `${steerSource}\nreturn steer`,
        [
          'steerUnsupported',
          'effectiveSteerUnsupported',
          'waitingOnInteractiveQuestion',
          'waitingOnRunQuestion',
          'pendingRequests',
          'applyRequests',
          'resolveApproval',
          'captureAuthority',
          'authorityIsCurrent',
          'sessionID',
          'draft',
          'contentParts',
          'draftAttachments',
          'attachmentsPending',
          'pendingAnnotations',
          'sending',
          'turn',
          'currentDraftKey',
          'chat',
          'chatVersion',
          'props',
          'newRequestID',
          'writeChatDraft',
          'applyItems',
          'applyTurn',
          'submitMessage',
          'ApiError',
          'atBottom',
          'scrollToBottom',
          'isNotReadyAnswer',
          'notReadyText',
          'emit',
          'toast',
          'typingController',
        ],
        steerUnsupported,
        steerUnsupported,
        opts.waitingOnInteractiveQuestion ?? { value: false },
        opts.waitingOnRunQuestion ?? { value: false },
        opts.pendingRequests ?? (() => []),
        vi.fn(),
        opts.resolveApproval ?? vi.fn(async () => {}),
        () => ({ api: { steer: apiSteer, turnStatus: apiTurnStatus } }),
        () => true,
        sessionID,
        draft,
        contentParts,
        draftAttachments,
        attachmentsPending,
        pendingAnnotations,
        sending,
        turn,
        currentDraftKey,
        chat,
        chatVersion,
        props,
        () => 'req-1',
        writeChatDraft,
        applyItems,
        applyTurn,
        submitMessage,
        ApiError,
        atBottom,
        scrollToBottom,
        () => false,
        () => '',
        emit,
        toast,
        { clearNow: vi.fn() },
      )
      await steerFn('follow up')
      return { apiSteer, apiTurnStatus, draft, contentParts, sending, turn, writeChatDraft, applyItems, applyTurn, submitMessage, atBottom, toast, draftState: { draft, contentParts } }
    }

    const ok = await runSteer({})
    expect(ok.apiSteer).toHaveBeenCalledOnce()
    expect(ok.writeChatDraft).toHaveBeenCalledWith('draft-key', { content: '', contentParts: [] })
    expect(ok.applyItems).toHaveBeenCalled()
    expect(ok.atBottom.value).toBe(true)
    expect(ok.draft.value).toBe('')
    expect(ok.contentParts.value).toEqual([])
    expect(ok.sending.value).toBe(false)

    const failed = await runSteer({ steerImpl: () => Promise.reject(new Error('boom')) })
    expect(failed.draft.value).toBe('follow up')
    expect(failed.contentParts.value).toEqual([
      { type: 'quote', text: 'quoted' },
      { type: 'text', text: 'follow up' },
    ])
    expect(failed.toast).toHaveBeenCalledWith('error', 'Could not send: boom')
    expect(failed.sending.value).toBe(false)

    // Do not overwrite text the user typed while steer() was in flight.
    const editedInFlight = await runSteer({
      steerImpl: () => Promise.reject(new Error('network')),
      whileInFlight: (state) => {
        state.draft.value = 'new text'
      },
    })
    expect(editedInFlight.draft.value).toBe('new text')
    expect(editedInFlight.contentParts.value).toEqual([])
    expect(editedInFlight.sending.value).toBe(false)

    const unsupported = await runSteer({ steerUnsupported: true })
    expect(unsupported.apiSteer).not.toHaveBeenCalled()
    expect(unsupported.contentParts.value).toHaveLength(2)

    const staleTurn = await runSteer({
      steerImpl: () => Promise.reject(new ApiError(409, 'the session has no active turn', 'no_active_turn')),
    })
    expect(staleTurn.apiTurnStatus).toHaveBeenCalledWith('agent-1', { sessionID: 'sess-1', turnID: 'turn-1' })
    expect(staleTurn.applyTurn).toHaveBeenCalledWith({ id: 'chat-1' }, { id: 'turn-1', status: 'completed' })
    expect(staleTurn.turn.value).toBeUndefined()
    expect(staleTurn.draft.value).toBe('follow up')
    expect(staleTurn.contentParts.value).toEqual([
      { type: 'quote', text: 'quoted' },
      { type: 'text', text: 'follow up' },
    ])
    expect(staleTurn.submitMessage).toHaveBeenCalledWith()
    expect(staleTurn.toast).not.toHaveBeenCalled()
    expect(staleTurn.sending.value).toBe(false)

    // When draft attachments/pending annotations exist, fall back via directText
    // without clobbering the user's staged draft attachments.
    const directFallback = await runSteer({
      steerImpl: () => Promise.reject(new ApiError(409, 'the session has no active turn', 'no_active_turn')),
      draftAttachments: [{ id: 'att-1' }],
    })
    expect(directFallback.submitMessage).toHaveBeenCalledWith(undefined, { directText: 'follow up' })
    expect(directFallback.draft.value).toBe('')
    expect(directFallback.toast).not.toHaveBeenCalled()
    expect(directFallback.sending.value).toBe(false)

    // When turnStatus reports the turn is still running, keep the message in the draft
    // and surface the info toast instead of submitting a duplicate turn.
    const stillActive = await runSteer({
      steerImpl: () => Promise.reject(new ApiError(409, 'the session has no active turn', 'no_active_turn')),
      turnStatusImpl: () => Promise.resolve({ turn: { id: 'turn-1', status: 'running' } }),
    })
    expect(stillActive.submitMessage).not.toHaveBeenCalled()
    expect(stillActive.draft.value).toBe('follow up')
    expect(stillActive.toast).toHaveBeenCalledWith('info', 'That turn already finished. Send again to continue.')
    expect(stillActive.sending.value).toBe(false)

    // Race: steer hits 409 turn_waiting_input on an interactive question -> reconciles & falls back to submitMessage.
    const waitingInteractive = { value: false }
    const raceInteractive = await runSteer({
      steerImpl: () => Promise.reject(new ApiError(409, 'the turn is waiting for user input', 'turn_waiting_input')),
      turnStatusImpl: () => {
        waitingInteractive.value = true
        return Promise.resolve({ turn: { id: 'turn-1', status: 'waiting' }, requests: [{ id: 'req-1', kind: 'input', turnID: 'turn-1' }] })
      },
      waitingOnInteractiveQuestion: waitingInteractive,
    })
    expect(raceInteractive.submitMessage).toHaveBeenCalledWith()
    expect(raceInteractive.toast).not.toHaveBeenCalled()

    // Race: steer hits 409 turn_waiting_input on a Run-backed question -> reconciles & falls back to resolveApproval.
    const waitingRun = { value: false }
    const resolveApproval = vi.fn(async () => {})
    const raceRun = await runSteer({
      steerImpl: () => Promise.reject(new ApiError(409, 'the turn is waiting for user input', 'turn_waiting_input')),
      turnStatusImpl: () => {
        waitingRun.value = true
        return Promise.resolve({ turn: { id: 'turn-1', status: 'waiting', trigger: 'channel' }, requests: [{ id: 'req-run', kind: 'input', turnID: 'turn-1' }] })
      },
      waitingOnRunQuestion: waitingRun,
      pendingRequests: () => [{ id: 'req-run', kind: 'input', turnID: 'turn-1' }],
      resolveApproval,
    })
    expect(resolveApproval).toHaveBeenCalledWith('req-run', 'answer', 'follow up')
    expect(raceRun.submitMessage).not.toHaveBeenCalled()
    expect(raceRun.toast).not.toHaveBeenCalled()
  })

  it('wires AITextSelectionMenu sending gate and centers Side Question empty-state layout', () => {
    expect(agentChatSource).toContain(':can-quote="sessionInputReady && agentReady && !sending && !effectiveSteerUnsupported"')
    expect(agentChatSource).toContain(':can-side-question="Boolean(allowBtw && !sideQuestion && sessionID)"')

    const baseIdx = styleSource.indexOf('railgrid-addon-agents .agents-chat-welcome {')
    const sideIdx = styleSource.indexOf('railgrid-addon-agents .agents-chat-welcome--side-question {')
    expect(baseIdx).toBeGreaterThan(-1)
    expect(sideIdx).toBeGreaterThan(baseIdx)
    const sideRule = styleSource.slice(sideIdx, styleSource.indexOf('}', sideIdx) + 1)
    expect(sideRule).toContain('display: flex;')
    expect(sideRule).toContain('align-items: center;')
    expect(sideRule).toContain('justify-content: center;')
  })
})
