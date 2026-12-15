// Reasoning effort, as v1's App Studio model settings offered it
// (ReasoningEffortControl.vue, reasoning.ts). The API takes any lowercase
// word; what a model accepts is the model's, and there is no catalog here to
// ask, so the levels the providers name are offered and a saved value outside
// them is kept and shown as it is.

export const REASONING_EFFORTS = ['minimal', 'low', 'medium', 'high', 'xhigh'] as const

export function reasoningEffortLabel(effort: string | undefined): string {
  if (!effort) return 'Provider default'
  if (effort === 'xhigh') return 'Extra high'
  return effort[0].toUpperCase() + effort.slice(1)
}

export function reasoningEffortOptions(current: string | undefined, supported?: readonly string[]): Array<{ value: string; label: string }> {
  const levels = supported && supported.length ? supported : REASONING_EFFORTS
  const options = [{ value: '', label: 'Automatic (provider default)' }, ...levels.map(effort => ({ value: effort, label: reasoningEffortLabel(effort) }))]
  if (current && !levels.includes(current)) options.push({ value: current, label: `${current} (saved value)` })
  return options
}

export const WIRE_OPTIONS = [
  { value: '', label: 'The provider type’s default' },
  { value: 'chat', label: 'Chat Completions' },
  { value: 'responses', label: 'Responses (OpenAI)' },
  { value: 'messages', label: 'Messages (Anthropic)' },
]

export function defaultWireLabel(type: string | undefined): string {
  if (type === 'openai') return 'Responses'
  if (type === 'anthropic') return 'Messages'
  if (type === 'claude-code' || type === 'codex' || type === 'antigravity') return 'not called'
  return 'Chat Completions'
}

// modelName is the object name a new Model gets from its model id: a DNS
// subdomain, the id lowercased with anything else a dash.
export function modelName(id: string): string {
  return id.toLowerCase().replace(/[^a-z0-9.-]+/g, '-').replace(/^[-.]+|[-.]+$/g, '').slice(0, 253).replace(/[-.]+$/g, '') || 'model'
}

// uniqueName is base, or base-2, base-3… when it is taken.
export function uniqueName(base: string, taken: Iterable<string>): string {
  const names = new Set(taken)
  if (!names.has(base)) return base
  for (let i = 2; ; i++) {
    const candidate = `${base.slice(0, 250 - String(i).length)}-${i}`
    if (!names.has(candidate)) return candidate
  }
}
