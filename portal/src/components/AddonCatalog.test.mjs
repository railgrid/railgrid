// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { compileStyle } from '@vue/compiler-sfc'
import ts from 'typescript'
import { createServer } from 'vite'
import { computed, nextTick, reactive, ref, watch } from 'vue'

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-addon-catalog-test-v2'),
  configFile: false,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  optimizeDeps: { noDiscovery: true },
  root: new URL('../../', import.meta.url).pathname,
  server: { middlewareMode: true, hmr: false },
})
const {
  ADDON_CATEGORIES,
  addonTint,
  buildAddonMenuItems,
  categoryForAddon,
  groupAddonsByCategory,
  selectFeaturedAddons,
} = await vite.ssrLoadModule('/src/lib/addonsCatalog.ts')
const { addonBindingsURL, bindAddonRequest } = await vite.ssrLoadModule('/src/lib/extensionsApi.ts')
const { groupTools, jsonRPC, mcpEndpointPath, parseJSONRPC } = await vite.ssrLoadModule('/src/lib/mcpApi.ts')
test.after(() => vite.close())

function splitSFC(url) {
  const source = readFileSync(new URL(url, import.meta.url), 'utf8')
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const templateStart = source.indexOf('<template>')
  const templateEnd = source.lastIndexOf('</template>')
  const template = templateStart >= 0 && templateEnd > templateStart ? source.slice(templateStart, templateEnd + 11) : ''
  const compiled = ts.transpileModule(script.replace(/^import .*$/gm, ''), {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText
  return { source, script, template, compiled }
}

const logoSFC = splitSFC('./AddonLogo.vue')
const catalogSFC = splitSFC('./AddonCatalog.vue')
const enabledSFC = splitSFC('./addons/AddonsEnabledView.vue')
const heroSFC = splitSFC('./addons/AddonsFeaturedHero.vue')
const contractSFC = splitSFC('./AddonContract.vue')
const dialogSFC = splitSFC('./CreateAddonDialog.vue')

test('AddonLogo renders safe base64 SVGs via currentColor mask across expanded sizes, frameless, and tints', () => {
  assert.match(logoSFC.script, /xs:\s*\{\s*frame:\s*'h-4 w-4'/)
  assert.match(logoSFC.script, /sm:\s*\{\s*frame:\s*'h-8 w-8'/)
  assert.match(logoSFC.script, /md:\s*\{\s*frame:\s*'h-10 w-10'/)
  assert.match(logoSFC.script, /row:\s*\{\s*frame:\s*'h-11 w-11'/)
  assert.match(logoSFC.script, /lg:\s*\{\s*frame:\s*'h-14 w-14'/)
  assert.match(logoSFC.script, /hero:\s*\{\s*frame:\s*'h-7 w-7 sm:h-8 sm:w-8'/)
  assert.match(logoSFC.script, /frameless:\s*false/)
  assert.match(logoSFC.script, /TINT_VARS:\s*Record<AddonTint/)
  assert.match(logoSFC.source, /\.addon-logo__mask[\s\S]*background-color:\s*currentColor/)

  const mountMask = (logo, overrides = {}) => {
    const props = reactive({ logo, size: 'sm', active: true, frameless: false, tint: undefined, ...overrides })
    const res = new Function(
      'computed', 'Blocks', 'withDefaults', 'defineProps',
      `${logoSFC.compiled}
      return { mask, sizeClasses, tintVars }`,
    )(computed, {}, v => v, () => props)
    return {
      mask: res.mask.value,
      sizeClasses: res.sizeClasses.value,
      tintVars: res.tintVars.value,
    }
  }

  assert.equal(mountMask('data:image/svg+xml;base64,PHN2Zy8+').mask, 'url("data:image/svg+xml;base64,PHN2Zy8+")')
  assert.equal(mountMask('data:image/png;base64,iVBORw0=').mask, '')
  assert.equal(mountMask('data:image/svg+xml;utf8,<svg></svg>').mask, '')
  assert.equal(mountMask('').mask, '')

  assert.equal(mountMask('', { size: 'hero', frameless: true, tint: 'violet' }).sizeClasses.frame, 'h-7 w-7 sm:h-8 sm:w-8')
  assert.equal(mountMask('', { size: 'row', tint: 'emerald' }).sizeClasses.frame, 'h-11 w-11')
  assert.deepEqual(mountMask('', { tint: 'sky' }).tintVars, {
    fg: 'var(--addon-tint-sky)',
    bg: 'var(--addon-tint-sky-bg)',
  })
})

test('AddonCatalog uses ResourcePage, segmented switcher, Featured hero, 2-col shelves, Detail & Enabled views, and dependency guards', () => {
  assert.match(catalogSFC.template, /<ResourcePage[\s\S]*:loaded="loaded"[\s\S]*:loading="loading"[\s\S]*:error="error \|\| null"[\s\S]*:stale="loaded && !!error"[\s\S]*retryable/)
  assert.match(catalogSFC.template, /<Tabs[\s\S]*mode="tablist"[\s\S]*aria-label="Add-on views"/)
  assert.match(catalogSFC.template, /<AddonsFeaturedHero\b/)
  assert.match(catalogSFC.template, /<AddonDetailView\b/)
  assert.match(catalogSFC.template, /<AddonsEnabledView\b/)
  assert.match(catalogSFC.template, /<AddonLogo :logo="addon\.logo" size="md" :tint="addonTint\(addon\)" :active="addon\.bound" \/>/)
  assert.match(catalogSFC.template, /<StatusBadge v-if="addon\.bound" status="Enabled" tone="success" \/>/)
  assert.match(catalogSFC.template, /<ul class="grid grid-cols-1 gap-x-8 gap-y-1 md:grid-cols-2">/)
  assert.match(catalogSFC.template, /<ActionMenu[\s\S]*v-if="addon\.bound"[\s\S]*orientation="vertical"[\s\S]*quiet/)
  assert.doesNotMatch(catalogSFC.template, /addon-card-link/)
  assert.match(catalogSFC.template, /<ListFilter\b/)
  assert.match(catalogSFC.template, /:aria-controls="filtersOpen \? 'addon-catalog-filter-menu' : undefined"/)
  assert.match(catalogSFC.template, /id="addon-catalog-filter-menu"[\s\S]*role="menu"[\s\S]*aria-label="Filter add-ons"[\s\S]*role="menuitemcheckbox"/)
  assert.match(catalogSFC.template, /@keydown="onFilterTriggerKeydown"/)
  assert.match(catalogSFC.template, /@keydown="onFilterMenuKeydown"/)
  assert.match(catalogSFC.source, /\.addon-catalog-search::-webkit-search-cancel-button[\s\S]*appearance:\s*none/)
  assert.match(catalogSFC.script, /if \(!clusterName\.value \|\| boundAddons\.value\.length === 0\) \{\s*toolsRequestID \+= 1/)
  assert.match(catalogSFC.script, /if \(!confirmed \|\| busy\.value \|\| props\.orgUUID !== orgUUID \|\| props\.workspaceUUID !== workspaceUUID\) return/)
  assert.match(catalogSFC.script, /Could not bind \$\{addon\.displayName\}\./)
  assert.match(catalogSFC.script, /Could not disable \$\{addon\.displayName\}\./)
  assert.match(catalogSFC.template, /<Lock class="h-4 w-4"/)
  assert.doesNotMatch(catalogSFC.template, /Create add-on/)
  assert.doesNotMatch(catalogSFC.template, /:aria-label="`Disable \$\{addon\.displayName\}`"/)

  const storeRefs = {
    addons: ref([
      { name: 'ai', displayName: 'AI', bound: true, hasUI: true, requires: [], description: '', logo: '', docsURL: '', exportName: 'ai.providers.railgrid.ai', api: { group: '', version: '' }, resourceRoutes: [], pages: [] },
      { name: 'edges', displayName: 'Edges', bound: false, hasUI: true, requires: [], description: '', logo: '', docsURL: '', exportName: 'edges.providers.railgrid.ai', api: { group: '', version: '' }, resourceRoutes: [], pages: [] },
      { name: 'agents', displayName: 'Agents', bound: false, hasUI: true, requires: ['ai', 'edges'], description: '', logo: '', docsURL: '', exportName: 'agents.providers.railgrid.ai', api: { group: '', version: '' }, resourceRoutes: [], pages: [] },
    ]),
    loading: ref(false),
    loaded: ref(true),
    error: ref(''),
  }
  const route = reactive({ query: {} })
  const res = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch', 'storeToRefs',
    'useRoute', 'useRouter',
    'Blocks', 'Check', 'ListFilter', 'Loader2', 'Lock', 'Plus', 'Search', 'X',
    'authFetch', 'AddonLogo', 'AddonDetailView', 'AddonsEnabledView', 'AddonsFeaturedHero', 'CreateAddonDialog',
    'useScopedNavigation', 'ADDON_CATEGORIES', 'addonTint', 'buildAddonMenuItems', 'categoryForAddon', 'groupAddonsByCategory',
    'addonBindingsURL', 'bindAddonRequest', 'groupTools', 'jsonRPC', 'mcpEndpointPath', 'parseJSONRPC',
    'statusMessage', 'confirmDialog', 'ActionMenu', 'ResourcePage', 'StatusBadge', 'Tabs', 'toast',
    'useAddonsStore', 'useTenantStore', 'defineProps',
    `${catalogSFC.compiled}
    return { missingRequiresByName, boundDependentsByName, bindBlockedReason, unbindBlockedReason }`,
  )(
    computed, async () => {}, () => {}, () => {}, ref, watch, () => storeRefs,
    () => route, () => ({ push: async () => {} }),
    {}, {}, {}, {}, {}, {}, {}, {},
    async () => new Response(), {}, {}, {}, {}, {},
    () => ({ scopePath: p => p }), [], () => 'violet', () => [], () => ({ id: 'other' }), () => [],
    () => '', () => ({}), () => [], () => ({}), () => '', () => ({}),
    async () => '', async () => true, {}, {}, {}, {}, () => {},
    () => ({ load: async () => {} }),
    () => ({ activeWorkspace: { role: 'admin', clusterName: '' }, activeOrg: { role: 'admin' } }),
    () => ({ orgUUID: 'org-1', workspaceUUID: 'ws-1' }),
  )

  const ai = storeRefs.addons.value[0]
  const agents = storeRefs.addons.value[2]
  assert.deepEqual(res.missingRequiresByName.value.agents, ['Edges'])
  assert.equal(res.bindBlockedReason(agents), 'Bind Edges first')
  assert.equal(res.unbindBlockedReason(ai), undefined)

  // Binding Edges unblocks Agents; binding Agents blocks unbinding AI.
  storeRefs.addons.value[1].bound = true
  assert.deepEqual(res.missingRequiresByName.value.agents, [])
  assert.equal(res.bindBlockedReason(agents), undefined)

  storeRefs.addons.value[2].bound = true
  assert.deepEqual(res.boundDependentsByName.value.ai, ['Agents'])
  assert.equal(res.unbindBlockedReason(ai), 'Unbind Agents first')

  // Unbinding Agents unblocks AI.
  storeRefs.addons.value[2].bound = false
  assert.equal(res.unbindBlockedReason(ai), undefined)
})

const modalDialogSFC = splitSFC('../portalkit/ModalDialog.vue')

test('AddonContract reuses AddonLogo and CreateAddonDialog uses valid k-btn--ghost recipe', () => {
  assert.match(contractSFC.template, /<AddonLogo :logo="form\.logo" size="lg" active \/>/)
  assert.match(dialogSFC.template, /class="k-btn k-btn--ghost" :disabled="busy"/)
  assert.doesNotMatch(dialogSFC.template, /k-btn--secondary/)
  assert.match(dialogSFC.template, /:dismissible="!busy"/)
  assert.match(modalDialogSFC.template, /@cancel="onCancel"/)
})

function mountCatalogHarness(options = {}) {
  const initialAddons = options.addons ?? [
    { name: 'ai', displayName: 'AI', bound: true, hasUI: false, requires: [], description: 'Shared model access', logo: '', docsURL: '', exportName: 'ai.railgrid.ai', api: { group: '', version: '' }, resourceRoutes: [], pages: [] },
    { name: 'edges', displayName: 'Edges', bound: false, hasUI: true, requires: [], description: 'Connect clusters', logo: '', docsURL: '', exportName: 'edges.railgrid.ai', api: { group: 'edges.railgrid.ai', version: 'v1alpha1' }, resourceRoutes: [], pages: [] },
    { name: 'agents', displayName: 'Agents', bound: false, hasUI: true, requires: ['ai', 'edges'], description: 'Autonomous agents', logo: '', docsURL: '', exportName: 'agents.railgrid.ai', api: { group: 'agents.railgrid.ai', version: 'v1alpha1' }, resourceRoutes: [], pages: [] },
    { name: 'code', displayName: 'Code', bound: true, hasUI: true, requires: [], description: 'GitHub repositories', logo: '', docsURL: '', exportName: 'code.railgrid.ai', api: { group: 'code.railgrid.ai', version: 'v1alpha1' }, resourceRoutes: [], pages: [] },
  ]
  const storeRefs = {
    addons: ref(initialAddons),
    loading: ref(false),
    loaded: ref(true),
    error: ref(''),
  }
  const props = reactive({
    orgUUID: 'org-1',
    workspaceUUID: 'ws-1',
  })
  const tenant = reactive({
    activeWorkspace: { role: 'admin', clusterName: 'cluster-1' },
    activeOrg: { role: 'admin', workspaceCreation: 'admins' },
  })
  const route = reactive({ query: { ...(options.query ?? {}) } })
  const pushed = []
  const toasts = []
  const fetchCalls = []

  const authFetch = options.authFetch ?? (async (url, init) => {
    fetchCalls.push({ url, init })
    if (String(url).includes('/services/mcp/')) {
      return new Response(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { tools: [] } }), { status: 200 })
    }
    return new Response('{}', { status: 200 })
  })
  const confirmDialog = options.confirmDialog ?? (async () => true)
  const loadImpl = options.loadImpl ?? (async () => {})

  const res = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch', 'storeToRefs',
    'useRoute', 'useRouter',
    'Blocks', 'Check', 'ListFilter', 'Loader2', 'Lock', 'Plus', 'Search', 'X',
    'authFetch', 'AddonLogo', 'AddonDetailView', 'AddonsEnabledView', 'AddonsFeaturedHero', 'CreateAddonDialog',
    'useScopedNavigation', 'ADDON_CATEGORIES', 'addonTint', 'buildAddonMenuItems', 'categoryForAddon', 'groupAddonsByCategory',
    'addonBindingsURL', 'bindAddonRequest', 'groupTools', 'jsonRPC', 'mcpEndpointPath', 'parseJSONRPC',
    'statusMessage', 'confirmDialog', 'ActionMenu', 'ResourcePage', 'StatusBadge', 'toast',
    'useAddonsStore', 'useTenantStore', 'defineProps',
    `${catalogSFC.compiled}
    return {
      search, filtersOpen, selectedCategory, selectedStatus,
      filteredAddons, catalogShelves, detailName, selectedAddon,
      busy, toolsByAddon,
      toggleCategoryFilter, toggleStatusFilter, resetPopoverFilters, clearCatalogFilters,
      bind, unbind, openDetail, closeDetail, selectTab,
    }`,
  )(
    computed, nextTick, () => {}, () => {}, ref, watch, () => storeRefs,
    () => route, () => ({ push: async (arg) => { pushed.push(arg); if (arg?.query) route.query = arg.query } }),
    {}, {}, {}, {}, {}, {}, {}, {},
    async (url, init) => authFetch(url, init), {}, {}, {}, {}, {},
    () => ({ scopePath: p => p }), ADDON_CATEGORIES, addonTint, buildAddonMenuItems, categoryForAddon, groupAddonsByCategory,
    addonBindingsURL, bindAddonRequest, groupTools, jsonRPC, mcpEndpointPath, parseJSONRPC,
    async (resp) => resp.statusText || '', confirmDialog, {}, {}, {}, (kind, message) => toasts.push({ kind, message }),
    () => ({ load: loadImpl }),
    () => tenant,
    () => props,
  )

  return { res, props, tenant, route, storeRefs, pushed, toasts, fetchCalls }
}

test('AddonCatalog filters by category, status, and search, and resolves ?detail= deep links safely', async () => {
  const { res, route, storeRefs } = mountCatalogHarness({ query: { detail: 'agents' } })

  assert.equal(res.detailName.value, 'agents')
  assert.equal(res.selectedAddon.value?.name, 'agents')

  route.query = { detail: 'does-not-exist' }
  assert.equal(res.detailName.value, 'does-not-exist')
  assert.equal(res.selectedAddon.value, null)

  route.query = { detail: '../bad/path' }
  assert.equal(res.detailName.value, '')
  assert.equal(res.selectedAddon.value, null)

  // Category & status filtering
  res.toggleCategoryFilter('developer')
  assert.deepEqual(res.filteredAddons.value.map(a => a.name), ['code'])
  assert.deepEqual(res.catalogShelves.value.map(s => s.id), ['developer'])

  res.toggleStatusFilter('available')
  assert.equal(res.filteredAddons.value.length, 0)

  res.resetPopoverFilters()
  assert.equal(res.filteredAddons.value.length, 4)

  res.toggleStatusFilter('enabled')
  assert.deepEqual(res.filteredAddons.value.map(a => a.name), ['ai', 'code'])

  res.search.value = 'github'
  assert.deepEqual(res.filteredAddons.value.map(a => a.name), ['code'])

  await res.clearCatalogFilters()
  assert.equal(res.search.value, '')
  assert.equal(res.selectedCategory.value, 'all')
  assert.equal(res.selectedStatus.value, 'all')

  // Removing the active category from addons resets selectedCategory back to 'all'.
  res.toggleCategoryFilter('developer')
  assert.equal(res.selectedCategory.value, 'developer')
  storeRefs.addons.value = storeRefs.addons.value.filter(a => a.name !== 'code')
  await nextTick()
  assert.equal(res.selectedCategory.value, 'all')
})

test('AddonCatalog fences bind/unbind across workspace switches, surfaces fetch errors, and avoids duplicate tools/list calls', async () => {
  // 1. Workspace change while confirmDialog is open aborts unbind without sending DELETE.
  let resolveConfirm
  const deleteCalls = []
  const h1 = mountCatalogHarness({
    confirmDialog: () => new Promise((resolve) => { resolveConfirm = resolve }),
    authFetch: async (url, init) => {
      if (init?.method === 'DELETE') deleteCalls.push({ url, init })
      return new Response('{}', { status: 200 })
    },
  })
  const ai = h1.storeRefs.addons.value[0]
  const unbindPromise = h1.res.unbind(ai)
  h1.props.workspaceUUID = 'ws-2'
  await nextTick()
  resolveConfirm(true)
  await unbindPromise
  assert.equal(deleteCalls.length, 0)

  // 2. Workspace change while bind authFetch is in flight suppresses stale success toast/reload and clears busy.
  let resolveBindFetch
  let bindReloads = 0
  const h2 = mountCatalogHarness({
    loadImpl: async () => { bindReloads += 1 },
    authFetch: async (url, init) => {
      if (String(url).includes('/services/mcp/')) {
        return new Response(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { tools: [] } }), { status: 200 })
      }
      return new Promise((resolve) => { resolveBindFetch = resolve })
    },
  })
  const edges = h2.storeRefs.addons.value[1]
  const bindPromise = h2.res.bind(edges)
  assert.equal(h2.res.busy.value, 'edges')
  h2.props.workspaceUUID = 'ws-2'
  await nextTick()
  assert.equal(h2.res.busy.value, '')
  const reloadsBeforeResolve = bindReloads
  resolveBindFetch(new Response('{}', { status: 200 }))
  await bindPromise
  assert.equal(h2.toasts.length, 0)
  assert.equal(bindReloads, reloadsBeforeResolve)

  // 3. Network failure in bind shows error toast and clears busy.
  const h3 = mountCatalogHarness({
    authFetch: async (url) => {
      if (String(url).includes('/services/mcp/')) {
        return new Response(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { tools: [] } }), { status: 200 })
      }
      throw new Error('network down')
    },
  })
  await h3.res.bind(h3.storeRefs.addons.value[1])
  assert.equal(h3.res.busy.value, '')
  assert.deepEqual(h3.toasts, [{ kind: 'error', message: 'network down' }])

  // 4. Successful bind changing boundAddons triggers exactly one tools/list POST (via watcher), not two.
  const mcpCallsAfterInitial = []
  let mounted = false
  const h4 = mountCatalogHarness({
    authFetch: async (url) => {
      if (String(url).includes('/services/mcp/')) {
        if (mounted) mcpCallsAfterInitial.push(url)
        return new Response(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { tools: [] } }), { status: 200 })
      }
      return new Response('{}', { status: 200 })
    },
    loadImpl: async () => {
      if (!mounted) return
      h4.storeRefs.addons.value = h4.storeRefs.addons.value.map(a => a.name === 'edges' ? { ...a, bound: true } : a)
    },
  })
  mounted = true
  await h4.res.bind(h4.storeRefs.addons.value[1])
  await nextTick()
  assert.equal(mcpCallsAfterInitial.length, 1)
})

