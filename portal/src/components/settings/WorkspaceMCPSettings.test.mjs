import assert from 'node:assert/strict'
import fs from 'node:fs'
import test from 'node:test'
import { parse, compileScript } from '@vue/compiler-sfc'
import ts from 'typescript'
import * as Vue from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'

const read = (rel) => fs.readFileSync(new URL(rel, import.meta.url), 'utf8')

function transpile(rel) {
  return ts.transpileModule(read(rel), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

const { descriptor } = parse(read('./WorkspaceMCPSettings.vue'))
const compiled = compileScript(descriptor, { id: 'workspace-mcp-settings' })
const componentCode = ts.transpileModule(compiled.content, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
}).outputText

const mcpApiExports = {}
new Function('require', 'exports', transpile('../../lib/mcpApi.ts'))(
  (id) => {
    if (id === './constants') return { TENANCY_API: '/services/tenancy' }
    throw new Error(`Unexpected mcpApi import: ${id}`)
  },
  mcpApiExports,
)

const rawClipboardExports = {}
new Function('exports', transpile('../../portalkit/clipboard.ts'))(rawClipboardExports)
const clipboardExports = {}
new Function('require', 'exports', transpile('../../portalkit/useClipboardFeedback.ts'))(
  (id) => {
    if (id === './clipboard') return rawClipboardExports
    if (id === 'vue') return Vue
    throw new Error(`Unexpected clipboard import: ${id}`)
  },
  clipboardExports,
)

const navExports = {}
new Function('exports', transpile('../../portalkit/navigation.ts'))(navExports)

function loadRoutes() {
  const routesExports = {}
  new Function('require', 'exports', transpile('../../router/routes.ts'))(
    (id) => {
      if (id === '@/portalkit/navigation') return navExports
      if (id === '@/pages/management/managementSections') return { managementSections: [] }
      throw new Error(`Unexpected routes import: ${id}`)
    },
    routesExports,
  )
  return routesExports.routes.map((r) =>
    r.component ? { ...r, component: { render: () => null } } : r,
  )
}

function mcpFixture(options = {}) {
  const cleanup = []
  const emitted = []
  const toasts = []
  const tracked = []
  const copyCalls = []
  let confirmResult = options.confirmResult ?? true
  const confirmCalls = []

  const tenant = Vue.reactive({
    orgUUID: options.orgUUID ?? 'org-1',
    activeWorkspace: options.workspace ?? {
      uuid: 'ws-1',
      displayName: 'platform-prod',
      clusterName: 'cluster-1',
      type: 'Workspace',
    },
  })
  const addonsStore = Vue.reactive({
    addons: options.catalog ?? [
      { name: 'edges', displayName: 'Edges' },
      { name: 'apps', displayName: 'Apps' },
    ],
  })

  const defaultFetch = async (url, init) => {
    const u = String(url)
    if (u.includes('/tokens') && (!init?.method || init.method === 'GET')) {
      return new Response(JSON.stringify({ items: [{ metadata: { name: 'existing-tok' }, spec: {}, status: {} }] }), { status: 200 })
    }
    if (u.includes('/services/mcp/')) {
      const body = JSON.parse(init.body)
      if (body.method === 'tools/list') {
        return new Response(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { tools: [] } }), { status: 200 })
      }
      return new Response(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { contents: [{ text: JSON.stringify({ addons: [] }) }] } }), { status: 200 })
    }
    return new Response('{}', { status: 200 })
  }
  const authFetchImpl = options.authFetch ?? defaultFetch
  const getBearerTokenImpl = options.getBearerToken ?? (async () => 'sess-token-123')

  const previousNavigator = Object.getOwnPropertyDescriptor(globalThis, 'navigator')
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true,
    value: {
      clipboard: {
        writeText: async (text) => { copyCalls.push(text) },
      },
    },
  })

  const modules = {
    vue: { ...Vue, onBeforeUnmount: (fn) => cleanup.push(fn) },
    'lucide-vue-next': {},
    '@/auth/session': { authFetch: authFetchImpl, getBearerToken: getBearerTokenImpl },
    '@/lib/mcpApi': mcpApiExports,
    '@/lib/apiOrigin': { apiOrigin: () => 'https://api.example' },
    '@/lib/tenancyApi': { statusMessage: async (r) => r.statusText || '' },
    '@/portalkit/confirm': { confirmDialog: async (opts) => { confirmCalls.push(opts); return confirmResult } },
    '@/portalkit/CopyValue.vue': { default: {} },
    '@/portalkit/InlineNotification.vue': { default: {} },
    '@/portalkit/ModalDialog.vue': { default: {} },
    '@/portalkit/ResourceSectionCard.vue': { default: {} },
    '@/portalkit/ResourceTable.vue': { default: {} },
    '@/portalkit/ResourceTableDeleteButton.vue': { default: {} },
    '@/portalkit/ResourceTimestamp.vue': { default: {} },
    '@/portalkit/StatusBadge.vue': { default: {} },
    '@/portalkit/Tabs.vue': { default: {} },
    '@/portalkit/toast': { toast: (...args) => toasts.push(args) },
    '@/portalkit/useClipboardFeedback': clipboardExports,
    '@/telemetry/track': { trackEvent: (...args) => tracked.push(args) },
    '@/stores/addons': { useAddonsStore: () => addonsStore },
    '@/stores/tenant': { useTenantStore: () => tenant },
  }

  const exports = {}
  new Function('require', 'exports', componentCode)((id) => {
    assert.ok(modules[id], `Unexpected import: ${id}`)
    return modules[id]
  }, exports)

  const scope = Vue.effectScope()
  const api = scope.run(() =>
    exports.default.setup({}, { expose() {}, emit: (...args) => emitted.push(args) }),
  )

  return {
    api,
    emitted,
    toasts,
    tracked,
    copyCalls,
    confirmCalls,
    tenant,
    setConfirmResult: (v) => { confirmResult = v },
    close() {
      cleanup.forEach((fn) => fn())
      scope.stop()
      if (previousNavigator === undefined) delete globalThis.navigator
      else Object.defineProperty(globalThis, 'navigator', previousNavigator)
    },
  }
}

