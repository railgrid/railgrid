<!--
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
-->

<!--
  Workspace Home canvas: floating faded Railgrid Hexagon mark, personalized
  greeting, borderless branch-out links to core workspace experiences (App
  Studio, Documents/Slides/Sheets when bound, plus platform add-ons and MCP),
  and the standard Railgrid chat composer. Submitting hands the prompt straight
  into the full Agent chat view; selecting a supporting add-on opens that
  experience with the Agents side panel expanded. When the Agents side panel was
  open on another page, navigating to Workspace Home steps the panel aside
  without closing it and surfaces a subtle Resume pill beneath the greeting to
  promote the paused thread into full view or dismiss it.
-->
<script setup lang="ts">
import { computed, ref, useId, watch, type Component } from 'vue'
import { useRouter } from 'vue-router'
import {
  ArrowRight,
  ArrowUpRight,
  Bot,
  Boxes,
  FileText,
  GitBranch,
  Network,
  PanelsTopLeft,
  Presentation,
  Table,
  Terminal,
  X,
} from 'lucide-vue-next'
import AIComposer from '@/agentkit/AIComposer.vue'
import AIPrimaryAction from '@/agentkit/AIPrimaryAction.vue'
import AIConversationComposer from '@/agentkit/AIConversationComposer.vue'
import AIAgentModelMenu, { type AIAgentMenuChoice, type AIModelMenuChoice } from '@/agentkit/AIAgentModelMenu.vue'
import type { AgentKitComposerPart, AgentKitSkill, AgentKitSlashCommand } from '@/agentkit/composer'
import { detectAIModelBrand } from '@/agentkit/modelBrand'
import {
  effectiveEffortForModel,
  isUnsupportedReasoningEffort,
  normalizeReasoningEffortMap,
  reasoningEffortLabel,
  reasoningOptionsForModel,
} from '@/agentkit/modelReasoning'
import { authFetch } from '@/auth/session'
import { coreAddonScript, loadAddonScript } from '@/addons/addonScript'
import { chatHandoffKey, offerChatHandoff } from '@/addons/chatHandoff'
import { ensureWorkspaceAgent } from '@/addons/studioAgentBootstrap'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { AGENTS_ADDON, useAgentsOverlayStore } from '@/stores/agentsOverlay'
import { useAddonsStore } from '@/stores/addons'
import { useAuthStore } from '@/stores/auth'

const router = useRouter()
const auth = useAuthStore()
const addons = useAddonsStore()
const overlay = useAgentsOverlayStore()
const { scopePath } = useScopedNavigation()

watch(() => overlay.available, available => {
  if (available) void loadAddonScript(coreAddonScript(AGENTS_ADDON)).catch(() => {})
}, { immediate: true })

const markGradientId = `rg-home-mark-${useId()}`
const input = ref<InstanceType<typeof AIConversationComposer> | null>(null)
const draft = ref('')
const contentParts = ref<AgentKitComposerPart[]>([])
const selectedSkills = ref<AgentKitSkill[]>([])
interface WorkspaceModelItem {
  metadata: { name: string }
  spec?: {
    displayName?: string
    providerRef?: { name?: string }
    model?: string
    reasoningEffort?: string
  }
}

interface WorkspaceModelProviderItem {
  metadata: { name: string }
  spec?: { type?: string }
}

const enabledSkills = ref<AgentKitSkill[]>([])
const skillsSupported = ref(true)
const workspaceModels = ref<WorkspaceModelItem[]>([])
const workspaceModelProviders = ref<WorkspaceModelProviderItem[]>([])
const draftModel = ref('')
const draftReasoningEffortByModel = ref<Record<string, string>>({})
const sending = ref(false)
const sendError = ref('')
let skillCatalogSerial = 0
let modelCatalogSerial = 0

watch(() => auth.isAuthenticated, authed => {
  if (authed) void auth.fetchSelf()
}, { immediate: true })

watch(() => overlay.scope, () => {
  draft.value = ''
  contentParts.value = []
  selectedSkills.value = []
  draftModel.value = ''
  draftReasoningEffortByModel.value = {}
  if (overlay.available) void overlay.loadAgents()
}, { immediate: true })
watch(() => overlay.available, available => { if (available) void overlay.loadAgents() })