test('AddonsEnabledView routes addon vs non-addon tools safely and restores section accordions after search', async () => {
  const emitted = []
  const pushed = []
  const props = reactive({
    boundAddons: [
      { name: 'agents', displayName: 'Agents', bound: true, hasUI: true, requires: [], description: '', logo: '', docsURL: '', exportName: 'agents.railgrid.ai', api: { group: '', version: '' }, resourceRoutes: [], pages: [] },
    ],
    orgUUID: 'org-1',
    workspaceUUID: 'ws-1',
    clusterName: 'cluster-1',
    canBind: true,
    canCreate: true,
    busy: '',
    unbindBlockedReason: () => undefined,
    openPath: a => `/addons/${a.name}`,
    toolsByAddon: new Map([
      ['agents', [{ name: 'agents__run', description: 'Run an agent' }]],
      ['orphan', [{ name: 'orphan__ping', description: 'Unbound tool' }]],
      ['', [{ name: 'workspace_info', description: 'Built-in tool' }]],
    ]),
    toolsLoading: false,
    toolsError: '',
  })

  const res = new Function(
    'computed', 'onMounted', 'ref', 'watch',
    'useRouter',
    'ChevronDown', 'KeyRound', 'Plug', 'Plus', 'Search', 'Wrench', 'X',
    'authFetch', 'AddonLogo', 'useScopedNavigation', 'addonTint', 'buildAddonMenuItems',
    'mcpEndpointURL', 'tokenRow', 'tokensURL', 'statusMessage',
    'ActionMenu', 'InlineNotification', 'StatusBadge', 'toast', 'useClipboardFeedback',
    'defineProps', 'defineEmits',
    `${enabledSFC.compiled}
    return {
      searchQuery, searchActive, allActiveTools,
      isAddonsOpen, isToolsOpen, isMcpOpen,
      toggleSection, openToolEntry,
    }`,
  )(
    computed, () => {}, ref, watch,
    () => ({ push: async p => pushed.push(p) }),
    {}, {}, {}, {}, {}, {}, {},
    async () => new Response('{"items":[]}', { status: 200 }), {}, () => ({ scopePath: p => p }), addonTint, buildAddonMenuItems,
    () => 'https://example/mcp', r => r, () => '/tokens', async () => '',
    {}, {}, {}, () => {}, () => ({ copy: async () => true }),
    () => props, () => (event, ...args) => emitted.push({ event, args }),
  )

  const byTool = new Map(res.allActiveTools.value.map(entry => [entry.tool.name, entry]))
  assert.equal(byTool.get('agents__run')?.hasAddon, true)
  assert.equal(byTool.get('orphan__ping')?.hasAddon, false)
  assert.equal(byTool.get('workspace_info')?.hasAddon, false)

  res.openToolEntry(byTool.get('agents__run'))
  res.openToolEntry(byTool.get('orphan__ping'))
  assert.deepEqual(emitted, [{ event: 'openDetail', args: ['agents', 'tools'] }])
  assert.deepEqual(pushed, ['/settings/workspaces/mcp'])

  // Search auto-expands sections, still allows collapsing while searching, and restores pre-search state on clear.
  assert.equal(res.isAddonsOpen.value, true)
  assert.equal(res.isToolsOpen.value, false)
  assert.equal(res.isMcpOpen.value, false)

  res.searchQuery.value = 'run'
  await nextTick()
  assert.equal(res.isAddonsOpen.value, true)
  assert.equal(res.isToolsOpen.value, true)
  assert.equal(res.isMcpOpen.value, true)

  res.toggleSection('tools')
  assert.equal(res.isToolsOpen.value, false)

  res.searchQuery.value = ''
  await nextTick()
  assert.equal(res.isAddonsOpen.value, true)
  assert.equal(res.isToolsOpen.value, false)
  assert.equal(res.isMcpOpen.value, false)
})

