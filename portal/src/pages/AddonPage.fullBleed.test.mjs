import assert from 'node:assert/strict'
import test from 'node:test'
import { readFileSync } from 'node:fs'
import ts from 'typescript'
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'

const source = readFileSync(new URL('./AddonPage.vue', import.meta.url), 'utf8')
const fullBleedSource = readFileSync(new URL('../addons/addonFullBleed.ts', import.meta.url), 'utf8')
const fullBleedMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(fullBleedSource.replace(/^import .*$/gm, ''), {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(fullBleedMod, fullBleedMod.exports)
const { expectsAddonFullBleed } = fullBleedMod.exports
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
  const docksStore = {
    mounted: ['notes'],
    available: addon => addon === 'notes',
    mountedDocks: () => [{ addon: 'notes', displayName: 'Notes' }],
    open() {},
    listMembers: async () => [{ user: 'ada', displayName: 'Ada' }],
  }
  const state = new Function(
    'ref', 'shallowRef', 'computed', 'watch', 'onMounted', 'onBeforeUnmount',
    'useRoute', 'useRouter', 'useAuthStore', 'useTenantStore', 'useThemeStore',
    'useAddonsStore', 'useAddonDocksStore', 'useAgentsOverlayStore', 'useTerminalSessionsStore', 'useScopedNavigation',
    'useAgentThreadReturn', 'useExpectedObjectCheck', 'requestOpenShellNavigation',
    'isOrganizationAddon', 'coreAddonScript', 'organizationAddonScript', 'loadAddonScript',
    'createAddonFetch', 'expectsAddonFullBleed', 'resolveAddonTarget', 'resourceRouteCatalog', 'useAddonContextUser',
    'AssistantHandlers', 'showAssistantPage', 'chatHandoffKey', 'takeChatHandoff', 'takeChatHandoffPayload',
    'setActiveAddonViewState', 'clearActiveAddonViewState',
    'buildDevServerFixDraft', 'fetchDevServerProcess', 'findDevAddonProject', 'isDevServerStopped',
    'addonUIStatus', 'approveAddonUIRequest', 'buildChange', 'isUnavailableEscalated', 'nextPollIntervalMs', 'buildID',
    'authFetch', 'notifySessionExpired', 'loadAuth', 'kubeconfigURL', 'statusMessage', 'addonBindingsURL',
    'workspaceSubPath', 'pointKubeconfigAt', 'withToken', 'confirmDialog', 'toast',
    'AddonLogo', 'AddonWorkbenchSkeleton', 'AIThreadsSkeleton', 'ResourceBackLink', 'StatusBadge', 'addonTrack', 'PROJECTS_PATH',
    'AGENTS_ADDON', 'MAX_ASSISTANT_DRAFT', 'document', 'window', 'customElements', 'setTimeout', 'clearTimeout', 'onAppendChildArg',
    `${compiled}
    mount.value = { appendChild(el) { onAppendChildArg?.(el) } }
    return { attached, attachedAddon, fullBleed, pendingFullBleed, pendingNeutralWorkbenchSkeleton, pendingThreadsSkeleton, isFullBleed, overlayMode, effectiveOverlayMode, assistantAvailable, loading, approving, failure, gate, showAddonHeader, addonOwnsThreadReturn, isDevUnavailable, unavailableSince, unavailableEscalated, devProject, devServer, serverStopped, devServerLog, projectHref, buildNotice, checking, context, attach, detach, poll, checkNow, askAssistantToFix, getEpoch: () => epoch }`,
  )(
    ref, shallowRef, computed, overrides.watch ?? (() => {}), () => {}, overrides.onBeforeUnmount ?? (() => {}),
    () => route.value, () => router, () => auth, () => tenant, () => ({ resolved: 'dark' }),
    () => addons.value, () => docksStore, () => overlayStore, () => ({ openSession() {} }), () => ({ scopePath: p => `/org-1/ws-1${p}` }),
    overrides.useAgentThreadReturn ?? (() => ref(null)), () => ref(null), overrides.requestOpenShellNavigation ?? (() => {}),
    overrides.isOrganizationAddon ?? (() => false), () => ({ tag: `railgrid-addon-${route.value.params.addon}` }), overrides.organizationAddonScript ?? (() => null), loadAddonScript,
    () => async () => new Response(), expectsAddonFullBleed, () => null, () => [], useAddonContextUser,
    class { clear() {} add() { return () => {} } deliver() {} }, () => () => {}, () => 'k', () => undefined, () => undefined,
    overrides.setActiveAddonViewState ?? (() => {}), overrides.clearActiveAddonViewState ?? (() => {}),
    overrides.buildDevServerFixDraft ?? ((d, p, l) => `${d}:${p}:${l}`),
    overrides.fetchDevServerProcess ?? (async () => null),
    overrides.findDevAddonProject ?? (async () => ''),
    overrides.isDevServerStopped ?? (proc => Boolean(proc?.configured && !proc.running)),
    overrides.addonUIStatus ?? (() => null), () => ({}), overrides.buildChange ?? (() => 'keep'),
    overrides.isUnavailableEscalated ?? ((since, now = Date.now()) => since !== null && now - since >= 60_000),
    overrides.nextPollIntervalMs ?? ((access, escalated, stopped) => (access === 'Unavailable' && !escalated && !stopped ? 3000 : 15000)),
    () => '',
    overrides.authFetch ?? (async () => new Response()), () => {}, () => null, () => '', async () => '', () => '',
    () => '', () => null, t => t, async () => true, overrides.toast ?? (() => {}),
    {}, {}, {}, {}, {}, () => () => {}, '/addons/agents/projects',
    'agents', 8000, overrides.document ?? { visibilityState: 'visible', addEventListener() {}, removeEventListener() {}, createElement: () => mountNode }, {}, customElementsObj,
    overrides.setTimeout ?? (() => 1), overrides.clearTimeout ?? (() => {}), onAppendChild,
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
  const headerMatch = template.match(/<header v-if="showAddonHeader"[\s\S]*?<\/header>/)
  assert.ok(headerMatch, 'expected host header block')
  assert.match(headerMatch[0], /<AddonLogo :logo="addon\.logo" active \/>[\s\S]*<h1[\s\S]*\{\{\s*addon\.displayName\s*\}\}/)
  assert.doesNotMatch(headerMatch[0], /<StatusBadge\b/)
  assert.doesNotMatch(headerMatch[0], /addon\.exportName/)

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

  const studio = setup({
    addon: 'railframe',
    subPath: ['studio'],
    loaded: true,
    extraAddons: [{
      name: 'railframe',
      displayName: 'Railframe',
      logo: '',
      exportName: 'railframe.example.dev',
      pages: [{ displayName: 'Studio', path: 'studio', fullBleed: true }],
      resourceRoutes: [],
    }],
  })
  studio.loading.value = true
  assert.equal(studio.pendingFullBleed.value, true)
  assert.equal(studio.pendingNeutralWorkbenchSkeleton.value, true)
  assert.equal(studio.showAddonHeader.value, false)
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

test('AddonPage context lists the mounted docks and the members only while its epoch is current', async () => {
  const page = setup({ addon: 'infrastructure', subPath: [] })
  const current = page.context(page.getEpoch())
  assert.deepEqual(current.docks(), [{ addon: 'notes', displayName: 'Notes' }])
  assert.deepEqual(await current.members(), [{ user: 'ada', displayName: 'Ada' }])
  assert.equal(current.dockAvailable('notes'), true)

  const stale = page.context(page.getEpoch() - 1)
  assert.deepEqual(stale.docks(), [])
  await assert.rejects(stale.members(), /closed/)
  page.dispose()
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

  // Structured quote-only drafts pass through when overlay is available.
  ctxCopilot.setAssistantOverlay('default')
  await Promise.resolve()
  const quotePayload = { quotes: [{ text: 'Q1\t10\nQ2\t20', label: 'Revenue!A1:B2', source: 'FY27 Model' }] }
  page.context(page.getEpoch()).askAssistant(quotePayload)
  assert.deepEqual(drafted, { text: '', quotes: quotePayload.quotes })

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
    'useAddonsStore', 'useAddonDocksStore', 'useAgentsOverlayStore', 'useTerminalSessionsStore', 'useScopedNavigation',
    'useAgentThreadReturn', 'useExpectedObjectCheck', 'requestOpenShellNavigation',
    'isOrganizationAddon', 'coreAddonScript', 'organizationAddonScript', 'loadAddonScript',
    'createAddonFetch', 'expectsAddonFullBleed', 'resolveAddonTarget', 'resourceRouteCatalog', 'useAddonContextUser',
    'AssistantHandlers', 'showAssistantPage', 'chatHandoffKey', 'takeChatHandoff', 'takeChatHandoffPayload',
    'setActiveAddonViewState', 'clearActiveAddonViewState',
    'buildDevServerFixDraft', 'fetchDevServerProcess', 'findDevAddonProject', 'isDevServerStopped',
    'addonUIStatus', 'approveAddonUIRequest', 'buildChange', 'isUnavailableEscalated', 'nextPollIntervalMs', 'buildID',
    'authFetch', 'notifySessionExpired', 'loadAuth', 'kubeconfigURL', 'statusMessage', 'addonBindingsURL',
    'workspaceSubPath', 'pointKubeconfigAt', 'withToken', 'confirmDialog', 'toast',
    'AddonLogo', 'AddonWorkbenchSkeleton', 'AIThreadsSkeleton', 'ResourceBackLink', 'StatusBadge', 'addonTrack', 'PROJECTS_PATH',
    'AGENTS_ADDON', 'document', 'window', 'customElements', 'setTimeout', 'clearTimeout',
    `${compiled}
    mount.value = { appendChild() {} }
    return { context, getEpoch: () => epoch }`,
  )(
    ref, shallowRef, computed, watch, () => {}, () => {},
    () => routeRef.value, () => router, () => auth, () => tenant, () => ({ resolved: 'dark' }),
    () => addonsRef.value, () => ({ mounted: [], available: () => false, open() {}, mountedDocks: () => [], listMembers: async () => [] }), () => overlayStore, () => ({ openSession() {} }), () => ({ scopePath: p => `/org-1/ws-1${p}` }),
    () => ref(null), () => ref(null), () => {},
    () => false, () => ({ tag: `railgrid-addon-${routeRef.value.params.addon}` }), () => null, async () => {},
    () => async () => new Response(), expectsAddonFullBleed, () => null, () => [], useAddonContextUser,
    class { clear() {} add() { return () => {} } deliver() {} }, () => () => {}, () => 'k', () => undefined, () => undefined,
    () => {}, () => {},
    () => '', async () => null, async () => '', () => false,
    () => null, () => ({}), () => 'keep', () => false, () => 15000, () => '',
    async () => new Response(), () => {}, () => null, () => '', async () => '', () => '',
    () => '', () => null, t => t, async () => true, () => {},
    {}, {}, {}, {}, {}, () => () => {}, '/addons/agents/projects',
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

test('openNavigation requests shell navigation only while epoch is current', () => {
  let calls = 0
  const page = setup({ requestOpenShellNavigation: () => { calls += 1 } })
  const ctx1 = page.context(page.getEpoch())
  ctx1.openNavigation()
  assert.equal(calls, 1)

  page.detach()
  ctx1.openNavigation()
  assert.equal(calls, 1)

  const ctx2 = page.context(page.getEpoch())
  ctx2.openNavigation()
  assert.equal(calls, 2)
})

test('AddonPage keeps a mounted dev add-on attached during Unavailable and swaps cleanly with toast on recovery', async () => {
  const addonName = 'addon-0f3c2a7e-1b2c-4d5e-8f90-1234567890ab'
  let currentStatus = { access: 'Allowed', digest: 'd1', script: '/organization-addons/org-1/addon/g1/main.js', author: true, development: true, canApprove: false, message: '' }
  const scheduledDelays = []
  const toasts = []
  const page = setup({
    addon: addonName,
    extraAddons: [{ name: addonName, displayName: 'Railframe (dev)', logo: '', exportName: 'railframe.example.com' }],
    isOrganizationAddon: () => true,
    organizationAddonScript: (_org, _name, s) => ({ addon: addonName, src: s.script, tag: `railgrid-addon-${addonName}-${s.digest}`, integrity: s.digest }),
    authFetch: async () => new Response('{}', { status: 200 }),
    addonUIStatus: () => currentStatus,
    buildChange: (shown, next) => {
      if (!next) return 'stop'
      if (next.access === 'Unavailable') return shown ? 'unavailable' : 'stop'
      if (next.access !== 'Allowed' || !next.digest || !next.script) return 'stop'
      return next.digest === shown ? 'keep' : 'load'
    },
    setTimeout: (_fn, ms) => { scheduledDelays.push(ms); return scheduledDelays.length },
    toast: (tone, message) => toasts.push({ tone, message }),
  })

  await page.attach()
  assert.equal(page.attached.value, true)
  assert.equal(scheduledDelays.at(-1), 15_000)

  // Poll returns Unavailable: element stays mounted, poll switches to 3s.
  currentStatus = { access: 'Unavailable', digest: '', script: '', author: true, development: true, canApprove: false, message: 'rebuilding' }
  await page.poll()
  assert.equal(page.attached.value, true)
  assert.notEqual(page.unavailableSince.value, null)
  assert.equal(scheduledDelays.at(-1), 3_000)

  // Recovery with new build digest swaps in and toasts.
  currentStatus = { access: 'Allowed', digest: 'd2', script: '/organization-addons/org-1/addon/g2/main.js', author: true, development: true, canApprove: false, message: '' }
  await page.poll()
  assert.equal(page.attached.value, true)
  assert.equal(page.unavailableSince.value, null)
  assert.equal(scheduledDelays.at(-1), 15_000)
  assert.deepEqual(toasts, [{ tone: 'ok', message: 'Loaded a new version of Railframe (dev).' }])

  // Security revocation still detaches immediately.
  currentStatus = { access: 'ApprovalRequired', digest: 'd2', script: '', author: false, development: false, canApprove: true, message: 'approve' }
  await page.poll()
  assert.equal(page.attached.value, false)
  assert.equal(page.gate.value?.access, 'ApprovalRequired')
  page.dispose()
})

test('AddonPage loads development-status on unattached dev Unavailable and hands logs to assistant', async () => {
  const addonName = 'addon-0f3c2a7e-1b2c-4d5e-8f90-1234567890ab'
  const drafts = []
  const scheduledDelays = []
  const page = setup({
    addon: addonName,
    extraAddons: [{ name: addonName, displayName: 'Railframe (dev)', logo: '', exportName: 'railframe.example.com' }],
    overlay: { available: true, openWithDraft: text => drafts.push(text) },
    isOrganizationAddon: () => true,
    authFetch: async () => new Response('{}', { status: 200 }),
    addonUIStatus: () => ({ access: 'Unavailable', digest: '', script: '', author: true, development: true, canApprove: false, message: 'rebuilding' }),
    findDevAddonProject: async () => 'railframe',
    fetchDevServerProcess: async () => ({ configured: true, running: false, portReachable: false, logTail: 'undefined: SequenceTrack\nFAIL: exit status 1' }),
    setTimeout: (_fn, ms) => { scheduledDelays.push(ms); return scheduledDelays.length },
  })

  await page.attach()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(page.attached.value, false)
  assert.equal(page.showAddonHeader.value, true)
  assert.equal(page.devProject.value, 'railframe')
  assert.equal(page.projectHref.value, '/org-1/ws-1/addons/agents/projects/railframe')
  assert.equal(page.serverStopped.value, true)
  assert.match(page.devServerLog.value, /undefined: SequenceTrack/)
  assert.equal(scheduledDelays.at(-1), 15_000)

  page.askAssistantToFix()
  assert.equal(drafts.length, 1)
  assert.match(drafts[0], /Railframe \(dev\)/)
  assert.match(drafts[0], /undefined: SequenceTrack/)
  page.dispose()
})

test('AddonPage does not wedge devDiagnosticsInFlight when detach runs mid-lookup', async () => {
  const addonName = 'addon-0f3c2a7e-1b2c-4d5e-8f90-1234567890ab'
  let resolveLookup
  let lookupCalls = 0
  let processCalls = 0
  const page = setup({
    addon: addonName,
    extraAddons: [{ name: addonName, displayName: 'Railframe (dev)', logo: '', exportName: 'railframe.example.com' }],
    isOrganizationAddon: () => true,
    authFetch: async () => new Response('{}', { status: 200 }),
    addonUIStatus: () => ({ access: 'Unavailable', digest: '', script: '', author: true, development: true, canApprove: false, message: 'rebuilding' }),
    findDevAddonProject: () => {
      lookupCalls += 1
      if (lookupCalls === 1) return new Promise(resolve => { resolveLookup = resolve })
      return Promise.resolve('railframe')
    },
    fetchDevServerProcess: async () => {
      processCalls += 1
      return { configured: true, running: false, portReachable: false, logTail: 'build failed' }
    },
  })

  await page.attach()
  assert.equal(lookupCalls, 1)
  // Supersede/detach while first lookup is still pending.
  page.detach()
  resolveLookup('')
  await new Promise(resolve => setTimeout(resolve, 0))

  // A subsequent attach should still run diagnostics and resolve serverStopped.
  await page.attach()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(lookupCalls, 2)
  assert.equal(processCalls, 1)
  assert.equal(page.serverStopped.value, true)
  page.dispose()
})

test('AddonPage ignores dev diagnostics for non-authors and relaxes polling after 60s escalation', async () => {
  const addonName = 'addon-0f3c2a7e-1b2c-4d5e-8f90-1234567890ab'
  let lookupCalls = 0
  const scheduledDelays = []
  const nonAuthorPage = setup({
    addon: addonName,
    extraAddons: [{ name: addonName, displayName: 'Railframe (dev)', logo: '', exportName: 'railframe.example.com' }],
    isOrganizationAddon: () => true,
    authFetch: async () => new Response('{}', { status: 200 }),
    addonUIStatus: () => ({ access: 'Unavailable', digest: '', script: '', author: false, development: true, canApprove: false, message: 'unavailable' }),
    findDevAddonProject: async () => { lookupCalls += 1; return 'railframe' },
  })
  await nonAuthorPage.attach()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(nonAuthorPage.isDevUnavailable.value, false)
  assert.equal(lookupCalls, 0)
  nonAuthorPage.dispose()

  const escalatedPage = setup({
    addon: addonName,
    extraAddons: [{ name: addonName, displayName: 'Railframe (dev)', logo: '', exportName: 'railframe.example.com' }],
    isOrganizationAddon: () => true,
    authFetch: async () => new Response('{}', { status: 200 }),
    addonUIStatus: () => ({ access: 'Unavailable', digest: '', script: '', author: true, development: true, canApprove: false, message: 'rebuilding' }),
    buildChange: (shown, next) => {
      if (!next) return 'stop'
      if (next.access === 'Unavailable') return shown ? 'unavailable' : 'stop'
      if (next.access !== 'Allowed' || !next.digest || !next.script) return 'stop'
      return next.digest === shown ? 'keep' : 'load'
    },
    findDevAddonProject: async () => '',
    setTimeout: (_fn, ms) => { scheduledDelays.push(ms); return scheduledDelays.length },
  })
  await escalatedPage.attach()
  assert.equal(scheduledDelays.at(-1), 3_000)
  escalatedPage.unavailableSince.value = Date.now() - 61_000
  await escalatedPage.poll()
  assert.equal(escalatedPage.unavailableEscalated.value, true)
  assert.equal(scheduledDelays.at(-1), 15_000)
  escalatedPage.dispose()
})

test('AddonPage resets escalation and speeds polling back to 3s when a stopped server restarts', async () => {
  const addonName = 'addon-0f3c2a7e-1b2c-4d5e-8f90-1234567890ab'
  let proc = { configured: true, running: false, portReachable: false, logTail: 'compile error' }
  const scheduledDelays = []
  const page = setup({
    addon: addonName,
    extraAddons: [{ name: addonName, displayName: 'Railframe (dev)', logo: '', exportName: 'railframe.example.com' }],
    isOrganizationAddon: () => true,
    authFetch: async () => new Response('{}', { status: 200 }),
    addonUIStatus: () => ({ access: 'Unavailable', digest: '', script: '', author: true, development: true, canApprove: false, message: 'rebuilding' }),
    buildChange: (shown, next) => {
      if (!next) return 'stop'
      if (next.access === 'Unavailable') return shown ? 'unavailable' : 'stop'
      if (next.access !== 'Allowed' || !next.digest || !next.script) return 'stop'
      return next.digest === shown ? 'keep' : 'load'
    },
    findDevAddonProject: async () => 'railframe',
    fetchDevServerProcess: async () => proc,
    setTimeout: (_fn, ms) => { scheduledDelays.push(ms); return scheduledDelays.length },
  })

  await page.attach()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(page.serverStopped.value, true)
  assert.equal(scheduledDelays.at(-1), 15_000)

  // Simulate >60s elapsed while stopped, then server starts rebuilding again.
  page.unavailableSince.value = Date.now() - 90_000
  proc = { configured: true, running: true, portReachable: false }
  await page.poll()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(page.serverStopped.value, false)
  assert.equal(page.unavailableEscalated.value, false)
  assert.equal(scheduledDelays.at(-1), 3_000)
  page.dispose()
})

test('AddonPage does not schedule poll timers while the tab is hidden', async () => {
  const addonName = 'addon-0f3c2a7e-1b2c-4d5e-8f90-1234567890ab'
  const scheduledDelays = []
  const hiddenDoc = { visibilityState: 'hidden', addEventListener() {}, removeEventListener() {}, createElement: () => ({}) }
  const page = setup({
    addon: addonName,
    extraAddons: [{ name: addonName, displayName: 'Railframe (dev)', logo: '', exportName: 'railframe.example.com' }],
    isOrganizationAddon: () => true,
    authFetch: async () => new Response('{}', { status: 200 }),
    addonUIStatus: () => ({ access: 'Unavailable', digest: '', script: '', author: true, development: true, canApprove: false, message: 'rebuilding' }),
    document: hiddenDoc,
    setTimeout: (_fn, ms) => { scheduledDelays.push(ms); return scheduledDelays.length },
  })

  await page.attach()
  await page.poll()
  assert.equal(scheduledDelays.length, 0)
  page.dispose()
})

test('AddonPage re-arms polling when poll fires while approving or loading', async () => {
  const addonName = 'addon-0f3c2a7e-1b2c-4d5e-8f90-1234567890ab'
  const scheduledDelays = []
  let readCalls = 0
  const page = setup({
    addon: addonName,
    extraAddons: [{ name: addonName, displayName: 'Railframe (dev)', logo: '', exportName: 'railframe.example.com' }],
    isOrganizationAddon: () => true,
    authFetch: async () => new Response('{}', { status: 200 }),
    addonUIStatus: () => {
      readCalls += 1
      return { access: 'ApprovalRequired', digest: 'd1', script: '', author: false, development: false, canApprove: true, message: 'approve' }
    },
    setTimeout: (_fn, ms) => { scheduledDelays.push(ms); return scheduledDelays.length },
  })

  await page.attach()
  assert.equal(readCalls, 1)
  assert.equal(scheduledDelays.length, 1)

  page.approving.value = true
  await page.poll()
  assert.equal(readCalls, 1)
  assert.equal(scheduledDelays.length, 2)
  assert.equal(scheduledDelays.at(-1), 15_000)

  page.approving.value = false
  page.loading.value = true
  await page.poll()
  assert.equal(readCalls, 1)
  assert.equal(scheduledDelays.length, 3)
  assert.equal(scheduledDelays.at(-1), 15_000)
  page.dispose()
})

test('AddonPage falls back cleanly when development-status lookup returns null', async () => {
  const addonName = 'addon-0f3c2a7e-1b2c-4d5e-8f90-1234567890ab'
  const page = setup({
    addon: addonName,
    extraAddons: [{ name: addonName, displayName: 'Railframe (dev)', logo: '', exportName: 'railframe.example.com' }],
    isOrganizationAddon: () => true,
    authFetch: async () => new Response('{}', { status: 200 }),
    addonUIStatus: () => ({ access: 'Unavailable', digest: '', script: '', author: true, development: true, canApprove: false, message: 'rebuilding' }),
    findDevAddonProject: async () => '',
    fetchDevServerProcess: async () => null,
  })

  await page.attach()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(page.attached.value, false)
  assert.equal(page.serverStopped.value, false)
  assert.equal(page.devServerLog.value, '')
  assert.equal(page.projectHref.value, '/org-1/ws-1/addons/agents/projects')
  page.dispose()
})
