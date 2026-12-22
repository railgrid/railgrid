// The console's Agents surfaces: the overlay panel any page of a workspace can
// open (components/AgentsOverlay.vue) and the workspace home's composer
// (components/DashboardAgentComposer.vue). Both exist only where the
// workspace has bound the agents add-on with pages. They share the person's
// choice of agent, kept per workspace in this browser (a convenience: a
// blocked or cleared storage just asks again), and the workspace's agents,
// read as the signed-in person.

import { defineStore } from 'pinia'
import { computed, ref, shallowRef, watch } from 'vue'
import type { OverlaySessionInfo } from '@/addons/overlayContext'
import type { EdgeFolderSetSpec, EdgeFolderSpec, EdgeFolderStatus, HostedProjectOption } from '@/agentkit/edgeWorkspace'
import { authFetch } from '@/auth/session'
import { authSessionRevision } from '@/auth/token'
import { useAddonsStore } from './addons'
import { useAuthStore } from './auth'
import { useTenantStore } from './tenant'

export const AGENTS_ADDON = 'agents'
const AGENTS_API = 'apis/agents.ai.railgrid.ai/v1alpha1/agents'
const STORAGE_PREFIX = 'railgrid:agents-overlay:agent:'
const STORAGE_WIDTH_KEY = 'railgrid:agents-overlay:width'
const DEFAULT_PANEL_WIDTH = 440

export interface AgentChoice {
  name: string
  displayName: string
  runtimeType?: 'Model' | 'Harness'
  defaultModel?: string
  models?: string[]
  harnessEdgeRef?: { kind: string; name: string }
}

export interface OverlayDraft {
  id: number
  text: string
}

export interface OverlaySend {
  id: number
  agent: string
  text: string
}

export interface WorkspaceModelItem {
  metadata: { name: string }
  spec?: {
    displayName?: string
    providerRef?: { name?: string }
    model?: string
    reasoningEffort?: string
  }
  status?: {
    conditions?: Array<{ type?: string; status?: string; message?: string }>
  }
}

export interface WorkspaceModelProviderItem {
  metadata: { name: string }
  spec?: { type?: string }
}

