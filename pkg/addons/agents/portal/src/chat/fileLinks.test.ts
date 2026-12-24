import { effectScope, nextTick, reactive, ref } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const sanitizerHooks = vi.hoisted(() => [] as Array<(node: unknown) => void>)
vi.mock('dompurify', () => ({
  default: {
    addHook: (_name: string, fn: (node: unknown) => void) => {
      sanitizerHooks.push(fn)
    },
    sanitize: (html: string) => html,
  },
}))

const listProjectFilesMock = vi.fn()
vi.mock('../projectsApi', () => ({
  listProjectFiles: (...args: unknown[]) => listProjectFilesMock(...args),
}))

import {
  buildDisambiguatedDisplayNames,
  createFileLinkElement,
  extractFileReferenceCandidates,
  fileIconDescriptor,
  parseFileReference,
  stripFileLinks,
  stripForgedFileLinkAttributes,
  type FileLinkIndex,
} from '@portal/agentkit/fileLinks'
import { renderAssistantReply } from '@portal/agentkit/markdown'
import { useWorkspaceFileLinks } from './useWorkspaceFileLinks'
import type { ApiClient } from '../api'
import type { ChatMessage } from '../types'

function assistantMsg(id: string, content: string, extra: Partial<ChatMessage> = {}): ChatMessage {
  return {
    id,
    role: 'assistant',
    content,
    streaming: false,
    tools: [],
    createdAt: '2026-12-24T00:00:00Z',
    ...extra,
  }
}

