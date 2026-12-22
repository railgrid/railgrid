export interface EffortOption {
  value: string
  label: string
}

export const REASONING_EFFORT_PATTERN = /^[a-z][a-z0-9_-]{0,31}$/

export function reasoningEffortLabel(effort: string | undefined): string {
  const clean = (effort ?? '').trim()
  if (!clean) return 'Model default'
  switch (clean.toLowerCase()) {
    case 'minimal':
      return 'Minimal'
    case 'low':
      return 'Low'
    case 'medium':
      return 'Medium'
    case 'high':
      return 'High'
    case 'xhigh':
      return 'Extra high'
    case 'max':
      return 'Max'
    default:
      return clean[0].toUpperCase() + clean.slice(1)
  }
}

export function reasoningOptionsForModel(input: { providerType?: string; modelID?: string }): EffortOption[] {
  const provider = (input.providerType ?? '').trim().toLowerCase()
  const model = (input.modelID ?? '').trim().toLowerCase()
  let levels: readonly string[]
  if (provider === 'anthropic' || provider === 'claude-code' || /^claude-/.test(model)) {
    levels = ['low', 'medium', 'high', 'max']
  } else if (provider === 'openai' || /^(?:o[1-9]|gpt-5)/.test(model)) {
    levels = ['minimal', 'low', 'medium', 'high', 'xhigh']
  } else {
    levels = ['low', 'medium', 'high']
  }
  return levels.map(value => ({ value, label: reasoningEffortLabel(value) }))
}

export function normalizeReasoningEffortMap(raw: unknown): Record<string, string> {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {}
  const out: Record<string, string> = {}
  for (const [key, value] of Object.entries(raw as Record<string, unknown>)) {
    const model = key.trim()
    if (!model || typeof value !== 'string') continue
    const effort = value.trim()
    if (!effort || !REASONING_EFFORT_PATTERN.test(effort)) continue
    out[model] = effort
  }
  return out
}

export function effectiveEffortForModel(map: Record<string, string> | undefined, modelID: string): string {
  const cleanID = modelID.trim()
  if (!map || !cleanID) return ''
  const raw = map[cleanID]
  if (typeof raw !== 'string') return ''
  const trimmed = raw.trim()
  return REASONING_EFFORT_PATTERN.test(trimmed) ? trimmed : ''
}

export function isUnsupportedReasoningEffort(effort: string, options: readonly EffortOption[]): boolean {
  const clean = effort.trim()
  return Boolean(clean) && !options.some(opt => opt.value === clean)
}
