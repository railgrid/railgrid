<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { AlertCircle, Ban, CheckCircle2, Loader2 } from 'lucide-vue-next'
import AIWorkbenchLauncher from '@portal/agentkit/AIWorkbenchLauncher.vue'
import type { AIWorkbenchLauncherItemView } from '@portal/agentkit/ai'
import ActionMenu, { type ActionMenuItem } from '@portal/portalkit/ActionMenu.vue'
import {
  AGENT_WORKBENCH_ORDER,
  EDGE_WORKSPACE_WORKBENCH_ORDER,
  PRIMARY_PROJECT_WORKBENCH_ORDER,
  PROJECT_WORKBENCH_ORDER,
  SECONDARY_PROJECT_WORKBENCH_ORDER,
  agentWorkbenchIcons,
  canonicalAgentWorkbenchTab,
  type AgentBuiltInTab,
  type AgentWorkbenchBuiltInTab,
  type AgentWorkbenchTabDescriptor,
} from '../agent-workbench'

export interface SideQuestionLauncherSummary {
  id: string
  title: string
  updatedAt?: string
}

export interface UIMockLauncherSummary {
  id: string
  title: string
  summary?: string
}

export interface SubagentLauncherSummary {
  id: string
  parentSubagentID?: string
  role: string
  agentType?: string
  status: 'running' | 'completed' | 'failed' | 'cancelled'
  stepCount: number
  durationMS?: number
}

const props = withDefaults(defineProps<{
  tabs: readonly AgentWorkbenchTabDescriptor[]
  active?: boolean
  projectName?: string
  hasEdgeWorkspace?: boolean
  localProjectName?: string
  agentName?: string
  canCreateSideQuestion?: boolean
  sideQuestions?: readonly SideQuestionLauncherSummary[]
  uiMocks?: readonly UIMockLauncherSummary[]
  subagents?: readonly SubagentLauncherSummary[]
  includeAgentTabs?: boolean
  canConfigureAgent?: boolean
}>(), {
  includeAgentTabs: false,
  canConfigureAgent: true,
})

const emit = defineEmits<{
  select: [tab: AgentWorkbenchBuiltInTab]
  'select-existing-tab': [tabId: string]
  'new-side-question': []
  'open-side-question': [sessionId: string]
  'open-ui-mock': [uiId: string]
  'open-subagent': [subagentId: string]
  'configure-agent': [tab?: AgentBuiltInTab]
}>()

const NEW_SIDE_QUESTION_ID = '__new-side-question__'
const DRILL_PROJECT_SETTINGS_ID = '__drill:project-settings__'
const CONFIGURE_AGENT_ID = '__configure-agent__'
const OPEN_EXISTING_PREFIX = 'open-existing:'
const OPEN_SIDE_QUESTION_PREFIX = 'open-sq:'
const OPEN_UI_MOCK_PREFIX = 'open-ui:'
const OPEN_SUBAGENT_PREFIX = 'open-sa:'

const ADMIN_KEYWORD_TAB_MAP: ReadonlyArray<{ keywords: readonly string[]; tab: AgentBuiltInTab }> = [
  { keywords: ['tool', 'mcp', 'connection'], tab: 'tools' },
  { keywords: ['schedule', 'trigger', 'automation', 'cron'], tab: 'automation' },
  { keywords: ['run', 'approval', 'activity'], tab: 'runs' },
  { keywords: ['skill'], tab: 'skills' },
  { keywords: ['config', 'instruction', 'model', 'setting', 'agent'], tab: 'config' },
]

const query = ref('')
const drilldown = ref<'project-settings' | null>(null)
const normalizedQuery = computed(() => query.value.trim().toLowerCase())

watch(() => props.active, active => {
  if (active) {
    query.value = ''
    drilldown.value = null
  }
}, { immediate: true })

watch(() => props.projectName, () => {
  drilldown.value = null
})

watch(normalizedQuery, q => {
  if (q) drilldown.value = null
})

const searchPlaceholder = computed(() =>
  props.projectName || props.hasEdgeWorkspace
    ? 'Search tabs, files and more'
    : 'Search tabs, artifacts and more',
)

