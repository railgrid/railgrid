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
const refresh = await load('refresh.ts')
const watch = await load('watch.ts', { './kube': kube })
const { createWatchedRefreshTimer } = await load('watchRefresh.ts', { './refresh': refresh, './watch': watch })

const tick = (ms = 0) => new Promise(resolve => setTimeout(resolve, ms))
const target = { cluster: 'c1', ref: { group: 'code.railgrid.ai', version: 'v1alpha1', resource: 'repositories' } }

// A server whose list answers at once and whose watch stays open until the
// test sends to it or fails it.
function server({ failList = false } = {}) {
  const watches = []
  let lists = 0
  const fetch = async (input, init = {}) => {
    const url = new URL(String(input), 'https://portal.example')
    if (!url.searchParams.has('watch')) {
      lists++
      if (failList) return new Response(JSON.stringify({ kind: 'Status', code: 503, message: 'down' }), { status: 503 })
      return new Response(JSON.stringify({ items: [], metadata: { resourceVersion: '1' } }))
    }
    let controller
    const body = new ReadableStream({ start(c) { controller = c } })
    init.signal?.addEventListener('abort', () => { try { controller.error(new DOMException('aborted', 'AbortError')) } catch { /* closed */ } })
    watches.push({ send: event => controller.enqueue(new TextEncoder().encode(JSON.stringify(event) + '\n')), signal: init.signal })
    return new Response(body)
  }
  return { fetch, watches, lists: () => lists }
}

test('a healthy watch reads on change and runs no timer', async () => {
  const s = server()
  let reads = 0
  const timer = createWatchedRefreshTimer(() => { reads++ }, () => 5, () => ({ fetch: s.fetch, targets: [target] }), { debounceMs: 1 })
  timer.schedule()
  await tick(30)
  assert.equal(reads, 0, 'no timer while the watch is healthy')
  s.watches[0].send({ type: 'ADDED', object: { metadata: { name: 'r1', resourceVersion: '2' } } })
  await tick(20)
  assert.equal(reads, 1)
  timer.cancel()
  assert.equal(s.watches[0].signal.aborted, true, 'cancel closes the watch')
  timer.schedule()
  await tick(10)
  assert.equal(s.watches.length, 2, 'schedule opens it again')
  timer.stop()
})

test('a failed read is retried on the timer even with a healthy watch', async () => {
  const s = server()
  let reads = 0
  let failed = true
  const timer = createWatchedRefreshTimer(() => { reads++ }, () => 5, () => ({ fetch: s.fetch, targets: [target] }), { failed: () => failed })
  timer.schedule()
  await tick(25)
  assert.equal(reads, 1)
  failed = false
  timer.schedule()
  await tick(25)
  assert.equal(reads, 1)
  timer.stop()
})

test('a failing watch falls back to the timer', async () => {
  const s = server({ failList: true })
  let reads = 0
  const timer = createWatchedRefreshTimer(() => { reads++; timer.schedule() }, () => 5, () => ({ fetch: s.fetch, targets: [target] }))
  timer.schedule()
  await tick(60)
  assert.ok(reads >= 2, `polled ${reads} times`)
  timer.stop()
})

test('no source is the adaptive timer as before', async () => {
  let reads = 0
  const timer = createWatchedRefreshTimer(() => { reads++ }, () => 5, () => null)
  timer.schedule()
  await tick(20)
  assert.equal(reads, 1)
  timer.stop()
})
