import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const source = await readFile(path.join(path.resolve(new URL('.', import.meta.url).pathname), 'shellNavigation.ts'), 'utf8')
const { outputText } = ts.transpileModule(source, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
const mod = { exports: {} }
new Function('module', 'exports', outputText)(mod, mod.exports)
const nav = mod.exports

const scope = p => `/org/ws${p}`
const addons = [
  { name: 'agents', displayName: 'Agents', requires: ['ai', 'edges'], pages: [{ displayName: 'Activity', path: 'activity' }] },
  { name: 'ai', displayName: 'AI', logo: 'data:image/svg+xml;base64,AA==', pages: [{ displayName: 'Models', path: 'models' }, { displayName: 'Tool connections', path: 'tools' }] },
  { name: 'apps', displayName: 'App Studio', requires: ['ai', 'infrastructure', 'code'] },
  { name: 'code', displayName: 'Code' },
  { name: 'edges', displayName: 'Edges' },
]

test('the add-ons a person works in come first, then the ones those are built on', () => {
  const groups = nav.addonNavGroups(addons, scope)
  assert.deepEqual(groups.map(g => [g.key, g.items.map(i => i.label)]), [
    ['apps', ['Studio']],
    ['platform', ['AI', 'Code', 'Edges']],
  ])
  assert.deepEqual(groups[0].items[0].children, [
    { label: 'Agents', to: '/org/ws/studio/agents' },
    { label: 'Projects', to: '/org/ws/studio/projects' },
    { label: 'Activity', to: '/org/ws/studio/activity' },
  ])
  // A requirement the workspace has not bound groups nothing.
  assert.deepEqual(nav.addonNavGroups([addons[2], addons[4]], scope).map(g => [g.key, g.items.map(i => i.label)]), [['apps', ['Studio', 'Edges']]])
  // Alone, an add-on others would build on is simply an add-on.
  assert.deepEqual(nav.addonNavGroups([addons[1]], scope).map(g => g.key), ['apps'])
  assert.deepEqual(nav.addonNavGroups([], scope), [])
})

test('an add-on links to its page, its sections below it', () => {
  const [, platform] = nav.addonNavGroups(addons, scope)
  assert.deepEqual(platform.items[0], {
    label: 'AI', to: '/org/ws/addons/ai', logo: 'data:image/svg+xml;base64,AA==',
    children: [{ label: 'Models', to: '/org/ws/addons/ai/models' }, { label: 'Tool connections', to: '/org/ws/addons/ai/tools' }],
  })
  assert.deepEqual(platform.items[1], { label: 'Code', to: '/org/ws/addons/code' })
})

test('a route is in the section whose path it is below', () => {
  const ai = nav.addonNavGroups(addons, scope)[1].items[0]
  assert.equal(nav.activeChild('/org/ws/addons/ai/models/gpt', ai)?.label, 'Models')
  assert.equal(nav.activeChild('/org/ws/addons/ai/tools', ai)?.label, 'Tool connections')
  assert.equal(nav.activeChild('/org/ws/addons/ai', ai), undefined)
  assert.equal(nav.activeChild('/org/ws/addons/ai/modelsx', ai), undefined)
  assert.equal(nav.activeChild('/org/ws/addons/ai/models', { label: 'Code', to: '/org/ws/addons/code' }), undefined)
})

test('a search keeps an add-on by its name, or by the sections that match', () => {
  const groups = nav.addonNavGroups(addons, scope)
  assert.deepEqual(nav.filterNavGroups(groups, ''), groups)
  const byName = nav.filterNavGroups(groups, ' ai ')
  assert.deepEqual(byName.map(g => g.key), ['platform'])
  assert.equal(byName[0].items[0].children.length, 2)
  const bySection = nav.filterNavGroups(groups, 'TOOL')
  assert.deepEqual(bySection, [{ key: 'platform', items: [{ ...groups[1].items[0], children: [{ label: 'Tool connections', to: '/org/ws/addons/ai/tools' }] }] }])
  assert.deepEqual(nav.filterNavGroups(groups, 'nothing'), [])
})
