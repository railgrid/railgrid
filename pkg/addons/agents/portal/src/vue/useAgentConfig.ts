import { computed, reactive, ref, watch } from 'vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import type { FormSelectOption } from '@portal/portalkit/FormSelect.vue'
import {
  APP_BUILDER_ROLE,
  errorMessage,
  type AgentAccess,
  type ApiClient,
  type WorkspaceRoleName,
} from '../api'
import { serviceAccountSubject, subjectLabel, useGrantName, type Grant, type UseResource } from '../access'
import { validateSpawnLimit } from '../components/delegation-config'
import type { ConfigSaveStatus } from '../components/ConfigSaveFeedback.vue'
import { MACOS_SERVER, edgeDetailPath, edgeKey, edgeKeyOf, edgeLabel, edgeRefOf } from '../edges'
import { mutate } from '../mutate'
import { pickFreshAgent } from '../resource-version'
import type { AppStore } from '../store'
import { condition, type Agent, type AgentChannelBinding, type Autonomy, type HarnessPermissionMode, type ToolConnection, type WorkspacePermissions } from '../types'
import {
  HARNESS_NAMES,
  WORKSPACE_MODES,
  agentModels,
  agentToolConnections,
  chatModels,
  edgeHarness,
  edgeHarnessSummary,
  harnessDisplayName,
  harnessProblem,
  harnessProvidersFor,
  modelLabel,
  modelUnreadyMessage,
  orderedConditions,
  type HarnessName,
} from '../agent-config'
import { useAgentDOMID, useAuthorityGuard, useStoreRevision } from './runtime'

export const AUTONOMY_MODES: { id: Autonomy; label: string; blurb: string }[] = [
  { id: 'suggest', label: 'Suggest', blurb: 'Every tool call waits for approval; memory, asking you and reading skills never wait.' },
  { id: 'ask', label: 'Ask', blurb: 'Only tools matched by a grant’s approval patterns wait for you.' },
  { id: 'auto', label: 'Auto', blurb: 'Tools run without asking. Use only with tools you trust unattended.' },
]

// spec.workspacePermissions: the hub-kept role the add-on binds the agent to.
export const WORKSPACE_PERMISSION_LEVELS: { id: WorkspacePermissions; label: string; blurb: string; role?: string }[] = [
  { id: 'Write', label: 'Write', blurb: 'Read, create, update and delete across every add-on bound here.', role: 'railgrid:workspace-tools' },
  { id: 'Read', label: 'Read', blurb: 'See every add-on object and use read-only tools; writes are refused.', role: 'railgrid:workspace-access' },
  { id: 'None', label: 'None', blurb: 'Only the models, connections and roles granted above.' },
]

export type BackendType = 'model' | 'harness'

export function isUserScopedOAuth(connection: ToolConnection): boolean {
  return connection.spec.auth?.mode === 'oauth' && connection.spec.auth?.oauth?.scope === 'user'
}

export function toolAuthNote(connection: ToolConnection): string {
  if (connection.spec.auth?.mode === 'oauth') {
    return connection.spec.auth.oauth?.scope === 'workspace'
      ? `${connection.spec.type} · workspace OAuth`
      : `${connection.spec.type} · per-user OAuth`
  }
  return connection.spec.type
}

export function toolReadyCondition(connection: ToolConnection) {
  return condition(connection, 'Ready')
}

// An agent has exactly ONE backend. The two are not variants of each other: a
// model-backed agent's turns run in the add-on against a chat Model and use
// the tools granted below; a harness-backed agent's turns run on a machine and
// use the harness's own tools, so no grant here applies to it.
export const BACKEND_MODES: { id: BackendType; label: string; blurb: string }[] = [
  { id: 'model', label: 'Model', blurb: 'Uses a chat model and the tools configured for this agent.' },
  { id: 'harness', label: 'Coding harness', blurb: 'Runs Claude Code, Codex, or Antigravity on a Linux machine or a Mac with its own tools. Agent tool grants do not apply.' },
]

export interface ChannelRow extends AgentChannelBinding { key: number }

export type SaveRegion = 'persona' | 'model' | 'policy' | 'backend' | 'tools' | 'channels' | 'identity'
export type ToolApprovalState = 'allow' | 'ask' | 'global-ask' | 'custom'

const UNSAFE_TOOL_SOURCE_RE = /[^A-Za-z0-9_-]+/g

function sanitizeToolSource(name: string): string {
  return name.replace(UNSAFE_TOOL_SOURCE_RE, '_')
}

function normalizeApprovalPattern(raw: string): string {
  const p = raw.trim()
  const colon = p.indexOf(':')
  if (colon !== -1) {
    return `${sanitizeToolSource(p.slice(0, colon))}__${p.slice(colon + 1)}`
  }
  return p
}

function approvalRuleMatchesConnection(raw: string, connectionName: string): boolean {
  const p = normalizeApprovalPattern(raw)
  if (!p || p === '*') return false
  const prefix = `${sanitizeToolSource(connectionName)}__`
  if (p.endsWith('*')) {
    const stem = p.slice(0, -1)
    return Boolean(stem) && (prefix.startsWith(stem) || stem.startsWith(prefix))
  }
  return p.startsWith(prefix)
}

export interface UseAgentConfigOptions {
  store: () => AppStore
  api: () => ApiClient
  name: () => string
  domID?: (id: string) => string
  authorityGuard?: ReturnType<typeof useAuthorityGuard>
}

