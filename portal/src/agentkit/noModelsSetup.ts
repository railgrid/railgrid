// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Shared readiness, summary, and copy helpers for the dormant-composer
// zero-chat-models setup state across Workspace Home and Agents -> Threads.

import {
  aiProviderBrandLabel,
  detectAIModelBrand,
  isHarnessProviderType,
  type AIProviderBrand,
} from './modelBrand'

export interface ModelProviderConditionLike {
  type?: string
  status?: string
}

export interface ModelProviderReadinessLike {
  status?: {
    conditions?: ReadonlyArray<ModelProviderConditionLike>
  }
}

export interface ModelProviderSummaryInput extends ModelProviderReadinessLike {
  metadata?: {
    name?: string
  }
  spec?: {
    type?: string
    baseURL?: string
  }
}

export interface ChatProviderSummary {
  hasChatProvider: boolean
  hasReadyChatProvider: boolean
  providerCount: number
  providerState: 'none' | 'ready' | 'unready'
  providerLabel: string
  providerBrand: AIProviderBrand | null
}

export interface NoModelsSetupCopy {
  title: string
  placeholder: string
  statusText: string
  ctaLabel: string
  path: 'create/provider' | 'create/model'
}

/**
 * Returns true when the provider reports a Ready=True status condition.
 */
export function isModelProviderReady(provider: ModelProviderReadinessLike | null | undefined): boolean {
  return Boolean(provider?.status?.conditions?.some(c => c.type === 'Ready' && c.status === 'True'))
}

/**
 * Summarizes non-harness chat model providers for the dormant composer status row.
 */
export function summarizeChatProviders(
  providers: ReadonlyArray<ModelProviderSummaryInput>,
): ChatProviderSummary {
  const chatProviders = providers.filter(p => !isHarnessProviderType(p.spec?.type))
  if (!chatProviders.length) {
    return {
      hasChatProvider: false,
      hasReadyChatProvider: false,
      providerCount: 0,
      providerState: 'none',
      providerLabel: '',
      providerBrand: null,
    }
  }
  const readyProviders = chatProviders.filter(p => isModelProviderReady(p))
  const primary = readyProviders[0] ?? chatProviders[0]
  const brand = detectAIModelBrand({
    providerType: primary.spec?.type,
    baseURL: primary.spec?.baseURL,
  })
  const baseLabel = brand
    ? (brand === 'anthropic' ? 'Anthropic' : aiProviderBrandLabel(brand))
    : (primary.metadata?.name?.trim() || '')
  const providerLabel = chatProviders.length > 1
    ? (baseLabel ? `${baseLabel} +${chatProviders.length - 1}` : `${chatProviders.length} providers`)
    : baseLabel
  const hasReadyChatProvider = readyProviders.length > 0
  return {
    hasChatProvider: true,
    hasReadyChatProvider,
    providerCount: chatProviders.length,
    providerState: hasReadyChatProvider ? 'ready' : 'unready',
    providerLabel,
    providerBrand: brand,
  }
}

/**
 * Resolves unified accessibility heading, dormant-composer placeholder, status
 * text, CTA label, and AI add-on setup route when a workspace has zero
 * non-harness chat models.
 */
export function resolveNoModelsSetup(input: {
  hasChatProvider: boolean
  hasReadyChatProvider?: boolean
  agentLabel?: string
  providerLabel?: string
  providerCount?: number
}): NoModelsSetupCopy {
  const agentName = input.agentLabel?.trim() || 'Workspace Assistant'
  const isDefaultAgent = !input.agentLabel?.trim() || agentName === 'Workspace Assistant'
  const singleProviderName = (input.providerCount ?? 1) <= 1 ? (input.providerLabel?.trim() || '') : ''
  if (!input.hasChatProvider) {
    return {
      title: 'Connect a model provider to start chatting',
      placeholder: isDefaultAgent
        ? 'Connect a model provider to start chatting…'
        : `Connect a model provider so ${agentName} can answer prompts…`,
      statusText: 'No provider connected',
      ctaLabel: 'Connect provider',
      path: 'create/provider',
    }
  }
  if (input.hasReadyChatProvider === false) {
    return {
      title: 'Add a model to start chatting',
      placeholder: singleProviderName
        ? (isDefaultAgent
            ? `Check your ${singleProviderName} connection or add a model to start chatting…`
            : `Check your ${singleProviderName} connection or add a model so ${agentName} can answer prompts…`)
        : (isDefaultAgent
            ? 'Check your provider connection or add a model to start chatting…'
            : `Check your provider connection or add a model so ${agentName} can answer prompts…`),
      statusText: 'Not ready · 0 models',
      ctaLabel: 'Add a model',
      path: 'create/model',
    }
  }
  return {
    title: 'Add a model to start chatting',
    placeholder: singleProviderName
      ? (isDefaultAgent
          ? `Add a model from ${singleProviderName} to start chatting…`
          : `Add a model from ${singleProviderName} so ${agentName} can answer prompts…`)
      : (isDefaultAgent
          ? 'Add a model to start chatting…'
          : `Add a model so ${agentName} can answer prompts…`),
    statusText: 'Ready · 0 models',
    ctaLabel: 'Add a model',
    path: 'create/model',
  }
}