describe('fileLinks parsing & markdown rewriting', () => {
  it('rewrites file:// links cleanly and strips forged attributes via DOMPurify hook', () => {
    const fileIndex: FileLinkIndex = {
      resolve(raw) {
        if (raw === '/repo/portal/src/App.vue') {
          return { path: 'portal/src/App.vue', folderId: 'railgrid', hostPath: '/repo/portal/src/App.vue' }
        }
        return null
      },
    }

    const withResolved = renderAssistantReply(
      'See [App.vue](file:///repo/portal/src/App.vue#L10-L20), [spoof](#railgrid-file=0), and [Missing](file:///repo/nope.vue).',
      undefined,
      undefined,
      fileIndex,
    )
    expect(withResolved.html).toMatch(/href="#railgrid-file=[a-z0-9]+-0"/)
    expect(withResolved.html).not.toContain('href="#railgrid-file=0"')
    expect(withResolved.html).toContain('href="#railgrid-file=unresolved"')
    expect(withResolved.html).not.toContain('file:///repo/nope.vue')

    // Ensure DOMPurify hook strips forged file-link attributes and data-k-tip.
    expect(sanitizerHooks.length).toBeGreaterThan(0)
    const attrs = new Map<string, string>([
      ['data-railgrid-file', 'etc/passwd'],
      ['data-railgrid-file-folder', 'host'],
      ['data-railgrid-file-line', '1'],
      ['data-railgrid-file-end-line', '5'],
      ['data-k-tip', 'spoofed'],
    ])
    const classes = new Set(['k-ai-file-link'])
    const fakeEl = {
      hasAttribute: (k: string) => attrs.has(k),
      removeAttribute: (k: string) => attrs.delete(k),
      classList: { remove: (c: string) => classes.delete(c) },
    } as unknown as Element
    stripForgedFileLinkAttributes(fakeEl)
    expect(attrs.size).toBe(0)
    expect(classes.size).toBe(0)
  })

  it('degrades explicit file:// links to unresolved sentinel even without a workspace index', () => {
    const rendered = renderAssistantReply('Check [foo](file:///tmp/foo.ts#L5).')
    expect(rendered.html).toContain('href="#railgrid-file=unresolved"')
    expect(rendered.html).not.toContain('file:///tmp/foo.ts')
  })

  it('builds inline link elements with icon, basename, line suffix, and full-path tooltip', () => {
    const makeEl = (tag: string) => {
      const attrs = new Map<string, string>()
      const children: unknown[] = []
      return {
        tagName: tag.toUpperCase(),
        className: '',
        href: '',
        textContent: '',
        children,
        attrs,
        setAttribute(k: string, v: string) { attrs.set(k, v) },
        getAttribute(k: string) { return attrs.get(k) ?? null },
        appendChild(child: unknown) { children.push(child) },
      }
    }
    const fakeDoc = {
      createElement: makeEl,
      createElementNS: (_ns: string, tag: string) => makeEl(tag),
    } as unknown as Document

    const link = createFileLinkElement(
      fakeDoc,
      { path: 'portal/src/agentkit/LocalProjectModal.vue', folderId: 'railgrid', hostPath: '/repos/railgrid/portal/src/agentkit/LocalProjectModal.vue' },
      { labelText: 'portal/src/agentkit/LocalProjectModal.vue', displayName: 'LocalProjectModal.vue', startLine: 440, endLine: 446 },
    ) as unknown as ReturnType<typeof makeEl>

    expect(link.className).toBe('k-ai-file-link')
    expect(link.getAttribute('data-railgrid-file')).toBe('portal/src/agentkit/LocalProjectModal.vue')
    expect(link.getAttribute('data-railgrid-file-folder')).toBe('railgrid')
    expect(link.getAttribute('data-railgrid-file-line')).toBe('440')
    expect(link.getAttribute('data-railgrid-file-end-line')).toBe('446')
    expect(link.getAttribute('data-k-tip')).toBe('/repos/railgrid/portal/src/agentkit/LocalProjectModal.vue:440-446')
    expect((link.children[0] as ReturnType<typeof makeEl>).className).toBe('k-ai-file-link__icon is-vue')
    expect((link.children[1] as ReturnType<typeof makeEl>).textContent).toBe('LocalProjectModal.vue')
    expect((link.children[2] as ReturnType<typeof makeEl>).textContent).toBe(':440-446')
  })

  it('extracts candidates, strips file:// links, and disambiguates basenames', () => {
    expect(parseFileReference('src/a.ts:12-20')).toEqual({ rawPath: 'src/a.ts', startLine: 12, endLine: 20, isFileURL: false })
    expect(extractFileReferenceCandidates('See `src/a.ts:10` and `Tiltfile`.\n```\nignored/b.ts\n```')).toEqual(['src/a.ts', 'Tiltfile'])
    expect(stripFileLinks('Open [A](file:///repo/a.ts#L1)')).toBe('Open A')
    expect(fileIconDescriptor('main.go').tone).toBe('go')
    const names = buildDisambiguatedDisplayNames([
      { path: 'a/index.ts' },
      { path: 'b/index.ts' },
      { path: 'src/Unique.vue' },
    ])
    expect(names.get('\0a/index.ts')).toBe('a/index.ts')
    expect(names.get('\0b/index.ts')).toBe('b/index.ts')
    expect(names.get('\0src/Unique.vue')).toBe('Unique.vue')
  })

  it('omits :line suffix for custom prose link labels and rewrites reference-style links', () => {
    const makeEl = (tag: string) => {
      const attrs = new Map<string, string>()
      const children: unknown[] = []
      return {
        tagName: tag.toUpperCase(),
        className: '',
        href: '',
        textContent: '',
        children,
        attrs,
        setAttribute(k: string, v: string) { attrs.set(k, v) },
        getAttribute(k: string) { return attrs.get(k) ?? null },
        appendChild(child: unknown) { children.push(child) },
      }
    }
    const fakeDoc = {
      createElement: makeEl,
      createElementNS: (_ns: string, tag: string) => makeEl(tag),
    } as unknown as Document

    const link = createFileLinkElement(
      fakeDoc,
      { path: 'portal/src/App.vue', folderId: 'railgrid' },
      { labelText: 'lines 10-20 of the app shell', displayName: 'App.vue', startLine: 10, endLine: 20 },
    ) as unknown as ReturnType<typeof makeEl>
    expect(link.children.length).toBe(2)
    expect((link.children[1] as ReturnType<typeof makeEl>).textContent).toBe('lines 10-20 of the app shell')
    expect(link.getAttribute('data-k-tip')).toBe('railgrid/portal/src/App.vue:10-20')

    const refRendered = renderAssistantReply(
      'See [App.vue][appref].\n\n[appref]: portal/src/App.vue#L10',
      undefined,
      undefined,
      { resolve: p => (p === 'portal/src/App.vue' ? { path: p } : null) },
    )
    expect(refRendered.html).toMatch(/href="#railgrid-file=[a-z0-9]+-0"/)
  })
})

