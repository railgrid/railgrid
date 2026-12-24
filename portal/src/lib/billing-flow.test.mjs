import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import test from 'node:test'
import ts from 'typescript'

const code = ts.transpileModule(readFileSync(new URL('./billing-flow.ts', import.meta.url), 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 } }).outputText
function fixture() {
  const items = new Map()
  let now = 10000
  const exports = {}
  runInNewContext(code, { exports, Intl, Number, JSON, Map, encodeURIComponent, Date: { now: () => now }, sessionStorage: {
    setItem: (key, value) => items.set(key, value), getItem: key => items.get(key) || null, removeItem: key => items.delete(key),
  } })
  return { api: exports, advance: ms => { now += ms }, items }
}

test('a checkout intent is scoped to the user, organization and tab storage, and expires', () => {
  const { api, advance } = fixture()
  assert.equal(api.savePendingCheckout('org-a', 'alice', 'team'), true)
  assert.equal(api.pendingCheckout('org-a', 'alice').plan, 'team')
  assert.equal(api.pendingCheckout('org-b', 'alice'), null)
  assert.equal(api.pendingCheckout('org-a', 'bob'), null)
  assert.equal(api.savePendingCheckout('org-a', '', 'team'), false, 'no identity, nothing stored')
  api.clearPendingCheckout('org-a', 'alice')
  assert.equal(api.pendingCheckout('org-a', 'alice'), null)
  api.savePendingCheckout('org-a', 'alice', 'team')
  advance(3600001)
  assert.equal(api.pendingCheckout('org-a', 'alice'), null)
})

test('unavailable and malformed pricing never becomes a free price', () => {
  const { api } = fixture()
  for (const price of [undefined, {}, { id: 'price_1', amount: '-1', currency: 'USD', interval: 'month', intervalCount: 1 }]) {
    assert.equal(api.priceAvailable(price), false)
    assert.equal(api.planPrice(price), 'Price unavailable')
  }
  const usd = { id: 'price_1', amount: '49', currency: 'USD', interval: 'month', intervalCount: 1 }
  assert.equal(api.priceAvailable(usd), true)
  assert.match(api.planPrice(usd), /49/)
  assert.match(api.planPrice({ ...usd, amount: '99999999999999.99' }), /\.99 USD$/)
  assert.equal(api.priceInterval({ ...usd, interval: 'year', intervalCount: 2 }), 'every 2 years')
  assert.equal(api.priceAvailable({ ...usd, amount: '0' }), true, 'a real zero-price offer is distinct from missing pricing')
})

test('a checkout redirect cannot confirm activation without the subscribed plan and applied allowances', () => {
  const { api } = fixture()
  const value = { plan: 'team', overrides: [], subscription: { entitledPlan: 'team', status: 'active' } }
  assert.equal(api.subscriptionActivated(value, 'team', false), true)
  assert.equal(api.subscriptionActivated({ ...value, subscription: { entitledPlan: 'team', status: 'trialing' } }, 'team', false), true)
  assert.equal(api.subscriptionActivated(value, 'team', true), false)
  assert.equal(api.subscriptionActivated({ ...value, plan: 'free' }, 'team', false), false)
  assert.equal(api.subscriptionActivated({ ...value, subscription: undefined }, 'team', false), false)
  assert.equal(api.subscriptionActivated({ ...value, subscription: { entitledPlan: 'free', status: 'active' } }, 'team', false), false)
  assert.equal(api.subscriptionActivated({ ...value, subscription: { entitledPlan: 'team', status: 'incomplete' } }, 'team', false), false)
  assert.equal(api.subscriptionActivated(value, '', false), false)
})

test('allowances are pending until the limits in force are the plan with the overrides applied', () => {
  const { api } = fixture()
  const hard = (meter, max) => ({ meter, shape: 'Level', enforce: 'Hard', max })
  const team = { name: 'team', current: true, limits: [hard('workspaces', '25'), hard('agents', '25')] }
  const overrides = [hard('agents', '100')]
  assert.deepEqual(JSON.parse(JSON.stringify(api.proposedLimits(team, overrides))), [hard('workspaces', '25'), hard('agents', '100')])
  const applied = { plans: [team], overrides, limits: [hard('agents', '100'), hard('workspaces', '25')] }
  assert.equal(api.allowancesPending(applied), false, 'order does not matter')
  assert.equal(api.allowancesPending({ ...applied, limits: [hard('agents', '5'), hard('workspaces', '3')] }), true, 'still the previous plan')
  assert.equal(api.allowancesPending({ ...applied, plans: [{ ...team, current: false }] }), false, 'no current plan, nothing to wait for')
})

test('the billing panel is addressed by organization, optionally opened on one allowance', () => {
  const { api } = fixture()
  assert.deepEqual(JSON.parse(JSON.stringify(api.billingSettingsLocation('org-a'))), { path: '/org-a/settings/organizations', query: { panel: 'billing' } })
  assert.deepEqual(JSON.parse(JSON.stringify(api.billingSettingsLocation('org-a', 'workspaces'))), {
    path: '/org-a/settings/organizations', query: { panel: 'billing', review: '1', meter: 'workspaces' },
  })
  const scopePath = path => `/org-a/ws-1${path}`
  assert.deepEqual(JSON.parse(JSON.stringify(api.scopedBillingSettingsLocation(scopePath))), {
    path: '/org-a/ws-1/settings/organizations', query: { panel: 'billing' },
  })
  assert.deepEqual(JSON.parse(JSON.stringify(api.scopedBillingSettingsLocation(scopePath, { review: true }))), {
    path: '/org-a/ws-1/settings/organizations', query: { panel: 'billing', review: '1' },
  })
  assert.deepEqual(JSON.parse(JSON.stringify(api.scopedBillingSettingsLocation(scopePath, { meter: 'workspaces' }))), {
    path: '/org-a/ws-1/settings/organizations', query: { panel: 'billing', review: '1', meter: 'workspaces' },
  })
})

test('default-plan upgrade eligibility follows the configured default plan and requires another plan', () => {
  const { api } = fixture()
  const plans = [
    { name: 'free', current: true },
    { name: 'team', current: false },
  ]
  assert.equal(api.canUpgradeDefaultPlan({ installed: true, defaultPlan: 'free', plan: 'free', plans }), true)
  assert.equal(api.canUpgradeDefaultPlan({ installed: true, defaultPlan: 'starter', plan: 'Starter', plans: [
    { name: 'starter', current: true },
    { name: 'pro', current: false },
  ] }), true, 'respects custom configured default plan names')
  assert.equal(api.canUpgradeDefaultPlan({ installed: true, defaultPlan: 'free', plans: [
    { name: 'free', current: false },
    { name: 'team', current: false },
  ] }), true, 'falls back to defaultPlan when plan is omitted')
  assert.equal(api.canUpgradeDefaultPlan({ installed: true, defaultPlan: 'free', plans: [
    { name: 'free', current: false },
  ] }), false, 'excludes the active default plan by name in single-plan catalogs')
  assert.equal(api.canUpgradeDefaultPlan({ installed: true, defaultPlan: 'free', plan: 'team', plans: [
    { name: 'free', current: false },
    { name: 'team', current: true },
  ] }), false)
  assert.equal(api.canUpgradeDefaultPlan({ installed: true, plan: 'free', plans }), false, 'requires confirmed defaultPlan')
  assert.equal(api.canUpgradeDefaultPlan({ installed: false, defaultPlan: 'free', plan: 'free', plans }), false)
  assert.equal(api.canUpgradeDefaultPlan(null), false)
})