function firstNameOf(displayName?: string | null, email?: string | null): string {
  const cleanName = displayName?.trim() ?? ''
  if (cleanName && !cleanName.includes('@')) {
    const first = cleanName.split(/\s+/)[0]
    if (first) return first
  }
  const cleanEmail = email?.trim() ?? ''
  const at = cleanEmail.indexOf('@')
  if (at > 0) {
    const segment = cleanEmail.slice(0, at).split(/[._+-]/)[0]
    if (segment && /[a-zA-Z]/.test(segment)) {
      return segment.charAt(0).toUpperCase() + segment.slice(1)
    }
  }
  return ''
}

const userName = computed(() =>
  firstNameOf(auth.self?.displayName, auth.self?.email || auth.user?.email))

const greeting = computed(() =>
  userName.value ? `Good to see you, ${userName.value}. What's next?` : "Good to see you. What's next?")

const agentsReady = computed(() => overlay.agentsScope === overlay.scope && !overlay.agentsLoading)
// Option 2 routes every Home prompt as a new thread using the remembered or first agent.
const agent = computed(() => {
  const chosen = overlay.agent
  if (chosen && overlay.agents.some(a => a.name === chosen)) return chosen
  return overlay.agents[0]?.name ?? ''
})
const activeAgentChoice = computed(() => overlay.agents.find(a => a.name === agent.value))
const agentLabel = computed(() => activeAgentChoice.value?.displayName || agent.value || 'Railgrid Studio')
const homeAgentChoices = computed<AIAgentMenuChoice[]>(() =>
  overlay.agents.map(ag => {
    const modelCR = ag.defaultModel ? workspaceModels.value.find(m => m.metadata?.name === ag.defaultModel) : undefined
    const providerName = modelCR?.spec?.providerRef?.name
    const provider = providerName ? workspaceModelProviders.value.find(p => p.metadata?.name === providerName) : undefined
    return {
      name: ag.name,
      displayName: ag.displayName || ag.name,
      runtimeType: ag.runtimeType,
      defaultModelLabel: modelCR?.spec?.displayName?.trim() || ag.defaultModel || '',
      brand: detectAIModelBrand({
        providerType: provider?.spec?.type,
        modelID: modelCR?.spec?.model,
        modelName: ag.defaultModel,
      }),
    }
  }),
)
const homeMenuModels = computed<AIModelMenuChoice[]>(() => {
  if (!activeAgentChoice.value || activeAgentChoice.value.runtimeType === 'Harness') return []
  const allowed = activeAgentChoice.value.models ?? []
  const defaultName = activeAgentChoice.value.defaultModel || allowed[0] || ''
  return allowed.map(id => {
    const modelCR = workspaceModels.value.find(m => m.metadata?.name === id)
    const providerName = modelCR?.spec?.providerRef?.name
    const provider = providerName ? workspaceModelProviders.value.find(p => p.metadata?.name === providerName) : undefined
    const modelID = modelCR?.spec?.model || id
    const effortOptions = reasoningOptionsForModel({ providerType: provider?.spec?.type, modelID })
    const effort = effectiveEffortForModel(draftReasoningEffortByModel.value, id)
    const baseline = modelCR?.spec?.reasoningEffort?.trim()
    return {
      id,
      name: modelCR?.spec?.displayName?.trim() || id,
      model: modelID,
      brand: detectAIModelBrand({ providerType: provider?.spec?.type, modelID, modelName: id }),
      default: id === defaultName,
      defaultEffortLabel: baseline ? reasoningEffortLabel(baseline) : '',
      effort,
      effortOptions,
      resetRequired: isUnsupportedReasoningEffort(effort, effortOptions),
    }
  })
})
const pickerModels = computed(() => homeMenuModels.value)
const showModelReasoningPicker = computed(() => pickerModels.value.length > 0)
const showHomeUnifiedMenu = computed(() => showModelReasoningPicker.value || homeAgentChoices.value.length > 0)
const selectedModelID = computed(() => {
  const chosen = draftModel.value.trim()
  if (chosen && pickerModels.value.some(m => m.id === chosen)) return chosen
  return activeAgentChoice.value?.defaultModel || pickerModels.value[0]?.id || ''
})

