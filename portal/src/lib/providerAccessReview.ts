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

import type { HubAccessRequest, ProviderDTO, ProviderLabelSelector } from '@/stores/providers'

export interface ClaimOption {
  group: string
  resource: string
  verbs: string[]
  selector?: ProviderLabelSelector
}

export interface CompositionOption {
  provider: string
  group: string
  resource: string
  verbs: string[]
  selector?: ProviderLabelSelector
}

export const claimKey = (c: ClaimOption): string => `${c.group}/${c.resource}`
export const hubKey = (h: HubAccessRequest): string => `${h.capability}/${h.scope}`
export const compositionKey = (c: CompositionOption): string => `${c.provider}|${c.group}/${c.resource}`

export function claimsOf(p: ProviderDTO | null): ClaimOption[] {
  const out: ClaimOption[] = []
  for (const requirement of p?.requires ?? []) {
    if (requirement.provider) continue
    for (const resource of requirement.resources ?? []) {
      out.push({
        group: requirement.group ?? '',
        resource: resource.name,
        verbs: resource.verbs ?? [],
        selector: resource.selector,
      })
    }
  }
  return out
}

export function compositionsOf(p: ProviderDTO | null): CompositionOption[] {
  const out: CompositionOption[] = []
  for (const requirement of p?.requires ?? []) {
    if (!requirement.provider) continue
    for (const resource of requirement.resources ?? []) {
      out.push({
        provider: requirement.provider,
        group: requirement.group ?? '',
        resource: resource.name,
        verbs: resource.verbs ?? [],
        selector: resource.selector,
      })
    }
  }
  return out
}

export function accessLabel(resource: string, verbs: string[]): string {
  if (!verbs.length && resource.includes('/')) {
    return `Run ${resource.slice(resource.lastIndexOf('/') + 1)} on ${resource.slice(0, resource.lastIndexOf('/'))}`
  }
  if (!verbs.length) return `Access ${resource}`
  const labels: Record<string, string> = {
    get: 'Read',
    list: 'List',
    watch: 'Watch for changes',
    create: 'Create',
    update: 'Replace',
    patch: 'Edit',
    delete: 'Delete',
    deletecollection: 'Delete all',
  }
  return `${verbs.map((verb) => labels[verb] ?? verb).join(', ')}: ${resource}`
}

export function verbsLabel(c: { resource: string; verbs: string[] }): string {
  if (c.verbs.length) return c.verbs.join(', ')
  return c.resource.includes('/') ? 'the call itself' : 'none'
}

export function hubLabel(h: HubAccessRequest): string {
  switch (`${h.capability}/${h.scope}`) {
    case 'memberships.read/org':
      return "Read your organization's member list"
    case 'memberships.read/workspace':
      return "Read this workspace's member list"
    case 'memberships.invite/org':
      return h.allowInvite
        ? 'Add people to your organization as members (invite new users by email)'
        : 'Add existing users to your organization as members'
    case 'app-auth.users.resolve/workspace':
      return 'Find existing user accounts in this workspace'
    case 'app-access.grants.manage/workspace':
      return 'Manage app access grants in this workspace'
    default:
      return `${h.capability} (${h.scope === 'org' ? 'organization' : 'workspace'})`
  }
}

export function hubAdminHint(h: HubAccessRequest): string {
  return h.scope === 'org'
    ? 'You can enable this Provider, but existing access choices stay unchanged. Only an organization admin can change this request.'
    : 'You can enable this Provider, but existing access choices stay unchanged. A workspace or organization admin can change this request.'
}
