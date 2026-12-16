import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)
const source = await readFile(path.join(here, 'missingAddon.ts'), 'utf8')
const { outputText } = ts.transpileModule(source, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
const mod = { exports: {} }
new Function('module', 'exports', outputText)(mod, mod.exports)
const { missingAddonNotice } = mod.exports

test('an add-on the catalog does not list is unpublished and points at projects', () => {
  const notice = missingAddonNotice('addon-e796', [{ name: 'agents', displayName: 'Agents', bound: true, hasUI: true }])
  assert.equal(notice.state, 'unpublished')
  assert.equal(notice.projectsLink, true)
  assert.match(notice.message, /server/)
  assert.doesNotMatch(notice.message, /Bind it below/)
})

test('a listed, unbound add-on asks for a binding by its display name', () => {
  const notice = missingAddonNotice('addon-1', [{ name: 'addon-1', displayName: 'News Tracker (dev)', bound: false, hasUI: true }])
  assert.equal(notice.state, 'unbound')
  assert.equal(notice.projectsLink, false)
  assert.match(notice.title, /News Tracker \(dev\) is not bound/)
})

test('a bound add-on without pages says so', () => {
  const notice = missingAddonNotice('addon-1', [{ name: 'addon-1', displayName: '', bound: true, hasUI: false }])
  assert.equal(notice.state, 'no-pages')
  assert.match(notice.title, /addon-1 has no pages/)
})
