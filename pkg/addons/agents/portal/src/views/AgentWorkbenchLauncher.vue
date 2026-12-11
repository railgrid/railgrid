<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import AIWorkbenchLauncher from '@portal/agentkit/AIWorkbenchLauncher.vue'
import type { AIWorkbenchLauncherItemView } from '@portal/agentkit/ai'
import {
  AGENT_WORKBENCH_ORDER,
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

const props = defineProps<{
  tabs: readonly AgentWorkbenchTabDescriptor[]
  active?: boolean
  projectName?: string
  agentName?: string
  canCreateSideQuestion?: boolean
  sideQuestions?: readonly SideQuestionLauncherSummary[]
}>()

const emit = defineEmits<{
  select: [tab: AgentWorkbenchBuiltInTab]
  'select-existing-tab': [tabId: string]
  'new-side-question': []
  'open-side-question': [sessionId: string]
}>()

const NEW_SIDE_QUESTION_ID = '__new-side-question__'
const OPEN_SIDE_QUESTION_PREFIX = 'open-sq:'

const query = ref('')
const normalizedQuery = computed(() => query.value.trim().toLowerCase())

watch(() => props.active, active => {
  if (active) query.value = ''
}, { immediate: true })

const existingTabs = computed<AIWorkbenchLauncherItemView[]>(() => props.tabs
  .filter(tab => tab.kind !== 'launcher' && (props.projectName || !tab.projectOnly) && matchesQuery(tab))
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
  }
  const agentGroup = props.projectName ? `Agent (${props.agentName || 'Assistant'})` : undefined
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
