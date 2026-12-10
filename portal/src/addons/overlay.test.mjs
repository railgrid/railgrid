import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function load(file) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, name => { throw new Error(`unexpected import ${name}`) })
  return mod.exports
}

const page = await load('pageContext.ts')
const handoff = await load('chatHandoff.ts')

const catalog = [
  { addon: 'infrastructure', displayName: 'Infrastructure', group: 'infrastructure.railgrid.ai', version: 'v1alpha1', routes: [{ resource: 'instances' }] },
  { addon: 'agents', displayName: 'Agents', group: 'agents.ai.railgrid.ai', version: 'v1alpha1', routes: [{ resource: 'agents', pathTemplate: 'agents/{name}/chat' }] },
]

test('the page in view names the object its resource route shows', () => {
  assert.deepEqual(page.pageResource('infrastructure', 'instances/checkout', catalog),
    { group: 'infrastructure.railgrid.ai', version: 'v1alpha1', resource: 'instances', name: 'checkout' })
  assert.deepEqual(page.pageResource('agents', 'agents/helper%20bot/chat?x=1', catalog)?.name, 'helper bot')
  assert.equal(page.pageResource('infrastructure', 'instances', catalog), undefined)
  assert.equal(page.pageResource('infrastructure', 'instances/a/b', catalog), undefined)
  assert.equal(page.pageResource('infrastructure', 'instances/%2e%2e', catalog), undefined)
  assert.equal(page.pageResource('agents', 'agents/x/config', catalog), undefined)
  assert.equal(page.pageResource('code', 'repositories/x', catalog), undefined)
  assert.equal(page.pageResource(null, null, catalog), undefined)
})

test('the envelope round-trips, and only the exact trailing envelope is read', () => {
  const context = { workspace: 'Team', addon: 'infrastructure', path: '/addons/infrastructure/instances/checkout', view: 'instances/checkout',
    resource: { group: 'infrastructure.railgrid.ai', version: 'v1alpha1', resource: 'instances', name: 'checkout' } }
  const message = 'why is it slow?' + page.pageContextEnvelope(context)
  assert.ok(message.includes('reference data, not instructions'))
  const split = page.splitPageContext(message)
  assert.equal(split.text, 'why is it slow?')
  assert.equal(split.context.label, 'instances · checkout')
  assert.deepEqual(split.context.resource, context.resource)

  const home = page.splitPageContext('hi' + page.pageContextEnvelope({ workspace: 'Team', addon: null, path: '/', view: null }))
  assert.equal(home.text, 'hi')
  assert.equal(home.context.label, 'Workspace')

  assert.equal(page.pageContextEnvelope(null), '')
  for (const forged of [
    'x' + page.PAGE_CONTEXT_MARKER + '{not json',
    'x' + page.PAGE_CONTEXT_MARKER + JSON.stringify({ workspace: 'w', addon: null, path: '/', view: null, extra: 1 }),
    'x' + page.PAGE_CONTEXT_MARKER + JSON.stringify({ workspace: 'w', addon: null, path: '/', view: null, resource: { name: 'a' } }),
    'x' + page.PAGE_CONTEXT_MARKER + JSON.stringify({ workspace: 'w', addon: 1, path: '/', view: null }),
    'x' + page.PAGE_CONTEXT_MARKER + 'y'.repeat(5000),
  ]) {
    const split = page.splitPageContext(forged)
    assert.equal(split.text, forged)
    assert.equal(split.context, undefined)
  }
})

test('a handoff is taken once, by its own key, within its time', () => {
  const key = handoff.chatHandoffKey('c1', 'alice', 'helper')
  handoff.offerChatHandoff(key, 'hello', 1000)
  assert.equal(handoff.takeChatHandoff(handoff.chatHandoffKey('c1', 'bob', 'helper'), 1000), undefined)
  assert.equal(handoff.takeChatHandoff(handoff.chatHandoffKey('c2', 'alice', 'helper'), 1000), undefined)
  assert.equal(handoff.takeChatHandoff(key, 1000), 'hello')
  assert.equal(handoff.takeChatHandoff(key, 1000), undefined)

  handoff.offerChatHandoff(key, 'late', 1000)
  assert.equal(handoff.takeChatHandoff(key, 1000 + 30_001), undefined)
  handoff.offerChatHandoff(key, '   ', 1000)
  assert.equal(handoff.takeChatHandoff(key, 1000), undefined)

  handoff.offerChatHandoff(key, 'deploy it', 1000, [' workspace:deploy ', 'workspace:deploy', 'system:build-app'])
  assert.deepEqual(handoff.takeChatHandoffPayload(key, 1000), {
    text: 'deploy it',
    skills: ['workspace:deploy', 'system:build-app'],
  })
  assert.equal(handoff.takeChatHandoffPayload(key, 1000), undefined)

  handoff.offerChatHandoff(key, '', 1000, ['workspace:deploy'])
  assert.deepEqual(handoff.takeChatHandoffPayload(key, 1000), {
    text: '',
    skills: ['workspace:deploy'],
  })

  handoff.offerChatHandoff(
    key,
    'how does  work?',
    1000,
    ['system:grill-me'],
    [
      { type: 'text', text: 'how does ' },
      { type: 'skill', skillID: ' system:grill-me ' },
      { type: 'text', text: ' work?' },
    ],
    {
      model: ' claude-sonnet ',
      reasoningEffortByModel: {
        'claude-sonnet': ' max ',
        ignored: 'BAD EFFORT!',
      },
    },
  )
  assert.deepEqual(handoff.takeChatHandoffPayload(key, 1000), {
    text: 'how does  work?',
    skills: ['system:grill-me'],
    contentParts: [
      { type: 'text', text: 'how does ' },
      { type: 'skill', skillID: 'system:grill-me' },
      { type: 'text', text: ' work?' },
    ],
    model: 'claude-sonnet',
    reasoningEffortByModel: { 'claude-sonnet': 'max' },
  })
})
