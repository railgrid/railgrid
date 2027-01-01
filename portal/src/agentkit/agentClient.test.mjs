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
const citations = await load('resourceCitations.ts', {
  '../addons/addonLinks': links,
  '../portalkit/navigation': nav,
  './addonScript': scripts,
})
void routes
const sseStream = await load('../portalkit/sseStream.ts')
const sse = await load('thread/sse.ts', { '../../portalkit/sseStream': sseStream })
const clientMod = await load('agentClient.ts', { './resourceCitations': citations, './thread/sse': sse })
const { createAgentChatClient, formatStructuredValue, projectAgentTurns } = clientMod

function jsonResponse(body, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

test('listSessions and getSnapshot unwrap result envelopes safely', async () => {
  const calls = []
  const client = createAgentChatClient({
    cluster: '1rajltwx9yodkx9i',
    fetch: async (url, init) => {
      calls.push({ url, body: init?.body ? JSON.parse(init.body) : null })
      if (url.endsWith('/session-list')) {
        return jsonResponse({ result: { items: [{ id: 's-1', title: 'Bakehouse' }] } })
      }
      if (url.endsWith('/item-list')) {
        return jsonResponse({
          result: {
            eventSeq: 12,
            items: [{ id: 'u-1', type: 'user_message', status: 'completed', content: 'Top products' }],
            turns: [{ id: 't-1', status: 'completed' }],
            requests: [],
          },
        })
      }
      throw new Error(`unexpected url ${url}`)
    },
  }, 'bakehouse-bi-analyst')

  const sessions = await client.listSessions({ limit: 10 })
  assert.deepEqual(sessions, [{ id: 's-1', title: 'Bakehouse' }])
  assert.deepEqual(calls[0].body, { input: { limit: 10 } })

  const snap = await client.getSnapshot('s-1', { limit: 50 })
  assert.equal(snap.eventSeq, 12)
  assert.equal(snap.items.length, 1)
  assert.equal(snap.turns.length, 1)
})

test('searchSessions forwards query and unwraps matches envelope', async () => {
  const calls = []
  const client = createAgentChatClient({
    cluster: 'c1',
    fetch: async (url, init) => {
      calls.push({ url, body: init?.body ? JSON.parse(init.body) : null })
      return jsonResponse({
        result: {
          items: [{ id: 's-2', title: 'Cleanup' }],
          continue: 'tok-1',
          matches: { 's-2': { matchedIn: 'content', snippet: 'updated PR #1446', itemSeq: 4, itemType: 'agent_message' } },
        },
      })
    },
  }, 'helper')

  const page = await client.searchSessions({ query: '1446', limit: 50 })
  assert.deepEqual(calls[0].body, { input: { query: '1446', limit: 50 } })
  assert.equal(page.continue, 'tok-1')
  assert.deepEqual(page.items, [{ id: 's-2', title: 'Cleanup' }])
  assert.deepEqual(page.matches, {
    's-2': { matchedIn: 'content', snippet: 'updated PR #1446', itemSeq: 4, itemType: 'agent_message' },
  })
})

test('projectAgentTurns skips empty commentary cards, formats JSON args, and aggregates tool sources', () => {
  const modelSource = {
    object: {
      group: 'semantic-ai.railgrid.ai',
      version: 'v1alpha1',
      resource: 'semanticmodels',
      name: 'bakehouse-sales',
      uid: '4921e695-afd4-4a11-b21e-000000000001',
    },
  }
  const turns = projectAgentTurns(
    [
      { id: 'i1', turnID: 't1', type: 'user_message', status: 'completed', content: 'Top 5 products' },
      // Empty commentary item emitted before tool calls — must not become an empty card.
      { id: 'i2', turnID: 't1', type: 'agent_message', phase: 'commentary', status: 'completed', content: '' },
      {
        id: 'i3',
        turnID: 't1',
        type: 'tool_call',
        status: 'completed',
        content: '{"rows":[1]}',
        data: {
          callID: 'c1',
          name: 'semantic-ai__list_models',
          arguments: '{"limit":20}',
          sources: [modelSource],
        },
      },
      { id: 'i4', turnID: 't1', type: 'agent_message', phase: 'commentary', status: 'completed', content: '   ' },
      {
        id: 'i5',
        turnID: 't1',
        type: 'agent_message',
        phase: 'final',
        status: 'completed',
        content: 'Top product is [Golden Gate Ginger](#resource=o_4921e695afd4).',
      },
    ],
    [{ id: 't1', status: 'completed', workedMS: 9100 }],
  )

  assert.equal(turns.length, 1)
  assert.equal(turns[0].userText, 'Top 5 products')
  assert.equal(turns[0].assistantText, 'Top product is [Golden Gate Ginger](#resource=o_4921e695afd4).')
  assert.equal(turns[0].activities.length, 1)
  assert.equal(turns[0].activities[0].name, 'semantic-ai__list_models')
  assert.equal(turns[0].activities[0].args, '{\n  "limit": 20\n}')
  assert.equal(turns[0].activities[0].output, '{\n  "rows": [\n    1\n  ]\n}')
  assert.equal(turns[0].sources.length, 1)
  assert.equal(turns[0].sources[0].name, 'bakehouse-sales')
  assert.equal(turns[0].inProgress, false)
})

test('formatStructuredValue leaves invalid JSON strings intact and pretty-prints valid ones', () => {
  assert.equal(formatStructuredValue('{"a":1}'), '{\n  "a": 1\n}')
  assert.equal(formatStructuredValue('{not json'), '{not json')
})

test('sendTurn and subscribeEvents stream frames and attach fallback seq/type', async () => {
  const sent = []
  const client = createAgentChatClient({
    cluster: '1rajltwx9yodkx9i',
    fetch: async (url, init) => {
      if (url.endsWith('/turn')) {
        sent.push(JSON.parse(init.body))
        return jsonResponse({ result: { turn: { id: 't-9', status: 'queued' } } })
      }
      if (url.includes('/events?') && url.includes('afterSequence=5')) {
        const enc = new TextEncoder()
        const body = new ReadableStream({
          start(controller) {
            controller.enqueue(enc.encode(': keepalive\n\n'))
            controller.enqueue(enc.encode('id: 6\nevent: turn.completed\ndata: {"sessionID":"s-1","turnID":"t-9"}\n\n'))
            controller.close()
          },
        })
        return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
      }
      throw new Error(`unexpected url ${url}`)
    },
  }, 'bakehouse-bi-analyst')

  const turn = await client.sendTurn('s-1', 'Top 5 products', { clientRequestID: 'req-1' })
  assert.equal(turn.id, 't-9')
  assert.equal(sent[0].input.clientRequestID, 'req-1')

  const events = []
  await client.subscribeEvents('s-1', 5, ev => events.push(ev))
  assert.equal(events.length, 1)
  assert.equal(events[0].seq, 6)
  assert.equal(events[0].type, 'turn.completed')
  assert.equal(events[0].turnID, 't-9')
})

test('sendTurnWithItem returns both turn and opening item while sendTurn keeps returning turn', async () => {
  const openingItem = { id: 'u-t-10', turnID: 't-10', type: 'user_message', status: 'completed', seq: 1, content: 'Hello' }
  const client = createAgentChatClient({
    cluster: 'c1',
    fetch: async (url) => {
      if (url.endsWith('/turn')) {
        return jsonResponse({ result: { turn: { id: 't-10', status: 'running' }, item: openingItem } })
      }
      throw new Error(`unexpected url ${url}`)
    },
  }, 'helper')

  const withItem = await client.sendTurnWithItem('s-1', 'Hello', { clientRequestID: 'req-10' })
  assert.deepEqual(withItem, { turn: { id: 't-10', status: 'running' }, item: openingItem })

  const bareTurn = await client.sendTurn('s-1', 'Hello', { clientRequestID: 'req-10' })
  assert.deepEqual(bareTurn, { id: 't-10', status: 'running' })

  const { sendTurn } = client
  assert.deepEqual(await sendTurn('s-1', 'Hello', { clientRequestID: 'req-10' }), { id: 't-10', status: 'running' })
})

test('projectAgentTurns excludes reasoning/notice items and falls back on empty tool content', () => {
  const turns = projectAgentTurns([
    { id: 'u1', turnID: 't1', type: 'user_message', status: 'completed', content: 'Hi' },
    { id: 'r1', turnID: 't1', type: 'reasoning', role: 'assistant', status: 'completed', content: 'INTERNAL CHAIN OF THOUGHT' },
    { id: 'tc1', turnID: 't1', type: 'tool_call', status: 'completed', content: '', data: { name: 'exec', result: '{"ok":true}' } },
  ])
  assert.equal(turns.length, 1)
  assert.equal(turns[0].assistantText, '')
  assert.equal(turns[0].activities[0].output, '{\n  "ok": true\n}')
})

test('subscribeEvents ignores non-object JSON, non-numeric IDs, and stops cleanly on abort', async () => {
  const ac = new AbortController()
  const events = []
  const client = createAgentChatClient({
    cluster: 'c1',
    fetch: async () => {
      const enc = new TextEncoder()
      const body = new ReadableStream({
        start(controller) {
          controller.enqueue(enc.encode('data: null\n\n'))
          controller.enqueue(enc.encode('data: "hello"\n\n'))
          controller.enqueue(enc.encode('id: not-a-num\nevent: notice\ndata: {"turnID":"t1"}\n\n'))
          controller.enqueue(enc.encode('data: {"turnID":"t2"}\n\n'))
          controller.close()
        },
      })
      return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    },
  }, 'assistant')

  await client.subscribeEvents('s1', 0, ev => {
    events.push(ev)
    ac.abort()
  }, { signal: ac.signal })

  assert.equal(events.length, 1)
  assert.equal(events[0].turnID, 't1')
  assert.equal(events[0].seq, undefined)
  assert.equal(events[0].type, 'notice')
})

test('steer, respond, and events stream wrap engine verbs consistently', async () => {
  const calls = []
  const client = createAgentChatClient({
    cluster: 'c1',
    fetch: async (url, init) => {
      if (url.endsWith('/steer')) {
        calls.push({ url, body: JSON.parse(init.body) })
        return jsonResponse({ result: { item: { id: 'st-1', type: 'user_message', status: 'completed', content: 'Focus on Q4' } } })
      }
      if (url.endsWith('/respond')) {
        calls.push({ url, body: JSON.parse(init.body) })
        return jsonResponse({ result: { request: { id: 'req-9', state: 'resolved', response: { approved: true } } } })
      }
      if (url.includes('/events')) {
        const enc = new TextEncoder()
        const body = new ReadableStream({
          start(controller) {
            controller.enqueue(enc.encode('data: {bad-json\n\n'))
            controller.enqueue(enc.encode('id: 10\nevent: item.delta\ndata: {"sessionID":"s-1","itemID":"m-1","data":{"delta":"hello"}}\n\n'))
            controller.close()
          },
        })
        return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
      }
      throw new Error(`unexpected url ${url}`)
    },
  }, 'assistant')

  const steered = await client.steer('s-1', 'Focus on Q4', { turnID: 't-1', clientRequestID: 'cr-1' })
  assert.equal(steered.id, 'st-1')
  assert.deepEqual(calls[0].body, {
    input: { sessionID: 's-1', content: 'Focus on Q4', turnID: 't-1', clientRequestID: 'cr-1' },
  })

  const responded = await client.respond('s-1', { requestID: 'req-9', approved: true, note: 'ok' })
  assert.equal(responded.id, 'req-9')
  assert.equal(responded.state, 'resolved')
  assert.deepEqual(calls[1].body, {
    input: { sessionID: 's-1', requestID: 'req-9', approved: true, note: 'ok' },
  })

  let opened = false
  const received = []
  for await (const ev of client.events('s-1', 0, undefined, () => { opened = true })) {
    received.push(ev)
  }
  assert.equal(opened, true)
  assert.equal(received.length, 1)
  assert.equal(received[0].seq, 10)
  assert.equal(received[0].type, 'item.delta')
})

test('readSSE and events cancel body cleanly on pre-abort, mid-stream abort, and early break without emitting trailing buffer', async () => {
  let cancelledPre = false
  const acPre = new AbortController()
  const enc = new TextEncoder()
  const preClient = createAgentChatClient({
    cluster: 'c1',
    fetch: async () => {
      acPre.abort()
      const body = new ReadableStream({
        pull() {},
        cancel() { cancelledPre = true },
      })
      return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    },
  }, 'assistant')

  let openedPre = false
  const preEvents = []
  for await (const ev of preClient.events('s-1', 0, acPre.signal, () => { openedPre = true })) {
    preEvents.push(ev)
  }
  assert.equal(openedPre, false)
  assert.equal(cancelledPre, true)
  assert.deepEqual(preEvents, [])

  let cancelledBreak = false
  const breakStream = new ReadableStream({
    start(controller) {
      controller.enqueue(enc.encode('data: {"seq":1}\n\ndata: {"seq":2}'))
    },
    cancel() { cancelledBreak = true },
  })
  const seen = []
  for await (const frame of sse.readSSE(breakStream)) {
    seen.push(frame.data)
    break
  }
  assert.deepEqual(seen, ['{"seq":1}'])
  assert.equal(cancelledBreak, true)

  const acMid = new AbortController()
  const midStream = new ReadableStream({
    start(controller) {
      controller.enqueue(enc.encode('data: {"seq":1}\n\n'))
      controller.enqueue(enc.encode('data: {"seq":2}'))
      controller.close()
    },
  })
  const midFrames = []
  for await (const frame of sse.readSSE(midStream, acMid.signal)) {
    midFrames.push(frame.data)
    acMid.abort()
  }
  assert.deepEqual(midFrames, ['{"seq":1}'])
})

test('editSession and discardSession post edit-session and discard-session verbs and validate sessionID', async () => {
  const calls = []
  const client = createAgentChatClient(
    {
      cluster: 'root:ws',
      async fetch(url, init) {
        calls.push({ url, body: JSON.parse(String(init.body)) })
        if (String(url).includes('/edit-session')) {
          return jsonResponse({ result: { id: 's-1', title: 'Renamed thread', createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:01Z' } })
        }
        return jsonResponse({ result: {} })
      },
    },
    'workspace-assistant',
  )

  const updated = await client.editSession(' s-1 ', { title: 'Renamed thread', sessionID: 'other-id' })
  assert.equal(updated.title, 'Renamed thread')
  assert.match(calls[0].url, /\/edit-session$/)
  assert.deepEqual(calls[0].body, { input: { sessionID: 's-1', title: 'Renamed thread' } })

  await client.discardSession(' s-1 ')
  assert.match(calls[1].url, /\/discard-session$/)
  assert.deepEqual(calls[1].body, { input: { sessionID: 's-1' } })

  await assert.rejects(() => client.editSession('', { title: 'Nope' }), /sessionID/)
  await assert.rejects(() => client.editSession('   ', { title: 'Nope' }), /sessionID/)
  await assert.rejects(() => client.discardSession(''), /sessionID/)
  await assert.rejects(() => client.discardSession('   '), /sessionID/)

  const badClient = createAgentChatClient(
    {
      cluster: 'c1',
      async fetch(url) {
        if (String(url).includes('/create-session')) {
          return new Response('<html>login</html>', { status: 200, headers: { 'Content-Type': 'text/html' } })
        }
        if (String(url).includes('/edit-session')) {
          return jsonResponse({ result: {} })
        }
        return new Response('', { status: 200 })
      },
    },
    'workspace-assistant',
  )
  await assert.rejects(() => badClient.createSession({}), /valid JSON object/)
  await assert.rejects(() => badClient.editSession('s-1', { title: 'x' }), /invalid session response/)
  await assert.rejects(() => badClient.discardSession('s-1'), /valid JSON object/)
})

test('getSnapshot preserves hasEarlier/truncated and halves limit on result_limit', async () => {
  const seenLimits = []
  const client = createAgentChatClient(
    {
      cluster: 'c1',
      async fetch(_url, init) {
        const body = JSON.parse(String(init.body))
        const limit = body.input.limit
        seenLimits.push(limit)
        if (limit > 50) {
          return jsonResponse({ error: { code: 'result_limit', message: 'too big' } }, 500)
        }
        const items = Array.from({ length: 50 }, (_, idx) => ({ id: `i-${idx}`, seq: idx + 10 }))
        return jsonResponse({ result: { items, turns: [], requests: [], events: [], eventSeq: 59 } })
      },
    },
    'helper',
  )
  const recovered = await client.getSnapshot('s-1', { limit: 200 })
  assert.deepEqual(seenLimits, [200, 100, 50])
  assert.equal(recovered.items.length, 50)
  assert.equal(recovered.hasEarlier, true)
  assert.equal(recovered.truncated, true)

  const metaClient = createAgentChatClient(
    {
      cluster: 'c1',
      async fetch() {
        return jsonResponse({ result: { items: [{ id: 'i-1', seq: 5 }], turns: [], requests: [], eventSeq: 5, hasEarlier: true, truncated: true } })
      },
    },
    'helper',
  )
  const metaSnap = await metaClient.getSnapshot('s-1', { limit: 200 })
  assert.equal(metaSnap.hasEarlier, true)
  assert.equal(metaSnap.truncated, true)

  const zeroSeen = []
  const zeroClient = createAgentChatClient(
    {
      cluster: 'c1',
      async fetch(_url, init) {
        const limit = JSON.parse(String(init.body)).input.limit
        zeroSeen.push(limit)
        if (limit === 0) {
          return jsonResponse({ error: { code: 'result_limit', message: 'too big' } }, 500)
        }
        return jsonResponse({ result: { items: [], turns: [], requests: [], eventSeq: 0 } })
      },
    },
    'helper',
  )
  await zeroClient.getSnapshot('s-1', { limit: 0 })
  assert.deepEqual(zeroSeen, [0, 50])
})
