import {
  AppWindow,
  BookOpen,
  Bot,
  CalendarClock,
  Code2,
  FileCode2,
  FileText,
  Gauge,
  History,
  Layers,
  Link2,
  MessageSquarePlus,
  Plus,
  Rocket,
  Settings2,
  SlidersHorizontal,
  Wrench,
} from 'lucide-vue-next'
import type { AgentKitComposerPart } from '@portal/agentkit/composer'

// Dynamically enriched workbench beside a conversation: pure chat starts
// with Agent tabs only; threads bound to a Project dynamically enrich the
// tab strip and launcher with Project tabs (Preview, Code, Publishing,
// History, Integrations, Project Settings).
export type AgentBuiltInTab = 'config' | 'tools' | 'automation' | 'runs' | 'skills'
export type ProjectBuiltInTab = 'preview' | 'code' | 'publishing' | 'history' | 'integrations' | 'project-settings'
export type EdgeWorkspaceBuiltInTab = 'code'
export type AgentWorkbenchBuiltInTab = AgentBuiltInTab | ProjectBuiltInTab | EdgeWorkspaceBuiltInTab | 'delegated'
export type AgentWorkbenchTabKind = AgentWorkbenchBuiltInTab | 'side-question' | 'ui-mock' | 'subagent' | 'attachment' | 'launcher'
export type AgentWorkbenchTabID = string

export const agentWorkbenchIcons: Record<AgentWorkbenchTabKind, typeof AppWindow> = {
  preview: AppWindow,
  code: FileCode2,
  publishing: Rocket,
  history: History,
  integrations: Link2,
  'project-settings': Settings2,
  config: SlidersHorizontal,
  tools: Wrench,
  automation: CalendarClock,
  runs: Gauge,
  skills: BookOpen,
  'side-question': MessageSquarePlus,
  'ui-mock': Code2,
  subagent: Bot,
  attachment: FileText,
  delegated: Layers,
  launcher: Plus,
}

export interface AgentWorkbenchSideQuestion {
  parentSessionId: string
  parentItemSeq: number
  sessionId?: string
  draftKey: string
  initialPrompt?: string
  initialDraftParts?: AgentKitComposerPart[]
  initialModel?: string
  initialReasoningEffortByModel?: Record<string, string>
}

export interface AgentWorkbenchUIMock {
  parentSessionId: string
  uiId: string
  title: string
}

export interface AgentWorkbenchSubagent {
  parentSessionId: string
  subagentId: string
  title: string
}

export interface AgentWorkbenchAttachment {
  parentSessionId: string
  attachmentId: string
  title: string
  filename: string
}

export interface AgentWorkbenchTabDescriptor {
  id: AgentWorkbenchTabID
  kind: AgentWorkbenchTabKind
  title: string
  subtitle?: string
  closeable: boolean
  projectOnly?: boolean
  sideQuestion?: AgentWorkbenchSideQuestion
  uiMock?: AgentWorkbenchUIMock
  subagent?: AgentWorkbenchSubagent
  attachment?: AgentWorkbenchAttachment
}

export interface AgentWorkbenchState {
  tabs: AgentWorkbenchTabDescriptor[]
  activeTabID: AgentWorkbenchTabID
}

export type AgentWorkbenchTabDropPlacement = 'before' | 'after'

export const PRIMARY_PROJECT_WORKBENCH_ORDER: readonly ProjectBuiltInTab[] = [
  'preview',
  'code',
  'publishing',
  'history',
]

export const SECONDARY_PROJECT_WORKBENCH_ORDER: readonly ProjectBuiltInTab[] = [
  'integrations',
  'project-settings',
]

export const PROJECT_WORKBENCH_ORDER: readonly ProjectBuiltInTab[] = [
  ...PRIMARY_PROJECT_WORKBENCH_ORDER,
  ...SECONDARY_PROJECT_WORKBENCH_ORDER,
]

export const DEFAULT_ENRICHED_PROJECT_TABS: readonly ProjectBuiltInTab[] = [
  'preview',
]

export const EDGE_WORKSPACE_WORKBENCH_ORDER: readonly EdgeWorkspaceBuiltInTab[] = [
  'code',
]