const overflowMenuItems = computed<ActionMenuItem[]>(() => {
  if (props.includeAgentTabs || !props.canConfigureAgent) return []
  return [
    {
      id: 'configure-agent',
      label: props.agentName ? `Configure ${props.agentName}` : 'Configure agent',
    },
  ]
})

function onOverflowSelect(id: string): void {
  if (id === 'configure-agent') {
    emit('configure-agent', 'config')
  }
}

function matchedAdminTab(q: string): AgentBuiltInTab | null {
  if (!q || q.length < 2) return null
  for (const entry of ADMIN_KEYWORD_TAB_MAP) {
    if (entry.keywords.some(keyword => keyword.startsWith(q) || q.includes(keyword))) {
      return entry.tab
    }
  }
  return null
}

function matchesQuery(tab: AgentWorkbenchTabDescriptor): boolean {
  if (!normalizedQuery.value) return true
  return `${tab.title} ${tab.subtitle ?? ''}`.toLowerCase().includes(normalizedQuery.value)
}

function launcherItem(tab: AgentWorkbenchTabDescriptor, group?: string, extra: Partial<AIWorkbenchLauncherItemView> = {}): AIWorkbenchLauncherItemView {
  return {
    id: tab.id,
    title: tab.title,
    ...(group ? { group } : {}),
    icon: agentWorkbenchIcons[tab.kind],
    ...extra,
  }
}

function orderedSubagents(items: readonly SubagentLauncherSummary[]): Array<{ sub: SubagentLauncherSummary; indent: number }> {
  const byID = new Map(items.map(s => [s.id, s]))
  const childrenByParent = new Map<string, SubagentLauncherSummary[]>()
  const roots: SubagentLauncherSummary[] = []
  for (const sub of items) {
    if (sub.parentSubagentID && byID.has(sub.parentSubagentID)) {
      const list = childrenByParent.get(sub.parentSubagentID) ?? []
      list.push(sub)
      childrenByParent.set(sub.parentSubagentID, list)
    } else {
      roots.push(sub)
    }
  }
  const ordered: Array<{ sub: SubagentLauncherSummary; indent: number }> = []
  const visited = new Set<string>()
  const visit = (sub: SubagentLauncherSummary, indent: number) => {
    if (visited.has(sub.id)) return
    visited.add(sub.id)
    ordered.push({ sub, indent })
    for (const child of childrenByParent.get(sub.id) ?? []) {
      visit(child, indent + 1)
    }
  }
  for (const root of roots) visit(root, 0)
  for (const sub of items) visit(sub, 0)
  return ordered
}

