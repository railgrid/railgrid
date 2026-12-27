import type { ConfigOption } from './types'

const MODEL_OR_EFFORT_IDS = new Set([
  'model',
  'effort',
  'reasoning_effort',
  'thinking_level',
])

export function isModelOrEffortOption(opt: Pick<ConfigOption, 'id' | 'category'>): boolean {
  const id = opt.id.trim().toLowerCase()
  const cat = (opt.category ?? '').trim().toLowerCase()
  if (cat === 'model' || cat === 'thought_level') return true
  return MODEL_OR_EFFORT_IDS.has(id)
}

/**
 * Returns true when an ACP configOption represents execution mode or the option
 * bound to /plan, which are controlled via the inline /plan command chip rather
 * than a composer toolbar widget.
 */
export function isModeOrPlanOption(opt: Pick<ConfigOption, 'id' | 'category'>, planOptionID?: string): boolean {
  if (planOptionID && opt.id === planOptionID) return true
  const id = opt.id.trim().toLowerCase()
  const cat = (opt.category ?? '').trim().toLowerCase()
  return cat === 'mode' || id === 'mode'
}

/**
 * Explicit Railgrid opt-in allowlist of ACP configOption IDs (lowercase) allowed
 * to render as dynamic composer toolbar controls. Unlisted harness options such
 * as `fast-mode`, `fast`, and `agent` are hidden from the toolbar by default.
 */
export const OPT_IN_ACP_TOOLBAR_OPTION_IDS: ReadonlySet<string> = new Set<string>()

/**
 * Returns only explicitly opted-in ACP configOptions eligible for rendering in
 * the composer toolbar (never model/effort or mode/plan-bound options).
 */
export function toolbarConfigOptions(
  options: readonly ConfigOption[] | undefined,
  planOptionID?: string,
  optInIDs: ReadonlySet<string> = OPT_IN_ACP_TOOLBAR_OPTION_IDS,
): ConfigOption[] {
  if (!options?.length || !optInIDs.size) return []
  return options.filter(opt => (
    !isModelOrEffortOption(opt)
    && !isModeOrPlanOption(opt, planOptionID)
    && optInIDs.has(opt.id.trim().toLowerCase())
  ))
}

/**
 * Returns non-model, non-thought-level ACP configOptions in advertised order
 * for generic composer rendering.
 */
export function composerConfigOptions(options: readonly ConfigOption[] | undefined): ConfigOption[] {
  if (!options?.length) return []
  return options.filter(opt => !isModelOrEffortOption(opt))
}

export interface PlanConfigBinding {
  readonly option: ConfigOption
  readonly planValue: string
}

/**
 * Finds the ACP configOption advertising a "plan" value (case-insensitive),
 * preferring category === "mode" and then any other advertised option (such as
 * Codex's collaboration_mode).
 */
export function findPlanConfigOption(options: readonly ConfigOption[] | undefined): PlanConfigBinding | undefined {
  const candidates = composerConfigOptions(options)
  let fallback: PlanConfigBinding | undefined
  for (const option of candidates) {
    const match = option.options?.find(entry => entry.value.trim().toLowerCase() === 'plan')
    if (!match) continue
    const binding: PlanConfigBinding = { option, planValue: match.value }
    if ((option.category ?? '').trim().toLowerCase() === 'mode' || option.id.trim().toLowerCase() === 'mode') {
      return binding
    }
    if (!fallback) fallback = binding
  }
  return fallback
}

/**
 * Normalizes a persisted Session.Settings.configOptions record into a string map.
 */
export function savedConfigOptionsFromSettings(
  settings: Record<string, unknown> | undefined,
): Record<string, string> {
  const raw = settings?.configOptions
  const out: Record<string, string> = {}
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
    for (const [key, value] of Object.entries(raw)) {
      const k = key.trim()
      if (!k || typeof value !== 'string') continue
      const v = value.trim()
      if (!v) continue
      out[k] = v
    }
  }
  return out
}

/**
 * Merges live session configOptions (preferred) or pre-turn preview options
 * with valid saved session settings overrides.
 */
export function effectiveConfigOptions(
  liveOptions: readonly ConfigOption[] | undefined,
  previewOptions: readonly ConfigOption[] | undefined,
  savedSettings: Readonly<Record<string, string>> | undefined,
): ConfigOption[] {
  if (liveOptions?.length) {
    return composerConfigOptions(liveOptions)
  }
  const base = composerConfigOptions(previewOptions)
  if (!savedSettings || !Object.keys(savedSettings).length) return base
  return base.map(opt => {
    const saved = savedSettings[opt.id]?.trim()
    if (!saved) return opt
    if (opt.options?.length && !opt.options.some(entry => entry.value === saved)) {
      return opt
    }
    if (opt.currentValue === saved) return opt
    return { ...opt, currentValue: saved }
  })
}

export interface PlanToggleResult {
  readonly configId: string
  readonly value: string
  readonly nextPriorValues: Record<string, string>
}

/**
 * Computes the next configOption update to enter or exit "plan" mode via the
 * bound ACP configOption, remembering and restoring its prior value.
 */
export function togglePlanConfigOption(
  options: readonly ConfigOption[] | undefined,
  targetEnabled: boolean,
  priorValues: Readonly<Record<string, string>>,
): PlanToggleResult | undefined {
  const binding = findPlanConfigOption(options)
  if (!binding) return undefined
  const { option, planValue } = binding
  const nextPriorValues: Record<string, string> = { ...priorValues }
  if (targetEnabled) {
    if (option.currentValue && option.currentValue.toLowerCase() !== 'plan') {
      nextPriorValues[option.id] = option.currentValue
    }
    return { configId: option.id, value: planValue, nextPriorValues }
  }
  const savedPrior = priorValues[option.id]?.trim()
  const validPrior = savedPrior
    && savedPrior.toLowerCase() !== 'plan'
    && (!option.options?.length || option.options.some(entry => entry.value === savedPrior))
    ? savedPrior
    : undefined
  const fallback = option.options?.find(entry => entry.value.trim().toLowerCase() !== 'plan')?.value
  const restore = validPrior ?? fallback
  if (!restore) return undefined
  delete nextPriorValues[option.id]
  return { configId: option.id, value: restore, nextPriorValues }
}
