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
import { readFile } from 'node:fs/promises'
import test from 'node:test'

// These source-contract tests execute extracted functions; they do not mount
// Vue, exercise DOM event bubbling, or verify the rendered shell. Supplemental
// mock-browser checks cover that shell; live provider/backend acceptance stays separate.
const source = await readFile(new URL('./ProviderFrame.vue', import.meta.url), 'utf8')

test('all Models tabs retain the landing shell while project routes remain full bleed', () => {
  const expression = source.match(/const isAppStudioLandingRoute = computed\(\(\) =>([\s\S]*?)\n\)/)?.[1].trim().replace(/,$/, '')
  assert.ok(expression)
  const classify = new Function('props', 'providerRoutePath', 'APP_STUDIO_CREATE_ROUTE', 'APP_STUDIO_MODELS_ROUTE', 'APP_STUDIO_CREATE_MODEL_ROUTE', `return (${expression})`)
  for (const [path, expected] of [
    ['', true], ['~new', true], ['create/model', true],
    ['~models', true], ['~models/provider-connections', true], ['~models/usage', true],
    ['~models/provider-connections/', true],
    ['my-project', false], ['my-project/settings', false], ['~models-project', false],
  ]) {
    assert.equal(classify({ providerName: 'app-studio' }, { value: path }, '~new', '~models', 'create/model'), expected, path)
  }
  assert.equal(classify({ providerName: 'agents' }, { value: '~models/usage' }, '~new', '~models', 'create/model'), false)
})

function functionBody(name) {
  const body = source.match(new RegExp(`function ${name}\\([^)]*\\)(?:\\s*:\\s*[^\\{]+)?\\s*\\{([\\s\\S]*?)\\n\\}`))?.[1]
  assert.ok(body, `expected ${name} in ProviderFrame.vue`)
  return body
}

function executableBody(name) {
  return functionBody(name)
    .replace('(e as CustomEvent<{ fullBleed?: unknown }>)', 'e')
    .replaceAll('import.meta.env.DEV', 'isDev')
}

function layoutHandler() {
  return new Function(
    'elementRef', 'providerFullBleedOverride', 'e', 'isDev', 'console',
    executableBody('onLayoutChange'),
  )
}

function providerContextHarness() {
  const element = {}
  const elementRef = { value: element }
  const entry = { value: { name: 'agents', version: 'v1' } }
  const accessAllowed = { value: true }
  const auth = { user: { userId: 'alice' }, token: 'token-1', clusterName: 'cluster-a', getValidToken: async () => 'token-1' }
  const tenant = { orgUUID: 'org-a', workspaceUUID: 'workspace-a' }
  const routeContext = { generation: 3, state: 'ready' }
  const router = { currentRoute: { value: { fullPath: '/providers/agents?record=a' } }, pushes: [] }
  router.push = path => { router.pushes.push(path); return Promise.resolve() }
  const theme = { resolved: 'dark' }
  const props = { subPath: '' }
  const actions = []
  const agentOverlay = {
    preferenceKey: 'railgrid:agent-overlay:["alice","org-a","workspace-a"]',
    selectedAgent: 'scout', settingsOpen: false, followContext: true,
    setSettingsOpen: value => actions.push(['settings', value]),
    setFollowContext: value => actions.push(['follow', value]),
    select: value => actions.push(['select', value]),
  }
  let revision = 0
  const providerRouteEpoch = {
    capture: () => revision,
    advance: () => ++revision,
    isCurrent: captured => captured === revision,
  }
  const publishedContexts = []
  const pageResource = {
    publishAgentContext: (source, scope, value) => publishedContexts.push({ source, scope, value }),
    publish: () => {},
  }
  const resourceSource = {}
  const createAgentContextPublisher = (isCurrent, publish) => value => { if (isCurrent()) publish(value) }
  const createPageResourcePublisher = (_providerName, isCurrent, publish) => value => { if (isCurrent()) publish(value) }
  const createProviderContext = (fields, options) => ({ fields, options })
  const body = functionBody('pushContext')
    .replace(' as HTMLElement & { railgridContext?: unknown } | null', '')
    .replace('(open: boolean)', '(open)')
    .replace('(name: string | null, followContext: boolean)', '(name, followContext)')
    .replace('(name: string | null)', '(name)')
  const makeContext = new Function(
    'elementRef', 'entry', 'accessActive', 'auth', 'tenant', 'routeContext', 'router',
    'theme', 'props', 'agentOverlay', 'providerRouteEpoch', 'pageResource', 'resourceSource',
    'createAgentContextPublisher', 'createPageResourcePublisher', 'createProviderContext',
    'guardProviderContextCallback', 'scopePath', 'providerTracker',
    `let mountGeneration = 1; return { pushContext() { ${body} }, setMountGeneration(value) { mountGeneration = value } }`,
  )(
    elementRef, entry, accessAllowed, auth, tenant, routeContext, router, theme, props,
    agentOverlay, providerRouteEpoch, pageResource, resourceSource, createAgentContextPublisher,
    createPageResourcePublisher, createProviderContext, (isCurrent, callback) => (...args) => {
      if (isCurrent()) callback(...args)
    }, path => path, () => () => {},
  )
  makeContext.pushContext()
  return { element, entry, accessAllowed, auth, tenant, routeContext, router, providerRouteEpoch, actions, publishedContexts, makeContext }
}

