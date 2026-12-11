// Classification and auto-heal helpers for Agents blocked by missing,
// unready, or misconfigured runtime dependencies in Threads and the overlay.

import {
  agentModelName,
  chatModels,
  isHarnessAgent,
  modelReady,
  providerTypeOf,
} from './agent-config'
import type { AgentReadiness, ReadinessFix } from './readiness'
import type { AppStore } from './store'
import type { Agent, Model } from './types'
import {
  DEFAULT_WORKSPACE_AGENT,
  aiModelSetupAction,
  hasChatModelProvider,
  pickDefaultChatModel,
} from './workspaceBootstrap'

export interface BlockedModelChoice {
  name: string
  label: string
  providerName: string
  providerType: string
  ready: boolean
  isDefault: boolean
}

export type BlockedAgentRecovery =
  | {
      kind: 'no-workspace-models'
      hasProvider: boolean
      setup: { path: 'create/provider' | 'create/model'; label: string }
    }
  | {
      kind: 'missing-model-switch'
      missingModelName: string
      availableModels: BlockedModelChoice[]
    }
  | {
      kind: 'model-not-ready'
      modelName: string
      detail: string
      settingsPath: string
      alternateReadyModels: BlockedModelChoice[]
    }
  | {
      kind: 'other-blocker'
      stepLabel: string
      detail: string
      fix: ReadinessFix
      fixLabel: string
    }

const STEP_LABELS: Record<string, string> = {
  IdentityReady: 'Identity',
  PermissionsReady: 'Permissions',
  ModelUsable: 'Model',
  ToolConnectionsUsable: 'Tool connections',
  SkillsResolved: 'Skills',
  ChannelsResolved: 'Channels',
  BackendReady: 'Runtime',
  Validated: 'Configuration',
}

function modelChoiceOf(store: AppStore, model: Model): BlockedModelChoice {
  const providerName = model.spec.providerRef?.name?.trim() || ''
  return {
    name: model.metadata.name,
    label: model.spec.displayName?.trim() || model.metadata.name,
    providerName,
    providerType: providerTypeOf(store, model),
    ready: modelReady(model),
    isDefault: Boolean(model.spec.default),
  }
}

function orderedChatModelChoices(store: AppStore): BlockedModelChoice[] {
  const rank = (c: BlockedModelChoice): number => {
    if (c.ready && c.isDefault) return 0
    if (c.ready) return 1
    if (c.isDefault) return 2
    return 3
  }
  return chatModels(store)
    .map(m => modelChoiceOf(store, m))
    .sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name))
}

/**
 * Returns true when either the models or modelProviders catalog slice is still
 * awaiting its initial load settlement.
 */
export function isModelCatalogPending(store: AppStore): boolean {
  return Boolean(
    (!store.models.hasSnapshot && !store.models.loaded)
    || (!store.modelProviders.hasSnapshot && !store.modelProviders.loaded),
  )
}

/**
 * Classifies a blocked Agent into a cause-specific UI recovery state.
 */
export function classifyBlockedAgent({
  agent,
  readiness,
  store,
}: {
  agent: Agent | null | undefined
  readiness: AgentReadiness
  store: AppStore
}): BlockedAgentRecovery | null {
  if (!agent || readiness.state !== 'blocked') return null

  const modelsKnown = Boolean(store.models.hasSnapshot) && store.models.errorStatus !== 403
  const providersKnown = Boolean(store.modelProviders.hasSnapshot) && store.modelProviders.errorStatus !== 403
  const isModelBlocker = readiness.condition === 'ModelUsable' && !isHarnessAgent(agent)
  const isMissingModelReason = readiness.reason === 'NotFound' || readiness.reason === 'InvalidSpec'

  if (isModelBlocker) {
    if (isMissingModelReason && isModelCatalogPending(store)) {
      return null
    }

    const available = orderedChatModelChoices(store)
    if (modelsKnown && providersKnown && available.length === 0) {
      return {
        kind: 'no-workspace-models',
        hasProvider: hasChatModelProvider(store),
        setup: aiModelSetupAction(store),
      }
    }

    if (readiness.reason === 'ModelNotReady') {
      const modelName = agentModelName(agent)
      return {
        kind: 'model-not-ready',
        modelName,
        detail: readiness.line,
        settingsPath: modelName ? `models/${encodeURIComponent(modelName)}` : 'models',
        alternateReadyModels: modelsKnown && providersKnown ? available.filter(m => m.ready && m.name !== modelName) : [],
      }
    }

    if (isMissingModelReason && modelsKnown && providersKnown && available.length > 0) {
      const rawName = agentModelName(agent)
      return {
        kind: 'missing-model-switch',
        missingModelName: rawName && rawName !== 'default' ? rawName : '',
        availableModels: available,
      }
    }
  }

  const fix: ReadinessFix = readiness.fix ?? 'config'
  const detail = isModelBlocker && isMissingModelReason && agentModelName(agent) === 'default'
    ? 'No workspace model is assigned to this agent yet.'
    : readiness.line
  return {
    kind: 'other-blocker',
    stepLabel: STEP_LABELS[readiness.condition ?? ''] || 'Agent setup',
    detail,
    fix,
    fixLabel: fix === 'models' ? 'Manage models' : 'Configure agent',
  }
}

/**
 * Returns the target workspace model name to auto-bind onto the default
 * `workspace-assistant` when it is still pinned to `"default"` and a real
 * workspace chat model becomes available.
 */
export function shouldAutoHealWorkspaceAssistant({
  agent,
  readiness,
  store,
}: {
  agent: Agent | null | undefined
  readiness: AgentReadiness
  store: AppStore
}): string | null {
  if (!agent || agent.metadata.name !== DEFAULT_WORKSPACE_AGENT || isHarnessAgent(agent)) return null
  if (agentModelName(agent) !== 'default') return null
  if (readiness.state !== 'blocked' || readiness.condition !== 'ModelUsable' || readiness.reason !== 'NotFound') return null
  if (!store.models.hasSnapshot || store.models.errorStatus === 403) return null
  if (!store.modelProviders.hasSnapshot || store.modelProviders.errorStatus === 403) return null

  const candidate = pickDefaultChatModel(store)
  if (!candidate?.metadata.name || candidate.metadata.name === 'default') return null
  return candidate.metadata.name
}
