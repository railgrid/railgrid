// Thread folder metadata persisted in Session.settings.folder, plus client-side
// empty folder creation and pure chronological / grouped-by-folder sorting.

import { ref } from 'vue'
import { compareTimestampsDesc } from '@portal/agentkit/thread/sessionFreshness'
import { resolveSessionProjects } from './projectAffinity'
import type { ThreadGroupBy, ThreadSortBy } from './threadSidebarPrefs'
import { sessionLabel, type Session } from './types'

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

function normalizeUniqueStrings(values: readonly unknown[]): string[] {
  return Array.from(
    new Set(values.filter((v): v is string => typeof v === 'string' && !!v.trim()).map(v => v.trim())),
  )
}

function readStoredStringList(storageKey: string): string[] {
  try {
    const raw = localStorage.getItem(storageKey)
    if (!raw) return []
    const parsed = JSON.parse(raw) as unknown
    if (!Array.isArray(parsed)) return []
    return normalizeUniqueStrings(parsed)
  } catch {
    return []
  }
}

function writeStoredStringList(storageKey: string, values: readonly string[], removeWhenEmpty: boolean): void {
  try {
    const unique = normalizeUniqueStrings(values)
    if (removeWhenEmpty && !unique.length) {
      localStorage.removeItem(storageKey)
      return
    }
    localStorage.setItem(storageKey, JSON.stringify(unique))
  } catch {
    // Storage may be unavailable.
  }
}

function customFoldersKey(cluster: string, userKey: string): string {
  return `railgrid:agents:threads:folders:${encodeURIComponent(JSON.stringify([cluster, userKey]))}`
}

export function readCustomFolders(cluster: string, userKey: string): string[] {
  if (!cluster) return []
  return readStoredStringList(customFoldersKey(cluster, userKey))
}

export function writeCustomFolders(cluster: string, userKey: string, folders: readonly string[]): void {
  if (!cluster) return
  writeStoredStringList(customFoldersKey(cluster, userKey), folders, false)
}

export function addCustomFolder(cluster: string, userKey: string, folderName: string): string[] {
  const clean = folderName.trim()
  const current = readCustomFolders(cluster, userKey)
  if (!clean || current.includes(clean)) return current
  const next = [...current, clean]
  writeCustomFolders(cluster, userKey, next)
  return next
}

function pinnedProjectsKey(cluster: string, userKey: string): string {
  return `railgrid:agents:threads:pinned-projects:${encodeURIComponent(cluster)}:${encodeURIComponent(userKey)}`
}

export function readPinnedProjects(cluster: string, userKey: string): string[] {
  if (!cluster) return []
  return readStoredStringList(pinnedProjectsKey(cluster, userKey))
}

export function writePinnedProjects(cluster: string, userKey: string, keys: readonly string[]): void {
  if (!cluster) return
  writeStoredStringList(pinnedProjectsKey(cluster, userKey), keys, true)
}

export function togglePinnedProject(
  cluster: string,
  userKey: string,
  projectKey: string,
  current: readonly string[],
): string[] {
  const clean = projectKey.trim()
  const base = normalizeUniqueStrings(current)
  if (!clean) return base
  const next = base.includes(clean)
    ? base.filter(k => k !== clean)
    : [clean, ...base]
  writePinnedProjects(cluster, userKey, next)
  return next
}

export function removePinnedProject(
  cluster: string,
  userKey: string,
  projectKey: string,
  current: readonly string[],
): string[] {
  const clean = projectKey.trim()
  const base = normalizeUniqueStrings(current)
  if (!clean || !base.includes(clean)) return base
  const next = base.filter(k => k !== clean)
  writePinnedProjects(cluster, userKey, next)
  return next
}

export interface AggregateThread {
  agentName: string
  agentDisplayName: string
  session: Session
}

export interface ThreadFolderGroup {
  key: string
  kind: 'project' | 'local-project' | 'folder' | 'agent' | 'visibility' | 'none' | 'flat'
  label: string
  agentName?: string
  visibility?: 'private' | 'shared'
  edgeName?: string
  edgeKind?: string
  localProjectId?: string
  localProjectIsSet?: boolean
  removed?: boolean
  items: AggregateThread[]
}

export type ThreadDropPlacement = 'before' | 'after'
export type ThreadManualOrderMap = Record<string, string[]>

function manualOrderStorageKey(cluster: string, userKey: string): string {
  return `railgrid:agents:threads:manual-order:${encodeURIComponent(cluster)}:${encodeURIComponent(userKey)}`
}