test('any mounted provider can request or release full bleed with a boolean', () => {
  const handler = layoutHandler()
  const element = {}
  const state = { value: null }

  handler({ value: element }, state, { target: element, detail: { fullBleed: true } }, false, { warn() {} })
  assert.equal(state.value, true)
  handler({ value: element }, state, { target: element, detail: { fullBleed: false } }, false, { warn() {} })
  assert.equal(state.value, false)
})

test('nested, stale, unmounted, and nonboolean layout requests are ignored', () => {
  const handler = layoutHandler()
  const element = {}
  const state = { value: null }

  for (const target of [{}, { stale: true }]) {
    handler({ value: element }, state, { target, detail: { fullBleed: true } }, false, { warn() {} })
  }
  handler({ value: null }, state, { target: element, detail: { fullBleed: true } }, false, { warn() {} })
  for (const fullBleed of ['false', 0, null, undefined]) {
    handler({ value: element }, state, { target: element, detail: { fullBleed } }, false, { warn() {} })
  }
  assert.equal(state.value, null)
})

test('development warns on layout events outside the mounted provider root', () => {
  const handler = layoutHandler()
  const element = {}
  const state = { value: null }
  const warnings = []
  const devConsole = { warn: message => warnings.push(message) }

  handler({ value: element }, state, { target: {}, detail: { fullBleed: true } }, true, devConsole)
  handler({ value: null }, state, { target: element, detail: { fullBleed: true } }, true, devConsole)

  const instruction = '[railgrid] ignored railgrid-layout-change; dispatch it from the provider custom element root.'
  assert.deepEqual(warnings, [instruction, instruction])
  assert.equal(state.value, null)
})

test('production stays quiet for layout events outside the mounted provider root', () => {
  const handler = layoutHandler()
  const element = {}
  const state = { value: null }
  const warnings = []
  const prodConsole = { warn: message => warnings.push(message) }

  handler({ value: element }, state, { target: {}, detail: { fullBleed: true } }, false, prodConsole)
  handler({ value: null }, state, { target: element, detail: { fullBleed: true } }, false, prodConsole)

  assert.deepEqual(warnings, [])
  assert.equal(state.value, null)
})

