import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function load(file, modules = {}) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  const require = name => {
    if (!(name in modules)) throw new Error(`unexpected import ${name}`)
    return modules[name]
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, require)
  return mod.exports
}

const links = await load('../addons/addonLinks.ts')
const scripts = await load('../addons/addonScript.ts')
const nav = await load('../portalkit/navigation.ts')
const routes = await load('../addons/addonResourceRoutes.ts', { './addonScript': scripts })
const citations = await load('resourceCitations.ts', { '../addons/addonLinks': links, '../portalkit/navigation': nav })
const {
  objectCitationRef, indexCitedObjects, resolveCitedObject, withExpectedUID, withThreadReturn, stripResourceCitations, isResourcePathTemplate,
  citedObjectsFromItems, citedObjectsFromSources, citedObjectDisplayName, expandPathTemplate, renderResourceCitations,
} = citations

const fixture = JSON.parse(await readFile(path.join(here, '../../../pkg/addons/sdk/mcpsources/testdata/resource-citation-refs.json'), 'utf8'))

test('the reference is derived as the engine derives it', () => {
  assert.ok(fixture.cases.length > 0)
  for (const { uid, ref } of fixture.cases) assert.equal(objectCitationRef(uid), ref, uid)
})

const checkout = { group: 'infrastructure.railgrid.ai', version: 'v1alpha1', resource: 'instances', name: 'checkout', uid: 'b4facd47-351a-4736-ae36-d19ed124540c' }

test('a prefix collision makes a reference ambiguous; the same object twice does not', () => {
  const twin = { ...checkout, name: 'other', uid: 'b4facd47-351a-0000-0000-000000000000' }
  const index = indexCitedObjects([checkout, { ...checkout }, { ...checkout, uid: 'short' }])
  assert.deepEqual(index.get('o_b4facd47351a'), checkout)
  assert.equal(index.size, 1)
  assert.equal(indexCitedObjects([checkout, twin]).get('o_b4facd47351a'), null)
})

const catalog = routes.resourceRouteCatalog([
  { name: 'addon-11111111-2222-3333-4444-555555556666', displayName: 'Custom', bound: true, hasUI: true, api: { group: 'infrastructure.railgrid.ai', version: 'v1alpha1' }, resourceRoutes: [{ resource: 'instances', pathTemplate: '' }] },
  { name: 'infrastructure', displayName: 'Infrastructure', bound: true, hasUI: true, api: { group: 'infrastructure.railgrid.ai', version: 'v1alpha1' }, resourceRoutes: [{ resource: 'instances', pathTemplate: '' }] },
  { name: 'agents', displayName: 'Agents', bound: true, hasUI: true, api: { group: 'agents.ai.railgrid.ai', version: 'v1alpha1' }, resourceRoutes: [{ resource: 'agents', pathTemplate: 'agents/{name}/chat' }, { group: 'apps.ai.railgrid.ai', version: 'v1alpha1', resource: 'projects', pathTemplate: 'projects/{name}' }] },
  { name: 'unbound', displayName: 'Unbound', bound: false, hasUI: true, api: { group: 'x.railgrid.ai', version: 'v1' }, resourceRoutes: [{ resource: 'things', pathTemplate: '' }] },
  { name: 'routeless', displayName: 'Routeless', bound: true, hasUI: true, api: { group: 'y.railgrid.ai', version: 'v1' }, resourceRoutes: [] },
])

test('the route catalog is the bound add-ons that declare routes, core add-ons first', () => {
  assert.deepEqual(catalog.map(entry => entry.addon), ['infrastructure', 'agents', 'addon-11111111-2222-3333-4444-555555556666'])
  assert.deepEqual(catalog[0].routes, [{ resource: 'instances' }])
  assert.deepEqual(catalog[1].routes[1], { group: 'apps.ai.railgrid.ai', version: 'v1alpha1', resource: 'projects', pathTemplate: 'projects/{name}' })
})

const ctx = {
  basePath: '/o/w/addons/agents',
  hrefFor: target => `/o/w/addons/${target.addon}/${target.path}`,
}

