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
  greeting, borderless branch-out links to core workspace experiences (Projects,
  Documents/Slides/Sheets when bound, plus platform add-ons and MCP),
  and the standard Railgrid chat composer. Submitting hands the prompt straight
  into the full Agent chat view; selecting a supporting add-on opens that
  experience with the Agents side panel expanded. When the Agents side panel was
  open on another page, navigating to Workspace Home steps the panel aside
  without closing it and surfaces a subtle Resume pill beneath the greeting to
  promote the paused thread into full view or dismiss it.
-->
<script setup lang="ts">
import { computed, ref, shallowRef, watch, type Component } from 'vue'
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
import AIConversationComposer, { type AgentKitAttachmentTransport } from '@/agentkit/AIConversationComposer.vue'
import AIAgentModelMenu, { type AIAgentMenuChoice, type AIModelMenuChoice } from '@/agentkit/AIAgentModelMenu.vue'
import EdgeWorkspaceTray from '@/agentkit/EdgeWorkspaceTray.vue'
import {
  createClusterEdgeWorkspaceClient,
  edgeFolderCatalogForEdge,
  loadEdgeWorkspaceDefault,
  localProjectCatalogForEdges,
  saveEdgeWorkspaceDefault,
  stripTransientWorkspaceFields,
  type EdgeFolderCatalog,
  type EdgeWorkspaceClient,
  type EdgeWorkspaceSetting,
  type WorkspaceLocalProject,
} from '@/agentkit/edgeWorkspace'
import {
  selectWorkspaceActions,
  type WorkspaceActionDefinition,
  type WorkspaceActionIconKey,
} from '@/agentkit/workspaceActions'
import AINoModelsSetupCard from '@/agentkit/AINoModelsSetupCard.vue'
import { resolveNoModelsSetup, summarizeChatProviders } from '@/agentkit/noModelsSetup'
import AIWelcomeCanvas from '@/agentkit/AIWelcomeCanvas.vue'
import { welcomeFirstName, welcomeGreeting } from '@/agentkit/welcome'
import DashboardHomeEmptyState from '@/components/DashboardHomeEmptyState.vue'
import { createAgentAttachmentTransport } from '@/agentkit/attachmentTransport'
import { draftCommandIDs, draftReceipts, newSessionID } from '@/agentkit/thread/view'
import { normalizeAgentKitCommandID, type AgentKitComposerPart, type AgentKitSkill, type AgentKitSlashCommand } from '@/agentkit/composer'
import {
  detectAIModelBrand,
  harnessLabelForName,
  isHarnessProviderType,
  providerTypeForHarness,
} from '@/agentkit/modelBrand'
import { loadAgentModelPreference, saveAgentModelPreference } from '@/agentkit/modelPreference'
import { modelUnreadyMessage } from '@/agentkit/modelReadiness'
import {
  fetchClusterProviderUsage,
  mayReportProviderUsage,
  type AIProviderUsageEntry,
} from '@/agentkit/providerUsage'
import {
  effectiveEffortForModel,
  isUnsupportedReasoningEffort,
  normalizeReasoningEffortMap,
  reasoningEffortLabel,
  reasoningOptionsForModel,
} from '@/agentkit/modelReasoning'
import { authFetch } from '@/auth/session'
import { isPlainClick } from '@/addons/addonLinks'
import { coreAddonScript, loadAddonScript } from '@/addons/addonScript'
import { chatHandoffKey, offerChatHandoff } from '@/addons/chatHandoff'
import { ensureWorkspaceAgent } from '@/addons/workspaceAgentBootstrap'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import RailgridMark from '@/portalkit/RailgridMark.vue'
import { AGENTS_ADDON, preferredOverlayAgentName, useAgentsOverlayStore } from '@/stores/agentsOverlay'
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

const input = ref<InstanceType<typeof AIConversationComposer> | null>(null)
const draft = ref('')
const contentParts = ref<AgentKitComposerPart[]>([])
const selectedSkills = ref<AgentKitSkill[]>([])
const enabledSkills = ref<AgentKitSkill[]>([])
const skillsSupported = ref(true)
const attachmentsSupported = ref(true)
const capabilitiesReason = ref('')
const attachmentStorageUnavailableReason = ref('')
const pendingSessionID = ref(newSessionID())
const attachmentsPending = ref(false)
const workspaceModels = computed(() => overlay.homeModels)
const workspaceModelProviders = computed(() => overlay.homeModelProviders)
const workspaceEdges = computed(() => overlay.homeEdges)
const homeHostedProjects = computed(() => overlay.homeProjects)
const modelsSettled = computed(() => overlay.homeModelsScope === overlay.scope && overlay.homeModelsSettled)
const draftModel = ref('')
const draftReasoningEffortByModel = ref<Record<string, string>>({})
const pendingHostedProject = ref('')
const pendingEdgeWorkspace = ref<EdgeWorkspaceSetting | null>(null)
const edgeWorkspaceInitializedKey = ref('')
let pendingCrossEdgePreset: EdgeWorkspaceSetting | null = null
const sending = ref(false)
const sendError = ref('')
let skillCatalogSerial = 0

watch(() => auth.isAuthenticated, authed => {
  if (authed) void auth.fetchSelf()
}, { immediate: true })

watch(() => overlay.scope, () => {
  draft.value = ''
  contentParts.value = []
  selectedSkills.value = []
  pendingHostedProject.value = ''
  pendingEdgeWorkspace.value = null
  edgeWorkspaceInitializedKey.value = ''
  pendingCrossEdgePreset = null
  attachmentsPending.value = false
  attachmentStorageUnavailableReason.value = ''
  capabilitiesReason.value = ''
  attachmentsSupported.value = true
  pendingSessionID.value = newSessionID()
}, { immediate: true })

const userName = computed(() =>
  welcomeFirstName(auth.self?.displayName, auth.self?.email || auth.user?.email))

const greeting = computed(() => welcomeGreeting(userName.value))

