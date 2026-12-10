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
  experience with the Agents side panel expanded. If the Agents side panel is
  open while on Workspace Home, the hero greeting and composer collapse cleanly
  so only one chat input is active at a time.
-->
<script setup lang="ts">
import { computed, nextTick, ref, useId, watch, type Component } from 'vue'
import { useRouter } from 'vue-router'
import {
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
import { chatHandoffKey, offerChatHandoff } from '@/addons/chatHandoff'
import { ensureWorkspaceAgent } from '@/addons/studioAgentBootstrap'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { useAddonsStore } from '@/stores/addons'
import { useAgentsOverlayStore } from '@/stores/agentsOverlay'
import { useAuthStore } from '@/stores/auth'

const router = useRouter()
const auth = useAuthStore()
const addons = useAddonsStore()
const overlay = useAgentsOverlayStore()
const { scopePath } = useScopedNavigation()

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
const collapsed = computed(() => overlay.available && overlay.open)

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
          scope: skill.scope === 'system' ? 'system' : 'workspace',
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

async function closeOverlay() {
  overlay.close()
  await nextTick()
  input.value?.focus()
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
    :class="{ 'dashboard-home--collapsed': collapsed }"
    aria-labelledby="dashboard-agent-heading"
  >
    <!-- Floating Railgrid Hexagon mark + personalized greeting (collapses when Agents panel opens) -->
    <div class="dashboard-home__collapse dashboard-home__collapse--hero" :class="{ 'is-collapsed': collapsed }" :inert="collapsed">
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
      </div>
    </div>

    <div class="dashboard-home__dock">
      <!-- Compact status strip while the docked Agents side panel is open -->
      <div
        v-if="collapsed"
        class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-border-default bg-surface-raised px-3 py-2 text-[12px]"
      >
        <div class="flex min-w-0 items-center gap-2 text-text-secondary">
          <span class="dashboard-home__live-dot h-1.5 w-1.5 shrink-0 rounded-full bg-accent" aria-hidden="true" />
          <span class="truncate">
            Chatting with <strong class="font-medium text-text-primary">{{ agentLabel }}</strong> in side panel
          </span>
        </div>
        <button
          type="button"
          class="shrink-0 text-[12px] font-medium text-accent hover:text-accent-hover hover:underline"
          @click="closeOverlay"
        >
          Close panel
        </button>
      </div>

      <!-- Borderless branch-out rows (always visible; sit directly above the composer) -->
      <nav v-if="actions.length" aria-label="Workspace actions" class="dashboard-home__actions">
        <p v-if="collapsed" class="mb-1.5 px-2.5 font-mono text-[10px] font-semibold uppercase tracking-wider text-text-muted">
          Workspace actions
        </p>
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

      <!-- Standard Railgrid chat composer (collapses cleanly when Agents side panel opens) -->
      <div
        v-if="overlay.available"
        class="dashboard-home__collapse dashboard-home__collapse--composer"
        :class="{ 'is-collapsed': collapsed }"
        :inert="collapsed"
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
                  :submitting="sending"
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
  inline-size: min(100%, var(--k-ai-conversation-content-width, 51.25rem));
  min-block-size: max(26rem, calc(100dvh - 2.5rem));
  margin-inline: auto;
  padding-block: 0;
}
.dashboard-home--collapsed {
  justify-content: flex-start;
  gap: 1rem;
  min-block-size: 0;
  padding-block: 0.5rem 1.5rem;
}
.dashboard-home__collapse {
  display: grid;
  grid-template-rows: 1fr;
  opacity: 1;
  transition: grid-template-rows 220ms cubic-bezier(.16, 1, .3, 1), opacity 160ms ease, margin 220ms cubic-bezier(.16, 1, .3, 1);
}
.dashboard-home__collapse--hero {
  flex: 1 1 auto;
  align-items: center;
}
.dashboard-home__collapse--hero.is-collapsed {
  flex: 0 0 auto;
}
.dashboard-home__dock {
  flex: none;
  display: flex;
  flex-direction: column;
  gap: 0.75rem;
  margin-top: auto;
}
.dashboard-home--collapsed .dashboard-home__dock {
  margin-top: 0;
}
.dashboard-home__collapse--composer {
  margin: -18px;
}
.dashboard-home__collapse.is-collapsed {
  grid-template-rows: 0fr;
  opacity: 0;
  margin: 0;
  pointer-events: none;
}
.dashboard-home__collapse > * {
  overflow: hidden;
}
.dashboard-home__hero {
  display: flex;
  flex-direction: column;
  align-items: center;
  text-align: center;
  padding-block: 2rem;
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
  padding: 18px;
}
.dashboard-composer {
  display: block;
}
.dashboard-composer :deep(.k-ai-composer) {
  background: var(--color-surface-raised);
  border-color: var(--color-border-default);
  box-shadow:
    0 1px 2px color-mix(in srgb, var(--color-text-primary) 5%, transparent),
    0 6px 18px color-mix(in srgb, var(--color-text-primary) 4%, transparent);
}
.dashboard-composer :deep(.k-ai-composer:not([aria-disabled="true"]):focus-within) {
  border-color: color-mix(in srgb, var(--color-accent, #8b6bff) 50%, transparent);
}
.dashboard-composer :deep(.k-ai-model-menu__trigger) {
  background: var(--color-surface);
  border-color: var(--color-border-subtle);
}
.dashboard-composer :deep(.k-ai-model-menu__trigger:hover:not(:disabled)),
.dashboard-composer :deep(.k-ai-model-menu__trigger[aria-expanded="true"]) {
  background: var(--color-surface-hover);
  border-color: var(--color-border-default);
}
.dashboard-composer :deep(.assistant-rich-composer) {
  max-height: 11rem;
  overflow-y: auto;
}
@media (prefers-reduced-motion: reduce) {
  .dashboard-home__collapse {
    transition: none;
  }
}
</style>