test('an object resolves to the page its add-on declares, carrying its UID', () => {
  const cited = resolveCitedObject('o_b4facd47351a', checkout, catalog, ctx)
  assert.equal(cited.addon, 'infrastructure')
  assert.equal(cited.addonDisplayName, 'Infrastructure')
  assert.equal(cited.label, 'instance')
  assert.deepEqual(cited.target, { addon: 'infrastructure', path: `instances/checkout?expectedUID=${checkout.uid}` })
  assert.equal(cited.href, `/o/w/addons/infrastructure/instances/checkout?expectedUID=${checkout.uid}`)

  const agent = { group: 'agents.ai.railgrid.ai', version: 'v1alpha2', resource: 'agents', name: 'helper bot', uid: checkout.uid }
  assert.equal(resolveCitedObject('r', agent, catalog, ctx).target.path, `agents/helper%20bot/chat?expectedUID=${checkout.uid}`)

  const project = { group: 'apps.ai.railgrid.ai', version: 'v1alpha1', resource: 'projects', name: 'todo-app', uid: checkout.uid }
  const citedProject = resolveCitedObject('r', project, catalog, ctx, '/addons/agents/threads/helper/s-1')
  assert.equal(citedProject.addon, 'agents')
  assert.equal(
    citedProject.target.path,
    `projects/todo-app?expectedUID=${checkout.uid}&fromThread=%2Faddons%2Fagents%2Fthreads%2Fhelper%2Fs-1`,
  )
})

test('an older host without hrefFor links below the workspace', () => {
  const cited = resolveCitedObject('r', checkout, catalog, { basePath: '/o/w/addons/agents' })
  assert.equal(cited.href, `/o/w/addons/infrastructure/instances/checkout?expectedUID=${checkout.uid}`)
})

test('what no page shows stays text', () => {
  assert.equal(resolveCitedObject('r', { ...checkout, namespace: 'ns' }, catalog, ctx), null, 'namespaced')
  assert.equal(resolveCitedObject('r', { ...checkout, group: 'other.railgrid.ai' }, catalog, ctx), null, 'other group')
  assert.equal(resolveCitedObject('r', { ...checkout, resource: 'templates' }, catalog, ctx), null, 'no route')
  assert.equal(resolveCitedObject('r', { ...checkout, name: '..' }, catalog, ctx), null, 'dot name')
  assert.equal(resolveCitedObject('r', { ...checkout, name: 'a/b' }, catalog, ctx), null, 'slash name')
  assert.equal(resolveCitedObject('r', checkout, catalog, { ...ctx, hrefFor: () => null }), null, 'host refused')
  assert.equal(resolveCitedObject('r', checkout, [], ctx), null, 'no catalog')
})

test('templates and expected UIDs', () => {
  assert.equal(isResourcePathTemplate('agents/{name}/chat'), true)
  assert.equal(isResourcePathTemplate('~projects/{name}'), true)
  assert.equal(isResourcePathTemplate('agents/chat'), false)
  assert.equal(isResourcePathTemplate('../{name}'), false)
  assert.equal(isResourcePathTemplate('a//{name}'), false)
  assert.equal(expandPathTemplate('x/{name}', 'a b'), 'x/a%20b')
  assert.equal(withExpectedUID('a/b?tab=1', checkout.uid), `a/b?tab=1&expectedUID=${checkout.uid}`)
  assert.equal(withExpectedUID('a/b', 'not a uid'), 'a/b')
  assert.equal(
    withThreadReturn('a/b?expectedUID=' + checkout.uid, '/addons/agents/threads/helper/s-1'),
    `a/b?expectedUID=${checkout.uid}&fromThread=%2Faddons%2Fagents%2Fthreads%2Fhelper%2Fs-1`,
  )
  assert.equal(withThreadReturn('a/b', 'https://evil.example/steal'), 'a/b')
  assert.equal(withThreadReturn('a/b', '/addons/agents/threads/../secrets'), 'a/b')
  assert.equal(
    stripResourceCitations('Open [checkout](#resource=o_b4facd47351a) and [demo](#resource=o_1234567890ab).'),
    'Open checkout and demo.',
  )
})

test('evidence is the sources of tool items that settled without error', () => {
  const source = { object: checkout, access: [{ verb: 'get' }] }
  const items = [
    { type: 'tool_call', status: 'completed', data: { sources: [source] } },
    { type: 'tool_call', status: 'failed', data: { sources: [{ object: { ...checkout, name: 'failed' } }] } },
    { type: 'tool_call', status: 'completed', data: { error: true, sources: [{ object: { ...checkout, name: 'errored' } }] } },
    { type: 'tool_call', status: 'in_progress', data: { sources: [{ object: { ...checkout, name: 'running' } }] } },
    { type: 'agent_message', status: 'completed', data: { sources: [{ object: { ...checkout, name: 'message' } }] } },
  ]
  assert.deepEqual(citedObjectsFromItems(items).map(o => o.name), ['checkout'])
  assert.deepEqual(citedObjectsFromSources([{ object: { name: 'x', version: 'v1', resource: 'r' } }, null, 'x', { object: { ...checkout, uid: 7 } }]), [])
})

