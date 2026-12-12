import { describe, expect, it, vi } from 'vitest'
import { APP_BUILDER_ROLE, ApiError, type ApiClient } from './api'
import type { AppStore } from './store'
import type { Agent, Model, ModelProvider } from './types'
import {
  DEFAULT_WORKSPACE_AGENT,
  aiModelSetupAction,
  bootstrapWorkspaceAssistant,
  hasAvailableChatModel,
  hasChatModelProvider,
  modelsLoadError,
  modelsSettled,
  noConfirmedChatModels,
  pickDefaultChatModel,
} from './workspaceBootstrap'

function makeModel(
  name: string,
  { providerRef = 'openai', ready = true, isDefault = false }: { providerRef?: string; ready?: boolean; isDefault?: boolean } = {},
): Model {
  return {
    metadata: { name },
    spec: { providerRef: { name: providerRef }, model: name, default: isDefault },
    status: {
      conditions: ready ? [{ type: 'Ready', status: 'True' }] : [{ type: 'Ready', status: 'False' }],
    },
  }
}

function makeStore({
  agents = [] as Agent[],
  models = [] as Model[],
  providers = [{ metadata: { name: 'openai' }, spec: { type: 'openai' } }] as ModelProvider[],
  modelsLoaded = true,
  modelsSnapshot = true,
  providersLoaded = true,
  providersSnapshot = true,
} = {}): AppStore {
  return {
    agents: { data: agents, loading: false, error: null, loaded: true, hasSnapshot: true },
    models: { data: models, loading: false, error: null, loaded: modelsLoaded, hasSnapshot: modelsSnapshot },
    modelProviders: { data: providers, loading: false, error: null, loaded: providersLoaded, hasSnapshot: providersSnapshot },
    refresh: vi.fn(async () => {}),
  } as unknown as AppStore
}

