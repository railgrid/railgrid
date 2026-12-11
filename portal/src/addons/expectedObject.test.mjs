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

const pageContext = await load('pageContext.ts')
const nav = await load('../portalkit/navigation.ts')
const links = await load('addonLinks.ts')
const citations = await load('../agentkit/resourceCitations.ts', {
  '../addons/addonLinks': links,
  '../portalkit/navigation': nav,
})
const expected = await load('expectedObject.ts', {
  './pageContext': pageContext,
  '../agentkit/resourceCitations': citations,
})

const uid = 'b4facd47-351a-4736-ae36-d19ed124540c'
const catalog = [
  {
    addon: 'infrastructure',
    displayName: 'Infrastructure',
    group: 'infrastructure.railgrid.ai',
    version: 'v1alpha1',
    routes: [{ resource: 'instances' }],
  },
  {
    addon: 'agents',
    displayName: 'Agents',
    group: 'agents.ai.railgrid.ai',
    version: 'v1alpha1',
    routes: [
      { resource: 'agents', pathTemplate: 'agents/{name}/config' },
      { group: 'apps.ai.railgrid.ai', version: 'v1alpha1', resource: 'projects', pathTemplate: 'projects/{name}' },
    ],
  },
]

test('expectedObjectForAddonPage resolves single-group and multi-group routes from host catalog', () => {
  const inst = expected.expectedObjectForAddonPage('infrastructure', 'instances/checkout', uid, catalog)
  assert.deepEqual(inst, {
    key: JSON.stringify(['infrastructure', 'instances/checkout', uid]),
    addon: 'infrastructure',
    group: 'infrastructure.railgrid.ai',
    version: 'v1alpha1',
    resource: 'instances',
    name: 'checkout',
    uid,
    label: 'instance',
  })

  const project = expected.expectedObjectForAddonPage('agents', 'projects/todo-app', uid, catalog)
  assert.deepEqual(project, {
    key: JSON.stringify(['agents', 'projects/todo-app', uid]),
    addon: 'agents',
    group: 'apps.ai.railgrid.ai',
    version: 'v1alpha1',
    resource: 'projects',
    name: 'todo-app',
    uid,
    label: 'project',
  })

  assert.equal(expected.expectedObjectForAddonPage('infrastructure', 'instances/checkout', 'bad-uid', catalog), null)
  assert.equal(expected.expectedObjectForAddonPage('infrastructure', 'instances/checkout', [uid], catalog), null)
  assert.equal(expected.expectedObjectForAddonPage('unknown', 'instances/checkout', uid, catalog), null)
  assert.equal(expected.expectedObjectForAddonPage('infrastructure', 'other/checkout', uid, catalog), null)
})

test('expectedObjectNotice formats replaced, missing, forbidden, and ignores current/unknown', () => {
  const obj = { label: 'instance', name: 'checkout' }
  assert.equal(expected.expectedObjectNotice(obj, 'current'), null)
  assert.equal(expected.expectedObjectNotice(obj, 'unknown'), null)
  assert.equal(expected.expectedObjectNotice(obj, 'replaced').tone, 'warning')
  assert.match(expected.expectedObjectNotice(obj, 'replaced').title, /replaced/)
  assert.equal(expected.expectedObjectNotice(obj, 'missing').tone, 'warning')
  assert.match(expected.expectedObjectNotice(obj, 'missing').title, /no longer exists/)
  assert.equal(expected.expectedObjectNotice(obj, 'forbidden').tone, 'error')
  assert.match(expected.expectedObjectNotice(obj, 'forbidden').title, /can’t view checkout/)
})
