/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

import { ref } from 'vue'
import type {
  AcceptedClaim,
  AcceptedComposition,
  AcceptedHubAccess,
  ProviderDTO,
  ProviderSetupReview,
} from '@/stores/providers'

export function setupReviewFor(provider: ProviderDTO): ProviderSetupReview {
  return {
    exportPath: provider.export?.path ?? '',
    exportName: provider.export?.name ?? '',
    requires: provider.requires,
    hubAccess: provider.hub?.access,
  }
}

export function acceptedPlanFor(review: ProviderSetupReview): {
  claims: AcceptedClaim[]
  compositions: AcceptedComposition[]
  hubAccess: AcceptedHubAccess[]
} {
  const claims: AcceptedClaim[] = []
  const compositions: AcceptedComposition[] = []
  for (const requirement of review.requires ?? []) {
    for (const resource of requirement.resources ?? []) {
      const claim = { group: requirement.group ?? '', resource: resource.name }
      if (requirement.provider) compositions.push({ ...claim, provider: requirement.provider })
      else claims.push(claim)
    }
  }
  const hubAccess = (review.hubAccess ?? []).filter((access) => access.scope === 'workspace')
  return { claims, compositions, hubAccess }
}

export interface UseProviderSetupRunOptions {
  isDataCurrent: () => boolean
  isEnabled: (name: string) => boolean
  isUsable: (name: string) => boolean
  workspaceProvider: (name: string) => ProviderDTO | undefined
  hasMissingDependencies: (provider: ProviderDTO) => boolean
  enable: (
    provider: ProviderDTO,
    claims: AcceptedClaim[],
    hubAccess: AcceptedHubAccess[],
    compositions: AcceptedComposition[],
    review: ProviderSetupReview,
  ) => Promise<unknown>
  onFailure?: () => Promise<unknown> | void
}

/**
 * Shared ordered, fenced, dependency-aware enabling loop used by both
 * WelcomeWizard and the Add-ons multi-provider Add dialog.
 */
export function useProviderSetupRun(options: UseProviderSetupRunOptions) {
  const pending = ref(false)
  const progress = ref('')
  const error = ref('')
  const succeededNames = ref<string[]>([])
  const failedName = ref<string | null>(null)
  let activeRun: symbol | null = null

  function reset(): void {
    activeRun = null
    pending.value = false
    progress.value = ''
    error.value = ''
    succeededNames.value = []
    failedName.value = null
  }

  function cancel(): void {
    activeRun = null
    pending.value = false
    progress.value = ''
  }

  async function run(
    missingProviders: ProviderDTO[],
    runOptions: { actionVerb?: string; preserveSucceeded?: boolean } = {},
  ): Promise<{ ok: boolean; stage: string; cancelled?: boolean }> {
    if (pending.value || !missingProviders.length) {
      return { ok: false, stage: 'idle' }
    }
    const verb = runOptions.actionVerb ?? 'Adding'
    const reviewed = missingProviders.map((provider) => ({
      name: provider.name,
      review: setupReviewFor(provider),
    }))
    const operation = Symbol()
    activeRun = operation
    pending.value = true
    error.value = ''
    failedName.value = null
    if (!runOptions.preserveSucceeded) {
      succeededNames.value = []
    }

    let stage = 'stale'
    let currentName: string | null = null

    try {
      for (const { name, review } of reviewed) {
        if (activeRun !== operation) return { ok: false, stage, cancelled: true }
        currentName = name
        stage = 'stale'
        if (!options.isDataCurrent()) {
          throw new Error('Refresh status and try again.')
        }
        if (options.isEnabled(name)) {
          if (!succeededNames.value.includes(name)) {
            succeededNames.value = [...succeededNames.value, name]
          }
          continue
        }
        const provider = options.workspaceProvider(name)
        stage = 'access_changed'
        if (!provider || JSON.stringify(setupReviewFor(provider)) !== JSON.stringify(review)) {
          throw new Error('Requested access changed. Review the updated permissions and try again.')
        }
        stage = 'unavailable'
        if (!provider.ready || options.hasMissingDependencies(provider)) {
          throw new Error(`${provider.displayName} or a required add-on is still unavailable. Refresh status and try again.`)
        }
        progress.value = `${verb} ${provider.displayName}…`
        const { claims, compositions, hubAccess } = acceptedPlanFor(review)
        stage = 'enable'
        await options.enable(provider, claims, hubAccess, compositions, review)
        if (activeRun !== operation) return { ok: false, stage, cancelled: true }
        stage = 'not_ready'
        if (!options.isDataCurrent() || !options.isUsable(name)) {
          throw new Error(`${provider.displayName} is still becoming available. Refresh status to continue.`)
        }
        if (!succeededNames.value.includes(name)) {
          succeededNames.value = [...succeededNames.value, name]
        }
      }
      return { ok: true, stage: 'done' }
    } catch (err) {
      if (activeRun !== operation) return { ok: false, stage, cancelled: true }
      failedName.value = currentName
      error.value = err instanceof Error ? err.message : String(err)
      await options.onFailure?.()
      return { ok: false, stage }
    } finally {
      if (activeRun === operation) {
        pending.value = false
        progress.value = ''
      }
    }
  }

  return {
    pending,
    progress,
    error,
    succeededNames,
    failedName,
    run,
    cancel,
    reset,
  }
}