describe('workspaceBootstrap', () => {
  it('picks ready default model first, ignoring harness models', () => {
    const store = makeStore({
      providers: [
        { metadata: { name: 'claude-code' }, spec: { type: 'claude-code' } },
        { metadata: { name: 'openai' }, spec: { type: 'openai' } },
      ],
      models: [
        makeModel('harness-m', { providerRef: 'claude-code', ready: true, isDefault: true }),
        makeModel('not-ready-default', { providerRef: 'openai', ready: false, isDefault: true }),
        makeModel('ready-secondary', { providerRef: 'openai', ready: true, isDefault: false }),
        makeModel('ready-default', { providerRef: 'openai', ready: true, isDefault: true }),
      ],
    })
    expect(hasAvailableChatModel(store)).toBe(true)
    expect(pickDefaultChatModel(store)?.metadata.name).toBe('ready-default')
  })

  it('reports no chat models when only harness models exist', () => {
    const store = makeStore({
      providers: [{ metadata: { name: 'codex' }, spec: { type: 'codex' } }],
      models: [makeModel('codex-m', { providerRef: 'codex', ready: true, isDefault: true })],
    })
    expect(modelsSettled(store)).toBe(true)
    expect(hasAvailableChatModel(store)).toBe(false)
    expect(noConfirmedChatModels(store)).toBe(true)
    expect(modelsLoadError(store)).toBe('')
    expect(pickDefaultChatModel(store)).toBeUndefined()
  })

  it('distinguishes model load failure from confirmed zero-models state', () => {
    const failedStore = makeStore({
      modelsLoaded: true,
      modelsSnapshot: false,
      models: [],
    })
    ;(failedStore.models as unknown as { error: string | null }).error = 'Forbidden'
    expect(modelsLoadError(failedStore)).toBe('Forbidden')
    expect(noConfirmedChatModels(failedStore)).toBe(false)

    const failedProviders = makeStore({
      modelsLoaded: true,
      modelsSnapshot: true,
      models: [],
      providersLoaded: true,
      providersSnapshot: false,
      providers: [],
    })
    ;(failedProviders.modelProviders as unknown as { error: string | null }).error = 'Upstream 500'
    expect(modelsLoadError(failedProviders)).toBe('Upstream 500')
    expect(noConfirmedChatModels(failedProviders)).toBe(false)

    const loadingStore = makeStore({
      modelsLoaded: false,
      modelsSnapshot: false,
      models: [],
    })
    expect(modelsLoadError(loadingStore)).toBe('')
    expect(noConfirmedChatModels(loadingStore)).toBe(false)
  })

  it('creates Workspace Assistant with picked default model, grants app-builder, and refreshes agents', async () => {
    const store = makeStore({
      models: [makeModel('gpt-5', { ready: true, isDefault: true })],
    })
    const createdAgent = {
      metadata: { name: DEFAULT_WORKSPACE_AGENT, uid: 'uid-ws-1' },
      spec: { displayName: 'Workspace Assistant', runtime: { type: 'Model', model: { modelRef: { name: 'gpt-5' } } } },
    }
    const createAgent = vi.fn(async () => createdAgent)
    const grantWorkspaceRole = vi.fn(async () => {})
    const api = { createAgent, grantWorkspaceRole } as unknown as ApiClient

    const name = await bootstrapWorkspaceAssistant(api, store)
    expect(name).toBe(DEFAULT_WORKSPACE_AGENT)
    expect(createAgent).toHaveBeenCalledWith({
      metadata: { name: DEFAULT_WORKSPACE_AGENT },
      spec: {
        displayName: 'Workspace Assistant',
        description: 'Default conversational assistant for this workspace.',
        runtime: {
          type: 'Model',
          model: { modelRef: { name: 'gpt-5' } },
        },
        limits: { maxToolTurns: 150 },
      },
    })
    expect(grantWorkspaceRole).toHaveBeenCalledWith(createdAgent, APP_BUILDER_ROLE)
    expect(store.refresh).toHaveBeenCalledWith('agents')
  })

  it('recovers cleanly on 409 conflict and reuses existing agents without recreating', async () => {
    const store = makeStore({
      models: [makeModel('gpt-5', { ready: true })],
    })
    const createAgent = vi.fn(async () => {
      throw new ApiError(409, 'already exists', 'AlreadyExists')
    })
    const api = { createAgent } as unknown as ApiClient

    const name = await bootstrapWorkspaceAssistant(api, store)
    expect(name).toBe(DEFAULT_WORKSPACE_AGENT)
    expect(store.refresh).toHaveBeenCalledWith('agents')

    const existingStore = makeStore({
      agents: [{ metadata: { name: 'custom-helper' }, spec: { displayName: 'Helper', runtime: { type: 'Model' } } }],
    })
    const createSpy = vi.fn()
    const reused = await bootstrapWorkspaceAssistant({ createAgent: createSpy } as unknown as ApiClient, existingStore)
    expect(reused).toBe('custom-helper')
    expect(createSpy).not.toHaveBeenCalled()
  })

  it('waits for store.ensure(models, modelProviders) when models have no snapshot yet', async () => {
    const store = makeStore({
      modelsLoaded: false,
      modelsSnapshot: false,
      models: [],
    })
    const ensure = vi.fn(async () => {
      store.models.data = [makeModel('claude-4-5', { ready: true, isDefault: true })]
      store.models.hasSnapshot = true
      store.models.loaded = true
    })
    ;(store as unknown as { ensure: typeof ensure }).ensure = ensure
    const createAgent = vi.fn(async (agent: Agent) => agent)
    const api = { createAgent } as unknown as ApiClient

    await bootstrapWorkspaceAssistant(api, store)
    expect(ensure).toHaveBeenCalledWith(['models', 'modelProviders'])
    expect(createAgent).toHaveBeenCalledWith(expect.objectContaining({
      spec: expect.objectContaining({
        runtime: { type: 'Model', model: { modelRef: { name: 'claude-4-5' } } },
      }),
    }))
  })

  it('picks smart AI setup action based on whether a chat provider already exists', () => {
    const empty = makeStore({ providers: [], models: [] })
    expect(hasChatModelProvider(empty)).toBe(false)
    expect(aiModelSetupAction(empty)).toEqual({ path: 'create/provider', label: 'Connect a model provider' })

    const harnessOnly = makeStore({
      providers: [{ metadata: { name: 'claude-code' }, spec: { type: 'claude-code' } }],
      models: [],
    })
    expect(hasChatModelProvider(harnessOnly)).toBe(false)
    expect(aiModelSetupAction(harnessOnly)).toEqual({ path: 'create/provider', label: 'Connect a model provider' })

    const withProvider = makeStore({
      providers: [{ metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } }],
      models: [],
    })
    expect(hasChatModelProvider(withProvider)).toBe(true)
    expect(aiModelSetupAction(withProvider)).toEqual({ path: 'create/model', label: 'Add a model' })

    const unsettledProviders = makeStore({
      providers: [],
      models: [{ metadata: { name: 'claude-cred' }, spec: { providerRef: { name: 'claude-code' }, model: 'claude-code' } }],
      providersLoaded: false,
      providersSnapshot: false,
    })
    expect(noConfirmedChatModels(unsettledProviders)).toBe(false)
  })
})