const agentsReady = computed(() => overlay.agentsScope === overlay.scope && (overlay.agentsLoaded || !overlay.agentsLoading))
const homeMenuPending = computed(() => overlay.available && (!agentsReady.value || !overlay.homeModelsAttempted))
// Option 2 routes every Home prompt as a new thread using the remembered or preferred default agent.
const agent = computed(() => {
  const chosen = overlay.agent
  if (chosen && overlay.agents.some(a => a.name === chosen)) return chosen
  return preferredOverlayAgentName(overlay.agents)
})
const activeAgentChoice = computed(() => overlay.agents.find(a => a.name === agent.value))
const agentLabel = computed(() => activeAgentChoice.value?.displayName || agent.value || 'Agents')
function matchedEdgeForAgent(ag: { runtimeType?: 'Model' | 'Harness'; harnessEdgeRef?: { kind: string; name: string } } | undefined) {
  if (!ag || ag.runtimeType !== 'Harness' || !ag.harnessEdgeRef?.name) return undefined
  const wantKind = ag.harnessEdgeRef.kind || 'LinuxServer'
  return workspaceEdges.value.find(
    e => e.metadata?.name === ag.harnessEdgeRef!.name && (e.kind || 'LinuxServer') === wantKind,
  )
}

const homeAgentChoices = computed<AIAgentMenuChoice[]>(() =>
  overlay.agents.map(ag => {
    if (ag.runtimeType === 'Harness') {
      const matchedEdge = matchedEdgeForAgent(ag)
      const edgeModels = ag.harness
        ? (matchedEdge?.status?.harnesses?.find(h => h.name === ag.harness)?.models ?? [])
        : []
      const defaultEntry = ag.defaultModel ? edgeModels.find(m => m.id === ag.defaultModel) : undefined
      const providerType = providerTypeForHarness(ag.harness)
      return {
        name: ag.name,
        displayName: ag.displayName || ag.name,
        runtimeType: ag.runtimeType,
        defaultModelLabel: defaultEntry?.displayName?.trim() || ag.defaultModel || harnessLabelForName(ag.harness),
        brand: detectAIModelBrand({
          providerType,
          modelID: ag.defaultModel,
          modelName: ag.harness,
        }),
      }
    }
    const modelCR = ag.defaultModel ? workspaceModels.value.find(m => m.metadata?.name === ag.defaultModel) : undefined
    const providerName = modelCR?.spec?.providerRef?.name
    const provider = providerName ? workspaceModelProviders.value.find(p => p.metadata?.name === providerName) : undefined
    return {
      name: ag.name,
      displayName: ag.displayName || ag.name,
      runtimeType: ag.runtimeType,
      defaultModelLabel: modelCR?.spec?.displayName?.trim() || (ag.defaultModel === 'default' ? '' : ag.defaultModel || ''),
      brand: detectAIModelBrand({
        providerType: provider?.spec?.type,
        modelID: modelCR?.spec?.model,
        modelName: ag.defaultModel,
      }),
    }
  }),
)
const activeHarnessEdgeModels = computed(() => {
  const active = activeAgentChoice.value
  if (!active || active.runtimeType !== 'Harness' || !active.harness) return []
  const matchedEdge = matchedEdgeForAgent(active)
  return matchedEdge?.status?.harnesses?.find(h => h.name === active.harness)?.models ?? []
})
const homeMenuModels = computed<AIModelMenuChoice[]>(() => {
  const active = activeAgentChoice.value
  if (!active) return []
  if (active.runtimeType === 'Harness') {
    const edgeModels = activeHarnessEdgeModels.value
    const providerType = providerTypeForHarness(active.harness)
    const defaultName = active.defaultModel || edgeModels[0]?.id || ''
    const choices: AIModelMenuChoice[] = edgeModels.map(entry => {
      const effortOptions = (entry.reasoningEfforts ?? []).map(value => ({ value, label: reasoningEffortLabel(value) }))
      const effort = effectiveEffortForModel(draftReasoningEffortByModel.value, entry.id)
      const baseline = entry.defaultReasoningEffort || ''
      return {
        id: entry.id,
        name: entry.displayName?.trim() || entry.id,
        model: entry.id,
        brand: detectAIModelBrand({ providerType, modelID: entry.id, modelName: entry.id }),
        default: entry.id === defaultName,
        defaultEffortLabel: baseline ? reasoningEffortLabel(baseline) : '',
        effort,
        effortOptions,
        resetRequired: isUnsupportedReasoningEffort(effort, effortOptions),
      }
    })
    const fallbackIDs = (edgeModels.length === 0
      ? [active.defaultModel, draftModel.value.trim()]
      : [active.defaultModel]
    ).filter((v): v is string => Boolean(v))
    for (const id of fallbackIDs) {
      if (choices.some(c => c.id === id)) continue
      const effortOptions = reasoningOptionsForModel({ providerType, modelID: id })
      const effort = effectiveEffortForModel(draftReasoningEffortByModel.value, id)
      choices.push({
        id,
        name: id,
        model: id,
        brand: detectAIModelBrand({ providerType, modelID: id, modelName: id }),
        default: id === defaultName,
        defaultEffortLabel: '',
        effort,
        effortOptions,
        resetRequired: isUnsupportedReasoningEffort(effort, effortOptions),
      })
    }
    return choices
  }
  const allowed = active.models ?? []
  const defaultName = active.defaultModel || allowed[0] || ''
  return allowed.flatMap(id => {
    const modelCR = workspaceModels.value.find(m => m.metadata?.name === id)
    if (id === 'default' && !modelCR) return []
    const providerName = modelCR?.spec?.providerRef?.name
    const provider = providerName ? workspaceModelProviders.value.find(p => p.metadata?.name === providerName) : undefined
    const providerType = provider?.spec?.type
    const modelID = modelCR?.spec?.model || id
    const effortOptions = reasoningOptionsForModel({ providerType, modelID })
    const effort = effectiveEffortForModel(draftReasoningEffortByModel.value, id)
    const baseline = modelCR?.spec?.reasoningEffort?.trim() || ''
    const unreadyMessage = modelUnreadyMessage(modelCR)
    return [{
      id,
      name: modelCR?.spec?.displayName?.trim() || id,
      model: modelID,
      brand: detectAIModelBrand({ providerType, modelID, modelName: id }),
      default: id === defaultName,
      defaultEffortLabel: baseline ? reasoningEffortLabel(baseline) : '',
      effort,
      effortOptions,
      resetRequired: isUnsupportedReasoningEffort(effort, effortOptions),
      ...(unreadyMessage !== undefined ? { ready: false, statusMessage: unreadyMessage } : {}),
    }]
  })
})
const pickerModels = computed(() => homeMenuModels.value)
const showModelReasoningPicker = computed(() => pickerModels.value.length > 0)
const showHomeUnifiedMenu = computed(() => showModelReasoningPicker.value || homeAgentChoices.value.length > 0)
const selectedModelID = computed(() => {
  const chosen = draftModel.value.trim()
  if (chosen && pickerModels.value.some(m => m.id === chosen)) return chosen
  const def = activeAgentChoice.value?.defaultModel || ''
  if (def && pickerModels.value.some(m => m.id === def)) return def
  return pickerModels.value[0]?.id || ''
})

