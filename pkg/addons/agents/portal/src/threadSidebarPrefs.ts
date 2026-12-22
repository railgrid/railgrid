export type ThreadGroupBy = 'project' | 'agent' | 'visibility' | 'none'
export type ThreadSortBy = 'updated' | 'created' | 'title' | 'manual'
export type ThreadSubtitleMode = 'agent' | 'project' | 'none'

export interface ThreadSidebarPrefs {
  groupBy: ThreadGroupBy
  sortBy: ThreadSortBy
  subtitle: ThreadSubtitleMode
  showProviderIcon: boolean
  showTimestamp: boolean
}

export const DEFAULT_THREAD_SIDEBAR_PREFS: ThreadSidebarPrefs = {
  groupBy: 'project',
  sortBy: 'updated',
  subtitle: 'agent',
  showProviderIcon: false,
  showTimestamp: true,
}

function prefsStorageKey(cluster: string, userKey: string): string {
  return `railgrid:agents:threads:sidebar-prefs:${encodeURIComponent(cluster)}:${encodeURIComponent(userKey)}`
}

function isGroupBy(v: unknown): v is ThreadGroupBy {
  return v === 'project' || v === 'agent' || v === 'visibility' || v === 'none'
}

function isSortBy(v: unknown): v is ThreadSortBy {
  return v === 'updated' || v === 'created' || v === 'title' || v === 'manual'
}

function isSubtitleMode(v: unknown): v is ThreadSubtitleMode {
  return v === 'agent' || v === 'project' || v === 'none'
}

export function normalizeThreadSidebarPrefs(raw: unknown): ThreadSidebarPrefs {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    return { ...DEFAULT_THREAD_SIDEBAR_PREFS }
  }
  const obj = raw as Record<string, unknown>
  return {
    groupBy: isGroupBy(obj.groupBy) ? obj.groupBy : DEFAULT_THREAD_SIDEBAR_PREFS.groupBy,
    sortBy: isSortBy(obj.sortBy) ? obj.sortBy : DEFAULT_THREAD_SIDEBAR_PREFS.sortBy,
    subtitle: isSubtitleMode(obj.subtitle) ? obj.subtitle : DEFAULT_THREAD_SIDEBAR_PREFS.subtitle,
    showProviderIcon: typeof obj.showProviderIcon === 'boolean'
      ? obj.showProviderIcon
      : DEFAULT_THREAD_SIDEBAR_PREFS.showProviderIcon,
    showTimestamp: typeof obj.showTimestamp === 'boolean'
      ? obj.showTimestamp
      : DEFAULT_THREAD_SIDEBAR_PREFS.showTimestamp,
  }
}

export function readThreadSidebarPrefs(cluster: string, userKey: string): ThreadSidebarPrefs {
  if (!cluster) return { ...DEFAULT_THREAD_SIDEBAR_PREFS }
  try {
    const raw = localStorage.getItem(prefsStorageKey(cluster, userKey))
    if (!raw) return { ...DEFAULT_THREAD_SIDEBAR_PREFS }
    return normalizeThreadSidebarPrefs(JSON.parse(raw))
  } catch {
    return { ...DEFAULT_THREAD_SIDEBAR_PREFS }
  }
}

export function writeThreadSidebarPrefs(cluster: string, userKey: string, prefs: ThreadSidebarPrefs): void {
  if (!cluster) return
  try {
    localStorage.setItem(prefsStorageKey(cluster, userKey), JSON.stringify(normalizeThreadSidebarPrefs(prefs)))
  } catch {
    // Storage may be unavailable.
  }
}
