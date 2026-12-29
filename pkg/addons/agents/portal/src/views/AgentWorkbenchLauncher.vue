<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { AlertCircle, ArrowUpRight, Ban, CheckCircle2, ChevronDown, GitMerge, GitPullRequest, GitPullRequestClosed, GitPullRequestDraft, Loader2, MessageSquare, Settings } from 'lucide-vue-next'
import AIWorkbenchLauncher from '@portal/agentkit/AIWorkbenchLauncher.vue'
import type { AIWorkbenchLauncherItemView } from '@portal/agentkit/ai'
import { formatPullRequestNumber, pullRequestStateLabel } from '../chat/reducer'
import type { TrackedPullRequest } from '../types'
import type { DelegatedSubagentGroupView } from '../chat/delegatedWorkbench'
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
  pullRequests?: readonly TrackedPullRequest[]
  subagents?: readonly SubagentLauncherSummary[]
  delegatedGroups?: readonly DelegatedSubagentGroupView[]
  includeAgentTabs?: boolean
  canConfigureAgent?: boolean
  supportsArtifacts?: boolean
}>(), {
  includeAgentTabs: false,
  canConfigureAgent: true,
  supportsArtifacts: true,
})

const emit = defineEmits<{
  select: [tab: AgentWorkbenchBuiltInTab]
  'select-existing-tab': [tabId: string]
  'new-side-question': []
  'open-side-question': [sessionId: string]
  'open-ui-mock': [uiId: string]
  'open-pull-request': [pr: TrackedPullRequest]
  'open-subagent': [subagentId: string]
  'open-delegated': []
  'configure-agent': [tab?: AgentBuiltInTab]
  'close-workbench': []
  dismiss: []
}>()

const NEW_SIDE_QUESTION_ID = '__new-side-question__'
const CONFIGURE_AGENT_PREFIX = '__configure-agent__:'
const EXPAND_SECTION_PREFIX = '__expand__:'
const OPEN_EXISTING_PREFIX = 'open-existing:'
const OPEN_SIDE_QUESTION_PREFIX = 'open-sq:'
const OPEN_UI_MOCK_PREFIX = 'open-ui:'
const OPEN_PR_PREFIX = 'open-pr:'
const OPEN_SUBAGENT_PREFIX = 'open-sa:'
const OPEN_DELEGATED_ID = '__open-delegated__'
const SECTION_CAP = 4

const ADMIN_KEYWORD_TAB_MAP: ReadonlyArray<{ keywords: readonly string[]; tab: AgentBuiltInTab }> = [
  { keywords: ['tool', 'mcp', 'connection'], tab: 'tools' },
  { keywords: ['schedule', 'trigger', 'automation', 'cron'], tab: 'automation' },
  { keywords: ['run', 'approval', 'activity'], tab: 'runs' },
  { keywords: ['skill'], tab: 'skills' },
  { keywords: ['config', 'instruction', 'model', 'setting', 'agent'], tab: 'config' },
]

const query = ref('')
const normalizedQuery = computed(() => query.value.trim().toLowerCase())
const expandedSections = ref<Set<string>>(new Set())

watch(() => props.active, active => {
  if (active) {
    query.value = ''
    expandedSections.value = new Set()
  }
}, { immediate: true })

const canDismiss = computed(() => props.tabs.some(tab => tab.id !== 'launcher'))

const searchPlaceholder = computed(() => {
  if (props.includeAgentTabs) {
    return props.projectName || props.hasEdgeWorkspace
      ? 'Filter project tools, agent settings, and subagents…'
      : 'Filter settings and subagents…'
  }
  if (props.projectName || props.hasEdgeWorkspace) {
    return props.supportsArtifacts
      ? 'Filter tools, artifacts, and subagents…'
      : 'Filter tools and subagents…'
  }
  return props.supportsArtifacts
    ? 'Filter artifacts, questions, and subagents…'
    : 'Filter questions and subagents…'
})

const searchLabel = computed(() =>
  searchPlaceholder.value.replace(/^Filter\b/, 'Search').replace(/…$/, ''),
)

const showConfigureButton = computed(() => !props.includeAgentTabs && props.canConfigureAgent)
const configureAgentLabel = computed(() =>
  props.agentName ? `${props.agentName} settings` : 'Agent settings',
)

