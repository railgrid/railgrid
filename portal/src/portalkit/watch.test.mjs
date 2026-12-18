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
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, name => {
    if (!(name in modules)) throw new Error(`unexpected import ${name}`)
    return modules[name]
  })
  return mod.exports
}
const kube = await load('kube.ts')
const { createWatchHub, watchChanges, watchCollectionPath } = await load('watch.ts', { './kube': kube })

const SKILLS = { group: 'ai.railgrid.ai', version: 'v1alpha1', resource: 'skills' }
const target = { cluster: 'c1', ref: SKILLS }
const obj = (name, rv, extra = {}) => ({ metadata: { name, resourceVersion: String(rv) }, ...extra })
const tick = (ms = 0) => new Promise(resolve => setTimeout(resolve, ms))

// fakeServer is a fetch whose every request waits for the test to answer it.
function fakeServer() {
  const calls = []
  const waiting = []
  const fetch = (input, init = {}) => new Promise((resolve, reject) => {
    const url = new URL(String(input), 'https://portal.example')
    const call = { url, init, resolve, reject }
    if (init.signal?.aborted) return reject(new DOMException('aborted', 'AbortError'))
    init.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
    calls.push(call)
    waiting.shift()?.(call)
  })
  return {
    fetch,
    calls,
    async next() {
      const pending = calls.find(call => !call.taken)
      const call = pending ?? await new Promise(resolve => waiting.push(resolve))
      call.taken = true
      return call
    },
  }
}

function json(status, body) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
}

// stream answers a watch with a body the test writes lines to.
function stream(call) {
  let controller
  const body = new ReadableStream({ start(c) { controller = c } })
  call.init.signal?.addEventListener('abort', () => { try { controller.error(new DOMException('aborted', 'AbortError')) } catch { /* closed */ } })
  call.resolve(new Response(body, { status: 200 }))
  const encoder = new TextEncoder()
  return {
    send(event) { controller.enqueue(encoder.encode(JSON.stringify(event) + '\n')) },
    raw(text) { controller.enqueue(encoder.encode(text)) },
    close() { controller.close() },
  }
}

function recorder() {
  const log = []
  return {
    log,
    listener: {
      onSync: items => log.push(['sync', items.map(i => `${i.metadata.name}@${i.metadata.resourceVersion}`)]),
      onEvent: (event, items) => log.push([event.type, event.object.metadata.name, items.map(i => i.metadata.name)]),
      onError: error => log.push(['error', error ? error.message : null]),
      onPhase: phase => log.push(['phase', phase]),
    },
  }
}

const options = { backoffInitialMs: 1, backoffMaxMs: 4, visibility: null, random: () => 0.5 }

test('the collection path carries selectors and watch parameters', () => {
  assert.equal(watchCollectionPath(target), '/clusters/c1/apis/ai.railgrid.ai/v1alpha1/skills')
  assert.equal(
    watchCollectionPath({ ...target, namespace: 'default', ref: { group: '', version: 'v1', resource: 'secrets' }, labelSelector: 'a=b', fieldSelector: 'metadata.name=x' }, { watch: '1', resourceVersion: '7' }),
    '/clusters/c1/api/v1/namespaces/default/secrets?labelSelector=a%3Db&fieldSelector=metadata.name%3Dx&watch=1&resourceVersion=7',
  )
})

test('lists, then applies events in order and drops the ones that change nothing', async () => {
  const server = fakeServer()
  const hub = createWatchHub(server.fetch, options)
  const { log, listener } = recorder()
  const stop = hub.subscribe(target, listener)

  const list = await server.next()
  assert.equal(list.url.pathname, '/clusters/c1/apis/ai.railgrid.ai/v1alpha1/skills')
  assert.equal(list.url.search, '')
  list.resolve(json(200, { items: [obj('a', 1)], metadata: { resourceVersion: '10' } }))

  const watch = await server.next()
  assert.equal(watch.url.searchParams.get('watch'), '1')
  assert.equal(watch.url.searchParams.get('resourceVersion'), '10')
  assert.equal(watch.url.searchParams.get('allowWatchBookmarks'), 'true')
  const body = stream(watch)
  body.send({ type: 'ADDED', object: obj('b', 11) })
  body.send({ type: 'MODIFIED', object: obj('a', 12) })
  body.send({ type: 'MODIFIED', object: obj('a', 12) }) // the same again
  // Two events split across chunks.
  body.raw(JSON.stringify({ type: 'DELETED', object: obj('b', 13) }).slice(0, 20))
  body.raw(JSON.stringify({ type: 'DELETED', object: obj('b', 13) }).slice(20) + '\n')
  body.send({ type: 'DELETED', object: obj('zzz', 14) }) // not there
  await tick(5)

  assert.deepEqual(log.filter(entry => entry[0] !== 'phase'), [
    ['sync', ['a@1']],
    ['ADDED', 'b', ['a', 'b']],
    ['MODIFIED', 'a', ['a', 'b']],
    ['DELETED', 'b', ['a']],
  ])
  stop()
  await tick(1)
  assert.equal(hub.streams(), 0)
})

