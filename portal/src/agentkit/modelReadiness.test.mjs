import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'

const source = readFileSync(new URL('./modelReadiness.ts', import.meta.url), 'utf8')
const mod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(mod, mod.exports)
const { DEFAULT_MODEL_UNREADY_MESSAGE, modelUnreadyMessage } = mod.exports

test('modelUnreadyMessage returns undefined when Ready is missing or True', () => {
  assert.equal(modelUnreadyMessage(undefined), undefined)
  assert.equal(modelUnreadyMessage({}), undefined)
  assert.equal(modelUnreadyMessage({ status: {} }), undefined)
  assert.equal(modelUnreadyMessage({ status: { conditions: [] } }), undefined)
  assert.equal(modelUnreadyMessage({ status: { conditions: [{ type: 'Ready', status: 'True', message: 'ok' }] } }), undefined)
})

test('modelUnreadyMessage returns trimmed message or default when Ready is not True', () => {
  assert.equal(
    modelUnreadyMessage({ status: { conditions: [{ type: 'Ready', status: 'False', message: '  provider timed out  ' }] } }),
    'provider timed out',
  )
  assert.equal(
    modelUnreadyMessage({ status: { conditions: [{ type: 'Ready', status: 'False', message: '   ' }] } }),
    DEFAULT_MODEL_UNREADY_MESSAGE,
  )
  assert.equal(
    modelUnreadyMessage({ status: { conditions: [{ type: 'Ready', status: 'False' }] } }),
    DEFAULT_MODEL_UNREADY_MESSAGE,
  )
  assert.equal(
    modelUnreadyMessage({ status: { conditions: [{ type: 'Ready', status: 'Unknown', message: 'probing' }] } }),
    'probing',
  )
  assert.equal(
    modelUnreadyMessage({ status: { conditions: [{ type: 'Ready', status: 'Unknown' }] } }),
    DEFAULT_MODEL_UNREADY_MESSAGE,
  )
})
