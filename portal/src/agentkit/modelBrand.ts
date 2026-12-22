export type AIProviderBrand =
  | 'openai'
  | 'anthropic'
  | 'google'
  | 'deepseek'
  | 'mistral'
  | 'meta'
  | 'xai'
  | 'openrouter'

export type HarnessProviderType = 'claude-code' | 'codex' | 'antigravity'

const PROVIDER_TO_HARNESS: Record<HarnessProviderType, string> = {
  'claude-code': 'claude',
  codex: 'codex',
  antigravity: 'antigravity',
}

const HARNESS_TO_PROVIDER: Record<string, HarnessProviderType> = {
  claude: 'claude-code',
  'claude-code': 'claude-code',
  codex: 'codex',
  antigravity: 'antigravity',
}

export const HARNESS_PROVIDER_TYPES = new Set<string>(Object.keys(PROVIDER_TO_HARNESS))

/**
 * Returns whether a ModelProvider spec.type represents a CLI harness runtime.
 */
export function isHarnessProviderType(type?: string): boolean {
  return HARNESS_PROVIDER_TYPES.has((type ?? '').trim())
}

/**
 * Maps a ModelProvider spec.type to its Edge harness status/runtime name.
 */
export function harnessNameForProvider(type?: string): string {
  const key = (type ?? '').trim() as HarnessProviderType
  return PROVIDER_TO_HARNESS[key] ?? ''
}

/**
 * Maps an Edge harness status/runtime name to the corresponding ModelProvider spec.type.
 */
export function providerTypeForHarness(harness?: string): HarnessProviderType | undefined {
  return HARNESS_TO_PROVIDER[(harness ?? '').trim().toLowerCase()]
}

const HARNESS_LABELS: Record<string, string> = {
  claude: 'Claude Code',
  'claude-code': 'Claude Code',
  codex: 'Codex',
  antigravity: 'Antigravity',
}

/**
 * Returns the human-readable label for a coding harness name or provider type.
 */
export function harnessLabelForName(harness?: string): string {
  return HARNESS_LABELS[(harness ?? '').trim().toLowerCase()] ?? ''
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
    case 'claude':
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