const flush = async () => {
  await new Promise((resolve) => setTimeout(resolve, 0))
  await Vue.nextTick()
  await new Promise((resolve) => setTimeout(resolve, 0))
  await Vue.nextTick()
}

// ===== Structural & navigation contract checks =====

test('AccountAccessMenu no longer exposes MCP Access', () => {
  const source = read('../AccountAccessMenu.vue')
  assert.doesNotMatch(source, /MCP Access/)
  assert.doesNotMatch(source, /scopePath\('\/mcp'\)/)
  assert.doesNotMatch(source, /\bPlug\b/)
})

test('routes redirect legacy /mcp and valid workspace overview while rejecting non-UUID segments', async () => {
  const org = '11111111-1111-4111-8111-111111111111'
  const ws = '22222222-2222-4222-8222-222222222222'
  const router = createRouter({ history: createMemoryHistory(), routes: loadRoutes() })
  await router.push(`/${org}/${ws}/mcp?tab=tokens#mcp-tokens`)
  await router.isReady()
  assert.equal(router.currentRoute.value.name, 'settings-workspace-mcp')
  assert.equal(router.currentRoute.value.meta.telemetryName, 'mcp')
  assert.equal(router.currentRoute.value.path, `/${org}/${ws}/settings/workspaces/mcp`)
  assert.deepEqual(router.currentRoute.value.query, { tab: 'tokens' })
  assert.equal(router.currentRoute.value.hash, '#mcp-tokens')

  await router.push(`/${org}/settings/workspaces/${ws}`)
  assert.equal(router.currentRoute.value.name, 'settings-workspaces')
  assert.equal(router.currentRoute.value.path, `/${org}/${ws}/settings/workspaces`)

  for (const segment of ['mcp', 'members']) {
    await router.push(`/${org}/settings/workspaces/${segment}`)
    assert.equal(router.currentRoute.value.name, 'not-found')
  }
})