const suggestedItems = computed<AIWorkbenchLauncherItemView[]>(() => {
  const q = normalizedQuery.value
  const out: AIWorkbenchLauncherItemView[] = []

  // Drill-in submenu for secondary project tabs (Integrations, Project Settings).
  if (!q && drilldown.value === 'project-settings' && props.projectName) {
    for (const kind of SECONDARY_PROJECT_WORKBENCH_ORDER) {
      out.push(launcherItem(canonicalAgentWorkbenchTab(kind)))
    }
    return out
  }

  // Primary ungrouped actions (no "Suggested" heading in palette variant).
  if (props.projectName) {
    const projectKinds = q ? PROJECT_WORKBENCH_ORDER : PRIMARY_PROJECT_WORKBENCH_ORDER
    for (const kind of projectKinds) {
      const tab = canonicalAgentWorkbenchTab(kind)
      if (matchesQuery(tab)) out.push(launcherItem(tab))
    }
  } else if (props.hasEdgeWorkspace) {
    for (const kind of EDGE_WORKSPACE_WORKBENCH_ORDER) {
      const tab = canonicalAgentWorkbenchTab(kind)
      if (matchesQuery(tab)) out.push(launcherItem(tab))
    }
  }

  if (props.canCreateSideQuestion) {
    const label = 'Side Question'
    if (!q || `${label} ask a quick question btw`.toLowerCase().includes(q)) {
      out.push({
        id: NEW_SIDE_QUESTION_ID,
        title: label,
        icon: agentWorkbenchIcons['side-question'],
      })
    }
  }

  if (!q && props.projectName) {
    out.push({
      id: DRILL_PROJECT_SETTINGS_ID,
      title: 'Project Settings',
      icon: agentWorkbenchIcons['project-settings'],
      trailing: 'chevron',
    })
  }

  if (props.includeAgentTabs) {
    for (const kind of AGENT_WORKBENCH_ORDER) {
      const tab = canonicalAgentWorkbenchTab(kind)
      if (matchesQuery(tab)) out.push(launcherItem(tab))
    }
  }

  // When searching, also surface already-open dynamic tabs so keyboard search can jump to them.
  if (q) {
    const listedSubagentIDs = new Set((props.subagents ?? []).map(sub => sub.id))
    for (const tab of props.tabs) {
      if (tab.kind !== 'side-question' && tab.kind !== 'ui-mock' && tab.kind !== 'subagent') continue
      if (tab.kind === 'subagent' && tab.subagent?.subagentId && listedSubagentIDs.has(tab.subagent.subagentId)) continue
      if (!matchesQuery(tab)) continue
      out.push({
        id: `${OPEN_EXISTING_PREFIX}${tab.id}`,
        title: tab.title,
        meta: 'Open tab',
        icon: agentWorkbenchIcons[tab.kind],
      })
    }
  }

  // Unified counted Artifacts section (Interactive Mocks).
  if (props.uiMocks?.length) {
    const openMockIDs = new Set(
      props.tabs.map(tab => tab.uiMock?.uiId).filter((id): id is string => Boolean(id)),
    )
    const closedMocks = props.uiMocks.filter(mock => !openMockIDs.has(mock.id))
    const matchedMocks = closedMocks.filter(mock => {
      if (!q) return true
      const title = mock.title?.trim() || 'Interactive Mock'
      return `${title} ${mock.summary ?? ''} artifact mock`.toLowerCase().includes(q)
    })
    matchedMocks.forEach((mock, idx) => {
      out.push({
        id: `${OPEN_UI_MOCK_PREFIX}${mock.id}`,
        title: mock.title?.trim() || 'Interactive Mock',
        group: 'Artifacts',
        ...(idx === 0 ? { groupBadge: matchedMocks.length } : {}),
        icon: agentWorkbenchIcons['ui-mock'],
      })
    })
  }

  // Counted Side Questions section (closed side questions for this thread).
  if (props.sideQuestions?.length) {
    const openSessionIDs = new Set(
      props.tabs.map(tab => tab.sideQuestion?.sessionId).filter((id): id is string => Boolean(id)),
    )
    const closedSQs = props.sideQuestions.filter(sq => !openSessionIDs.has(sq.id))
    const matchedSQs = closedSQs.filter(sq => {
      if (!q) return true
      const title = sq.title?.trim() || 'Side Question'
      return `${title} side question btw`.toLowerCase().includes(q)
    })
    matchedSQs.forEach((sq, idx) => {
      out.push({
        id: `${OPEN_SIDE_QUESTION_PREFIX}${sq.id}`,
        title: sq.title?.trim() || 'Side Question',
        group: 'Side Questions',
        ...(idx === 0 ? { groupBadge: matchedSQs.length } : {}),
        icon: agentWorkbenchIcons['side-question'],
      })
    })
  }

  // Counted Subagents section (tree-indented).
  if (props.subagents?.length) {
    const ordered = orderedSubagents(props.subagents)
    const matchedSubagents = ordered.filter(({ sub }) => {
      if (!q) return true
      const title = sub.role.trim() || sub.agentType?.trim() || 'Subagent'
      const statusLabel = sub.status === 'running' ? 'Running' : sub.status === 'failed' ? 'Failed' : sub.status === 'cancelled' ? 'Stopped' : 'Completed'
      return `${title} ${sub.agentType ?? ''} ${statusLabel} subagent`.toLowerCase().includes(q)
    })
    matchedSubagents.forEach(({ sub, indent }, idx) => {
      const title = sub.role.trim() || sub.agentType?.trim() || 'Subagent'
      const statusLabel = sub.status === 'running' ? 'Running' : sub.status === 'failed' ? 'Failed' : sub.status === 'cancelled' ? 'Stopped' : 'Completed'
      const metaParts = [statusLabel]
      if (sub.stepCount > 0) metaParts.push(`${sub.stepCount} ${sub.stepCount === 1 ? 'step' : 'steps'}`)
      const icon = sub.status === 'running' ? Loader2 : sub.status === 'failed' ? AlertCircle : sub.status === 'cancelled' ? Ban : CheckCircle2
      out.push({
        id: `${OPEN_SUBAGENT_PREFIX}${sub.id}`,
        title,
        meta: metaParts.join(' · '),
        group: 'Subagents',
        ...(idx === 0 ? { groupBadge: matchedSubagents.length } : {}),
        ...(indent > 0 ? { indent } : {}),
        icon,
        ...(sub.status === 'running' ? { iconClass: 'k-spin' } : {}),
      })
    })
  }

  // Subtle agent-settings fallback when searching for agent-admin keywords.
  if (q && !props.includeAgentTabs && props.canConfigureAgent && matchedAdminTab(q)) {
    out.push({
      id: CONFIGURE_AGENT_ID,
      title: props.agentName ? `Configure ${props.agentName}` : 'Configure agent',
      meta: 'Agent settings',
      group: 'Agent',
      icon: agentWorkbenchIcons.config,
      trailing: 'external',
    })
  }

  return out
})