function selectHomeAgent(agentName: string): void {
  const clean = agentName.trim()
  if (!clean || clean === agent.value) return
  overlay.select(clean)
}

function selectHomeModel(id: string): void {
  const clean = id.trim()
  if (!clean || !pickerModels.value.some(m => m.id === clean)) return
  draftModel.value = clean === (activeAgentChoice.value?.defaultModel || '') ? '' : clean
}

function selectHomeModelAndEffort(detail: { modelID: string; effort: string }): void {
  const cleanID = detail.modelID.trim()
  if (!cleanID || !pickerModels.value.some(m => m.id === cleanID)) return
  draftModel.value = cleanID === (activeAgentChoice.value?.defaultModel || '') ? '' : cleanID
  const next = { ...draftReasoningEffortByModel.value }
  const cleanEffort = detail.effort.trim()
  if (cleanEffort) next[cleanID] = cleanEffort
  else delete next[cleanID]
  draftReasoningEffortByModel.value = normalizeReasoningEffortMap(next)
}

function openConfigureAgent(): void {
  if (!agent.value) return
  void router.push(scopePath(`/addons/agents/agents/${encodeURIComponent(agent.value)}/config`))
}

watch(agent, (next, prev) => {
  if (prev && next !== prev) {
    draftModel.value = ''
    draftReasoningEffortByModel.value = {}
  }
})
const skillsAvailable = computed(() => Boolean(agent.value) && skillsSupported.value)
const composerCommands = computed<AgentKitSlashCommand[]>(() =>
  skillsAvailable.value
    ? [{ id: 'skill', label: 'Skill', description: 'Attach an enabled skill to this turn' }]
    : [],
)
const canSend = computed(() => (!!draft.value.trim() || selectedSkills.value.length > 0) && !sending.value && !!overlay.cluster)
const hasPausedSideChat = computed(() => overlay.available && overlay.open)
const pausedSession = computed(() => overlay.activeSession)
const pausedSessionAgent = computed(() => pausedSession.value?.agent || agent.value)
const pausedSessionAgentLabel = computed(() => {
  const name = pausedSessionAgent.value
  const found = overlay.agents.find(a => a.name === name)
  return found?.displayName || name || agentLabel.value
})
const pausedSessionLabel = computed(() => {
  const title = pausedSession.value?.title?.trim()
  if (title) return `Resume “${title}”`
  return `Continue side chat with ${pausedSessionAgentLabel.value}`
})

async function loadAgentSkills(clusterName: string, agentName: string): Promise<void> {
  const serial = ++skillCatalogSerial
  if (!clusterName || !agentName || !overlay.available) {
    enabledSkills.value = []
    skillsSupported.value = true
    return
  }
  try {
    const url = `/clusters/${encodeURIComponent(clusterName)}/apis/agents.ai.railgrid.ai/v1alpha1/agents/${encodeURIComponent(agentName)}/skill-catalog`
    const response = await authFetch(url)
    if (serial !== skillCatalogSerial || overlay.cluster !== clusterName || agent.value !== agentName) return
    if (!response.ok) {
      enabledSkills.value = []
      skillsSupported.value = true
      return
    }
    const payload = (await response.json()) as {
      skills?: Array<{ id?: string; name?: string; description?: string; scope?: string; icon?: string; enabled?: boolean }>
      inputCapabilities?: { skills?: boolean }
    }
    if (serial !== skillCatalogSerial || overlay.cluster !== clusterName || agent.value !== agentName) return
    skillsSupported.value = payload.inputCapabilities?.skills !== false
    enabledSkills.value = skillsSupported.value
      ? (payload.skills ?? [])
        .filter(skill => skill.enabled !== false && typeof skill.id === 'string' && skill.id)
        .map(skill => ({
          id: skill.id!,
          name: skill.name || skill.id!,
          description: skill.description || '',
          scope: skill.scope === 'system' || skill.scope === 'addon' ? skill.scope : 'workspace',
          ...(typeof skill.icon === 'string' && skill.icon ? { icon: skill.icon } : {}),
          enabled: true,
        }))
      : []
    const allowedIDs = new Set(enabledSkills.value.map(skill => skill.id))
    if (!skillsSupported.value) {
      if (selectedSkills.value.length) selectedSkills.value = []
      if (contentParts.value.some(part => part.type === 'skill')) {
        contentParts.value = contentParts.value.filter(part => part.type !== 'skill')
      }
    } else if (selectedSkills.value.some(skill => !allowedIDs.has(skill.id))) {
      selectedSkills.value = selectedSkills.value.filter(skill => allowedIDs.has(skill.id))
      contentParts.value = contentParts.value.filter(part => part.type !== 'skill' || allowedIDs.has(part.skillID))
    }
  } catch {
    if (serial !== skillCatalogSerial || overlay.cluster !== clusterName || agent.value !== agentName) return
    enabledSkills.value = []
    skillsSupported.value = true
  }
}