test('a watch the server ends is opened again from the last resourceVersion, bookmarks included', async () => {
  const server = fakeServer()
  const hub = createWatchHub(server.fetch, options)
  const { log, listener } = recorder()
  const stop = hub.subscribe(target, listener)
  ;(await server.next()).resolve(json(200, { items: [], metadata: { resourceVersion: '5' } }))
  const first = stream(await server.next())
  first.send({ type: 'ADDED', object: obj('a', 6) })
  first.send({ type: 'BOOKMARK', object: { metadata: { resourceVersion: '9' } } })
  first.close()

  const second = await server.next()
  assert.equal(second.url.searchParams.get('resourceVersion'), '9')
  assert.equal(server.calls.filter(call => !call.url.searchParams.has('watch')).length, 1, 'no relist')
  const body = stream(second)
  body.send({ type: 'MODIFIED', object: obj('a', 10) })
  await tick(2)
  assert.deepEqual(log.filter(entry => entry[0] === 'MODIFIED'), [['MODIFIED', 'a', ['a']]])
  stop()
})

test('410 Gone lists again, as a response and as an ERROR event', async () => {
  const server = fakeServer()
  const hub = createWatchHub(server.fetch, options)
  const { log, listener } = recorder()
  const stop = hub.subscribe(target, listener)
  ;(await server.next()).resolve(json(200, { items: [obj('a', 1)], metadata: { resourceVersion: '5' } }))
  ;(await server.next()).resolve(json(410, { kind: 'Status', code: 410, reason: 'Expired', message: 'too old resource version' }))

  const relist = await server.next()
  assert.equal(relist.url.searchParams.has('watch'), false)
  relist.resolve(json(200, { items: [obj('a', 1), obj('b', 7)], metadata: { resourceVersion: '20' } }))
  const watch = await server.next()
  assert.equal(watch.url.searchParams.get('resourceVersion'), '20')
  const body = stream(watch)
  body.send({ type: 'ERROR', object: { kind: 'Status', code: 410, reason: 'Expired', message: 'too old' } })

  const again = await server.next()
  assert.equal(again.url.searchParams.has('watch'), false)
  // The same list again changes nothing, so subscribers hear nothing.
  again.resolve(json(200, { items: [obj('a', 1), obj('b', 7)], metadata: { resourceVersion: '21' } }))
  const last = await server.next()
  assert.equal(last.url.searchParams.get('resourceVersion'), '21')
  assert.deepEqual(log.filter(entry => entry[0] === 'sync'), [['sync', ['a@1']], ['sync', ['a@1', 'b@7']]])
  assert.equal(log.some(entry => entry[0] === 'error' && entry[1]), false)
  stop()
})

test('a failure is reported, retried with backoff, and cleared on recovery', async () => {
  const server = fakeServer()
  const hub = createWatchHub(server.fetch, options)
  const { log, listener } = recorder()
  const stop = hub.subscribe(target, listener)
  ;(await server.next()).resolve(json(503, { kind: 'Status', code: 503, message: 'unavailable' }))
  ;(await server.next()).reject(new TypeError('network error'))
  ;(await server.next()).resolve(json(200, { items: [], metadata: { resourceVersion: '1' } }))
  await server.next()
  assert.deepEqual(log.filter(entry => entry[0] === 'error'), [['error', 'unavailable'], ['error', 'network error'], ['error', null]])
  stop()
})

test('the context ending (the host fetch refuses) stops the stream for good', async () => {
  const server = fakeServer()
  const hub = createWatchHub(server.fetch, options)
  const { log, listener } = recorder()
  hub.subscribe(target, listener)
  ;(await server.next()).resolve(json(200, { items: [], metadata: { resourceVersion: '1' } }))
  ;(await server.next()).reject(new DOMException('The workspace has changed', 'AbortError'))
  await tick(10)
  assert.equal(server.calls.length, 2)
  assert.deepEqual(log.at(-1), ['phase', 'stopped'])
  assert.equal(hub.streams(), 0)
})

