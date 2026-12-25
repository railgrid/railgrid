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
  { name: 'addon-0196abc', displayName: 'Team Tracker' },
  { name: 'agents', displayName: 'Agents', requires: ['ai', 'edges'], pages: [{ displayName: 'Activity', path: 'activity' }] },
  { name: 'ai', displayName: 'AI', logo: 'data:image/svg+xml;base64,AA==', pages: [{ displayName: 'Models', path: 'models' }, { displayName: 'Tool connections', path: 'tools' }] },
  { name: 'code', displayName: 'Code' },
  { name: 'edges', displayName: 'Edges' },
  { name: 'factory', displayName: 'Factory' },
  { name: 'worksuite', displayName: 'Worksuite', section: 'work', pages: [{ displayName: 'Documents', path: 'documents' }] },
]

test('WORK holds Projects, section=work add-ons, and org add-ons; all other add-ons go under WORKSPACE', () => {
  const groups = nav.addonNavGroups(addons, scope)
  assert.deepEqual(groups.map(g => [g.key, g.label ?? null, g.items.map(i => i.label)]), [
    ['top', null, ['Threads']],
    ['work', 'WORK', ['Projects', 'Team Tracker', 'Worksuite']],
    ['workspace', 'WORKSPACE', ['Agents', 'AI', 'Code', 'Edges', 'Factory']],
  ])
  assert.deepEqual(groups[0].items[0], {
    id: 'agents:threads',
    label: 'Threads',
    to: '/org/ws/addons/agents/threads',
    iconName: 'threads',
  })
  assert.deepEqual(groups[1].items[0], {
    id: 'agents:projects',
    label: 'Projects',
    to: '/org/ws/addons/agents/projects',
    iconName: 'projects',
  })
  assert.deepEqual(groups[2].items[0], {
    id: 'agents',
    label: 'Agents',
    to: '/org/ws/addons/agents',
    addonName: 'agents',
    iconName: 'agents',
    excludePrefixes: ['/org/ws/addons/agents/threads', '/org/ws/addons/agents/projects'],
    badgeKey: 'agents',
    children: [{ label: 'Activity', to: '/org/ws/addons/agents/activity' }],
  })

  // Without agents bound, platform add-ons go to WORKSPACE unless section=work.
  assert.deepEqual(nav.addonNavGroups([addons[2]], scope).map(g => [g.key, g.label ?? null]), [['workspace', 'WORKSPACE']])
  // An org add-on can explicitly opt out into workspace.
  assert.deepEqual(
    nav.addonNavGroups([{ name: 'addon-custom', displayName: 'Custom Ops', section: 'workspace' }], scope).map(g => [g.key, g.items.map(i => i.label)]),
    [['workspace', ['Custom Ops']]],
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
    id: 'ai', label: 'AI', to: '/org/ws/addons/ai', addonName: 'ai', logo: 'data:image/svg+xml;base64,AA==',
    children: [{ label: 'Models', to: '/org/ws/addons/ai/models' }, { label: 'Tool connections', to: '/org/ws/addons/ai/tools' }],
  })
  assert.deepEqual(workspace.items[2], { id: 'code', label: 'Code', to: '/org/ws/addons/code', addonName: 'code' })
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

test('partitionWorkspaceItems keeps Agents pinned and splits pinned vs overflow workspace add-ons', () => {
  const [, , workspace] = nav.addonNavGroups(addons, scope)
  const initial = nav.partitionWorkspaceItems(workspace.items, new Set())
  assert.deepEqual(initial.pinned.map(i => i.label), ['Agents'])
  assert.deepEqual(initial.overflow.map(i => i.label), ['AI', 'Code', 'Edges', 'Factory'])
  assert.deepEqual(initial.manageable.map(i => i.label), ['AI', 'Code', 'Edges', 'Factory'])

  const withPins = nav.partitionWorkspaceItems(workspace.items, new Set(['code', 'factory']))
  assert.deepEqual(withPins.pinned.map(i => i.label), ['Agents', 'Code', 'Factory'])
  assert.deepEqual(withPins.overflow.map(i => i.label), ['AI', 'Edges'])
  assert.deepEqual(withPins.manageable.map(i => i.label), ['AI', 'Code', 'Edges', 'Factory'])
})

test('defaultWorkspaceNavigation and resolveWorkspaceNavigation match out-of-box layout', () => {
  const defaults = nav.defaultWorkspaceNavigation(addons)
  assert.deepEqual(defaults, {
    sections: [
      { id: 'work', label: 'Work', items: ['agents:projects', 'addon-0196abc', 'worksuite'] },
      { id: 'workspace', label: 'Workspace', items: ['agents'] },
    ],
    overflow: ['ai', 'code', 'edges', 'factory'],
  })

  const resolved = nav.resolveWorkspaceNavigation(addons, scope, null)
  assert.deepEqual(resolved.topItems.map(i => [i.id, i.label]), [['agents:threads', 'Threads']])
  assert.deepEqual(resolved.sections.map(g => [g.key, g.label, g.items.map(i => i.label)]), [
    ['work', 'WORK', ['Projects', 'Team Tracker', 'Worksuite']],
    ['workspace', 'WORKSPACE', ['Agents']],
  ])
  assert.deepEqual(resolved.overflowItems.map(i => i.label), ['AI', 'Code', 'Edges', 'Factory'])
})

test('resolveWorkspaceNavigation supports custom/renamed/reordered sections, moving Projects & Agents, and fallback placement', () => {
  const custom = {
    sections: [
      { id: 'daily', label: 'Daily Tools', items: ['code', 'agents:projects'] },
      { id: 'empty-sec', label: 'Empty', items: ['removed-addon'] },
      { id: 'workspace', label: 'Platform', items: ['ai', 'ai', 'agents'] },
    ],
    overflow: ['edges', 'worksuite'],
  }

  // Empty configured section is hidden in rendered nav, kept in includeEmptySections & editable nav.
  const rendered = nav.resolveWorkspaceNavigation(addons, scope, custom)
  assert.deepEqual(rendered.topItems.map(i => i.label), ['Threads'])
  assert.deepEqual(rendered.sections.map(g => [g.key, g.label, g.items.map(i => i.label)]), [
    ['daily', 'DAILY TOOLS', ['Code', 'Projects', 'Team Tracker']],
    ['workspace', 'PLATFORM', ['AI', 'Agents']],
  ])
  assert.deepEqual(rendered.overflowItems.map(i => i.label), ['Edges', 'Worksuite', 'Factory'])

  const withEmpty = nav.resolveWorkspaceNavigation(addons, scope, custom, { includeEmptySections: true })
  assert.deepEqual(withEmpty.sections.map(g => [g.key, g.items.length]), [
    ['daily', 3],
    ['empty-sec', 0],
    ['workspace', 2],
  ])

  // Without a `work` or `workspace` section, newly bound default items fall back to first/last section or overflow.
  const noBuiltins = { sections: [], overflow: [] }
  const fallback = nav.buildEditableNavigation(addons, noBuiltins)
  assert.deepEqual(fallback.overflow, ['agents:projects', 'addon-0196abc', 'worksuite', 'agents', 'ai', 'code', 'edges', 'factory'])
})

test('section and item editing helpers are immutable and handle edge cases cleanly', () => {
  const existing = new Set(['ops', 'ops-2'])
  assert.equal(nav.createSectionId('Ops & Infra!', existing), 'ops-infra')
  assert.equal(nav.createSectionId('Ops!', existing), 'ops-3')
  assert.equal(nav.createSectionId('   ', new Set()), 'section')

  let current = nav.defaultWorkspaceNavigation(addons)
  const added = nav.addNavSection(current, 'DevOps')
  assert.equal(added.section.id, 'devops')
  assert.equal(current.sections.length, 2, 'original nav is not mutated')
  current = added.nav

  current = nav.renameNavSection(current, 'work', '  Focus  ')
  assert.equal(current.sections[0].label, '  Focus  ')
  current = nav.reorderNavSection(current, 'devops', 0)
  assert.deepEqual(current.sections.map(s => s.id), ['devops', 'work', 'workspace'])

  current = nav.moveNavItem(current, 'code', { kind: 'section', sectionId: 'devops', index: 0 })
  assert.deepEqual(current.sections[0].items, ['code'])
  assert.equal(current.overflow.includes('code'), false)

  // Moving to an unknown section is a no-op.
  assert.deepEqual(nav.moveNavItem(current, 'code', { kind: 'section', sectionId: 'missing' }), current)

  // stepNavItem crosses section boundaries and enters/exits overflow.
  let stepped = nav.stepNavItem(current, 'code', 'down')
  assert.deepEqual(stepped.sections[0].items, [])
  assert.equal(stepped.sections[1].items[0], 'code')
  stepped = nav.stepNavItem(stepped, 'code', 'up')
  assert.deepEqual(stepped.sections[0].items, ['code'])
  stepped = nav.stepNavItem(stepped, 'code', 'up')
  assert.deepEqual(stepped.sections[0].items, ['code'], 'top item stays at top')

  // Moving last section item down puts it at start of overflow.
  stepped = nav.stepNavItem(stepped, 'agents', 'down')
  assert.equal(stepped.overflow[0], 'agents')
  stepped = nav.stepNavItem(stepped, 'agents', 'up')
  assert.equal(stepped.sections[2].items.at(-1), 'agents')

  // Deleting a section preserves its items in overflow.
  const afterDelete = nav.deleteNavSection(current, 'devops')
  assert.deepEqual(afterDelete.sections.map(s => s.id), ['work', 'workspace'])
  assert.equal(afterDelete.overflow.at(-1), 'code')

  // sameWorkspaceNavigation compares trimmed labels and exact ordering.
  const a = { sections: [{ id: 'work', label: 'Work', items: ['agents:projects'] }], overflow: ['ai'] }
  const b = { sections: [{ id: 'work', label: ' Work ', items: ['agents:projects'] }], overflow: ['ai'] }
  const c = { sections: [{ id: 'work', label: 'Work', items: ['agents:projects'] }], overflow: ['code'] }
  assert.equal(nav.sameWorkspaceNavigation(a, b), true)
  assert.equal(nav.sameWorkspaceNavigation(a, c), false)
  assert.equal(nav.sameWorkspaceNavigation(null, undefined), true)
  assert.equal(nav.sameWorkspaceNavigation(a, null), false)
})
