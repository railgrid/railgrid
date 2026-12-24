import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import { Marked } from 'marked'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function load(file, modules = {}) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  const require = name => {
    if (!(name in modules)) throw new Error(`unexpected import ${name}`)
    return modules[name]
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, require)
  return mod.exports
}

const fileLinks = await load('fileLinks.ts', { marked: { Marked } })
const {
  parseFileReference,
  isPlausibleCodespanFileRef,
  extractFileReferenceCandidates,
  stripFileLinks,
  fileIconDescriptor,
  buildDisambiguatedDisplayNames,
  isPathLikeLabel,
  formatFileLineSuffix,
} = fileLinks

test('parseFileReference handles file:// URLs, relative paths, and line anchors', () => {
  assert.deepEqual(
    parseFileReference('file:///home/dev/repo/portal/src/App.vue#L440-L446'),
    { rawPath: '/home/dev/repo/portal/src/App.vue', startLine: 440, endLine: 446, isFileURL: true },
  )
  assert.deepEqual(
    parseFileReference('file://localhost/home/dev/My%20File.ts#L12'),
    { rawPath: '/home/dev/My File.ts', startLine: 12, isFileURL: true },
  )
  assert.deepEqual(
    parseFileReference('./src/main.go:42'),
    { rawPath: 'src/main.go', startLine: 42, isFileURL: false },
  )
  assert.deepEqual(
    parseFileReference('src/main.go:50-42'),
    { rawPath: 'src/main.go', startLine: 42, endLine: 50, isFileURL: false },
  )
  assert.deepEqual(
    parseFileReference('src/main.go:18:7'),
    { rawPath: 'src/main.go', startLine: 18, isFileURL: false },
  )
  assert.deepEqual(
    parseFileReference('src/main.go:9-9'),
    { rawPath: 'src/main.go', startLine: 9, isFileURL: false },
  )
})

test('parseFileReference rejects non-file schemes, directories, and traversal', () => {
  for (const raw of [
    '',
    'https://example.com/file.ts',
    'http://localhost:3000/a.ts',
    'javascript:alert(1)',
    'mailto:a@b.com',
    'conversation://abc123',
    '#resource=o_123456789abc',
    'src/components/',
    '../secret.txt',
    'src/../secret.txt',
    'two words.ts',
    'src/a.ts?foo=bar',
  ]) {
    assert.equal(parseFileReference(raw), null, `expected rejection for ${raw}`)
  }
})

test('isPlausibleCodespanFileRef filters prose and versions while matching files', () => {
  assert.equal(isPlausibleCodespanFileRef('portal/src/agentkit/LocalProjectModal.vue'), true)
  assert.equal(isPlausibleCodespanFileRef('LocalProjectModal.vue'), true)
  assert.equal(isPlausibleCodespanFileRef('foo.ts:42-50'), true)
  assert.equal(isPlausibleCodespanFileRef('Tiltfile'), true)
  assert.equal(isPlausibleCodespanFileRef('Makefile'), true)
  assert.equal(isPlausibleCodespanFileRef('v1.2.3'), false)
  assert.equal(isPlausibleCodespanFileRef('1.0.0'), false)
  assert.equal(isPlausibleCodespanFileRef('npm run build'), false)
  assert.equal(isPlausibleCodespanFileRef('backdrop-filter'), false)
  assert.equal(isPlausibleCodespanFileRef('foo'), false)
})

test('extractFileReferenceCandidates skips fenced code blocks and deduplicates', () => {
  const md = [
    'Edited [App.vue](file:///repo/portal/src/App.vue#L10-L20) and `LocalProjectModal.vue:5`.',
    'Also check `src/main.go`, `src/main.go:99`, and `Tiltfile`.',
    'Ignore `v2.1.0` and `npm test` and [docs](https://example.com/readme.md).',
    '```ts',
    'import x from "ignored/in/fence.ts"',
    '```',
  ].join('\n')
  assert.deepEqual(
    extractFileReferenceCandidates(md),
    [
      '/repo/portal/src/App.vue',
      'LocalProjectModal.vue',
      'src/main.go',
      'Tiltfile',
    ],
  )
})