test('subscribers of the same collection share one stream; the last to leave closes it', async () => {
  const server = fakeServer()
  const hub = createWatchHub(server.fetch, options)
  const one = recorder()
  const two = recorder()
  const stopOne = hub.subscribe(target, one.listener)
  const stopTwo = hub.subscribe({ ...target }, two.listener)
  const other = hub.subscribe({ ...target, labelSelector: 'x=y' }, {})
  assert.equal(hub.streams(), 2)
  const lists = [await server.next(), await server.next()]
  const mine = lists.find(call => !call.url.searchParams.has('labelSelector'))
  mine.resolve(json(200, { items: [obj('a', 1)], metadata: { resourceVersion: '3' } }))
  const watch = (await server.next())
  assert.equal(watch.url.searchParams.has('labelSelector'), false)
  stream(watch).send({ type: 'ADDED', object: obj('b', 4) })
  await tick(2)
  // A third arrives late and starts from what the stream has.
  const three = recorder()
  const stopThree = hub.subscribe(target, three.listener)
  await tick(1)
  assert.deepEqual(three.log.find(entry => entry[0] === 'sync'), ['sync', ['a@1', 'b@4']])
  assert.equal(server.calls.filter(call => !call.url.searchParams.has('labelSelector')).length, 2)
  for (const r of [one, two]) assert.deepEqual(r.log.filter(entry => entry[0] === 'ADDED'), [['ADDED', 'b', ['a', 'b']]])

  stopOne(); stopTwo()
  assert.equal(watch.init.signal.aborted, false)
  stopThree()
  assert.equal(watch.init.signal.aborted, true)
  other()
  assert.equal(hub.streams(), 0)
})

test('a hidden tab closes the watch and, back on screen, watches again from where it was', async () => {
  let hidden = false
  let notify = () => {}
  const visibility = { hidden: () => hidden, subscribe: cb => { notify = cb; return () => { notify = () => {} } } }
  const server = fakeServer()
  const hub = createWatchHub(server.fetch, { ...options, visibility, pauseAfterMs: 1 })
  const { log, listener } = recorder()
  const stop = hub.subscribe(target, listener)
  ;(await server.next()).resolve(json(200, { items: [], metadata: { resourceVersion: '3' } }))
  const watch = await server.next()
  stream(watch).send({ type: 'ADDED', object: obj('a', 4) })
  await tick(1)
  hidden = true
  notify()
  await tick(10)
  assert.equal(watch.init.signal.aborted, true)
  assert.deepEqual(log.at(-1), ['phase', 'paused'])
  assert.equal(server.calls.length, 2)
  hidden = false
  notify()
  const resumed = await server.next()
  assert.equal(resumed.url.searchParams.get('resourceVersion'), '4')
  assert.equal(server.calls.filter(call => !call.url.searchParams.has('watch')).length, 1, 'no relist')
  stop()
})

test('watchChanges calls back once per burst of changes, not for the first list', async () => {
  const server = fakeServer()
  // watchChanges uses the shared hub of this fetch: no visibility in node.
  let calls = 0
  const stop = watchChanges(server.fetch, [target], () => { calls++ }, { debounceMs: 5 })
  ;(await server.next()).resolve(json(200, { items: [], metadata: { resourceVersion: '1' } }))
  const body = stream(await server.next())
  await tick(10)
  assert.equal(calls, 0)
  body.send({ type: 'ADDED', object: obj('a', 2) })
  body.send({ type: 'ADDED', object: obj('b', 3) })
  await tick(20)
  assert.equal(calls, 1)
  stop()
})

test('non-event JSON lines count as quick closes and back off', async () => {
  const server = fakeServer()
  const delays = []
  const errors = []
  const hub = createWatchHub(server.fetch, {
    ...options,
    backoffInitialMs: 50,
    backoffMaxMs: 200,
    setTimer(cb, ms) {
      delays.push(ms)
      return setTimeout(cb, 1)
    },
  })
  const stop = hub.subscribe(target, { onError: err => { if (err) errors.push(err) } })
  ;(await server.next()).resolve(json(200, { items: [], metadata: { resourceVersion: '1' } }))
  const firstWatch = stream(await server.next())
  firstWatch.send({ result: {} })
  firstWatch.close()
  await server.next()
  assert.equal(errors.length, 0, 'non-event JSON lines must not report watch errors')
  assert.equal(delays.length, 1, 'quick non-event watch close must schedule a backoff timer')
  assert.ok(delays[0] >= 50, 'delay must use backoffInitialMs')
  stop()
})

test('null JSON watch lines do not report errors and back off on quick close', async () => {
  const server = fakeServer()
  const delays = []
  const errors = []
  const hub = createWatchHub(server.fetch, {
    ...options,
    backoffInitialMs: 50,
    backoffMaxMs: 200,
    setTimer(cb, ms) {
      delays.push(ms)
      return setTimeout(cb, 1)
    },
  })
  const stop = hub.subscribe(target, { onError: err => { if (err) errors.push(err) } })
  ;(await server.next()).resolve(json(200, { items: [], metadata: { resourceVersion: '1' } }))
  const firstWatch = stream(await server.next())
  firstWatch.send(null)
  firstWatch.close()
  await server.next()
  assert.equal(errors.length, 0, 'null JSON watch lines must not trigger a TypeError or listener error')
  assert.equal(delays.length, 1, 'quick null-line watch close must schedule a backoff timer')
  assert.ok(delays[0] >= 50, 'delay must use backoffInitialMs')
  stop()
})
