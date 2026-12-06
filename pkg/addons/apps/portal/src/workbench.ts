// The project workbench's tabs: v1's workbench.ts, for the tabs v2 serves.
// v1 also had Review requests (the assistant's approvals, which the
// assistant workbench shows in its own pane) and provider-tool tabs (the v2
// console mounts no other add-on inside this one: the Providers tab opens
// an add-on's page in the console instead).

export type WorkbenchBuiltInTab = 'preview' | 'code' | 'publishing' | 'history' | 'settings' | 'skills' | 'providers' | 'integrations' | 'launcher'

export interface WorkbenchTabDescriptor {
  id: string
  kind: WorkbenchBuiltInTab
  title: string
  subtitle?: string
  closeable: boolean
}

export interface WorkbenchState {
  tabs: WorkbenchTabDescriptor[]
  activeTabID: string
}

export type WorkbenchTabDropPlacement = 'before' | 'after'

const builtInTabs: Record<WorkbenchBuiltInTab, WorkbenchTabDescriptor> = {
  preview: { id: 'preview', kind: 'preview', title: 'Preview', closeable: true },
  code: { id: 'code', kind: 'code', title: 'Code', subtitle: 'Browse the live development workspace files', closeable: true },
  publishing: { id: 'publishing', kind: 'publishing', title: 'Publishing', subtitle: 'Deploy this app to production', closeable: true },
  history: { id: 'history', kind: 'history', title: 'History', subtitle: 'Restore project files from an earlier Git commit', closeable: true },
  settings: { id: 'settings', kind: 'settings', title: 'Project Settings', subtitle: 'Manage project details, identity and preview access', closeable: true },
  skills: { id: 'skills', kind: 'skills', title: 'Skills', subtitle: 'Browse and manage assistant skills', closeable: true },
  providers: { id: 'providers', kind: 'providers', title: 'Providers', subtitle: "Open the workspace's add-ons", closeable: true },
  integrations: { id: 'integrations', kind: 'integrations', title: 'Integrations', subtitle: 'Manage what this project can access', closeable: true },
  launcher: { id: 'launcher', kind: 'launcher', title: 'New tab', closeable: true },
}

export const WORKBENCH_BUILT_IN_KINDS = Object.keys(builtInTabs) as WorkbenchBuiltInTab[]

export function isWorkbenchBuiltInTab(value: unknown): value is WorkbenchBuiltInTab {
  return typeof value === 'string' && (WORKBENCH_BUILT_IN_KINDS as string[]).includes(value)
}

function cloneWorkbenchTab(tab: WorkbenchTabDescriptor): WorkbenchTabDescriptor {
  return { ...tab }
}

export function createDefaultWorkbenchState(): WorkbenchState {
  return {
    tabs: [cloneWorkbenchTab(builtInTabs.preview), cloneWorkbenchTab(builtInTabs.launcher)],
    activeTabID: builtInTabs.preview.id,
  }
}

export function canonicalWorkbenchBuiltInTab(kind: WorkbenchBuiltInTab): WorkbenchTabDescriptor {
  return cloneWorkbenchTab(builtInTabs[kind])
}

export function openWorkbenchBuiltInTab(state: WorkbenchState, kind: WorkbenchBuiltInTab): WorkbenchState {
  return upsertWorkbenchTab(state, canonicalWorkbenchBuiltInTab(kind), true)
}

export function selectWorkbenchLauncherBuiltInTab(state: WorkbenchState, kind: WorkbenchBuiltInTab): WorkbenchState {
  return replaceActiveWorkbenchLauncher(state, canonicalWorkbenchBuiltInTab(kind))
}

export function selectExistingWorkbenchTabFromLauncher(state: WorkbenchState, tabID: string): WorkbenchState {
  const tab = state.tabs.find((item) => item.id === tabID)
  if (!tab) return normalizeWorkbenchState(state)
  return replaceActiveWorkbenchLauncher(state, tab)
}

export function activateWorkbenchTab(state: WorkbenchState, tabID: string): WorkbenchState {
  if (!state.tabs.some((tab) => tab.id === tabID)) return normalizeWorkbenchState(state)
  return { ...state, activeTabID: tabID }
}

export function closeWorkbenchTab(state: WorkbenchState, tabID: string): WorkbenchState {
  const currentIndex = state.tabs.findIndex((tab) => tab.id === tabID)
  const current = state.tabs[currentIndex]
  if (!current?.closeable) return normalizeWorkbenchState(state)
  const tabs = state.tabs.filter((tab) => tab.id !== tabID)
  if (state.activeTabID !== tabID) return normalizeWorkbenchState({ ...state, tabs })
  const fallback = tabs[Math.max(0, currentIndex - 1)] ?? tabs[tabs.length - 1] ?? builtInTabs.launcher
  return normalizeWorkbenchState({ tabs, activeTabID: fallback.id })
}

