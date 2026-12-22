import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadTS(file, deps = {}) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, name => {
    if (name in deps) return deps[name]
    throw new Error(`unexpected import ${name}`)
  })
  return mod.exports
}

const modelReasoning = await loadTS('modelReasoning.ts')
const { loadAgentModelPreference, saveAgentModelPreference } = await loadTS('modelPreference.ts', {
  './modelReasoning': modelReasoning,
})

function memoryStorage() {
  const map = new Map()
  return {
    getItem: key => map.get(key) ?? null,
    setItem: (key, value) => { map.set(key, String(value)) },
    removeItem: key => { map.delete(key) },
  }
}

test('round-trips model and normalized reasoning efforts per cluster and agent', () => {
  const storage = memoryStorage()
  saveAgentModelPreference('ws-a', 'claude-code', {
    model: 'claude-opus-4-6',
    reasoningEffortByModel: {
      'claude-opus-4-6': 'high',
      'bad-model': 'INVALID CAPS',
      '': 'low',
    },
  }, storage)

  assert.deepEqual(loadAgentModelPreference('ws-a', 'claude-code', storage), {
    model: 'claude-opus-4-6',
    reasoningEffortByModel: { 'claude-opus-4-6': 'high' },
  })
  assert.deepEqual(loadAgentModelPreference('ws-a', 'codex', storage), {})
  assert.deepEqual(loadAgentModelPreference('ws-b', 'claude-code', storage), {})
})

test('clears entry when saving empty preference and tolerates corrupt JSON', () => {
  const storage = memoryStorage()
  saveAgentModelPreference('ws-a', 'claude-code', { model: 'sonnet' }, storage)
  saveAgentModelPreference('ws-a', 'claude-code', {}, storage)
  assert.deepEqual(loadAgentModelPreference('ws-a', 'claude-code', storage), {})

  storage.setItem('railgrid:agent-model-pref:v1:ws-a:claude-code', '{broken')
  assert.deepEqual(loadAgentModelPreference('ws-a', 'claude-code', storage), {})

  for (const raw of ['null', '[]', '"str"', '42']) {
    storage.setItem('railgrid:agent-model-pref:v1:ws-a:claude-code', raw)
    assert.deepEqual(loadAgentModelPreference('ws-a', 'claude-code', storage), {})
  }
})

test('scopes preferences by userKey and escapes colons in keys', () => {
  const storage = memoryStorage()
  saveAgentModelPreference('c:1', 'claude', { model: 'opus' }, storage, 'iss:alice')
  saveAgentModelPreference('c:1', 'claude', { model: 'haiku' }, storage, 'iss:bob')
  assert.deepEqual(loadAgentModelPreference('c:1', 'claude', storage, 'iss:alice'), { model: 'opus' })
  assert.deepEqual(loadAgentModelPreference('c:1', 'claude', storage, 'iss:bob'), { model: 'haiku' })
  assert.deepEqual(loadAgentModelPreference('c:1', 'claude', storage, ''), {})
  assert.deepEqual(loadAgentModelPreference('c', '1:claude', storage, 'iss:alice'), {})
})

test('handles missing/empty inputs and throwing storage safely', () => {
  const throwing = {
    getItem: () => { throw new Error('SecurityError') },
    setItem: () => { throw new Error('QuotaExceededError') },
    removeItem: () => { throw new Error('SecurityError') },
  }
  assert.doesNotThrow(() => saveAgentModelPreference('ws-a', 'claude', { model: 'opus' }, throwing, 'u1'))
  assert.doesNotThrow(() => saveAgentModelPreference('ws-a', 'claude', {}, throwing, 'u1'))
  assert.deepEqual(loadAgentModelPreference('ws-a', 'claude', throwing, 'u1'), {})
  assert.deepEqual(loadAgentModelPreference('  ', 'claude', undefined, 'u1'), {})
  assert.deepEqual(loadAgentModelPreference('ws-a', '  ', memoryStorage(), 'u1'), {})
})
