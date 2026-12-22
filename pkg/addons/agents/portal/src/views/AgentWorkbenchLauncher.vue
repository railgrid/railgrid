<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { AlertCircle, Ban, CheckCircle2, Loader2 } from 'lucide-vue-next'
import AIWorkbenchLauncher from '@portal/agentkit/AIWorkbenchLauncher.vue'
import type { AIWorkbenchLauncherItemView } from '@portal/agentkit/ai'
import {
  AGENT_WORKBENCH_ORDER,
  EDGE_WORKSPACE_WORKBENCH_ORDER,
  PROJECT_WORKBENCH_ORDER,
  agentWorkbenchIcons,
  canonicalAgentWorkbenchTab,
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

const props = defineProps<{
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
}>()

const emit = defineEmits<{
  select: [tab: AgentWorkbenchBuiltInTab]
  'select-existing-tab': [tabId: string]
  'new-side-question': []
  'open-side-question': [sessionId: string]
  'open-ui-mock': [uiId: string]
  'open-subagent': [subagentId: string]
}>()

const NEW_SIDE_QUESTION_ID = '__new-side-question__'
const OPEN_SIDE_QUESTION_PREFIX = 'open-sq:'
const OPEN_UI_MOCK_PREFIX = 'open-ui:'
const OPEN_SUBAGENT_PREFIX = 'open-sa:'

const query = ref('')
const normalizedQuery = computed(() => query.value.trim().toLowerCase())

watch(() => props.active, active => {
  if (active) query.value = ''
}, { immediate: true })

const existingTabs = computed<AIWorkbenchLauncherItemView[]>(() => props.tabs
  .filter(tab => tab.kind !== 'launcher' && (props.projectName || !tab.projectOnly || (props.hasEdgeWorkspace && tab.kind === 'code')) && matchesQuery(tab))
  .map(tab => launcherItem(tab)))

const suggestedItems = computed<AIWorkbenchLauncherItemView[]>(() => {
  const out: AIWorkbenchLauncherItemView[] = []
  if (props.canCreateSideQuestion) {
    const label = 'Side Question'
    const subtitle = 'Ask a quick question without interrupting the main conversation'
    if (!normalizedQuery.value || `${label} ${subtitle} btw`.toLowerCase().includes(normalizedQuery.value)) {
      out.push({
        id: NEW_SIDE_QUESTION_ID,
        title: label,
        subtitle,
        icon: agentWorkbenchIcons['side-question'],
      })
    }
  }
  if (props.projectName) {
    const group = `Project (${props.projectName})`
    for (const kind of PROJECT_WORKBENCH_ORDER) {
      if (props.tabs.some(tab => tab.kind === kind)) continue
      const tab = canonicalAgentWorkbenchTab(kind)
      if (matchesQuery(tab)) out.push(launcherItem(tab, group))
    }
  } else if (props.hasEdgeWorkspace) {
    const group = `Local Project (${props.localProjectName || 'Workspace'})`
    for (const kind of EDGE_WORKSPACE_WORKBENCH_ORDER) {
      if (props.tabs.some(tab => tab.kind === kind)) continue
      const tab = canonicalAgentWorkbenchTab(kind)
      if (matchesQuery(tab)) out.push(launcherItem(tab, group))
    }
  }
  const agentGroup = props.projectName || props.hasEdgeWorkspace ? `Agent (${props.agentName || 'Assistant'})` : undefined
  for (const kind of AGENT_WORKBENCH_ORDER) {
    if (props.tabs.some(tab => tab.kind === kind)) continue
    const tab = canonicalAgentWorkbenchTab(kind)
    if (matchesQuery(tab)) out.push(launcherItem(tab, agentGroup))
  }
  if (props.sideQuestions?.length) {
    const openSessionIDs = new Set(
      props.tabs.map(tab => tab.sideQuestion?.sessionId).filter((id): id is string => Boolean(id)),
    )
    for (const sq of props.sideQuestions) {
      if (openSessionIDs.has(sq.id)) continue
      const title = sq.title?.trim() || 'Side Question'
      if (normalizedQuery.value && !title.toLowerCase().includes(normalizedQuery.value)) continue
      out.push({
        id: `${OPEN_SIDE_QUESTION_PREFIX}${sq.id}`,
        title,
        group: 'Side Questions',
        icon: agentWorkbenchIcons['side-question'],
      })
    }
  }
  if (props.uiMocks?.length) {
    const openMockIDs = new Set(
      props.tabs.map(tab => tab.uiMock?.uiId).filter((id): id is string => Boolean(id)),
    )
    for (const mock of props.uiMocks) {
      if (openMockIDs.has(mock.id)) continue
      const title = mock.title?.trim() || 'Interactive Mock'
      if (normalizedQuery.value && !`${title} ${mock.summary ?? ''}`.toLowerCase().includes(normalizedQuery.value)) continue
      out.push({
        id: `${OPEN_UI_MOCK_PREFIX}${mock.id}`,
        title,
        ...(mock.summary ? { subtitle: mock.summary } : {}),
        group: 'Interactive Mocks',
        icon: agentWorkbenchIcons['ui-mock'],
      })
    }
  }
  if (props.subagents?.length) {
    const byID = new Map(props.subagents.map(s => [s.id, s]))
    const childrenByParent = new Map<string, SubagentLauncherSummary[]>()
    const roots: SubagentLauncherSummary[] = []
    for (const sub of props.subagents) {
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
    for (const sub of props.subagents) visit(sub, 0)

    const totalCount = props.subagents.length
    let badgeAssigned = false
    for (const { sub, indent } of ordered) {
      const title = sub.role.trim() || sub.agentType?.trim() || 'Subagent'
      const subtitleParts: string[] = []
      if (sub.agentType) subtitleParts.push(sub.agentType)
      subtitleParts.push(
        sub.status === 'running' ? 'Running' : sub.status === 'failed' ? 'Failed' : sub.status === 'cancelled' ? 'Stopped' : 'Completed',
      )
      if (sub.stepCount > 0) subtitleParts.push(`${sub.stepCount} ${sub.stepCount === 1 ? 'step' : 'steps'}`)
      const subtitle = subtitleParts.join(' · ')
      if (normalizedQuery.value && !`${title} ${subtitle}`.toLowerCase().includes(normalizedQuery.value)) continue
      const icon = sub.status === 'running' ? Loader2 : sub.status === 'failed' ? AlertCircle : sub.status === 'cancelled' ? Ban : CheckCircle2
      out.push({
        id: `${OPEN_SUBAGENT_PREFIX}${sub.id}`,
        title,
        subtitle,
        group: 'Subagents',
        ...(!badgeAssigned ? { groupBadge: totalCount } : {}),
        ...(indent > 0 ? { indent } : {}),
        icon,
        ...(sub.status === 'running' ? { iconClass: 'k-spin' } : {}),
      })
      badgeAssigned = true
    }
  }
  return out
})

function matchesQuery(tab: AgentWorkbenchTabDescriptor): boolean {
  if (!normalizedQuery.value) return true
  return `${tab.title} ${tab.subtitle ?? ''}`.toLowerCase().includes(normalizedQuery.value)
}

function launcherItem(tab: AgentWorkbenchTabDescriptor, group?: string): AIWorkbenchLauncherItemView {
  return {
    id: tab.id,
    title: tab.title,
    ...(tab.subtitle ? { subtitle: tab.subtitle } : {}),
    ...(group ? { group } : {}),
    icon: agentWorkbenchIcons[tab.kind],
  }
}

const allKnownTabs: readonly AgentWorkbenchBuiltInTab[] = [...PROJECT_WORKBENCH_ORDER, ...AGENT_WORKBENCH_ORDER]

function selectExisting(id: string): void {
  if ((allKnownTabs as readonly string[]).includes(id)) {
    emit('select', id as AgentWorkbenchBuiltInTab)
    return
  }
  emit('select-existing-tab', id)
}

function select(id: string): void {
  if (id === NEW_SIDE_QUESTION_ID) {
    emit('new-side-question')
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
    variant="rows"
    :description="projectName ? `Open a project tab for ${projectName} or an agent workbench surface.` : 'Open a workbench tab for this agent.'"
    search-label="Search workbench tabs"
    search-placeholder="Search workbench tabs"
    :existing-tabs="existingTabs"
    :suggested-items="suggestedItems"
    @select-existing="selectExisting"
    @select="select"
  />
</template>