export function readThreadManualOrder(cluster: string, userKey: string): ThreadManualOrderMap {
  if (!cluster) return {}
  try {
    const raw = localStorage.getItem(manualOrderStorageKey(cluster, userKey))
    if (!raw) return {}
    const parsed = JSON.parse(raw) as unknown
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    const out: ThreadManualOrderMap = {}
    for (const [groupKey, list] of Object.entries(parsed as Record<string, unknown>)) {
      if (!groupKey || !Array.isArray(list)) continue
      const clean = Array.from(new Set(list.filter((v): v is string => typeof v === 'string' && !!v.trim()).map(v => v.trim())))
      if (clean.length) out[groupKey] = clean
    }
    return out
  } catch {
    return {}
  }
}

export function writeThreadManualOrder(cluster: string, userKey: string, order: ThreadManualOrderMap): void {
  if (!cluster) return
  try {
    const cleanMap: ThreadManualOrderMap = {}
    for (const [groupKey, list] of Object.entries(order)) {
      if (!groupKey || !Array.isArray(list)) continue
      const clean = Array.from(new Set(list.map(v => v.trim()).filter(Boolean)))
      if (clean.length) cleanMap[groupKey] = clean
    }
    const key = manualOrderStorageKey(cluster, userKey)
    if (!Object.keys(cleanMap).length) {
      localStorage.removeItem(key)
      return
    }
    localStorage.setItem(key, JSON.stringify(cleanMap))
  } catch {
    // Storage may be unavailable.
  }
}

export function removeThreadKeyFromManualOrder(
  order: ThreadManualOrderMap,
  threadKeyToRemove: string,
): { order: ThreadManualOrderMap; changed: boolean } {
  const cleanTarget = threadKeyToRemove.trim()
  if (!cleanTarget) return { order, changed: false }
  const next: ThreadManualOrderMap = {}
  let changed = false
  for (const [groupKey, list] of Object.entries(order)) {
    const filtered = list.filter(k => k !== cleanTarget)
    if (filtered.length !== list.length) changed = true
    if (filtered.length) next[groupKey] = filtered
    else if (list.length) changed = true
  }
  return { order: changed ? next : order, changed }
}

export function pruneThreadManualOrder(
  order: ThreadManualOrderMap,
  validKeysByGroup: ReadonlyMap<string, ReadonlySet<string>>,
): { order: ThreadManualOrderMap; changed: boolean } {
  const entries = Object.entries(order)
  if (!entries.length) return { order, changed: false }
  const next: ThreadManualOrderMap = {}
  let changed = false
  for (const [groupKey, list] of entries) {
    const allowed = validKeysByGroup.get(groupKey)
    if (!allowed || !allowed.size) {
      changed = true
      continue
    }
    const filtered = list.filter(k => allowed.has(k))
    if (filtered.length !== list.length) changed = true
    if (filtered.length) next[groupKey] = filtered
    else if (list.length) changed = true
  }
  return { order: changed ? next : order, changed }
}

export function reorderThreadKeys(
  currentKeys: readonly string[],
  draggedKey: string,
  targetKey: string,
  placement: ThreadDropPlacement,
): string[] {
  const dragged = draggedKey.trim()
  const target = targetKey.trim()
  const base = Array.from(new Set(currentKeys.map(k => k.trim()).filter(k => k && k !== dragged)))
  if (!dragged) return base
  if (!target || target === dragged) return [...base, dragged]
  const idx = base.indexOf(target)
  if (idx < 0) return [...base, dragged]
  const insertAt = placement === 'after' ? idx + 1 : idx
  const next = [...base]
  next.splice(insertAt, 0, dragged)
  return next
}

export function mergeOrderedKeys(primary: readonly string[], secondary: readonly string[]): string[] {
  const first = normalizeUniqueStrings(primary)
  const second = normalizeUniqueStrings(secondary)
  if (!second.length) return first
  const firstSet = new Set(first)
  return [...first, ...second.filter(k => !firstSet.has(k))]
}

/**
 * Merge currently visible group keys with any saved manual-order keys so dragging
 * while a search/filter/archive view hides sibling threads preserves their positions.
 */
