import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadTS(file) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, name => {
    throw new Error(`unexpected import ${name}`)
  })
  return mod.exports
}

const modelReasoning = await loadTS('modelReasoning.ts')

test('reasoningOptionsForModel provides provider/model-aware slider stops', () => {
  assert.deepEqual(
    modelReasoning.reasoningOptionsForModel({ providerType: 'anthropic', modelID: 'claude-opus-4-6' }).map(o => o.value),
    ['low', 'medium', 'high', 'max'],
  )
  assert.deepEqual(
    modelReasoning.reasoningOptionsForModel({ providerType: '', modelID: 'claude-sonnet-4-6' }).map(o => o.value),
    ['low', 'medium', 'high', 'max'],
  )
  assert.deepEqual(
    modelReasoning.reasoningOptionsForModel({ providerType: 'openai', modelID: 'gpt-5.2' }).map(o => o.value),
    ['minimal', 'low', 'medium', 'high', 'xhigh'],
  )
  assert.deepEqual(
    modelReasoning.reasoningOptionsForModel({ providerType: 'openai-compatible', modelID: 'deepseek-r1' }).map(o => o.value),
    ['low', 'medium', 'high'],
  )
})

test('reasoningEffortLabel, normalization, and unsupported detection handle defaults and recovery', () => {
  assert.equal(modelReasoning.reasoningEffortLabel(''), 'Model default')
  assert.equal(modelReasoning.reasoningEffortLabel('xhigh'), 'Extra high')
  assert.equal(modelReasoning.reasoningEffortLabel('max'), 'Max')

  assert.deepEqual(
    modelReasoning.normalizeReasoningEffortMap({
      ' gpt-5 ': ' high ',
      bad: 'INVALID VALUE',
      empty: ' ',
    }),
    { 'gpt-5': 'high' },
  )
  assert.equal(modelReasoning.effectiveEffortForModel({ 'gpt-5': 'xhigh' }, 'gpt-5'), 'xhigh')
  assert.equal(modelReasoning.effectiveEffortForModel({ 'gpt-5': 'INVALID' }, 'gpt-5'), '')

  const claudeOpts = modelReasoning.reasoningOptionsForModel({ providerType: 'anthropic', modelID: 'claude-sonnet-4-6' })
  assert.equal(modelReasoning.isUnsupportedReasoningEffort('high', claudeOpts), false)
  assert.equal(modelReasoning.isUnsupportedReasoningEffort('xhigh', claudeOpts), true)
  assert.equal(modelReasoning.isUnsupportedReasoningEffort('', claudeOpts), false)
})