test('stripFileLinks keeps readable labels and drops file:// targets', () => {
  assert.equal(
    stripFileLinks('See [Modal.vue](file:///repo/Modal.vue#L10) and [home](https://example.com).'),
    'See Modal.vue and [home](https://example.com).',
  )
})

test('fileIconDescriptor matches shared code viewer tones', () => {
  assert.deepEqual(fileIconDescriptor('FolderPathPickerModal.vue'), { kind: 'badge', glyph: 'V', tone: 'vue' })
  assert.deepEqual(fileIconDescriptor('main.go'), { kind: 'badge', glyph: 'GO', tone: 'go' })
  assert.deepEqual(fileIconDescriptor('index.ts'), { kind: 'badge', glyph: 'TS', tone: 'ts' })
  assert.deepEqual(fileIconDescriptor('test.mjs'), { kind: 'badge', glyph: 'JS', tone: 'js' })
  assert.deepEqual(fileIconDescriptor('.gitignore'), { kind: 'icon', tone: 'git' })
  assert.deepEqual(fileIconDescriptor('Dockerfile'), { kind: 'icon', tone: 'docker' })
  assert.deepEqual(fileIconDescriptor('src', true), { kind: 'folder', tone: 'folder-src' })
})

test('buildDisambiguatedDisplayNames shortens unique files and disambiguates collisions', () => {
  const names = buildDisambiguatedDisplayNames([
    { path: 'portal/src/agentkit/LocalProjectModal.vue', folderId: 'railgrid' },
    { path: 'portal/src/index.ts', folderId: 'railgrid' },
    { path: 'chat/src/index.ts', folderId: 'providers' },
  ])
  assert.equal(names.get('railgrid\0portal/src/agentkit/LocalProjectModal.vue'), 'LocalProjectModal.vue')
  assert.equal(names.get('railgrid\0portal/src/index.ts'), 'portal/src/index.ts')
  assert.equal(names.get('providers\0chat/src/index.ts'), 'chat/src/index.ts')
})

test('isPathLikeLabel and formatFileLineSuffix', () => {
  const file = { path: 'portal/src/App.vue', folderId: 'railgrid', hostPath: '/repo/portal/src/App.vue' }
  assert.equal(isPathLikeLabel('App.vue', file), true)
  assert.equal(isPathLikeLabel('portal/src/App.vue:12', file), true)
  assert.equal(isPathLikeLabel('/repo/portal/src/App.vue#L12-L20', file), true)
  assert.equal(isPathLikeLabel('the root app component', file), false)
  assert.equal(formatFileLineSuffix(440, 446), ':440-446')
  assert.equal(formatFileLineSuffix(440), ':440')
  assert.equal(formatFileLineSuffix(undefined), '')
})

test('extractFileReferenceCandidates skips inner codespans inside links', () => {
  const md = 'See [`Foo.vue`](file:///repo/src/Foo.vue) and [`foo.bar`](https://example.com) and `Real.ts`.'
  assert.deepEqual(
    extractFileReferenceCandidates(md),
    ['/repo/src/Foo.vue', 'Real.ts'],
  )
})

test('parseFileReference decodes percent-encoded link hrefs only when decodePercent is set', () => {
  assert.deepEqual(
    parseFileReference('docs/My%20File.md#L5', { decodePercent: true }),
    { rawPath: 'docs/My File.md', startLine: 5, isFileURL: false },
  )
  assert.deepEqual(
    parseFileReference('docs/My%20File.md#L5'),
    { rawPath: 'docs/My%20File.md', startLine: 5, isFileURL: false },
  )
  assert.equal(
    parseFileReference('docs/%2e%2e/secret.txt', { decodePercent: true }),
    null,
  )
})

test('stripFileLinks matches FILE:// case-insensitively', () => {
  assert.equal(
    stripFileLinks('Open [Modal.vue](FILE:///repo/Modal.vue#L10).'),
    'Open Modal.vue.',
  )
})