async function loadWorkspaceModels(clusterName: string): Promise<void> {
  const serial = ++modelCatalogSerial
  if (!clusterName || !overlay.available) {
    workspaceModels.value = []
    workspaceModelProviders.value = []
    return
  }
  try {
    const [modelsRes, providersRes] = await Promise.allSettled([
      authFetch(`/clusters/${encodeURIComponent(clusterName)}/apis/ai.railgrid.ai/v1alpha1/models`),
      authFetch(`/clusters/${encodeURIComponent(clusterName)}/apis/ai.railgrid.ai/v1alpha1/modelproviders`),
    ])
    if (serial !== modelCatalogSerial || overlay.cluster !== clusterName) return
    if (modelsRes.status === 'fulfilled' && modelsRes.value.ok) {
      const data = (await modelsRes.value.json()) as { items?: WorkspaceModelItem[] }
      workspaceModels.value = Array.isArray(data.items) ? data.items : []
    } else {
      workspaceModels.value = []
    }
    if (providersRes.status === 'fulfilled' && providersRes.value.ok) {
      const data = (await providersRes.value.json()) as { items?: WorkspaceModelProviderItem[] }
      workspaceModelProviders.value = Array.isArray(data.items) ? data.items : []
    } else {
      workspaceModelProviders.value = []
    }
  } catch {
    if (serial !== modelCatalogSerial || overlay.cluster !== clusterName) return
    workspaceModels.value = []
    workspaceModelProviders.value = []
  }
}

watch([() => overlay.cluster, agent, () => overlay.available], ([clusterName, agentName]) => {
  void loadAgentSkills(clusterName, agentName)
}, { immediate: true })
watch([() => overlay.cluster, () => overlay.available], ([clusterName]) => {
  void loadWorkspaceModels(clusterName)
}, { immediate: true })

interface WorkspaceAction {
  key: string
  addon?: string
  label: string
  path: string
  icon: Component
  priority: 'core' | 'platform'
  expandOverlay?: boolean
}

const actionDefinitions: WorkspaceAction[] = [
  { key: 'apps', addon: 'agents', label: 'Browse app projects', path: '/addons/agents/projects', icon: PanelsTopLeft, priority: 'core' },
  { key: 'agents', addon: 'agents', label: 'Manage agents and automations', path: '/addons/agents', icon: Bot, priority: 'core' },
  { key: 'documents', addon: 'documents', label: 'Draft a collaborative document or spec', path: '/addons/documents', icon: FileText, priority: 'core', expandOverlay: true },
  { key: 'slides', addon: 'slides', label: 'Create a slide deck', path: '/addons/slides', icon: Presentation, priority: 'core', expandOverlay: true },
  { key: 'sheets', addon: 'sheets', label: 'Start a live data sheet or tracker', path: '/addons/sheets', icon: Table, priority: 'core', expandOverlay: true },
  { key: 'edges', addon: 'edges', label: 'Connect a Kubernetes cluster or Linux server', path: '/addons/edges/connect', icon: Network, priority: 'platform', expandOverlay: true },
  { key: 'code', addon: 'code', label: 'Browse code repositories', path: '/addons/code/repositories', icon: GitBranch, priority: 'platform', expandOverlay: true },
  { key: 'infrastructure', addon: 'infrastructure', label: 'Browse application templates', path: '/addons/infrastructure/templates', icon: Boxes, priority: 'platform', expandOverlay: true },
  { key: 'mcp', label: 'Connect Claude Code or Codex via MCP', path: '/mcp', icon: Terminal, priority: 'platform' },
]

const MAX_ACTIONS = 4

