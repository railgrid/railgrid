import assert from 'node:assert/strict'
import test from 'node:test'
import { readFileSync } from 'node:fs'
import { parse, compileScript } from '@vue/compiler-sfc'
import ts from 'typescript'
import * as Vue from 'vue'
import { validateAskAgentRequest } from '../../../provider-sdk/portalkit/agent-context.ts'

function loadCreateProviderContext() {
  const source = readFileSync(new URL('./providerContext.ts', import.meta.url), 'utf8')
  const transpiled = ts.transpileModule(source, { compilerOptions: {
    module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022,
  } }).outputText
  const exports = {}
  const modules = {
    './providerFetch': { createProviderFetch: () => async () => new Response() },
  }
  new Function('require', 'exports', transpiled)(id => modules[id] ?? {}, exports)
  return exports.createProviderContext
}

test('validateAskAgentRequest enforces length, single-line control chars, and resource shape', () => {
  assert.deepEqual(validateAskAgentRequest({
    question: '  Why is jellyfin not ready?  ',
    resource: { apiVersion: 'edges.railgrid.ai/v1alpha1', kind: 'Service', name: 'jellyfin', resource: 'services' },
    surface: 'row',
  }), {
    question: 'Why is jellyfin not ready?',
    resource: { apiVersion: 'edges.railgrid.ai/v1alpha1', kind: 'Service', name: 'jellyfin', resource: 'services' },
    surface: 'row',
  })

  assert.equal(validateAskAgentRequest({ question: '' }), null)
  assert.equal(validateAskAgentRequest({ question: '   ' }), null)
  assert.equal(validateAskAgentRequest({ question: 'a'.repeat(501) }), null)
  assert.equal(validateAskAgentRequest({ question: 'line1\nline2' }), null)
  assert.equal(validateAskAgentRequest({ question: 'bad\u0000char' }), null)
  assert.equal(validateAskAgentRequest({ question: 'Valid?', resource: { apiVersion: 'v1', kind: 'badKind', name: 'x' } }), null)
})

test('createProviderContext fences askAgent when the context expires', () => {
  const createProviderContext = loadCreateProviderContext()
  let current = true
  let calls = 0
  const ctx = createProviderContext({
    user: { userId: 'alice' },
    tenant: 'c1',
    orgUUID: 'org-1',
    workspaceUUID: 'ws-1',
    theme: 'light',
    basePath: '/ui/providers/edges',
    askAgentAvailable: true,
    askAgent: () => { calls++; return true },
  }, {
    providerName: 'edges',
    isCurrent: () => current,
    scope: () => ({ token: 'tok', orgUUID: 'org-1', workspaceUUID: 'ws-1' }),
    getToken: async () => 'tok',
    onUnauthorized: () => {},
  })

  assert.equal(ctx.askAgent?.({ question: 'Why is edge disconnected?' }), true)
  assert.equal(calls, 1)
  current = false
  assert.equal(ctx.askAgent?.({ question: 'Why is edge disconnected?' }), false)
  assert.equal(calls, 1)
})

test('AskButton renders only when askAgentAvailable is true and forwards question, resource, and surface', () => {
  const sfc = readFileSync(new URL('../../../provider-sdk/portalkit-vue/AskButton.vue', import.meta.url), 'utf8')
  const { descriptor } = parse(sfc)
  const compiled = compileScript(descriptor, { id: 'ask-btn', inlineTemplate: true })
  const code = ts.transpileModule(compiled.content, { compilerOptions: {
    module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022,
  } }).outputText
  const exports = {}
  const Icon = { setup: () => () => Vue.h('svg') }
  new Function('require', 'exports', code)(id => {
    if (id === 'vue') return Vue
    if (id === 'lucide-vue-next') return { Hexagon: Icon }
    throw new Error(`Unexpected import: ${id}`)
  }, exports)

  const renderer = Vue.createRenderer({
    createElement: type => ({ type, props: {}, children: [] }),
    createText: text => ({ text }),
    createComment: () => ({}),
    setText: (n, t) => { n.text = t },
    setElementText: (n, t) => { n.text = t },
    patchProp: (n, k, _, v) => { n.props[k] = v },
    insert(n, p, a) { const i = p.children.indexOf(a); if (i < 0) p.children.push(n); else p.children.splice(i, 0, n) },
    remove(n) { if (n.parent) n.parent.children = n.parent.children.filter(c => c !== n) },
    parentNode: () => null,
    nextSibling: () => null,
  })

  const rootHidden = { children: [] }
  const appHidden = renderer.createApp(exports.default, {
    question: 'Why is edge disconnected?',
    surface: 'row',
    ctx: { askAgentAvailable: false, askAgent: () => true },
  })
  appHidden.mount(rootHidden)
  assert.equal(rootHidden.children.some(c => c.type === 'button'), false)
  appHidden.unmount()

  const asked = []
  const resource = { apiVersion: 'edges.railgrid.ai/v1alpha1', kind: 'Service', name: 'jellyfin', resource: 'services' }
  const rootShown = { children: [] }
  const appShown = renderer.createApp(exports.default, {
    question: 'Why is jellyfin not ready?',
    resource,
    surface: 'header',
    ctx: { askAgentAvailable: true, askAgent: req => { asked.push(req); return true } },
  })
  appShown.mount(rootShown)
  const btn = rootShown.children.find(c => c.type === 'button')
  assert.ok(btn)
  assert.equal(btn.props['aria-label'], 'Ask the assistant: Why is jellyfin not ready?')
  btn.props.onClick()
  assert.deepEqual(asked, [{ question: 'Why is jellyfin not ready?', resource, surface: 'header' }])
  appShown.unmount()
})
