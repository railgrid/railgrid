import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)
async function load(file, names, values) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source.replace(/^import .*$/gm, ''), {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  new Function('module', 'exports', ...names, outputText)(mod, mod.exports, ...values)
  return mod.exports
}
// The real passthrough path builder, so the URLs under test are the shipped ones.
const management = await load('managementApi.ts', ['MANAGEMENT_API'], ['/services/management'])
const api = await load('meteringApi.ts', ['serviceProxyURL'], [management.serviceProxyURL])

const PROXY = '/services/management/services/metering/proxy/apis/metering.contrib.kcp.io/v1alpha1'
const hard = (meter, max) => ({ meter, shape: 'Level', enforce: 'Hard', max })

test('metering is read and written through the services passthrough, in its own workspace', () => {
  assert.equal(api.meteringURL('accounts'), `${PROXY}/accounts`)
  assert.equal(api.meteringURL('plans'), `${PROXY}/plans`)
  assert.equal(api.meteringURL('entitlements', '4f0c7a52-org'), `${PROXY}/entitlements/4f0c7a52-org`)
  assert.equal(api.meteringURL('entitlements', 'a/../b'), `${PROXY}/entitlements/a%2F..%2Fb`, 'a name stays one segment; the passthrough refuses the escape')
})

test('an entitlement change is a merge patch of its plan and the whole overrides list', () => {
  const request = api.entitlementPatchRequest('team', [hard('workspaces', '40'), { meter: 'request_cost_rpm', shape: 'Level', enforce: 'Meter', max: '' }])
  assert.equal(request.method, 'PATCH')
  assert.equal(request.headers['Content-Type'], 'application/merge-patch+json')
  assert.deepEqual(JSON.parse(request.body), { spec: { plan: 'team', overrides: [
    { meter: 'workspaces', shape: 'Level', enforce: 'Hard', max: '40' },
    { meter: 'request_cost_rpm', shape: 'Level', enforce: 'Meter' },
  ] } })
  assert.deepEqual(JSON.parse(api.entitlementPatchRequest('free', []).body), { spec: { plan: 'free', overrides: null } }, 'no overrides removes the list')
})

test('limits are read defensively and validated before a write', () => {
  assert.deepEqual(api.toLimits([{ meter: 'agents', max: 5 }, null, 'x']), [{ meter: 'agents', shape: 'Consumption', enforce: 'Hard', max: '5' }], 'a limit without a shape is Consumption, as metering reads it')
  assert.deepEqual(api.toLimits(undefined), [])
  assert.equal(api.limitsError([hard('agents', '5'), { meter: 'edges', shape: 'Level', enforce: 'Meter', max: '' }]), null)
  assert.match(api.limitsError([hard('Agents', '5')]), /lowercase meter names/)
  assert.match(api.limitsError([hard('agents', '5'), hard('agents', '6')]), /listed twice/)
  assert.match(api.limitsError([hard('agents', '')]), /maximum for agents/)
  assert.match(api.limitsError([hard('agents', '-1')]), /maximum for agents/)
  assert.deepEqual(api.effectiveLimits([hard('agents', '5'), hard('edges', '5')], [hard('agents', '50')]), [hard('agents', '50'), hard('edges', '5')])
  assert.equal(api.sameLimits([hard('agents', '5')], [hard('agents', '5')]), true)
  assert.equal(api.sameLimits([hard('agents', '5')], [hard('agents', '6')]), false)
  assert.equal(api.sameLimits([hard('agents', '5')], []), false)
})

const plans = [
  { metadata: { name: 'team' }, spec: { displayName: 'Team', limits: [hard('workspaces', '25')], subscription: { priceID: 'price_1' } } },
  { metadata: { name: 'free' }, spec: { displayName: 'Free', limits: [hard('workspaces', '3')] } },
  { metadata: { name: 'legacy', annotations: { 'metering.railgrid.ai/archived': 'true' } }, spec: { limits: [] } },
]
const accounts = [
  { metadata: { name: 'org-acme' }, spec: { displayName: 'Acme (account)' }, status: { memberCount: 3 } },
  { metadata: { name: 'org-new' }, spec: { displayName: 'Newcomer' } },
]
const entitlements = [
  {
    metadata: { name: 'org-acme', generation: 2 },
    spec: { account: 'org-acme', plan: 'team', overrides: [hard('agents', '50')] },
    status: {
      observedGeneration: 2,
      effectiveLimits: [hard('workspaces', '25'), hard('agents', '50')],
      usage: { workspaces: '25', agents: '2' },
      window: { start: '2026-12-01T00:00:00Z', end: '2026-12-01T00:01:00Z' },
      conditions: [{ type: 'OverSoftLimit', status: 'False' }, { type: 'OverHardLimit', status: 'True' }],
      billing: { status: 'past_due' },
    },
  },
  { metadata: { name: 'org-orphan', generation: 3 }, spec: { plan: 'legacy' }, status: { observedGeneration: 2 } },
]

test('plans are listed with how many organizations are on each; archived ones are only kept for those on them', () => {
  const rows = api.planRows(plans, entitlements)
  assert.deepEqual(rows.map(row => [row.name, row.displayName, row.archived, row.sellable, row.organizations]), [
    ['free', 'Free', false, false, 0],
    ['legacy', 'legacy', true, false, 1],
    ['team', 'Team', false, true, 1],
  ])
  assert.deepEqual(api.planOptions(rows, 'team').map(row => row.name), ['free', 'team'])
  assert.deepEqual(api.planOptions(rows, 'legacy').map(row => row.name), ['free', 'legacy', 'team'])
})