export const DEFAULT_ENRICHED_EDGE_WORKSPACE_TABS: readonly EdgeWorkspaceBuiltInTab[] = [
  'code',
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
    id: 'code', kind: 'code', title: 'Code', subtitle: 'Browse files & changes', closeable: true, projectOnly: true,
  },
  publishing: {
    id: 'publishing', kind: 'publishing', title: 'Publishing', subtitle: 'Deploy this project to production', closeable: true, projectOnly: true,
  },
  history: {
    id: 'history', kind: 'history', title: 'History', subtitle: 'Git commit checkpoints & restore', closeable: true, projectOnly: true,
  },
  integrations: {
    id: 'integrations', kind: 'integrations', title: 'Integrations', subtitle: 'Manage what this project can access', closeable: true, projectOnly: true,
  },
  'project-settings': {
    id: 'project-settings', kind: 'project-settings', title: 'Project Settings', subtitle: 'Name, visibility & thread link', closeable: true, projectOnly: true,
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
  delegated: {
    id: 'delegated', kind: 'delegated', title: 'Delegated', subtitle: 'Workers and pull requests for this thread', closeable: true,
  },
}

const launcherTab: AgentWorkbenchTabDescriptor = {
  id: 'launcher',
  kind: 'launcher',
  title: 'New tab',
  subtitle: 'Open a workbench surface',
  closeable: true,
}

export function isProjectWorkbenchTab(kind: string): kind is ProjectBuiltInTab {
  return (PROJECT_WORKBENCH_ORDER as readonly string[]).includes(kind)
}

export function isEdgeWorkspaceTab(kind: string): kind is EdgeWorkspaceBuiltInTab {
  return kind === 'code'
}

export function enrichWorkbenchForEdgeWorkspace(
  state: AgentWorkbenchState,
  activeTab: EdgeWorkspaceBuiltInTab | AgentBuiltInTab = 'code',
): AgentWorkbenchState {
  const retainedTabs = state.tabs.filter(
    tab => tab.kind !== 'launcher' && !isEdgeWorkspaceTab(tab.kind),
  )
  const tabs: AgentWorkbenchTabDescriptor[] = DEFAULT_ENRICHED_EDGE_WORKSPACE_TABS.map(kind => cloneTab(builtInTabs[kind]))
  if (!tabs.some(tab => tab.id === activeTab)) {
    tabs.push(cloneTab(builtInTabs[activeTab]))
  }
  for (const existingTab of retainedTabs) {
    if (!tabs.some(tab => tab.id === existingTab.id) && (existingTab.kind === 'automation' || existingTab.kind === 'side-question' || existingTab.kind === 'ui-mock' || existingTab.kind === 'subagent' || existingTab.kind === 'attachment' || existingTab.kind === 'delegated')) {
      tabs.push(cloneTab(existingTab))
    }
  }
  const nextActive = tabs.some(tab => tab.id === state.activeTabID && (tab.kind === 'side-question' || tab.kind === 'ui-mock' || tab.kind === 'subagent' || tab.kind === 'attachment' || tab.kind === 'delegated'))
    ? state.activeTabID
    : activeTab
  return normalizeAgentWorkbenchState({ tabs, activeTabID: nextActive })
}

export function stripEdgeWorkspaceTabs(
  state: AgentWorkbenchState,
  opts: { keepProjectTabs?: boolean } = {},
): AgentWorkbenchState {
  if (opts.keepProjectTabs) return state
  const remaining = state.tabs.filter(tab => !isEdgeWorkspaceTab(tab.kind))
  if (!remaining.some(tab => tab.kind !== 'launcher')) return createDefaultAgentWorkbenchState()
  const activeTabID = remaining.some(tab => tab.id === state.activeTabID)
    ? state.activeTabID
    : remaining[0].id
  return normalizeAgentWorkbenchState({ tabs: remaining, activeTabID })
}

export function stripDelegatedWorkbenchTab(state: AgentWorkbenchState): AgentWorkbenchState {
  const tabs = state.tabs.filter(tab => tab.kind !== 'delegated')
  if (tabs.length === state.tabs.length) return state
  if (tabs.length === 0) return createDefaultAgentWorkbenchState()
  return normalizeAgentWorkbenchState({
    tabs,
    activeTabID: tabs.some(tab => tab.id === state.activeTabID) ? state.activeTabID : tabs[0].id,
  })
}

