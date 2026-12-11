import { describe, expect, it } from 'vitest'
import { agentReadiness } from './readiness'
import { classifyBlockedAgent, isModelCatalogPending, shouldAutoHealWorkspaceAssistant } from './blockedRecovery'
import type { AppStore } from './store'
import type { Agent, Condition, Model, ModelProvider } from './types'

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

function makeAgent({
  name = 'workspace-assistant',
  runtimeType = 'Model' as 'Model' | 'Harness',
  modelRef = 'default',
  conditions = [
    T('IdentityReady'),
    T('PermissionsReady'),
    F('ModelUsable', 'NotFound', `Model "${modelRef}" is not there`),
    F('Ready', 'NotReady'),
  ] as Condition[],
} = {}): Agent {
  return {
    metadata: { name, generation: 1, resourceVersion: '11' },
    spec: {
      displayName: name === 'workspace-assistant' ? 'Workspace Assistant' : 'Custom Agent',
      runtime: runtimeType === 'Harness'
        ? { type: 'Harness', harness: { type: 'claude-code', modelRef: { name: modelRef } } }
        : { type: 'Model', model: { modelRef: { name: modelRef } } },
    },
    status: { conditions },
  } as unknown as Agent
}

function makeModel(
  name: string,
  {
    providerRef = 'openai',
    ready = true,
    isDefault = false,
    displayName = name,
  }: { providerRef?: string; ready?: boolean; isDefault?: boolean; displayName?: string } = {},
): Model {
  return {
    metadata: { name },
    spec: { displayName, providerRef: { name: providerRef }, model: name, default: isDefault },
    status: { conditions: [{ type: 'Ready', status: ready ? 'True' : 'False' }] },
  }
}

function makeStore({
  models = [] as Model[],
  providers = [] as ModelProvider[],
  hasSnapshot = true,
  providersSnapshot = true,
  providersLoaded = true,
  errorStatus = undefined as number | undefined,
  providersErrorStatus = undefined as number | undefined,
} = {}): AppStore {
  return {
    agents: { data: [], loading: false, error: null, loaded: true, hasSnapshot: true },
    models: { data: models, loading: false, error: errorStatus ? 'Forbidden' : null, loaded: true, hasSnapshot, errorStatus },
    modelProviders: {
      data: providers,
      loading: false,
      error: providersErrorStatus ? 'Forbidden' : null,
      loaded: providersLoaded,
      hasSnapshot: providersSnapshot,
      errorStatus: providersErrorStatus,
    },
  } as unknown as AppStore
}

