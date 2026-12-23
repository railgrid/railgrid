import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadMarkdownModule(hooks = []) {
  const source = await readFile(path.join(here, 'markdown.ts'), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  const domPurifyMock = {
    addHook(name, fn) {
      hooks.push({ name, fn })
    },
    sanitize(html) {
      return html
    },
  }
  const modules = {
    dompurify: { __esModule: true, default: domPurifyMock },
    marked: { Marked: class { lexer() { return [] } walkTokens() {} parser() { return '' } } },
    './resourceCitations': {
      renderResourceCitations: html => ({ html, references: [] }),
      stripForgedResourceCitationAttributes: () => {},
    },
    '../portalkit/imageGallery': {
      sanitizeGalleryImageURL: () => '',
      stableMarkdownImageID: () => '',
    },
  }
  const require = name => {
    if (!(name in modules)) throw new Error(`unexpected import ${name}`)
    return modules[name]
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, require)
  return mod.exports
}

test('parseInlineFileEntity recognizes source files, line:col ranges, and special filenames', async () => {
  const { parseInlineFileEntity } = await loadMarkdownModule()

  assert.deepEqual(parseInlineFileEntity('portal/src/App.vue'), {
    dir: 'portal/src/', name: 'App.vue', line: '', kind: 'vue',
  })
  assert.deepEqual(parseInlineFileEntity('portal/src/App.vue:196'), {
    dir: 'portal/src/', name: 'App.vue', line: ':196', kind: 'vue',
  })
  assert.deepEqual(parseInlineFileEntity('portal/src/App.vue:199:14'), {
    dir: 'portal/src/', name: 'App.vue', line: ':199:14', kind: 'vue',
  })
  assert.deepEqual(parseInlineFileEntity('portal/src/components/AgentsOverlay.vue:501–510'), {
    dir: 'portal/src/components/', name: 'AgentsOverlay.vue', line: ':501–510', kind: 'vue',
  })
  assert.deepEqual(parseInlineFileEntity('portal/src/router/routes.ts:12-30'), {
    dir: 'portal/src/router/', name: 'routes.ts', line: ':12-30', kind: 'ts',
  })
  assert.deepEqual(parseInlineFileEntity('threadFolders.test.ts#L10-L20'), {
    dir: '', name: 'threadFolders.test.ts', line: '#L10-L20', kind: 'ts',
  })
  assert.deepEqual(parseInlineFileEntity('portal/src/App.test.mjs'), {
    dir: 'portal/src/', name: 'App.test.mjs', line: '', kind: 'js',
  })
  assert.deepEqual(parseInlineFileEntity('style.css'), {
    dir: '', name: 'style.css', line: '', kind: 'css',
  })
  assert.deepEqual(parseInlineFileEntity('pkg/server/main.go'), {
    dir: 'pkg/server/', name: 'main.go', line: '', kind: 'go',
  })
  assert.deepEqual(parseInlineFileEntity('go.mod'), {
    dir: '', name: 'go.mod', line: '', kind: 'go',
  })
  assert.deepEqual(parseInlineFileEntity('pkg/go.sum'), {
    dir: 'pkg/', name: 'go.sum', line: '', kind: 'go',
  })
  assert.deepEqual(parseInlineFileEntity('go.work'), {
    dir: '', name: 'go.work', line: '', kind: 'go',
  })
  assert.deepEqual(parseInlineFileEntity('scripts/sync.py'), {
    dir: 'scripts/', name: 'sync.py', line: '', kind: 'py',
  })
  assert.deepEqual(parseInlineFileEntity('config/app.yaml'), {
    dir: 'config/', name: 'app.yaml', line: '', kind: 'data',
  })
  assert.deepEqual(parseInlineFileEntity('README.md'), {
    dir: '', name: 'README.md', line: '', kind: 'doc',
  })
  assert.deepEqual(parseInlineFileEntity('cmd/app/Makefile'), {
    dir: 'cmd/app/', name: 'Makefile', line: '', kind: 'code',
  })
  assert.deepEqual(parseInlineFileEntity('Dockerfile'), {
    dir: '', name: 'Dockerfile', line: '', kind: 'code',
  })
  assert.deepEqual(parseInlineFileEntity('Dockerfile.dev'), {
    dir: '', name: 'Dockerfile.dev', line: '', kind: 'code',
  })
  assert.deepEqual(parseInlineFileEntity('build/Dockerfile.prod'), {
    dir: 'build/', name: 'Dockerfile.prod', line: '', kind: 'code',
  })
  assert.deepEqual(parseInlineFileEntity('src/parser.c'), {
    dir: 'src/', name: 'parser.c', line: '', kind: 'code',
  })
  assert.deepEqual(parseInlineFileEntity('include/parser.h:42'), {
    dir: 'include/', name: 'parser.h', line: ':42', kind: 'code',
  })
  assert.deepEqual(parseInlineFileEntity('@scope/pkg/index.ts'), {
    dir: '@scope/pkg/', name: 'index.ts', line: '', kind: 'ts',
  })
})

test('parseInlineFileEntity rejects code symbols, routes, dotfiles, URLs, dir injections, and bare .c/.h', async () => {
  const { parseInlineFileEntity } = await loadMarkdownModule()

  const rejected = [
    'overlay.open',
    'tenant.activeWorkspace',
    'script.content',
    'template.code',
    'params.pathMatch',
    'route.path',
    '/organizations',
    '/management/*',
    '/:pathMatch(.*)*',
    'worksuite-image://',
    'renderApp()',
    '<AgentsOverlay>',
    'open.value = false',
    '.env',
    'https://example.com/a.js',
    'rect.h',
    'node.c',
    '../secret.ts',
    'a//b.ts',
    'user@host:src/app.go',
    'a+b/c.ts',
    '$HOME/app.ts',
    'x|y/z.js',
    '@foo.ts',
    'foo#bar/app.ts',
    'foo:bar/app.ts',
    'portal/src/App.vue:1:2:3',
    ' App.vue',
    'App.vue ',
    '',
  ]
  for (const input of rejected) {
    assert.equal(parseInlineFileEntity(input), null, `expected rejection for ${JSON.stringify(input)}`)
  }
})

test('classifyGitHubEntityURL identifies pull requests and issues strictly', async () => {
  const { classifyGitHubEntityURL } = await loadMarkdownModule()

  assert.equal(classifyGitHubEntityURL('https://github.com/railgrid/railgrid/pull/1404'), 'pr')
  assert.equal(classifyGitHubEntityURL('https://github.com/railgrid/railgrid/pull/1404/files#diff-1'), 'pr')
  assert.equal(classifyGitHubEntityURL('https://github.com/railgrid/railgrid/issues/42'), 'issue')
  assert.equal(classifyGitHubEntityURL('https://github.com/railgrid/railgrid/issues/42?tab=comments'), 'issue')

  assert.equal(classifyGitHubEntityURL('https://github.com/railgrid/railgrid/pulls'), null)
  assert.equal(classifyGitHubEntityURL('https://github.com/railgrid/railgrid/commit/abc123'), null)
  assert.equal(classifyGitHubEntityURL('http://github.com/railgrid/railgrid/pull/1404'), null)
  assert.equal(classifyGitHubEntityURL('https://example.com/railgrid/railgrid/pull/1404'), null)
  assert.equal(classifyGitHubEntityURL('#resource=o_1234567890ab'), null)
})

test('agent-ui.css, thread.css, style.css, and markdown.ts enforce prose upgrade, RunDetail nesting, and forgery stripping', async () => {
  const hooks = []
  await loadMarkdownModule(hooks)

  const [agentUICss, threadCss, addonStyleCss, markdownSrc] = await Promise.all([
    readFile(path.join(here, 'agent-ui.css'), 'utf8'),
    readFile(path.join(here, 'thread.css'), 'utf8'),
    readFile(path.join(here, '../../../pkg/addons/agents/portal/src/style.css'), 'utf8'),
    readFile(path.join(here, 'markdown.ts'), 'utf8'),
  ])

  assert.match(agentUICss, /--k-ai-conversation-content-width:\s*720px;/)
  assert.match(agentUICss, /\.k-ai-prose code\s*\{[^}]*border:\s*0;/)
  assert.match(agentUICss, /\.k-ai-prose ul ul\s*\{[^}]*list-style:\s*circle;/)
  assert.match(agentUICss, /html\.light \.k-ai-conversation-layout\s*\{\s*background:\s*var\(--color-surface-raised,\s*#ffffff\);/)
  assert.match(agentUICss, /\.k-ai-prose a\.k-ai-entity:focus-visible\s*\{[^}]*outline:/)
  assert.match(agentUICss, /\.k-ai-prose :is\(h1, h2, h3, h4, strong\) \.k-ai-entity__name\s*\{\s*font-weight:\s*inherit;/)
  assert.match(agentUICss, /\.k-ai-prose \.k-ai-entity__lead\s*\{[^}]*white-space:\s*nowrap;/)
  assert.match(agentUICss, /\.k-ai-prose a\.k-ai-entity code\s*\{[^}]*background:\s*transparent;/)
  assert.match(threadCss, /\.k-ai-markdown \.k-ai-resource-link\s*\{[^}]*text-decoration-color:/)
  assert.match(addonStyleCss, /\.agents-run-main \.agents-body code:not\(\.k-ai-entity--file\)/)
  assert.match(addonStyleCss, /\.agents-run-main \.agents-body ul ul\s*\{\s*list-style:\s*circle;/)
  assert.match(markdownSrc, /removeAttribute\('data-file-kind'\)/)
  assert.match(markdownSrc, /'k-ai-entity__lead'/)
  assert.match(markdownSrc, /fill:\s*'#14152a'/)

  // Verify the registered DOMPurify hook strips forged attributes/classes including k-ai-entity__lead.
  const hook = hooks.find(h => h.name === 'afterSanitizeAttributes')
  assert.ok(hook, 'afterSanitizeAttributes hook must be registered')
  const origElement = globalThis.Element
  const origAnchor = globalThis.HTMLAnchorElement
  class StubElement {
    constructor() {
      this.attrs = new Map([['data-file-kind', 'vue']])
      this.classes = new Set(['k-ai-entity', 'k-ai-entity--file', 'k-ai-entity__lead', 'keep-me'])
      this.classList = { remove: (...names) => { for (const n of names) this.classes.delete(n) } }
    }
    removeAttribute(name) { this.attrs.delete(name) }
    hasAttribute(name) { return this.attrs.has(name) }
    setAttribute(name, value) { this.attrs.set(name, value) }
  }
  globalThis.Element = StubElement
  globalThis.HTMLAnchorElement = class extends StubElement {}
  try {
    const forged = new StubElement()
    hook.fn(forged)
    assert.equal(forged.attrs.has('data-file-kind'), false)
    assert.equal(forged.classes.has('k-ai-entity'), false)
    assert.equal(forged.classes.has('k-ai-entity--file'), false)
    assert.equal(forged.classes.has('k-ai-entity__lead'), false)
    assert.equal(forged.classes.has('keep-me'), true)
  } finally {
    if (origElement === undefined) delete globalThis.Element
    else globalThis.Element = origElement
    if (origAnchor === undefined) delete globalThis.HTMLAnchorElement
    else globalThis.HTMLAnchorElement = origAnchor
  }
})
