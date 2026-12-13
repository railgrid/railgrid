<script setup lang="ts">
// An agent's configuration: v1's Config pane, section by section, on the v2
// Agent spec. Each section saves on its own (a merge patch of the fields it
// owns) and says whether it is saved; tool grants save as they are toggled.
// The tools and automation sections teleport into their workbench tabs.
//
// Gone from v1 with the v2 API: budgets, toolsets, tool families and
// built-in capabilities, the run-output setting, and model credentials
// (Models are the ai add-on's now). New: the agent's identity (its
// ServiceAccount, and granting it what it uses) and memory. Delegates and
// self-configuration are AgentDelegationConfig's.
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ConditionsPanel from '@portal/portalkit/ConditionsPanel.vue'
import CopyValue from '@portal/portalkit/CopyValue.vue'
import FormSelect, { type FormSelectOption } from '@portal/portalkit/FormSelect.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { toast } from '@portal/portalkit/toast'
import { confirmDialog } from '@portal/portalkit/confirm'
import AIWorkbenchPane from '@portal/agentkit/AIWorkbenchPane.vue'
import { computed, reactive, ref, watch } from 'vue'
import { Check, ChevronRight, Circle, ExternalLink, Plus, Send, Star, Trash2, X } from 'lucide-vue-next'
import {
  APP_BUILDER_ROLE,
  WORKSPACE_TOOLS_ROLE,
  aiPageHref,
  edgesPageHref,
  errorMessage,
  followAddonLink,
  type AgentAccess,
  type ApiClient,
  type WorkspaceRoleName,
} from '../api'
import { serviceAccountSubject, subjectLabel, useGrantName, type Grant, type UseResource } from '../access'
import ConfigSaveFeedback, { type ConfigSaveStatus } from '../components/ConfigSaveFeedback.vue'
import SecretHandoff from '../components/SecretHandoff.vue'
import { MACOS_SERVER, edgeKey, edgeKeyOf, edgeLabel, edgeRefOf } from '../edges'
import { mutate } from '../mutate'
import type { Route } from '../routes'
import type { AppStore } from '../store'
import { condition, type Agent, type AgentChannelBinding, type Autonomy } from '../types'
import {
  WORKSPACE_MODES,
  agentModels,
  agentToolConnections,
  chatModels,
  edgeHarnessSummary,
  harnessLabel,
  harnessModels,
  harnessProblem,
  modelLabel,
  orderedConditions,
  providerAuthModeOf,
  providerTypeOf,
  supportsHarnessReasoningEffort,
} from '../agent-config'
import { useAgentDOMID, useAuthorityGuard, useStoreRevision } from '../vue/runtime'
import AgentsWorkbenchSection from './AgentsWorkbenchSection.vue'
import AgentDelegationConfig from '../components/AgentDelegationConfig.vue'
import Automation from './Automation.vue'

const domID = useAgentDOMID()

const AUTONOMY_MODES: { id: Autonomy; label: string; blurb: string }[] = [
  { id: 'suggest', label: 'Suggest', blurb: 'Every tool call waits for approval; memory, asking you and reading skills never wait.' },
  { id: 'ask', label: 'Ask', blurb: 'Only tools matched by a grant’s approval patterns wait for you.' },
  { id: 'auto', label: 'Auto', blurb: 'Tools run without asking. Use only with tools you trust unattended.' },
]

type BackendType = 'model' | 'harness'
// An agent has exactly ONE backend. The two are not variants of each other: a
// model-backed agent's turns run in the add-on against a chat Model and use
// the tools granted below; a harness-backed agent's turns run on a machine and
// use the harness's own tools, so no grant here applies to it.
const BACKEND_MODES: { id: BackendType; label: string; blurb: string }[] = [
  { id: 'model', label: 'Model', blurb: 'Uses a chat model and the tools configured for this agent.' },
  { id: 'harness', label: 'Coding harness', blurb: 'Runs Claude Code, Codex, or Antigravity on a Linux machine or a Mac with its own tools. Agent tool grants do not apply.' },
]

interface ChannelRow extends AgentChannelBinding { key: number }

type SaveRegion = 'persona' | 'model' | 'policy' | 'backend' | 'tools' | 'channels' | 'identity'

const props = withDefaults(defineProps<{
  store: AppStore
  api: ApiClient
  name: string
  /** Move the tools and automation sections into AgentDetail workbench panels. */
  workbenchSections?: boolean
  automationActive?: boolean
}>(), { workbenchSections: false, automationActive: true })
const emit = defineEmits<{ navigate: [route: Route, mode?: 'push' | 'replace'] }>()
const revision = useStoreRevision(() => props.store)
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)

const executionSummary = ref<HTMLElement | null>(null)
const displayName = ref('')
const description = ref('')
const systemPrompt = ref('')
const modelRef = ref('')
const backgroundModel = ref('')
const fallbacks = ref<string[]>([])
const backendType = ref<BackendType>('model')
const harnessEdge = ref('')
const harnessCredential = ref('')
const harnessReasoningEffort = ref('')
const harnessWorkspace = ref<'persistent' | 'ephemeral'>('persistent')
const harnessGitHubConnection = ref('')
const harnessError = ref('')
const autonomy = ref<Autonomy>('ask')
const maxToolTurns = ref('')
const timeoutSeconds = ref('')
const memoryEnabled = ref(true)
const maxNotes = ref('')
const channels = ref<ChannelRow[]>([])
const channelError = ref('')
const slackRequestURL = ref('')
// spec.workspaceAccess as the server has it: the toggle writes it at once.
const workspaceAccess = computed(() => agent.value?.spec.workspaceAccess !== false)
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

const agent = computed(() => { revision.value; return props.store.agent(props.name) })
const agentReadState = computed(() => { revision.value; return props.store.agents })
const modelSlice = computed(() => { revision.value; return props.store.models })
const toolSlice = computed(() => { revision.value; return props.store.toolConnections })
const channelSlice = computed(() => { revision.value; return props.store.channels })
const edgeSlice = computed(() => { revision.value; return props.store.edges })
const chatModelList = computed(() => { revision.value; return chatModels(props.store) })
const harnessModelList = computed(() => { revision.value; return harnessModels(props.store) })
const toolConnections = computed(() => toolSlice.value.data)
const channelObjects = computed(() => channelSlice.value.data)
const harnessStored = computed(() => agent.value?.spec.runtime?.type === 'Harness')
const modelBacked = computed(() => backendType.value === 'model')

const missingModel = computed(() => modelSlice.value.hasSnapshot && Boolean(modelRef.value) &&
  !chatModelList.value.some(model => model.metadata.name === modelRef.value))