test('App Studio keeps its workspace default and dynamic overrides require host access', () => {
  const expression = source.match(/const isFullBleedProvider = computed\(\(\) =>([\s\S]*?)\n\)/)?.[1]
  const accessExpression = source.match(/const accessAllowed = computed\(\(\) =>([\s\S]*?)\n\)/)?.[1]
  assert.ok(expression)
  assert.ok(accessExpression)
  const createValue = new Function('computed', 'isAppStudioWorkspaceRoute', 'providerFullBleedOverride', 'accessActive',
    `return computed(() => ${expression})`)
  const createAccess = new Function(
    'computed', 'catalogSettled', 'entry', 'requiresBinding', 'bindingsAuthoritative', 'providerBound', 'bindingUnavailable',
    `return computed(() => ${accessExpression})`,
  )
  const computed = getter => ({ get value() { return getter() } })
  const access = (ready, bound, unavailable = false) => createAccess(
    computed,
    { value: true },
    { value: { ready, serving: { ui: '/main.js' } } },
    { value: true },
    { value: true },
    { value: bound },
    { value: unavailable },
  ).value
  assert.equal(access(true, true, true), false, 'an unhealthy/mismatched binding must not mount a catalog bundle')
  const fullBleed = (workspaceRoute, override, allowed = true) => createValue(
    computed,
    { value: workspaceRoute },
    { value: override },
    { value: allowed },
  ).value

  assert.equal(fullBleed(false, null), false)
  assert.equal(fullBleed(true, null, false), true)
  assert.equal(fullBleed(false, true), true)
  assert.equal(fullBleed(false, false), false)
  assert.equal(fullBleed(false, true, access(false, true)), false)
  assert.equal(fullBleed(false, true, access(true, false)), false)
  assert.equal(fullBleed(false, true, access(true, true)), true)
})

test('route reset watcher tracks provider and subroute and runs synchronously', () => {
  const declaration = source.match(/watch\(\n  \(\) => \[props\.providerName, providerRoutePath\.value\] as const,\n  \(\) => \{[\s\S]*?\},\n  \{ flush: 'sync' \},\n\)/)?.[0]
  assert.ok(declaration)
  let getRouteIdentity
  let clearOverride
  let options
  const watch = (getter, callback, watchOptions) => {
    getRouteIdentity = getter
    clearOverride = callback
    options = watchOptions
  }
  const props = { providerName: 'external-editor' }
  const providerRoutePath = { value: 'library' }
  const state = { value: true }
  new Function('watch', 'props', 'providerRoutePath', 'providerFullBleedOverride',
    declaration.replace('] as const,', '],'))(watch, props, providerRoutePath, state)

  assert.deepEqual(getRouteIdentity(), ['external-editor', 'library'])
  props.providerName = 'external-editor-next'
  providerRoutePath.value = 'detail'
  assert.deepEqual(getRouteIdentity(), ['external-editor-next', 'detail'])
  assert.equal(options.flush, 'sync')
  clearOverride()
  assert.equal(state.value, null)
})

test('query-only navigation advances the page epoch and republishes current scope', () => {
  const routeWatch = source.match(/watch\(\n  \(\) => router\.currentRoute\.value\.fullPath,[\s\S]*?\n\)/)?.[0]
  const contextWatch = source.match(/watch\(\n  \(\) => \[theme\.resolved,[\s\S]*?\n  \},\n\)/)?.[0]
  assert.ok(routeWatch)
  assert.match(routeWatch, /providerRouteEpoch\.advance\(\)/)
  assert.match(routeWatch, /flush: 'sync'/)
  assert.ok(contextWatch)
  assert.match(contextWatch, /JSON\.stringify\(auth\.user\)/)
  assert.match(contextWatch, /router\.currentRoute\.value\.fullPath/)
})

