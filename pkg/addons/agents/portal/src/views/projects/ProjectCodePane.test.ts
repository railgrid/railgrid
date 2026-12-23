import ts from 'typescript'
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import { parseUnifiedDiff } from './codeDiff'
import { highlightCodeLines, detectCodeLanguage } from './codeHighlight'
import {
  ancestorDirs,
  buildCodeTree,
  fileIconDescriptor,
  flattenCodeTree,
  pickDefaultCodeFile,
} from './codeTree'
import codePaneSource from './ProjectCodePane.vue?raw'

describe('codeTree helpers', () => {
  it('builds a sorted nested tree with folders first and ignores directory entries', () => {
    const tree = buildCodeTree([
      { path: 'src', dir: true },
      { path: 'src/style.css' },
      { path: 'package.json' },
      { path: '.github/workflows/build.yaml' },
      { path: 'src/main.js' },
      { path: '.gitignore' },
    ])

    expect(tree.map(n => `${n.dir ? 'D' : 'F'}:${n.name}`)).toEqual([
      'D:.github',
      'D:src',
      'F:.gitignore',
      'F:package.json',
    ])

    expect(tree[0].children.map(n => n.name)).toEqual(['workflows'])
    expect(tree[0].children[0].children.map(n => n.path)).toEqual(['.github/workflows/build.yaml'])
    expect(tree[1].children.map(n => n.path)).toEqual(['src/main.js', 'src/style.css'])
  })

  it('flattens only expanded directories with expected depths', () => {
    const tree = buildCodeTree([
      { path: '.github/workflows/build.yaml' },
      { path: 'src/main.js' },
      { path: 'index.html' },
    ])

    expect(flattenCodeTree(tree, new Set()).map(r => `${r.depth}:${r.node.path}`)).toEqual([
      '0:.github',
      '0:src',
      '0:index.html',
    ])

    expect(flattenCodeTree(tree, new Set(['.github', '.github/workflows'])).map(r => `${r.depth}:${r.node.path}`)).toEqual([
      '0:.github',
      '1:.github/workflows',
      '2:.github/workflows/build.yaml',
      '0:src',
      '0:index.html',
    ])
  })

  it('computes ancestorDirs from outermost to innermost', () => {
    expect(ancestorDirs('.github/workflows/build.yaml')).toEqual(['.github', '.github/workflows'])
    expect(ancestorDirs('package.json')).toEqual([])
  })

  it('prefers app entrypoints over dotfiles when picking the default open file', () => {
    expect(
      pickDefaultCodeFile([
        { path: '.github/workflows/build.yaml' },
        { path: '.gitignore' },
        { path: 'src/style.css' },
        { path: 'src/main.js' },
        { path: 'package.json' },
      ]),
    ).toBe('src/main.js')

    expect(
      pickDefaultCodeFile([
        { path: '.github/workflows/build.yaml' },
        { path: 'AGENTS.md' },
        { path: 'index.html' },
      ]),
    ).toBe('index.html')

    expect(
      pickDefaultCodeFile([
        { path: '.gitignore' },
        { path: '.github/workflows/build.yaml' },
      ]),
    ).toBe('.github/workflows/build.yaml')
  })

  it('assigns distinctive icon descriptors by file extension and folder name', () => {
    expect(fileIconDescriptor('.github', true)).toEqual({ kind: 'folder', tone: 'folder-github' })
    expect(fileIconDescriptor('src', true)).toEqual({ kind: 'folder', tone: 'folder-src' })
    expect(fileIconDescriptor('build.yaml', false)).toEqual({ kind: 'badge', glyph: 'Y', tone: 'yaml' })
    expect(fileIconDescriptor('.gitignore', false)).toEqual({ kind: 'icon', tone: 'git' })
    expect(fileIconDescriptor('main.js', false)).toEqual({ kind: 'badge', glyph: 'JS', tone: 'js' })
    expect(fileIconDescriptor('main.ts', false)).toEqual({ kind: 'badge', glyph: 'TS', tone: 'ts' })
    expect(fileIconDescriptor('App.vue', false)).toEqual({ kind: 'badge', glyph: 'V', tone: 'vue' })
    expect(fileIconDescriptor('package.json', false)).toEqual({ kind: 'badge', glyph: '{}', tone: 'json' })
    expect(fileIconDescriptor('index.html', false)).toEqual({ kind: 'badge', glyph: '<>', tone: 'html' })
    expect(fileIconDescriptor('style.css', false)).toEqual({ kind: 'badge', glyph: '#', tone: 'css' })
    expect(fileIconDescriptor('go.mod', false)).toEqual({ kind: 'badge', glyph: 'GO', tone: 'go' })
    expect(fileIconDescriptor('README.md', false)).toEqual({ kind: 'badge', glyph: 'M', tone: 'md' })
    expect(fileIconDescriptor('Dockerfile', false)).toEqual({ kind: 'icon', tone: 'docker' })
  })
})

