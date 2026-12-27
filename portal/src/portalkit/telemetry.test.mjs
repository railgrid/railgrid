import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const here = path.dirname(fileURLToPath(import.meta.url))
const source = await readFile(path.join(here, 'telemetry.ts'), 'utf8')
const transpiled = ts.transpileModule(source, {
  compilerOptions: {
    module: ts.ModuleKind.ESNext,
    target: ts.ScriptTarget.ES2022,
  },
}).outputText
const { failureReason, trackAddon } = await import(
  `data:text/javascript;base64,${Buffer.from(transpiled, 'utf8').toString('base64')}`
)

test('failureReason maps HTTP statuses and error types to fixed enum labels', () => {
  assert.equal(failureReason(new Error('anything'), { notReady: true }), 'not_ready')
  assert.equal(failureReason({ status: 0 }), 'network')
  assert.equal(failureReason({ status: 400 }), 'validation')
  assert.equal(failureReason({ status: 422 }), 'validation')
  assert.equal(failureReason({ status: 401 }), 'unauthorized')
  assert.equal(failureReason({ status: 403, message: 'denied' }), 'forbidden')
  assert.equal(failureReason({ status: 403, technicalDiagnostic: 'denied the request: metering: max' }), 'limit')
  assert.equal(failureReason({ status: 403, message: 'Workspace quota exceeded' }), 'limit')
  assert.equal(failureReason({ status: 404 }), 'not_found')
  assert.equal(failureReason({ status: 410 }), 'not_found')
  assert.equal(failureReason({ status: 409 }), 'conflict')
  assert.equal(failureReason({ status: 429 }), 'rate_limited')
  assert.equal(failureReason({ status: 408 }), 'timeout')
  assert.equal(failureReason({ status: 504 }), 'timeout')
  assert.equal(failureReason({ status: 500 }), 'server')
  assert.equal(failureReason({ status: 503 }), 'server')
  assert.equal(failureReason({ status: 418 }), 'error')
  const abort = new Error('cancelled')
  abort.name = 'AbortError'
  assert.equal(failureReason(abort), 'aborted')
  assert.equal(failureReason(new TypeError('Failed to fetch')), 'network')
  assert.equal(failureReason(null), 'error')
  assert.equal(failureReason('boom'), 'error')
})

test('trackAddon is a no-op when ctx or track is missing and swallows thrown errors', () => {
  assert.doesNotThrow(() => trackAddon(null, 'event_a'))
  assert.doesNotThrow(() => trackAddon(undefined, 'event_a'))
  assert.doesNotThrow(() => trackAddon({}, 'event_a'))
  assert.doesNotThrow(() => trackAddon({ track: () => { throw new Error('boom') } }, 'event_a', { k: 'v' }))

  const calls = []
  trackAddon({ track: (name, props) => calls.push({ name, props }) }, 'chat_message_sent', { surface: 'chat' })
  assert.deepEqual(calls, [{ name: 'chat_message_sent', props: { surface: 'chat' } }])
})