const missingFallbacks = computed(() => modelSlice.value.hasSnapshot
  ? fallbacks.value.filter(name => !chatModelList.value.some(model => model.metadata.name === name))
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
const edgeOptions = computed<FormSelectOption[]>(() => [
  { value: '', label: '— pick a machine —' },
  ...(harnessEdge.value && edgeSlice.value.hasSnapshot && !selectedEdge.value ? [{ value: harnessEdge.value, label: `${edgeLabel(harnessEdge.value)} — not found`, disabled: true }] : []),
  ...edgeSlice.value.data.map(edge => ({
    value: edgeKeyOf(edge),
    label: `${edge.spec?.displayName || edge.metadata.name}${edge.kind === MACOS_SERVER ? ', Mac' : ''} (${edgeHarnessSummary(edge)})`,
  })),
])
const harnessCredentialOptions = computed<FormSelectOption[]>(() => [
  { value: '', label: '— pick a harness credential —' },
  ...harnessModelList.value.map(model => ({
    value: model.metadata.name,
    label: `${modelLabel(model)} (${harnessLabel(providerTypeOf(props.store, model))})`,
  })),
])
const workspaceOptions = computed<FormSelectOption[]>(() => WORKSPACE_MODES.map(mode => ({ value: mode.id, label: mode.label })))
const selectedHarnessModel = computed(() => harnessModelList.value.find(model => model.metadata.name === harnessCredential.value))
const selectedHarnessProvider = computed(() => providerTypeOf(props.store, selectedHarnessModel.value))
const selectedHarnessHostAuth = computed(() => providerAuthModeOf(props.store, selectedHarnessModel.value) === 'host')
const selectedHarness = computed(() => harnessLabel(selectedHarnessProvider.value))
const harnessWarning = computed(() => harnessProblem(selectedEdge.value, selectedHarnessProvider.value, selectedHarnessHostAuth.value))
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
function snapshotBackend(a: Agent) {
  const h = a.spec.runtime?.harness
  return {
    type: (a.spec.runtime?.type === 'Harness' ? 'harness' : 'model') as BackendType,
    edge: edgeKey(h?.edgeRef?.kind, h?.edgeRef?.name || ''),
    credential: h?.modelRef?.name || '',
    reasoningEffort: h?.reasoningEffort || '',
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
const draftBackend = computed(() => ({
  type: backendType.value, edge: harnessEdge.value, credential: harnessCredential.value,
  reasoningEffort: harnessReasoningEffort.value.trim(), workspace: harnessWorkspace.value, github: harnessGitHubConnection.value,
}))
const draftChannels = computed(() => channels.value.map(({ key: _key, ...rest }) => ({ name: rest.name, channelRef: { name: rest.channelRef.name }, ...(rest.primary ? { primary: true } : {}) })))

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)
const personaDirty = computed(() => !!agent.value && !same(draftPersona.value, snapshotPersona(agent.value)))
const modelDirty = computed(() => !!agent.value && !same(draftModel.value, snapshotModel(agent.value)))
const policyDirty = computed(() => !!agent.value && !same(draftPolicy.value, snapshotPolicy(agent.value)))
const backendDirty = computed(() => !!agent.value && !same(draftBackend.value, snapshotBackend(agent.value)))
const channelsDirty = computed(() => !!agent.value && !same(draftChannels.value, snapshotChannels(agent.value)))

function hydrate(a: Agent, regions: { persona?: boolean; model?: boolean; policy?: boolean; backend?: boolean; channels?: boolean }): void {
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
  if (regions.backend) {
    const b = snapshotBackend(a)
    backendType.value = b.type; harnessEdge.value = b.edge; harnessCredential.value = b.credential
    harnessReasoningEffort.value = b.reasoningEffort; harnessWorkspace.value = b.workspace; harnessGitHubConnection.value = b.github
  }
  if (regions.channels) {
    channels.value = snapshotChannels(a).map(c => ({ ...c, key: ++rowKey }))
  }
}

// Whether the person has edited a section since it was last saved or read.
const personaDirtyAtEdit = ref(false)
const modelDirtyAtEdit = ref(false)
const policyDirtyAtEdit = ref(false)
const backendDirtyAtEdit = ref(false)
const channelsDirtyAtEdit = ref(false)
// A section the person has not touched follows the server; one they are
// editing keeps their draft.
let hydratedVersion = ''
watch(agent, current => {
  if (!current) return
  const version = current.metadata.resourceVersion || ''
  if (!formHydrated.value) {
    hydrate(current, { persona: true, model: true, policy: true, backend: true, channels: true })
    formHydrated.value = true
    hydratedVersion = version
    return
  }
  if (version === hydratedVersion) return
  hydratedVersion = version
  hydrate(current, {
    persona: !personaDirtyAtEdit.value,
    model: !modelDirtyAtEdit.value,
    policy: !policyDirtyAtEdit.value,
    backend: !backendDirtyAtEdit.value,
    channels: !channelsDirtyAtEdit.value,
  })
}, { immediate: true })
watch(draftPersona, () => { if (formHydrated.value) personaDirtyAtEdit.value = personaDirty.value })
watch(draftModel, () => { if (formHydrated.value) modelDirtyAtEdit.value = modelDirty.value })
watch(draftPolicy, () => { if (formHydrated.value) policyDirtyAtEdit.value = policyDirty.value })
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
async function save(region: SaveRegion, spec: Record<string, unknown>, label: string, after?: () => void): Promise<boolean> {
  if (saveState[region].status === 'pending' || !agent.value) return false
  const authority = captureAuthority()
  const name = props.name
  saveState[region].status = 'pending'
  saveState[region].error = ''
  const result = await mutate(authority.store, {
    run: () => authority.api.patchAgent(name, { spec }),
    failure: `Could not save ${label}`,
    reload: ['agents'],
    awaitReload: true,
    onFailure: e => {
      if (!authorityIsCurrent(authority)) return false
      saveState[region].status = 'error'
      saveState[region].error = `Could not save ${label}. ${errorMessage(e)}`
      return true
    },
  })
  if (!authorityIsCurrent(authority)) return false
  if (result) {
    saveState[region].status = 'saved'
    after?.()
    return true
  }
  return false
}

function savePersona(): void {
  void save('persona', {
    displayName: draftPersona.value.displayName || props.name,
    description: draftPersona.value.description || null,
    systemPrompt: draftPersona.value.systemPrompt || null,
  }, 'persona', () => { personaDirtyAtEdit.value = false })
}

function saveModel(): void {
  if (!modelRef.value) {
    saveState.model.status = 'error'
    saveState.model.error = 'Choose a default model.'
    return
  }
  void save('model', {
    runtime: {
      type: 'Model',
      harness: null,
      model: {
        modelRef: { name: modelRef.value },
        background: backgroundModel.value ? { name: backgroundModel.value } : null,
        fallbacks: fallbacks.value.length ? fallbacks.value.map(name => ({ name })) : null,
      },
    },
  }, 'model', () => { modelDirtyAtEdit.value = false })
}

function addFallback(value: string): void {
  if (value && !fallbacks.value.includes(value)) fallbacks.value = [...fallbacks.value, value]
}
function removeFallback(index: number): void {
  fallbacks.value = fallbacks.value.filter((_, i) => i !== index)
}

function validateLimit(raw: string): string {
  const v = raw.trim()
  if (!v) return ''
  if (!/^\d+$/.test(v) || Number(v) <= 0 || Number(v) > 2147483647) return 'Enter a whole number greater than zero, or leave blank.'
  return ''
}
const maxToolTurnsError = computed(() => validateLimit(maxToolTurns.value))
const timeoutSecondsError = computed(() => validateLimit(timeoutSeconds.value))
const maxNotesError = computed(() => validateLimit(maxNotes.value))
const policyInvalid = computed(() => Boolean(maxToolTurnsError.value || timeoutSecondsError.value || maxNotesError.value))

function savePolicy(): void {
  if (policyInvalid.value) return
  const n = (v: string) => (v.trim() ? Number(v.trim()) : null)
  void save('policy', {
    autonomy: autonomy.value,
    limits: { maxToolTurns: n(maxToolTurns.value), timeoutSeconds: n(timeoutSeconds.value) },
    memory: { enabled: memoryEnabled.value, maxNotes: n(maxNotes.value) },
  }, 'autonomy, memory and limits', () => { policyDirtyAtEdit.value = false })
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
    void save('backend', {
      runtime: { type: 'Model', harness: null, model: { modelRef: { name: modelRef.value } } },
    }, 'the backend', () => { backendDirtyAtEdit.value = false })
    return
  }
  if (!harnessEdge.value) { harnessError.value = 'Pick the machine this agent runs its turns on.'; return }
  if (!harnessCredential.value) { harnessError.value = 'Pick the harness credential its turns run with.'; return }
  const effort = supportsHarnessReasoningEffort(selectedHarnessProvider.value) ? harnessReasoningEffort.value.trim() : ''
  if (effort && !/^[a-z][a-z0-9_-]{0,31}$/.test(effort)) {
    harnessError.value = 'Use up to 32 lowercase letters, digits, dashes, or underscores for the reasoning effort. Start with a letter.'
    return
  }
  void save('backend', {
    runtime: {
      type: 'Harness',
      model: null,
      harness: {
        edgeRef: edgeRefOf(harnessEdge.value),
        modelRef: { name: harnessCredential.value },
        reasoningEffort: effort || null,
        workspace: harnessWorkspace.value,
        githubConnectionRef: harnessGitHubConnection.value ? { name: harnessGitHubConnection.value } : null,
      },
    },
  }, 'the backend', () => { backendDirtyAtEdit.value = false })
}

// ---- tools ------------------------------------------------------------------

function grantConnections(a: Agent, background: boolean): string[] {
  return ((background ? a.spec.tools?.background : a.spec.tools?.interactive)?.connections || []).map(c => c.name)
}
function toolEnabled(a: Agent, name: string, background = false): boolean {
  return grantConnections(a, background).includes(name)
}
const approvalDrafts = reactive<{ interactive: string; background: string }>({ interactive: '', background: '' })
watch(agent, a => {
  if (!a || saveState.tools.status === 'pending') return
  approvalDrafts.interactive = (a.spec.tools?.interactive?.requireApproval || []).join(', ')
  approvalDrafts.background = (a.spec.tools?.background?.requireApproval || []).join(', ')
}, { immediate: true })

function patterns(text: string): string[] {
  return text.split(/[,\n]/).map(p => p.trim()).filter(Boolean)
}

async function writeTools(a: Agent, interactive: string[], background: string[]): Promise<void> {
  await save('tools', {
    tools: {
      interactive: { connections: interactive.map(name => ({ name })), requireApproval: patterns(approvalDrafts.interactive) },
      background: { connections: background.map(name => ({ name })), requireApproval: patterns(approvalDrafts.background) },
    },
  }, 'tool access')
  void a
}

function setToolLinked(a: Agent, name: string, on: boolean): void {
  const interactive = grantConnections(a, false).filter(n => n !== name)
  let background = grantConnections(a, true)
  if (on) interactive.push(name)
  else background = background.filter(n => n !== name)
  void writeTools(a, interactive, background)
}
function setToolBackground(a: Agent, name: string, on: boolean): void {
  const background = grantConnections(a, true).filter(n => n !== name)
  if (on) background.push(name)
  void writeTools(a, grantConnections(a, false), background)
}
function saveApprovals(): void {
  if (!agent.value) return
  void writeTools(agent.value, grantConnections(agent.value, false), grantConnections(agent.value, true))
}

// ---- channels ---------------------------------------------------------------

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
function saveChannels(): void {
  channelError.value = ''
  const names = new Set<string>()
  for (const row of channels.value) {
    if (!row.name.trim()) { channelError.value = 'Give every channel a role name, such as primary or incidents.'; return }
    if (names.has(row.name.trim())) { channelError.value = `The role “${row.name.trim()}” is used twice.`; return }
    names.add(row.name.trim())
    if (!row.channelRef.name) { channelError.value = `Pick a channel for “${row.name.trim()}”.`; return }
  }
  void save('channels', {
    channels: draftChannels.value.length ? draftChannels.value.map(c => ({ ...c, name: c.name.trim() })) : null,
  }, 'channels', () => { channelsDirtyAtEdit.value = false })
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
  const authority = captureAuthority()
  const result = await mutate(authority.store, {
    run: () => authority.api.enableInbound(name),
    failure: 'Could not enable inbound',
    reload: ['channels'],
  })
  if (!result || !authorityIsCurrent(authority)) return
  if (channelObject(name)?.spec.type === 'slack' && result.webhookURL) slackRequestURL.value = result.webhookURL
  toast(result.registered ? 'ok' : 'info', result.note || (result.registered ? 'Inbound messages are on.' : 'Inbound URL ready.'))
}
async function testChannel(name: string): Promise<void> {
  const authority = captureAuthority()
  const result = await mutate(authority.store, {
    run: () => authority.api.testChannel(name),
    failure: 'Channel test failed',
  })
  if (result && authorityIsCurrent(authority)) toast(result.ok ? 'ok' : 'error', result.message || (result.ok ? 'Test message sent.' : 'The test failed.'))
}

// ---- identity ---------------------------------------------------------------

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
  accessLoading.value = true
  try {
    const out = await authority.api.agentAccess(target)
    if (serial !== accessSerial || !authorityIsCurrent(authority)) return
    access.value = out
    accessError.value = ''
  } catch (e) {
    if (serial === accessSerial && authorityIsCurrent(authority)) accessError.value = errorMessage(e)
  } finally {
    if (serial === accessSerial) accessLoading.value = false
  }
}
watch(() => {
  const target = agent.value
  if (!target) return ''
  return JSON.stringify([target.metadata.uid, target.status?.serviceAccount?.name, workspaceAccess.value, ...grantModels.value, '|', ...grantTools.value, grantEdge.value])
}, () => { void loadAccess() }, { immediate: true })
const missingUses = computed(() => (access.value?.uses ?? []).filter(use => !use.grants.length))
const roleUpdating = ref<WorkspaceRoleName | null>(null)
const roleFeedback = reactive<Record<string, { status: ConfigSaveStatus; error: string }>>({
  [APP_BUILDER_ROLE]: { status: 'idle', error: '' },
  [WORKSPACE_TOOLS_ROLE]: { status: 'idle', error: '' },
})
const workspaceAccessBadge = computed<{ status: string, tone: 'success' | 'warning' | 'muted' }>(() => {
  if (!workspaceAccess.value) {
    return access.value?.workspaceAccess
      ? { status: 'Removing', tone: 'warning' }
      : { status: 'Off', tone: 'muted' }
  }
  if (access.value?.workspaceAccess) return { status: 'Bound', tone: 'success' }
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
const workspaceToolsBadge = computed(() => roleGrantBadge(access.value?.workspaceTools, WORKSPACE_TOOLS_ROLE))
async function setWorkspaceRole(role: WorkspaceRoleName, enabled: boolean, input?: HTMLInputElement | null): Promise<void> {
  const target = agent.value
  const currentAccess = access.value
  const isAppBuilder = role === APP_BUILDER_ROLE
  const currentlyHeld = isAppBuilder ? Boolean(currentAccess?.appBuilder) : Boolean(currentAccess?.workspaceTools)
  const revert = () => { if (input) input.checked = currentlyHeld }
  if (!target || !currentAccess || roleUpdating.value || currentlyHeld === enabled) {
    revert()
    return
  }

  const authority = captureAuthority()
  const label = isAppBuilder ? 'app building' : 'workspace tools'
  if (!enabled) {
    if (!(await confirmDialog({
      title: `Revoke ${label} access?`,
      message: isAppBuilder
        ? `${target.metadata.name} will no longer be able to create or edit development apps in this workspace.`
        : `${target.metadata.name} will no longer hold ${role} write access across bound add-ons.`,
      confirmLabel: 'Revoke',
      danger: true,
    }))) {
      revert()
      return
    }
  } else if (!isAppBuilder) {
    if (!(await confirmDialog({
      title: 'Grant full workspace tools?',
      message: `This binds ${role} to ${target.metadata.name}, allowing it to create, update, and delete objects across every add-on bound in this workspace.`,
      confirmLabel: 'Grant access',
    }))) {
      revert()
      return
    }
  }

  if (!authorityIsCurrent(authority) || agent.value?.metadata.uid !== target.metadata.uid || roleUpdating.value) {
    revert()
    return
  }
  roleUpdating.value = role
  roleFeedback[role] = { status: 'pending', error: '' }
  try {
    if (enabled) {
      await authority.api.grantWorkspaceRole(target, role)
    } else {
      const bindingNames = isAppBuilder ? currentAccess.appBuilderBindings : currentAccess.workspaceToolsBindings
      await authority.api.revokeWorkspaceRole(target, role, bindingNames)
    }
    if (!authorityIsCurrent(authority)) return
    roleFeedback[role] = { status: 'saved', error: '' }
    toast('ok', enabled ? `Granted ${label} access to ${target.metadata.name}.` : `Removed ${label} access from ${target.metadata.name}.`)
    await loadAccess()
  } catch (e) {
    revert()
    const msg = errorMessage(e)
    if (authorityIsCurrent(authority)) {
      roleFeedback[role] = { status: 'error', error: msg }
      toast('error', `Could not update ${label}: ${msg}`)
    }
  } finally {
    if (roleUpdating.value === role) roleUpdating.value = null
  }
}
const setAppBuilder = (enabled: boolean, input?: HTMLInputElement | null) => setWorkspaceRole(APP_BUILDER_ROLE, enabled, input)
const setWorkspaceTools = (enabled: boolean, input?: HTMLInputElement | null) => setWorkspaceRole(WORKSPACE_TOOLS_ROLE, enabled, input)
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
    !authorityIsCurrent(authority) ||
    agent.value?.metadata.uid !== target.metadata.uid ||
    currentSA?.name !== saName ||
    (currentSA?.namespace || 'default') !== saNamespace ||
    revoking.value
  ) return
  const key = `${resource}/${name}/${grant.binding}`
  revoking.value = key
  try {
    await authority.api.revokeUse(resource, name, grant.binding, serviceAccountSubject(saNamespace, saName))
    if (!authorityIsCurrent(authority)) return
    toast('ok', `Removed ${subjectLabel(grant.subject)} from ${grant.binding}.`)
    await loadAccess()
  } catch (e) {
    if (authorityIsCurrent(authority)) toast('error', `Could not revoke: ${errorMessage(e)}`)
  } finally {
    if (revoking.value === key) revoking.value = ''
  }
}

