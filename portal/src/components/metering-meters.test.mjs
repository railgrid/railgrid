import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)
const source = await readFile(path.join(here, 'metering-meters.ts'), 'utf8')
const { outputText } = ts.transpileModule(source, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
const mod = { exports: {} }
new Function('module', 'exports', outputText)(mod, mod.exports)
const { meterLabel } = mod.exports

test('a known meter keeps its label', () => {
  assert.equal(meterLabel('agents'), 'Agents')
  assert.equal(meterLabel('request_cost_rpm'), 'API request cost')
})

test('an unknown meter is labelled in the same case as the known ones', () => {
  assert.equal(meterLabel('documents'), 'Documents')
  assert.equal(meterLabel('model_tokens'), 'Model tokens')
  assert.equal(meterLabel('gpu-hours'), 'Gpu hours')
  assert.equal(meterLabel(''), '')
})
