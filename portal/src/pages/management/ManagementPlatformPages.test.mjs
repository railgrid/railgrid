// Renders the Services, Seeds and Metering pages with their real scripts, templates,
// store and portalkit table, against a stubbed hub.
import assert from 'node:assert/strict'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { createServer } from 'vite'
import vue from '@vitejs/plugin-vue'
import { createSSRApp } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createMemoryHistory, createRouter } from 'vue-router'
import { createPinia, setActivePinia } from 'pinia'

const values = new Map()
globalThis.localStorage = {
  getItem: (key) => values.get(key) ?? null,
  setItem: (key, value) => values.set(key, String(value)),
  removeItem: (key) => values.delete(key),
  clear: () => values.clear(),
}

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-management-platform-pages'),
  configFile: false,
  logLevel: 'error',
  optimizeDeps: { noDiscovery: true },
  plugins: [vue()],
  root: new URL('../../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})
test.after(() => vite.close())
const load = async path => (await vite.ssrLoadModule(path)).default
const AddonsPage = await load('/src/pages/management/ManagementAddonsPage.vue')
const ServicesPage = await load('/src/pages/management/ManagementServicesPage.vue')
const SeedsPage = await load('/src/pages/management/ManagementSeedsPage.vue')
const MeteringPage = await load('/src/pages/management/ManagementMeteringPage.vue')
const TenantObjects = await load('/src/pages/management/ManagementServiceTenantObjects.vue')
const { useManagementResourcesStore } = await vite.ssrLoadModule('/src/stores/managementResources.ts')

const BASE = '/services/management/apis/management.railgrid.ai/v1alpha1'
const SERVICES = `${BASE}/systemworkspaces`
const SEEDS = `${BASE}/workspaceseeds`
const PATH = 'root:railgrid:system:services:switchboard'

const services = [
  {
    metadata: { name: 'switchboard', creationTimestamp: '2026-12-01T00:00:00Z' },
    spec: { displayName: 'Switchboard' },
    status: { workspacePath: PATH, conditions: [{ type: 'Ready', status: 'True' }] },
  },
  { metadata: { name: 'gadgets' }, status: { conditions: [{ type: 'Ready', status: 'False', message: 'a workspace of that name exists' }] } },
  { metadata: { name: 'fresh' } },
]
const seeds = [
  {
    metadata: { name: 'switchboard', generation: 1 },
    spec: {
      bindings: [{ name: 'switchboard', export: { path: PATH, name: 'switchboard.railgrid.ai' }, tenantAccess: 'ReadOnly', permissionClaims: [{}] }],
      objects: [
        { resource: 'requests', manifest: { kind: 'Request', metadata: { name: 'free', namespace: 'default' } } },
        { resource: 'modelproviders', whenBound: [{ path: 'root:railgrid:system:addons:ai', name: 'ai.providers.railgrid.ai' }], manifest: { kind: 'ModelProvider', metadata: { name: 'railgrid' } } },
      ],
    },
    status: { conditions: [{ type: 'Accepted', status: 'True', observedGeneration: 1 }] },
  },
  {
    metadata: { name: 'starter-agents', generation: 1 },
    spec: {
      initialWorkspacesOnly: true,
      addons: ['ai', 'edges', 'agents'],
      objects: [{ resource: 'configmaps', manifest: { kind: 'ConfigMap', metadata: { name: 'defaults', namespace: 'default' } } }],
    },
    status: { conditions: [{ type: 'Accepted', status: 'True', observedGeneration: 1 }] },
  },
  {
    metadata: { name: 'broken', generation: 1 },
    status: { conditions: [{ type: 'Accepted', status: 'False', message: 'bindings[0]: a claim on core secrets must carry a selector', observedGeneration: 1 }] },
  },
]

function list(items) {
  return new Response(JSON.stringify({ items }), { status: 200 })
}

function hub(routes) {
  const calls = []
  globalThis.fetch = async (url, init) => {
    calls.push(`${init?.method ?? 'GET'} ${String(url)}`)
    const handler = routes[String(url)]
    return handler ? handler() : new Response('', { status: 404 })
  }
  return calls
}

function signIn() {
  values.clear()
  values.set('railgrid-auth', JSON.stringify({ idToken: 'bearer-1', expiresAt: 0, email: 'm@example.test', userId: 'm', clusterName: '' }))
  const pinia = createPinia()
  setActivePinia(pinia)
  return { pinia, store: useManagementResourcesStore() }
}

async function render(page, pinia, { url = '/management/x', created } = {}) {
  const app = createSSRApp(page)
  app.use(pinia)
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:p(.*)*', component: { render: () => null } }] })
  app.use(router)
  await router.push(url)
  await router.isReady()
  if (created) app.mixin({ created() { if (this.$.parent === null) created(this.$.setupState) } })
  return renderToString(app, {})
}

const count = html => /data-management-count[^>]*>([^<]*)</.exec(html)?.[1]

test('services: each row shows its workspace, its state and the seeds that hold it', async () => {
  const { pinia, store } = signIn()
  hub({ [SERVICES]: () => list(services), [SEEDS]: () => list(seeds) })
  await Promise.all([store.loadServices(), store.loadSeeds()])
  const html = await render(ServicesPage, pinia)
  assert.match(html, /<h1 id="management-services-title"[^>]*>Services<\/h1>/)
  assert.equal(count(html), '3 services')
  assert.doesNotMatch(html, new RegExp(PATH), 'the path is a detail, not a column')
  assert.match(html, /Ready/)
  assert.match(html, /title="a workspace of that name exists"/, 'why it is not ready is disclosed')
  assert.match(html, /Provisioning/, 'a service the hub has not reported on yet')
  assert.match(html, /aria-label="switchboard is referenced by a seed and cannot be deleted"/)
  assert.match(html, /aria-label="Delete gadgets"/)
  assert.match(html, /Create service/)
  assert.doesNotMatch(html, /Download kubeconfig/, 'details are closed until asked for')
})

test('services: an expanded ready service offers its kubeconfig, its seeds and its objects', async () => {
  const { pinia, store } = signIn()
  hub({ [SERVICES]: () => list(services), [SEEDS]: () => list(seeds) })
  await Promise.all([store.loadServices(), store.loadSeeds()])
  let html = await render(ServicesPage, pinia, { created: state => { state.expanded = 'switchboard' } })
  assert.match(html, /Download kubeconfig/)
  assert.match(html, new RegExp(`<code class="k-copy-value__text[^"]*">${PATH}</code>`), 'the workspace path is copyable')
  assert.match(html, /href="\/management\/seeds\?q=switchboard"/)
  assert.match(html, /Objects in the workspace/)
  assert.match(html, /In team workspaces/, 'the tenants\' objects are one tab away')
  assert.doesNotMatch(html, /kubeconfig:|token:/, 'the credential is never rendered')

  html = await render(ServicesPage, pinia, { created: state => { state.expanded = 'gadgets' } })
  assert.doesNotMatch(html, /Download kubeconfig/, 'nothing to download until the workspace is ready')
  assert.match(html, /role="status"[^>]*>\s*a workspace of that name exists/)
})

test('services: a bad name is said before anything is sent', async () => {
  const { pinia } = signIn()
  const calls = hub({})
  const html = await render(ServicesPage, pinia, { created: state => { state.name = 'Switch Board' } })
  assert.match(html, /role="alert"[^>]*>Use lowercase letters/)
  assert.match(html, /<button type="submit"[^>]*disabled/)
  assert.deepEqual(calls.filter(call => call.startsWith('POST')), [])
})

test('seeds: each row shows what it declares and whether the hub applies it', async () => {
  const { pinia, store } = signIn()
  hub({ [SEEDS]: () => list(seeds) })
  await store.loadSeeds()
  let html = await render(SeedsPage, pinia)
  assert.match(html, /<h1 id="management-seeds-title"[^>]*>Seeds<\/h1>/)
  assert.equal(count(html), '3 seeds')
  assert.match(html, /Every workspace/)
  assert.match(html, /Starter workspaces/)
  assert.match(html, /Accepted/)
  assert.match(html, /Refused/)
  assert.match(html, /title="bindings\[0\]: a claim on core secrets must carry a selector"/)
  assert.match(html, /New seed/)

  html = await render(SeedsPage, pinia, { created: state => { state.expanded = 'switchboard' } })
  assert.match(html, />seed-switchboard</, 'the binding as it is named in a workspace')
  assert.match(html, /href="\/management\/services\?q=switchboard"/, 'the export\'s workspace links to its service')
  assert.match(html, />Read only</)
  assert.match(html, />railgrid</)
  assert.match(html, /Where its add-on is bound/)
  assert.match(html, />Everywhere</)

  html = await render(SeedsPage, pinia, { created: state => { state.expanded = 'starter-agents' } })
  assert.match(html, /Add-ons bound in new starter workspaces/)
  assert.match(html, /href="\/management\/addons\?q=agents"/)
  assert.match(html, /Bound in new starter workspaces/)
  assert.match(html, /Created once in new starter workspaces/)
  assert.match(html, />New starter workspaces</)

  html = await render(SeedsPage, pinia, { created: state => { state.expanded = 'broken' } })
  assert.match(html, /The hub does not apply this seed/)
})

test('addons: ?q query parameter filters the add-ons list', async () => {
  const { pinia, store } = signIn()
  const addonsURL = '/services/management/apis/extensions.railgrid.ai/v1alpha1/addons'
  hub({
    [addonsURL]: () => list([
      { metadata: { name: 'agents' }, spec: { displayName: 'Agents', export: { name: 'agents.providers.railgrid.ai' } } },
      { metadata: { name: 'edges' }, spec: { displayName: 'Edges', export: { name: 'edges.providers.railgrid.ai' } } },
    ]),
  })
  await store.loadAddons()
  const html = await render(AddonsPage, pinia, { url: '/management/addons?q=agents' })
  assert.equal(count(html), '1 of 2 add-ons')
  assert.match(html, />Agents</)
  assert.doesNotMatch(html, />Edges</)
})

test('seeds: opened from a service, a new seed starts bound to it', async () => {
  const { pinia } = signIn()
  hub({ [SEEDS]: () => list([]) })
  const html = await render(SeedsPage, pinia, {
    url: '/management/seeds?new=switchboard',
    created: state => { state.startCreate('switchboard') },
  })
  assert.match(html, /New WorkspaceSeed/)
  assert.match(html, /path: root:railgrid:system:services:switchboard/)
  assert.match(html, /Create seed/)
})

// ===== metering =====

const METERING = '/services/management/services/metering/proxy/apis/metering.contrib.kcp.io/v1alpha1'
const meteringService = {
  metadata: { name: 'metering' },
  status: { workspacePath: 'root:railgrid:system:services:metering', conditions: [{ type: 'Ready', status: 'True' }] },
}
const hard = (meter, max) => ({ meter, shape: 'Level', enforce: 'Hard', max })
const metering = {
  [`${METERING}/accounts`]: () => list([
    { metadata: { name: 'org-acme' }, spec: { displayName: 'Acme' }, status: { memberCount: 2 } },
    { metadata: { name: 'org-new' }, spec: { displayName: 'Newcomer' } },
  ]),
  [`${METERING}/plans`]: () => list([
    { metadata: { name: 'free' }, spec: { displayName: 'Free', limits: [hard('workspaces', '3')] } },
    { metadata: { name: 'team' }, spec: { displayName: 'Team', limits: [hard('workspaces', '25')], subscription: { priceID: 'price_1' } } },
  ]),
  [`${METERING}/entitlements`]: () => list([{
    metadata: { name: 'org-acme', generation: 1 },
    spec: { account: 'org-acme', plan: 'free', overrides: [hard('agents', '50')] },
    status: {
      observedGeneration: 1,
      effectiveLimits: [hard('workspaces', '3'), hard('agents', '50')],
      usage: { workspaces: '3', agents: '1' },
      conditions: [{ type: 'OverHardLimit', status: 'True' }],
    },
  }]),
  [`${METERING}/meteringconfigs`]: () => list([
    { metadata: { name: 'workspaces' }, spec: { target: { group: 'tenancy.kcp.io', resource: 'workspaces' }, meters: [{ name: 'workspaces' }] } },
  ]),
}

test('metering: without the platform service the page says it is not installed and reads nothing from it', async () => {
  const { pinia, store } = signIn()
  const calls = hub({ [SERVICES]: () => list(services) })
  await store.loadServices()
  const html = await render(MeteringPage, pinia)
  assert.match(html, /<h1 id="management-metering-title"[^>]*>Metering<\/h1>/)
  assert.match(html, /Metering is not installed/)
  assert.match(html, /href="\/management\/services\?q=metering"/)
  assert.equal(count(html), '')
  assert.deepEqual(calls, [`GET ${SERVICES}`], 'no request reaches a workspace that does not exist')
})

test('metering: a service the hub is still provisioning is not read yet', async () => {
  const { pinia, store } = signIn()
  hub({ [SERVICES]: () => list([{ metadata: { name: 'metering' } }]) })
  await store.loadServices()
  const html = await render(MeteringPage, pinia)
  assert.match(html, /Provisioning/)
  assert.match(html, /provisioning metering&#39;s workspace/)
  assert.doesNotMatch(html, /Search organizations/)
})

test('metering: every organization shows its plan, its usage against the limits in force and its state', async () => {
  const { pinia, store } = signIn()
  const calls = hub({ [SERVICES]: () => list([meteringService]), ...metering })
  await store.loadServices()
  await store.loadMetering()
  assert.deepEqual(calls.slice(1).sort(), [`GET ${METERING}/accounts`, `GET ${METERING}/entitlements`, `GET ${METERING}/meteringconfigs`, `GET ${METERING}/plans`])
  const html = await render(MeteringPage, pinia)
  assert.equal(count(html), '2 organizations')
  assert.match(html, /Installed/)
  assert.match(html, /Over hard limit/)
  assert.match(html, /No entitlement/, 'an account the hub has not placed on a plan yet')
  assert.match(html, /aria-label="Change the plan and overrides of Acme"/)
  assert.match(html, /aria-label="Newcomer has no entitlement to change yet"[^>]*disabled/)
  assert.match(html, /Workspaces: 3 of 3/, 'the meter closest to its limit leads the summary')
  assert.doesNotMatch(html, /Limits in force and usage/, 'details are closed until asked for')

  const open = await render(MeteringPage, pinia, { created: state => { state.expanded = 'org-acme' } })
  assert.match(open, /Limits in force and usage/)
  assert.match(open, /2 member workspaces/)
  assert.match(open, /Agents: 1 of 50/)

  const plans = await render(MeteringPage, pinia, { created: state => { state.tab = 'plans' } })
  assert.equal(count(plans), '2 plans')
  assert.match(plans, /Team[\s\S]*Sold/)
  assert.match(plans, /Plans are objects in metering&#39;s workspace/)
  assert.doesNotMatch(plans, /What the plan allows/, 'a plan is closed until asked for')

  const plan = await render(MeteringPage, pinia, { created: state => { state.tab = 'plans'; state.expandedPlan = 'free' } })
  assert.match(plan, /What the plan allows/)
  assert.match(plan, /3 workspaces/)
  assert.match(plan, /Counts workspaces\.tenancy\.kcp\.io/)
  assert.match(plan, /Creating one more is denied\./)
  assert.match(plan, /It names no price/)
  assert.match(plan, /No limit set for: [^<]*Agents/)
  assert.match(plan, /Organizations on the plan \(1\)[\s\S]*Acme/)
})

test('metering: a workspace that does not serve the API says so and keeps the page', async () => {
  const { pinia, store } = signIn()
  hub({ [SERVICES]: () => list([meteringService]) })
  await store.loadServices()
  await store.loadMetering()
  const html = await render(MeteringPage, pinia)
  assert.match(html, /role="alert"[\s\S]*Failed to load metering accounts \(HTTP 404\)[\s\S]*>Retry</)
})

test('metering: saving sends one merge patch to the organization\'s entitlement in metering\'s workspace', async () => {
  const { pinia, store } = signIn()
  const sent = []
  hub({ [SERVICES]: () => list([meteringService]), ...metering })
  await store.loadServices()
  await store.loadMetering()
  let state
  await render(MeteringPage, pinia, { created: s => { state = s } })
  const fetchBefore = globalThis.fetch
  globalThis.fetch = async (url, init) => {
    if (init?.method === 'PATCH') {
      sent.push({ url: String(url), type: new Headers(init.headers).get('Content-Type'), body: JSON.parse(init.body) })
      return new Response('{}', { status: 200 })
    }
    return fetchBefore(url, init)
  }
  const acme = state.rows.find(row => row.name === 'org-acme')
  state.edit(acme)
  assert.equal(state.draft.plan, 'free')
  assert.equal(state.dirty, false)
  await state.save()
  assert.equal(sent.length, 0, 'nothing changed, nothing is written')
  state.draft.plan = 'team'
  state.draft.overrides = [...state.draft.overrides, { meter: 'edges', shape: 'Level', enforce: 'Hard', max: '' }]
  assert.match(state.validation, /maximum for edges/)
  await state.save()
  assert.equal(sent.length, 0, 'an invalid override is not written')
  state.draft.overrides = state.draft.overrides.map(limit => limit.meter === 'edges' ? { ...limit, max: '40' } : limit)
  assert.deepEqual(state.preview.map(limit => `${limit.meter}=${limit.max}`), ['workspaces=25', 'agents=50', 'edges=40'])
  // The page has no document to toast into here; the write is what is under test.
  await state.save().catch(() => {})
  assert.deepEqual(sent, [{
    url: `${METERING}/entitlements/org-acme`,
    type: 'application/merge-patch+json',
    body: { spec: { plan: 'team', overrides: [hard('agents', '50'), hard('edges', '40')] } },
  }])
  assert.equal(state.draft, null, 'the dialog closes once the entitlement is written')
})

test('services: the team workspaces tab lists objects by workspace with the server\'s columns, editable but never created', async () => {
  const { pinia } = signIn()
  hub({})
  const app = createSSRApp(TenantObjects, { service: 'switchboard' })
  app.use(pinia)
  app.mixin({
    created() {
      if (this.$.parent !== null) return
      const state = this.$.setupState
      state.exports = [{ name: 'switchboard.railgrid.ai', endpoints: 1 }]
      state.exportName = 'switchboard.railgrid.ai'
      state.exportsLoaded = true
      state.resources = [{ group: 'switchboard.railgrid.ai', version: 'v1alpha1', resource: 'requests', kind: 'Request', namespaced: true, writable: true }]
      state.selected = 'switchboard.railgrid.ai/v1alpha1/requests'
      state.names = { '2abc9x': 'Acme / Prod' }
      state.printerColumns = [{ key: 'c-phase', label: 'Phase', description: '' }]
      state.rows = [
        { key: '0/2abc9x/default/free', endpoint: 0, cluster: '2abc9x', namespace: 'default', name: 'free', cells: { 'c-phase': 'Suspended' } },
        { key: '0/7def0y/default/free', endpoint: 0, cluster: '7def0y', namespace: 'default', name: 'free', cells: { 'c-phase': 'Active' } },
      ]
      state.loaded = true
    },
  })
  const html = await renderToString(app, {})
  assert.match(html, /Acme \/ Prod/, 'a known workspace is named')
  assert.match(html, /title="7def0y"[^>]*>7def0y</, 'an unknown one shows its cluster')
  assert.match(html, /Phase/)
  assert.match(html, /Suspended/)
  assert.match(html, /aria-label="Edit free in Acme \/ Prod"/)
  assert.match(html, /aria-label="Delete free in 7def0y"/)
  assert.doesNotMatch(html, /New Request|Create/, 'tenant objects are not created here')
})
