// Metering is a platform service: the SystemWorkspace "metering", with its
// own API in its own workspace. Platform managers reach that API as kcp
// serves it, through the management service's passthrough:
//
//   /services/management/services/metering/proxy/apis/metering.contrib.kcp.io/v1alpha1/<resource>[/<name>]
//
// Four cluster-scoped resources matter here, keyed by organization UUID where
// they belong to one:
//
//   accounts      the billing unit of an organization
//   plans         named sets of per-meter limits
//   entitlements  an account's plan and its overrides; status carries the
//                 limits in force, the usage against them and the provider's
//                 subscription
//   meteringconfigs  which resource is counted into which meter at admission
//
// This module is the one place that knows those paths and object shapes. The
// pages get plain rows.

import { serviceProxyURL } from './managementApi'

export const METERING_SERVICE = 'metering'
const METERING_API = '/apis/metering.contrib.kcp.io/v1alpha1'
// Marks a Plan as kept for the organizations on it, but not for new ones.
const PLAN_ARCHIVED_ANNOTATION = 'metering.railgrid.ai/archived'

export type MeteringResource = 'accounts' | 'plans' | 'entitlements' | 'meteringconfigs'

// One per-meter limit: metering's PlanLimit, with every field a string so a
// form can hold it.
export interface MeteringLimit {
  meter: string
  shape: string
  enforce: string
  max: string
}

export interface MeteringObject {
  metadata?: {
    name?: string
    generation?: number
    creationTimestamp?: string
    annotations?: Record<string, string>
  }
  spec?: Record<string, unknown>
  status?: Record<string, unknown>
}

export interface MeteringPlanRow {
  name: string
  displayName: string
  limits: MeteringLimit[]
  archived: boolean
  // The plan names a price, so the deployment can sell it.
  sellable: boolean
  // The payment provider's recurring price, '' when the plan is not sold.
  priceID: string
  // How many organizations' entitlements name the plan.
  organizations: number
}

export type MeteringState = 'Over hard limit' | 'Over soft limit' | 'Within limits' | 'Applying' | 'No entitlement'

export interface MeteringOrganizationRow {
  // The organization's UUID: the name of its Account and its Entitlement.
  name: string
  displayName: string
  // False while the hub has not placed the organization on a plan yet.
  hasEntitlement: boolean
  plan: string
  planDisplayName: string
  overrides: MeteringLimit[]
  // The limits in force, as metering last resolved them.
  limits: MeteringLimit[]
  usage: Record<string, string>
  window: { start?: string; end?: string } | null
  state: MeteringState
  // The provider's subscription status, '' without one.
  subscription: string
  // Member workspaces pooled under the account; null when not reported.
  members: number | null
}

// ===== paths =====

// meteringURL addresses a collection of metering's API, or one object in it.
// Object names are Kubernetes names, which need no escaping; the passthrough
// refuses a path that carries any.
export function meteringURL(resource: MeteringResource, name = ''): string {
  return serviceProxyURL(METERING_SERVICE, `${METERING_API}/${resource}${name ? `/${encodeURIComponent(name)}` : ''}`)
}

// ===== requests =====

function limitManifest(limit: MeteringLimit): Record<string, string> {
  return { meter: limit.meter, shape: limit.shape, enforce: limit.enforce, ...(limit.max !== '' ? { max: limit.max } : {}) }
}

// entitlementPatchRequest changes an Entitlement's plan and replaces its
// overrides. A merge patch replaces a list whole; null removes it.
export function entitlementPatchRequest(plan: string, overrides: MeteringLimit[]): RequestInit {
  return {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/merge-patch+json' },
    body: JSON.stringify({ spec: { plan, overrides: overrides.length ? overrides.map(limitManifest) : null } }),
  }
}

// ===== objects → rows =====

function text(value: unknown): string {
  return typeof value === 'string' ? value : typeof value === 'number' ? String(value) : ''
}

export function toLimits(value: unknown): MeteringLimit[] {
  if (!Array.isArray(value)) return []
  return value
    .filter((limit): limit is Record<string, unknown> => !!limit && typeof limit === 'object')
    .map(limit => ({
      meter: text(limit.meter),
      // Metering reads a limit without a shape as Consumption.
      shape: text(limit.shape) || 'Consumption',
      enforce: text(limit.enforce) || 'Hard',
      max: text(limit.max),
    }))
}

// effectiveLimits is a plan's limits with an entitlement's overrides applied:
// what metering resolves once it has seen both.
export function effectiveLimits(planLimits: MeteringLimit[], overrides: MeteringLimit[]): MeteringLimit[] {
  const limits = new Map(planLimits.map(limit => [limit.meter, limit]))
  for (const limit of overrides) limits.set(limit.meter, limit)
  return [...limits.values()]
}