test('AppLayout settingsMode renders a fixed text-driven sidebar without competing pickers or ARIA issues', () => {
  const layout = read('../AppLayout.vue')
  assert.match(layout, /settingsMode\?:\s*boolean/)
  assert.match(layout, /settingsNavGroups\?:\s*readonly SettingsNavGroup\[\]/)
  assert.match(layout, /aria-label="Settings navigation"/)
  assert.match(layout, /:aria-label="narrow \? 'Navigation drawer' : undefined"/)
  assert.match(layout, /<span v-if="item\.alert" class="sr-only">, attention needed<\/span>/)
  const settingsBlock = layout.slice(layout.indexOf('v-if="isSettingsMode"'), layout.indexOf('v-else>'))
  assert.ok(settingsBlock.length > 0)
  assert.doesNotMatch(settingsBlock, /WorkspaceSwitcher/)
  assert.doesNotMatch(settingsBlock, /NavigationCustomizer/)
  assert.doesNotMatch(settingsBlock, /aria-label="Attention needed"/)
  assert.match(settingsBlock, /AccountAccessMenu/)
  assert.match(layout, /settingsTitle\?:\s*string/)
  assert.match(layout, /if \(layoutProps\.settingsTitle\) return layoutProps\.settingsTitle/)
  assert.match(layout, /layoutProps\.settingsNavGroups\?\.flatMap\(group => group\.items\)\.find\(item => item\.active\)/)
  assert.doesNotMatch(layout, /path === '\/settings\/organizations' && \(route\.query\.panel === 'billing'/)
})

test('useNavigationDock guards drag and keyboard handlers when forceLeftDock is active', () => {
  const dock = read('../../composables/useNavigationDock.ts')
  const matches = dock.match(/if \(mobileMode\.value \|\| forceLeftDock\.value\) return/g) ?? []
  assert.equal(matches.length, 2)
})

test('TenantSettingsPage aligns nav order, omits ephemeral counts, hides Addon MCP, handles billing probe state, and gates Open settings', () => {
  const source = read('../../pages/TenantSettingsPage.vue')
  const start = source.indexOf('const settingsNavGroups = computed')
  const end = source.indexOf('const pageTitle = computed', start)
  assert.ok(start >= 0 && end > start)
  const block = source.slice(start, end)
  const ids = [...block.matchAll(/id:\s*'(ws-[a-z]+|org-[a-z]+)'/g)].map((m) => m[1])
  assert.deepEqual(ids, ['ws-general', 'ws-members', 'ws-mcp', 'org-general', 'org-members', 'org-workspaces', 'org-billing'])
  assert.doesNotMatch(block, /\bcount:/)
  assert.match(block, /wsType !== 'Addon'/)
  assert.match(source, /v-if="row\.clusterName"[\s\S]{0,240}Open settings/)
  assert.match(source, /:organization-settings-path="scopePath\('\/settings\/organizations\/members'\)"/)
  assert.match(source, /const billingProbing = ref\(false\)/)
  assert.match(source, /const billingProbeError = ref\(''\)/)
  assert.match(source, /let lastBillingProbeKey = ''/)
  assert.match(source, /:settings-title="pageTitle"/)
  assert.match(source, /authSessionRevision\(\)/)
  assert.match(source, /\(billingProbing\.value \|\| billingInstalled\.value \|\| !!billingProbeError\.value\)/)
  assert.match(source, /useWorkspaceMcpHealth\(/)
  assert.doesNotMatch(source, /railgrid:\/\/workspace/)
})

test('WorkspaceMCPSettings protects minted secret modal, reuses readWorkspaceAddons, and avoids card eyebrows', () => {
  const source = read('./WorkspaceMCPSettings.vue')
  assert.match(source, /readWorkspaceAddons\(/)
  assert.match(source, /:dismissible="!minted"/)
  assert.match(source, /function toggleAddon\(/)
  assert.match(source, /:aria-expanded="isAddonOpen\(row\.addon\.name\)"/)
  assert.match(source, /Expand all/)
  assert.doesNotMatch(source, /\beyebrow=/)
})

// ===== Runtime behavioral tests =====

test('token name validation rejects invalid labels and duplicates', async () => {
  const f = mcpFixture()
  try {
    await flush()
    f.api.name.value = 'Bad_Name'
    assert.match(f.api.nameProblem.value, /Lowercase letters/)
    assert.equal(f.api.canCreate.value, false)

    f.api.name.value = 'existing-tok'
    assert.match(f.api.nameProblem.value, /exists/)
    assert.equal(f.api.canCreate.value, false)

    f.api.name.value = 'claude-laptop'
    assert.equal(f.api.nameProblem.value, '')
    assert.equal(f.api.canCreate.value, true)
  } finally {
    f.close()
  }
})

test('createToken reveals minted secret with all client formats and raw token', async () => {
  const created = []
  const f = mcpFixture({
    authFetch: async (url, init) => {
      const u = String(url)
      if (u.includes('/tokens') && init?.method === 'POST') {
        created.push({ metadata: { name: 'ci-bot' }, spec: { description: 'CI runner' }, status: {} })
        return new Response(JSON.stringify({
          metadata: { name: 'ci-bot' },
          spec: { description: 'CI runner' },
          status: { token: 'rg_tok_secret', identity: 'system:serviceaccount:default:ci-bot' },
        }), { status: 201 })
      }
      if (u.includes('/tokens')) {
        return new Response(JSON.stringify({ items: created }), { status: 200 })
      }
      return new Response(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { tools: [], contents: [{ text: '{"addons":[]}' }] } }), { status: 200 })
    },
  })
  try {
    await flush()
    f.api.openCreateModal()
    f.api.name.value = 'ci-bot'
    f.api.description.value = 'CI runner'
    await f.api.createToken()
    await flush()

    assert.equal(f.api.minted.value.name, 'ci-bot')
    assert.equal(f.api.minted.value.token, 'rg_tok_secret')
    assert.deepEqual(f.tracked, [['mcp_token_created']])

    f.api.modalClient.value = 'claude-desktop'
    assert.match(f.api.mintedSnippet.value, /"mcpServers"/)
    assert.match(f.api.mintedSnippet.value, /rg_tok_secret/)

    f.api.modalClient.value = 'codex'
    assert.match(f.api.mintedSnippet.value, /RAILGRID_MCP_TOKEN/)

    f.api.modalClient.value = 'raw'
    assert.equal(f.api.mintedSnippet.value, 'rg_tok_secret')
  } finally {
    f.close()
  }
})

test('revoke respects cancellation and surfaces network errors as toast without throwing', async () => {
  const f = mcpFixture({
    authFetch: async (url, init) => {
      if (init?.method === 'DELETE') throw new Error('network down')
      if (String(url).includes('/tokens')) {
        return new Response(JSON.stringify({ items: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { tools: [], contents: [{ text: '{"addons":[]}' }] } }), { status: 200 })
    },
  })
  try {
    await flush()
    f.setConfirmResult(false)
    await f.api.revoke({ name: 'bot-1', description: '', identity: '', createdBy: '', createdAt: '', token: '' })
    assert.equal(f.toasts.length, 0)

    f.setConfirmResult(true)
    await f.api.revoke({ name: 'bot-1', description: '', identity: '', createdBy: '', createdAt: '', token: '' })
    assert.equal(f.toasts.length, 1)
    assert.equal(f.toasts[0][0], 'error')
    assert.match(f.toasts[0][1], /network down/)
    assert.equal(f.api.deleting.value, '')
  } finally {
    f.close()
  }
})

test('loadInventory emits unreachableCount, auto-expands errors, and toggleAddon/toggleAllAddons/search work', async () => {
  const makeFetch = (addonsPayload) => async (url, init) => {
    if (String(url).includes('/tokens')) return new Response(JSON.stringify({ items: [] }), { status: 200 })
    const body = JSON.parse(init.body)
    if (body.method === 'tools/list') {
      return new Response(JSON.stringify({
        jsonrpc: '2.0',
        id: 1,
        result: { tools: [{ name: 'apps__list_projects', description: 'List projects' }] },
      }), { status: 200 })
    }
    return new Response(JSON.stringify({
      jsonrpc: '2.0',
      id: 1,
      result: { contents: [{ text: JSON.stringify({ addons: addonsPayload }) }] },
    }), { status: 200 })
  }

  // Case 1: One unreachable add-on auto-expands inspector and emits count 1
  const f = mcpFixture({
    authFetch: makeFetch([
      { name: 'apps', endpoint: 'https://a', tools: 1 },
      { name: 'edges', endpoint: 'https://e', error: 'connection refused', tools: 0 },
    ]),
  })
  try {
    await flush()
    assert.equal(f.api.toolsExpanded.value, true)
    assert.equal(f.api.isAddonOpen('edges'), true)
    assert.equal(f.api.isAddonOpen('apps'), false)
    assert.ok(f.emitted.some((e) => e[0] === 'unreachableCount' && e[1] === 1))

    f.api.toggleAddon('apps')
    assert.equal(f.api.isAddonOpen('apps'), true)
    assert.equal(f.api.allAddonsOpen.value, true)

    f.api.toggleAllAddons()
    assert.equal(f.api.isAddonOpen('apps'), false)
    assert.equal(f.api.isAddonOpen('edges'), false)

    f.api.toolsSearch.value = 'projects'
    assert.equal(f.api.isAddonOpen('apps'), true)
  } finally {
    f.close()
  }

  // Case 2: Single healthy add-on auto-expands itself without opening the top-level drawer
  const single = mcpFixture({
    authFetch: makeFetch([{ name: 'apps', endpoint: 'https://a', tools: 1 }]),
  })
  try {
    await flush()
    assert.equal(single.api.toolsExpanded.value, false)
    assert.equal(single.api.isAddonOpen('apps'), true)
    assert.equal(single.api.unreachableRows.value.length, 0)
  } finally {
    single.close()
  }
})

test('copySnippet aborts if user switches client tab while fetching bearer token', async () => {
  let resolveToken
  const f = mcpFixture({
    getBearerToken: () => new Promise((r) => { resolveToken = r }),
  })
  try {
    await flush()
    const pending = f.api.copySnippet()
    f.api.selectedClient.value = 'codex'
    resolveToken('tok-abc')
    await pending
    assert.equal(f.copyCalls.length, 0)
    assert.equal(f.tracked.length, 0)
  } finally {
    f.close()
  }
})

test('copySnippet falls back to placeholder on transient refresh error and aborts on AbortError', async () => {
  const transientErr = Object.assign(new Error('Refresh failed with status 503'), {
    name: 'TokenRefreshTransientError',
    transient: true,
  })
  const fTransient = mcpFixture({
    getBearerToken: async () => { throw transientErr },
  })
  try {
    await flush()
    await fTransient.api.copySnippet()
    assert.equal(fTransient.copyCalls.length, 1)
    assert.ok(fTransient.copyCalls[0].includes(mcpApiExports.TOKEN_PLACEHOLDER))
    assert.equal(fTransient.tracked.length, 1)
  } finally {
    fTransient.close()
  }

  const fAbort = mcpFixture({
    getBearerToken: async () => { throw new DOMException('The account has changed', 'AbortError') },
  })
  try {
    await flush()
    await fAbort.api.copySnippet()
    assert.equal(fAbort.copyCalls.length, 0)
    assert.equal(fAbort.tracked.length, 0)
  } finally {
    fAbort.close()
  }
})

test('add-ons can be collapsed during active search and reset when search changes', async () => {
  const f = mcpFixture({
    authFetch: async (url, init) => {
      if (String(url).includes('/tokens')) return new Response(JSON.stringify({ items: [] }), { status: 200 })
      const body = JSON.parse(init.body)
      if (body.method === 'tools/list') {
        return new Response(JSON.stringify({
          jsonrpc: '2.0',
          id: 1,
          result: {
            tools: [
              { name: 'apps__list_projects', description: 'List projects' },
              { name: 'edges__list_edges', description: 'List edges' },
            ],
          },
        }), { status: 200 })
      }
      return new Response(JSON.stringify({
        jsonrpc: '2.0',
        id: 1,
        result: {
          contents: [{
            text: JSON.stringify({
              addons: [
                { name: 'apps', endpoint: 'https://a', tools: 1 },
                { name: 'edges', endpoint: 'https://e', tools: 1 },
              ],
            }),
          }],
        },
      }), { status: 200 })
    },
  })
  try {
    await flush()
    f.api.toolsSearch.value = 'list'
    await Vue.nextTick()
    assert.equal(f.api.isAddonOpen('apps'), true)
    assert.equal(f.api.isAddonOpen('edges'), true)

    f.api.toggleAddon('apps')
    assert.equal(f.api.isAddonOpen('apps'), false)
    assert.equal(f.api.isAddonOpen('edges'), true)

    f.api.toolsSearch.value = 'projects'
    await Vue.nextTick()
    assert.equal(f.api.isAddonOpen('apps'), true)
  } finally {
    f.close()
  }
})

test('loadInventory refresh preserves manual collapse and auto-expands only newly unreachable add-ons', async () => {
  let addonsPayload = [
    { name: 'apps', endpoint: 'https://a', tools: 1 },
  ]
  const f = mcpFixture({
    authFetch: async (url, init) => {
      if (String(url).includes('/tokens')) return new Response(JSON.stringify({ items: [] }), { status: 200 })
      const body = JSON.parse(init.body)
      if (body.method === 'tools/list') {
        return new Response(JSON.stringify({
          jsonrpc: '2.0',
          id: 1,
          result: { tools: [{ name: 'apps__list_projects', description: 'List projects' }] },
        }), { status: 200 })
      }
      return new Response(JSON.stringify({
        jsonrpc: '2.0',
        id: 1,
        result: { contents: [{ text: JSON.stringify({ addons: addonsPayload }) }] },
      }), { status: 200 })
    },
  })
  try {
    await flush()
    // Single add-on auto-expands on initial load
    assert.equal(f.api.isAddonOpen('apps'), true)

    // User manually collapses it and refreshes — stays collapsed
    f.api.toggleAddon('apps')
    assert.equal(f.api.isAddonOpen('apps'), false)
    await f.api.loadInventory()
    assert.equal(f.api.isAddonOpen('apps'), false)

    // Existing unreachable add-on manually collapsed stays collapsed on refresh
    addonsPayload = [{ name: 'apps', endpoint: 'https://a', error: 'timeout', tools: 0 }]
    await f.api.loadInventory()
    assert.equal(f.api.toolsExpanded.value, true)
    assert.equal(f.api.isAddonOpen('apps'), true)

    f.api.toggleAddon('apps')
    f.api.toolsExpanded.value = false
    await f.api.loadInventory()
    assert.equal(f.api.toolsExpanded.value, false)
    assert.equal(f.api.isAddonOpen('apps'), false)

    // Newly unreachable add-on auto-expands
    addonsPayload = [
      { name: 'apps', endpoint: 'https://a', error: 'timeout', tools: 0 },
      { name: 'edges', endpoint: 'https://e', error: 'refused', tools: 0 },
    ]
    await f.api.loadInventory()
    assert.equal(f.api.toolsExpanded.value, true)
    assert.equal(f.api.isAddonOpen('edges'), true)
    assert.equal(f.api.isAddonOpen('apps'), false)
  } finally {
    f.close()
  }
})

test('createToken clears creating immediately so Done closes modal while background loadTokens is pending', async () => {
  let resolveList
  let listCalls = 0
  const f = mcpFixture({
    authFetch: async (url, init) => {
      const u = String(url)
      if (u.includes('/tokens') && init?.method === 'POST') {
        return new Response(JSON.stringify({
          metadata: { name: 'fast-tok' },
          spec: {},
          status: { token: 'rg_tok_fast', identity: 'system:serviceaccount:default:fast-tok' },
        }), { status: 201 })
      }
      if (u.includes('/tokens')) {
        listCalls += 1
        if (listCalls === 1) return new Response(JSON.stringify({ items: [] }), { status: 200 })
        return new Promise((resolve) => { resolveList = resolve })
      }
      return new Response(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { tools: [], contents: [{ text: '{"addons":[]}' }] } }), { status: 200 })
    },
  })
  try {
    await flush()
    f.api.openCreateModal()
    f.api.name.value = 'fast-tok'
    await f.api.createToken()
    assert.equal(f.api.minted.value.name, 'fast-tok')
    assert.equal(f.api.creating.value, false)
    assert.equal(f.api.createModalOpen.value, true)

    f.api.closeCreateModal()
    assert.equal(f.api.createModalOpen.value, false)
    assert.equal(f.api.minted.value, null)

    resolveList(new Response(JSON.stringify({ items: [] }), { status: 200 }))
    await flush()
  } finally {
    f.close()
  }
})

test('revoke clears deleting immediately while background loadTokens is pending', async () => {
  let resolveList
  let listCalls = 0
  const f = mcpFixture({
    authFetch: async (url, init) => {
      const u = String(url)
      if (u.includes('/tokens') && init?.method === 'DELETE') {
        return new Response(null, { status: 204 })
      }
      if (u.includes('/tokens')) {
        listCalls += 1
        if (listCalls === 1) return new Response(JSON.stringify({ items: [] }), { status: 200 })
        return new Promise((resolve) => { resolveList = resolve })
      }
      return new Response(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { tools: [], contents: [{ text: '{"addons":[]}' }] } }), { status: 200 })
    },
  })
  try {
    await flush()
    f.setConfirmResult(true)
    await f.api.revoke({ name: 'old-tok', description: '', identity: '', createdBy: '', createdAt: '', token: '' })
    assert.equal(f.api.deleting.value, '')
    assert.equal(f.toasts.length, 1)
    assert.equal(f.toasts[0][0], 'ok')

    resolveList(new Response(JSON.stringify({ items: [] }), { status: 200 }))
    await flush()
  } finally {
    f.close()
  }
})