const emptyLabel = computed(() =>
  normalizedQuery.value
    ? 'No matching items.'
    : 'Start a conversation to ask side questions or open previews and mocks here.',
)

const allKnownTabs: readonly AgentWorkbenchBuiltInTab[] = [...PROJECT_WORKBENCH_ORDER, ...AGENT_WORKBENCH_ORDER]

function selectExisting(id: string): void {
  if ((allKnownTabs as readonly string[]).includes(id)) {
    emit('select', id as AgentWorkbenchBuiltInTab)
    return
  }
  emit('select-existing-tab', id)
}

function select(id: string): void {
  if (id === DRILL_PROJECT_SETTINGS_ID) {
    drilldown.value = 'project-settings'
    return
  }
  if (id === CONFIGURE_AGENT_ID) {
    emit('configure-agent', matchedAdminTab(normalizedQuery.value) ?? 'config')
    return
  }
  if (id === NEW_SIDE_QUESTION_ID) {
    emit('new-side-question')
    return
  }
  if (id.startsWith(OPEN_EXISTING_PREFIX)) {
    const tabId = id.slice(OPEN_EXISTING_PREFIX.length)
    if (tabId) emit('select-existing-tab', tabId)
    return
  }
  if (id.startsWith(OPEN_SIDE_QUESTION_PREFIX)) {
    const sessionId = id.slice(OPEN_SIDE_QUESTION_PREFIX.length)
    if (sessionId) emit('open-side-question', sessionId)
    return
  }
  if (id.startsWith(OPEN_UI_MOCK_PREFIX)) {
    const uiId = id.slice(OPEN_UI_MOCK_PREFIX.length)
    if (uiId) emit('open-ui-mock', uiId)
    return
  }
  if (id.startsWith(OPEN_SUBAGENT_PREFIX)) {
    const subagentId = id.slice(OPEN_SUBAGENT_PREFIX.length)
    if (subagentId) emit('open-subagent', subagentId)
    return
  }
  if ((allKnownTabs as readonly string[]).includes(id)) emit('select', id as AgentWorkbenchBuiltInTab)
}
</script>

<template>
  <AIWorkbenchLauncher
    v-model:query="query"
    variant="palette"
    hide-header
    auto-focus
    :active="active"
    :back-label="drilldown === 'project-settings' && !normalizedQuery ? 'Project Settings' : undefined"
    search-label="Search workbench tabs"
    :search-placeholder="searchPlaceholder"
    :suggested-items="suggestedItems"
    :empty-label="emptyLabel"
    @select-existing="selectExisting"
    @select="select"
    @back="drilldown = null"
  >
    <template v-if="overflowMenuItems.length" #search-actions>
      <ActionMenu
        orientation="vertical"
        quiet
        label="More workbench actions"
        :items="overflowMenuItems"
        @select="onOverflowSelect"
      />
    </template>
  </AIWorkbenchLauncher>
</template>
