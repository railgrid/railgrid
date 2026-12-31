import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import { Marked } from 'marked'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

// ── Minimal dependency-free DOM harness for exercising DOM decoration in Node ──
const VOID_TAGS = new Set(['area', 'base', 'br', 'col', 'embed', 'hr', 'img', 'input', 'link', 'meta', 'param', 'source', 'track', 'wbr'])

function decodeEntities(value) {
  return String(value)
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&amp;/g, '&')
}

function escapeText(value) {
  return String(value)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
}

function escapeAttr(value) {
  return escapeText(value).replace(/"/g, '&quot;')
}

function createMiniDOM() {
  class MiniNode {
    constructor(nodeType) {
      this.nodeType = nodeType
      this.parentNode = null
    }
    get parentElement() {
      return this.parentNode instanceof MiniElement ? this.parentNode : null
    }
    replaceWith(...replacements) {
      const parent = this.parentNode
      if (!parent) return
      const idx = parent.childNodes.indexOf(this)
      if (idx < 0) return
      for (const r of replacements) {
        if (r.parentNode) r.parentNode.removeChild(r)
        r.parentNode = parent
      }
      parent.childNodes.splice(idx, 1, ...replacements)
      this.parentNode = null
    }
  }

  class MiniText extends MiniNode {
    constructor(value) {
      super(3)
      this.nodeValue = String(value)
    }
    get textContent() { return this.nodeValue }
    set textContent(v) { this.nodeValue = String(v) }
    toHTML() { return escapeText(this.nodeValue) }
  }

  class MiniElement extends MiniNode {
    constructor(tagName, namespaceURI = 'http://www.w3.org/1999/xhtml') {
      super(1)
      this.namespaceURI = namespaceURI
      this.rawTag = namespaceURI.includes('svg') ? tagName : tagName.toLowerCase()
      this.tagName = namespaceURI.includes('svg') ? tagName : tagName.toUpperCase()
      this.attrs = new Map()
      this.childNodes = []
      this.classList = {
        add: (...names) => {
          const set = this._classSet()
          for (const n of names) if (n) set.add(n)
          this._setClassSet(set)
        },
        remove: (...names) => {
          const set = this._classSet()
          for (const n of names) set.delete(n)
          this._setClassSet(set)
        },
        contains: (name) => this._classSet().has(name),
      }
    }
    _classSet() {
      const raw = this.attrs.get('class') ?? ''
      return new Set(raw.split(/\s+/).filter(Boolean))
    }
    _setClassSet(set) {
      if (set.size === 0) this.attrs.delete('class')
      else this.attrs.set('class', [...set].join(' '))
    }
    get className() {
      return this.attrs.get('class') ?? ''
    }
    set className(v) {
      const value = String(v ?? '').trim()
      if (!value) this.attrs.delete('class')
      else this.attrs.set('class', value)
    }
    get children() {
      return this.childNodes.filter(n => n instanceof MiniElement)
    }
    get firstChild() {
      return this.childNodes[0] ?? null
    }
    get firstElementChild() {
      return this.childNodes.find(n => n instanceof MiniElement) ?? null
    }
    getAttribute(name) {
      const key = this.namespaceURI.includes('svg') ? name : name.toLowerCase()
      return this.attrs.has(key) ? this.attrs.get(key) : null
    }
    setAttribute(name, value) {
      const key = this.namespaceURI.includes('svg') ? name : name.toLowerCase()
      this.attrs.set(key, String(value))
    }
    removeAttribute(name) {
      const key = this.namespaceURI.includes('svg') ? name : name.toLowerCase()
      this.attrs.delete(key)
    }
    hasAttribute(name) {
      const key = this.namespaceURI.includes('svg') ? name : name.toLowerCase()
      return this.attrs.has(key)
    }
    appendChild(child) {
      if (child.parentNode) child.parentNode.removeChild(child)
      child.parentNode = this
      this.childNodes.push(child)
      return child
    }
    removeChild(child) {
      const idx = this.childNodes.indexOf(child)
      if (idx >= 0) {
        this.childNodes.splice(idx, 1)
        child.parentNode = null
      }
      return child
    }
    insertBefore(node, refNode) {
      if (!refNode) return this.appendChild(node)
      if (node.parentNode) node.parentNode.removeChild(node)
      const idx = this.childNodes.indexOf(refNode)
      if (idx < 0) return this.appendChild(node)
      node.parentNode = this
      this.childNodes.splice(idx, 0, node)
      return node
    }
    replaceChild(newChild, oldChild) {
      const idx = this.childNodes.indexOf(oldChild)
      if (idx < 0) return oldChild
      if (newChild.parentNode) newChild.parentNode.removeChild(newChild)
      newChild.parentNode = this
      oldChild.parentNode = null
      this.childNodes[idx] = newChild
      return oldChild
    }
    _matchesSimple(simple) {
      let rest = simple.trim()
      if (!rest) return false
      const tagMatch = /^([a-z][a-z0-9-]*)/i.exec(rest)
      if (tagMatch) {
        if (this.rawTag.toLowerCase() !== tagMatch[1].toLowerCase()) return false
        rest = rest.slice(tagMatch[1].length)
      }
      while (rest.length > 0) {
        const classMatch = /^\.([A-Za-z0-9_-]+)/.exec(rest)
        if (classMatch) {
          if (!this.classList.contains(classMatch[1])) return false
          rest = rest.slice(classMatch[0].length)
          continue
        }
        const attrMatch = /^\[([a-z0-9-]+)(?:="([^"]*)")?\]/i.exec(rest)
        if (attrMatch) {
          const [, attr, expected] = attrMatch
          if (!this.hasAttribute(attr)) return false
          if (expected !== undefined && this.getAttribute(attr) !== expected) return false
          rest = rest.slice(attrMatch[0].length)
          continue
        }
        return false
      }
      return true
    }
    matches(selector) {
      return selector.split(',').map(s => s.trim()).filter(Boolean).some(part => {
        const tokens = part.split(/\s+/).filter(Boolean)
        if (!tokens.length || !this._matchesSimple(tokens[tokens.length - 1])) return false
        let ancestor = this.parentElement
        for (let i = tokens.length - 2; i >= 0; i--) {
          while (ancestor && !ancestor._matchesSimple(tokens[i])) {
            ancestor = ancestor.parentElement
          }
          if (!ancestor) return false
          ancestor = ancestor.parentElement
        }
        return true
      })
    }
    closest(selector) {
      let cur = this
      while (cur) {
        if (cur.matches(selector)) return cur
        cur = cur.parentElement
      }
      return null
    }
    querySelectorAll(selector) {
      const out = []
      const walk = (node) => {
        for (const child of node.childNodes) {
          if (child instanceof MiniElement) {
            if (child.matches(selector)) out.push(child)
            walk(child)
          }
        }
      }
      walk(this)
      return out
    }
    querySelector(selector) {
      return this.querySelectorAll(selector)[0] ?? null
    }
    get textContent() {
      return this.childNodes.map(c => c.textContent).join('')
    }
    set textContent(value) {
      for (const c of this.childNodes) c.parentNode = null
      this.childNodes = []
      if (value !== '' && value !== null && value !== undefined) {
        this.appendChild(new MiniText(value))
      }
    }
    toHTML() {
      const attrsStr = [...this.attrs.entries()]
        .map(([k, v]) => ` ${k}="${escapeAttr(v)}"`)
        .join('')
      if (VOID_TAGS.has(this.rawTag)) return `<${this.rawTag}${attrsStr}>`
      const inner = this.childNodes.map(c => c.toHTML()).join('')
      return `<${this.rawTag}${attrsStr}>${inner}</${this.rawTag}>`
    }
    get innerHTML() {
      return this.childNodes.map(c => c.toHTML()).join('')
    }
    set innerHTML(html) {
      for (const c of this.childNodes) c.parentNode = null
      this.childNodes = []
      parseInto(html, this)
    }
  }

  class MiniAnchorElement extends MiniElement {
    constructor() { super('a') }
  }

  function makeElement(tag, ns) {
    if ((!ns || ns === 'http://www.w3.org/1999/xhtml') && tag.toLowerCase() === 'a') {
      return new MiniAnchorElement()
    }
    return new MiniElement(tag, ns)
  }

  function parseInto(html, root) {
    const stack = [root]
    const tokenRe = /<!--[\s\S]*?-->|<\/([A-Za-z][A-Za-z0-9-]*)\s*>|<([A-Za-z][A-Za-z0-9-]*)((?:\s+[^=>/\s]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s"'=<>`]+))?)*)\s*(\/?)>|([^<]+)/g
    const attrRe = /([^\s=>/]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g
    let match
    while ((match = tokenRe.exec(html)) !== null) {
      const [, closeTag, openTag, rawAttrs, selfClose, text] = match
      if (text !== undefined) {
        stack[stack.length - 1].appendChild(new MiniText(decodeEntities(text)))
        continue
      }
      if (closeTag) {
        const lower = closeTag.toLowerCase()
        for (let i = stack.length - 1; i > 0; i--) {
          if (stack[i].rawTag.toLowerCase() === lower) {
            stack.length = i
            break
          }
        }
        continue
      }
      if (!openTag) continue
      const parent = stack[stack.length - 1]
      const ns = (openTag.toLowerCase() === 'svg' || parent.namespaceURI.includes('svg'))
        ? 'http://www.w3.org/2000/svg'
        : 'http://www.w3.org/1999/xhtml'
      const el = makeElement(openTag, ns)
      if (rawAttrs) {
        let attrMatch
        while ((attrMatch = attrRe.exec(rawAttrs)) !== null) {
          const [, name, dq, sq, bare] = attrMatch
          el.setAttribute(name, decodeEntities(dq ?? sq ?? bare ?? ''))
        }
      }
      parent.appendChild(el)
      if (!selfClose && !VOID_TAGS.has(openTag.toLowerCase())) {
        stack.push(el)
      }
    }
  }

  class MiniDocument {
    constructor() {
      this.body = new MiniElement('body')
    }
    createElement(tag) { return makeElement(tag) }
    createElementNS(ns, tag) { return makeElement(tag, ns) }
    createTextNode(text) { return new MiniText(text) }
  }

  class MiniDOMParser {
    parseFromString(html) {
      const doc = new MiniDocument()
      const bodyMatch = /<body[^>]*>([\s\S]*)<\/body>/i.exec(html)
      parseInto(bodyMatch ? bodyMatch[1] : html, doc.body)
      return doc
    }
  }

  return {
    Element: MiniElement,
    HTMLAnchorElement: MiniAnchorElement,
    DOMParser: MiniDOMParser,
  }
}

async function loadMarkdownModule(hooks = [], { withDOM = false, useRealMarked = false } = {}) {
  const source = await readFile(path.join(here, 'markdown.ts'), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  const dom = withDOM ? createMiniDOM() : null
  const domPurifyMock = {
    addHook(name, fn) {
      hooks.push({ name, fn })
    },
    sanitize(html) {
      if (!dom) return html
      const doc = new dom.DOMParser().parseFromString(`<body>${html}</body>`)
      const runHooks = (node) => {
        for (const child of [...node.childNodes]) {
          if (child instanceof dom.Element) {
            if (child.rawTag === 'script') {
              node.removeChild(child)
              continue
            }
            for (const h of hooks) {
              if (h.name === 'afterSanitizeAttributes') h.fn(child)
            }
            runHooks(child)
          }
        }
      }
      runHooks(doc.body)
      return doc.body.innerHTML
    },
  }
  const modules = {
    dompurify: { __esModule: true, default: domPurifyMock },
    marked: useRealMarked
      ? { Marked }
      : { Marked: class { lexer() { return [] } walkTokens() {} parser() { return '' } } },
    '../portalkit/clipboard': { copyTextToClipboard: async () => true },
    './resourceCitations': {
      renderResourceCitations: html => ({ html, references: [] }),
      stripForgedResourceCitationAttributes: () => {},
    },
    './fileLinks': {
      FILE_LINK_HASH_PREFIX: '#railgrid-file=',
      FILE_LINK_UNRESOLVED_SENTINEL: '#railgrid-file=unresolved',
      buildDisambiguatedDisplayNames: () => new Map(),
      createFileLinkElement: () => {},
      isPlausibleCodespanFileRef: () => false,
      parseFileReference: () => null,
      resolvedFileIdentity: f => f.path,
      stripFileLinks: s => s,
      stripForgedFileLinkAttributes: () => {},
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
  return { exports: mod.exports, dom }
}

async function withGlobals(overrides, fn) {
  const saved = new Map()
  for (const [key, value] of Object.entries(overrides)) {
    saved.set(key, Object.prototype.hasOwnProperty.call(globalThis, key) ? globalThis[key] : Symbol('missing'))
    globalThis[key] = value
  }
  try {
    return await fn()
  } finally {
    for (const [key, prev] of saved.entries()) {
      if (typeof prev === 'symbol') delete globalThis[key]
      else globalThis[key] = prev
    }
  }
}

test('parseInlineFileEntity recognizes source files, line:col ranges, and special filenames', async () => {
  const { exports: { parseInlineFileEntity } } = await loadMarkdownModule()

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
  assert.deepEqual(parseInlineFileEntity('src/Node.js'), {
    dir: 'src/', name: 'Node.js', line: '', kind: 'js',
  })
  assert.deepEqual(parseInlineFileEntity('App.js:42'), {
    dir: '', name: 'App.js', line: ':42', kind: 'js',
  })
  assert.deepEqual(parseInlineFileEntity('App.test.js'), {
    dir: '', name: 'App.test.js', line: '', kind: 'js',
  })
  assert.deepEqual(parseInlineFileEntity('App.spec.js'), {
    dir: '', name: 'App.spec.js', line: '', kind: 'js',
  })
  assert.deepEqual(parseInlineFileEntity('index.js'), {
    dir: '', name: 'index.js', line: '', kind: 'js',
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

test('parseInlineFileEntity rejects code symbols, framework names, routes, dotfiles, URLs, dir injections, and bare .c/.h', async () => {
  const { exports: { parseInlineFileEntity } } = await loadMarkdownModule()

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
    'Node.js',
    'Vue.js',
    'Next.js',
    'Nuxt.js',
    'Chart.js',
    'Three.js',
    'PDF.js',
    'D3.js',
    'TensorFlow.js',
    'node.js',
    'vue.js',
    'next.js',
    'chart.js',
    ' App.vue',
    'App.vue ',
    '',
  ]
  for (const input of rejected) {
    assert.equal(parseInlineFileEntity(input), null, `expected rejection for ${JSON.stringify(input)}`)
  }
})

test('classifyGitHubEntityURL identifies pull requests and issues strictly', async () => {
  const { exports: { classifyGitHubEntityURL } } = await loadMarkdownModule()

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

test('renderAssistantReply decorates DOM entities end to end while preserving safety and textContent', async () => {
  const { exports: { renderAssistantReply, sanitizedMarkdown }, dom } = await loadMarkdownModule([], {
    withDOM: true,
    useRealMarked: true,
  })

  await withGlobals(dom, () => {
    const parse = html => new dom.DOMParser().parseFromString(`<body>${html}</body>`).body

    // 1. Inline code file path + bare framework names left plain
    const fileAndBrands = parse(renderAssistantReply('Check `portal/src/App.vue:199:14` and upgrade `Node.js`, `Vue.js`, `Next.js`, `Chart.js`.').html)
    const fileCode = fileAndBrands.querySelector('code.k-ai-entity--file')
    assert.ok(fileCode, 'file path code span should be decorated')
    assert.equal(fileCode.getAttribute('data-file-kind'), 'vue')
    assert.equal(fileCode.textContent, 'portal/src/App.vue:199:14')
    assert.equal(fileCode.querySelector('.k-ai-entity__dir')?.textContent, 'portal/src/')
    assert.equal(fileCode.querySelector('.k-ai-entity__name')?.textContent, 'App.vue')
    assert.equal(fileCode.querySelector('.k-ai-entity__line')?.textContent, ':199:14')
    assert.equal(fileCode.querySelector('.k-ai-entity__icon svg')?.textContent, '')
    for (const codeEl of fileAndBrands.querySelectorAll('code')) {
      if (['Node.js', 'Vue.js', 'Next.js', 'Chart.js'].includes(codeEl.textContent)) {
        assert.equal(codeEl.classList.contains('k-ai-entity'), false, `${codeEl.textContent} must remain undecorated`)
      }
    }

    // 2. Inline code inside <pre> or multi-word <a> stays untouched
    const fencedAndNested = parse(renderAssistantReply('```\nportal/src/App.vue\n```\n\n[see `portal/src/App.vue` here](https://example.com/doc)').html)
    const preCode = fencedAndNested.querySelector('pre code')
    assert.ok(preCode)
    assert.equal(preCode.classList.contains('k-ai-entity'), false)
    const multiAnchor = fencedAndNested.querySelector('a')
    assert.ok(multiAnchor)
    assert.equal(multiAnchor.classList.contains('k-ai-entity'), false)
    assert.equal(multiAnchor.querySelector('code')?.classList.contains('k-ai-entity'), false)

    // 3. Plain-text file anchor gets k-ai-entity--file-link with href/target/rel kept
    const fileLinkDoc = parse(renderAssistantReply('[portal/src/App.vue](https://github.com/railgrid/railgrid/blob/main/portal/src/App.vue)').html)
    const fileAnchor = fileLinkDoc.querySelector('a.k-ai-entity--file-link')
    assert.ok(fileAnchor)
    assert.equal(fileAnchor.getAttribute('data-file-kind'), 'vue')
    assert.equal(fileAnchor.getAttribute('href'), 'https://github.com/railgrid/railgrid/blob/main/portal/src/App.vue')
    assert.equal(fileAnchor.getAttribute('target'), '_blank')
    assert.equal(fileAnchor.getAttribute('rel'), 'noopener noreferrer')
    assert.equal(fileAnchor.textContent, 'portal/src/App.vue')

    // 4. Whitespace-padded [`code`](href) anchor preserves exact whitespace and inserts icon before <code>
    const wsDoc = parse(sanitizedMarkdown('<a href="https://example.com/app"><code>  portal/src/App.vue  </code></a>'))
    const wsAnchor = wsDoc.querySelector('a.k-ai-entity--file-link')
    assert.ok(wsAnchor)
    assert.equal(wsAnchor.getAttribute('href'), 'https://example.com/app')
    assert.equal(wsAnchor.firstElementChild?.classList.contains('k-ai-entity__icon'), true)
    assert.equal(wsAnchor.textContent, '  portal/src/App.vue  ')

    // 5. Multi-word GitHub PR link glues icon to first token without splitting rest of text
    const multiPrDoc = parse(renderAssistantReply('[PR #1404: Add actions](https://github.com/railgrid/railgrid/pull/1404)').html)
    const multiPr = multiPrDoc.querySelector('a.k-ai-entity--pr')
    assert.ok(multiPr)
    assert.equal(multiPr.textContent, 'PR #1404: Add actions')
    const multiLead = multiPr.querySelector('.k-ai-entity__lead')
    assert.ok(multiLead)
    assert.equal(multiLead.textContent, 'PR')
    assert.ok(multiLead.querySelector('.k-ai-entity__icon svg'))

    // 6. GitHub PR link starting with nested <code> (no whitespace) wraps [icon, <code>] in lead
    const codePrDoc = parse(renderAssistantReply('[`railgrid#1404`](https://github.com/railgrid/railgrid/pull/1404)').html)
    const codePrLead = codePrDoc.querySelector('a.k-ai-entity--pr .k-ai-entity__lead')
    assert.ok(codePrLead)
    assert.equal(codePrLead.querySelector('code')?.textContent, 'railgrid#1404')
    assert.equal(codePrDoc.querySelector('a.k-ai-entity--pr')?.textContent, 'railgrid#1404')

    // 7. GitHub PR link starting with nested element containing whitespace inserts lead before <strong> without splitting it
    const strongPrDoc = parse(renderAssistantReply('[**PR #1404** details](https://github.com/railgrid/railgrid/pull/1404)').html)
    const strongPr = strongPrDoc.querySelector('a.k-ai-entity--pr')
    assert.ok(strongPr)
    assert.equal(strongPr.textContent, 'PR #1404 details')
    assert.equal(strongPr.firstElementChild?.classList.contains('k-ai-entity__lead'), true)
    assert.equal(strongPr.firstElementChild?.textContent, '')
    assert.equal(strongPr.querySelector('strong')?.textContent, 'PR #1404')

    // 8. GitHub issue link gets k-ai-entity--issue and glued lead
    const issueDoc = parse(renderAssistantReply('[#1392](https://github.com/railgrid/railgrid/issues/1392)').html)
    const issueAnchor = issueDoc.querySelector('a.k-ai-entity--issue')
    assert.ok(issueAnchor)
    assert.equal(issueAnchor.textContent, '#1392')
    assert.equal(issueAnchor.querySelector('.k-ai-entity__lead')?.textContent, '#1392')

    // 9. #resource= citation and conversation:// subagent links stay untouched by entity decoration
    const refsDoc = parse(renderAssistantReply(
      'See [portal/src/App.vue](#resource=o_1a2b3c4d5e6f) and [worker](conversation://sub1).',
      undefined,
      new Map([['sub1', 'canon-1']]),
    ).html)
    for (const a of refsDoc.querySelectorAll('a')) {
      assert.equal(a.classList.contains('k-ai-entity'), false, `anchor ${a.getAttribute('href')} must not become an entity`)
    }
    assert.equal(refsDoc.querySelector('a[data-railgrid-subagent="canon-1"]')?.classList.contains('k-ai-subagent-link'), true)

    // 10. Forged model HTML classes and data-file-kind are stripped end to end by afterSanitizeAttributes
    const forgedDoc = parse(sanitizedMarkdown('<code class="k-ai-entity k-ai-entity--file" data-file-kind="vue">overlay.open</code><span class="k-ai-entity__lead">fake</span>'))
    const forgedCode = forgedDoc.querySelector('code')
    const forgedSpan = forgedDoc.querySelector('span')
    assert.equal(forgedCode?.classList.contains('k-ai-entity'), false)
    assert.equal(forgedCode?.classList.contains('k-ai-entity--file'), false)
    assert.equal(forgedCode?.hasAttribute('data-file-kind'), false)
    assert.equal(forgedSpan?.classList.contains('k-ai-entity__lead'), false)

    // 11. In-document #anchor links do not receive target="_blank", while external links do
    const anchorDoc = parse(sanitizedMarkdown('[Jump](#phase-2) and [Docs](https://railgrid.ai)'))
    const anchors = anchorDoc.querySelectorAll('a')
    assert.equal(anchors.length, 2)
    assert.equal(anchors[0].getAttribute('href'), '#phase-2')
    assert.equal(anchors[0].hasAttribute('target'), false)
    assert.equal(anchors[0].hasAttribute('rel'), false)
    assert.equal(anchors[1].getAttribute('href'), 'https://railgrid.ai')
    assert.equal(anchors[1].getAttribute('target'), '_blank')
    assert.equal(anchors[1].getAttribute('rel'), 'noopener noreferrer')
  })
})

test('sanitizedDocumentMarkdown renders rich GFM without chat-only entity decoration or hard line breaks', async () => {
  const { exports: { sanitizedDocumentMarkdown }, dom } = await loadMarkdownModule([], {
    withDOM: true,
    useRealMarked: true,
  })

  await withGlobals(dom, () => {
    const parse = html => new dom.DOMParser().parseFromString(`<body>${html}</body>`).body

    const doc = parse(sanitizedDocumentMarkdown([
      'First line',
      'with `main.go`',
      'still one paragraph.',
      '',
      '> [!NOTE]',
      '> Important context.',
      '',
      '- [x] Done',
      '- [ ] Todo',
      '',
      '| File | Role |',
      '| --- | --- |',
      '| `main.go` | Entry |',
      '',
      '```mermaid',
      'flowchart LR',
      '  A --> B',
      '```',
      '',
      '```diff',
      '+ added',
      '- removed',
      '```',
      '',
      'Inline math: $x^2 + 1$',
    ].join('\n')))

    // breaks: false keeps wrapped paragraph lines joined without <br>
    const firstP = doc.querySelector('p')
    assert.ok(firstP)
    assert.equal(firstP.querySelector('br'), null)
    // Chat-only inline file entity decoration is skipped in document mode
    assert.equal(firstP.querySelector('code')?.classList.contains('k-ai-entity'), false)
    // Rich GFM features are decorated
    assert.ok(doc.querySelector('.k-ai-callout--note'))
    assert.ok(doc.querySelector('ul.k-ai-task-list'))
    assert.ok(doc.querySelector('.k-ai-table-scroll')?.querySelector('table'))
    assert.ok(doc.querySelector('.k-ai-mermaid'))
    assert.ok(doc.querySelector('.k-ai-diff'))
    assert.ok(doc.querySelector('.k-ai-math--inline'))
  })
})

test('agent-ui.css, thread.css, style.css, and markdown.ts enforce prose upgrade, RunDetail nesting, and forgery stripping', async () => {
  const [agentUICss, threadCss, addonStyleCss, markdownSrc] = await Promise.all([
    readFile(path.join(here, 'agent-ui.css'), 'utf8'),
    readFile(path.join(here, 'thread.css'), 'utf8'),
    readFile(path.join(here, '../../../pkg/addons/agents/portal/src/style.css'), 'utf8'),
    readFile(path.join(here, 'markdown.ts'), 'utf8'),
  ])

  assert.match(agentUICss, /--k-ai-conversation-content-width:\s*720px;/)
  assert.match(agentUICss, /\.k-ai-prose code\s*\{[^}]*border:\s*0;/)
  assert.match(agentUICss, /\.k-ai-prose code\s*\{[^}]*color:\s*var\(--color-text-primary/)
  assert.match(agentUICss, /\.k-ai-prose a code\s*\{\s*color:\s*inherit;/)
  assert.match(agentUICss, /\.k-ai-prose pre code\s*\{[^}]*color:\s*inherit;/)
  assert.match(agentUICss, /\.k-ai-prose ul > li:has\(ul, ol, p\)\s*\{\s*margin:\s*14px 0;/)
  assert.match(agentUICss, /\.k-ai-prose ul ul\s*\{[^}]*list-style:\s*circle;/)
  assert.match(agentUICss, /html\.light \.k-ai-conversation-layout\s*\{\s*background:\s*var\(--color-surface-raised,\s*#ffffff\);/)
  assert.match(agentUICss, /\.k-ai-prose a\.k-ai-entity:focus-visible\s*\{[^}]*outline:/)
  assert.match(agentUICss, /\.k-ai-prose :is\(h1, h2, h3, h4, strong\) \.k-ai-entity__name\s*\{\s*font-weight:\s*inherit;/)
  assert.match(agentUICss, /\.k-ai-prose \.k-ai-entity__lead\s*\{[^}]*white-space:\s*nowrap;/)
  assert.match(agentUICss, /\.k-ai-prose a\.k-ai-entity code\s*\{[^}]*background:\s*transparent;/)
  assert.match(threadCss, /\.k-ai-markdown \.k-ai-resource-link\s*\{[^}]*text-decoration-color:/)
  assert.doesNotMatch(addonStyleCss, /\.agents-run-main \.agents-body code\b/)
  assert.match(addonStyleCss, /\.agents-run-main \.agents-body ul ul\s*\{\s*list-style:\s*circle;/)
  assert.match(markdownSrc, /removeAttribute\('data-file-kind'\)/)
  assert.match(markdownSrc, /'k-ai-entity__lead'/)
  assert.match(markdownSrc, /fill:\s*'#14152a'/)
})