test('an organization row joins its account and entitlement and reads the state that matters most', () => {
  const rows = api.organizationRows(accounts, entitlements, api.planRows(plans, entitlements), new Map([['org-acme', 'Acme']]))
  assert.deepEqual(rows.map(row => row.name), ['org-acme', 'org-new', 'org-orphan'], 'sorted by display name')
  const [acme, fresh, orphan] = rows
  assert.equal(acme.displayName, 'Acme', 'the platform\'s own name wins over the account\'s')
  assert.equal(acme.planDisplayName, 'Team')
  assert.equal(acme.state, 'Over hard limit')
  assert.deepEqual(acme.overrides, [hard('agents', '50')])
  assert.deepEqual(acme.usage, { workspaces: '25', agents: '2' })
  assert.equal(acme.window.end, '2026-12-01T00:01:00Z')
  assert.equal(acme.subscription, 'past_due')
  assert.equal(acme.members, 3)

  assert.equal(fresh.displayName, 'Newcomer', 'the account names an organization the platform list does not')
  assert.equal(fresh.hasEntitlement, false)
  assert.equal(fresh.state, 'No entitlement')
  assert.equal(fresh.members, null)

  assert.equal(orphan.displayName, 'org-orphan')
  assert.equal(orphan.state, 'Applying', 'metering has not resolved the latest spec')
  assert.equal(api.stateTone(acme.state), 'danger')
  assert.equal(api.stateTone('Over soft limit'), 'warning')
  assert.equal(api.stateTone('Within limits'), 'success')
  assert.equal(api.stateTone(orphan.state), 'muted')
})

test('a plan limit is spelled out: what is counted, how much, and what happens at the limit', () => {
  const meters = [
    { id: 'workspaces', label: 'Workspaces', unit: 'workspaces', description: 'Current number of workspaces.' },
    { id: 'request_cost_rpm', label: 'API request cost', unit: 'cost units / min', description: 'Weighted API request cost per minute.' },
    { id: 'agents', label: 'Agents', unit: 'agents', description: 'Current number of agents.' },
  ]
  const limits = api.toLimits([
    { meter: 'gpu_hours', enforce: 'Meter' },
    { meter: 'request_cost_rpm', shape: 'Level', enforce: 'Soft', max: '6000' },
    { meter: 'workspaces', shape: 'Level', enforce: 'Hard', max: '3' },
  ])
  const resources = api.meterResources([
    { spec: { target: { group: 'tenancy.kcp.io', resource: 'workspaces' }, meters: [{ name: 'workspaces' }] } },
    { spec: { target: { group: 'edges.railgrid.ai', resource: 'linuxservers' }, meters: [{ name: 'edges' }] } },
    { spec: { target: { group: 'edges.railgrid.ai', resource: 'kubernetesclusters' }, meters: [{ name: 'edges' }] } },
    { spec: { meters: [{ name: 'orphan' }] } },
  ])
  assert.deepEqual(resources.get('edges'), ['kubernetesclusters.edges.railgrid.ai', 'linuxservers.edges.railgrid.ai'])
  assert.equal(resources.has('orphan'), false, 'a config without a target counts nothing')

  const rows = api.planLimitRows(limits, meters, resources)
  assert.deepEqual(rows.map(row => row.meter), ['workspaces', 'request_cost_rpm', 'gpu_hours'], 'known meters first, in the portal\'s order')
  assert.deepEqual(rows[0], {
    meter: 'workspaces', label: 'Workspaces', description: 'Current number of workspaces.',
    allowance: '3 workspaces', enforce: 'Hard', resources: ['workspaces.tenancy.kcp.io'],
    effect: 'Creating one more is denied.', counting: 'The current value',
  })
  assert.equal(rows[1].allowance, '6,000 cost units / min')
  assert.match(rows[1].effect, /Nothing is denied/)
  assert.deepEqual(rows[2], {
    meter: 'gpu_hours', label: 'gpu_hours', description: '',
    allowance: 'No maximum', enforce: 'Meter', resources: [], effect: 'Usage is recorded. Nothing is denied.', counting: 'Accumulated over time',
  }, 'an unknown meter keeps its ID, and a limit without a shape is Consumption, as metering reads it')

  const uncounted = api.planLimitRows([{ meter: 'request_cost_rpm', shape: 'Level', enforce: 'Hard', max: '600' }], meters, resources)[0]
  assert.match(uncounted.effect, /marked over its hard limit\. Nothing is denied/, 'a hard limit denies only creates of a counted resource')
  const unknown = api.planLimitRows([{ meter: 'workspaces', shape: 'Level', enforce: 'Hard', max: '3' }], meters, null)[0]
  assert.equal(unknown.effect, 'Creating a counted resource over the limit is denied.', 'without the configs the row claims no more than that')
  assert.deepEqual(api.unlistedMeters(limits, meters).map(meter => meter.id), ['agents'])
})

test('a plan row carries its price', () => {
  const [free, team] = api.planRows([
    { metadata: { name: 'free' }, spec: {} },
    { metadata: { name: 'team' }, spec: { subscription: { priceID: 'price_123' } } },
  ], [])
  assert.deepEqual([free.sellable, free.priceID], [false, ''])
  assert.deepEqual([team.sellable, team.priceID], [true, 'price_123'])
})
