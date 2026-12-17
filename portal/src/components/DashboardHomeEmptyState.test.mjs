import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'
import { computed, nextTick, reactive, ref, watch } from 'vue'

const bindSource = readFileSync(new URL('./homeAddonBind.ts', import.meta.url), 'utf8')
const bindMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(bindSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(bindMod, bindMod.exports)

const extSource = readFileSync(new URL('../lib/extensionsApi.ts', import.meta.url), 'utf8')
  .replace(/^import .*$/gm, '')
const extMod = { exports: {} }
new Function('module', 'exports', 'EXTENSIONS_API', ts.transpileModule(extSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(extMod, extMod.exports, '/services/extensions')
const { addonRow } = extMod.exports

const {
  resolveBindOrder,
  missingCatalogRequires,
  homeEmptyMode,
  featuredStarterAddons,
} = bindMod.exports

const welcomeSource = readFileSync(new URL('../agentkit/welcome.ts', import.meta.url), 'utf8')
const welcomeMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(welcomeSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(welcomeMod, welcomeMod.exports)
const { welcomeGreeting } = welcomeMod.exports

const emptyStateSource = readFileSync(new URL('./DashboardHomeEmptyState.vue', import.meta.url), 'utf8')
const emptyScript = emptyStateSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledEmpty = ts.transpileModule(
  emptyScript.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function row(name, { bound = false, requires = [], optionalRequires = [], displayName = name, hasUI = true } = {}) {
  return { name, displayName, description: `${displayName} desc`, logo: '', docsURL: '', exportName: '', bound, hasUI, section: '', requires, optionalRequires, api: { group: '', version: '' }, resourceRoutes: [], pages: [] }
}

function mountEmptyState({
  userName = 'Admin',
  role = 'admin',
  orgUUID = 'org-1',
  workspaceUUID = 'ws-1',
  initialAddons = [],
  fetchImpl = async () => new Response('{}', { status: 201 }),
} = {}) {
  const toasts = []
  const loadCalls = []
  const fetchCalls = []
  const props = reactive({ userName })
  const addons = reactive({
    addons: initialAddons,
    withPages: initialAddons.filter(a => a.bound && a.hasUI),
    loaded: true,
    load: async (o, w) => { loadCalls.push([o, w]) },
  })
  const tenant = reactive({
    orgUUID,
    activeWorkspace: { uuid: workspaceUUID, role },
  })
  const authFetchMock = async (url, init) => {
    fetchCalls.push({ url, init, body: init?.body ? JSON.parse(init.body) : null })
    return fetchImpl(url, init, fetchCalls.length)
  }

  const state = new Function(
    'computed', 'ref', 'watch',
    'ArrowRight', 'ArrowUpRight', 'Blocks', 'Loader2', 'Sparkles', 'Terminal',
    'authFetch', 'AddonLogo', 'AIWelcomeHero', 'welcomeGreeting',
    'featuredStarterAddons', 'homeEmptyMode', 'missingCatalogRequires', 'resolveBindOrder',
    'useScopedNavigation', 'addonBindingsURL', 'bindAddonRequest', 'statusMessage', 'toast',
    'useAddonsStore', 'useTenantStore', 'defineProps',
    `${compiledEmpty}
    return { canBind, mode, agentsAddon, missingAgentsDeps, agentsBindBlockedReason, starterBlockedReason, bindingTarget, bindingSteps, bindingIndex, bindingError, enableAddon }`,
  )(
    computed, ref, watch,
    {}, {}, {}, {}, {}, {},
    authFetchMock, {}, {}, welcomeGreeting,
    featuredStarterAddons, homeEmptyMode, missingCatalogRequires, resolveBindOrder,
    () => ({ scopePath: p => `/${orgUUID}/${workspaceUUID}${p}` }),
    (o, w, n) => (n ? `/bindings/${o}:${w}/${n}` : `/bindings/${o}:${w}`),
    name => ({ method: 'POST', body: JSON.stringify({ metadata: { name } }) }),
    async resp => {
      try {
        const j = await resp.json()
        return j.message || ''
      } catch {
        return ''
      }
    },
    (tone, msg) => toasts.push({ tone, msg }),
    () => addons, () => tenant, () => props,
  )

  return { ...state, addons, tenant, toasts, loadCalls, fetchCalls }
}

test('resolveBindOrder topologically orders unbound transitive dependencies and skips bound ones', () => {
  const addons = [
    row('ai', { bound: false, requires: [] }),
    row('edges', { bound: true, requires: [] }),
    row('code', { bound: false, requires: ['edges'] }),
    row('infrastructure', { bound: false, requires: [] }),
    row('agents', { bound: false, requires: ['ai', 'edges', 'code', 'infrastructure'] }),
  ]

  assert.deepEqual(resolveBindOrder(addons, 'agents'), ['ai', 'code', 'infrastructure', 'agents'])
  assert.deepEqual(resolveBindOrder(addons, 'edges'), [])
  assert.deepEqual(resolveBindOrder(addons, 'missing'), [])
})

test('missingCatalogRequires blocks partial binding when a transitive dependency is undeployed', () => {
  const addons = [
    row('ai'),
    row('code', { requires: ['edges'] }), // edges is missing
    row('agents', { requires: ['ai', 'code'] }),
  ]
  assert.deepEqual(missingCatalogRequires(addons, 'agents'), ['edges'])
  assert.deepEqual(resolveBindOrder(addons, 'agents'), [])
})

test('resolveBindOrder and missingCatalogRequires terminate cleanly on dependency cycles', () => {
  const addons = [
    row('a', { requires: ['b'] }),
    row('b', { requires: ['a'] }),
  ]
  assert.deepEqual(missingCatalogRequires(addons, 'a'), [])
  assert.deepEqual(resolveBindOrder(addons, 'a'), ['b', 'a'])
})

test('homeEmptyMode distinguishes bare cluster, fresh workspace, and non-Agents launcher', () => {
  assert.equal(homeEmptyMode([], []), 'bare')
  assert.equal(homeEmptyMode([row('agents'), row('worksuite')], []), 'fresh')
  assert.equal(homeEmptyMode([row('agents'), row('worksuite', { bound: true })], [row('worksuite', { bound: true })]), 'launcher')
})

test('featuredStarterAddons prioritizes Worksuite, Edges, Code, Infrastructure and excludes bound or Agents', () => {
  const addons = [
    row('agents'),
    row('planner'),
    row('code'),
    row('worksuite'),
    row('edges', { bound: true }),
    row('infrastructure'),
  ]
  assert.deepEqual(
    featuredStarterAddons(addons, 3).map(a => a.name),
    ['worksuite', 'code', 'infrastructure'],
  )
})

test('DashboardHomeEmptyState enableAddon binds dependencies in order and handles 409 idempotently', async () => {
  const mounted = mountEmptyState({
    initialAddons: [
      row('ai', { displayName: 'AI' }),
      row('edges', { displayName: 'Edges' }),
      row('agents', { displayName: 'Agents', requires: ['ai', 'edges'] }),
    ],
    fetchImpl: async (_url, _init, callIdx) =>
      new Response('{}', { status: callIdx === 1 ? 409 : 201 }),
  })

  await mounted.enableAddon('agents')
  assert.deepEqual(mounted.fetchCalls.map(c => c.body.metadata.name), ['ai', 'edges', 'agents'])
  assert.deepEqual(mounted.loadCalls, [['org-1', 'ws-1']])
  assert.equal(mounted.bindingError.value, '')
  assert.equal(mounted.toasts[0]?.tone, 'ok')
})

test('DashboardHomeEmptyState refreshes addons on partial-bind failure', async () => {
  const mounted = mountEmptyState({
    initialAddons: [
      row('ai', { displayName: 'AI' }),
      row('agents', { displayName: 'Agents', requires: ['ai'] }),
    ],
    fetchImpl: async (_url, _init, callIdx) =>
      callIdx === 1
        ? new Response('{}', { status: 201 })
        : new Response(JSON.stringify({ message: 'Forbidden' }), { status: 403 }),
  })

  await mounted.enableAddon('agents')
  assert.deepEqual(mounted.loadCalls, [['org-1', 'ws-1']])
  assert.equal(mounted.bindingError.value, 'Forbidden')
  assert.equal(mounted.toasts[0]?.tone, 'error')
})

test('DashboardHomeEmptyState aborts remaining bind steps if workspace changes mid-flight without clobbering new bind', async () => {
  let resolveFirst
  let resolveSecond
  const mounted = mountEmptyState({
    initialAddons: [
      row('ai', { displayName: 'AI' }),
      row('agents', { displayName: 'Agents', requires: ['ai'] }),
    ],
    fetchImpl: async (_url, _init, callIdx) => {
      if (callIdx === 1) {
        return new Promise(resolve => {
          resolveFirst = () => resolve(new Response('{}', { status: 201 }))
        })
      }
      if (callIdx === 2) {
        return new Promise(resolve => {
          resolveSecond = () => resolve(new Response('{}', { status: 201 }))
        })
      }
      return new Response('{}', { status: 201 })
    },
  })

  const bind1 = mounted.enableAddon('agents')
  assert.equal(mounted.bindingTarget.value, 'agents')

  mounted.tenant.activeWorkspace = { uuid: 'ws-2', role: 'admin' }
  await nextTick()
  assert.equal(mounted.bindingTarget.value, '')

  const bind2 = mounted.enableAddon('agents')
  assert.equal(mounted.bindingTarget.value, 'agents')

  // Settling bind1 late must not clear bind2's active state or load ws-1.
  resolveFirst()
  await bind1
  assert.equal(mounted.bindingTarget.value, 'agents')
  assert.deepEqual(mounted.loadCalls, [])

  resolveSecond()
  await bind2
  assert.deepEqual(mounted.loadCalls, [['org-1', 'ws-2']])
  assert.equal(mounted.bindingTarget.value, '')
})

test('DashboardHomeEmptyState blocks non-admin users and undeployed prerequisites', async () => {
  const memberMounted = mountEmptyState({
    role: 'member',
    initialAddons: [row('agents')],
  })
  assert.equal(memberMounted.canBind.value, false)
  await memberMounted.enableAddon('agents')
  assert.equal(memberMounted.fetchCalls.length, 0)

  const missingDepMounted = mountEmptyState({
    initialAddons: [row('agents', { requires: ['ai'] })],
  })
  assert.deepEqual(missingDepMounted.missingAgentsDeps.value, ['ai'])
  await missingDepMounted.enableAddon('agents')
  assert.equal(missingDepMounted.fetchCalls.length, 0)
  assert.match(missingDepMounted.bindingError.value, /requires ai/)
})

test('DashboardHomeEmptyState skips optional requirements (infrastructure, code) when binding agents', async () => {
  const realAgents = addonRow({
    metadata: { name: 'agents' },
    spec: {
      displayName: 'Agents',
      requires: [
        { name: 'ai' },
        { name: 'edges' },
        { name: 'infrastructure', optional: true },
        { name: 'code', optional: true },
      ],
      ui: { group: 'agents.ai.railgrid.ai', version: 'v1alpha1' },
    },
  })

  // Optional add-ons absent from the cluster must not block binding agents.
  const withoutOptionalCatalog = [
    row('ai', { bound: true, displayName: 'AI' }),
    row('edges', { bound: true, displayName: 'Edges' }),
    realAgents,
  ]
  assert.deepEqual(missingCatalogRequires(withoutOptionalCatalog, 'agents'), [])
  assert.deepEqual(resolveBindOrder(withoutOptionalCatalog, 'agents'), ['agents'])

  // Optional add-ons deployed but unbound must not be auto-bound when enabling agents.
  const withUnboundOptionals = [
    ...withoutOptionalCatalog,
    row('infrastructure', { bound: false, displayName: 'Infrastructure' }),
    row('code', { bound: false, displayName: 'Code' }),
  ]
  assert.deepEqual(missingCatalogRequires(withUnboundOptionals, 'agents'), [])
  assert.deepEqual(resolveBindOrder(withUnboundOptionals, 'agents'), ['agents'])

  const mounted = mountEmptyState({ initialAddons: withUnboundOptionals })
  assert.deepEqual(mounted.missingAgentsDeps.value, [])
  assert.equal(mounted.agentsBindBlockedReason.value, '')
  await mounted.enableAddon('agents')
  assert.deepEqual(mounted.fetchCalls.map(c => c.body.metadata.name), ['agents'])
})

test('DashboardHomeEmptyState renders centered layout without fake CLI install commands', () => {
  assert.match(emptyStateSource, /class="home-empty ambient-haze"/)
  assert.match(emptyStateSource, /Enable Agents for workspace home/)
  assert.match(emptyStateSource, /Connect via MCP/)
  assert.doesNotMatch(emptyStateSource, /railgrid addon install/)
})