const actions = computed(() => {
  const bound = new Set(addons.withPages.map(row => row.name))
  const available = actionDefinitions.filter(item => !item.addon || bound.has(item.addon))
  const core = available.filter(item => item.priority === 'core')
  const platform = available.filter(item => item.priority === 'platform')
  // Prioritize core creation experiences (App Studio, Documents, Slides, Sheets);
  // fill remaining slots up to MAX_ACTIONS with bound platform add-ons and MCP.
  const selected = core.length >= MAX_ACTIONS
    ? core.slice(0, MAX_ACTIONS)
    : [...core, ...platform.slice(0, MAX_ACTIONS - core.length)]
  return selected.map(item => ({ ...item, to: scopePath(item.path) }))
})

function onActionClick(action: WorkspaceAction, event: MouseEvent) {
  if (!action.expandOverlay || !overlay.available) return
  if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
  overlay.openOverlay()
}

function resumeSideChat(): void {
  const session = pausedSession.value
  const targetAgent = pausedSessionAgent.value
  let target = '/addons/agents/threads'
  if (session?.threadID && targetAgent) {
    target = `/addons/agents/threads/${encodeURIComponent(targetAgent)}/${encodeURIComponent(session.threadID)}`
  } else if (targetAgent) {
    target = `/addons/agents/threads/~agent/${encodeURIComponent(targetAgent)}`
  }
  overlay.close()
  void router.push(scopePath(target))
}

function dismissSideChat(): void {
  overlay.close()
}

function openManageSkills() {
  if (!agent.value) return
  void router.push(scopePath(`/addons/agents/${encodeURIComponent(agent.value)}/skills`))
}

// Option 2: hands every Home prompt straight into the native Agents conversation
// UI; app creation prompts create a Project from inside that thread and bind affinity.
async function send() {
  const prompt = draft.value.trim()
  const skillIDs = selectedSkills.value.map(skill => skill.id).filter(Boolean)
  if ((!prompt && !skillIDs.length) || sending.value || !overlay.cluster) return
  sending.value = true
  sendError.value = ''
  try {
    const targetName = await ensureWorkspaceAgent(overlay.cluster, overlay.agents, agent.value || undefined)
    void overlay.loadAgents()
    overlay.select(targetName)
    const key = chatHandoffKey(overlay.cluster, auth.user?.userId || auth.user?.email || '', targetName)
    const effortSnapshot = normalizeReasoningEffortMap(draftReasoningEffortByModel.value)
    const chosenModel = draftModel.value.trim()
    const hasModelPrefs = Boolean(chosenModel || Object.keys(effortSnapshot).length)
    if (skillIDs.length || hasModelPrefs) {
      offerChatHandoff(
        key,
        prompt,
        Date.now(),
        skillIDs.length ? skillIDs : undefined,
        skillIDs.length ? contentParts.value : undefined,
        hasModelPrefs ? { ...(chosenModel ? { model: chosenModel } : {}), ...(Object.keys(effortSnapshot).length ? { reasoningEffortByModel: effortSnapshot } : {}) } : undefined,
      )
    } else {
      offerChatHandoff(key, prompt)
    }
    await router.push(scopePath(`/addons/agents/threads/~agent/${encodeURIComponent(targetName)}`))
    draft.value = ''
    contentParts.value = []
    selectedSkills.value = []
    draftModel.value = ''
    draftReasoningEffortByModel.value = {}
  } catch (e) {
    sendError.value = e instanceof Error ? e.message : 'Could not start chat.'
  } finally {
    sending.value = false
  }
}
</script>

