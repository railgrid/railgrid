import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'

const source = readFileSync(new URL('./managementNavigationFocus.ts', import.meta.url), 'utf8')
const code = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.ESNext } }).outputText
const { rememberManagementNavigation, consumeManagementNavigation } = await import(`data:text/javascript;charset=utf-8,${encodeURIComponent(code)}`)
const event = overrides => ({ button: 0, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, ...overrides })

test('only a normal section transition can claim focus, once, at its destination', () => {
  for (const change of [{ button: 1 }, { metaKey: true }, { ctrlKey: true }, { shiftKey: true }, { altKey: true }]) {
    rememberManagementNavigation(event(change), '/management/users', '/management/addons')
    assert.equal(consumeManagementNavigation('/management/users'), false)
  }
  rememberManagementNavigation(event({}), '/management/addons', '/management/addons')
  assert.equal(consumeManagementNavigation('/management/addons'), false)
  rememberManagementNavigation(event({}), '/management/users', '/management/addons')
  assert.equal(consumeManagementNavigation('/management/organizations'), false)
  assert.equal(consumeManagementNavigation('/management/users'), false)
  rememberManagementNavigation(event({}), '/management/users', '/management/addons')
  assert.equal(consumeManagementNavigation('/management/users'), true)
  assert.equal(consumeManagementNavigation('/management/users'), false)
})