export function mergeGroupKeysForManualOrder(
  visibleKeys: readonly string[],
  existingOrder: readonly string[] | undefined,
  isManualSort: boolean,
): string[] {
  const visible = normalizeUniqueStrings(visibleKeys)
  const existing = normalizeUniqueStrings(existingOrder ?? [])
  if (!existing.length) return visible
  if (isManualSort) {
    const existingSet = new Set(existing)
    return [...visible.filter(k => !existingSet.has(k)), ...existing]
  }
  return mergeOrderedKeys(visible, existing)
}

function applyKeyOrder<T>(
  items: readonly T[],
  orderedKeys: readonly string[] | undefined,
  keyOf: (item: T) => string,
  unorderedPosition: 'start' | 'end',
): T[] {
  if (!orderedKeys?.length || items.length <= 1) return [...items]
  const rank = new Map<string, number>()
  orderedKeys.forEach((key, index) => {
    const clean = key.trim()
    if (clean && !rank.has(clean)) rank.set(clean, index)
  })
  if (!rank.size) return [...items]
  const ordered: Array<{ item: T; order: number }> = []
  const unordered: T[] = []
  for (const item of items) {
    const pos = rank.get(keyOf(item))
    if (pos === undefined) unordered.push(item)
    else ordered.push({ item, order: pos })
  }
  ordered.sort((a, b) => a.order - b.order)
  const sorted = ordered.map(x => x.item)
  return unorderedPosition === 'start' ? [...unordered, ...sorted] : [...sorted, ...unordered]
}

export function applyManualOrderToGroup(
  items: readonly AggregateThread[],
  orderedKeys?: readonly string[],
): AggregateThread[] {
  return applyKeyOrder(items, orderedKeys, entry => `${entry.agentName}:${entry.session.id}`, 'start')
}

function projectOrderStorageKey(cluster: string, userKey: string): string {
  return `railgrid:agents:threads:project-order:${encodeURIComponent(cluster)}:${encodeURIComponent(userKey)}`
}

export function readProjectGroupOrder(cluster: string, userKey: string): string[] {
  if (!cluster) return []
  return readStoredStringList(projectOrderStorageKey(cluster, userKey))
}

export function writeProjectGroupOrder(cluster: string, userKey: string, order: readonly string[]): void {
  if (!cluster) return
  writeStoredStringList(projectOrderStorageKey(cluster, userKey), order, true)
}

export function pruneProjectGroupOrder(
  order: readonly string[],
  validKeys: ReadonlySet<string>,
): { order: string[]; changed: boolean } {
  if (!order.length) return { order: [], changed: false }
  const next = normalizeUniqueStrings(order).filter(k => validKeys.has(k))
  const changed = next.length !== order.length || next.some((k, i) => k !== order[i])
  return { order: changed ? next : [...order], changed }
}

export function applyProjectGroupOrder(
  groups: readonly ThreadFolderGroup[],
  orderedKeys?: readonly string[],
): ThreadFolderGroup[] {
  return applyKeyOrder(groups, orderedKeys, group => group.key, 'end')
}

export function sortAggregateThreads(
  threads: readonly AggregateThread[],
  sortBy: ThreadSortBy,
): AggregateThread[] {
  const list = [...threads]
  if (sortBy === 'title') {
    return list.sort((a, b) =>
      sessionLabel(a.session).localeCompare(sessionLabel(b.session), undefined, { sensitivity: 'base' })
      || compareTimestampsDesc(a.session.updatedAt, b.session.updatedAt),
    )
  }
  if (sortBy === 'created') {
    return list.sort((a, b) =>
      compareTimestampsDesc(a.session.createdAt || a.session.updatedAt, b.session.createdAt || b.session.updatedAt),
    )
  }
  return list.sort((a, b) =>
    compareTimestampsDesc(a.session.updatedAt || a.session.createdAt, b.session.updatedAt || b.session.createdAt),
  )
}

export interface LocalProjectGroupSeed {
  key: string
  id: string
  displayName: string
  edgeName: string
  edgeKind?: string
  isSet?: boolean
}

export interface LocalProjectGroupResolution {
  key: string
  projectId: string
  displayName: string
  edgeName: string
  edgeKind?: string
  isSet?: boolean
}