describe('codeHighlight helpers', () => {
  it('detects common languages by extension and filename', () => {
    expect(detectCodeLanguage('.github/workflows/build.yaml')).toBe('yaml')
    expect(detectCodeLanguage('src/main.ts')).toBe('js')
    expect(detectCodeLanguage('package.json')).toBe('json')
    expect(detectCodeLanguage('index.html')).toBe('html')
    expect(detectCodeLanguage('src/style.css')).toBe('css')
    expect(detectCodeLanguage('cmd/main.go')).toBe('go')
    expect(detectCodeLanguage('README.md')).toBe('md')
    expect(detectCodeLanguage('Dockerfile')).toBe('shell')
    expect(detectCodeLanguage('notes.txt')).toBe('plain')
  })

  it('highlights YAML keys, comments, strings, and numbers', () => {
    const lines = highlightCodeLines('name: Build\n# comment\ntimeout: 25', 'build.yaml')
    expect(lines[0]).toContain('agents-code-tok--key')
    expect(lines[0]).toContain('name')
    expect(lines[1]).toContain('agents-code-tok--comment')
    expect(lines[2]).toContain('agents-code-tok--number')
  })

  it('highlights JS multiline block comments across lines', () => {
    const lines = highlightCodeLines('/* start\n   middle */\nconst x = "hi"', 'main.js')
    expect(lines[0]).toContain('agents-code-tok--comment')
    expect(lines[1]).toContain('agents-code-tok--comment')
    expect(lines[2]).toContain('agents-code-tok--keyword')
    expect(lines[2]).toContain('agents-code-tok--string')
  })

  it('highlights JSON keys separately from string values', () => {
    const lines = highlightCodeLines('{ "name": "app", "private": true }', 'package.json')
    expect(lines[0]).toContain('agents-code-tok--key')
    expect(lines[0]).toContain('agents-code-tok--string')
    expect(lines[0]).toContain('agents-code-tok--number')
  })

  it('highlights CSS standard and custom properties', () => {
    const lines = highlightCodeLines('  display: flex;\n  --color-accent: #8b6bff;\n  margin: 12px;', 'style.css')
    expect(lines[0]).toContain('<span class="agents-code-tok agents-code-tok--key">display</span>')
    expect(lines[1]).toContain('<span class="agents-code-tok agents-code-tok--key">--color-accent</span>')
    expect(lines[2]).toContain('<span class="agents-code-tok agents-code-tok--key">margin</span>')
    expect(lines[2]).toContain('<span class="agents-code-tok agents-code-tok--number">12px</span>')
  })

  it('escapes HTML safely in all modes including plain text and html', () => {
    const plain = highlightCodeLines('<script>alert("xss")</script>', 'notes.txt')
    expect(plain[0]).not.toContain('<script>')
    expect(plain[0]).toContain('&lt;script&gt;')

    const html = highlightCodeLines('<script>alert(1)</script>', 'index.html')
    expect(html[0]).not.toContain('<script>')
    expect(html[0]).toContain('&lt;script')
  })
})