// Provider quota / usage for openai-compatible providers backing Home models.
const homeActiveProviderName = computed(() =>
  workspaceModels.value.find(m => m.metadata?.name === selectedModelID.value)?.spec?.providerRef?.name?.trim() ?? '',
)
const homeUsageProviderNames = computed(() => {
  const seen = new Set<string>()
  const names: string[] = []
  const add = (candidate: string | undefined) => {
    const clean = candidate?.trim() ?? ''
    if (!clean || seen.has(clean)) return
    const provider = workspaceModelProviders.value.find(p => p.metadata?.name === clean)
    if (!provider || !mayReportProviderUsage(provider.spec?.type)) return
    seen.add(clean)
    names.push(clean)
  }
  add(homeActiveProviderName.value)
  for (const id of activeAgentChoice.value?.models ?? []) {
    const model = workspaceModels.value.find(m => m.metadata?.name === id)
    add(model?.spec?.providerRef?.name)
  }
  return names
})
const homeUsageProviderNamesKey = computed(() => homeUsageProviderNames.value.join('\0'))
const homeProviderUsage = shallowRef<AIProviderUsageEntry[]>([])
const homeUsageRefreshing = ref(false)
let homeUsageRequest = 0

async function loadHomeProviderUsage(): Promise<void> {
  const request = ++homeUsageRequest
  const clusterName = overlay.cluster
  const providers = homeUsageProviderNames.value
  if (!clusterName || !providers.length) {
    homeProviderUsage.value = []
    homeUsageRefreshing.value = false
    return
  }
  const providerSet = new Set(providers)
  homeProviderUsage.value = homeProviderUsage.value.filter(entry => providerSet.has(entry.provider))
  homeUsageRefreshing.value = true
  try {
    const results = await Promise.all(
      providers.map(async (provider): Promise<AIProviderUsageEntry | null> => {
        const usage = await fetchClusterProviderUsage(authFetch, clusterName, provider)
        return usage ? { provider, usage } : null
      }),
    )
    if (request !== homeUsageRequest) return
    homeProviderUsage.value = results.filter((entry): entry is AIProviderUsageEntry => entry !== null)
  } finally {
    if (request === homeUsageRequest) homeUsageRefreshing.value = false
  }
}

watch(() => overlay.scope, () => {
  homeUsageRequest++
  homeProviderUsage.value = []
  homeUsageRefreshing.value = false
})
watch([() => overlay.cluster, agent, homeUsageProviderNamesKey], () => {
  void loadHomeProviderUsage()
}, { immediate: true })

// Unified Hosted + Local Project tray (mirrors /threads AgentChat.vue).
const activeEdgeCatalog = computed<EdgeFolderCatalog | null>(() => {
  const matchedEdge = matchedEdgeForAgent(activeAgentChoice.value)
  return matchedEdge ? edgeFolderCatalogForEdge(matchedEdge) : null
})
const workspaceLocalProjects = computed<WorkspaceLocalProject[]>(() =>
  localProjectCatalogForEdges(workspaceEdges.value),
)
const hasConnectedEdge = computed(() => workspaceEdges.value.length > 0)
const connectEdgePath = computed(() => scopePath('/addons/edges/connect'))
function openConnectEdge(event: MouseEvent): void {
  if (!connectEdgePath.value || !isPlainClick(event)) return
  event.preventDefault()
  void router.push(connectEdgePath.value)
}
const connectCodePath = computed(() => scopePath('/addons/code/connections'))
function openConnectCode(event: MouseEvent): void {
  if (!connectCodePath.value || !isPlainClick(event)) return
  event.preventDefault()
  void router.push(connectCodePath.value)
}
const showHomeWorkspaceTray = computed(() => Boolean(
  (activeAgentChoice.value?.runtimeType === 'Harness' && activeEdgeCatalog.value)
  || overlay.homeProjectsAvailable
  || homeHostedProjects.value.length > 0
  || (homeAgentChoices.value.length > 1 && workspaceLocalProjects.value.length > 0),
))
const homeEdgeWorkspaceClient = computed<EdgeWorkspaceClient>(() =>
  createClusterEdgeWorkspaceClient(
    overlay.cluster,
    authFetch,
    () => overlay.refreshHomeEdges(),
    () => overlay.refreshHomeProjects(),
  ),
)

watch([agent, activeEdgeCatalog, () => overlay.cluster], ([agentName, cat, clusterName]) => {
  if (!clusterName || !cat) {
    if (!pendingCrossEdgePreset) pendingEdgeWorkspace.value = null
    return
  }
  const key = `${clusterName}:${cat.edgeKind}:${cat.edgeName}:${agentName}`
  if (pendingCrossEdgePreset) {
    pendingEdgeWorkspace.value = pendingCrossEdgePreset
    pendingCrossEdgePreset = null
    edgeWorkspaceInitializedKey.value = key
    return
  }
  if (edgeWorkspaceInitializedKey.value === key) return
  edgeWorkspaceInitializedKey.value = key
  pendingEdgeWorkspace.value = loadEdgeWorkspaceDefault(clusterName, cat)
}, { immediate: true })

function updateHomeEdgeWorkspace(next: EdgeWorkspaceSetting | null): void {
  pendingEdgeWorkspace.value = next
  const cat = activeEdgeCatalog.value
  if (cat && overlay.cluster) {
    saveEdgeWorkspaceDefault(overlay.cluster, cat.edgeName, next, cat.edgeKind)
  }
}

function selectHomeHostedProject(projectName: string): void {
  pendingHostedProject.value = projectName.trim()
}

