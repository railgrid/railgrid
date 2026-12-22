<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { AlertCircle, Ban, CheckCircle2, Loader2, MessageSquare, SlidersHorizontal } from 'lucide-vue-next'
import AIWorkbenchLauncher from '@portal/agentkit/AIWorkbenchLauncher.vue'
import type { AIWorkbenchLauncherItemView } from '@portal/agentkit/ai'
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
  dismiss: []
}>()

const NEW_SIDE_QUESTION_ID = '__new-side-question__'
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
const normalizedQuery = computed(() => query.value.trim().toLowerCase())

watch(() => props.active, active => {
  if (active) query.value = ''
}, { immediate: true })

const searchPlaceholder = computed(() =>
  props.projectName || props.hasEdgeWorkspace
    ? 'Filter tools, artifacts, and subagents…'
    : 'Filter artifacts, questions, and subagents…',
)

const showConfigureButton = computed(() => !props.includeAgentTabs && props.canConfigureAgent)
const configureAgentLabel = computed(() =>
  props.agentName ? `Configure ${props.agentName}` : 'Configure agent',
)

const openTabIDs = computed(() => new Set(props.tabs.map(tab => tab.id)))

const openMockTabByID = computed(() => {
  const map = new Map<string, string>()
  for (const tab of props.tabs) {
    if (tab.uiMock?.uiId) map.set(tab.uiMock.uiId, tab.id)
  }
  return map
})

const openSideQuestionTabByID = computed(() => {
  const map = new Map<string, string>()
  for (const tab of props.tabs) {
    if (tab.sideQuestion?.sessionId) map.set(tab.sideQuestion.sessionId, tab.id)
  }
  return map
})