describe('classifyBlockedAgent', () => {
  it('returns null when agent is missing or not blocked', () => {
    const store = makeStore()
    expect(classifyBlockedAgent({ agent: undefined, readiness: agentReadiness(undefined), store })).toBeNull()
    const readyAgent = makeAgent({ conditions: [T('IdentityReady'), T('PermissionsReady'), T('Ready')] })
    expect(classifyBlockedAgent({ agent: readyAgent, readiness: agentReadiness(readyAgent), store })).toBeNull()
  })

  it('classifies 0 chat models with smart provider/model setup CTA without mentioning default', () => {
    const ag = makeAgent()
    const readiness = agentReadiness(ag)

    const noProvStore = makeStore({ models: [], providers: [] })
    expect(classifyBlockedAgent({ agent: ag, readiness, store: noProvStore })).toEqual({
      kind: 'no-workspace-models',
      hasProvider: false,
      setup: { path: 'create/provider', label: 'Connect a model provider' },
    })

    const hasProvStore = makeStore({
      models: [makeModel('claude-code-cred', { providerRef: 'claude-code', ready: true, isDefault: true })],
      providers: [
        { metadata: { name: 'claude-code' }, spec: { type: 'claude-code' } },
        { metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } },
      ],
    })
    expect(classifyBlockedAgent({ agent: ag, readiness, store: hasProvStore })).toEqual({
      kind: 'no-workspace-models',
      hasProvider: true,
      setup: { path: 'create/model', label: 'Add a model' },
    })
  })

  it('classifies missing model when other chat models exist, ordering ready+default first and omitting "default"', () => {
    const store = makeStore({
      providers: [{ metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } }],
      models: [
        makeModel('z-unready', { providerRef: 'anthropic', ready: false }),
        makeModel('b-ready', { providerRef: 'anthropic', ready: true }),
        makeModel('a-default-ready', { providerRef: 'anthropic', displayName: 'Default Ready', ready: true, isDefault: true }),
      ],
    })

    const defaultAgent = makeAgent({ name: 'workspace-assistant', modelRef: 'default' })
    const resDefault = classifyBlockedAgent({ agent: defaultAgent, readiness: agentReadiness(defaultAgent), store })
    expect(resDefault?.kind).toBe('missing-model-switch')
    if (resDefault?.kind === 'missing-model-switch') {
      expect(resDefault.missingModelName).toBe('')
      expect(resDefault.availableModels.map(m => m.name)).toEqual(['a-default-ready', 'b-ready', 'z-unready'])
      expect(resDefault.availableModels[0]?.label).toBe('Default Ready')
    }

    const customAgent = makeAgent({ name: 'release-copilot', modelRef: 'gpt-4o-legacy' })
    const resCustom = classifyBlockedAgent({ agent: customAgent, readiness: agentReadiness(customAgent), store })
    expect(resCustom?.kind).toBe('missing-model-switch')
    if (resCustom?.kind === 'missing-model-switch') {
      expect(resCustom.missingModelName).toBe('gpt-4o-legacy')
    }
  })

  it('classifies ModelNotReady with settings deep-link and alternate ready models', () => {
    const ag = makeAgent({
      name: 'deploy-analyst',
      modelRef: 'openai/gpt-5',
      conditions: [
        T('IdentityReady'),
        T('PermissionsReady'),
        F('ModelUsable', 'ModelNotReady', 'Provider openai returned 401 Unauthorized'),
        F('Ready', 'NotReady'),
      ],
    })
    const store = makeStore({
      providers: [
        { metadata: { name: 'openai' }, spec: { type: 'openai' } },
        { metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } },
      ],
      models: [
        makeModel('openai/gpt-5', { providerRef: 'openai', ready: false }),
        makeModel('claude-sonnet', { providerRef: 'anthropic', ready: true, isDefault: true }),
      ],
    })

    const res = classifyBlockedAgent({ agent: ag, readiness: agentReadiness(ag), store })
    expect(res).toEqual({
      kind: 'model-not-ready',
      modelName: 'openai/gpt-5',
      detail: 'Provider openai returned 401 Unauthorized',
      settingsPath: 'models/openai%2Fgpt-5',
      alternateReadyModels: [
        {
          name: 'claude-sonnet',
          label: 'claude-sonnet',
          providerName: 'anthropic',
          providerType: 'anthropic',
          ready: true,
          isDefault: true,
        },
      ],
    })
  })

  it('falls back to other-blocker for harness agents, non-model blockers, or 403/unsettled model snapshots', () => {
    const harnessAgent = makeAgent({
      name: 'codex-runner',
      runtimeType: 'Harness',
      modelRef: 'codex-cred',
      conditions: [
        T('IdentityReady'),
        T('PermissionsReady'),
        F('ModelUsable', 'NotFound', 'Credential codex-cred missing'),
        F('Ready', 'NotReady'),
      ],
    })
    const resHarness = classifyBlockedAgent({ agent: harnessAgent, readiness: agentReadiness(harnessAgent), store: makeStore() })
    expect(resHarness).toEqual({
      kind: 'other-blocker',
      stepLabel: 'Model',
      detail: 'Credential codex-cred missing',
      fix: 'models',
      fixLabel: 'Manage models',
    })

    const forbiddenStore = makeStore({ hasSnapshot: false, errorStatus: 403 })
    const modelAgent = makeAgent()
    expect(classifyBlockedAgent({ agent: modelAgent, readiness: agentReadiness(modelAgent), store: forbiddenStore })?.kind).toBe('other-blocker')

    const toolsAgent = makeAgent({
      name: 'ops',
      conditions: [
        T('IdentityReady'),
        T('PermissionsReady'),
        T('ModelUsable'),
        F('ToolConnectionsUsable', 'SecretMissing', 'Connection github secret is missing'),
      ],
    })
    expect(classifyBlockedAgent({ agent: toolsAgent, readiness: agentReadiness(toolsAgent), store: makeStore() })).toEqual({
      kind: 'other-blocker',
      stepLabel: 'Tool connections',
      detail: 'Connection github secret is missing',
      fix: 'config',
      fixLabel: 'Configure agent',
    })
  })
})

