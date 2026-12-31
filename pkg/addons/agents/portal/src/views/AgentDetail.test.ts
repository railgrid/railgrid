import ts from 'typescript'
import { reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import detailSource from './AgentDetail.vue?raw'

const routeSyncSlice = detailSource.match(
  /const resolvedInitialThreadID =[\s\S]*?(?=\nconst activeHomeProject =)/,
)?.[0] ?? ''
const watchSlice = detailSource.match(
  /watch\(\[\(\) => props\.initialProject, \(\) => props\.newInProject, \(\) => props\.threadId, \(\) => props\.tab\][\s\S]*?\}, \{ immediate: true \}\)/,
)?.[0] ?? ''
const closeSlice = detailSource.match(
  /function closeWorkbench\(\): void \{[\s\S]*?\n\}/,
)?.[0] ?? ''

const compiled = ts.transpileModule(
  `${routeSyncSlice}\n${watchSlice}\n${closeSlice}`,
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

describe('AgentDetail thread preservation across workbench tab switches', () => {
  it('keeps the active thread when switching to a workbench tab and when closing the workbench', async () => {
    const props = reactive({
      name: 'workspace-assistant',
      tab: 'chat' as string,
      threadId: 'chat-123' as string | undefined,
      initialProject: undefined as string | undefined,
      newInProject: undefined as string | undefined,
    })
    const activeSessionID = ref('chat-123')
    const pendingProject = ref('')
    const anchoredProjectName = ref('')
    const sessionProjectName = ref('')
    const sessionProjects = ref<string[]>([])
    const projectRefreshTick = ref(0)
    const workspaceOpen = ref(true)
    const workbenchExplicitlyOpened = ref(true)
    const navigate = vi.fn()
    const chatView = ref({ startNewChat: vi.fn(), setSessionProject: vi.fn(async () => {}) })
    const resolveProjectEntryThread = vi.fn(async () => {})

    const state = new Function(
      'ref', 'watch', 'props', 'activeSessionID', 'pendingProject',
      'anchoredProjectName', 'sessionProjectName', 'sessionProjects', 'projectRefreshTick',
      'workspaceOpen', 'workbenchExplicitlyOpened',
      'navigate', 'chatView', 'resolveProjectEntryThread',
      `${compiled}
      return { resolvedInitialThreadID, closeWorkbench }`,
    )(
      ref, watch, props, activeSessionID, pendingProject,
      anchoredProjectName, sessionProjectName, sessionProjects, projectRefreshTick,
      workspaceOpen, workbenchExplicitlyOpened,
      navigate, chatView, resolveProjectEntryThread,
    )

    expect(state.resolvedInitialThreadID.value).toBe('chat-123')
    expect(detailSource).toContain(':can-open-project-in-workbench="true"')
    expect(detailSource).toContain('@open-project="openProjectInWorkbench"')

    // Expanding/switching to Config drops threadId from the route, which must NOT clear the active thread or project anchor.
    anchoredProjectName.value = 'chicago-weather-hub'
    sessionProjectName.value = 'chicago-weather'
    sessionProjects.value = ['chicago-weather', 'chicago-weather-hub']
    props.tab = 'config'
    props.threadId = undefined
    await Promise.resolve()
    expect(state.resolvedInitialThreadID.value).toBe('chat-123')
    expect(anchoredProjectName.value).toBe('chicago-weather-hub')
    expect(sessionProjectName.value).toBe('chicago-weather')
    expect(sessionProjects.value).toEqual(['chicago-weather', 'chicago-weather-hub'])

    // Closing the workbench navigates back to chat WITH the active threadID and keeps the project anchor.
    state.closeWorkbench()
    expect(navigate).toHaveBeenCalledWith({
      kind: 'agent',
      name: 'workspace-assistant',
      tab: 'chat',
      threadID: 'chat-123',
    })
    props.tab = 'chat'
    props.threadId = 'chat-123'
    await Promise.resolve()
    expect(anchoredProjectName.value).toBe('chicago-weather-hub')

    // Explicitly returning to chat with no threadId clears resolvedInitialThreadID (+ New thread).
    props.tab = 'chat'
    props.threadId = undefined
    await Promise.resolve()
    expect(state.resolvedInitialThreadID.value).toBeUndefined()

    // Switching to another thread clears any previous thread's anchored project and pendingProject.
    expect(detailSource).toContain("!activeSessionID.value ? pendingProject.value : ''")
    pendingProject.value = 'proj-a'
    props.threadId = 'chat-456'
    await Promise.resolve()
    expect(pendingProject.value).toBe('')
    anchoredProjectName.value = 'chicago-weather-hub'
    props.threadId = 'chat-789'
    await Promise.resolve()
    expect(anchoredProjectName.value).toBe('')
  })
})
