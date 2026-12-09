import {
  AppWindow,
  BookOpen,
  CalendarClock,
  Code2,
  Gauge,
  History,
  Link2,
  Plus,
  Rocket,
  Settings2,
  SlidersHorizontal,
  Wrench,
} from 'lucide-vue-next'

// Dynamically enriched workbench beside a conversation: pure chat starts
// with Agent tabs only; threads bound to a Project dynamically enrich the
// tab strip and launcher with Project tabs (Preview, Code, Publishing,
// History, Integrations, Project Settings).
export type AgentBuiltInTab = 'config' | 'tools' | 'automation' | 'runs' | 'skills'
export type ProjectBuiltInTab = 'preview' | 'code' | 'publishing' | 'history' | 'integrations' | 'project-settings'
export type AgentWorkbenchBuiltInTab = AgentBuiltInTab | ProjectBuiltInTab
export type AgentWorkbenchTabKind = AgentWorkbenchBuiltInTab | 'launcher'

export const agentWorkbenchIcons = {
  preview: AppWindow,
  code: Code2,
  publishing: Rocket,
  history: History,
  integrations: Link2,
  'project-settings': Settings2,
  config: SlidersHorizontal,
  tools: Wrench,
  automation: CalendarClock,
  runs: Gauge,
  skills: BookOpen,
  launcher: Plus,
}

export interface AgentWorkbenchTabDescriptor {
  id: AgentWorkbenchTabKind
  kind: AgentWorkbenchTabKind
  title: string
  subtitle?: string
  closeable: boolean
  projectOnly?: boolean
}

export interface AgentWorkbenchState {
  tabs: AgentWorkbenchTabDescriptor[]
  activeTabID: AgentWorkbenchTabKind
}

export type AgentWorkbenchTabDropPlacement = 'before' | 'after'

export const PROJECT_WORKBENCH_ORDER: readonly ProjectBuiltInTab[] = [
  'preview',
  'code',
  'publishing',
  'history',
  'integrations',
  'project-settings',
]

export const DEFAULT_ENRICHED_PROJECT_TABS: readonly ProjectBuiltInTab[] = [
  'preview',
  'code',
  'publishing',
  'history',
]

export const AGENT_WORKBENCH_ORDER: readonly AgentBuiltInTab[] = [
  'config',
  'tools',
  'automation',
  'runs',
  'skills',
]

const builtInTabs: Record<AgentWorkbenchBuiltInTab, AgentWorkbenchTabDescriptor> = {
  preview: {
    id: 'preview', kind: 'preview', title: 'Preview', subtitle: 'Live dev runtime & interactive preview', closeable: true, projectOnly: true,
  },
  code: {
    id: 'code', kind: 'code', title: 'Code', subtitle: 'Browse workspace source files', closeable: true, projectOnly: true,
  },
  publishing: {
    id: 'publishing', kind: 'publishing', title: 'Publishing', subtitle: 'Deploy this app to production', closeable: true, projectOnly: true,
  },
  history: {
    id: 'history', kind: 'history', title: 'History', subtitle: 'Git commit checkpoints & restore', closeable: true, projectOnly: true,
  },
  integrations: {
    id: 'integrations', kind: 'integrations', title: 'Integrations', subtitle: 'Manage what this project can access', closeable: true, projectOnly: true,
  },
  'project-settings': {
    id: 'project-settings', kind: 'project-settings', title: 'Project Settings', subtitle: 'Project identity, visibility & affinity', closeable: true, projectOnly: true,
  },
  config: {
    id: 'config', kind: 'config', title: 'Config', subtitle: 'Edit instructions and the default model', closeable: true,
  },
  tools: {
    id: 'tools', kind: 'tools', title: 'Tools', subtitle: 'Choose the tool connections the agent can use', closeable: true,
  },
  automation: {
    id: 'automation', kind: 'automation', title: 'Schedules & triggers', subtitle: 'Set when the agent runs', closeable: true,
  },
  runs: {
    id: 'runs', kind: 'runs', title: 'Runs', subtitle: 'Review past runs and approvals', closeable: true,
  },
  skills: {
    id: 'skills', kind: 'skills', title: 'Skills', subtitle: 'Choose the skills the agent uses', closeable: true,
  },
}