// limitsError is why a list of limits cannot be saved, or null.
export function limitsError(limits: MeteringLimit[]): string | null {
  const seen = new Set<string>()
  for (const limit of limits) {
    if (!/^[a-z0-9][a-z0-9_.-]*$/.test(limit.meter)) return 'Use lowercase meter names, with numbers, underscores, dots, or hyphens.'
    if (seen.has(limit.meter)) return `The meter “${limit.meter}” is listed twice. Keep one limit per meter.`
    seen.add(limit.meter)
    if ((limit.enforce !== 'Meter' || limit.max !== '') && !/^(?:\d+(?:\.\d*)?|\.\d+)$/.test(limit.max)) return `Enter a non-negative decimal maximum for ${limit.meter}.`
  }
  return null
}

export function sameLimits(a: MeteringLimit[], b: MeteringLimit[]): boolean {
  return a.length === b.length && a.every((limit, index) => {
    const other = b[index]
    return limit.meter === other.meter && limit.shape === other.shape && limit.enforce === other.enforce && limit.max === other.max
  })
}

export function planRows(plans: readonly MeteringObject[], entitlements: readonly MeteringObject[]): MeteringPlanRow[] {
  const organizations = new Map<string, number>()
  for (const entitlement of entitlements) {
    const plan = text(entitlement.spec?.plan)
    if (plan) organizations.set(plan, (organizations.get(plan) ?? 0) + 1)
  }
  return plans.map(plan => {
    const name = plan.metadata?.name ?? ''
    const subscription = plan.spec?.subscription as { priceID?: unknown } | undefined
    return {
      name,
      displayName: text(plan.spec?.displayName) || name,
      limits: toLimits(plan.spec?.limits),
      archived: plan.metadata?.annotations?.[PLAN_ARCHIVED_ANNOTATION] === 'true',
      sellable: !!text(subscription?.priceID),
      priceID: text(subscription?.priceID),
      organizations: organizations.get(name) ?? 0,
    }
  }).sort((a, b) => a.name.localeCompare(b.name))
}

// What the portal knows about a meter beyond its ID.
export interface MeterInfo { id: string; label: string; unit: string; description: string }

// One limit of a plan, spelled out: what is counted, how much of it the plan
// allows, and what happens when an organization gets there.
export interface MeteringPlanLimitRow {
  meter: string
  label: string
  // What the meter counts; '' for a meter the portal does not know.
  description: string
  // The maximum with its unit, or that there is none.
  allowance: string
  enforce: string
  // The resources counted into the meter at admission, as resource.group;
  // empty when none is, or when that is not known.
  resources: string[]
  // What reaching the maximum does to the organization.
  effect: string
  // How usage is read against the maximum.
  counting: string
}

const limitCounting: Record<string, string> = {
  Level: 'The current value',
  Consumption: 'Accumulated over time',
}

// limitEffect is what reaching a limit does. Metering denies a create only
// for a resource a MeteringConfig counts into the meter; a hard limit on any
// other meter marks the organization and denies nothing.
function limitEffect(enforce: string, resources: string[] | null): string {
  if (enforce === 'Soft') return 'The organization is marked over its soft limit. Nothing is denied.'
  if (enforce === 'Meter') return 'Usage is recorded. Nothing is denied.'
  if (enforce !== 'Hard') return enforce
  if (resources === null) return 'Creating a counted resource over the limit is denied.'
  return resources.length
    ? 'Creating one more is denied.'
    : 'The organization is marked over its hard limit. Nothing is denied: no resource is counted into this meter when it is created.'
}

// meterResources maps each meter to the resources MeteringConfigs count into
// it, as resource.group.
export function meterResources(configs: readonly MeteringObject[]): Map<string, string[]> {
  const out = new Map<string, string[]>()
  for (const config of configs) {
    const target = config.spec?.target as { group?: unknown; resource?: unknown } | undefined
    const resource = text(target?.resource)
    if (!resource) continue
    const name = [resource, text(target?.group)].filter(Boolean).join('.')
    const meters = Array.isArray(config.spec?.meters) ? config.spec.meters as Array<{ name?: unknown }> : []
    for (const meter of meters) {
      const id = text(meter?.name)
      if (!id) continue
      const names = out.get(id) ?? []
      if (!names.includes(name)) names.push(name)
      out.set(id, names.sort())
    }
  }
  return out
}

function grouped(value: string): string {
  if (!/^\d+$/.test(value)) return value
  const n = Number(value)
  return Number.isSafeInteger(n) ? new Intl.NumberFormat('en-US').format(n) : value
}

