import ts from 'typescript'
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import chatSource from './AgentChat.vue?raw'
import { classifyBlockedAgent, isModelCatalogPending } from '../blockedRecovery'
import { agentReadiness, agentSetupSteps } from '../readiness'
import { aiPageHref, ApiError, errorMessage, isForbidden } from '../api'
import type { Agent, Condition, Model, ModelProvider } from '../types'

const T = (type: string, observedGeneration = 1): Condition => ({
  type,
  status: 'True',
  reason: 'Valid',
  observedGeneration,
})

const F = (type: string, reason: string, message = '', observedGeneration = 1): Condition => ({
  type,
  status: 'False',
  reason,
  message,
  observedGeneration,
})

function mountChatBlockedLogic({
  agentName = 'workspace-assistant',
  modelRef = 'default',
  runtimeType = 'Model' as 'Model' | 'Harness',
  models = [] as Model[],
  providers = [{ metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } }] as ModelProvider[],
  hasMessages = true,
  patchAgentImpl = vi.fn(async () => ({}) as Agent),
} = {}) {
  const recoverySlice = chatSource.match(/const readiness = computed<AgentReadiness>[\s\S]*?(?=\nfunction navigateForFailure)/)?.[0] ?? ''
  const resetSlice = chatSource.match(/watch\(\[agentReady, \(\) => blockedRecovery\.value\?\.kind\][\s\S]*?(?=\n\/\/ ---- handoff:)/)?.[0] ?? ''
  expect(recoverySlice).toContain('switchAgentModel')
  expect(resetSlice).toContain('modelSwitchError')

  const compiled = ts.transpileModule(`${recoverySlice}\n${resetSlice}`, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText

  const agentObj = ref<Agent>({
    metadata: { name: agentName, generation: 1, resourceVersion: '11' },
    spec: {
      displayName: agentName === 'workspace-assistant' ? 'Workspace Assistant' : 'Custom Agent',
      runtime: runtimeType === 'Harness'
        ? { type: 'Harness', harness: { edgeRef: { kind: 'LinuxServer', name: 'box' }, harness: 'claude' } }
        : { type: 'Model', model: { modelRef: { name: modelRef } } },
    },
    status: {
      conditions: [
        T('IdentityReady'),
        T('PermissionsReady'),
        F('ModelUsable', 'NotFound', `Model "${modelRef}" is not there`),
        F('Ready', 'NotReady'),
      ],
    },
  } as unknown as Agent)

  const refreshSpy = vi.fn(async () => {})
  const props = reactive({
    name: agentName,
    compact: false,
    readiness: undefined,
    store: {
      models: { data: models, hasSnapshot: true, loaded: true, loading: false, error: null },
      modelProviders: { data: providers, hasSnapshot: true, loaded: true, loading: false, error: null },
      refresh: refreshSpy,
    },
    api: {
      ctx: { hrefFor: ({ addon, path }: { addon: string; path?: string }) => `/org/ws/addons/${addon}/${path ?? ''}`, navigateTo: vi.fn(() => true), overlay: { close: vi.fn() } },
      patchAgent: patchAgentImpl,
    },
  })

  const revision = ref(0)
  const messagesHasSnapshot = ref(true)
  const messages = ref(hasMessages ? [{ id: 'm1' }] : [])
  const harnessBacked = ref(runtimeType === 'Harness')
  const pendingPrimedFocus = ref(false)
  const draft = ref('Keep my prompt intact')
  const emit = vi.fn()
  const currentAuthority = { api: props.api, name: () => props.name }

  const res = new Function(
    'computed', 'ref', 'watch', 'props', 'agent', 'revision', 'messagesHasSnapshot', 'messages',
    'harnessBacked', 'pendingPrimedFocus', 'emit', 'captureAuthority', 'authorityIsCurrent',
    'agentReadiness', 'agentSetupSteps', 'aiPageHref', 'followAddonLink', 'classifyBlockedAgent',
    'isModelCatalogPending', 'isForbidden', 'errorMessage',
    `${compiled}
    return { readiness, agentReady, blockedRecovery, bannerReadySwitchModel, showBlockedCard, modelSwitching, modelSwitchError, switchAgentModel }`,
  )(
    computed, ref, watch, props, agentObj, revision, messagesHasSnapshot, messages,
    harnessBacked, pendingPrimedFocus, emit, () => currentAuthority, (a: typeof currentAuthority) => a.api === props.api,
    agentReadiness, agentSetupSteps, aiPageHref, () => {}, classifyBlockedAgent,
    isModelCatalogPending, isForbidden, errorMessage,
  )

  return { ...res, props, agentObj, refreshSpy, patchAgentImpl, pendingPrimedFocus, draft }
}

describe('AgentChat blocked recovery wiring', () => {
  it('renders AgentBlockedState on empty blocked threads and removes silent auto-heal patching', () => {
    expect(chatSource).toContain('<AgentBlockedState')
    expect(chatSource).toContain('v-if="showBlockedCard && blockedRecovery"')
    expect(chatSource).toContain('v-if="agent && !agentReady && !showBlockedCard && readiness.state === \'blocked\' && blockedRecovery"')
    expect(chatSource).toContain('v-else-if="agent && !agentReady && !showBlockedCard && !modelCatalogPending && (readiness.state === \'blocked\' || !handoffOptimistic)"')
    expect(chatSource).not.toContain('shouldAutoHealWorkspaceAssistant')
    expect(chatSource).not.toContain('autoHealTarget')
    expect(chatSource).toContain('bannerReadySwitchModel')
  })

  it('guards AI links and branches banner copy when a provider already exists', () => {
    expect(chatSource).toContain('blockedRecovery.hasProvider')
    expect(chatSource).toContain("v-if=\"aiPageHref(api.ctx, blockedRecovery.setup.path)\"")
    expect(chatSource).toContain("v-if=\"modelsHref\"")
    expect(chatSource).toContain("v-if=\"aiPageHref(api.ctx, blockedRecovery.settingsPath)\"")
    expect(chatSource).toContain('blockedHeaderBadge')
    expect(chatSource).toContain('data-agent-header-badge')
    expect(chatSource).toContain('data-agent-draft-cue')
    expect(chatSource).toContain('v-if="showBlockedCard && composerHasContent"')
    expect(chatSource).toContain('modelCatalogPending')
    expect(chatSource).toContain('Checking workspace models…')
    expect(chatSource).toContain('if (props.compact) props.api.ctx.overlay?.close()')
    expect(chatSource).toContain('<span v-else>{{ blockedRecovery.detail }}</span>')
    expect(chatSource).toMatch(/watch\(\[\(\)\s*=>\s*readiness\.value\.state,\s*pendingAutoSend\],\s*\(\[state\]\)\s*=>\s*\{[\s\S]*pendingAutoSend\.value\s*=\s*false[\s\S]*\},\s*\{\s*immediate:\s*true\s*\}\)/)
  })
})

describe('AgentChat blocked recovery behavior', () => {
  it('never silently patches workspace-assistant when blocked on "default", and patches only on explicit switch', async () => {
    const models: Model[] = [{
      metadata: { name: 'claude-sonnet' },
      spec: { displayName: 'Claude Sonnet', providerRef: { name: 'anthropic' }, model: 'claude-sonnet-4-6', default: true },
      status: { conditions: [{ type: 'Ready', status: 'True' }] },
    }]
    const patchSpy = vi.fn(async () => ({}) as Agent)
    const mounted = mountChatBlockedLogic({ models, patchAgentImpl: patchSpy })
    await nextTick()

    expect(mounted.blockedRecovery.value?.kind).toBe('missing-model-switch')
    expect(mounted.bannerReadySwitchModel.value?.name).toBe('claude-sonnet')
    expect(patchSpy).not.toHaveBeenCalled()

    await mounted.switchAgentModel('claude-sonnet')
    expect(patchSpy).toHaveBeenCalledTimes(1)
    expect(patchSpy).toHaveBeenCalledWith('workspace-assistant', {
      spec: { runtime: { model: { modelRef: { name: 'claude-sonnet' } } } },
    })
    expect(mounted.refreshSpy).toHaveBeenCalledWith('agents')
    expect(mounted.pendingPrimedFocus.value).toBe(true)
    expect(mounted.draft.value).toBe('Keep my prompt intact')
  })

  it('prevents concurrent switches, handles 403/harness safely, and hides unready banner quick-switch', async () => {
    const unreadyModels: Model[] = [{
      metadata: { name: 'broken-model' },
      spec: { displayName: 'Broken Model', providerRef: { name: 'anthropic' }, model: 'claude-sonnet-4-6', default: true },
      status: { conditions: [{ type: 'Ready', status: 'False' }] },
    }]
    let resolvePatch!: (v: Agent) => void
    const patchSpy = vi.fn(() => new Promise<Agent>(r => { resolvePatch = r }))
    const mounted = mountChatBlockedLogic({ models: unreadyModels, patchAgentImpl: patchSpy })

    expect(mounted.blockedRecovery.value?.kind).toBe('missing-model-switch')
    expect(mounted.bannerReadySwitchModel.value).toBeNull()

    const first = mounted.switchAgentModel('broken-model')
    const second = mounted.switchAgentModel('broken-model')
    expect(patchSpy).toHaveBeenCalledTimes(1)

    // Switching props.name mid-flight drops the late completion cleanly without priming focus.
    mounted.props.name = 'other-agent'
    resolvePatch({} as Agent)
    await first
    await second
    expect(mounted.pendingPrimedFocus.value).toBe(false)
    expect(mounted.refreshSpy).not.toHaveBeenCalled()

    // 403 surfaces permission error; harness agents ignore manual model switches.
    const forbiddenMounted = mountChatBlockedLogic({
      models: unreadyModels,
      patchAgentImpl: vi.fn(async () => { throw new ApiError(403, 'forbidden', 'Forbidden') }),
    })
    await forbiddenMounted.switchAgentModel('broken-model')
    expect(forbiddenMounted.modelSwitchError.value).toBe('You do not have permission to change this agent’s model.')

    const harnessMounted = mountChatBlockedLogic({ runtimeType: 'Harness', patchAgentImpl: vi.fn() })
    await harnessMounted.switchAgentModel('claude-sonnet')
    expect(harnessMounted.patchAgentImpl).not.toHaveBeenCalled()
  })
})
