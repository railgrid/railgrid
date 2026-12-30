// Classification helpers for Agents blocked by missing,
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
  aiModelSetupAction,
  chatProviderSummary,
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
      hasReadyProvider: boolean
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

function modelNameFromConditionMessage(message: string): string {
  const match = message.match(/^Model\s+"([^"]+)"/)
  return match?.[1]?.trim() || ''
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
      const summary = chatProviderSummary(store)
      return {
        kind: 'no-workspace-models',
        hasProvider: summary.hasChatProvider,
        hasReadyProvider: summary.hasReadyChatProvider,
        setup: aiModelSetupAction(store),
      }
    }

    if (readiness.reason === 'ModelNotReady') {
      const primaryModelName = agentModelName(agent)
      const reportedModelName = modelNameFromConditionMessage(readiness.line)
      const modelName = reportedModelName || primaryModelName
      const isSecondaryModel = Boolean(reportedModelName && primaryModelName && reportedModelName !== primaryModelName)
      return {
        kind: 'model-not-ready',
        modelName,
        detail: readiness.line,
        settingsPath: modelName ? `models/${encodeURIComponent(modelName)}` : 'models',
        alternateReadyModels: !isSecondaryModel && modelsKnown && providersKnown
          ? available.filter(m => m.ready && m.name !== modelName)
          : [],
      }
    }

    if (isMissingModelReason && modelsKnown && providersKnown && available.length > 0) {
      const rawName = modelNameFromConditionMessage(readiness.line) || agentModelName(agent)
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