describe('ProjectCodePane defaults', () => {
  it('enables word wrap by default and binds is-wrapped to wordWrap', () => {
    const script = codePaneSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
    const compiled = ts.transpileModule(
      script.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText

    const props = reactive({
      api: { ctx: {} },
      projectName: 'demo',
      active: false,
      refreshTick: 0,
    })

    const uploadProjectFiles = vi.fn(async () => ({ files: [] }))
    const state = new Function(
      'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch',
      'Check', 'ChevronDown', 'ChevronRight', 'Copy', 'FileText', 'FolderOpen', 'FolderUp',
      'ListTree', 'Loader2', 'MoreVertical', 'RefreshCw', 'Search', 'Upload', 'WrapText', 'X',
      'InlineNotification', 'dragCarriesFiles', 'chunkProjectUploadFiles', 'encodeProjectUploadFile',
      'extractDroppedProjectFiles', 'formatUploadByteSize', 'prepareProjectUploadFiles',
      'listProjectFiles', 'readProjectFile', 'uploadProjectFiles', 'CodeFileIcon',
      'highlightCodeLines', 'ancestorDirs', 'buildCodeTree', 'flattenCodeTree',
      'pickDefaultCodeFile', 'defineProps',
      `${compiled}
      return { wordWrap, files, uploadConflict, uploadNotice, runUploadCandidates, resolveConflictSkip, resolveConflictOverwrite }`,
    )(
      computed, nextTick, onBeforeUnmount, onMounted, ref, watch,
      {}, {}, {}, {}, {}, {}, {},
      {}, {}, {}, {}, {}, {}, {}, {},
      {}, () => false, (items: unknown[]) => (items.length ? [items] : []), async (e: { path: string }) => ({ name: e.path, content: 'hi' }),
      async () => ({ files: [], hasDirectories: false }), (b: number) => `${b} B`,
      (c: Array<{ file: File; relativePath?: string }>) => ({
        files: c.map(x => ({ path: x.relativePath || x.file.name, file: x.file, size: x.file.size })),
        skippedIgnored: 0,
        skippedIgnoredGroups: [],
        oversized: [],
        totalBytes: c.reduce((s, x) => s + x.file.size, 0),
        batchCount: c.length ? 1 : 0,
        rootFolderName: '',
      }),
      vi.fn(async () => ({ files: [] })), vi.fn(async () => ({ path: 'a.ts', content: '', version: 'v1' })), uploadProjectFiles, {},
      highlightCodeLines, ancestorDirs, buildCodeTree, flattenCodeTree,
      pickDefaultCodeFile, () => props,
    )

    expect(state.wordWrap.value).toBe(true)
    expect(codePaneSource).toContain(':class="{ \'is-wrapped\': wordWrap }"')
    expect(codePaneSource).toContain('data-code-empty-dropzone')
    expect(codePaneSource).toContain('data-code-upload-trigger')
  })

  it('detects existing-file conflicts and sends expectedVersions on overwrite', async () => {
    const script = codePaneSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
    const compiled = ts.transpileModule(
      script.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText
    const props = reactive({ api: { ctx: {} }, projectName: 'demo', active: false, refreshTick: 0 })
    const uploadProjectFiles = vi.fn(async () => ({ files: [] }))
    const state = new Function(
      'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch',
      'Check', 'ChevronDown', 'ChevronRight', 'Copy', 'FileText', 'FolderOpen', 'FolderUp',
      'ListTree', 'Loader2', 'MoreVertical', 'RefreshCw', 'Search', 'Upload', 'WrapText', 'X',
      'InlineNotification', 'dragCarriesFiles', 'chunkProjectUploadFiles', 'encodeProjectUploadFile',
      'extractDroppedProjectFiles', 'formatUploadByteSize', 'prepareProjectUploadFiles',
      'listProjectFiles', 'readProjectFile', 'uploadProjectFiles', 'CodeFileIcon',
      'highlightCodeLines', 'ancestorDirs', 'buildCodeTree', 'flattenCodeTree',
      'pickDefaultCodeFile', 'defineProps',
      `${compiled}
      return { files, uploadConflict, runUploadCandidates, resolveConflictSkip, resolveConflictOverwrite }`,
    )(
      computed, nextTick, onBeforeUnmount, onMounted, ref, watch,
      {}, {}, {}, {}, {}, {}, {},
      {}, {}, {}, {}, {}, {}, {}, {},
      {}, () => false, (items: unknown[]) => (items.length ? [items] : []), async (e: { path: string }) => ({ name: e.path, content: 'hi' }),
      async () => ({ files: [], hasDirectories: false }), (b: number) => `${b} B`,
      (c: Array<{ file: File; relativePath?: string }>) => ({
        files: c.map(x => ({ path: x.relativePath || x.file.name, file: x.file, size: x.file.size })),
        skippedIgnored: 0,
        skippedIgnoredGroups: [],
        oversized: [],
        totalBytes: c.reduce((s, x) => s + x.file.size, 0),
        batchCount: c.length ? 1 : 0,
        rootFolderName: '',
      }),
      vi.fn(async () => ({ files: [] })), vi.fn(async () => ({ path: 'app.ts', content: '', version: 'v1' })), uploadProjectFiles, {},
      highlightCodeLines, ancestorDirs, buildCodeTree, flattenCodeTree,
      pickDefaultCodeFile, () => props,
    )

    state.files.value = [{ path: 'src/app.ts', version: 'v1' }]
    await state.runUploadCandidates([
      { file: new File(['a'], 'app.ts'), relativePath: 'src/app.ts' },
      { file: new File(['b'], 'new.ts'), relativePath: 'src/new.ts' },
    ], '')
    expect(state.uploadConflict.value?.existingPaths).toEqual(['src/app.ts'])
    expect(uploadProjectFiles).not.toHaveBeenCalled()

    await state.resolveConflictOverwrite()
    expect(uploadProjectFiles).toHaveBeenCalledWith(
      {},
      'demo',
      expect.objectContaining({
        overwrite: true,
        expectedVersions: { 'src/app.ts': 'v1' },
      }),
    )
  })
})

describe('parseUnifiedDiff', () => {
  it('parses hunks with dual line numbers, skips preamble, and highlights code', () => {
    const raw = [
      'diff --git a/main.ts b/main.ts',
      'index 111..222 100644',
      '--- a/main.ts',
      '+++ b/main.ts',
      '@@ -10,3 +10,3 @@ function run() {',
      ' const a = 1',
      '-const b = 2',
      '+const b = 3',
      '\\ No newline at end of file',
    ].join('\n')
    const rows = parseUnifiedDiff(raw, 'main.ts')
    expect(rows.map(r => r.kind)).toEqual(['hunk', 'context', 'del', 'add', 'meta'])
    expect(rows[1]).toMatchObject({ oldLine: 10, newLine: 10, sign: ' ' })
    expect(rows[2]).toMatchObject({ oldLine: 11, newLine: null, sign: '-' })
    expect(rows[3]).toMatchObject({ oldLine: null, newLine: 11, sign: '+' })
    expect(rows[3].html).toContain('agents-code-tok--keyword')
    expect(rows[3].html).toContain('agents-code-tok--number')
    expect(rows[4].raw).toBe('\\ No newline at end of file')
  })

  it('resets hunk state between files in multi-file diffs', () => {
    const raw = [
      'diff --git a/a.ts b/a.ts',
      'index 111..222 100644',
      '--- a/a.ts',
      '+++ b/a.ts',
      '@@ -1,1 +1,1 @@',
      '-const a = 1',
      '+const a = 2',
      'diff --git a/b.ts b/b.ts',
      'index 333..444 100644',
      '--- a/b.ts',
      '+++ b/b.ts',
      '@@ -5,1 +5,1 @@',
      '-const b = 1',
      '+const b = 2',
    ].join('\n')
    const rows = parseUnifiedDiff(raw, 'diff.txt')
    expect(rows.map(r => r.kind)).toEqual(['meta', 'hunk', 'del', 'add', 'meta', 'hunk', 'del', 'add'])
    expect(rows[0].raw).toBe('diff --git a/a.ts b/a.ts')
    expect(rows[4].raw).toBe('diff --git a/b.ts b/b.ts')
    expect(rows[6]).toMatchObject({ oldLine: 5, newLine: null, sign: '-' })
    expect(rows[7]).toMatchObject({ oldLine: null, newLine: 5, sign: '+' })
  })

  it('returns empty array for empty diff', () => {
    expect(parseUnifiedDiff('', 'a.go')).toEqual([])
  })
})
