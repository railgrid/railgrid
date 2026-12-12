import assert from 'node:assert/strict'
import test from 'node:test'
import { readFileSync } from 'node:fs'
import ts from 'typescript'
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'

const source = readFileSync(new URL('./AddonPage.vue', import.meta.url), 'utf8')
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
  const auth = {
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
    __mounted: false,
  }
  const loadAddonScript = overrides.loadAddonScript ?? (async () => {})
  const customElementsObj = overrides.customElements ?? { get: () => undefined }

  const state = new Function(
    'ref', 'shallowRef', 'computed', 'watch', 'onMounted', 'onBeforeUnmount',
    'useRoute', 'useRouter', 'useAuthStore', 'useTenantStore', 'useThemeStore',
    'useAddonsStore', 'useAgentsOverlayStore', 'useTerminalSessionsStore', 'useScopedNavigation',
    'useAgentThreadReturn', 'useExpectedObjectCheck',
    'isOrganizationAddon', 'coreAddonScript', 'organizationAddonScript', 'loadAddonScript',
    'createAddonFetch', 'resolveAddonTarget', 'resourceRouteCatalog',
    'AssistantHandlers', 'showAssistantPage', 'chatHandoffKey', 'takeChatHandoff', 'takeChatHandoffPayload',
    'setActiveAddonViewState', 'clearActiveAddonViewState',
    'POLL_INTERVAL_MS',
    'addonUIStatus', 'approveAddonUIRequest', 'buildChange', 'buildID',
    'authFetch', 'loadAuth', 'kubeconfigURL', 'statusMessage', 'addonBindingsURL',
    'workspaceSubPath', 'pointKubeconfigAt', 'withToken', 'confirmDialog', 'toast',
    'AddonLogo', 'AIThreadsSkeleton', 'ResourceBackLink',
    'AGENTS_ADDON', 'document', 'window', 'customElements', 'setInterval', 'clearInterval',
    `${compiled}
    mount.value = { appendChild() {} }
    return { attached, fullBleed, pendingFullBleed, pendingThreadsSkeleton, isFullBleed, overlayMode, effectiveOverlayMode, loading, failure, gate, showAddonHeader, addonOwnsThreadReturn, context, attach, detach, getEpoch: () => epoch }`,
  )(
    ref, shallowRef, computed, () => {}, () => {}, () => {},
    () => route.value, () => router, () => auth, () => tenant, () => ({ resolved: 'dark' }),
    () => addons.value, () => ({ available: false, open: false, addonOverlayMode: 'default', setAddonOverlayMode(m) { this.addonOverlayMode = m }, openWithDraft() {}, openOverlay() {}, close() {} }), () => ({ openSession() {} }), () => ({ scopePath: p => `/org-1/ws-1${p}` }),
    overrides.useAgentThreadReturn ?? (() => ref(null)), () => ref(null),
    () => false, () => ({ tag: `railgrid-addon-${route.value.params.addon}` }), () => null, loadAddonScript,
    () => async () => new Response(), () => null, () => [],
    class { clear() {} add() { return () => {} } deliver() {} }, () => () => {}, () => 'k', () => undefined, () => undefined,
    overrides.setActiveAddonViewState ?? (() => {}), overrides.clearActiveAddonViewState ?? (() => {}),
    5000,
    () => null, () => ({}), () => 'keep', () => '',
    async () => new Response(), () => null, () => '', async () => '', () => '',
    () => '', () => null, t => t, async () => true, () => {},
    {}, {}, {},
    'agents', { visibilityState: 'visible', addEventListener() {}, removeEventListener() {}, createElement: () => mountNode }, {}, customElementsObj, () => 1, () => {},
  )
  return { ...state, route, dispose: () => { active = false; state.detach() } }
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
  const release = ctx.agentThreadReturn?.claim()
  assert.equal(page.addonOwnsThreadReturn.value, true)

  release?.()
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
