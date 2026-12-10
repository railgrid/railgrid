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

test('threads sits right under home, projects under WORK, and agents under WORKSPACE with platform add-ons', () => {
  const groups = nav.addonNavGroups(addons, scope)
  assert.deepEqual(groups.map(g => [g.key, g.label ?? null, g.items.map(i => i.label)]), [
    ['top', null, ['Threads']],
    ['work', 'WORK', ['Projects']],
    ['workspace', 'WORKSPACE', ['Agents', 'AI', 'Code', 'Edges']],
  ])
  assert.deepEqual(groups[0].items[0], {
    label: 'Threads',
    to: '/org/ws/addons/agents/threads',
    iconName: 'threads',
  })
  assert.deepEqual(groups[1].items[0], {
    label: 'Projects',
    to: '/org/ws/addons/agents/projects',
    iconName: 'projects',
  })
  assert.deepEqual(groups[2].items[0], {
    label: 'Agents',
    to: '/org/ws/addons/agents',
    iconName: 'agents',
    excludePrefixes: ['/org/ws/addons/agents/threads', '/org/ws/addons/agents/projects'],
    badgeKey: 'agents',
    children: [{ label: 'Activity', to: '/org/ws/addons/agents/activity' }],
  })

  // Without agents bound, platform add-ons alone sit under work, and standalone apps still appears under WORK.
  assert.deepEqual(nav.addonNavGroups([addons[1]], scope).map(g => [g.key, g.label ?? null]), [['work', 'WORK']])
  assert.deepEqual(
    nav.addonNavGroups([addons[2]], scope).map(g => [g.key, g.label ?? null, g.items.map(i => i.label)]),
    [['work', 'WORK', ['App Studio']]],
  )
  assert.deepEqual(nav.addonNavGroups([], scope), [])
})

test('isActiveRoute respects excludePrefixes so Threads and Projects do not light up Agents', () => {
  const groups = nav.addonNavGroups(addons, scope)
  const agentsItem = groups[2].items[0]
  assert.equal(nav.isActiveRoute('/org/ws/addons/agents', agentsItem.to, false, agentsItem.excludePrefixes), true)
  assert.equal(nav.isActiveRoute('/org/ws/addons/agents/activity', agentsItem.to, false, agentsItem.excludePrefixes), true)
  assert.equal(nav.isActiveRoute('/org/ws/addons/agents/threads', agentsItem.to, false, agentsItem.excludePrefixes), false)
  assert.equal(nav.isActiveRoute('/org/ws/addons/agents/threads/helper/s-1', agentsItem.to, false, agentsItem.excludePrefixes), false)
  assert.equal(nav.isActiveRoute('/org/ws/addons/agents/projects', agentsItem.to, false, agentsItem.excludePrefixes), false)
  assert.equal(nav.isActiveRoute('/org/ws/addons/agents/projects/pto-tracker', agentsItem.to, false, agentsItem.excludePrefixes), false)
})

test('an add-on links to its page, its sections below it', () => {
  const [, , workspace] = nav.addonNavGroups(addons, scope)
  assert.deepEqual(workspace.items[1], {
    label: 'AI', to: '/org/ws/addons/ai', logo: 'data:image/svg+xml;base64,AA==',
    children: [{ label: 'Models', to: '/org/ws/addons/ai/models' }, { label: 'Tool connections', to: '/org/ws/addons/ai/tools' }],
  })
  assert.deepEqual(workspace.items[2], { label: 'Code', to: '/org/ws/addons/code' })
})

test('a route is in the section whose path it is below', () => {
  const ai = nav.addonNavGroups(addons, scope)[2].items[1]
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
  assert.deepEqual(byName.map(g => g.key), ['workspace'])
  assert.equal(byName[0].items[0].children.length, 2)
  const bySection = nav.filterNavGroups(groups, 'TOOL')
  assert.deepEqual(bySection, [{ key: 'workspace', label: 'WORKSPACE', items: [{ ...groups[2].items[1], children: [{ label: 'Tool connections', to: '/org/ws/addons/ai/tools' }] }] }])
  assert.deepEqual(nav.filterNavGroups(groups, 'nothing'), [])
})

test('another addon declaring requires agents keeps Threads, Projects, and custom Agents entry', () => {
  const withDependent = [
    ...addons,
    { name: 'studio-ext', displayName: 'Studio Ext', requires: ['agents'] },
  ]
  const groups = nav.addonNavGroups(withDependent, scope)
  assert.deepEqual(groups.map(g => [g.key, g.label ?? null, g.items.map(i => i.label)]), [
    ['top', null, ['Threads']],
    ['work', 'WORK', ['Projects', 'Studio Ext']],
    ['workspace', 'WORKSPACE', ['Agents', 'AI', 'Code', 'Edges']],
  ])
  const agentsEntry = groups[2].items[0]
  assert.equal(agentsEntry.badgeKey, 'agents')
  assert.deepEqual(agentsEntry.excludePrefixes, ['/org/ws/addons/agents/threads', '/org/ws/addons/agents/projects'])
})