<template>
  <section
    class="dashboard-home"
    aria-labelledby="dashboard-agent-heading"
  >
    <!-- Floating Railgrid Hexagon mark + personalized greeting -->
    <div class="dashboard-home__hero">
      <svg class="dashboard-home__mark" viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <defs>
          <linearGradient :id="markGradientId" x1="12" y1="2" x2="12" y2="22" gradientUnits="userSpaceOnUse">
            <stop offset="0%" stop-color="var(--color-accent)" stop-opacity="0.9" />
            <stop offset="100%" stop-color="var(--color-accent)" stop-opacity="0.22" />
          </linearGradient>
        </defs>
        <path
          d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
          fill="none"
          :stroke="`url(#${markGradientId})`"
          stroke-width="2.5"
          stroke-linecap="round"
          stroke-linejoin="round"
        />
      </svg>
      <h1 id="dashboard-agent-heading" class="dashboard-home__heading">{{ greeting }}</h1>

      <div v-if="hasPausedSideChat" class="dashboard-home__resume-pill" data-testid="home-resume-side-chat">
        <button
          type="button"
          class="dashboard-home__resume-btn group"
          data-testid="home-resume-side-chat-btn"
          @click="resumeSideChat"
        >
          <span class="dashboard-home__live-dot h-1.5 w-1.5 shrink-0 rounded-full bg-accent" aria-hidden="true" />
          <span class="truncate">{{ pausedSessionLabel }}</span>
          <ArrowRight
            class="h-3.5 w-3.5 shrink-0 text-text-muted transition-transform group-hover:translate-x-0.5 group-hover:text-accent"
            :stroke-width="1.75"
            aria-hidden="true"
          />
        </button>
        <button
          type="button"
          class="dashboard-home__resume-dismiss"
          data-testid="home-dismiss-side-chat-btn"
          aria-label="Close side chat"
          title="Close side chat"
          @click="dismissSideChat"
        >
          <X class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </div>
    </div>

    <div class="dashboard-home__dock">
      <!-- Borderless branch-out rows (always visible; sit directly above the composer) -->
      <nav v-if="actions.length" aria-label="Workspace actions" class="dashboard-home__actions">
        <ul class="space-y-0.5">
          <li v-for="action in actions" :key="action.key">
            <router-link
              :to="action.to"
              class="k-menu-item dashboard-home__action-link group flex min-h-11 items-center justify-between gap-2 md:min-h-9"
              @click="onActionClick(action, $event)"
            >
              <span class="flex min-w-0 items-center gap-2.5">
                <component :is="action.icon" class="h-4 w-4 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
                <span class="truncate text-[13px] text-text-primary">{{ action.label }}</span>
              </span>
              <ArrowUpRight
                class="h-3.5 w-3.5 shrink-0 text-text-muted opacity-0 transition-opacity group-hover:opacity-100 group-focus-visible:opacity-100"
                :stroke-width="1.75"
                aria-hidden="true"
              />
            </router-link>
          </li>
        </ul>
      </nav>

      <!-- Standard Railgrid chat composer -->
      <div
        v-if="overlay.available"
        class="dashboard-home__composer-shell"
      >
        <div class="dashboard-home__composer-wrap">
          <form class="dashboard-composer" @submit.prevent="send">
            <AIComposer
              :class="{ 'k-ai-composer--adaptive': !showHomeUnifiedMenu }"
              :disabled="sending"
            >
              <template #editor>
                <AIConversationComposer
                  id="dashboard-agent-composer"
                  ref="input"
                  :model-value="draft"
                  :content-parts="contentParts"
                  :skills="enabledSkills"
                  :selected-skills="selectedSkills"
                  :commands="composerCommands"
                  :attachments-available="false"
                  :disabled="sending"
                  :submitting="false"
                  :queueing-enabled="false"
                  :manage-skills-label="skillsAvailable ? 'Manage skills' : undefined"
                  placeholder="Ask about apps, edges, or infrastructure…"
                  @update:model-value="draft = $event"
                  @update:content-parts="contentParts = $event"
                  @update:selected-skills="selectedSkills = $event"
                  @manage-skills="openManageSkills"
                  @submit="send"
                >
                  <template v-if="showHomeUnifiedMenu" #actions>
                    <AIAgentModelMenu
                      :agents="homeAgentChoices"
                      :selected-agent="agent"
                      :agent-label="agentLabel"
                      :can-switch-agent="homeAgentChoices.length > 1"
                      :models="homeMenuModels"
                      :selected-model-i-d="selectedModelID"
                      :harness-label="activeAgentChoice?.runtimeType === 'Harness' ? 'Harness' : ''"
                      :configure-label="agent ? 'Configure agent' : ''"
                      :disabled="sending"
                      @select-agent="selectHomeAgent"
                      @select-model="selectHomeModel"
                      @select-model-effort="selectHomeModelAndEffort"
                      @configure="openConfigureAgent"
                    />
                  </template>
                </AIConversationComposer>
              </template>
              <template #primary>
                <AIPrimaryAction
                  state="send"
                  type="submit"
                  aria-label="Send"
                  title="Send"
                  :disabled="!canSend"
                  :loading="sending"
                />
              </template>
            </AIComposer>
          </form>
          <p v-if="sendError" role="alert" class="mt-2 text-[12px] text-danger">{{ sendError }}</p>
          <p v-else-if="overlay.agentsError" role="status" class="mt-2 text-[12px] text-text-secondary">{{ overlay.agentsError }}</p>
          <p v-else-if="agentsReady && !overlay.agents.length" role="status" class="mt-2 text-[12px] text-text-secondary">
            Your first message automatically creates a Workspace Assistant.
          </p>
        </div>
      </div>

      <p v-else-if="addons.loaded" class="px-2.5 text-[12px] text-text-muted">
        Bind the <router-link :to="scopePath('/addons')" class="text-accent hover:text-accent-hover hover:underline">Agents add-on</router-link> to chat from workspace home.
      </p>
    </div>
  </section>
