import ts from 'typescript'
import { computed, nextTick, reactive, ref, shallowRef, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import overlaySource from './AgentOverlay.vue?raw'
import chatSource from './AgentChat.vue?raw'
import { listSessionsWithTargetCount } from '../sessionPagination'
import { pathFor } from '../routes'
import { pickFresherSession } from '@portal/agentkit/thread/sessionFreshness'
import { pickHealthyFallbackAgent, preferredAgentName } from '../readiness'

const overlayScript = overlaySource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const templateStart = overlaySource.indexOf('<template>')
const templateEnd = overlaySource.lastIndexOf('</template>')
const overlayTemplate = templateStart >= 0 && templateEnd > templateStart ? overlaySource.slice(templateStart + 10, templateEnd) : ''
const compiledOverlay = ts.transpileModule(overlayScript.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

function mountOverlay(initialAgent = 'helper', initialProject = '', initialAgents: Array<{ metadata: { name: string }; spec: { displayName: string }; status?: { conditions?: Array<{ type: string; status: string; reason?: string }> } }> = [
  { metadata: { name: 'helper' }, spec: { displayName: 'Helper' } },
  { metadata: { name: 'builder' }, spec: { displayName: 'Builder' } },
], memory = new Map<string, string>(), identity: { user?: { id?: string; email?: string } | null; cluster?: string } = {}) {
  const overlayCtrl = reactive({
    agent: initialAgent,
    project: initialProject || null,
    pendingDraft: null as { id: number; text: string; quotes?: Array<{ text: string; label?: string; source?: string }> } | null,
    pendingSend: null as { id: number; agent: string; text: string } | null,
    selectAgent: vi.fn((name: string) => { overlayCtrl.agent = name }),
    pageContext: vi.fn<() => { workspace: string; addon: string | null; path: string; view: string | null; resource?: { group: string; version: string; resource: string; name: string } } | null>(() => null),
    close: vi.fn(),
    reportSession: vi.fn(),
    consumeDraft: vi.fn((id: number) => {
      if (overlayCtrl.pendingDraft?.id === id) overlayCtrl.pendingDraft = null
    }),
    consumeSend: vi.fn((id: number) => {
      if (overlayCtrl.pendingSend?.id === id) overlayCtrl.pendingSend = null
    }),
  })
  const props = reactive({
    store: {
      agents: {
        data: initialAgents,
        hasSnapshot: true,
        loaded: true,
      },
      projects: { data: [] },
      refresh: async () => {},
      refreshAll: async () => {},
    },
    api: {
      cluster: identity.cluster !== undefined ? identity.cluster : 'c-1',
      sessions: async () => ({ items: [] }),
    },
    ctx: {
      overlay: overlayCtrl,
      user: identity.user !== undefined ? identity.user : { id: 'u-1', email: 'a@example.com' },
      hrefFor: (t: { addon: string; path?: string }) => `/org-1/ws-1/addons/${t.addon}/${t.path ?? ''}`,
      navigateTo: () => true,
    },
  })
  const chatSpies = {
    applyDraft: vi.fn(),
    appendDraftQuotes: vi.fn(),
    sendPrompt: vi.fn(),
    startNewChat: vi.fn(),
    startRename: vi.fn(),
  }

  class FakeElement {
    closest(_selector: string): FakeElement | null { return null }
  }

  const bootstrapMock = vi.fn(async () => {
    props.store.agents.data = [{ metadata: { name: 'workspace-assistant' }, spec: { displayName: 'Workspace Assistant' } }]
    return 'workspace-assistant'
  })

  const formatPageContextLabelMock = (ctx: { addon?: string | null; view?: string | null; resource?: { resource: string; name: string } } | null) => {
    if (!ctx) return ''
    if (ctx.resource) return `${ctx.resource.resource} · ${ctx.resource.name}`
    if (ctx.view) return ctx.view.split('/').filter(Boolean).join(' / ')
    return ctx.addon || ''
  }

  const memoryKey = (cluster: string, user: string, agent: string) => `${cluster}|${user}|${agent}`
  const readOverlayThreadMock = vi.fn((cluster: string, user: string, agent: string) => memory.get(memoryKey(cluster, user, agent)) ?? '')
  const writeOverlayThreadMock = vi.fn((cluster: string, user: string, agent: string, id: string) => {
    if (id) memory.set(memoryKey(cluster, user, agent), id)
    else memory.delete(memoryKey(cluster, user, agent))
  })
  const forgetOverlayThreadMock = vi.fn((cluster: string, user: string, agent: string, id: string) => {
    if (memory.get(memoryKey(cluster, user, agent)) === id) memory.delete(memoryKey(cluster, user, agent))
  })

  const wrapped = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch', 'Element',
    'ArrowLeft', 'Check', 'ChevronDown', 'History', 'Maximize2', 'PanelRightClose', 'Pencil', 'SquarePen',
    'addonTargetHref', 'followAddonTarget', 'formatPageContextLabel', 'pageContextEnvelope',
    'ActionMenu', 'LoadingSkeleton', 'ThreadsZeroAgentsState', 'latestSessionForProject', 'listSessionsWithTargetCount', 'pathFor', 'useAgentReadiness', 'useStoreRevision', 'bootstrapWorkspaceAssistant', 'AgentChat', 'defineProps', 'chatSpiesArg', 'forgetOverlayThread', 'readOverlayThread', 'writeOverlayThread', 'pickHealthyFallbackAgent', 'preferredAgentName',
    `${compiledOverlay}
    chatRef.value = chatSpiesArg
    return { agent, activeProject, threadID, activeSessionTitle, fullTarget, chatsOpen, agentMenuOpen, agentMenuRef, agentTriggerRef, menuItems, selectMenu, selectAgentChoice, onAgentTriggerKeydown, onAgentMenuKeydown, livePageContextLabel, contextBadgeLabel, contextBadgeTitle, showContextStrip, onSessionChange, onSessionUnavailable, startNewChat, onOverlayKeydown, sendFromZeroAgents, bootstrappingAgent, bootstrapError, chatVisibilityState }`,
  )(
    computed, nextTick, () => {}, () => {}, ref, watch, FakeElement,
    {}, {}, {}, {}, {}, {}, {}, {},
    (_ctx: unknown, t: { addon: string; path?: string }) => `/org-1/ws-1/addons/${t.addon}/${t.path ?? ''}`,
    () => {}, formatPageContextLabelMock, () => '',
    {}, {}, {},
    (_cluster: string, _agent: string, project: string, items: Array<{ id: string; settings?: Record<string, unknown> }>) =>
      items.find(item => item.settings?.project === project)?.id ?? null,
    listSessionsWithTargetCount,
    pathFor,
    () => ({ readiness: computed(() => ({ ready: true, state: 'ready', line: '' })), settled: ref(true), rearm: vi.fn() }),
    () => ref(0),
    bootstrapMock, {}, () => props, chatSpies,
    forgetOverlayThreadMock, readOverlayThreadMock, writeOverlayThreadMock,
    pickHealthyFallbackAgent, preferredAgentName,
  )

  return { ...wrapped, overlayCtrl, chatSpies, FakeElement, bootstrapMock, props, memory }
}

function mountChatDraftLogic() {
  const keySlice = chatSource.match(/const draftScope =[\s\S]*?(?=\n\/\/ ---- attachments)/)?.[0] ?? ''
  const exposeSlice = chatSource.match(/function applyDraft\(text: string\): void[\s\S]*?(?=\ndefineExpose)/)?.[0] ?? ''
  expect(keySlice).toContain('skipNextDraftKeyLoad')
  expect(exposeSlice).toContain('if (sessionID.value) skipNextDraftKeyLoad = true')

  const compiled = ts.transpileModule(`${keySlice}\n${exposeSlice}`, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText

  const emit = vi.fn()
  const sessionID = ref('session-1')
  const pendingSessionID = ref('pending-1')
  const user = ref({ id: 'u-1', email: 'a@example.com' })
  const props = reactive({ api: { cluster: 'c-1' }, name: 'helper', compact: true, threadId: 'session-1' })
  const sending = ref(false)
  const draft = ref('old draft')
  const contentParts = ref<Array<{ type: string; text?: string }>>([])
  const attachmentsPending = ref(true)
  const pendingAutoSend = ref(false)
  const pendingPrimedFocus = ref(false)
  const agentReady = ref(true)
  const sessionInputReady = ref(true)
  let firstSelection = true
  const pendingQuoteDrafts: Array<{ quotes: unknown[]; text?: string }> = []
  const openSession = vi.fn()
  const focusComposer = vi.fn()
  const savedDrafts: Record<string, { content: string; contentParts: Array<{ type: string; text?: string }> }> = {
    'c-1:u-1:helper:new': { content: 'stale saved draft', contentParts: [{ type: 'text', text: 'stale saved draft' }] },
    'c-1:u-1:helper:session-1': { content: 'old draft', contentParts: [] },
    'c-1:u-1:helper:session-2': { content: 'second session draft', contentParts: [] },
  }

  const result = new Function(
    'computed', 'watch', 'ref', 'props', 'emit',
    'sessionID', 'pendingSessionID', 'user', 'draftKey',
    'sending', 'draft', 'contentParts', 'attachmentsPending',
    'readChatDraft', 'writeChatDraft', 'pendingAutoSend', 'pendingPrimedFocus',
    'agentReady', 'sessionInputReady', 'firstSelection', 'pendingQuoteDrafts', 'openSession', 'focusComposer', 'syncThreadCacheUser',
    `${compiled}
    return { applyDraft, sendPrompt, sessionID, draft, contentParts, pendingAutoSend, attachmentsPending }`,
  )(
    computed, watch, ref, props, emit,
    sessionID, pendingSessionID, user,
    (cluster: string, u: string, name: string, sid: string) => `${cluster}:${u}:${name}:${sid || 'new'}`,
    sending, draft, contentParts, attachmentsPending,
    (k: string) => savedDrafts[k] ?? { content: '', contentParts: [] },
    (k: string, v: { content: string; contentParts: Array<{ type: string; text?: string }> }) => { savedDrafts[k] = v },
    pendingAutoSend, pendingPrimedFocus, agentReady, sessionInputReady, firstSelection, pendingQuoteDrafts, openSession, focusComposer, () => {},
  )

  return { ...result, openSession, focusComposer }
}

function mountChatSessionLabelLogic() {
  const sessionSlice = chatSource.match(/const activeSession = computed[\s\S]*?(?=\nconst followStatus)/)?.[0] ?? ''
  expect(sessionSlice).toContain('const chat = shallowRef')
  expect(sessionSlice).toContain('chatVersion.value')

  const compiled = ts.transpileModule(sessionSlice, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText

  const sessions = ref([{ id: 's-1', title: 'Initial title' }])
  const sessionID = ref('s-1')
  const pendingTitles = ref<Record<string, string>>({})
  const emit = vi.fn()
  const sessionLabelFn = (info: { id: string; title?: string }) => info.title || info.id
  const result = new Function(
    'computed', 'ref', 'shallowRef', 'watch', 'props',
    'sessions', 'sessionID', 'sessionLabel', 'sessionDisplayTitle', 'pendingTitles', 'emit', 'emptyChatState', 'pickFresherSession',
    `${compiled}
    return { chat, chatVersion, activeSessionLabel, activeSessionHasServerTitle }`,
  )(
    computed, ref, shallowRef, watch, {},
    sessions, sessionID,
    sessionLabelFn,
    (info: { id: string; title?: string }) => info.title?.trim() || pendingTitles.value[info.id] || sessionLabelFn(info),
    pendingTitles,
    emit,
    () => ({}),
    pickFresherSession,
  )

  return { ...result, sessions, sessionID, pendingTitles, emit }
}

describe('AgentOverlay', () => {
  it('syncs threadID from session-change into fullTarget for Open in Threads', () => {
    const view = mountOverlay()
    expect(view.fullTarget.value.path).toBe('threads/~agent/helper')

    view.onSessionChange({ id: 'thread-42', title: 'Investigate cluster' })
    expect(view.threadID.value).toBe('thread-42')
    expect(view.fullTarget.value.path).toBe('threads/helper/thread-42')

    view.onSessionChange({ id: '', title: 'New chat' })
    expect(view.threadID.value).toBeUndefined()
    expect(view.fullTarget.value.path).toBe('threads/~agent/helper')
  })

  it('auto-selects an agent and binds activeProject when opened over a Project preview', () => {
    const view = mountOverlay('', 'pto-tracker')
    expect(view.activeProject.value).toBe('pto-tracker')
    expect(view.agent.value).toBe('helper')
  })

  it('defaults to a ready preferred agent when no choice is stored and removes the Choose an agent empty state', () => {
    expect(overlayTemplate).not.toContain('Choose an agent')
    expect(overlayTemplate).not.toContain('agents-overlay__empty')

    const ready = { conditions: [{ type: 'Ready', status: 'True' }, { type: 'PermissionsReady', status: 'True' }] }
    const broken = { conditions: [{ type: 'Ready', status: 'False' }, { type: 'ModelUsable', status: 'False', reason: 'NotFound' }] }

    const withReadyWs = mountOverlay('', '', [
      { metadata: { name: 'alpha' }, spec: { displayName: 'Alpha' }, status: ready },
      { metadata: { name: 'assistant' }, spec: { displayName: 'Assistant' }, status: broken },
      { metadata: { name: 'workspace-assistant' }, spec: { displayName: 'Workspace Assistant' }, status: ready },
    ])
    expect(withReadyWs.agent.value).toBe('workspace-assistant')

    const noneReady = mountOverlay('', '', [
      { metadata: { name: 'alpha' }, spec: { displayName: 'Alpha' }, status: broken },
      { metadata: { name: 'assistant' }, spec: { displayName: 'Assistant' }, status: broken },
    ])
    expect(noneReady.agent.value).toBe('assistant')
  })

  it('latches the auto-defaulted agent so a higher-priority agent becoming Ready does not switch mid-chat', async () => {
    const ready = { conditions: [{ type: 'Ready', status: 'True' }, { type: 'PermissionsReady', status: 'True' }] }
    const broken = { conditions: [{ type: 'Ready', status: 'False' }, { type: 'ModelUsable', status: 'False', reason: 'NotFound' }] }

    const view = mountOverlay('', '', [
      { metadata: { name: 'alpha' }, spec: { displayName: 'Alpha' }, status: ready },
      { metadata: { name: 'assistant' }, spec: { displayName: 'Assistant' }, status: broken },
    ])
    expect(view.agent.value).toBe('alpha')

    // Transitioning assistant to Ready mid-conversation keeps alpha latched.
    view.props.store.agents.data = [
      { metadata: { name: 'alpha' }, spec: { displayName: 'Alpha' }, status: ready },
      { metadata: { name: 'assistant' }, spec: { displayName: 'Assistant' }, status: ready },
    ]
    await nextTick()
    expect(view.agent.value).toBe('alpha')

    // Deleting the latched agent fails over to the next available default.
    view.props.store.agents.data = [
      { metadata: { name: 'assistant' }, spec: { displayName: 'Assistant' }, status: ready },
    ]
    await nextTick()
    expect(view.agent.value).toBe('assistant')

    // Explicitly selecting an agent switches immediately.
    view.props.store.agents.data = [
      { metadata: { name: 'alpha' }, spec: { displayName: 'Alpha' }, status: ready },
      { metadata: { name: 'assistant' }, spec: { displayName: 'Assistant' }, status: ready },
    ]
    view.selectAgentChoice('alpha')
    await nextTick()
    expect(view.agent.value).toBe('alpha')

    // Switching cluster resets the latch so the new cluster re-defaults cleanly.
    const clusterView = mountOverlay('', '', [
      { metadata: { name: 'alpha' }, spec: { displayName: 'Alpha' }, status: ready },
      { metadata: { name: 'assistant' }, spec: { displayName: 'Assistant' }, status: broken },
    ])
    expect(clusterView.agent.value).toBe('alpha')
    clusterView.props.api.cluster = 'c-2'
    clusterView.props.store.agents.data = [
      { metadata: { name: 'alpha' }, spec: { displayName: 'Alpha' }, status: ready },
      { metadata: { name: 'assistant' }, spec: { displayName: 'Assistant' }, status: ready },
    ]
    await nextTick()
    expect(clusterView.agent.value).toBe('assistant')
  })

  it('uses distinct icons for opening vs closing the chats drawer', () => {
    expect(overlayTemplate).toContain('<ArrowLeft v-if="chatsOpen"')
    expect(overlayTemplate).toContain('<History v-else')
  })

  it('uses a quiet ActionMenu, promotes Open in Threads to the header, and exposes Rename chat when a thread is active', () => {
    expect(overlayTemplate).toContain('<ActionMenu v-if="menuItems.length" class="agents-overlay__more" label="Chat options" quiet')
    expect(overlayTemplate).toContain('<Maximize2 :size="14"')

    const view = mountOverlay('helper')
    expect(view.menuItems.value.some((i: { id: string }) => i.id === 'rename-chat')).toBe(false)

    view.onSessionChange({ id: 'thread-42', title: 'Investigate cluster' })
    expect(view.menuItems.value.some((i: { id: string }) => i.id === 'rename-chat')).toBe(true)
    view.chatsOpen.value = true
    expect(view.menuItems.value.some((i: { id: string }) => i.id === 'rename-chat')).toBe(false)
    view.chatsOpen.value = false
    view.selectMenu('rename-chat')
    expect(view.chatSpies.startRename).toHaveBeenCalledTimes(1)
  })

  it('switches agent via chromeless picker and differentiates project vs pageContext tooltip', () => {
    const view = mountOverlay('helper')
    expect(view.showContextStrip.value).toBe(false)

    view.agentMenuOpen.value = true
    view.selectAgentChoice('builder')
    expect(view.overlayCtrl.selectAgent).toHaveBeenCalledWith('builder')
    expect(view.agentMenuOpen.value).toBe(false)

    view.overlayCtrl.pageContext = () => ({
      workspace: 'WS',
      addon: 'infrastructure',
      path: '/addons/infrastructure/instances/checkout',
      view: 'instances/checkout',
      resource: { group: 'infrastructure.railgrid.ai', version: 'v1alpha1', resource: 'instances', name: 'checkout' },
    })
    expect(view.livePageContextLabel.value).toBe('instances · checkout')
    expect(view.contextBadgeLabel.value).toBe('instances · checkout')
    expect(view.contextBadgeTitle.value).toBe('Page context sent with your message: instances · checkout')
    expect(view.showContextStrip.value).toBe(true)

    const projView = mountOverlay('helper', 'checkout-app')
    projView.overlayCtrl.pageContext = () => ({
      workspace: 'WS',
      addon: 'agents',
      path: '/addons/agents/projects',
      view: 'projects',
    })
    expect(projView.contextBadgeLabel.value).toBe('checkout-app')
    expect(projView.contextBadgeTitle.value).toBe('Project: checkout-app · Page context: projects')
  })

  it('handles ArrowUp/ArrowDown keyboard navigation including empty/single focus safely', async () => {
    const view = mountOverlay('helper')
    const itemA = { focus: vi.fn(), getAttribute: () => 'true' } as unknown as HTMLButtonElement
    const itemB = { focus: vi.fn(), getAttribute: () => 'false' } as unknown as HTMLButtonElement
    view.agentMenuRef.value = {
      querySelectorAll: () => [itemA, itemB],
    } as unknown as HTMLElement

    const origDoc = (globalThis as { document?: unknown }).document
    ;(globalThis as { document?: unknown }).document = { activeElement: null }
    try {
      const triggerUp = { key: 'ArrowUp', preventDefault: vi.fn(), stopPropagation: vi.fn() } as unknown as KeyboardEvent
      view.onAgentTriggerKeydown(triggerUp)
      expect(view.agentMenuOpen.value).toBe(true)
      await nextTick()
      expect(itemB.focus).toHaveBeenCalledTimes(1)

      const menuUp = { key: 'ArrowUp', preventDefault: vi.fn(), stopPropagation: vi.fn() } as unknown as KeyboardEvent
      view.onAgentMenuKeydown(menuUp)
      expect(itemB.focus).toHaveBeenCalledTimes(2)

      const menuDown = { key: 'ArrowDown', preventDefault: vi.fn(), stopPropagation: vi.fn() } as unknown as KeyboardEvent
      view.onAgentMenuKeydown(menuDown)
      expect(itemA.focus).toHaveBeenCalledTimes(1)

      ;(globalThis as { document?: unknown }).document = { activeElement: itemA }
      view.onAgentMenuKeydown(menuUp)
      expect(itemB.focus).toHaveBeenCalledTimes(3)
    } finally {
      ;(globalThis as { document?: unknown }).document = origDoc
    }
  })

  it('aborts pendingSend/pendingDraft dispatch if agent changes during nextTick', async () => {
    const view = mountOverlay('helper')
    view.overlayCtrl.pendingSend = { id: 1, agent: 'helper', text: 'From home' }
    await Promise.resolve()
    // Switch agent before nextTick resolves inside the async watcher.
    view.overlayCtrl.agent = 'builder'
    await nextTick()
    expect(view.chatSpies.sendPrompt).not.toHaveBeenCalled()

    view.overlayCtrl.pendingDraft = { id: 2, text: 'Draft prompt' }
    await Promise.resolve()
    view.overlayCtrl.agent = 'helper'
    await nextTick()
    expect(view.chatSpies.applyDraft).not.toHaveBeenCalled()
  })

  it('preserves active threadID and appends quote drafts via appendDraftQuotes', async () => {
    const view = mountOverlay('helper')
    view.onSessionChange({ id: 'thread-active', title: 'Doc Review' })
    const quotes = [{ text: 'Quoted paragraph', source: 'Q4 Activation Review' }]
    view.overlayCtrl.pendingDraft = { id: 5, text: '', quotes }
    await Promise.resolve()
    await nextTick()
    expect(view.overlayCtrl.consumeDraft).toHaveBeenCalledWith(5)
    expect(view.threadID.value).toBe('thread-active')
    expect(view.chatSpies.applyDraft).not.toHaveBeenCalled()
    expect(view.chatSpies.appendDraftQuotes).toHaveBeenCalledWith(quotes, '')
  })

  it('closes chatsOpen on Escape inside the overlay without bubbling to panel close, unless from a menu/dialog', () => {
    const view = mountOverlay('helper')
    view.chatsOpen.value = true

    const menuTarget = new view.FakeElement()
    menuTarget.closest = (sel: string) => (sel.includes('[role="menu"]') ? menuTarget : null)
    const menuEvent = {
      defaultPrevented: false,
      target: menuTarget,
      preventDefault: vi.fn(),
      stopPropagation: vi.fn(),
    } as unknown as KeyboardEvent
    view.onOverlayKeydown(menuEvent)
    expect(view.chatsOpen.value).toBe(true)
    expect(menuEvent.preventDefault).not.toHaveBeenCalled()

    const headerEvent = {
      defaultPrevented: false,
      target: new view.FakeElement(),
      preventDefault: vi.fn(),
      stopPropagation: vi.fn(),
    } as unknown as KeyboardEvent
    view.onOverlayKeydown(headerEvent)
    expect(view.chatsOpen.value).toBe(false)
    expect(headerEvent.preventDefault).toHaveBeenCalled()
    expect(headerEvent.stopPropagation).toHaveBeenCalled()
  })

  it('reports active agent/thread/title to the host overlay on mount and session changes', async () => {
    const view = mountOverlay('helper')
    expect(view.overlayCtrl.reportSession).toHaveBeenCalledWith({ agent: 'helper' })

    view.onSessionChange({ id: 'thread-99', title: 'Debug Cluster' })
    await nextTick()
    expect(view.overlayCtrl.reportSession).toHaveBeenLastCalledWith({
      agent: 'helper',
      threadID: 'thread-99',
      title: 'Debug Cluster',
    })

    view.onSessionChange({ id: '', title: '' })
    await nextTick()
    expect(view.overlayCtrl.reportSession).toHaveBeenLastCalledWith({ agent: 'helper' })
  })

  it('keeps all overlay header controls at least 44px tall on coarse pointers', async () => {
    const fsSpec = ['node', 'fs'].join(':')
    const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }
    const styleSource = readFileSync(new URL('../style.css', import.meta.url), 'utf8')
    expect(styleSource).toMatch(/@media\s*\(pointer:\s*coarse\),\s*\(any-pointer:\s*coarse\)\s*\{[\s\S]*\.agents-overlay__icon-btn\s*\{[\s\S]*min-height:\s*44px[\s\S]*\.agents-overlay__new-chat\s*\{[\s\S]*min-height:\s*44px[\s\S]*\.agents-overlay__agent-trigger\s*\{[\s\S]*min-height:\s*44px/)
  })

  it('renders ThreadsZeroAgentsState when 0 agents exist and bootstraps Workspace Assistant on first message', async () => {
    expect(overlayTemplate).toContain('<ThreadsZeroAgentsState')
    expect(overlayTemplate).toContain(':readiness="readiness"')
    expect(overlayTemplate).toContain('@not-ready="rearmReadiness"')
    const view = mountOverlay('', '', [])
    view.overlayCtrl.pendingDraft = { id: 9, text: 'Stale page draft' }
    await view.sendFromZeroAgents('Explain this workspace')
    expect(view.bootstrapMock).toHaveBeenCalledTimes(1)
    expect(view.overlayCtrl.consumeDraft).toHaveBeenCalledWith(9)
    expect(view.overlayCtrl.selectAgent).toHaveBeenCalledWith('workspace-assistant')
    await nextTick()
    expect(view.chatSpies.applyDraft).not.toHaveBeenCalled()
    expect(view.chatSpies.sendPrompt).toHaveBeenCalledWith('Explain this workspace')
  })

  it('restores the last active chat for this workspace, person and agent after a reload', async () => {
    const memory = new Map<string, string>()
    const first = mountOverlay('helper', '', undefined, memory)
    expect(first.threadID.value).toBeUndefined()
    first.onSessionChange({ id: 'thread-running', title: 'Long task' })
    // A new chat's initial '' report must not erase the remembered chat.
    first.onSessionChange({ id: '', title: 'New chat' })
    expect(memory.get('c-1|u-1|helper')).toBe('thread-running')

    // "Reload": a fresh overlay reopens straight into that chat, so AgentChat
    // follows it (running or finished) instead of opening a blank draft.
    const reloaded = mountOverlay('helper', '', undefined, memory)
    expect(reloaded.threadID.value).toBe('thread-running')
    expect(reloaded.fullTarget.value.path).toBe('threads/helper/thread-running')

    // Another agent keeps its own memory.
    reloaded.overlayCtrl.agent = 'builder'
    await nextTick()
    expect(reloaded.threadID.value).toBeUndefined()
    reloaded.overlayCtrl.agent = 'helper'
    await nextTick()
    expect(reloaded.threadID.value).toBe('thread-running')

    // New chat forgets it, so a reload then opens the new chat.
    reloaded.startNewChat()
    expect(reloaded.chatSpies.startNewChat).toHaveBeenCalled()
    expect(memory.has('c-1|u-1|helper')).toBe(false)
    expect(mountOverlay('helper', '', undefined, memory).threadID.value).toBeUndefined()
  })

  it('does not restore inside a project overlay, which finds its project chat instead', () => {
    const memory = new Map([['c-1|u-1|helper', 'thread-old']])
    expect(mountOverlay('helper', 'pto-tracker', undefined, memory).threadID.value).toBeUndefined()
    const view = mountOverlay('helper', '', undefined, memory)
    expect(view.threadID.value).toBe('thread-old')
  })

  it('falls back to a new chat when the remembered chat is gone or not visible', () => {
    const memory = new Map([['c-1|u-1|helper', 'thread-gone']])
    const view = mountOverlay('helper', '', undefined, memory)
    expect(view.threadID.value).toBe('thread-gone')
    view.onSessionUnavailable('thread-gone')
    expect(view.threadID.value).toBeUndefined()
    expect(memory.has('c-1|u-1|helper')).toBe(false)
    expect(overlayTemplate).toContain('@session-unavailable="onSessionUnavailable"')
  })

  it('restores remembered thread when ctx.user or api.cluster populates after mount without clobbering active chats', async () => {
    const memory = new Map([['c-1|u-1|helper', 'thread-late']])
    const view = mountOverlay('helper', '', undefined, memory, { user: null, cluster: '' })
    expect(view.threadID.value).toBeUndefined()

    view.props.api.cluster = 'c-1'
    view.props.ctx.user = { id: 'u-1', email: 'a@example.com' }
    await nextTick()
    expect(view.threadID.value).toBe('thread-late')

    // Does not overwrite an already-active or busy chat when identity updates later.
    const active = mountOverlay('helper', '', undefined, memory, { user: null, cluster: 'c-1' })
    active.onSessionChange({ id: 'thread-current', title: 'Current' })
    active.chatVisibilityState.value.persisted = true
    active.props.ctx.user = { id: 'u-1', email: 'a@example.com' }
    await nextTick()
    expect(active.threadID.value).toBe('thread-current')
  })
})

describe('AgentChat overlay handoff guards', () => {
  it('mints a fresh draft session id for New chat after switching back to an older chat', async () => {
    // Repro: chat A sent, New chat + send (chat B), switch to A, New chat.
    // The draft id used to stay B's already-created id -> create-session 409.
    const watcherSlice = chatSource.match(/\/\/ A new chat after a sent one gets a fresh session id[^\n]*\n(watch\(sessionID, \(current, previous\) => \{[\s\S]*?\n\}\))/)?.[1] ?? ''
    expect(watcherSlice).toContain('pendingSessionID.value = newSessionID()')
    const spentSlice = chatSource.match(/\/\/ The draft's id is spent: the next new chat mints its own\.\n\s*(if \(pendingSessionID\.value === scope[^\n]*)/)?.[1] ?? ''
    expect(spentSlice).toContain('pendingSessionID.value = newSessionID()')
    const compiled = ts.transpileModule(`${watcherSlice}\nreturn function spend(scope, created) { ${spentSlice} }`, {
      compilerOptions: { target: ts.ScriptTarget.ES2020 },
    }).outputText
    let n = 0
    const newSessionID = () => `draft-${++n}`
    const sessionID = ref('')
    const pendingSessionID = ref(newSessionID())
    const sessions = ref<Array<{ id: string }>>([])
    const modelSaveError = ref('')
    const lastModelSaveAction = ref(null)
    const spend = new Function('watch', 'sessionID', 'pendingSessionID', 'sessions', 'newSessionID', 'modelSaveError', 'lastModelSaveAction', compiled)(
      watch, sessionID, pendingSessionID, sessions, newSessionID, modelSaveError, lastModelSaveAction,
    ) as (scope: string, created: { id: string }) => void
    const send = async () => {
      const scope = pendingSessionID.value
      const created = { id: scope }
      spend(scope, created)
      sessions.value = [created, ...sessions.value]
      sessionID.value = created.id
      await nextTick()
      return created.id
    }
    const a = await send()
    sessionID.value = ''
    await nextTick()
    const b = await send()
    expect(b).not.toBe(a)
    sessionID.value = a // switch to chat A from the list
    await nextTick()
    sessionID.value = '' // New chat
    await nextTick()
    expect([a, b]).not.toContain(pendingSessionID.value)
    const c = await send()
    expect([a, b]).not.toContain(c)

    // Belt and braces: a draft id that names a known session is replaced.
    pendingSessionID.value = a
    sessionID.value = b
    await nextTick()
    sessionID.value = ''
    await nextTick()
    expect(pendingSessionID.value).not.toBe(a)
  })

  it('waits for an in-flight project-thread lookup before appending quote drafts so chips land in the resolved session', async () => {
    let resolveSessions!: (page: { items: Array<{ id: string; title?: string; settings?: Record<string, unknown> }> }) => void
    const deferred = new Promise<{ items: Array<{ id: string; title?: string; settings?: Record<string, unknown> }> }>(resolve => {
      resolveSessions = resolve
    })
    const view = mountOverlay('helper', 'pto-tracker')
    view.props.api.sessions = vi.fn(() => deferred)
    // Switch agent to restart the project lookup against the deferred sessions call.
    view.overlayCtrl.agent = 'builder'
    await nextTick()

    view.overlayCtrl.pendingDraft = {
      id: 9,
      text: '',
      quotes: [{ text: 'Metric rose 12%', label: 'Sheet1!A1:B2', source: 'Revenue' }],
    }
    await nextTick()
    await Promise.resolve()

    // While the project-thread lookup is still pending, appendDraftQuotes must not fire into a blank draft.
    expect(view.threadID.value).toBeUndefined()
    expect(view.chatSpies.appendDraftQuotes).not.toHaveBeenCalled()

    resolveSessions({ items: [{ id: 'proj-thread-7', title: 'PTO Tracker Thread', settings: { project: 'pto-tracker' } }] })
    await deferred
    await Promise.resolve()
    await nextTick()
    await nextTick()

    expect(view.threadID.value).toBe('proj-thread-7')
    expect(view.chatSpies.appendDraftQuotes).toHaveBeenCalledTimes(1)
    expect(view.chatSpies.appendDraftQuotes).toHaveBeenCalledWith(
      [{ text: 'Metric rose 12%', label: 'Sheet1!A1:B2', source: 'Revenue' }],
      '',
    )
  })

  it('reloads the chat list whenever the overlay drawer opens and reports unavailable chats', () => {
    expect(chatSource).toContain('watch(() => Boolean(props.compact && props.chatsOpen), open => {')
    expect(chatSource).toContain("if (isNotFound(error) || isForbidden(error)) emit('session-unavailable', id)")
  })
  it('preserves sendPrompt and applyDraft text when resetting from an active session and does not arm the skip flag when already on a new chat', async () => {
    const chat = mountChatDraftLogic()

    // Switching away from session-1 must not let currentDraftKey clobber sendPrompt text.
    chat.sendPrompt('Deploy my app')
    await nextTick()
    expect(chat.sessionID.value).toBe('')
    expect(chat.draft.value).toBe('Deploy my app')
    expect(chat.contentParts.value).toEqual([{ type: 'text', text: 'Deploy my app' }])
    expect(chat.pendingAutoSend.value).toBe(true)
    expect(chat.attachmentsPending.value).toBe(false)

    // Already on sessionID === '': applyDraft must NOT arm skipNextDraftKeyLoad for later switches.
    chat.applyDraft('Inspect logs')
    await nextTick()
    expect(chat.draft.value).toBe('Inspect logs')
    expect(chat.pendingAutoSend.value).toBe(false)

    chat.sessionID.value = 'session-2'
    await nextTick()
    expect(chat.draft.value).toBe('second session draft')
  })

  it('initializes chat before immediate session-change watch and configures overlay conversation rail cleanly', async () => {
    const labelState = mountChatSessionLabelLogic()
    expect(labelState.emit).toHaveBeenCalledWith('session-change', { id: 's-1', title: 'Initial title', provisional: false })

    labelState.chat.value = { session: { id: 's-1', title: 'Renamed live' } }
    labelState.chatVersion.value += 1
    expect(labelState.activeSessionLabel.value).toBe('Renamed live')

    labelState.sessions.value = [{ id: 's-2', title: '' }]
    labelState.pendingTitles.value = { 's-2': 'Local first-line preview' }
    labelState.chat.value = null
    labelState.sessionID.value = 's-2'
    await nextTick()
    expect(labelState.emit).toHaveBeenLastCalledWith('session-change', {
      id: 's-2',
      title: 'Local first-line preview',
      provisional: true,
    })

    expect(chatSource).toContain(":storage-scope=\"compact ? '' : sessionRailScope\"")
    expect(chatSource).toContain('if (isCompact && open && rail) rail.open?.()')
    expect(chatSource).toContain('@select="id => selectConversation(id)"')
    expect(chatSource).toContain("threadID: id || undefined")
  })
})