// planLimitRows spells out a plan's limits, the meters the portal knows first
// and in its own order, the rest by ID. resources is meterResources of the
// deployment's MeteringConfigs, or null while those are not known.
export function planLimitRows(
  limits: readonly MeteringLimit[],
  meters: readonly MeterInfo[],
  resources: ReadonlyMap<string, string[]> | null,
): MeteringPlanLimitRow[] {
  const rank = (meter: string) => {
    const index = meters.findIndex(known => known.id === meter)
    return index < 0 ? meters.length : index
  }
  return [...limits]
    .sort((a, b) => rank(a.meter) - rank(b.meter) || a.meter.localeCompare(b.meter))
    .map(limit => {
      const known = meters.find(meter => meter.id === limit.meter)
      return {
        meter: limit.meter,
        label: known?.label || limit.meter,
        description: known?.description ?? '',
        allowance: limit.max === '' ? 'No maximum' : [grouped(limit.max), known?.unit].filter(Boolean).join(' '),
        enforce: limit.enforce,
        resources: resources?.get(limit.meter) ?? [],
        effect: limitEffect(limit.enforce, resources ? resources.get(limit.meter) ?? [] : null),
        counting: limitCounting[limit.shape] ?? limit.shape,
      }
    })
}

// unlistedMeters are the meters the portal knows that a plan sets no limit
// for. That is all it establishes: what metering does with such a meter is not
// stated by the plan.
export function unlistedMeters(limits: readonly MeteringLimit[], meters: readonly MeterInfo[]): MeterInfo[] {
  return meters.filter(meter => !limits.some(limit => limit.meter === meter.id))
}

// planOptions are the plans an entitlement may be moved to: an archived plan
// only while the entitlement is already on it.
export function planOptions(plans: readonly MeteringPlanRow[], current: string): MeteringPlanRow[] {
  return plans.filter(plan => !plan.archived || plan.name === current)
}

function condition(entitlement: MeteringObject, type: string): boolean {
  const conditions = entitlement.status?.conditions
  return Array.isArray(conditions) && conditions.some(c => c?.type === type && c?.status === 'True')
}

// entitlementState reads what matters most about an entitlement: over a
// limit, or a spec metering has not resolved yet.
export function entitlementState(entitlement: MeteringObject | undefined): MeteringState {
  if (!entitlement) return 'No entitlement'
  if (condition(entitlement, 'OverHardLimit')) return 'Over hard limit'
  if (condition(entitlement, 'OverSoftLimit')) return 'Over soft limit'
  const generation = entitlement.metadata?.generation
  const observed = entitlement.status?.observedGeneration
  if (typeof generation === 'number' && (typeof observed !== 'number' || observed < generation)) return 'Applying'
  return 'Within limits'
}

function stringMap(value: unknown): Record<string, string> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {}
  return Object.fromEntries(Object.entries(value as Record<string, unknown>).map(([key, item]) => [key, text(item)]))
}

// organizationRows joins each organization's Account and Entitlement. An
// organization is named by the platform's own list when it is known there,
// then by its Account, then by its UUID.
export function organizationRows(
  accounts: readonly MeteringObject[],
  entitlements: readonly MeteringObject[],
  plans: readonly MeteringPlanRow[],
  organizationNames: ReadonlyMap<string, string>,
): MeteringOrganizationRow[] {
  const byName = new Map(entitlements.map(entitlement => [entitlement.metadata?.name ?? '', entitlement]))
  const accountsByName = new Map(accounts.map(account => [account.metadata?.name ?? '', account]))
  const planNames = new Map(plans.map(plan => [plan.name, plan.displayName]))
  const names = [...new Set([...accountsByName.keys(), ...byName.keys()])].filter(Boolean)
  return names.map(name => {
    const account = accountsByName.get(name)
    const entitlement = byName.get(name)
    const plan = text(entitlement?.spec?.plan)
    const window = entitlement?.status?.window as { start?: string; end?: string } | undefined
    const billing = entitlement?.status?.billing as { status?: unknown } | undefined
    const members = account?.status?.memberCount
    return {
      name,
      displayName: organizationNames.get(name) || text(account?.spec?.displayName) || name,
      hasEntitlement: !!entitlement,
      plan,
      planDisplayName: planNames.get(plan) || plan,
      overrides: toLimits(entitlement?.spec?.overrides),
      limits: toLimits(entitlement?.status?.effectiveLimits),
      usage: stringMap(entitlement?.status?.usage),
      window: window && typeof window === 'object' ? { start: text(window.start) || undefined, end: text(window.end) || undefined } : null,
      state: entitlementState(entitlement),
      subscription: text(billing?.status),
      members: typeof members === 'number' ? members : null,
    }
  }).sort((a, b) => a.displayName.localeCompare(b.displayName) || a.name.localeCompare(b.name))
}

export function stateTone(state: MeteringState): 'success' | 'warning' | 'danger' | 'muted' {
  if (state === 'Over hard limit') return 'danger'
  if (state === 'Over soft limit') return 'warning'
  return state === 'Within limits' ? 'success' : 'muted'
}