</template>

<style scoped>
.dashboard-home {
  display: flex;
  flex-direction: column;
  inline-size: 100%;
  min-block-size: 100%;
  margin-inline: auto;
  padding-block: 0;
}
.dashboard-home__hero {
  flex: 1 1 auto;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  text-align: center;
  padding: 2rem 1rem;
}
.dashboard-home__dock {
  flex: none;
  display: flex;
  flex-direction: column;
  gap: 0.75rem;
  margin-top: auto;
  width: 100%;
  padding: 0 16px 12px;
}
.dashboard-home__dock > * {
  box-sizing: border-box;
  width: 100%;
  max-width: var(--k-ai-conversation-content-width, 51.25rem);
  margin-inline: auto;
}
.dashboard-home__composer-shell {
  max-width: calc(var(--k-ai-conversation-content-width, 51.25rem) + 8px);
  margin-block: -4px;
}
.dashboard-home__resume-pill {
  margin-top: 1rem;
  display: inline-flex;
  align-items: center;
  max-width: min(100%, 32rem);
  border-radius: 9999px;
  border: 1px solid var(--color-border-default);
  background: var(--color-surface-raised);
  padding: 3px 4px 3px 12px;
  gap: 4px;
  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.04);
  transition: border-color 150ms ease, background-color 150ms ease;
}
.dashboard-home__resume-pill:hover {
  border-color: var(--color-border-strong, var(--color-border-default));
}
.dashboard-home__resume-btn {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  min-height: 28px;
  padding: 2px 4px;
  border: none;
  background: transparent;
  color: var(--color-text-primary);
  font-size: 12.5px;
  font-weight: 500;
  cursor: pointer;
}
.dashboard-home__resume-btn:hover {
  color: var(--color-accent);
}
.dashboard-home__resume-btn:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: 2px;
  border-radius: 9999px;
}
.dashboard-home__resume-dismiss {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 26px;
  height: 26px;
  border-radius: 9999px;
  border: none;
  background: transparent;
  color: var(--color-text-muted);
  cursor: pointer;
  transition: background-color 150ms ease, color 150ms ease;
}
.dashboard-home__resume-dismiss:hover {
  background: var(--color-surface-subtle, rgba(128, 128, 128, 0.12));
  color: var(--color-text-primary);
}
.dashboard-home__resume-dismiss:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: 1px;
}
.dashboard-home__mark {
  width: 3.25rem;
  height: 3.25rem;
  margin-block-end: 1.125rem;
}
.dashboard-home__heading {
  color: var(--color-text-primary);
  font-size: clamp(1.375rem, 2.8vw, 1.625rem);
  font-weight: 600;
  line-height: 1.25;
  letter-spacing: -0.02em;
  text-wrap: balance;
}
.dashboard-home__live-dot {
  box-shadow: 0 0 8px var(--color-accent-glow);
}
.dashboard-home__action-link:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: -2px;
}
.dashboard-home__composer-wrap {
  padding: 4px;
}
.dashboard-composer {
  display: block;
}
.dashboard-composer :deep(.assistant-rich-composer) {
  max-height: 11rem;
  overflow-y: auto;
}
</style>