test('A-B-A navigation retires page callbacks while same-owner transport and token refresh stay current', () => {
  const host = providerContextHarness()
  const oldContext = host.element.railgridContext
  assert.equal(oldContext.options.isCurrent(), true)

  host.auth.token = 'token-2'
  assert.equal(oldContext.options.isCurrent(), true, 'same-route token refresh keeps the transport context current')
  oldContext.fields.publishAgentContext({ version: 1, title: 'Current A context' })
  assert.equal(host.publishedContexts.length, 1)

  host.router.currentRoute.value.fullPath = '/providers/agents?record=b'
  host.providerRouteEpoch.advance()
  assert.equal(oldContext.options.isCurrent(), true, 'same-owner navigation keeps the transport usable')
  host.router.currentRoute.value.fullPath = '/providers/agents?record=a'
  host.providerRouteEpoch.advance()
  assert.equal(oldContext.options.isCurrent(), true, 'returning to A keeps the transport usable')
  oldContext.fields.publishAgentContext({ version: 1, title: 'Stale A context' })
  oldContext.fields.agentOverlay.select('stale-agent')
  oldContext.fields.agentOverlay.configure('stale-agent', false)
  oldContext.fields.agentOverlay.setSettingsOpen(true)
  assert.equal(host.publishedContexts.length, 1)
  assert.deepEqual(host.actions, [])
  assert.deepEqual(host.router.pushes, [])

  host.makeContext.pushContext()
  const currentContext = host.element.railgridContext
  assert.equal(currentContext.options.isCurrent(), true)
  currentContext.fields.publishAgentContext({ version: 1, title: 'Current A context after return' })
  assert.equal(host.publishedContexts.length, 2)
  assert.equal(host.publishedContexts[1].value.title, 'Current A context after return')
})

test('a provider deploy leaves the mounted element transport current', () => {
  const host = providerContextHarness()
  const context = host.element.railgridContext
  host.entry.value.version = 'v2'
  assert.equal(context.options.isCurrent(), true)
})

test('a catalog version change alone never remounts the provider element', () => {
  const identity = source.match(/watch\(\n  \[\n    \(\) => entry\.value\?\.name,([\s\S]*?)\n  \],/)?.[1]
  assert.ok(identity, 'expected the mount identity watch')
  assert.doesNotMatch(identity, /version/)
  // Per-key sources: a getter returning a fresh array would fire on every
  // entry replacement, which is how a deploy used to remount the page.
  assert.doesNotMatch(identity, /\] as const/)
  assert.match(source, /await loadAndMount\(name, entry\.value\?\.version, mount\)/)
})

test('opening a provider with an older bundle loaded finishes as a guarded page load', () => {
  // Never while an assistant conversation is open: the error offers the reload instead.
  assert.match(source, /e instanceof ProviderPageReloadRequiredError && isCurrentMount\(generation, name\) &&\s*!agentOverlay\.conversationOpen && reloadForProviderUpdate\(name\)\) \{\s*return\s*\}/)
  // A successful mount forgets the guard so a later deploy reloads again.
  assert.match(functionBody('loadAndMount'), /loadState\.value = 'ready'\s*clearProviderUpdateReload\(name\)/)
})

