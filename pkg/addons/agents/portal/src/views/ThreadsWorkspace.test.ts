import ts from 'typescript'
import { computed, effectScope, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
vi.mock('vue', async importOriginal => {
  const actual = await importOriginal<typeof import('vue')>()
  return { ...actual, useSSRContext: () => ({ modules: new Set() }) }
})
vi.mock('@portal/agentkit/styles', () => ({ ensureAgentUIStyles: () => {} }))
vi.mock('@portal/portalkit/toast', () => ({ toast: () => {} }))
vi.mock('@portal/portalkit/confirm', () => ({ confirmDialog: vi.fn(async () => true) }))
vi.mock('dompurify', () => ({ default: { addHook: () => {}, sanitize: (html: string) => html } }))
import { draftKey, readChatDraft, writeChatDraft } from '../chat/view'
import ThreadsWorkspace from './ThreadsWorkspace.vue'
import workspaceSource from './ThreadsWorkspace.vue?raw'
import railItemSource from '../components/ThreadRailItem.vue?raw'
import rowMenuSource from '../components/ThreadRowMenu.vue?raw'
import hoverCardSource from '../components/ThreadHoverCard.vue?raw'
import chatSource from './AgentChat.vue?raw'

const filterSlice = workspaceSource.match(
  /const agentFilter =[\s\S]*?(?=\nfunction clearAgentFilter)/,
)?.[0] ?? ''
const activeAgentSlice = workspaceSource.match(
  /const activeAgent = computed[\s\S]*?(?=\nasync function assignSessionFolder)/,
)?.[0] ?? ''
const navSlice = workspaceSource.match(
  /const chatRef =[\s\S]*?(?=\nfunction selectComposeAgent)/,
)?.[0] ?? ''
const chooseSlice = workspaceSource.match(
  /function selectComposeAgent[\s\S]*?(?=\n\/\/ ---- responsive)/,
)?.[0] ?? ''
const workbenchSlice = workspaceSource.match(
  /function handleChatNavigate[\s\S]*?(?=\nwatch\(\(\) => props\.threadId)/,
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
  const chatRefValue = { startNewChat: vi.fn(), applyDraft: vi.fn() }
  const takePendingProjectHandoff = vi.fn(() => undefined)
  const takeNewProjectDraftHandoff = vi.fn(() => undefined)
  const hasNewProjectDraftHandoff = vi.fn(() => false)
  const agentReadyToMount = ref(true)
  const entryTitle = (entry: { session: { title?: string; id: string } }) => entry.session.title?.trim() || entry.session.id

  const state = new Function(
    'computed', 'ref', 'watch',
    'props', 'agentsList', 'projectsList', 'activeEntries', 'settledEntries', 'selectedEntry',
    'defaultAgentName', 'composeAgent', 'userPickedComposeAgent', 'lastUsedAgentKey', 'railOpen', 'narrowViewport',
    'emit', 'resolveSessionProject', 'entryTitle', 'takePendingProjectHandoff', 'takeNewProjectDraftHandoff', 'hasNewProjectDraftHandoff', 'agentReadyToMount',
    'draftKey', 'readChatDraft', 'writeChatDraft',
    `${compiled}
    return {
      agentFilter, filterMenuOpen, filterBtnRef, chooseAgentFilter,
      activeAgent, activeProjectName, pendingFolder, pendingProject, sessionProjectName,
      startNewThread, startNewProjectThread, selectComposeAgent, chatRef,
    }`,
  )(
    computed, ref, watch,
    props, agentsList, projectsList, activeEntries, settledEntries, selectedEntry,
    defaultAgentName, composeAgent, userPickedComposeAgent, lastUsedAgentKey, railOpen, narrowViewport,
    emit, () => '', entryTitle, takePendingProjectHandoff, takeNewProjectDraftHandoff, hasNewProjectDraftHandoff, agentReadyToMount,
    draftKey, readChatDraft, writeChatDraft,
  )
  state.chatRef.value = chatRefValue

  return { props, composeAgent, emit, chatRefValue, takeNewProjectDraftHandoff, hasNewProjectDraftHandoff, ...state }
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

  it('sets and clears runId in handleChatNavigate and avoids fabricating sessions on onSessionChange', () => {
    const compiledWorkbench = ts.transpileModule(workbenchSlice, {
      compilerOptions: { target: ts.ScriptTarget.ES2020 },
    }).outputText
    const runId = ref<string | undefined>(undefined)
    const workbench = ref({ tabs: [{ id: 'config', kind: 'config' }, { id: 'launcher', kind: 'launcher' }], activeTabID: 'config' })
    const workspaceOpen = ref(false)
    const activeAgent = ref('another-bot')
    const activeProjectName = ref('')
    const activeEntries = ref<Array<{ agentName: string; agentDisplayName: string; session: { id: string; title?: string } }>>([])
    const settledEntries = ref<Array<{ agentName: string; agentDisplayName: string; session: { id: string; title?: string } }>>([])
    const pendingProject = ref('my-proj')
    const pendingFolder = ref('my-folder')
    const agentsList = ref([{ metadata: { name: 'another-bot' }, spec: { displayName: 'Another Bot' } }])
    const loadAllThreads = vi.fn()
    const setSessionProjectCache = vi.fn()
    const setSessionFolderCache = vi.fn()
    const ensureWorkbenchSurfaceMounted = vi.fn()
    const emit = vi.fn()
    const pendingTitles = ref<Record<string, string>>({})
    const clearPendingTitle = (id: string) => {
      if (!(id in pendingTitles.value)) return
      const next = { ...pendingTitles.value }
      delete next[id]
      pendingTitles.value = next
    }
    const hooks = new Function(
      'emit', 'runId', 'workbench', 'workspaceOpen', 'activeAgent', 'activeProjectName',
      'activeEntries', 'settledEntries', 'pendingProject', 'pendingFolder', 'agentsList',
      'props', 'userKey', 'loadAllThreads', 'setSessionProjectCache', 'setSessionFolderCache',
      'ensureWorkbenchSurfaceMounted', 'openAgentWorkbenchTab', 'isProjectWorkbenchTab',
      'pendingTitles', 'clearPendingTitle',
      `${compiledWorkbench}
      return { handleChatNavigate, onSessionChange, onSessionCreated }`,
    )(
      emit, runId, workbench, workspaceOpen, activeAgent, activeProjectName,
      activeEntries, settledEntries, pendingProject, pendingFolder, agentsList,
      { api: { cluster: 'c-1' } }, ref('u-1'), loadAllThreads, setSessionProjectCache, setSessionFolderCache,
      ensureWorkbenchSurfaceMounted,
      (wb: { tabs: unknown[]; activeTabID: string }, tab: string) => ({ ...wb, activeTabID: tab }),
      (tab: string) => ['preview', 'code', 'publishing', 'history', 'integrations', 'project-settings'].includes(tab),
      pendingTitles, clearPendingTitle,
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
    expect(setSessionProjectCache).toHaveBeenCalledWith('c-1', 'another-bot', 's-new', 'my-proj')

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

    // handleChatNavigate sets runId for run drilldown and clears it for Back to Runs.
    hooks.handleChatNavigate({ kind: 'agent', name: 'another-bot', tab: 'runs', runID: 'run-42' })
    expect(runId.value).toBe('run-42')
    hooks.handleChatNavigate({ kind: 'agent', name: 'another-bot', tab: 'runs' })
    expect(runId.value).toBeUndefined()

    // Ignoring project-only tab when no project is bound.
    hooks.handleChatNavigate({ kind: 'agent', name: 'another-bot', tab: 'preview' })
    expect(workbench.value.activeTabID).toBe('runs')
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
      'pendingProject', 'pendingFolder', 'assignSessionFolder', 'addCustomFolder',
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
  })

  it('switches activeProjectName cleanly across synchronous new-thread clicks without stale pendingProject re-emit', () => {
    const openEmptyBlock = chatSource.match(/if \(!id\) \{[\s\S]*?\n  \}/)?.[0] ?? ''
    expect(openEmptyBlock).toContain("emit('session-project', '')")
    expect(openEmptyBlock).not.toContain('props.pendingProject')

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
      expect(workspaceSource).toContain(':allow-btw="Boolean(activeSessionID && activeAgent)"')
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
        sideQuestionEntries: { value: Array<{ session: { id: string } }> }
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
      'threadKey', 'pendingTitles', 'clearPendingTitle', 'sessionLabel', 'props', 'toast', 'unmounted',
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
    expect(workspaceSource).toContain(':can-open-ui-in-workbench="true"')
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

  it('defers session title persistence to the server while keeping a first-line preview locally', () => {
    const createCall = chatSource.match(/authority\.api\.createSession\(name,\s*\{[\s\S]*?\}\)/)?.[0] ?? ''
    expect(createCall).toBeTruthy()
    expect(createCall).not.toContain('title:')
    expect(chatSource).toContain('firstLineTitlePreview(content)')
    expect(chatSource).toContain('pendingTitles')
    expect(chatSource).toContain('clearPendingTitle')

    expect(workspaceSource).toContain('pendingTitles')
    expect(workspaceSource).toContain('entryTitle(entry)')
    expect(workspaceSource).toContain('clearPendingTitle')
  })
})