const openSubagentTabByID = computed(() => {
  const map = new Map<string, string>()
  for (const tab of props.tabs) {
    if (tab.subagent?.subagentId) map.set(tab.subagent.subagentId, tab.id)
  }
  return map
})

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
  const isOpen = openTabIDs.value.has(tab.id)
  return {
    id: tab.id,
    title: tab.title,
    ...(tab.subtitle ? { subtitle: tab.subtitle } : {}),
    ...(group ? { group } : {}),
    ...(isOpen ? { badge: 'Open', badgeTone: 'accent' as const } : {}),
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

  // Primary workspace tools (≤4 items per group).
  if (props.projectName) {
    for (const kind of PRIMARY_PROJECT_WORKBENCH_ORDER) {
      const tab = canonicalAgentWorkbenchTab(kind)
      if (matchesQuery(tab)) out.push(launcherItem(tab, 'Workspace'))
    }
    for (const kind of SECONDARY_PROJECT_WORKBENCH_ORDER) {
      const tab = canonicalAgentWorkbenchTab(kind)
      if (matchesQuery(tab)) out.push(launcherItem(tab, 'Project'))
    }
  } else if (props.hasEdgeWorkspace) {
    for (const kind of EDGE_WORKSPACE_WORKBENCH_ORDER) {
      const tab = canonicalAgentWorkbenchTab(kind)
      if (matchesQuery(tab)) out.push(launcherItem(tab, 'Workspace'))
    }
  }

  // Ephemeral thread action grouped separately from workspace views.
  if (props.canCreateSideQuestion) {
    const label = 'New Side Question'
    const subtitle = 'Ask a quick question without interrupting the chat'
    if (!q || `${label} side question ask a quick question btw`.toLowerCase().includes(q)) {
      out.push({
        id: NEW_SIDE_QUESTION_ID,
        title: label,
        subtitle,
        group: 'Thread',
        icon: agentWorkbenchIcons['side-question'],
      })
    }
  }

  if (props.includeAgentTabs) {
    for (const kind of AGENT_WORKBENCH_ORDER) {
      const tab = canonicalAgentWorkbenchTab(kind)
      if (matchesQuery(tab)) out.push(launcherItem(tab, 'Agent'))
    }
  }

  // Counted Artifacts section (Interactive Mocks).
  if (props.uiMocks?.length) {
    const matchedMocks = props.uiMocks.filter(mock => {
      if (!q) return true
      const title = mock.title?.trim() || 'Interactive Mock'
      return `${title} ${mock.summary ?? ''} artifact mock`.toLowerCase().includes(q)
    })
    matchedMocks.forEach((mock, idx) => {
      const existingTabID = openMockTabByID.value.get(mock.id)
      out.push({
        id: existingTabID ? `${OPEN_EXISTING_PREFIX}${existingTabID}` : `${OPEN_UI_MOCK_PREFIX}${mock.id}`,
        title: mock.title?.trim() || 'Interactive Mock',
        ...(mock.summary ? { subtitle: mock.summary } : {}),
        ...(existingTabID ? { badge: 'Open', badgeTone: 'accent' as const } : {}),
        group: 'Artifacts',
        ...(idx === 0 ? { groupBadge: matchedMocks.length } : {}),
        icon: agentWorkbenchIcons['ui-mock'],
      })
    })
  }

  // Counted Side Questions section (existing side questions for this thread).
  if (props.sideQuestions?.length) {
    const matchedSQs = props.sideQuestions.filter(sq => {
      if (!q) return true
      const title = sq.title?.trim() || 'Side Question'
      return `${title} side question btw`.toLowerCase().includes(q)
    })
    matchedSQs.forEach((sq, idx) => {
      const existingTabID = openSideQuestionTabByID.value.get(sq.id)
      out.push({
        id: existingTabID ? `${OPEN_EXISTING_PREFIX}${existingTabID}` : `${OPEN_SIDE_QUESTION_PREFIX}${sq.id}`,
        title: sq.title?.trim() || 'Side Question',
        ...(existingTabID ? { badge: 'Open', badgeTone: 'accent' as const } : {}),
        group: 'Side Questions',
        ...(idx === 0 ? { groupBadge: matchedSQs.length } : {}),
        icon: MessageSquare,
      })
    })
  }

  // Counted Subagents section (tree-indented with semantic status tones).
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
      const iconTone = sub.status === 'running' ? 'accent' : sub.status === 'failed' ? 'danger' : sub.status === 'cancelled' ? 'muted' : 'success'
      const existingTabID = openSubagentTabByID.value.get(sub.id)
      out.push({
        id: existingTabID ? `${OPEN_EXISTING_PREFIX}${existingTabID}` : `${OPEN_SUBAGENT_PREFIX}${sub.id}`,
        title,
        meta: metaParts.join(' · '),
        ...(existingTabID ? { badge: 'Open', badgeTone: 'accent' as const } : {}),
        group: 'Subagents',
        ...(idx === 0 ? { groupBadge: matchedSubagents.length } : {}),
        ...(indent > 0 ? { indent } : {}),
        icon,
        iconTone,
        ...(sub.status === 'running' ? { iconClass: 'k-spin' } : {}),
      })
    })
  }

  // Fallback for open dynamic tabs not represented in the summary lists above.
  if (q) {
    const listedMockIDs = new Set((props.uiMocks ?? []).map(mock => mock.id))
    const listedSQIDs = new Set((props.sideQuestions ?? []).map(sq => sq.id))
    const listedSubagentIDs = new Set((props.subagents ?? []).map(sub => sub.id))
    for (const tab of props.tabs) {
      if (tab.kind !== 'side-question' && tab.kind !== 'ui-mock' && tab.kind !== 'subagent') continue
      if (tab.kind === 'ui-mock' && tab.uiMock?.uiId && listedMockIDs.has(tab.uiMock.uiId)) continue
      if (tab.kind === 'side-question' && tab.sideQuestion?.sessionId && listedSQIDs.has(tab.sideQuestion.sessionId)) continue
      if (tab.kind === 'subagent' && tab.subagent?.subagentId && listedSubagentIDs.has(tab.subagent.subagentId)) continue
      if (!matchesQuery(tab)) continue
      out.push({
        id: `${OPEN_EXISTING_PREFIX}${tab.id}`,
        title: tab.title,
        badge: 'Open',
        badgeTone: 'accent',
        group: tab.kind === 'ui-mock' ? 'Artifacts' : tab.kind === 'side-question' ? 'Side Questions' : 'Subagents',
        icon: tab.kind === 'side-question' ? MessageSquare : agentWorkbenchIcons[tab.kind],
      })
    }
  }

  // Subtle agent-settings fallback when searching for agent-admin keywords.
  if (q && !props.includeAgentTabs && props.canConfigureAgent && matchedAdminTab(q)) {
    out.push({
      id: CONFIGURE_AGENT_ID,
      title: configureAgentLabel.value,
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
    ? `No workbench tools or thread items match "${query.value.trim()}".`
    : 'Start a conversation to ask side questions or open previews and artifacts here.',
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
    search-label="Search workbench tools"
    :search-placeholder="searchPlaceholder"
    :suggested-items="suggestedItems"
    :empty-label="emptyLabel"
    @select-existing="selectExisting"
    @select="select"
    @dismiss="emit('dismiss')"
  >
    <template v-if="showConfigureButton" #search-actions>
      <button
        type="button"
        class="k-btn k-btn--ghost k-ai-launcher__configure-btn"
        :title="configureAgentLabel"
        :aria-label="configureAgentLabel"
        @click="emit('configure-agent', 'config')"
      >
        <SlidersHorizontal :size="14" :stroke-width="1.75" aria-hidden="true" />
        <span>Configure</span>
      </button>
    </template>
  </AIWorkbenchLauncher>
</template>
