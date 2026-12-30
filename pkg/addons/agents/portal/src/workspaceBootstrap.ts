// Zero-friction Workspace Assistant bootstrap and model readiness helpers
// for Threads and the docked Agents side panel when a workspace has 0 agents.

import { resolveNoModelsSetup, summarizeChatProviders, type ChatProviderSummary } from '@portal/agentkit/noModelsSetup'
import {
  DEFAULT_WORKSPACE_AGENT,
  DEFAULT_WORKSPACE_AGENT_MAX_TOOL_TURNS,
} from '@portal/portalkit/agentIdentity'
import { chatModels, isHarnessProviderType, modelReady } from './agent-config'
import { APP_BUILDER_ROLE, ApiError, type ApiClient } from './api'
import type { AppStore } from './store'
import type { Model } from './types'

export { DEFAULT_WORKSPACE_AGENT, DEFAULT_WORKSPACE_AGENT_MAX_TOOL_TURNS }

/**
 * Selects the best chat model from `store` in priority order:
 * ready & default -> ready -> default -> first.
 */
export function pickDefaultChatModel(store: AppStore): Model | undefined {
  const models = chatModels(store)
  if (!models.length) return undefined
  return (
    models.find(m => modelReady(m) && m.spec.default)
    || models.find(m => modelReady(m))
    || models.find(m => m.spec.default)
    || models[0]
  )
}

/**
 * Returns whether the workspace has at least one non-harness chat model.
 */
export function hasAvailableChatModel(store: AppStore): boolean {
  return chatModels(store).length > 0
}

/**
 * Returns whether the workspace has at least one non-harness model provider.
 */
export function hasChatModelProvider(store: AppStore): boolean {
  return store.modelProviders.data.some(provider => !isHarnessProviderType(provider.spec.type))
}

/**
 * Summarizes non-harness chat model providers for the dormant composer status row.
 */
export function chatProviderSummary(store: AppStore): ChatProviderSummary {
  return summarizeChatProviders(store.modelProviders.data)
}

/**
 * Returns the smart AI add-on setup route and CTA label when 0 chat models exist.
 */
export function aiModelSetupAction(store: AppStore): { path: 'create/provider' | 'create/model'; label: string } {
  const setup = resolveNoModelsSetup({ hasChatProvider: hasChatModelProvider(store) })
  return { path: setup.path, label: setup.ctaLabel }
}

/**
 * Returns whether the workspace's model catalog has settled (snapshot or loaded).
 */
export function modelsSettled(store: AppStore): boolean {
  return Boolean(store.models.hasSnapshot || store.models.loaded)
}

/**
 * Returns the model-load error when initial load settled without a snapshot.
 */
export function modelsLoadError(store: AppStore): string {
  if (!store.models.hasSnapshot && store.models.loaded) {
    return store.models.error || 'Could not load workspace models.'
  }
  if (!store.modelProviders.hasSnapshot && store.modelProviders.loaded) {
    return store.modelProviders.error || 'Could not load workspace model providers.'
  }
  return ''
}

/**
 * Returns true only when we have confirmed snapshots for models and providers with zero chat models.
 */
export function noConfirmedChatModels(store: AppStore): boolean {
  return Boolean(store.models.hasSnapshot)
    && Boolean(store.modelProviders.hasSnapshot)
    && !hasAvailableChatModel(store)
}

/**
 * Ensures an agent exists in the workspace, creating the default
 * `workspace-assistant` when none exist, then refreshes `store.agents`.
 */
export async function bootstrapWorkspaceAssistant(api: ApiClient, store: AppStore): Promise<string> {
  if (store.agents.data.length > 0) {
    return (
      store.agents.data.find(a => a.metadata.name === DEFAULT_WORKSPACE_AGENT)?.metadata.name
      || store.agents.data[0].metadata.name
    )
  }

  if ((!store.models.hasSnapshot || !store.modelProviders.hasSnapshot) && typeof store.ensure === 'function') {
    await store.ensure(['models', 'modelProviders']).catch(() => {})
  }

  const modelName = pickDefaultChatModel(store)?.metadata.name || 'default'

  try {
    const created = await api.createAgent({
      metadata: { name: DEFAULT_WORKSPACE_AGENT },
      spec: {
        displayName: 'Workspace Assistant',
        description: 'Default conversational assistant for this workspace.',
        runtime: {
          type: 'Model',
          model: { modelRef: { name: modelName } },
        },
        limits: { maxToolTurns: DEFAULT_WORKSPACE_AGENT_MAX_TOOL_TURNS },
      },
    })
    if (typeof api.grantWorkspaceRole === 'function') {
      await api.grantWorkspaceRole(created, APP_BUILDER_ROLE).catch(() => {})
    }
  } catch (err) {
    if (!(err instanceof ApiError && err.status === 409)) {
      throw err
    }
  }

  await store.refresh('agents')
  return DEFAULT_WORKSPACE_AGENT
}
