// What the billing card and the workspace-create surfaces share: the checkout
// a member started (so the return from the hosted page can be confirmed
// against it), how a price reads, and when a plan change has taken effect.
import type { OrgBilling, OrgBillingLimit, OrgBillingPlan, OrgBillingPrice } from '@/stores/tenant'

const PREFIX = 'railgrid:billing:checkout:'
const MAX_AGE = 60 * 60 * 1000

export interface PendingCheckout {
  plan: string
  startedAt: number
}

// The checkout intent lives in the tab's session storage, per user and
// organization, and expires: it only bridges the trip to the hosted page.
export function savePendingCheckout(org: string, user: string, plan: string): boolean {
  if (!org || !user) return false
  try {
    sessionStorage.setItem(`${PREFIX}${user}:${org}`, JSON.stringify({ savedAt: Date.now(), value: { plan, startedAt: Date.now() } }))
    return true
  } catch { return false }
}

export function pendingCheckout(org: string, user: string): PendingCheckout | null {
  if (!org || !user) return null
  try {
    const item = JSON.parse(sessionStorage.getItem(`${PREFIX}${user}:${org}`) || 'null')
    if (!item || typeof item.savedAt !== 'number' || Date.now() - item.savedAt > MAX_AGE || item.savedAt > Date.now()) return null
    const value = item.value as PendingCheckout | null
    return value && typeof value.plan === 'string' && value.plan.length > 0 && value.plan.length <= 253 && typeof value.startedAt === 'number' ? value : null
  } catch { return null }
}

export function clearPendingCheckout(org: string, user: string): void {
  try { sessionStorage.removeItem(`${PREFIX}${user}:${org}`) } catch { /* Storage can be unavailable. */ }
}

// billingSettingsLocation is the organization's billing panel; with a meter,
// its plan comparison opened on that allowance.
export function billingSettingsLocation(org: string, meter?: string) {
  return {
    path: `/${encodeURIComponent(org)}/settings/organizations`,
    query: meter ? { panel: 'billing', review: '1', meter } : { panel: 'billing' },
  }
}

// scopedBillingSettingsLocation addresses the organization's billing panel
// while preserving the caller's active workspace scope when one is selected.
export function scopedBillingSettingsLocation(
  scopePath: (path: string) => string,
  options?: { review?: boolean; meter?: string },
) {
  const query: Record<string, string> = { panel: 'billing' }
  if (options?.review || options?.meter) query.review = '1'
  if (options?.meter) query.meter = options.meter
  return {
    path: scopePath('/settings/organizations'),
    query,
  }
}

// Upgrade CTAs appear only when metering is installed, the organization is on
// the deployment's configured default plan, and at least one other plan exists.
export function canUpgradeDefaultPlan(billing: OrgBilling | null | undefined): boolean {
  if (!billing?.installed) return false
  const defaultPlan = billing.defaultPlan?.trim().toLowerCase()
  if (!defaultPlan) return false
  const activePlan = (billing.plan || billing.defaultPlan)?.trim().toLowerCase()
  if (activePlan !== defaultPlan) return false
  return (billing.plans ?? []).some(
    plan => !plan.current && plan.name?.trim().toLowerCase() !== activePlan,
  )
}

export function priceAvailable(price?: OrgBillingPrice): price is OrgBillingPrice {
  return !!price && /^\d+(?:\.\d+)?$/.test(price.amount) && Number.isFinite(Number(price.amount)) &&
    /^[A-Z]{3}$/.test(price.currency) && ['day', 'week', 'month', 'year'].includes(price.interval) &&
    Number.isInteger(price.intervalCount) && price.intervalCount > 0 && !!price.id
}

export function planPrice(price?: OrgBillingPrice): string {
  if (!priceAvailable(price)) return 'Price unavailable'
  try {
    // Intl accepts exact decimal strings in current browsers; avoid losing
    // currency precision by first converting the provider amount to Number.
    const format = new Intl.NumberFormat(undefined, { style: 'currency', currency: price.currency }).format as unknown as (value: string) => string
    return `${format(price.amount)} ${price.currency}`
  } catch { return 'Price unavailable' }
}

export function priceInterval(price?: OrgBillingPrice): string {
  if (!priceAvailable(price)) return ''
  return price.intervalCount === 1 ? `per ${price.interval}` : `every ${price.intervalCount} ${price.interval}s`
}

// A return from the hosted checkout is not an active subscription. It is one
// once the organization is on the plan, the provider's subscription entitles
// it and is live, and the limits in force are that plan's.
export function subscriptionActivated(value: OrgBilling, expectedPlan: string, allowancesUpdating: boolean): boolean {
  return !!expectedPlan && value.plan === expectedPlan &&
    value.subscription?.entitledPlan === expectedPlan && ['active', 'trialing'].includes(value.subscription.status || '') &&
    !allowancesUpdating
}

// Compare what applies to this organization, including persistent overrides.
export function proposedLimits(plan: OrgBillingPlan, overrides: OrgBillingLimit[]): OrgBillingLimit[] {
  const limits = new Map(plan.limits.map((limit) => [limit.meter, limit]))
  for (const limit of overrides) limits.set(limit.meter, limit)
  return [...limits.values()]
}

// The declaration changes immediately; metering applies it on its next sample.
// Keep the enforced snapshot visible, but do not infer upgrades from mixed versions.
export function allowancesPending(value: OrgBilling): boolean {
  const plan = value.plans.find((item) => item.current)
  if (!plan) return false
  const signature = (limits: OrgBillingLimit[]) => JSON.stringify(limits.map((limit) => ({
    meter: limit.meter, shape: limit.shape || 'Consumption', enforce: limit.enforce, max: limit.max ?? '',
  })).sort((a, b) => a.meter.localeCompare(b.meter)))
  return signature(proposedLimits(plan, value.overrides)) !== signature(value.limits)
}