describe('useWorkspaceFileLinks', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    listProjectFilesMock.mockReset()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('resolves Cloud Project sandbox files by exact path, stripped prefix, and unique basename', async () => {
    listProjectFilesMock.mockResolvedValue({
      files: [
        { path: 'src/App.vue', dir: false },
        { path: 'src/components/Button.vue', dir: false },
        { path: 'src/a/index.ts', dir: false },
        { path: 'src/b/index.ts', dir: false },
        { path: 'src/docs', dir: true },
      ],
    })
    const api = { cluster: 'c1', ctx: {} } as unknown as ApiClient
    const state = reactive({ activeProject: 'demo', refreshToken: 0 })
    const scope = effectScope()
    const { fileLinkIndex } = scope.run(() =>
      useWorkspaceFileLinks({
        api: () => api,
        agent: () => 'builder',
        sessionID: () => 's1',
        activeProject: () => state.activeProject,
        hasEdgeWorkspace: () => false,
        messages: () => [],
        refreshToken: () => state.refreshToken,
      }),
    )!

    await Promise.resolve()
    await nextTick()

    expect(listProjectFilesMock).toHaveBeenCalledTimes(1)
    expect(fileLinkIndex.value?.resolve('src/App.vue')).toEqual({ path: 'src/App.vue' })
    expect(fileLinkIndex.value?.resolve('/workspace/src/App.vue')).toEqual({ path: 'src/App.vue' })
    expect(fileLinkIndex.value?.resolve('Button.vue')).toEqual({ path: 'src/components/Button.vue' })
    expect(fileLinkIndex.value?.resolve('index.ts')).toBeNull()
    expect(fileLinkIndex.value?.resolve('missing.vue')).toBeNull()
    scope.stop()
  })

  it('resolves Edge workspace files via git status + debounced batched files/resolve + tool paths', async () => {
    const gitStatus = vi.fn().mockResolvedValue({
      workspaceKey: 'ws-1',
      mode: 'worktree',
      primaryFolderId: 'railgrid',
      folders: [
        {
          folderId: 'railgrid',
          path: '/repos/railgrid',
          mode: 'worktree',
          clean: false,
          files: [{ path: 'portal/src/Changed.vue', status: 'M' }, { path: 'portal/src/Deleted.vue', status: 'D' }],
        },
      ],
    })
    const resolveFiles = vi.fn().mockResolvedValue({
      matches: [
        { input: 'portal/src/Untouched.vue', folderId: 'railgrid', path: 'portal/src/Untouched.vue', hostPath: '/repos/railgrid/portal/src/Untouched.vue' },
      ],
    })
    const api = {
      cluster: 'c1',
      ctx: {},
      sessionWorkspaceGitStatus: gitStatus,
      sessionWorkspaceFilesResolve: resolveFiles,
    } as unknown as ApiClient
    const messages = ref<ChatMessage[]>([
      assistantMsg('m1', 'Updated `portal/src/Changed.vue`, `portal/src/Untouched.vue`, and `missing.vue`.', {
        progress: {
          status: 'completed',
          trace: [
            {
              kind: 'tool',
              id: 't1',
              tool: {
                id: 't1',
                name: 'read_file',
                pending: false,
                args: JSON.stringify({ path: 'portal/src/Untouched.vue' }),
              },
            },
          ],
        },
      }),
    ])
    const scope = effectScope()
    const { fileLinkIndex } = scope.run(() =>
      useWorkspaceFileLinks({
        api: () => api,
        agent: () => 'codex',
        sessionID: () => 's-edge',
        activeProject: () => '',
        hasEdgeWorkspace: () => true,
        messages: () => messages.value,
        refreshToken: () => 0,
      }),
    )!

    await Promise.resolve()
    await vi.advanceTimersByTimeAsync(200)
    await nextTick()

    expect(gitStatus).toHaveBeenCalledWith('codex', 's-edge')
    expect(resolveFiles).toHaveBeenCalledTimes(1)
    expect(resolveFiles).toHaveBeenCalledWith('codex', 's-edge', [
      'portal/src/Changed.vue',
      'portal/src/Untouched.vue',
      'missing.vue',
    ])
    expect(fileLinkIndex.value?.resolve('portal/src/Changed.vue')?.folderId).toBe('railgrid')
    expect(fileLinkIndex.value?.resolve('portal/src/Deleted.vue')).toBeNull()
    expect(fileLinkIndex.value?.resolve('portal/src/Untouched.vue')).toEqual({
      path: 'portal/src/Untouched.vue',
      folderId: 'railgrid',
      hostPath: '/repos/railgrid/portal/src/Untouched.vue',
    })
    expect(fileLinkIndex.value?.resolve('Untouched.vue')?.path).toBe('portal/src/Untouched.vue')
    expect(fileLinkIndex.value?.resolve('missing.vue')).toBeNull()
    scope.stop()
  })

  it('re-validates stale positive cache entries on refreshToken bump and matches canonical cross-form paths', async () => {
    const gitStatus = vi.fn().mockResolvedValue({
      workspaceKey: 'ws-1',
      mode: 'worktree',
      primaryFolderId: 'railgrid',
      folders: [{ folderId: 'railgrid', path: '/repos/railgrid', mode: 'worktree', clean: true, files: [] }],
    })
    const resolveFiles = vi.fn()
      .mockResolvedValueOnce({
        matches: [
          { input: '/repos/railgrid/portal/src/Keep.vue', folderId: 'railgrid', path: 'portal/src/Keep.vue', hostPath: '/repos/railgrid/portal/src/Keep.vue' },
          { input: 'portal/src/Removed.vue', folderId: 'railgrid', path: 'portal/src/Removed.vue', hostPath: '/repos/railgrid/portal/src/Removed.vue' },
        ],
      })
      .mockResolvedValueOnce({
        matches: [
          { input: '/repos/railgrid/portal/src/Keep.vue', folderId: 'railgrid', path: 'portal/src/Keep.vue', hostPath: '/repos/railgrid/portal/src/Keep.vue' },
        ],
      })
    const api = {
      cluster: 'c1',
      ctx: {},
      sessionWorkspaceGitStatus: gitStatus,
      sessionWorkspaceFilesResolve: resolveFiles,
    } as unknown as ApiClient
    const refreshToken = ref(0)
    const messages = ref<ChatMessage[]>([
      assistantMsg('m1', 'See [Keep](file:///repos/railgrid/portal/src/Keep.vue) and `portal/src/Removed.vue`.'),
    ])
    const scope = effectScope()
    const { fileLinkIndex } = scope.run(() =>
      useWorkspaceFileLinks({
        api: () => api,
        agent: () => 'codex',
        sessionID: () => 's-stale',
        activeProject: () => '',
        hasEdgeWorkspace: () => true,
        messages: () => messages.value,
        refreshToken: () => refreshToken.value,
      }),
    )!

    await Promise.resolve()
    await vi.advanceTimersByTimeAsync(200)
    await nextTick()

    // Cross-form canonical lookup: absolute match also resolves relative path.
    expect(fileLinkIndex.value?.resolve('portal/src/Keep.vue')?.path).toBe('portal/src/Keep.vue')
    expect(fileLinkIndex.value?.resolve('portal/src/Removed.vue')?.path).toBe('portal/src/Removed.vue')

    // After refreshToken bumps, Removed.vue is re-checked and evicted once deleted.
    refreshToken.value++
    await Promise.resolve()
    await vi.advanceTimersByTimeAsync(200)
    await nextTick()

    expect(resolveFiles).toHaveBeenCalledTimes(2)
    expect(fileLinkIndex.value?.resolve('portal/src/Keep.vue')?.path).toBe('portal/src/Keep.vue')
    expect(fileLinkIndex.value?.resolve('portal/src/Removed.vue')).toBeNull()
    scope.stop()
  })

  it('extracts tool-call paths with spaces and stops chunking after a resolve error', async () => {
    const gitStatus = vi.fn().mockResolvedValue({
      workspaceKey: 'ws-1',
      mode: 'worktree',
      primaryFolderId: 'railgrid',
      folders: [{ folderId: 'railgrid', path: '/repos/My Project', mode: 'worktree', clean: true, files: [] }],
    })
    const resolveFiles = vi.fn().mockRejectedValue(new Error('edge offline'))
    const api = {
      cluster: 'c1',
      ctx: {},
      sessionWorkspaceGitStatus: gitStatus,
      sessionWorkspaceFilesResolve: resolveFiles,
    } as unknown as ApiClient
    const manyRefs = Array.from({ length: 120 }, (_, i) => `\`src/file${i}.ts\``).join(' ')
    const messages = ref<ChatMessage[]>([
      assistantMsg('m1', manyRefs, {
        progress: {
          status: 'completed',
          trace: [
            {
              kind: 'tool',
              id: 't1',
              tool: {
                id: 't1',
                name: 'read_file',
                pending: false,
                args: JSON.stringify({ path: '/repos/My Project/src/App.vue' }),
              },
            },
          ],
        },
      }),
    ])
    const scope = effectScope()
    scope.run(() =>
      useWorkspaceFileLinks({
        api: () => api,
        agent: () => 'codex',
        sessionID: () => 's-err',
        activeProject: () => '',
        hasEdgeWorkspace: () => true,
        messages: () => messages.value,
        refreshToken: () => 0,
      }),
    )

    await Promise.resolve()
    await vi.advanceTimersByTimeAsync(200)
    await nextTick()

    // First chunk fails -> short-circuits before sending the second chunk (121 total candidates, batch size 100).
    expect(resolveFiles).toHaveBeenCalledTimes(1)
    expect(resolveFiles.mock.calls[0][2]).toHaveLength(100)

    // Verify tool path with spaces was extracted into candidates.
    const resolveFilesOk = vi.fn().mockResolvedValue({ matches: [] })
    const api2 = {
      cluster: 'c1',
      ctx: {},
      sessionWorkspaceGitStatus: gitStatus,
      sessionWorkspaceFilesResolve: resolveFilesOk,
    } as unknown as ApiClient
    const messages2 = ref<ChatMessage[]>([
      assistantMsg('m2', 'Done.', {
        progress: {
          status: 'completed',
          trace: [
            {
              kind: 'tool',
              id: 't2',
              tool: {
                id: 't2',
                name: 'read_file',
                pending: false,
                args: JSON.stringify({ path: '/repos/My Project/src/App.vue' }),
              },
            },
          ],
        },
      }),
    ])
    const scope2 = effectScope()
    scope2.run(() =>
      useWorkspaceFileLinks({
        api: () => api2,
        agent: () => 'codex',
        sessionID: () => 's-space',
        activeProject: () => '',
        hasEdgeWorkspace: () => true,
        messages: () => messages2.value,
        refreshToken: () => 0,
      }),
    )
    await Promise.resolve()
    await vi.advanceTimersByTimeAsync(200)
    await nextTick()

    expect(resolveFilesOk).toHaveBeenCalledWith('codex', 's-space', ['/repos/My Project/src/App.vue'])
    scope.stop()
    scope2.stop()
  })
})