export function useAgentConfig(options: UseAgentConfigOptions) {
  const domID = options.domID ?? useAgentDOMID()
  const revision = useStoreRevision(options.store)
  const { captureAuthority, authorityIsCurrent } = options.authorityGuard ?? useAuthorityGuard(options.store, options.api)

  const executionSummary = ref<HTMLElement | null>(null)
  const displayName = ref('')
  const description = ref('')
  const systemPrompt = ref('')
  const modelRef = ref('')
  const backgroundModel = ref('')
  const fallbacks = ref<string[]>([])
  const backendType = ref<BackendType>('model')
  const harnessEdge = ref('')
  const harnessNameRef = ref<HarnessName | ''>('')
  const harnessProviderRef = ref('')
  const harnessDefaultModel = ref('')
  const harnessBackgroundModel = ref('')
  const harnessWorkspace = ref<'persistent' | 'ephemeral'>('persistent')
  const harnessGitHubConnection = ref('')
  const harnessError = ref('')
  const autonomy = ref<Autonomy>('ask')
  const maxToolTurns = ref('')
  const timeoutSeconds = ref('')
  const maxSpawnsPerRun = ref('')
  const maxConcurrentSpawns = ref('')
  const memoryEnabled = ref(true)
  const maxNotes = ref('')
  const channels = ref<ChannelRow[]>([])
  const channelError = ref('')
  const channelActionBusy = ref('')
  const slackRequestURL = ref('')
  // spec.workspacePermissions as the server has it, Write when unset: the
  // control writes it at once.
  const workspacePermissions = computed<WorkspacePermissions>(() => agent.value?.spec.workspacePermissions || 'Write')
  const formHydrated = ref(false)
  const executionSettingsOpen = ref(false)
  let rowKey = 0

  const saveState = reactive<Record<SaveRegion, { status: ConfigSaveStatus; error: string }>>({
    persona: { status: 'idle', error: '' },
    model: { status: 'idle', error: '' },
    policy: { status: 'idle', error: '' },
    backend: { status: 'idle', error: '' },
    tools: { status: 'idle', error: '' },
    channels: { status: 'idle', error: '' },
    identity: { status: 'idle', error: '' },
  })

  const agent = computed(() => { revision.value; return options.store().agent(options.name()) })
  const agentReadState = computed(() => { revision.value; return options.store().agents })
  const modelSlice = computed(() => { revision.value; return options.store().models })
  const toolSlice = computed(() => { revision.value; return options.store().toolConnections })
  const channelSlice = computed(() => { revision.value; return options.store().channels })
  const edgeSlice = computed(() => { revision.value; return options.store().edges })
  const chatModelList = computed(() => { revision.value; return chatModels(options.store()) })
  const toolConnections = computed(() => toolSlice.value.data)
  const channelObjects = computed(() => channelSlice.value.data)
  const harnessStored = computed(() => agent.value?.spec.runtime?.type === 'Harness')
  const modelBacked = computed(() => backendType.value === 'model')

  const missingModel = computed(() => modelSlice.value.hasSnapshot && Boolean(modelRef.value) &&
    !chatModelList.value.some(model => model.metadata.name === modelRef.value))
  const missingFallbacks = computed(() => modelSlice.value.hasSnapshot
    ? fallbacks.value.filter(name => !chatModelList.value.some(model => model.metadata.name === name))
    : [])
  function fallbackStatusMessage(name: string): string {
    if (!modelSlice.value.hasSnapshot) return ''
    return modelUnreadyMessage(chatModelList.value.find(m => m.metadata.name === name)) ?? ''
  }
  const unreadyFallbacks = computed(() => modelSlice.value.hasSnapshot
    ? fallbacks.value.filter(name => Boolean(fallbackStatusMessage(name)))
    : [])
  const availableFallbacks = computed(() => chatModelList.value.filter(model =>
    model.metadata.name !== modelRef.value && !fallbacks.value.includes(model.metadata.name)))
  const credentialOptions = computed<FormSelectOption[]>(() => [
    { value: '', label: '— no model —' },
    ...(missingModel.value ? [{ value: modelRef.value, label: `${modelRef.value} — unavailable`, disabled: true }] : []),
    ...chatModelList.value.map(model => ({ value: model.metadata.name, label: modelLabel(model) })),
  ])
  const backgroundOptions = computed<FormSelectOption[]>(() => [
    { value: '', label: 'Same as the default model' },
    ...chatModelList.value.map(model => ({ value: model.metadata.name, label: modelLabel(model) })),
  ])
  const fallbackOptions = computed<FormSelectOption[]>(() => [
    { value: '', label: '+ add fallback…' },
    ...availableFallbacks.value.map(model => ({ value: model.metadata.name, label: modelLabel(model) })),
  ])
  const fallbackSummary = computed(() => fallbacks.value.length ? fallbacks.value.join(', ') : 'None')

  const selectedEdge = computed(() => edgeSlice.value.data.find(edge => edgeKeyOf(edge) === harnessEdge.value))
  const selectedEdgePermissionMode = computed<HarnessPermissionMode>(() =>
    selectedEdge.value?.spec?.harness?.permissionMode === 'bypassPermissions' ? 'bypassPermissions' : 'acceptEdits',
  )
  const selectedEdgePath = computed(() =>
    selectedEdge.value ? edgeDetailPath(selectedEdge.value.kind, selectedEdge.value.metadata.name) : '',
  )
  const harnessAutoCapped = computed(() =>
    backendType.value === 'harness'
    && autonomy.value === 'auto'
    && Boolean(selectedEdge.value)
    && selectedEdgePermissionMode.value !== 'bypassPermissions',
  )
  const edgeOptions = computed<FormSelectOption[]>(() => [
    { value: '', label: '— pick a machine —' },
    ...(harnessEdge.value && edgeSlice.value.hasSnapshot && !selectedEdge.value ? [{ value: harnessEdge.value, label: `${edgeLabel(harnessEdge.value)} — not found`, disabled: true }] : []),
    ...edgeSlice.value.data.map(edge => ({
      value: edgeKeyOf(edge),
      label: `${edge.spec?.displayName || edge.metadata.name}${edge.kind === MACOS_SERVER ? ', Mac' : ''} (${edgeHarnessSummary(edge)})`,
    })),
  ])
  const harnessOptions = computed<FormSelectOption[]>(() => [
    { value: '', label: '— pick a harness —' },
    ...HARNESS_NAMES.map(h => {
      const st = edgeHarness(selectedEdge.value, h)
      const state = !selectedEdge.value
        ? ''
        : !st
          ? ' (not reported)'
          : st.ready
            ? st.hostAuth === 'ready'
              ? ' (ready, host login)'
              : ' (ready)'
            : st.detected
              ? st.enabled
                ? ' (not ready)'
                : ' (off)'
              : ' (not installed)'
      return { value: h, label: `${harnessDisplayName(h)}${state}` }
    }),
  ])
  const matchingHarnessProviders = computed(() => {
    revision.value
    return harnessProvidersFor(options.store(), harnessNameRef.value)
  })
  const harnessProviderOptions = computed<FormSelectOption[]>(() => [
    { value: '', label: 'Host login on machine' },
    ...(harnessProviderRef.value && !matchingHarnessProviders.value.some(p => p.metadata.name === harnessProviderRef.value)
      ? options.store().modelProviders.hasSnapshot
        ? [{ value: harnessProviderRef.value, label: `${harnessProviderRef.value} — unavailable`, disabled: true }]
        : [{ value: harnessProviderRef.value, label: harnessProviderRef.value }]
      : []),
    ...matchingHarnessProviders.value.map(p => ({
      value: p.metadata.name,
      label: `${p.metadata.name} (${p.spec.authMode === 'host' ? 'host' : 'workspace secret'})`,
    })),
  ])
  const selectedHarnessProviderObj = computed(() =>
    harnessProviderRef.value ? matchingHarnessProviders.value.find(p => p.metadata.name === harnessProviderRef.value) : undefined,
  )
  const selectedHarnessHostAuth = computed(() =>
    !harnessProviderRef.value || selectedHarnessProviderObj.value?.spec.authMode === 'host',
  )
  const workspaceOptions = computed<FormSelectOption[]>(() => WORKSPACE_MODES.map(mode => ({ value: mode.id, label: mode.label })))
  const selectedHarness = computed(() => harnessDisplayName(harnessNameRef.value))
  const selectedEdgeHarnessModels = computed(() =>
    harnessNameRef.value ? (edgeHarness(selectedEdge.value, harnessNameRef.value)?.models ?? []) : [],
  )
  const harnessDefaultModelOptions = computed<FormSelectOption[]>(() => [
    { value: '', label: 'Harness default (automatic)' },
    ...(harnessDefaultModel.value && !selectedEdgeHarnessModels.value.some(m => m.id === harnessDefaultModel.value)
      ? [{ value: harnessDefaultModel.value, label: harnessDefaultModel.value }]
      : []),
    ...selectedEdgeHarnessModels.value.map(m => ({ value: m.id, label: m.displayName?.trim() || m.id })),
  ])
  const harnessBackgroundOptions = computed<FormSelectOption[]>(() => [
    { value: '', label: 'Same as default model' },
    ...(harnessBackgroundModel.value && !selectedEdgeHarnessModels.value.some(m => m.id === harnessBackgroundModel.value)
      ? [{ value: harnessBackgroundModel.value, label: harnessBackgroundModel.value }]
      : []),
    ...selectedEdgeHarnessModels.value.map(m => ({ value: m.id, label: m.displayName?.trim() || m.id })),
  ])
  const harnessWarning = computed(() => harnessProblem(selectedEdge.value, harnessNameRef.value, selectedHarnessHostAuth.value))
  const githubConnectionOptions = computed<FormSelectOption[]>(() => [
    { value: '', label: '— none —' },
    ...toolConnections.value.filter(c => c.spec.type === 'github').map(c => ({ value: c.metadata.name, label: c.spec.displayName || c.metadata.name })),
  ])
  const channelOptions = computed<FormSelectOption[]>(() => [
    { value: '', label: '— pick a channel —' },
    ...channelObjects.value.map(channel => ({
      value: channel.metadata.name,
      label: `${channel.spec.displayName || channel.metadata.name} (${channel.spec.type})`,
    })),
  ])

  const backendCondition = computed(() => condition(agent.value, 'BackendReady'))
  const backendReadinessStale = computed(() => {
    const c = backendCondition.value
    const generation = agent.value?.metadata.generation
    return Boolean(c && typeof generation === 'number' && typeof c.observedGeneration === 'number' && c.observedGeneration < generation)
  })
  const backendSummary = computed(() => {
    if (backendType.value === 'harness') {
      return harnessEdge.value ? `${selectedHarness.value || 'Coding harness'} on ${edgeLabel(harnessEdge.value)}` : 'Coding harness'
    }
    return 'Model'
  })
  const policySummary = computed(() => {
    const mode = AUTONOMY_MODES.find(item => item.id === autonomy.value)?.label ?? autonomy.value
    return `${mode} · memory ${memoryEnabled.value ? 'on' : 'off'}`
  })

  // ---- hydration ------------------------------------------------------------

  function snapshotPersona(a: Agent) {
    return { displayName: (a.spec.displayName || a.metadata.name).trim(), description: (a.spec.description || '').trim(), systemPrompt: a.spec.systemPrompt || '' }
  }
  function snapshotModel(a: Agent) {
    const m = a.spec.runtime?.model
    return { modelRef: m?.modelRef?.name || '', background: m?.background?.name || '', fallbacks: (m?.fallbacks || []).map(f => f.name) }
  }
  function snapshotPolicy(a: Agent) {
    return {
      autonomy: (a.spec.autonomy || 'ask') as Autonomy,
      maxToolTurns: a.spec.limits?.maxToolTurns ? String(a.spec.limits.maxToolTurns) : '',
      timeoutSeconds: a.spec.limits?.timeoutSeconds ? String(a.spec.limits.timeoutSeconds) : '',
      memoryEnabled: a.spec.memory?.enabled !== false,
      maxNotes: a.spec.memory?.maxNotes ? String(a.spec.memory.maxNotes) : '',
    }
  }
  function snapshotDelegationLimits(a: Agent) {
    return {
      maxSpawnsPerRun: a.spec.limits?.maxSpawnsPerRun ? String(a.spec.limits.maxSpawnsPerRun) : '',
      maxConcurrentSpawns: a.spec.limits?.maxConcurrentSpawns ? String(a.spec.limits.maxConcurrentSpawns) : '',
    }
  }
  function snapshotBackend(a: Agent) {
    if (a.spec.runtime?.type !== 'Harness') {
      return {
        type: 'model' as BackendType,
        edge: '',
        harness: '' as HarnessName | '',
        providerRef: '',
        defaultModel: '',
        backgroundModel: '',
        workspace: 'persistent' as 'persistent' | 'ephemeral',
        github: '',
      }
    }
    const h = a.spec.runtime?.harness
    return {
      type: 'harness' as BackendType,
      edge: edgeKey(h?.edgeRef?.kind, h?.edgeRef?.name || ''),
      harness: (h?.harness || '') as HarnessName | '',
      providerRef: h?.providerRef?.name || '',
      defaultModel: h?.defaultModel || '',
      backgroundModel: h?.backgroundModel || '',
      workspace: (h?.workspace === 'ephemeral' ? 'ephemeral' : 'persistent') as 'persistent' | 'ephemeral',
      github: h?.githubConnectionRef?.name || '',
    }
  }
  function snapshotChannels(a: Agent): AgentChannelBinding[] {
    return (a.spec.channels || []).map(c => ({ name: c.name, channelRef: { name: c.channelRef?.name || '' }, ...(c.primary ? { primary: true } : {}) }))
  }

  const draftPersona = computed(() => ({ displayName: displayName.value.trim(), description: description.value.trim(), systemPrompt: systemPrompt.value }))
  const draftModel = computed(() => ({ modelRef: modelRef.value, background: backgroundModel.value, fallbacks: [...fallbacks.value] }))
  const draftPolicy = computed(() => ({ autonomy: autonomy.value, maxToolTurns: maxToolTurns.value.trim(), timeoutSeconds: timeoutSeconds.value.trim(), memoryEnabled: memoryEnabled.value, maxNotes: maxNotes.value.trim() }))
  const draftDelegationLimits = computed(() => ({
    maxSpawnsPerRun: maxSpawnsPerRun.value.trim(),
    maxConcurrentSpawns: maxConcurrentSpawns.value.trim(),
  }))
  const draftBackend = computed(() => backendType.value === 'harness'
    ? {
        type: 'harness' as BackendType,
        edge: harnessEdge.value,
        harness: harnessNameRef.value,
        providerRef: harnessProviderRef.value,
        defaultModel: harnessDefaultModel.value,
        backgroundModel: harnessBackgroundModel.value,
        workspace: harnessWorkspace.value,
        github: harnessGitHubConnection.value,
      }
    : {
        type: 'model' as BackendType,
        edge: '',
        harness: '' as HarnessName | '',
        providerRef: '',
        defaultModel: '',
        backgroundModel: '',
        workspace: 'persistent' as 'persistent' | 'ephemeral',
        github: '',
      })
  const draftChannels = computed(() => channels.value.map(({ key: _key, ...rest }) => ({ name: rest.name, channelRef: { name: rest.channelRef.name }, ...(rest.primary ? { primary: true } : {}) })))

  const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)
  const hasDelegates = computed(() => Boolean(agent.value?.spec.delegates?.length))
  const backendTypeDirty = computed(() => !!agent.value && backendType.value !== snapshotBackend(agent.value).type)
  const personaDirty = computed(() => !!agent.value && !same(draftPersona.value, snapshotPersona(agent.value)))
  const modelDirty = computed(() => !!agent.value && backendType.value === 'model' && !same(draftModel.value, snapshotModel(agent.value)))
  const policyDirty = computed(() => !!agent.value && !same(draftPolicy.value, snapshotPolicy(agent.value)))
  const delegationLimitsDirty = computed(() => hasDelegates.value && !!agent.value && !same(draftDelegationLimits.value, snapshotDelegationLimits(agent.value)))
  const backendDirty = computed(() => !!agent.value && (backendTypeDirty.value || (backendType.value === 'harness' && !same(draftBackend.value, snapshotBackend(agent.value)))))
  const channelsDirty = computed(() => !!agent.value && !same(draftChannels.value, snapshotChannels(agent.value)))

  let hydratingBackend = false
  function hydrate(a: Agent, regions: { persona?: boolean; model?: boolean; policy?: boolean; delegationLimits?: boolean; backend?: boolean; channels?: boolean }): void {
    if (regions.persona) {
      const p = snapshotPersona(a)
      displayName.value = p.displayName; description.value = p.description; systemPrompt.value = p.systemPrompt
    }
    if (regions.model) {
      const m = snapshotModel(a)
      modelRef.value = m.modelRef; backgroundModel.value = m.background; fallbacks.value = [...m.fallbacks]
    }
    if (regions.policy) {
      const p = snapshotPolicy(a)
      autonomy.value = p.autonomy; maxToolTurns.value = p.maxToolTurns; timeoutSeconds.value = p.timeoutSeconds
      memoryEnabled.value = p.memoryEnabled; maxNotes.value = p.maxNotes
    }
    if (regions.delegationLimits) {
      const d = snapshotDelegationLimits(a)
      maxSpawnsPerRun.value = d.maxSpawnsPerRun; maxConcurrentSpawns.value = d.maxConcurrentSpawns
    }
    if (regions.backend) {
      hydratingBackend = true
      try {
        const b = snapshotBackend(a)
        backendType.value = b.type
        harnessEdge.value = b.edge
        harnessNameRef.value = b.harness
        harnessProviderRef.value = b.providerRef
        harnessDefaultModel.value = b.defaultModel
        harnessBackgroundModel.value = b.backgroundModel
        harnessWorkspace.value = b.workspace
        harnessGitHubConnection.value = b.github
      } finally {
        hydratingBackend = false
      }
    }
    if (regions.channels) {
      channels.value = snapshotChannels(a).map(c => ({ ...c, key: ++rowKey }))
    }
  }

  // Whether the person has edited a section since it was last saved or read.
  const personaDirtyAtEdit = ref(false)
  const modelDirtyAtEdit = ref(false)
  const policyDirtyAtEdit = ref(false)
  const delegationLimitsDirtyAtEdit = ref(false)
  const backendDirtyAtEdit = ref(false)
  const channelsDirtyAtEdit = ref(false)
  const approvalsDirtyAtEdit = ref(false)
  const inFlightRegions = new Set<string>()
  let scopeGeneration = 0
  const isCurrentScope = (authority: ReturnType<typeof captureAuthority>, name: string, gen: number): boolean =>
    gen === scopeGeneration && authorityIsCurrent(authority, { ignoreRoute: true }) && options.name() === name
  // A section the person has not touched follows the server; one they are
  // editing keeps their draft.
  let hydratedVersion = ''
  watch(agent, current => {
    if (!current) return
    const version = current.metadata.resourceVersion || ''
    if (!formHydrated.value) {
      hydrate(current, { persona: true, model: true, policy: true, delegationLimits: true, backend: true, channels: true })
      formHydrated.value = true
      hydratedVersion = version
      return
    }
    if (version === hydratedVersion) return
    hydratedVersion = version
    hydrate(current, {
      persona: !personaDirtyAtEdit.value && !inFlightRegions.has('persona'),
      model: !modelDirtyAtEdit.value && !inFlightRegions.has('model'),
      policy: !policyDirtyAtEdit.value && !inFlightRegions.has('policy'),
      delegationLimits: !delegationLimitsDirtyAtEdit.value && !inFlightRegions.has('delegationLimits'),
      backend: !backendDirtyAtEdit.value && !inFlightRegions.has('backend'),
      channels: !channelsDirtyAtEdit.value && !inFlightRegions.has('channels'),
    })
  }, { immediate: true })
  watch(hasDelegates, present => {
    if (!present && agent.value && !inFlightRegions.has('delegationLimits')) {
      hydrate(agent.value, { delegationLimits: true })
      delegationLimitsDirtyAtEdit.value = false
    }
  })
  watch(draftPersona, () => { if (formHydrated.value) personaDirtyAtEdit.value = personaDirty.value })
  watch(draftModel, () => { if (formHydrated.value) modelDirtyAtEdit.value = modelDirty.value })
  watch(draftPolicy, () => { if (formHydrated.value) policyDirtyAtEdit.value = policyDirty.value })
  watch(draftDelegationLimits, () => { if (formHydrated.value) delegationLimitsDirtyAtEdit.value = delegationLimitsDirty.value })
  watch(draftBackend, () => { if (formHydrated.value) backendDirtyAtEdit.value = backendDirty.value })
  watch(draftChannels, () => { if (formHydrated.value) channelsDirtyAtEdit.value = channelsDirty.value })

  function feedbackStatus(region: SaveRegion, dirty = false): ConfigSaveStatus {
    const state = saveState[region]
    if (state.status === 'pending' || state.status === 'error') return state.status
    if (dirty) return 'dirty'
    return state.status
  }
  function feedbackDescription(region: SaveRegion, dirty = false): string | undefined {
    return feedbackStatus(region, dirty) === 'idle' ? undefined : domID(`agent-${region}-save-feedback`)
  }

  // save writes one section as a merge patch of the fields it owns.
  async function save(region: SaveRegion, spec: Record<string, unknown>, label: string, after?: (patched: Agent) => void): Promise<boolean> {
    if (saveState[region].status === 'pending' || !agent.value) return false
    const authority = captureAuthority()
    const name = options.name()
    const gen = scopeGeneration
    saveState[region].status = 'pending'
    saveState[region].error = ''
    inFlightRegions.add(region)
    try {
      const result = await mutate(authority.store, {
        run: () => authority.api.patchAgent(name, { spec }),
        failure: `Could not save ${label}`,
        reload: ['agents'],
        awaitReload: true,
        onFailure: e => {
          if (!isCurrentScope(authority, name, gen)) return false
          saveState[region].status = 'error'
          saveState[region].error = `Could not save ${label}. ${errorMessage(e)}`
          return true
        },
      })
      if (!isCurrentScope(authority, name, gen)) return false
      if (result) {
        saveState[region].status = 'saved'
        after?.(result)
        return true
      }
      return false
    } finally {
      if (gen === scopeGeneration) inFlightRegions.delete(region)
    }
  }

  function syncCleanRegions(latest: Agent, force: { persona?: boolean; model?: boolean; policy?: boolean; delegationLimits?: boolean; backend?: boolean; channels?: boolean }): void {
    hydrate(latest, {
      persona: Boolean(force.persona || (!personaDirtyAtEdit.value && !inFlightRegions.has('persona'))),
      model: Boolean(force.model || (!modelDirtyAtEdit.value && !inFlightRegions.has('model'))),
      policy: Boolean(force.policy || (!policyDirtyAtEdit.value && !inFlightRegions.has('policy'))),
      delegationLimits: Boolean(force.delegationLimits || (!delegationLimitsDirtyAtEdit.value && !inFlightRegions.has('delegationLimits'))),
      backend: Boolean(force.backend || (!backendDirtyAtEdit.value && !inFlightRegions.has('backend'))),
      channels: Boolean(force.channels || (!channelsDirtyAtEdit.value && !inFlightRegions.has('channels'))),
    })
    hydratedVersion = latest.metadata.resourceVersion || hydratedVersion
  }

  function savePersona(): void {
    const submitted = draftPersona.value
    void save('persona', {
      displayName: submitted.displayName || options.name(),
      description: submitted.description || null,
      systemPrompt: submitted.systemPrompt || null,
    }, 'persona', (patched) => {
      const clean = same(draftPersona.value, submitted)
      if (clean) {
        const latest = pickFreshAgent(agent.value, patched)
        syncCleanRegions(latest, { persona: true })
      }
      personaDirtyAtEdit.value = clean ? false : personaDirty.value
    })
  }

  function saveModel(): void {
    if (!modelRef.value) {
      saveState.model.status = 'error'
      saveState.model.error = 'Choose a default model.'
      return
    }
    const submitted = draftModel.value
    void save('model', {
      runtime: {
        type: 'Model',
        harness: null,
        model: {
          modelRef: { name: submitted.modelRef },
          background: submitted.background ? { name: submitted.background } : null,
          fallbacks: submitted.fallbacks.length ? submitted.fallbacks.map(name => ({ name })) : null,
        },
      },
    }, 'model', (patched) => {
      const clean = same(draftModel.value, submitted)
      if (clean) {
        const latest = pickFreshAgent(agent.value, patched)
        syncCleanRegions(latest, { model: true })
      }
      modelDirtyAtEdit.value = clean ? false : modelDirty.value
    })
  }

  function addFallback(value: string): void {
    if (value && !fallbacks.value.includes(value)) fallbacks.value = [...fallbacks.value, value]
  }
  function removeFallback(index: number): void {
    fallbacks.value = fallbacks.value.filter((_, i) => i !== index)
  }
  watch(harnessNameRef, (next, prev) => {
    if (hydratingBackend) return
    if (prev && next !== prev && harnessProviderRef.value) {
      const matched = matchingHarnessProviders.value.some(p => p.metadata.name === harnessProviderRef.value)
      if (!matched) harnessProviderRef.value = ''
    }
    if (prev && next !== prev) {
      harnessDefaultModel.value = ''
      harnessBackgroundModel.value = ''
    }
  }, { flush: 'sync' })

  function validateLimit(raw: string): string {
    const v = raw.trim()
    if (!v) return ''
    if (!/^\d+$/.test(v) || Number(v) <= 0 || Number(v) > 2147483647) return 'Enter a whole number greater than zero, or leave blank.'
    return ''
  }
  const maxToolTurnsError = computed(() => modelBacked.value ? validateLimit(maxToolTurns.value) : '')
  const timeoutSecondsError = computed(() => validateLimit(timeoutSeconds.value))
  const maxNotesError = computed(() => memoryEnabled.value ? validateLimit(maxNotes.value) : '')
  const spawnsError = computed(() => hasDelegates.value ? validateSpawnLimit(maxSpawnsPerRun.value, 20) : '')
  const concurrentError = computed(() => hasDelegates.value ? validateSpawnLimit(maxConcurrentSpawns.value, 8) : '')
  const policyInvalid = computed(() => Boolean(maxToolTurnsError.value || timeoutSecondsError.value || maxNotesError.value))
  const delegationLimitsInvalid = computed(() => hasDelegates.value && Boolean(spawnsError.value || concurrentError.value))

  function savePolicy(): void {
    if (policyInvalid.value) return
    const submitted = draftPolicy.value
    const n = (v: string) => (v.trim() ? Number(v.trim()) : null)
    void save('policy', {
      autonomy: submitted.autonomy,
      limits: {
        ...(modelBacked.value ? { maxToolTurns: n(submitted.maxToolTurns) } : {}),
        timeoutSeconds: n(submitted.timeoutSeconds),
      },
      memory: {
        enabled: submitted.memoryEnabled,
        ...(submitted.memoryEnabled ? { maxNotes: n(submitted.maxNotes) } : {}),
      },
    }, 'autonomy, memory and limits', (patched) => {
      const clean = same(draftPolicy.value, submitted)
      if (clean) {
        const latest = pickFreshAgent(agent.value, patched)
        syncCleanRegions(latest, { policy: true })
      }
      policyDirtyAtEdit.value = clean ? false : policyDirty.value
    })
  }

  function validateHarnessFields(): { ok: boolean; error: string } {
    if (!harnessEdge.value) return { ok: false, error: 'Pick the machine this agent runs its turns on.' }
    if (!harnessNameRef.value) return { ok: false, error: 'Pick the coding harness this agent runs on.' }
    return { ok: true, error: '' }
  }

  function saveBackend(): void {
    harnessError.value = ''
    if (backendType.value === 'model') {
      // A model backend is the default model section's to write: it names the
      // Model. Switching back keeps the last model the agent had, if any.
      if (!modelRef.value) {
        harnessError.value = 'Choose a default model below Instructions, then save the backend.'
        return
      }
      const submitted = draftBackend.value
      const modelName = modelRef.value
      void save('backend', {
        runtime: { type: 'Model', harness: null, model: { modelRef: { name: modelName } } },
      }, 'the backend', (patched) => {
        const clean = same(draftBackend.value, submitted)
        if (clean) {
          const latest = pickFreshAgent(agent.value, patched)
          syncCleanRegions(latest, { backend: true })
        }
        backendDirtyAtEdit.value = clean ? false : backendDirty.value
      })
      return
    }
    const check = validateHarnessFields()
    if (!check.ok) {
      harnessError.value = check.error
      return
    }
    const submitted = draftBackend.value
    void save('backend', {
      runtime: {
        type: 'Harness',
        model: null,
        harness: {
          edgeRef: edgeRefOf(submitted.edge),
          harness: submitted.harness,
          providerRef: submitted.providerRef ? { name: submitted.providerRef } : null,
          defaultModel: submitted.defaultModel || null,
          backgroundModel: submitted.backgroundModel || null,
          workspace: submitted.workspace,
          githubConnectionRef: submitted.github ? { name: submitted.github } : null,
        },
      },
    }, 'the backend', (patched) => {
      const clean = same(draftBackend.value, submitted)
      if (clean) {
        const latest = pickFreshAgent(agent.value, patched)
        syncCleanRegions(latest, { backend: true })
      }
      backendDirtyAtEdit.value = clean ? false : backendDirty.value
    })
  }

  // ---- tools ----------------------------------------------------------------

  function grantConnections(a: Agent, background: boolean): string[] {
    return ((background ? a.spec.tools?.background : a.spec.tools?.interactive)?.connections || []).map(c => c.name)
  }
  function toolEnabled(a: Agent, name: string, background = false): boolean {
    return grantConnections(a, background).includes(name)
  }
  const approvalDrafts = reactive<{ interactive: string; background: string }>({ interactive: '', background: '' })
  function hydrateApprovals(a: Agent): void {
    approvalDrafts.interactive = (a.spec.tools?.interactive?.requireApproval || []).join(', ')
    approvalDrafts.background = (a.spec.tools?.background?.requireApproval || []).join(', ')
  }
  let approvalsHydrated = false
  let approvalsHydratedVersion = ''
  watch(agent, a => {
    if (!a) return
    const version = a.metadata.resourceVersion || ''
    if (!approvalsHydrated) {
      hydrateApprovals(a)
      approvalsHydrated = true
      approvalsHydratedVersion = version
      return
    }
    if (version === approvalsHydratedVersion) return
    approvalsHydratedVersion = version
    if (!approvalsDirtyAtEdit.value && saveState.tools.status !== 'pending') {
      hydrateApprovals(a)
    }
  }, { immediate: true })

  function patterns(text: string): string[] {
    return text.split(/[,\n]/).map(p => p.trim()).filter(Boolean)
  }

  const approvalsDirty = computed(() => {
    const a = agent.value
    if (!a) return false
    const eq = (x: string[], y: string[]) => JSON.stringify(x) === JSON.stringify(y)
    return !eq(patterns(approvalDrafts.interactive), a.spec.tools?.interactive?.requireApproval || [])
      || !eq(patterns(approvalDrafts.background), a.spec.tools?.background?.requireApproval || [])
  })
  watch(approvalDrafts, () => {
    if (approvalsHydrated) approvalsDirtyAtEdit.value = approvalsDirty.value
  })

  async function writeTools(
    interactive: string[],
    background: string[],
    interactiveApproval: string[],
    backgroundApproval: string[],
    after?: (patched: Agent) => void,
  ): Promise<void> {
    await save('tools', {
      tools: {
        interactive: { connections: interactive.map(name => ({ name })), requireApproval: interactiveApproval },
        background: { connections: background.map(name => ({ name })), requireApproval: backgroundApproval },
      },
    }, 'tool access', after)
  }

  function setToolLinked(a: Agent, name: string, on: boolean): void {
    const interactive = grantConnections(a, false).filter(n => n !== name)
    let background = grantConnections(a, true)
    if (on) interactive.push(name)
    else background = background.filter(n => n !== name)
    void writeTools(
      interactive,
      background,
      a.spec.tools?.interactive?.requireApproval || [],
      a.spec.tools?.background?.requireApproval || [],
    )
  }
  function setToolBackground(a: Agent, name: string, on: boolean): void {
    const background = grantConnections(a, true).filter(n => n !== name)
    if (on) background.push(name)
    void writeTools(
      grantConnections(a, false),
      background,
      a.spec.tools?.interactive?.requireApproval || [],
      a.spec.tools?.background?.requireApproval || [],
    )
  }
  function toolApprovalState(a: Agent, name: string): ToolApprovalState {
    const rules = (a.spec.tools?.interactive?.requireApproval || []).map(rule => rule.trim()).filter(Boolean)
    if (rules.includes('*')) return 'global-ask'
    if (rules.includes(`${name}:*`)) return 'ask'
    if (rules.some(rule => approvalRuleMatchesConnection(rule, name))) return 'custom'
    return 'allow'
  }
  function toolApprovalMode(a: Agent, name: string): 'allow' | 'ask' | 'custom' {
    const state = toolApprovalState(a, name)
    if (state === 'ask' || state === 'global-ask') return 'ask'
    if (state === 'custom') return 'custom'
    return 'allow'
  }
  function setToolApprovalMode(a: Agent, name: string, mode: 'allow' | 'ask'): void {
    if (saveState.tools.status === 'pending' || !agent.value) return
    const wildcard = `${name}:*`
    const existing = (a.spec.tools?.interactive?.requireApproval || []).map(rule => rule.trim()).filter(Boolean)
    if (mode === 'allow' && existing.includes('*')) return
    const next = mode === 'ask'
      ? ((existing.includes(wildcard) || existing.includes('*')) ? [...existing] : [...existing, wildcard])
      : existing.filter(rule => rule !== wildcard)
    if (JSON.stringify(next) === JSON.stringify(existing)) return
    const existingBg = (a.spec.tools?.background?.requireApproval || []).map(rule => rule.trim()).filter(Boolean)
    void writeTools(
      grantConnections(a, false),
      grantConnections(a, true),
      next,
      a.spec.tools?.background?.requireApproval || [],
      (patched) => {
        const latest = pickFreshAgent(agent.value, patched)
        const interactiveStillClean = JSON.stringify(patterns(approvalDrafts.interactive)) === JSON.stringify(existing)
        const backgroundStillClean = JSON.stringify(patterns(approvalDrafts.background)) === JSON.stringify(existingBg)
        if (interactiveStillClean) {
          approvalDrafts.interactive = (latest.spec.tools?.interactive?.requireApproval || []).join(', ')
        }
        if (backgroundStillClean) {
          approvalDrafts.background = (latest.spec.tools?.background?.requireApproval || []).join(', ')
        }
        if (interactiveStillClean && backgroundStillClean) {
          approvalsHydratedVersion = latest.metadata.resourceVersion || approvalsHydratedVersion
        }
        approvalsDirtyAtEdit.value = approvalsDirty.value
      },
    )
  }
  function saveApprovals(): void {
    if (!agent.value) return
    const submitted = { interactive: approvalDrafts.interactive, background: approvalDrafts.background }
    void writeTools(
      grantConnections(agent.value, false),
      grantConnections(agent.value, true),
      patterns(submitted.interactive),
      patterns(submitted.background),
      (patched) => {
        const clean = approvalDrafts.interactive === submitted.interactive
          && approvalDrafts.background === submitted.background
        if (clean) {
          const latest = pickFreshAgent(agent.value, patched)
          hydrateApprovals(latest)
          approvalsHydratedVersion = latest.metadata.resourceVersion || approvalsHydratedVersion
        }
        approvalsDirtyAtEdit.value = clean ? false : approvalsDirty.value
      },
    )
  }

  // ---- channels -------------------------------------------------------------

  function addChannel(): void {
    const first = channels.value.length === 0
    channels.value = [...channels.value, { key: ++rowKey, name: first ? 'primary' : '', channelRef: { name: '' }, ...(first ? { primary: true } : {}) }]
  }
  function removeChannel(key: number): void {
    channels.value = channels.value.filter(row => row.key !== key)
  }
  function patchChannelRow(key: number, patch: { name?: string; channel?: string }): void {
    channels.value = channels.value.map(row => row.key !== key ? row : {
      ...row,
      ...(patch.name !== undefined ? { name: patch.name } : {}),
      ...(patch.channel !== undefined ? { channelRef: { name: patch.channel } } : {}),
    })
  }
  function setPrimaryChannel(key: number): void {
    channels.value = channels.value.map(row => {
      const { primary: _primary, ...rest } = row
      return row.key === key ? { ...rest, primary: true } : rest
    })
  }
  function validateChannelRows(): string {
    const names = new Set<string>()
    for (const row of channels.value) {
      if (!row.name.trim()) return 'Give every channel a role name, such as primary or incidents.'
      if (names.has(row.name.trim())) return `The role “${row.name.trim()}” is used twice.`
      names.add(row.name.trim())
      if (!row.channelRef.name) return `Pick a channel for “${row.name.trim()}”.`
    }
    return ''
  }
  function saveChannels(): void {
    channelError.value = validateChannelRows()
    if (channelError.value) return
    const submitted = draftChannels.value
    void save('channels', {
      channels: submitted.length ? submitted.map(c => ({ ...c, name: c.name.trim() })) : null,
    }, 'channels', (patched) => {
      const clean = same(draftChannels.value, submitted)
      if (clean) {
        const latest = pickFreshAgent(agent.value, patched)
        syncCleanRegions(latest, { channels: true })
      }
      channelsDirtyAtEdit.value = clean ? false : channelsDirty.value
    })
  }

  function channelObject(name: string) {
    return channelObjects.value.find(channel => channel.metadata.name === name)
  }
  function inboundState(name: string): { found: boolean; on: boolean; canEnable: boolean; note: string } {
    const channel = channelObject(name)
    if (!channel) return { found: false, on: false, canEnable: false, note: '' }
    const type = channel.spec.type
    const url = channel.status?.inboundURL || ''
    if (type === 'telegram') return { found: true, on: Boolean(url), canEnable: true, note: url ? 'Messages to the bot reach this agent once inbound is enabled.' : 'Waiting for the inbound URL.' }
    if (type === 'slack') return { found: true, on: Boolean(url), canEnable: true, note: 'Paste the request URL into the Slack app’s event subscriptions.' }
    if (type === 'smtp') return { found: true, on: false, canEnable: false, note: 'Outbound email only.' }
    return { found: true, on: false, canEnable: false, note: 'Outbound only.' }
  }
  async function enableInbound(name: string): Promise<void> {
    if (channelActionBusy.value) return
    const authority = captureAuthority()
    const agentName = options.name()
    const gen = scopeGeneration
    channelActionBusy.value = name
    try {
      const result = await mutate(authority.store, {
        run: () => authority.api.enableInbound(name),
        failure: 'Could not enable inbound',
        reload: ['channels'],
      })
      if (!result || !isCurrentScope(authority, agentName, gen)) return
      if (channelObject(name)?.spec.type === 'slack' && result.webhookURL) slackRequestURL.value = result.webhookURL
      toast(result.registered ? 'ok' : 'info', result.note || (result.registered ? 'Inbound messages are on.' : 'Inbound URL ready.'))
    } finally {
      if (gen === scopeGeneration && channelActionBusy.value === name) channelActionBusy.value = ''
    }
  }
  async function testChannel(name: string): Promise<void> {
    if (channelActionBusy.value) return
    const authority = captureAuthority()
    const agentName = options.name()
    const gen = scopeGeneration
    channelActionBusy.value = name
    try {
      const result = await mutate(authority.store, {
        run: () => authority.api.testChannel(name),
        failure: 'Channel test failed',
      })
      if (result && isCurrentScope(authority, agentName, gen)) toast(result.ok ? 'ok' : 'error', result.message || (result.ok ? 'Test message sent.' : 'The test failed.'))
    } finally {
      if (gen === scopeGeneration && channelActionBusy.value === name) channelActionBusy.value = ''
    }
  }

  // ---- Console unified spec save / discard ----------------------------------

  const specDirtySections = computed<string[]>(() => [
    personaDirty.value ? 'Profile & behavior' : '',
    (modelDirty.value || backendDirty.value) ? 'Runtime' : '',
    policyDirty.value ? 'Memory & limits' : '',
    delegationLimitsDirty.value ? 'Delegation limits' : '',
    channelsDirty.value ? 'Channels' : '',
  ].filter(Boolean))
  const hasDirtySpec = computed(() => specDirtySections.value.length > 0)
  const specSaving = ref(false)
  const savingRuntime = ref(false)
  const specSaveError = ref('')

  function discardSpecChanges(): void {
    if (!agent.value) return
    hydrate(agent.value, { persona: true, model: true, policy: true, delegationLimits: true, backend: true, channels: true })
    personaDirtyAtEdit.value = false
    modelDirtyAtEdit.value = false
    policyDirtyAtEdit.value = false
    delegationLimitsDirtyAtEdit.value = false
    backendDirtyAtEdit.value = false
    channelsDirtyAtEdit.value = false
    harnessError.value = ''
    channelError.value = ''
    specSaveError.value = ''
  }

  async function saveAllDirtySpec(): Promise<boolean> {
    if (specSaving.value || !agent.value || !hasDirtySpec.value) return false
    specSaveError.value = ''
    harnessError.value = ''
    channelError.value = ''

    const savedPersona = personaDirty.value ? draftPersona.value : null
    const savedModel = (modelDirty.value || backendDirty.value) ? draftModel.value : null
    const savedBackend = (modelDirty.value || backendDirty.value) ? draftBackend.value : null
    const savedPolicy = policyDirty.value ? draftPolicy.value : null
    const savedDelegationLimits = delegationLimitsDirty.value ? draftDelegationLimits.value : null
    const savedChannels = channelsDirty.value ? draftChannels.value : null

    const spec: Record<string, unknown> = {}
    if (savedPersona) {
      spec.displayName = savedPersona.displayName || options.name()
      spec.description = savedPersona.description || null
      spec.systemPrompt = savedPersona.systemPrompt || null
    }
    if (savedModel && savedBackend) {
      if (savedBackend.type === 'model') {
        if (!savedModel.modelRef) {
          specSaveError.value = 'Choose a default model in Runtime configuration.'
          return false
        }
        if (missingModel.value) {
          specSaveError.value = `The configured model "${savedModel.modelRef}" is unavailable. Choose a replacement before saving.`
          return false
        }
        if (missingFallbacks.value.length > 0) {
          specSaveError.value = 'Remove unavailable fallback models before saving.'
          return false
        }
        spec.runtime = {
          type: 'Model',
          harness: null,
          model: {
            modelRef: { name: savedModel.modelRef },
            background: savedModel.background ? { name: savedModel.background } : null,
            fallbacks: savedModel.fallbacks.length ? savedModel.fallbacks.map(name => ({ name })) : null,
          },
        }
      } else {
        const check = validateHarnessFields()
        if (!check.ok) {
          harnessError.value = check.error
          specSaveError.value = check.error
          return false
        }
        spec.runtime = {
          type: 'Harness',
          model: null,
          harness: {
            edgeRef: edgeRefOf(savedBackend.edge),
            harness: savedBackend.harness,
            providerRef: savedBackend.providerRef ? { name: savedBackend.providerRef } : null,
            defaultModel: savedBackend.defaultModel || null,
            backgroundModel: savedBackend.backgroundModel || null,
            workspace: savedBackend.workspace,
            githubConnectionRef: savedBackend.github ? { name: savedBackend.github } : null,
          },
        }
      }
    }
    if (savedPolicy || savedDelegationLimits) {
      const n = (v: string) => (v.trim() ? Number(v.trim()) : null)
      const limitsPatch: Record<string, number | null> = {}
      if (savedPolicy) {
        if (policyInvalid.value) {
          specSaveError.value = 'Fix invalid limit values in Autonomy, memory & limits before saving.'
          return false
        }
        spec.autonomy = savedPolicy.autonomy
        if (modelBacked.value) limitsPatch.maxToolTurns = n(savedPolicy.maxToolTurns)
        limitsPatch.timeoutSeconds = n(savedPolicy.timeoutSeconds)
        spec.memory = {
          enabled: savedPolicy.memoryEnabled,
          ...(savedPolicy.memoryEnabled ? { maxNotes: n(savedPolicy.maxNotes) } : {}),
        }
      }
      if (savedDelegationLimits) {
        if (delegationLimitsInvalid.value) {
          specSaveError.value = spawnsError.value || concurrentError.value || 'Fix invalid delegation limit values before saving.'
          return false
        }
        limitsPatch.maxSpawnsPerRun = n(savedDelegationLimits.maxSpawnsPerRun)
        limitsPatch.maxConcurrentSpawns = n(savedDelegationLimits.maxConcurrentSpawns)
      }
      spec.limits = limitsPatch
    }
    if (savedChannels) {
      const err = validateChannelRows()
      if (err) {
        channelError.value = err
        specSaveError.value = err
        return false
      }
      spec.channels = savedChannels.length ? savedChannels.map(c => ({ ...c, name: c.name.trim() })) : null
    }

    const authority = captureAuthority()
    const name = options.name()
    const gen = scopeGeneration
    const savedRegions: string[] = []
    if (savedPersona) savedRegions.push('persona')
    if (savedModel && savedBackend) { savedRegions.push('model', 'backend') }
    if (savedPolicy) savedRegions.push('policy')
    if (savedDelegationLimits) savedRegions.push('delegationLimits')
    if (savedChannels) savedRegions.push('channels')
    for (const r of savedRegions) inFlightRegions.add(r)
    specSaving.value = true
    savingRuntime.value = Boolean(savedModel && savedBackend)
    try {
      const result = await mutate(authority.store, {
        run: () => authority.api.patchAgent(name, { spec }),
        success: 'Saved agent configuration.',
        failure: 'Could not save agent configuration',
        reload: ['agents'],
        awaitReload: true,
        onFailure: e => {
          if (!isCurrentScope(authority, name, gen)) return false
          specSaveError.value = errorMessage(e)
          return true
        },
      })
      if (!isCurrentScope(authority, name, gen) || !result) return false
      const current = pickFreshAgent(agent.value, result)
      const toHydrate: { persona?: boolean; model?: boolean; policy?: boolean; delegationLimits?: boolean; backend?: boolean; channels?: boolean } = {}
      const cleanPersona = savedPersona ? same(draftPersona.value, savedPersona) : false
      const cleanModel = savedModel ? same(draftModel.value, savedModel) : false
      const cleanBackend = savedBackend ? same(draftBackend.value, savedBackend) : false
      const cleanPolicy = savedPolicy ? same(draftPolicy.value, savedPolicy) : false
      const cleanDelegationLimits = savedDelegationLimits ? same(draftDelegationLimits.value, savedDelegationLimits) : false
      const cleanChannels = savedChannels ? same(draftChannels.value, savedChannels) : false
      if (cleanPersona) toHydrate.persona = true
      if (cleanModel) toHydrate.model = true
      if (cleanBackend) toHydrate.backend = true
      if (cleanPolicy) toHydrate.policy = true
      if (cleanDelegationLimits) toHydrate.delegationLimits = true
      if (cleanChannels) toHydrate.channels = true
      syncCleanRegions(current, toHydrate)
      if (savedPersona) personaDirtyAtEdit.value = cleanPersona ? false : personaDirty.value
      if (savedModel) modelDirtyAtEdit.value = cleanModel ? false : modelDirty.value
      if (savedBackend) backendDirtyAtEdit.value = cleanBackend ? false : backendDirty.value
      if (savedPolicy) policyDirtyAtEdit.value = cleanPolicy ? false : policyDirty.value
      if (savedDelegationLimits) delegationLimitsDirtyAtEdit.value = cleanDelegationLimits ? false : delegationLimitsDirty.value
      if (savedChannels) channelsDirtyAtEdit.value = cleanChannels ? false : channelsDirty.value
      return true
    } finally {
      if (gen === scopeGeneration) {
        for (const r of savedRegions) inFlightRegions.delete(r)
      }
      if (isCurrentScope(authority, name, gen)) {
        specSaving.value = false
        savingRuntime.value = false
      }
    }
  }

  // ---- identity -------------------------------------------------------------

  const serviceAccount = computed(() => agent.value?.status?.serviceAccount)
  const identityCondition = computed(() => condition(agent.value, 'IdentityReady'))
  const modelUsable = computed(() => condition(agent.value, 'ModelUsable'))
  const toolsUsable = computed(() => condition(agent.value, 'ToolConnectionsUsable'))
  const grantModels = computed(() => agent.value ? agentModels(agent.value) : [])
  const grantTools = computed(() => agent.value ? agentToolConnections(agent.value) : [])
  const grantEdge = computed(() => agent.value?.spec.runtime?.type === 'Harness' ? agent.value.spec.runtime.harness?.edgeRef?.name || '' : '')
  const usesDenied = computed(() => [modelUsable.value, toolsUsable.value].filter(c => c && c.status === 'False'))

  // What the agent's ServiceAccount holds now: per Model and ToolConnection
  // the grants (shared with the ai add-on's pages) it is on, and its own
  // machine and workspace-tools bindings.
  const access = ref<AgentAccess | null>(null)
  const accessError = ref('')
  const accessLoading = ref(false)
  const revoking = ref('')
  let accessSerial = 0
  async function loadAccess(): Promise<void> {
    const target = agent.value
    if (!target?.status?.serviceAccount?.name && !target?.metadata.uid) { access.value = null; return }
    const serial = ++accessSerial
    const authority = captureAuthority()
    const agentName = options.name()
    const gen = scopeGeneration
    accessLoading.value = true
    try {
      const out = await authority.api.agentAccess(target)
      if (serial !== accessSerial || !isCurrentScope(authority, agentName, gen)) return
      access.value = out
      accessError.value = ''
    } catch (e) {
      if (serial === accessSerial && isCurrentScope(authority, agentName, gen)) accessError.value = errorMessage(e)
    } finally {
      if (serial === accessSerial) accessLoading.value = false
    }
  }
  watch(() => {
    const target = agent.value
    if (!target) return ''
    return JSON.stringify([target.metadata.uid, target.status?.serviceAccount?.name, workspacePermissions.value, ...grantModels.value, '|', ...grantTools.value, grantEdge.value])
  }, () => { void loadAccess() }, { immediate: true })
  const missingUses = computed(() => (access.value?.uses ?? []).filter(use => !use.grants.length))
  const roleUpdating = ref<WorkspaceRoleName | null>(null)
  const roleFeedback = reactive<Record<string, { status: ConfigSaveStatus; error: string }>>({
    [APP_BUILDER_ROLE]: { status: 'idle', error: '' },
  })
  // Whether the role the level asks for is bound, and the other one gone.
  const workspaceAccessBadge = computed<{ status: string; tone: 'success' | 'warning' | 'muted' }>(() => {
    const level = workspacePermissions.value
    if (access.value) {
      const read = access.value.workspaceAccess
      const write = access.value.workspaceTools
      if (level === 'None') return read || write ? { status: 'Removing', tone: 'warning' } : { status: 'Off', tone: 'muted' }
      const wanted = level === 'Write' ? write : read
      const stale = level === 'Write' ? read : write
      if (wanted && !stale) return { status: 'Bound', tone: 'success' }
    }
    if (!access.value && accessLoading.value) return { status: 'Checking', tone: 'muted' }
    if (accessError.value && !access.value) return { status: 'Unknown', tone: 'muted' }
    return { status: 'Binding', tone: 'warning' }
  })
  function roleGrantBadge(held: boolean | undefined, role: WorkspaceRoleName): { status: string; tone: 'success' | 'warning' | 'muted' } {
    if (roleUpdating.value === role) return { status: held ? 'Removing' : 'Binding', tone: 'warning' }
    if (held) return { status: 'Bound', tone: 'success' }
    if (!access.value && accessLoading.value) return { status: 'Checking', tone: 'muted' }
    if (accessError.value && !access.value) return { status: 'Unknown', tone: 'muted' }
    return { status: 'Off', tone: 'muted' }
  }
  const appBuilderBadge = computed(() => roleGrantBadge(access.value?.appBuilder, APP_BUILDER_ROLE))
  async function setWorkspaceRole(role: WorkspaceRoleName, enabled: boolean, input?: HTMLInputElement | null): Promise<void> {
    const target = agent.value
    const currentAccess = access.value
    const currentlyHeld = Boolean(currentAccess?.appBuilder)
    const revert = () => { if (input) input.checked = currentlyHeld }
    if (!target || !currentAccess || roleUpdating.value || currentlyHeld === enabled) {
      revert()
      return
    }

    const authority = captureAuthority()
    const agentName = options.name()
    const gen = scopeGeneration
    const label = 'app building'
    if (!enabled) {
      if (!(await confirmDialog({
        title: `Revoke ${label} access?`,
        message: `${target.metadata.name} will no longer be able to create or edit development apps in this workspace.`,
        confirmLabel: 'Revoke',
        danger: true,
      }))) {
        revert()
        return
      }
    }

    if (!isCurrentScope(authority, agentName, gen) || agent.value?.metadata.uid !== target.metadata.uid || roleUpdating.value) {
      revert()
      return
    }
    roleUpdating.value = role
    roleFeedback[role] = { status: 'pending', error: '' }
    try {
      if (enabled) {
        await authority.api.grantWorkspaceRole(target, role)
      } else {
        await authority.api.revokeWorkspaceRole(target, role, currentAccess.appBuilderBindings)
      }
      if (!isCurrentScope(authority, agentName, gen)) return
      roleFeedback[role] = { status: 'saved', error: '' }
      toast('ok', enabled ? `Granted ${label} access to ${target.metadata.name}.` : `Removed ${label} access from ${target.metadata.name}.`)
      await loadAccess()
    } catch (e) {
      revert()
      const msg = errorMessage(e)
      if (isCurrentScope(authority, agentName, gen)) {
        roleFeedback[role] = { status: 'error', error: msg }
        toast('error', `Could not update ${label}: ${msg}`)
      }
    } finally {
      if (gen === scopeGeneration && roleUpdating.value === role) roleUpdating.value = null
    }
  }
  const setAppBuilder = (enabled: boolean, input?: HTMLInputElement | null) => setWorkspaceRole(APP_BUILDER_ROLE, enabled, input)
  function useLabel(resource: UseResource): string { return resource === 'models' ? 'Model' : 'Tool connection' }
  function managedByLabel(addon: string): string {
    const trimmed = addon.trim()
    if (!trimmed) return 'Add-on managed'
    const titled = trimmed[0].toUpperCase() + trimmed.slice(1)
    return /\badd-on$/i.test(titled) ? titled : `${titled} add-on`
  }
  function grantVia(grant: Grant, resource: UseResource, name: string): string {
    if (grant.binding === useGrantName(resource, name)) return 'this object\'s grant'
    return grant.broad ? `${grant.role} (every ${resource === 'models' ? 'model' : 'tool connection'})` : grant.binding
  }

  async function revokeUse(resource: UseResource, name: string, grant: Grant): Promise<void> {
    const target = agent.value
    const sa = target?.status?.serviceAccount
    if (!target || !sa?.name || revoking.value) return
    const authority = captureAuthority()
    const agentName = options.name()
    const gen = scopeGeneration
    const saNamespace = sa.namespace || 'default'
    const saName = sa.name
    const kind = useLabel(resource).toLowerCase()
    const message = grant.broad
      ? `This revokes ${grant.role} across every ${kind} in the workspace from ${target.metadata.name}, not just ${name}.`
      : `Remove ${grant.binding} so ${target.metadata.name} can no longer use ${kind} ${name}.`
    if (!(await confirmDialog({
      title: `Revoke ${name}?`,
      message,
      confirmLabel: 'Revoke',
      danger: true,
    }))) return
    const currentSA = agent.value?.status?.serviceAccount
    if (
      !isCurrentScope(authority, agentName, gen) ||
      agent.value?.metadata.uid !== target.metadata.uid ||
      currentSA?.name !== saName ||
      (currentSA?.namespace || 'default') !== saNamespace ||
      revoking.value
    ) return
    const key = `${resource}/${name}/${grant.binding}`
    revoking.value = key
    try {
      await authority.api.revokeUse(resource, name, grant.binding, serviceAccountSubject(saNamespace, saName))
      if (!isCurrentScope(authority, agentName, gen)) return
      toast('ok', `Removed ${subjectLabel(grant.subject)} from ${grant.binding}.`)
      await loadAccess()
    } catch (e) {
      if (isCurrentScope(authority, agentName, gen)) toast('error', `Could not revoke: ${errorMessage(e)}`)
    } finally {
      if (gen === scopeGeneration && revoking.value === key) revoking.value = ''
    }
  }

  async function revokeOwn(kind: 'edge'): Promise<void> {
    const target = agent.value
    if (!target || revoking.value) return
    const authority = captureAuthority()
    const agentName = options.name()
    const gen = scopeGeneration
    if (!(await confirmDialog({
      title: `Revoke access to ${grantEdge.value}?`,
      message: `Remove the grant allowing ${target.metadata.name} to use its machine and harness.`,
      confirmLabel: 'Revoke',
      danger: true,
    }))) return
    if (!isCurrentScope(authority, agentName, gen) || agent.value?.metadata.uid !== target.metadata.uid || revoking.value) return
    revoking.value = kind
    try {
      await authority.api.revokeEdge(target.metadata.name)
      if (!isCurrentScope(authority, agentName, gen)) return
      toast('ok', 'Removed the agent\'s access to its machine.')
      await loadAccess()
    } catch (e) {
      if (isCurrentScope(authority, agentName, gen)) toast('error', `Could not revoke: ${errorMessage(e)}`)
    } finally {
      if (gen === scopeGeneration && revoking.value === kind) revoking.value = ''
    }
  }

  // The add-on grants the agent's ServiceAccount the use of the Models and
  // ToolConnections it names, its machine, and the workspace role
  // spec.workspacePermissions asks for, itself (PermissionsReady says when).
  // The control writes the spec; the binding follows.
  async function setWorkspacePermissions(level: WorkspacePermissions): Promise<void> {
    if (!agent.value || workspacePermissions.value === level) return
    await save('identity', { workspacePermissions: level }, 'workspace access', () => { void loadAccess() })
  }

  const conditionList = computed(() => orderedConditions(agent.value?.status?.conditions))

  watch([options.store, options.name], () => {
    scopeGeneration += 1
    inFlightRegions.clear()
    personaDirtyAtEdit.value = false
    modelDirtyAtEdit.value = false
    policyDirtyAtEdit.value = false
    delegationLimitsDirtyAtEdit.value = false
    backendDirtyAtEdit.value = false
    channelsDirtyAtEdit.value = false
    approvalsDirtyAtEdit.value = false
    harnessError.value = ''
    channelError.value = ''
    channelActionBusy.value = ''
    slackRequestURL.value = ''
    specSaving.value = false
    savingRuntime.value = false
    specSaveError.value = ''
    executionSettingsOpen.value = false
    for (const region of Object.values(saveState)) {
      region.status = 'idle'
      region.error = ''
    }
    accessSerial += 1
    access.value = null
    accessError.value = ''
    accessLoading.value = false
    revoking.value = ''
    roleUpdating.value = null
    roleFeedback[APP_BUILDER_ROLE] = { status: 'idle', error: '' }
    const current = agent.value
    if (current) {
      hydrate(current, { persona: true, model: true, policy: true, delegationLimits: true, backend: true, channels: true })
      formHydrated.value = true
      hydratedVersion = current.metadata.resourceVersion || ''
      hydrateApprovals(current)
      approvalsHydrated = true
      approvalsHydratedVersion = current.metadata.resourceVersion || ''
      return
    }
    formHydrated.value = false
    hydratedVersion = ''
    approvalsHydrated = false
    approvalsHydratedVersion = ''
    displayName.value = ''
    description.value = ''
    systemPrompt.value = ''
    modelRef.value = ''
    backgroundModel.value = ''
    fallbacks.value = []
    hydratingBackend = true
    try {
      backendType.value = 'model'
      harnessEdge.value = ''
      harnessNameRef.value = ''
      harnessProviderRef.value = ''
      harnessDefaultModel.value = ''
      harnessBackgroundModel.value = ''
      harnessWorkspace.value = 'persistent'
      harnessGitHubConnection.value = ''
    } finally {
      hydratingBackend = false
    }
    autonomy.value = 'ask'
    maxToolTurns.value = ''
    timeoutSeconds.value = ''
    maxSpawnsPerRun.value = ''
    maxConcurrentSpawns.value = ''
    memoryEnabled.value = true
    maxNotes.value = ''
    channels.value = []
    approvalDrafts.interactive = ''
    approvalDrafts.background = ''
  }, { flush: 'sync' })

  return {
    domID,
    executionSummary,
    displayName,
    description,
    systemPrompt,
    modelRef,
    backgroundModel,
    fallbacks,
    backendType,
    harnessEdge,
    harnessNameRef,
    harnessOptions,
    harnessProviderRef,
    harnessProviderOptions,
    harnessDefaultModel,
    harnessDefaultModelOptions,
    harnessBackgroundModel,
    harnessBackgroundOptions,
    harnessWorkspace,
    harnessGitHubConnection,
    harnessError,
    autonomy,
    maxToolTurns,
    timeoutSeconds,
    maxSpawnsPerRun,
    maxConcurrentSpawns,
    memoryEnabled,
    maxNotes,
    channels,
    channelError,
    channelActionBusy,
    slackRequestURL,
    workspacePermissions,
    formHydrated,
    executionSettingsOpen,
    saveState,
    agent,
    agentReadState,
    modelSlice,
    toolSlice,
    channelSlice,
    edgeSlice,
    chatModelList,
    toolConnections,
    channelObjects,
    harnessStored,
    modelBacked,
    missingModel,
    missingFallbacks,
    unreadyFallbacks,
    fallbackStatusMessage,
    availableFallbacks,
    credentialOptions,
    backgroundOptions,
    fallbackOptions,
    fallbackSummary,
    selectedEdge,
    selectedEdgePermissionMode,
    selectedEdgePath,
    harnessAutoCapped,
    edgeOptions,
    workspaceOptions,
    selectedHarness,
    harnessWarning,
    githubConnectionOptions,
    channelOptions,
    backendCondition,
    backendReadinessStale,
    backendSummary,
    policySummary,
    personaDirty,
    modelDirty,
    policyDirty,
    delegationLimitsDirty,
    backendDirty,
    channelsDirty,
    approvalsDirty,
    hasDelegates,
    specDirtySections,
    hasDirtySpec,
    specSaving,
    savingRuntime,
    specSaveError,
    discardSpecChanges,
    saveAllDirtySpec,
    feedbackStatus,
    feedbackDescription,
    savePersona,
    saveModel,
    addFallback,
    removeFallback,
    maxToolTurnsError,
    timeoutSecondsError,
    maxNotesError,
    spawnsError,
    concurrentError,
    policyInvalid,
    delegationLimitsInvalid,
    savePolicy,
    saveBackend,
    toolEnabled,
    isUserScopedOAuth,
    toolAuthNote,
    toolReadyCondition,
    approvalDrafts,
    setToolLinked,
    setToolBackground,
    toolApprovalState,
    toolApprovalMode,
    setToolApprovalMode,
    saveApprovals,
    addChannel,
    removeChannel,
    patchChannelRow,
    setPrimaryChannel,
    saveChannels,
    inboundState,
    enableInbound,
    testChannel,
    serviceAccount,
    identityCondition,
    grantEdge,
    usesDenied,
    access,
    accessError,
    accessLoading,
    revoking,
    loadAccess,
    missingUses,
    APP_BUILDER_ROLE,
    roleUpdating,
    roleFeedback,
    workspaceAccessBadge,
    appBuilderBadge,
    setAppBuilder,
    useLabel,
    managedByLabel,
    grantVia,
    revokeUse,
    revokeOwn,
    setWorkspacePermissions,
    conditionList,
  }
}