function selectHomeLocalProjectOnEdge(project: WorkspaceLocalProject): void {
  const targetAgent = overlay.agents.find(a =>
    a.runtimeType === 'Harness'
    && a.harnessEdgeRef?.name === project.edgeName
    && (a.harnessEdgeRef.kind || 'LinuxServer') === (project.edgeKind || 'LinuxServer'),
  )
  if (!targetAgent) return
  const preset: EdgeWorkspaceSetting = {
    ...(project.kind === 'set' ? { folderSetId: project.id } : {}),
    primaryFolderId: project.primaryFolderId,
    ...(project.additionalFolderIds.length ? { additionalFolderIds: [...project.additionalFolderIds] } : {}),
    mode: project.isGitProject ? project.defaultMode : (project.allowDirectAll ? 'direct' : 'worktree'),
  }
  pendingHostedProject.value = ''
  saveEdgeWorkspaceDefault(overlay.cluster, project.edgeName, preset, project.edgeKind)
  if (targetAgent.name === agent.value) {
    pendingEdgeWorkspace.value = preset
  } else {
    pendingCrossEdgePreset = preset
    overlay.select(targetAgent.name)
  }
}

function selectHomeAgent(agentName: string): void {
  const clean = agentName.trim()
  if (!clean || clean === agent.value) return
  overlay.select(clean)
}

const handoffUserKey = computed(() => auth.user?.userId || auth.user?.email || '')
const preferenceUserKey = computed(() => auth.user?.userId || auth.user?.email?.trim() || auth.self?.email?.trim() || '')

function effectiveDefaultModelForActive(): string {
  const active = activeAgentChoice.value
  if (!active) return ''
  return active.defaultModel || (active.runtimeType === 'Harness' ? activeHarnessEdgeModels.value[0]?.id || '' : '')
}

function persistHomeModelPref(): void {
  if (!overlay.cluster || !agent.value) return
  saveAgentModelPreference(overlay.cluster, agent.value, {
    model: draftModel.value,
    reasoningEffortByModel: draftReasoningEffortByModel.value,
  }, undefined, preferenceUserKey.value)
}

function selectHomeModel(id: string): void {
  const clean = id.trim()
  if (!clean || !pickerModels.value.some(m => m.id === clean)) return
  draftModel.value = clean === effectiveDefaultModelForActive() ? '' : clean
  persistHomeModelPref()
}

function selectHomeModelAndEffort(detail: { modelID: string; effort: string }): void {
  const cleanID = detail.modelID.trim()
  if (!cleanID || !pickerModels.value.some(m => m.id === cleanID)) return
  draftModel.value = cleanID === effectiveDefaultModelForActive() ? '' : cleanID
  const next = { ...draftReasoningEffortByModel.value }
  const cleanEffort = detail.effort.trim()
  if (cleanEffort) next[cleanID] = cleanEffort
  else delete next[cleanID]
  draftReasoningEffortByModel.value = normalizeReasoningEffortMap(next)
  persistHomeModelPref()
}

function openConfigureAgent(): void {
  if (!agent.value) return
  void router.push(scopePath(`/addons/agents/agents/${encodeURIComponent(agent.value)}/config`))
}

const harnessProviderNames = computed(() =>
  new Set(
    workspaceModelProviders.value
      .filter(p => isHarnessProviderType(p.spec?.type))
      .map(p => p.metadata?.name)
      .filter(Boolean),
  ),
)

const workspaceChatModels = computed(() =>
  workspaceModels.value.filter(m => !harnessProviderNames.value.has((m.spec?.providerRef?.name ?? '').trim())),
)

const chatProviderSummary = computed(() =>
  summarizeChatProviders(workspaceModelProviders.value),
)

const showModelsPending = computed(() =>
  overlay.available
  && !overlay.agentsError
  && activeAgentChoice.value?.runtimeType !== 'Harness'
  && homeMenuPending.value,
)

const showNoModelsSetup = computed(() =>
  overlay.available
  && agentsReady.value
  && !overlay.agentsError
  && modelsSettled.value
  && workspaceChatModels.value.length === 0
  && activeAgentChoice.value?.runtimeType !== 'Harness',
)

const availableHarnessAgent = computed(() =>
  overlay.agents.find(a => a.runtimeType === 'Harness'),
)

const createHarnessAgentPath = computed(() => scopePath('/addons/agents/create/agent'))

const noModelsSetupAction = computed(() => {
  const activeModelAgentLabel = activeAgentChoice.value?.runtimeType === 'Model'
    ? (activeAgentChoice.value.displayName || activeAgentChoice.value.name)
    : undefined
  const summary = chatProviderSummary.value
  const setup = resolveNoModelsSetup({
    hasChatProvider: summary.hasChatProvider,
    hasReadyChatProvider: summary.hasReadyChatProvider,
    providerLabel: summary.providerLabel,
    providerCount: summary.providerCount,
    agentLabel: activeModelAgentLabel,
  })
  return {
    title: setup.title,
    placeholder: setup.placeholder,
    statusText: setup.statusText,
    ctaLabel: setup.ctaLabel,
    providerState: summary.providerState,
    providerLabel: summary.providerLabel,
    providerBrand: summary.providerBrand,
    to: scopePath(`/addons/ai/${setup.path}`),
  }
})

