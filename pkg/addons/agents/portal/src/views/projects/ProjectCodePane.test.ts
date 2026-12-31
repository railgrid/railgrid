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

  it('prefers owned subpath package.json over shared root package.json', () => {
    expect(
      pickDefaultCodeFile([
        { path: 'package.json', ownership: 'shared' },
        { path: 'apps/web/package.json', ownership: 'owned' },
        { path: 'apps/api/src/main.ts', ownership: 'sibling', ownerProject: 'api-svc' },
      ]),
    ).toBe('apps/web/package.json')

    expect(
      pickDefaultCodeFile([
        { path: 'package.json' },
        { path: 'apps/web/package.json' },
      ], 'apps/web'),
    ).toBe('apps/web/package.json')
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
    const state = mountCodePane()
    expect(state.wordWrap.value).toBe(true)
    expect(codePaneSource).toContain(':class="{ \'is-wrapped\': wordWrap }"')
    expect(codePaneSource).toContain('data-code-empty-dropzone')
    expect(codePaneSource).toContain('data-code-upload-trigger')
  })

  it('detects existing-file conflicts and sends expectedVersions on overwrite', async () => {
    const uploadProjectFiles = vi.fn(async () => ({ files: [] }))
    const state = mountCodePane({ uploadProjectFiles })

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

  it('rejects oversized text files before uploading', async () => {
    const uploadProjectFiles = vi.fn(async () => ({ files: [] }))
    const bigTextSize = Math.round(2.1 * 1024 * 1024)
    const bigText = new File(['a'.repeat(bigTextSize)], 'package-lock.json')
    const state = mountCodePane({
      uploadProjectFiles,
      validatePreparedProjectUpload: async (prepared: { files: Array<{ path: string; size: number }> }) => ({
        ...prepared,
        files: [],
        oversized: [{ path: 'package-lock.json', size: bigText.size, limit: 2 * 1024 * 1024, kind: 'text' }],
        totalBytes: 0,
        batchCount: 0,
      }),
    })

    await state.runUploadCandidates([{ file: bigText, relativePath: 'package-lock.json' }], '')
    expect(uploadProjectFiles).not.toHaveBeenCalled()
    expect(state.uploadNotice.value).toEqual({
      tone: 'error',
      message: 'Text files must be 2 MiB or smaller: package-lock.json (2.1 MiB).',
    })
  })

  it('falls back to HEAD raw version when overwriting a truncated text file', async () => {
    const uploadProjectFiles = vi.fn(async () => ({ files: [] }))
    const readProjectFile = vi.fn(async () => ({ path: 'data/templates.json', content: '', truncated: true, version: '' }))
    const readProjectFileVersion = vi.fn(async () => 'sha256:full-version')
    const state = mountCodePane({
      uploadProjectFiles,
      readProjectFile,
      readProjectFileVersion,
    })
    state.files.value = [{ path: 'data/templates.json' }]

    await state.runUploadCandidates([
      { file: new File(['{}'], 'templates.json'), relativePath: 'data/templates.json' },
    ], '')
    expect(state.uploadConflict.value?.existingPaths).toEqual(['data/templates.json'])

    await state.resolveConflictOverwrite()
    expect(readProjectFile).toHaveBeenCalledWith({}, 'demo', 'data/templates.json')
    expect(readProjectFileVersion).toHaveBeenCalledWith({}, 'demo', 'data/templates.json')
    expect(uploadProjectFiles).toHaveBeenCalledWith(
      {},
      'demo',
      expect.objectContaining({
        overwrite: true,
        expectedVersions: { 'data/templates.json': 'sha256:full-version' },
      }),
    )
  })

  it('previews image files via readProjectFileBlob and revokes object URLs on switch or close', async () => {
    const createObjectURL = vi.fn(() => 'blob:mock-image-1')
    const revokeObjectURL = vi.fn()
    const origCreate = URL.createObjectURL
    const origRevoke = URL.revokeObjectURL
    URL.createObjectURL = createObjectURL
    URL.revokeObjectURL = revokeObjectURL
    try {
      const readProjectFile = vi.fn(async () => ({ path: 'README.md', content: '# Hi', version: 'v1' }))
      const readProjectFileBlob = vi.fn(async () => ({
        blob: new Blob([new Uint8Array([137, 80, 78, 71])], { type: 'image/png' }),
        size: 64614,
        contentType: 'image/png',
      }))
      const state = mountCodePane({ readProjectFile, readProjectFileBlob })

      await state.selectFile('evaluation-2026-09-13/issues-dev-desktop.png')
      expect(readProjectFileBlob).toHaveBeenCalledWith({}, 'demo', 'evaluation-2026-09-13/issues-dev-desktop.png', expect.any(AbortSignal))
      expect(readProjectFile).not.toHaveBeenCalled()
      expect(state.fileIsImage.value).toBe(true)
      expect(state.fileBinary.value).toBe(false)
      expect(state.imageUrl.value).toBe('blob:mock-image-1')
      expect(createObjectURL).toHaveBeenCalledTimes(1)

      await state.selectFile('README.md')
      expect(revokeObjectURL).toHaveBeenCalledWith('blob:mock-image-1')
      expect(state.fileIsImage.value).toBe(false)
      expect(state.imageUrl.value).toBe('')
      expect(readProjectFile).toHaveBeenCalledWith({}, 'demo', 'README.md')

      await state.selectFile('archive.zip')
      expect(state.fileIsImage.value).toBe(false)
      expect(readProjectFileBlob).toHaveBeenCalledTimes(1)
    } finally {
      URL.createObjectURL = origCreate
      URL.revokeObjectURL = origRevoke
    }
  })

  it('recomputes all colliding paths from refreshed files after a partial 409 target_exists', async () => {
    const uploadProjectFiles = vi.fn()
      .mockRejectedValueOnce(Object.assign(new Error('exists'), {
        status: 409,
        conflict: { code: 'target_exists', path: 'src/a.ts', changedFiles: ['src/a.ts'] },
      }))
      .mockResolvedValueOnce({ files: [] })
    const listProjectFiles = vi.fn(async () => ({
      files: [
        { path: 'src/a.ts', version: 'v-a' },
        { path: 'src/b.ts', version: 'v-b' },
      ],
    }))
    const state = mountCodePane({ uploadProjectFiles, listProjectFiles })

    await state.runUploadCandidates([
      { file: new File(['a'], 'a.ts'), relativePath: 'src/a.ts' },
      { file: new File(['b'], 'b.ts'), relativePath: 'src/b.ts' },
      { file: new File(['c'], 'c.ts'), relativePath: 'src/c.ts' },
    ], '')

    expect(state.uploadConflict.value?.existingPaths).toEqual(['src/a.ts', 'src/b.ts'])
    await state.resolveConflictOverwrite()
    expect(uploadProjectFiles).toHaveBeenLastCalledWith(
      {},
      'demo',
      expect.objectContaining({
        overwrite: true,
        expectedVersions: { 'src/a.ts': 'v-a', 'src/b.ts': 'v-b' },
      }),
    )
  })

  it('retains only the failed batch and later batches when a later batch hits 409 target_exists', async () => {
    const uploadProjectFiles = vi.fn()
      .mockResolvedValueOnce({ files: [] })
      .mockRejectedValueOnce(Object.assign(new Error('exists'), {
        status: 409,
        conflict: { code: 'target_exists', path: 'b.ts', changedFiles: ['b.ts'] },
      }))
      .mockResolvedValueOnce({ files: [] })
    const listProjectFiles = vi.fn(async () => ({
      files: [
        { path: 'a.ts', version: 'v-a' },
        { path: 'b.ts', version: 'v-b' },
        { path: 'c.ts', version: 'v-c' },
      ],
    }))
    const state = mountCodePane({
      uploadProjectFiles,
      listProjectFiles,
      chunkProjectUploadFiles: (items: unknown[]) => items.map(item => [item]),
    })

    await state.runUploadCandidates([
      { file: new File(['a'], 'a.ts'), relativePath: 'a.ts' },
      { file: new File(['b'], 'b.ts'), relativePath: 'b.ts' },
      { file: new File(['c'], 'c.ts'), relativePath: 'c.ts' },
    ], '')

    expect(state.uploadConflict.value?.files.map((f: { path: string }) => f.path)).toEqual(['b.ts', 'c.ts'])
    expect(state.uploadConflict.value?.existingPaths).toEqual(['b.ts', 'c.ts'])
  })

  it('handles openRequest by opening the target file and highlighting the requested line range', async () => {
    const listProjectFiles = vi.fn().mockResolvedValue({
      files: [
        { path: 'src/main.ts', dir: false },
        { path: 'src/Modal.vue', dir: false },
      ],
    })
    const readProjectFile = vi.fn().mockResolvedValue({
      binary: false,
      content: 'line1\nline2\nline3\nline4\n',
      size: 24,
    })
    const state = mountCodePane({
      active: true,
      openRequest: { nonce: 1, path: 'src/Modal.vue', startLine: 2, endLine: 3 },
      listProjectFiles,
      readProjectFile,
    })

    await Promise.resolve()
    await Promise.resolve()
    await nextTick()

    expect(readProjectFile).toHaveBeenCalledWith({}, 'demo', 'src/Modal.vue')
    expect(state.selectedPath.value).toBe('src/Modal.vue')
    expect(state.isLineHighlighted(1)).toBe(false)
    expect(state.isLineHighlighted(2)).toBe(true)
    expect(state.isLineHighlighted(3)).toBe(true)
    expect(state.isLineHighlighted(4)).toBe(false)
  })

  it('reloads files when openRequest targets a newly created file not yet in the cached list', async () => {
    const listProjectFiles = vi.fn()
      .mockResolvedValueOnce({ files: [{ path: 'src/main.ts', dir: false }] })
      .mockResolvedValueOnce({ files: [{ path: 'src/main.ts', dir: false }, { path: 'src/NewFile.vue', dir: false }] })
    const readProjectFile = vi.fn().mockResolvedValue({
      binary: false,
      content: 'a\nb\nc\n',
      size: 6,
    })
    const state = mountCodePane({
      active: true,
      openRequest: null,
      listProjectFiles,
      readProjectFile,
    })

    await Promise.resolve()
    await Promise.resolve()
    await nextTick()
    expect(state.selectedPath.value).toBe('src/main.ts')

    state.props.openRequest = { nonce: 2, path: 'src/NewFile.vue', startLine: 2 }
    await nextTick()
    await Promise.resolve()
    await Promise.resolve()
    await nextTick()

    expect(listProjectFiles).toHaveBeenCalledTimes(2)
    expect(readProjectFile).toHaveBeenCalledWith({}, 'demo', 'src/NewFile.vue')
    expect(state.selectedPath.value).toBe('src/NewFile.vue')
    expect(state.isLineHighlighted(2)).toBe(true)
  })

  it('applies an openRequest that arrives while loadFiles is still awaiting readProjectFile', async () => {
    let resolveDefaultRead!: (val: unknown) => void
    const listProjectFiles = vi.fn().mockResolvedValue({
      files: [
        { path: 'src/main.ts', dir: false },
        { path: 'src/Modal.vue', dir: false },
      ],
    })
    const readProjectFile = vi.fn().mockImplementation((_ctx: unknown, _proj: string, path: string) => {
      if (path === 'src/main.ts') {
        return new Promise(resolve => { resolveDefaultRead = resolve })
      }
      return Promise.resolve({ binary: false, content: 'x\ny\nz\n', size: 6 })
    })
    const state = mountCodePane({
      active: true,
      openRequest: null,
      listProjectFiles,
      readProjectFile,
    })

    await Promise.resolve()
    await Promise.resolve()
    // loadFiles is now awaiting readProjectFile('src/main.ts').
    state.props.openRequest = { nonce: 3, path: 'src/Modal.vue', startLine: 2, endLine: 3 }
    await nextTick()
    resolveDefaultRead({ binary: false, content: 'default\n', size: 8 })
    await Promise.resolve()
    await Promise.resolve()
    await nextTick()
    await Promise.resolve()
    await nextTick()

    expect(state.selectedPath.value).toBe('src/Modal.vue')
    expect(state.isLineHighlighted(2)).toBe(true)
    expect(state.isLineHighlighted(3)).toBe(true)
  })

  it('supports monorepo ownership labels, skips redundant getProjectView on scope toggle, and preserves truncated/openRequest state', async () => {
    const listProjectFiles = vi.fn().mockImplementation(async (_ctx: unknown, _name: string, opts?: { scope?: string }) => {
      if (opts?.scope === 'workspace') {
        return {
          files: [
            { path: 'apps/web/src/main.ts', ownership: 'owned' },
            { path: 'packages/ui/Button.tsx', ownership: 'shared' },
            { path: 'apps/api/main.go', ownership: 'sibling', ownerProject: 'api-svc' },
          ],
          truncated: true,
          limit: 5000,
        }
      }
      return {
        files: [
          { path: 'apps/web/src/main.ts', ownership: 'owned' },
          { path: 'packages/ui/Button.tsx', ownership: 'shared' },
        ],
      }
    })
    const readProjectFile = vi.fn(async (_ctx: unknown, _name: string, p: string) => ({ path: p, content: 'ok', version: 'v1' }))
    const getProjectView = vi.fn(async () => ({
      repository: { path: 'apps/web', includePaths: ['packages/ui/**'] },
    }))
    const state = mountCodePane({
      active: true,
      openRequest: { nonce: 9, path: 'apps/api/main.go', startLine: 1 },
      listProjectFiles,
      readProjectFile,
      getProjectView,
    })
    await Promise.resolve()
    await Promise.resolve()
    await nextTick()

    expect(state.showScopeToggle.value).toBe(true)
    expect(state.defaultUploadDir.value).toBe('apps/web')
    expect(getProjectView).toHaveBeenCalledTimes(1)
    expect(state.fileOwnershipLabel({ ownership: 'owned' })).toBe('')
    expect(state.fileOwnershipLabel({ ownership: 'shared' })).toBe('shared')
    expect(state.fileOwnershipLabel({ ownership: 'sibling', ownerProject: 'api-svc' })).toBe('api-svc')
    expect(state.isReadOnlyEntry({ ownership: 'sibling', ownerProject: 'api-svc' })).toBe(true)
    expect(state.isReadOnlyEntry({ ownership: 'shared' })).toBe(false)

    state.setWorkspaceScope('workspace')
    await new Promise(r => setTimeout(r, 0))
    expect(listProjectFiles).toHaveBeenLastCalledWith({}, 'demo', { scope: 'workspace' })
    expect(getProjectView).toHaveBeenCalledTimes(1)
    expect(state.filesTruncated.value).toBe(true)
    expect(state.filesLimit.value).toBe(5000)
    expect(state.files.value.some((f: { path: string }) => f.path === 'apps/api/main.go')).toBe(true)
    // Out-of-closure openRequest survived into workspace scope and opened automatically.
    expect(state.selectedPath.value).toBe('apps/api/main.go')
  })

  it('defaults root uploads to projectPath and blocks drops onto sibling or read-only directories', async () => {
    const uploadProjectFiles = vi.fn(async () => ({ files: [] }))
    const state = mountCodePane({
      active: true,
      uploadProjectFiles,
      getProjectView: vi.fn(async () => ({
        repository: { path: 'apps/web', includePaths: ['packages/ui/**'] },
      })),
      listProjectFiles: vi.fn(async () => ({
        files: [
          { path: 'apps/web/src/main.ts', ownership: 'owned' },
          { path: 'packages/ui/Button.tsx', ownership: 'shared' },
          { path: 'apps/api/main.go', ownership: 'sibling', ownerProject: 'api-svc' },
          { path: 'docs/README.md', ownership: 'workspace' },
        ],
      })),
    })
    await Promise.resolve()
    await Promise.resolve()
    await nextTick()

    expect(state.defaultUploadDir.value).toBe('apps/web')
    expect(state.isDirWritable('apps/web')).toBe(true)
    expect(state.isDirWritable('apps/web/src')).toBe(true)
    expect(state.isDirWritable('packages/ui')).toBe(true)
    expect(state.isDirWritable('apps/api')).toBe(false)
    expect(state.isDirWritable('docs')).toBe(false)
    expect(state.isDirWritable('apps')).toBe(false)
    expect(state.isDirWritable('')).toBe(false)

    // Dragging over and dropping onto a sibling dir does not highlight and does not upload.
    const dragEvent = {
      preventDefault: vi.fn(),
      dataTransfer: { types: ['Files'], dropEffect: 'copy' },
    }
    state.onDropzoneDragOver(dragEvent, 'apps/api')
    expect(dragEvent.dataTransfer.dropEffect).toBe('none')
    expect(state.dropTargetDir.value).toBeNull()

    await state.onDropzoneDrop(dragEvent, 'apps/api')
    expect(uploadProjectFiles).not.toHaveBeenCalled()
    expect(state.uploadNotice.value).toEqual({
      tone: 'error',
      message: 'Cannot upload into read-only directory apps/api.',
    })
    expect(codePaneSource).toContain('onDropzoneDragEnter($event, defaultUploadDir)')
    expect(codePaneSource).toContain('onDropzoneDrop($event, defaultUploadDir)')
  })

  it('refreshes project view on loadFiles(), guards concurrent view fetches, and clears pendingOpenRequest on manual file click', async () => {
    let resolveFirstView!: (val: unknown) => void
    let viewCalls = 0
    const getProjectView = vi.fn().mockImplementation(() => {
      viewCalls += 1
      if (viewCalls === 1) return new Promise(resolve => { resolveFirstView = resolve })
      return Promise.resolve({ repository: { path: 'apps/web', includePaths: ['packages/ui/**'] } })
    })
    const listProjectFiles = vi.fn(async () => ({
      files: [
        { path: 'apps/web/src/main.ts', ownership: 'owned' },
        { path: 'apps/web/README.md', ownership: 'owned' },
      ],
    }))
    const readProjectFile = vi.fn(async (_ctx: unknown, _name: string, p: string) => ({ path: p, content: 'ok', version: 'v1' }))

    const state = mountCodePane({
      active: true,
      listProjectFiles,
      readProjectFile,
      getProjectView,
    })

    // First loadFiles() has view in-flight; a second concurrent loadFiles() must ALSO fetch view (not skip via premature cache).
    const secondLoad = state.loadFiles()
    expect(getProjectView).toHaveBeenCalledTimes(2)
    await secondLoad
    resolveFirstView({ repository: { path: 'apps/stale' } })
    await Promise.resolve()
    // Latest view wins; stale first view must not overwrite projectPath.
    expect(state.projectPath.value).toBe('apps/web')
    expect(state.defaultUploadDir.value).toBe('apps/web')

    // Subsequent refreshTick / loadFiles() re-fetches projectView so Settings changes apply.
    getProjectView.mockResolvedValueOnce({ repository: { path: 'apps/portal', includePaths: [] } })
    await state.loadFiles()
    expect(getProjectView).toHaveBeenCalledTimes(3)
    expect(state.projectPath.value).toBe('apps/portal')
    expect(state.defaultUploadDir.value).toBe('apps/portal')

    // Manual selectFile clears stale pendingOpenRequest.
    state.pendingOpenRequest.value = { nonce: 42, path: 'apps/missing.ts', startLine: 1 }
    await state.selectFile('apps/web/README.md')
    expect(state.pendingOpenRequest.value).toBeNull()
  })
})