test('a catalog or bindings re-read holds the mounted element for the same identity only', () => {
  const heldExpression = source.match(/const accessHeld = computed\(\(\) =>([\s\S]*?)\n\)/)?.[1]
  assert.ok(heldExpression, 'expected accessHeld')
  const held = overrides => {
    const v = { accessAllowed: false, mountedIdentity: 'id', mountIdentity: 'id', ready: true, catalogError: null,
      catalogRefreshing: false, bindingsRefreshing: true, ...overrides }
    return new Function('accessAllowed', 'mountedIdentity', 'mountIdentity', 'entry', 'catalogError', 'catalogRefreshing', 'bindingsRefreshing',
      `return ${heldExpression.trim().replace(/,$/, "")}`)(
      { value: v.accessAllowed }, { value: v.mountedIdentity }, { value: v.mountIdentity }, { value: { ready: v.ready } },
      { value: v.catalogError }, { value: v.catalogRefreshing }, { value: v.bindingsRefreshing })
  }
  assert.equal(held({}), true, 'bindings re-read in flight')
  assert.equal(held({ bindingsRefreshing: false, catalogRefreshing: true }), true, 'catalog re-read in flight')
  assert.equal(held({ bindingsRefreshing: false }), false, 'a settled denial tears down')
  assert.equal(held({ mountedIdentity: null }), false, 'nothing mounted yet')
  assert.equal(held({ mountIdentity: 'other' }), false, 'another provider copy or workspace')
  assert.equal(held({ ready: false }), false, 'provider no longer ready')
  assert.equal(held({ catalogError: 'boom' }), false, 'failed catalog read')
  // The identity spans the provider copy and the full tenant scope.
  const identity = source.match(/const mountIdentity = computed\(\(\) => JSON\.stringify\(\[([\s\S]*?)\]\)\)/)?.[1]
  for (const key of ['entry.value?.name', 'entry.value?.export?.path', 'entry.value?.scope', 'tenant.orgUUID', 'tenant.workspaceUUID', 'auth.clusterName']) {
    assert.ok(identity?.includes(key), `mount identity includes ${key}`)
  }
  // Only a re-read that keeps the retained projection of this workspace holds.
  assert.match(source, /const bindingsRefreshing = computed\(\(\) =>\s*requiresBinding\.value &&\s*providers\.bindingsLoadState === 'loading' &&\s*providers\.bindingsStale &&\s*bindingProjectionCurrent\.value,/)
  // The mount outlet and the refresh banners follow the held state.
  assert.match(source, /v-if="accessActive"\s*ref="mountRef"/)
  assert.match(source, /v-else-if="catalogRefreshing && !accessHeld"/)
  assert.match(source, /v-else-if="bindingChecking && !accessHeld"/)
})

test('captured ProviderFrame context retires on provider, principal, workspace, access, and mount changes', () => {
  const changes = [
    ['provider', host => { host.entry.value.name = 'kuery' }],
    ['principal', host => { host.auth.user = { userId: 'bob' } }],
    ['logical cluster', host => { host.auth.clusterName = 'cluster-b' }],
    ['organization', host => { host.tenant.orgUUID = 'org-b' }],
    ['workspace', host => { host.tenant.workspaceUUID = 'workspace-b' }],
    ['route context', host => { host.routeContext.generation++ }],
    ['route readiness', host => { host.routeContext.state = 'loading' }],
    ['access', host => { host.accessAllowed.value = false }],
    ['mount', host => { host.makeContext.setMountGeneration(2) }],
  ]
  for (const [label, change] of changes) {
    const host = providerContextHarness()
    const context = host.element.railgridContext
    assert.equal(context.options.isCurrent(), true, `${label}: initial context is current`)
    change(host)
    assert.equal(context.options.isCurrent(), false, `${label}: stale context is rejected`)
  }
})

test('mounted-element cleanup clears the override and removes the mount listeners', () => {
  const body = functionBody('clearMountedElement')
  const makeCleanup = new Function(
    'pageResource', 'resourceSource', 'routeFocus', 'boundMount',
    'onRouteReady', 'onNavigate', 'onLayoutChange', 'onProviderBootstrapRetry',
    'elementRef', 'mountRef', 'loadState', 'loadError', 'providerFullBleedOverride', 'bundleReloading',
    `let mountGeneration = 0; const mountedIdentity = { value: 'mounted' }; return function () { ${body} }`,
  )
  const removedListeners = []
  const removedElements = []
  const resourceSource = {}
  const element = { parentNode: { removeChild: child => removedElements.push(child) } }
  const state = { value: true }
  const loadState = { value: 'ready' }
  const loadError = { value: 'old error' }
  const handlers = [() => {}, () => {}, () => {}, () => {}]
  const clear = makeCleanup(
    { clear: sourceKey => assert.equal(sourceKey, resourceSource) },
    resourceSource,
    { clear() {} },
    { removeEventListener: name => removedListeners.push(name) },
    ...handlers,
    { value: element },
    { value: { replaceChildren() {} } },
    loadState,
    loadError,
    state,
    { value: true },
  )

  clear()

  assert.equal(state.value, null)
  assert.equal(removedElements[0], element)
  assert.deepEqual(removedListeners, [
    'railgrid-route-ready',
    'railgrid-navigate',
    'railgrid-layout-change',
    'railgrid-provider-bootstrap-retry',
  ])
  assert.equal(loadState.value, 'idle')
  assert.equal(loadError.value, null)
})

test('mount resets old layout state and accepts a synchronous request from the new element', () => {
  const body = functionBody('mountElement').replace(' as HTMLElement', '')
  const onLayoutChange = layoutHandler()
  const elementRef = { value: { stale: true } }
  const state = { value: true }
  const order = []
  let emitDuringAppend = false
  let listenersBound = false
  let bindCalls = 0
  const mount = {
    replaceChildren() {
      assert.equal(elementRef.value, null)
      assert.equal(state.value, null)
      order.push('replace')
    },
    appendChild(element) {
      assert.equal(elementRef.value, element)
      assert.equal(listenersBound, true)
      order.push('append')
      if (emitDuringAppend) {
        onLayoutChange(elementRef, state, { target: element, detail: { fullBleed: true } }, false, { warn() {} })
      }
    },
  }
  const makeMount = new Function(
    'mountRef', 'isCurrentMount', 'document', 'tagFor', 'elementRef',
    'providerFullBleedOverride', 'props', 'routeFocus', 'bindMountEvents', 'pushContext',
    `let mountGeneration = 0; const mountedIdentity = { value: null }, mountIdentity = { value: 'identity' }; return function (name, generation) { ${body} }`,
  )
  const mountElement = makeMount(
    { value: mount },
    () => true,
    { createElement: name => { order.push(`create:${name}`); return {} } },
    name => `railgrid-provider-${name}`,
    elementRef,
    state,
    { subPath: 'library' },
    { before: () => order.push('focus') },
    () => {
      if (listenersBound) {
        order.push('already-bound')
        return
      }
      listenersBound = true
      bindCalls++
      order.push('bind')
    },
    () => order.push('context'),
  )

  assert.equal(mountElement('external-editor'), true)
  assert.equal(state.value, null)
  assert.ok(order.indexOf('bind') < order.indexOf('append'))
  assert.ok(order.indexOf('append') < order.indexOf('focus'))
  assert.ok(order.indexOf('focus') < order.indexOf('context'))

  emitDuringAppend = true
  assert.equal(mountElement('external-editor'), true)
  assert.equal(bindCalls, 1)
  assert.ok(order.indexOf('already-bound') < order.lastIndexOf('append'))
  assert.equal(state.value, true)
})

test('provider bundle loading is delayed so cached navigation does not flash', () => {
  assert.match(source, /import \{ useDelayedLoading \} from '@\/portalkit\/useDelayedLoading'/)
  assert.match(source, /const providerLoadPending = computed\(\(\) => loadState\.value === 'loading'\)/)
  assert.match(source, /const showProviderLoading = useDelayedLoading\(providerLoadPending\)/)
  assert.match(source, /loadState === 'loading' && showProviderLoading/)
  assert.match(source, /<LoadingSkeleton v-else-if="loadState === 'loading' && !isAppStudioWorkspaceRoute" label="Loading provider…" tabs/)
})

test('App Studio deep links receive a responsive three-region loading shell', () => {
  assert.match(source, /const isAppStudioWorkspaceRoute = computed/)
  assert.match(source, /aria-label="Loading App Studio workspace"/)
  assert.match(source, /md:grid-cols-\[minmax\(12rem,18rem\)_minmax\(0,2fr\)_minmax\(16rem,28rem\)\]/)
  assert.equal((source.match(/class="hidden content-start gap-3[^\n]+md:grid"/g) ?? []).length, 2)
  assert.match(source, /role="status"[\s\S]*aria-live="polite"[\s\S]*aria-busy="true"/)
})

test('readiness labels distinguish degraded and disconnected providers', () => {
  assert.match(source, /case 'BackendUnhealthy': return 'Degraded'/)
  assert.match(source, /case 'HeartbeatStale': return 'Disconnected'/)
  assert.match(source, /entry\.readinessMessage \|\| `Waiting for \$\{entry\.name\} to report ready\.`/)
})

test('provider status refresh is a same-scope catalog read with a distinct recovery state', () => {
  const refreshingExpression = source.match(/const catalogRefreshing = computed\(\(\) =>([\s\S]*?)\n\)/)?.[1]
  const loadingExpression = source.match(/const catalogLoading = computed\(\(\) =>([\s\S]*?)\n\)/)?.[1]
  assert.ok(refreshingExpression)
  assert.ok(loadingExpression)

  const computed = getter => ({ get value() { return getter() } })
  const stateFor = providers => {
    const tenant = { orgUUID: 'org-a' }
    const catalogError = { value: null }
    const catalogSettled = { value: false }
    const refreshing = new Function('computed', 'providers', 'tenant', `return computed(() => ${refreshingExpression})`)(computed, providers, tenant)
    const loading = new Function('computed', 'catalogError', 'catalogSettled', 'catalogRefreshing', `return computed(() => ${loadingExpression})`)(computed, catalogError, catalogSettled, refreshing)
    return { refreshing: refreshing.value, loading: loading.value }
  }
  assert.deepEqual(stateFor({ loaded: false, loading: true, catalogOrgUUID: 'org-a' }), { refreshing: false, loading: true })
  assert.deepEqual(stateFor({ loaded: true, loading: true, catalogOrgUUID: 'org-a' }), { refreshing: true, loading: false })
  assert.deepEqual(stateFor({ loaded: true, loading: true, catalogOrgUUID: 'org-b' }), { refreshing: false, loading: true })

  const calls = []
  const retryCatalog = new Function('providers', 'tenant', 'props', 'restoreRetryFocus', `return function () { ${functionBody('retryCatalog')} }`)({
    load: orgUUID => { calls.push(orgUUID); return Promise.resolve() },
    isEnabled: name => name === 'edges',
    refreshBindings: () => { calls.push('bindings'); return Promise.resolve() },
  }, { orgUUID: 'org-a' }, { providerName: 'edges' }, action => action())
  retryCatalog()
  assert.deepEqual(calls, ['org-a', 'bindings'])
})

test('ProviderFrame header hides Ready badge and moves name/version into Details disclosure', () => {
  const headerStart = source.indexOf('<header v-if="catalogSettled && entry && !isFullBleedProvider"')
  const headerEnd = source.indexOf('</header>', headerStart)
  assert.ok(headerStart >= 0 && headerEnd > headerStart)
  const header = source.slice(headerStart, headerEnd)

  assert.match(header, /<h1[^>]*>[\s\S]*\{\{\s*entry\.displayName\s*\}\}[\s\S]*<\/h1>/)
  assert.match(header, /<StatusBadge\s+v-if="showProviderReadinessBadge"/)
  assert.match(source, /const showProviderReadinessBadge = computed\(\(\) => bindingUnavailable\.value \|\| !entry\.value\?\.ready\)/)
  assert.match(header, /<details[\s\S]*<summary[^>]*>[\s\S]*Details[\s\S]*<\/summary>[\s\S]*\{\{\s*entry\.name\s*\}\}[\s\S]*\{\{\s*entry\.version\s*\}\}[\s\S]*<\/details>/)
  assert.doesNotMatch(header.replace(/<details[\s\S]*<\/details>/, ''), /entry\.name/)
  assert.doesNotMatch(header.replace(/<details[\s\S]*<\/details>/, ''), /entry\.version/)
})
