import type { WorkspaceGitStatus } from './types'

export interface InitialDiffView {
  sidebarMode: 'changes' | 'files'
  scope: 'working' | 'branch'
  folderId: string
}

export function folderHasBranchChanges(folder: WorkspaceGitStatus): boolean {
  if (folder.mode !== 'worktree') return false
  if ((folder.ahead ?? 0) > 0) return true
  return Boolean(folder.baseCommit && folder.headCommit && folder.baseCommit !== folder.headCommit)
}

export function resolveInitialDiffView(
  folders: WorkspaceGitStatus[],
  opts?: { forceChanges?: boolean },
): InitialDiffView {
  const firstDirty = folders.find(f => (f.files?.length ?? 0) > 0)
  if (firstDirty) {
    return {
      sidebarMode: 'changes',
      scope: 'working',
      folderId: firstDirty.folderId,
    }
  }
  const firstBranch = folders.find(folderHasBranchChanges)
  if (firstBranch) {
    return {
      sidebarMode: 'changes',
      scope: 'branch',
      folderId: firstBranch.folderId,
    }
  }
  return {
    sidebarMode: opts?.forceChanges ? 'changes' : 'files',
    scope: 'working',
    folderId: folders[0]?.folderId ?? '',
  }
}
