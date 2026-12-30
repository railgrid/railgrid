import { planModelCreations, type PlannedModelCreation } from './model-picker'
import type { Model, ProviderType } from './types'

export interface ModelBatchDeps {
  createModel: (name: string, provider: string, id: string, settings: { default?: boolean }) => Promise<{ name: string }>
  unsetDefault: (name: string) => Promise<void>
  onModelCreated?: (providerType: ProviderType) => void
}

export interface ModelBatchParams {
  providerName: string
  providerType: ProviderType
  selectedIDs: readonly string[]
  existingModels: readonly Model[]
  createdModelNames: readonly string[]
  makeDefault: boolean
  defaultID?: string
  createdDefault: boolean
  onItemCreated: (plan: PlannedModelCreation, createdName: string) => void
}

export interface ModelBatchResult {
  savedNames: string[]
  unsetDefaultError: unknown | null
}

/**
 * runModelCreationBatch creates staged models sequentially with collision-free
 * names, invokes onItemCreated immediately after each success so partial-batch
 * retries never duplicate work, and clears any previous workspace default.
 */
export async function runModelCreationBatch(
  deps: ModelBatchDeps,
  params: ModelBatchParams,
): Promise<ModelBatchResult> {
  const existingNames = [...params.existingModels.map(m => m.name), ...params.createdModelNames]
  const plans = planModelCreations(params.selectedIDs, existingNames, {
    makeDefault: params.makeDefault && !params.createdDefault,
    defaultID: params.defaultID,
  })
  const saved = [...params.createdModelNames]
  let defaultSet = params.createdDefault

  for (const plan of plans) {
    const created = await deps.createModel(plan.name, params.providerName, plan.id, {
      default: plan.isDefault,
    })
    deps.onModelCreated?.(params.providerType)
    saved.push(created.name)
    if (plan.isDefault) defaultSet = true
    params.onItemCreated(plan, created.name)
  }

  let unsetDefaultError: unknown | null = null
  if (defaultSet) {
    const others = params.existingModels.filter(m => m.markedDefault && !saved.includes(m.name))
    if (others.length) {
      try {
        for (const other of others) await deps.unsetDefault(other.name)
      } catch (e) {
        unsetDefaultError = e
      }
    }
  }

  return { savedNames: saved, unsetDefaultError }
}
