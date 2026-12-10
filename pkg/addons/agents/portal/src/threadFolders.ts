// Thread folder metadata persisted in Session.settings.folder, plus client-side
// empty folder creation and pure chronological / grouped-by-folder sorting.

import { ref } from 'vue'
import { resolveSessionProject } from './projectAffinity'
import type { Session } from './types'

export const folderRevision = ref(0)

const sessionFolderCache = new Map<string, string>()

function cacheKey(cluster: string, agentName: string, sessionID: string): string {
  return `${cluster}\0${agentName}\0${sessionID}`
}

export function folderFromSession(session?: Pick<Session, 'settings'> | null): string | null {
  const raw = session?.settings?.folder
  return typeof raw === 'string' && raw.trim() ? raw.trim() : null
}

export function setSessionFolderCache(
  cluster: string,
  agentName: string,
  sessionID: string,
  folderName: string | null,
): void {
  if (!cluster || !agentName || !sessionID) return
  const key = cacheKey(cluster, agentName, sessionID)
  const clean = folderName?.trim() || ''
  if (!clean) {
    if (sessionFolderCache.get(key) === '') return
    sessionFolderCache.set(key, '')
    folderRevision.value++
    return
  }
  if (sessionFolderCache.get(key) === clean) return
  sessionFolderCache.set(key, clean)
  folderRevision.value++
}

export function resolveSessionFolder(
  cluster: string,
  agentName: string,
  session: Pick<Session, 'id' | 'settings'> | null | undefined,
): string | null {
  folderRevision.value
  if (!session?.id) return null
  const cached = sessionFolderCache.get(cacheKey(cluster, agentName, session.id))
  if (cached !== undefined) return cached || null
  return folderFromSession(session)
}

function customFoldersKey(cluster: string, userKey: string): string {
  return `railgrid:agents:threads:folders:${encodeURIComponent(JSON.stringify([cluster, userKey]))}`
}

export function readCustomFolders(cluster: string, userKey: string): string[] {
  if (!cluster) return []
  try {
    const raw = localStorage.getItem(customFoldersKey(cluster, userKey))
    if (!raw) return []
    const parsed = JSON.parse(raw) as unknown
    if (!Array.isArray(parsed)) return []
    return Array.from(new Set(parsed.filter((v): v is string => typeof v === 'string' && !!v.trim()).map(v => v.trim())))
  } catch {
    return []
  }
}

export function writeCustomFolders(cluster: string, userKey: string, folders: readonly string[]): void {
  if (!cluster) return
  try {
    const unique = Array.from(new Set(folders.map(f => f.trim()).filter(Boolean)))
    localStorage.setItem(customFoldersKey(cluster, userKey), JSON.stringify(unique))
  } catch {
    // Storage may be unavailable.
  }
}

export function addCustomFolder(cluster: string, userKey: string, folderName: string): string[] {
  const clean = folderName.trim()
  const current = readCustomFolders(cluster, userKey)
  if (!clean || current.includes(clean)) return current
  const next = [...current, clean]
  writeCustomFolders(cluster, userKey, next)
  return next
}

export interface AggregateThread {
  agentName: string
  agentDisplayName: string
  session: Session
}

export interface ThreadFolderGroup {
  key: string
  kind: 'project' | 'folder' | 'none'
  label: string
  items: AggregateThread[]
}

/**
 * Group aggregate threads into Projects, Custom Folders, and Ungrouped (`No project`).
 * Threads with project affinity are placed in their Project group; non-project threads
 * with a folder go in that Folder group; the rest land in Ungrouped. Empty custom
 * folders remain visible when `includeEmptyFolders` is true.
 */
export function groupAggregateThreads(
  threads: readonly AggregateThread[],
  cluster: string,
  customFolders: readonly string[],
  options: { includeEmptyFolders?: boolean } = {},
): ThreadFolderGroup[] {
  const projectMap = new Map<string, AggregateThread[]>()
  const folderMap = new Map<string, AggregateThread[]>()
  for (const name of customFolders) {
    const clean = name.trim()
    if (clean && !folderMap.has(clean)) folderMap.set(clean, [])
  }
  const ungrouped: AggregateThread[] = []

  for (const entry of threads) {
    const project = resolveSessionProject(cluster, entry.agentName, entry.session)
    if (project) {
      const list = projectMap.get(project) ?? []
      list.push(entry)
      projectMap.set(project, list)
      continue
    }
    const folder = resolveSessionFolder(cluster, entry.agentName, entry.session)
    if (folder) {
      const list = folderMap.get(folder) ?? []
      list.push(entry)
      folderMap.set(folder, list)
      continue
    }
    ungrouped.push(entry)
  }

  const out: ThreadFolderGroup[] = []
  for (const [project, items] of Array.from(projectMap.entries()).sort(([a], [b]) => a.localeCompare(b))) {
    out.push({ key: `p:${project}`, kind: 'project', label: project, items })
  }
  for (const [folder, items] of Array.from(folderMap.entries()).sort(([a], [b]) => a.localeCompare(b))) {
    if (!options.includeEmptyFolders && items.length === 0) continue
    out.push({ key: `f:${folder}`, kind: 'folder', label: folder, items })
  }
  if (ungrouped.length) {
    out.push({ key: '__none__', kind: 'none', label: 'No project', items: ungrouped })
  }
  return out
}