watch([() => overlay.cluster, agent, preferenceUserKey], ([clusterName, agentName, userKey]) => {
  const pref = loadAgentModelPreference(clusterName, agentName, undefined, userKey)
  draftModel.value = pref.model ?? ''
  draftReasoningEffortByModel.value = pref.reasoningEffortByModel ?? {}
}, { immediate: true, flush: 'sync' })
watch(agent, (next, prev) => {
  if (prev && next !== prev) {
    attachmentStorageUnavailableReason.value = ''
    attachmentsPending.value = false
    pendingSessionID.value = newSessionID()
    if (contentParts.value.some(part => part.type === 'attachment')) {
      contentParts.value = contentParts.value.filter(part => part.type !== 'attachment')
    }
  }
})
const effectiveAttachmentAgent = computed(() => agent.value || 'workspace-assistant')
const homeAttachmentOwnerKey = computed(() =>
  overlay.cluster ? JSON.stringify([overlay.cluster, handoffUserKey.value, effectiveAttachmentAgent.value]) : '',
)
const homeAttachmentsAvailable = computed(() =>
  Boolean(overlay.cluster && agentsReady.value && !overlay.agentsError) && attachmentsSupported.value && !attachmentStorageUnavailableReason.value,
)
const homeAttachmentsUnavailableLabel = computed(() =>
  !skillsAvailable.value && !attachmentsSupported.value ? 'Files & skills' : 'Files',
)
const homeAttachmentsUnavailableReason = computed(() => {
  if (!agent.value) return ''
  const storage = attachmentStorageUnavailableReason.value.trim()
  const cap = (!attachmentsSupported.value || !skillsAvailable.value) ? capabilitiesReason.value.trim() : ''
  if (storage && cap && storage !== cap) return `${storage} ${cap}`
  if (storage || cap) return storage || cap
  return !attachmentsSupported.value ? 'This agent cannot receive files.' : ''
})
const homeAttachmentTransport = computed<AgentKitAttachmentTransport | null>(() => {
  if (!homeAttachmentsAvailable.value || !pendingSessionID.value) return null
  const clusterName = overlay.cluster
  const targetAgent = effectiveAttachmentAgent.value
  const needsBootstrap = !agent.value
  const sessionID = pendingSessionID.value
  return createAgentAttachmentTransport({
    fetch: authFetch,
    cluster: clusterName,
    agent: targetAgent,
    sessionID,
    ...(needsBootstrap
      ? {
          ensureAgent: async () => {
            const created = await ensureWorkspaceAgent(clusterName, overlay.agents, agent.value || undefined)
            void overlay.loadAgents()
            return created
          },
        }
      : {}),
    onStorageUnavailable: (message) => {
      if (overlay.cluster === clusterName && effectiveAttachmentAgent.value === targetAgent) {
        attachmentStorageUnavailableReason.value = message
      }
    },
  })
})
const draftAttachments = computed(() => draftReceipts(contentParts.value))
const draftCommands = computed(() => draftCommandIDs(contentParts.value))
const skillsAvailable = computed(() => Boolean(agent.value) && skillsSupported.value)
const harnessSessionMeta = ref<{
  harness?: string
  availableCommands: Array<{ name: string; description?: string; inputHint?: string }>
}>({ availableCommands: [] })
let sessionMetaSerial = 0
const activeHarnessFolderID = computed(() =>
  activeAgentChoice.value?.runtimeType === 'Harness'
    ? (pendingEdgeWorkspace.value?.primaryFolderId?.trim() || '')
    : '',
)
const harnessCommandBadge = computed(() => {
  const name = harnessSessionMeta.value.harness || activeAgentChoice.value?.harness
  return harnessLabelForName(name) || 'Harness'
})
const composerCommands = computed<AgentKitSlashCommand[]>(() => {
  const cmds: AgentKitSlashCommand[] = []
  const seen = new Set<string>()
  if (skillsAvailable.value) {
    cmds.push({ id: 'skill', label: 'Skill', description: 'Attach an enabled skill to this turn' })
    seen.add('skill')
  }
  if (activeAgentChoice.value?.runtimeType === 'Harness') {
    const badge = harnessCommandBadge.value
    for (const cmd of harnessSessionMeta.value.availableCommands) {
      const name = normalizeAgentKitCommandID(cmd.name)
      if (!name) continue
      const key = name.toLowerCase()
      if (seen.has(key)) continue
      seen.add(key)
      cmds.push({
        id: name,
        label: name,
        description: cmd.description?.trim() || `Run /${name}`,
        action: true,
        inline: true,
        icon: 'harness',
        source: 'harness',
        group: badge,
        badge,
        ...(cmd.inputHint ? { inputHint: cmd.inputHint } : {}),
      })
    }
  }
  return cmds
})
const canSend = computed(() => (
  !!draft.value.trim()
  || selectedSkills.value.length > 0
  || draftCommands.value.length > 0
  || draftAttachments.value.length > 0
) && !sending.value && !attachmentsPending.value && !!overlay.cluster)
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
    attachmentsSupported.value = true
    capabilitiesReason.value = ''
    return
  }
  try {
    const url = `/clusters/${encodeURIComponent(clusterName)}/apis/agents.ai.railgrid.ai/v1alpha1/agents/${encodeURIComponent(agentName)}/skill-catalog`
    const response = await authFetch(url)
    if (serial !== skillCatalogSerial || overlay.cluster !== clusterName || agent.value !== agentName) return
    if (!response.ok) {
      enabledSkills.value = []
      skillsSupported.value = true
      attachmentsSupported.value = true
      capabilitiesReason.value = ''
      return
    }
    const payload = (await response.json()) as {
      skills?: Array<{ id?: string; name?: string; description?: string; scope?: string; icon?: string; enabled?: boolean }>
      inputCapabilities?: { attachments?: boolean; skills?: boolean; reason?: string }
    }
    if (serial !== skillCatalogSerial || overlay.cluster !== clusterName || agent.value !== agentName) return
    skillsSupported.value = payload.inputCapabilities?.skills !== false
    attachmentsSupported.value = payload.inputCapabilities?.attachments !== false
    capabilitiesReason.value = payload.inputCapabilities?.reason?.trim() || ''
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
    if (!attachmentsSupported.value && contentParts.value.some(part => part.type === 'attachment')) {
      contentParts.value = contentParts.value.filter(part => part.type !== 'attachment')
    }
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
    attachmentsSupported.value = true
    capabilitiesReason.value = ''
  }
}

