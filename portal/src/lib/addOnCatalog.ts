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

import { planFor } from '@/lib/onboardingPlan'
import type { ProviderDTO } from '@/stores/providers'

export type AddOnPrimaryAction = 'open' | 'review' | 'add' | 'none'

export interface AddOnCardPresentation {
  group: 'workspace' | 'available'
  badge: 'Included' | null
  stateLine: string | null
  stateTone: 'muted' | 'warning'
  primaryAction: AddOnPrimaryAction
  primaryDisabled: boolean
  alsoAdds: string[]
  blockedReason: string | null
}

export function canAddInWorkspace(orgRole?: string, workspaceRole?: string): boolean {
  return workspaceRole === 'admin' || orgRole === 'admin'
}

export function isDemoHidden(
  provider: Pick<ProviderDTO, 'category'>,
  isPlatformAdmin: boolean,
  isEnabled: boolean,
): boolean {
  return provider.category === 'Demo' && !isPlatformAdmin && !isEnabled
}

export function isInWorkspace(
  provider: Pick<ProviderDTO, 'serving'>,
  isEnabled: boolean,
): boolean {
  return isEnabled || Boolean(provider.serving?.ui?.builtinRoute)
}

export function formatAlsoAdds(names: string[]): string {
  if (names.length === 0) return ''
  if (names.length === 1) return `Also adds ${names[0]}`
  if (names.length === 2) return `Also adds ${names[0]} and ${names[1]}`
  return `Also adds ${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`
}

export function addOnPlanFor(
  targetName: string,
  byName: (name: string) => ProviderDTO | undefined | null,
  isEnabled: (name: string) => boolean,
): {
  plan: ProviderDTO[]
  dependencies: ProviderDTO[]
  blockedReason: string | null
} {
  const raw = planFor(targetName, byName)
  const missing: ProviderDTO[] = []
  let blockedReason: string | null = null

  for (const item of raw) {
    if (isEnabled(item.name)) continue
    const provider = item.provider
    if (!provider) {
      if (!blockedReason) blockedReason = `${item.name} is unavailable right now.`
      continue
    }
    missing.push(provider)
    if (!blockedReason) {
      if (!provider.ready) {
        blockedReason = `${provider.displayName} is unavailable right now.`
      } else if (!provider.export?.name || !provider.export.path) {
        blockedReason = `${provider.displayName} cannot be added in this workspace.`
      }
    }
  }

  return {
    plan: missing,
    dependencies: missing.filter((p) => p.name !== targetName),
    blockedReason,
  }
}

export function addOnCardPresentation(
  provider: ProviderDTO,
  ctx: {
    isEnabled: boolean
    isDisabling: boolean
    deletionBlocked: boolean
    bindingUnavailable: boolean
    needsReview: boolean
    canOpen: boolean
    canAdd: boolean
    byName: (name: string) => ProviderDTO | undefined | null
    isProviderEnabled: (name: string) => boolean
  },
): AddOnCardPresentation {
  const builtin = Boolean(provider.serving?.ui?.builtinRoute)
  const inWorkspace = ctx.isEnabled || builtin
  const group: 'workspace' | 'available' = inWorkspace ? 'workspace' : 'available'

  if (ctx.isDisabling) {
    return {
      group,
      badge: null,
      stateLine: ctx.deletionBlocked ? 'Still cleaning up' : 'Removing…',
      stateTone: 'warning',
      primaryAction: 'none',
      primaryDisabled: true,
      alsoAdds: [],
      blockedReason: null,
    }
  }

  const effectiveProvider = ctx.isEnabled ? (ctx.byName(provider.name) ?? provider) : provider
  if (ctx.bindingUnavailable || !effectiveProvider.ready) {
    return {
      group,
      badge: builtin ? 'Included' : null,
      stateLine: 'Unavailable right now',
      stateTone: 'warning',
      primaryAction: inWorkspace ? 'open' : (ctx.canAdd ? 'add' : 'none'),
      primaryDisabled: true,
      alsoAdds: [],
      blockedReason: `${provider.displayName} is unavailable right now.`,
    }
  }

  if (inWorkspace) {
    if (ctx.needsReview) {
      return {
        group,
        badge: builtin ? 'Included' : null,
        stateLine: 'Needs review',
        stateTone: 'warning',
        primaryAction: 'review',
        primaryDisabled: false,
        alsoAdds: [],
        blockedReason: null,
      }
    }
    return {
      group,
      badge: builtin ? 'Included' : null,
      stateLine: null,
      stateTone: 'muted',
      primaryAction: ctx.canOpen ? 'open' : 'none',
      primaryDisabled: false,
      alsoAdds: [],
      blockedReason: null,
    }
  }

  const { dependencies, blockedReason } = addOnPlanFor(
    provider.name,
    ctx.byName,
    ctx.isProviderEnabled,
  )
  const depLabels = dependencies.map((d) => d.displayName)
  if (!ctx.canAdd) {
    return {
      group,
      badge: null,
      stateLine: 'Only workspace admins can add this',
      stateTone: 'muted',
      primaryAction: 'none',
      primaryDisabled: true,
      alsoAdds: depLabels,
      blockedReason,
    }
  }
  if (blockedReason) {
    return {
      group,
      badge: null,
      stateLine: 'Unavailable right now',
      stateTone: 'warning',
      primaryAction: 'add',
      primaryDisabled: true,
      alsoAdds: depLabels,
      blockedReason,
    }
  }

  return {
    group,
    badge: null,
    stateLine: depLabels.length ? formatAlsoAdds(depLabels) : null,
    stateTone: 'muted',
    primaryAction: 'add',
    primaryDisabled: !provider.export?.name,
    alsoAdds: depLabels,
    blockedReason: null,
  }
}