test('AddonsFeaturedHero carousel auto-rotates, wraps manually, pauses on hover/keyboard-focus/visibility/reduced-motion/busy, handles edge cases, and cleans up', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout', 'Date'] })
  let mountedCb
  let unmountedCb
  let motionChangeCb
  const origDocument = globalThis.document
  const origWindow = globalThis.window
  const docListeners = new Map()
  const mockDoc = {
    hidden: false,
    activeElement: null,
    addEventListener: (ev, cb) => docListeners.set(ev, cb),
    removeEventListener: (ev) => docListeners.delete(ev),
  }
  const mockMediaQuery = {
    matches: false,
    addEventListener: (ev, cb) => { if (ev === 'change') motionChangeCb = cb },
    removeEventListener: (ev) => { if (ev === 'change') motionChangeCb = undefined },
  }
  globalThis.document = mockDoc
  globalThis.window = { matchMedia: () => mockMediaQuery }

  try {
    const props = reactive({
      addons: [
        { name: 'agents', displayName: 'Agents', bound: true, hasUI: true, requires: [], description: 'Agents desc', logo: '', docsURL: '', exportName: '', api: { group: '', version: '' }, resourceRoutes: [], pages: [] },
        { name: 'edges', displayName: 'Edges', bound: false, hasUI: true, requires: [], description: 'Edges desc', logo: '', docsURL: '', exportName: '', api: { group: '', version: '' }, resourceRoutes: [], pages: [] },
        { name: 'code', displayName: 'Code', bound: false, hasUI: true, requires: [], description: 'Code desc', logo: '', docsURL: '', exportName: '', api: { group: '', version: '' }, resourceRoutes: [], pages: [] },
      ],
      canBind: true,
      busy: '',
      bindBlockedReason: () => undefined,
      openPath: a => `/addons/${a.name}`,
    })

    const res = new Function(
      'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'useId', 'watch',
      'ArrowRight', 'ChevronLeft', 'ChevronRight', 'Loader2', 'Lock', 'Pause', 'Play', 'Plus',
      'AddonLogo', 'addonTint', 'categoryForAddon', 'selectFeaturedAddons', 'StatusBadge',
      'defineProps', 'defineEmits', 'defineExpose',
      `${heroSFC.compiled}
      return {
        heroEl, slidePanelId, hasMultiple, featured, active, activeIndex, selectedName, slideGeneration, isPaused, userPaused, manualAnnouncement,
        selectSlide, stepSlide, toggleUserPause, onSegmentKeydown, onMouseEnter, onMouseLeave, onFocusIn, onFocusOut,
      }`,
    )(
      computed, nextTick, (cb) => { unmountedCb = cb }, (cb) => { mountedCb = cb }, ref, () => 'panel-test-id', watch,
      {}, {}, {}, {}, {}, {}, {}, {},
      {}, addonTint, categoryForAddon, selectFeaturedAddons, {},
      () => props, () => () => {}, () => {},
    )

    // Pre-mount watcher must not start auto-rotation timer.
    assert.equal(res.slidePanelId, 'panel-test-id')
    t.mock.timers.tick(12000)
    await nextTick()
    assert.equal(res.selectedName.value, 'agents')

    mountedCb?.()
    assert.equal(res.selectedName.value, 'agents')
    assert.equal(res.isPaused.value, false)

    // Auto-advances after 6000ms cadence.
    t.mock.timers.tick(6000)
    await nextTick()
    assert.equal(res.selectedName.value, 'edges')

    // Manual stepping wraps around cleanly and restarts cycle.
    res.stepSlide(-1)
    assert.equal(res.selectedName.value, 'agents')
    res.stepSlide(-1)
    assert.equal(res.selectedName.value, 'code')
    const genBefore = res.slideGeneration.value
    res.selectSlide(0)
    assert.equal(res.selectedName.value, 'agents')
    assert.ok(res.slideGeneration.value > genBefore)

    // Hover pauses auto-rotation; leaving resumes.
    res.onMouseEnter()
    await nextTick()
    assert.equal(res.isPaused.value, true)
    t.mock.timers.tick(12000)
    assert.equal(res.selectedName.value, 'agents')
    res.onMouseLeave()
    await nextTick()
    assert.equal(res.isPaused.value, false)
    t.mock.timers.tick(6000)
    await nextTick()
    assert.equal(res.selectedName.value, 'edges')

    // Mouse-click focus (:focus-visible === false) does NOT pause; keyboard focus does.
    res.onFocusIn({ target: { matches: (sel) => sel === ':focus-visible' ? false : false } })
    await nextTick()
    assert.equal(res.isPaused.value, false)

    res.onFocusIn({ target: { matches: (sel) => sel === ':focus-visible' } })
    await nextTick()
    assert.equal(res.isPaused.value, true)
    t.mock.timers.tick(12000)
    assert.equal(res.selectedName.value, 'edges')
    // Switching to mouse-click focus clears keyboard pause; focusout with null clears too.
    res.onFocusIn({ target: { matches: () => false } })
    await nextTick()
    assert.equal(res.isPaused.value, false)

    res.onFocusIn({ target: { matches: () => true } })
    await nextTick()
    assert.equal(res.isPaused.value, true)
    res.onFocusOut({ relatedTarget: null })
    await nextTick()
    assert.equal(res.isPaused.value, false)

    // visibilitychange pauses when hidden and resumes when visible.
    mockDoc.hidden = true
    docListeners.get('visibilitychange')?.()
    await nextTick()
    assert.equal(res.isPaused.value, true)
    t.mock.timers.tick(12000)
    assert.equal(res.selectedName.value, 'edges')
    mockDoc.hidden = false
    docListeners.get('visibilitychange')?.()
    await nextTick()
    assert.equal(res.isPaused.value, false)

    // prefers-reduced-motion pauses auto-rotation.
    motionChangeCb?.({ matches: true })
    await nextTick()
    assert.equal(res.isPaused.value, true)
    t.mock.timers.tick(12000)
    assert.equal(res.selectedName.value, 'edges')
    motionChangeCb?.({ matches: false })
    await nextTick()
    assert.equal(res.isPaused.value, false)

    // Keyboard navigation on segments handles ArrowRight, ArrowLeft, Home, End.
    const focusedTabs = []
    res.heroEl.value = {
      querySelectorAll: () => [0, 1, 2].map(idx => ({ focus: () => focusedTabs.push(idx) })),
    }
    let prevented = 0
    const mkEvt = (key) => ({ key, preventDefault: () => { prevented += 1 } })
    res.onSegmentKeydown(1, mkEvt('ArrowRight'))
    assert.equal(res.selectedName.value, 'code')
    res.onSegmentKeydown(0, mkEvt('ArrowLeft'))
    assert.equal(res.selectedName.value, 'code')
    res.onSegmentKeydown(2, mkEvt('Home'))
    assert.equal(res.selectedName.value, 'agents')
    res.onSegmentKeydown(0, mkEvt('End'))
    assert.equal(res.selectedName.value, 'code')
    assert.equal(prevented, 4)
    assert.deepEqual(focusedTabs, [2, 2, 0, 2])

    // Flush queued active-name watchers from keyboard nav before testing silent focus loss.
    await nextTick()
    await nextTick()

    // Busy mutation pauses auto-rotation, and silently losing focus (e.g. disabling/unmounting focused CTA without focusout) clears focused state.
    res.heroEl.value = {
      contains: () => false,
      querySelectorAll: () => [0, 1, 2].map(idx => ({ focus: () => focusedTabs.push(idx) })),
    }
    mockDoc.activeElement = { tagName: 'BODY' }
    res.onFocusIn({ target: { matches: () => true } })
    await nextTick()
    assert.equal(res.isPaused.value, true)
    props.busy = 'code'
    await nextTick()
    await nextTick()
    assert.equal(res.isPaused.value, true)
    t.mock.timers.tick(12000)
    assert.equal(res.selectedName.value, 'code')
    props.busy = ''
    await nextTick()
    await nextTick()
    assert.equal(res.isPaused.value, false)

    // Silently unmounting Pause (via reducedMotion) or Open (via hasUI) clears focused state too.
    res.onFocusIn({ target: { matches: () => true } })
    await nextTick()
    assert.equal(res.isPaused.value, true)
    motionChangeCb?.({ matches: true })
    await nextTick()
    await nextTick()
    motionChangeCb?.({ matches: false })
    await nextTick()
    await nextTick()
    assert.equal(res.isPaused.value, false)

    res.onFocusIn({ target: { matches: () => true } })
    await nextTick()
    assert.equal(res.isPaused.value, true)
    props.addons = props.addons.map(a => a.name === 'code' ? { ...a, hasUI: false } : a)
    await nextTick()
    await nextTick()
    assert.equal(res.isPaused.value, false)

    // Silently unmounting a non-active focused tab (featured keys change while active name stays) clears focused state too.
    res.onFocusIn({ target: { matches: () => true } })
    await nextTick()
    assert.equal(res.isPaused.value, true)
    const edgesAddon = props.addons.find(a => a.name === 'edges')
    props.addons = props.addons.filter(a => a.name !== 'edges')
    await nextTick()
    await nextTick()
    assert.equal(res.isPaused.value, false)
    props.addons = [props.addons[0], edgesAddon, props.addons[1]]
    await nextTick()
    await nextTick()

    // Explicit user Pause/Play control pauses persistently and resumes cleanly.
    res.toggleUserPause()
    await nextTick()
    assert.equal(res.userPaused.value, true)
    assert.equal(res.isPaused.value, true)
    t.mock.timers.tick(12000)
    assert.equal(res.selectedName.value, 'code')
    res.toggleUserPause()
    await nextTick()
    assert.equal(res.userPaused.value, false)
    assert.equal(res.isPaused.value, false)

    // Manual navigation marks polite announcement; auto-advance clears it.
    res.selectSlide(0, { manual: true })
    assert.equal(res.selectedName.value, 'agents')
    assert.equal(res.manualAnnouncement.value, true)
    t.mock.timers.tick(6000)
    await nextTick()
    assert.equal(res.selectedName.value, 'edges')
    assert.equal(res.manualAnnouncement.value, false)
    res.stepSlide(1, { manual: true })
    assert.equal(res.selectedName.value, 'code')
    assert.equal(res.manualAnnouncement.value, true)

    // reducedMotion true -> false mid-slide resets to a full 6000ms cycle and bumps slideGeneration.
    res.selectSlide(0)
    assert.equal(res.selectedName.value, 'agents')
    t.mock.timers.tick(3000)
    const genBeforeMotion = res.slideGeneration.value
    motionChangeCb?.({ matches: true })
    await nextTick()
    motionChangeCb?.({ matches: false })
    await nextTick()
    assert.ok(res.slideGeneration.value > genBeforeMotion)
    t.mock.timers.tick(3500)
    await nextTick()
    assert.equal(res.selectedName.value, 'agents')
    t.mock.timers.tick(2500)
    await nextTick()
    assert.equal(res.selectedName.value, 'edges')

    // featured.length >=2 -> 1 -> >=2 mid-slide resets to a full 6000ms cycle and bumps slideGeneration.
    const fullAddons = [...props.addons]
    t.mock.timers.tick(3000)
    const genBeforeSingle = res.slideGeneration.value
    props.addons = [fullAddons[1]]
    await nextTick()
    assert.equal(res.hasMultiple.value, false)
    assert.equal(res.isPaused.value, true)
    props.addons = fullAddons
    await nextTick()
    assert.equal(res.hasMultiple.value, true)
    assert.ok(res.slideGeneration.value > genBeforeSingle)
    t.mock.timers.tick(3500)
    await nextTick()
    assert.equal(res.selectedName.value, 'edges')
    t.mock.timers.tick(2500)
    await nextTick()
    assert.equal(res.selectedName.value, 'code')

    // Removing the active slide resets to the first remaining item; single item pauses; empty clears hovered/focused too.
    res.onMouseEnter()
    res.onFocusIn({ target: { matches: () => true } })
    props.addons = props.addons.filter(a => a.name !== 'code')
    await nextTick()
    assert.equal(res.selectedName.value, 'agents')
    props.addons = [props.addons[0]]
    await nextTick()
    assert.equal(res.isPaused.value, true)
    t.mock.timers.tick(12000)
    assert.equal(res.selectedName.value, 'agents')
    const savedAddons = [...props.addons, { name: 'edges', displayName: 'Edges', bound: false, hasUI: true, requires: [], description: 'Edges desc', logo: '', docsURL: '', exportName: '', api: { group: '', version: '' }, resourceRoutes: [], pages: [] }]
    props.addons = []
    await nextTick()
    assert.equal(res.selectedName.value, '')
    assert.equal(res.active.value, null)
    props.addons = savedAddons
    await nextTick()
    assert.equal(res.isPaused.value, false)
    props.addons = []
    await nextTick()

    // Scoped CSS compilation must preserve html.light .addons-carousel[data-v-*] and WCAG 2.5.8 24x24 segment targets.
    const styleBlock = heroSFC.source.match(/<style scoped>([\s\S]*?)<\/style>/)?.[1] ?? ''
    const compiledStyle = compileStyle({
      source: styleBlock,
      id: 'data-v-carousel-test',
      scoped: true,
      filename: 'AddonsFeaturedHero.vue',
    })
    assert.equal(compiledStyle.errors.length, 0)
    assert.match(compiledStyle.code, /html\.light \.addons-carousel\[data-v-carousel-test\]/)
    assert.doesNotMatch(compiledStyle.code, /html\.light\s*\{/)
    assert.match(compiledStyle.code, /\.addons-carousel__seg\[data-v-carousel-test\]\s*\{[^}]*min-height:\s*24px;[^}]*min-width:\s*24px;/)

    // Unmount stops timers and detaches listeners cleanly.
    unmountedCb?.()
    assert.equal(docListeners.size, 0)
    assert.equal(motionChangeCb, undefined)
    t.mock.timers.tick(12000)
    assert.equal(res.selectedName.value, '')
  } finally {
    globalThis.document = origDocument
    globalThis.window = origWindow
  }
})