describe('shouldAutoHealWorkspaceAssistant', () => {
  it('returns target model only for workspace-assistant pinned to missing default model', () => {
    const wsAgent = makeAgent({ name: 'workspace-assistant', modelRef: 'default' })
    const store = makeStore({
      providers: [{ metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } }],
      models: [makeModel('claude-sonnet', { providerRef: 'anthropic', ready: true, isDefault: true })],
    })
    expect(shouldAutoHealWorkspaceAssistant({ agent: wsAgent, readiness: agentReadiness(wsAgent), store })).toBe('claude-sonnet')

    // Never auto-heals custom agents or non-default models
    const custom = makeAgent({ name: 'custom-bot', modelRef: 'default' })
    expect(shouldAutoHealWorkspaceAssistant({ agent: custom, readiness: agentReadiness(custom), store })).toBeNull()

    const explicitMissing = makeAgent({ name: 'workspace-assistant', modelRef: 'gpt-4o-old' })
    expect(shouldAutoHealWorkspaceAssistant({ agent: explicitMissing, readiness: agentReadiness(explicitMissing), store })).toBeNull()

    // Never auto-heals ModelNotReady or 403 model store
    const unready = makeAgent({
      name: 'workspace-assistant',
      modelRef: 'default',
      conditions: [T('IdentityReady'), T('PermissionsReady'), F('ModelUsable', 'ModelNotReady', 'bad key')],
    })
    expect(shouldAutoHealWorkspaceAssistant({ agent: unready, readiness: agentReadiness(unready), store })).toBeNull()
    expect(shouldAutoHealWorkspaceAssistant({
      agent: wsAgent,
      readiness: agentReadiness(wsAgent),
      store: makeStore({ models: [makeModel('claude-sonnet')], hasSnapshot: false, errorStatus: 403 }),
    })).toBeNull()

    // Wait cleanly instead of flashing Case 4 ("Model \"default\" is not there") while models/modelProviders are unsettled
    const unsettledModels = makeStore({
      models: [],
      providers: [],
      hasSnapshot: false,
      providersSnapshot: false,
      providersLoaded: false,
    })
    ;(unsettledModels.models as unknown as { loaded: boolean }).loaded = false
    expect(isModelCatalogPending(unsettledModels)).toBe(true)
    expect(classifyBlockedAgent({ agent: wsAgent, readiness: agentReadiness(wsAgent), store: unsettledModels })).toBeNull()

    // While modelProviders is still loading (loaded=false) even if models already arrived, wait cleanly instead of misclassifying
    const unsettledProviders = makeStore({
      models: [makeModel('claude-code-cred', { providerRef: 'claude-code', ready: true, isDefault: true })],
      providers: [],
      hasSnapshot: true,
      providersSnapshot: false,
      providersLoaded: false,
    })
    expect(isModelCatalogPending(unsettledProviders)).toBe(true)
    expect(shouldAutoHealWorkspaceAssistant({ agent: wsAgent, readiness: agentReadiness(wsAgent), store: unsettledProviders })).toBeNull()
    expect(classifyBlockedAgent({ agent: wsAgent, readiness: agentReadiness(wsAgent), store: unsettledProviders })).toBeNull()

    // When modelProviders fails with 500 (loaded=true, hasSnapshot=false, no 403), do not treat harness models as chat models
    // or claim 0 workspace models; fall back to other-blocker without leaking Model "default" is not there
    const failedProviders = makeStore({
      models: [makeModel('claude-code-cred', { providerRef: 'claude-code', ready: true, isDefault: true })],
      providers: [],
      hasSnapshot: false,
      providersSnapshot: false,
      providersLoaded: true,
    })
    ;(failedProviders.modelProviders as unknown as { error: string | null }).error = 'Upstream 500'
    expect(isModelCatalogPending(failedProviders)).toBe(false)
    expect(classifyBlockedAgent({ agent: wsAgent, readiness: agentReadiness(wsAgent), store: failedProviders })).toEqual({
      kind: 'other-blocker',
      stepLabel: 'Model',
      detail: 'No workspace model is assigned to this agent yet.',
      fix: 'models',
      fixLabel: 'Manage models',
    })
  })
})
