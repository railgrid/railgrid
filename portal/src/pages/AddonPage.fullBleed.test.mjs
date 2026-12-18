import assert from 'node:assert/strict'
import test from 'node:test'
import { readFileSync } from 'node:fs'
import ts from 'typescript'
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'

const source = readFileSync(new URL('./AddonPage.vue', import.meta.url), 'utf8')
const contextUserSource = readFileSync(new URL('../addons/useAddonContextUser.ts', import.meta.url), 'utf8')
const contextUserMod = { exports: {} }
new Function('module', 'exports', 'require', ts.transpileModule(contextUserSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(contextUserMod, contextUserMod.exports, id => (id === 'vue' ? { computed, watch } : undefined))
const { useAddonContextUser } = contextUserMod.exports
const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const templateStart = source.indexOf('<template>')
const templateEnd = source.lastIndexOf('</template>')
const template = templateStart >= 0 && templateEnd > templateStart ? source.slice(templateStart, templateEnd + 11) : ''

const compiled = ts.transpileModule(script.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

function setup(overrides = {}) {
  let active = true
  const route = ref({ params: { addon: overrides?.addon ?? 'infrastructure', subPath: overrides?.subPath ?? ['instances'] } })
  const addons = ref({
    loaded: overrides?.loaded ?? true,
    loading: false,
    error: '',
    scope: 'org-1:ws-1',
    withPages: [
      { name: 'agents', displayName: 'Agents', logo: '', exportName: 'agents.ai.railgrid.ai' },
      { name: 'infrastructure', displayName: 'Infrastructure', logo: '', exportName: 'infrastructure.railgrid.ai' },
    ],
    load: async () => {},
  })
  const tenant = {
    orgUUID: 'org-1',
    activeWorkspace: { uuid: 'ws-1', clusterName: 'c-1' },
  }
  const auth = overrides.auth ?? {
    user: { userId: 'u-1', email: 'admin@example.com' },
    getValidToken: async () => 'token',
  }
  const router = {
    resolve: target => ({ href: typeof target === 'string' ? target : target.path }),
    push: async () => {},
    replace: async () => {},
  }
  const mountNode = {
    appendChild() {},
    remove() {},
    __mounted: false,
  }
  const loadAddonScript = overrides.loadAddonScript ?? (async () => {})
  const customElementsObj = overrides.customElements ?? { get: () => undefined }

  const storeOverrides = overrides.overlay ?? {}
  if (overrides.extraAddons?.length) {
    addons.value.withPages = [...addons.value.withPages, ...overrides.extraAddons]
  }
  const onAppendChild = overrides.onAppendChild
  const overlayStore = {
    available: false,
    open: false,
    addonOverlayMode: 'default',
    setAddonOverlayMode(m) { this.addonOverlayMode = m },
    openWithDraft() {},
    openOverlay() {},
    close() {},
    ...storeOverrides,
  }
  const state = new Function(
    'ref', 'shallowRef', 'computed', 'watch', 'onMounted', 'onBeforeUnmount',
    'useRoute', 'useRouter', 'useAuthStore', 'useTenantStore', 'useThemeStore',
    'useAddonsStore', 'useAgentsOverlayStore', 'useTerminalSessionsStore', 'useScopedNavigation',
    'useAgentThreadReturn', 'useExpectedObjectCheck',
    'isOrganizationAddon', 'coreAddonScript', 'organizationAddonScript', 'loadAddonScript',
    'createAddonFetch', 'resolveAddonTarget', 'resourceRouteCatalog', 'useAddonContextUser',
    'AssistantHandlers', 'showAssistantPage', 'chatHandoffKey', 'takeChatHandoff', 'takeChatHandoffPayload',
    'setActiveAddonViewState', 'clearActiveAddonViewState',
    'POLL_INTERVAL_MS',
    'addonUIStatus', 'approveAddonUIRequest', 'buildChange', 'buildID',
    'forgetAddonUI', 'rememberAddonUI', 'rememberedAddonUI',
    'authFetch', 'loadAuth', 'kubeconfigURL', 'statusMessage', 'addonBindingsURL',
    'workspaceSubPath', 'pointKubeconfigAt', 'withToken', 'confirmDialog', 'toast',
    'AddonLogo', 'AIThreadsSkeleton', 'ResourceBackLink',
    'AGENTS_ADDON', 'document', 'window', 'customElements', 'setInterval', 'clearInterval', 'onAppendChildArg',
    `${compiled}
    mount.value = { appendChild(el) { onAppendChildArg?.(el) } }
    return { attached, attachedAddon, fullBleed, pendingFullBleed, pendingThreadsSkeleton, isFullBleed, overlayMode, effectiveOverlayMode, assistantAvailable, loading, failure, gate, showAddonHeader, addonOwnsThreadReturn, uiScopeKey, context, attach, detach, poll, getEpoch: () => epoch }`,
  )(
    ref, shallowRef, computed, overrides.watch ?? (() => {}), () => {}, overrides.onBeforeUnmount ?? (() => {}),
    () => route.value, () => router, () => auth, () => tenant, () => ({ resolved: 'dark' }),
    () => addons.value, () => overlayStore, () => ({ openSession() {} }), () => ({ scopePath: p => `/org-1/ws-1${p}` }),
    overrides.useAgentThreadReturn ?? (() => ref(null)), () => ref(null),
    overrides.isOrganizationAddon ?? (() => false), () => ({ tag: `railgrid-addon-${route.value.params.addon}` }), overrides.organizationAddonScript ?? (() => null), loadAddonScript,
    () => async () => new Response(), () => null, () => [], useAddonContextUser,
    class { clear() {} add() { return () => {} } deliver() {} }, () => () => {}, () => 'k', () => undefined, () => undefined,
    overrides.setActiveAddonViewState ?? (() => {}), overrides.clearActiveAddonViewState ?? (() => {}),
    5000,
    overrides.addonUIStatus ?? (() => null), () => ({}), overrides.buildChange ?? (() => 'keep'), () => '',
    overrides.forgetAddonUI ?? (() => {}), overrides.rememberAddonUI ?? (() => {}), overrides.rememberedAddonUI ?? (() => null),
    overrides.authFetch ?? (async () => new Response()), () => null, () => '', async () => '', overrides.addonBindingsURL ?? (() => ''),
    () => '', () => null, t => t, async () => true, () => {},
    {}, {}, {},
    'agents', { visibilityState: 'visible', addEventListener() {}, removeEventListener() {}, createElement: () => mountNode }, {}, customElementsObj, () => 1, () => {}, onAppendChild,
  )
  return { ...state, route, overlayStore, mountNode, dispose: () => { active = false; state.detach() } }
}

test('AddonPage wires fullBleed into AppLayout and flex height chain', () => {
  assert.match(template, /<AppLayout\s+:full-bleed="isFullBleed">/)
  assert.match(template, /class="addon-page"\s+:class="isFullBleed \? 'flex h-full min-h-0 min-w-0 flex-col' : ''"/)
  assert.match(template, /<div ref="mount"\s+:class="isFullBleed \? 'flex h-full min-h-0 min-w-0 flex-1 flex-col' : ''"\s+v-show="attached"/)
  assert.match(template, /v-else-if="loading && !attached"/)
  assert.match(template, /<AIThreadsSkeleton v-if="!catalogReady && !addons\.error && pendingFullBleed && pendingThreadsSkeleton"/)
  assert.match(template, /<AIThreadsSkeleton v-else-if="loading && !attached && pendingFullBleed && pendingThreadsSkeleton"/)
})

test('setFullBleed toggles full-bleed only while attached and current epoch matches', () => {
  const page = setup()
  const ctx1 = page.context(page.getEpoch())

  // Not attached yet: stays false even if called before attach finishes.
  ctx1.setFullBleed(true)
  assert.equal(page.fullBleed.value, true)
  assert.equal(page.isFullBleed.value, false)

  // Once attached, isFullBleed becomes true.
  page.attached.value = true
  assert.equal(page.isFullBleed.value, true)

  // Detaching resets fullBleed and advances epoch so stale contexts cannot re-enable it.
  page.detach()
  assert.equal(page.attached.value, false)
  assert.equal(page.fullBleed.value, false)
  assert.equal(page.isFullBleed.value, false)

  page.attached.value = true
  ctx1.setFullBleed(true)
  assert.equal(page.isFullBleed.value, false)

  const ctx2 = page.context(page.getEpoch())
  ctx2.setFullBleed(true)
  assert.equal(page.isFullBleed.value, true)
  ctx2.setFullBleed(false)
  assert.equal(page.isFullBleed.value, false)
})

test('AddonPage renders host header when non-full-bleed and allowed, hiding it for fullBleed and blocked gates', () => {
  assert.match(template, /<header v-if="showAddonHeader"[\s\S]*<AddonLogo :logo="addon\.logo" active \/>[\s\S]*<h1[\s\S]*\{\{\s*addon\.displayName\s*\}\}/)
  assert.doesNotMatch(template, /<StatusBadge\b/)
  assert.doesNotMatch(template, /addon\.exportName/)

  const page = setup()
  assert.equal(page.showAddonHeader.value, true)

  page.attached.value = true
  page.fullBleed.value = true
  assert.equal(page.showAddonHeader.value, false)

  page.fullBleed.value = false
  assert.equal(page.showAddonHeader.value, true)

  page.gate.value = { access: 'ApprovalRequired' }
  assert.equal(page.showAddonHeader.value, false)

  page.gate.value = { access: 'Allowed' }
  assert.equal(page.showAddonHeader.value, true)
})

test('AddonPage enables full-bleed skeleton before mount on Agents threads and project detail routes only', () => {
  const preCatalog = setup({ addon: 'agents', subPath: ['threads'], loaded: false })
  assert.equal(preCatalog.pendingFullBleed.value, true)
  assert.equal(preCatalog.isFullBleed.value, true)
  assert.equal(preCatalog.showAddonHeader.value, false)

  const loadingProjectDetail = setup({ addon: 'agents', subPath: ['projects', 'my-app'], loaded: true })
  loadingProjectDetail.loading.value = true
  assert.equal(loadingProjectDetail.pendingFullBleed.value, true)
  assert.equal(loadingProjectDetail.isFullBleed.value, true)
  assert.equal(loadingProjectDetail.showAddonHeader.value, false)

  loadingProjectDetail.failure.value = 'Network failed'
  assert.equal(loadingProjectDetail.pendingFullBleed.value, false)
  assert.equal(loadingProjectDetail.isFullBleed.value, false)

  loadingProjectDetail.failure.value = ''
  loadingProjectDetail.gate.value = { access: 'ApprovalRequired' }
  assert.equal(loadingProjectDetail.pendingFullBleed.value, false)
  assert.equal(loadingProjectDetail.isFullBleed.value, false)

  for (const subPath of [[], ['instances']]) {
    const nonAgents = setup({ addon: 'infrastructure', subPath, loaded: true })
    nonAgents.loading.value = true
    assert.equal(nonAgents.pendingFullBleed.value, false)
    assert.equal(nonAgents.isFullBleed.value, false)
    assert.equal(nonAgents.showAddonHeader.value, true)
  }

  for (const subPath of [['threads'], ['threads', 'agent', 'helper'], ['threads', 'helper', 's-1'], ['projects', 'pto-tracker']]) {
    const fullAgents = setup({ addon: 'agents', subPath, loaded: true })
    fullAgents.loading.value = true
    assert.equal(fullAgents.pendingFullBleed.value, true)
    assert.equal(fullAgents.isFullBleed.value, true)
    assert.equal(fullAgents.showAddonHeader.value, false)
  }

  for (const subPath of [['projects'], ['agents', 'helper', 'config']]) {
    const standalone = setup({ addon: 'agents', subPath, loaded: true })
    standalone.loading.value = true
    assert.equal(standalone.pendingFullBleed.value, false)
    assert.equal(standalone.showAddonHeader.value, false)
  }
})

test('AddonPage captures mounted addon scope so detach clears outgoing viewState after route change', () => {
  const published = []
  const cleared = []
  const page = setup({
    setActiveAddonViewState: (scope, state) => published.push({ scope, state }),
    clearActiveAddonViewState: scope => cleared.push(scope),
  })
  const ctx = page.context(page.getEpoch())
  ctx.publishViewState({ mode: 'edit' })
  assert.deepEqual(published, [{ scope: { cluster: 'c-1', addon: 'infrastructure', view: 'instances' }, state: { mode: 'edit' } }])

  page.route.value.params.addon = 'other-addon'
  page.detach()
  assert.deepEqual(cleared, [{ cluster: 'c-1', addon: 'infrastructure' }])
})

test('AddonPage clears loading on fast-path attach when an earlier loadAddonScript attach is superseded', async () => {
  let resolveScript
  let registered = false
  const page = setup({
    addon: 'agents',
    subPath: ['threads'],
    loadAddonScript: () => new Promise(resolve => { resolveScript = resolve }),
    customElements: { get: tag => (registered && tag === 'railgrid-addon-agents' ? function Dummy() {} : undefined) },
  })

  const first = page.attach()
  assert.equal(page.loading.value, true)
  assert.equal(page.attached.value, false)

  // Simulate another surface (e.g. Home/overlay) finishing bundle registration before a second attach.
  registered = true
  await page.attach()
  assert.equal(page.attached.value, true)
  assert.equal(page.loading.value, false)

  resolveScript()
  await first
  assert.equal(page.attached.value, true)
  assert.equal(page.loading.value, false)
})

test('AddonPage suppresses host thread-return fallback while claimed and restores it on release', async () => {
  const page = setup({
    addon: 'infrastructure',
    subPath: ['instances', 'demo'],
    useAgentThreadReturn: () => ref('/org-1/ws-1/addons/agents/threads/helper/s-1#msg-m1'),
  })
  assert.match(template, /v-if="attached && agentThreadReturn && !addonOwnsThreadReturn && !gateBlocked && !failure"/)

  await page.attach()
  assert.equal(page.attached.value, true)
  assert.equal(page.addonOwnsThreadReturn.value, false)

  const ctx = page.context(page.getEpoch())
  const release1 = ctx.agentThreadReturn?.claim()
  const release2 = ctx.agentThreadReturn?.claim()
  assert.equal(page.addonOwnsThreadReturn.value, true)

  // Overlapping claim release must preserve ownership while the first claim remains active.
  release2?.()
  assert.equal(page.addonOwnsThreadReturn.value, true)

  release1?.()
  assert.equal(page.addonOwnsThreadReturn.value, false)
})

test('setAssistantOverlay toggles overlay suppression only while attached and current epoch matches', () => {
  const page = setup({ addon: 'ops-copilot', subPath: ['ask'] })
  const ctx1 = page.context(page.getEpoch())

  ctx1.setAssistantOverlay('hidden')
  assert.equal(page.overlayMode.value, 'hidden')
  assert.equal(page.effectiveOverlayMode.value, 'default')

  page.attached.value = true
  assert.equal(page.effectiveOverlayMode.value, 'hidden')

  page.detach()
  assert.equal(page.overlayMode.value, 'default')
  assert.equal(page.effectiveOverlayMode.value, 'default')

  page.attached.value = true
  ctx1.setAssistantOverlay('hidden')
  assert.equal(page.effectiveOverlayMode.value, 'default')

  const ctx2 = page.context(page.getEpoch())
  ctx2.setAssistantOverlay('hidden')
  assert.equal(page.effectiveOverlayMode.value, 'hidden')
  ctx2.setAssistantOverlay('default')
  assert.equal(page.effectiveOverlayMode.value, 'default')
})

test('AddonPage keeps overlay suppressed across pre-attach, slow-path attach, and restores cleanly on unmount', async () => {
  const modeHistory = []
  let drafted = ''
  let resolveScript
  let registered = false
  const unmountCallbacks = []
  const page = setup({
    addon: 'agents',
    subPath: ['threads'],
    loaded: true,
    watch,
    onBeforeUnmount: cb => unmountCallbacks.push(cb),
    extraAddons: [{ name: 'ops-copilot', displayName: 'Ops Copilot', logo: '', exportName: 'ops-copilot.railgrid.ai' }],
    onAppendChild: el => {
      if (el.railgridContext?.addon === 'agents') el.railgridContext.setAssistantOverlay('hidden')
    },
    loadAddonScript: () => new Promise(resolve => { resolveScript = resolve }),
    customElements: {
      get: tag => (tag === 'railgrid-addon-ops-copilot' || (registered && tag === 'railgrid-addon-agents')
        ? function Dummy() {}
        : undefined),
    },
    overlay: {
      available: true,
      addonOverlayMode: 'default',
      setAddonOverlayMode(m) {
        this.addonOverlayMode = m
        modeHistory.push(m)
      },
      openWithDraft(d) { drafted = d },
    },
  })

  // Before attach() even starts on threads, effectiveOverlayMode is already 'hidden'.
  assert.equal(page.overlayStore.addonOverlayMode, 'hidden')
  modeHistory.length = 0

  // Allow post-flush watch(attach) to start loadAddonScript.
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(page.loading.value, true)
  assert.equal(page.overlayStore.addonOverlayMode, 'hidden')

  // Slow-path attach finishes: attached flips true BEFORE loading becomes false, so no 'default' pulse occurs.
  resolveScript()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(page.attached.value, true)
  assert.equal(page.loading.value, false)
  assert.equal(page.overlayStore.addonOverlayMode, 'hidden')
  assert.equal(modeHistory.includes('default'), false, `unexpected default pulse: ${JSON.stringify(modeHistory)}`)

  // assistantAvailable and askAssistant respect overlay suppression even on non-agents add-ons.
  page.route.value.params = { addon: 'ops-copilot', subPath: ['ask'] }
  await new Promise(resolve => setTimeout(resolve, 0))
  const ctxCopilot = page.context(page.getEpoch())
  ctxCopilot.setAssistantOverlay('hidden')
  await Promise.resolve()
  assert.equal(page.effectiveOverlayMode.value, 'hidden')
  assert.equal(page.assistantAvailable.value, false)
  page.context(page.getEpoch()).askAssistant('hello')
  assert.equal(drafted, '')

  // Unmounting synchronously restores addonOverlayMode to 'default'.
  for (const cb of unmountCallbacks) cb()
  assert.equal(page.overlayStore.addonOverlayMode, 'default')
})

test('AddonPage does not push destination subPath or assistantAvailable onto outgoing element before detach()', async () => {
  const seenContexts = []
  let mountedEl = null
  const customDoc = {
    visibilityState: 'visible',
    addEventListener() {},
    removeEventListener() {},
    createElement(tag) {
      const ctxLog = []
      let currentCtx = null
      const el = {
        tagName: tag,
        remove() {},
        get railgridContext() { return currentCtx },
        set railgridContext(next) {
          currentCtx = next
          if (next) ctxLog.push({ addon: next.addon, subPath: next.subPath, assistantAvailable: next.assistantAvailable })
        },
        ctxLog,
      }
      mountedEl = el
      seenContexts.push(ctxLog)
      return el
    },
  }
  const routeRef = ref({ params: { addon: 'ops-copilot', subPath: ['ask'] } })
  const overlayStore = {
    available: true,
    open: false,
    addonOverlayMode: 'default',
    setAddonOverlayMode(m) { this.addonOverlayMode = m },
    openWithDraft() {},
    openOverlay() {},
    close() {},
  }
  const addonsRef = ref({
    loaded: true,
    loading: false,
    error: '',
    scope: 'org-1:ws-1',
    withPages: [
      { name: 'ops-copilot', displayName: 'Ops Copilot', logo: '', exportName: 'ops-copilot.railgrid.ai' },
      { name: 'infrastructure', displayName: 'Infrastructure', logo: '', exportName: 'infrastructure.railgrid.ai' },
    ],
    load: async () => {},
  })
  const tenant = { orgUUID: 'org-1', activeWorkspace: { uuid: 'ws-1', clusterName: 'c-1' } }
  const auth = { user: { userId: 'u-1', email: 'admin@example.com' }, getValidToken: async () => 'token' }
  const router = { resolve: target => ({ href: typeof target === 'string' ? target : target.path }), push: async () => {}, replace: async () => {} }
  const state = new Function(
    'ref', 'shallowRef', 'computed', 'watch', 'onMounted', 'onBeforeUnmount',
    'useRoute', 'useRouter', 'useAuthStore', 'useTenantStore', 'useThemeStore',
    'useAddonsStore', 'useAgentsOverlayStore', 'useTerminalSessionsStore', 'useScopedNavigation',
    'useAgentThreadReturn', 'useExpectedObjectCheck',
    'isOrganizationAddon', 'coreAddonScript', 'organizationAddonScript', 'loadAddonScript',
    'createAddonFetch', 'resolveAddonTarget', 'resourceRouteCatalog', 'useAddonContextUser',
    'AssistantHandlers', 'showAssistantPage', 'chatHandoffKey', 'takeChatHandoff', 'takeChatHandoffPayload',
    'setActiveAddonViewState', 'clearActiveAddonViewState',
    'POLL_INTERVAL_MS',
    'addonUIStatus', 'approveAddonUIRequest', 'buildChange', 'buildID',
    'forgetAddonUI', 'rememberAddonUI', 'rememberedAddonUI',
    'authFetch', 'loadAuth', 'kubeconfigURL', 'statusMessage', 'addonBindingsURL',
    'workspaceSubPath', 'pointKubeconfigAt', 'withToken', 'confirmDialog', 'toast',
    'AddonLogo', 'AIThreadsSkeleton', 'ResourceBackLink',
    'AGENTS_ADDON', 'document', 'window', 'customElements', 'setInterval', 'clearInterval',
    `${compiled}
    mount.value = { appendChild() {} }
    return { context, getEpoch: () => epoch }`,
  )(
    ref, shallowRef, computed, watch, () => {}, () => {},
    () => routeRef.value, () => router, () => auth, () => tenant, () => ({ resolved: 'dark' }),
    () => addonsRef.value, () => overlayStore, () => ({ openSession() {} }), () => ({ scopePath: p => `/org-1/ws-1${p}` }),
    () => ref(null), () => ref(null),
    () => false, () => ({ tag: `railgrid-addon-${routeRef.value.params.addon}` }), () => null, async () => {},
    () => async () => new Response(), () => null, () => [], useAddonContextUser,
    class { clear() {} add() { return () => {} } deliver() {} }, () => () => {}, () => 'k', () => undefined, () => undefined,
    () => {}, () => {}, 5000, () => null, () => ({}), () => 'keep', () => '',
    () => {}, () => {}, () => null,
    async () => new Response(), () => null, () => '', async () => '', () => '',
    () => '', () => null, t => t, async () => true, () => {},
    {}, {}, {},
    'agents', customDoc, {}, { get: () => function Dummy() {} }, () => 1, () => {},
  )

  await new Promise(resolve => setTimeout(resolve, 0))
  const copilotEl = mountedEl
  state.context(state.getEpoch()).setAssistantOverlay('hidden')
  await new Promise(resolve => setTimeout(resolve, 0))

  // Cross-addon navigation to infrastructure/instances must NOT push destination subPath/assistantAvailable onto copilotEl.
  routeRef.value.params = { addon: 'infrastructure', subPath: ['instances'] }
  await new Promise(resolve => setTimeout(resolve, 0))

  assert.equal(copilotEl.ctxLog.some(entry => entry.subPath === 'instances'), false)
})

test('AddonPage passes displayName in AddonContext.user and updates mounted elements when auth.self loads', async () => {
  let fetchSelfCalls = 0
  const auth = reactive({
    isAuthenticated: true,
    token: 'tok-1',
    user: { userId: 'u-1', email: '  cdwilhite0601@example.com  ' },
    self: null,
    fetchSelf: async () => { fetchSelfCalls += 1 },
    getValidToken: async () => 'token',
  })
  const page = setup({
    addon: 'agents',
    subPath: ['threads'],
    watch,
    auth,
    customElements: { get: () => function Dummy() {} },
  })
  await new Promise(resolve => setTimeout(resolve, 0))

  assert.equal(fetchSelfCalls, 1)
  assert.deepEqual(page.context(page.getEpoch()).user, {
    id: 'u-1',
    email: 'cdwilhite0601@example.com',
  })
  assert.equal('displayName' in page.context(page.getEpoch()).user, false)
  const initialCtx = page.mountNode.railgridContext
  assert.deepEqual(initialCtx.user, {
    id: 'u-1',
    email: 'cdwilhite0601@example.com',
  })

  // Resolving auth.self with blank displayName and matching email should not reassign railgridContext.
  auth.self = {
    user: 'u-1',
    email: 'cdwilhite0601@example.com',
    displayName: '   ',
    rbacIdentity: 'oidc:cdwilhite0601@example.com',
  }
  await nextTick()
  assert.equal(page.mountNode.railgridContext, initialCtx)

  auth.self = {
    user: 'u-1',
    email: 'cdwilhite0601@example.com',
    displayName: '  Craig Wilhite  ',
    rbacIdentity: 'oidc:cdwilhite0601@example.com',
  }
  await nextTick()

  assert.notEqual(page.mountNode.railgridContext, initialCtx)
  assert.deepEqual(page.context(page.getEpoch()).user, {
    id: 'u-1',
    email: 'cdwilhite0601@example.com',
    displayName: 'Craig Wilhite',
  })
  assert.deepEqual(page.mountNode.railgridContext.user, {
    id: 'u-1',
    email: 'cdwilhite0601@example.com',
    displayName: 'Craig Wilhite',
  })

  // Rotating session token in-place (while isAuthenticated stays true) re-invokes fetchSelf.
  auth.token = 'tok-2'
  await nextTick()
  assert.equal(fetchSelfCalls, 2)
  page.dispose()
})

test('AddonPage scopes remembered UI cache by user identity, attaches fast on warm revisit, and supports force reloadAddon', async () => {
  const orgAddon = 'addon-36321ff1-357f-48be-965a-785097ef7e78'
  const cachedStatus = {
    access: 'Allowed',
    digest: 'sha384-d1',
    script: `/organization-addons/org-1/${orgAddon}/grant-1/main.js`,
    author: true,
    development: false,
    canApprove: false,
    message: '',
  }
  const refreshedStatus = {
    ...cachedStatus,
    script: `/organization-addons/org-1/${orgAddon}/grant-2/main.js`,
  }
  const rememberedMap = new Map([[`u-1:org-1:ws-1:${orgAddon}`, cachedStatus]])
  let bindingCalls = 0
  const scriptLoadCalls = []

  const page = setup({
    addon: orgAddon,
    subPath: [],
    watch,
    extraAddons: [{ name: orgAddon, displayName: 'Worksuite', logo: '', exportName: 'worksuite.railgrid.ai' }],
    isOrganizationAddon: n => n.startsWith('addon-'),
    organizationAddonScript: (_org, _name, st) => ({ addon: orgAddon, src: st.script, tag: `railgrid-addon-${orgAddon}-abc` }),
    customElements: { get: tag => (tag === `railgrid-addon-${orgAddon}-abc` ? function Dummy() {} : undefined) },
    loadAddonScript: async (spec, _doc, force) => { scriptLoadCalls.push({ src: spec.src, force: Boolean(force) }) },
    rememberedAddonUI: k => rememberedMap.get(k) ?? null,
    rememberAddonUI: (k, st) => { rememberedMap.set(k, st) },
    forgetAddonUI: k => { rememberedMap.delete(k) },
    addonUIStatus: b => b.status.ui,
    buildChange: (shown, next) => (shown === next.digest ? 'keep' : 'load'),
    addonBindingsURL: () => '/bindings/ws',
    authFetch: async () => {
      bindingCalls++
      return new Response(JSON.stringify({ status: { ui: refreshedStatus } }), { status: 200 })
    },
  })

  // Cache key includes userKey; empty userKey disables cache key.
  assert.equal(page.uiScopeKey.value, `u-1:org-1:ws-1:${orgAddon}`)

  // Flush post-watch attach(): fast-path attaches synchronously with loading=false without calling loadAddonScript.
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(page.attached.value, true)
  assert.equal(page.loading.value, false)
  assert.equal(scriptLoadCalls.length, 0)
  assert.equal(bindingCalls >= 1, true, 'background poll() must revalidate remembered grant')

  // Background poll() updates remembered cache under user+tenant scope.
  await nextTick()
  assert.deepEqual(rememberedMap.get(`u-1:org-1:ws-1:${orgAddon}`), refreshedStatus)
  assert.equal(rememberedMap.get(`u-2:org-1:ws-1:${orgAddon}`), undefined)

  // reloadAddon() force-reloads the fresh grant script with force=true.
  page.mountNode.railgridContext.reloadAddon()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.deepEqual(scriptLoadCalls, [{ src: refreshedStatus.script, force: true }])
  page.dispose()

  // Another user (or unauthenticated state) never reuses u-1's cached grant.
  const pageOtherUser = setup({
    addon: orgAddon,
    subPath: [],
    auth: { user: { userId: 'u-2', email: 'other@example.com' }, getValidToken: async () => 'token-2' },
    extraAddons: [{ name: orgAddon, displayName: 'Worksuite', logo: '', exportName: 'worksuite.railgrid.ai' }],
    isOrganizationAddon: n => n.startsWith('addon-'),
  })
  assert.equal(pageOtherUser.uiScopeKey.value, `u-2:org-1:ws-1:${orgAddon}`)
  pageOtherUser.dispose()

  const pageAnon = setup({
    addon: orgAddon,
    subPath: [],
    auth: { user: null, getValidToken: async () => '' },
    extraAddons: [{ name: orgAddon, displayName: 'Worksuite', logo: '', exportName: 'worksuite.railgrid.ai' }],
    isOrganizationAddon: n => n.startsWith('addon-'),
  })
  assert.equal(pageAnon.uiScopeKey.value, '')
  pageAnon.dispose()
})
