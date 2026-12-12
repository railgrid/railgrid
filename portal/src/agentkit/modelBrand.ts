export type AIProviderBrand =
  | 'openai'
  | 'anthropic'
  | 'google'
  | 'deepseek'
  | 'mistral'
  | 'meta'
  | 'xai'
  | 'openrouter'

export const HARNESS_PROVIDER_TYPES = new Set(['claude-code', 'codex', 'antigravity'])

/**
 * Returns whether a ModelProvider spec.type represents a CLI harness runtime.
 */
export function isHarnessProviderType(type?: string): boolean {
  return HARNESS_PROVIDER_TYPES.has((type ?? '').trim())
}

const BRAND_LABELS: Record<AIProviderBrand, string> = {
  openai: 'OpenAI',
  anthropic: 'Claude',
  google: 'Google Gemini',
  deepseek: 'DeepSeek',
  mistral: 'Mistral',
  meta: 'Meta',
  xai: 'xAI',
  openrouter: 'OpenRouter',
}

export function aiProviderBrandLabel(brand: AIProviderBrand): string {
  return BRAND_LABELS[brand]
}

function brandFromProviderType(type?: string): AIProviderBrand | null {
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

function brandFromModelHint(hint?: string): AIProviderBrand | null {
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

export function detectAIModelBrand(input: {
  providerType?: string
  modelID?: string
  modelName?: string
  baseURL?: string
}): AIProviderBrand | null {
  const explicitHint = brandFromModelHint(input.modelID) || brandFromModelHint(input.modelName)
  if (explicitHint) return explicitHint

  const providerBrand = brandFromProviderType(input.providerType)
  if (providerBrand) return providerBrand

  const baseURL = (input.baseURL || '').trim().toLowerCase()
  if (baseURL.includes('openrouter')) return 'openrouter'
  if (baseURL.includes('anthropic')) return 'anthropic'
  if (baseURL.includes('openai')) return 'openai'
  if (baseURL.includes('generativelanguage.googleapis.com')) return 'google'

  return null
}
