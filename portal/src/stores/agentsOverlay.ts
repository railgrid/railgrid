// The console's Agents surfaces: the overlay panel any page of a workspace can
// open (components/AgentsOverlay.vue) and the workspace home's composer
// (components/DashboardAgentComposer.vue). Both exist only where the
// workspace has bound the agents add-on with pages. They share the person's
// choice of agent, kept per workspace in this browser (a convenience: a
// blocked or cleared storage just asks again), and the workspace's agents,
// read as the signed-in person.

import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { authFetch } from '@/auth/session'
import { useAddonsStore } from './addons'
import { useTenantStore } from './tenant'

export const AGENTS_ADDON = 'agents'
const AGENTS_API = 'apis/agents.ai.railgrid.ai/v1alpha1/agents'
const STORAGE_PREFIX = 'railgrid:agents-overlay:agent:'

export interface AgentChoice {
  name: string
  displayName: string
}

function storageKey(scope: string): string {
  return STORAGE_PREFIX + scope
}

function readChoice(scope: string): string | null {
  try {
    return localStorage.getItem(storageKey(scope))
  } catch {
    return null
  }
}

function writeChoice(scope: string, name: string): void {
  try {
    localStorage.setItem(storageKey(scope), name)
  } catch {
    // A convenience only: without storage the choice lasts this page.
  }
}

export const useAgentsOverlayStore = defineStore('agentsOverlay', () => {
  const tenant = useTenantStore()
  const addons = useAddonsStore()

  const open = ref(false)
  const choices = ref<Record<string, string>>({})
  const agents = ref<AgentChoice[]>([])
  const agentsScope = ref('')
  const agentsLoading = ref(false)
  const agentsError = ref('')
  let generation = 0

  // scope is the workspace, as "<organization>:<workspace>".
  const scope = computed(() => tenant.orgUUID && tenant.activeWorkspace ? `${tenant.orgUUID}:${tenant.activeWorkspace.uuid}` : '')
  const cluster = computed(() => tenant.activeWorkspace?.clusterName ?? '')
  // available: the catalog has answered for this workspace, and it has bound
  // the agents add-on with pages.
  const available = computed(() => !!scope.value && !!cluster.value && addons.loaded && addons.scope === scope.value &&
    addons.withPages.some(row => row.name === AGENTS_ADDON))

  const agent = computed<string | null>(() => {
    const key = scope.value
    if (!key) return null
    return choices.value[key] ?? readChoice(key)
  })

  function select(name: string): void {
    const key = scope.value
    if (!key || !name) return
    choices.value = { ...choices.value, [key]: name }
    writeChoice(key, name)
  }

  // loadAgents lists the workspace's agents, as the signed-in person.
  async function loadAgents(): Promise<void> {
    const key = scope.value
    const clusterName = cluster.value
    if (!key || !clusterName) return
    if (agentsScope.value !== key) agents.value = []
    agentsScope.value = key
    const revision = ++generation
    agentsLoading.value = true
    agentsError.value = ''
    try {
      const response = await authFetch(`/clusters/${encodeURIComponent(clusterName)}/${AGENTS_API}`)
      if (revision !== generation) return
      if (!response.ok) throw new Error(`Could not list agents (HTTP ${response.status}).`)
      const list = (await response.json()) as { items?: { metadata?: { name?: string }; spec?: { displayName?: string } }[] }
      if (revision !== generation) return
      agents.value = (list.items ?? [])
        .map(item => ({ name: item.metadata?.name ?? '', displayName: item.spec?.displayName?.trim() || item.metadata?.name || '' }))
        .filter(item => !!item.name)
        .sort((a, b) => a.displayName.localeCompare(b.displayName))
    } catch (e) {
      if (revision !== generation) return
      agentsError.value = e instanceof Error ? e.message : 'Could not list agents.'
    } finally {
      if (revision === generation) agentsLoading.value = false
    }
  }

  function openOverlay(): void {
    if (available.value) open.value = true
  }

  // drafts counts the drafts offered to the overlay (an add-on page's
  // askAssistant, chatHandoff.ts): each one opens the overlay afresh, so
  // the chat takes it even when the panel was already open.
  const drafts = ref(0)

  function openWithDraft(): void {
    if (!available.value) return
    drafts.value++
    open.value = true
  }

  function close(): void {
    open.value = false
  }

  return { open, drafts, agent, agents, agentsScope, agentsLoading, agentsError, scope, cluster, available, select, loadAgents, openOverlay, openWithDraft, close }
})