function mountCodePane(overrides: {
  active?: boolean
  openRequest?: { nonce: number; path: string; startLine?: number; endLine?: number } | null
  uploadProjectFiles?: ReturnType<typeof vi.fn>
  getProjectView?: ReturnType<typeof vi.fn>
  listProjectFiles?: ReturnType<typeof vi.fn>
  readProjectFile?: ReturnType<typeof vi.fn>
  readProjectFileBlob?: ReturnType<typeof vi.fn>
  readProjectFileVersion?: ReturnType<typeof vi.fn>
  chunkProjectUploadFiles?: (items: unknown[]) => unknown[][]
  validatePreparedProjectUpload?: (prepared: { files: Array<{ path: string; size: number }> }) => Promise<unknown>
} = {}) {
  const script = codePaneSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const compiled = ts.transpileModule(
    script.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
    { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
  ).outputText
  const props = reactive<{
    api: { ctx: Record<string, never> }
    projectName: string
    active: boolean
    refreshTick: number
    openRequest: { nonce: number; path: string; startLine?: number; endLine?: number } | null
  }>({
    api: { ctx: {} },
    projectName: 'demo',
    active: overrides.active ?? false,
    refreshTick: 0,
    openRequest: overrides.openRequest ?? null,
  })
  const uploadProjectFiles = overrides.uploadProjectFiles ?? vi.fn(async () => ({ files: [] }))
  const getProjectView = overrides.getProjectView ?? vi.fn(async () => null)
  const listProjectFiles = overrides.listProjectFiles ?? vi.fn(async () => ({ files: [] }))
  const readProjectFile = overrides.readProjectFile ?? vi.fn(async () => ({ path: 'a.ts', content: '', version: 'v1' }))
  const readProjectFileBlob = overrides.readProjectFileBlob ?? vi.fn(async () => ({ blob: new Blob(), size: 0, contentType: 'image/png' }))
  const readProjectFileVersion = overrides.readProjectFileVersion ?? vi.fn(async () => 'v1')
  const chunkProjectUploadFiles = overrides.chunkProjectUploadFiles ?? ((items: unknown[]) => (items.length ? [items] : []))
  const validatePreparedProjectUpload = overrides.validatePreparedProjectUpload ?? (async (prepared: unknown) => prepared)
  const formatOversizedUploadError = (items: Array<{ path: string; size: number; kind: string }>) => {
    const sample = items.slice(0, 2).map(item => `${item.path} (${(item.size / (1024 * 1024)).toFixed(1)} MiB)`).join(', ')
    return items.every(i => i.kind === 'text')
      ? `Text files must be 2 MiB or smaller: ${sample}.`
      : `Files must be 25 MiB or smaller: ${sample}.`
  }
  const returned = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch',
    'Check', 'ChevronDown', 'ChevronRight', 'Copy', 'Download', 'FileText', 'FolderOpen', 'FolderUp',
    'ListTree', 'Loader2', 'Maximize2', 'Minimize2', 'MoreVertical', 'RefreshCw', 'Search', 'Upload', 'WrapText', 'X',
    'InlineNotification', 'dragCarriesFiles', 'chunkProjectUploadFiles', 'encodeProjectUploadFile',
    'extractDroppedProjectFiles', 'formatOversizedUploadError', 'prepareProjectUploadFiles', 'validatePreparedProjectUpload',
    'getProjectView', 'listProjectFiles', 'readProjectFile', 'readProjectFileBlob', 'readProjectFileVersion', 'uploadProjectFiles', 'CodeFileIcon',
    'highlightCodeLines', 'ancestorDirs', 'buildCodeTree', 'flattenCodeTree',
    'pickDefaultCodeFile', 'defineProps',
    `${compiled}
    return { wordWrap, files, filesTruncated, filesLimit, projectPath, defaultUploadDir, dropTargetDir, isDirWritable, onDropzoneDragOver, onDropzoneDrop, workspaceScope, showScopeToggle, setWorkspaceScope, fileOwnershipLabel, isReadOnlyEntry, selectedPath, pendingOpenRequest, isLineHighlighted, uploadConflict, uploadNotice, runUploadCandidates, resolveConflictSkip, resolveConflictOverwrite, loadFiles, selectFile, closeActiveFile, fileIsImage, fileBinary, imageUrl, imageActualSize }`,
  )(
    computed, nextTick, onBeforeUnmount, onMounted, ref, watch,
    {}, {}, {}, {}, {}, {}, {}, {},
    {}, {}, {}, {}, {}, {}, {}, {}, {}, {},
    {}, () => true, chunkProjectUploadFiles, async (e: { path: string }) => ({ name: e.path, content: 'hi' }),
    async () => ({ files: [], hasDirectories: false }), formatOversizedUploadError,
    (c: Array<{ file: File; relativePath?: string }>) => ({
      files: c.map(x => ({ path: x.relativePath || x.file.name, file: x.file, size: x.file.size })),
      skippedIgnored: 0,
      skippedIgnoredGroups: [],
      oversized: [],
      totalBytes: c.reduce((s, x) => s + x.file.size, 0),
      batchCount: c.length ? 1 : 0,
      rootFolderName: '',
    }),
    validatePreparedProjectUpload,
    getProjectView, listProjectFiles, readProjectFile, readProjectFileBlob, readProjectFileVersion, uploadProjectFiles, {},
    highlightCodeLines, ancestorDirs, buildCodeTree, flattenCodeTree,
    pickDefaultCodeFile, () => props,
  )
  return { ...returned, props }
}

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