export function reorderWorkbenchTab(state: WorkbenchState, draggedTabID: string, targetTabID: string, placement: WorkbenchTabDropPlacement = 'before'): WorkbenchState {
  if (draggedTabID === targetTabID) return normalizeWorkbenchState(state)
  const draggedIndex = state.tabs.findIndex((tab) => tab.id === draggedTabID)
  const targetIndex = state.tabs.findIndex((tab) => tab.id === targetTabID)
  if (draggedIndex < 0 || targetIndex < 0) return state
  const tabs = [...state.tabs]
  const [dragged] = tabs.splice(draggedIndex, 1)
  const adjustedTargetIndex = targetIndex > draggedIndex ? targetIndex - 1 : targetIndex
  const insertIndex = placement === 'after' ? adjustedTargetIndex + 1 : adjustedTargetIndex
  tabs.splice(insertIndex, 0, dragged)
  return normalizeWorkbenchState({ ...state, tabs })
}

function upsertWorkbenchTab(state: WorkbenchState, tab: WorkbenchTabDescriptor, activate: boolean): WorkbenchState {
  const tabs = state.tabs.some((item) => item.id === tab.id)
    ? state.tabs.map((item) => (item.id === tab.id ? tab : item))
    : [...state.tabs, tab]
  return normalizeWorkbenchState({ tabs, activeTabID: activate ? tab.id : state.activeTabID })
}

function replaceActiveWorkbenchLauncher(state: WorkbenchState, tab: WorkbenchTabDescriptor): WorkbenchState {
  const launcherIndex = state.tabs.findIndex((item) => item.id === state.activeTabID && item.kind === 'launcher')
  if (launcherIndex < 0) return upsertWorkbenchTab(state, tab, true)
  const existingTargetIndex = state.tabs.findIndex((item) => item.id === tab.id)
  if (existingTargetIndex >= 0 && existingTargetIndex !== launcherIndex) {
    return normalizeWorkbenchState({ tabs: state.tabs.filter((_, index) => index !== launcherIndex), activeTabID: tab.id })
  }
  const tabs = [...state.tabs]
  tabs.splice(launcherIndex, 1, tab)
  return normalizeWorkbenchState({ tabs, activeTabID: tab.id })
}

export function normalizeWorkbenchState(state: WorkbenchState): WorkbenchState {
  const tabs = state.tabs.length > 0 ? state.tabs : [cloneWorkbenchTab(builtInTabs.launcher)]
  const activeTabID = tabs.some((tab) => tab.id === state.activeTabID) ? state.activeTabID : tabs[0]?.id ?? builtInTabs.launcher.id
  return { tabs, activeTabID }
}

// ---- persistence (per workspace, user and project; a convenience) -------------

const PERSISTENCE_PREFIX = 'railgrid:apps:workbench:v1'
export const WORKBENCH_VISIBILITY_KEY = 'railgrid:apps:workbench-visible:v1'
export const WORKBENCH_SPLIT_KEY = 'railgrid:apps:workbench-split:v1'

export function workbenchStorageKey(scope: { cluster: string; user: string; project: string }): string {
  return `${PERSISTENCE_PREFIX}:${encodeURIComponent(scope.cluster)}:${encodeURIComponent(scope.user)}:${encodeURIComponent(scope.project)}`
}

export function parseWorkbenchState(raw: string | null): WorkbenchState | null {
  if (!raw || raw.length > 16 * 1024) return null
  try {
    const value = JSON.parse(raw) as { tabs?: unknown; activeTabID?: unknown }
    if (!Array.isArray(value.tabs)) return null
    const kinds = value.tabs.filter(isWorkbenchBuiltInTab)
    const seen = new Set<string>()
    const tabs = kinds.filter((kind) => !seen.has(kind) && seen.add(kind)).map(canonicalWorkbenchBuiltInTab)
    if (!tabs.length) return null
    return normalizeWorkbenchState({ tabs, activeTabID: typeof value.activeTabID === 'string' ? value.activeTabID : tabs[0].id })
  } catch {
    return null
  }
}

export function serializeWorkbenchState(state: WorkbenchState): string {
  return JSON.stringify({ tabs: state.tabs.map((tab) => tab.kind), activeTabID: state.activeTabID })
}

export function readStorage(key: string): string | null {
  try {
    return window.localStorage.getItem(key)
  } catch {
    return null
  }
}

export function writeStorage(key: string, value: string): void {
  try {
    window.localStorage.setItem(key, value)
  } catch {
    // a convenience
  }
}
