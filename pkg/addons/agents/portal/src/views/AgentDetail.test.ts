import ts from 'typescript'
import { reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import detailSource from './AgentDetail.vue?raw'

const routeSyncSlice = detailSource.match(
  /const resolvedInitialThreadID =[\s\S]*?(?=\nconst activeProjectName =)/,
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
    const sessionProjectName = ref('')
    const projectRefreshTick = ref(0)
    const workspaceOpen = ref(true)
    const workbenchExplicitlyOpened = ref(true)
    const navigate = vi.fn()
    const chatView = ref({ startNewChat: vi.fn(), setSessionProject: vi.fn(async () => {}) })
    const resolveProjectEntryThread = vi.fn(async () => {})

    const state = new Function(
      'ref', 'watch', 'props', 'activeSessionID', 'pendingProject',
      'sessionProjectName', 'projectRefreshTick',
      'workspaceOpen', 'workbenchExplicitlyOpened',
      'navigate', 'chatView', 'resolveProjectEntryThread',
      `${compiled}
      return { resolvedInitialThreadID, closeWorkbench }`,
    )(
      ref, watch, props, activeSessionID, pendingProject,
      sessionProjectName, projectRefreshTick,
      workspaceOpen, workbenchExplicitlyOpened,
      navigate, chatView, resolveProjectEntryThread,
    )

    expect(state.resolvedInitialThreadID.value).toBe('chat-123')

    // Expanding/switching to Config drops threadId from the route, which must NOT clear the active thread.
    props.tab = 'config'
    props.threadId = undefined
    await Promise.resolve()
    expect(state.resolvedInitialThreadID.value).toBe('chat-123')

    // Closing the workbench navigates back to chat WITH the active threadID.
    state.closeWorkbench()
    expect(navigate).toHaveBeenCalledWith({
      kind: 'agent',
      name: 'workspace-assistant',
      tab: 'chat',
      threadID: 'chat-123',
    })

    // Explicitly returning to chat with no threadId clears resolvedInitialThreadID (+ New thread).
    props.tab = 'chat'
    props.threadId = undefined
    await Promise.resolve()
    expect(state.resolvedInitialThreadID.value).toBeUndefined()
  })
})