const hasAnyUnfilteredItems = computed(() =>
  Boolean(
    props.projectName
    || props.hasEdgeWorkspace
    || props.canCreateSideQuestion
    || props.includeAgentTabs
    || props.uiMocks?.length
    || props.pullRequests?.length
    || props.sideQuestions?.length
    || props.subagents?.length
    || props.delegatedGroups?.length,
  ),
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

function matchedAdminTabs(q: string): AgentBuiltInTab[] {
  if (!q || q.length < 2) return []
  const matches: AgentBuiltInTab[] = []
  for (const entry of ADMIN_KEYWORD_TAB_MAP) {
    if (entry.keywords.some(keyword => keyword.startsWith(q) || q.includes(keyword))) {
      matches.push(entry.tab)
    }
  }
  return matches
}

function formatDuration(ms?: number): string | null {
  if (!ms || ms <= 0) return null
  const seconds = Math.round(ms / 1000)
  if (seconds < 1) return '<1s'
  if (seconds < 60) return `${seconds}s`
  if (seconds < 3600) {
    const mins = Math.floor(seconds / 60)
    const rem = seconds % 60
    return rem > 0 ? `${mins}m ${rem}s` : `${mins}m`
  }
  const hours = Math.floor(seconds / 3600)
  const mins = Math.floor((seconds % 3600) / 60)
  return mins > 0 ? `${hours}h ${mins}m` : `${hours}h`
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
    ...(isOpen ? { badge: 'Open', badgeTone: 'muted' as const, badgeSrPrefix: 'Currently' } : {}),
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

  if (props.includeAgentTabs) {
    for (const kind of AGENT_WORKBENCH_ORDER) {
      const tab = canonicalAgentWorkbenchTab(kind)
      if (matchesQuery(tab)) out.push(launcherItem(tab, 'Agent'))
    }
  }

  if (props.delegatedGroups?.length) {
    const workerCount = props.delegatedGroups.reduce((acc, g) => acc + g.children.length, 0)
    if (!q || 'delegated workers subagents pull request'.includes(q)) {
      const existingOpen = openTabIDs.value.has('delegated')
      out.push({
        id: existingOpen ? `${OPEN_EXISTING_PREFIX}delegated` : OPEN_DELEGATED_ID,
        title: 'Delegated',
        subtitle: `${workerCount} ${workerCount === 1 ? 'worker' : 'workers'} across ${props.delegatedGroups.length} ${props.delegatedGroups.length === 1 ? 'group' : 'groups'}`,
        ...(existingOpen ? { badge: 'Open', badgeTone: 'muted' as const, badgeSrPrefix: 'Currently' } : {}),
        group: 'Delegated',
        groupBadge: workerCount,
        icon: agentWorkbenchIcons.delegated,
      })
    }
  }

  // Counted Artifacts section (Interactive Mocks), capped when unfiltered.
  if (props.uiMocks?.length) {
    const matchedMocks = props.uiMocks.filter(mock => {
      if (!q) return true
      const title = mock.title?.trim() || 'Interactive Mock'
      return `${title} ${mock.summary ?? ''} artifact mock`.toLowerCase().includes(q)
    })
    const capped = !q && !expandedSections.value.has('artifacts') && matchedMocks.length > SECTION_CAP
    const visibleMocks = capped ? matchedMocks.slice(0, SECTION_CAP) : matchedMocks
    visibleMocks.forEach((mock, idx) => {
      const existingTabID = openMockTabByID.value.get(mock.id)
      out.push({
        id: existingTabID ? `${OPEN_EXISTING_PREFIX}${existingTabID}` : `${OPEN_UI_MOCK_PREFIX}${mock.id}`,
        title: mock.title?.trim() || 'Interactive Mock',
        ...(mock.summary ? { subtitle: mock.summary } : {}),
        ...(existingTabID ? { badge: 'Open', badgeTone: 'muted' as const, badgeSrPrefix: 'Currently' } : {}),
        group: 'Artifacts',
        ...(idx === 0 ? { groupBadge: matchedMocks.length } : {}),
        icon: agentWorkbenchIcons['ui-mock'],
      })
    })
    if (capped) {
      out.push({
        id: `${EXPAND_SECTION_PREFIX}artifacts`,
        title: `Show all ${matchedMocks.length} artifacts`,
        group: 'Artifacts',
        icon: ChevronDown,
        subtle: true,
        trailing: 'none',
      })
    }
  }

  // Counted Pull Requests section, capped when unfiltered.
  if (props.pullRequests?.length) {
    const matchedPRs = props.pullRequests.filter(pr => {
      if (!q) return true
      const num = formatPullRequestNumber(pr)
      const stateLabel = pullRequestStateLabel(pr.state) ?? ''
      return `${num} ${pr.number} ${pr.title ?? ''} ${pr.owner}/${pr.repo} ${stateLabel} pull request pr`.toLowerCase().includes(q)
    })
    const capped = !q && !expandedSections.value.has('pull-requests') && matchedPRs.length > SECTION_CAP
    const visiblePRs = capped ? matchedPRs.slice(0, SECTION_CAP) : matchedPRs
    visiblePRs.forEach((pr, idx) => {
      const num = formatPullRequestNumber(pr)
      const cleanTitle = pr.title?.trim() || ''
      const repo = `${pr.owner}/${pr.repo}`
      const icon = pr.state === 'merged'
        ? GitMerge
        : pr.state === 'closed'
          ? GitPullRequestClosed
          : pr.state === 'draft'
            ? GitPullRequestDraft
            : GitPullRequest
      const iconTone = pr.state === 'merged'
        ? 'accent'
        : pr.state === 'open'
          ? 'success'
          : pr.state === 'closed'
            ? 'danger'
            : 'muted'
      out.push({
        id: `${OPEN_PR_PREFIX}${pr.key}`,
        title: cleanTitle ? `${num} ${cleanTitle}` : `${num} ${repo}`,
        ...(cleanTitle ? { subtitle: repo } : {}),
        ...(pullRequestStateLabel(pr.state) ? { meta: pullRequestStateLabel(pr.state) } : {}),
        group: 'Pull Requests',
        ...(idx === 0 ? { groupBadge: matchedPRs.length } : {}),
        icon,
        iconTone,
        trailing: 'external',
      })
    })
    if (capped) {
      out.push({
        id: `${EXPAND_SECTION_PREFIX}pull-requests`,
        title: `Show all ${matchedPRs.length} pull requests`,
        group: 'Pull Requests',
        icon: ChevronDown,
        subtle: true,
        trailing: 'none',
      })
    }
  }

  // Unified Side Questions section ("New Side Question" + existing side questions).
  const matchedSQs = (props.sideQuestions ?? []).filter(sq => {
    if (!q) return true
    const title = sq.title?.trim() || 'Side Question'
    return `${title} side question btw`.toLowerCase().includes(q)
  })
  const showNewSQ = Boolean(
    props.canCreateSideQuestion
    && (!q || 'new side question ask a quick question without interrupting the chat btw'.includes(q)),
  )
  if (showNewSQ) {
    out.push({
      id: NEW_SIDE_QUESTION_ID,
      title: 'New Side Question',
      subtitle: 'Ask a quick question without interrupting the chat',
      group: 'Side Questions',
      ...(matchedSQs.length > 0 ? { groupBadge: matchedSQs.length } : {}),
      icon: agentWorkbenchIcons['side-question'],
    })
  }
  if (matchedSQs.length) {
    const capped = !q && !expandedSections.value.has('side-questions') && matchedSQs.length > SECTION_CAP
    const visibleSQs = capped ? matchedSQs.slice(0, SECTION_CAP) : matchedSQs
    visibleSQs.forEach((sq, idx) => {
      const existingTabID = openSideQuestionTabByID.value.get(sq.id)
      out.push({
        id: existingTabID ? `${OPEN_EXISTING_PREFIX}${existingTabID}` : `${OPEN_SIDE_QUESTION_PREFIX}${sq.id}`,
        title: sq.title?.trim() || 'Side Question',
        ...(existingTabID ? { badge: 'Open', badgeTone: 'muted' as const, badgeSrPrefix: 'Currently' } : {}),
        group: 'Side Questions',
        ...(!showNewSQ && idx === 0 ? { groupBadge: matchedSQs.length } : {}),
        icon: MessageSquare,
      })
    })
    if (capped) {
      out.push({
        id: `${EXPAND_SECTION_PREFIX}side-questions`,
        title: `Show all ${matchedSQs.length} side questions`,
        group: 'Side Questions',
        icon: ChevronDown,
        subtle: true,
        trailing: 'none',
      })
    }
  }

  // Counted Subagents section (tree-indented with semantic status tones), capped when unfiltered.
  if (props.subagents?.length) {
    const ordered = orderedSubagents(props.subagents)
    const matchedSubagents = ordered.filter(({ sub }) => {
      if (!q) return true
      const title = sub.role.trim() || sub.agentType?.trim() || 'Subagent'
      const statusLabel = sub.status === 'running' ? 'Running' : sub.status === 'failed' ? 'Failed' : sub.status === 'cancelled' ? 'Stopped' : 'Completed'
      return `${title} ${sub.agentType ?? ''} ${statusLabel} subagent`.toLowerCase().includes(q)
    })
    const capped = !q && !expandedSections.value.has('subagents') && matchedSubagents.length > SECTION_CAP
    const visibleSubagents = capped ? matchedSubagents.slice(0, SECTION_CAP) : matchedSubagents
    visibleSubagents.forEach(({ sub, indent }, idx) => {
      const title = sub.role.trim() || sub.agentType?.trim() || 'Subagent'
      const statusLabel = sub.status === 'running' ? 'Running' : sub.status === 'failed' ? 'Failed' : sub.status === 'cancelled' ? 'Stopped' : 'Completed'
      const metaParts = [statusLabel]
      if (sub.stepCount > 0) metaParts.push(`${sub.stepCount} ${sub.stepCount === 1 ? 'step' : 'steps'}`)
      const duration = formatDuration(sub.durationMS)
      if (duration) metaParts.push(duration)
      const icon = sub.status === 'running' ? Loader2 : sub.status === 'failed' ? AlertCircle : sub.status === 'cancelled' ? Ban : CheckCircle2
      const iconTone = sub.status === 'running' ? 'accent' : sub.status === 'failed' ? 'danger' : sub.status === 'cancelled' ? 'muted' : 'success'
      const existingTabID = openSubagentTabByID.value.get(sub.id)
      out.push({
        id: existingTabID ? `${OPEN_EXISTING_PREFIX}${existingTabID}` : `${OPEN_SUBAGENT_PREFIX}${sub.id}`,
        title,
        meta: metaParts.join(' · '),
        ...(existingTabID ? { badge: 'Open', badgeTone: 'muted' as const, badgeSrPrefix: 'Currently' } : {}),
        group: 'Subagents',
        ...(idx === 0 ? { groupBadge: matchedSubagents.length } : {}),
        ...(indent > 0 ? { indent } : {}),
        icon,
        iconTone,
        ...(sub.status === 'running' ? { iconClass: 'k-spin' } : {}),
      })
    })
    if (capped) {
      out.push({
        id: `${EXPAND_SECTION_PREFIX}subagents`,
        title: `Show all ${matchedSubagents.length} subagents`,
        group: 'Subagents',
        icon: ChevronDown,
        subtle: true,
        trailing: 'none',
      })
    }
  }

  // Fallback for open dynamic tabs not represented in the summary lists above.
  if (q) {
    const listedMockIDs = new Set((props.uiMocks ?? []).map(mock => mock.id))
    const listedSQIDs = new Set((props.sideQuestions ?? []).map(sq => sq.id))
    const listedSubagentIDs = new Set((props.subagents ?? []).map(sub => sub.id))
    for (const tab of props.tabs) {
      if (tab.kind !== 'side-question' && tab.kind !== 'ui-mock' && tab.kind !== 'subagent' && tab.kind !== 'attachment') continue
      if (tab.kind === 'ui-mock' && tab.uiMock?.uiId && listedMockIDs.has(tab.uiMock.uiId)) continue
      if (tab.kind === 'side-question' && tab.sideQuestion?.sessionId && listedSQIDs.has(tab.sideQuestion.sessionId)) continue
      if (tab.kind === 'subagent' && tab.subagent?.subagentId && listedSubagentIDs.has(tab.subagent.subagentId)) continue
      if (!matchesQuery(tab)) continue
      out.push({
        id: `${OPEN_EXISTING_PREFIX}${tab.id}`,
        title: tab.title,
        badge: 'Open',
        badgeTone: 'muted',
        badgeSrPrefix: 'Currently',
        group: tab.kind === 'ui-mock'
          ? 'Artifacts'
          : tab.kind === 'side-question'
            ? 'Side Questions'
            : tab.kind === 'attachment'
              ? 'Attachments'
              : 'Subagents',
        icon: tab.kind === 'side-question' ? MessageSquare : agentWorkbenchIcons[tab.kind],
      })
    }
  }

  // Multi-match canonical agent-settings deep links when searching for agent-admin keywords.
  if (q && !props.includeAgentTabs && props.canConfigureAgent) {
    for (const tab of matchedAdminTabs(q)) {
      const canonical = canonicalAgentWorkbenchTab(tab)
      out.push({
        id: `${CONFIGURE_AGENT_PREFIX}${tab}`,
        title: canonical.title,
        ...(canonical.subtitle ? { subtitle: canonical.subtitle } : {}),
        meta: 'Agent settings',
        group: 'Agent',
        icon: agentWorkbenchIcons[tab],
        trailing: 'external',
      })
    }
  }

  return out
})

