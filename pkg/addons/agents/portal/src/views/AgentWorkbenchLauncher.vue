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

const props = defineProps<{
  tabs: readonly AgentWorkbenchTabDescriptor[]
  active?: boolean
  projectName?: string
  agentName?: string
}>()

const emit = defineEmits<{
  select: [tab: AgentWorkbenchBuiltInTab]
}>()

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

function select(id: string): void {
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
    @select-existing="select"
    @select="select"
  />
</template>