export interface WorkspaceEdgeItem {
  kind?: string
  metadata?: { name?: string }
  spec?: {
    folders?: EdgeFolderSpec[]
    folderSets?: EdgeFolderSetSpec[]
  }
  status?: {
    folders?: EdgeFolderStatus[]
    harnesses?: Array<{
      name?: string
      ready?: boolean
      models?: Array<{
        id: string
        displayName?: string
        reasoningEfforts?: string[]
        defaultReasoningEffort?: string
      }>
    }>
  }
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

function readPanelWidth(): number {
  try {
    const raw = Number(localStorage.getItem(STORAGE_WIDTH_KEY))
    return Number.isFinite(raw) && raw >= 320 ? Math.round(raw) : DEFAULT_PANEL_WIDTH
  } catch {
    return DEFAULT_PANEL_WIDTH
  }
}

function writePanelWidth(width: number): void {
  try {
    if (Number.isFinite(width) && width >= 320) {
      localStorage.setItem(STORAGE_WIDTH_KEY, String(Math.round(width)))
    }
  } catch {
    // Storage is optional for panel geometry.
  }
}

export const useAgentsOverlayStore = defineStore('agentsOverlay', () => {
  const tenant = useTenantStore()
  const addons = useAddonsStore()
  const auth = useAuthStore()

  const open = ref(false)
  const choices = ref<Record<string, string>>({})
  const agents = ref<AgentChoice[]>([])
  const agentsScope = ref('')
  const agentsLoaded = ref(false)
  const agentsLoading = ref(false)
  const agentsError = ref('')
  const homeModels = ref<WorkspaceModelItem[]>([])
  const homeModelProviders = ref<WorkspaceModelProviderItem[]>([])
  const homeEdges = ref<WorkspaceEdgeItem[]>([])
  const homeProjects = ref<HostedProjectOption[]>([])
  const homeProjectsAvailable = ref(false)
  const homeModelsScope = ref('')
  const homeModelsSettled = ref(false)
  const homeModelsAttempted = ref(false)
  const homeModelsLoading = ref(false)
  const panelWidthPref = ref(readPanelWidth())
  const sidePanelWidth = ref(0)
  const sidePanelFullscreen = ref(false)
  const sidePanelClosing = ref(false)
  const chatLauncherVisible = ref(false)
  const addonOverlayMode = ref<'default' | 'hidden'>('default')
  const overlayFailed = ref(false)
  const pendingDraft = ref<OverlayDraft | null>(null)
  const pendingSend = ref<OverlaySend | null>(null)
  const activeSession = ref<OverlaySessionInfo | null>(null)
  const dashboardOrigin = shallowRef<HTMLElement | null>(null)
  let generation = 0
  let agentsInFlight: { key: string; revision: number; promise: Promise<void> } | null = null
  let homeModelsGeneration = 0
  let homeModelsInFlight: { key: string; revision: number; promise: Promise<void> } | null = null
  let homeWarmedScope = ''
  let promptSeq = 0

  // scope is the workspace, as "<organization>:<workspace>".
  const scope = computed(() => tenant.orgUUID && tenant.activeWorkspace ? `${tenant.orgUUID}:${tenant.activeWorkspace.uuid}` : '')
  const cluster = computed(() => tenant.activeWorkspace?.clusterName ?? '')
  const userKey = computed(() => auth.user?.userId || auth.user?.email || '')
  const choiceScope = computed(() => (scope.value ? (userKey.value ? `${userKey.value}:${scope.value}` : scope.value) : ''))

  watch([scope, cluster, userKey], () => {
    generation += 1
    agentsInFlight = null
    homeModelsGeneration += 1
    homeModelsInFlight = null
    homeWarmedScope = ''
    open.value = false
    sidePanelWidth.value = 0
    sidePanelFullscreen.value = false
    sidePanelClosing.value = false
    addonOverlayMode.value = 'default'
    agents.value = []
    agentsScope.value = ''
    agentsLoaded.value = false
    agentsLoading.value = false
    agentsError.value = ''
    homeModels.value = []
    homeModelProviders.value = []
    homeEdges.value = []
    homeProjects.value = []
    homeProjectsAvailable.value = false
    homeModelsScope.value = ''
    homeModelsSettled.value = false
    homeModelsAttempted.value = false
    homeModelsLoading.value = false
    pendingDraft.value = null
    pendingSend.value = null
    activeSession.value = null
    dashboardOrigin.value = null
  }, { flush: 'sync' })
  // available: the catalog has answered for this workspace, and it has bound
  // the agents add-on with pages.
  const available = computed(() => !!scope.value && !!cluster.value && addons.loaded && addons.scope === scope.value &&
    addons.withPages.some(row => row.name === AGENTS_ADDON))

  const agent = computed<string | null>(() => {
    const key = choiceScope.value
    if (!key) return null
    const stored = choices.value[key] ?? readChoice(key)
    if (stored) return stored
    // Fall back once to legacy workspace-only keys when no user-scoped choice exists yet.
    return scope.value && key !== scope.value ? readChoice(scope.value) : null
  })

  function select(name: string): void {
    const key = choiceScope.value
    if (!key || !name) return
    choices.value = { ...choices.value, [key]: name }
    writeChoice(key, name)
  }

  function setPanelWidthPref(width: number): void {
    if (!Number.isFinite(width) || width < 320) return
    const rounded = Math.round(width)
    panelWidthPref.value = rounded
    writePanelWidth(rounded)
  }

  function setSidePanel(width: number, fullscreen = false): void {
    sidePanelWidth.value = width > 0 ? Math.round(width) : 0
    sidePanelFullscreen.value = fullscreen
  }

  function setSidePanelClosing(closing: boolean): void {
    sidePanelClosing.value = closing
  }

  function setChatLauncherVisible(visible: boolean): void {
    chatLauncherVisible.value = visible
  }

  function setAddonOverlayMode(mode: 'default' | 'hidden'): void {
    addonOverlayMode.value = mode === 'hidden' ? 'hidden' : 'default'
  }

  // loadAgents lists the workspace's agents, as the signed-in person.
  async function loadAgents(): Promise<void> {
    const key = scope.value
    const clusterName = cluster.value
    if (!key || !clusterName) return
    const inFlightKey = `${key}:${clusterName}`
    if (agentsInFlight && agentsInFlight.key === inFlightKey && agentsLoading.value) {
      return agentsInFlight.promise
    }
    if (agentsScope.value !== key) {
      agents.value = []
      agentsLoaded.value = false
    }
    agentsScope.value = key
    const revision = ++generation
    const session = authSessionRevision()
    agentsLoading.value = true
    agentsError.value = ''
    const run = (async () => {
      try {
        const response = await authFetch(`/clusters/${encodeURIComponent(clusterName)}/${AGENTS_API}`)
        if (revision !== generation || session !== authSessionRevision()) return
        if (!response.ok) throw new Error(`Could not list agents (HTTP ${response.status}).`)
        const list = (await response.json()) as {
          items?: {
            metadata?: { name?: string }
            spec?: {
              displayName?: string
              runtime?: {
                type?: string
                model?: {
                  modelRef?: { name?: string }
                  background?: { name?: string }
                  fallbacks?: Array<{ name?: string }>
                }
                harness?: {
                  edgeRef?: { kind?: string; name?: string }
                  modelRef?: { name?: string }
                  background?: { name?: string }
                  models?: Array<{ name?: string }>
                }
              }
            }
          }[]
        }
        if (revision !== generation || session !== authSessionRevision()) return
        agents.value = (list.items ?? [])
          .map(item => {
            const runtime = item.spec?.runtime
            const runtimeType: 'Model' | 'Harness' | undefined = runtime?.type === 'Harness'
              ? 'Harness'
              : runtime?.type === 'Model'
                ? 'Model'
                : undefined
            const defaultModel = runtimeType === 'Harness'
              ? runtime?.harness?.modelRef?.name?.trim() || ''
              : runtimeType === 'Model'
                ? runtime?.model?.modelRef?.name?.trim() || ''
                : ''
            const models: string[] = []
            const addModel = (candidate?: string) => {
              const clean = typeof candidate === 'string' ? candidate.trim() : ''
              if (clean && !models.includes(clean)) models.push(clean)
            }
            if (runtimeType === 'Harness' && runtime?.harness) {
              addModel(runtime.harness.modelRef?.name)
              addModel(runtime.harness.background?.name)
              for (const m of runtime.harness.models ?? []) addModel(m?.name)
            } else if (runtimeType === 'Model' && runtime?.model) {
              addModel(runtime.model.modelRef?.name)
              addModel(runtime.model.background?.name)
              for (const f of runtime.model.fallbacks ?? []) addModel(f?.name)
            }
            const edgeKind = runtime?.harness?.edgeRef?.kind?.trim()
            const edgeName = runtime?.harness?.edgeRef?.name?.trim()
            const harnessEdgeRef = runtimeType === 'Harness' && edgeName
              ? { kind: edgeKind || 'LinuxServer', name: edgeName }
              : undefined
            return {
              name: item.metadata?.name ?? '',
              displayName: item.spec?.displayName?.trim() || item.metadata?.name || '',
              ...(runtimeType ? { runtimeType } : {}),
              ...(defaultModel ? { defaultModel } : {}),
              ...(models.length ? { models } : {}),
              ...(harnessEdgeRef ? { harnessEdgeRef } : {}),
            }
          })
          .filter(item => !!item.name)
          .sort((a, b) => a.displayName.localeCompare(b.displayName))
      } catch (e) {
        if (revision !== generation || session !== authSessionRevision()) return
        agentsError.value = e instanceof Error ? e.message : 'Could not list agents.'
      } finally {
        if (revision === generation && session === authSessionRevision()) {
          agentsLoaded.value = true
          agentsLoading.value = false
        }
        if (agentsInFlight?.revision === revision) agentsInFlight = null
      }
    })()
    agentsInFlight = { key: inFlightKey, revision, promise: run }
    return run
  }

  function markHomeWarmed(): void {
    if (scope.value) homeWarmedScope = scope.value
  }

  function consumeHomeWarm(): boolean {
    if (homeWarmedScope && homeWarmedScope === scope.value) {
      homeWarmedScope = ''
      return true
    }
    return false
  }

  // loadHomeModels pre-loads the workspace's AI models, providers, and edges
  // so Workspace Home can render its composer menu without a post-paint pop-in.
  async function loadHomeModels(): Promise<void> {
    const key = scope.value
    const clusterName = cluster.value
    if (!key || !clusterName || !available.value) return
    const inFlightKey = `${key}:${clusterName}`
    if (homeModelsInFlight && homeModelsInFlight.key === inFlightKey && homeModelsLoading.value) {
      return homeModelsInFlight.promise
    }
    if (homeModelsScope.value !== key) {
      homeModels.value = []
      homeModelProviders.value = []
      homeEdges.value = []
      homeProjects.value = []
      homeModelsSettled.value = false
      homeModelsAttempted.value = false
    }
    homeModelsScope.value = key
    const revision = ++homeModelsGeneration
    const session = authSessionRevision()
    homeModelsLoading.value = true

    const isCurrent = () =>
      revision === homeModelsGeneration
      && session === authSessionRevision()
      && scope.value === key
      && cluster.value === clusterName
      && available.value

    const readEdgeKind = async (resource: 'linuxservers' | 'macosservers' | 'windowsservers', kind: string): Promise<WorkspaceEdgeItem[]> => {
      try {
        const res = await authFetch(`/clusters/${encodeURIComponent(clusterName)}/apis/edges.railgrid.ai/v1alpha1/${resource}`)
        if (!res.ok) return []
        const data = (await res.json()) as { items?: WorkspaceEdgeItem[] }
        return Array.isArray(data.items) ? data.items.map(item => ({ ...item, kind: item.kind || kind })) : []
      } catch {
        return []
      }
    }

    const readHostedProjects = async (): Promise<{ items: HostedProjectOption[]; available: boolean }> => {
      try {
        const res = await authFetch(`/clusters/${encodeURIComponent(clusterName)}/apis/apps.ai.railgrid.ai/v1alpha1/projects`)
        if (!res.ok) return { items: [], available: false }
        const data = (await res.json()) as {
          items?: Array<{ metadata?: { name?: string }; spec?: { displayName?: string; description?: string } }>
        }
        if (!Array.isArray(data.items)) return { items: [], available: true }
        const items = data.items
          .map(item => {
            const name = item.metadata?.name?.trim() ?? ''
            if (!name) return null
            const displayName = item.spec?.displayName?.trim()
            const description = item.spec?.description?.trim()
            return {
              name,
              ...(displayName ? { displayName } : {}),
              ...(description ? { description } : {}),
            } as HostedProjectOption
          })
          .filter((item): item is HostedProjectOption => item !== null)
          .sort((a, b) => (a.displayName || a.name).localeCompare(b.displayName || b.name))
        return { items, available: true }
      } catch {
        return { items: [], available: false }
      }
    }

    const run = (async () => {
      try {
        const [[mRes, pRes], edgeLists, projectsRes] = await Promise.all([
          Promise.allSettled([
            authFetch(`/clusters/${encodeURIComponent(clusterName)}/apis/ai.railgrid.ai/v1alpha1/models`),
            authFetch(`/clusters/${encodeURIComponent(clusterName)}/apis/ai.railgrid.ai/v1alpha1/modelproviders`),
          ]),
          Promise.all([
            readEdgeKind('linuxservers', 'LinuxServer'),
            readEdgeKind('macosservers', 'MacOSServer'),
            readEdgeKind('windowsservers', 'WindowsServer'),
          ]),
          readHostedProjects(),
        ])
        if (!isCurrent()) return
        if (mRes.status !== 'fulfilled' || !mRes.value.ok || pRes.status !== 'fulfilled' || !pRes.value.ok) {
          homeModels.value = []
          homeModelProviders.value = []
          homeEdges.value = [...edgeLists[0], ...edgeLists[1]]
          homeProjects.value = projectsRes.items
          homeProjectsAvailable.value = projectsRes.available
          homeModelsSettled.value = false
          homeModelsAttempted.value = true
          return
        }
        const [modelsData, providersData] = await Promise.all([
          mRes.value.json() as Promise<{ items?: WorkspaceModelItem[] }>,
          pRes.value.json() as Promise<{ items?: WorkspaceModelProviderItem[] }>,
        ])
        if (!isCurrent()) return
        homeModelProviders.value = Array.isArray(providersData.items) ? providersData.items : []
        homeModels.value = Array.isArray(modelsData.items) ? modelsData.items : []
        homeEdges.value = [...edgeLists[0], ...edgeLists[1]]
        homeProjects.value = projectsRes.items
        homeProjectsAvailable.value = projectsRes.available
        homeModelsSettled.value = true
        homeModelsAttempted.value = true
      } catch {
        if (!isCurrent()) return
        homeModels.value = []
        homeModelProviders.value = []
        homeEdges.value = []
        homeProjects.value = []
        homeProjectsAvailable.value = false
        homeModelsSettled.value = false
        homeModelsAttempted.value = true
      } finally {
        if (revision === homeModelsGeneration && session === authSessionRevision()) homeModelsLoading.value = false
        if (homeModelsInFlight?.revision === revision) homeModelsInFlight = null
      }
    })()
    homeModelsInFlight = { key: inFlightKey, revision, promise: run }
    return run
  }

  async function refreshHomeEdges(): Promise<void> {
    const key = scope.value
    const clusterName = cluster.value
    if (!key || !clusterName || !available.value) return
    const session = authSessionRevision()
    const readEdgeKind = async (resource: 'linuxservers' | 'macosservers', kind: string): Promise<WorkspaceEdgeItem[]> => {
      try {
        const res = await authFetch(`/clusters/${encodeURIComponent(clusterName)}/apis/edges.railgrid.ai/v1alpha1/${resource}`)
        if (!res.ok) return []
        const data = (await res.json()) as { items?: WorkspaceEdgeItem[] }
        return Array.isArray(data.items) ? data.items.map(item => ({ ...item, kind: item.kind || kind })) : []
      } catch {
        return []
      }
    }
    const [linux, mac] = await Promise.all([
      readEdgeKind('linuxservers', 'LinuxServer'),
      readEdgeKind('macosservers', 'MacOSServer'),
    ])
    if (session !== authSessionRevision() || scope.value !== key || cluster.value !== clusterName) return
    homeEdges.value = [...linux, ...mac]
  }

  async function refreshHomeProjects(): Promise<void> {
    const key = scope.value
    const clusterName = cluster.value
    if (!key || !clusterName || !available.value) return
    const session = authSessionRevision()
    try {
      const res = await authFetch(`/clusters/${encodeURIComponent(clusterName)}/apis/apps.ai.railgrid.ai/v1alpha1/projects`)
      if (session !== authSessionRevision() || scope.value !== key || cluster.value !== clusterName) return
      if (!res.ok) {
        homeProjectsAvailable.value = false
        return
      }
      const data = (await res.json()) as {
        items?: Array<{ metadata?: { name?: string }; spec?: { displayName?: string; description?: string } }>
      }
      if (session !== authSessionRevision() || scope.value !== key || cluster.value !== clusterName) return
      homeProjectsAvailable.value = true
      if (!Array.isArray(data.items)) {
        homeProjects.value = []
        return
      }
      homeProjects.value = data.items
        .map(item => {
          const name = item.metadata?.name?.trim() ?? ''
          if (!name) return null
          const displayName = item.spec?.displayName?.trim()
          const description = item.spec?.description?.trim()
          return {
            name,
            ...(displayName ? { displayName } : {}),
            ...(description ? { description } : {}),
          } as HostedProjectOption
        })
        .filter((item): item is HostedProjectOption => item !== null)
        .sort((a, b) => (a.displayName || a.name).localeCompare(b.displayName || b.name))
    } catch {
      // Keep prior state on transient network error.
    }
  }

  function openOverlay(): void {
    if (available.value) open.value = true
  }

  function openWithDraft(text?: string): void {
    if (!available.value) return
    if (typeof text === 'string' && text.trim()) {
      pendingDraft.value = { id: ++promptSeq, text }
    }
    open.value = true
  }

  function sendFromDashboard(agentName: string, text: string, origin: HTMLElement | null): boolean {
    if (!available.value || overlayFailed.value || !agentName || !text.trim()) return false
    select(agentName)
    dashboardOrigin.value = origin
    pendingSend.value = { id: ++promptSeq, agent: agentName, text }
    open.value = true
    return true
  }

  function consumeDraft(id: number): void {
    if (pendingDraft.value?.id === id) pendingDraft.value = null
  }

  function consumeSend(id: number): void {
    if (pendingSend.value?.id === id) pendingSend.value = null
  }

  function close(): void {
    open.value = false
  }

  function setActiveSession(session: OverlaySessionInfo | null): void {
    const cleanAgent = session?.agent?.trim() ?? ''
    if (!cleanAgent) {
      activeSession.value = null
      return
    }
    const cleanThreadID = session?.threadID?.trim() ?? ''
    const cleanTitle = session?.title?.trim() ?? ''
    activeSession.value = {
      agent: cleanAgent,
      ...(cleanThreadID ? { threadID: cleanThreadID } : {}),
      ...(cleanTitle ? { title: cleanTitle } : {}),
    }
  }

  return {
    open,
    agent,
    agents,
    agentsScope,
    agentsLoaded,
    agentsLoading,
    agentsError,
    homeModels,
    homeModelProviders,
    homeEdges,
    homeProjects,
    homeProjectsAvailable,
    homeModelsScope,
    homeModelsSettled,
    homeModelsAttempted,
    homeModelsLoading,
    panelWidthPref,
    sidePanelWidth,
    sidePanelFullscreen,
    sidePanelClosing,
    chatLauncherVisible,
    addonOverlayMode,
    overlayFailed,
    pendingDraft,
    pendingSend,
    activeSession,
    dashboardOrigin,
    scope,
    cluster,
    available,
    select,
    setPanelWidthPref,
    setSidePanel,
    setSidePanelClosing,
    setChatLauncherVisible,
    setAddonOverlayMode,
    loadAgents,
    loadHomeModels,
    refreshHomeEdges,
    refreshHomeProjects,
    markHomeWarmed,
    consumeHomeWarm,
    openOverlay,
    openWithDraft,
    sendFromDashboard,
    consumeDraft,
    consumeSend,
    setActiveSession,
    close,
  }
})
