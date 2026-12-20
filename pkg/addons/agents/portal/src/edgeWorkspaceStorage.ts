import type { EdgeFolderCatalog } from './agent-config'
import type { EdgeWorkspaceSetting } from './types'

const STORAGE_PREFIX = 'railgrid:edge-workspace:v1:'

function storageKey(cluster: string, edgeName: string, edgeKind = 'LinuxServer'): string {
  return `${STORAGE_PREFIX}${cluster}:${edgeKind}:${edgeName}`
}

export interface StoredEdgeWorkspaceDefault {
  folderSetId?: string
  primaryFolderId: string
  additionalFolderIds?: string[]
  mode?: 'worktree' | 'direct'
}

export function saveEdgeWorkspaceDefault(
  cluster: string,
  edgeName: string,
  setting: EdgeWorkspaceSetting | null,
  edgeKind = 'LinuxServer',
): void {
  if (typeof localStorage === 'undefined' || !cluster || !edgeName) return
  const key = storageKey(cluster, edgeName, edgeKind)
  try {
    if (!setting) {
      localStorage.removeItem(key)
      return
    }
    // Strip one-off worktree reuse, external worktrees, and branch overrides so
    // every new thread starts cleanly on "New Worktree".
    const payload: StoredEdgeWorkspaceDefault = {
      primaryFolderId: setting.primaryFolderId,
      ...(setting.folderSetId ? { folderSetId: setting.folderSetId } : {}),
      ...(setting.additionalFolderIds?.length ? { additionalFolderIds: [...setting.additionalFolderIds] } : {}),
      mode: setting.mode === 'direct' ? 'direct' : 'worktree',
    }
    localStorage.setItem(key, JSON.stringify(payload))
  } catch {
    // Ignore storage quota/privacy errors.
  }
}

export function loadEdgeWorkspaceDefault(
  cluster: string,
  catalog: EdgeFolderCatalog | null,
): EdgeWorkspaceSetting | null {
  if (typeof localStorage === 'undefined' || !cluster || !catalog) return null
  const key = storageKey(cluster, catalog.edgeName, catalog.edgeKind)
  try {
    const raw = localStorage.getItem(key)
    if (!raw) return null
    const parsed = JSON.parse(raw) as Partial<StoredEdgeWorkspaceDefault>
    if (!parsed || typeof parsed !== 'object') return null

    if (parsed.folderSetId) {
      const set = catalog.projects.find(p => p.kind === 'set' && p.id === parsed.folderSetId)
      if (!set) return null
      const mode = !set.isGitProject
        ? 'direct'
        : (parsed.mode === 'direct' && set.allowDirectAll ? 'direct' : 'worktree')
      return {
        folderSetId: set.id,
        primaryFolderId: set.primaryFolderId,
        ...(set.additionalFolderIds.length ? { additionalFolderIds: [...set.additionalFolderIds] } : {}),
        mode,
      }
    }

    const primaryId = typeof parsed.primaryFolderId === 'string' ? parsed.primaryFolderId.trim() : ''
    if (!primaryId) return null
    const readyByID = new Map(catalog.folders.map(f => [f.id, f]))
    const primaryFolder = readyByID.get(primaryId)
    if (!primaryFolder) return null
    const addIDs = Array.isArray(parsed.additionalFolderIds)
      ? Array.from(new Set(parsed.additionalFolderIds.filter(id => id !== primaryId && readyByID.has(id))))
      : []
    const allDirectOK = [primaryId, ...addIDs].every(id => readyByID.get(id)?.allowDirect)
    const mode = !primaryFolder.isGitRepo
      ? 'direct'
      : (parsed.mode === 'direct' && allDirectOK ? 'direct' : 'worktree')
    return {
      primaryFolderId: primaryId,
      ...(addIDs.length ? { additionalFolderIds: addIDs } : {}),
      mode,
    }
  } catch {
    return null
  }
}

export function stripTransientWorkspaceFields(setting: EdgeWorkspaceSetting): EdgeWorkspaceSetting {
  return {
    primaryFolderId: setting.primaryFolderId,
    ...(setting.folderSetId ? { folderSetId: setting.folderSetId } : {}),
    ...(setting.additionalFolderIds?.length ? { additionalFolderIds: [...setting.additionalFolderIds] } : {}),
    mode: setting.mode === 'direct' ? 'direct' : 'worktree',
  }
}