test('preserves tool-supplied labels on cited objects and upgrades bare resource ids in links', () => {
  const docUID = '28044d62-43c4-4000-8000-000000000001'
  const docSourceUnlabelled = {
    object: { group: 'worksuite.railgrid.ai', version: 'v1alpha1', resource: 'documents', name: 'doc-c94eb33085aade68', uid: docUID },
    access: [{ verb: 'get' }],
  }
  const docSourceLabelled = {
    label: '  Q4 Engineering Spec  ',
    object: { group: 'worksuite.railgrid.ai', version: 'v1alpha1', resource: 'documents', name: 'doc-c94eb33085aade68', uid: docUID },
    access: [{ verb: 'get' }],
  }
  const objects = citedObjectsFromItems([
    { type: 'tool_call', status: 'completed', data: { sources: [docSourceUnlabelled] } },
    { type: 'tool_call', status: 'completed', data: { sources: [docSourceLabelled] } },
  ])
  const index = indexCitedObjects(objects)
  const indexed = index.get('o_28044d6243c4')
  assert.equal(indexed?.label, 'Q4 Engineering Spec')
  assert.equal(citedObjectDisplayName(indexed), 'Q4 Engineering Spec')

  const docCatalog = [
    ...catalog,
    { addon: 'worksuite', displayName: 'Worksuite', group: 'worksuite.railgrid.ai', version: 'v1alpha1', routes: [{ resource: 'documents' }] },
  ]
  const links = []
  const origDoc = globalThis.document
  globalThis.document = {
    createElement(tag) {
      if (tag === 'template') {
        const anchors = []
        let htmlValue = ''
        return {
          set innerHTML(v) {
            htmlValue = String(v)
            anchors.length = 0
            for (const match of htmlValue.matchAll(/<a href="([^"]+)">([^<]*)<\/a>/g)) {
              const full = match[0]
              const href = match[1]
              const text = match[2]
              anchors.push({
                getAttribute: name => (name === 'href' ? href : null),
                textContent: text,
                replaceWith(replacement) {
                  const rendered = typeof replacement === 'string'
                    ? replacement
                    : replacement.text ?? `<a class="${replacement.className}" href="${replacement.href}" title="${replacement.title}">${replacement.textContent}</a>`
                  htmlValue = htmlValue.replace(full, rendered)
                },
              })
            }
          },
          get innerHTML() { return htmlValue },
          content: { querySelectorAll: () => anchors },
        }
      }
      if (tag === 'a') {
        const el = { className: '', href: '', dataset: {}, title: '', textContent: '' }
        links.push(el)
        return el
      }
      throw new Error(`unexpected tag ${tag}`)
    },
    createTextNode(text) { return { text: String(text) } },
  }
  try {
    const rendered = renderResourceCitations(
      '<p>See <a href="#resource=o_28044d6243c4">Q4 Engineering Spec</a>, <a href="#resource=o_28044d6243c4">doc-c94eb33085aade68</a>, and <a href="#resource=o_28044d6243c4">wrong-name</a>.</p>',
      { index, catalog: docCatalog, ctx },
    )
    assert.deepEqual(links.map(l => l.textContent), ['Q4 Engineering Spec', 'Q4 Engineering Spec', 'Q4 Engineering Spec'])
    assert.equal(links[0].title, 'Open document Q4 Engineering Spec in Worksuite')
    assert.equal(rendered.references.length, 1)
    assert.equal(citedObjectDisplayName(rendered.references[0].object), 'Q4 Engineering Spec')
  } finally {
    if (origDoc === undefined) delete globalThis.document
    else globalThis.document = origDoc
  }
})

test('updates cited object label when a later tool source reflects a rename', () => {
  const docUID = '28044d62-43c4-4000-8000-000000000001'
  const baseObj = { group: 'worksuite.railgrid.ai', version: 'v1alpha1', resource: 'documents', name: 'doc-c94eb33085aade68', uid: docUID }
  const objects = citedObjectsFromItems([
    { type: 'tool_call', status: 'completed', data: { sources: [{ label: 'Draft', object: baseObj }] } },
    { type: 'tool_call', status: 'completed', data: { sources: [{ label: 'Q4 Launch Plan', object: baseObj }] } },
    { type: 'tool_call', status: 'completed', data: { sources: [{ object: baseObj }] } },
  ])
  const index = indexCitedObjects(objects)
  const indexed = index.get('o_28044d6243c4')
  assert.equal(indexed?.label, 'Q4 Launch Plan')
  assert.equal(citedObjectDisplayName(indexed), 'Q4 Launch Plan')
})
