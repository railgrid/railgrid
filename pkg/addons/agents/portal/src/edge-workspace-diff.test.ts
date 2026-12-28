import { describe, expect, it } from 'vitest'
import { folderHasBranchChanges, resolveInitialDiffView } from './edge-workspace-diff'
import type { WorkspaceGitStatus } from './types'
import edgeCodePaneSource from './views/EdgeWorkspaceCodePane.vue?raw'
import threadsWorkspaceSource from './views/ThreadsWorkspace.vue?raw'

function makeFolder(overrides: Partial<WorkspaceGitStatus> = {}): WorkspaceGitStatus {
  return {
    folderId: 'repo',
    path: '/tmp/repo',
    mode: 'worktree',
    baseCommit: '1111111111111111111111111111111111111111',
    headCommit: '1111111111111111111111111111111111111111',
    ahead: 0,
    behind: 0,
    clean: true,
    files: [],
    ...overrides,
  }
}

describe('edge-workspace-diff', () => {
  it('detects branch changes only for worktree folders', () => {
    expect(folderHasBranchChanges(makeFolder({
      mode: 'direct',
      ahead: 2,
      headCommit: '2222222222222222222222222222222222222222',
    }))).toBe(false)

    expect(folderHasBranchChanges(makeFolder({
      ahead: 0,
      headCommit: '2222222222222222222222222222222222222222',
    }))).toBe(true)

    expect(folderHasBranchChanges(makeFolder({
      ahead: undefined,
      headCommit: '2222222222222222222222222222222222222222',
    }))).toBe(true)

    expect(folderHasBranchChanges(makeFolder({
      ahead: 1,
      headCommit: '1111111111111111111111111111111111111111',
    }))).toBe(true)

    expect(folderHasBranchChanges(makeFolder())).toBe(false)
  })

  it('prefers working changes, then branch changes, then files fallback', () => {
    const clean = makeFolder({ folderId: 'clean' })
    const branchCommitted = makeFolder({
      folderId: 'committed',
      headCommit: '2222222222222222222222222222222222222222',
    })
    const dirty = makeFolder({
      folderId: 'dirty',
      headCommit: '3333333333333333333333333333333333333333',
      clean: false,
      files: [{ path: 'a.go', status: 'M', staged: false, additions: 1, deletions: 0 }],
    })

    expect(resolveInitialDiffView([clean, branchCommitted, dirty])).toEqual({
      sidebarMode: 'changes',
      scope: 'working',
      folderId: 'dirty',
    })

    expect(resolveInitialDiffView([clean, branchCommitted])).toEqual({
      sidebarMode: 'changes',
      scope: 'branch',
      folderId: 'committed',
    })

    expect(resolveInitialDiffView([clean])).toEqual({
      sidebarMode: 'files',
      scope: 'working',
      folderId: 'clean',
    })

    expect(resolveInitialDiffView([clean], { forceChanges: true })).toEqual({
      sidebarMode: 'changes',
      scope: 'working',
      folderId: 'clean',
    })
  })

  it('wires openDiffNonce across ThreadsWorkspace and EdgeWorkspaceCodePane', () => {
    expect(threadsWorkspaceSource).toContain('const codeDiffOpenNonce = ref(0)')
    expect(threadsWorkspaceSource).toMatch(/function openDelegatedChildDiff[\s\S]*?codeDiffOpenNonce\.value\+\+/)
    expect(threadsWorkspaceSource).toContain(':open-diff-nonce="codeDiffOpenNonce"')

    expect(edgeCodePaneSource).toContain('openDiffNonce?: number')
    expect(edgeCodePaneSource).toContain('resolveInitialDiffView')
    expect(edgeCodePaneSource).toContain('async function applyDiffRequest')
  })

  it('checks loading before clearing pendingBackgroundRefresh on tab activation', () => {
    const watchBlock = edgeCodePaneSource.match(
      /watch\(\[\(\) => props\.active, \(\) => props\.refreshToken\][\s\S]*?\n\}\, \{ immediate: true \}\)/,
    )?.[0] ?? ''
    expect(watchBlock).toBeTruthy()
    const guardIdx = watchBlock.indexOf('if (!tokenChanged && !pendingBackgroundRefresh && loading.value) return')
    const clearIdx = watchBlock.indexOf('pendingBackgroundRefresh = false')
    expect(guardIdx).toBeGreaterThan(-1)
    expect(clearIdx).toBeGreaterThan(guardIdx)
  })
})
