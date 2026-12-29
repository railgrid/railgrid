import assert from 'node:assert/strict'
import test from 'node:test'
import { readFileSync } from 'node:fs'
import { parse, compileScript, compileTemplate } from '@vue/compiler-sfc'
import ts from 'typescript'
import * as Vue from 'vue'
import * as ServerRenderer from 'vue/server-renderer'

const { descriptor } = parse(readFileSync(new URL('./AccountAccessMenu.vue', import.meta.url), 'utf8'))
const transpile = source => ts.transpileModule(source, { compilerOptions: {
  module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022,
} }).outputText
const script = compileScript(descriptor, { id: 'account-menu' })
const billingFlowExports = {}
new Function('exports', transpile(readFileSync(new URL('../lib/billing-flow.ts', import.meta.url), 'utf8')))(billingFlowExports)
const template = compileTemplate({
  id: 'account-menu', filename: 'AccountAccessMenu.vue', source: descriptor.template.content, ssr: true, ssrCssVars: [],
  compilerOptions: { bindingMetadata: script.bindings },
})
assert.deepEqual(template.errors, [])

// menu loads the menu's real script and template for a caller in the given state.
function menu({ token, isManager }) {
  const probes = []
  const billingProbes = []
  const auth = Vue.reactive({ token, user: { userId: 'alice', email: 'alice@example.test' }, self: null, memberId: 'alice@example.test', fetchSelf() {} })
  const management = Vue.reactive({ isManager, checkAccess() { probes.push(auth.token) } })
  const icon = { render: () => null }
  const modules = {
    vue: { ...Vue, useId: () => 'account-test', onBeforeUnmount() {} },
    'vue/server-renderer': ServerRenderer,
    'vue-router': { useRoute: () => ({ fullPath: '/org-a/ws/', path: '/org-a/ws/' }) },
    'lucide-vue-next': new Proxy({}, { get: () => icon }),
    '@/auth/token': { authSessionRevision: () => 0 },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/management': { useManagementStore: () => management },
    '@/stores/tenant': { useTenantStore: () => Vue.reactive({
      orgUUID: 'org-a',
      workspaceUUID: 'ws',
      orgs: [],
      fetchOrgBilling: async (org) => {
        billingProbes.push({ org, token: auth.token })
        return { installed: false, plans: [] }
      },
    }) },
    '@/stores/theme': { useThemeStore: () => ({ mode: 'light', setMode() {} }) },
    '@/lib/billing-flow': billingFlowExports,
    '@/portalkit/InlineNotification.vue': { default: { render: () => null } },
    '@/portalkit/focusTrap': {
      acquireShellMainInert: () => () => {},
      isEscapeDismissEvent: e => e.key === 'Escape' && !e.defaultPrevented && !e.isComposing && e.keyCode !== 229,
      trapTabInContainer: () => {},
    },
    '@/portalkit/useClipboardFeedback': { useClipboardFeedback: () => ({
      copiedField: Vue.ref(null), pendingField: Vue.ref(null), errors: Vue.ref({}), copy: async () => true,
    }) },
    '@/composables/useScopedNavigation': { useScopedNavigation: () => ({
      scopePath: path => `/org-a/ws${path}`, routePath: Vue.ref('/'),
    }) },
    '@/composables/useSidebarExpansion': { useMobileViewport: () => Vue.ref(false) },
  }
  const load = (code) => {
    const exports = {}
    new Function('require', 'exports', code)(id => {
      assert.ok(modules[id], `Unexpected import: ${id}`)
      return modules[id]
    }, exports)
    return exports
  }
  const component = load(transpile(script.content)).default
  component.ssrRender = load(transpile(template.code)).ssrRender
  return { component, probes, billingProbes, auth, management }
}

// render returns the HTML of the open menu.
async function render(state) {
  const { component } = menu(state)
  const base = component.setup
  // Open the menu before the first render; the panel is closed by default.
  component.setup = (props, context) => {
    const setupState = base(props, context)
    setupState.isOpen.value = true
    if (state.canUpgrade !== undefined) setupState.canUpgrade.value = state.canUpgrade
    return setupState
  }
  const app = Vue.createSSRApp(component)
  app.component('router-link', {
    props: ['to'],
    setup: (props, { slots }) => () => {
      const href = typeof props.to === 'string'
        ? props.to
        : `${props.to.path}${props.to.query ? `?${new URLSearchParams(props.to.query).toString()}` : ''}`
      return Vue.h('a', { href }, slots.default?.())
    },
  })
  const context = {}
  await ServerRenderer.renderToString(app, context)
  return Object.values(context.teleports ?? {}).join('')
}

// run starts the menu's script as a live component would, watchers included.
function run(state) {
  const loaded = menu(state)
  const scope = Vue.effectScope()
  scope.run(() => loaded.component.setup({ expanded: false }, { expose() {}, emit() {} }))
  return { ...loaded, stop: () => scope.stop() }
}

const managementLink = /<a href="\/management"[^>]*>[\s\S]*?Management[\s\S]*?<\/a>/
const upgradeLink = /<a href="\/org-a\/ws\/settings\/organizations\?panel=billing&amp;review=1"[^>]*>[\s\S]*?Upgrade plan[\s\S]*?<\/a>/

test('the Upgrade plan CTA is rendered above Logout only when eligible', async () => {
  const eligible = await render({ token: 'bearer-1', isManager: false, canUpgrade: true })
  assert.match(eligible, upgradeLink)
  assert.ok(eligible.indexOf('Upgrade plan') < eligible.indexOf('Logout'), 'Upgrade plan appears above Logout')

  const ineligible = await render({ token: 'bearer-1', isManager: false, canUpgrade: false })
  assert.doesNotMatch(ineligible, /Upgrade plan/)
})

test('the Management entry is offered to a platform manager only', async () => {
  const manager = await render({ token: 'bearer-1', isManager: true })
  assert.match(manager, /Settings/, 'the open menu is what was rendered')
  assert.match(manager, managementLink)
  for (const isManager of [false, null]) {
    const other = await render({ token: 'bearer-1', isManager })
    assert.match(other, /Settings/)
    assert.doesNotMatch(other, /\/management/, `isManager ${isManager}`)
    assert.doesNotMatch(other, /Management/)
  }
})

test('the menu asks once per signed-in identity, and never while signed out', async () => {
  const unknown = run({ token: 'bearer-1', isManager: null })
  assert.deepEqual(unknown.probes, ['bearer-1'])
  // The store answers; a settled answer is not asked again.
  unknown.management.isManager = false
  await Vue.nextTick()
  assert.equal(unknown.probes.length, 1)
  // An account change resets the store's answer, which asks for the new identity.
  unknown.management.isManager = null
  await Vue.nextTick()
  assert.equal(unknown.probes.length, 2)
  unknown.stop()

  const manager = run({ token: 'bearer-1', isManager: true })
  assert.deepEqual(manager.probes, [])
  manager.stop()

  const signedOut = run({ token: null, isManager: null })
  assert.deepEqual(signedOut.probes, [])
  assert.deepEqual(signedOut.billingProbes, [])
  // Signing in asks for the identity that signed in.
  signedOut.auth.token = 'bearer-2'
  await Vue.nextTick()
  assert.deepEqual(signedOut.probes, ['bearer-2'])
  assert.deepEqual(signedOut.billingProbes, [{ org: 'org-a', token: 'bearer-2' }])
  signedOut.stop()
})