const emptyLabel = computed(() =>
  normalizedQuery.value
    ? `No workbench tools or thread items match "${query.value.trim()}".`
    : 'Nothing to open here yet. Artifacts, side questions, subagents, and project tools appear as you work.',
)

const allKnownTabs: readonly AgentWorkbenchBuiltInTab[] = [...PROJECT_WORKBENCH_ORDER, ...AGENT_WORKBENCH_ORDER, 'delegated']

function selectExisting(id: string): void {
  if ((allKnownTabs as readonly string[]).includes(id)) {
    emit('select', id as AgentWorkbenchBuiltInTab)
    return
  }
  emit('select-existing-tab', id)
}

function select(id: string): void {
  if (id.startsWith(EXPAND_SECTION_PREFIX)) {
    const key = id.slice(EXPAND_SECTION_PREFIX.length)
    if (key) {
      const next = new Set(expandedSections.value)
      next.add(key)
      expandedSections.value = next
    }
    return
  }
  if (id.startsWith(CONFIGURE_AGENT_PREFIX)) {
    const tab = id.slice(CONFIGURE_AGENT_PREFIX.length) as AgentBuiltInTab
    emit('configure-agent', tab || 'config')
    return
  }
  if (id === OPEN_DELEGATED_ID) {
    emit('open-delegated')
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
  if (id.startsWith(OPEN_PR_PREFIX)) {
    const prKey = id.slice(OPEN_PR_PREFIX.length)
    const match = props.pullRequests?.find(pr => pr.key === prKey)
    if (match) emit('open-pull-request', match)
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
    :show-search="hasAnyUnfilteredItems"
    :can-dismiss="canDismiss"
    :search-label="searchLabel"
    :search-placeholder="searchPlaceholder"
    :suggested-items="suggestedItems"
    :empty-label="emptyLabel"
    @select-existing="selectExisting"
    @select="select"
    @dismiss="emit('dismiss')"
  >
    <template v-if="showConfigureButton && hasAnyUnfilteredItems" #search-actions>
      <button
        type="button"
        class="k-btn k-btn--ghost k-ai-launcher__configure-btn"
        :title="`Open ${configureAgentLabel} (leaves current thread)`"
        :aria-label="`${configureAgentLabel} (opens agent page)`"
        @click="emit('configure-agent', 'config')"
      >
        <Settings class="k-ai-launcher__configure-icon" :size="15" :stroke-width="1.75" aria-hidden="true" />
        <span class="k-ai-launcher__configure-label">{{ configureAgentLabel }}</span>
        <ArrowUpRight class="k-ai-launcher__configure-arrow" :size="13" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </template>
    <template v-if="!query" #empty-actions>
      <button
        type="button"
        class="k-btn k-btn--ghost"
        @click="emit('close-workbench')"
      >
        Close workbench
      </button>
      <button
        v-if="showConfigureButton"
        type="button"
        class="k-btn k-btn--ghost k-ai-launcher__configure-btn"
        :title="`Open ${configureAgentLabel} (leaves current thread)`"
        :aria-label="`${configureAgentLabel} (opens agent page)`"
        @click="emit('configure-agent', 'config')"
      >
        <span>{{ configureAgentLabel }}</span>
        <ArrowUpRight :size="13" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </template>
  </AIWorkbenchLauncher>
</template>