export function groupAggregateThreadsByMode(
  threads: readonly AggregateThread[],
  cluster: string,
  customFolders: readonly string[],
  mode: ThreadGroupBy,
  options: {
    includeEmptyFolders?: boolean
    workspaceProjects?: readonly string[]
    workspaceProjectsKnown?: boolean
    localProjects?: readonly LocalProjectGroupSeed[]
    declaredLocalProjectKeys?: ReadonlySet<string> | readonly string[]
    localProjectsKnown?: boolean
    resolveLocalProject?: (entry: AggregateThread) => LocalProjectGroupResolution | null
    pinnedProjectKeys?: readonly string[]
    sortBy?: ThreadSortBy
    manualOrder?: ThreadManualOrderMap
    projectOrder?: readonly string[]
  } = {},
): ThreadFolderGroup[] {
  let groups: ThreadFolderGroup[]
  if (mode === 'none') {
    groups = threads.length ? [{ key: '__flat__', kind: 'flat', label: 'Threads', items: [...threads] }] : []
  } else if (mode === 'agent') {
    const byAgent = new Map<string, { label: string; items: AggregateThread[] }>()
    for (const entry of threads) {
      const existing = byAgent.get(entry.agentName)
      if (existing) {
        existing.items.push(entry)
      } else {
        byAgent.set(entry.agentName, {
          label: entry.agentDisplayName || entry.agentName,
          items: [entry],
        })
      }
    }
    groups = Array.from(byAgent.entries())
      .sort(([, a], [, b]) => a.label.localeCompare(b.label, undefined, { sensitivity: 'base' }))
      .map(([agentName, data]) => ({
        key: `a:${agentName}`,
        kind: 'agent',
        label: data.label,
        agentName,
        items: data.items,
      }))
  } else if (mode === 'visibility') {
    const privateItems: AggregateThread[] = []
    const sharedItems: AggregateThread[] = []
    for (const entry of threads) {
      if (entry.session.visibility === 'shared') sharedItems.push(entry)
      else privateItems.push(entry)
    }
    groups = []
    if (privateItems.length) {
      groups.push({ key: 'v:private', kind: 'visibility', visibility: 'private', label: 'Private', items: privateItems })
    }
    if (sharedItems.length) {
      groups.push({ key: 'v:shared', kind: 'visibility', visibility: 'shared', label: 'Shared with workspace', items: sharedItems })
    }
  } else {
    groups = groupAggregateThreads(threads, cluster, customFolders, options)
  }
  if (options.sortBy === 'manual' && options.manualOrder) {
    return groups.map(group => ({
      ...group,
      items: applyManualOrderToGroup(group.items, options.manualOrder?.[group.key]),
    }))
  }
  return groups
}

/**
 * Group aggregate threads into Hosted Projects, Local Projects, Custom Folders,
 * and Ungrouped (`No project`). Threads with Hosted Project affinity go in their
 * Project group; threads bound to an edge Local Project go in their Local Project
 * group; non-project threads with a folder go in that Folder group; the rest land
 * in Ungrouped. Empty custom folders and enrolled projects remain visible when
 * `includeEmptyFolders` is true.
 */