const launcherTab: AgentWorkbenchTabDescriptor = {
  id: 'launcher',
  kind: 'launcher',
  title: 'New tab',
  subtitle: 'Open a workbench surface',
  closeable: true,
}

export function isProjectWorkbenchTab(kind: AgentWorkbenchTabKind): kind is ProjectBuiltInTab {
  return (PROJECT_WORKBENCH_ORDER as readonly string[]).includes(kind)
}

export function createDefaultAgentWorkbenchState(): AgentWorkbenchState {
  return {
    tabs: [cloneTab(builtInTabs.config), cloneTab(launcherTab)],
    activeTabID: 'config',
  }
}

export function enrichWorkbenchForProject(
  state: AgentWorkbenchState,
  activeTab: ProjectBuiltInTab | AgentBuiltInTab = 'preview',
): AgentWorkbenchState {
  const retainedAgentTabs = state.tabs.filter(
    tab => tab.kind !== 'launcher' && !isProjectWorkbenchTab(tab.kind),
  )
  const projectTabs = DEFAULT_ENRICHED_PROJECT_TABS.map(kind => cloneTab(builtInTabs[kind]))
  const tabs: AgentWorkbenchTabDescriptor[] = [...projectTabs]
  if (!tabs.some(tab => tab.id === activeTab)) {
    tabs.push(cloneTab(builtInTabs[activeTab]))
  }
  for (const agentTab of retainedAgentTabs) {
    if (!tabs.some(tab => tab.id === agentTab.id) && agentTab.kind === 'automation') {
      tabs.push(agentTab)
    }
  }
  tabs.push(cloneTab(launcherTab))
  return normalizeAgentWorkbenchState({ tabs, activeTabID: activeTab })
}

export function stripProjectWorkbenchTabs(state: AgentWorkbenchState): AgentWorkbenchState {
  const remaining = state.tabs.filter(tab => !isProjectWorkbenchTab(tab.kind))
  const hasBuiltIn = remaining.some(tab => tab.kind !== 'launcher')
  const tabs = hasBuiltIn ? remaining : [cloneTab(builtInTabs.config), cloneTab(launcherTab)]
  const activeTabID = tabs.some(tab => tab.id === state.activeTabID)
    ? state.activeTabID
    : tabs[0]?.id ?? 'config'
  return normalizeAgentWorkbenchState({ tabs, activeTabID })
}

export function canonicalAgentWorkbenchTab(kind: AgentWorkbenchBuiltInTab): AgentWorkbenchTabDescriptor {
  return cloneTab(builtInTabs[kind])
}

export function openAgentWorkbenchTab(state: AgentWorkbenchState, kind: AgentWorkbenchBuiltInTab): AgentWorkbenchState {
  const existing = state.tabs.some(tab => tab.id === kind)
  const tabs = existing
    ? state.tabs
    : [...state.tabs.filter(t => t.kind !== 'launcher'), canonicalAgentWorkbenchTab(kind), ...state.tabs.filter(t => t.kind === 'launcher')]
  return normalizeAgentWorkbenchState({ tabs, activeTabID: kind })
}

export function openAgentWorkbenchLauncher(state: AgentWorkbenchState): AgentWorkbenchState {
  if (state.tabs.some(tab => tab.id === 'launcher')) {
    return normalizeAgentWorkbenchState({ ...state, activeTabID: 'launcher' })
  }
  return normalizeAgentWorkbenchState({
    tabs: [...state.tabs, cloneTab(launcherTab)],
    activeTabID: 'launcher',
  })
}

