<script setup lang="ts">
// New agent: v1's guided create form. A name, instructions, and where its
// turns run: a chat Model, or a coding harness (Claude Code, Codex, or Antigravity, as the
// harness credential's provider says) on a LinuxServer. Models and tool
// connections are the ai add-on's: they are picked here and created there.
//
// Or start from a template (v1's gallery, the workspace's agent-template-list):
// the template decides the runtime and asks for its parameters and its
// wiring slots, and agent-template.ts instantiates it exactly as the Go
// templates.Instantiate does. The Agent is created, then its Schedules, as
// the person, with the kube client.
import { MACOS_SERVER, edgeKeyOf, edgeRefOf, edgeWiring } from '../edges'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { vFocusOnRecovery } from '../vue/noticeFocus'
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { ArrowLeft, Check, ChevronRight, ExternalLink, LayoutTemplate, X } from 'lucide-vue-next'
import { confirmDialog } from '@portal/portalkit/confirm'
import { containModalTab } from '@portal/portalkit/modal-focus'
import { failureReason, trackAddon } from '@portal/portalkit/telemetry'
import { toast } from '@portal/portalkit/toast'
import AgentTemplateCards from '../components/AgentTemplateCards.vue'
import AgentModelField from '../components/AgentModelField.vue'
import AgentTemplateListInput from '../components/AgentTemplateListInput.vue'
import AgentDigestSchedule from '../components/AgentDigestSchedule.vue'
import {
  instantiateTemplate,
  previewPrompt,
  slotsOfKind,
  templateRuntime,
  templateSlotLabel as slotLabel,
  type AgentTemplate,
  type TemplateSlotKind,
  type TemplateWiringSlot,
} from '../agent-template'
import { validDigestCron } from '../agent-digest-cron'
import FormSelect, { type FormSelectOption } from '@portal/portalkit/FormSelect.vue'
import CreateGuidance from '@portal/portalkit/CreateGuidance.vue'
import { mutate } from '../mutate'
import { APP_BUILDER_ROLE, aiPageHref, edgesPageHref, errorMessage, type ApiClient } from '../api'
import type { AppStore } from '../store'
import type { Route } from '../routes'
import type { Agent, AgentSpec } from '../types'
import {
  HARNESS_NAMES,
  WORKSPACE_MODES,
  chatModels,
  edgeHarness,
  edgeHarnessSummary,
  harnessDisplayName,
  harnessProblem,
  harnessProvidersFor,
  modelLabel,
  modelReady,
  type HarnessName,
} from '../agent-config'
import { useAuthorityGuard, useStoreRevision } from '../vue/runtime'

type BackendType = 'model' | 'harness'

const NAME_RE = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/
const executionHeading = ref<HTMLElement | null>(null)
const props = withDefaults(defineProps<{ store: AppStore; api: ApiClient; initialTemplate?: string }>(), { initialTemplate: '' })
const emit = defineEmits<{ navigate: [route: Route, mode?: 'push' | 'replace'] }>()
const revision = useStoreRevision(() => props.store)
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)

const name = ref('')
const backendType = ref<BackendType>('model')
const modelRef = ref('')
const harnessEdge = ref('')
const harnessNameRef = ref<HarnessName | ''>('claude')
const harnessProviderRef = ref('')
const harnessDefaultModel = ref('')
const harnessWorkspace = ref<'persistent' | 'ephemeral'>('persistent')
const harnessGitHubConnection = ref('')
const systemPrompt = ref('')
const channel = ref('')
const errors = reactive<Record<string, string>>({})
const busy = ref(false)
const nameInput = ref<HTMLInputElement | null>(null)
const form = ref<HTMLFormElement | null>(null)