async function loadHarnessSessionMeta(clusterName: string, agentName: string, folderID: string): Promise<void> {
  const serial = ++sessionMetaSerial
  if (!clusterName || !agentName || !overlay.available || activeAgentChoice.value?.runtimeType !== 'Harness') {
    harnessSessionMeta.value = { availableCommands: [] }
    return
  }
  try {
    const query = folderID ? `?folderId=${encodeURIComponent(folderID)}` : ''
    const url = `/clusters/${encodeURIComponent(clusterName)}/apis/agents.ai.railgrid.ai/v1alpha1/agents/${encodeURIComponent(agentName)}/workspace/_edge/session-meta${query}`
    const response = await authFetch(url)
    if (
      serial !== sessionMetaSerial
      || overlay.cluster !== clusterName
      || agent.value !== agentName
      || activeHarnessFolderID.value !== folderID
    ) return
    if (!response.ok) {
      harnessSessionMeta.value = { availableCommands: [] }
      return
    }
    const payload = (await response.json()) as {
      harness?: string
      availableCommands?: Array<{ name?: string; description?: string; inputHint?: string }>
    }
    if (
      serial !== sessionMetaSerial
      || overlay.cluster !== clusterName
      || agent.value !== agentName
      || activeHarnessFolderID.value !== folderID
    ) return
    const commands = Array.isArray(payload.availableCommands)
      ? payload.availableCommands
        .filter((cmd): cmd is { name: string; description?: string; inputHint?: string } => typeof cmd?.name === 'string' && cmd.name.trim().length > 0)
        .map(cmd => ({
          name: cmd.name.trim(),
          ...(typeof cmd.description === 'string' && cmd.description.trim() ? { description: cmd.description.trim() } : {}),
          ...(typeof cmd.inputHint === 'string' && cmd.inputHint.trim() ? { inputHint: cmd.inputHint.trim() } : {}),
        }))
      : []
    harnessSessionMeta.value = {
      ...(typeof payload.harness === 'string' && payload.harness.trim() ? { harness: payload.harness.trim() } : {}),
      availableCommands: commands,
    }
  } catch {
    if (
      serial !== sessionMetaSerial
      || overlay.cluster !== clusterName
      || agent.value !== agentName
      || activeHarnessFolderID.value !== folderID
    ) return
    harnessSessionMeta.value = { availableCommands: [] }
  }
}

watch(
  [() => overlay.cluster, agent, () => activeAgentChoice.value?.runtimeType, activeHarnessFolderID, () => overlay.available],
  ([clusterName, agentName, runtimeType, folderID, available], prev, onCleanup) => {
    if (!available || !clusterName || !agentName || runtimeType !== 'Harness') {
      sessionMetaSerial++
      harnessSessionMeta.value = { availableCommands: [] }
      return
    }
    const folderOnlyChange = Boolean(
      prev && prev[0] === clusterName && prev[1] === agentName && prev[2] === runtimeType && prev[3] !== folderID,
    )
    if (folderOnlyChange) {
      const timer = setTimeout(() => {
        void loadHarnessSessionMeta(clusterName, agentName, folderID)
      }, 150)
      onCleanup(() => clearTimeout(timer))
      return
    }
    void loadHarnessSessionMeta(clusterName, agentName, folderID)
  },
  { immediate: true },
)

watch([() => overlay.cluster, agent, () => overlay.available], ([clusterName, agentName]) => {
  void loadAgentSkills(clusterName, agentName)
}, { immediate: true })
watch([() => overlay.scope, () => overlay.cluster, () => overlay.available], ([, clusterName, available]) => {
  if (!available || !clusterName) return
  if (overlay.consumeHomeWarm()) return
  void overlay.loadAgents()
  void overlay.loadHomeModels()
}, { immediate: true })

type WorkspaceAction = WorkspaceActionDefinition & {
  icon: Component
}

const WORKSPACE_ACTION_ICONS: Record<WorkspaceActionIconKey, Component> = {
  projects: PanelsTopLeft,
  agents: Bot,
  worksuite: FileText,
  documents: FileText,
  slides: Presentation,
  sheets: Table,
  edges: Network,
  code: GitBranch,
  infrastructure: Boxes,
  mcp: Terminal,
}