export function selectAgentWorkbenchLauncherTab(
  state: AgentWorkbenchState,
  kind: AgentWorkbenchBuiltInTab,
): AgentWorkbenchState {
  const launcherIndex = state.tabs.findIndex(tab => tab.id === 'launcher')
  if (launcherIndex < 0 || state.activeTabID !== 'launcher') {
    return openAgentWorkbenchTab(state, kind)
  }

  const existingIndex = state.tabs.findIndex(tab => tab.id === kind)
  if (existingIndex >= 0) {
    return normalizeAgentWorkbenchState({
      tabs: state.tabs.filter(tab => tab.id !== 'launcher'),
      activeTabID: kind,
    })
  }

  const tabs = [...state.tabs]
  tabs.splice(launcherIndex, 1, canonicalAgentWorkbenchTab(kind))
  return normalizeAgentWorkbenchState({ tabs, activeTabID: kind })
}

export function activateAgentWorkbenchTab(
  state: AgentWorkbenchState,
  tabID: AgentWorkbenchTabKind,
): AgentWorkbenchState {
  if (!state.tabs.some(tab => tab.id === tabID)) return normalizeAgentWorkbenchState(state)
  return normalizeAgentWorkbenchState({ ...state, activeTabID: tabID })
}

export function closeAgentWorkbenchTab(
  state: AgentWorkbenchState,
  tabID: AgentWorkbenchTabKind,
): AgentWorkbenchState {
  const currentIndex = state.tabs.findIndex(tab => tab.id === tabID)
  const current = state.tabs[currentIndex]
  if (!current?.closeable) return normalizeAgentWorkbenchState(state)

  const tabs = state.tabs.filter(tab => tab.id !== tabID)
  if (tabs.length === 0) return createDefaultAgentWorkbenchStateForLauncher()
  if (state.activeTabID !== tabID) return normalizeAgentWorkbenchState({ ...state, tabs })

  const fallback = tabs[Math.max(0, currentIndex - 1)] ?? tabs[tabs.length - 1]
  return normalizeAgentWorkbenchState({ tabs, activeTabID: fallback.id })
}

export function reorderAgentWorkbenchTab(
  state: AgentWorkbenchState,
  draggedTabID: AgentWorkbenchTabKind,
  targetTabID: AgentWorkbenchTabKind,
  placement: AgentWorkbenchTabDropPlacement = 'before',
): AgentWorkbenchState {
  if (draggedTabID === targetTabID) return normalizeAgentWorkbenchState(state)
  const draggedIndex = state.tabs.findIndex(tab => tab.id === draggedTabID)
  const targetIndex = state.tabs.findIndex(tab => tab.id === targetTabID)
  if (draggedIndex < 0 || targetIndex < 0) return state

  const tabs = [...state.tabs]
  const [dragged] = tabs.splice(draggedIndex, 1)
  const adjustedTargetIndex = targetIndex > draggedIndex ? targetIndex - 1 : targetIndex
  const insertIndex = placement === 'after' ? adjustedTargetIndex + 1 : adjustedTargetIndex
  tabs.splice(insertIndex, 0, dragged)
  return normalizeAgentWorkbenchState({ ...state, tabs })
}

function createDefaultAgentWorkbenchStateForLauncher(): AgentWorkbenchState {
  return {
    tabs: [cloneTab(launcherTab)],
    activeTabID: 'launcher',
  }
}

function normalizeAgentWorkbenchState(state: AgentWorkbenchState): AgentWorkbenchState {
  const tabs = state.tabs.length > 0 ? state.tabs : [cloneTab(launcherTab)]
  const activeTabID = tabs.some(tab => tab.id === state.activeTabID)
    ? state.activeTabID
    : tabs[0]?.id ?? 'launcher'
  return { tabs, activeTabID }
}

function cloneTab(tab: AgentWorkbenchTabDescriptor): AgentWorkbenchTabDescriptor {
  return { ...tab }
}