async function revokeOwn(kind: 'edge'): Promise<void> {
  const target = agent.value
  if (!target || revoking.value) return
  const authority = captureAuthority()
  if (!(await confirmDialog({
    title: `Revoke access to ${grantEdge.value}?`,
    message: `Remove the grant allowing ${target.metadata.name} to use its machine and harness.`,
    confirmLabel: 'Revoke',
    danger: true,
  }))) return
  if (!authorityIsCurrent(authority) || agent.value?.metadata.uid !== target.metadata.uid || revoking.value) return
  revoking.value = kind
  try {
    await authority.api.revokeEdge(target.metadata.name)
    if (!authorityIsCurrent(authority)) return
    toast('ok', 'Removed the agent\'s access to its machine.')
    await loadAccess()
  } catch (e) {
    if (authorityIsCurrent(authority)) toast('error', `Could not revoke: ${errorMessage(e)}`)
  } finally {
    if (revoking.value === kind) revoking.value = ''
  }
}

// The add-on grants the agent's ServiceAccount the use of the Models and
// ToolConnections it names, its machine, and the workspace-access role
// while spec.workspaceAccess is on, itself (PermissionsReady says when). The
// toggle writes the spec; the binding follows.
async function setWorkspaceAccess(enabled: boolean): Promise<void> {
  if (!agent.value || workspaceAccess.value === enabled) return
  await save('identity', { workspaceAccess: enabled }, 'workspace access', () => { void loadAccess() })
}

