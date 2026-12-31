import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const source = await readFile(path.join(path.resolve(new URL('.', import.meta.url).pathname), 'extensionsApi.ts'), 'utf8')
const { outputText } = ts.transpileModule(source.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
const mod = { exports: {} }
new Function('module', 'exports', 'EXTENSIONS_API', outputText)(mod, mod.exports, '/services/extensions')
const api = mod.exports

const G = 'apis/extensions.railgrid.ai/v1alpha1'
const png = 'data:image/png;base64,iVBORw0KGgo='

test('requests belong to an organization, the catalog and bindings to one of its workspaces', () => {
  assert.equal(api.requestsURL('org-a'), `/services/extensions/clusters/org-a/${G}/requests`)
  assert.equal(api.requestsURL('org-a', 'addon-1'), `/services/extensions/clusters/org-a/${G}/requests/addon-1`)
  assert.equal(api.catalogURL('org-a', 'ws-a'), `/services/extensions/clusters/org-a:ws-a/${G}/addons`)
  assert.equal(api.addonBindingsURL('org-a', 'ws-a'), `/services/extensions/clusters/org-a:ws-a/${G}/addonbindings`)
  assert.equal(api.addonBindingsURL('org-a', 'ws-a', 'addon-1'), `/services/extensions/clusters/org-a:ws-a/${G}/addonbindings/addon-1`)
})

test('the contract and its APIExports are addressed in kcp, by cluster', () => {
  assert.equal(api.addonURL('2r4g6075o2pp5mr3', 'addon-1'), `/clusters/2r4g6075o2pp5mr3/${G}/addons/addon-1`)
  assert.equal(api.apiExportsURL('2r4g6075o2pp5mr3'), '/clusters/2r4g6075o2pp5mr3/apis/apis.kcp.io/v1alpha2/apiexports')
})

test('asking for an add-on names nothing; binding names the add-on', () => {
  assert.deepEqual(JSON.parse(api.createAddonRequest('Widgets').body), {
    apiVersion: 'extensions.railgrid.ai/v1alpha1', kind: 'Request', metadata: {}, spec: { displayName: 'Widgets' },
  })
  assert.deepEqual(JSON.parse(api.bindAddonRequest('addon-1').body), {
    apiVersion: 'extensions.railgrid.ai/v1alpha1', kind: 'AddonBinding', metadata: { name: 'addon-1' },
  })
})

test('saving the contract removes the fields left empty', () => {
  const request = api.patchAddonRequest({ displayName: 'Widgets', description: '', logo: '', docsURL: '', exportName: '' })
  assert.equal(request.method, 'PATCH')
  assert.equal(request.headers['Content-Type'], 'application/merge-patch+json')
  assert.deepEqual(JSON.parse(request.body), {
    spec: { displayName: 'Widgets', description: null, logo: null, docsURL: null, export: null },
  })
  assert.deepEqual(JSON.parse(api.patchAddonRequest({
    displayName: 'Widgets', description: 'As a service', logo: png, docsURL: 'https://docs.example.dev', exportName: 'widgets',
  }).body).spec, {
    displayName: 'Widgets', description: 'As a service', logo: png, docsURL: 'https://docs.example.dev', export: { name: 'widgets' },
  })
})

test('an Addon becomes a catalog row', () => {
  assert.deepEqual(api.addonRow({
    metadata: { name: 'addon-1', annotations: { 'extensions.railgrid.ai/bound': 'true' } },
    spec: { displayName: 'Widgets', description: 'As a service', logo: png, docsURL: 'https://docs.example.dev', export: { name: 'widgets' } },
  }), {
    name: 'addon-1', displayName: 'Widgets', description: 'As a service', logo: png,
    docsURL: 'https://docs.example.dev', exportName: 'widgets', bound: true, hasUI: false, section: '', requires: [], optionalRequires: [],
    api: { group: '', version: '' }, resourceRoutes: [], pages: [], dock: false,
  })
  // Spec ui.section is normalized to 'work', 'workspace', or ''.
  assert.equal(api.addonRow({ metadata: { name: 'a' }, spec: { ui: { group: 'a.dev', version: 'v1', section: 'work' } } }).section, 'work')
  assert.equal(api.addonRow({ metadata: { name: 'b' }, spec: { ui: { group: 'b.dev', version: 'v1', section: 'workspace' } } }).section, 'workspace')
  assert.equal(api.addonRow({ metadata: { name: 'c' }, spec: { ui: { group: 'c.dev', version: 'v1', section: 'invalid' } } }).section, '')
  // Mandatory add-ons are listed in requires; optional add-ons are kept in optionalRequires.
  const agentsRow = api.addonRow({
    metadata: { name: 'agents' },
    spec: {
      requires: [
        { name: 'ai' },
        { name: 'edges' },
        { name: 'infrastructure', optional: true },
        { name: 'code', optional: true },
        {},
      ],
    },
  })
  assert.deepEqual(agentsRow.requires, ['ai', 'edges'])
  assert.deepEqual(agentsRow.optionalRequires, ['infrastructure', 'code'])
  const bare = api.addonRow({ metadata: { name: 'addon-2' }, spec: {} })
  assert.equal(bare.displayName, 'addon-2')
  assert.equal(bare.bound, false)
  // An add-on brings pages when it names the API that serves its micro-frontend.
  assert.equal(api.addonRow({ metadata: { name: 'edges' }, spec: { ui: { group: 'edges.railgrid.ai', version: 'v1alpha1' } } }).hasUI, true)
  assert.equal(api.addonRow({ metadata: { name: 'edges' }, spec: { ui: { group: 'edges.railgrid.ai' } } }).hasUI, false)
  assert.equal(api.addonRow({ metadata: { name: 'edges' }, spec: { ui: {} } }).hasUI, false)
  // Its resource routes say which of its pages shows one object.
  const routed = api.addonRow({ metadata: { name: 'agents' }, spec: { ui: {
    group: 'agents.ai.railgrid.ai', version: 'v1alpha1',
    resourceRoutes: [
      { resource: 'agents', pathTemplate: 'agents/{name}/chat' },
      { group: 'apps.ai.railgrid.ai', version: 'v1alpha1', resource: 'projects', pathTemplate: 'projects/{name}' },
      { resource: 'runs' },
      { pathTemplate: 'x/{name}' },
    ],
  } } })
  assert.deepEqual(routed.api, { group: 'agents.ai.railgrid.ai', version: 'v1alpha1' })
  assert.deepEqual(routed.resourceRoutes, [
    { resource: 'agents', pathTemplate: 'agents/{name}/chat' },
    { group: 'apps.ai.railgrid.ai', version: 'v1alpha1', resource: 'projects', pathTemplate: 'projects/{name}' },
    { resource: 'runs', pathTemplate: '' },
  ])
  // Its pages are the sections the navigation lists; one that could leave
  // the add-on's page, or has no name, is left out.
  const paged = api.addonRow({ metadata: { name: 'ai' }, spec: { ui: { group: 'ai.railgrid.ai', version: 'v1alpha1', pages: [
    { displayName: 'Models', path: 'models' }, { displayName: ' Tools ', path: 'tools/all' },
    { displayName: 'Up', path: '../settings' }, { displayName: 'Root', path: '/models' }, { displayName: 'Query', path: 'models?x=1' },
    { displayName: '', path: 'skills' }, { path: 'skills' }, { displayName: 'None' },
  ] } } })
  assert.deepEqual(paged.pages, [{ displayName: 'Models', path: 'models' }, { displayName: 'Tools', path: 'tools/all' }])
  // A dock is mounted over every page only when the Addon says so, as a boolean.
  assert.equal(api.addonRow({ metadata: { name: 'chat' }, spec: { ui: { group: 'chat.railgrid.ai', version: 'v1alpha1', dock: true } } }).dock, true)
  assert.equal(api.addonRow({ metadata: { name: 'chat' }, spec: { ui: { group: 'chat.railgrid.ai', version: 'v1alpha1', dock: 'true' } } }).dock, false)
  assert.equal(paged.dock, false)
  // Full-bleed hints are preserved only when strictly boolean true.
  const fullBleedRow = api.addonRow({ metadata: { name: 'studio' }, spec: { ui: {
    group: 'studio.example.dev', version: 'v1alpha1',
    pages: [
      { displayName: 'Studio', path: 'studio', fullBleed: true },
      { displayName: 'Projects', path: 'projects', fullBleed: 'true' },
    ],
    resourceRoutes: [
      { resource: 'documents', pathTemplate: 'documents/documents/{name}', fullBleed: true },
      { resource: 'items', fullBleed: 'true' },
    ],
  } } })
  assert.deepEqual(fullBleedRow.pages, [
    { displayName: 'Studio', path: 'studio', fullBleed: true },
    { displayName: 'Projects', path: 'projects' },
  ])
  assert.deepEqual(fullBleedRow.resourceRoutes, [
    { resource: 'documents', pathTemplate: 'documents/documents/{name}', fullBleed: true },
    { resource: 'items', pathTemplate: '' },
  ])
})

test('only an inline image is rendered as a logo, and only https as a link', () => {
  assert.equal(api.logoSource(png), png)
  assert.equal(api.logoSource('https://tracker.example.dev/pixel.png'), '')
  assert.equal(api.logoSource('data:text/html;base64,PHNjcmlwdD4='), '')
  assert.equal(api.logoSource(`data:image/png;base64,${'A'.repeat(api.LOGO_MAX_LENGTH)}`), '')
  assert.equal(api.logoSource(undefined), '')
  assert.equal(api.docsLink('https://docs.example.dev'), 'https://docs.example.dev')
  assert.equal(api.docsLink('javascript:alert(1)'), '')
  assert.equal(api.docsLink('http://docs.example.dev'), '')
})