export function isSideQuestionTab(tab: AgentWorkbenchTabDescriptor): boolean {
  return tab.kind === 'side-question'
}

export function sideQuestionTabID(key: string): string {
  return `side-question:${key}`
}

export function isUIMockTab(tab: AgentWorkbenchTabDescriptor): boolean {
  return tab.kind === 'ui-mock'
}

export function uiMockTabID(uiId: string): string {
  return `ui-mock:${uiId}`
}

export function isSubagentTab(tab: AgentWorkbenchTabDescriptor): boolean {
  return tab.kind === 'subagent'
}

export function subagentTabID(subagentId: string): string {
  return `subagent:${subagentId}`
}

export function isAttachmentTab(tab: AgentWorkbenchTabDescriptor): boolean {
  return tab.kind === 'attachment'
}

export function attachmentTabID(attachmentId: string): string {
  return `attachment:${attachmentId}`
}

export function createDefaultAgentWorkbenchState(): AgentWorkbenchState {
  return createDefaultAgentWorkbenchStateForLauncher()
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
    if (!tabs.some(tab => tab.id === agentTab.id) && (agentTab.kind === 'automation' || agentTab.kind === 'side-question' || agentTab.kind === 'ui-mock' || agentTab.kind === 'subagent' || agentTab.kind === 'attachment' || agentTab.kind === 'delegated')) {
      tabs.push(cloneTab(agentTab))
    }
  }
  const nextActive = tabs.some(tab => tab.id === state.activeTabID && (tab.kind === 'side-question' || tab.kind === 'ui-mock' || tab.kind === 'subagent' || tab.kind === 'attachment' || tab.kind === 'delegated'))
    ? state.activeTabID
    : activeTab
  return normalizeAgentWorkbenchState({ tabs, activeTabID: nextActive })
}

export function stripProjectWorkbenchTabs(
  state: AgentWorkbenchState,
  opts: { keepEdgeWorkspaceTabs?: boolean } = {},
): AgentWorkbenchState {
  const remaining = state.tabs.filter(tab => {
    if (!isProjectWorkbenchTab(tab.kind)) return true
    return Boolean(opts.keepEdgeWorkspaceTabs && isEdgeWorkspaceTab(tab.kind))
  })
  const hasContentTab = remaining.some(tab => tab.kind !== 'launcher')
  if (!hasContentTab) return createDefaultAgentWorkbenchState()
  const activeTabID = remaining.some(tab => tab.id === state.activeTabID)
    ? state.activeTabID
    : remaining[0].id
  return normalizeAgentWorkbenchState({ tabs: remaining, activeTabID })
}

export function canonicalAgentWorkbenchTab(kind: AgentWorkbenchBuiltInTab): AgentWorkbenchTabDescriptor {
  return cloneTab(builtInTabs[kind])
}