const conditionList = computed(() => orderedConditions(agent.value?.status?.conditions))
</script>

<template>
  <AIWorkbenchPane body-overflow="visible" class="agents-config-pane" title="Config" description="Edit this agent’s instructions, model, identity and operating settings.">
  <div v-if="!formHydrated && agentReadState.error" class="k-card agents-state agents-state-error" role="alert">
    Could not load configuration. {{ agentReadState.error }}
    <button class="k-btn k-btn--ghost" type="button" :disabled="agentReadState.loading" @click="store.refresh('agents')">{{ agentReadState.loading ? 'Retrying…' : 'Retry' }}</button>
  </div>
  <LoadingSkeleton v-else-if="!agent || !formHydrated" label="Loading configuration…" />
  <template v-else>
    <AgentsWorkbenchSection class="agents-config-sec" :heading-id="domID('agent-persona-heading')" title="Instructions">
      <textarea v-model="systemPrompt" class="k-input" rows="5" :aria-labelledby="domID('agent-persona-heading')" placeholder="Describe how this agent should help."></textarea>
      <details class="agents-setting-disclosure">
        <summary><span>Agent name and description</span><ChevronRight :size="16" aria-hidden="true" /></summary>
        <div class="agents-setting-disclosure__body">
          <label>Display name<input v-model="displayName" class="k-input" /></label>
          <label>Description<input v-model="description" class="k-input" placeholder="What this agent is for — shown to you, not to the model." /></label>
        </div>
      </details>
      <div class="agents-form-actions">
        <button class="k-btn k-btn--primary" type="button" :disabled="saveState.persona.status === 'pending'" :aria-busy="saveState.persona.status === 'pending' ? 'true' : undefined" :aria-describedby="feedbackDescription('persona', personaDirty)" @click="savePersona"><Check :stroke-width="1.75" aria-hidden="true" /> {{ saveState.persona.status === 'pending' ? 'Saving persona…' : 'Save persona' }}</button>
        <ConfigSaveFeedback :id="domID('agent-persona-save-feedback')" action="persona" :status="feedbackStatus('persona', personaDirty)" :error="saveState.persona.error" />
      </div>
    </AgentsWorkbenchSection>

    <AgentsWorkbenchSection v-if="modelBacked" class="agents-config-sec" :heading-id="domID('agent-model-heading')" title="Default model" description="The Model interactive turns run on. Models are managed in the AI add-on.">
      <template v-if="modelSlice.hasSnapshot && modelSlice.errorStatus !== 403 && chatModelList.length" #actions>
        <a class="k-btn k-btn--ghost" :href="aiPageHref(api.ctx, 'models')" @click="followAddonLink(api.ctx, 'ai', 'models', $event)">Manage models in AI</a>
      </template>
      <InlineNotification
        v-if="modelSlice.errorStatus === 403"
        tone="warning"
        message="You may not list this workspace’s models. Ask a workspace administrator for access."
      />
      <div v-else-if="modelSlice.error && !modelSlice.hasSnapshot" class="agents-state agents-state-error" role="alert">
        <span>Could not load models. {{ modelSlice.error }}</span>
        <button class="k-btn k-btn--ghost secondary" type="button" :disabled="modelSlice.loading" @click="store.refresh('models')">{{ modelSlice.loading ? 'Retrying…' : 'Retry' }}</button>
      </div>
      <LoadingSkeleton v-else-if="!modelSlice.hasSnapshot" label="Loading models…" compact />
      <div v-else-if="modelSlice.error" class="agents-stale" role="status">
        Showing the last loaded models. {{ modelSlice.error }}
        <button class="k-btn k-btn--ghost secondary" type="button" :disabled="modelSlice.loading" @click="store.refresh('models')">{{ modelSlice.loading ? 'Retrying…' : 'Retry' }}</button>
      </div>
      <template v-if="modelSlice.hasSnapshot && modelSlice.errorStatus !== 403">
        <InlineNotification
          v-if="missingModel || !chatModelList.length"
          :id="domID('agent-model-unavailable')"
          tone="warning"
          :title="missingModel ? 'Selected model is unavailable' : 'Add a model to continue'"
        >
          <template v-if="missingModel">The configured model <code>{{ modelRef }}</code> is not in this workspace. </template>{{ chatModelList.length ? 'Choose a replacement below to restore this agent.' : 'Add a chat model in the AI add-on to restore this agent.' }}
        </InlineNotification>
        <label v-if="chatModelList.length">
          <span :id="domID('agent-model-credential-label')" class="sr-only">Default model</span>
          <FormSelect v-model="modelRef" :options="credentialOptions" :invalid="missingModel" :labelledby="domID('agent-model-credential-label')" :describedby="missingModel ? domID('agent-model-unavailable') : undefined" />
        </label>
        <div v-else class="agents-form-actions">
          <a class="k-btn k-btn--primary" :href="aiPageHref(api.ctx, 'create/model')" @click="followAddonLink(api.ctx, 'ai', 'create/model', $event)">Add a model <ExternalLink :size="14" aria-hidden="true" /></a>
        </div>
      </template>
      <details v-if="modelSlice.hasSnapshot && modelSlice.errorStatus !== 403 && chatModelList.length" class="agents-setting-disclosure">
        <summary>
          <span :id="domID('agent-background-model-label')">Background model</span>
          <span class="agents-setting-disclosure__value">{{ backgroundModel || 'Same as the default' }}</span>
          <ChevronRight :size="16" aria-hidden="true" />
        </summary>
        <div class="agents-setting-disclosure__body">
          <p class="agents-hint">Schedules, triggers and other unattended turns run on this model, often a cheaper one.</p>
          <FormSelect v-model="backgroundModel" :options="backgroundOptions" :labelledby="domID('agent-background-model-label')" />
        </div>
      </details>
      <details v-if="modelSlice.hasSnapshot && modelSlice.errorStatus !== 403" class="agents-setting-disclosure">
        <summary>
          <span :id="domID('agent-fallbacks-label')">Model fallbacks</span>
          <span class="agents-setting-disclosure__value">{{ fallbackSummary }}</span>
          <ChevronRight :size="16" aria-hidden="true" />
        </summary>
        <div class="agents-setting-disclosure__body">
          <p class="agents-hint">Fallbacks are tried in order when the model does not answer at all: an outage, a rate limit, a timeout.</p>
          <div v-if="fallbacks.length" class="agents-chiprow">
            <span v-for="(fallback, index) in fallbacks" :key="`${fallback}-${index}`" class="agents-chip">
              {{ fallback }}{{ missingFallbacks.includes(fallback) ? ' — unavailable' : '' }}
              <button class="k-icon-action agents-chip-x" :aria-label="`Remove fallback ${fallback}`" type="button" @click="removeFallback(index)"><X :stroke-width="1.75" aria-hidden="true" /></button>
            </span>
          </div>
          <FormSelect v-if="availableFallbacks.length" class="agents-addselect" :model-value="''" :options="fallbackOptions" :labelledby="domID('agent-fallbacks-label')" :describedby="fallbacks.length === 0 ? domID('agent-fallbacks-empty') : undefined" @update:model-value="addFallback" />
          <span v-if="fallbacks.length === 0" :id="domID('agent-fallbacks-empty')" class="agents-hint">None — a model failure fails the turn.</span>
        </div>
      </details>
      <div v-if="modelSlice.hasSnapshot && chatModelList.length && modelSlice.errorStatus !== 403" class="agents-form-actions">
        <p v-if="missingFallbacks.length" class="agents-hint" role="status">Open Model fallbacks and remove unavailable models before saving.</p>
        <button class="k-btn k-btn--primary" type="button" :disabled="saveState.model.status === 'pending' || missingModel || missingFallbacks.length > 0" :aria-busy="saveState.model.status === 'pending' ? 'true' : undefined" :aria-describedby="feedbackDescription('model', modelDirty)" @click="saveModel"><Check :stroke-width="1.75" aria-hidden="true" /> {{ saveState.model.status === 'pending' ? 'Saving model…' : 'Save model' }}</button>
        <ConfigSaveFeedback :id="domID('agent-model-save-feedback')" action="model" :status="feedbackStatus('model', modelDirty)" :error="saveState.model.error" />
      </div>
    </AgentsWorkbenchSection>

    <details class="agents-setting-disclosure">
      <summary>
        <h3>
          <span>Autonomy, memory &amp; limits</span>
          <span class="agents-setting-disclosure__value">{{ policySummary }}</span>
          <ChevronRight :size="16" aria-hidden="true" />
        </h3>
      </summary>
      <div class="agents-setting-disclosure__body">
        <p class="agents-setting-disclosure__description">How freely this agent acts, what it remembers, and how long one turn may run.</p>
        <fieldset class="agents-cap-fs" :aria-describedby="harnessStored ? domID('agent-harness-permission-policy') : undefined">
          <legend>Autonomy</legend>
          <p v-if="harnessStored" :id="domID('agent-harness-permission-policy')" class="agents-hint" role="status">
            A coding harness asks its own permission prompts; they wait here as approvals. Autonomy and approval patterns do not apply to it.
          </p>
          <div class="agents-radiocards">
            <label v-for="mode in AUTONOMY_MODES" :key="mode.id" class="agents-radiocard k-checkbox-hit" :class="{ sel: mode.id === autonomy }">
              <input class="k-checkbox" v-model="autonomy" type="radio" :name="domID('autonomy')" :value="mode.id" />
              <span class="agents-radiocard-t">{{ mode.label }}</span><span class="agents-radiocard-b">{{ mode.blurb }}</span>
            </label>
          </div>
        </fieldset>
        <div class="agents-fieldset">
          <span class="agents-fieldset-legend">Memory</span>
          <label class="agents-check k-checkbox-hit"><input v-model="memoryEnabled" class="k-checkbox" type="checkbox" /> Keep long-term memory notes</label>
          <label v-if="memoryEnabled"><span :id="domID('agent-max-notes-label')">Notes per turn</span><input v-model="maxNotes" class="k-input" inputmode="numeric" placeholder="blank = add-on default" :aria-labelledby="domID('agent-max-notes-label')" :aria-invalid="maxNotesError ? 'true' : undefined" /><span v-if="maxNotesError" class="agents-fielderr" role="alert">{{ maxNotesError }}</span></label>
          <p class="agents-hint">The agent saves, lists and forgets notes with its memory tools; up to this many go into each turn.</p>
        </div>
        <div class="agents-fieldset">
          <span class="agents-fieldset-legend">Limits</span>
          <div class="agents-grid2">
            <label v-if="!harnessStored"><span :id="domID('agent-max-tool-turns-label')">Max tool turns</span><input v-model="maxToolTurns" class="k-input" inputmode="numeric" placeholder="blank = engine default" :aria-labelledby="domID('agent-max-tool-turns-label')" :aria-invalid="maxToolTurnsError ? 'true' : undefined" :aria-describedby="domID('agent-max-tool-turns-hint')" /><span :id="domID('agent-max-tool-turns-hint')" class="agents-hint">How many tool-call rounds one turn may take before it stops (blank: 100 in chat and channels, 32 in background runs).</span><span v-if="maxToolTurnsError" class="agents-fielderr" role="alert">{{ maxToolTurnsError }}</span></label>
            <label><span :id="domID('agent-run-timeout-label')">Turn timeout (seconds)</span><input v-model="timeoutSeconds" class="k-input" inputmode="numeric" placeholder="blank = engine default" :aria-labelledby="domID('agent-run-timeout-label')" :aria-invalid="timeoutSecondsError ? 'true' : undefined" :aria-describedby="domID('agent-run-timeout-hint')" /><span :id="domID('agent-run-timeout-hint')" class="agents-hint">A turn that runs longer fails. Time spent waiting on you does not count.</span><span v-if="timeoutSecondsError" class="agents-fielderr" role="alert">{{ timeoutSecondsError }}</span></label>
          </div>
        </div>
        <div class="agents-form-actions">
          <button class="k-btn k-btn--primary" type="button" :disabled="saveState.policy.status === 'pending' || policyInvalid" :aria-busy="saveState.policy.status === 'pending' ? 'true' : undefined" :aria-describedby="feedbackDescription('policy', policyDirty)" @click="savePolicy"><Check :stroke-width="1.75" aria-hidden="true" /> {{ saveState.policy.status === 'pending' ? 'Saving policy…' : 'Save policy' }}</button>
          <ConfigSaveFeedback :id="domID('agent-policy-save-feedback')" action="autonomy, memory and limits" :status="feedbackStatus('policy', policyDirty)" :error="saveState.policy.error" />
        </div>
      </div>
    </details>

    <section class="agents-setting-region" :aria-labelledby="domID('agent-backend-heading')">
    <details class="agents-setting-disclosure" :open="executionSettingsOpen" @toggle="executionSettingsOpen = ($event.target as HTMLDetailsElement).open">
      <summary ref="executionSummary">
        <h3>
          <span :id="domID('agent-backend-heading')">Execution settings</span>
          <span class="agents-setting-disclosure__value">{{ backendSummary }}</span>
          <ChevronRight :size="16" aria-hidden="true" />
        </h3>
      </summary>
      <div class="agents-setting-disclosure__body">
        <p class="agents-setting-disclosure__description">Choose where this agent runs its turns.</p>
        <fieldset class="agents-cap-fs">
          <legend>Execution backend</legend>
          <div class="agents-radiocards">
            <label v-for="mode in BACKEND_MODES" :key="mode.id" class="agents-radiocard k-checkbox-hit" :class="{ sel: mode.id === backendType }">
              <input class="k-checkbox" v-model="backendType" type="radio" :name="domID('backend-type')" :value="mode.id" />
              <span class="agents-radiocard-t">{{ mode.label }}</span><span class="agents-radiocard-b">{{ mode.blurb }}</span>
            </label>
          </div>
        </fieldset>

        <template v-if="backendType === 'harness'">
          <InlineNotification
            v-if="edgeSlice.error && !edgeSlice.hasSnapshot"
            tone="error"
            action-label="Retry"
            action-busy-label="Retrying…"
            :action-busy="edgeSlice.loading"
            @action="store.refresh('edges')"
          >
            Could not load machines. {{ edgeSlice.error }}
          </InlineNotification>
          <LoadingSkeleton v-else-if="!edgeSlice.hasSnapshot" label="Loading machines…" compact />
          <template v-else>
            <InlineNotification
              v-if="edgeSlice.error"
              tone="warning"
              action-label="Retry"
              action-busy-label="Retrying…"
              :action-busy="edgeSlice.loading"
              @action="store.refresh('edges')"
            >
              Showing the last loaded machines. {{ edgeSlice.error }}
            </InlineNotification>
            <div class="agents-grid2">
              <div class="agents-form-field">
                <label :id="domID('agent-harness-edge-label')" :for="domID('agent-harness-edge-input')">Machine *</label>
                <FormSelect :id="domID('agent-harness-edge-input')" v-model="harnessEdge" :options="edgeOptions" :required="true" :labelledby="domID('agent-harness-edge-label')" :invalid="Boolean(harnessError) && !harnessEdge" :describedby="domID('agent-harness-edge-hint')" />
                <span :id="domID('agent-harness-edge-hint')" class="agents-hint" :class="{ 'agents-warn-inline': harnessWarning }">{{ harnessWarning || 'A Linux machine or a Mac connected with the edges add-on; it reports which harnesses are ready.' }}</span>
                <span v-if="edgeSlice.data.length === 0" class="agents-hint">No Linux machine or Mac in this workspace yet.
                  <a :href="edgesPageHref(api.ctx)" target="_blank" rel="noopener noreferrer" class="k-btn k-btn--ghost">Connect a machine (new tab)</a>
                  <button type="button" class="k-btn k-btn--ghost" :disabled="edgeSlice.loading" @click="store.refresh('edges')">{{ edgeSlice.loading ? 'Checking machines…' : 'Check again' }}</button>
                </span>
              </div>
              <div class="agents-form-field">
                <label :id="domID('agent-harness-credential-label')" :for="domID('agent-harness-credential-input')">Harness credential *</label>
                <FormSelect :id="domID('agent-harness-credential-input')" v-model="harnessCredential" :options="harnessCredentialOptions" :required="true" :labelledby="domID('agent-harness-credential-label')" :invalid="Boolean(harnessError) && Boolean(harnessEdge) && !harnessCredential" :describedby="domID('agent-harness-credential-hint')" />
                <span v-if="harnessModelList.length === 0" class="agents-hint">No harness credentials yet.
                  <a :href="aiPageHref(api.ctx, 'providers')" target="_blank" rel="noopener noreferrer" class="k-btn k-btn--ghost">Add a Claude Code, Codex, or Antigravity provider in AI (new tab)</a>
                  <button type="button" class="k-btn k-btn--ghost" :disabled="modelSlice.loading" @click="store.refresh('models'); store.refresh('modelProviders')">Check again</button>
                </span>
                <span :id="domID('agent-harness-credential-hint')" class="agents-hint">{{ selectedHarness ? `Runs ${selectedHarness} — decided by this credential’s provider.` : 'A claude-code Model means Claude Code; codex means Codex; antigravity means Antigravity.' }}</span>
              </div>
            </div>
            <div class="agents-grid2">
              <label v-if="supportsHarnessReasoningEffort(selectedHarnessProvider)">
                <span :id="domID('agent-harness-effort-label')">Reasoning effort</span>
                <input :id="domID('agent-harness-effort')" pattern="[a-z][a-z0-9_-]*" v-model="harnessReasoningEffort" class="k-input" placeholder="Harness default" maxlength="32" :aria-labelledby="domID('agent-harness-effort-label')" :aria-describedby="domID('agent-harness-effort-hint')" />
                <span :id="domID('agent-harness-effort-hint')" class="agents-hint">Codex and Antigravity. Enter an effort supported by the selected model, such as max. Leave blank for the harness default.</span>
              </label>
              <label>
                <span :id="domID('agent-harness-workspace-label')">Working directory</span>
                <FormSelect v-model="harnessWorkspace" :options="workspaceOptions" :labelledby="domID('agent-harness-workspace-label')" />
              </label>
            </div>
            <label>
              <span :id="domID('agent-harness-github-label')">GitHub connection</span>
              <FormSelect v-model="harnessGitHubConnection" :options="githubConnectionOptions" :labelledby="domID('agent-harness-github-label')" :describedby="domID('agent-harness-github-hint')" />
              <span :id="domID('agent-harness-github-hint')" class="agents-hint">Optional — its token reaches the harness as GH_TOKEN and GITHUB_TOKEN for each turn, so `gh` can read and review pull requests as that connection.</span>
            </label>
          </template>
        </template>

        <div v-if="harnessError" :id="domID('agent-backend-error')" class="agents-fielderr" role="alert">{{ harnessError }}</div>

        <div class="agents-fieldset">
          <span class="agents-fieldset-legend">Saved backend readiness</span>
          <div v-if="saveState.backend.status === 'pending'" class="agents-hint" role="status">Saving backend changes…</div>
          <div v-else-if="backendReadinessStale" class="agents-hint" role="status">Checking the saved backend configuration…</div>
          <div v-else-if="!backendCondition" class="agents-hint" role="status">Waiting for the backend readiness check.</div>
          <template v-else-if="backendCondition.status === 'True'">
            <StatusBadge status="Backend ready" tone="success" />
          </template>
          <template v-else>
            <p class="agents-hint agents-warn-inline" role="status"><Circle :stroke-width="1.75" aria-hidden="true" /> This agent cannot start a turn because its backend is not ready.</p>
            <p v-if="backendCondition.reason" class="agents-hint">Readiness reason: <strong>{{ backendCondition.reason }}</strong></p>
            <p v-if="backendCondition.message" class="agents-hint">Details: {{ backendCondition.message }}</p>
          </template>
        </div>

        <div class="agents-form-actions">
          <button class="k-btn k-btn--primary" type="button" :disabled="saveState.backend.status === 'pending'" :aria-busy="saveState.backend.status === 'pending' ? 'true' : undefined" :aria-describedby="[harnessError ? domID('agent-backend-error') : '', feedbackDescription('backend', backendDirty) || ''].filter(Boolean).join(' ') || undefined" @click="saveBackend"><Check :stroke-width="1.75" aria-hidden="true" /> {{ saveState.backend.status === 'pending' ? 'Saving backend…' : 'Save backend' }}</button>
          <ConfigSaveFeedback :id="domID('agent-backend-save-feedback')" action="the backend" :status="feedbackStatus('backend', backendDirty)" :error="saveState.backend.error" />
        </div>
      </div>
    </details>
    </section>

    <AgentsWorkbenchSection class="agents-config-sec" :heading-id="domID('agent-identity-heading')" title="Identity" description="Runs as its own ServiceAccount with add-on grants to named resources.">
      <div v-if="serviceAccount" class="agents-identity">
        <span class="agents-fieldset-legend">ServiceAccount</span>
        <CopyValue :value="`${serviceAccount.namespace}/${serviceAccount.name}`" label="Copy ServiceAccount" select-all />
      </div>
      <p v-else class="agents-hint" role="status">{{ identityCondition?.message || 'Waiting for the agent’s ServiceAccount.' }}</p>
      <InlineNotification v-for="c in usesDenied" :key="c!.type" tone="warning" :title="c!.type === 'ModelUsable' ? 'The agent may not use its model' : 'The agent may not use its tool connections'" :message="c!.message || c!.reason || ''" />
      <template v-if="serviceAccount">
        <div class="agents-access">
          <span class="agents-fieldset-legend">Access</span>
          <p v-if="accessError" class="agents-hint agents-warn-inline" role="status" aria-live="polite">Could not read the workspace’s grants. {{ accessError }} <button type="button" class="k-btn k-btn--text agents-access-revoke" :disabled="accessLoading" @click="loadAccess">Retry</button></p>
          <LoadingSkeleton v-else-if="accessLoading && !access" label="Reading grants…" compact />
          <table v-else-if="access && (access.uses.length || grantEdge)" class="agents-permission-table agents-access-table" aria-label="What the agent may use">
            <thead><tr><th scope="col">Object</th><th scope="col">Access</th><th scope="col"><span class="sr-only">Actions</span></th></tr></thead>
            <tbody>
              <template v-for="use in access.uses" :key="`${use.resource}/${use.name}`">
                <tr v-if="!use.grants.length">
                  <th scope="row">{{ use.name }} <span class="agents-permission-note">{{ useLabel(use.resource) }}</span></th>
                  <td><StatusBadge status="Not granted" tone="warning" /></td>
                  <td></td>
                </tr>
                <tr v-for="grant in use.grants" :key="`${use.resource}/${use.name}/${grant.binding}`">
                  <th scope="row">{{ use.name }} <span class="agents-permission-note">{{ useLabel(use.resource) }}</span></th>
                  <td>
                    <div v-if="grant.reconciledBy" class="agents-access-grant">
                      <StatusBadge status="Managed" tone="success" />
                      <span class="agents-access-grant__meta" :title="grant.binding">{{ managedByLabel(grant.reconciledBy) }}</span>
                    </div>
                    <div v-else class="agents-access-grant">
                      <code class="agents-access-grant__code">{{ grantVia(grant, use.resource, use.name) }}</code>
                    </div>
                  </td>
                  <td>
                    <button v-if="!grant.reconciledBy" type="button" class="k-btn k-btn--ghost agents-access-revoke" :disabled="!!revoking" :aria-busy="revoking === `${use.resource}/${use.name}/${grant.binding}` || undefined" :aria-label="`Revoke use of ${use.name}`" @click="revokeUse(use.resource, use.name, grant)">{{ revoking === `${use.resource}/${use.name}/${grant.binding}` ? 'Revoking…' : 'Revoke' }}</button>
                  </td>
                </tr>
              </template>
              <tr v-if="grantEdge">
                <th scope="row">{{ grantEdge }} <span class="agents-permission-note">Machine and harness</span></th>
                <td>
                  <div v-if="access.edge" class="agents-access-grant">
                    <code class="agents-access-grant__code">agent-{{ name }}-edge</code>
                  </div>
                  <div v-else-if="access.edgeManagedBy" class="agents-access-grant">
                    <StatusBadge status="Managed" tone="success" />
                    <span class="agents-access-grant__meta">{{ managedByLabel(access.edgeManagedBy) }}</span>
                  </div>
                  <StatusBadge v-else status="Not granted" tone="warning" />
                </td>
                <td><button v-if="access.edge" type="button" class="k-btn k-btn--ghost agents-access-revoke" :disabled="!!revoking" :aria-busy="revoking === 'edge' || undefined" :aria-label="`Revoke access to ${grantEdge}`" @click="revokeOwn('edge')">{{ revoking === 'edge' ? 'Revoking…' : 'Revoke' }}</button></td>
              </tr>
            </tbody>
          </table>
          <p v-else-if="access" class="agents-hint">No named models, tool connections, or machines configured yet.</p>
          <p v-if="missingUses.length" class="agents-hint" role="status" aria-live="polite">Not granted yet: {{ missingUses.map(use => use.name).join(', ') }}.</p>
        </div>
        <div class="agents-access-setting">
          <label class="agents-check k-checkbox-hit">
            <input class="k-checkbox" type="checkbox" :checked="workspaceAccess" :disabled="saveState.identity.status === 'pending'" :aria-describedby="domID('agent-workspace-access-hint')" @change="setWorkspaceAccess(($event.target as HTMLInputElement).checked)" />
            <span class="agents-check-copy">
              <span class="agents-access-setting__head">
                <span class="agents-access-setting__title">Workspace access</span>
                <StatusBadge :status="workspaceAccessBadge.status" :tone="workspaceAccessBadge.tone" />
              </span>
              <span class="agents-hint">Read bound add-on objects and call their tools in this workspace (<code>railgrid:workspace-access</code>).</span>
            </span>
          </label>
          <p :id="domID('agent-workspace-access-hint')" class="agents-hint agents-access-setting__hint">On by default; saves automatically. Write tools are still checked by their add-on. Off, the agent only uses grants added above.</p>
          <ConfigSaveFeedback :id="domID('agent-identity-save-feedback')" action="workspace access" :status="saveState.identity.status" :error="saveState.identity.error" />
        </div>
        <div class="agents-access-setting">
          <label class="agents-check k-checkbox-hit">
            <input class="k-checkbox" type="checkbox" :checked="Boolean(access?.appBuilder)" :disabled="Boolean(roleUpdating) || !access" :aria-describedby="domID('agent-app-builder-hint')" @change="setAppBuilder(($event.target as HTMLInputElement).checked, $event.target as HTMLInputElement)" />
            <span class="agents-check-copy">
              <span class="agents-access-setting__head">
                <span class="agents-access-setting__title">App building</span>
                <StatusBadge :status="appBuilderBadge.status" :tone="appBuilderBadge.tone" />
              </span>
              <span class="agents-hint">Create and edit development apps in this workspace (<code>railgrid:app-builder</code>).</span>
            </span>
          </label>
          <p :id="domID('agent-app-builder-hint')" class="agents-hint agents-access-setting__hint">Bound using your workspace permissions; excludes production promotion and project deletion.</p>
          <ConfigSaveFeedback :id="domID('agent-app-builder-feedback')" action="app building" :status="roleFeedback[APP_BUILDER_ROLE].status" :error="roleFeedback[APP_BUILDER_ROLE].error" />
        </div>
        <div class="agents-access-setting">
          <label class="agents-check k-checkbox-hit">
            <input class="k-checkbox" type="checkbox" :checked="Boolean(access?.workspaceTools)" :disabled="Boolean(roleUpdating) || !access" :aria-describedby="domID('agent-workspace-tools-hint')" @change="setWorkspaceTools(($event.target as HTMLInputElement).checked, $event.target as HTMLInputElement)" />
            <span class="agents-check-copy">
              <span class="agents-access-setting__head">
                <span class="agents-access-setting__title">Workspace tools (full write)</span>
                <StatusBadge :status="workspaceToolsBadge.status" :tone="workspaceToolsBadge.tone" />
              </span>
              <span class="agents-hint">Create, update, and delete objects across all bound add-ons (<code>railgrid:workspace-tools</code>).</span>
            </span>
          </label>
          <p :id="domID('agent-workspace-tools-hint')" class="agents-hint agents-access-setting__hint">Off by default; grant only to trusted interactive agents.</p>
          <ConfigSaveFeedback :id="domID('agent-workspace-tools-feedback')" action="workspace tools" :status="roleFeedback[WORKSPACE_TOOLS_ROLE].status" :error="roleFeedback[WORKSPACE_TOOLS_ROLE].error" />
        </div>
      </template>
    </AgentsWorkbenchSection>

    <Teleport :to="'#' + domID('agents-workbench-panel-tools')" defer :disabled="!workbenchSections">
      <component
        :is="workbenchSections ? AIWorkbenchPane : AgentsWorkbenchSection"
        :id="domID('agent-tools-heading')"
        title="Tools"
        description="Choose the tool connections for chat and for background runs from schedules and triggers. Changes save automatically."
      >
        <!-- A harness brings its own tools; the grants below do not apply to it. -->
        <p v-if="harnessStored" class="agents-hint agents-warn-inline" data-tools-disabled role="status">
          <Circle :stroke-width="1.75" aria-hidden="true" /> This agent uses the coding harness’s own tools. Agent tool grants do not apply; switch to <strong>Model</strong> in Config under Execution settings to configure these tools.
        </p>
        <template v-else>
          <ConfigSaveFeedback :id="domID('agent-tools-save-feedback')" action="tool access" :status="feedbackStatus('tools')" :error="saveState.tools.error" />
          <p :id="domID('agent-background-permission-hint')" class="agents-hint">To grant background access, first allow the tool in chat. Existing background-only access can still be removed. Memory, asking you, skills and the web are always there; the other add-ons’ tools come with the workspace-tools role.</p>
          <AgentsWorkbenchSection title="Tool connections">
            <fieldset class="agents-permission-group" :aria-describedby="domID('agent-background-permission-hint')">
              <legend class="sr-only">Tool connections</legend>
              <div v-if="toolSlice.error && !toolSlice.hasSnapshot" class="agents-state agents-state-error" role="alert">
                <span>Could not load tool connections. {{ toolSlice.error }}</span>
                <button class="k-btn k-btn--ghost secondary" type="button" :disabled="toolSlice.loading" @click="store.refresh('toolConnections')">{{ toolSlice.loading ? 'Retrying…' : 'Retry' }}</button>
              </div>
              <LoadingSkeleton v-else-if="!toolSlice.hasSnapshot" label="Loading tool connections…" compact />
              <template v-else>
                <div v-if="toolSlice.error" class="agents-stale" role="status">
                  Showing the last loaded connections. {{ toolSlice.error }}
                  <button class="k-btn k-btn--ghost secondary" type="button" :disabled="toolSlice.loading" @click="store.refresh('toolConnections')">{{ toolSlice.loading ? 'Retrying…' : 'Retry' }}</button>
                </div>
                <table v-if="toolConnections.length" class="agents-permission-table" aria-label="Tool connection permissions">
                  <thead><tr><th scope="col">Tool</th><th scope="col">Chat</th><th scope="col">Background</th></tr></thead>
                  <tbody>
                    <tr v-for="connection in toolConnections" :key="connection.metadata.name">
                      <th scope="row">
                        {{ connection.spec.displayName || connection.metadata.name }}
                        <span class="agents-permission-note">{{ connection.spec.type }}</span>
                      </th>
                      <td>
                        <label class="agents-permission-check k-checkbox-hit">
                          <input
                            class="k-checkbox"
                            type="checkbox"
                            :aria-label="`Allow in chat: ${connection.spec.displayName || connection.metadata.name}`"
                            :checked="toolEnabled(agent, connection.metadata.name)"
                            :disabled="saveState.tools.status === 'pending'"
                            @change="setToolLinked(agent, connection.metadata.name, ($event.target as HTMLInputElement).checked)"
                          />
                        </label>
                      </td>
                      <td>
                        <label class="agents-permission-check k-checkbox-hit">
                          <input
                            class="k-checkbox"
                            type="checkbox"
                            :aria-label="`Allow in background: ${connection.spec.displayName || connection.metadata.name}`"
                            :checked="toolEnabled(agent, connection.metadata.name, true)"
                            :disabled="saveState.tools.status === 'pending' || (!toolEnabled(agent, connection.metadata.name) && !toolEnabled(agent, connection.metadata.name, true))"
                            @change="setToolBackground(agent, connection.metadata.name, ($event.target as HTMLInputElement).checked)"
                          />
                        </label>
                      </td>
                    </tr>
                  </tbody>
                </table>
                <p v-else class="agents-hint">No tool connections yet — add a GitHub, HTTP, MCP or web-search connection <a class="k-dashboard-action" :href="aiPageHref(api.ctx, 'tools')" @click="followAddonLink(api.ctx, 'ai', 'tools', $event)">in AI</a>.</p>
              </template>
            </fieldset>
          </AgentsWorkbenchSection>
          <AgentsWorkbenchSection title="Approvals">
            <p class="agents-hint">With autonomy Ask, a call matching one of these waits for you: a tool name, <code>prefix*</code>, <code>*</code>, or <code>&lt;connection&gt;:&lt;tool&gt;</code> / <code>&lt;connection&gt;:*</code>. Separate with commas.</p>
            <div class="agents-grid2">
              <label><span :id="domID('agent-approval-chat-label')">In chat</span><input v-model="approvalDrafts.interactive" class="k-input" placeholder="github:*" :aria-labelledby="domID('agent-approval-chat-label')" /></label>
              <label><span :id="domID('agent-approval-bg-label')">In background</span><input v-model="approvalDrafts.background" class="k-input" placeholder="github:*" :aria-labelledby="domID('agent-approval-bg-label')" /></label>
            </div>
            <div class="agents-form-actions">
              <button class="k-btn k-btn--primary" type="button" :disabled="saveState.tools.status === 'pending'" @click="saveApprovals"><Check :stroke-width="1.75" aria-hidden="true" /> Save approvals</button>
            </div>
          </AgentsWorkbenchSection>
        </template>
      </component>
    </Teleport>

    <AgentsWorkbenchSection class="agents-config-sec" :heading-id="domID('agent-channels-heading')" title="Channels" description="Where this agent messages you — and, for chat channels, where you message it. Bind a primary channel plus named secondaries; schedules and triggers can route to any of them by name.">
      <SecretHandoff v-if="slackRequestURL" :value="slackRequestURL" label="Slack request URL" copy-label="Copy Slack request URL" @cleared="slackRequestURL = ''" />
      <div v-if="channelSlice.error && !channelSlice.hasSnapshot" class="agents-state agents-state-error" role="alert">
        <span>Could not load channels. {{ channelSlice.error }}</span>
        <button class="k-btn k-btn--ghost secondary" type="button" :disabled="channelSlice.loading" @click="store.refresh('channels')">{{ channelSlice.loading ? 'Retrying…' : 'Retry' }}</button>
      </div>
      <LoadingSkeleton v-else-if="!channelSlice.hasSnapshot" label="Loading channels…" compact />
      <div v-else-if="channelSlice.error" class="agents-stale" role="status">
        Showing the last loaded channels. {{ channelSlice.error }}
        <button class="k-btn k-btn--ghost secondary" type="button" :disabled="channelSlice.loading" @click="store.refresh('channels')">{{ channelSlice.loading ? 'Retrying…' : 'Retry' }}</button>
      </div>
      <p v-if="channelSlice.hasSnapshot && channelObjects.length === 0" class="agents-hint">No channels yet — add a Telegram, Slack, Discord or email channel under <button type="button" class="k-dashboard-action" @click="emit('navigate', { kind: 'menu', menu: 'channels' })">Channels</button>.</p>
      <div v-if="channelSlice.hasSnapshot" class="agents-chan-editor" role="group" :aria-labelledby="domID('agent-channels-heading')" :aria-describedby="channelError ? domID('agent-channels-error') : undefined">
        <div v-for="row in channels" :key="row.key" class="agents-chan-row">
          <input class="k-input agents-chan-name" placeholder="primary" aria-label="Channel role name" :value="row.name || ''" @input="patchChannelRow(row.key, { name: ($event.target as HTMLInputElement).value })" />
          <FormSelect class="agents-chan-conn" :model-value="row.channelRef.name" :options="channelOptions" :labelledby="domID(`agent-channel-${row.key}-label`)" @update:model-value="patchChannelRow(row.key, { channel: $event })" />
          <span :id="domID(`agent-channel-${row.key}-label`)" class="sr-only">Channel</span>
          <label class="agents-chan-primary k-checkbox-hit" title="Default channel for output with no channel set"><input class="k-checkbox" type="radio" :name="domID('chan-primary')" :checked="Boolean(row.primary)" @change="setPrimaryChannel(row.key)" /> primary</label>
          <button class="k-icon-action agents-iconbtn-danger" type="button" :aria-label="`Remove channel ${row.name || ''}`" title="Remove channel" @click="removeChannel(row.key)"><Trash2 :stroke-width="1.75" aria-hidden="true" /></button>
        </div>
      </div>
      <div v-if="channelSlice.hasSnapshot && channelError" :id="domID('agent-channels-error')" class="agents-fielderr" role="alert">{{ channelError }}</div>
      <div v-if="channelSlice.hasSnapshot" class="agents-form-actions">
        <button class="k-btn k-btn--ghost secondary" type="button" :disabled="channelObjects.length === 0" @click="addChannel"><Plus :stroke-width="1.75" aria-hidden="true" /> Add channel</button>
        <button class="k-btn k-btn--primary" type="button" :disabled="saveState.channels.status === 'pending'" :aria-busy="saveState.channels.status === 'pending' ? 'true' : undefined" :aria-describedby="[channelError ? domID('agent-channels-error') : '', feedbackDescription('channels', channelsDirty) || ''].filter(Boolean).join(' ') || undefined" @click="saveChannels"><Check :stroke-width="1.75" aria-hidden="true" /> {{ saveState.channels.status === 'pending' ? 'Saving channels…' : 'Save channels' }}</button>
        <ConfigSaveFeedback :id="domID('agent-channels-save-feedback')" action="channels" :status="feedbackStatus('channels', channelsDirty)" :error="saveState.channels.error" />
      </div>
      <div v-if="channelSlice.hasSnapshot && agent.spec?.channels?.length" class="agents-chan-inbound">
        <div v-for="bound in agent.spec.channels" :key="`${bound.name}-${bound.channelRef.name}`" class="agents-inbound-line">
          <template v-if="inboundState(bound.channelRef.name).found">
            <span class="k-badge k-badge--muted k-badge--label agents-badge">
              {{ bound.name }}<Star v-if="bound.primary" :size="12" :stroke-width="1.75" aria-label="primary" />
            </span>
            <StatusBadge :status="inboundState(bound.channelRef.name).on ? 'inbound on' : 'inbound off'" :tone="inboundState(bound.channelRef.name).on ? 'success' : 'muted'" />
            <span class="muted">{{ inboundState(bound.channelRef.name).note }}</span>
            <span class="agents-inbound-actions">
              <button v-if="inboundState(bound.channelRef.name).canEnable" class="k-btn k-btn--ghost secondary" type="button" @click="enableInbound(bound.channelRef.name)">Enable inbound</button>
              <button class="k-btn k-btn--ghost secondary" type="button" @click="testChannel(bound.channelRef.name)"><Send :stroke-width="1.75" aria-hidden="true" /> Test</button>
            </span>
          </template>
          <template v-else>
            <span class="k-badge k-badge--muted k-badge--label agents-badge">{{ bound.name }}</span><span class="muted">Channel “{{ bound.channelRef.name }}” not found — pick one above and save.</span>
          </template>
        </div>
      </div>
    </AgentsWorkbenchSection>

    <Teleport :to="'#' + domID('agents-workbench-panel-automation')" defer :disabled="!workbenchSections">
      <component :is="workbenchSections ? AIWorkbenchPane : 'div'" v-bind="workbenchSections ? { title: 'Schedules & triggers', description: 'Set when this agent runs in the background.' } : {}">
        <Automation :store="store" :api="api" kind="schedule" :agent="name" :workbench="workbenchSections" :workbench-active="automationActive" @navigate="(route: Route, mode?: 'push' | 'replace') => emit('navigate', route, mode)" />
        <Automation :store="store" :api="api" kind="trigger" :agent="name" :workbench="workbenchSections" :workbench-active="automationActive" @navigate="(route: Route, mode?: 'push' | 'replace') => emit('navigate', route, mode)" />
      </component>
    </Teleport>

    <AgentDelegationConfig :store="store" :api="api" :name="name" />

    <AgentsWorkbenchSection class="agents-config-sec" :heading-id="domID('agent-status-heading')" title="Status" description="What the agent reconciler last reported.">
      <ConditionsPanel :conditions="conditionList" :generation="agent.metadata.generation" :observed-generation="agent.status?.observedGeneration" :show-title="false" empty-text="The agent has not been reconciled yet." />
    </AgentsWorkbenchSection>

    <slot name="destructive-actions" />
  </template>
  </AIWorkbenchPane>
</template>
