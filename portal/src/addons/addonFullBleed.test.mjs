import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)
const source = await readFile(path.join(here, 'addonFullBleed.ts'), 'utf8')
const { outputText } = ts.transpileModule(source.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
const mod = { exports: {} }
new Function('module', 'exports', outputText)(mod, mod.exports)
const { expectsAddonFullBleed } = mod.exports

test('expectsAddonFullBleed preserves pre-catalog agents fallback', () => {
  assert.equal(expectsAddonFullBleed('agents', 'threads', null), true)
  assert.equal(expectsAddonFullBleed('agents', 'threads/a1/s1', null), true)
  assert.equal(expectsAddonFullBleed('agents', 'projects/my-app', null), true)
  assert.equal(expectsAddonFullBleed('agents', 'projects', null), false)
  assert.equal(expectsAddonFullBleed('agents', 'agents', null), false)
  assert.equal(expectsAddonFullBleed('railframe', 'studio', null), false)
})

test('expectsAddonFullBleed matches UI.Pages fullBleed entries including default index route', () => {
  const studioAddon = {
    pages: [
      { displayName: 'Studio', path: 'studio', fullBleed: true },
      { displayName: 'Renders', path: 'renders' },
    ],
    resourceRoutes: [],
  }
  assert.equal(expectsAddonFullBleed('railframe', 'studio', studioAddon), true)
  assert.equal(expectsAddonFullBleed('railframe', '/studio/launch-reel?t=4', studioAddon), true)
  assert.equal(expectsAddonFullBleed('railframe', '', studioAddon), true)
  assert.equal(expectsAddonFullBleed('railframe', 'renders', studioAddon), false)
  assert.equal(expectsAddonFullBleed('railframe', 'studio-settings', studioAddon), false)

  const libraryFirst = {
    pages: [
      { displayName: 'Projects', path: 'projects' },
      { displayName: 'Studio', path: 'studio', fullBleed: true },
    ],
    resourceRoutes: [],
  }
  assert.equal(expectsAddonFullBleed('railframe', '', libraryFirst), false)
  assert.equal(expectsAddonFullBleed('railframe', 'studio', libraryFirst), true)
})

test('expectsAddonFullBleed matches UI.ResourceRoutes fullBleed templates and trailing segments', () => {
  const worksuiteAddon = {
    pages: [
      { displayName: 'Documents', path: 'documents' },
      { displayName: 'Sheets', path: 'sheets' },
      { displayName: 'Slides', path: 'slides' },
    ],
    resourceRoutes: [
      { resource: 'documents', pathTemplate: 'documents/documents/{name}', fullBleed: true },
      { resource: 'workbooks', pathTemplate: 'sheets/workbooks/{name}', fullBleed: true },
      { resource: 'decks', pathTemplate: 'slides/decks/{name}', fullBleed: true },
      { resource: 'notes', pathTemplate: '' },
      { resource: 'canvases', pathTemplate: '', fullBleed: true },
    ],
  }
  assert.equal(expectsAddonFullBleed('worksuite', 'documents', worksuiteAddon), false)
  assert.equal(expectsAddonFullBleed('worksuite', 'documents/documents/spec-1', worksuiteAddon), true)
  assert.equal(expectsAddonFullBleed('worksuite', 'sheets/workbooks/budget-2026', worksuiteAddon), true)
  assert.equal(expectsAddonFullBleed('worksuite', 'slides/decks/launch/slide-3#notes', worksuiteAddon), true)
  assert.equal(expectsAddonFullBleed('worksuite', 'canvases/board-1', worksuiteAddon), true)
  assert.equal(expectsAddonFullBleed('worksuite', 'canvases', worksuiteAddon), false)
  assert.equal(expectsAddonFullBleed('worksuite', 'notes/n1', worksuiteAddon), false)

  // Explicit non-fullBleed page overrides a {name} wildcard resourceRoute.
  const docsWithNew = {
    pages: [
      { displayName: 'Docs', path: 'docs' },
      { displayName: 'New doc', path: 'docs/new' },
    ],
    resourceRoutes: [
      { resource: 'docs', pathTemplate: 'docs/{name}', fullBleed: true },
    ],
  }
  assert.equal(expectsAddonFullBleed('docs', 'docs/new', docsWithNew), false)
  assert.equal(expectsAddonFullBleed('docs', 'docs/spec-1', docsWithNew), true)
})
