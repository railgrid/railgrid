import ts from 'typescript'
import { describe, expect, it, vi } from 'vitest'
import chatMessageSource from './ChatMessage.vue?raw'
import agentChatSource from './AgentChat.vue?raw'
import threadsWorkspaceSource from './ThreadsWorkspace.vue?raw'
import agentDetailSource from './AgentDetail.vue?raw'
import edgeCodePaneSource from './EdgeWorkspaceCodePane.vue?raw'
import projectCodePaneSource from './projects/ProjectCodePane.vue?raw'

const onBodyClickSlice = chatMessageSource.match(
  /function onBodyClick[\s\S]*?(?=\n\/\/ An interrupted turn)/,
)?.[0] ?? ''
const compiledClick = ts.transpileModule(onBodyClickSlice, {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

describe('ChatMessage file-link click handling and workbench wiring', () => {
  it('emits open-file with folderId and line range when clicking a verified file link', () => {
    expect(onBodyClickSlice).toBeTruthy()
    expect(chatMessageSource).toContain('fileLinks?: FileLinkIndex')
    expect(chatMessageSource).toContain('canOpenFile?: boolean')
    expect(chatMessageSource).toContain("'open-file': [target: FileLinkTarget]")
    expect(chatMessageSource).toContain('stripFileLinks(stripResourceCitations(content))')

    const emit = vi.fn()
    const props = { canOpenFile: true }
    const FakeEl = class {}
    const { onBodyClick } = new Function(
      'props', 'emit', 'citedResources', 'commentaryRendered', 'openCitation', 'Element',
      `${compiledClick}
      return { onBodyClick }`,
    )(
      props,
      emit,
      { value: [] },
      { value: { refs: [] } },
      vi.fn(),
      FakeEl,
    )

    const fakeLink = {
      dataset: {
        railgridFile: 'portal/src/agentkit/LocalProjectModal.vue',
        railgridFileFolder: 'railgrid',
        railgridFileLine: '440',
        railgridFileEndLine: '446',
      },
    }
    const target = Object.assign(new FakeEl(), {
      closest: (sel: string) => sel === 'a[data-railgrid-file]' ? fakeLink : null,
    })

    let prevented = false
    onBodyClick({ target, preventDefault: () => { prevented = true } })

    expect(prevented).toBe(true)
    expect(emit).toHaveBeenCalledWith('open-file', {
      path: 'portal/src/agentkit/LocalProjectModal.vue',
      folderId: 'railgrid',
      startLine: 440,
      endLine: 446,
    })

    // Ensure non-openable mode still prevents default navigation.
    emit.mockClear()
    const disabledRun = new Function(
      'props', 'emit', 'citedResources', 'commentaryRendered', 'openCitation', 'Element',
      `${compiledClick}
      return { onBodyClick }`,
    )({ canOpenFile: false }, emit, { value: [] }, { value: { refs: [] } }, vi.fn(), FakeEl)
    let disabledPrevented = false
    disabledRun.onBodyClick({ target, preventDefault: () => { disabledPrevented = true } })
    expect(disabledPrevented).toBe(true)
    expect(emit).not.toHaveBeenCalled()
  })

  it('wires open-file and open-request across AgentChat, ThreadsWorkspace, AgentDetail, and both code panes', () => {
    expect(agentChatSource).toContain('useWorkspaceFileLinks')
    expect(agentChatSource).toContain(':file-links="fileLinkIndex"')
    expect(agentChatSource).toContain(':can-open-file="canOpenFileInWorkbench"')
    expect(agentChatSource).toContain("@open-file=\"emit('open-file', $event)\"")

    expect(threadsWorkspaceSource).toContain('function openFileInWorkbench')
    expect(threadsWorkspaceSource).toContain(':can-open-file-in-workbench="true"')
    expect(threadsWorkspaceSource).toContain('@open-file="openFileInWorkbench"')
    expect(threadsWorkspaceSource).toContain(':open-request="codeFileOpenRequest"')

    expect(agentDetailSource).toContain('function openFileInWorkbench')
    expect(agentDetailSource).toContain(':can-open-file-in-workbench="true"')
    expect(agentDetailSource).toContain('@open-file="openFileInWorkbench"')
    expect(agentDetailSource).toContain(':open-request="codeFileOpenRequest"')

    expect(projectCodePaneSource).toContain('openRequest?: CodeFileOpenRequest | null')
    expect(projectCodePaneSource).toContain(":class=\"{ 'is-highlighted': isLineHighlighted(idx + 1) }\"")
    expect(projectCodePaneSource).toContain(':data-line="idx + 1"')

    expect(edgeCodePaneSource).toContain('openRequest?: CodeFileOpenRequest | null')
    expect(edgeCodePaneSource).toContain("sidebarMode.value = 'files'")
    expect(edgeCodePaneSource).toContain(":class=\"{ 'is-highlighted': isLineHighlighted(idx + 1) }\"")
    expect(edgeCodePaneSource).toContain(':data-line="idx + 1"')
  })
})
