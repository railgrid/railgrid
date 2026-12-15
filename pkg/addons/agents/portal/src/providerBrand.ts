import type { Agent, Model, ModelProvider } from './types'

export type ProviderBrand =
  | 'openai'
  | 'anthropic'
  | 'google'
  | 'deepseek'
  | 'mistral'
  | 'meta'
  | 'xai'
  | 'openrouter'

const BRAND_LABELS: Record<ProviderBrand, string> = {
  openai: 'OpenAI',
  anthropic: 'Claude',
  google: 'Google Gemini',
  deepseek: 'DeepSeek',
  mistral: 'Mistral',
  meta: 'Meta',
  xai: 'xAI',
  openrouter: 'OpenRouter',
}

export function providerBrandLabel(brand: ProviderBrand): string {
  return BRAND_LABELS[brand]
}

function brandFromProviderType(type?: string): ProviderBrand | null {
  switch ((type || '').trim().toLowerCase()) {
    case 'openai':
    case 'codex':
      return 'openai'
    case 'anthropic':
    case 'claude-code':
      return 'anthropic'
    case 'google':
    case 'antigravity':
      return 'google'
    default:
      return null
  }
}

function brandFromModelHint(hint?: string): ProviderBrand | null {
  const s = (hint || '').trim().toLowerCase()
  if (!s) return null
  if (s.includes('claude') || s.includes('anthropic')) return 'anthropic'
  if (
    s.includes('gpt') ||
    s.includes('openai') ||
    s.includes('codex') ||
    /(?:^|\/|-)o[134](?:-|$)/.test(s)
  ) {
    return 'openai'
  }
  if (s.includes('gemini') || s.includes('google') || s.includes('antigravity')) return 'google'
  if (s.includes('deepseek')) return 'deepseek'
  if (s.includes('mistral') || s.includes('mixtral') || s.includes('codestral')) return 'mistral'
  if (s.includes('llama') || s.includes('meta')) return 'meta'
  if (s.includes('grok') || s.includes('xai')) return 'xai'
  return null
}

export function detectModelProvider(input: {
  sessionModel?: string
  agent?: Agent
  models?: readonly Model[]
  modelProviders?: readonly ModelProvider[]
}): ProviderBrand | null {
  const models = input.models ?? []
  const providers = input.modelProviders ?? []
  const sessionModel = input.sessionModel?.trim() || ''

  const agentModelRef =
    input.agent?.spec.runtime.model?.modelRef?.name?.trim() ||
    input.agent?.spec.runtime.harness?.modelRef?.name?.trim() ||
    ''

  const matchedModel =
    (sessionModel
      ? models.find(m => m.metadata.name === sessionModel || m.spec.model === sessionModel)
      : undefined) ||
    (agentModelRef ? models.find(m => m.metadata.name === agentModelRef) : undefined)

  const providerRefName = matchedModel?.spec.providerRef?.name?.trim() || ''
  const matchedProvider = providerRefName
    ? providers.find(p => p.metadata.name === providerRefName)
    : undefined

  // Prefer inference from explicit sessionModel override first when it names a vendor clearly
  // (e.g. switching session model on OpenRouter from openai/gpt-5 to anthropic/claude-sonnet-4).
  const sessionHint = brandFromModelHint(sessionModel)
  if (sessionHint) return sessionHint

  const explicit = brandFromProviderType(matchedProvider?.spec.type)
  if (explicit) return explicit

  const modelHint = brandFromModelHint(matchedModel?.spec.model || matchedModel?.metadata.name || agentModelRef)
  if (modelHint) return modelHint

  const baseURL = (matchedProvider?.spec.baseURL || '').toLowerCase()
  if (baseURL.includes('openrouter')) return 'openrouter'
  if (baseURL.includes('anthropic')) return 'anthropic'
  if (baseURL.includes('openai')) return 'openai'
  if (baseURL.includes('generativelanguage.googleapis.com')) return 'google'

  return null
}