export function openAgentWorkbenchTab(state: AgentWorkbenchState, kind: AgentWorkbenchBuiltInTab): AgentWorkbenchState {
  const existing = state.tabs.some(tab => tab.id === kind)
  if (existing) {
    return normalizeAgentWorkbenchState({ tabs: state.tabs, activeTabID: kind })
  }
  if (state.tabs.length === 1 && state.tabs[0]?.id === 'launcher') {
    return normalizeAgentWorkbenchState({ tabs: [canonicalAgentWorkbenchTab(kind)], activeTabID: kind })
  }
  const tabs = [
    ...state.tabs.filter(t => t.kind !== 'launcher'),
    canonicalAgentWorkbenchTab(kind),
    ...state.tabs.filter(t => t.kind === 'launcher'),
  ]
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

export function selectAgentWorkbenchLauncherExistingTab(
  state: AgentWorkbenchState,
  tabID: AgentWorkbenchTabID,
): AgentWorkbenchState {
  if (tabID === 'launcher' || !state.tabs.some(tab => tab.id === tabID)) {
    return activateAgentWorkbenchTab(state, tabID)
  }
  const tabs = state.tabs.filter(tab => tab.id !== 'launcher')
  return normalizeAgentWorkbenchState({ tabs, activeTabID: tabID })
}

export function dismissAgentWorkbenchLauncher(
  state: AgentWorkbenchState,
  preferredTabID?: AgentWorkbenchTabID,
): AgentWorkbenchState {
  const launcherIndex = state.tabs.findIndex(tab => tab.id === 'launcher')
  if (launcherIndex < 0 || state.tabs.length <= 1) {
    return normalizeAgentWorkbenchState(state)
  }
  const remaining = state.tabs.filter(tab => tab.id !== 'launcher')
  const preferred = preferredTabID && preferredTabID !== 'launcher' && remaining.some(tab => tab.id === preferredTabID)
    ? preferredTabID
    : remaining[Math.max(0, launcherIndex - 1)]?.id ?? remaining[0]?.id
  return normalizeAgentWorkbenchState({ tabs: remaining, activeTabID: preferred })
}

export function openSideQuestionTab(
  state: AgentWorkbenchState,
  opts: {
    parentSessionId: string
    parentItemSeq: number
    sessionId?: string
    title?: string
    draftKey?: string
    initialPrompt?: string
    initialDraftParts?: AgentKitComposerPart[]
    initialModel?: string
    initialReasoningEffortByModel?: Record<string, string>
  },
): AgentWorkbenchState {
  if (opts.sessionId) {
    const existing = state.tabs.find(tab => tab.kind === 'side-question' && tab.sideQuestion?.sessionId === opts.sessionId)
    if (existing) {
      const nextTabs = state.activeTabID === 'launcher'
        ? state.tabs.filter(tab => tab.id !== 'launcher')
        : state.tabs
      return normalizeAgentWorkbenchState({ tabs: nextTabs, activeTabID: existing.id })
    }
  }
  const key = (opts.draftKey || opts.sessionId || crypto.randomUUID()).trim()
  const tab: AgentWorkbenchTabDescriptor = {
    id: sideQuestionTabID(key),
    kind: 'side-question',
    title: opts.title?.trim() || 'New Side Question',
    subtitle: 'Side question alongside this thread',
    closeable: true,
    sideQuestion: {
      parentSessionId: opts.parentSessionId,
      parentItemSeq: opts.parentItemSeq,
      ...(opts.sessionId ? { sessionId: opts.sessionId } : {}),
      draftKey: key,
      ...(opts.initialPrompt ? { initialPrompt: opts.initialPrompt } : {}),
      ...(opts.initialDraftParts?.length ? { initialDraftParts: [...opts.initialDraftParts] } : {}),
      ...(opts.initialModel ? { initialModel: opts.initialModel } : {}),
      ...(opts.initialReasoningEffortByModel && Object.keys(opts.initialReasoningEffortByModel).length
        ? { initialReasoningEffortByModel: { ...opts.initialReasoningEffortByModel } }
        : {}),
    },
  }
  const launcherIndex = state.tabs.findIndex(item => item.id === 'launcher')
  if (launcherIndex >= 0 && state.activeTabID === 'launcher') {
    const tabs = [...state.tabs]
    tabs.splice(launcherIndex, 1, tab)
    return normalizeAgentWorkbenchState({ tabs, activeTabID: tab.id })
  }
  const tabs = [
    ...state.tabs.filter(item => item.kind !== 'launcher'),
    tab,
    ...state.tabs.filter(item => item.kind === 'launcher'),
  ]
  return normalizeAgentWorkbenchState({ tabs, activeTabID: tab.id })
}

export function bindSideQuestionTabSession(
  state: AgentWorkbenchState,
  tabID: string,
  sessionId: string,
  title?: string,
): AgentWorkbenchState {
  let changed = false
  const tabs = state.tabs.map(tab => {
    if (tab.id !== tabID || tab.kind !== 'side-question' || !tab.sideQuestion) return tab
    changed = true
    const nextTitle = title?.trim() && title.trim() !== 'New chat' ? title.trim() : tab.title
    return {
      ...tab,
      title: nextTitle,
      sideQuestion: {
        ...tab.sideQuestion,
        sessionId,
      },
    }
  })
  return changed ? { ...state, tabs } : state
}

export function updateSideQuestionTabTitle(
  state: AgentWorkbenchState,
  tabID: string,
  title: string,
): AgentWorkbenchState {
  const clean = title.trim()
  if (!clean || clean === 'New chat') return state
  let changed = false
  const tabs = state.tabs.map(tab => {
    if (tab.id !== tabID || tab.kind !== 'side-question' || tab.title === clean) return tab
    changed = true
    return { ...tab, title: clean }
  })
  return changed ? { ...state, tabs } : state
}

export function formatSideQuestionHeading(title?: string): string {
  const clean = (title ?? '').trim()
  if (!clean || clean.toLowerCase() === 'new side question' || clean.toLowerCase() === 'side question') {
    return 'Side Question'
  }
  if (/^side question:/i.test(clean)) {
    return clean
  }
  return `Side Question: ${clean}`
}

export function buildPromoteSideQuestionSettings(
  settings?: Record<string, unknown>,
): Record<string, unknown> {
  const next: Record<string, unknown> = { ...(settings ?? {}) }
  delete next.kind
  delete next.parentSessionId
  delete next.parentItemSeq
  return next
}

export function stripSideQuestionTabs(
  state: AgentWorkbenchState,
  keepParentSessionId?: string,
): AgentWorkbenchState {
  const tabs = state.tabs.filter(tab =>
    tab.kind !== 'side-question'
    || (Boolean(keepParentSessionId) && tab.sideQuestion?.parentSessionId === keepParentSessionId),
  )
  if (tabs.length === state.tabs.length) return state
  if (tabs.length === 0) return createDefaultAgentWorkbenchState()
  return normalizeAgentWorkbenchState({
    tabs,
    activeTabID: tabs.some(tab => tab.id === state.activeTabID) ? state.activeTabID : tabs[0].id,
  })
}

export function openUIMockTab(
  state: AgentWorkbenchState,
  opts: { parentSessionId: string; uiId: string; title: string },
): AgentWorkbenchState {
  const cleanID = opts.uiId.trim()
  if (!cleanID) return state
  const tabID = uiMockTabID(cleanID)
  const title = opts.title.trim() || 'Interactive Mock'
  const existing = state.tabs.find(tab => tab.id === tabID && tab.kind === 'ui-mock')
  if (existing) {
    const tabs = state.tabs
      .filter(tab => !(state.activeTabID === 'launcher' && tab.id === 'launcher'))
      .map(tab => (tab.id === tabID
        ? {
            ...tab,
            title,
            uiMock: { parentSessionId: opts.parentSessionId, uiId: cleanID, title },
          }
        : tab))
    return normalizeAgentWorkbenchState({ tabs, activeTabID: tabID })
  }
  const tab: AgentWorkbenchTabDescriptor = {
    id: tabID,
    kind: 'ui-mock',
    title,
    subtitle: 'Interactive mock rendered in this conversation',
    closeable: true,
    uiMock: {
      parentSessionId: opts.parentSessionId,
      uiId: cleanID,
      title,
    },
  }
  const launcherIndex = state.tabs.findIndex(item => item.id === 'launcher')
  if (launcherIndex >= 0 && state.activeTabID === 'launcher') {
    const tabs = [...state.tabs]
    tabs.splice(launcherIndex, 1, tab)
    return normalizeAgentWorkbenchState({ tabs, activeTabID: tab.id })
  }
  const tabs = [
    ...state.tabs.filter(item => item.kind !== 'launcher'),
    tab,
    ...state.tabs.filter(item => item.kind === 'launcher'),
  ]
  return normalizeAgentWorkbenchState({ tabs, activeTabID: tab.id })
}

export function stripUIMockTabs(
  state: AgentWorkbenchState,
  keepParentSessionId?: string,
): AgentWorkbenchState {
  const tabs = state.tabs.filter(tab =>
    tab.kind !== 'ui-mock'
    || (Boolean(keepParentSessionId) && tab.uiMock?.parentSessionId === keepParentSessionId),
  )
  if (tabs.length === state.tabs.length) return state
  if (tabs.length === 0) return createDefaultAgentWorkbenchState()
  return normalizeAgentWorkbenchState({
    tabs,
    activeTabID: tabs.some(tab => tab.id === state.activeTabID) ? state.activeTabID : tabs[0].id,
  })
}

export function openSubagentTab(
  state: AgentWorkbenchState,
  opts: { parentSessionId: string; subagentId: string; title: string },
): AgentWorkbenchState {
  const cleanID = opts.subagentId.trim()
  if (!cleanID) return state
  const tabID = subagentTabID(cleanID)
  const title = opts.title.trim() || 'Subagent'
  const existing = state.tabs.find(tab => tab.id === tabID && tab.kind === 'subagent')
  if (existing) {
    const tabs = state.tabs
      .filter(tab => !(state.activeTabID === 'launcher' && tab.id === 'launcher'))
      .map(tab => (tab.id === tabID
        ? {
            ...tab,
            title,
            subagent: { parentSessionId: opts.parentSessionId, subagentId: cleanID, title },
          }
        : tab))
    return normalizeAgentWorkbenchState({ tabs, activeTabID: tabID })
  }
  const tab: AgentWorkbenchTabDescriptor = {
    id: tabID,
    kind: 'subagent',
    title,
    subtitle: 'Subagent execution trace',
    closeable: true,
    subagent: {
      parentSessionId: opts.parentSessionId,
      subagentId: cleanID,
      title,
    },
  }
  const launcherIndex = state.tabs.findIndex(item => item.id === 'launcher')
  if (launcherIndex >= 0 && state.activeTabID === 'launcher') {
    const tabs = [...state.tabs]
    tabs.splice(launcherIndex, 1, tab)
    return normalizeAgentWorkbenchState({ tabs, activeTabID: tab.id })
  }
  const tabs = [
    ...state.tabs.filter(item => item.kind !== 'launcher'),
    tab,
    ...state.tabs.filter(item => item.kind === 'launcher'),
  ]
  return normalizeAgentWorkbenchState({ tabs, activeTabID: tab.id })
}

export function stripSubagentTabs(
  state: AgentWorkbenchState,
  keepParentSessionId?: string,
): AgentWorkbenchState {
  const tabs = state.tabs.filter(tab =>
    tab.kind !== 'subagent'
    || (Boolean(keepParentSessionId) && tab.subagent?.parentSessionId === keepParentSessionId),
  )
  if (tabs.length === state.tabs.length) return state
  if (tabs.length === 0) return createDefaultAgentWorkbenchState()
  return normalizeAgentWorkbenchState({
    tabs,
    activeTabID: tabs.some(tab => tab.id === state.activeTabID) ? state.activeTabID : tabs[0].id,
  })
}

export function openAttachmentTab(
  state: AgentWorkbenchState,
  opts: { parentSessionId: string; attachmentId: string; title: string; filename: string },
): AgentWorkbenchState {
  const cleanID = opts.attachmentId.trim()
  if (!cleanID) return state
  const tabID = attachmentTabID(cleanID)
  const title = opts.title.trim() || opts.filename.trim() || 'Attachment'
  const filename = opts.filename.trim() || title
  const existing = state.tabs.find(tab => tab.id === tabID && tab.kind === 'attachment')
  if (existing) {
    const tabs = state.tabs
      .filter(tab => !(state.activeTabID === 'launcher' && tab.id === 'launcher'))
      .map(tab => (tab.id === tabID
        ? {
            ...tab,
            title,
            attachment: { parentSessionId: opts.parentSessionId, attachmentId: cleanID, title, filename },
          }
        : tab))
    return normalizeAgentWorkbenchState({ tabs, activeTabID: tabID })
  }
  const tab: AgentWorkbenchTabDescriptor = {
    id: tabID,
    kind: 'attachment',
    title,
    subtitle: filename,
    closeable: true,
    attachment: {
      parentSessionId: opts.parentSessionId,
      attachmentId: cleanID,
      title,
      filename,
    },
  }
  const launcherIndex = state.tabs.findIndex(item => item.id === 'launcher')
  if (launcherIndex >= 0 && state.activeTabID === 'launcher') {
    const tabs = [...state.tabs]
    tabs.splice(launcherIndex, 1, tab)
    return normalizeAgentWorkbenchState({ tabs, activeTabID: tab.id })
  }
  const tabs = [
    ...state.tabs.filter(item => item.kind !== 'launcher'),
    tab,
    ...state.tabs.filter(item => item.kind === 'launcher'),
  ]
  return normalizeAgentWorkbenchState({ tabs, activeTabID: tab.id })
}

export function stripAttachmentTabs(
  state: AgentWorkbenchState,
  keepParentSessionId?: string,
): AgentWorkbenchState {
  const tabs = state.tabs.filter(tab =>
    tab.kind !== 'attachment'
    || (Boolean(keepParentSessionId) && tab.attachment?.parentSessionId === keepParentSessionId),
  )
  if (tabs.length === state.tabs.length) return state
  if (tabs.length === 0) return createDefaultAgentWorkbenchState()
  return normalizeAgentWorkbenchState({
    tabs,
    activeTabID: tabs.some(tab => tab.id === state.activeTabID) ? state.activeTabID : tabs[0].id,
  })
}

export function activateAgentWorkbenchTab(
  state: AgentWorkbenchState,
  tabID: AgentWorkbenchTabID,
): AgentWorkbenchState {
  if (!state.tabs.some(tab => tab.id === tabID)) return normalizeAgentWorkbenchState(state)
  return normalizeAgentWorkbenchState({ ...state, activeTabID: tabID })
}

export function closeAgentWorkbenchTab(
  state: AgentWorkbenchState,
  tabID: AgentWorkbenchTabID,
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
  draggedTabID: AgentWorkbenchTabID,
  targetTabID: AgentWorkbenchTabID,
  placement: AgentWorkbenchTabDropPlacement = 'before',
): AgentWorkbenchState {
  if (draggedTabID === targetTabID) return normalizeAgentWorkbenchState(state)
  const draggedIndex = state.tabs.findIndex(tab => tab.id === draggedTabID)
  const targetIndex = state.tabs.findIndex(tab => tab.id === targetTabID)
  if (draggedIndex < 0 || targetIndex < 0) return state
  if (state.tabs[draggedIndex]?.kind === 'launcher') return normalizeAgentWorkbenchState(state)

  const target = state.tabs[targetIndex]
  const effectivePlacement = target?.kind === 'launcher' && placement === 'after' ? 'before' : placement

  const tabs = [...state.tabs]
  const [dragged] = tabs.splice(draggedIndex, 1)
  const adjustedTargetIndex = targetIndex > draggedIndex ? targetIndex - 1 : targetIndex
  const insertIndex = effectivePlacement === 'after' ? adjustedTargetIndex + 1 : adjustedTargetIndex
  tabs.splice(insertIndex, 0, dragged)
  return normalizeAgentWorkbenchState({ ...state, tabs })
}

function createDefaultAgentWorkbenchStateForLauncher(): AgentWorkbenchState {
  return {
    tabs: [{ ...cloneTab(launcherTab), closeable: false }],
    activeTabID: 'launcher',
  }
}

function normalizeAgentWorkbenchState(state: AgentWorkbenchState): AgentWorkbenchState {
  const rawTabs = state.tabs.length > 0 ? state.tabs : [{ ...cloneTab(launcherTab), closeable: false }]
  const tabs = rawTabs.map(tab =>
    tab.kind === 'launcher'
      ? { ...tab, closeable: rawTabs.length > 1 }
      : tab,
  )
  const activeTabID = tabs.some(tab => tab.id === state.activeTabID)
    ? state.activeTabID
    : tabs[0]?.id ?? 'launcher'
  return { tabs, activeTabID }
}

function cloneTab(tab: AgentWorkbenchTabDescriptor): AgentWorkbenchTabDescriptor {
  return {
    ...tab,
    ...(tab.sideQuestion
      ? {
          sideQuestion: {
            ...tab.sideQuestion,
            ...(tab.sideQuestion.initialReasoningEffortByModel
              ? { initialReasoningEffortByModel: { ...tab.sideQuestion.initialReasoningEffortByModel } }
              : {}),
          },
        }
      : {}),
    ...(tab.uiMock ? { uiMock: { ...tab.uiMock } } : {}),
    ...(tab.subagent ? { subagent: { ...tab.subagent } } : {}),
    ...(tab.attachment ? { attachment: { ...tab.attachment } } : {}),
  }
}