const agents = computed(() => { revision.value; return props.store.agents })
const models = computed(() => { revision.value; return props.store.models })
const isHarness = computed(() => backendType.value === 'harness')
// Two kinds of Model, and the agent reconciler refuses one where the other
// belongs: a chat endpoint cannot drive a coding harness, and a harness
// credential is not a chat API. So each picker offers only its own.
const chatModelList = computed(() => { revision.value; return chatModels(props.store) })
const edgeSlice = computed(() => { revision.value; return props.store.edges })
const hostEdges = computed(() => edgeSlice.value.data)
const selectedEdge = computed(() => hostEdges.value.find(edge => edgeKeyOf(edge) === harnessEdge.value))
const connectMachineHref = computed(() => edgesPageHref(props.api.ctx))
const edgeOptions = computed<FormSelectOption[]>(() => [
  { value: '', label: '— pick a machine —' },
  ...hostEdges.value.map(edge => ({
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
  return harnessProvidersFor(props.store, harnessNameRef.value)
})
const harnessProviderOptions = computed<FormSelectOption[]>(() => [
  { value: '', label: harnessProviderSlot.value?.required ? '— pick a provider —' : 'Host login on machine' },
  ...matchingHarnessProviders.value.map(p => ({
    value: p.metadata.name,
    label: `${p.metadata.name} (${p.spec.authMode === 'host' ? 'host' : 'workspace secret'})`,
  })),
])
const effectiveHarnessProviderRef = computed(() =>
  selectedTemplate.value && !harnessProviderSlot.value ? '' : harnessProviderRef.value,
)
const selectedHarnessProviderObj = computed(() =>
  effectiveHarnessProviderRef.value ? matchingHarnessProviders.value.find(p => p.metadata.name === effectiveHarnessProviderRef.value) : undefined,
)
const selectedHarnessHostAuth = computed(() =>
  !effectiveHarnessProviderRef.value || selectedHarnessProviderObj.value?.spec.authMode === 'host',
)
const selectedEdgeHarnessModels = computed(() =>
  harnessNameRef.value ? (edgeHarness(selectedEdge.value, harnessNameRef.value)?.models ?? []) : [],
)
const harnessDefaultModelOptions = computed<FormSelectOption[]>(() => [
  { value: '', label: 'Harness default (automatic)' },
  ...selectedEdgeHarnessModels.value.map(m => ({ value: m.id, label: m.displayName?.trim() || m.id })),
])
watch([harnessEdge, harnessNameRef, matchingHarnessProviders], () => {
  if (harnessProviderRef.value && props.store.modelProviders.hasSnapshot && !matchingHarnessProviders.value.some(p => p.metadata.name === harnessProviderRef.value)) {
    harnessProviderRef.value = ''
  }
  if (harnessDefaultModel.value && !selectedEdgeHarnessModels.value.some(m => m.id === harnessDefaultModel.value)) {
    harnessDefaultModel.value = ''
  }
})
const workspaceOptions = computed<FormSelectOption[]>(() => WORKSPACE_MODES.map(mode => ({ value: mode.id, label: mode.label })))
const selectedHarness = computed(() => harnessDisplayName(harnessNameRef.value))
const harnessWarning = computed(() => harnessProblem(selectedEdge.value, harnessNameRef.value, selectedHarnessHostAuth.value))
const githubConnections = computed(() => { revision.value; return props.store.toolConnections.data.filter(c => c.spec.type === 'github') })
const githubConnectionOptions = computed(() => [
  { value: '', label: '— none —' },
  ...githubConnections.value.map(item => ({ value: item.metadata.name, label: item.spec.displayName || item.metadata.name })),
])
const credentialOptions = computed(() => chatModelList.value.map(model => ({
  value: model.metadata.name,
  label: modelLabel(model),
})))

// ---- templates -------------------------------------------------------------

const templates = ref<AgentTemplate[]>([])
const templatesError = ref('')
const templatesLoading = ref(false)
const templatesLoaded = ref(false)
const template = ref(props.initialTemplate)
const templatePicker = ref<HTMLDialogElement | null>(null)
const parameters = ref<Record<string, string>>({})
// Connection-slot wiring, by slot key; the other slots reuse the form's
// fields (model, channel, machine, harness credential, GitHub connection).
const slotWiring = ref<Record<string, string>>({})
// customPrompt: the person edited the template's instructions.
const customPrompt = ref(false)
const researchSpecialist = ref(false)
const digestTimeMissing = ref(false)
const settings = ref<HTMLDetailsElement | null>(null)
const teamExamples = {
  'Platform team': 'We maintain Kubernetes clusters and help teams ship internal tools.',
  'Product team': 'We build product features and use this workspace to coordinate releases.',
}

const selectedTemplate = computed(() => templates.value.find(item => item.metadata.name === template.value) || null)
const isNewsReporter = computed(() => selectedTemplate.value?.metadata.name === 'news-reporter')
const isResearcher = computed(() => selectedTemplate.value?.metadata.name === 'researcher')
const isWorkspaceAssistant = computed(() => selectedTemplate.value?.metadata.name === 'workspace-assistant')
const isCodeReviewer = computed(() => selectedTemplate.value?.metadata.name === 'code-reviewer')
const templateParameters = computed(() => selectedTemplate.value?.spec.parameters ?? [])
const digestParameter = computed(() => isNewsReporter.value ? templateParameters.value.find(param => param.key === 'digestTime') : undefined)
const definitionParameters = computed(() => templateParameters.value.filter(param => param !== digestParameter.value))
const effectiveParameters = computed(() => isResearcher.value && !researchSpecialist.value
  ? { ...parameters.value, domain: '' }
  : parameters.value)
const connectionSlots = computed(() => selectedTemplate.value ? slotsOfKind(selectedTemplate.value, 'connection') : [])
function slotOf(kind: TemplateSlotKind): TemplateWiringSlot | undefined {
  return selectedTemplate.value ? slotsOfKind(selectedTemplate.value, kind)[0] : undefined
}
const channelSlot = computed(() => slotOf('channel'))
const githubSlot = computed(() => slotOf('githubConnection'))
const harnessProviderSlot = computed(() => slotOf('harnessProvider'))
const channels = computed(() => { revision.value; return props.store.channels.data })
const channelOptions = computed<FormSelectOption[]>(() => [
  { value: '', label: '— none —' },
  ...channels.value.map(item => ({ value: item.metadata.name, label: `${item.spec.displayName || item.metadata.name} (${item.spec.type})` })),
])
function connectionOptions(type: string, required: boolean): FormSelectOption[] {
  return [
    { value: '', label: required ? '— pick a connection —' : '— none —' },
    ...props.store.toolConnections.data.filter(item => item.spec.type === type).map(item => ({ value: item.metadata.name, label: item.spec.displayName || item.metadata.name })),
  ]
}
const promptSource = computed(() => selectedTemplate.value && !customPrompt.value
  ? selectedTemplate.value.spec.agent.systemPrompt ?? ''
  : systemPrompt.value)
const instructions = computed(() => selectedTemplate.value
  ? previewPrompt(selectedTemplate.value, effectiveParameters.value, promptSource.value)
  : promptSource.value)
watch(selectedTemplate, current => {
  if (!current) return
  backendType.value = templateRuntime(current) === 'Harness' ? 'harness' : 'model'
  if (!name.value.trim()) name.value = current.spec.suggestedName || current.metadata.name
}, { immediate: true, flush: 'sync' })

async function loadTemplates(): Promise<void> {
  if (templatesLoading.value) return
  const api = props.api
  templatesLoading.value = true
  try {
    const out = await api.agentTemplates()
    if (api !== props.api) return
    templates.value = out.templates
    templatesLoaded.value = true
    templatesError.value = ''
  } catch (e) {
    if (api === props.api) templatesError.value = errorMessage(e)
  } finally {
    templatesLoading.value = false
  }
}
function editInstructions(event: Event): void {
  systemPrompt.value = (event.target as HTMLTextAreaElement).value
  customPrompt.value = Boolean(selectedTemplate.value)
}

// Each template keeps what was typed for it while another is looked at.
interface TemplateDraft {
  name: string; systemPrompt: string; customPrompt: boolean; channel: string
  parameters: Record<string, string>; wiring: Record<string, string>; researchSpecialist: boolean; digestTimeMissing: boolean
}
const templateDrafts = new Map<string, TemplateDraft>()
function switchTemplate(value: string): void {
  if (value === template.value) return
  templateDrafts.set(template.value, {
    name: name.value, systemPrompt: systemPrompt.value, customPrompt: customPrompt.value, channel: channel.value,
    parameters: { ...parameters.value }, wiring: { ...slotWiring.value }, researchSpecialist: researchSpecialist.value, digestTimeMissing: digestTimeMissing.value,
  })
  const suggestion = selectedTemplate.value?.spec.suggestedName || selectedTemplate.value?.metadata.name
  const currentName = name.value === suggestion ? '' : name.value
  const draft = templateDrafts.get(value) || {
    name: currentName,
    // An author can bring their own instructions to the first template.
    systemPrompt: selectedTemplate.value ? '' : systemPrompt.value,
    customPrompt: Boolean(value && !template.value && systemPrompt.value.trim()),
    channel: '', parameters: {}, wiring: {}, researchSpecialist: false, digestTimeMissing: false,
  }
  clearErrors()
  name.value = draft.name
  systemPrompt.value = draft.systemPrompt
  customPrompt.value = draft.customPrompt
  channel.value = draft.channel
  parameters.value = { ...draft.parameters }
  slotWiring.value = { ...draft.wiring }
  researchSpecialist.value = draft.researchSpecialist || Boolean(draft.parameters.domain?.trim())
  digestTimeMissing.value = draft.digestTimeMissing
  template.value = value
  if (selectedTemplate.value && !harnessProviderSlot.value) {
    harnessProviderRef.value = ''
  }
  selectOnlyModel()
}
function chooseBackend(type: BackendType): void {
  if (!selectedTemplate.value) backendType.value = type
}
function clearTemplate(): void { switchTemplate('') }
function chooseTemplate(value: string): void {
  switchTemplate(value)
  templatePicker.value?.close()
  void nextTick(() => nameInput.value?.focus())
}
function openTemplates(): void {
  templatePicker.value?.showModal()
  if (!templatesLoaded.value) void loadTemplates()
}

async function applyTeamExample(example: string): Promise<void> {
  const activeTemplate = template.value
  const before = parameters.value.teamContext
  if (before === example) return
  if (before?.trim()) {
    const authority = captureAuthority()
    if (!await confirmDialog({
      title: 'Replace team context?',
      message: 'The example will replace your current team context.',
      confirmLabel: 'Use example',
    }) || !authorityIsCurrent(authority) || template.value !== activeTemplate || parameters.value.teamContext !== before) return
  }
  parameters.value.teamContext = example
  await nextTick()
  const field = form.value?.querySelector('#agent-create-param-teamContext')
  if (field instanceof HTMLTextAreaElement) {
    field.focus()
    field.setSelectionRange(example.length, example.length)
  }
}

const requiresReview = computed(() => {
  const spec = selectedTemplate.value?.spec
  return Boolean(spec?.schedules?.length || spec?.agent.tools?.background?.connections?.length ||
    connectionSlots.value.some(slot => slotWiring.value[slot.key]))
})

function selectOnlyModel(): void {
  if (modelRef.value || !models.value.hasSnapshot || models.value.error) return
  const eligible = chatModelList.value
  // The workspace default (spec.default) wins when it works; otherwise the
  // only model there is. Several unmarked models are still the user's choice.
  const preferred = eligible.find(model => model.spec.default === true && modelReady(model))
  if (preferred) modelRef.value = preferred.metadata.name
  else if (eligible.length === 1 && modelReady(eligible[0])) modelRef.value = eligible[0].metadata.name
}
watch([chatModelList, models], selectOnlyModel, { immediate: true })

const guidance = computed(() => {
  if (isCodeReviewer.value) return { title: 'Review behavior', description: 'Reports findings in chat and posts a GitHub review only when asked.' }
  if (isNewsReporter.value) return { title: 'Scheduled digest', description: 'Review the schedule and destination before creating the agent.' }
  if (isResearcher.value) return { title: 'Research behavior', description: 'Investigates independent questions one by one and cites its sources.' }
  if (isWorkspaceAssistant.value) return { title: 'Workspace behavior', description: 'Asks before making changes.' }
  return { title: 'After you create the agent', description: 'A conversation opens when the agent is created. Its identity and permissions are set up for you; the composer opens once they are in place.' }
})

const hasOption = (options: FormSelectOption[], value: string) => Boolean(value) && options.some(option => option.value === value)
const canSubmit = computed(() => {
  if (template.value && !selectedTemplate.value) return false
  if (!selectedTemplate.value) return isHarness.value
    ? hostEdges.value.length > 0 && Boolean(harnessNameRef.value)
    : credentialOptions.value.length > 0
  return (isHarness.value
    ? hasOption(edgeOptions.value, harnessEdge.value) && hasOption(harnessOptions.value, harnessNameRef.value) &&
      (!harnessProviderSlot.value?.required || Boolean(harnessProviderRef.value && hasOption(harnessProviderOptions.value, harnessProviderRef.value)))
    : hasOption(credentialOptions.value, modelRef.value)) &&
    (!channelSlot.value?.required || hasOption(channelOptions.value, channel.value)) &&
    (!githubSlot.value?.required || hasOption(githubConnectionOptions.value, harnessGitHubConnection.value)) &&
    connectionSlots.value.every(slot => !slot.required || hasOption(connectionOptions(slot.connectionType || '', true), slotWiring.value[slot.key]))
})

// Coming back from the ai or edges pages in another tab: read again.
const checkingModels = ref(false)
async function refreshModels(): Promise<void> {
  if (checkingModels.value) return
  checkingModels.value = true
  try {
    await Promise.all([props.store.refresh('models'), props.store.refresh('modelProviders')])
  } finally {
    checkingModels.value = false
  }
}

const pendingRefresh = new Set<'edges' | 'models' | 'toolConnections'>()
function refreshAfterSetup(): void {
  for (const resource of pendingRefresh) {
    if (resource === 'models') {
      void refreshModels()
      continue
    }
    void props.store.refresh(resource)
  }
  pendingRefresh.clear()
}
function refreshOnVisibility(): void {
  if (document.visibilityState === 'visible') refreshAfterSetup()
}
onMounted(() => {
  void nextTick(() => nameInput.value?.focus())
  if (template.value) void loadTemplates()
  window.addEventListener('focus', refreshAfterSetup)
  document.addEventListener('visibilitychange', refreshOnVisibility)
})
onUnmounted(() => {
  window.removeEventListener('focus', refreshAfterSetup)
  document.removeEventListener('visibilitychange', refreshOnVisibility)
})

function clearErrors(): void {
  for (const key of Object.keys(errors)) delete errors[key]
}

// A changed field has a new value to validate; keep unrelated errors visible.
for (const [value, key] of [
  [name, 'name'], [modelRef, 'modelRef'], [harnessEdge, 'harnessEdge'],
  [harnessNameRef, 'harnessName'], [harnessProviderRef, 'harnessProvider'],
  [harnessGitHubConnection, 'harnessGitHubConnection'], [channel, 'channel'],
] as const) watch(value, () => { delete errors[key] }, { flush: 'sync' })
watch(() => ({ ...parameters.value }), (current, previous) => {
  for (const key of new Set([...Object.keys(current), ...Object.keys(previous)])) {
    if (current[key] !== previous[key]) delete errors[`param-${key}`]
  }
}, { flush: 'sync' })
watch(() => ({ ...slotWiring.value }), (current, previous) => {
  for (const key of new Set([...Object.keys(current), ...Object.keys(previous)])) {
    if (current[key] !== previous[key]) delete errors[`slot-${key}`]
  }
}, { flush: 'sync' })
watch(researchSpecialist, () => { delete errors['param-domain'] }, { flush: 'sync' })
watch(digestTimeMissing, () => { delete errors['param-digestTime'] }, { flush: 'sync' })

function cancel(): void {
  if (busy.value) return
  emit('navigate', { kind: 'menu', menu: 'agents' })
}

async function submit(): Promise<void> {
  if (busy.value) return
  clearErrors()
  const normalizedName = name.value.trim()
  if (!normalizedName) errors.name = 'A name is required.'
  else if (!NAME_RE.test(normalizedName)) errors.name = 'Lowercase letters, digits and dashes only.'
  else if (agents.value.data.some(agent => agent.metadata.name === normalizedName)) errors.name = 'An agent with that name already exists.'
  if (isHarness.value) {
    if (!hasOption(edgeOptions.value, harnessEdge.value)) errors.harnessEdge = 'Pick the machine this agent runs its turns on.'
    if (!hasOption(harnessOptions.value, harnessNameRef.value)) errors.harnessName = 'Pick the coding harness to run.'
    if (effectiveHarnessProviderRef.value && !hasOption(harnessProviderOptions.value, effectiveHarnessProviderRef.value)) {
      errors.harnessProvider = 'The selected provider is no longer available; pick another or use host login.'
    }
  } else if (!hasOption(credentialOptions.value, modelRef.value)) {
    errors.modelRef = 'Pick the model this agent reasons with.'
  }
  const chosen = selectedTemplate.value
  if (isResearcher.value && researchSpecialist.value && !parameters.value.domain?.trim()) {
    errors['param-domain'] = 'Enter an area of expertise, or choose Generalist.'
  }
  if (template.value && !chosen) errors.template = 'Load the selected template before creating this agent.'
  if (chosen) {
    const digest = digestParameter.value
    if (digest && digestTimeMissing.value) {
      errors[`param-${digest.key}`] = 'Enter a cron expression, or choose a time for the digest.'
    } else if (digest && !validDigestCron(parameters.value[digest.key]?.trim() || digest.default || '')) {
      errors[`param-${digest.key}`] = 'Enter a valid cron expression.'
    }
    for (const param of templateParameters.value) {
      if (param.required && !(effectiveParameters.value[param.key] ?? '').trim() && !param.default) errors[`param-${param.key}`] = `${param.label} is required.`
    }
    if (isHarness.value && harnessProviderSlot.value?.required && (!harnessProviderRef.value || !hasOption(harnessProviderOptions.value, harnessProviderRef.value))) {
      errors.harnessProvider = 'This template needs a matching workspace ModelProvider.'
    }
    if ((channelSlot.value?.required || channel.value) && !hasOption(channelOptions.value, channel.value)) errors.channel = 'This template posts to a channel; pick one.'
    if (githubSlot.value?.required && !hasOption(githubConnectionOptions.value, harnessGitHubConnection.value)) errors.harnessGitHubConnection = 'This template needs a GitHub connection.'
    for (const slot of connectionSlots.value) {
      if ((slot.required || slotWiring.value[slot.key]) && !hasOption(connectionOptions(slot.connectionType || '', !!slot.required), slotWiring.value[slot.key])) errors[`slot-${slot.key}`] = `Pick a ${slotLabel(slot)}.`
    }
  }
  if (Object.keys(errors).length) {
    await nextTick()
    form.value?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus()
    return
  }
  if (chosen) {
    await submitTemplate(chosen, normalizedName)
    return
  }

  const spec: AgentSpec = { displayName: normalizedName, runtime: { type: 'Model' } }
  if (isHarness.value) {
    spec.runtime = {
      type: 'Harness',
      harness: {
        edgeRef: edgeRefOf(harnessEdge.value),
        harness: harnessNameRef.value || 'claude',
        ...(harnessProviderRef.value ? { providerRef: { name: harnessProviderRef.value } } : {}),
        ...(harnessDefaultModel.value ? { defaultModel: harnessDefaultModel.value } : {}),
        workspace: harnessWorkspace.value,
        ...(harnessGitHubConnection.value ? { githubConnectionRef: { name: harnessGitHubConnection.value } } : {}),
      },
    }
  } else {
    spec.runtime = { type: 'Model', model: { modelRef: { name: modelRef.value } } }
  }
  const prompt = systemPrompt.value.trim()
  if (prompt) spec.systemPrompt = prompt
  const authority = captureAuthority()
  busy.value = true
  let result: Agent | undefined
  let grantWarning = ''
  const runtimeLabel = isHarness.value ? 'harness' : 'model'
  try {
    result = await mutate(authority.store, {
      run: async () => {
        const out = await authority.api.createAgent({ metadata: { name: normalizedName }, spec })
        if (typeof authority.api.grantWorkspaceRole === 'function') {
          try {
            await authority.api.grantWorkspaceRole(out, APP_BUILDER_ROLE)
          } catch (e) {
            grantWarning = `Agent created, but could not grant app building access: ${errorMessage(e)}`
          }
        }
        return out
      },
      failure: 'Create failed',
      onFailure: e => {
        trackAddon(authority.api.ctx, 'agent_create_failed', { runtime: runtimeLabel, source: 'custom', reason: failureReason(e) })
      },
      reload: ['agents'],
    })
  } finally {
    busy.value = false
  }
  if (grantWarning && authorityIsCurrent(authority)) toast('error', grantWarning)
  if (result && authorityIsCurrent(authority)) {
    trackAddon(authority.api.ctx, 'agent_created', { runtime: runtimeLabel, source: 'custom' })
    emit('navigate', { kind: 'agent', name: normalizedName, tab: 'chat' }, 'replace')
  }
}

// submitTemplate instantiates the chosen template with this form's fields as
// its wiring and writes the result through the kube client: the Agent, then
// each Schedule. A Schedule that could not be created is reported; the Agent
// stands either way.
async function submitTemplate(chosen: AgentTemplate, normalizedName: string): Promise<void> {
  const wiring: Record<string, string> = {}
  for (const slot of chosen.spec.wiring ?? []) {
    switch (slot.slot) {
      case 'model': wiring[slot.key] = modelRef.value; break
      case 'channel': wiring[slot.key] = channel.value; break
      case 'edge': wiring[slot.key] = edgeWiring(harnessEdge.value); break
      case 'harness': wiring[slot.key] = harnessNameRef.value; break
      case 'harnessProvider': wiring[slot.key] = harnessProviderRef.value; break
      case 'githubConnection': wiring[slot.key] = harnessGitHubConnection.value; break
      case 'connection': wiring[slot.key] = slotWiring.value[slot.key] ?? ''; break
    }
  }
  for (const key of Object.keys(wiring)) if (!wiring[key]) delete wiring[key]
  const params: Record<string, string> = {}
  for (const param of chosen.spec.parameters ?? []) {
    const value = effectiveParameters.value[param.key]
    if (value !== undefined) params[param.key] = value
  }
  let instance
  try {
    instance = instantiateTemplate(chosen, { name: normalizedName, parameters: params, wiring })
  } catch (e) {
    errors.template = errorMessage(e)
    return
  }
  if (customPrompt.value) {
    instance.agent.spec.systemPrompt = previewPrompt(chosen, effectiveParameters.value, systemPrompt.value).trim() || undefined
  }
  const harness = instance.agent.spec.runtime.harness
  if (harness) {
    harness.workspace = harnessWorkspace.value
    if (harnessDefaultModel.value) harness.defaultModel = harnessDefaultModel.value
  }
  const { agent, schedules } = instance
  const background = agent.spec.tools?.background
  const access = (background?.connections ?? []).map(ref => ref.name)
  const effects = schedules.map(schedule => {
    const when = [schedule.spec.schedule || schedule.spec.runAt, schedule.spec.timeZone].filter(Boolean).join(' ')
    const destination = channels.value.find(item => item.metadata.name === channel.value)
    const delivery = destination && schedule.spec.channelRef === 'primary'
      ? ` Posts to ${destination.spec.displayName || destination.metadata.name}.` : ''
    return `${schedule.spec.suspend ? 'Paused schedule' : 'Schedule'} ${schedule.metadata.name}${when ? ` (${when})` : ''}.${delivery}`
  })
  if (access.length) effects.push(`Background runs can use ${access.join(', ')}.`)
  if (effects.length > 0) {
    effects.push('Grants railgrid:app-builder for development app creation.')
  }
  const authority = captureAuthority()

  busy.value = true
  let created: Agent | undefined
  const failures: string[] = []
  try {
    if (effects.length) {
      const confirmed = await confirmDialog({
        title: 'Review what this template adds',
        message: effects.join(' '),
        confirmLabel: 'Create & open chat',
      })
      if (!confirmed || !authorityIsCurrent(authority)) return
    }
    const templateRuntime = agent.spec.runtime.type === 'Harness' ? 'harness' : 'model'
    created = await mutate(authority.store, {
      run: async () => {
        const out = await authority.api.createAgent(agent as Agent)
        if (typeof authority.api.grantWorkspaceRole === 'function') {
          try {
            await authority.api.grantWorkspaceRole(out, APP_BUILDER_ROLE)
          } catch (e) {
            failures.push(`Could not grant app building access: ${errorMessage(e)}`)
          }
        }
        for (const schedule of schedules) {
          try {
            await authority.api.createSchedule(schedule)
          } catch (e) {
            failures.push(`Could not create schedule ${schedule.metadata.name}: ${errorMessage(e)}`)
          }
        }
        return out
      },
      failure: 'Create failed',
      onFailure: e => {
        trackAddon(authority.api.ctx, 'agent_create_failed', { runtime: templateRuntime, source: 'template', reason: failureReason(e) })
      },
      reload: schedules.length ? ['agents', 'schedules'] : ['agents'],
    })
  } finally {
    busy.value = false
  }
  if (!created || !authorityIsCurrent(authority)) return
  trackAddon(authority.api.ctx, 'agent_created', { runtime: created.spec.runtime?.type === 'Harness' ? 'harness' : 'model', source: 'template' })
  for (const failure of failures) toast('error', failure)
  emit('navigate', { kind: 'agent', name: normalizedName, tab: 'chat' }, 'replace')
}
</script>

<template>
  <div class="k-create-page">
    <button type="button" class="k-btn k-btn--ghost k-back-action" :disabled="busy" @click="cancel">
      <ArrowLeft aria-hidden="true" /> Agents
    </button>
    <header class="k-create-header agents-create-header">
      <div>
        <h1 class="k-create-title">New agent</h1>
        <p v-if="selectedTemplate" class="k-create-description" data-selected-template>{{ selectedTemplate.spec.displayName }} template</p>
        <p v-else class="k-create-description">Set up an agent for your workspace.</p>
      </div>
      <button class="k-btn k-btn--ghost" type="button" :disabled="busy" aria-haspopup="dialog" @click="openTemplates">
        <LayoutTemplate aria-hidden="true" /> Templates
      </button>
    </header>

    <dialog ref="templatePicker" class="k-modal agents-template-picker" aria-labelledby="agents-template-picker-title" @keydown="containModalTab">
      <div class="agents-template-picker-header">
        <h2 id="agents-template-picker-title" class="k-modal__title">Templates</h2>
        <button class="k-icon-action" type="button" aria-label="Close templates" autofocus @click="templatePicker?.close()">
          <X aria-hidden="true" />
        </button>
      </div>
      <LoadingSkeleton v-if="templatesLoading" label="Loading templates…" compact />
      <div v-else-if="templatesError" class="agents-stale" role="status">
        Could not load agent templates.
        <button class="k-btn k-btn--ghost" type="button" @click="loadTemplates">Retry</button>
      </div>
      <AgentTemplateCards v-else-if="templates.length" :templates="templates" :selected="template" @select="chooseTemplate" />
      <p v-else>No templates are available.</p>
    </dialog>

    <div v-if="agents.error && !agents.hasSnapshot" class="k-card agents-state agents-state-error" role="alert">
      Could not load existing agents. {{ agents.error }}
      <button class="k-btn k-btn--ghost" type="button" :disabled="agents.loading" @click="store.refresh('agents')">Retry</button>
    </div>
    <div v-else-if="models.error && !models.hasSnapshot" class="k-card agents-state agents-state-error" role="alert">
      Could not load models. {{ models.error }}
      <button class="k-btn k-btn--ghost" type="button" :disabled="models.loading" @click="store.refresh('models')">Retry</button>
    </div>
    <LoadingSkeleton v-else-if="!agents.hasSnapshot || !models.hasSnapshot" label="Loading existing agents and models…" />

    <template v-else>
      <div v-if="agents.error" class="agents-stale" role="status">
        Showing the last loaded agents. {{ agents.error }}
        <button class="k-btn k-btn--ghost" type="button" :disabled="agents.loading" @click="store.refresh('agents')">Retry</button>
      </div>
      <div v-if="models.error" class="agents-stale" role="status">
        Showing the last loaded models. {{ models.error }}
        <button class="k-btn k-btn--ghost" type="button" :disabled="models.loading" @click="store.refresh('models')">Retry</button>
      </div>

      <form ref="form" class="agents-create-form agents-guided-form k-create-surface k-create-surface--guided" aria-label="Create agent" novalidate :aria-busy="busy" @submit.prevent="submit">
        <div class="k-create-body k-create-body--guided">
          <div class="k-create-fields" :class="{ 'agents-template-fields': selectedTemplate }">
            <div v-if="selectedTemplate" class="agents-template-selection">
              <button class="k-btn k-btn--text" type="button" :disabled="busy" @click="clearTemplate">Clear template</button>
            </div>
            <div v-else-if="template" class="agents-stale" role="status">
              {{ templatesError ? 'Could not load the selected template.' : templatesLoaded ? 'This template is unavailable.' : 'Loading the selected template…' }}
              <button v-if="templatesError" class="k-btn k-btn--ghost" type="button" @click="loadTemplates">Retry</button>
              <button class="k-btn k-btn--text" type="button" :disabled="busy" @click="clearTemplate">Clear template</button>
            </div>

            <section class="agents-create-section" aria-labelledby="agent-create-definition-heading">
              <h2 id="agent-create-definition-heading">Agent definition</h2>
              <label for="agent-create-name">
                Name *
                <input
                  id="agent-create-name"
                  ref="nameInput"
                  v-model="name"
                  class="k-input"
                  name="name"
                  aria-label="Name"
                  placeholder="research-bot"
                  autocomplete="off"
                  required
                  :disabled="busy"
                  :aria-invalid="errors.name ? 'true' : undefined"
                  :aria-describedby="errors.name ? 'agent-create-name-hint agent-create-name-error' : 'agent-create-name-hint'"
                />
                <span v-if="errors.name" id="agent-create-name-error" class="agents-fielderr" role="alert">{{ errors.name }}</span>
                <span id="agent-create-name-hint" class="agents-hint">A short id you'll reference from schedules and triggers.</span>
              </label>

              <label v-if="!selectedTemplate">
                <span id="agent-create-system-prompt-label">Instructions (optional)</span>
                <textarea :value="instructions" class="k-input" rows="6" placeholder="Describe how this agent should help." :disabled="busy" aria-labelledby="agent-create-system-prompt-label" @input="editInstructions" />
              </label>
              <div v-for="param in definitionParameters" :key="param.key" class="agents-template-parameter">
                <fieldset v-if="isResearcher && param.key === 'domain'" class="agents-template-choice">
                  <legend>Research focus</legend>
                  <div class="agents-grid2">
                    <label class="agents-template-radio k-btn k-btn--ghost">
                      <input v-model="researchSpecialist" class="k-checkbox" type="radio" name="research-focus" :value="false" :disabled="busy" />
                      <span><strong>Generalist</strong><small>Research any topic.</small></span>
                    </label>
                    <label class="agents-template-radio k-btn k-btn--ghost">
                      <input v-model="researchSpecialist" class="k-checkbox" type="radio" name="research-focus" :value="true" :disabled="busy" />
                      <span><strong>Specialist</strong><small>Focus on a field you define.</small></span>
                    </label>
                  </div>
                </fieldset>
                <template v-if="!isResearcher || param.key !== 'domain' || researchSpecialist">
                  <label :id="`agent-create-param-${param.key}-label`" :for="`agent-create-param-${param.key}`">
                    {{ param.label }}{{ param.required || (isResearcher && param.key === 'domain') ? ' *' : param.default ? ' (optional)' : '' }}
                  </label>
                  <div v-if="isWorkspaceAssistant && param.key === 'teamContext'" class="agents-form-actions">
                    <span class="agents-hint">Start with</span>
                    <button v-for="(example, label) in teamExamples" :key="label" type="button" class="k-btn k-btn--ghost"
                      :disabled="busy" @click="applyTeamExample(example)">{{ label }}</button>
                  </div>
                  <AgentTemplateListInput
                    v-if="param.type === 'list' && (isCodeReviewer || isNewsReporter)"
                    :id="`agent-create-param-${param.key}`"
                    :model-value="parameters[param.key] || ''"
                    :placeholder="isCodeReviewer ? 'Add owner/repo…' : 'Add a topic…'"
                    :disabled="busy" :required="!!param.required" :invalid="!!errors[`param-${param.key}`]"
                    :labelledby="`agent-create-param-${param.key}-label`"
                    :describedby="[`agent-create-param-${param.key}-hint`, errors[`param-${param.key}`] ? `agent-create-param-${param.key}-error` : ''].filter(Boolean).join(' ')"
                    @update:model-value="parameters[param.key] = $event"
                  />
                  <textarea
                    v-else-if="param.type !== 'string'"
                    :id="`agent-create-param-${param.key}`"
                    v-model="parameters[param.key]"
                    class="k-input"
                    :rows="param.type === 'list' ? 3 : 2"
                    :placeholder="isCodeReviewer && param.key === 'reviewFocus' ? 'Use template default' : param.default || (param.type === 'list' ? 'One per line' : '')"
                    :disabled="busy"
                    :aria-labelledby="`agent-create-param-${param.key}-label`"
                    :aria-required="param.required || (isResearcher && param.key === 'domain') ? 'true' : undefined"
                    :aria-describedby="[`agent-create-param-${param.key}-hint`, errors[`param-${param.key}`] ? `agent-create-param-${param.key}-error` : ''].filter(Boolean).join(' ')"
                    :aria-invalid="errors[`param-${param.key}`] ? 'true' : undefined"
                  />
                  <input
                    v-else
                    :id="`agent-create-param-${param.key}`"
                    v-model="parameters[param.key]"
                    class="k-input"
                    :placeholder="param.default || ''"
                    :disabled="busy"
                    autocomplete="off"
                    :aria-labelledby="`agent-create-param-${param.key}-label`"
                    :aria-required="param.required || (isResearcher && param.key === 'domain') ? 'true' : undefined"
                    :aria-describedby="[`agent-create-param-${param.key}-hint`, errors[`param-${param.key}`] ? `agent-create-param-${param.key}-error` : ''].filter(Boolean).join(' ')"
                    :aria-invalid="errors[`param-${param.key}`] ? 'true' : undefined"
                  />
                  <span v-if="errors[`param-${param.key}`]" :id="`agent-create-param-${param.key}-error`" class="agents-fielderr" role="alert">{{ errors[`param-${param.key}`] }}</span>
                  <span :id="`agent-create-param-${param.key}-hint`" class="agents-hint">{{ param.type === 'list' && (isCodeReviewer || isNewsReporter) ? 'Press Enter to add an item, or paste one per line.' : isResearcher && param.key === 'domain' ? 'For example, cloud infrastructure pricing or EU energy policy.' : param.description }}{{ param.default && param.type !== 'string' && !(isResearcher && param.key === 'domain') ? ' Leave blank for the default.' : '' }}</span>
                </template>
              </div>
            </section>

            <section v-if="digestParameter" class="agents-create-section" aria-labelledby="agent-create-digest-heading">
              <h2 id="agent-create-digest-heading">Digest delivery</h2>
              <AgentDigestSchedule :key="template" v-model:time-missing="digestTimeMissing" :model-value="parameters[digestParameter.key] || ''"
                :default-value="digestParameter.default || ''" :disabled="busy" :error="errors[`param-${digestParameter.key}`]"
                @update:model-value="parameters[digestParameter.key] = $event" />
              <label v-if="channelSlot">
                <span id="agent-create-channel-label">Primary channel{{ channelSlot?.required ? ' *' : ' (optional)' }}</span>
                <FormSelect id="agent-create-channel" v-model="channel" :options="channelOptions" :disabled="busy" :required="!!channelSlot?.required" :invalid="Boolean(errors.channel)" labelledby="agent-create-channel-label" :describedby="['agent-create-channel-hint', errors.channel ? 'agent-create-channel-error' : ''].filter(Boolean).join(' ')" />
                <span v-if="errors.channel" id="agent-create-channel-error" class="agents-fielderr" role="alert">{{ errors.channel }}</span>
                <span id="agent-create-channel-hint" class="agents-hint">{{ channelSlot?.required && !hasOption(channelOptions, channel) ? 'Choose a channel for the digest.' : channelSlot?.description || 'Where this agent messages you.' }}</span>
              </label>
              <div v-if="channelSlot?.required && !channels.length" class="agents-form-actions">
                <button type="button" class="k-dashboard-action agents-setup-link" :disabled="busy" @click="emit('navigate', { kind: 'create', resource: 'channel' })">Add a channel</button>
                <button type="button" class="k-btn k-btn--ghost" :disabled="busy || store.channels.loading" @click="store.refresh('channels')">Check again</button>
              </div>
            </section>

            <section class="agents-create-section" aria-labelledby="agent-create-execution-heading">
              <h2 id="agent-create-execution-heading" ref="executionHeading" tabindex="-1">{{ selectedTemplate ? (isHarness ? 'Required connections' : 'Connections') : 'Execution' }}</h2>
              <div v-if="!selectedTemplate" class="agents-create-backends" role="group" aria-label="Execution type">
                <button class="k-btn k-btn--ghost" type="button" :aria-pressed="!isHarness" :disabled="busy" @click="chooseBackend('model')">Chat model</button>
                <button class="k-btn k-btn--ghost" type="button" data-use-coding-harness :aria-pressed="isHarness" :disabled="busy" @click="chooseBackend('harness')">Coding harness</button>
              </div>
              <template v-if="isHarness">
                <InlineNotification
                  v-if="edgeSlice.error && !edgeSlice.hasSnapshot"
                  tone="error"
                  action-label="Retry"
                  action-busy-label="Retrying…"
                  :action-busy="edgeSlice.loading"
                  v-focus-on-recovery="() => executionHeading?.focus({ preventScroll: true })"
                  @action="store.refresh('edges')"
                >
                  Could not load machines. {{ edgeSlice.error }}
                </InlineNotification>
                <LoadingSkeleton v-else-if="!edgeSlice.hasSnapshot" label="Loading machines…" compact />
                <template v-else>
                  <InlineNotification
                    v-if="edgeSlice.error"
                    id="agent-create-edge-stale"
                    tone="warning"
                    action-label="Retry"
                    action-busy-label="Retrying…"
                    :action-busy="edgeSlice.loading"
                    @action="store.refresh('edges')"
                  >
                    Showing the last loaded machines. {{ edgeSlice.error }}
                  </InlineNotification>
                  <div class="agents-grid2">
                    <div class="agents-template-parameter">
                      <label>
                        <span id="agent-create-edge-label">Machine *</span>
                        <FormSelect
                          id="agent-create-edge"
                          v-model="harnessEdge"
                          name="harnessEdge"
                          :options="edgeOptions"
                          :disabled="busy"
                          :required="true"
                          :invalid="Boolean(errors.harnessEdge)"
                          labelledby="agent-create-edge-label"
                          :describedby="['agent-create-edge-hint', hostEdges.length === 0 ? 'agent-create-edge-empty' : '', errors.harnessEdge ? 'agent-create-edge-error' : '', edgeSlice.error ? 'agent-create-edge-stale' : ''].filter(Boolean).join(' ')"
                        />
                        <span v-if="errors.harnessEdge" id="agent-create-edge-error" class="agents-fielderr" role="alert">{{ errors.harnessEdge }}</span>
                        <span id="agent-create-edge-hint" class="agents-hint" :class="{ 'agents-warn-inline': harnessWarning }">{{ harnessWarning || 'Runs on a Linux machine or a Mac connected with the edges add-on.' }}</span>
                        <span v-if="hostEdges.length === 0" id="agent-create-edge-empty" class="agents-hint">
                          Connect a Linux machine or a Mac in Edges, then check again here. Keep this tab open to retain your agent draft.
                        </span>
                      </label>
                      <div v-if="hostEdges.length === 0" class="agents-form-actions">
                        <a :href="connectMachineHref" @click="pendingRefresh.add('edges')" @auxclick.middle="pendingRefresh.add('edges')" target="_blank" rel="noopener noreferrer"
                          class="k-dashboard-action agents-setup-link" aria-label="Connect a machine (opens in a new tab)">
                          Connect a machine <ExternalLink :size="14" aria-hidden="true" />
                        </a>
                        <button type="button" class="k-btn k-btn--ghost" :disabled="busy || edgeSlice.loading" @click="store.refresh('edges')">{{ edgeSlice.loading ? 'Checking machines…' : 'Check again' }}</button>
                      </div>
                    </div>
                    <label>
                      <span id="agent-create-harnessname-label">Harness *</span>
                      <FormSelect
                        id="agent-create-harnessname"
                        v-model="harnessNameRef"
                        name="harnessName"
                        :options="harnessOptions"
                        :disabled="busy"
                        :required="true"
                        :invalid="Boolean(errors.harnessName)"
                        labelledby="agent-create-harnessname-label"
                        :describedby="['agent-create-harnessname-hint', errors.harnessName ? 'agent-create-harnessname-error' : ''].filter(Boolean).join(' ')"
                      />
                      <span v-if="errors.harnessName" id="agent-create-harnessname-error" class="agents-fielderr" role="alert">{{ errors.harnessName }}</span>
                      <span id="agent-create-harnessname-hint" class="agents-hint">{{ selectedHarness ? `Runs ${selectedHarness} with all models reported by the edge.` : 'Select Claude Code, Codex, or Antigravity.' }}</span>
                    </label>
                  </div>
                  <div class="agents-grid2">
                    <label v-if="!selectedTemplate || harnessProviderSlot">
                      <span id="agent-create-harnessauth-label">Authentication{{ harnessProviderSlot?.required ? ' *' : '' }}</span>
                      <FormSelect
                        id="agent-create-harnessauth"
                        v-model="harnessProviderRef"
                        name="harnessProviderRef"
                        :options="harnessProviderOptions"
                        :disabled="busy"
                        :required="Boolean(harnessProviderSlot?.required)"
                        :invalid="Boolean(errors.harnessProvider)"
                        labelledby="agent-create-harnessauth-label"
                        :describedby="['agent-create-harnessauth-hint', errors.harnessProvider ? 'agent-create-harnessauth-error' : ''].filter(Boolean).join(' ')"
                      />
                      <span v-if="errors.harnessProvider" id="agent-create-harnessauth-error" class="agents-fielderr" role="alert">{{ errors.harnessProvider }}</span>
                      <span id="agent-create-harnessauth-hint" class="agents-hint">
                        {{ harnessProviderSlot?.description || "Uses the edge's host login by default, or pick a matching workspace provider secret." }}
                      </span>
                      <span v-if="harnessProviderSlot?.required && !matchingHarnessProviders.length" class="agents-hint">
                        No matching provider yet —
                        <a class="k-dashboard-action agents-setup-link" :href="aiPageHref(api.ctx, 'create/provider')" target="_blank" rel="noopener noreferrer" @click="pendingRefresh.add('models')">add one in AI <ExternalLink :size="14" aria-hidden="true" /></a>
                      </span>
                    </label>
                    <label>
                      <span id="agent-create-harnessmodel-label">Default model</span>
                      <FormSelect
                        id="agent-create-harnessmodel"
                        v-model="harnessDefaultModel"
                        name="harnessDefaultModel"
                        :options="harnessDefaultModelOptions"
                        :disabled="busy"
                        labelledby="agent-create-harnessmodel-label"
                        describedby="agent-create-harnessmodel-hint"
                      />
                      <span id="agent-create-harnessmodel-hint" class="agents-hint">
                        Every model reported by the edge is selectable in chat.
                      </span>
                    </label>
                  </div>
                  <div v-if="!selectedTemplate" class="agents-template-parameter">
                    <label>
                      <span id="agent-create-workspace-label">Working directory</span>
                      <FormSelect v-model="harnessWorkspace" :options="workspaceOptions" :disabled="busy" labelledby="agent-create-workspace-label" />
                    </label>
                  </div>
                  <label v-if="selectedTemplate && githubSlot">
                    <span id="agent-create-github-label">GitHub connection{{ githubSlot.required ? ' *' : '' }}</span>
                    <FormSelect id="agent-create-github" v-model="harnessGitHubConnection" name="harnessGitHubConnection" :options="githubConnectionOptions" :disabled="busy" :required="!!githubSlot.required" :invalid="Boolean(errors.harnessGitHubConnection)" labelledby="agent-create-github-label" :describedby="['agent-create-github-hint', errors.harnessGitHubConnection ? 'agent-create-github-error' : ''].filter(Boolean).join(' ')" />
                    <span v-if="errors.harnessGitHubConnection" id="agent-create-github-error" class="agents-fielderr" role="alert">{{ errors.harnessGitHubConnection }}</span>
                    <span id="agent-create-github-hint" class="agents-hint">{{ githubSlot.description }}</span>
                    <span v-if="githubSlot.required && !githubConnections.length" class="agents-hint">
                      No GitHub connections yet —
                      <a class="k-dashboard-action agents-setup-link" :href="aiPageHref(api.ctx, 'tools')" target="_blank" rel="noopener noreferrer" @click="pendingRefresh.add('toolConnections')">add one in AI <ExternalLink :size="14" aria-hidden="true" /></a>
                    </span>
                  </label>
                </template>
              </template>

              <div v-if="!isHarness || connectionSlots.length" :class="{ 'agents-grid2': connectionSlots.length > 0 }">
              <AgentModelField
                v-if="!isHarness"
                v-model="modelRef"
                :store="store"
                :api="api"
                :disabled="busy"
                :error="errors.modelRef"
                :checking="checkingModels"
                @open-external-setup="pendingRefresh.add('models')"
                @refresh="refreshModels"
              />
              <label v-for="slot in connectionSlots" :key="slot.key">
                <span :id="`agent-create-slot-${slot.key}-label`">{{ slot.connectionType === 'websearch' ? 'Web search' : slotLabel(slot) }}{{ slot.required ? ' *' : ' (optional)' }}</span>
                <FormSelect
                  :id="`agent-create-slot-${slot.key}`"
                  :model-value="slotWiring[slot.key] ?? ''"
                  :options="connectionOptions(slot.connectionType || '', !!slot.required)"
                  :disabled="busy"
                  :required="!!slot.required"
                  :invalid="Boolean(errors[`slot-${slot.key}`])"
                  :labelledby="`agent-create-slot-${slot.key}-label`"
                  :describedby="[`agent-create-slot-${slot.key}-hint`, errors[`slot-${slot.key}`] ? `agent-create-slot-${slot.key}-error` : ''].filter(Boolean).join(' ')"
                  @update:model-value="value => { slotWiring[slot.key] = value }"
                />
                <span v-if="errors[`slot-${slot.key}`]" :id="`agent-create-slot-${slot.key}-error`" class="agents-fielderr" role="alert">{{ errors[`slot-${slot.key}`] }}</span>
                <span :id="`agent-create-slot-${slot.key}-hint`" class="agents-hint">{{ slot.connectionType === 'websearch' && !slotWiring[slot.key] ? 'Without web search, the agent can only read pages you link it to.' : slot.description }}</span>
              </label>
              </div>
              <label v-if="channelSlot && !digestParameter">
                <span id="agent-create-channel-label">Primary channel{{ channelSlot?.required ? ' *' : ' (optional)' }}</span>
                <FormSelect id="agent-create-channel" v-model="channel" :options="channelOptions" :disabled="busy" :required="!!channelSlot?.required" :invalid="Boolean(errors.channel)" labelledby="agent-create-channel-label" :describedby="['agent-create-channel-hint', errors.channel ? 'agent-create-channel-error' : ''].filter(Boolean).join(' ')" />
                <span v-if="errors.channel" id="agent-create-channel-error" class="agents-fielderr" role="alert">{{ errors.channel }}</span>
                <span id="agent-create-channel-hint" class="agents-hint">{{ channelSlot?.description || 'Optional — where this agent messages you.' }}</span>
              </label>
              <p class="agents-hint" data-app-builder-notice>The agent is granted <code>railgrid:app-builder</code>, so it can create and edit development projects (excludes production promotion and deletion). You can take it away in the agent's access settings.</p>
            </section>

            <section v-if="!selectedTemplate" class="agents-create-section" aria-labelledby="agent-create-connections-heading">
              <h2 id="agent-create-connections-heading">Connections & automation</h2>
              <p v-if="!isHarness" class="agents-hint">Add tools, channels, schedules and triggers after creating the agent.</p>
              <label v-if="isHarness">
                <span id="agent-create-github-label">GitHub connection</span>
                <FormSelect id="agent-create-github" v-model="harnessGitHubConnection" name="harnessGitHubConnection" :options="githubConnectionOptions" :disabled="busy" labelledby="agent-create-github-label" describedby="agent-create-github-hint" />
                <span id="agent-create-github-hint" class="agents-hint">Optional — its token reaches the harness as GH_TOKEN and GITHUB_TOKEN for each turn, so `gh` can read and review pull requests.</span>
              </label>
              <p v-if="isHarness" class="agents-hint">A coding harness uses its own tools, configured on the selected machine.</p>
            </section>
            <details v-if="selectedTemplate" ref="settings" :key="template" class="agents-template-settings">
              <summary><ChevronRight aria-hidden="true" /> Instructions and settings</summary>
              <div class="agents-template-parameter">
                <label>
                  <span id="agent-create-template-prompt-label">Instructions (optional)</span>
                  <textarea :value="promptSource" class="k-input" rows="6" :disabled="busy" aria-labelledby="agent-create-template-prompt-label"
                    aria-describedby="agent-create-template-prompt-hint" @input="editInstructions" />
                  <span id="agent-create-template-prompt-hint" class="agents-hint">
                    {{ templateParameters.length ? 'Keep placeholders to insert the values from this form.' : 'Prefilled from the template. You can edit these instructions.' }}
                  </span>
                </label>
                <details class="agents-template-settings">
                  <summary><ChevronRight aria-hidden="true" /> View generated instructions</summary>
                  <pre class="agents-template-prompt" data-generated-instructions>{{ instructions }}</pre>
                </details>
                <p class="agents-hint">{{ isHarness ? 'Execution uses a coding harness.' : 'Execution uses a chat model.' }}</p>
                <template v-if="isHarness">
                  <label>
                    <span id="agent-create-template-workspace-label">Working directory</span>
                    <FormSelect v-model="harnessWorkspace" :options="workspaceOptions" :disabled="busy" labelledby="agent-create-template-workspace-label" />
                  </label>
                </template>
              </div>
            </details>
          </div>

          <CreateGuidance :title="guidance.title" :description="guidance.description" />
        </div>

        <InlineNotification v-if="errors.template" tone="error" :message="errors.template" />
        <div class="k-create-actions">
          <button type="button" class="k-btn k-btn--ghost" :disabled="busy" @click="cancel">Cancel</button>
          <button class="k-btn k-btn--primary" type="submit" :disabled="busy || !canSubmit">
            <Check aria-hidden="true" /> {{ busy ? 'Creating…' : requiresReview ? 'Review & create' : 'Create & open chat' }}
          </button>
        </div>
      </form>
    </template>
  </div>
</template>
