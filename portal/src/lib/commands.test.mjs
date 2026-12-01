import test from 'node:test'
import assert from 'node:assert/strict'
import {
  buildCommandCatalog,
  forEachCacheKey,
  matchCommands,
  readRecentCommandIds,
  recordRecentCommandId,
  resolveProviderCommandPath,
  toHostCommandSummaries,
} from './commands.ts'

test('resolveProviderCommandPath composes scoped subPath and hash routes', () => {
  assert.equal(
    resolveProviderCommandPath('/acme/ws-1', 'agents', undefined, '/create/agent'),
    '/acme/ws-1/providers/agents#/create/agent',
  )
  assert.equal(
    resolveProviderCommandPath('/acme/ws-1', 'edges', 'connect/edge'),
    '/acme/ws-1/providers/edges/connect/edge',
  )
  assert.equal(
    resolveProviderCommandPath('/acme/ws-1', 'agents', undefined, '/agents/my%20agent/chat'),
    '/acme/ws-1/providers/agents#/agents/my%20agent/chat',
  )
})

test('buildCommandCatalog builds provider actions, forEach expansions, host actions, and goto targets', () => {
  const navigated = []
  const forEachItems = new Map([
    [forEachCacheKey('agents', 'agents'), ['scout', 'writer']],
  ])
  const providers = [
    {
      name: 'agents',
      displayName: 'Agents',
      ready: true,
      serving: {
        ui: {
          commands: [
            { name: 'new-agent', title: 'New agent', description: 'Create an AI agent', hash: '/create/agent', keywords: ['create'] },
            { name: 'admin-cmd', title: 'Admin only', adminOnly: true, hash: '/admin' },
            { name: 'chat-with-agent', title: 'Chat with {name}', hash: '/agents/{name}/chat', forEach: 'agents' },
          ],
        },
      },
    },
    {
      name: 'edges',
      displayName: 'Edges',
      ready: true,
      serving: {
        ui: {
          commands: [
            { name: 'connect-edge', title: 'Connect edge', subPath: 'connect/edge' },
          ],
        },
      },
    },
  ]

  const catalog = buildCommandCatalog({
    providers,
    enabledNames: new Set(['agents']),
    isWorkspaceAdmin: false,
    scopePrefix: '/acme/ws-1',
    navigate: (target) => { navigated.push(target) },
    navTargets: [
      { label: 'Home', to: '/acme/ws-1' },
      { label: 'Agents', to: '/acme/ws-1/providers/agents', children: [{ label: 'Runs', to: '/acme/ws-1/providers/agents/activity' }] },
    ],
    forEachItems,
  })

  assert.equal(catalog.some((c) => c.id === 'provider:agents:admin-cmd'), false)
  const chatScout = catalog.find((c) => c.id === 'provider:agents:chat-with-agent:scout')
  assert.ok(chatScout)
  assert.equal(chatScout.title, 'Chat with scout')
  chatScout.run()
  assert.equal(navigated.at(-1), '/acme/ws-1/providers/agents#/agents/scout/chat')

  const disabledEdge = catalog.find((c) => c.id === 'provider:edges:connect-edge')
  assert.ok(disabledEdge)
  assert.equal(disabledEdge.disabledReason, 'Enable Edges in Add-ons')

  const summaries = toHostCommandSummaries(catalog)
  assert.equal(summaries.some((s) => s.id === 'provider:edges:connect-edge'), false)
  assert.equal(summaries.some((s) => s.id === 'provider:agents:new-agent'), true)
})

test('matchCommands ranks title prefix > word prefix > substring and orders actions before goto', () => {
  const cmds = [
    { id: 'goto:agent', title: 'Go to Agents', keywords: [], group: 'goto', source: 'Railgrid', run: () => {} },
    { id: 'action:sub', title: 'Open agent thread', keywords: [], group: 'action', source: 'Agents', run: () => {} },
    { id: 'action:word', title: 'New agent', keywords: [], group: 'action', source: 'Agents', run: () => {} },
    { id: 'action:prefix', title: 'Agent setup', keywords: [], group: 'action', source: 'Agents', run: () => {} },
  ]

  const empty = matchCommands('', cmds, ['goto:agent'])
  assert.deepEqual(empty.recent.map((c) => c.id), ['goto:agent'])
  assert.equal(empty.goto.length, 0)

  const matched = matchCommands('agent', cmds)
  assert.deepEqual(matched.actions.map((c) => c.id), ['action:prefix', 'action:word', 'action:sub'])
  assert.deepEqual(matched.goto.map((c) => c.id), ['goto:agent'])
})

test('recent command storage scopes per viewer and workspace and caps at 5', () => {
  const store = new Map()
  const storage = {
    getItem: (k) => store.get(k) ?? null,
    setItem: (k, v) => { store.set(k, v) },
  }
  for (const id of ['c1', 'c2', 'c3', 'c4', 'c5', 'c6']) {
    recordRecentCommandId('u1', 'ws1', id, storage)
  }
  assert.deepEqual(readRecentCommandIds('u1', 'ws1', storage), ['c6', 'c5', 'c4', 'c3', 'c2'])
  assert.deepEqual(readRecentCommandIds('u2', 'ws1', storage), [])
  store.set('railgrid.commandBar.recent:u1:ws1', '{bad-json')
  assert.deepEqual(readRecentCommandIds('u1', 'ws1', storage), [])
})
