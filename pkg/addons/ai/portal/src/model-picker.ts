import type { AIProviderBrand } from '@portal/agentkit/modelBrand'
import { DEFAULT_BASE_URL } from './api'
import type { ProviderPreset } from './conn-defs'
import { modelName, uniqueName } from './reasoning'
import type { ProviderType } from './types'

const PRESET_BRANDS: Record<string, AIProviderBrand> = {
  openai: 'openai',
  codex: 'openai',
  anthropic: 'anthropic',
  'claude-code': 'anthropic',
  google: 'google',
  antigravity: 'google',
  openrouter: 'openrouter',
}

/** brandForPreset maps a provider preset ID to Railgrid's canonical brand icon key. */
export function brandForPreset(presetID: string): AIProviderBrand | null {
  return PRESET_BRANDS[presetID] ?? null
}

const RECOMMENDED_PREFERENCES: Partial<Record<ProviderType, readonly string[]>> = {
  openai: ['gpt-6-luna', 'gpt-6-astra', 'gpt-5.4', 'gpt-5.4-mini', 'gpt-5', 'gpt-5-mini', 'o4-mini', 'gpt-4.1', 'gpt-4o'],
  anthropic: ['claude-sonnet-4-5', 'claude-opus-4-1', 'claude-haiku-4-5', 'claude-3-7-sonnet-latest', 'claude-3-5-sonnet-latest'],
  google: ['gemini-4-hydrogen', 'gemini-4-carbon', 'gemini-3.5-flash', 'gemini-3.1-pro-preview', 'gemini-2.5-pro', 'gemini-2.5-flash'],
  'openai-compatible': ['anthropic/claude-sonnet-4-5', 'openai/gpt-6-luna', 'openai/gpt-5', 'google/gemini-2.5-pro'],
}

/** defaultEndpointForPreset returns the resolved API base URL shown for a preset. */
export function defaultEndpointForPreset(preset: ProviderPreset): string {
  return preset.baseURL || DEFAULT_BASE_URL[preset.type] || ''
}

function uniqueCatalog(catalog: readonly string[]): string[] {
  const out: string[] = []
  const seen = new Set<string>()
  for (const raw of catalog) {
    const id = raw.trim()
    if (!id || seen.has(id)) continue
    seen.add(id)
    out.push(id)
  }
  return out
}

/**
 * recommendedModelsFor returns up to three curated model IDs from catalog for
 * providerType, preserving curated priority order without inventing IDs.
 */
export function recommendedModelsFor(providerType: ProviderType | undefined, catalog: readonly string[]): string[] {
  if (!providerType || !catalog.length) return []
  const prefs = RECOMMENDED_PREFERENCES[providerType] ?? []
  const available = new Set(uniqueCatalog(catalog))
  return prefs.filter(id => available.has(id)).slice(0, 3)
}

export interface FilteredModelCatalog {
  recommended: string[]
  others: string[]
  customID: string | null
}

/**
 * filterModelCatalog splits catalog into recommended and remaining matches for
 * query, plus customID when a non-empty query is not already listed.
 */
export function filterModelCatalog(
  catalog: readonly string[],
  query: string,
  recommended: readonly string[],
): FilteredModelCatalog {
  const unique = uniqueCatalog(catalog)
  const uniqueSet = new Set(unique)
  const trimmed = query.trim()
  const lower = trimmed.toLowerCase()
  const matches = (id: string) => !lower || id.toLowerCase().includes(lower)
  const recUnique = uniqueCatalog(recommended)
  const recSet = new Set(recUnique)
  const filteredRecommended = recUnique.filter(id => uniqueSet.has(id) && matches(id))
  const others = unique.filter(id => !recSet.has(id) && matches(id))
  const exactExists = Boolean(trimmed) && unique.some(id => id.toLowerCase() === lower)
  return {
    recommended: filteredRecommended,
    others,
    customID: trimmed && !exactExists ? trimmed : null,
  }
}

export interface PlannedModelCreation {
  id: string
  name: string
  isDefault: boolean
}

export interface PlanModelOptions {
  makeDefault: boolean
  defaultID?: string
  customSingleName?: string
}

/**
 * planModelCreations deduplicates selectedIDs, assigns collision-free resource
 * names sequentially, and marks the chosen workspace default.
 */
export function planModelCreations(
  selectedIDs: readonly string[],
  existingNames: readonly string[],
  options: PlanModelOptions,
): PlannedModelCreation[] {
  const uniqueIDs: string[] = []
  const seen = new Set<string>()
  for (const raw of selectedIDs) {
    const id = raw.trim()
    if (!id || seen.has(id)) continue
    seen.add(id)
    uniqueIDs.push(id)
  }
  if (!uniqueIDs.length) return []

  const taken = new Set(existingNames)
  const chosenDefaultID = options.makeDefault
    ? (options.defaultID && uniqueIDs.includes(options.defaultID) ? options.defaultID : uniqueIDs[0])
    : null
  const customSingle = uniqueIDs.length === 1 ? options.customSingleName?.trim() : ''

  return uniqueIDs.map(id => {
    const base = customSingle || modelName(id)
    const name = customSingle ? base : uniqueName(base, taken)
    taken.add(name)
    return {
      id,
      name,
      isDefault: chosenDefaultID === id,
    }
  })
}
