import ts from 'typescript'
import { ref } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import { failureReason, trackAddon } from '@portal/portalkit/telemetry'
import { ApiError } from '../api'
import chatSource from './AgentChat.vue?raw'

type TrackEvent = { name: string; props?: Record<string, string> }

function transpile(code: string): string {
  return ts.transpileModule(code, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText
}

function makeSubmitHarness(opts: {
  compact?: boolean
  turnImpl: () => Promise<{ turn: { id: string; status: string }; item?: Record<string, unknown> }>
  trackImpl?: (name: string, props?: Record<string, string>) => void
  isNotReady?: (err: unknown) => boolean
}) {
  const submitSlice = chatSource.match(/\nasync function submitMessage\([\s\S]*?(?=\nasync function send\(\))/)?.[0] ?? ''
  expect(submitSlice).toContain('authority.api.turn')

  const events: TrackEvent[] = []
  const draft = ref('Hello agent')
  const contentParts = ref<unknown[]>([])
  const draftAttachments = ref<unknown[]>([])
  const draftSkills = ref<unknown[]>([])
  const skillLabels = ref<Record<string, string>>({})
  const annotationScope = ref('')
  const pendingAnnotations = ref({ drafts: [] })
  const sending = ref(false)
  const handoffSending = ref(false)
  const attachmentsPending = ref(false)
  const sessionInputReady = ref(true)
  const agentReady = ref(true)
  const composerHasActiveRun = ref(false)
  const harnessBacked = ref(false)
  const acpPlanBinding = ref(null)
  const sessionPlanMode = ref(false)
  const currentDraftKey = ref('d-1')
  const draftScope = ref('scope-1')
  const composerOwnerKey = ref('owner-1')
  const composer = ref(null)
  const sessionID = ref('s-1')
  const sessions = ref([{ id: 's-1', title: 'Test' }])
  const chat = ref({ sessionID: 's-1', session: { id: 's-1' } })
  const chatVersion = ref(0)
  const optimistic = ref<Array<{ id: string; turnID?: string }>>([])
  const receipts = ref(new Map())
  const handoffOptimistic = ref(null)
  const pendingHandoff = ref(null)
  const atBottom = ref(false)
  const user = ref({ id: 'u-1', email: 'u@railgrid.ai' })
  const locallyStartedTurnIDs = new Set<string>()
  const emit = vi.fn()
  const toast = vi.fn()
  const applyItems = vi.fn()
  const applyTurn = vi.fn()

  const ctx = {
    cluster: 'c-1',
    track: opts.trackImpl ?? ((name: string, props?: Record<string, string>) => {
      events.push({ name, props })
    }),
  }
  const api = { cluster: 'c-1', ctx, turn: vi.fn(opts.turnImpl) }
  const props = {
    name: 'workspace-assistant',
    compact: Boolean(opts.compact),
    sideQuestion: undefined,
    activeProject: '',
    pendingProject: '',
    pendingFolder: '',
    allowBtw: false,
    pageContext: undefined,
    pageSkillTags: undefined,
    api,
  }
  const authority = { api, store: {} }

  const compiled = transpile(submitSlice)
  const submitMessage = new Function(
    'props', 'draft', 'draftAttachments', 'draftSkills', 'contentParts', 'isPlanCommandID',
    'inlineMessageParts', 'skillLabels', 'annotationScope', 'emptyAnnotations', 'pendingAnnotations',
    'sendableInlineContent', 'sendableContent', 'ANNOTATION_FALLBACK_PROMPT', 'sending', 'attachmentsPending',
    'sessionInputReady', 'agentReady', 'composerHasActiveRun', 'composerSteerMode', 'waitingOnRunQuestion', 'dockedQuestion', 'resolveApproval', 'effectiveSteerUnsupported', 'toast', 'harnessBacked', 'acpPlanBinding',
    'currentDraftKey', 'sessionPlanMode', 'setPlanMode', 'parseAgentKitActionCommand', 'composerCommands',
    'emit', 'steer', 'typingController', 'captureAuthority', 'newRequestID', 'buildAnnotationSubmission', 'optimistic',
    'user', 'draftScope', 'composerOwnerKey', 'composer', 'sendingDraftKey', 'handoffSending', 'atBottom',
    'sessionID', 'sessions', 'chat', 'resolveSessionProject', 'pageContextEnvelope', 'receipts',
    'handoffOptimistic', 'pendingHandoff', 'scrollToBottom', 'trackAddon', 'locallyStartedTurnIDs',
    'authorityIsCurrent', 'writeChatDraft', 'applyItems', 'applyTurn', 'chatVersion', 'clearPendingTitle',
    'isNotReadyAnswer', 'threadAnnotations', 'setThreadAnnotations', 'notReadyText', 'failureReason',
    'ApiError', 'focusComposer', 'openSession', 'firstSelection', 'skipNextDraftKeyLoad', 'activeProject',
    'setSessionProjectCache', 'emitSessionProjects', 'setSessionFolderCache', 'firstLineTitlePreview',
    'pendingTitles', 'createSessionForDraft', 'pendingSessionID', 'newSessionID', 'draftReasoningEffortByModel',
    'normalizeReasoningEffortMap', 'draftModel', 'isAllowedSessionModel', 'agentDefaultModelName',
    'effectiveDefaultModelName', 'sideQuestionVisibility', 'draftVisibility', 'draftVisibilityCustomized',
    'pendingEdgeWorkspace', 'edgeFolderCatalog', 'stripTransientWorkspaceFields',
    `${compiled}\nreturn submitMessage`,
  )(
    props, draft, draftAttachments, draftSkills, contentParts, () => false,
    () => null, skillLabels, annotationScope, () => ({ drafts: [] }), pendingAnnotations,
    () => '', (t: string) => t.trim(), 'Review annotations', sending, attachmentsPending,
    sessionInputReady, agentReady, composerHasActiveRun, composerHasActiveRun, ref(false), ref(undefined), async () => {}, ref(false), toast, harnessBacked, acpPlanBinding,
    currentDraftKey, sessionPlanMode, async () => true, () => null, ref([]),
    emit, async () => {}, { clearNow: () => {} }, () => authority, () => 'req-1', () => ({ annotations: [], receipts: [] }), optimistic,
    user, draftScope, composerOwnerKey, composer, '', handoffSending, atBottom,
    sessionID, sessions, chat, () => '', () => '', receipts,
    handoffOptimistic, pendingHandoff, () => {}, trackAddon, locallyStartedTurnIDs,
    () => true, () => {}, applyItems, applyTurn, chatVersion, () => {},
    opts.isNotReady ?? (() => false), () => ({ drafts: [] }), () => {}, () => 'Agent is starting', failureReason,
    ApiError, () => {}, () => {}, false, false, ref(''),
    () => {}, () => {}, () => {}, () => '',
    ref({}), async () => { throw new Error('unused') }, ref(''), () => 's-new', ref({}),
    () => ({}), ref(''), () => true, ref(''),
    ref(''), ref('private'), ref('private'), ref(false),
    ref(null), ref(null), (x: unknown) => x,
  ) as () => Promise<boolean>

  return { submitMessage, events, optimistic, draft, locallyStartedTurnIDs, emit, toast, api, applyItems, applyTurn }
}

function makeApprovalHarness(opts: {
  compact?: boolean
  respondImpl: () => Promise<{ id: string; status: string }>
}) {
  const slice = chatSource.match(/async function resolveApproval[\s\S]*?(?=\n\/\/ ---- plan mode)/)?.[0] ?? ''
  expect(slice).toContain('authority.api.respond')

  const events: TrackEvent[] = []
  const props = {
    name: 'workspace-assistant',
    compact: Boolean(opts.compact),
    api: {
      ctx: { track: (name: string, props?: Record<string, string>) => { events.push({ name, props }) } },
      respond: vi.fn(opts.respondImpl),
    },
  }
  const chat = ref({ sessionID: 's-1' })
  const sessionID = ref('s-1')
  const selectingSessionID = ref('')
  const approvalBusy = ref<Record<string, string>>({})
  const chatVersion = ref(0)
  const toast = vi.fn()
  const authority = { api: props.api }

  const compiled = transpile(slice)
  const resolveApproval = new Function(
    'chat', 'approvalBusy', 'sessionID', 'selectingSessionID', 'captureAuthority',
    'replyText', 'props', 'trackAddon', 'authorityIsCurrent', 'applyRequests', 'chatVersion',
    'toast', 'ApiError', 'inboxResolutionFailureMessage',
    `${compiled}\nreturn resolveApproval`,
  )(
    chat, approvalBusy, sessionID, selectingSessionID, () => authority,
    (v: unknown) => String(v ?? ''), props, trackAddon, () => true, () => {}, chatVersion,
    toast, ApiError, () => 'failed',
  ) as (id: string, decision: 'approve' | 'deny' | 'answer', response?: unknown, optionID?: string) => Promise<void>

  return { resolveApproval, events, toast, api: props.api }
}

function runTerminalTurnLoop(opts: {
  compact?: boolean
  turns: Array<{ id: string; status: string; error?: { message?: string } }>
  locallyStarted: string[]
  seenTerminal?: Set<string>
}) {
  const loopSlice = chatSource.match(/\n  for \(const t of state\.turns\.values\(\)\) \{\n    if \(\(t\.status !== 'completed'[\s\S]*?(?=\n  for \(const req of pendingRequests\(state\)\))/)?.[0] ?? ''
  expect(loopSlice).toContain('seenTerminalTurnIDs')

  const events: TrackEvent[] = []
  const seenTerminalTurnIDs = opts.seenTerminal ?? new Set<string>()
  const locallyStartedTurnIDs = new Set(opts.locallyStarted)
  const state = {
    turns: new Map(opts.turns.map(t => [t.id, t])),
    items: new Map(),
  }
  const props = {
    name: 'workspace-assistant',
    compact: Boolean(opts.compact),
    sideQuestion: undefined,
    api: { ctx: { track: (name: string, props?: Record<string, string>) => { events.push({ name, props }) } } },
  }
  const emit = vi.fn()

  const compiled = transpile(loopSlice)
  new Function(
    'state', 'seenTerminalTurnIDs', 'locallyStartedTurnIDs', 'trackAddon', 'props', 'emit', 'id', 'resolvedTitle',
    compiled,
  )(state, seenTerminalTurnIDs, locallyStartedTurnIDs, trackAddon, props, emit, 's-1', 'Test Thread')

  return { events, emit, seenTerminalTurnIDs }
}

describe('AgentChat behavioral telemetry', () => {
  it('emits chat_message_sent with chat/overlay surface on success and ignores throwing track', async () => {
    const openingItem = { id: 'u-t-1', turnID: 't-1', type: 'user_message', status: 'completed', seq: 1, content: 'Hello agent' }
    const chatHarness = makeSubmitHarness({
      compact: false,
      turnImpl: async () => ({ turn: { id: 't-1', status: 'running' }, item: openingItem }),
    })
    expect(await chatHarness.submitMessage()).toBe(true)
    expect(chatHarness.events).toEqual([{ name: 'chat_message_sent', props: { surface: 'chat' } }])
    expect(chatHarness.locallyStartedTurnIDs.has('t-1')).toBe(true)
    expect(chatHarness.applyItems).toHaveBeenCalledWith(expect.objectContaining({ sessionID: 's-1' }), [openingItem])
    expect(chatHarness.applyTurn).toHaveBeenCalledWith(expect.objectContaining({ sessionID: 's-1' }), { id: 't-1', status: 'running' })

    const overlayHarness = makeSubmitHarness({
      compact: true,
      turnImpl: async () => ({ turn: { id: 't-2', status: 'running' } }),
    })
    expect(await overlayHarness.submitMessage()).toBe(true)
    expect(overlayHarness.events).toEqual([{ name: 'chat_message_sent', props: { surface: 'overlay' } }])
    expect(overlayHarness.applyItems).not.toHaveBeenCalled()
    expect(overlayHarness.applyTurn).toHaveBeenCalledWith(expect.objectContaining({ sessionID: 's-1' }), { id: 't-2', status: 'running' })

    const thrown: string[] = []
    const resilient = makeSubmitHarness({
      compact: false,
      turnImpl: async () => ({ turn: { id: 't-3', status: 'running' } }),
      trackImpl: (name) => {
        thrown.push(name)
        throw new Error('telemetry broke')
      },
    })
    expect(await resilient.submitMessage()).toBe(true)
    expect(thrown).toEqual(['chat_message_sent'])
    expect(resilient.optimistic.value).toHaveLength(1)
    expect(resilient.toast).not.toHaveBeenCalled()
  })

  it('emits chat_send_failed with not_ready or HTTP status reason on refusal/failure', async () => {
    const notReadyErr = new ApiError(503, 'not ready')
    const notReady = makeSubmitHarness({
      compact: false,
      turnImpl: async () => { throw notReadyErr },
      isNotReady: (err) => err === notReadyErr,
    })
    expect(await notReady.submitMessage()).toBe(false)
    expect(notReady.events).toEqual([{ name: 'chat_send_failed', props: { surface: 'chat', reason: 'not_ready' } }])
    expect(notReady.emit).toHaveBeenCalledWith('not-ready', 'Agent is starting')

    const serverFail = makeSubmitHarness({
      compact: true,
      turnImpl: async () => { throw new ApiError(500, 'boom') },
    })
    expect(await serverFail.submitMessage()).toBe(false)
    expect(serverFail.events).toEqual([{ name: 'chat_send_failed', props: { surface: 'overlay', reason: 'server' } }])
  })

  it('emits run_finished once only for locally started terminal turns', () => {
    const seenTerminal = new Set<string>()
    const first = runTerminalTurnLoop({
      compact: false,
      turns: [
        { id: 't-hist', status: 'completed' },
        { id: 't-done', status: 'completed' },
        { id: 't-fail', status: 'failed', error: { message: 'secret detail' } },
        { id: 't-int', status: 'interrupted' },
        { id: 't-run', status: 'running' },
      ],
      locallyStarted: ['t-done', 't-fail', 't-int'],
      seenTerminal,
    })

    expect(first.events).toEqual([
      { name: 'run_finished', props: { status: 'completed', surface: 'chat' } },
      { name: 'run_finished', props: { status: 'failed', surface: 'chat' } },
      { name: 'run_finished', props: { status: 'interrupted', surface: 'chat' } },
    ])
    // interrupted must not emit a completion/failure toast notification
    expect(first.emit).toHaveBeenCalledTimes(3)

    // Re-processing the same turns must not duplicate run_finished.
    const second = runTerminalTurnLoop({
      compact: false,
      turns: [
        { id: 't-done', status: 'completed' },
        { id: 't-fail', status: 'failed' },
      ],
      locallyStarted: ['t-done', 't-fail'],
      seenTerminal,
    })
    expect(second.events).toEqual([])
  })

  it('emits approval_resolved on success and not when respond rejects', async () => {
    const ok = makeApprovalHarness({
      compact: true,
      respondImpl: async () => ({ id: 'r-1', status: 'approved' }),
    })
    await ok.resolveApproval('r-1', 'approve')
    await ok.resolveApproval('r-2', 'deny')
    await ok.resolveApproval('r-3', 'answer', 'yes')
    expect(ok.events).toEqual([
      { name: 'approval_resolved', props: { decision: 'approve', surface: 'overlay' } },
      { name: 'approval_resolved', props: { decision: 'deny', surface: 'overlay' } },
      { name: 'approval_resolved', props: { decision: 'answer', surface: 'overlay' } },
    ])

    const fail = makeApprovalHarness({
      compact: false,
      respondImpl: async () => { throw new ApiError(409, 'already', 'already_resolved') },
    })
    await fail.resolveApproval('r-4', 'approve')
    expect(fail.events).toEqual([])
    expect(fail.toast).toHaveBeenCalled()
  })
})