const actions = computed(() => {
  const bound = new Set(addons.withPages.map(row => row.name))
  return selectWorkspaceActions(addonName => bound.has(addonName)).map(item => ({
    ...item,
    icon: WORKSPACE_ACTION_ICONS[item.iconKey],
    to: scopePath(item.path),
  }))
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

async function handleComposerInvokeCommand(detail: { id: string; argument: string }): Promise<void> {
  const id = detail.id?.trim()
  if (!id) return
  const arg = detail.argument?.trim() || ''
  const directPrompt = arg ? `/${id} ${arg}` : `/${id}`
  await send(directPrompt)
}

// Option 2: hands every Home prompt straight into the native Agents conversation
// UI; app creation prompts create a Project from inside that thread and bind affinity.
async function send(directPrompt?: unknown) {
  const isDirectPrompt = typeof directPrompt === 'string'
  const prompt = (isDirectPrompt ? directPrompt : draft.value).trim()
  const skillIDs = isDirectPrompt ? [] : selectedSkills.value.map(skill => skill.id).filter(Boolean)
  const commandIDs = isDirectPrompt ? [] : draftCommands.value
  const attachedReceipts = isDirectPrompt ? [] : draftAttachments.value
  const draftSessionID = pendingSessionID.value
  const ownerKey = homeAttachmentOwnerKey.value
  if ((!prompt && !skillIDs.length && !commandIDs.length && !attachedReceipts.length) || sending.value || attachmentsPending.value || !overlay.cluster) return
  sending.value = true
  sendError.value = ''
  try {
    const sourceCluster = overlay.cluster
    const sourceScope = overlay.scope
    const sourceAgent = agent.value
    const sourceChoice = activeAgentChoice.value
    const sourceModels = pickerModels.value
    const sourceSelectedID = selectedModelID.value
    const rawEffortSnapshot = normalizeReasoningEffortMap(draftReasoningEffortByModel.value)
    const rawDraftModel = draftModel.value.trim()
    const chosenProject = pendingHostedProject.value.trim()
    const chosenEdgeWorkspace = !chosenProject
      && sourceChoice?.runtimeType === 'Harness'
      && activeEdgeCatalog.value
      ? pendingEdgeWorkspace.value
      : null
    const targetName = await ensureWorkspaceAgent(sourceCluster, overlay.agents, sourceAgent || undefined)
    if (overlay.cluster !== sourceCluster || overlay.scope !== sourceScope) return
    void overlay.loadAgents()
    overlay.select(targetName)
    const key = chatHandoffKey(sourceCluster, handoffUserKey.value, targetName)
    const sameAgent = targetName === sourceAgent
    const allowedModelIDs = sourceModels.length ? new Set(sourceModels.map(m => m.id)) : null
    let chosenModel = ''
    let effortSnapshot: Record<string, string> = {}
    if (sameAgent) {
      chosenModel = rawDraftModel && (!allowedModelIDs || allowedModelIDs.has(rawDraftModel)) ? rawDraftModel : ''
      effortSnapshot = allowedModelIDs
        ? Object.fromEntries(Object.entries(rawEffortSnapshot).filter(([id]) => allowedModelIDs.has(id)))
        : rawEffortSnapshot
      if (!chosenModel && sourceChoice?.runtimeType === 'Harness' && !sourceChoice.defaultModel && sourceSelectedID && effortSnapshot[sourceSelectedID]) {
        chosenModel = sourceSelectedID
      }
    } else if (!sourceAgent) {
      const persisted = loadAgentModelPreference(sourceCluster, targetName, undefined, preferenceUserKey.value)
      chosenModel = persisted.model ?? ''
      effortSnapshot = persisted.reasoningEffortByModel ?? {}
    }
    const hasPrefs = Boolean(chosenModel || Object.keys(effortSnapshot).length || chosenProject || chosenEdgeWorkspace || attachedReceipts.length)
    if (attachedReceipts.length) {
      input.value?.commitAttachments(attachedReceipts.map(receipt => receipt.id), draftSessionID, ownerKey)
    }
    const hasInlineParts = !isDirectPrompt && (skillIDs.length > 0 || commandIDs.length > 0)
    if (hasInlineParts || hasPrefs) {
      offerChatHandoff(
        key,
        prompt,
        Date.now(),
        skillIDs.length ? skillIDs : undefined,
        hasInlineParts ? contentParts.value : undefined,
        hasPrefs
          ? {
              ...(chosenModel ? { model: chosenModel } : {}),
              ...(Object.keys(effortSnapshot).length ? { reasoningEffortByModel: effortSnapshot } : {}),
              ...(chosenProject ? { project: chosenProject } : {}),
              ...(chosenEdgeWorkspace ? { edgeWorkspace: chosenEdgeWorkspace } : {}),
              ...(attachedReceipts.length ? { sessionID: draftSessionID, attachments: attachedReceipts } : {}),
            }
          : undefined,
      )
    } else {
      offerChatHandoff(key, prompt)
    }
    await router.push(scopePath(`/addons/agents/threads/~agent/${encodeURIComponent(targetName)}`))
    draft.value = ''
    contentParts.value = []
    selectedSkills.value = []
    attachmentsPending.value = false
    pendingSessionID.value = newSessionID()
    if (chosenEdgeWorkspace && pendingEdgeWorkspace.value === chosenEdgeWorkspace) {
      pendingEdgeWorkspace.value = stripTransientWorkspaceFields(chosenEdgeWorkspace)
    }
  } catch (e) {
    sendError.value = e instanceof Error ? e.message : 'Could not start chat.'
  } finally {
    sending.value = false
  }
}
</script>

<template>
  <div v-if="!addons.loaded && !addons.error" class="dashboard-home dashboard-home__loading ambient-haze" aria-busy="true">
    <RailgridMark class="dashboard-home__loading-mark ambient-haze__mark" />
  </div>
  <div v-else-if="!addons.loaded && addons.error" class="dashboard-home dashboard-home__loading ambient-haze" role="alert" data-testid="home-catalog-error">
    <div class="dashboard-home__error-card">
      <p class="dashboard-home__error-title">Could not load workspace add-ons</p>
      <p class="dashboard-home__error-detail">{{ addons.error }}</p>
      <button type="button" class="k-btn k-btn--ghost" data-testid="home-catalog-retry" @click="void addons.retry()">
        Retry
      </button>
    </div>
  </div>
  <DashboardHomeEmptyState v-else-if="!overlay.available" :user-name="userName" />
  <AIWelcomeCanvas
    v-else
    class="dashboard-home ambient-haze"
    :heading="greeting"
    heading-id="dashboard-agent-heading"
    :setup-mode="showNoModelsSetup"
    :show-dock="true"
  >
    <template #hero-extra>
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
    </template>

    <template v-if="actions.length" #actions>
      <!-- Borderless branch-out rows (always visible; sit directly above the composer) -->
      <nav aria-label="Workspace actions" class="dashboard-home__actions">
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
    </template>

    <!-- Standard Railgrid chat composer or zero-models setup card -->
    <template v-if="overlay.available" #dock>
      <AINoModelsSetupCard
        v-if="showNoModelsSetup"
        data-home-no-models
        :title="noModelsSetupAction.title"
        :placeholder="noModelsSetupAction.placeholder"
        :status-text="noModelsSetupAction.statusText"
        :provider-state="noModelsSetupAction.providerState"
        :provider-label="noModelsSetupAction.providerLabel"
        :provider-brand="noModelsSetupAction.providerBrand"
      >
        <template #primary>
          <router-link :to="noModelsSetupAction.to" class="k-btn k-btn--primary">
            <span>{{ noModelsSetupAction.ctaLabel }}</span>
            <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
          </router-link>
        </template>
        <template #secondary>
          <template v-if="availableHarnessAgent">
            Or
            <button
              type="button"
              class="k-ai-model-setup__link"
              @click="selectHomeAgent(availableHarnessAgent.name)"
            >
              switch to {{ availableHarnessAgent.displayName || availableHarnessAgent.name }}
            </button>
            to start chatting now.
          </template>
          <template v-else>
            Or
            <router-link :to="createHarnessAgentPath" class="k-ai-model-setup__link">
              create an edge CLI agent
            </router-link>
            to use Claude Code, Codex, or Antigravity on your machine.
          </template>
        </template>
      </AINoModelsSetupCard>
      <div
        v-else-if="showModelsPending"
        class="k-ai-composer k-ai-model-setup--pending"
        data-home-models-pending
        role="status"
        aria-label="Loading workspace models"
        aria-busy="true"
      />
      <form v-else class="dashboard-composer" @submit.prevent="send">
        <AIComposer
          :class="{ 'k-ai-composer--adaptive': !showHomeUnifiedMenu }"
          :disabled="sending"
        >
          <template v-if="showHomeWorkspaceTray" #tray>
            <EdgeWorkspaceTray
              :client="homeEdgeWorkspaceClient"
              :agent-name="agent"
              :catalog="activeEdgeCatalog"
              :hosted-projects="homeHostedProjects"
              :selected-hosted-project="pendingHostedProject"
              :allow-hosted-project-switch="true"
              :can-create-hosted-project="overlay.homeProjectsAvailable"
              :connect-edge-href="connectEdgePath"
              :connect-code-href="connectCodePath"
              :has-connected-edge="hasConnectedEdge"
              :all-local-projects="workspaceLocalProjects"
              :can-switch-agent="homeAgentChoices.length > 1"
              :model-value="pendingEdgeWorkspace"
              :disabled="sending"
              @update:model-value="updateHomeEdgeWorkspace"
              @select-hosted-project="selectHomeHostedProject"
              @imported-hosted-project="selectHomeHostedProject"
              @select-local-project-on-edge="selectHomeLocalProjectOnEdge"
              @connect-edge="openConnectEdge"
              @connect-code="openConnectCode"
            />
          </template>
          <template #editor>
            <AIConversationComposer
              id="dashboard-agent-composer"
              ref="input"
              :model-value="draft"
              :content-parts="contentParts"
              :draft-scope-key="pendingSessionID"
              :attachment-owner-key="homeAttachmentOwnerKey"
              :attachment-transport="homeAttachmentTransport"
              :skills="enabledSkills"
              :selected-skills="selectedSkills"
              :commands="composerCommands"
              :attachments-available="homeAttachmentsAvailable"
              :attachments-unavailable-reason="homeAttachmentsUnavailableReason"
              :attachments-unavailable-label="homeAttachmentsUnavailableLabel"
              :disabled="sending"
              :submitting="false"
              :queueing-enabled="false"
              :manage-skills-label="skillsAvailable ? 'Manage skills' : undefined"
              placeholder="Ask about apps, edges, or infrastructure…"
              @update:model-value="draft = $event"
              @update:content-parts="contentParts = $event"
              @update:selected-skills="selectedSkills = $event"
              @update:attachments-pending="attachmentsPending = $event"
              @attachment-unavailable="sendError = $event"
              @manage-skills="openManageSkills"
              @invoke-command="handleComposerInvokeCommand"
              @submit="send"
            >
              <template v-if="showHomeUnifiedMenu || homeMenuPending" #actions>
                <AIAgentModelMenu
                  v-if="showHomeUnifiedMenu"
                  :agents="homeAgentChoices"
                  :selected-agent="agent"
                  :agent-label="agentLabel"
                  :can-switch-agent="homeAgentChoices.length > 1"
                  :models="homeMenuModels"
                  :selected-model-i-d="selectedModelID"
                  :harness-label="activeAgentChoice?.runtimeType === 'Harness' && homeMenuModels.length === 0 ? (harnessLabelForName(activeAgentChoice.harness) || 'Harness') : ''"
                  :configure-label="agent ? 'Configure agent' : ''"
                  :disabled="sending"
                  :provider-usage="homeProviderUsage"
                  :active-provider="homeActiveProviderName"
                  :usage-refreshing="homeUsageRefreshing"
                  @select-agent="selectHomeAgent"
                  @select-model="selectHomeModel"
                  @select-model-effort="selectHomeModelAndEffort"
                  @configure="openConfigureAgent"
                  @refresh-usage="loadHomeProviderUsage()"
                />
                <span v-else class="dashboard-composer__menu-placeholder" aria-hidden="true" />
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
    </template>

    <template
      v-if="overlay.available && !showNoModelsSetup && !showModelsPending && (sendError || overlay.agentsError || (agentsReady && !overlay.agents.length))"
      #caption
    >
      <p v-if="sendError" role="alert" class="text-[12px] text-danger">{{ sendError }}</p>
      <p v-else-if="overlay.agentsError" role="status" class="text-[12px] text-text-secondary">{{ overlay.agentsError }}</p>
      <p v-else role="status" class="text-[12px] text-text-secondary">
        Your first message automatically creates a Workspace Assistant.
      </p>
    </template>
  </AIWelcomeCanvas>
</template>

<style scoped>
.dashboard-home {
  min-block-size: 100%;
}
@media (max-width: 767px) {
  .dashboard-home {
    padding-top: calc(52px + env(safe-area-inset-top, 0px));
  }
}
.dashboard-home__loading {
  display: flex;
  align-items: center;
  justify-content: center;
  block-size: 100%;
}
.dashboard-home__loading-mark {
  width: 36px;
  height: 36px;
}
.dashboard-home__error-card {
  position: relative;
  z-index: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
  max-width: 24rem;
  padding: 24px;
  text-align: center;
}
.dashboard-home__error-title {
  font-size: 14px;
  font-weight: 600;
  color: var(--color-text-primary);
}
.dashboard-home__error-detail {
  font-size: 13px;
  color: var(--color-text-secondary);
}
.dashboard-home__resume-pill {
  margin-top: 1rem;
  display: inline-flex;
  align-items: center;
  max-width: min(100%, 32rem);
  border-radius: 4px;
  border: 1px solid var(--color-border-default);
  background: var(--color-surface-raised);
  padding: 3px 4px 3px 12px;
  gap: 4px;
  transition: border-color 150ms ease, background-color 150ms ease;
}
.dashboard-home__resume-pill:hover {
  border-color: var(--color-accent);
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
  font-size: 13px;
  font-weight: 500;
  cursor: pointer;
}
.dashboard-home__resume-btn:hover {
  color: var(--color-accent);
}
.dashboard-home__resume-btn:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: 2px;
  border-radius: 4px;
}
.dashboard-home__resume-dismiss {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 26px;
  height: 26px;
  border-radius: 4px;
  border: none;
  background: transparent;
  color: var(--color-text-muted);
  cursor: pointer;
  transition: background-color 150ms ease, color 150ms ease;
}
.dashboard-home__resume-dismiss:hover {
  background: var(--color-surface-hover);
  color: var(--color-text-primary);
}
.dashboard-home__resume-dismiss:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: 1px;
}
.dashboard-home__live-dot {
  box-shadow: 0 0 8px var(--color-accent-glow);
}
.dashboard-home__action-link:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: -2px;
}
.dashboard-composer {
  display: block;
}
.dashboard-composer__menu-placeholder {
  display: inline-block;
  width: 7.5rem;
  height: 28px;
  border-radius: 6px;
  background: var(--color-surface-overlay);
  opacity: 0.55;
  animation: rg-composer-pill-pulse 1.6s ease-in-out infinite;
}
@keyframes rg-composer-pill-pulse {
  0%, 100% { opacity: 0.35; }
  50% { opacity: 0.65; }
}
@media (prefers-reduced-motion: reduce) {
  .dashboard-composer__menu-placeholder {
    animation: none;
    opacity: 0.45;
  }
}
.dashboard-composer :deep(.assistant-rich-composer) {
  max-height: 11rem;
  overflow-y: auto;
}
</style>