export function groupAggregateThreads(
  threads: readonly AggregateThread[],
  cluster: string,
  customFolders: readonly string[],
  options: {
    includeEmptyFolders?: boolean
    workspaceProjects?: readonly string[]
    workspaceProjectsKnown?: boolean
    localProjects?: readonly LocalProjectGroupSeed[]
    declaredLocalProjectKeys?: ReadonlySet<string> | readonly string[]
    localProjectsKnown?: boolean
    resolveLocalProject?: (entry: AggregateThread) => LocalProjectGroupResolution | null
    pinnedProjectKeys?: readonly string[]
    projectOrder?: readonly string[]
  } = {},
): ThreadFolderGroup[] {
  const liveProjects = options.workspaceProjects !== undefined && options.workspaceProjectsKnown !== false
    ? new Set(options.workspaceProjects.map(p => p.trim()).filter(Boolean))
    : null
  const liveLocalProjects = options.localProjectsKnown !== false
    ? options.declaredLocalProjectKeys !== undefined
      ? new Set(Array.from(options.declaredLocalProjectKeys).filter(Boolean))
      : options.localProjects !== undefined
        ? new Set(options.localProjects.map(lp => lp.key).filter(Boolean))
        : null
    : null
  const projectMap = new Map<string, AggregateThread[]>()
  if (options.includeEmptyFolders && options.workspaceProjects?.length) {
    for (const rawProject of options.workspaceProjects) {
      const clean = rawProject.trim()
      if (clean && !projectMap.has(clean)) projectMap.set(clean, [])
    }
  }
  const localProjectMap = new Map<string, { label: string; edgeName: string; edgeKind: string; localProjectId: string; isSet: boolean; items: AggregateThread[] }>()
  if (options.includeEmptyFolders && options.localProjects?.length) {
    for (const lp of options.localProjects) {
      if (!lp.key || localProjectMap.has(lp.key)) continue
      localProjectMap.set(lp.key, {
        label: lp.displayName || lp.id,
        edgeName: lp.edgeName,
        edgeKind: lp.edgeKind || 'LinuxServer',
        localProjectId: lp.id,
        isSet: Boolean(lp.isSet),
        items: [],
      })
    }
  }
  const folderMap = new Map<string, AggregateThread[]>()
  for (const name of customFolders) {
    const clean = name.trim()
    if (clean && !folderMap.has(clean)) folderMap.set(clean, [])
  }
  const ungrouped: AggregateThread[] = []

  for (const entry of threads) {
    const projects = resolveSessionProjects(cluster, entry.agentName, entry.session)
    if (projects.length > 0) {
      for (const project of projects) {
        const list = projectMap.get(project) ?? []
        list.push(entry)
        projectMap.set(project, list)
      }
      continue
    }
    const localProj = options.resolveLocalProject?.(entry)
    if (localProj) {
      const existing = localProjectMap.get(localProj.key)
      if (existing) {
        existing.items.push(entry)
      } else {
        localProjectMap.set(localProj.key, {
          label: localProj.displayName || localProj.projectId,
          edgeName: localProj.edgeName,
          edgeKind: localProj.edgeKind || 'LinuxServer',
          localProjectId: localProj.projectId,
          isSet: Boolean(localProj.isSet),
          items: [entry],
        })
      }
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

  const liveProjectGroups: ThreadFolderGroup[] = []
  const removedProjectGroups: ThreadFolderGroup[] = []
  for (const [project, items] of Array.from(projectMap.entries()).sort(([a], [b]) => a.localeCompare(b))) {
    const isRemoved = liveProjects !== null && !liveProjects.has(project)
    const group: ThreadFolderGroup = { key: `p:${project}`, kind: 'project', label: project, items }
    if (isRemoved) {
      group.removed = true
      removedProjectGroups.push(group)
    } else {
      liveProjectGroups.push(group)
    }
  }
  const liveLocalGroups: ThreadFolderGroup[] = []
  const removedLocalGroups: ThreadFolderGroup[] = []
  const sortedLocalProjects = Array.from(localProjectMap.entries()).sort(([, a], [, b]) =>
    a.label.localeCompare(b.label) || a.edgeName.localeCompare(b.edgeName) || a.edgeKind.localeCompare(b.edgeKind),
  )
  for (const [key, data] of sortedLocalProjects) {
    if (!options.includeEmptyFolders && data.items.length === 0) continue
    const isRemoved = liveLocalProjects !== null && !liveLocalProjects.has(key)
    const group: ThreadFolderGroup = {
      key,
      kind: 'local-project',
      label: data.label,
      edgeName: data.edgeName,
      edgeKind: data.edgeKind,
      localProjectId: data.localProjectId,
      localProjectIsSet: data.isSet,
      items: data.items,
    }
    if (isRemoved) {
      group.removed = true
      removedLocalGroups.push(group)
    } else {
      liveLocalGroups.push(group)
    }
  }
  const allLive = [...liveProjectGroups, ...liveLocalGroups]
  let orderedLiveGroups: ThreadFolderGroup[]
  if (options.pinnedProjectKeys?.length) {
    const pinnedSet = new Set(normalizeUniqueStrings(options.pinnedProjectKeys))
    const pinnedLive = applyProjectGroupOrder(
      allLive.filter(g => pinnedSet.has(g.key)),
      options.pinnedProjectKeys,
    )
    const unpinnedLive = applyProjectGroupOrder(
      allLive.filter(g => !pinnedSet.has(g.key)),
      options.projectOrder,
    )
    orderedLiveGroups = [...pinnedLive, ...unpinnedLive]
  } else {
    orderedLiveGroups = applyProjectGroupOrder(allLive, options.projectOrder)
  }
  const out: ThreadFolderGroup[] = [
    ...orderedLiveGroups,
    ...removedProjectGroups,
    ...removedLocalGroups,
  ]
  for (const [folder, items] of Array.from(folderMap.entries()).sort(([a], [b]) => a.localeCompare(b))) {
    if (!options.includeEmptyFolders && items.length === 0) continue
    out.push({ key: `f:${folder}`, kind: 'folder', label: folder, items })
  }
  if (ungrouped.length) {
    out.push({ key: '__none__', kind: 'none', label: 'No project', items: ungrouped })
  }
  return out
}
