import ts from 'typescript'
import { computed, effectScope, nextTick, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
const lifecycleState = vi.hoisted(() => ({
  current: null as { mounted: Array<() => void>; beforeUnmount: Array<() => void> } | null,
}))
vi.mock('vue', async importOriginal => {
  const actual = await importOriginal<typeof import('vue')>()
  return {
    ...actual,
    useSSRContext: () => ({ modules: new Set() }),
    onMounted: (fn: () => void) => {
      if (lifecycleState.current) lifecycleState.current.mounted.push(fn)
      else actual.onMounted(fn)
    },
    onBeforeUnmount: (fn: () => void) => {
      if (lifecycleState.current) lifecycleState.current.beforeUnmount.push(fn)
      else actual.onBeforeUnmount(fn)
    },
  }
})
vi.mock('@portal/agentkit/styles', () => ({ ensureAgentUIStyles: () => {} }))
vi.mock('@portal/portalkit/toast', () => ({ toast: vi.fn() }))
vi.mock('@portal/portalkit/confirm', () => ({ confirmDialog: vi.fn(async () => true) }))
vi.mock('dompurify', () => ({ default: { addHook: () => {}, sanitize: (html: string) => html } }))
vi.mock('../projectsApi', async importOriginal => {
  const actual = await importOriginal<typeof import('../projectsApi')>()
  return {
    ...actual,
    deleteProject: vi.fn(async () => {}),
  }
})
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { deleteProject } from '../projectsApi'
import { isSessionProjectUnlinked, syncSessionProjectFromServer } from '../projectAffinity'
import { activeRequestKindForTurn, isWaitingOnQuestion, sessionLabel } from '../types'
import { emptyChatState, pendingRequests } from '../chat/reducer'
import { mergeSessionMonotonic, pickFresherSession } from '@portal/agentkit/thread/sessionFreshness'
import { assistantThreadReadStateStorageKey } from '@portal/agentkit/threadReadState'
import { clearAllThreadCachesForTest, getCachedThread, MAX_SSE_CATCHUP_EVENTS, putCachedThread } from '../chat/threadCache'
import { pathFor } from '../routes'
import { activateAgentWorkbenchTab, enrichWorkbenchForProject } from '../agent-workbench'
import { resetNotificationAudioContextForTest } from '../threadNotifications'
import { draftKey, readChatDraft, writeChatDraft } from '../chat/view'
import { agentReadiness, pickHealthyFallbackAgent, preferredAgentName } from '../readiness'
import ThreadsWorkspace from './ThreadsWorkspace.vue'
import ThreadHoverCard from '../components/ThreadHoverCard.vue'
import ThreadRailItem from '../components/ThreadRailItem.vue'
import workspaceSource from './ThreadsWorkspace.vue?raw'
import railItemSource from '../components/ThreadRailItem.vue?raw'
import rowMenuSource from '../components/ThreadRowMenu.vue?raw'
import projectGroupMenuSource from '../components/ProjectGroupMenu.vue?raw'
import hoverCardSource from '../components/ThreadHoverCard.vue?raw'
import chatSource from './AgentChat.vue?raw'
import chatMessageSource from './ChatMessage.vue?raw'
import agentDetailSource from './AgentDetail.vue?raw'
import workbenchHeaderSource from './AgentWorkbenchHeader.vue?raw'
import workbenchLauncherSource from './AgentWorkbenchLauncher.vue?raw'
import subagentRowSource from '../components/SubagentCallRow.vue?raw'
import subagentViewSource from '../components/SubagentWorkbenchView.vue?raw'
const fsSpec = ['node', 'fs'].join(':')
const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }
const portalStyleSource = readFileSync(new URL('../style.css', import.meta.url), 'utf8')

const filterSlice = workspaceSource.match(
  /const agentFilter =[\s\S]*?(?=\nfunction clearAgentFilter)/,
)?.[0] ?? ''
const activeAgentSlice = workspaceSource.match(
  /const activeAgent = computed[\s\S]*?(?=\nasync function assignSessionFolder)/,
)?.[0] ?? ''
const navSlice = workspaceSource.match(
  /let preserveAnchoredOnNextNav =[\s\S]*?(?=\nfunction selectComposeAgent)/,
)?.[0] ?? ''
const chooseSlice = workspaceSource.match(
  /function selectComposeAgent[\s\S]*?(?=\n\/\/ ---- responsive)/,
)?.[0] ?? ''
const workbenchSlice = workspaceSource.match(
  /function currentThreadReturnPath[\s\S]*?(?=\nwatch\(\(\) => props\.threadId)/,
)?.[0] ?? ''

const compiled = ts.transpileModule(
  `${filterSlice}\n${activeAgentSlice}\n${navSlice}\n${chooseSlice}`,
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function setupThreadsState(initial: { agent?: string; threadId?: string } = {}) {
  const props = reactive<{
    api: { cluster: string; ctx: { user: { id: string } } }
    agent?: string
    threadId?: string
  }>({
    api: { cluster: 'c-1', ctx: { user: { id: 'u-1' } } },
    ...initial,
  })
  const agentsList = ref([
    { metadata: { name: 'general-assistant' }, spec: { displayName: 'General Assistant' } },
    { metadata: { name: 'another-bot' }, spec: { displayName: 'Another Bot' } },
  ])
  const projectsList = ref<Array<{ name: string }>>([])
  const activeEntries = ref<Array<{ agentName: string; agentDisplayName?: string; session: { id: string; settings?: Record<string, unknown>; title?: string } }>>([])
  const settledEntries = ref<Array<{ agentName: string; agentDisplayName?: string; session: { id: string; settings?: Record<string, unknown>; title?: string } }>>([])
  const selectedEntry = ref<{ agentName: string; session: { id: string; settings?: Record<string, unknown> } } | null>(null)
  const defaultAgentName = ref('general-assistant')
  const composeAgent = ref('general-assistant')
  const userPickedComposeAgent = ref(false)
  const lastUsedAgentKey = ref('k:last')
  const railOpen = ref(true)
  const narrowViewport = ref(false)
  const emit = vi.fn((_ev: string, route: { agent?: string; threadID?: string }) => {
    props.agent = route.agent
    props.threadId = route.threadID
  })
  const clearHoverCard = vi.fn()
  const chatRefValue = { startNewChat: vi.fn(), applyDraft: vi.fn() }
  const takePendingProjectHandoff = vi.fn(() => undefined)
  const takePendingProjectTabHandoff = vi.fn(() => undefined)
  const takeNewProjectDraftHandoff = vi.fn(() => undefined)
  const hasNewProjectDraftHandoff = vi.fn(() => false)
  const agentReadyToMount = ref(true)
  const drilledChild = ref<unknown>(null)
  const entryTitle = (entry: { session: { title?: string; id: string } }) => entry.session.title?.trim() || entry.session.id

  const state = new Function(
    'computed', 'ref', 'watch',
    'props', 'agentsList', 'projectsList', 'activeEntries', 'settledEntries', 'selectedEntry',
    'defaultAgentName', 'composeAgent', 'userPickedComposeAgent', 'lastUsedAgentKey', 'railOpen', 'narrowViewport', 'mobileViewport',
    'emit', 'clearHoverCard', 'drilledChild', 'resolveSessionProject', 'touchedProjectsFromSession', 'normalizeProjectList', 'entryTitle', 'takePendingProjectHandoff', 'takePendingProjectTabHandoff', 'takeNewProjectDraftHandoff', 'hasNewProjectDraftHandoff', 'agentReadyToMount',
    'draftKey', 'readChatDraft', 'writeChatDraft', 'agentReadiness', 'pickHealthyFallbackAgent',
    `${compiled}
    return {
      agentFilter, filterMenuOpen, filterBtnRef, chooseAgentFilter,
      activeAgent, activeProjectName, activeThreadProjects, anchoredProjectName, pendingFolder, pendingProject, sessionProjectName, sessionProjects,
      selectThread, startNewThread, startNewProjectThread, selectComposeAgent, chatRef, clearHoverCard,
    }`,
  )(
    computed, ref, watch,
    props, agentsList, projectsList, activeEntries, settledEntries, selectedEntry,
    defaultAgentName, composeAgent, userPickedComposeAgent, lastUsedAgentKey, railOpen, narrowViewport, ref(false),
    emit, clearHoverCard, drilledChild, () => '', () => [], (list: string[]) => list, entryTitle, takePendingProjectHandoff, takePendingProjectTabHandoff, takeNewProjectDraftHandoff, hasNewProjectDraftHandoff, agentReadyToMount,
    draftKey, readChatDraft, writeChatDraft, agentReadiness, pickHealthyFallbackAgent,
  )
  state.chatRef.value = chatRefValue

  return { props, agentsList, composeAgent, emit, chatRefValue, takeNewProjectDraftHandoff, hasNewProjectDraftHandoff, ...state }
}

describe('ThreadsWorkspace agent filter and composer state', () => {
  it('pre-selects & filters on threads/~agent/<name> without locking the composer agent dropdown', async () => {
    const s = setupThreadsState({ agent: 'another-bot' })
    expect(s.agentFilter.value).toBe('another-bot')
    expect(s.composeAgent.value).toBe('another-bot')
    expect(s.activeAgent.value).toBe('another-bot')

    // Switching agent via unified composer menu when no thread is open must switch activeAgent.
    s.selectComposeAgent('general-assistant')
    expect(s.composeAgent.value).toBe('general-assistant')
    expect(s.activeAgent.value).toBe('general-assistant')

    // With an active thread open, activeAgent stays bound to the open thread's agent.
    s.props.agent = 'another-bot'
    s.props.threadId = 't-1'
    await Promise.resolve()
    expect(s.activeAgent.value).toBe('another-bot')
  })

  it('preserves pendingFolder and pendingProject when starting a new thread while filtered and viewing a thread', async () => {
    const s = setupThreadsState({ agent: 'another-bot' })
    s.props.threadId = 't-1'
    await Promise.resolve()

    s.startNewThread('hello')
    await Promise.resolve()
    expect(s.props.threadId).toBeUndefined()
    expect(s.props.agent).toBe('another-bot')
    expect(s.agentFilter.value).toBe('another-bot')
    expect(s.pendingFolder.value).toBe('hello')

    s.props.threadId = 't-2'
    await Promise.resolve()
    s.startNewProjectThread('the-cat-club')
    await Promise.resolve()
    expect(s.props.threadId).toBeUndefined()
    expect(s.props.agent).toBe('another-bot')
    expect(s.pendingProject.value).toBe('the-cat-club')
    expect(s.composeAgent.value).toBe('another-bot')
  })

  it('switches to default assistant before consuming a New Project draft handoff on remount', async () => {
    const s = setupThreadsState({ agent: 'another-bot' })
    expect(s.activeAgent.value).toBe('another-bot')
    s.hasNewProjectDraftHandoff.mockImplementation(() => true)
    s.takeNewProjectDraftHandoff.mockReturnValueOnce('Create a new project ')
    s.props.agent = undefined
    s.props.threadId = 't-prev'
    await Promise.resolve()
    s.props.threadId = undefined
    await Promise.resolve()
    await Promise.resolve()
    expect(s.composeAgent.value).toBe('general-assistant')
    expect(s.agentFilter.value).toBe('')
    expect(s.activeAgent.value).toBe('general-assistant')
    expect(s.chatRefValue.applyDraft).toHaveBeenCalledWith('Create a new project ')
  })

  it('clears agentFilter when navigating from an open thread back to plain threads', async () => {
    const s = setupThreadsState({ agent: 'another-bot' })
    expect(s.agentFilter.value).toBe('another-bot')
    s.props.threadId = 't-1'
    await Promise.resolve()
    expect(s.agentFilter.value).toBe('another-bot')

    s.props.agent = undefined
    s.props.threadId = undefined
    await Promise.resolve()
    expect(s.agentFilter.value).toBe('')
  })

  it('annotates readiness in composerAgentChoices and falls back cleanly on initial load and + New thread', async () => {
    const readyConditions = [
      { type: 'Ready', status: 'True', observedGeneration: 1 },
      { type: 'PermissionsReady', status: 'True', observedGeneration: 1 },
    ]
    const waitingAgent = {
      metadata: { name: 'waiting-bot', generation: 1 },
      spec: { displayName: 'Waiting Bot', runtime: { type: 'Harness', harness: { harness: 'antigravity' } } },
      status: { conditions: [] },
    }
    const blockedAgent = {
      metadata: { name: 'blocked-bot', generation: 1 },
      spec: { displayName: 'Blocked Bot', runtime: { type: 'Model', model: { modelRef: { name: 'missing-model' } } } },
      status: {
        conditions: [
          { type: 'IdentityReady', status: 'True', observedGeneration: 1 },
          { type: 'PermissionsReady', status: 'True', observedGeneration: 1 },
          { type: 'ModelUsable', status: 'False', reason: 'NotFound', message: 'Model missing', observedGeneration: 1 },
          { type: 'Ready', status: 'False', reason: 'NotReady', observedGeneration: 1 },
        ],
      },
    }
    const healthyAgent = {
      metadata: { name: 'healthy-bot', generation: 1 },
      spec: { displayName: 'Healthy Bot', runtime: { type: 'Model', model: { modelRef: { name: 'gpt' } } } },
      status: { conditions: readyConditions },
    }

    const storage = new Map<string, string>()
    const originalStorage = globalThis.localStorage
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      value: {
        getItem: (k: string) => storage.get(k) ?? null,
        setItem: (k: string, v: string) => { storage.set(k, v) },
        removeItem: (k: string) => { storage.delete(k) },
        clear: () => { storage.clear() },
      },
    })

    const makeSetup = (agents: unknown[], propsOverride: Record<string, unknown> = {}) => {
      const scope = effectScope()
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => (agents as Array<{ metadata: { name: string } }>).find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-fallback',
        ctx: { cluster: 'c-fallback', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async () => ({ items: [] })),
      }
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const state = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: undefined, threadId: undefined, ...propsOverride },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        composeAgent: { value: string }
        composerAgentChoices: { value: Array<{ name: string; ready?: boolean; statusLabel?: string; statusMessage?: string }> }
      }
      return { scope, state }
    }

    try {
      const lastKey = 'railgrid:agents:threads:last-agent:c-fallback'

      // 1. composerAgentChoices annotates waiting/blocked agents while leaving ready agents clean.
      //    Initial load with unready saved agent falls back to healthy-bot.
      storage.set(lastKey, 'waiting-bot')
      const m1 = makeSetup([waitingAgent, blockedAgent, healthyAgent])
      try {
        expect(m1.state.composeAgent.value).toBe('healthy-bot')
        const byName = new Map(m1.state.composerAgentChoices.value.map(c => [c.name, c]))
        expect(byName.get('waiting-bot')).toMatchObject({ ready: false, statusLabel: 'Setting up', statusMessage: 'Setting up the agent’s identity…' })
        expect(byName.get('blocked-bot')).toMatchObject({ ready: false, statusLabel: 'Not ready', statusMessage: 'Model missing' })
        expect(byName.get('healthy-bot')?.ready).toBeUndefined()
      } finally {
        m1.scope.stop()
      }

      // 2. When no agent is ready, keep the saved agent.
      storage.set(lastKey, 'blocked-bot')
      const m2 = makeSetup([waitingAgent, blockedAgent])
      try {
        expect(m2.state.composeAgent.value).toBe('blocked-bot')
      } finally {
        m2.scope.stop()
      }

      // 3. Explicit props.agent is respected even if unready.
      const m3 = makeSetup([waitingAgent, healthyAgent], { agent: 'waiting-bot' })
      try {
        expect(m3.state.composeAgent.value).toBe('waiting-bot')
      } finally {
        m3.scope.stop()
      }

      // 4. startNewThread and startNewProjectThread switch off an unready composeAgent when unfiltered,
      //    do not overwrite the persisted lastUsedAgentKey, skip startNewChat on the unmounting
      //    AgentChat instance, and honor agentFilter when set.
      const s = setupThreadsState()
      s.agentsList.value = [waitingAgent, healthyAgent] as unknown as typeof s.agentsList.value
      storage.set('k:last', 'waiting-bot')
      s.composeAgent.value = 'waiting-bot'
      s.agentFilter.value = ''
      s.chatRefValue.startNewChat.mockClear()
      s.startNewThread()
      expect(s.composeAgent.value).toBe('healthy-bot')
      expect(storage.get('k:last')).toBe('waiting-bot')
      expect(s.chatRefValue.startNewChat).not.toHaveBeenCalled()

      // Even after an explicit user pick of an unready agent, + New thread escapes in-session
      // without overwriting the saved last-used preference in localStorage.
      s.selectComposeAgent('waiting-bot')
      expect(s.composeAgent.value).toBe('waiting-bot')
      expect(storage.get('k:last')).toBe('waiting-bot')
      s.chatRefValue.startNewChat.mockClear()
      s.startNewThread()
      expect(s.composeAgent.value).toBe('healthy-bot')
      expect(storage.get('k:last')).toBe('waiting-bot')
      expect(s.chatRefValue.startNewChat).not.toHaveBeenCalled()

      // Staying on the already-ready agent still calls startNewChat.
      s.startNewThread()
      expect(s.chatRefValue.startNewChat).toHaveBeenCalledTimes(1)

      s.composeAgent.value = 'waiting-bot'
      s.agentFilter.value = 'waiting-bot'
      s.chatRefValue.startNewChat.mockClear()
      s.startNewThread()
      expect(s.composeAgent.value).toBe('waiting-bot')
      expect(s.chatRefValue.startNewChat).toHaveBeenCalledTimes(1)

      // startNewProjectThread shares the same fallback behavior.
      s.composeAgent.value = 'waiting-bot'
      s.agentFilter.value = ''
      s.chatRefValue.startNewChat.mockClear()
      s.startNewProjectThread('my-proj')
      expect(s.composeAgent.value).toBe('healthy-bot')
      expect(s.chatRefValue.startNewChat).not.toHaveBeenCalled()

      s.composeAgent.value = 'waiting-bot'
      s.agentFilter.value = 'waiting-bot'
      s.chatRefValue.startNewChat.mockClear()
      s.startNewProjectThread('my-proj')
      expect(s.composeAgent.value).toBe('waiting-bot')
      expect(s.chatRefValue.startNewChat).toHaveBeenCalledTimes(1)
    } finally {
      Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: originalStorage })
    }
  })

  it('routes agent config/runs/skills out of /threads with fromThread and avoids fabricating sessions on onSessionChange', () => {
    const compiledWorkbench = ts.transpileModule(workbenchSlice, {
      compilerOptions: { target: ts.ScriptTarget.ES2020 },
    }).outputText
    const workbench = ref({ tabs: [{ id: 'launcher', kind: 'launcher' }], activeTabID: 'launcher' })
    const workspaceOpen = ref(false)
    const activeAgent = ref('another-bot')
    const activeSessionID = ref('sess-123')
    const activeProjectName = ref('')
    const activeEntries = ref<Array<{ agentName: string; agentDisplayName: string; session: { id: string; title?: string } }>>([])
    const settledEntries = ref<Array<{ agentName: string; agentDisplayName: string; session: { id: string; title?: string } }>>([])
    const pendingProject = ref('my-proj')
    const pendingFolder = ref('my-folder')
    const agentsList = ref([{ metadata: { name: 'another-bot' }, spec: { displayName: 'Another Bot' } }])
    const loadAllThreads = vi.fn()
    const setSessionProjectCache = vi.fn()
    const setSessionFolderCache = vi.fn()
    const emit = vi.fn()
    const navigateTo = vi.fn(() => true)
    const pendingTitles = ref<Record<string, string>>({})
    const clearPendingTitle = (id: string) => {
      if (!(id in pendingTitles.value)) return
      const next = { ...pendingTitles.value }
      delete next[id]
      pendingTitles.value = next
    }
    const hooks = new Function(
      'emit', 'workbench', 'workspaceOpen', 'activeAgent', 'displayedChatAgent', 'activeSessionID', 'activeProjectName',
      'activeEntries', 'settledEntries', 'pendingProject', 'pendingFolder', 'agentsList',
      'props', 'userKey', 'loadAllThreads', 'setSessionProjectCache', 'syncSessionProjectFromServer', 'setSessionFolderCache',
      'openAgentWorkbenchTab', 'isProjectWorkbenchTab', 'pathFor',
      'pendingTitles', 'clearPendingTitle', 'mobileComposeView',
      `${compiledWorkbench}
      return { handleChatNavigate, openAgentConfigFromWorkbench, currentThreadReturnPath, onSessionChange, onSessionCreated }`,
    )(
      emit, workbench, workspaceOpen, activeAgent, activeAgent, activeSessionID, activeProjectName,
      activeEntries, settledEntries, pendingProject, pendingFolder, agentsList,
      { api: { cluster: 'c-1', ctx: { navigateTo } } }, ref('u-1'), loadAllThreads, setSessionProjectCache, setSessionProjectCache, setSessionFolderCache,
      (wb: { tabs: unknown[]; activeTabID: string }, tab: string) => ({ ...wb, activeTabID: tab }),
      (tab: string) => ['preview', 'code', 'publishing', 'history', 'integrations', 'project-settings'].includes(tab),
      pathFor,
      pendingTitles, clearPendingTitle, ref(false),
    )

    // onSessionChange on an uncached deep-linked session must NOT fabricate a fake entry or clobber pending caches.
    hooks.onSessionChange({ id: 'existing-deep-link', title: 'Deep linked' })
    expect(activeEntries.value).toEqual([])
    expect(pendingProject.value).toBe('my-proj')

    // onSessionCreated DOES insert an optimistic entry and clear pending state.
    hooks.onSessionCreated({ id: 's-new', title: 'Hello world', agent: 'another-bot', project: 'my-proj', folder: '' })
    expect(activeEntries.value).toHaveLength(1)
    expect(activeEntries.value[0].session.id).toBe('s-new')
    expect(activeEntries.value[0].session.title).toBeUndefined()
    expect(pendingTitles.value['s-new']).toBe('Hello world')
    expect(pendingProject.value).toBe('')
    expect(pendingFolder.value).toBe('')
    expect(setSessionProjectCache).toHaveBeenCalledWith('c-1', 'another-bot', { id: 's-new', settings: { project: 'my-proj' } })

    // Provisional local preview updates do not write into server session.title or clear pendingTitles.
    hooks.onSessionChange({ id: 's-new', title: 'Hello world', provisional: true })
    expect(activeEntries.value[0].session.title).toBeUndefined()
    expect(pendingTitles.value['s-new']).toBe('Hello world')

    // Non-provisional server confirmation with the same text (e.g. FirstLine fallback or manual rename) promotes to session.title.
    hooks.onSessionChange({ id: 's-new', title: 'Hello world', provisional: false })
    expect(activeEntries.value[0].session.title).toBe('Hello world')
    expect(pendingTitles.value['s-new']).toBeUndefined()

    // Subsequent server-generated title updates session.title cleanly.
    hooks.onSessionChange({ id: 's-new', title: 'Concise LLM Title', provisional: false })
    expect(activeEntries.value[0].session.title).toBe('Concise LLM Title')
    expect(pendingTitles.value['s-new']).toBeUndefined()

    // Non-provisional fallback to 'New chat' (e.g. failed first turn) clears pending preview without writing 'New chat'.
    hooks.onSessionCreated({ id: 's-fail', title: 'Unsent prompt', agent: 'another-bot', project: '', folder: '' })
    expect(pendingTitles.value['s-fail']).toBe('Unsent prompt')
    hooks.onSessionChange({ id: 's-fail', title: 'New chat', provisional: false })
    expect(pendingTitles.value['s-fail']).toBeUndefined()
    expect(activeEntries.value.find(e => e.session.id === 's-fail')?.session.title).toBeUndefined()

    // handleChatNavigate routes runs, config, and skills out to AgentManageView with fromThread.
    const expectedFrom = encodeURIComponent('/addons/agents/threads/another-bot/sess-123')
    hooks.handleChatNavigate({ kind: 'agent', name: 'another-bot', tab: 'runs', runID: 'run-42' })
    expect(navigateTo).toHaveBeenCalledWith(
      { addon: 'agents', path: `agents/another-bot/runs/run-42?fromThread=${expectedFrom}` },
      undefined,
    )
    expect(workspaceOpen.value).toBe(false)

    hooks.handleChatNavigate({ kind: 'run', id: 'run-99' })
    expect(navigateTo).toHaveBeenCalledWith(
      { addon: 'agents', path: `agents/another-bot/runs/run-99?fromThread=${expectedFrom}` },
      undefined,
    )

    hooks.openAgentConfigFromWorkbench('config')
    expect(navigateTo).toHaveBeenCalledWith(
      { addon: 'agents', path: `agents/another-bot/config?fromThread=${expectedFrom}` },
      undefined,
    )

    // Ignoring project-only tab when no project is bound.
    hooks.handleChatNavigate({ kind: 'agent', name: 'another-bot', tab: 'preview' })
    expect(workbench.value.activeTabID).toBe('launcher')
  })

  it('keeps /threads workbench thread-scoped, hides duplicate +, and configures Violet Circuit palette launcher', () => {
    // AgentWorkbenchHeader hides the strip '+' launcher button when a launcher tab is already open.
    expect(workbenchHeaderSource).toContain("const showLauncherButton = computed(() => !props.tabs.some(tab => tab.kind === 'launcher'))")
    expect(workbenchHeaderSource).toContain(':launcher="showLauncherButton"')

    // ThreadsWorkspace does not mount agent-admin panels; it only follows toolConnections when a project workbench is open.
    expect(workspaceSource).not.toContain('<AgentConfig')
    expect(workspaceSource).not.toContain('<AgentSkillsWorkbench')
    expect(workspaceSource).not.toContain('<Activity')
    expect(workspaceSource).not.toContain('<RunDetail')
    expect(workspaceSource).not.toContain('const WORKBENCH_SLICES')
    expect(workspaceSource).toContain("const PROJECT_WORKBENCH_SLICES: SliceKey[] = ['toolConnections']")
    expect(workspaceSource).toContain('@open-skills="openSkillsRoute"')
    expect(workspaceSource).toContain('@configure-agent="openAgentConfigFromWorkbench"')
    expect(workspaceSource).toContain("navigateWithThreadReturn({ kind: 'agent', name: activeAgent, tab: 'config' })")
    expect(workspaceSource).toContain('return `/addons/agents/${pathFor({ kind: \'threads\', agent: activeAgent.value, threadID: activeSessionID.value || undefined })}`')

    // AgentWorkbenchLauncher uses Violet Circuit palette mode with flattened Workspace/Project/Side Questions/Artifacts groups, quiet Open badges, and an explicit settings button.
    expect(workspaceSource).toContain(":active=\"workbenchVisible && workbenchTab === 'launcher'\"")
    expect(workspaceSource).toContain(':tabs="workbench.tabs"')
    expect(workspaceSource).toContain('@select-existing-tab="selectWorkbenchLauncherExistingTab"')
    expect(workspaceSource).toContain('@close-workbench="closeWorkbench"')
    expect(workspaceSource).toContain('@dismiss="dismissWorkbenchLauncher"')
    expect(workspaceSource).toContain('dismissAgentWorkbenchLauncher')
    expect(workspaceSource).toContain('selectAgentWorkbenchLauncherExistingTab')
    expect(workbenchLauncherSource).toContain('variant="palette"')
    expect(workbenchLauncherSource).toContain('hide-header')
    expect(workbenchLauncherSource).toContain('auto-focus')
    expect(workbenchLauncherSource).not.toContain('existing-tabs=')
    expect(workbenchLauncherSource).not.toContain('__drill:project-settings__')
    expect(workbenchLauncherSource).toContain("group: 'Artifacts'")
    expect(workbenchLauncherSource).toContain("group: 'Side Questions'")
    expect(workbenchLauncherSource).toContain('k-ai-launcher__configure-btn')
    expect(workbenchLauncherSource).toContain('k-ai-launcher__configure-icon')
    expect(workbenchLauncherSource).toContain('k-ai-launcher__configure-label')
    expect(workbenchLauncherSource).toContain('k-ai-launcher__configure-arrow')
    expect(workbenchLauncherSource).toContain('Settings')
    expect(workbenchLauncherSource).toContain('__configure-agent__:')
    expect(workbenchLauncherSource).toContain('ArrowUpRight')
    expect(workbenchLauncherSource).toContain('includeAgentTabs: false')
    expect(workbenchLauncherSource).toContain('Filter tools, artifacts, and subagents…')
    expect(workbenchLauncherSource).not.toContain('Search tabs, files and more')

    // Regression: launcher search matches admin keywords strictly with canonical tab titles, unifies Side Questions, caps unfiltered sections, formats subagent duration, and avoids duplicating open subagents.
    const launcherScript = workbenchLauncherSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
    const compiledLauncher = ts.transpileModule(
      launcherScript
        .replace(/^import\s+(?:type\s+)?(?:\{[\s\S]*?\}|[^\n]+)\s+from\s+['"][^'"]+['"]\s*;?\s*$/gm, '')
        .replace(/^export\s+interface\s+[\s\S]*?^\}/gm, ''),
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText
    const makeLauncherState = (overrides: Record<string, unknown> = {}) => {
      const emits: Array<{ event: string; args: unknown[] }> = []
      const props = reactive({
        tabs: [
          { id: 'preview', kind: 'preview', title: 'Preview', closeable: true },
          { id: 'subagent:sub-1', kind: 'subagent', title: 'Researcher', closeable: true, subagent: { parentSessionId: 's1', subagentId: 'sub-1', title: 'Researcher' } },
          { id: 'launcher', kind: 'launcher', title: 'New tab', closeable: true },
        ],
        active: true,
        projectName: 'customer-portal',
        hasEdgeWorkspace: false,
        agentName: 'Workspace Assistant',
        canCreateSideQuestion: true,
        sideQuestions: [],
        uiMocks: [],
        subagents: [{ id: 'sub-1', role: 'Researcher', status: 'completed', stepCount: 3, durationMS: 12000 }],
        includeAgentTabs: false,
        canConfigureAgent: true,
        supportsArtifacts: true,
        ...overrides,
      })
      const dummyIcon = { name: 'DummyIcon' }
      const icons = new Proxy({}, { get: () => dummyIcon })
      const builtIn: Record<string, { id: string; kind: string; title: string; subtitle: string; closeable: boolean }> = {
        preview: { id: 'preview', kind: 'preview', title: 'Preview', subtitle: 'Live dev runtime', closeable: true },
        code: { id: 'code', kind: 'code', title: 'Code', subtitle: 'Browse files', closeable: true },
        publishing: { id: 'publishing', kind: 'publishing', title: 'Publishing', subtitle: 'Deploy project', closeable: true },
        history: { id: 'history', kind: 'history', title: 'History', subtitle: 'Git history', closeable: true },
        integrations: { id: 'integrations', kind: 'integrations', title: 'Integrations', subtitle: 'Manage access', closeable: true },
        'project-settings': { id: 'project-settings', kind: 'project-settings', title: 'Project Settings', subtitle: 'Name, visibility & thread link', closeable: true },
        config: { id: 'config', kind: 'config', title: 'Config', subtitle: 'Edit instructions', closeable: true },
        tools: { id: 'tools', kind: 'tools', title: 'Tools', subtitle: 'Tool connections', closeable: true },
        automation: { id: 'automation', kind: 'automation', title: 'Schedules & triggers', subtitle: 'When it runs', closeable: true },
        runs: { id: 'runs', kind: 'runs', title: 'Runs', subtitle: 'Past runs', closeable: true },
        skills: { id: 'skills', kind: 'skills', title: 'Skills', subtitle: 'Choose the skills the agent uses', closeable: true },
      }
      const state = new Function(
        'computed', 'ref', 'watch', 'defineProps', 'defineEmits', 'withDefaults',
        'AlertCircle', 'ArrowUpRight', 'Ban', 'CheckCircle2', 'ChevronDown',
        'GitMerge', 'GitPullRequest', 'GitPullRequestClosed', 'GitPullRequestDraft',
        'Loader2', 'MessageSquare',
        'formatPullRequestNumber', 'pullRequestStateLabel',
        'AGENT_WORKBENCH_ORDER', 'EDGE_WORKSPACE_WORKBENCH_ORDER', 'PRIMARY_PROJECT_WORKBENCH_ORDER',
        'PROJECT_WORKBENCH_ORDER', 'SECONDARY_PROJECT_WORKBENCH_ORDER',
        'agentWorkbenchIcons', 'canonicalAgentWorkbenchTab',
        `${compiledLauncher}
        return { query, suggestedItems, hasAnyUnfilteredItems, searchPlaceholder, searchLabel, canDismiss, select }`,
      )(
        computed, ref, watch,
        () => props,
        () => (event: string, ...args: unknown[]) => { emits.push({ event, args }) },
        (p: unknown) => p,
        dummyIcon, dummyIcon, dummyIcon, dummyIcon, dummyIcon,
        dummyIcon, dummyIcon, dummyIcon, dummyIcon,
        dummyIcon, dummyIcon,
        (pr: { provider: string; number: number }) => pr.provider === 'gitlab' ? `!${pr.number}` : `#${pr.number}`,
        (state?: string) => state ? state[0].toUpperCase() + state.slice(1) : undefined,
        ['config', 'tools', 'automation', 'runs', 'skills'],
        ['code'],
        ['preview', 'code', 'publishing', 'history'],
        ['preview', 'code', 'publishing', 'history', 'integrations', 'project-settings'],
        ['integrations', 'project-settings'],
        icons,
        (kind: string) => builtIn[kind],
      ) as {
        query: { value: string }
        suggestedItems: { value: Array<{ id: string; title: string; subtitle?: string; meta?: string; group?: string; badge?: string; badgeTone?: string; badgeSrPrefix?: string; iconTone?: string; trailing?: string; subtle?: boolean }> }
        hasAnyUnfilteredItems: { value: boolean }
        searchPlaceholder: { value: string }
        searchLabel: { value: string }
        canDismiss: { value: boolean }
        select: (id: string) => void
      }
      return { state, emits }
    }

    const { state, emits } = makeLauncherState()
    // Root groups flatten Project Settings & Integrations under Project, unify New Side Question under Side Questions, and mark open Preview tab with quiet Open badge.
    const previewItem = state.suggestedItems.value.find(i => i.id === 'preview')
    expect(previewItem?.badge).toBe('Open')
    expect(previewItem?.badgeTone).toBe('muted')
    expect(previewItem?.badgeSrPrefix).toBe('Currently')
    expect(previewItem?.group).toBe('Workspace')
    expect(state.suggestedItems.value.find(i => i.id === 'integrations')?.group).toBe('Project')
    expect(state.suggestedItems.value.find(i => i.id === 'project-settings')?.group).toBe('Project')
    expect(state.suggestedItems.value.find(i => i.id === '__new-side-question__')?.group).toBe('Side Questions')
    expect(state.canDismiss.value).toBe(true)

    // Subagent durationMS is formatted into meta.
    expect(state.suggestedItems.value.find(i => i.id === 'open-existing:subagent:sub-1')?.meta).toBe('Completed · 3 steps · 12s')

    // Searching "pr" should match Preview/Project Settings, NOT falsely trigger Configure agent via "approval".
    state.query.value = 'pr'
    expect(state.suggestedItems.value.some(i => i.id.startsWith('__configure-agent__:'))).toBe(false)
    expect(state.suggestedItems.value.some(i => i.id === 'preview')).toBe(true)

    // Searching "sk" triggers canonical Skills row in its own Agent group routing to skills.
    state.query.value = 'sk'
    const fallback = state.suggestedItems.value.find(i => i.id === '__configure-agent__:skills')
    expect(fallback).toBeDefined()
    expect(fallback?.title).toBe('Skills')
    expect(fallback?.meta).toBe('Agent settings')
    expect(fallback?.group).toBe('Agent')
    expect(fallback?.trailing).toBe('external')
    state.select('__configure-agent__:skills')
    expect(emits).toContainEqual({ event: 'configure-agent', args: ['skills'] })

    // Open subagent tab is NOT duplicated during search and carries quiet Open badge + semantic iconTone.
    state.query.value = 'research'
    const openSub = state.suggestedItems.value.filter(i => i.id === 'open-existing:subagent:sub-1')
    expect(openSub).toHaveLength(1)
    expect(openSub[0].badge).toBe('Open')
    expect(openSub[0].badgeTone).toBe('muted')
    expect(openSub[0].iconTone).toBe('success')
    expect(state.suggestedItems.value.filter(i => i.id === 'open-sa:sub-1')).toHaveLength(0)

    // Capping unfiltered dynamic sections at 4 items with an inline "Show all N" disclosure option.
    const capped = makeLauncherState({
      uiMocks: [1, 2, 3, 4, 5, 6].map(n => ({ id: `m-${n}`, title: `Mock ${n}` })),
    }).state
    expect(capped.suggestedItems.value.filter(i => i.group === 'Artifacts')).toHaveLength(5) // 4 mocks + Show all
    expect(capped.suggestedItems.value.find(i => i.id === '__expand__:artifacts')?.subtle).toBe(true)
    capped.select('__expand__:artifacts')
    expect(capped.suggestedItems.value.filter(i => i.group === 'Artifacts')).toHaveLength(6)

    // Pure-chat 0-item state hides search and sets canDismiss false when launcher is the sole tab.
    const empty = makeLauncherState({
      tabs: [{ id: 'launcher', kind: 'launcher', title: 'New tab', closeable: false }],
      projectName: undefined,
      hasEdgeWorkspace: false,
      canCreateSideQuestion: false,
      subagents: [],
    }).state
    expect(empty.hasAnyUnfilteredItems.value).toBe(false)
    expect(empty.canDismiss.value).toBe(false)

    // AgentDetail placeholder omits "artifacts" when supportsArtifacts is false.
    const agentDetail = makeLauncherState({
      includeAgentTabs: true,
      supportsArtifacts: false,
    }).state
    expect(agentDetail.searchPlaceholder.value).not.toContain('artifacts')
    expect(agentDetail.searchLabel.value).not.toContain('artifacts')

    // Counted Pull Requests group renders, filters, caps at 4 items, expands, and emits open-pull-request.
    const prItem = {
      key: 'github:github.com/railgrid/railgrid#1412',
      url: 'https://github.com/railgrid/railgrid/pull/1412',
      provider: 'github',
      host: 'github.com',
      owner: 'railgrid',
      repo: 'railgrid',
      number: 1412,
      title: 'feat(edges,portal): remove single-edge limit',
      state: 'merged',
    }
    const { state: prState, emits: prEmits } = makeLauncherState({ pullRequests: [prItem] })
    const prOption = prState.suggestedItems.value.find(i => i.id === `open-pr:${prItem.key}`)
    expect(prOption).toMatchObject({
      group: 'Pull Requests',
      title: '#1412 feat(edges,portal): remove single-edge limit',
      subtitle: 'railgrid/railgrid',
      meta: 'Merged',
      iconTone: 'accent',
      trailing: 'external',
    })
    prState.query.value = '1412'
    expect(prState.suggestedItems.value.some(i => i.id === `open-pr:${prItem.key}`)).toBe(true)
    prState.select(`open-pr:${prItem.key}`)
    expect(prEmits).toContainEqual({ event: 'open-pull-request', args: [prItem] })

    const manyPRs = [1, 2, 3, 4, 5, 6].map(n => ({
      ...prItem,
      key: `github:github.com/railgrid/railgrid#${1400 + n}`,
      url: `https://github.com/railgrid/railgrid/pull/${1400 + n}`,
      number: 1400 + n,
      title: `PR ${n}`,
    }))
    const cappedPRs = makeLauncherState({ pullRequests: manyPRs }).state
    expect(cappedPRs.suggestedItems.value.filter(i => i.group === 'Pull Requests')).toHaveLength(5)
    expect(cappedPRs.suggestedItems.value.find(i => i.id === '__expand__:pull-requests')?.subtle).toBe(true)
    cappedPRs.select('__expand__:pull-requests')
    expect(cappedPRs.suggestedItems.value.filter(i => i.group === 'Pull Requests')).toHaveLength(6)
  })

  it('guards 0-agent empty state, agentless threads/<id> loading, unresolved threads, agent load errors, workbenchVisible, and submitNewFolder', async () => {
    const defaultSlice = workspaceSource.match(/const defaultAgentName = computed[\s\S]*?(?=\n\/\/ ---- aggregate)/)?.[0] ?? ''
    const mountSlice = workspaceSource.match(/const resolvingThreadAgent = computed[\s\S]*?(?=\nconst activeAgent = computed)/)?.[0] ?? ''
    const folderSlice = workspaceSource.match(/const newFolderOpen =[\s\S]*?(?=\nfunction toggleGroup)/)?.[0] ?? ''
    const compiledExtra = ts.transpileModule(
      `${defaultSlice}\n${mountSlice}\n${folderSlice}`,
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText

    const props = reactive<{
      api: { cluster: string }
      store: { agents: { hasSnapshot: boolean; loaded: boolean; error: string | null } }
      agent?: string
      threadId?: string
    }>({
      api: { cluster: 'c-1' },
      store: { agents: { hasSnapshot: true, loaded: true, error: null } },
      agent: undefined,
      threadId: undefined,
    })
    const agentsList = ref<Array<{ metadata: { name: string } }>>([])
    const selectedEntry = ref<{ agentName: string } | null>(null)
    const loadingThreads = ref(false)
    const userKey = ref('u-1')
    const customFolders = ref<string[]>([])
    const activeSessionID = ref('')
    const activeProjectName = ref('cat-club')
    const pendingProject = ref('')
    const pendingFolder = ref('')
    const assignSessionFolder = vi.fn()
    const hooks = new Function(
      'computed', 'ref', 'props', 'agentsList', 'selectedEntry', 'loadingThreads',
      'userKey', 'customFolders', 'activeSessionID', 'activeProjectName',
      'pendingProject', 'pendingFolder', 'assignSessionFolder', 'addCustomFolder', 'preferredAgentName',
      `${compiledExtra}
      return {
        defaultAgentName, resolvingThreadAgent, unresolvedThread, agentsLoadError,
        agentReadyToMount, noWorkspaceAgents, newFolderName, submitNewFolder,
      }`,
    )(
      computed, ref, props, agentsList, selectedEntry, loadingThreads,
      userKey, customFolders, activeSessionID, activeProjectName,
      pendingProject, pendingFolder, assignSessionFolder,
      (_c: string, _u: string, name: string) => [...customFolders.value, name],
      preferredAgentName,
    )

    // 0-agent workspace shows noWorkspaceAgents with preserved Threads rail + ThreadsZeroAgentsState instead of mounting 'workspace-assistant'.
    expect(hooks.defaultAgentName.value).toBe('')
    expect(hooks.noWorkspaceAgents.value).toBe(true)
    expect(hooks.agentReadyToMount.value).toBe(false)
    expect(workspaceSource).toContain(':open="workbenchVisible"')
    expect(workspaceSource).toContain('class="agents-threads-zero-shell"')
    expect(workspaceSource).toContain('<ThreadsZeroAgentsState')
    expect(workspaceSource).toContain('<div class="agents-threads-zero-topbar">')
    expect(workspaceSource).not.toContain('agents-threads-zero-rail')

    // Failed initial listAgents shows agentsLoadError rather than spinning forever.
    props.store.agents = { hasSnapshot: false, loaded: true, error: 'Forbidden' }
    expect(hooks.agentsLoadError.value).toBe('Forbidden')
    expect(hooks.agentReadyToMount.value).toBe(false)
    props.store.agents = { hasSnapshot: true, loaded: true, error: null }

    // Agentless deep link waits while loadAllThreads is resolving, then marks unresolvedThread if not found.
    agentsList.value = [{ metadata: { name: 'builder' } }]
    props.threadId = 's-1'
    loadingThreads.value = true
    expect(hooks.resolvingThreadAgent.value).toBe(true)
    expect(hooks.unresolvedThread.value).toBe(false)
    expect(hooks.agentReadyToMount.value).toBe(false)

    loadingThreads.value = false
    expect(hooks.unresolvedThread.value).toBe(true)
    expect(hooks.agentReadyToMount.value).toBe(false)

    selectedEntry.value = { agentName: 'builder' }
    expect(hooks.resolvingThreadAgent.value).toBe(false)
    expect(hooks.unresolvedThread.value).toBe(false)
    expect(hooks.agentReadyToMount.value).toBe(true)

    // submitNewFolder never overwrites active project-bound thread or pendingProject.
    activeSessionID.value = 's-1'
    hooks.newFolderName.value = 'Research'
    hooks.submitNewFolder()
    expect(assignSessionFolder).not.toHaveBeenCalled()

    activeSessionID.value = ''
    pendingProject.value = 'cat-club'
    hooks.newFolderName.value = 'Notes'
    hooks.submitNewFolder()
    expect(pendingFolder.value).toBe('')

    pendingProject.value = ''
    hooks.submitNewFolder('DirectName')
    expect(pendingFolder.value).toBe('DirectName')
    expect(workspaceSource).toContain('<ThreadNewFolderDialog')
    expect(workspaceSource).toContain('data-testid="threads-new-folder-btn"')
    expect(workspaceSource).not.toContain('agents-threads-new-folder')
  })

  it('switches activeProjectName cleanly across synchronous new-thread clicks without stale pendingProject re-emit', () => {
    const openEmptyBlock = chatSource.match(/if \(!id\) \{[\s\S]*?\n  \}/)?.[0] ?? ''
    expect(openEmptyBlock).toContain("emitSessionProjects('', null, [])")
    expect(openEmptyBlock).not.toContain('props.pendingProject')
    expect(chatSource).toContain("if (homeChanged) emit('session-project', home)")

    const s = setupThreadsState()
    s.chatRefValue.startNewChat.mockImplementation(() => {
      // Mirrors AgentChat.openSession('') emitting 'session-project', '' on new chat.
      s.sessionProjectName.value = ''
    })

    s.startNewProjectThread('proj-a')
    expect(s.pendingProject.value).toBe('proj-a')
    expect(s.activeProjectName.value).toBe('proj-a')

    s.startNewProjectThread('proj-b')
    expect(s.pendingProject.value).toBe('proj-b')
    expect(s.activeProjectName.value).toBe('proj-b')

    s.startNewThread()
    expect(s.pendingProject.value).toBe('')
    expect(s.activeProjectName.value).toBe('')
  })

  it('transfers unsent text and skills across agents while dropping attachments and respecting existing drafts', () => {
    const storeMap = new Map<string, string>()
    const memStorage = {
      getItem: (k: string) => storeMap.get(k) ?? null,
      setItem: (k: string, v: string) => { storeMap.set(k, v) },
      removeItem: (k: string) => { storeMap.delete(k) },
    }
    Object.defineProperty(globalThis, 'localStorage', { value: memStorage, configurable: true })

    const s = setupThreadsState({ agent: 'general-assistant' })
    const sourceKey = draftKey('c-1', 'u-1', 'general-assistant', '')
    const targetKey = draftKey('c-1', 'u-1', 'another-bot', '')
    writeChatDraft(sourceKey, {
      content: 'deploy the app',
      contentParts: [
        { type: 'command', commandID: 'grill-me', label: 'grill-me' },
        { type: 'skill', skillID: 'workspace:deploy' },
        { type: 'text', text: 'deploy the app' },
        {
          type: 'attachment',
          attachment: { id: 'att-1', filename: 'a.txt', contentType: 'text/plain', sizeBytes: 4, sha256: 'abc', createdAt: '2026-12-10T00:00:00Z' },
        },
      ],
    }, memStorage)

    s.selectComposeAgent('another-bot')
    expect(s.composeAgent.value).toBe('another-bot')
    expect(readChatDraft(targetKey, memStorage)).toEqual({
      content: 'deploy the app',
      contentParts: [
        { type: 'command', commandID: 'grill-me', label: 'grill-me' },
        { type: 'skill', skillID: 'workspace:deploy' },
        { type: 'text', text: 'deploy the app' },
      ],
    })
    // Existing draft on destination must not be overwritten.
    writeChatDraft(sourceKey, { content: 'override attempt', contentParts: [{ type: 'skill', skillID: 'system:build-app' }] }, memStorage)
    s.selectComposeAgent('general-assistant')
    expect(readChatDraft(sourceKey, memStorage).content).toBe('override attempt')
  })

  it('wires ThreadRailItem, ThreadRowMenu, ThreadHoverCard, and Pinned section', () => {
    expect(workspaceSource).toContain('<ThreadRailItem')
    expect(workspaceSource).toContain('<ThreadRowMenu')
    expect(workspaceSource).toContain('<ThreadHoverCard')
    expect(workspaceSource).toContain('@rename-start="startInlineRename(entry)"')
    expect(workspaceSource.match(/@rename-start="startInlineRename\(entry\)"/g)).toHaveLength(2)
    expect(workspaceSource).toContain('aria-label="Pinned threads"')
    expect(workspaceSource).toContain('reconcileAssistantThreadReadState')
    expect(workspaceSource).toContain('toggleAssistantThreadPin')
    expect(workspaceSource).toContain('discardSession')
    expect(workspaceSource).toContain('applyExternalSessionUpdate')
    expect(workspaceSource).toContain('@open-context-menu="openRowContextMenu(entry, $event)"')
    expect(workspaceSource).toContain(':anchor-point="menuAnchorPoint"')
    expect(workspaceSource).toContain('DEFAULT_VISIBLE_THREADS_PER_GROUP')
    expect(workspaceSource).toContain('data-testid="thread-group-show-more"')
    expect(workspaceSource).toContain('data-testid="thread-group-show-less"')
    expect(workspaceSource).not.toContain('k-ai-conversation-rail__project-chevron')
    expect(workspaceSource).not.toContain('k-ai-conversation-rail__project-status')
    expect(workspaceSource).not.toContain('agents-threads-settled')
    expect(workspaceSource).not.toContain('aria-label="Settled threads"')

    expect(chatSource).toContain('applyExternalSessionUpdate: (updated: Session) => applyUpdatedSessionRecord(updated)')

    expect(railItemSource).toContain('data-testid="thread-quick-archive"')
    expect(railItemSource).toContain('data-testid="thread-row-menu-btn"')
    expect(railItemSource).toContain('aria-label="Rename thread"')
    expect(railItemSource).toContain('@contextmenu="onContextMenu"')
    expect(workspaceSource).not.toContain('agentToneClass(agentFilter)')
    expect(workspaceSource).toContain('<span class="agents-threads-active-filter__label"><span>{{ activeAgentFilterLabel }}</span></span>')

    expect(railItemSource).not.toContain('agents-threads-item__dot')
    expect(railItemSource).not.toContain('agentToneClass')
    expect(railItemSource).toContain('agents-threads-item__status-slot')
    expect(railItemSource).toContain('role="img"')
    expect(railItemSource).toContain("'is-unread': unread && !active && !running")
    expect(portalStyleSource).toMatch(/\.agents-threads-item\.is-unread \.agents-threads-item__title\s*\{[^}]*color:\s*var\(--color-text-primary\)[^}]*font-weight:\s*600/s)
    expect(portalStyleSource).toMatch(/\.agents-threads-item__meta\s*\{[^}]*padding-left:\s*18px/s)
    expect(portalStyleSource).toMatch(/\.agents-threads-show-more\s*\{[^}]*padding:\s*0 8px 0 24px/s)

    expect(rowMenuSource).toContain('<Teleport to="body">')
    expect(rowMenuSource).toContain('Move to…')
    expect(rowMenuSource).toContain('Copy transcript')
    expect(rowMenuSource).toContain('Mark Unread')
    expect(rowMenuSource).toContain('anchorPoint')
    expect(rowMenuSource).toMatch(/function handleAction\([\s\S]*?action\(\)\s*\n\s*close\(\)/)

    expect(hoverCardSource).toContain('<Teleport to="body">')
    expect(hoverCardSource).toContain('data-testid="thread-hover-card"')
  })

  it('executes ThreadsWorkspace setup() without TDZ or initialization ReferenceErrors', () => {
    const errorSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    const scope = effectScope()
    try {
      const result = scope.run(() => {
        const setupFn = (ThreadsWorkspace as unknown as {
          setup?: (props: Record<string, unknown>, ctx: { emit: (...args: unknown[]) => void; expose: (...args: unknown[]) => void; slots: Record<string, unknown>; attrs: Record<string, unknown> }) => unknown
        }).setup
        expect(typeof setupFn).toBe('function')
        const agents = [
          {
            metadata: { name: 'general-assistant', resourceVersion: '1', uid: 'u-a' },
            spec: { displayName: 'General Assistant', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
          },
        ]
        const fakeStore = reactive({
          agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
          projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
          models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
          modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
          agent: (name: string) => agents.find(a => a.metadata.name === name),
          project: () => undefined,
          refresh: vi.fn(async () => {}),
        })
        const fakeApi = {
          cluster: 'c-1',
          ctx: {
            cluster: 'c-1',
            fetch: vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ items: [] }), text: async () => '{}' })),
            user: { id: 'u-1', email: 'u1@example.com' },
          },
          sessions: vi.fn(async () => ({ items: [] })),
        }
        return setupFn!(
          { store: fakeStore, api: fakeApi, agent: 'general-assistant', threadId: 't-1' },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        )
      })
      expect(result).toBeTruthy()
      expect(errorSpy).not.toHaveBeenCalled()
    } finally {
      scope.stop()
      errorSpy.mockRestore()
    }
  })

  it('wires maximize/restore pane toggle only inside the open workbench header', () => {
    expect(workspaceSource).toContain(':maximized="workbenchMaximized"')
    expect(workspaceSource).toContain('@update:maximized="workbenchMaximized = $event"')
    expect(workspaceSource).toContain('v-if="!workbenchVisible"')
    expect(workspaceSource).toContain('data-agent-workbench-maximize')
    expect(workspaceSource).toContain(":aria-label=\"workbenchMaximized ? 'Restore pane' : 'Maximize pane'\"")
    expect(workspaceSource).toContain(":data-k-tip=\"workbenchMaximized ? 'Restore pane' : 'Maximize pane'\"")
    expect(workspaceSource).toContain('<Minimize v-if="workbenchMaximized"')
    expect(workspaceSource).toContain('<Maximize v-else')
    expect(workspaceSource).toMatch(/watch\(workspaceOpen,\s*open\s*=>\s*\{\s*if\s*\(!open\)\s*workbenchMaximized\.value\s*=\s*false/)
  })

  it('uses AIThreadsSkeleton instead of generic LoadingSkeleton while agents load', () => {
    expect(workspaceSource).toContain('<AIThreadsSkeleton v-else label="Loading threads…" />')
    expect(workspaceSource).not.toContain('<LoadingSkeleton')
  })

  it('hides side-question sessions from sidebar, exposes /btw & launcher history, and cascades archive/delete', async () => {
    const scope = effectScope()
    try {
      const editSession = vi.fn(async (_agent: string, req: { sessionID: string; archived?: boolean }) => ({
        id: req.sessionID,
        createdBy: 'u-1',
        visibility: 'private',
        archived: req.archived,
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:00:00Z',
      }))
      const discardSession = vi.fn(async () => {})
      const agents = [
        {
          metadata: { name: 'general-assistant', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'General Assistant', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const mainSession = {
        id: 'main-1',
        title: 'Main Thread',
        createdBy: 'u-1',
        visibility: 'private',
        model: 'm-1',
        eventSeq: 2,
        itemSeq: 4,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:01:00Z',
      }
      const sideSession = {
        id: 'sq-1',
        title: 'Quick question',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { kind: 'side-question', parentSessionId: 'main-1', parentItemSeq: 4 },
        eventSeq: 2,
        itemSeq: 2,
        createdAt: '2026-12-01T00:02:00Z',
        updatedAt: '2026-12-01T00:02:00Z',
      }
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-1',
        ctx: {
          cluster: 'c-1',
          fetch: vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ items: [] }), text: async () => '{}' })),
          user: { id: 'u-1', email: 'u1@example.com' },
        },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [mainSession, sideSession],
        })),
        editSession,
        discardSession,
      }

      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: 'general-assistant', threadId: 'main-1' },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        activeEntries: { value: Array<{ session: { id: string } }> }
        activeThreadSideQuestions: { value: Array<{ session: { id: string } }> }
        openSideQuestionTabs: { value: Array<{ id: string; title: string; sideQuestion?: { parentSessionId: string } }> }
        openNewSideQuestion: (prompt?: string) => void
        toggleArchiveThread: (entry: { agentName: string; agentDisplayName: string; session: typeof mainSession }) => Promise<void>
      }

      await Promise.resolve()
      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 10))

      // Side-question sessions stay out of the main sidebar and appear under activeThreadSideQuestions.
      expect(setupState.activeEntries.value.map(e => e.session.id)).toEqual(['main-1'])
      expect(setupState.activeThreadSideQuestions.value.map(e => e.session.id)).toEqual(['sq-1'])

      // Invoking /btw opens a Side Question tab bound to the active main thread.
      setupState.openNewSideQuestion('What changed?')
      expect(setupState.openSideQuestionTabs.value).toHaveLength(1)
      expect(setupState.openSideQuestionTabs.value[0].sideQuestion?.parentSessionId).toBe('main-1')

      // Archiving parent thread cascades archive to its child side questions and closes open tabs.
      await setupState.toggleArchiveThread({
        agentName: 'general-assistant',
        agentDisplayName: 'General Assistant',
        session: mainSession,
      })
      expect(editSession).toHaveBeenCalledWith('general-assistant', { sessionID: 'main-1', archived: true })
      expect(editSession).toHaveBeenCalledWith('general-assistant', { sessionID: 'sq-1', archived: true })
      expect(setupState.openSideQuestionTabs.value).toHaveLength(0)

      expect(chatSource).toContain('Ask a side question without interrupting the main conversation')
      expect(chatSource).toContain("id: 'btw'")
      expect(workspaceSource).toContain(':allow-btw="Boolean(activeSessionID && activeAgent && !drilledChild)"')
      expect(workspaceSource).toContain(':can-create-side-question="Boolean(activeSessionID && activeAgent)"')
    } finally {
      scope.stop()
    }
  })

  it('keeps workbench closed on Home -> Threads handoff even if localStorage had workbench-open=1', () => {
    const scope = effectScope()
    const storageKey = 'railgrid:agents:threads:workbench-open:c-1'
    const hadLocalStorage = typeof globalThis.localStorage !== 'undefined'
    const originalStorage = globalThis.localStorage
    if (!hadLocalStorage) {
      Object.defineProperty(globalThis, 'localStorage', {
        value: {
          getItem: (k: string) => (k === storageKey ? '1' : null),
          setItem: () => {},
        },
        configurable: true,
      })
    } else {
      originalStorage.setItem(storageKey, '1')
    }
    try {
      const agents = [
        {
          metadata: { name: 'general-assistant', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'General Assistant', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-1',
        ctx: {
          cluster: 'c-1',
          fetch: vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ items: [] }), text: async () => '{}' })),
          user: { id: 'u-1', email: 'u1@example.com' },
        },
        sessions: vi.fn(async () => ({ items: [] })),
      }
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: 'general-assistant' },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as { workspaceOpen: { value: boolean }; workbenchVisible: { value: boolean } }

      expect(setupState.workspaceOpen.value).toBe(false)
      expect(setupState.workbenchVisible.value).toBe(false)
    } finally {
      scope.stop()
      if (!hadLocalStorage) {
        delete (globalThis as { localStorage?: unknown }).localStorage
      } else {
        originalStorage.removeItem(storageKey)
      }
    }
  })

  it('wires Customize Sidebar button and ThreadSidebarMenu options cleanly', async () => {
    const sidebarMenuSource = await import('../components/ThreadSidebarMenu.vue?raw')
    expect(workspaceSource).toContain('data-testid="threads-customize-sidebar-btn"')
    expect(workspaceSource).toContain('title="Customize Sidebar"')
    expect(workspaceSource).toContain('<ThreadSidebarMenu')
    expect(sidebarMenuSource.default).toContain('Group By')
    expect(sidebarMenuSource.default).toContain('Sort By')
    expect(sidebarMenuSource.default).toContain('Archived Only')
    expect(sidebarMenuSource.default).toContain('Removed Projects')
    expect(sidebarMenuSource.default).toContain('data-testid="threads-sidebar-removed-projects"')
    expect(sidebarMenuSource.default).toContain('Notification Sound')
    expect(sidebarMenuSource.default).toContain('data-testid="threads-sidebar-notification-sound"')
    expect(sidebarMenuSource.default).toContain('Show Thinking')
    expect(sidebarMenuSource.default).toContain('data-testid="threads-sidebar-show-thinking"')
    const [beforeAdvanced, afterAdvanced = ''] = sidebarMenuSource.default.split('<template v-if="advancedOpen">')
    expect(beforeAdvanced).not.toContain('data-testid="threads-sidebar-show-thinking"')
    expect(afterAdvanced).toContain('data-testid="threads-sidebar-show-thinking"')
    expect(afterAdvanced.indexOf('data-testid="threads-sidebar-show-thinking"')).toBeGreaterThan(
      afterAdvanced.indexOf('data-testid="threads-sidebar-decorations"'),
    )
    expect(afterAdvanced.indexOf('data-testid="threads-sidebar-show-thinking"')).toBeLessThan(
      afterAdvanced.indexOf('data-testid="threads-sidebar-mark-all-read"'),
    )
    expect(workspaceSource).toContain('useShowThinking')
    expect(workspaceSource).toContain(':show-thinking="showThinking"')
    expect(workspaceSource).toContain('@toggle-show-thinking="toggleShowThinking"')
    expect(sidebarMenuSource.default).not.toContain('Desktop Notifications')
    expect(sidebarMenuSource.default).toContain('Advanced')
    expect(sidebarMenuSource.default).toContain('Filters')
    expect(sidebarMenuSource.default).toContain('Subtitle')
    expect(sidebarMenuSource.default).toContain('Decorations')
    expect(sidebarMenuSource.default).toContain('Mark All as Read')
  })

  it('starts agent-group threads without setting agentFilter, marks active+archived unread as read, and preserves failed child side-questions', async () => {
    const s = setupThreadsState()
    s.props.threadId = 't-1'
    await Promise.resolve()

    const agentBtnStart = workspaceSource.match(
      /function startNewAgentThread[\s\S]*?(?=\nfunction startNewProjectThread)/,
    )?.[0] ?? ''
    expect(agentBtnStart).toBeTruthy()
    expect(agentBtnStart).not.toContain("{ kind: 'threads', agent: agentName }")

    const storeMap = new Map<string, string>()
    const memStorage = {
      getItem: (k: string) => storeMap.get(k) ?? null,
      setItem: (k: string, v: string) => { storeMap.set(k, v) },
      removeItem: (k: string) => { storeMap.delete(k) },
    }
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    Object.defineProperty(globalThis, 'window', {
      value: { localStorage: memStorage, innerWidth: 1280, addEventListener: () => {}, removeEventListener: () => {} },
      configurable: true,
    })

    const scope = effectScope()
    try {
      const agents = [
        {
          metadata: { name: 'general-assistant', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'General Assistant', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
        {
          metadata: { name: 'another-bot', resourceVersion: '1', uid: 'u-b' },
          spec: { displayName: 'Another Bot', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const activeMain = {
        id: 'main-1', title: 'Main', createdBy: 'u-1', visibility: 'private' as const,
        eventSeq: 2, itemSeq: 4, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z',
      }
      const archivedMain = {
        id: 'arch-1', title: 'Archived', createdBy: 'u-1', visibility: 'private' as const, archived: true,
        eventSeq: 2, itemSeq: 4, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:02:00Z',
      }
      const sqOk = {
        id: 'sq-ok', title: 'OK SQ', createdBy: 'u-1', visibility: 'private' as const,
        settings: { kind: 'side-question', parentSessionId: 'main-1', parentItemSeq: 4 },
        eventSeq: 2, itemSeq: 2, createdAt: '2026-12-01T00:03:00Z', updatedAt: '2026-12-01T00:03:00Z',
      }
      const sqBusy = {
        id: 'sq-busy', title: 'Busy SQ', createdBy: 'u-1', visibility: 'private' as const,
        settings: { kind: 'side-question', parentSessionId: 'main-1', parentItemSeq: 4 },
        eventSeq: 2, itemSeq: 2, createdAt: '2026-12-01T00:04:00Z', updatedAt: '2026-12-01T00:04:00Z',
      }
      const editSession = vi.fn(async (_agent: string, req: { sessionID: string; archived?: boolean }) => {
        if (req.sessionID === 'sq-busy') throw new Error('turn_active')
        return { ...activeMain, id: req.sessionID, archived: req.archived }
      })
      const discardSession = vi.fn(async (_agent: string, sessionID: string) => {
        if (sessionID === 'sq-busy') throw new Error('turn_active')
      })
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-1',
        ctx: { cluster: 'c-1', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async (agent: string, opts?: { archived?: boolean }) => {
          if (agent === 'another-bot') return { items: opts?.archived ? [archivedMain] : [] }
          if (agent !== 'general-assistant') return { items: [] }
          return { items: opts?.archived ? [] : [activeMain, sqOk, sqBusy] }
        }),
        editSession,
        discardSession,
      }
      const emit = vi.fn()
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: undefined, threadId: 't-existing' },
          { emit, expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        agentFilter: { value: string }
        composeAgent: { value: string }
        unreadKeys: { value: string[] }
        archivedOnly: { value: boolean }
        sidebarAgentOptions: { value: Array<{ name: string; count: number }> }
        activeEntries: { value: Array<{ agentName: string; session: typeof activeMain & { activeTurnID?: string; activeTurnStatus?: string } }> }
        sideQuestionEntries: { value: Array<{ session: { id: string } }> }
        isEntryRunning: (entry: { agentName: string; session: { id: string; activeTurnID?: string; activeTurnStatus?: string } }) => boolean
        onSessionTurnChange: (info: { id: string; agent: string; activeTurnID?: string; activeTurnStatus?: string }) => void
        toggleUnreadThread: (entry: { agentName: string; agentDisplayName: string; session: typeof activeMain }) => void
        markAllThreadsRead: () => void
        startNewAgentThread: (agentName: string) => void
        toggleArchiveThread: (entry: { agentName: string; agentDisplayName: string; session: typeof activeMain }) => Promise<void>
        deleteThread: (entry: { agentName: string; agentDisplayName: string; session: typeof activeMain }) => Promise<void>
      }

      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 15))

      // startNewAgentThread navigates without applying agentFilter when unfiltered.
      setupState.startNewAgentThread('another-bot')
      expect(setupState.agentFilter.value).toBe('')
      expect(setupState.composeAgent.value).toBe('another-bot')
      expect(emit).toHaveBeenCalledWith('navigate', { kind: 'threads' })

      // Agent counts switch to archived counts when Archived Only is toggled.
      expect(setupState.sidebarAgentOptions.value.find(a => a.name === 'general-assistant')?.count).toBe(1)
      expect(setupState.sidebarAgentOptions.value.find(a => a.name === 'another-bot')?.count).toBe(0)
      setupState.archivedOnly.value = true
      await Promise.resolve()
      expect(setupState.sidebarAgentOptions.value.find(a => a.name === 'general-assistant')?.count).toBe(0)
      expect(setupState.sidebarAgentOptions.value.find(a => a.name === 'another-bot')?.count).toBe(1)
      setupState.archivedOnly.value = false

      // Mark All as Read clears both active and archived unread threads and stays empty across watcher re-runs.
      setupState.toggleUnreadThread({ agentName: 'another-bot', agentDisplayName: 'Another Bot', session: archivedMain })
      expect(setupState.unreadKeys.value).toContain('another-bot:arch-1')
      setupState.markAllThreadsRead()
      expect(setupState.unreadKeys.value).toEqual([])
      await Promise.resolve()
      expect(setupState.unreadKeys.value).toEqual([])

      // Live turn updates from AgentChat start and clear rail running state.
      const beforeSessionsCalls = fakeApi.sessions.mock.calls.length
      setupState.onSessionTurnChange({ id: 'main-1', agent: 'general-assistant', activeTurnID: 'turn-1', activeTurnStatus: 'running' })
      let mainEntry = setupState.activeEntries.value.find(e => e.session.id === 'main-1')
      expect(mainEntry?.session.activeTurnStatus).toBe('running')
      expect(mainEntry ? setupState.isEntryRunning(mainEntry) : false).toBe(true)
      expect(fakeApi.sessions.mock.calls.length).toBe(beforeSessionsCalls)

      setupState.onSessionTurnChange({ id: 'main-1', agent: 'general-assistant', activeTurnID: undefined, activeTurnStatus: undefined })
      mainEntry = setupState.activeEntries.value.find(e => e.session.id === 'main-1')
      expect(mainEntry?.session.activeTurnStatus).toBeUndefined()
      expect(mainEntry ? setupState.isEntryRunning(mainEntry) : true).toBe(false)
      expect(fakeApi.sessions.mock.calls.length).toBeGreaterThan(beforeSessionsCalls)
      await new Promise(resolve => setTimeout(resolve, 15))

      // Stale session snapshot with activeTurnStatus:'running' does not re-spin when liveActiveTurn is idle.
      setupState.onSessionTurnChange({ id: 'main-1', agent: 'general-assistant', activeTurnID: undefined, activeTurnStatus: undefined })
      expect(setupState.isEntryRunning({
        agentName: 'general-assistant',
        session: { ...activeMain, activeTurnID: 'turn-stale', activeTurnStatus: 'running' },
      })).toBe(false)

      // Cascade archive retains child side questions whose editSession rejected.
      await setupState.toggleArchiveThread({ agentName: 'general-assistant', agentDisplayName: 'General Assistant', session: activeMain })
      expect(setupState.sideQuestionEntries.value.map(e => e.session.id)).toEqual(['sq-busy'])

      // Cascade delete retains sq-busy if discardSession rejects.
      await setupState.deleteThread({ agentName: 'general-assistant', agentDisplayName: 'General Assistant', session: { ...activeMain, id: 'main-2' } })
      expect(setupState.sideQuestionEntries.value.map(e => e.session.id)).toEqual(['sq-busy'])
    } finally {
      scope.stop()
      if (!hadWindow) delete (globalThis as { window?: unknown }).window
      else Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
    }
  })

  it('optimistically updates and rolls back thread title on saveInlineRename failure in ThreadsWorkspace', async () => {
    const renameSlice = workspaceSource.match(
      /function replaceEntryRecord[\s\S]*?(?=\nfunction togglePinThread)/,
    )?.[0] ?? ''
    expect(renameSlice).toBeTruthy()
    const compiledRename = ts.transpileModule(renameSlice, {
      compilerOptions: { target: ts.ScriptTarget.ES2020 },
    }).outputText

    const entry: {
      agentName: string
      agentDisplayName: string
      session: { id: string; title?: string; createdBy: string; visibility: string; eventSeq: number; itemSeq: number; createdAt: string; updatedAt: string }
    } = {
      agentName: 'general-assistant',
      agentDisplayName: 'General Assistant',
      session: { id: 't-1', title: 'Initial Title', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:00:00Z' },
    }
    const activeEntries = ref([entry])
    const settledEntries = ref<typeof activeEntries.value>([])
    const activeSessionID = ref('t-1')
    const activeAgent = ref('general-assistant')
    const menuEntryKey = ref('general-assistant:t-1')
    const renamingKey = ref('')
    const actioningKey = ref('')
    const clearHoverCard = vi.fn()
    const closeRowMenu = vi.fn(() => { menuEntryKey.value = '' })
    const applyExternalSessionUpdate = vi.fn()
    const toast = vi.fn()
    const pendingTitles = ref<Record<string, string>>({})
    const clearPendingTitle = (id: string) => {
      if (!(id in pendingTitles.value)) return
      const next = { ...pendingTitles.value }
      delete next[id]
      pendingTitles.value = next
    }
    let rejectEdit!: (err: Error) => void
    const editSession = vi.fn(() => new Promise((_, reject) => { rejectEdit = reject }))

    const hooks = new Function(
      'activeEntries', 'settledEntries', 'activeSessionID', 'activeAgent', 'chatRef',
      'renamingKey', 'actioningKey', 'clearHoverCard', 'closeRowMenu',
      'threadKey', 'pendingTitles', 'clearPendingTitle', 'sessionLabel', 'props', 'toast', 'unmounted', 'mergeSessionMonotonic',
      `${compiledRename}
      return { startInlineRename, cancelInlineRename, saveInlineRename }`,
    )(
      activeEntries, settledEntries, activeSessionID, activeAgent, ref({ applyExternalSessionUpdate }),
      renamingKey, actioningKey, clearHoverCard, closeRowMenu,
      (agent: string, id: string) => `${agent}:${id}`,
      pendingTitles,
      clearPendingTitle,
      (s: { id: string; title?: string }) => s.title || s.id,
      { api: { editSession } },
      toast,
      false,
      mergeSessionMonotonic,
    )

    hooks.startInlineRename(entry)
    expect(clearHoverCard).toHaveBeenCalledTimes(1)
    expect(closeRowMenu).toHaveBeenCalledTimes(1)
    expect(renamingKey.value).toBe('general-assistant:t-1')

    const pending = hooks.saveInlineRename(entry, 'Renamed Optimistic')
    expect(renamingKey.value).toBe('')
    expect(activeEntries.value[0].session.title).toBe('Renamed Optimistic')
    expect(applyExternalSessionUpdate).toHaveBeenCalledWith(expect.objectContaining({ id: 't-1', title: 'Renamed Optimistic' }))

    rejectEdit(new Error('forbidden'))
    await pending
    expect(activeEntries.value[0].session.title).toBe('Initial Title')
    expect(applyExternalSessionUpdate).toHaveBeenLastCalledWith(expect.objectContaining({ id: 't-1', title: 'Initial Title' }))
    expect(toast).toHaveBeenCalledWith('error', 'Could not rename thread: forbidden')

    // Rollback also clears title back to undefined when the session initially had no title key.
    const untitledEntry = {
      agentName: 'general-assistant',
      agentDisplayName: 'General Assistant',
      session: { id: 't-untitled', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:00:00Z' },
    }
    activeEntries.value.push(untitledEntry)
    const pendingUntitled = hooks.saveInlineRename(untitledEntry, 'Titled Temporarily')
    expect(activeEntries.value[1].session.title).toBe('Titled Temporarily')
    rejectEdit(new Error('boom'))
    await pendingUntitled
    expect(activeEntries.value[1].session.title).toBeUndefined()
  })

  it('wires Generative UI mock tabs, live workbench open, and Build as App seeding', () => {
    expect(workspaceSource).toContain(':can-open-ui-in-workbench="!drilledChild"')
    expect(workspaceSource).toContain('@open-ui="openUIMock"')
    expect(workspaceSource).toContain('@ui-artifacts-change="onUIArtifactsChange"')
    expect(workspaceSource).toContain('<GenerativeUIView')
    expect(workspaceSource).toContain('@build-as-app="buildMockAsApp"')
    expect(workspaceSource).toContain('Loading interactive mock')
    expect(workspaceSource).toContain('if (workbenchMaximized.value) workbenchMaximized.value = false')
    expect(chatSource).toContain('uiArtifactsOf')
    expect(chatSource).toContain('canOpenUiInWorkbench?: boolean')
    expect(chatSource).toContain('setDraft')
  })

  it('wires harness Subagent workbench tabs, launcher tree, and inline row click without auto-opening', () => {
    expect(workspaceSource).toContain('@open-subagent="openSubagentByID"')
    expect(workspaceSource).toContain('@subagents-change="onSubagentsChange"')
    expect(workspaceSource).toContain('<SubagentWorkbenchView')
    expect(workspaceSource).toContain(':all-subagents="activeThreadSubagents"')
    expect(workspaceSource).toContain(':subagent-tabs="openSubagentTabs"')
    expect(workspaceSource).toContain('stripSubagentTabs')
    expect(chatSource).toContain('subagentsOf')
    expect(chatSource).toContain('@open-subagent')
    // Subagent spawn updates must not auto-open the workbench pane.
    const onSubagentsFn = workspaceSource.match(/function onSubagentsChange\([\s\S]*?\n\}\n/)?.[0] ?? ''
    expect(onSubagentsFn).toBeTruthy()
    expect(onSubagentsFn).not.toContain('workspaceOpen.value = true')

    expect(subagentViewSource).toContain('AITranscript')
    expect(subagentViewSource).toContain('ChatMessageView')
    expect(subagentViewSource).toContain('transcriptMessages')
    expect(subagentViewSource).not.toContain('AIConversationComposer')

    expect(subagentRowSource).toContain('subagentVerbLabel')
    expect(subagentRowSource).toContain('subagentLiveActivity')
    expect(subagentRowSource).toContain('k-ai-shimmer-text')
    expect(subagentRowSource).toContain('agents-subagent-row__dots')
    expect(subagentRowSource).toContain('CheckCircle2')
    expect(subagentRowSource).not.toContain('agents-subagent-row__steps')
    expect(chatMessageSource).toContain('subagentBlocks')

    // SubagentWorkbenchView places cross-turn children on the last turn and deduplicates trailing commentary matching final reply.
    const viewScript = subagentViewSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
    const compiledSubagentView = ts.transpileModule(
      viewScript.replace(/^import\s+(?:type\s+)?(?:\{[\s\S]*?\}|[^\n]+)\s+from\s+['"][^'"]+['"]\s*;?\s*$/gm, ''),
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText
    const subagentViewState = new Function(
      'computed', 'ref', 'watch', 'nextTick', 'onMounted', 'onBeforeUnmount', 'createTranscriptScrollController', 'defineProps', 'defineEmits', 'withDefaults',
      `${compiledSubagentView}
      return { transcriptMessages }`,
    )(
      computed, ref, watch, nextTick,
      () => {},
      () => {},
      () => ({ attach() {}, detach() {}, onScroll() {}, scrollToBottom() {}, scrollToBottomNow() {}, preserveScrollTop() {}, resetForSession() {} }),
      () => {},
      () => () => {},
      () => ({
        subagent: {
          id: 'sub-1',
          itemID: 'sa-t1-sub1',
          seq: 1,
          role: 'Parent',
          status: 'completed',
          prompt: 'Do work',
          final: 'Final report.',
          turns: [{
            itemID: 'sa-t1-sub1',
            seq: 1,
            turnID: 't1',
            status: 'completed',
            prompt: 'Do work',
            final: 'Final report.',
            steps: [
              { id: 'm1', kind: 'message', phase: 'commentary', text: 'Checking files...' },
              { id: 'tc1', kind: 'tool', name: 'read_file', status: 'completed', result: 'ok' },
              { id: 'm2', kind: 'message', phase: 'commentary', text: 'Final report.' },
            ],
          }],
          steps: [],
        },
        childSubagents: [{
          id: 'child-1',
          itemID: 'sa-t3-child1',
          seq: 2,
          parentSubagentID: 'sub-1',
          turnID: 't3', // Child resumed later in t3 while parent ran in t1
          role: 'Helper',
          status: 'completed',
          steps: [],
        }],
        allSubagents: [],
      }),
    ) as { transcriptMessages: { value: Array<{ role: string; progress?: { trace: Array<{ kind: string; content?: string; subagent?: { id: string } }> } }> } }
    const assistantMsg = subagentViewState.transcriptMessages.value.find(m => m.role === 'assistant')
    expect(assistantMsg).toBeDefined()
    const trace = assistantMsg!.progress!.trace
    expect(trace.filter(b => b.kind === 'commentary').map(b => b.content)).toEqual(['Checking files...'])
    expect(trace.filter(b => b.kind === 'subagent').map(b => b.subagent?.id)).toEqual(['child-1'])

    // AgentChat emitSubagents tracks step-level changes and resets on openSession('').
    expect(chatSource).toContain("step.status ?? ''")
    expect(chatSource).toContain("emit('subagents-change', [])")
    expect(workspaceSource).toContain("if (nextCluster !== prevCluster || prevSessionID || !nextSessionID || nextAgent !== prevAgent)")

    // AgentDetail wires subagent workbench clicks, tabs, launcher, and SubagentWorkbenchView.
    expect(agentDetailSource).toContain('isSubagentTab')
    expect(agentDetailSource).toContain(':subagent-tabs="openSubagentTabs"')
    expect(agentDetailSource).toContain('@open-subagent="openSubagentByID"')
    expect(agentDetailSource).toContain('@subagents-change="onSubagentsChange"')
    expect(agentDetailSource).toContain('<SubagentWorkbenchView')
    expect(agentDetailSource).toContain(':subagents="activeThreadSubagents.map(')
    expect(chatMessageSource).toContain('agents-subagent-list')

    // ThreadsWorkspace and AgentDetail wire text attachment workbench tabs with desktop gating.
    expect(workspaceSource).toContain('isAttachmentTab')
    expect(workspaceSource).toContain(':attachment-tabs="openAttachmentTabs"')
    expect(workspaceSource).toContain('@open-attachment="openAttachmentInWorkbench"')
    expect(workspaceSource).toContain('stripAttachmentTabs')
    expect(workspaceSource).toContain('<AITextAttachmentReader')
    expect(workspaceSource).toContain(':can-open-attachment-in-workbench="!drilledChild && !mobileViewport && !workspaceCompact"')
    expect(agentDetailSource).toContain('isAttachmentTab')
    expect(agentDetailSource).toContain(':attachment-tabs="openAttachmentTabs"')
    expect(agentDetailSource).toContain('@open-attachment="openAttachmentInWorkbench"')
    expect(agentDetailSource).toContain('stripAttachmentTabs')
    expect(agentDetailSource).toContain('<AITextAttachmentReader')
    expect(agentDetailSource).toContain(':can-open-attachment-in-workbench="!workspaceCompact"')
  })

  it('wires server-tracked Pull Requests in AgentChat, Overview popovers, ThreadsWorkspace, and AgentDetail without auto-opening the workbench', () => {
    expect(chatSource).toContain('listSessionPullRequests')
    expect(chatSource).not.toContain('pullRequestsOf')
    expect(chatSource).not.toContain('extractPullRequestsFromItems')
    expect(chatSource).toContain("emit('pull-requests-change', [])")
    expect(chatSource).toContain("emit('pull-requests-change', items)")

    expect(workspaceSource).toContain('@pull-requests-change="onPullRequestsChange"')
    expect(workspaceSource).toContain('dismissSessionPullRequest')
    expect(workspaceSource).toContain(':pull-requests="mergedPullRequests"')
    expect(workspaceSource).toContain('<ThreadOverviewPopover')
    expect(workspaceSource).toContain('@open-pull-request="openPullRequestExternal"')
    const onPRsFn = workspaceSource.match(/function onPullRequestsChange\([\s\S]*?\n\}\n/)?.[0] ?? ''
    expect(onPRsFn).toBeTruthy()
    expect(onPRsFn).not.toContain('workspaceOpen.value = true')

    expect(agentDetailSource).toContain('@pull-requests-change="onPullRequestsChange"')
    expect(agentDetailSource).toContain('dismissSessionPullRequest')
    expect(agentDetailSource).toContain(':pull-requests="activeThreadPullRequests"')
    expect(agentDetailSource).toContain('<ThreadOverviewPopover')
    expect(agentDetailSource).toContain('@open-pull-request="openPullRequestExternal"')

    const prSectionSource = readFileSync(new URL('../components/ThreadPullRequestsSection.vue', import.meta.url), 'utf8')
    expect(prSectionSource).toContain(':href="safeExternalHref(pr.url) ?? undefined"')
    expect(prSectionSource).toContain(':aria-label="`Remove ${formatPullRequestNumber(pr)} from thread`"')
  })

  it('defers session title persistence to the server while keeping a first-line preview locally', () => {
    const createCall = chatSource.match(/const createInput = \(id: string\) => \(\{[\s\S]*?\}\)\n/)?.[0] ?? ''
    expect(createCall).toBeTruthy()
    expect(chatSource).toContain('authority.api.createSession(name, createInput(id))')
    expect(createCall).not.toContain('title:')
    expect(chatSource).toContain('firstLineTitlePreview(content)')
    expect(chatSource).toContain('pendingTitles')
    expect(chatSource).toContain('clearPendingTitle')

    expect(workspaceSource).toContain('pendingTitles')
    expect(workspaceSource).toContain('entryTitle(entry)')
    expect(workspaceSource).toContain('clearPendingTitle')
  })

  it('continues side questions as conversations, deletes persisted and draft side questions, and wires header actions', async () => {
    expect(workspaceSource).toContain('formatSideQuestionHeading(tab.title)')
    expect(workspaceSource).toContain('data-testid="side-question-head-title"')
    expect(workspaceSource).toContain('data-testid="side-question-continue-btn"')
    expect(workspaceSource).toContain('data-testid="side-question-delete-btn"')

    const scope = effectScope()
    try {
      const editSession = vi.fn(async (_agent: string, req: { sessionID: string; settings?: Record<string, unknown> }) => ({
        id: req.sessionID,
        title: 'Side thread',
        createdBy: 'u-1',
        visibility: 'private',
        settings: req.settings,
        eventSeq: 2,
        itemSeq: 2,
        createdAt: '2026-12-01T00:02:00Z',
        updatedAt: '2026-12-01T00:03:00Z',
      }))
      const discardSession = vi.fn(async () => {})
      const emit = vi.fn()
      const agents = [
        {
          metadata: { name: 'general-assistant', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'General Assistant', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const mainSession = {
        id: 'main-1',
        title: 'Main Thread',
        createdBy: 'u-1',
        visibility: 'private',
        model: 'm-1',
        eventSeq: 2,
        itemSeq: 4,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:01:00Z',
      }
      const sqPromote = {
        id: 'sq-promote',
        title: 'Promote me',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { kind: 'side-question', parentSessionId: 'main-1', parentItemSeq: 4, project: 'cat-club' },
        eventSeq: 2,
        itemSeq: 2,
        createdAt: '2026-12-01T00:02:00Z',
        updatedAt: '2026-12-01T00:02:00Z',
      }
      const sqDelete = {
        id: 'sq-delete',
        title: 'Delete me',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { kind: 'side-question', parentSessionId: 'main-1', parentItemSeq: 4 },
        eventSeq: 2,
        itemSeq: 2,
        createdAt: '2026-12-01T00:02:30Z',
        updatedAt: '2026-12-01T00:02:30Z',
      }
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-1',
        ctx: {
          cluster: 'c-1',
          fetch: vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ items: [] }), text: async () => '{}' })),
          user: { id: 'u-1', email: 'u1@example.com' },
        },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [mainSession, sqPromote, sqDelete],
        })),
        editSession,
        discardSession,
      }
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: 'general-assistant', threadId: 'main-1' },
          { emit, expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        activeEntries: { value: Array<{ session: { id: string } }> }
        sideQuestionEntries: { value: Array<{ session: { id: string } }> }
        openSideQuestionTabs: { value: Array<{ id: string; kind: string; title: string; closeable: boolean; sideQuestion?: { parentSessionId: string; parentItemSeq: number; sessionId?: string; draftKey: string } }> }
        openNewSideQuestion: (prompt?: string) => void
        reopenSideQuestion: (sessionId: string) => void
        continueSideQuestionAsConversation: (tab: unknown) => Promise<void>
        deleteSideQuestion: (tab: unknown) => Promise<void>
      }

      await Promise.resolve()
      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 10))

      // Unsent draft side-question closes without calling discardSession.
      setupState.openNewSideQuestion()
      expect(setupState.openSideQuestionTabs.value).toHaveLength(1)
      const draftTab = setupState.openSideQuestionTabs.value[0]
      await setupState.deleteSideQuestion(draftTab)
      expect(discardSession).not.toHaveBeenCalled()
      expect(setupState.openSideQuestionTabs.value).toHaveLength(0)

      // Promoting a persisted side question clears side-question settings, moves it to activeEntries, and navigates.
      setupState.reopenSideQuestion('sq-promote')
      const promoteTab = setupState.openSideQuestionTabs.value.find(t => t.sideQuestion?.sessionId === 'sq-promote')
      expect(promoteTab).toBeTruthy()
      await setupState.continueSideQuestionAsConversation(promoteTab)
      expect(editSession).toHaveBeenCalledWith('general-assistant', {
        sessionID: 'sq-promote',
        settings: { project: 'cat-club' },
      })
      expect(setupState.sideQuestionEntries.value.some(e => e.session.id === 'sq-promote')).toBe(false)
      expect(setupState.activeEntries.value.some(e => e.session.id === 'sq-promote')).toBe(true)
      expect(setupState.openSideQuestionTabs.value.some(t => t.id === promoteTab?.id)).toBe(false)
      expect(emit).toHaveBeenCalledWith('navigate', {
        kind: 'threads',
        agent: 'general-assistant',
        threadID: 'sq-promote',
      })

      // Deleting a persisted side question confirms, calls discardSession, removes from sideQuestionEntries, and closes the tab.
      vi.mocked(confirmDialog).mockClear()
      setupState.reopenSideQuestion('sq-delete')
      const deleteTab = setupState.openSideQuestionTabs.value.find(t => t.sideQuestion?.sessionId === 'sq-delete')
      expect(deleteTab).toBeTruthy()
      await setupState.deleteSideQuestion(deleteTab)
      expect(confirmDialog).toHaveBeenCalledWith(expect.objectContaining({
        title: 'Delete this side question?',
        danger: true,
        confirmLabel: 'Delete',
      }))
      expect(discardSession).toHaveBeenCalledWith('general-assistant', 'sq-delete')
      expect(setupState.sideQuestionEntries.value.some(e => e.session.id === 'sq-delete')).toBe(false)
      expect(setupState.openSideQuestionTabs.value.some(t => t.id === deleteTab?.id)).toBe(false)
    } finally {
      scope.stop()
    }
  })

  it('supports drag-and-drop across folders, manual reordering, rail-side menu positioning, and inline model icon on compact rows', async () => {
    const sidebarMenuSource = await import('../components/ThreadSidebarMenu.vue?raw')
    expect(sidebarMenuSource.default).toContain("manual: 'Manual'")
    expect(sidebarMenuSource.default).toContain("closest('aside')")
    expect(railItemSource).toContain('showInlineProviderIcon')
    expect(railItemSource).toContain("'is-compact': !showMetaRow")

    const storeMap = new Map<string, string>()
    const memStorage = {
      getItem: (k: string) => storeMap.get(k) ?? null,
      setItem: (k: string, v: string) => { storeMap.set(k, v) },
      removeItem: (k: string) => { storeMap.delete(k) },
    }
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    Object.defineProperty(globalThis, 'window', {
      value: { localStorage: memStorage, innerWidth: 1280, addEventListener: () => {}, removeEventListener: () => {} },
      configurable: true,
    })

    const scope = effectScope()
    try {
      const editSession = vi.fn(async (_agent: string, req: { sessionID: string; settings?: Record<string, unknown> }) => ({
        id: req.sessionID,
        title: req.sessionID === 't-1' ? 'Thread 1' : req.sessionID === 't-2' ? 'Thread 2' : 'Thread 3',
        createdBy: 'u-1',
        visibility: 'private',
        settings: req.settings,
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: req.sessionID === 't-1' ? '2026-12-01T00:03:00Z' : req.sessionID === 't-2' ? '2026-12-01T00:02:00Z' : '2026-12-01T00:01:00Z',
      }))
      const agents = [
        {
          metadata: { name: 'assistant-a', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'Assistant A', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
        {
          metadata: { name: 'assistant-b', resourceVersion: '1', uid: 'u-b' },
          spec: { displayName: 'Assistant B', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const t1 = {
        id: 't-1',
        title: 'Thread 1',
        createdBy: 'u-1',
        visibility: 'private',
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:03:00Z',
      }
      const t2 = {
        id: 't-2',
        title: 'Thread 2',
        createdBy: 'u-1',
        visibility: 'private',
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:02:00Z',
      }
      const t3 = {
        id: 't-3',
        title: 'Thread 3',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { folder: 'test' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:01:00Z',
      }
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-drag',
        ctx: {
          cluster: 'c-drag',
          fetch: vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ items: [] }), text: async () => '{}' })),
          user: { id: 'u-1', email: 'u1@example.com' },
        },
        sessions: vi.fn(async (agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : (agent === 'assistant-a' ? [t1, t2] : [t3]),
        })),
        editSession,
      }

      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: 'assistant-a', threadId: 't-1' },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        sidebarPrefs: { value: { groupBy: string; sortBy: string } }
        groupedActive: { value: Array<{ key: string; kind: string; label: string; agentName?: string; items: Array<{ agentName: string; session: { id: string } }> }> }
        startThreadDrag: (entry: { agentName: string; agentDisplayName: string; session: typeof t1 }, groupKey: string, event: DragEvent) => void
        dropThreadOnGroup: (group: { key: string; kind: string; label: string; agentName?: string; items?: unknown[] }, targetRowKey?: string, placement?: 'before' | 'after') => Promise<void>
        canDropInGroup: (entry: unknown, group: { kind: string; agentName?: string }) => boolean
        updateSidebarPrefs: (patch: Record<string, unknown>) => void
      }

      await Promise.resolve()
      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 10))

      const noneGroup = setupState.groupedActive.value.find(g => g.key === '__none__')
      const testGroup = setupState.groupedActive.value.find(g => g.key === 'f:test')
      expect(noneGroup?.items.map(e => e.session.id)).toEqual(['t-1', 't-2'])
      expect(testGroup?.items.map(e => e.session.id)).toEqual(['t-3'])

      // Reorder t-2 before t-1 inside No project: switches sortBy to manual and updates groupedActive order immediately.
      setupState.startThreadDrag(
        { agentName: 'assistant-a', agentDisplayName: 'Assistant A', session: t2 },
        '__none__',
        {} as DragEvent,
      )
      await setupState.dropThreadOnGroup(noneGroup!, 'assistant-a:t-1', 'before')
      expect(setupState.sidebarPrefs.value.sortBy).toBe('manual')
      expect(setupState.groupedActive.value.find(g => g.key === '__none__')?.items.map(e => e.session.id)).toEqual(['t-2', 't-1'])

      // Drag t-1 from No project into folder 'test': calls editSession with folder='test' and moves it into f:test.
      setupState.startThreadDrag(
        { agentName: 'assistant-a', agentDisplayName: 'Assistant A', session: t1 },
        '__none__',
        {} as DragEvent,
      )
      await setupState.dropThreadOnGroup(testGroup!, '', 'before')
      expect(editSession).toHaveBeenCalledWith('assistant-a', {
        sessionID: 't-1',
        settings: { folder: 'test' },
      })
      expect(setupState.groupedActive.value.find(g => g.key === 'f:test')?.items.map(e => e.session.id)).toEqual(['t-1', 't-3'])

      // Cross-agent drop is rejected in agent grouping mode.
      expect(
        setupState.canDropInGroup(
          { agentName: 'assistant-a', agentDisplayName: 'Assistant A', session: t1 },
          { kind: 'agent', agentName: 'assistant-b' },
        ),
      ).toBe(false)
      editSession.mockClear()
      setupState.startThreadDrag(
        { agentName: 'assistant-a', agentDisplayName: 'Assistant A', session: t1 },
        'a:assistant-a',
        {} as DragEvent,
      )
      await setupState.dropThreadOnGroup({ key: 'a:assistant-b', kind: 'agent', label: 'Assistant B', agentName: 'assistant-b', items: [] })
      expect(editSession).not.toHaveBeenCalled()
    } finally {
      scope.stop()
      if (!hadWindow) delete (globalThis as { window?: unknown }).window
      else Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
    }
  })

  it('wires per-user thread visibility defaults, filters, grouping, promotion, and side-question inheritance', async () => {
    expect(chatSource).toContain("props.initialVisibility ?? (props.pendingProject ? 'shared' : 'private')")
    expect(chatSource).toContain('visibility: chosenVisibility')
    expect(chatSource).toContain('<ThreadVisibilityControl')
    expect(railItemSource).toContain('thread-item-shared-icon')
    expect(hoverCardSource).toContain('thread-hover-visibility')
    expect(rowMenuSource).toContain('thread-menu-share')
    expect(workspaceSource).toContain(':side-question-visibility="activeSessionVisibility"')
    expect(workspaceSource).toContain('visibility: info.visibility ??')
    expect(workspaceSource).toContain('This private thread and its transcript will be permanently deleted.')
    expect(chatSource).toContain('This private chat and its transcript will be permanently deleted.')

    const { isSessionCreator } = await import('../threadActions')
    expect(isSessionCreator('', { id: 'u-1' })).toBe(false)
    expect(isSessionCreator('u-1', null)).toBe(false)
    expect(isSessionCreator('dex:u-1', { id: 'u-1' })).toBe(true)
    expect(isSessionCreator('dex:u-2', { id: 'u-1', email: 'u1@example.com' })).toBe(false)

    const storeMap = new Map<string, string>()
    const memStorage = {
      getItem: (k: string) => storeMap.get(k) ?? null,
      setItem: (k: string, v: string) => { storeMap.set(k, v) },
      removeItem: (k: string) => { storeMap.delete(k) },
    }
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    Object.defineProperty(globalThis, 'window', {
      value: { localStorage: memStorage, innerWidth: 1280, addEventListener: () => {}, removeEventListener: () => {} },
      configurable: true,
    })

    const scope = effectScope()
    try {
      const agents = [
        {
          metadata: { name: 'general-assistant', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'General Assistant', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const privThread = {
        id: 'priv-1', title: 'Private draft', createdBy: 'u-1', visibility: 'private' as const,
        eventSeq: 2, itemSeq: 4, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:02:00Z',
      }
      const sharedThread = {
        id: 'shared-1', title: 'Team thread', createdBy: 'u-2', visibility: 'shared' as const,
        eventSeq: 2, itemSeq: 4, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z',
      }
      const sqThread = {
        id: 'sq-priv-1',
        title: 'Side Q',
        createdBy: 'u-1',
        visibility: 'private' as const,
        settings: { kind: 'side-question', parentSessionId: 'priv-1', parentItemSeq: 1 },
        eventSeq: 1,
        itemSeq: 2,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:01:30Z',
      }
      const editSession = vi.fn(async (_agent: string, req: { sessionID: string; visibility?: 'private' | 'shared' }) => ({
        ...privThread,
        id: req.sessionID,
        visibility: req.visibility ?? 'shared',
      }))
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [{ name: 'app-1' }], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-1',
        ctx: { cluster: 'c-1', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [privThread, sqThread, sharedThread],
        })),
        editSession,
        discardSession: vi.fn(async () => {}),
      }
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: undefined, threadId: undefined },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        visibilityFilter: { value: '' | 'private' | 'shared' }
        filteredActive: { value: Array<{ session: { id: string; visibility: 'private' | 'shared' } }> }
        groupedActive: { value: Array<{ kind: string; visibility?: 'private' | 'shared'; items: Array<{ session: { id: string } }> }> }
        sideQuestionEntries: { value: Array<{ agentName: string; session: { id: string; visibility?: 'private' | 'shared' } }> }
        updateSidebarPrefs: (patch: { groupBy: 'project' | 'agent' | 'visibility' | 'none' }) => void
        canShareEntry: (entry: { agentName: string; agentDisplayName: string; session: typeof privThread | typeof sharedThread }) => boolean
        shareThread: (entry: { agentName: string; agentDisplayName: string; session: typeof privThread | typeof sharedThread }) => Promise<void>
        onSessionCreated: (info: { id: string; title: string; agent: string; project: string; folder: string; visibility?: 'private' | 'shared'; createdBy?: string }) => void
        onSessionUpdated: (info: { agent: string; session: typeof privThread | typeof sharedThread }) => void
      }

      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 15))

      expect(setupState.filteredActive.value.map(e => e.session.id)).toEqual(['priv-1', 'shared-1'])
      setupState.visibilityFilter.value = 'private'
      expect(setupState.filteredActive.value.map(e => e.session.id)).toEqual(['priv-1'])
      setupState.visibilityFilter.value = 'shared'
      expect(setupState.filteredActive.value.map(e => e.session.id)).toEqual(['shared-1'])
      setupState.visibilityFilter.value = ''

      setupState.updateSidebarPrefs({ groupBy: 'visibility' })
      expect(setupState.groupedActive.value.map(g => [g.kind, g.visibility, g.items.map(i => i.session.id)])).toEqual([
        ['visibility', 'private', ['priv-1']],
        ['visibility', 'shared', ['shared-1']],
      ])

      // Optimistic session creation honors passed visibility rather than hardcoding private.
      setupState.onSessionCreated({
        id: 'proj-sess', title: 'Project chat', agent: 'general-assistant', project: 'app-1', folder: '', visibility: 'shared',
      })
      const createdOptimistic = setupState.filteredActive.value.find(e => e.session.id === 'proj-sess')
      expect(createdOptimistic?.session.visibility).toBe('shared')

      expect(setupState.canShareEntry({ agentName: 'general-assistant', agentDisplayName: 'General Assistant', session: privThread })).toBe(true)
      expect(setupState.canShareEntry({ agentName: 'general-assistant', agentDisplayName: 'General Assistant', session: sharedThread })).toBe(false)

      // onSessionUpdated promotes attached side questions locally even if updated via live SSE.
      setupState.onSessionUpdated({ agent: 'general-assistant', session: { ...privThread, visibility: 'shared' } })
      expect(setupState.filteredActive.value.find(e => e.session.id === 'priv-1')?.session.visibility).toBe('shared')
      expect(setupState.sideQuestionEntries.value.find(e => e.session.id === 'sq-priv-1')?.session.visibility).toBe('shared')

      // Reset priv-1 back to private locally to test shareThread API action.
      setupState.onSessionUpdated({ agent: 'general-assistant', session: privThread })
      await setupState.shareThread({ agentName: 'general-assistant', agentDisplayName: 'General Assistant', session: privThread })
      expect(editSession).toHaveBeenCalledWith('general-assistant', { sessionID: 'priv-1', visibility: 'shared' })
    } finally {
      scope.stop()
      if (!hadWindow) delete (globalThis as { window?: unknown }).window
      else Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
    }
  })

  it('allows canShareEntry when createdBy matches only via workspace directory rbacIdentity', async () => {
    const storeMap = new Map<string, string>()
    const memStorage = {
      getItem: (k: string) => storeMap.get(k) ?? null,
      setItem: (k: string, v: string) => { storeMap.set(k, v) },
      removeItem: (k: string) => { storeMap.delete(k) },
    }
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    Object.defineProperty(globalThis, 'window', {
      value: { localStorage: memStorage, innerWidth: 1280, addEventListener: () => {}, removeEventListener: () => {} },
      configurable: true,
    })

    const scope = effectScope()
    try {
      const agents = [
        {
          metadata: { name: 'general-assistant', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'General Assistant', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const rbacThread = {
        id: 'priv-rbac', title: 'RBAC thread', createdBy: 'oidc:sub-alice', visibility: 'private' as const,
        eventSeq: 2, itemSeq: 4, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:02:00Z',
      }
      const otherThread = {
        id: 'priv-other', title: 'Other thread', createdBy: 'oidc:sub-bob', visibility: 'private' as const,
        eventSeq: 2, itemSeq: 4, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z',
      }
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeFetch = vi.fn(async () => ({
        ok: true,
        status: 200,
        json: async () => ({
          members: [
            { userId: 'u-1', email: 'alice@example.com', displayName: 'Alice', role: 'member', rbacIdentity: 'oidc:sub-alice' },
            { userId: 'u-2', email: 'bob@example.com', displayName: 'Bob', role: 'member', rbacIdentity: 'oidc:sub-bob' },
          ],
        }),
      }))
      const fakeApi = {
        cluster: 'c-1',
        ctx: { cluster: 'c-1', fetch: fakeFetch, user: { id: 'u-1', email: 'alice@example.com' } },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [rbacThread, otherThread],
        })),
        editSession: vi.fn(async () => rbacThread),
        discardSession: vi.fn(async () => {}),
      }
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: undefined, threadId: undefined },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        canShareEntry: (entry: { agentName: string; agentDisplayName: string; session: typeof rbacThread }) => boolean
      }

      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 15))

      expect(setupState.canShareEntry({ agentName: 'general-assistant', agentDisplayName: 'General Assistant', session: rbacThread })).toBe(true)
      expect(setupState.canShareEntry({ agentName: 'general-assistant', agentDisplayName: 'General Assistant', session: otherThread })).toBe(false)
    } finally {
      scope.stop()
      if (!hadWindow) delete (globalThis as { window?: unknown }).window
      else Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
    }
  })

  it('handles unpinning to own folder without editSession, rolls back failed drags, preserves snapshot settings on promote, and guards live running side questions', async () => {
    const storeMap = new Map<string, string>()
    const memStorage = {
      getItem: (k: string) => storeMap.get(k) ?? null,
      setItem: (k: string, v: string) => { storeMap.set(k, v) },
      removeItem: (k: string) => { storeMap.delete(k) },
    }
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    Object.defineProperty(globalThis, 'window', {
      value: { localStorage: memStorage, innerWidth: 1280, addEventListener: () => {}, removeEventListener: () => {} },
      configurable: true,
    })

    const scope = effectScope()
    try {
      const editSession = vi.fn(async (_agent: string, req: { sessionID: string; settings?: Record<string, unknown> }) => ({
        id: req.sessionID,
        title: 'Promoted',
        createdBy: 'u-1',
        visibility: 'private',
        settings: req.settings,
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:03:00Z',
      }))
      const discardSession = vi.fn(async () => {})
      const snapshot = vi.fn(async (_agent: string, req: { sessionID: string }) => ({
        session: {
          id: req.sessionID,
          title: 'Detached SQ',
          createdBy: 'u-1',
          visibility: 'private',
          settings: {
            kind: 'side-question',
            parentSessionId: 'main-1',
            parentItemSeq: 2,
            project: 'cat-club',
            reasoningEffortByModel: { 'm-1': 'high' },
          },
          eventSeq: 2,
          itemSeq: 2,
          createdAt: '2026-12-01T00:00:00Z',
          updatedAt: '2026-12-01T00:02:00Z',
        },
        items: [],
      }))
      const agents = [
        {
          metadata: { name: 'assistant-a', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'Assistant A', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const t1 = {
        id: 't-1',
        title: 'Thread 1',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { folder: 'test' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:03:00Z',
      }
      const t2 = {
        id: 't-2',
        title: 'Thread 2',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { folder: 'test' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:02:00Z',
      }
      const t3 = {
        id: 't-3',
        title: 'Thread 3',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { folder: 'other' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:01:00Z',
      }
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-r1',
        ctx: {
          cluster: 'c-r1',
          fetch: vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ items: [] }), text: async () => '{}' })),
          user: { id: 'u-1', email: 'u1@example.com' },
        },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [t1, t2, t3],
        })),
        editSession,
        discardSession,
        snapshot,
      }

      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: 'assistant-a', threadId: 't-1' },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        sidebarPrefs: { value: { sortBy: string } }
        pinnedKeys: { value: string[] }
        manualThreadOrder: { value: Record<string, string[]> }
        groupedActive: { value: Array<{ key: string; kind: string; label: string; items: Array<{ session: { id: string } }> }> }
        togglePinThread: (entry: { agentName: string; agentDisplayName: string; session: typeof t1 }) => void
        startThreadDrag: (entry: { agentName: string; agentDisplayName: string; session: typeof t1 }, groupKey: string, event: DragEvent) => void
        dropThreadOnGroup: (group: { key: string; kind: string; label: string; items?: unknown[] }, targetRowKey?: string, placement?: 'before' | 'after') => Promise<void>
        setSideQuestionChatRef: (tabID: string, el: unknown) => void
        continueSideQuestionAsConversation: (tab: { id: string; kind: 'side-question'; title: string; closeable: boolean; sideQuestion: { parentSessionId: string; parentItemSeq: number; sessionId?: string; draftKey: string } }) => Promise<void>
        deleteSideQuestion: (tab: { id: string; kind: 'side-question'; title: string; closeable: boolean; sideQuestion: { parentSessionId: string; parentItemSeq: number; sessionId?: string; draftKey: string } }) => Promise<void>
      }

      await Promise.resolve()
      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 10))

      // 1. Unpinning t-1 onto its own folder ('f:test') unpins without calling editSession.
      setupState.togglePinThread({ agentName: 'assistant-a', agentDisplayName: 'Assistant A', session: t1 })
      expect(setupState.pinnedKeys.value).toEqual(['assistant-a:t-1'])
      const testGroup = setupState.groupedActive.value.find(g => g.key === 'f:test')!
      setupState.startThreadDrag({ agentName: 'assistant-a', agentDisplayName: 'Assistant A', session: t1 }, '__pinned__', {} as DragEvent)
      await setupState.dropThreadOnGroup(testGroup, '', 'before')
      expect(setupState.pinnedKeys.value).toEqual([])
      expect(editSession).not.toHaveBeenCalled()

      // 2. Failed cross-folder drag rolls back pin, folder cache, manual order, and sortBy.
      setupState.togglePinThread({ agentName: 'assistant-a', agentDisplayName: 'Assistant A', session: t1 })
      expect(setupState.pinnedKeys.value).toEqual(['assistant-a:t-1'])
      const otherGroup = setupState.groupedActive.value.find(g => g.key === 'f:other')!
      editSession.mockRejectedValueOnce(new Error('network error'))
      setupState.startThreadDrag({ agentName: 'assistant-a', agentDisplayName: 'Assistant A', session: t1 }, '__pinned__', {} as DragEvent)
      await setupState.dropThreadOnGroup(otherGroup, 'assistant-a:t-3', 'before')
      expect(setupState.pinnedKeys.value).toEqual(['assistant-a:t-1'])
      expect(setupState.sidebarPrefs.value.sortBy).toBe('updated')
      expect(setupState.manualThreadOrder.value['f:other']).toBeUndefined()
      expect(setupState.groupedActive.value.find(g => g.key === 'f:other')?.items.map(e => e.session.id)).toEqual(['t-3'])

      // 3. Promoting a side question not present in sideQuestionEntries fetches snapshot so settings aren't wiped.
      editSession.mockClear()
      await setupState.continueSideQuestionAsConversation({
        id: 'side-question:sq-missing',
        kind: 'side-question',
        title: 'Detached SQ',
        closeable: true,
        sideQuestion: { parentSessionId: 'main-1', parentItemSeq: 2, sessionId: 'sq-missing', draftKey: 'sq-missing' },
      })
      expect(snapshot).toHaveBeenCalledWith('assistant-a', { sessionID: 'sq-missing', limit: 1 })
      expect(editSession).toHaveBeenCalledWith('assistant-a', {
        sessionID: 'sq-missing',
        settings: { project: 'cat-club', reasoningEffortByModel: { 'm-1': 'high' } },
      })

      // 4. deleteSideQuestion blocks without opening confirmDialog when live chat reports hasActiveTurn() === true.
      vi.mocked(confirmDialog).mockClear()
      setupState.setSideQuestionChatRef('side-question:sq-live', { hasActiveTurn: () => true })
      await setupState.deleteSideQuestion({
        id: 'side-question:sq-live',
        kind: 'side-question',
        title: 'Live SQ',
        closeable: true,
        sideQuestion: { parentSessionId: 'main-1', parentItemSeq: 2, sessionId: 'sq-live', draftKey: 'sq-live' },
      })
      expect(confirmDialog).not.toHaveBeenCalled()
      expect(discardSession).not.toHaveBeenCalled()
    } finally {
      scope.stop()
      if (!hadWindow) delete (globalThis as { window?: unknown }).window
      else Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
    }
  })

  it('preserves hidden manual-order keys under filters, avoids poisoning unlinked cache on failed move, and fetches snapshot when existing optimistic SQ lacks settings', async () => {
    const storeMap = new Map<string, string>()
    const memStorage = {
      getItem: (k: string) => storeMap.get(k) ?? null,
      setItem: (k: string, v: string) => { storeMap.set(k, v) },
      removeItem: (k: string) => { storeMap.delete(k) },
    }
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    Object.defineProperty(globalThis, 'window', {
      value: { localStorage: memStorage, innerWidth: 1280, addEventListener: () => {}, removeEventListener: () => {} },
      configurable: true,
    })

    const scope = effectScope()
    try {
      const editSession = vi.fn(async (_agent: string, req: { sessionID: string; settings?: Record<string, unknown> }) => ({
        id: req.sessionID,
        title: 'Updated',
        createdBy: 'u-1',
        visibility: 'private',
        settings: req.settings,
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:04:00Z',
      }))
      const snapshot = vi.fn(async (_agent: string, req: { sessionID: string }) => ({
        session: {
          id: req.sessionID,
          title: 'Optimistic SQ',
          createdBy: 'u-1',
          visibility: 'private',
          settings: {
            kind: 'side-question',
            parentSessionId: 'v-1',
            parentItemSeq: 1,
            project: 'proj-a',
            reasoningEffortByModel: { 'm-1': 'medium' },
          },
          eventSeq: 1,
          itemSeq: 1,
          createdAt: '2026-12-01T00:00:00Z',
          updatedAt: '2026-12-01T00:02:00Z',
        },
        items: [],
      }))
      const agents = [
        {
          metadata: { name: 'assistant-a', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'Assistant A', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const v1 = {
        id: 'v-1',
        title: 'Alpha visible',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { folder: 'work' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:03:00Z',
      }
      const hidden = {
        id: 'h-1',
        title: 'Zeta hidden',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { folder: 'work' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:02:00Z',
      }
      const v2 = {
        id: 'v-2',
        title: 'Alpha second',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { folder: 'work' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:01:00Z',
      }
      const ungrouped = {
        id: 'u-none',
        title: 'Ungrouped',
        createdBy: 'u-1',
        visibility: 'private',
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:00:30Z',
      }
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-r2',
        ctx: {
          cluster: 'c-r2',
          fetch: vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ items: [] }), text: async () => '{}' })),
          user: { id: 'u-1', email: 'u1@example.com' },
        },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [v1, hidden, v2, ungrouped],
        })),
        editSession,
        snapshot,
      }

      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: 'assistant-a', threadId: 'v-1' },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        searchQuery: { value: string }
        sidebarPrefs: { value: { sortBy: string } }
        manualThreadOrder: { value: Record<string, string[]> }
        groupedActive: { value: Array<{ key: string; kind: string; label: string; items: Array<{ session: { id: string } }> }> }
        startThreadDrag: (entry: { agentName: string; agentDisplayName: string; session: typeof v1 }, groupKey: string, event: DragEvent) => void
        dropThreadOnGroup: (group: { key: string; kind: string; label: string; items?: unknown[] }, targetRowKey?: string, placement?: 'before' | 'after') => Promise<void>
        moveThread: (entry: { agentName: string; agentDisplayName: string; session: typeof ungrouped }, target: { kind: 'project'; name: string }) => Promise<boolean>
        openNewSideQuestion: (prompt?: string) => void
        openSideQuestionTabs: { value: Array<{ id: string; kind: 'side-question'; title: string; closeable: boolean; sideQuestion?: { parentSessionId: string; parentItemSeq: number; sessionId?: string; draftKey: string } }> }
        onSideQuestionSessionCreated: (tabID: string, info: { id: string; title: string; agent: string; project: string; folder: string }) => void
        continueSideQuestionAsConversation: (tab: { id: string; kind: 'side-question'; title: string; closeable: boolean; sideQuestion?: { parentSessionId: string; parentItemSeq: number; sessionId?: string; draftKey: string } }) => Promise<void>
      }

      await Promise.resolve()
      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 10))

      // 1. Seed manual order for 'f:work', then filter out 'h-1' via searchQuery and drag 'v-2' before 'v-1'.
      setupState.sidebarPrefs.value = { ...setupState.sidebarPrefs.value, sortBy: 'manual' }
      setupState.manualThreadOrder.value = { 'f:work': ['assistant-a:v-1', 'assistant-a:h-1', 'assistant-a:v-2'] }
      setupState.searchQuery.value = 'Alpha'
      const filteredWorkGroup = setupState.groupedActive.value.find(g => g.key === 'f:work')!
      expect(filteredWorkGroup.items.map(e => e.session.id)).toEqual(['v-1', 'v-2'])

      setupState.startThreadDrag({ agentName: 'assistant-a', agentDisplayName: 'Assistant A', session: v2 }, 'f:work', {} as DragEvent)
      await setupState.dropThreadOnGroup(filteredWorkGroup, 'assistant-a:v-1', 'before')
      expect(setupState.manualThreadOrder.value['f:work']).toEqual(['assistant-a:v-2', 'assistant-a:v-1', 'assistant-a:h-1'])

      // 2. Failed moveThread from No project -> project does NOT leave an explicit unlinked ('') entry in sessionProjectCache.
      editSession.mockRejectedValueOnce(new Error('boom'))
      const moved = await setupState.moveThread(
        { agentName: 'assistant-a', agentDisplayName: 'Assistant A', session: ungrouped },
        { kind: 'project', name: 'proj-a' },
      )
      expect(moved).toBe(false)
      expect(isSessionProjectUnlinked('c-r2', 'assistant-a', ungrouped)).toBe(false)
      syncSessionProjectFromServer('c-r2', 'assistant-a', { id: 'u-none', settings: { project: 'proj-a' } })
      expect(isSessionProjectUnlinked('c-r2', 'assistant-a', { id: 'u-none', settings: { project: 'proj-a' } })).toBe(false)

      // 3. Optimistic side question in sideQuestionEntries still fetches snapshot so server reasoningEffortByModel isn't wiped.
      setupState.openNewSideQuestion()
      const sqTab = setupState.openSideQuestionTabs.value[0]!
      setupState.onSideQuestionSessionCreated(sqTab.id, {
        id: 'sq-optimistic',
        title: 'Optimistic SQ',
        agent: 'assistant-a',
        project: 'proj-a',
        folder: '',
      })
      const boundTab = setupState.openSideQuestionTabs.value.find(t => t.sideQuestion?.sessionId === 'sq-optimistic')!
      editSession.mockClear()
      await setupState.continueSideQuestionAsConversation(boundTab)
      expect(snapshot).toHaveBeenCalledWith('assistant-a', { sessionID: 'sq-optimistic', limit: 1 })
      expect(editSession).toHaveBeenCalledWith('assistant-a', {
        sessionID: 'sq-optimistic',
        settings: { project: 'proj-a', reasoningEffortByModel: { 'm-1': 'medium' } },
      })
    } finally {
      scope.stop()
      if (!hadWindow) delete (globalThis as { window?: unknown }).window
      else Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
    }
  })

  it('snapshots sibling groups on implicit switch to manual sort and prunes stale manual order on delete and complete snapshot', async () => {
    const storeMap = new Map<string, string>()
    const memStorage = {
      getItem: (k: string) => storeMap.get(k) ?? null,
      setItem: (k: string, v: string) => { storeMap.set(k, v) },
      removeItem: (k: string) => { storeMap.delete(k) },
    }
    const hadWindow = 'window' in globalThis
    const hadLocalStorage = 'localStorage' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    const origLocalStorage = (globalThis as { localStorage?: unknown }).localStorage
    Object.defineProperty(globalThis, 'window', {
      value: { localStorage: memStorage, innerWidth: 1280, addEventListener: () => {}, removeEventListener: () => {} },
      configurable: true,
    })
    Object.defineProperty(globalThis, 'localStorage', {
      value: memStorage,
      configurable: true,
    })

    const scope = effectScope()
    try {
      // Seed pre-existing stale manual order before setup mounts (simulating deleted threads/folders from earlier session).
      const storageKey = 'railgrid:agents:threads:manual-order:c-r3:u-1'
      memStorage.setItem(storageKey, JSON.stringify({
        'f:group-a': ['assistant-a:a-z', 'assistant-a:stale-1', 'assistant-a:a-a'],
        'f:deleted-folder': ['assistant-a:gone-1'],
      }))

      let nextContinue = false
      let cursorSeq = 0
      const a1 = {
        id: 'a-a',
        title: 'Alpha A',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { folder: 'group-a' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:01:00Z',
      }
      const a2 = {
        id: 'a-z',
        title: 'Zeta A',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { folder: 'group-a' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:05:00Z',
      }
      const b1 = {
        id: 'b-a',
        title: 'Alpha B',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { folder: 'group-b' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:01:00Z',
      }
      const b2 = {
        id: 'b-z',
        title: 'Zeta B',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { folder: 'group-b' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:05:00Z',
      }
      const agents = [
        {
          metadata: { name: 'assistant-a', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'Assistant A', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const discardSession = vi.fn(async () => {})
      const fakeApi = {
        cluster: 'c-r3',
        ctx: {
          cluster: 'c-r3',
          fetch: vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ items: [] }), text: async () => '{}' })),
          user: { id: 'u-1', email: 'u1@example.com' },
        },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [a1, a2, b1, b2],
          ...(nextContinue && !opts?.archived ? { continue: `cursor-${++cursorSeq}` } : {}),
        })),
        discardSession,
      }

      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: 'assistant-a', threadId: 'a-a' },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        sidebarPrefs: { value: { sortBy: string } }
        manualThreadOrder: { value: Record<string, string[]> }
        groupedActive: { value: Array<{ key: string; kind: string; label: string; items: Array<{ session: { id: string } }> }> }
        startThreadDrag: (entry: { agentName: string; agentDisplayName: string; session: typeof a1 }, groupKey: string, event: DragEvent) => void
        dropThreadOnGroup: (group: { key: string; kind: string; label: string; items?: unknown[] }, targetRowKey?: string, placement?: 'before' | 'after') => Promise<void>
        deleteThread: (entry: { agentName: string; agentDisplayName: string; session: typeof b2 }) => Promise<void>
        loadAllThreads: () => Promise<void>
      }

      await Promise.resolve()
      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 10))

      // 1. Initial complete snapshot pruned stale thread keys & deleted folder group while preserving valid order.
      expect(setupState.manualThreadOrder.value).toEqual({
        'f:group-a': ['assistant-a:a-z', 'assistant-a:a-a'],
      })

      // 2. Switch sortBy to 'title' (Alpha B comes before Zeta B even though b-z has newer updatedAt),
      //    then drag a-a before a-z. Sibling 'f:group-b' must keep its Title order ['b-a', 'b-z']!
      setupState.sidebarPrefs.value = { ...setupState.sidebarPrefs.value, sortBy: 'title' }
      const groupA = setupState.groupedActive.value.find(g => g.key === 'f:group-a')!
      const groupB = setupState.groupedActive.value.find(g => g.key === 'f:group-b')!
      expect(groupB.items.map(e => e.session.id)).toEqual(['b-a', 'b-z'])

      setupState.startThreadDrag({ agentName: 'assistant-a', agentDisplayName: 'Assistant A', session: a1 }, 'f:group-a', {} as DragEvent)
      await setupState.dropThreadOnGroup(groupA, 'assistant-a:a-z', 'before')

      expect(setupState.sidebarPrefs.value.sortBy).toBe('manual')
      expect(setupState.manualThreadOrder.value['f:group-b']).toEqual(['assistant-a:b-a', 'assistant-a:b-z'])
      expect(setupState.groupedActive.value.find(g => g.key === 'f:group-b')?.items.map(e => e.session.id)).toEqual(['b-a', 'b-z'])

      // 3. Partial snapshot (hasMore = true) must NOT prune manualThreadOrder keys outside fetched pages.
      setupState.manualThreadOrder.value = {
        ...setupState.manualThreadOrder.value,
        'f:group-older-page': ['assistant-a:old-1'],
      }
      nextContinue = true
      await setupState.loadAllThreads()
      expect(setupState.manualThreadOrder.value['f:group-older-page']).toEqual(['assistant-a:old-1'])

      // 4. deleteThread removes the deleted thread key from manualThreadOrder and persists immediately.
      await setupState.deleteThread({ agentName: 'assistant-a', agentDisplayName: 'Assistant A', session: b2 })
      expect(discardSession).toHaveBeenCalledWith('assistant-a', 'b-z')
      expect(setupState.manualThreadOrder.value['f:group-b']).toEqual(['assistant-a:b-a'])
      expect(JSON.parse(memStorage.getItem(storageKey) || '{}')['f:group-b']).toEqual(['assistant-a:b-a'])
    } finally {
      scope.stop()
      if (!hadWindow) delete (globalThis as { window?: unknown }).window
      else Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      if (!hadLocalStorage) delete (globalThis as { localStorage?: unknown }).localStorage
      else Object.defineProperty(globalThis, 'localStorage', { value: origLocalStorage, configurable: true })
    }
  })

  it('wires AgentChat session-turn-change emitter and ThreadsWorkspace handler', () => {
    expect(chatSource).toContain("'session-turn-change'")
    expect(chatSource).toContain("emit('session-turn-change'")
    expect(workspaceSource).toContain('@session-turn-change="onSessionTurnChange"')
  })
  it('toggles Notification Sound, suppresses active focused thread chimes, plays unfocused/background chimes, and deduplicates', async () => {
    const storeMap = new Map<string, string>()
    const memStorage = {
      getItem: (k: string) => storeMap.get(k) ?? null,
      setItem: (k: string, v: string) => { storeMap.set(k, v) },
      removeItem: (k: string) => { storeMap.delete(k) },
    }
    const hadStorage = 'localStorage' in globalThis
    const origStorage = (globalThis as { localStorage?: unknown }).localStorage
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    const hadDocument = 'document' in globalThis
    const origDocument = (globalThis as { document?: unknown }).document
    const hadAudioContext = 'AudioContext' in globalThis
    const origAudioContext = (globalThis as { AudioContext?: unknown }).AudioContext

    resetNotificationAudioContextForTest()
    const playedFrequencies: number[][] = []
    class FakeAudioContext {
      state: AudioContextState = 'running'
      currentTime = 0
      destination = {}
      resume = vi.fn(async () => {
        this.state = 'running'
      })
      createOscillator() {
        const freqBucket: number[] = []
        playedFrequencies.push(freqBucket)
        return {
          type: 'sine',
          frequency: {
            setValueAtTime: (freq: number) => {
              freqBucket.push(freq)
            },
          },
          connect: vi.fn(),
          start: vi.fn(),
          stop: vi.fn(),
        }
      }
      createGain() {
        return {
          gain: {
            setValueAtTime: vi.fn(),
            linearRampToValueAtTime: vi.fn(),
            exponentialRampToValueAtTime: vi.fn(),
          },
          connect: vi.fn(),
        }
      }
    }

    const fakeDocument = {
      hidden: false,
      hasFocus: () => true,
      addEventListener: () => {},
      removeEventListener: () => {},
    }

    Object.defineProperty(globalThis, 'localStorage', { value: memStorage, configurable: true })
    Object.defineProperty(globalThis, 'window', {
      value: { localStorage: memStorage, innerWidth: 1280, addEventListener: () => {}, removeEventListener: () => {}, focus: vi.fn() },
      configurable: true,
    })
    Object.defineProperty(globalThis, 'document', { value: fakeDocument, configurable: true })
    Object.defineProperty(globalThis, 'AudioContext', { value: FakeAudioContext, configurable: true })

    const scope = effectScope()
    try {
      const emit = vi.fn()
      const agents = [
        {
          metadata: { name: 'assistant-a', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'Assistant A', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const s1 = {
        id: 's-1',
        title: 'Active Thread',
        createdBy: 'u-1',
        visibility: 'private',
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:01:00Z',
      }
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-notif',
        ctx: {
          cluster: 'c-notif',
          fetch: vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ items: [] }), text: async () => '{}' })),
          user: { id: 'u-1', email: 'u1@example.com' },
        },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [s1],
        })),
        snapshot: vi.fn(async () => ({ session: s1, items: [], turns: [], requests: [], eventSeq: 1 })),
        editSession: vi.fn(),
        discardSession: vi.fn(),
      }

      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: 'assistant-a', threadId: 's-1' },
          { emit, expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        notificationSoundEnabled: { value: boolean }
        notificationSoundSupported: boolean
        toggleNotificationSound: () => void
        handleThreadNotification: (ev: {
          agentName: string
          sessionId: string
          sessionTitle?: string
          turnId?: string
          kind: 'completed' | 'failed' | 'approval' | 'question'
          detail?: string
        }) => void
      }

      expect(setupState.notificationSoundSupported).toBe(true)
      expect(setupState.notificationSoundEnabled.value).toBe(false)

      // Enabling plays a preview chime immediately (4 oscillators = 2 notes + harmonics) and persists '1'.
      setupState.toggleNotificationSound()
      expect(setupState.notificationSoundEnabled.value).toBe(true)
      expect(storeMap.get('railgrid:agents:threads:notification-sound')).toBe('1')
      expect(playedFrequencies.splice(0).flat()).toEqual([523.25, 1046.5, 783.99, 1567.98])

      // Suppressed when user is focused on the exact same active thread.
      setupState.handleThreadNotification({
        agentName: 'assistant-a',
        sessionId: 's-1',
        sessionTitle: 'Active Thread',
        turnId: 'turn-1',
        kind: 'completed',
      })
      expect(playedFrequencies).toHaveLength(0)

      // Plays when tab becomes hidden.
      fakeDocument.hidden = true
      setupState.handleThreadNotification({
        agentName: 'assistant-a',
        sessionId: 's-1',
        sessionTitle: 'Active Thread',
        turnId: 'turn-1',
        kind: 'completed',
      })
      expect(playedFrequencies.splice(0).flat()).toEqual([523.25, 1046.5, 783.99, 1567.98])

      // Deduplicated if fired again for the same turn.
      setupState.handleThreadNotification({
        agentName: 'assistant-a',
        sessionId: 's-1',
        sessionTitle: 'Active Thread',
        turnId: 'turn-1',
        kind: 'completed',
      })
      expect(playedFrequencies).toHaveLength(0)

      // Background thread plays approval chime even when tab is visible & focused.
      fakeDocument.hidden = false
      setupState.handleThreadNotification({
        agentName: 'assistant-a',
        sessionId: 's-bg',
        sessionTitle: 'Background Task',
        turnId: 'turn-bg',
        kind: 'approval',
      })
      expect(playedFrequencies.splice(0).flat()).toEqual([659.25, 1318.5, 880, 1760])

      // Background failure plays soft descending tone.
      setupState.handleThreadNotification({
        agentName: 'assistant-a',
        sessionId: 's-bg-2',
        sessionTitle: 'Background Fail',
        turnId: 'turn-fail',
        kind: 'failed',
      })
      expect(playedFrequencies.splice(0).flat()).toEqual([329.63, 659.26, 261.63, 523.26])

      // Toggling off mutes sound and persists '0'.
      setupState.toggleNotificationSound()
      expect(setupState.notificationSoundEnabled.value).toBe(false)
      expect(storeMap.get('railgrid:agents:threads:notification-sound')).toBe('0')
      expect(playedFrequencies).toHaveLength(0)
    } finally {
      scope.stop()
      resetNotificationAudioContextForTest()
      if (!hadStorage) delete (globalThis as { localStorage?: unknown }).localStorage
      else Object.defineProperty(globalThis, 'localStorage', { value: origStorage, configurable: true })
      if (!hadWindow) delete (globalThis as { window?: unknown }).window
      else Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      if (!hadDocument) delete (globalThis as { document?: unknown }).document
      else Object.defineProperty(globalThis, 'document', { value: origDocument, configurable: true })
      if (!hadAudioContext) delete (globalThis as { AudioContext?: unknown }).AudioContext
      else Object.defineProperty(globalThis, 'AudioContext', { value: origAudioContext, configurable: true })
    }
  })

  it('handles background transitions safely: live-status overlay, side questions, item-embedded requests, silent polling, and cluster reset', async () => {
    const storeMap = new Map<string, string>()
    storeMap.set('railgrid:agents:threads:notification-sound', '1')
    const memStorage = {
      getItem: (k: string) => storeMap.get(k) ?? null,
      setItem: (k: string, v: string) => { storeMap.set(k, v) },
      removeItem: (k: string) => { storeMap.delete(k) },
    }
    const hadStorage = 'localStorage' in globalThis
    const origStorage = (globalThis as { localStorage?: unknown }).localStorage
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    const hadDocument = 'document' in globalThis
    const origDocument = (globalThis as { document?: unknown }).document
    const hadAudioContext = 'AudioContext' in globalThis
    const origAudioContext = (globalThis as { AudioContext?: unknown }).AudioContext

    resetNotificationAudioContextForTest()
    const playedFrequencies: number[][] = []
    class FakeAudioContext {
      state: AudioContextState = 'running'
      currentTime = 0
      destination = {}
      resume = vi.fn(async () => {
        this.state = 'running'
      })
      createOscillator() {
        const freqBucket: number[] = []
        playedFrequencies.push(freqBucket)
        return {
          type: 'sine',
          onended: null as (() => void) | null,
          frequency: {
            setValueAtTime: (freq: number) => {
              freqBucket.push(freq)
            },
          },
          connect: vi.fn(),
          disconnect: vi.fn(),
          start: vi.fn(),
          stop: vi.fn(),
        }
      }
      createGain() {
        return {
          gain: {
            setValueAtTime: vi.fn(),
            linearRampToValueAtTime: vi.fn(),
            exponentialRampToValueAtTime: vi.fn(),
          },
          connect: vi.fn(),
          disconnect: vi.fn(),
        }
      }
    }

    const fakeDocument = {
      hidden: false,
      hasFocus: () => true,
      addEventListener: () => {},
      removeEventListener: () => {},
    }

    Object.defineProperty(globalThis, 'localStorage', { value: memStorage, configurable: true })
    Object.defineProperty(globalThis, 'window', {
      value: { localStorage: memStorage, innerWidth: 1280, addEventListener: () => {}, removeEventListener: () => {}, focus: vi.fn() },
      configurable: true,
    })
    Object.defineProperty(globalThis, 'document', { value: fakeDocument, configurable: true })
    Object.defineProperty(globalThis, 'AudioContext', { value: FakeAudioContext, configurable: true })

    const scope = effectScope()
    try {
      const agents = [
        {
          metadata: { name: 'assistant-a', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'Assistant A', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
        {
          metadata: { name: 'assistant-b', resourceVersion: '1', uid: 'u-b' },
          spec: { displayName: 'Assistant B', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      let resolveInitialSessions!: (res: { items: Record<string, unknown>[] }) => void
      const initialSessionsPromise = new Promise<{ items: Record<string, unknown>[] }>(resolve => {
        resolveInitialSessions = resolve
      })

      let sessionsPhase: 'initial' | 'sq-running' | 'sq-done' | 'bg-item-wait' | 'bg-turn-changed' | 'cluster-b' = 'initial'
      const sessionsMock = vi.fn(async (agent: string, opts?: { archived?: boolean }) => {
        if (opts?.archived) return { items: [] }
        if (agent === 'assistant-b') return { items: [] }
        if (sessionsPhase === 'initial') return initialSessionsPromise
        if (sessionsPhase === 'sq-running') {
          return {
            items: [
              { id: 's-1', title: 'Main 1', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z', activeTurnID: 't-1', activeTurnStatus: 'running' },
              { id: 's-2', title: 'Main 2', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z' },
              { id: 'sq-1', title: 'Side Q', createdBy: 'u-1', visibility: 'private', settings: { kind: 'side-question', parentSessionId: 's-1', parentItemSeq: 1 }, eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:02:00Z', activeTurnID: 't-sq', activeTurnStatus: 'running' },
            ],
          }
        }
        if (sessionsPhase === 'sq-done') {
          return {
            items: [
              { id: 's-1', title: 'Main 1', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z', activeTurnID: 't-1', activeTurnStatus: 'running' },
              { id: 's-2', title: 'Main 2', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z', activeTurnID: 't-item-wait', activeTurnStatus: 'running' },
              { id: 'sq-1', title: 'Side Q', createdBy: 'u-1', visibility: 'private', settings: { kind: 'side-question', parentSessionId: 's-1', parentItemSeq: 1 }, eventSeq: 2, itemSeq: 2, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:03:00Z' },
            ],
          }
        }
        if (sessionsPhase === 'bg-item-wait') {
          return {
            items: [
              { id: 's-1', title: 'Main 1', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z' },
              { id: 's-2', title: 'Main 2', createdBy: 'u-1', visibility: 'private', eventSeq: 2, itemSeq: 2, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:04:00Z', activeTurnID: 't-item-wait', activeTurnStatus: 'waiting' },
            ],
          }
        }
        if (sessionsPhase === 'bg-turn-changed') {
          return {
            items: [
              { id: 's-1', title: 'Main 1', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z' },
              { id: 's-2', title: 'Main 2', createdBy: 'u-1', visibility: 'private', eventSeq: 4, itemSeq: 4, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:05:00Z', activeTurnID: 't-next-2', activeTurnStatus: 'running' },
            ],
          }
        }
        return {
          items: [
            { id: 's-2', title: 'Cluster B Thread', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:06:00Z' },
          ],
        }
      })

      const snapshotMock = vi.fn(async (_agent: string, opts: { sessionID: string }) => {
        if (opts.sessionID === 'sq-1') {
          return {
            session: { id: 'sq-1', title: 'Side Q', settings: { kind: 'side-question', parentSessionId: 's-1', parentItemSeq: 1 } },
            turns: [{ id: 't-sq', sessionID: 'sq-1', status: 'completed', createdAt: '2026-12-01T00:02:00Z' }],
            items: [{ id: 'i-sq', turnID: 't-sq', seq: 1, type: 'agent_message', status: 'completed', content: 'Side answer' }],
            requests: [],
          }
        }
        if (sessionsPhase === 'bg-item-wait') {
          return {
            session: { id: 's-2', title: 'Main 2', activeTurnID: 't-item-wait', activeTurnStatus: 'waiting' },
            turns: [{ id: 't-item-wait', sessionID: 's-2', status: 'waiting', createdAt: '2026-12-01T00:03:00Z' }],
            items: [
              {
                id: 'i-req',
                turnID: 't-item-wait',
                seq: 2,
                type: 'approval',
                status: 'in_progress',
                data: { id: 'req-embedded-1', turnID: 't-item-wait', kind: 'approval', state: 'pending', prompt: 'Allow tool?', createdAt: '2026-12-01T00:03:01Z' },
              },
            ],
            requests: [],
          }
        }
        if (sessionsPhase === 'bg-turn-changed') {
          return {
            session: { id: 's-2', title: 'Main 2', activeTurnID: 't-next-2', activeTurnStatus: 'running' },
            turns: [
              { id: 't-item-wait', sessionID: 's-2', status: 'completed', createdAt: '2026-12-01T00:03:00Z' },
              { id: 't-next-2', sessionID: 's-2', status: 'running', createdAt: '2026-12-01T00:05:00Z' },
            ],
            items: [{ id: 'i-prev', turnID: 't-item-wait', seq: 3, type: 'agent_message', status: 'completed', content: 'Finished prior turn' }],
            requests: [],
          }
        }
        return {
          session: { id: opts.sessionID },
          turns: [{ id: 't-1', sessionID: opts.sessionID, status: 'completed', createdAt: '2026-12-01T00:01:00Z' }],
          items: [],
          requests: [],
        }
      })

      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = reactive({
        cluster: 'c-1',
        ctx: {
          cluster: 'c-1',
          fetch: vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ items: [] }), text: async () => '{}' })),
          user: { id: 'u-1', email: 'u1@example.com' },
        },
        sessions: sessionsMock,
        snapshot: snapshotMock,
        editSession: vi.fn(),
        discardSession: vi.fn(),
      })
      const componentProps = reactive({
        store: fakeStore,
        api: fakeApi,
        agent: 'assistant-a',
        threadId: 's-1',
      })

      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(componentProps, { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} }),
      ) as {
        activeEntries: { value: Array<{ agentName: string; session: { id: string; activeTurnID?: string; activeTurnStatus?: string } }> }
        loadingThreads: { value: boolean }
        onAgentTurnStatus: (info: { agent: string; sessionId: string; turnId?: string; status?: string }) => void
        loadAllThreads: (opts?: { silent?: boolean }) => Promise<void>
        handleThreadNotification: (ev: { agentName: string; sessionId: string; turnId?: string; kind: 'completed' | 'failed' | 'approval' | 'question'; sideQuestion?: boolean }) => void
        workbench: { value: { tabs: unknown[]; activeTabID: string } }
        workspaceOpen: { value: boolean }
      }

      // 1. Live turn status emitted while initial loadAllThreads is in flight is preserved after stale snapshot resolves.
      const flushAsync = async () => {
        for (let i = 0; i < 6; i++) await Promise.resolve()
      }
      setupState.onAgentTurnStatus({ agent: 'assistant-a', sessionId: 's-1', turnId: 't-1', status: 'running' })
      resolveInitialSessions({
        items: [
          { id: 's-1', title: 'Main 1', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z' },
          { id: 's-2', title: 'Main 2', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z' },
        ],
      })
      await flushAsync()
      const s1AfterInitial = setupState.activeEntries.value.find(e => e.session.id === 's-1')
      expect(s1AfterInitial?.session.activeTurnStatus).toBe('running')
      expect(s1AfterInitial?.session.activeTurnID).toBe('t-1')

      // Switch active thread away to s-2; background sq-1 running and completing in silent poll plays chime & skips archived/loadingThreads.
      componentProps.threadId = 's-2'
      await nextTick()
      sessionsPhase = 'sq-running'
      sessionsMock.mockClear()
      await setupState.loadAllThreads({ silent: true })
      expect(setupState.loadingThreads.value).toBe(false)
      expect(sessionsMock.mock.calls.some(call => call[1]?.archived === true)).toBe(false)

      sessionsPhase = 'sq-done'
      await setupState.loadAllThreads({ silent: true })
      await flushAsync()
      expect(playedFrequencies.splice(0).flat()).toEqual([523.25, 1046.5, 783.99, 1567.98])

      // 2. Background transition into 'waiting' via item-embedded request plays approval chime.
      componentProps.threadId = 's-1'
      await nextTick()
      sessionsPhase = 'bg-item-wait'
      await setupState.loadAllThreads({ silent: true })
      await flushAsync()
      expect(playedFrequencies.splice(0).flat()).toEqual([659.25, 1318.5, 880, 1760])

      // 3. Turn-ID replacement (previous turn completed and a new turn is already running) detects prior turn completion.
      sessionsPhase = 'bg-turn-changed'
      await setupState.loadAllThreads({ silent: true })
      await flushAsync()
      expect(playedFrequencies.splice(0).flat()).toEqual([523.25, 1046.5, 783.99, 1567.98])

      // 4. Side-question suppression requires matching agentName even if same session ID existed in a tab.
      setupState.workspaceOpen.value = true
      setupState.workbench.value = {
        activeTabID: 'sq-tab-1',
        tabs: [
          { id: 'sq-tab-1', kind: 'side-question', title: 'SQ', closable: true, sideQuestion: { parentSessionId: 's-1', parentItemSeq: 1, sessionId: 'sq-1', draftKey: 'k' } },
        ],
      }
      setupState.handleThreadNotification({ agentName: 'assistant-b', sessionId: 'sq-1', turnId: 't-other-agent', kind: 'completed', sideQuestion: true })
      expect(playedFrequencies.splice(0).flat()).toEqual([523.25, 1046.5, 783.99, 1567.98])

      // 5. Switching cluster resets notifiedEventKeys (so the same turnKey notifies again in another cluster) and clears stale tracking.
      sessionsPhase = 'cluster-b'
      fakeApi.cluster = 'c-2'
      fakeApi.ctx.cluster = 'c-2'
      await nextTick()
      await flushAsync()
      setupState.handleThreadNotification({ agentName: 'assistant-b', sessionId: 'sq-1', turnId: 't-other-agent', kind: 'completed', sideQuestion: true })
      expect(playedFrequencies.splice(0).flat()).toEqual([523.25, 1046.5, 783.99, 1567.98])
    } finally {
      scope.stop()
      resetNotificationAudioContextForTest()
      if (!hadStorage) delete (globalThis as { localStorage?: unknown }).localStorage
      else Object.defineProperty(globalThis, 'localStorage', { value: origStorage, configurable: true })
      if (!hadWindow) delete (globalThis as { window?: unknown }).window
      else Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      if (!hadDocument) delete (globalThis as { document?: unknown }).document
      else Object.defineProperty(globalThis, 'document', { value: origDocument, configurable: true })
      if (!hadAudioContext) delete (globalThis as { AudioContext?: unknown }).AudioContext
      else Object.defineProperty(globalThis, 'AudioContext', { value: origAudioContext, configurable: true })
    }
  })

  it('wires AgentChat history/session seeding and side-question turn-status forwarding safely', () => {
    const loadEarlierMatch = chatSource.match(/async function loadEarlierMessages[\s\S]*?(?=\nfunction openSession)/)?.[0] ?? ''
    expect(loadEarlierMatch).toContain('prevPendingRequestIDs')
    expect(loadEarlierMatch).toContain('seenTerminalTurnIDs.add')
    expect(loadEarlierMatch).toContain('seenPendingRequestIDs.add')

    const seedSeenMatch = chatSource.match(/function seedSeenSetsFromState[\s\S]*?(?=\nfunction hydrateSnapshotMetadata)/)?.[0] ?? ''
    expect(seedSeenMatch).toContain('pendingRequests(state)')
    const openSessionMatch = chatSource.match(/function openSession[\s\S]*?(?=\n\/\/ A turn a Run started)/)?.[0] ?? ''
    expect(openSessionMatch).toContain('opts?: { fresh?: boolean }')
    expect(openSessionMatch).toContain('seedSeenSetsFromState(state, opts)')

    const submitMatch = chatSource.match(/async function submitMessage[\s\S]*?(?=\nfunction send)/)?.[0] ?? ''
    expect(submitMatch).toContain('openSession(session, { fresh: true })')
    expect(submitMatch).toContain('if (props.name === name && sessionID.value === session)')

    expect(workspaceSource).toContain('@turn-status="onAgentTurnStatus"')
  })

  it('opens cited projects in the workbench preview sidepane and anchors workbench across multi-project threads', () => {
    expect(workspaceSource).toContain(':can-open-project-in-workbench="!drilledChild"')
    expect(workspaceSource).toContain('@open-project="openProjectInWorkbench"')
    expect(workspaceSource).toContain('@session-projects="onSessionProjects"')
    expect(workspaceSource).toContain(':projects="activeThreadProjects"')
    expect(workspaceSource).toContain('@select-project="selectWorkbenchProject"')
    expect(chatSource).toContain('canOpenProjectInWorkbench?: boolean')
    expect(chatSource).toContain("'open-project': [projectName: string]")
    expect(chatSource).toContain(':can-open-project-in-workbench="canOpenProjectInWorkbench"')
    expect(chatSource).toContain('@open-project="emit(\'open-project\', $event)"')

    const anchorSlice = workspaceSource.match(
      /function onSessionProject\(projectName: string\)[\s\S]*?(?=\nfunction stripProjectFromEntries)/,
    )?.[0] ?? ''
    expect(anchorSlice).toBeTruthy()
    const compiledAnchor = ts.transpileModule(anchorSlice, {
      compilerOptions: { target: ts.ScriptTarget.ES2020 },
    }).outputText

    const anchoredProjectName = ref('chicago-weather')
    const sessionProjectName = ref('chicago-weather')
    const sessionProjects = ref<string[]>(['chicago-weather', 'chicago-weather-hub'])
    const pendingProject = ref('')
    const activeSessionID = ref('chat-1')
    const activeEntries = ref<unknown[]>([])
    const projectRefreshTick = ref(0)
    const activeProjectName = computed(() => anchoredProjectName.value || sessionProjectName.value)
    const workspaceOpen = ref(false)
    const requestedSkill = ref<unknown>(null)
    let skillRequestNonce = 0
    const ensureWorkbenchSurfaceMounted = vi.fn()
    const loadAllThreads = vi.fn(async () => {})
    const store = {
      project: vi.fn((name: string) => (name === 'existing-proj' ? { name } : undefined)),
      refresh: vi.fn(async () => {}),
    }
    const workbench = ref(
      enrichWorkbenchForProject(
        {
          tabs: [
            { id: 'side-question:sq-1', kind: 'side-question', title: 'Side question', closeable: true, sideQuestion: { parentSessionId: 's-1', parentItemSeq: 1, draftKey: 'k' } },
          ],
          activeTabID: 'side-question:sq-1',
        },
        'preview',
      ),
    )
    expect(workbench.value.activeTabID).toBe('side-question:sq-1')

    const drilledChild = ref<unknown>(null)
    const sessionProjectsSynced = ref(false)
    const fn = new Function(
      'drilledChild', 'pendingProject', 'anchoredProjectName', 'sessionProjectName', 'sessionProjects', 'sessionProjectsSynced', 'activeProjectName',
      'activeSessionID', 'activeEntries', 'projectRefreshTick', 'requestedSkill', 'skillRequestNonce',
      'props', 'workbench', 'workspaceOpen', 'normalizeProjectList',
      'openAgentWorkbenchTab', 'activateAgentWorkbenchTab', 'enrichWorkbenchForProject', 'ensureWorkbenchSurfaceMounted', 'loadAllThreads',
      'watch', 'codeFileOpenRequest', 'codeFileOpenNonce', 'activeSessionHasEdgeWorkspace', 'enrichWorkbenchForEdgeWorkspace',
      `${compiledAnchor}
      return { onSessionProject, onSessionProjects, onProjectBound, selectWorkbenchProject, openProjectInWorkbench }`,
    )(
      drilledChild, pendingProject, anchoredProjectName, sessionProjectName, sessionProjects, sessionProjectsSynced, activeProjectName,
      activeSessionID, activeEntries, projectRefreshTick, requestedSkill, skillRequestNonce,
      { store }, workbench, workspaceOpen, (list: string[]) => Array.from(new Set(list)),
      (wb: { tabs: unknown[]; activeTabID: string }, tab: string) => ({ ...wb, activeTabID: tab }),
      activateAgentWorkbenchTab, enrichWorkbenchForProject, ensureWorkbenchSurfaceMounted, loadAllThreads,
      () => {}, ref(null), 0, ref(false), (wb: unknown) => wb,
    )

    fn.openProjectInWorkbench('  chicago-weather-hub  ')
    expect(anchoredProjectName.value).toBe('chicago-weather-hub')
    expect(activeProjectName.value).toBe('chicago-weather-hub')
    expect(store.project).toHaveBeenCalledWith('chicago-weather-hub')
    expect(store.refresh).toHaveBeenCalledWith('projects')
    expect(workbench.value.activeTabID).toBe('preview')
    expect(workbench.value.tabs.some(t => t.id === 'preview')).toBe(true)
    expect(workspaceOpen.value).toBe(true)

    // Subsequent session-project / touchedProjects echoes from AgentChat must NOT revert an explicit user/folder anchor.
    fn.onSessionProject('chicago-weather')
    fn.onSessionProjects(['chicago-weather'])
    expect(anchoredProjectName.value).toBe('chicago-weather-hub')
    expect(activeProjectName.value).toBe('chicago-weather-hub')

    // onSessionProjects updates touchedProjects without overwriting sessionProjectName.
    sessionProjectName.value = ''
    fn.onSessionProjects(['touched-only'])
    expect(sessionProjectName.value).toBe('')
    expect(sessionProjects.value).toEqual(['touched-only'])

    // Selecting the same thread from a different Project folder anchors the workbench to that folder's project.
    const s = setupThreadsState({ agent: 'another-bot', threadId: 'chat-multi' })
    s.selectThread({ agentName: 'another-bot', session: { id: 'chat-multi' } }, 'chicago-weather-hub')
    expect(s.anchoredProjectName.value).toBe('chicago-weather-hub')
    expect(s.activeProjectName.value).toBe('chicago-weather-hub')
    s.selectThread({ agentName: 'another-bot', session: { id: 'chat-multi' } }, 'chicago-weather')
    expect(s.anchoredProjectName.value).toBe('chicago-weather')
    expect(s.activeProjectName.value).toBe('chicago-weather')
  })

  it('hydrates snapshots purely from server session settings without calling editSession or scraping pageContext', async () => {
    const hydrateSlice = chatSource.match(
      /function sessionAffinityKey\([\s\S]*?(?=\nconst seenProjectMutationItems)/,
    )?.[0] ?? ''
    const sessionsWatcherSlice = chatSource.match(
      /\/\/ The session's title and server-authoritative project affinity follow the journal \(session\.updated\)\.[\s\S]*?(?=\nasync function setSessionProject\()/,
    )?.[0] ?? ''
    expect(hydrateSlice).toBeTruthy()
    expect(sessionsWatcherSlice).toBeTruthy()
    expect(chatSource).not.toContain('extractProjectFromPageContext')
    expect(chatSource).not.toContain('extractProjectFromToolItem')
    expect(chatSource).not.toContain('setSessionProjects(')
    expect(chatSource).not.toContain('persistedProjectsBySession')

    const compiled = ts.transpileModule(`${hydrateSlice}\n${sessionsWatcherSlice}\n`, {
      compilerOptions: { target: ts.ScriptTarget.ES2022 },
    }).outputText

    const editSession = vi.fn()
    const syncSessionProjectFromServer = vi.fn()
    const emitSessionProjects = vi.fn()
    const emit = vi.fn()
    const toast = vi.fn()
    const refresh = vi.fn(async () => {})
    const seenProjectMutationItems = new Set<string>()
    const seenLiveUIMocks = new Set<string>()
    const lastKnownHomeBySession = new Map<string, string | null>()
    const lastKnownTouchedCountBySession = new Map<string, number>()
    const sessions = ref<Array<{ id: string; title?: string; settings?: Record<string, unknown> }>>([])
    const chatVersion = ref(0)
    const sessionID = ref('chat-3432')
    const sessionHydrated = ref(true)
    const chat = ref<{ session?: { id: string; title?: string; settings?: Record<string, unknown> } } | null>(null)

    const projectFromSession = (s?: { settings?: Record<string, unknown> }) => {
      if (!s?.settings || s.settings.projectUnlinked === true) return null
      return typeof s.settings.project === 'string' && s.settings.project.trim() ? s.settings.project.trim() : null
    }
    const touchedProjectsFromSession = (s?: { settings?: Record<string, unknown> }) => {
      const list = s?.settings?.touchedProjects
      return Array.isArray(list) ? list.filter((v): v is string => typeof v === 'string') : []
    }

    const api = { cluster: 'c1', editSession }
    const props = { api, name: 'workspace-assistant', store: { refresh } }
    const scope = effectScope()
    try {
      const runner = scope.run(() => new Function(
        'watch', 'props', 'chat', 'chatVersion', 'sessionID', 'sessionHydrated',
        'sessions', 'seenProjectMutationItems', 'seenLiveUIMocks',
        'syncSessionProjectFromServer', 'resolveSessionProject', 'touchedProjectsFromSession',
        'lastKnownHomeBySession', 'lastKnownTouchedCountBySession', 'emitSessionProjects', 'emit', 'toast',
        'mergeSessionMonotonic', 'clearPendingTitle',
        `${compiled}
        return { hydrateSnapshotMetadata, sessionAffinityKey }`,
      )(
        watch, props, chat, chatVersion, sessionID, sessionHydrated,
        sessions, seenProjectMutationItems, seenLiveUIMocks,
        syncSessionProjectFromServer,
        (_c: string, _n: string, s?: { settings?: Record<string, unknown> }) => projectFromSession(s),
        touchedProjectsFromSession,
        lastKnownHomeBySession,
        lastKnownTouchedCountBySession,
        emitSessionProjects,
        emit,
        toast,
        mergeSessionMonotonic,
        () => {},
      )) as {
        hydrateSnapshotMetadata: (
          a: typeof api,
          n: string,
          id: string,
          snap: Record<string, unknown>,
          opts?: { prefetched?: boolean; fresh?: boolean; resolvedSession?: Record<string, unknown> },
        ) => void
        sessionAffinityKey: (c: string, n: string, id: string) => string
      }

      const snapshot = {
        session: {
          id: 'chat-3432',
          title: 'Server title',
          settings: {
            project: 'chicago-weather',
            projects: ['chicago-weather', 'legacy-read-only'],
            touchedProjects: ['chicago-weather-hub'],
          },
        },
        items: [{ id: 'tool-1', type: 'tool_call', status: 'completed' }],
      }

      runner.hydrateSnapshotMetadata(api, 'workspace-assistant', 'chat-3432', snapshot)
      expect(editSession).not.toHaveBeenCalled()
      expect(syncSessionProjectFromServer).toHaveBeenCalledWith('c1', 'workspace-assistant', snapshot.session)
      expect(lastKnownHomeBySession.get(runner.sessionAffinityKey('c1', 'workspace-assistant', 'chat-3432'))).toBe('chicago-weather')
      expect(lastKnownTouchedCountBySession.get(runner.sessionAffinityKey('c1', 'workspace-assistant', 'chat-3432'))).toBe(1)
      expect(emitSessionProjects).toHaveBeenCalledWith('chat-3432', 'chicago-weather', ['chicago-weather-hub'])
      expect(seenProjectMutationItems.has('tool-1')).toBe(true)

      // 1. Stale snapshot.session + fresher resolvedSession must NOT false-toast on open.
      const staleSnap = { session: { id: 'chat-stale', settings: {} }, items: [] }
      const fresherResolved = {
        id: 'chat-stale',
        settings: { project: 'existing-app', touchedProjects: ['existing-app'] },
      }
      sessionID.value = 'chat-stale'
      runner.hydrateSnapshotMetadata(api, 'workspace-assistant', 'chat-stale', staleSnap, { resolvedSession: fresherResolved })
      chat.value = { session: fresherResolved }
      chatVersion.value++
      await nextTick()
      expect(emit).not.toHaveBeenCalledWith('project-bound', expect.anything())
      expect(toast).not.toHaveBeenCalled()

      // 2. Server auto-home (null -> project + touchedProjects growth) emits project-bound + toast.
      sessionID.value = 'chat-auto'
      const autoKey = runner.sessionAffinityKey('c1', 'workspace-assistant', 'chat-auto')
      lastKnownHomeBySession.set(autoKey, null)
      lastKnownTouchedCountBySession.set(autoKey, 0)
      chat.value = {
        session: { id: 'chat-auto', settings: { project: 'new-app', touchedProjects: ['new-app'] } },
      }
      chatVersion.value++
      await nextTick()
      expect(emit).toHaveBeenCalledWith('project-bound', 'new-app')
      expect(toast).toHaveBeenCalledWith('ok', 'Created project "new-app" and enriched workbench.')

      // 3. Manual move (null -> project WITHOUT touchedProjects growth) must NOT toast or emit project-bound.
      emit.mockClear()
      toast.mockClear()
      sessionID.value = 'chat-move'
      const moveKey = runner.sessionAffinityKey('c1', 'workspace-assistant', 'chat-move')
      lastKnownHomeBySession.set(moveKey, null)
      lastKnownTouchedCountBySession.set(moveKey, 0)
      chat.value = {
        session: { id: 'chat-move', settings: { project: 'existing-app' } },
      }
      chatVersion.value++
      await nextTick()
      expect(emit).not.toHaveBeenCalledWith('project-bound', expect.anything())
      expect(toast).not.toHaveBeenCalled()

      // 4. Fresh turn-1 race: create_project finished before initial snapshot returned.
      emit.mockClear()
      toast.mockClear()
      sessionID.value = 'chat-fresh'
      const freshKey = runner.sessionAffinityKey('c1', 'workspace-assistant', 'chat-fresh')
      lastKnownHomeBySession.set(freshKey, null)
      lastKnownTouchedCountBySession.set(freshKey, 0)
      runner.hydrateSnapshotMetadata(
        api,
        'workspace-assistant',
        'chat-fresh',
        { session: { id: 'chat-fresh', settings: { project: 'race-app', touchedProjects: ['race-app'] } }, items: [] },
        { fresh: true },
      )
      expect(emit).toHaveBeenCalledWith('project-bound', 'race-app')
      expect(toast).toHaveBeenCalledWith('ok', 'Created project "race-app" and enriched workbench.')

      // Unscoped snapshot with only legacy projects[] stays unscoped (null home, empty touched).
      emitSessionProjects.mockClear()
      const unscopedSnap = {
        session: {
          id: 'chat-unscoped',
          settings: { projects: ['legacy-a', 'legacy-b'] },
        },
        items: [],
      }
      runner.hydrateSnapshotMetadata(api, 'workspace-assistant', 'chat-unscoped', unscopedSnap)
      expect(editSession).not.toHaveBeenCalled()
      expect(emitSessionProjects).toHaveBeenCalledWith('chat-unscoped', null, [])
    } finally {
      scope.stop()
    }

    // Decouple Workbench preview from <railgrid-page-context>.
    expect(chatSource).toContain('const boundProjectForContext = resolveSessionProject(authority.api.cluster, name, existingSession)')
    expect(chatSource).not.toContain('const boundProjectForContext = props.activeProject?.trim()')
    // Unlink button only enabled when previewing the thread's home project.
    expect(workspaceSource).toContain(':can-unlink="Boolean(activeSessionID && activeHomeProject && activeProjectName === activeHomeProject && !drilledChild)"')
    // ThreadOverviewPopover displays touchedProjects and opens them in workbench.
    expect(workspaceSource).toContain(':projects="activeTouchedProjectItems"')
    expect(workspaceSource).toContain('@select-project="openProjectInWorkbench"')
    // session-updated signature includes project, touchedProjects, and projectUnlinked.
    expect(chatSource).toContain("touchedProjectsFromSession(liveSession).join(',')")
    expect(chatSource).toContain("liveSession.settings?.projectUnlinked ? 1 : 0")
  })

  it('refreshes projects on live mutating tool calls and relies on server session.updated for auto-home', () => {
    expect(chatSource).toContain('if (isProjectMutationToolItem(item)) mutatedAny = true')
    expect(chatSource).toContain("if (sessionHydrated.value && prevHome === null && nextHome && nextTouched.includes(nextHome) && nextTouched.length > prevTouchedCount)")
    expect(chatSource).toContain("emit('project-bound', nextHome)")
    expect(chatSource).toContain("emit('project-updated', effectiveActiveProject.value || '')")
    // Live watcher must prefer fresher SSE session over stale loadSessions() poll.
    expect(chatSource).toContain('const effectiveSession = pickFresherSession(')
    // Cached/prefetched openSession merges fresherKnownSession before seeding baseline.
    expect(chatSource).toContain('hydrateSnapshotMetadata(api, name, id, pendingSnapshot, { prefetched: true, resolvedSession: cached.state.session })')
    // Intra-folder drag drop checks strict single home project membership.
    expect(workspaceSource).toContain("group.kind === 'project'\n    ? entryProject === group.label")
  })

  it('follows only toolConnections when a project workbench is open in /threads', () => {
    expect(workspaceSource).not.toContain('const WORKBENCH_SLICES')
    expect(workspaceSource).toContain("const PROJECT_WORKBENCH_SLICES: SliceKey[] = ['toolConnections']")
    expect(workspaceSource).not.toContain('stopWorkbenchFollow')
    expect(workspaceSource).not.toContain('clearWorkbenchFollow')
    expect(workspaceSource).not.toContain('ensureWorkbenchSurfaceMounted')
  })

  it('hides removed cloud and local project groups by default with search, multi-project, and active-URL escape hatches', async () => {
    const storeMap = new Map<string, string>()
    const memStorage = {
      getItem: (k: string) => storeMap.get(k) ?? null,
      setItem: (k: string, v: string) => { storeMap.set(k, v) },
      removeItem: (k: string) => { storeMap.delete(k) },
    }
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    Object.defineProperty(globalThis, 'window', {
      value: { localStorage: memStorage, innerWidth: 1280, addEventListener: () => {}, removeEventListener: () => {} },
      configurable: true,
    })

    const scope = effectScope()
    try {
      const agents = [
        {
          metadata: { name: 'codex', resourceVersion: '1', uid: 'u-codex' },
          spec: {
            displayName: 'Codex',
            runtime: {
              type: 'Harness',
              harness: { edgeRef: { kind: 'LinuxServer', name: 'dev-server' }, harness: 'codex' },
            },
          },
        },
      ]
      const edges = [
        {
          kind: 'LinuxServer',
          metadata: { name: 'dev-server' },
          spec: {
            folders: [
              { id: 'railgrid', displayName: 'Railgrid', path: '/repos/railgrid' },
              { id: 'offline-repo', displayName: 'Offline Repo', path: '/repos/offline' },
            ],
          },
          status: {
            folders: [
              { id: 'railgrid', path: '/repos/railgrid', ready: true, isGitRepo: true, currentBranch: 'main' },
              { id: 'offline-repo', path: '/repos/offline', ready: false, reason: 'edge disconnected' },
            ],
          },
        },
      ]
      const liveCloud = {
        id: 't-live-cloud', title: 'Live cloud thread', settings: { project: 'live-app' },
        eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:05:00Z', updatedAt: '2026-12-01T00:05:00Z',
      }
      const removedCloud = {
        id: 't-old-cloud', title: 'Old stopwatch thread', settings: { project: 'stopwatch' },
        eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:04:00Z', updatedAt: '2026-12-01T00:04:00Z',
      }
      const removedLocal = {
        id: 't-old-local', title: 'Old local repo thread',
        settings: { edgeWorkspace: { primaryFolderId: 'gone-repo', mode: 'worktree' } },
        eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:03:00Z', updatedAt: '2026-12-01T00:03:00Z',
      }
      const unreadyLocal = {
        id: 't-unready-local', title: 'Temporarily offline repo thread',
        settings: { edgeWorkspace: { primaryFolderId: 'offline-repo', mode: 'worktree' } },
        eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:02:30Z', updatedAt: '2026-12-01T00:02:30Z',
      }
      const multiProject = {
        id: 't-multi', title: 'Shared across live and removed',
        settings: { project: 'live-app', projects: ['live-app', 'todo-app'] },
        eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:02:00Z', updatedAt: '2026-12-01T00:02:00Z',
      }
      const ungrouped = {
        id: 't-none', title: 'Loose chat',
        eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:01:00Z', updatedAt: '2026-12-01T00:01:00Z',
      }

      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [{ name: 'live-app', displayName: 'Live App' }], hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: edges, hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: (name: string) => name === 'live-app' ? { name: 'live-app', displayName: 'Live App' } : undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-removed-filter',
        ctx: { cluster: 'c-removed-filter', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [liveCloud, removedCloud, removedLocal, unreadyLocal, multiProject, ungrouped],
        })),
        editSession: vi.fn(),
        discardSession: vi.fn(),
      }
      const props = reactive<{
        store: typeof fakeStore
        api: typeof fakeApi
        agent?: string
        threadId?: string
      }>({
        store: fakeStore,
        api: fakeApi,
        agent: undefined,
        threadId: undefined,
      })
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          props as unknown as Record<string, unknown>,
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        showRemovedProjects: { value: boolean }
        hasActiveSidebarFilters: { value: boolean }
        removedProjectGroupCount: { value: number }
        searchQuery: { value: string }
        filteredActive: { value: Array<{ session: { id: string } }> }
        groupedActive: { value: Array<{ kind: string; label: string; removed?: boolean; items: Array<{ session: { id: string } }> }> }
        updateSidebarPrefs: (patch: { groupBy: 'project' | 'agent' | 'visibility' | 'none' }) => void
      }

      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 15))

      // 1. Off by default: removed cloud + local groups and threads are hidden; count reports stopwatch + gone-repo = 2.
      // Legacy settings.projects (todo-app) is ignored under strict 0..1 home.
      // Declared-but-unready folder (offline-repo, ready: false) stays visible and is NOT counted as removed.
      expect(setupState.showRemovedProjects.value).toBe(false)
      expect(setupState.hasActiveSidebarFilters.value).toBe(false)
      expect(setupState.removedProjectGroupCount.value).toBe(2)
      expect(setupState.groupedActive.value.some(g => g.removed)).toBe(false)
      expect(setupState.groupedActive.value.some(g => g.label === 'offline-repo' && !g.removed)).toBe(true)
      expect(setupState.filteredActive.value.map(e => e.session.id)).toEqual(['t-live-cloud', 't-unready-local', 't-multi', 't-none'])

      // 2. Thread with live home project and legacy secondary projects renders ONLY under live-app.
      const liveGroup = setupState.groupedActive.value.find(g => g.kind === 'project' && g.label === 'live-app')
      expect(liveGroup?.items.map(i => i.session.id)).toEqual(['t-live-cloud', 't-multi'])
      expect(setupState.groupedActive.value.some(g => g.label === 'todo-app')).toBe(false)

      // Also hidden in agent mode.
      setupState.updateSidebarPrefs({ groupBy: 'agent' })
      expect(setupState.groupedActive.value.flatMap(g => g.items.map(i => i.session.id))).toEqual(['t-live-cloud', 't-unready-local', 't-multi', 't-none'])
      setupState.updateSidebarPrefs({ groupBy: 'project' })

      // 3. Search escape hatch reveals matching removed-project threads even when toggle is off.
      setupState.searchQuery.value = 'stopwatch'
      expect(setupState.filteredActive.value.map(e => e.session.id)).toEqual(['t-old-cloud'])
      expect(setupState.groupedActive.value.map(g => [g.label, Boolean(g.removed)])).toEqual([['stopwatch', true]])
      setupState.searchQuery.value = ''

      // 4. Active URL escape hatch keeps the selected removed-project thread's group visible.
      props.agent = 'codex'
      props.threadId = 't-old-local'
      await nextTick()
      expect(setupState.filteredActive.value.map(e => e.session.id)).toEqual(['t-live-cloud', 't-old-local', 't-unready-local', 't-multi', 't-none'])
      expect(setupState.groupedActive.value.filter(g => g.removed).map(g => g.label)).toEqual(['gone-repo'])
      props.agent = undefined
      props.threadId = undefined
      await nextTick()

      // 5. Toggling showRemovedProjects on reveals all removed groups and activates the filter bar flag.
      setupState.showRemovedProjects.value = true
      await nextTick()
      expect(setupState.hasActiveSidebarFilters.value).toBe(true)
      expect(setupState.groupedActive.value.filter(g => g.removed).map(g => g.label)).toEqual(['stopwatch', 'gone-repo'])
      expect(setupState.filteredActive.value.map(e => e.session.id)).toEqual(['t-live-cloud', 't-old-cloud', 't-old-local', 't-unready-local', 't-multi', 't-none'])
    } finally {
      scope.stop()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
    }
  })

  it('wires ProjectGroupMenu, contextmenu, pin indicator, and LocalProjectModal in ThreadsWorkspace', () => {
    expect(workspaceSource).toContain('<ProjectGroupMenu')
    expect(workspaceSource).toContain('@contextmenu="onProjectHeaderContextMenu(group, $event)"')
    expect(workspaceSource).toContain('@keydown="onProjectHeaderKeydown(group, $event)"')
    expect(workspaceSource).toContain('data-testid="project-group-menu-btn"')
    expect(workspaceSource).toContain('data-testid="project-pinned-icon"')
    expect(workspaceSource).toContain('<LocalProjectModal')
    expect(workspaceSource).not.toContain('removedGroupMenuItems')
    expect(workspaceSource).not.toContain('<ActionMenu')

    expect(projectGroupMenuSource).toContain('<Teleport to="body">')
    expect(projectGroupMenuSource).toContain('data-testid="project-group-menu"')
    expect(projectGroupMenuSource).toContain('data-testid="project-menu-pin"')
    expect(projectGroupMenuSource).toContain('data-testid="project-menu-copy-name"')
    expect(projectGroupMenuSource).toContain('data-testid="project-menu-workbench"')
    expect(projectGroupMenuSource).toContain('data-testid="project-menu-settings"')
    expect(projectGroupMenuSource).toContain('data-testid="project-menu-delete"')
    expect(projectGroupMenuSource).toContain('data-testid="project-menu-archive-threads"')
    expect(projectGroupMenuSource).toContain('data-testid="project-menu-delete-threads"')
    expect(projectGroupMenuSource).toContain('Pin Project')
    expect(projectGroupMenuSource).toContain('Unpin Project')
    expect(projectGroupMenuSource).toContain('Copy Project Name')
    expect(projectGroupMenuSource).toContain('Open Workbench')
    expect(projectGroupMenuSource).toContain('Project Settings')
    expect(projectGroupMenuSource).toContain('Delete Project')
  })

  it('supports pinning, copying name, opening settings, mutual menu exclusion, and deleting hosted and local projects', async () => {
    const hadWindow = 'window' in globalThis
    const origWindow = globalThis.window
    const hadStorage = 'localStorage' in globalThis
    const origStorage = globalThis.localStorage
    const hadNavigator = 'navigator' in globalThis
    const origNavigator = (globalThis as { navigator?: unknown }).navigator
    const hadHTMLElement = 'HTMLElement' in globalThis
    const origHTMLElement = (globalThis as { HTMLElement?: unknown }).HTMLElement
    const mem = new Map<string, string>()
    const writeText = vi.fn(async () => {})

    class FakeHTMLElement {
      querySelector() { return null }
    }
    Object.defineProperty(globalThis, 'HTMLElement', {
      value: FakeHTMLElement,
      configurable: true,
    })

    Object.defineProperty(globalThis, 'window', {
      value: {
        innerWidth: 1280,
        innerHeight: 800,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
      },
      configurable: true,
    })
    Object.defineProperty(globalThis, 'localStorage', {
      value: {
        getItem: (k: string) => mem.get(k) ?? null,
        setItem: (k: string, v: string) => { mem.set(k, v) },
        removeItem: (k: string) => { mem.delete(k) },
      },
      configurable: true,
    })
    Object.defineProperty(globalThis, 'navigator', {
      value: { clipboard: { writeText } },
      configurable: true,
    })

    const deleteProjectMock = vi.mocked(deleteProject)
    deleteProjectMock.mockClear()
    vi.mocked(confirmDialog).mockReset()
    vi.mocked(confirmDialog).mockResolvedValue(true)

    const scope = effectScope()
    try {
      const agents = [
        {
          metadata: { name: 'codex', resourceVersion: '1', uid: 'u-codex' },
          spec: {
            displayName: 'Codex',
            runtime: { type: 'Harness', harness: { harness: 'codex', edgeRef: { kind: 'LinuxServer', name: 'dev-box' } } },
          },
        },
      ]
      const edges = [
        {
          kind: 'LinuxServer',
          metadata: { name: 'dev-box', resourceVersion: '1', uid: 'u-e' },
          spec: {
            folders: [
              { id: 'railgrid', displayName: 'Railgrid', path: '/repo/railgrid', defaultMode: 'worktree', allowDirect: true },
              { id: 'docs', displayName: 'Docs', path: '/repo/docs', defaultMode: 'direct', allowDirect: true },
            ],
            folderSets: [
              { id: 'full-stack', displayName: 'Full Stack', primaryFolderId: 'railgrid', additionalFolderIds: ['docs'] },
            ],
          },
          status: {
            folders: [
              { id: 'railgrid', path: '/repo/railgrid', ready: true, isGitRepo: true, allowDirect: true },
              { id: 'docs', path: '/repo/docs', ready: true, isGitRepo: true, allowDirect: true },
            ],
          },
        },
      ]
      const projects = [
        { name: 'alpha-app', uid: 'p-1', displayName: 'Alpha App', createdAt: '2026-12-01T00:00:00Z' },
        { name: 'zeta-app', uid: 'p-2', displayName: 'Zeta App', createdAt: '2026-12-01T00:00:00Z' },
      ]
      const localThread = {
        id: 't-local',
        title: 'Local thread',
        createdAt: '2026-12-01T10:00:00Z',
        updatedAt: '2026-12-01T10:00:00Z',
        settings: { edgeWorkspace: { primaryFolderId: 'railgrid' } },
      }
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: projects, hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: edges, hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: (name: string) => projects.find(p => p.name === name),
        refresh: vi.fn(async () => {}),
      })
      const updateEdgeLocalProjects = vi.fn(async (_kind: string, _name: string, mutate: (spec: { folders: typeof edges[0]['spec']['folders']; folderSets: typeof edges[0]['spec']['folderSets'] }) => { folders?: unknown[]; folderSets?: unknown[] }) => {
        const next = mutate({ folders: edges[0]!.spec.folders, folderSets: edges[0]!.spec.folderSets })
        if (next.folders) edges[0]!.spec.folders = next.folders as typeof edges[0]['spec']['folders']
        if (next.folderSets) edges[0]!.spec.folderSets = next.folderSets as typeof edges[0]['spec']['folderSets']
      })
      const fakeApi = {
        cluster: 'c-proj-menu',
        ctx: { cluster: 'c-proj-menu', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [localThread],
        })),
        editSession: vi.fn(),
        discardSession: vi.fn(),
        updateEdgeLocalProjects,
        listAgentEdgeWorktrees: vi.fn(),
        listAgentEdgeBranches: vi.fn(),
        browseAgentEdgeFolders: vi.fn(),
      }
      const props = reactive<{
        store: typeof fakeStore
        api: typeof fakeApi
        agent?: string
        threadId?: string
      }>({
        store: fakeStore,
        api: fakeApi,
        agent: 'codex',
        threadId: 't-local',
      })
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          props as unknown as Record<string, unknown>,
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        groupedActive: { value: Array<{ key: string; kind: string; label: string; localProjectId?: string; localProjectIsSet?: boolean; edgeName?: string; edgeKind?: string; items: unknown[] }> }
        pinnedProjectKeys: { value: string[] }
        togglePinProjectGroup: (group: Record<string, unknown>) => void
        copyProjectGroupName: (group: Record<string, unknown>) => Promise<void>
        openProjectSettings: (name: string) => void
        openProjectMenu: (group: Record<string, unknown>, event: MouseEvent) => void
        onProjectHeaderContextMenu: (group: Record<string, unknown>, event: MouseEvent) => void
        openRowMenu: (entry: Record<string, unknown>, anchor: HTMLElement) => void
        closeProjectMenu: () => void
        projectMenuGroupKey: { value: string }
        menuEntryKey: { value: string }
        workbench: { value: { activeTabID: string } }
        workspaceOpen: { value: boolean }
        activeProjectName: { value: string }
        deleteProjectGroup: (group: Record<string, unknown>) => Promise<void>
      }

      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 15))

      const alphaGroup = setupState.groupedActive.value.find(g => g.kind === 'project' && g.label === 'alpha-app')!
      const zetaGroup = setupState.groupedActive.value.find(g => g.kind === 'project' && g.label === 'zeta-app')!
      const railgridGroup = setupState.groupedActive.value.find(g => g.kind === 'local-project' && g.localProjectId === 'railgrid')!
      expect(alphaGroup).toBeTruthy()
      expect(zetaGroup).toBeTruthy()
      expect(railgridGroup).toBeTruthy()

      // 1. Pinning hosted and local projects reorders groupedActive and persists to localStorage.
      setupState.togglePinProjectGroup(zetaGroup)
      setupState.togglePinProjectGroup(railgridGroup)
      await nextTick()
      expect(setupState.pinnedProjectKeys.value).toEqual([railgridGroup.key, zetaGroup.key])
      expect(setupState.groupedActive.value.slice(0, 2).map(g => g.key)).toEqual([railgridGroup.key, zetaGroup.key])
      expect(JSON.parse(mem.get('railgrid:agents:threads:pinned-projects:c-proj-menu:u-1') ?? '[]')).toEqual([
        railgridGroup.key,
        zetaGroup.key,
      ])

      // 2. Copy Project Name copies display name.
      await setupState.copyProjectGroupName(zetaGroup)
      expect(writeText).toHaveBeenCalledWith('Zeta App')

      // 3. Opening project settings while on an active local-project thread keeps the project-settings tab active.
      setupState.openProjectSettings('alpha-app')
      await nextTick()
      expect(setupState.activeProjectName.value).toBe('alpha-app')
      expect(setupState.workspaceOpen.value).toBe(true)
      expect(setupState.workbench.value.activeTabID).toBe('project-settings')

      // 4. Mutual exclusion between ThreadRowMenu and ProjectGroupMenu.
      const preventDefault = vi.fn()
      const stopPropagation = vi.fn()
      const fakeHeader = new FakeHTMLElement() as unknown as HTMLElement
      setupState.openRowMenu({ agentName: 'codex', session: localThread }, fakeHeader)
      expect(setupState.menuEntryKey.value).toBe('codex:t-local')
      setupState.onProjectHeaderContextMenu(zetaGroup, {
        preventDefault,
        stopPropagation,
        currentTarget: fakeHeader,
        clientX: 100,
        clientY: 200,
      } as unknown as MouseEvent)
      expect(preventDefault).toHaveBeenCalled()
      expect(stopPropagation).toHaveBeenCalled()
      expect(setupState.menuEntryKey.value).toBe('')
      expect(setupState.projectMenuGroupKey.value).toBe(zetaGroup.key)
      setupState.openRowMenu({ agentName: 'codex', session: localThread }, fakeHeader)
      expect(setupState.projectMenuGroupKey.value).toBe('')
      expect(setupState.menuEntryKey.value).toBe('codex:t-local')

      // 5. Deleting a pinned hosted project deletes the CR, refreshes projects, and removes the pin.
      await setupState.deleteProjectGroup(zetaGroup)
      expect(deleteProjectMock).toHaveBeenCalledWith(fakeApi.ctx, 'zeta-app', 'p-2')
      expect(fakeStore.refresh).toHaveBeenCalledWith('projects')
      expect(setupState.pinnedProjectKeys.value).not.toContain(zetaGroup.key)

      // 6. Deleting a pinned local project removes the folder and cascading folder set, refreshes edges, and removes both pins.
      const fullStackGroup = setupState.groupedActive.value.find(g => g.kind === 'local-project' && g.localProjectId === 'full-stack')!
      setupState.togglePinProjectGroup(fullStackGroup)
      expect(setupState.pinnedProjectKeys.value).toContain(fullStackGroup.key)
      await setupState.deleteProjectGroup(railgridGroup)
      expect(updateEdgeLocalProjects).toHaveBeenCalledWith('LinuxServer', 'dev-box', expect.any(Function))
      expect(fakeStore.refresh).toHaveBeenCalledWith('edges')
      expect(edges[0]!.spec.folders.map(f => f.id)).toEqual(['docs'])
      expect(edges[0]!.spec.folderSets).toEqual([])
      expect(setupState.pinnedProjectKeys.value).not.toContain(railgridGroup.key)
      expect(setupState.pinnedProjectKeys.value).not.toContain(fullStackGroup.key)
    } finally {
      scope.stop()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
      if (hadStorage) Object.defineProperty(globalThis, 'localStorage', { value: origStorage, configurable: true })
      else delete (globalThis as { localStorage?: unknown }).localStorage
      if (hadNavigator) Object.defineProperty(globalThis, 'navigator', { value: origNavigator, configurable: true })
      else delete (globalThis as { navigator?: unknown }).navigator
      if (hadHTMLElement) Object.defineProperty(globalThis, 'HTMLElement', { value: origHTMLElement, configurable: true })
      else delete (globalThis as { HTMLElement?: unknown }).HTMLElement
    }
  })

  it('handles cluster switch cleanup, stale menu keys, edgeKind agent matching, confirm race, refresh errors, and additionalFolderIds preset cleanup', async () => {
    const hadWindow = 'window' in globalThis
    const origWindow = globalThis.window
    const hadStorage = 'localStorage' in globalThis
    const origStorage = globalThis.localStorage
    const mem = new Map<string, string>()

    Object.defineProperty(globalThis, 'window', {
      value: {
        innerWidth: 1280,
        innerHeight: 800,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
      },
      configurable: true,
    })
    Object.defineProperty(globalThis, 'localStorage', {
      value: {
        getItem: (k: string) => mem.get(k) ?? null,
        setItem: (k: string, v: string) => { mem.set(k, v) },
        removeItem: (k: string) => { mem.delete(k) },
      },
      configurable: true,
    })

    const deleteProjectMock = vi.mocked(deleteProject)
    deleteProjectMock.mockClear()
    vi.mocked(confirmDialog).mockReset()
    vi.mocked(confirmDialog).mockResolvedValue(true)

    const scope = effectScope()
    try {
      // Agent belongs to LinuxServer/shared-name, NOT MacOSServer/shared-name
      const agents = [
        {
          metadata: { name: 'linux-agent', resourceVersion: '1', uid: 'u-linux' },
          spec: {
            displayName: 'Linux Agent',
            runtime: { type: 'Harness', harness: { harness: 'codex', edgeRef: { kind: 'LinuxServer', name: 'shared-name' } } },
          },
        },
      ]
      const edges = [
        {
          kind: 'MacOSServer',
          metadata: { name: 'shared-name', resourceVersion: '1', uid: 'u-mac' },
          spec: {
            folders: [
              { id: 'mac-main', displayName: 'Mac Main', path: '/Users/dev/main', defaultMode: 'worktree', allowDirect: true },
              { id: 'mac-extra', displayName: 'Mac Extra', path: '/Users/dev/extra', defaultMode: 'worktree', allowDirect: true },
            ],
            folderSets: [],
          },
          status: {
            folders: [
              { id: 'mac-main', path: '/Users/dev/main', ready: true, isGitRepo: true, allowDirect: true },
              { id: 'mac-extra', path: '/Users/dev/extra', ready: true, isGitRepo: true, allowDirect: true },
            ],
          },
        },
      ]
      const projects = [
        { name: 'p-one', uid: 'u-p1', displayName: 'Project One', createdAt: '2026-12-01T00:00:00Z' },
      ]
      const refreshMock = vi.fn(async () => {
        throw new Error('transient refresh failure')
      })
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: projects, hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: edges, hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: (name: string) => projects.find(p => p.name === name),
        refresh: refreshMock,
      })
      const updateEdgeLocalProjects = vi.fn(async (_kind: string, _name: string, mutate: (spec: { folders: typeof edges[0]['spec']['folders']; folderSets: typeof edges[0]['spec']['folderSets'] }) => { folders?: unknown[]; folderSets?: unknown[] }) => {
        const next = mutate({ folders: edges[0]!.spec.folders, folderSets: edges[0]!.spec.folderSets })
        if (next.folders) edges[0]!.spec.folders = next.folders as typeof edges[0]['spec']['folders']
        if (next.folderSets) edges[0]!.spec.folderSets = next.folderSets as typeof edges[0]['spec']['folderSets']
      })
      const fakeApi = reactive({
        cluster: 'c-edge-a',
        ctx: { cluster: 'c-edge-a', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async () => ({ items: [] })),
        editSession: vi.fn(),
        discardSession: vi.fn(),
        updateEdgeLocalProjects,
        listAgentEdgeWorktrees: vi.fn(),
        listAgentEdgeBranches: vi.fn(),
        browseAgentEdgeFolders: vi.fn(),
      })
      const props = reactive({
        store: fakeStore,
        api: fakeApi,
        agent: undefined as string | undefined,
        threadId: undefined,
      })
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const s = scope.run(() =>
        setupFn(
          props as unknown as Record<string, unknown>,
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        activeAgent: { value: string }
        groupedActive: { value: Array<{ key: string; kind: string; label: string; localProjectId?: string; edgeName?: string; edgeKind?: string; items: unknown[] }> }
        projectMenuGroupKey: { value: string }
        menuEntryKey: { value: string }
        actioningKey: { value: string }
        pinnedProjectKeys: { value: string[] }
        pendingEdgePreset: { value: { primaryFolderId: string; additionalFolderIds?: string[]; folderSetId?: string } | null }
        editingLocalProjectModal: { value: { open: boolean; agentName: string; edgeKind: string; edgeName: string; project: unknown } }
        localProjectEdgeClient: { value: { browseFolders: (agentName: string, dirPath?: string) => Promise<unknown> } }
        openLocalProjectSettings: (group: Record<string, unknown>) => void
        togglePinProjectGroup: (group: Record<string, unknown>) => void
        deleteProjectGroup: (group: Record<string, unknown>) => Promise<void>
      }

      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 15))

      const macMain = s.groupedActive.value.find(g => g.kind === 'local-project' && g.localProjectId === 'mac-main')!
      const macExtra = s.groupedActive.value.find(g => g.kind === 'local-project' && g.localProjectId === 'mac-extra')!
      const pOne = s.groupedActive.value.find(g => g.kind === 'project' && g.label === 'p-one')!
      expect(s.activeAgent.value).toBe('linux-agent')
      expect(macMain).toBeTruthy()
      expect(macExtra).toBeTruthy()
      expect(pOne).toBeTruthy()

      // 1. openLocalProjectSettings matches edgeKind + edgeName and does NOT fall back to unrelated linux-agent
      s.openLocalProjectSettings(macMain)
      expect(s.editingLocalProjectModal.value.open).toBe(true)
      expect(s.editingLocalProjectModal.value.edgeKind).toBe('MacOSServer')
      expect(s.editingLocalProjectModal.value.agentName).toBe('')
      await expect(s.localProjectEdgeClient.value.browseFolders('')).rejects.toThrow(/No harness agent/)

      // 2. Cluster switch closes project menu, row menu, and editingLocalProjectModal
      s.projectMenuGroupKey.value = pOne.key
      s.menuEntryKey.value = 'linux-agent:t-1'
      fakeApi.cluster = 'c-edge-b'
      await nextTick()
      expect(s.projectMenuGroupKey.value).toBe('')
      expect(s.menuEntryKey.value).toBe('')
      expect(s.editingLocalProjectModal.value.open).toBe(false)

      // 3. Stale projectMenuGroupKey auto-clears when group disappears
      s.projectMenuGroupKey.value = 'p:nonexistent'
      await nextTick()
      expect(s.projectMenuGroupKey.value).toBe('')

      // 4. deleteProjectGroup aborts if actioningKey becomes busy while confirmDialog is open
      let resolveConfirm!: (v: boolean) => void
      vi.mocked(confirmDialog).mockImplementationOnce(() => new Promise(res => { resolveConfirm = res }))
      const pendingDelete = s.deleteProjectGroup(pOne)
      s.actioningKey.value = 'other:task'
      resolveConfirm(true)
      await pendingDelete
      expect(deleteProjectMock).not.toHaveBeenCalled()
      s.actioningKey.value = ''

      // 5. Post-delete refresh failure does not skip pin cleanup for hosted project
      s.togglePinProjectGroup(pOne)
      expect(s.pinnedProjectKeys.value).toContain(pOne.key)
      await s.deleteProjectGroup(pOne)
      expect(deleteProjectMock).toHaveBeenCalledWith(fakeApi.ctx, 'p-one', 'u-p1')
      expect(refreshMock).toHaveBeenCalledWith('projects')
      expect(s.pinnedProjectKeys.value).not.toContain(pOne.key)

      // 6. Deleting a local folder clears pendingEdgePreset when folder is in additionalFolderIds, even if refresh fails
      s.pendingEdgePreset.value = { primaryFolderId: 'mac-main', additionalFolderIds: ['mac-extra'] }
      s.togglePinProjectGroup(macExtra)
      await s.deleteProjectGroup(macExtra)
      expect(refreshMock).toHaveBeenCalledWith('edges')
      expect(s.pinnedProjectKeys.value).not.toContain(macExtra.key)
      expect(s.pendingEdgePreset.value).toBeNull()
    } finally {
      scope.stop()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
      if (hadStorage) Object.defineProperty(globalThis, 'localStorage', { value: origStorage, configurable: true })
      else delete (globalThis as { localStorage?: unknown }).localStorage
    }
  })

  it('defaults fresh workbench opens to the launcher across edge, hosted, and plain threads while preserving explicit tab actions', async () => {
    const hadWindow = 'window' in globalThis
    const origWindow = globalThis.window
    const hadStorage = 'localStorage' in globalThis
    const origStorage = globalThis.localStorage
    const hadHTMLElement = 'HTMLElement' in globalThis
    const origHTMLElement = (globalThis as { HTMLElement?: unknown }).HTMLElement
    const mem = new Map<string, string>()

    class FakeHTMLElement {}
    Object.defineProperty(globalThis, 'HTMLElement', {
      value: FakeHTMLElement,
      configurable: true,
    })
    Object.defineProperty(globalThis, 'window', {
      value: { innerWidth: 1280, innerHeight: 800, addEventListener: vi.fn(), removeEventListener: vi.fn() },
      configurable: true,
    })
    Object.defineProperty(globalThis, 'localStorage', {
      value: {
        getItem: (k: string) => mem.get(k) ?? null,
        setItem: (k: string, v: string) => { mem.set(k, v) },
        removeItem: (k: string) => { mem.delete(k) },
      },
      configurable: true,
    })

    const scope = effectScope()
    try {
      const agents = [
        {
          metadata: { name: 'codex', resourceVersion: '1', uid: 'u-codex' },
          spec: {
            displayName: 'Codex',
            runtime: { type: 'Harness', harness: { harness: 'codex', edgeRef: { kind: 'LinuxServer', name: 'dev-box' } } },
          },
        },
      ]
      const projects = [
        { name: 'alpha-app', uid: 'p-1', displayName: 'Alpha App', createdAt: '2026-12-01T00:00:00Z' },
        { name: 'beta-app', uid: 'p-2', displayName: 'Beta App', createdAt: '2026-12-01T00:00:00Z' },
      ]
      const threads = [
        {
          id: 't-edge',
          title: 'Edge only thread',
          createdAt: '2026-12-01T10:00:00Z',
          updatedAt: '2026-12-01T10:00:00Z',
          settings: { edgeWorkspace: { primaryFolderId: 'railgrid' } },
        },
        {
          id: 't-edge-2',
          title: 'Second edge thread',
          createdAt: '2026-12-01T10:05:00Z',
          updatedAt: '2026-12-01T10:05:00Z',
          settings: { edgeWorkspace: { primaryFolderId: 'providers' } },
        },
        {
          id: 't-hosted',
          title: 'Hosted project thread',
          createdAt: '2026-12-01T10:10:00Z',
          updatedAt: '2026-12-01T10:10:00Z',
          settings: { project: 'alpha-app' },
        },
        {
          id: 't-plain',
          title: 'Plain chat thread',
          createdAt: '2026-12-01T10:15:00Z',
          updatedAt: '2026-12-01T10:15:00Z',
        },
      ]
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: projects, hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: (name: string) => projects.find(p => p.name === name),
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-tab-watch',
        ctx: { cluster: 'c-tab-watch', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : threads,
        })),
        editSession: vi.fn(),
        discardSession: vi.fn(),
      }
      const props = reactive({
        store: fakeStore,
        api: fakeApi,
        agent: 'codex',
        threadId: 't-edge',
      })
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const s = scope.run(() =>
        setupFn(
          props as unknown as Record<string, unknown>,
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        workbench: { value: { tabs: Array<{ id: string }>; activeTabID: string } }
        workspaceOpen: { value: boolean }
        workbenchMaximized: { value: boolean }
        activeProjectName: { value: string }
        anchoredProjectName: { value: string }
        toggleWorkbench: (event: MouseEvent) => void
        selectWorkbenchTab: (tab: string) => void
        openWorkbenchLauncherTab: () => void
        selectWorkbenchLauncherTab: (tab: string) => void
        dismissWorkbenchLauncher: () => void
        openLocalCodeTab: () => void
        openProjectInWorkbench: (name: string) => void
        openProjectSettings: (name: string) => void
        onImportedProject: (name: string) => void
        onProjectBound: (name: string) => void
      }
      const clickToggle = () => s.toggleWorkbench({ currentTarget: null } as unknown as MouseEvent)

      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 15))
      await nextTick()

      // 1. Fresh edge-only thread starts closed on 'launcher' and opens on 'launcher' (not 'code').
      expect(s.activeProjectName.value).toBe('')
      expect(s.workspaceOpen.value).toBe(false)
      expect(s.workbench.value.tabs.map(t => t.id)).toEqual(['launcher'])
      expect(s.workbench.value.activeTabID).toBe('launcher')
      clickToggle()
      expect(s.workspaceOpen.value).toBe(true)
      expect(s.workbench.value.activeTabID).toBe('launcher')

      // 2. Fresh hosted project thread opens on 'launcher' (not 'preview' or 'code').
      clickToggle()
      expect(s.workspaceOpen.value).toBe(false)
      props.threadId = 't-hosted'
      await nextTick()
      expect(s.activeProjectName.value).toBe('alpha-app')
      expect(s.workbench.value.tabs.map(t => t.id)).toEqual(['launcher'])
      expect(s.workbench.value.activeTabID).toBe('launcher')
      clickToggle()
      expect(s.workspaceOpen.value).toBe(true)
      expect(s.workbench.value.activeTabID).toBe('launcher')

      // 3. Closing and reopening on the same thread preserves tabs; switching while closed resets to 'launcher'.
      clickToggle()
      props.threadId = 't-edge'
      await nextTick()
      s.openLocalCodeTab()
      expect(s.workspaceOpen.value).toBe(true)
      expect(s.workbench.value.activeTabID).toBe('code')
      clickToggle()
      expect(s.workspaceOpen.value).toBe(false)
      clickToggle()
      expect(s.workspaceOpen.value).toBe(true)
      expect(s.workbench.value.activeTabID).toBe('code')
      clickToggle()
      expect(s.workspaceOpen.value).toBe(false)
      props.threadId = 't-edge-2'
      await nextTick()
      expect(s.workbench.value.tabs.map(t => t.id)).toEqual(['launcher'])
      expect(s.workbench.value.activeTabID).toBe('launcher')
      clickToggle()
      expect(s.workspaceOpen.value).toBe(true)
      expect(s.workbench.value.activeTabID).toBe('launcher')

      // 4. Explicit actions jump straight to their target tab and open the workbench.
      s.openProjectInWorkbench('alpha-app')
      await nextTick()
      expect(s.workspaceOpen.value).toBe(true)
      expect(s.activeProjectName.value).toBe('alpha-app')
      expect(s.workbench.value.activeTabID).toBe('preview')

      s.openProjectSettings('beta-app')
      await nextTick()
      expect(s.workspaceOpen.value).toBe(true)
      expect(s.activeProjectName.value).toBe('beta-app')
      expect(s.workbench.value.activeTabID).toBe('project-settings')

      // 5. Leaving hosted/edge contexts while open strips incompatible tabs without auto-opening 'code' or 'preview'.
      props.threadId = 't-edge'
      await nextTick()
      s.openProjectSettings('beta-app')
      await nextTick()
      s.anchoredProjectName.value = ''
      await nextTick()
      expect(s.activeProjectName.value).toBe('')
      expect(s.workbench.value.tabs.map(t => t.id)).toEqual(['launcher'])
      expect(s.workbench.value.activeTabID).toBe('launcher')

      s.onImportedProject('alpha-app')
      await nextTick()
      expect(s.workspaceOpen.value).toBe(true)
      expect(s.activeProjectName.value).toBe('alpha-app')
      expect(s.workbench.value.activeTabID).toBe('code')

      s.anchoredProjectName.value = ''
      await nextTick()
      expect(s.activeProjectName.value).toBe('')
      expect(s.workbench.value.tabs.map(t => t.id)).toEqual(['code'])
      expect(s.workbench.value.activeTabID).toBe('code')

      // Staying open across two edge threads keeps 'code'; switching to a plain chat thread strips 'code'.
      props.threadId = 't-edge-2'
      await nextTick()
      expect(s.workbench.value.tabs.map(t => t.id)).toEqual(['code'])
      expect(s.workbench.value.activeTabID).toBe('code')

      props.threadId = 't-plain'
      await nextTick()
      expect(s.workbench.value.tabs.map(t => t.id)).toEqual(['launcher'])
      expect(s.workbench.value.activeTabID).toBe('launcher')

      // 6. Dismissing solo launcher unmaximizes first, then closes the workbench; with another tab open, returns to it.
      s.workbenchMaximized.value = true
      s.dismissWorkbenchLauncher()
      expect(s.workbenchMaximized.value).toBe(false)
      expect(s.workspaceOpen.value).toBe(true)
      s.dismissWorkbenchLauncher()
      expect(s.workspaceOpen.value).toBe(false)

      props.threadId = 't-edge'
      await nextTick()
      s.openLocalCodeTab()
      s.openWorkbenchLauncherTab()
      expect(s.workbench.value.activeTabID).toBe('launcher')
      s.dismissWorkbenchLauncher()
      expect(s.workspaceOpen.value).toBe(true)
      expect(s.workbench.value.tabs.map(t => t.id)).toEqual(['code'])
      expect(s.workbench.value.activeTabID).toBe('code')

      // 7. Binding a hosted project on an edge thread or switching hosted project while closed strips stale tabs to 'launcher'.
      clickToggle()
      expect(s.workspaceOpen.value).toBe(false)
      s.onProjectBound('alpha-app')
      await nextTick()
      expect(s.activeProjectName.value).toBe('alpha-app')
      expect(s.workbench.value.tabs.map(t => t.id)).toEqual(['launcher'])
      expect(s.workbench.value.activeTabID).toBe('launcher')

      s.openProjectInWorkbench('alpha-app')
      await nextTick()
      expect(s.workbench.value.activeTabID).toBe('preview')
      clickToggle()
      expect(s.workspaceOpen.value).toBe(false)
      s.anchoredProjectName.value = 'beta-app'
      await nextTick()
      expect(s.activeProjectName.value).toBe('beta-app')
      expect(s.workbench.value.tabs.map(t => t.id)).toEqual(['launcher'])
      expect(s.workbench.value.activeTabID).toBe('launcher')

      // 8. Re-selecting an already-open launcher tab records the tab the user switched from.
      s.openProjectInWorkbench('alpha-app')
      await nextTick()
      s.openWorkbenchLauncherTab()
      s.selectWorkbenchLauncherTab('code')
      expect(s.workbench.value.tabs.map(t => t.id)).toEqual(['preview', 'code'])
      s.openWorkbenchLauncherTab()
      expect(s.workbench.value.tabs.map(t => t.id)).toEqual(['preview', 'code', 'launcher'])
      s.selectWorkbenchTab('preview')
      s.selectWorkbenchTab('launcher')
      s.dismissWorkbenchLauncher()
      expect(s.workbench.value.tabs.map(t => t.id)).toEqual(['preview', 'code'])
      expect(s.workbench.value.activeTabID).toBe('preview')
    } finally {
      scope.stop()
      if (hadHTMLElement) Object.defineProperty(globalThis, 'HTMLElement', { value: origHTMLElement, configurable: true })
      else delete (globalThis as { HTMLElement?: unknown }).HTMLElement
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
      if (hadStorage) Object.defineProperty(globalThis, 'localStorage', { value: origStorage, configurable: true })
      else delete (globalThis as { localStorage?: unknown }).localStorage
    }
  })

  it('defers imported-project code tab activation until after workbench and workspaceOpen are initialized', () => {
    const clusterWatchBlock = workspaceSource.match(
      /const resumeProject = ref\(''\)[\s\S]*?\}, \{ immediate: true \}\)/,
    )?.[0] ?? ''
    expect(clusterWatchBlock).toContain("const pendingWorkbenchTab = ref<'code' | 'preview' | ''>('')")
    expect(clusterWatchBlock).toContain("pendingWorkbenchTab.value = 'code'")
    expect(clusterWatchBlock).not.toContain('workbench.value')
    expect(clusterWatchBlock).not.toContain('workspaceOpen.value')
    expect(clusterWatchBlock).not.toContain('selectWorkbenchProject(')

    const workspaceOpenIdx = workspaceSource.indexOf('const workspaceOpen = ref(false)')
    const workbenchIdx = workspaceSource.indexOf('const workbench = ref<AgentWorkbenchState>(defaultBaseState)')
    const pendingTabWatchIdx = workspaceSource.indexOf('watch(pendingWorkbenchTab,')
    expect(workspaceOpenIdx).toBeGreaterThan(-1)
    expect(workbenchIdx).toBeGreaterThan(workspaceOpenIdx)
    expect(pendingTabWatchIdx).toBeGreaterThan(workbenchIdx)

    const compiledClusterWatch = ts.transpileModule(clusterWatchBlock, {
      compilerOptions: { target: ts.ScriptTarget.ES2020 },
    }).outputText
    const props = reactive({ api: { cluster: 'c-1' }, threadId: '' })
    const pendingProject = ref('')
    const anchoredProjectName = ref('')
    const takePendingProjectHandoff = vi.fn(() => 'imported-app')
    const takePendingProjectTabHandoff = vi.fn(() => 'code' as const)
    const scope = effectScope()
    try {
      const state = scope.run(() =>
        new Function(
          'ref', 'watch', 'props', 'pendingProject', 'anchoredProjectName',
          'takePendingProjectHandoff', 'takePendingProjectTabHandoff', 'clearOptimisticSelection',
          `${compiledClusterWatch}\nreturn { resumeProject, pendingWorkbenchTab }`,
        )(
          ref, watch, props, pendingProject, anchoredProjectName,
          takePendingProjectHandoff, takePendingProjectTabHandoff, () => {},
        ),
      ) as { resumeProject: { value: string }; pendingWorkbenchTab: { value: string } }
      expect(pendingProject.value).toBe('imported-app')
      expect(anchoredProjectName.value).toBe('imported-app')
      expect(state.resumeProject.value).toBe('')
      expect(state.pendingWorkbenchTab.value).toBe('code')
    } finally {
      scope.stop()
    }
  })

  it('reorders live hosted and local projects via drag-and-drop and keyboard with persistence, pinned buckets, and pruning', async () => {
    expect(workspaceSource).toContain('startProjectGroupDrag')
    expect(workspaceSource).toContain('onSectionDragOver')
    expect(workspaceSource).toContain('onSectionDrop')
    expect(workspaceSource).toContain('agents-threads-project-grip')
    expect(workspaceSource).toContain('is-group-drop-before')
    expect(workspaceSource).toContain('is-group-drop-after')
    expect(workspaceSource).toContain('aria-keyshortcuts')
    expect(workspaceSource).toMatch(/class="k-ai-conversation-rail__project-toggle"[\s\S]*?:draggable="canDragProjectGroup\(group\) \? 'true' : undefined"/)
    expect(portalStyleSource).toContain('.agents-threads-group.is-group-drop-before::before')

    const storeMap = new Map<string, string>()
    const memStorage = {
      getItem: (k: string) => storeMap.get(k) ?? null,
      setItem: (k: string, v: string) => { storeMap.set(k, v) },
      removeItem: (k: string) => { storeMap.delete(k) },
    }
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    const hadLocalStorage = 'localStorage' in globalThis
    const origLocalStorage = (globalThis as { localStorage?: unknown }).localStorage
    Object.defineProperty(globalThis, 'window', {
      value: { localStorage: memStorage, innerWidth: 1280, addEventListener: () => {}, removeEventListener: () => {} },
      configurable: true,
    })
    Object.defineProperty(globalThis, 'localStorage', {
      value: memStorage,
      configurable: true,
    })

    const makeDragEvent = (overrides: Record<string, unknown> = {}) => {
      const data = new Map<string, string>()
      const dt = {
        effectAllowed: 'none',
        dropEffect: 'none',
        get types() { return Array.from(data.keys()) },
        setData: (type: string, value: string) => { data.set(type, value) },
        getData: (type: string) => data.get(type) ?? '',
      }
      return {
        preventDefault: vi.fn(),
        stopPropagation: vi.fn(),
        clientY: 0,
        currentTarget: { getBoundingClientRect: () => ({ top: 100, height: 60 }) },
        dataTransfer: dt,
        ...overrides,
      } as unknown as DragEvent
    }

    const storageKey = 'railgrid:agents:threads:project-order:c-proj-drag:u-1'
    const pinnedStorageKey = 'railgrid:agents:threads:pinned-projects:c-proj-drag:u-1'
    const scope = effectScope()
    const restoreScope = effectScope()
    const singleScope = effectScope()
    try {
      const agents = [
        {
          metadata: { name: 'codex', resourceVersion: '1', uid: 'u-codex' },
          spec: {
            displayName: 'Codex',
            runtime: { type: 'Harness', harness: { edgeRef: { name: 'dev-server', kind: 'LinuxServer' } } },
          },
        },
      ]
      const edges = [
        {
          kind: 'LinuxServer',
          metadata: { name: 'dev-server', resourceVersion: '1', uid: 'u-edge' },
          spec: {
            folders: [{ id: 'railgrid', displayName: 'Railgrid', path: '/repos/railgrid' }],
          },
          status: {
            folders: [{ id: 'railgrid', path: '/repos/railgrid', ready: true, isGitRepo: true, currentBranch: 'main' }],
          },
        },
      ]
      const projects = [
        { name: 'alpha-app', displayName: 'Alpha App' },
        { name: 'beta-app', displayName: 'Beta App' },
      ]
      const tAlpha = {
        id: 't-alpha',
        title: 'Alpha Thread',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { project: 'alpha-app' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:03:00Z',
      }
      const tBeta = {
        id: 't-beta',
        title: 'Beta Item',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { project: 'beta-app' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:02:00Z',
      }
      const tLocal = {
        id: 't-local',
        title: 'Local Thread',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { edgeWorkspace: { primaryFolderId: 'railgrid', mode: 'worktree' } },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:04:00Z',
      }
      const tRemoved = {
        id: 't-removed',
        title: 'Old Thread',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { project: 'gone-app' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:01:00Z',
      }
      const tFolder = {
        id: 't-folder',
        title: 'Notes Thread',
        createdBy: 'u-1',
        visibility: 'private',
        settings: { folder: 'Notes' },
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:00:30Z',
      }
      const tNone = {
        id: 't-none',
        title: 'Loose Thread',
        createdBy: 'u-1',
        visibility: 'private',
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:00:10Z',
      }

      let nextContinue = false
      let cursorSeq = 0
      const editSession = vi.fn()
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: projects, hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: edges, hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: (name: string) => projects.find(p => p.name === name),
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-proj-drag',
        ctx: { cluster: 'c-proj-drag', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [tAlpha, tBeta, tLocal, tRemoved, tFolder, tNone],
          ...(nextContinue && !opts?.archived ? { continue: `cursor-${++cursorSeq}` } : {}),
        })),
        editSession,
        discardSession: vi.fn(),
      }

      // Seed a deleted project key in storage to verify complete-snapshot pruning.
      memStorage.setItem(storageKey, JSON.stringify(['p:deleted-forever', 'p:alpha-app', 'p:beta-app']))

      type WorkspaceSetup = {
        sidebarPrefs: { value: { groupBy: 'project' | 'agent' | 'visibility' | 'none'; sortBy: string } }
        showRemovedProjects: { value: boolean }
        searchQuery: { value: string }
        pinnedProjectKeys: { value: string[] }
        projectGroupOrder: { value: string[] }
        draggedProjectGroupKey: { value: string }
        draggedThreadKey: { value: string }
        dropProjectGroupKey: { value: string }
        dropProjectGroupPlacement: { value: 'before' | 'after' }
        groupedActive: { value: Array<{ key: string; kind: string; label: string; removed?: boolean; items: unknown[] }> }
        canDragProjectGroup: (group: { key: string; kind: string; removed?: boolean }) => boolean
        togglePinProjectGroup: (group: { key: string; kind: string; label: string; removed?: boolean; items: unknown[] }) => void
        clearProjectGroupDragState: () => void
        startProjectGroupDrag: (group: { key: string; kind: string; label: string; removed?: boolean; items: unknown[] }, event: DragEvent) => void
        startThreadDrag: (entry: { agentName: string; agentDisplayName: string; session: typeof tAlpha }, groupKey: string, event: DragEvent) => void
        onSectionDragOver: (group: { key: string; kind: string; label: string; removed?: boolean; items: unknown[] }, event: DragEvent) => void
        onSectionDragLeave: (groupKey: string, event: DragEvent) => void
        onSectionDrop: (group: { key: string; kind: string; label: string; removed?: boolean; items: unknown[] }, event: DragEvent) => void
        onThreadGroupDragOver: (group: { key: string; kind: string; agentName?: string }, event: DragEvent) => void
        dropThreadOnGroup: (group: { key: string; kind: string; label: string; items?: unknown[] }, targetRowKey?: string, placement?: 'before' | 'after', event?: DragEvent) => Promise<void>
        onProjectHeaderKeydown: (group: { key: string; kind: string; label: string; removed?: boolean; items: unknown[] }, event: KeyboardEvent) => void
        updateSidebarPrefs: (patch: { groupBy?: 'project' | 'agent' | 'visibility' | 'none'; sortBy?: string }) => void
        loadAllThreads: () => Promise<void>
      }

      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const s = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as WorkspaceSetup

      await Promise.resolve()
      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 15))

      const localKey = 'lp:LinuxServer:dev-server:folder:railgrid'
      // 1. Complete snapshot pruned 'p:deleted-forever' while preserving valid order.
      expect(s.projectGroupOrder.value).toEqual(['p:alpha-app', 'p:beta-app'])
      expect(s.groupedActive.value.map(g => g.key)).toEqual(['p:alpha-app', 'p:beta-app', localKey, 'f:Notes', '__none__'])

      // 2. Drag local project above alpha-app (clientY above midpoint -> 'before').
      const localGroup = s.groupedActive.value.find(g => g.key === localKey)!
      const alphaGroup = s.groupedActive.value.find(g => g.key === 'p:alpha-app')!
      const betaGroup = s.groupedActive.value.find(g => g.key === 'p:beta-app')!
      const dragStartEv = makeDragEvent()
      s.startProjectGroupDrag(localGroup, dragStartEv)
      const dragOverBeforeEv = makeDragEvent({ clientY: 110 })
      s.onSectionDragOver(alphaGroup, dragOverBeforeEv)
      expect(s.dropProjectGroupKey.value).toBe('p:alpha-app')
      expect(s.dropProjectGroupPlacement.value).toBe('before')

      // Dropping onto a ThreadRailItem while dragging a project must NOT preventDefault/stopPropagation or call editSession.
      const rowDropEv = makeDragEvent({ clientY: 110 })
      await s.dropThreadOnGroup(alphaGroup, 'codex:t-alpha', 'before', rowDropEv)
      expect(rowDropEv.preventDefault).not.toHaveBeenCalled()
      expect(rowDropEv.stopPropagation).not.toHaveBeenCalled()
      expect(editSession).not.toHaveBeenCalled()

      s.onSectionDrop(alphaGroup, makeDragEvent({ clientY: 110 }))
      expect(s.sidebarPrefs.value.sortBy).toBe('updated')
      expect(s.groupedActive.value.map(g => g.key)).toEqual([localKey, 'p:alpha-app', 'p:beta-app', 'f:Notes', '__none__'])
      expect(JSON.parse(memStorage.getItem(storageKey) || '[]')).toEqual([localKey, 'p:alpha-app', 'p:beta-app'])

      // 3. Drag local project below beta-app (clientY below midpoint -> 'after').
      s.startProjectGroupDrag(s.groupedActive.value.find(g => g.key === localKey)!, makeDragEvent())
      const dragOverAfterEv = makeDragEvent({ clientY: 150 })
      s.onSectionDragOver(betaGroup, dragOverAfterEv)
      expect(s.dropProjectGroupPlacement.value).toBe('after')
      s.onSectionDrop(betaGroup, makeDragEvent({ clientY: 150 }))
      expect(s.groupedActive.value.map(g => g.key)).toEqual(['p:alpha-app', 'p:beta-app', localKey, 'f:Notes', '__none__'])

      // 3b. Adjacent snapping: dragging index 0 onto index 1 snaps to 'after' even in the top half,
      //     and dragging index 1 onto index 0 snaps to 'before' even in the bottom half.
      s.startProjectGroupDrag(s.groupedActive.value.find(g => g.key === 'p:alpha-app')!, makeDragEvent())
      s.onSectionDragOver(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, makeDragEvent({ clientY: 110 }))
      expect(s.dropProjectGroupKey.value).toBe('p:beta-app')
      expect(s.dropProjectGroupPlacement.value).toBe('after')
      s.onSectionDrop(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, makeDragEvent({ clientY: 110 }))
      expect(s.groupedActive.value.slice(0, 3).map(g => g.key)).toEqual(['p:beta-app', 'p:alpha-app', localKey])

      s.startProjectGroupDrag(s.groupedActive.value.find(g => g.key === 'p:alpha-app')!, makeDragEvent())
      s.onSectionDragOver(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, makeDragEvent({ clientY: 150 }))
      expect(s.dropProjectGroupKey.value).toBe('p:beta-app')
      expect(s.dropProjectGroupPlacement.value).toBe('before')
      s.onSectionDrop(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, makeDragEvent({ clientY: 150 }))
      expect(s.groupedActive.value.slice(0, 3).map(g => g.key)).toEqual(['p:alpha-app', 'p:beta-app', localKey])

      // 4. Re-initializing ThreadsWorkspace restores persisted project order.
      const restored = restoreScope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as WorkspaceSetup
      await Promise.resolve()
      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 15))
      expect(restored.projectGroupOrder.value).toEqual(['p:alpha-app', 'p:beta-app', localKey])

      // 5. Reject dragging and dropping on removed projects, folders, No project, Pinned, and non-project groupBy modes,
      //    and clear stale drop indicators on invalid dragover, dragleave, cancel, groupBy switch, or thread drag start.
      s.showRemovedProjects.value = true
      await nextTick()
      const removedGroup = s.groupedActive.value.find(g => g.removed)!
      const folderGroup = s.groupedActive.value.find(g => g.key === 'f:Notes')!
      const noneGroup = s.groupedActive.value.find(g => g.key === '__none__')!
      expect(s.canDragProjectGroup(removedGroup)).toBe(false)
      expect(s.canDragProjectGroup(folderGroup)).toBe(false)
      expect(s.canDragProjectGroup(noneGroup)).toBe(false)
      expect(s.canDragProjectGroup({ key: '__pinned__', kind: 'pinned' })).toBe(false)

      s.startProjectGroupDrag(s.groupedActive.value.find(g => g.key === 'p:alpha-app')!, makeDragEvent())
      s.onSectionDragOver(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, makeDragEvent({ clientY: 110 }))
      expect(s.dropProjectGroupKey.value).toBe('p:beta-app')

      const selfOverEv = makeDragEvent({ clientY: 110 })
      s.onSectionDragOver(s.groupedActive.value.find(g => g.key === 'p:alpha-app')!, selfOverEv)
      expect(selfOverEv.preventDefault).not.toHaveBeenCalled()
      expect(s.dropProjectGroupKey.value).toBe('')

      s.onSectionDragOver(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, makeDragEvent({ clientY: 110 }))
      const folderOverEv = makeDragEvent({ clientY: 110 })
      s.onSectionDragOver(folderGroup, folderOverEv)
      expect(folderOverEv.preventDefault).not.toHaveBeenCalled()
      expect(s.dropProjectGroupKey.value).toBe('')

      s.onSectionDragOver(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, makeDragEvent({ clientY: 110 }))
      const removedOverEv = makeDragEvent({ clientY: 110 })
      s.onSectionDragOver(removedGroup, removedOverEv)
      expect(removedOverEv.preventDefault).not.toHaveBeenCalled()
      expect(s.dropProjectGroupKey.value).toBe('')

      const pinnedOverEv = makeDragEvent({ clientY: 110 })
      s.onThreadGroupDragOver({ key: '__pinned__', kind: 'pinned' }, pinnedOverEv)
      expect(pinnedOverEv.preventDefault).not.toHaveBeenCalled()

      s.onSectionDragOver(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, makeDragEvent({ clientY: 110 }))
      s.onSectionDragLeave('p:beta-app', makeDragEvent())
      expect(s.dropProjectGroupKey.value).toBe('')

      s.onSectionDrop(folderGroup, makeDragEvent({ clientY: 110 }))
      expect(s.groupedActive.value.slice(0, 3).map(g => g.key)).toEqual(['p:alpha-app', 'p:beta-app', localKey])

      // clearProjectGroupDragState resets drag state cleanly.
      s.startProjectGroupDrag(s.groupedActive.value.find(g => g.key === 'p:alpha-app')!, makeDragEvent())
      s.onSectionDragOver(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, makeDragEvent({ clientY: 110 }))
      s.clearProjectGroupDragState()
      expect(s.draggedProjectGroupKey.value).toBe('')
      expect(s.dropProjectGroupKey.value).toBe('')

      // Interleaving a thread drag clears project drag state and vice versa.
      s.startProjectGroupDrag(s.groupedActive.value.find(g => g.key === 'p:alpha-app')!, makeDragEvent())
      s.startThreadDrag({ agentName: 'codex', agentDisplayName: 'Codex', session: tAlpha }, 'p:alpha-app', makeDragEvent())
      expect(s.draggedProjectGroupKey.value).toBe('')
      expect(s.draggedThreadKey.value).toBe('codex:t-alpha')
      s.startProjectGroupDrag(s.groupedActive.value.find(g => g.key === 'p:alpha-app')!, makeDragEvent())
      expect(s.draggedThreadKey.value).toBe('')
      expect(s.draggedProjectGroupKey.value).toBe('p:alpha-app')

      // Switching groupBy clears active project drag state and disables dragging.
      s.showRemovedProjects.value = false
      await nextTick()
      s.updateSidebarPrefs({ groupBy: 'agent' })
      await nextTick()
      expect(s.draggedProjectGroupKey.value).toBe('')
      expect(s.canDragProjectGroup({ key: 'p:alpha-app', kind: 'project' })).toBe(false)
      s.updateSidebarPrefs({ groupBy: 'project' })
      await nextTick()

      // 6. Active search filter hiding a live project preserves its position when reordering visible projects.
      s.projectGroupOrder.value = []
      memStorage.removeItem(storageKey)
      s.searchQuery.value = 'Thread'
      await nextTick()
      expect(s.groupedActive.value.map(g => g.key)).toEqual(['p:alpha-app', localKey, 'p:gone-app', 'f:Notes', '__none__'])
      s.startProjectGroupDrag(s.groupedActive.value.find(g => g.key === localKey)!, makeDragEvent())
      s.onSectionDrop(s.groupedActive.value.find(g => g.key === 'p:alpha-app')!, makeDragEvent({ clientY: 110 }))
      s.searchQuery.value = ''
      await nextTick()
      expect(s.groupedActive.value.map(g => g.key)).toEqual([localKey, 'p:alpha-app', 'p:beta-app', 'f:Notes', '__none__'])

      // Pre-seeded hidden key is preserved when reordering visible projects.
      const savedWithHidden = [localKey, 'p:hidden-project', 'p:alpha-app', 'p:beta-app']
      s.projectGroupOrder.value = savedWithHidden
      memStorage.setItem(storageKey, JSON.stringify(savedWithHidden))
      s.startProjectGroupDrag(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, makeDragEvent())
      s.onSectionDrop(s.groupedActive.value.find(g => g.key === 'p:alpha-app')!, makeDragEvent({ clientY: 110 }))
      expect(s.projectGroupOrder.value).toEqual([localKey, 'p:hidden-project', 'p:beta-app', 'p:alpha-app'])

      // 7. Partial snapshot (hasMore=true) and missing snapshot must NOT prune projectGroupOrder.
      nextContinue = true
      await s.loadAllThreads()
      expect(s.projectGroupOrder.value).toContain('p:hidden-project')
      nextContinue = false
      fakeStore.edges.hasSnapshot = false
      await s.loadAllThreads()
      expect(s.projectGroupOrder.value).toContain('p:hidden-project')
      fakeStore.edges.hasSnapshot = true

      // 8. Keyboard Alt+Shift+ArrowUp / ArrowDown reorders adjacent live project groups.
      s.projectGroupOrder.value = ['p:alpha-app', 'p:beta-app', localKey]
      await nextTick()
      const focusMock = vi.fn()
      const keyUpEv = {
        altKey: true,
        shiftKey: true,
        key: 'ArrowUp',
        preventDefault: vi.fn(),
        currentTarget: { focus: focusMock },
      } as unknown as KeyboardEvent
      s.onProjectHeaderKeydown(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, keyUpEv)
      expect(keyUpEv.preventDefault).toHaveBeenCalled()
      expect(s.groupedActive.value.slice(0, 3).map(g => g.key)).toEqual(['p:beta-app', 'p:alpha-app', localKey])
      await nextTick()
      expect(focusMock).toHaveBeenCalled()

      const keyDownEv = {
        altKey: true,
        shiftKey: true,
        key: 'ArrowDown',
        preventDefault: vi.fn(),
        currentTarget: { focus: vi.fn() },
      } as unknown as KeyboardEvent
      s.onProjectHeaderKeydown(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, keyDownEv)
      expect(s.groupedActive.value.slice(0, 3).map(g => g.key)).toEqual(['p:alpha-app', 'p:beta-app', localKey])

      // 9. Pinned vs unpinned project buckets reorder independently and reject cross-boundary drops.
      s.projectGroupOrder.value = ['p:alpha-app', 'p:beta-app', localKey]
      s.togglePinProjectGroup(s.groupedActive.value.find(g => g.key === localKey)!)
      await nextTick()
      expect(s.pinnedProjectKeys.value).toEqual([localKey])
      expect(s.canDragProjectGroup({ key: localKey, kind: 'local-project' })).toBe(false)
      expect(s.canDragProjectGroup({ key: 'p:alpha-app', kind: 'project' })).toBe(true)

      s.startProjectGroupDrag(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, makeDragEvent())
      const crossOverEv = makeDragEvent({ clientY: 110 })
      s.onSectionDragOver(s.groupedActive.value.find(g => g.key === localKey)!, crossOverEv)
      expect(crossOverEv.preventDefault).not.toHaveBeenCalled()
      s.onSectionDrop(s.groupedActive.value.find(g => g.key === localKey)!, makeDragEvent({ clientY: 110 }))
      expect(s.groupedActive.value.slice(0, 3).map(g => g.key)).toEqual([localKey, 'p:alpha-app', 'p:beta-app'])

      // Reorder unpinned projects while localKey stays pinned at top.
      s.startProjectGroupDrag(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, makeDragEvent())
      s.onSectionDrop(s.groupedActive.value.find(g => g.key === 'p:alpha-app')!, makeDragEvent({ clientY: 110 }))
      expect(s.groupedActive.value.slice(0, 3).map(g => g.key)).toEqual([localKey, 'p:beta-app', 'p:alpha-app'])

      // Pin a second project -> pinned bucket now has 2 draggable items and persists order to pinned-projects key.
      s.togglePinProjectGroup(s.groupedActive.value.find(g => g.key === 'p:alpha-app')!)
      await nextTick()
      expect(s.pinnedProjectKeys.value).toEqual(['p:alpha-app', localKey])
      expect(s.canDragProjectGroup({ key: localKey, kind: 'local-project' })).toBe(true)
      s.startProjectGroupDrag(s.groupedActive.value.find(g => g.key === localKey)!, makeDragEvent())
      s.onSectionDrop(s.groupedActive.value.find(g => g.key === 'p:alpha-app')!, makeDragEvent({ clientY: 110 }))
      expect(s.pinnedProjectKeys.value).toEqual([localKey, 'p:alpha-app'])
      expect(JSON.parse(memStorage.getItem(pinnedStorageKey) || '[]')).toEqual([localKey, 'p:alpha-app'])

      // Cross-boundary drag from pinned to unpinned is rejected.
      s.startProjectGroupDrag(s.groupedActive.value.find(g => g.key === localKey)!, makeDragEvent())
      const crossUnpinEv = makeDragEvent({ clientY: 110 })
      s.onSectionDragOver(s.groupedActive.value.find(g => g.key === 'p:beta-app')!, crossUnpinEv)
      expect(crossUnpinEv.preventDefault).not.toHaveBeenCalled()
      s.clearProjectGroupDragState()

      // Unpinning restores remembered projectGroupOrder position.
      s.togglePinProjectGroup(s.groupedActive.value.find(g => g.key === 'p:alpha-app')!)
      s.togglePinProjectGroup(s.groupedActive.value.find(g => g.key === localKey)!)
      await nextTick()
      expect(s.groupedActive.value.slice(0, 3).map(g => g.key)).toEqual(['p:beta-app', 'p:alpha-app', localKey])

      // 10. Single live project disables drag handle.
      const singleStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [{ name: 'only-app', displayName: 'Only App' }], hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const singleState = singleScope.run(() =>
        setupFn(
          { store: singleStore, api: { ...fakeApi, cluster: 'c-single', sessions: vi.fn(async () => ({ items: [] })) } },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as WorkspaceSetup
      await Promise.resolve()
      expect(singleState.canDragProjectGroup({ key: 'p:only-app', kind: 'project' })).toBe(false)
    } finally {
      scope.stop()
      restoreScope.stop()
      singleScope.stop()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
      if (hadLocalStorage) Object.defineProperty(globalThis, 'localStorage', { value: origLocalStorage, configurable: true })
      else delete (globalThis as { localStorage?: unknown }).localStorage
    }
  })

  it('clears thread hover card and row menu when navigating or collapsing the rail', async () => {
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    const mockRect = { top: 40, left: 10, right: 220, bottom: 80, width: 210, height: 40, x: 10, y: 40, toJSON: () => ({}) } as DOMRect
    const mockRowEl = { getBoundingClientRect: () => mockRect } as unknown as HTMLElement
    const mockAnchorEl = { getBoundingClientRect: () => mockRect } as unknown as HTMLElement
    const windowListeners = new Map<string, Set<EventListener>>()
    const mockWindow = {
      innerWidth: 900,
      innerHeight: 700,
      localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
      matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
      addEventListener: vi.fn((type: string, cb: EventListener) => {
        if (!windowListeners.has(type)) windowListeners.set(type, new Set())
        windowListeners.get(type)!.add(cb)
      }),
      removeEventListener: vi.fn((type: string, cb: EventListener) => {
        windowListeners.get(type)?.delete(cb)
      }),
    }
    Object.defineProperty(globalThis, 'window', {
      value: mockWindow,
      configurable: true,
    })
    const lifecycle = { mounted: [] as Array<() => void>, beforeUnmount: [] as Array<() => void> }
    lifecycleState.current = lifecycle
    vi.useFakeTimers()
    const scope = effectScope()
    try {
      const agents = [
        {
          metadata: { name: 'codex', resourceVersion: '1', uid: 'u-codex' },
          spec: { displayName: 'Codex', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const sessionA = {
        id: 't-hover-a',
        title: 'Thread A',
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:01:00Z',
        updatedAt: '2026-12-01T00:01:00Z',
      }
      const sessionB = {
        id: 't-hover-b',
        title: 'Thread B',
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:02:00Z',
        updatedAt: '2026-12-01T00:02:00Z',
      }
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-hover-clear',
        ctx: { cluster: 'c-hover-clear', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [sessionA, sessionB],
        })),
        editSession: vi.fn(),
        discardSession: vi.fn(),
      }
      const props = reactive<{
        store: typeof fakeStore
        api: typeof fakeApi
        agent?: string
        threadId?: string
      }>({
        store: fakeStore,
        api: fakeApi,
        agent: undefined,
        threadId: undefined,
      })
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          props as unknown as Record<string, unknown>,
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        railOpen: { value: boolean }
        filterMenuOpen: { value: boolean }
        hoverCardOpen: { value: boolean }
        hoveredEntry: { value: unknown }
        hoveredRect: { value: unknown }
        menuEntryKey: { value: string }
        projectMenuGroupKey: { value: string }
        startRowHover: (entry: { agentName: string; agentDisplayName: string; session: typeof sessionA }, el: HTMLElement) => void
        selectThread: (entry: { agentName: string; agentDisplayName: string; session: typeof sessionA }) => void
        openRowMenu: (entry: { agentName: string; agentDisplayName: string; session: typeof sessionA }, el: HTMLElement) => void
      }
      lifecycleState.current = null
      for (const hook of lifecycle.mounted) hook()

      // Plain (non-reactive) objects verify shallowRef identity matching without Vue Proxy wrapping.
      const entryA = { agentName: 'codex', agentDisplayName: 'Codex', session: sessionA }
      const entryB = { agentName: 'codex', agentDisplayName: 'Codex', session: sessionB }

      // 1. Open hover card after 240ms on narrow viewport, then selectThread collapses rail and clears card.
      setupState.railOpen.value = true
      await nextTick()
      setupState.startRowHover(entryA, mockRowEl)
      vi.advanceTimersByTime(240)
      expect(setupState.hoverCardOpen.value).toBe(true)
      expect(setupState.hoveredEntry.value).toBe(entryA)
      expect(setupState.hoveredRect.value).toEqual(mockRect)

      setupState.selectThread(entryA)
      await nextTick()
      expect(setupState.railOpen.value).toBe(false)
      expect(setupState.hoverCardOpen.value).toBe(false)
      expect(setupState.hoveredEntry.value).toBeNull()
      expect(setupState.hoveredRect.value).toBeNull()

      // 2. Pending hover timer is cancelled if selectThread runs before 240ms.
      setupState.railOpen.value = true
      await nextTick()
      setupState.startRowHover(entryB, mockRowEl)
      setupState.selectThread(entryB)
      vi.advanceTimersByTime(300)
      expect(setupState.railOpen.value).toBe(false)
      expect(setupState.hoverCardOpen.value).toBe(false)
      expect(setupState.hoveredEntry.value).toBeNull()

      // 3. selectThread clears an open hover card even when the thread is already active (rail stays open).
      props.agent = 'codex'
      props.threadId = 't-hover-a'
      setupState.railOpen.value = true
      await nextTick()
      setupState.startRowHover(entryA, mockRowEl)
      vi.advanceTimersByTime(240)
      expect(setupState.hoverCardOpen.value).toBe(true)
      setupState.selectThread(entryA)
      await nextTick()
      expect(setupState.railOpen.value).toBe(true)
      expect(setupState.hoverCardOpen.value).toBe(false)
      expect(setupState.hoveredEntry.value).toBeNull()

      // 4. Programmatic route change clears an open hover card.
      setupState.startRowHover(entryA, mockRowEl)
      vi.advanceTimersByTime(240)
      expect(setupState.hoverCardOpen.value).toBe(true)
      props.threadId = 't-hover-b'
      await nextTick()
      expect(setupState.hoverCardOpen.value).toBe(false)
      expect(setupState.hoveredEntry.value).toBeNull()

      // 5. Opening filterMenuOpen clears an open hover card and blocks startRowHover.
      setupState.startRowHover(entryA, mockRowEl)
      vi.advanceTimersByTime(240)
      expect(setupState.hoverCardOpen.value).toBe(true)
      setupState.filterMenuOpen.value = true
      await nextTick()
      expect(setupState.hoverCardOpen.value).toBe(false)
      expect(setupState.hoveredEntry.value).toBeNull()
      setupState.startRowHover(entryA, mockRowEl)
      vi.advanceTimersByTime(300)
      expect(setupState.hoverCardOpen.value).toBe(false)
      expect(setupState.hoveredEntry.value).toBeNull()
      setupState.filterMenuOpen.value = false
      await nextTick()

      // 6. Collapsing railOpen directly clears an open/pending hover card and closes row + project menus.
      setupState.startRowHover(entryA, mockRowEl)
      setupState.railOpen.value = false
      await nextTick()
      vi.advanceTimersByTime(300)
      expect(setupState.hoverCardOpen.value).toBe(false)
      expect(setupState.hoveredEntry.value).toBeNull()

      setupState.railOpen.value = true
      await nextTick()
      setupState.openRowMenu(entryA, mockAnchorEl)
      setupState.projectMenuGroupKey.value = 'p:railgrid'
      expect(setupState.menuEntryKey.value).toBe('codex:t-hover-a')
      expect(setupState.projectMenuGroupKey.value).toBe('p:railgrid')
      setupState.railOpen.value = false
      await nextTick()
      expect(setupState.menuEntryKey.value).toBe('')
      expect(setupState.projectMenuGroupKey.value).toBe('')

      // 7. startRowHover is ignored when railOpen is false.
      setupState.startRowHover(entryA, mockRowEl)
      vi.advanceTimersByTime(300)
      expect(setupState.hoverCardOpen.value).toBe(false)
      expect(setupState.hoveredEntry.value).toBeNull()

      // 8. Window blur and resize listeners clear an open hover card.
      setupState.railOpen.value = true
      await nextTick()
      setupState.startRowHover(entryA, mockRowEl)
      vi.advanceTimersByTime(240)
      expect(setupState.hoverCardOpen.value).toBe(true)
      const blurListeners = windowListeners.get('blur')
      expect(blurListeners?.size).toBeGreaterThan(0)
      for (const listener of blurListeners ?? []) listener(new Event('blur'))
      expect(setupState.hoverCardOpen.value).toBe(false)
      expect(setupState.hoveredEntry.value).toBeNull()

      setupState.startRowHover(entryA, mockRowEl)
      vi.advanceTimersByTime(240)
      expect(setupState.hoverCardOpen.value).toBe(true)
      mockWindow.innerWidth = 1024
      const resizeListeners = windowListeners.get('resize')
      expect(resizeListeners?.size).toBeGreaterThan(0)
      for (const listener of resizeListeners ?? []) listener(new Event('resize'))
      expect(setupState.hoverCardOpen.value).toBe(false)
      expect(setupState.hoveredEntry.value).toBeNull()

      // 9. Template wiring guards.
      expect(workspaceSource).toContain(':open="railOpen && hoverCardOpen && Boolean(hoveredEntry) && !menuEntry && !projectMenuGroup && !filterMenuOpen && !renamingKey"')
      expect(workspaceSource).toContain('@mouseleave="clearHoverCard"')
    } finally {
      lifecycleState.current = null
      for (const hook of lifecycle.beforeUnmount) hook()
      expect(windowListeners.get('blur')?.size ?? 0).toBe(0)
      expect(windowListeners.get('resize')?.size ?? 0).toBe(0)
      scope.stop()
      vi.useRealTimers()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
    }
  })

  it('ThreadHoverCard returns null cardStyle for zero-size anchorRect and computes coordinates for non-zero rects', () => {
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    Object.defineProperty(globalThis, 'window', {
      value: {
        innerWidth: 1280,
        innerHeight: 800,
        matchMedia: () => ({ matches: false }),
      },
      configurable: true,
    })
    const scope = effectScope()
    try {
      const setupFn = (ThreadHoverCard as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => { cardStyle: { value: Record<string, string> | null } }
      }).setup
      const props = reactive<{
        open: boolean
        anchorRect: DOMRect | null
        title: string
        groupKind: 'project' | 'folder' | 'none'
        groupLabel: string
        agentDisplayName: string
        agentToneClass: string
        modelLabel: string
        effortLabel: string
        providerBrand: null
        updatedLabel: string
        archived: boolean
      }>({
        open: true,
        anchorRect: { top: 40, left: 10, right: 220, bottom: 80, width: 210, height: 40, x: 10, y: 40, toJSON: () => ({}) } as DOMRect,
        title: 'Thread A',
        groupKind: 'none',
        groupLabel: '',
        agentDisplayName: 'Codex',
        agentToneClass: 'is-tone-0',
        modelLabel: '',
        effortLabel: '',
        providerBrand: null,
        updatedLabel: '',
        archived: false,
      })
      const state = scope.run(() =>
        setupFn(props as unknown as Record<string, unknown>, { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} }),
      )!
      expect(state.cardStyle.value).toEqual({ top: '36px', left: '228px', width: '280px' })

      props.anchorRect = { top: 40, left: 10, right: 10, bottom: 40, width: 0, height: 0, x: 10, y: 40, toJSON: () => ({}) } as DOMRect
      expect(state.cardStyle.value).toBeNull()

      props.anchorRect = { top: 40, left: 10, right: 10, bottom: 80, width: 0, height: 40, x: 10, y: 40, toJSON: () => ({}) } as DOMRect
      expect(state.cardStyle.value).toBeNull()

      props.anchorRect = { top: 40, left: 10, right: 220, bottom: 40, width: 210, height: 0, x: 10, y: 40, toJSON: () => ({}) } as DOMRect
      expect(state.cardStyle.value).toBeNull()

      props.anchorRect = { top: 40, left: 10, right: 220, bottom: 80, width: 210, height: 40, x: 10, y: 40, toJSON: () => ({}) } as DOMRect
      props.open = false
      expect(state.cardStyle.value).toBeNull()
    } finally {
      scope.stop()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
    }
  })

  it('ThreadRailItem emits hover-end before select on single click and ignores multi-click', () => {
    const scope = effectScope()
    try {
      const setupFn = (ThreadRailItem as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => { onSelectClick: (event: MouseEvent) => void }
      }).setup
      const events: string[] = []
      const emit = vi.fn((event: string) => {
        events.push(event)
      })
      const props = reactive({
        entry: {
          agentName: 'codex',
          agentDisplayName: 'Codex',
          session: { id: 't-1', title: 'Thread A', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:00:00Z' },
        },
        active: false,
        running: false,
        pinned: false,
        unread: false,
        menuOpen: false,
        renaming: false,
        busy: false,
        providerBrand: null,
        relativeTime: '1m',
        title: 'Thread A',
      })
      const state = scope.run(() =>
        setupFn(props as unknown as Record<string, unknown>, { emit, expose: vi.fn(), slots: {}, attrs: {} }),
      )!

      state.onSelectClick({ detail: 1 } as MouseEvent)
      expect(events).toEqual(['hover-end', 'select'])

      events.length = 0
      state.onSelectClick({ detail: 2 } as MouseEvent)
      expect(events).toEqual([])
    } finally {
      scope.stop()
    }
  })

  it('animates sidebar group collapse/expand gently, respects reduced motion, and clears hover card on toggle', async () => {
    // 1. Template wraps group body in Transition without `appear`.
    expect(workspaceSource).toMatch(/<Transition name="agents-threads-group-collapse">/)
    expect(workspaceSource).not.toMatch(/<Transition[^>]*name="agents-threads-group-collapse"[^>]*\bappear\b/)
    expect(workspaceSource).toContain('class="agents-threads-group__body"')
    expect(workspaceSource).toContain('class="agents-threads-group__inner"')
    expect(workspaceSource).not.toContain('k-ai-conversation-rail__project-chevron')
    expect(workspaceSource).not.toContain('k-ai-conversation-rail__project-status')

    // 2. Styles use grid-row disclosure, pointer-events: none on leave, overflow: hidden only during transitions, and reduced-motion override.
    expect(portalStyleSource).toMatch(/\.agents-threads-group__body\s*\{[^}]*display:\s*grid;[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);[^}]*grid-template-rows:\s*1fr;/s)
    expect(portalStyleSource).toMatch(/\.agents-threads-group__inner\s*\{[^}]*min-height:\s*0;[^}]*min-width:\s*0;/s)
    expect(portalStyleSource).toMatch(/\.agents-threads-group-collapse-leave-active\s*\{[^}]*pointer-events:\s*none;/s)
    expect(portalStyleSource).toMatch(/\.agents-threads-group-collapse-enter-active > \.agents-threads-group__inner\s*\{[^}]*overflow:\s*hidden;/s)
    expect(portalStyleSource).toMatch(/\.agents-threads-group-collapse-leave-active > \.agents-threads-group__inner\s*\{[^}]*overflow:\s*hidden;/s)
    expect(portalStyleSource).toMatch(/\.agents-threads-group-collapse-enter-from,\s*railgrid-addon-agents \.agents-threads-group-collapse-leave-to\s*\{[^}]*grid-template-rows:\s*0fr;[^}]*opacity:\s*0;/s)
    expect(portalStyleSource).toMatch(/@media \(prefers-reduced-motion: reduce\)\s*\{[^}]*\.agents-threads-group-collapse-enter-active,[\s\S]*?\.agents-threads-group-collapse-leave-active,[\s\S]*?\.agents-threads-rail \.k-ai-conversation-rail__project-toggle\s*\{\s*transition:\s*none;/s)

    // 3. Calling toggleGroup toggles collapsedGroups / isGroupExpanded and clears any open or pending hover card.
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    const mockRect = { top: 40, left: 10, right: 220, bottom: 80, width: 210, height: 40, x: 10, y: 40, toJSON: () => ({}) } as DOMRect
    const mockRowEl = { getBoundingClientRect: () => mockRect } as unknown as HTMLElement
    Object.defineProperty(globalThis, 'window', {
      value: {
        innerWidth: 1200,
        innerHeight: 800,
        localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
        matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      configurable: true,
    })
    vi.useFakeTimers()
    const scope = effectScope()
    try {
      const agents = [
        {
          metadata: { name: 'codex', resourceVersion: '1', uid: 'u-codex' },
          spec: { displayName: 'Codex', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const sessionA = {
        id: 't-grp-a',
        title: 'Group Thread A',
        eventSeq: 1,
        itemSeq: 1,
        createdAt: '2026-12-01T00:01:00Z',
        updatedAt: '2026-12-01T00:01:00Z',
      }
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-group-toggle',
        ctx: { cluster: 'c-group-toggle', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [sessionA],
        })),
        editSession: vi.fn(),
        discardSession: vi.fn(),
      }
      const props = reactive({ store: fakeStore, api: fakeApi })
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          props as unknown as Record<string, unknown>,
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        railOpen: { value: boolean }
        collapsedGroups: { value: Record<string, boolean> }
        isGroupExpanded: (key: string) => boolean
        toggleGroup: (key: string) => void
        hoverCardOpen: { value: boolean }
        hoveredEntry: { value: unknown }
        startRowHover: (entry: { agentName: string; agentDisplayName: string; session: typeof sessionA }, el: HTMLElement) => void
      }

      const entryA = { agentName: 'codex', agentDisplayName: 'Codex', session: sessionA }
      setupState.railOpen.value = true
      await nextTick()

      // Open hover card, then collapse group -> clears hover card and collapses state.
      setupState.startRowHover(entryA, mockRowEl)
      vi.advanceTimersByTime(240)
      expect(setupState.hoverCardOpen.value).toBe(true)
      expect(setupState.isGroupExpanded('p:demo')).toBe(true)

      setupState.toggleGroup('p:demo')
      expect(setupState.collapsedGroups.value['p:demo']).toBe(true)
      expect(setupState.isGroupExpanded('p:demo')).toBe(false)
      expect(setupState.hoverCardOpen.value).toBe(false)
      expect(setupState.hoveredEntry.value).toBeNull()

      // Pending hover timer is cancelled when expanding group.
      setupState.startRowHover(entryA, mockRowEl)
      setupState.toggleGroup('p:demo')
      vi.advanceTimersByTime(300)
      expect(setupState.collapsedGroups.value['p:demo']).toBe(false)
      expect(setupState.isGroupExpanded('p:demo')).toBe(true)
      expect(setupState.hoverCardOpen.value).toBe(false)
      expect(setupState.hoveredEntry.value).toBeNull()
    } finally {
      scope.stop()
      vi.useRealTimers()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
    }
  })

  it('shows blocked-on-question icon in ThreadRailItem and tracks waiting question state in ThreadsWorkspace', async () => {
    expect(railItemSource).toContain('CircleHelp')
    expect(railItemSource).toContain('blockedOnQuestion?: boolean')
    expect(railItemSource).toContain("'is-running': running && !blockedOnQuestion")
    expect(railItemSource).toContain("'is-waiting-question': blockedOnQuestion")
    expect(railItemSource).toContain('data-testid="thread-item-question-icon"')
    expect(railItemSource).toContain('agents-threads-item__question-dot')
    const questionIdx = railItemSource.indexOf('v-if="blockedOnQuestion"')
    const spinnerIdx = railItemSource.indexOf('v-else-if="running"')
    const unreadIdx = railItemSource.indexOf('v-else-if="unread && !active"')
    expect(questionIdx).toBeGreaterThan(-1)
    expect(spinnerIdx).toBeGreaterThan(questionIdx)
    expect(unreadIdx).toBeGreaterThan(spinnerIdx)

    expect(portalStyleSource).toMatch(/\.agents-threads-item\.is-waiting-question \.agents-threads-item__btn\s*\{[^}]*padding-right:\s*8px/s)
    expect(portalStyleSource).toMatch(/\.agents-threads-item__question\s*\{/)
    expect(portalStyleSource).toMatch(/\.agents-threads-item__question-dot\s*\{/)

    expect(workspaceSource.match(/:blocked-on-question="isEntryBlockedOnQuestion\(entry\)"/g)).toHaveLength(2)

    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    const memStorage = {
      getItem: () => null,
      setItem: () => {},
      removeItem: () => {},
    }
    Object.defineProperty(globalThis, 'window', {
      value: { localStorage: memStorage, innerWidth: 1280, addEventListener: () => {}, removeEventListener: () => {} },
      configurable: true,
    })

    const scope = effectScope()
    try {
      const agents = [
        {
          metadata: { name: 'assistant-a', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'Assistant A', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      let resolveInitial!: (res: { items: Record<string, unknown>[] }) => void
      const initialPromise = new Promise<{ items: Record<string, unknown>[] }>(resolve => {
        resolveInitial = resolve
      })
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = reactive({
        cluster: 'c-q',
        ctx: {
          cluster: 'c-q',
          fetch: vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ items: [] }), text: async () => '{}' })),
          user: { id: 'u-1', email: 'u1@example.com' },
        },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => opts?.archived ? { items: [] } : initialPromise),
        snapshot: vi.fn(async () => ({ session: undefined, turns: [], items: [], requests: [] })),
        editSession: vi.fn(),
        discardSession: vi.fn(),
      })

      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: 'assistant-a', threadId: 's-live' },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        activeEntries: { value: Array<{ agentName: string; agentDisplayName: string; session: Record<string, unknown> }> }
        isEntryBlockedOnQuestion: (entry: { agentName: string; agentDisplayName: string; session: Record<string, unknown> }) => boolean
        onSessionTurnChange: (info: { id: string; agent: string; activeTurnID?: string; activeTurnStatus?: string; activeRequestKind?: string }) => void
        onAgentTurnStatus: (info: { agent: string; sessionId: string; turnId?: string; status?: string; requestKind?: string }) => void
      }

      const flushAsync = async () => {
        for (let i = 0; i < 6; i++) await Promise.resolve()
      }

      // Live status emitted while initial loadAllThreads is in flight survives stale snapshot.
      setupState.onAgentTurnStatus({ agent: 'assistant-a', sessionId: 's-live', turnId: 't-live', status: 'waiting', requestKind: 'input' })
      resolveInitial({
        items: [
          { id: 's-live', title: 'Live Q', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z', activeTurnID: 't-live', activeTurnStatus: 'running' },
          { id: 's-q', title: 'Question', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z', activeTurnID: 't-q', activeTurnStatus: 'waiting', activeRequestKind: 'input' },
          { id: 's-a', title: 'Approval', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z', activeTurnID: 't-a', activeTurnStatus: 'waiting', activeRequestKind: 'approval' },
          { id: 's-r', title: 'Running', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z', activeTurnID: 't-r', activeTurnStatus: 'running' },
          { id: 's-i', title: 'Idle', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z' },
        ],
      })
      await flushAsync()

      const byId = (id: string) => setupState.activeEntries.value.find(e => e.session.id === id)!
      expect(setupState.isEntryBlockedOnQuestion(byId('s-live'))).toBe(true)
      expect(setupState.isEntryBlockedOnQuestion(byId('s-q'))).toBe(true)
      expect(setupState.isEntryBlockedOnQuestion(byId('s-a'))).toBe(false)
      expect(setupState.isEntryBlockedOnQuestion(byId('s-r'))).toBe(false)
      expect(setupState.isEntryBlockedOnQuestion(byId('s-i'))).toBe(false)

      // Live transition via onSessionTurnChange overrides stale session data.
      setupState.onSessionTurnChange({ id: 's-live', agent: 'assistant-a', activeTurnID: 't-live', activeTurnStatus: 'running', activeRequestKind: undefined })
      expect(setupState.isEntryBlockedOnQuestion(byId('s-live'))).toBe(false)
      setupState.onSessionTurnChange({ id: 's-live', agent: 'assistant-a', activeTurnID: 't-live', activeTurnStatus: 'waiting', activeRequestKind: 'input' })
      expect(setupState.isEntryBlockedOnQuestion({
        ...byId('s-live'),
        session: { ...byId('s-live').session, activeTurnStatus: 'running', activeRequestKind: undefined },
      })).toBe(true)
      setupState.onSessionTurnChange({ id: 's-live', agent: 'assistant-a', activeTurnID: 't-live', activeTurnStatus: 'waiting', activeRequestKind: 'approval' })
      expect(setupState.isEntryBlockedOnQuestion(byId('s-live'))).toBe(false)
    } finally {
      scope.stop()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
    }
  })

  it('computes waiting-question status behaviorally in AgentChat activeRequestKind and conversationItems', () => {
    const activeRequestKindSlice = chatSource.match(/const activeRequestKind = computed[\s\S]*?\n\}\)\n/)?.[0] ?? ''
    const isTurnSpinningSlice = chatSource.match(/function isTurnSpinning[\s\S]*?\n\}\n/)?.[0] ?? ''
    const sessionToConversationItemSlice = chatSource.match(/function sessionToConversationItem[\s\S]*?\n\}\n/)?.[0] ?? ''
    const conversationItemsSlice = chatSource.match(/const conversationItems = computed[\s\S]*?\n\}\)\n/)?.[0] ?? ''
    expect(activeRequestKindSlice).toContain('activeRequestKindForTurn')
    expect(isTurnSpinningSlice).toContain("status === 'queued' || status === 'running'")
    expect(sessionToConversationItemSlice).toContain('isWaitingOnQuestion')
    expect(conversationItemsSlice).toContain('sessionToConversationItem')

    const compiledChat = ts.transpileModule(
      `${activeRequestKindSlice}\n${isTurnSpinningSlice}\n${sessionToConversationItemSlice}\n${conversationItemsSlice}`,
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText

    const chatVersion = ref(0)
    const state = emptyChatState('s-cur')
    state.turns.set('t-cur', { id: 't-cur', sessionID: 's-cur', actor: 'u-1', status: 'waiting', createdAt: '2026-12-01T00:01:00Z' })
    state.requests.set('r-old', { id: 'r-old', sessionID: 's-cur', turnID: 't-old', kind: 'input', state: 'pending', createdAt: '2026-12-01T00:00:00Z' })
    state.requests.set('r-cur', { id: 'r-cur', sessionID: 's-cur', turnID: 't-cur', kind: 'approval', state: 'pending', createdAt: '2026-12-01T00:01:00Z' })
    const chat = ref(state)
    const turn = ref<{ id: string; status: string } | undefined>({ id: 't-cur', status: 'waiting' })
    const sessionHydrated = ref(true)
    const sessionID = ref('s-cur')
    const sessions = ref([
      { id: 's-cur', title: 'Current', createdAt: '', updatedAt: '', activeTurnStatus: 'running' },
      { id: 's-bg-q', title: 'BG Q', createdAt: '', updatedAt: '', activeTurnStatus: 'waiting', activeRequestKind: 'input' },
      { id: 's-bg-a', title: 'BG A', createdAt: '', updatedAt: '', activeTurnStatus: 'waiting', activeRequestKind: 'approval' },
      { id: 's-bg-r', title: 'BG R', createdAt: '', updatedAt: '', activeTurnStatus: 'running' },
      { id: 's-bg-i', title: 'BG I', createdAt: '', updatedAt: '' },
    ])
    const props = reactive({ api: { cluster: 'c-1' }, name: 'assistant-a', projects: [], pendingProject: '' })

    const hooks = new Function(
      'computed', 'props', 'chatVersion', 'chat', 'turn', 'sessionHydrated', 'sessionID', 'sessions',
      'activeRequestKindForTurn', 'isWaitingOnQuestion', 'pendingRequests', 'sessionDisplayTitle',
      'resolveSessionProject', 'projectStatusTag',
      `${compiledChat}
      return { activeRequestKind, conversationItems }`,
    )(
      computed, props, chatVersion, chat, turn, sessionHydrated, sessionID, sessions,
      activeRequestKindForTurn, isWaitingOnQuestion, pendingRequests, sessionLabel,
      () => '', () => ({ label: 'DEV', tone: 'warning' }),
    ) as {
      activeRequestKind: { value: string | undefined }
      conversationItems: { value: Array<{ id: string; status?: string }> }
    }

    const statusById = () => Object.fromEntries(hooks.conversationItems.value.map(item => [item.id, item.status]))

    expect(hooks.activeRequestKind.value).toBe('approval')
    expect(statusById()).toEqual({
      's-cur': undefined,
      's-bg-q': 'waiting-question',
      's-bg-a': undefined,
      's-bg-r': 'active',
      's-bg-i': undefined,
    })

    chat.value.requests.set('r-cur', {
      id: 'r-cur',
      sessionID: 's-cur',
      turnID: 't-cur',
      kind: 'input',
      state: 'pending',
      createdAt: '2026-12-01T00:02:00Z',
    })
    chatVersion.value += 1
    expect(hooks.activeRequestKind.value).toBe('input')
    expect(statusById()['s-cur']).toBe('waiting-question')

    // Unhydrated session falls back to session summary fields.
    sessionHydrated.value = false
    sessions.value = sessions.value.map(s =>
      s.id === 's-cur' ? { ...s, activeTurnStatus: 'waiting', activeRequestKind: 'input' } : s,
    )
    chat.value.requests.set('r-cur', {
      id: 'r-cur',
      sessionID: 's-cur',
      turnID: 't-cur',
      kind: 'approval',
      state: 'pending',
      createdAt: '2026-12-01T00:03:00Z',
    })
    chatVersion.value += 1
    expect(statusById()['s-cur']).toBe('waiting-question')
  })

  it('bounds ThreadsWorkspace background polling based on sound setting and document visibility', async () => {
    vi.useFakeTimers()
    const hadStorage = 'localStorage' in globalThis
    const origStorage = (globalThis as { localStorage?: unknown }).localStorage
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    const hadDocument = 'document' in globalThis
    const origDocument = (globalThis as { document?: unknown }).document

    const runScenario = async (opts: {
      soundEnabled: boolean
      initialHidden: boolean
      responses: Array<Array<Record<string, unknown>>>
    }) => {
      const storeMap = new Map<string, string>()
      if (opts.soundEnabled) storeMap.set('railgrid:agents:threads:notification-sound', '1')
      else storeMap.set('railgrid:agents:threads:notification-sound', '0')
      const memStorage = {
        getItem: (k: string) => storeMap.get(k) ?? null,
        setItem: (k: string, v: string) => { storeMap.set(k, v) },
        removeItem: (k: string) => { storeMap.delete(k) },
      }
      const fakeDocument = {
        hidden: opts.initialHidden,
        hasFocus: () => !opts.initialHidden,
        addEventListener: () => {},
        removeEventListener: () => {},
      }
      Object.defineProperty(globalThis, 'localStorage', { value: memStorage, configurable: true })
      Object.defineProperty(globalThis, 'window', {
        value: { localStorage: memStorage, innerWidth: 1280, addEventListener: () => {}, removeEventListener: () => {} },
        configurable: true,
      })
      Object.defineProperty(globalThis, 'document', { value: fakeDocument, configurable: true })

      let callIndex = 0
      const sessionsMock = vi.fn(async (_agent: string, reqOpts?: { archived?: boolean }) => {
        if (reqOpts?.archived) return { items: [] }
        const items = opts.responses[Math.min(callIndex, opts.responses.length - 1)]
        callIndex += 1
        return { items }
      })
      const agents = [
        {
          metadata: { name: 'assistant-a', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'Assistant A', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = reactive({
        cluster: `c-poll-${opts.soundEnabled}-${opts.initialHidden}`,
        ctx: {
          cluster: `c-poll-${opts.soundEnabled}-${opts.initialHidden}`,
          fetch: vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ items: [] }), text: async () => '{}' })),
          user: { id: 'u-1', email: 'u1@example.com' },
        },
        sessions: sessionsMock,
        snapshot: vi.fn(async () => ({ session: undefined, turns: [], items: [], requests: [] })),
        editSession: vi.fn(),
        discardSession: vi.fn(),
      })

      const scope = effectScope()
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi, agent: 'assistant-a', threadId: 's-active' },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        activeEntries: { value: Array<{ agentName: string; agentDisplayName: string; session: Record<string, unknown> }> }
        isEntryBlockedOnQuestion: (entry: { agentName: string; agentDisplayName: string; session: Record<string, unknown> }) => boolean
      }

      const activeCalls = () => sessionsMock.mock.calls.filter(c => !c[1]?.archived).length
      const flushAsync = async () => {
        for (let i = 0; i < 6; i++) await Promise.resolve()
      }
      await flushAsync()
      return { scope, fakeDocument, setupState, activeCalls, flushAsync }
    }

    const baseSession = {
      createdBy: 'u-1',
      visibility: 'private',
      eventSeq: 1,
      itemSeq: 1,
      createdAt: '2026-12-01T00:00:00Z',
      updatedAt: '2026-12-01T00:01:00Z',
    }

    try {
      // 1. Sound OFF: polls while background thread is running, then stops once it transitions to waiting+input.
      const s1 = await runScenario({
        soundEnabled: false,
        initialHidden: false,
        responses: [
          [
            { ...baseSession, id: 's-active', title: 'Active' },
            { ...baseSession, id: 's-bg', title: 'BG', activeTurnID: 't-bg', activeTurnStatus: 'running' },
          ],
          [
            { ...baseSession, id: 's-active', title: 'Active' },
            { ...baseSession, id: 's-bg', title: 'BG', activeTurnID: 't-bg', activeTurnStatus: 'waiting', activeRequestKind: 'input' },
          ],
        ],
      })
      try {
        expect(s1.activeCalls()).toBe(1)
        await vi.advanceTimersByTimeAsync(5000)
        await s1.flushAsync()
        expect(s1.activeCalls()).toBe(2)
        const bgEntry = s1.setupState.activeEntries.value.find(e => e.session.id === 's-bg')!
        expect(s1.setupState.isEntryBlockedOnQuestion(bgEntry)).toBe(true)

        // Waiting thread with sound OFF must not keep polling every 5s.
        await vi.advanceTimersByTimeAsync(15000)
        await s1.flushAsync()
        expect(s1.activeCalls()).toBe(2)
      } finally {
        s1.scope.stop()
      }

      // 2. Sound OFF + hidden tab: skips polling while hidden, resumes once visible.
      const s2 = await runScenario({
        soundEnabled: false,
        initialHidden: true,
        responses: [
          [
            { ...baseSession, id: 's-active', title: 'Active' },
            { ...baseSession, id: 's-bg', title: 'BG', activeTurnID: 't-bg', activeTurnStatus: 'running' },
          ],
        ],
      })
      try {
        expect(s2.activeCalls()).toBe(1)
        await vi.advanceTimersByTimeAsync(5000)
        await s2.flushAsync()
        expect(s2.activeCalls()).toBe(1)

        s2.fakeDocument.hidden = false
        await vi.advanceTimersByTimeAsync(5000)
        await s2.flushAsync()
        expect(s2.activeCalls()).toBe(2)
      } finally {
        s2.scope.stop()
      }

      // 3. Sound ON + waiting background thread: continues polling every 5s.
      const s3 = await runScenario({
        soundEnabled: true,
        initialHidden: false,
        responses: [
          [
            { ...baseSession, id: 's-active', title: 'Active' },
            { ...baseSession, id: 's-bg', title: 'BG', activeTurnID: 't-bg', activeTurnStatus: 'waiting', activeRequestKind: 'input' },
          ],
        ],
      })
      try {
        expect(s3.activeCalls()).toBe(1)
        await vi.advanceTimersByTimeAsync(5000)
        await s3.flushAsync()
        expect(s3.activeCalls()).toBe(2)
      } finally {
        s3.scope.stop()
      }
    } finally {
      vi.useRealTimers()
      if (!hadStorage) delete (globalThis as { localStorage?: unknown }).localStorage
      else Object.defineProperty(globalThis, 'localStorage', { value: origStorage, configurable: true })
      if (!hadWindow) delete (globalThis as { window?: unknown }).window
      else Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      if (!hadDocument) delete (globalThis as { document?: unknown }).document
      else Object.defineProperty(globalThis, 'document', { value: origDocument, configurable: true })
    }
  })

  it('shows mobile master-detail inbox below 768px and emits a 6s Undo toast on archive', async () => {
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    const mockStorage = new Map<string, string>()
    const listeners = new Map<string, Set<EventListener>>()
    Object.defineProperty(globalThis, 'window', {
      value: {
        innerWidth: 390,
        addEventListener: (type: string, fn: EventListener) => {
          let set = listeners.get(type)
          if (!set) { set = new Set(); listeners.set(type, set) }
          set.add(fn)
        },
        removeEventListener: (type: string, fn: EventListener) => { listeners.get(type)?.delete(fn) },
        matchMedia: (q: string) => ({ matches: q.includes('767px'), addEventListener: () => {}, removeEventListener: () => {} }),
        localStorage: {
          getItem: (k: string) => mockStorage.get(k) ?? null,
          setItem: (k: string, v: string) => { mockStorage.set(k, v) },
          removeItem: (k: string) => { mockStorage.delete(k) },
        },
      },
      configurable: true,
    })

    const toastMock = vi.mocked(toast)
    toastMock.mockClear()
    const scope = effectScope()
    try {
      const agents = [{ metadata: { name: 'codex' }, spec: { displayName: 'Codex' }, status: { phase: 'Ready' } }]
      const s1 = { id: 't-1', title: 'Mobile thread', updatedAt: '2026-12-20T10:00:00Z', visibility: 'private' as const }
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-mobile-inbox',
        ctx: { cluster: 'c-mobile-inbox', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [s1],
        })),
        editSession: vi.fn(async (_agent: string, req: { sessionID: string; archived?: boolean }) => ({
          ...s1,
          archived: Boolean(req.archived),
        })),
        discardSession: vi.fn(),
      }
      const props = reactive<{
        store: typeof fakeStore
        api: typeof fakeApi
        agent?: string
        threadId?: string
      }>({
        store: fakeStore,
        api: fakeApi,
        agent: undefined,
        threadId: undefined,
      })
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          props as unknown as Record<string, unknown>,
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        mobileViewport: { value: boolean }
        showMobileInbox: { value: boolean }
        mobileComposeView: { value: boolean }
        startNewThread: () => void
        goBackToMobileInbox: () => void
        activeEntries: { value: Array<{ agentName: string; agentDisplayName: string; session: typeof s1 }> }
        toggleArchiveThread: (entry: { agentName: string; agentDisplayName: string; session: typeof s1 }) => Promise<void>
      }

      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 15))

      expect(setupState.mobileViewport.value).toBe(true)
      expect(setupState.showMobileInbox.value).toBe(true)

      setupState.startNewThread()
      expect(setupState.mobileComposeView.value).toBe(true)
      expect(setupState.showMobileInbox.value).toBe(false)

      setupState.goBackToMobileInbox()
      expect(setupState.mobileComposeView.value).toBe(false)
      expect(setupState.showMobileInbox.value).toBe(true)

      await setupState.toggleArchiveThread(setupState.activeEntries.value[0]!)
      expect(toastMock).toHaveBeenCalledWith(
        'ok',
        'Thread archived.',
        expect.objectContaining({
          duration: 6000,
          action: expect.objectContaining({ label: 'Undo', run: expect.any(Function) }),
        }),
      )
    } finally {
      scope.stop()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
    }
  })

  it('handles 0-threads mobile fallback, clears mobileComposeView on session creation, confirms share, and uses openDock({})', async () => {
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    const mockStorage = new Map<string, string>()
    const openDock = vi.fn()
    const confirmMock = vi.mocked(confirmDialog)
    confirmMock.mockClear()
    Object.defineProperty(globalThis, 'window', {
      value: {
        innerWidth: 390,
        addEventListener: () => {},
        removeEventListener: () => {},
        matchMedia: (q: string) => ({ matches: q.includes('767px'), addEventListener: () => {}, removeEventListener: () => {} }),
        localStorage: {
          getItem: (k: string) => mockStorage.get(k) ?? null,
          setItem: (k: string, v: string) => { mockStorage.set(k, v) },
          removeItem: (k: string) => { mockStorage.delete(k) },
        },
      },
      configurable: true,
    })

    const scope = effectScope()
    try {
      const agents = [{ metadata: { name: 'codex' }, spec: { displayName: 'Codex' }, status: { phase: 'Ready' } }]
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-mobile-empty',
        ctx: {
          addon: 'agents',
          cluster: 'c-mobile-empty',
          fetch: vi.fn(),
          user: { id: 'u-1', email: 'u1@example.com' },
          docks: () => [{ addon: 'notes', displayName: 'Notes' }],
          openDock,
          openNavigation: vi.fn(),
        },
        sessions: vi.fn(async () => ({ items: [] })),
        editSession: vi.fn(async (_agent: string, req: { sessionID: string; visibility?: string }) => ({ id: req.sessionID, visibility: req.visibility })),
        discardSession: vi.fn(),
      }
      const props = reactive<{
        store: typeof fakeStore
        api: typeof fakeApi
        agent?: string
        threadId?: string
      }>({
        store: fakeStore,
        api: fakeApi,
        agent: undefined,
        threadId: undefined,
      })
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          props as unknown as Record<string, unknown>,
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        showMobileInbox: { value: boolean }
        hasBrowseableThreads: { value: boolean }
        mobileComposeView: { value: boolean }
        mountedDocksList: { value: Array<{ addon: string; displayName: string }> }
        activeChatVisibilityState: { value: Record<string, unknown> | null }
        onSessionCreated: (info: { id: string; title: string; agent: string; project: string; folder: string; visibility?: 'private' | 'shared' }) => void
        onMobileDetailsShareThread: () => Promise<void>
      }

      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 15))

      expect(setupState.hasBrowseableThreads.value).toBe(false)
      expect(setupState.showMobileInbox.value).toBe(false)
      expect(setupState.mountedDocksList.value).toEqual([{ addon: 'notes', displayName: 'Notes', label: 'Open Notes for this thread' }])

      setupState.mobileComposeView.value = true
      setupState.onSessionCreated({ id: 't-new', title: 'Hello', agent: 'codex', project: '', folder: '', visibility: 'private' })
      expect(setupState.mobileComposeView.value).toBe(false)

      confirmMock.mockResolvedValueOnce(false)
      setupState.activeChatVisibilityState.value = {
        visibility: 'private',
        persisted: true,
        ready: true,
        sessionKey: 't-new',
        canShare: true,
        busy: false,
        createdBy: 'u-1',
        hasAttachments: false,
        error: '',
        shareUrl: '',
      }
      await setupState.onMobileDetailsShareThread()
      expect(confirmMock).toHaveBeenCalledTimes(1)
      expect(fakeApi.editSession).not.toHaveBeenCalled()
    } finally {
      scope.stop()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
    }
  })

  it('guards archive Undo re-pin and navigation when restore fails or is skipped, and restores on success', async () => {
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    const mockStorage = new Map<string, string>()
    Object.defineProperty(globalThis, 'window', {
      value: {
        innerWidth: 390,
        addEventListener: () => {},
        removeEventListener: () => {},
        matchMedia: (q: string) => ({ matches: q.includes('767px'), addEventListener: () => {}, removeEventListener: () => {} }),
        localStorage: {
          getItem: (k: string) => mockStorage.get(k) ?? null,
          setItem: (k: string, v: string) => { mockStorage.set(k, v) },
          removeItem: (k: string) => { mockStorage.delete(k) },
        },
      },
      configurable: true,
    })

    const toastMock = vi.mocked(toast)
    toastMock.mockClear()
    const emit = vi.fn()
    const scope = effectScope()
    try {
      const agents = [{ metadata: { name: 'codex' }, spec: { displayName: 'Codex' }, status: { phase: 'Ready' } }]
      const s1 = { id: 't-undo-1', title: 'Pinned active thread', updatedAt: '2026-12-20T10:00:00Z', visibility: 'private' as const }
      let failRestore = true
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-undo-guard',
        ctx: { cluster: 'c-undo-guard', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [s1],
        })),
        editSession: vi.fn(async (_agent: string, req: { sessionID: string; archived?: boolean }) => {
          if (req.archived === false && failRestore) {
            throw new Error('boom')
          }
          return { ...s1, archived: Boolean(req.archived) }
        }),
        discardSession: vi.fn(),
      }
      const props = reactive<{
        store: typeof fakeStore
        api: typeof fakeApi
        agent?: string
        threadId?: string
      }>({
        store: fakeStore,
        api: fakeApi,
        agent: 'codex',
        threadId: 't-undo-1',
      })
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          props as unknown as Record<string, unknown>,
          { emit, expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        activeEntries: { value: Array<{ agentName: string; agentDisplayName: string; session: typeof s1 }> }
        settledEntries: { value: Array<{ agentName: string; agentDisplayName: string; session: typeof s1 }> }
        pinnedKeys: { value: string[] }
        actioningKey: { value: string }
        toggleArchiveThread: (entry: { agentName: string; agentDisplayName: string; session: typeof s1 }) => Promise<boolean>
      }

      await Promise.resolve()
      await new Promise(resolve => setTimeout(resolve, 15))

      const entry = setupState.activeEntries.value[0]!
      const key = 'codex:t-undo-1'
      setupState.pinnedKeys.value = [key]

      const archived = await setupState.toggleArchiveThread(entry)
      expect(archived).toBe(true)
      expect(setupState.pinnedKeys.value).not.toContain(key)
      expect(setupState.activeEntries.value.map(e => e.session.id)).toEqual([])
      expect(setupState.settledEntries.value.map(e => e.session.id)).toEqual(['t-undo-1'])

      const calls = toastMock.mock.calls as unknown as Array<unknown[]>
      const archiveToastCall = calls.find(call => call[1] === 'Thread archived.')
      const undoAction = (archiveToastCall?.[2] as { action?: { run: () => Promise<void> } } | undefined)?.action
      expect(undoAction).toBeTruthy()
      const navigateCallsAfterArchive = emit.mock.calls.filter(call => call[0] === 'navigate').length

      // 1. Busy actioningKey causes Undo to reject without re-pinning or navigating.
      setupState.actioningKey.value = 'other:busy'
      await expect(undoAction!.run()).rejects.toThrow('Could not restore thread.')
      expect(setupState.pinnedKeys.value).not.toContain(key)
      expect(setupState.settledEntries.value.map(e => e.session.id)).toEqual(['t-undo-1'])
      expect(emit.mock.calls.filter(call => call[0] === 'navigate')).toHaveLength(navigateCallsAfterArchive)
      setupState.actioningKey.value = ''

      // 2. Failed restore rejects without re-pinning or navigating back to the archived thread.
      await expect(undoAction!.run()).rejects.toThrow('Could not restore thread.')
      expect(toastMock).toHaveBeenCalledWith('error', 'Could not restore thread: boom')
      expect(setupState.pinnedKeys.value).not.toContain(key)
      expect(setupState.activeEntries.value.map(e => e.session.id)).toEqual([])
      expect(setupState.settledEntries.value.map(e => e.session.id)).toEqual(['t-undo-1'])
      expect(emit.mock.calls.filter(call => call[0] === 'navigate')).toHaveLength(navigateCallsAfterArchive)

      // 3. Successful restore resolves, restores entry, re-pins, and navigates back.
      failRestore = false
      await expect(undoAction!.run()).resolves.toBeUndefined()
      expect(setupState.activeEntries.value.map(e => e.session.id)).toEqual(['t-undo-1'])
      expect(setupState.settledEntries.value.map(e => e.session.id)).toEqual([])
      expect(setupState.pinnedKeys.value).toContain(key)
      expect(emit).toHaveBeenLastCalledWith('navigate', { kind: 'threads', agent: 'codex', threadID: 't-undo-1' })
    } finally {
      scope.stop()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
    }
  })
})

describe('ThreadsWorkspace remote content search and snippets', () => {
  it('debounces remote sessions query, merges content matches and snippets, and clears cleanly', async () => {
    vi.useFakeTimers()
    const origWindow = globalThis.window
    const hadWindow = 'window' in globalThis
    if (!hadWindow) {
      Object.defineProperty(globalThis, 'window', {
        value: {
          localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
          matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
          addEventListener: () => {},
          removeEventListener: () => {},
        },
        configurable: true,
      })
    }
    const scope = effectScope()
    try {
      const loaded = {
        id: 's-loaded',
        title: 'Sidebar cleanup',
        visibility: 'private',
        createdBy: 'u-1',
        createdAt: '2026-12-20T00:00:00Z',
        updatedAt: '2026-12-20T01:00:00Z',
      }
      const olderHit = {
        id: 's-older',
        title: 'Unrelated title',
        visibility: 'private',
        createdBy: 'u-1',
        createdAt: '2026-11-01T00:00:00Z',
        updatedAt: '2026-11-01T01:00:00Z',
      }
      const hiddenLoaded = {
        id: 's-hidden-loaded',
        title: 'Hidden run loaded',
        visibility: 'private',
        createdBy: 'u-1',
        settings: { hidden: true },
        createdAt: '2026-12-20T00:00:00Z',
        updatedAt: '2026-12-20T02:00:00Z',
      }
      const hiddenHit = {
        id: 's-hidden-hit',
        title: 'Hidden run 1446',
        visibility: 'private',
        createdBy: 'u-1',
        settings: { hidden: true },
        createdAt: '2026-11-01T00:00:00Z',
        updatedAt: '2026-11-01T02:00:00Z',
      }
      const agents = [{ metadata: { name: 'codex' }, spec: { displayName: 'Codex', runtime: { type: 'Model' } } }]
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const sessionsSpy = vi.fn(async (_agent: string, opts?: { archived?: boolean; query?: string; limit?: number }, _signal?: AbortSignal) => {
        if (opts?.query === '1446') {
          return {
            items: [hiddenHit, olderHit],
            matches: {
              's-hidden-hit': {
                matchedIn: 'content',
                snippet: 'hidden PR #1446',
                itemSeq: 1,
                itemType: 'agent_message',
              },
              's-older': {
                matchedIn: 'content',
                snippet: 'updated PR #1446 (commit 3a8cdb01b)',
                itemSeq: 7,
                itemType: 'agent_message',
              },
            },
          }
        }
        return { items: opts?.archived ? [] : [hiddenLoaded, loaded] }
      })
      const fakeApi = {
        cluster: 'c-search',
        ctx: { cluster: 'c-search', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: sessionsSpy,
        editSession: vi.fn(),
        discardSession: vi.fn(),
      }
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          { store: fakeStore, api: fakeApi },
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        searchQuery: { value: string }
        remoteSearching: { value: boolean }
        filteredActive: { value: Array<{ agentName: string; agentDisplayName: string; session: typeof loaded }> }
        entrySearchSnippet: (entry: { agentName: string; agentDisplayName: string; session: typeof loaded }) => string
      }

      await Promise.resolve()
      await vi.advanceTimersByTimeAsync(20)
      await nextTick()
      sessionsSpy.mockClear()

      setupState.searchQuery.value = '1446'
      await nextTick()
      expect(setupState.remoteSearching.value).toBe(true)
      expect(setupState.filteredActive.value).toEqual([])
      expect(sessionsSpy).not.toHaveBeenCalled()

      await vi.advanceTimersByTimeAsync(220)
      await Promise.resolve()
      await nextTick()
      expect(sessionsSpy).toHaveBeenCalledWith('codex', { query: '1446', limit: 50 }, expect.any(AbortSignal))
      expect(setupState.remoteSearching.value).toBe(false)
      expect(setupState.filteredActive.value.map(e => e.session.id)).toEqual(['s-older'])
      expect(setupState.entrySearchSnippet(setupState.filteredActive.value[0]!)).toBe('updated PR #1446 (commit 3a8cdb01b)')

      setupState.searchQuery.value = ''
      await nextTick()
      expect(setupState.remoteSearching.value).toBe(false)
      expect(setupState.filteredActive.value.map(e => e.session.id)).toEqual(['s-loaded'])
    } finally {
      scope.stop()
      vi.useRealTimers()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
    }
  })

  it('wires searchSnippet and mark highlights in ThreadRailItem and ThreadsWorkspace', () => {
    expect(railItemSource).toContain('data-testid="thread-item-search-snippet"')
    expect(railItemSource).toContain('splitSearchHighlights')
    expect(railItemSource).toContain('agents-threads-item__match')
    expect(workspaceSource).toContain(':search-snippet="entrySearchSnippet(entry)"')
    expect(workspaceSource).toContain('Searching threads…')
  })
})

describe('mobile thread header and details sheet polish', () => {
  it('renders non-interactive mobile heading + subtitle, hides desktop divider, and wires aria-expanded on details trigger', () => {
    expect(workspaceSource).toContain('<span v-if="!mobileViewport" class="k-ai-conversation-header__divider" aria-hidden="true" />')
    expect(workspaceSource).toContain(':class="{ \'agents-agent-heading--mobile\': mobileViewport }"')
    expect(workspaceSource).toContain('<h1 v-if="mobileViewport" class="agents-mobile-thread-title">{{ titleControl.title }}</h1>')
    expect(workspaceSource).toContain('<span v-if="mobileViewport" class="agents-threads-agent-subtitle">{{ activeAgentDisplayName }}</span>')
    expect(workspaceSource).toContain(':aria-label="`Configure ${activeAgentDisplayName}`"')
    expect(workspaceSource).toContain(':aria-expanded="mobileDetailsOpen ? \'true\' : \'false\'"')
    expect(workspaceSource).toContain('title="Thread details"')
  })

  it('uses a compact workbench chip with 99+ cap and accessible open tab count', () => {
    expect(workspaceSource).toContain('agents-workbench-toggle--chip')
    expect(workspaceSource).toContain('agents-workbench-toggle__chip-pill')
    expect(workspaceSource).toContain('agents-workbench-toggle__count')
    expect(workspaceSource).not.toContain('agents-workbench-toggle__badge')
    expect(workspaceSource).toContain('workbench.value.tabs.length > 99 ? \'99+\' : String(workbench.value.tabs.length)')
    expect(workspaceSource).toContain('Show workbench (${workbench.value.tabs.length} open)')
    expect(workspaceSource).toContain('<span class="agents-workbench-toggle__count" aria-hidden="true">{{ workbenchBadgeCount }}</span>')
  })

  it('renders enriched, grouped Thread details sheet with summary, read-only metadata rows, Rename icon, PRs, project actions, and workspace menu', () => {
    expect(workspaceSource).toContain('data-testid="threads-mobile-details-summary"')
    expect(workspaceSource).toContain('k-ai-mobile-sheet__summary-title')
    expect(workspaceSource).toContain('data-testid="threads-mobile-details-visibility-readonly"')
    expect(workspaceSource).toContain('<Pencil :size="16" :stroke-width="1.75" aria-hidden="true" />')
    expect(workspaceSource).toContain('<span>Unlink project</span>')
    expect(workspaceSource).toContain('<span>New thread in project</span>')
    expect(workspaceSource).toContain('<span>Manage on edge</span>')
    expect(workspaceSource).toContain('<ThreadPullRequestsSection')
    expect(workspaceSource).toContain('data-testid="threads-mobile-details-workspace-menu-btn"')
  })

  it('routes handleMobileBlockedFix without silently no-oping when model trigger is absent', () => {
    const fnMatch = chatSource.match(/function handleMobileBlockedFix\(\): void \{[\s\S]*?\n\}/)?.[0] ?? ''
    expect(fnMatch).toBeTruthy()
    const compiled = ts.transpileModule(fnMatch, {
      compilerOptions: { target: ts.ScriptTarget.ES2020 },
    }).outputText

    const openAI = vi.fn()
    const openConfig = vi.fn()
    const runFix = (opts: {
      showBlockedCard: boolean
      recovery: { kind: string } | null
      hideComposer: boolean
      hasNavigateTo: boolean
      modelTrigger?: HTMLButtonElement | null
      blockedCard?: { scrollIntoView: ReturnType<typeof vi.fn> } | null
    }) => {
      const atBottom = { value: true }
      const chatShellRef = {
        value: {
          querySelector: (selector: string) => {
            if (selector === '.k-ai-model-menu__trigger') return opts.modelTrigger ?? null
            if (selector === '.agents-blocked-card') return opts.blockedCard ?? null
            return null
          },
        },
      }
      new Function(
        'atBottom', 'chatShellRef', 'showBlockedCard', 'blockedRecovery', 'hideComposerForMobileInterrupt', 'props', 'openAI', 'openConfig',
        `${compiled}\nhandleMobileBlockedFix()`,
      )(
        atBottom,
        chatShellRef,
        { value: opts.showBlockedCard },
        { value: opts.recovery },
        { value: opts.hideComposer },
        { api: { ctx: { navigateTo: opts.hasNavigateTo ? vi.fn() : undefined } } },
        openAI,
        openConfig,
      )
      return { atBottom }
    }

    const scrollIntoView = vi.fn()
    const blockedRun = runFix({
      showBlockedCard: true,
      recovery: { kind: 'step-blocked' },
      hideComposer: false,
      hasNavigateTo: true,
      blockedCard: { scrollIntoView },
    })
    expect(blockedRun.atBottom.value).toBe(false)
    expect(scrollIntoView).toHaveBeenCalledWith({ block: 'center', behavior: 'smooth' })
    expect(openAI).not.toHaveBeenCalled()
    expect(openConfig).not.toHaveBeenCalled()

    runFix({ showBlockedCard: false, recovery: { kind: 'no-workspace-models' }, hideComposer: false, hasNavigateTo: true })
    expect(openAI).toHaveBeenCalledWith('models')
    expect(openConfig).not.toHaveBeenCalled()

    openAI.mockClear()
    runFix({ showBlockedCard: false, recovery: { kind: 'missing-model-switch' }, hideComposer: true, hasNavigateTo: true })
    expect(openConfig).toHaveBeenCalledTimes(1)

    openConfig.mockClear()
    runFix({ showBlockedCard: false, recovery: { kind: 'step-blocked' }, hideComposer: false, hasNavigateTo: true })
    expect(openConfig).toHaveBeenCalledTimes(1)
  })

  it('guards bottom sheet section label and scopes mobile h1 selector above agent-ui.css', () => {
    expect(workspaceSource).toContain('<template v-if="activeAgent || liveCtx?.openNavigation">')
    expect(workspaceSource).toContain('{{ activeAgent && liveCtx?.openNavigation ? \'Agent & Navigation\' : activeAgent ? \'Agent\' : \'Navigation\' }}')
    expect(portalStyleSource).toContain('railgrid-addon-agents .agents-agent-heading--mobile .agents-mobile-thread-title')
  })

  it('computes workbenchBadgeCount (99+ cap), workbenchButtonLabel, and deep-linked activeThreadHeaderTitle behaviorally', async () => {
    const origWindow = globalThis.window
    const hadWindow = 'window' in globalThis
    if (!hadWindow) {
      Object.defineProperty(globalThis, 'window', {
        value: {
          localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
          matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
          addEventListener: () => {},
          removeEventListener: () => {},
        },
        configurable: true,
      })
    }
    const scope = effectScope()
    try {
      const agents = [{ metadata: { name: 'codex' }, spec: { displayName: 'Codex', runtime: { type: 'Model' } } }]
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-mobile-hdr',
        ctx: { cluster: 'c-mobile-hdr', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async () => ({ items: [] })),
        editSession: vi.fn(),
        discardSession: vi.fn(),
      }
      const props = reactive<{ store: typeof fakeStore; api: typeof fakeApi; agent?: string; threadId?: string }>({
        store: fakeStore,
        api: fakeApi,
        agent: 'codex',
        threadId: 'deep-1',
      })
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          props as unknown as Record<string, unknown>,
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        workbench: { value: { tabs: Array<{ id: string }> } }
        workbenchBadgeCount: { value: string }
        workbenchButtonLabel: { value: string }
        activeThreadHeaderTitle: { value: string }
        onSessionChange: (info: { id: string; title: string; provisional?: boolean }) => void
        onSessionUpdated: (info: { agent: string; session: { id: string; title?: string; createdAt?: string; updatedAt?: string } }) => void
      }

      // 0 / 1 / 99 / 100 tab counts
      setupState.workbench.value = { tabs: [] }
      expect(setupState.workbenchBadgeCount.value).toBe('0')
      expect(setupState.workbenchButtonLabel.value).toBe('Show workbench')

      setupState.workbench.value = { tabs: [{ id: 't1' }] }
      expect(setupState.workbenchBadgeCount.value).toBe('1')
      expect(setupState.workbenchButtonLabel.value).toBe('Show workbench (1 open)')

      setupState.workbench.value = { tabs: Array.from({ length: 99 }, (_, i) => ({ id: `t${i}` })) }
      expect(setupState.workbenchBadgeCount.value).toBe('99')
      expect(setupState.workbenchButtonLabel.value).toBe('Show workbench (99 open)')

      setupState.workbench.value = { tabs: Array.from({ length: 100 }, (_, i) => ({ id: `t${i}` })) }
      expect(setupState.workbenchBadgeCount.value).toBe('99+')
      expect(setupState.workbenchButtonLabel.value).toBe('Show workbench (100 open)')

      // Deep-linked thread absent from activeEntries / settledEntries
      expect(setupState.activeThreadHeaderTitle.value).toBe('New chat')
      setupState.onSessionChange({ id: 'deep-1', title: 'Deep linked thread', provisional: false })
      expect(setupState.activeThreadHeaderTitle.value).toBe('Deep linked thread')

      // Renaming a deep-linked thread via onSessionUpdated updates activeThreadHeaderTitle
      setupState.onSessionUpdated({ agent: 'codex', session: { id: 'deep-1', title: 'Renamed deep thread' } })
      expect(setupState.activeThreadHeaderTitle.value).toBe('Renamed deep thread')

      // Switching threads clears activeChatTitle
      props.threadId = 'deep-2'
      await nextTick()
      expect(setupState.activeThreadHeaderTitle.value).toBe('New chat')
    } finally {
      scope.stop()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
    }
  })

  it('prevents premature unread dots from idle pre-turn hydrations, editSession responses, and running threads', async () => {
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    const hadStorage = 'localStorage' in globalThis
    const origStorage = (globalThis as { localStorage?: unknown }).localStorage
    const storageData = new Map<string, string>()
    const fakeStorage = {
      getItem: (k: string) => storageData.get(k) ?? null,
      setItem: (k: string, v: string) => { storageData.set(k, v) },
      removeItem: (k: string) => { storageData.delete(k) },
    }
    Object.defineProperty(globalThis, 'localStorage', { value: fakeStorage, configurable: true })
    Object.defineProperty(globalThis, 'window', {
      value: {
        innerWidth: 1200,
        innerHeight: 800,
        localStorage: fakeStorage,
        matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      configurable: true,
    })

    const scope = effectScope()
    try {
      const agents = [
        {
          metadata: { name: 'assistant-a', resourceVersion: '1', uid: 'u-a' },
          spec: { displayName: 'Assistant A', runtime: { type: 'Model', model: { modelRef: { name: 'm-1' } } } },
        },
      ]
      let resolveSessions!: (res: { items: Record<string, unknown>[] }) => void
      let nextSessionsPromise = new Promise<{ items: Record<string, unknown>[] }>(resolve => {
        resolveSessions = resolve
      })
      const sessionsMock = vi.fn((_agent: string, opts?: { archived?: boolean }) => {
        if (opts?.archived) return Promise.resolve({ items: [] })
        return nextSessionsPromise
      })
      let editSessionActiveTurn: { activeTurnID?: string; activeTurnStatus?: string } = {
        activeTurnID: 't-run-1',
        activeTurnStatus: 'running',
      }
      const editSessionMock = vi.fn(async (_agent: string, req: { sessionID: string; settings?: Record<string, unknown> }) => ({
        id: req.sessionID,
        title: 'Thread 1',
        createdBy: 'u-1',
        visibility: 'private',
        settings: req.settings,
        eventSeq: 2,
        itemSeq: 2,
        createdAt: '2026-12-01T00:00:00Z',
        updatedAt: '2026-12-01T00:05:00Z',
        ...editSessionActiveTurn,
      }))
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = reactive({
        cluster: 'c-unread-race',
        ctx: { cluster: 'c-unread-race', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: sessionsMock,
        editSession: editSessionMock,
        discardSession: vi.fn(),
      })
      const componentProps = reactive({
        store: fakeStore,
        api: fakeApi,
        agent: 'assistant-a',
        threadId: 's-active',
      })
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(componentProps, { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} }),
      ) as {
        activeEntries: { value: Array<{ agentName: string; agentDisplayName: string; session: Record<string, unknown> }> }
        unreadKeys: { value: string[] }
        onAgentTurnStatus: (info: { agent: string; sessionId: string; turnId?: string; status?: string }) => void
        onSessionTurnChange: (info: { id: string; agent: string; activeTurnID?: string; activeTurnStatus?: string }) => void
        toggleUnreadThread: (entry: { agentName: string; agentDisplayName: string; session: Record<string, unknown> }) => void
        loadAllThreads: (opts?: { silent?: boolean }) => Promise<void>
        assignSessionFolder: (agentName: string, session: Record<string, unknown>, folderName: string) => Promise<void>
      }
      const flushAsync = async () => {
        for (let i = 0; i < 6; i++) await Promise.resolve()
      }

      // 1. Pre-turn idle hydration (clearedTurnId unset) must NOT clobber server activeTurnStatus:'running'.
      setupState.onAgentTurnStatus({ agent: 'assistant-a', sessionId: 's-bg', turnId: undefined, status: undefined })
      resolveSessions({
        items: [
          { id: 's-active', title: 'Active', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z' },
          { id: 's-bg', title: 'Background', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z', activeTurnID: 't-run-1', activeTurnStatus: 'running' },
        ],
      })
      await flushAsync()
      const bgAfterInitial = setupState.activeEntries.value.find(e => e.session.id === 's-bg')
      expect(bgAfterInitial?.session.activeTurnID).toBe('t-run-1')
      expect(bgAfterInitial?.session.activeTurnStatus).toBe('running')

      // Running background thread with a newer updatedAt is excluded from unreadKeys.
      const seedSeen = new Promise<{ items: Record<string, unknown>[] }>(resolve => { resolveSessions = resolve })
      nextSessionsPromise = seedSeen
      const loadSeed = setupState.loadAllThreads()
      resolveSessions({
        items: [
          { id: 's-active', title: 'Active', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z' },
          { id: 's-bg', title: 'Background', createdBy: 'u-1', visibility: 'private', eventSeq: 2, itemSeq: 2, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:02:00Z', activeTurnID: 't-run-1', activeTurnStatus: 'running' },
        ],
      })
      await loadSeed
      await flushAsync()
      expect(setupState.unreadKeys.value).not.toContain('assistant-a:s-bg')

      // 2. assignSessionFolder preserves authoritative activeTurnID/activeTurnStatus returned by editSession
      // and clears hidden: true when explicitly placing a session into a folder.
      const bgEntry = setupState.activeEntries.value.find(e => e.session.id === 's-bg')!
      await setupState.assignSessionFolder('assistant-a', { ...bgEntry.session, settings: { ...(bgEntry.session.settings as Record<string, unknown> | undefined), hidden: true } }, 'Work')
      const bgAfterFolder = setupState.activeEntries.value.find(e => e.session.id === 's-bg')!
      expect(bgAfterFolder.session.activeTurnID).toBe('t-run-1')
      expect(bgAfterFolder.session.activeTurnStatus).toBe('running')
      expect((bgAfterFolder.session.settings as Record<string, unknown>)?.folder).toBe('Work')
      expect((bgAfterFolder.session.settings as Record<string, unknown>)?.hidden).toBeUndefined()
      // Still running, so still excluded from unreadKeys even though editSession bumped updatedAt.
      expect(setupState.unreadKeys.value).not.toContain('assistant-a:s-bg')

      // When editSession returns an idle session (omitting activeTurnID/activeTurnStatus),
      // replaceEntryRecord clears the stale cached running status so the thread becomes unread immediately.
      editSessionActiveTurn = {}
      await setupState.assignSessionFolder('assistant-a', bgAfterFolder.session, 'Ops')
      await nextTick()
      const bgAfterIdleEdit = setupState.activeEntries.value.find(e => e.session.id === 's-bg')!
      expect(bgAfterIdleEdit.session.activeTurnID).toBeUndefined()
      expect(bgAfterIdleEdit.session.activeTurnStatus).toBeUndefined()
      expect(setupState.unreadKeys.value).toContain('assistant-a:s-bg')

      // Restore running state via loadAllThreads for the remaining checks.
      nextSessionsPromise = new Promise<{ items: Record<string, unknown>[] }>(resolve => { resolveSessions = resolve })
      const loadRestored = setupState.loadAllThreads()
      resolveSessions({
        items: [
          { id: 's-active', title: 'Active', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z' },
          { id: 's-bg', title: 'Background', createdBy: 'u-1', visibility: 'private', eventSeq: 2, itemSeq: 2, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:05:30Z', activeTurnID: 't-run-1', activeTurnStatus: 'running' },
        ],
      })
      await loadRestored
      await flushAsync()
      const bgRestored = setupState.activeEntries.value.find(e => e.session.id === 's-bg')!
      expect(setupState.unreadKeys.value).not.toContain('assistant-a:s-bg')

      // Manual Mark Unread on a running thread does not add it to unreadKeys while running,
      // and surfaces it once the turn clears.
      setupState.toggleUnreadThread(bgRestored)
      expect(setupState.unreadKeys.value).not.toContain('assistant-a:s-bg')

      // 3. Once onAgentTurnStatus witnesses t-run-1 clear, a stale in-flight server response for t-run-1 IS cleared
      // and the background thread immediately becomes unread.
      nextSessionsPromise = new Promise<{ items: Record<string, unknown>[] }>(resolve => { resolveSessions = resolve })
      const loadStale = setupState.loadAllThreads()
      setupState.onAgentTurnStatus({ agent: 'assistant-a', sessionId: 's-bg', turnId: undefined, status: undefined })
      await nextTick()
      await flushAsync()
      expect(setupState.unreadKeys.value).toContain('assistant-a:s-bg')

      resolveSessions({
        items: [
          { id: 's-active', title: 'Active', createdBy: 'u-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:01:00Z' },
          { id: 's-bg', title: 'Background', createdBy: 'u-1', visibility: 'private', eventSeq: 3, itemSeq: 3, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:06:00Z', activeTurnID: 't-run-1', activeTurnStatus: 'running' },
        ],
      })
      await loadStale
      await flushAsync()
      const bgAfterStale = setupState.activeEntries.value.find(e => e.session.id === 's-bg')
      expect(bgAfterStale?.session.activeTurnStatus).toBeUndefined()
      expect(setupState.unreadKeys.value).toContain('assistant-a:s-bg')

      // 4. onSessionTurnChange clearing a running turn standalone (without a subsequent onAgentTurnStatus call)
      // still records clearedTurnId with an incremented turnStatusSeq so the triggered loadAllThreads()
      // response carrying that stale turn ID is cleared.
      setupState.onSessionTurnChange({ id: 's-active', agent: 'assistant-a', activeTurnID: 't-active-1', activeTurnStatus: 'running' })
      nextSessionsPromise = new Promise<{ items: Record<string, unknown>[] }>(resolve => { resolveSessions = resolve })
      setupState.onSessionTurnChange({ id: 's-active', agent: 'assistant-a', activeTurnID: undefined, activeTurnStatus: undefined })
      resolveSessions({
        items: [
          { id: 's-active', title: 'Active', createdBy: 'u-1', visibility: 'private', eventSeq: 4, itemSeq: 4, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:07:00Z', activeTurnID: 't-active-1', activeTurnStatus: 'running' },
          { id: 's-bg', title: 'Background', createdBy: 'u-1', visibility: 'private', eventSeq: 3, itemSeq: 3, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:06:00Z' },
        ],
      })
      await flushAsync()
      const activeAfterStale = setupState.activeEntries.value.find(e => e.session.id === 's-active')
      expect(activeAfterStale?.session.activeTurnStatus).toBeUndefined()

      // 5. AgentChat.submitMessage emits turn-status before returning early, patches sessions with ignoreRoute: true,
      // and AgentChat's unreadSessionIDs excludes running/queued sessions.
      const submitMatch = chatSource.match(/async function submitMessage[\s\S]*?(?=\nfunction send)/)?.[0] ?? ''
      const emitIdx = submitMatch.indexOf("emit('turn-status', { agent: name, sessionId: session, turnId: started.id, status: started.status })")
      const earlyReturnIdx = submitMatch.indexOf("if (!authorityIsCurrent(authority, { ignoreRoute: newlyCreatedSession }) || props.name !== name || sessionID.value !== session) return")
      expect(emitIdx).toBeGreaterThan(-1)
      expect(earlyReturnIdx).toBeGreaterThan(emitIdx)
      expect(submitMatch).toContain('authorityIsCurrent(authority, { ignoreRoute: true }) && props.name === name')
      expect(chatSource).toContain("s.activeTurnStatus === 'running' || s.activeTurnStatus === 'queued'")
    } finally {
      scope.stop()
      if (hadStorage) Object.defineProperty(globalThis, 'localStorage', { value: origStorage, configurable: true })
      else delete (globalThis as { localStorage?: unknown }).localStorage
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
    }
  })
})

describe('stale thread cache freshness preservation on click', () => {
  it('reconciles cached session against fresher selectedSession in AgentChat.openSession before emitting session-updated', async () => {
    clearAllThreadCachesForTest()
    const openSessionSlice = chatSource.match(/function openSession\(id: string, opts\?: \{ fresh\?: boolean \}\): void \{[\s\S]*?(?=\nfunction hasTriggeredTurns)/)?.[0] ?? ''
    const syncWatcherSlice = chatSource.match(/let lastSyncedSessionSig = ''[\s\S]*?(?=\nconst activeSessionShareUrl)/)?.[0] ?? ''
    const sessionsWatcherSlice = chatSource.match(/\/\/ The session's title and server-authoritative project affinity follow the journal \(session\.updated\)\.[\s\S]*?(?=\nasync function setSessionProject\()/)?.[0] ?? ''
    expect(openSessionSlice).toBeTruthy()
    expect(syncWatcherSlice).toBeTruthy()
    expect(sessionsWatcherSlice).toBeTruthy()

    const compiled = ts.transpileModule(
      `${openSessionSlice}\n${sessionsWatcherSlice}\n${syncWatcherSlice}`,
      { compilerOptions: { target: ts.ScriptTarget.ES2022 } },
    ).outputText

    const scope = effectScope()
    try {
      const staleSession = {
        id: 's-alpha',
        createdBy: 'u-1',
        visibility: 'private' as const,
        title: 'Old cached title',
        eventSeq: 5,
        itemSeq: 2,
        activeTurnID: 't-old',
        activeTurnStatus: 'running' as const,
        createdAt: '2026-12-26T01:00:00Z',
        updatedAt: '2026-12-26T01:10:00Z',
      }
      const olderListSession = {
        ...staleSession,
        title: 'Stale list title',
        eventSeq: 6,
        updatedAt: '2026-12-26T01:15:00Z',
      }
      const freshSelectedSession = {
        id: 's-alpha',
        createdBy: 'u-1',
        visibility: 'private' as const,
        title: 'Fresh server title',
        eventSeq: 9,
        itemSeq: 4,
        createdAt: '2026-12-26T01:00:00Z',
        updatedAt: '2026-12-26T01:25:00.5Z',
      }

      const cachedState = emptyChatState('s-alpha')
      cachedState.lastSeq = 5
      cachedState.session = { ...staleSession }
      putCachedThread('c-cache-fresh', 'codex', 's-alpha', {
        state: cachedState,
        hasEarlierMessages: false,
        runIDs: new Map(),
        cachedAt: Date.now(),
      })

      const chat = ref<{ sessionID: string; session?: typeof freshSelectedSession & { activeTurnID?: string; activeTurnStatus?: string }; lastSeq: number; turns: Map<string, unknown> } | null>(null)
      const chatVersion = ref(0)
      const sessionID = ref('')
      const selectingSessionID = ref('')
      const sessionHydrated = ref(false)
      const messagesHasSnapshot = ref(false)
      const loadError = ref('')
      const followStatus = ref('closed')
      const hasEarlierMessages = ref(false)
      const runIDs = ref(new Map<string, string>())
      const sessions = ref([olderListSession])
      const lastKnownHomeBySession = new Map<string, string | null>()
      const lastKnownTouchedCountBySession = new Map<string, number>()
      const startFollowSpy = vi.fn()
      const loadWithRetrySpy = vi.fn()
      const emittedSessionUpdates: Array<{ agent: string; session: typeof freshSelectedSession }> = []
      const emit = vi.fn((event: string, payload: unknown) => {
        if (event === 'session-updated') {
          emittedSessionUpdates.push(payload as { agent: string; session: typeof freshSelectedSession })
        }
      })

      const props = reactive({
        name: 'codex',
        api: { cluster: 'c-cache-fresh' },
        store: { refresh: vi.fn(async () => {}) },
        selectedSession: freshSelectedSession,
      })

      const runner = scope.run(() => new Function(
        'watch', 'props', 'chat', 'chatVersion', 'sessionID', 'selectingSessionID', 'sessionHydrated',
        'messagesHasSnapshot', 'loadError', 'followStatus', 'hasEarlierMessages', 'runIDs', 'sessions',
        'lastKnownHomeBySession', 'lastKnownTouchedCountBySession', 'emit', 'toast', 'getCachedThread', 'putCachedThread', 'invalidateCachedThread',
        'takeOrJoinPrefetch', 'pickFresherSession', 'mergeSessionMonotonic', 'MAX_SSE_CATCHUP_EVENTS',
        'SNAPSHOT_LIMIT', 'COLD_SKELETON_DELAY_MS', 'persistCurrentThreadToCache', 'closeFollow',
        'clearTransientState', 'clearColdSkeletonTimer', 'seedSeenSetsFromState', 'hydrateSnapshotMetadata',
        'resolveSessionProject', 'projectFromSession', 'touchedProjectsFromSession', 'syncSessionProjectFromServer', 'emitSessionProjects', 'sessionAffinityKey',
        'emitUIArtifacts', 'emitSubagents', 'emitPullRequests', 'refreshPullRequests', 'uiArtifactsOf',
        'subagentsOf', 'startFollow', 'hasTriggeredTurns', 'loadRunLinks', 'emptyChatState',
        'loadWithRetry', 'applySnapshot', 'oldestItemSeq', 'isFatalStreamError', 'isNotFound', 'isForbidden',
        'clearPendingTitle',
        `let follow = null; let coldSkeletonTimer = null; let lastEmittedUISig = ''; let lastEmittedSubagentsSig = ''; let lastEmittedPullRequestsSig = ''; let lastEmittedTurnSig = '';
        ${compiled}
        return { openSession }`,
      )(
        watch, props, chat, chatVersion, sessionID, selectingSessionID, sessionHydrated,
        messagesHasSnapshot, loadError, followStatus, hasEarlierMessages, runIDs, sessions,
        lastKnownHomeBySession, lastKnownTouchedCountBySession, emit, () => {}, getCachedThread, putCachedThread, () => {},
        () => null, pickFresherSession, mergeSessionMonotonic, MAX_SSE_CATCHUP_EVENTS,
        1000, 120, () => {}, () => {},
        () => {}, () => {}, () => {}, () => {},
        () => null, () => null, () => [], () => {}, () => {}, (c: string, n: string, id: string) => `${c}\0${n}\0${id}`,
        () => {}, () => {}, () => {}, () => {}, () => [],
        () => [], startFollowSpy, () => false, () => {}, emptyChatState,
        loadWithRetrySpy, () => {}, () => 1, () => false, () => false, () => false,
        () => {},
      )) as { openSession: (id: string) => void }

      sessionID.value = 's-alpha'
      runner.openSession('s-alpha')
      await nextTick()

      // SSE fast-path skipped full snapshot while preserving lastSeq for catch-up,
      // picked fresher props.selectedSession over stale sessions.value entry,
      // reconciled cached.state.session BEFORE emitting session-updated, and
      // updated sessions.value monotonically without regressing.
      expect(loadWithRetrySpy).not.toHaveBeenCalled()
      expect(startFollowSpy).toHaveBeenCalledTimes(1)
      expect(chat.value?.lastSeq).toBe(5)
      expect(chat.value?.session?.updatedAt).toBe('2026-12-26T01:25:00.5Z')
      expect(chat.value?.session?.eventSeq).toBe(9)
      expect(chat.value?.session?.itemSeq).toBe(4)
      expect(chat.value?.session?.title).toBe('Fresh server title')
      expect(chat.value?.session?.activeTurnID).toBeUndefined()
      expect(chat.value?.session?.activeTurnStatus).toBeUndefined()
      expect(sessions.value[0]?.updatedAt).toBe('2026-12-26T01:25:00.5Z')
      expect(emittedSessionUpdates).toHaveLength(1)
      expect(emittedSessionUpdates[0]?.session.updatedAt).toBe('2026-12-26T01:25:00.5Z')
      expect(emittedSessionUpdates[0]?.session.title).toBe('Fresh server title')
    } finally {
      scope.stop()
      clearAllThreadCachesForTest()
    }
  })

  it('skips the initial snapshot and starts SSE immediately on AgentChat.openSession({ fresh: true })', async () => {
    clearAllThreadCachesForTest()
    const openSessionSlice = chatSource.match(/function openSession\(id: string, opts\?: \{ fresh\?: boolean \}\): void \{[\s\S]*?(?=\nfunction hasTriggeredTurns)/)?.[0] ?? ''
    expect(openSessionSlice).toBeTruthy()

    const compiled = ts.transpileModule(
      openSessionSlice,
      { compilerOptions: { target: ts.ScriptTarget.ES2022 } },
    ).outputText

    const scope = effectScope()
    try {
      const createdSession = {
        id: 's-fresh',
        createdBy: 'u-1',
        visibility: 'private' as const,
        title: 'Fresh chat',
        eventSeq: 0,
        itemSeq: 0,
        createdAt: '2026-12-30T16:00:00Z',
        updatedAt: '2026-12-30T16:00:00Z',
      }
      const chat = ref<{ sessionID: string; session?: typeof createdSession; lastSeq: number; turns: Map<string, unknown> } | null>(null)
      const chatVersion = ref(0)
      const sessionID = ref('s-fresh')
      const selectingSessionID = ref('s-fresh')
      const sessionHydrated = ref(false)
      const messagesHasSnapshot = ref(false)
      const loadError = ref('')
      const followStatus = ref('closed')
      const hasEarlierMessages = ref(true)
      const runIDs = ref(new Map<string, string>())
      const sessions = ref([createdSession])
      const startFollowSpy = vi.fn()
      const loadWithRetrySpy = vi.fn()
      const emitSessionProjectsSpy = vi.fn()
      const emit = vi.fn()
      const props = reactive({
        name: 'codex',
        api: { cluster: 'c-fresh' },
        selectedSession: createdSession,
      })

      const runner = scope.run(() => new Function(
        'props', 'chat', 'chatVersion', 'sessionID', 'selectingSessionID', 'sessionHydrated',
        'messagesHasSnapshot', 'loadError', 'followStatus', 'hasEarlierMessages', 'runIDs', 'sessions',
        'emit', 'getCachedThread', 'putCachedThread', 'invalidateCachedThread',
        'takeOrJoinPrefetch', 'pickFresherSession', 'mergeSessionMonotonic', 'MAX_SSE_CATCHUP_EVENTS',
        'SNAPSHOT_LIMIT', 'COLD_SKELETON_DELAY_MS', 'persistCurrentThreadToCache', 'closeFollow',
        'clearTransientState', 'clearColdSkeletonTimer', 'seedSeenSetsFromState', 'hydrateSnapshotMetadata',
        'resolveSessionProject', 'touchedProjectsFromSession', 'emitSessionProjects',
        'emitUIArtifacts', 'emitSubagents', 'emitPullRequests', 'refreshPullRequests', 'uiArtifactsOf',
        'subagentsOf', 'startFollow', 'hasTriggeredTurns', 'loadRunLinks', 'emptyChatState',
        'loadWithRetry', 'applySnapshot', 'oldestItemSeq', 'isFatalStreamError', 'isNotFound', 'isForbidden',
        'clearPendingTitle',
        `let follow = null; let coldSkeletonTimer = null; let lastEmittedUISig = ''; let lastEmittedSubagentsSig = ''; let lastEmittedPullRequestsSig = null; let lastEmittedPullRequestsCount = 0; let lastEmittedTurnSig = '';
        ${compiled}
        return { openSession }`,
      )(
        props, chat, chatVersion, sessionID, selectingSessionID, sessionHydrated,
        messagesHasSnapshot, loadError, followStatus, hasEarlierMessages, runIDs, sessions,
        emit, getCachedThread, putCachedThread, () => {},
        () => null, pickFresherSession, mergeSessionMonotonic, MAX_SSE_CATCHUP_EVENTS,
        1000, 120, () => {}, () => {},
        () => {}, () => {}, () => {}, () => {},
        () => null, () => [], emitSessionProjectsSpy,
        () => {}, () => {}, () => {}, () => {}, () => [],
        () => [], startFollowSpy, () => false, () => {}, emptyChatState,
        loadWithRetrySpy, () => {}, () => 1, () => false, () => false, () => false,
        () => {},
      )) as { openSession: (id: string, opts?: { fresh?: boolean }) => void }

      runner.openSession('s-fresh', { fresh: true })

      expect(loadWithRetrySpy).not.toHaveBeenCalled()
      expect(emitSessionProjectsSpy).toHaveBeenCalledTimes(1)
      expect(startFollowSpy).toHaveBeenCalledTimes(1)
      expect(startFollowSpy.mock.calls[0]?.[2]).toBe('s-fresh')
      expect(chat.value?.sessionID).toBe('s-fresh')
      expect(chat.value?.session).toEqual(createdSession)
      expect(sessionHydrated.value).toBe(true)
      expect(messagesHasSnapshot.value).toBe(true)
      expect(hasEarlierMessages.value).toBe(false)
      expect(selectingSessionID.value).toBe('')
      expect(getCachedThread('c-fresh', 'codex', 's-fresh')?.state).toStrictEqual(chat.value)
    } finally {
      scope.stop()
      clearAllThreadCachesForTest()
    }
  })

  it('never regresses updatedAt, sidebar sort order, or threadReadState seen markers on stale onSessionUpdated', async () => {
    const origWindow = globalThis.window
    const hadWindow = 'window' in globalThis
    const storeMap = new Map<string, string>()
    const localStorageMock = {
      getItem: (k: string) => storeMap.get(k) ?? null,
      setItem: (k: string, v: string) => { storeMap.set(k, v) },
      removeItem: (k: string) => { storeMap.delete(k) },
    }
    Object.defineProperty(globalThis, 'window', {
      value: {
        localStorage: localStorageMock,
        matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      configurable: true,
    })

    const scope = effectScope()
    try {
      const freshAlpha: {
        id: string
        createdBy: string
        visibility: 'private' | 'shared'
        title: string
        eventSeq: number
        itemSeq: number
        activeTurnID?: string
        activeTurnStatus?: string
        createdAt: string
        updatedAt: string
      } = {
        id: 's-alpha',
        createdBy: 'u-1',
        visibility: 'private',
        title: 'Alpha updated in background',
        eventSeq: 9,
        itemSeq: 4,
        createdAt: '2026-12-26T01:00:00Z',
        updatedAt: '2026-12-26T01:25:00.5Z',
      }
      const beta = {
        id: 's-beta',
        createdBy: 'u-1',
        visibility: 'private' as const,
        title: 'Beta middle',
        eventSeq: 4,
        itemSeq: 2,
        createdAt: '2026-12-26T01:05:00Z',
        updatedAt: '2026-12-26T01:25:00Z',
      }
      const agents = [{ metadata: { name: 'codex' }, spec: { displayName: 'Codex', runtime: { type: 'Model' } } }]
      const fakeStore = reactive({
        agents: { data: agents, hasSnapshot: true, loaded: true, loading: false, error: '' },
        projects: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        edges: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        models: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        modelProviders: { data: [], hasSnapshot: true, loaded: true, loading: false, error: '' },
        agent: (name: string) => agents.find(a => a.metadata.name === name),
        project: () => undefined,
        refresh: vi.fn(async () => {}),
      })
      const fakeApi = {
        cluster: 'c-stale-click',
        ctx: { cluster: 'c-stale-click', fetch: vi.fn(), user: { id: 'u-1', email: 'u1@example.com' } },
        sessions: vi.fn(async (_agent: string, opts?: { archived?: boolean }) => ({
          items: opts?.archived ? [] : [beta, freshAlpha],
        })),
        editSession: vi.fn(),
        discardSession: vi.fn(),
      }
      const props = reactive<{ store: typeof fakeStore; api: typeof fakeApi; agent?: string; threadId?: string }>({
        store: fakeStore,
        api: fakeApi,
        agent: 'codex',
        threadId: 's-alpha',
      })
      const setupFn = (ThreadsWorkspace as unknown as {
        setup: (props: Record<string, unknown>, ctx: Record<string, unknown>) => Record<string, unknown>
      }).setup
      const setupState = scope.run(() =>
        setupFn(
          props as unknown as Record<string, unknown>,
          { emit: vi.fn(), expose: vi.fn(), slots: {}, attrs: {} },
        ),
      ) as {
        activeEntries: { value: Array<{ agentName: string; session: typeof freshAlpha }> }
        filteredActive: { value: Array<{ agentName: string; session: typeof freshAlpha }> }
        threadsRailScope: { value: string }
        onSessionUpdated: (info: { agent: string; session: typeof freshAlpha }) => void
      }

      await new Promise(resolve => setTimeout(resolve, 10))
      await nextTick()

      // RFC3339Nano sort puts .5Z (s-alpha) ahead of whole-second Z (s-beta).
      expect(setupState.filteredActive.value.map(e => e.session.id)).toEqual(['s-alpha', 's-beta'])

      // Stale cached session emitted on click must NOT regress updatedAt, eventSeq, itemSeq,
      // sidebar order, or threadReadState seen marker.
      setupState.onSessionUpdated({
        agent: 'codex',
        session: {
          ...freshAlpha,
          title: 'Stale cached title',
          eventSeq: 2,
          itemSeq: 1,
          updatedAt: '2026-12-26T01:10:00Z',
        },
      })
      await nextTick()

      expect(setupState.filteredActive.value.map(e => e.session.id)).toEqual(['s-alpha', 's-beta'])
      const alphaEntry = setupState.activeEntries.value.find(e => e.session.id === 's-alpha')
      expect(alphaEntry?.session.updatedAt).toBe('2026-12-26T01:25:00.5Z')
      expect(alphaEntry?.session.eventSeq).toBe(9)
      expect(alphaEntry?.session.itemSeq).toBe(4)
      expect(alphaEntry?.session.title).toBe('Alpha updated in background')

      const storedReadStateRaw = storeMap.get(assistantThreadReadStateStorageKey(setupState.threadsRailScope.value))
      expect(storedReadStateRaw).toBeTruthy()
      const storedReadState = JSON.parse(storedReadStateRaw!) as { seen: Record<string, string> }
      expect(storedReadState.seen['codex:s-alpha']).toBe('2026-12-26T01:25:00.5Z')

      // An optimistic newly created row stamped by a fast client clock (eventSeq: 0, itemSeq: 0)
      // must accept server metadata (visibility, title, activeTurnStatus) and server updatedAt
      // when the first server-progressed session update arrives.
      setupState.activeEntries.value.unshift({
        agentName: 'codex',
        session: {
          id: 's-optimistic',
          createdBy: 'u-1',
          visibility: 'private',
          title: 'Optimistic draft',
          eventSeq: 0,
          itemSeq: 0,
          createdAt: '2026-12-26T02:10:00Z',
          updatedAt: '2026-12-26T02:10:00Z',
        },
      })
      setupState.onSessionUpdated({
        agent: 'codex',
        session: {
          id: 's-optimistic',
          createdBy: 'u-1',
          visibility: 'shared',
          title: 'Server title',
          eventSeq: 1,
          itemSeq: 1,
          activeTurnID: 't-opt',
          activeTurnStatus: 'running',
          createdAt: '2026-12-26T02:09:00Z',
          updatedAt: '2026-12-26T02:09:01Z',
        },
      })
      await nextTick()
      const optEntry = setupState.activeEntries.value.find(e => e.session.id === 's-optimistic')
      expect(optEntry?.session.visibility).toBe('shared')
      expect(optEntry?.session.title).toBe('Server title')
      expect(optEntry?.session.activeTurnStatus).toBe('running')
      expect(optEntry?.session.eventSeq).toBe(1)
      expect(optEntry?.session.updatedAt).toBe('2026-12-26T02:09:01Z')
    } finally {
      scope.stop()
      if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      else delete (globalThis as { window?: unknown }).window
    }
  })
})

describe('round-3 delegated guards in ThreadsWorkspace', () => {
  it('resets delegated state on cluster change, ignores thread switches in post-turn grace, guards drilledChild actions, and closes compact workbench on drill-in', () => {
    expect(workspaceSource).toContain('watch([() => props.api.cluster, activeSessionID, activeAgent]')
    expect(workspaceSource).toContain('delegatedPostTurnUntil = 0')
    expect(workspaceSource).toContain('delegatedTurnEndedWhileHidden = false')
    expect(workspaceSource).toContain('const sameThread = cluster === prevCluster && agent === prevAgent && sessionID === prevSessionID')
    expect(workspaceSource).toContain('else if (sameThread && (prevStatus === \'running\' || prevStatus === \'queued\'))')
    expect(workspaceSource).toContain('if (drilledChild.value || isHiddenChildSession(updated)) return')
    expect(workspaceSource).toContain(':can-unlink="Boolean(activeSessionID && activeHomeProject && activeProjectName === activeHomeProject && !drilledChild)"')
    expect(workspaceSource).toContain('async function persistParentSessionProjectDirect(')
    expect(workspaceSource).toContain('if (drilledChild.value) {\n      await persistParentSessionProjectDirect(agentName, targetID, home)')
    expect(workspaceSource).toContain('v-if="mergedPullRequests.length"')
    expect(workspaceSource).toContain(':pull-requests="mergedPullRequests"')
    expect(workspaceSource).not.toContain(':pull-requests="activeThreadPullRequests"')

    const openChildSlice = workspaceSource.match(
      /function openDelegatedChild\(child: SubagentChildEntry\): void \{[\s\S]*?\n\}/,
    )?.[0] ?? ''
    expect(openChildSlice).toBeTruthy()
    const compiledOpen = ts.transpileModule(openChildSlice, {
      compilerOptions: { target: ts.ScriptTarget.ES2020 },
    }).outputText
    const drilledChild = ref<unknown>(null)
    const workbenchMaximized = ref(true)
    const mobileViewport = ref(false)
    const workspaceCompact = ref(true)
    const workspaceOpen = ref(true)
    const openDelegatedChild = new Function(
      'drilledChild', 'workbenchMaximized', 'mobileViewport', 'workspaceCompact', 'workspaceOpen',
      `${compiledOpen}; return openDelegatedChild`,
    )(drilledChild, workbenchMaximized, mobileViewport, workspaceCompact, workspaceOpen)
    openDelegatedChild({ sessionId: 'child-1' })
    expect(drilledChild.value).toEqual({ sessionId: 'child-1' })
    expect(workbenchMaximized.value).toBe(false)
    expect(workspaceOpen.value).toBe(false)
  })
})
