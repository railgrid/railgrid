import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import katex from 'katex'
import { Marked } from 'marked'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)
const VOID_TAGS = new Set(['area', 'base', 'br', 'col', 'embed', 'hr', 'img', 'input', 'link', 'meta', 'param', 'source', 'track', 'wbr'])

function decodeEntities(value) {
  return String(value)
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&#x([0-9a-f]+);/gi, (_, hex) => String.fromCodePoint(parseInt(hex, 16)))
    .replace(/&#([0-9]+);/g, (_, dec) => String.fromCodePoint(parseInt(dec, 10)))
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
      this.isConnected = true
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
      this.listeners = new Map()
      this.dataset = new Proxy({}, {
        get: (_, key) => {
          const attr = 'data-' + String(key).replace(/[A-Z]/g, m => '-' + m.toLowerCase())
          return this.attrs.has(attr) ? this.attrs.get(attr) : undefined
        },
        set: (_, key, value) => {
          const attr = 'data-' + String(key).replace(/[A-Z]/g, m => '-' + m.toLowerCase())
          if (value === undefined || value === null) this.attrs.delete(attr)
          else this.attrs.set(attr, String(value))
          return true
        },
        deleteProperty: (_, key) => {
          const attr = 'data-' + String(key).replace(/[A-Z]/g, m => '-' + m.toLowerCase())
          this.attrs.delete(attr)
          return true
        },
      })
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
    get className() { return this.attrs.get('class') ?? '' }
    set className(v) {
      const value = String(v ?? '').trim()
      if (!value) this.attrs.delete('class')
      else this.attrs.set('class', value)
    }
    get hidden() { return this.attrs.has('hidden') }
    set hidden(v) {
      if (v) this.attrs.set('hidden', '')
      else this.attrs.delete('hidden')
    }
    get children() { return this.childNodes.filter(n => n instanceof MiniElement) }
    get firstChild() { return this.childNodes[0] ?? null }
    get firstElementChild() { return this.childNodes.find(n => n instanceof MiniElement) ?? null }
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
    addEventListener(type, fn) {
      if (!this.listeners.has(type)) this.listeners.set(type, [])
      this.listeners.get(type).push(fn)
    }
    click() {
      for (const fn of this.listeners.get('click') ?? []) fn({ currentTarget: this, target: this })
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
          while (ancestor && !ancestor._matchesSimple(tokens[i])) ancestor = ancestor.parentElement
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
    querySelector(selector) { return this.querySelectorAll(selector)[0] ?? null }
    get textContent() { return this.childNodes.map(c => c.textContent).join('') }
    set textContent(value) {
      for (const c of this.childNodes) c.parentNode = null
      this.childNodes = []
      if (value !== '' && value !== null && value !== undefined) this.appendChild(new MiniText(value))
    }
    toHTML() {
      const attrsStr = [...this.attrs.entries()].map(([k, v]) => ` ${k}="${escapeAttr(v)}"`).join('')
      if (VOID_TAGS.has(this.rawTag)) return `<${this.rawTag}${attrsStr}>`
      return `<${this.rawTag}${attrsStr}>${this.childNodes.map(c => c.toHTML()).join('')}</${this.rawTag}>`
    }
    get innerHTML() { return this.childNodes.map(c => c.toHTML()).join('') }
    set innerHTML(html) {
      for (const c of this.childNodes) c.parentNode = null
      this.childNodes = []
      parseInto(html, this)
    }
  }

  class MiniAnchorElement extends MiniElement { constructor() { super('a') } }

  function makeElement(tag, ns) {
    if ((!ns || ns === 'http://www.w3.org/1999/xhtml') && tag.toLowerCase() === 'a') return new MiniAnchorElement()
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
      // HTML5 forbids nested <a> elements; auto-close any open ancestor <a>.
      if (openTag.toLowerCase() === 'a') {
        for (let i = stack.length - 1; i > 0; i--) {
          if (stack[i].rawTag.toLowerCase() === 'a') {
            stack.length = i
            break
          }
        }
      }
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
      if (!selfClose && !VOID_TAGS.has(openTag.toLowerCase())) stack.push(el)
    }
  }

  class MiniDocument {
    constructor() {
      this.body = new MiniElement('body')
      this.documentElement = new MiniElement('html')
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

  const document = new MiniDocument()
  return {
    Element: MiniElement,
    HTMLAnchorElement: MiniAnchorElement,
    DOMParser: MiniDOMParser,
    document,
  }
}

async function transpileFile(relPath, modules) {
  const source = await readFile(path.join(here, relPath), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  const req = (name) => {
    if (!(name in modules)) throw new Error(`unexpected import ${name} in ${relPath}`)
    return modules[name]
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, req)
  return mod.exports
}

async function loadPipeline() {
  const dom = createMiniDOM()
  const hooks = []
  const copied = []
  const domPurifyMock = {
    addHook(name, fn) { hooks.push({ name, fn }) },
    sanitize(html) {
      const doc = new dom.DOMParser().parseFromString(`<body>${html}</body>`)
      const runHooks = (node) => {
        for (const child of [...node.childNodes]) {
          if (child instanceof dom.Element) {
            if (child.rawTag === 'script') {
              node.removeChild(child)
              continue
            }
            for (const h of hooks) if (h.name === 'afterSanitizeAttributes') h.fn(child)
            runHooks(child)
          }
        }
      }
      runHooks(doc.body)
      return doc.body.innerHTML
    },
  }
  const markdown = await transpileFile('markdown.ts', {
    dompurify: { __esModule: true, default: domPurifyMock },
    marked: { Marked },
    '../portalkit/clipboard': { copyTextToClipboard: async (t) => { copied.push(t); return true } },
    './resourceCitations': { renderResourceCitations: html => ({ html, references: [] }), stripForgedResourceCitationAttributes: () => {} },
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
    '../portalkit/imageGallery': { sanitizeGalleryImageURL: () => '', stableMarkdownImageID: () => '' },
  })
  const runtime = await transpileFile('markdownRuntime.ts', {})
  const rich = await transpileFile('richMarkdown.ts', {
    '../portalkit/clipboard': { copyTextToClipboard: async (t) => { copied.push(t); return true } },
    './markdownRuntime': runtime,
  })
  return { markdown, runtime, rich, dom, copied }
}

async function withGlobals(overrides, fn) {
  const saved = new Map()
  for (const [k, v] of Object.entries(overrides)) {
    saved.set(k, Object.prototype.hasOwnProperty.call(globalThis, k) ? globalThis[k] : Symbol('missing'))
    globalThis[k] = v
  }
  try { return await fn() } finally {
    for (const [k, prev] of saved.entries()) {
      if (typeof prev === 'symbol') delete globalThis[k]
      else globalThis[k] = prev
    }
  }
}

test('GFM pipe tables preserve alignments, drop invalid align, keep links and dollar amounts', async () => {
  const { markdown, dom } = await loadPipeline()
  await withGlobals(dom, () => {
    const md = [
      '| Rank | Account | Total | Weighted | Center |',
      '| ---: | --- | ---: | ---: | :---: |',
      '| 1 | [Northstar](https://example.com) | \\$420,000 | \\$336,000 | Q4 |',
      '| 2 | Helios | $285,000 | $171,000 | Q1 |',
    ].join('\n')
    const root = new dom.DOMParser().parseFromString(`<body>${markdown.renderAssistantReply(md).html}</body>`).body
    const scrollWrap = root.querySelector('.k-ai-table-scroll')
    assert.ok(scrollWrap?.querySelector('table'))
    const headers = root.querySelectorAll('th')
    assert.equal(headers[0].getAttribute('align'), 'right')
    assert.equal(headers[2].getAttribute('align'), 'right')
    assert.equal(headers[4].getAttribute('align'), 'center')
    const cells = root.querySelectorAll('td')
    assert.equal(cells[2].textContent, '$420,000')
    assert.equal(cells[3].textContent, '$336,000')
    assert.equal(cells[7].textContent, '$285,000')
    assert.equal(cells[8].textContent, '$171,000')
    assert.equal(root.querySelectorAll('.k-ai-math').length, 0)
    assert.equal(cells[1].querySelector('a')?.getAttribute('href'), 'https://example.com')

    const forgedAlign = new dom.DOMParser().parseFromString(`<body>${markdown.sanitizedMarkdown('<table><tr><th align="justify">Bad</th></tr></table>')}</body>`).body
    assert.equal(forgedAlign.querySelector('th')?.hasAttribute('align'), false)
  })
})

test('diff code blocks classify lines, count stats, preserve exact textContent, and attach header', async () => {
  const { markdown, dom, copied } = await loadPipeline()
  await withGlobals(dom, async () => {
    const rawDiff = [
      'diff --git a/a.ts b/a.ts',
      '--- a/a.ts',
      '+++ b/a.ts',
      '@@ -1,3 +1,3 @@',
      ' keep',
      '-old',
      '+new',
    ].join('\n')
    const root = new dom.DOMParser().parseFromString(`<body>${markdown.renderAssistantReply('```diff\n' + rawDiff + '\n```').html}</body>`).body
    const pre = root.querySelector('pre.k-ai-diff')
    assert.ok(pre)
    assert.equal(pre.getAttribute('data-code-lang'), 'diff')
    assert.equal(pre.getAttribute('data-diff-add'), '1')
    assert.equal(pre.getAttribute('data-diff-del'), '1')
    assert.equal(pre.querySelectorAll('.k-ai-diff-line--meta').length, 3)
    assert.equal(pre.querySelectorAll('.k-ai-diff-line--hunk').length, 1)
    assert.equal(pre.querySelectorAll('.k-ai-diff-line--ctx').length, 1)
    assert.equal(pre.querySelectorAll('.k-ai-diff-line--del').length, 1)
    assert.equal(pre.querySelectorAll('.k-ai-diff-line--add').length, 1)
    const code = pre.querySelector('code')
    assert.equal(code.textContent, rawDiff + '\n')

    markdown.attachCodeCopy(root, 'pre')
    const header = root.querySelector('.k-ai-code-header')
    assert.ok(header)
    assert.equal(header.querySelector('.k-ai-code-lang')?.textContent, 'diff')
    assert.equal(header.querySelector('.k-ai-code-stats__add')?.textContent, '+1')
    assert.equal(header.querySelector('.k-ai-code-stats__del')?.textContent, '-1')
    header.querySelector('button.agents-code-copy')?.click()
    await Promise.resolve()
    assert.equal(copied[0], rawDiff + '\n')
  })
})

test('callout alerts render all 5 GitHub types, ignore normal blockquotes, and strip forgery', async () => {
  const { markdown, dom } = await loadPipeline()
  await withGlobals(dom, () => {
    const types = ['NOTE', 'TIP', 'IMPORTANT', 'WARNING', 'CAUTION']
    const md = [
      ...types.map(t => `> [!${t.toLowerCase()}]\n> Body for **${t}**.`),
      '> Just a regular quote.',
    ].join('\n\n')
    const root = new dom.DOMParser().parseFromString(`<body>${markdown.renderAssistantReply(md).html}</body>`).body
    const callouts = root.querySelectorAll('.k-ai-callout')
    assert.equal(callouts.length, 5)
    for (let i = 0; i < types.length; i++) {
      assert.equal(callouts[i].getAttribute('data-callout'), types[i].toLowerCase())
      assert.equal(callouts[i].querySelector('strong')?.textContent, types[i])
    }
    assert.equal(root.querySelectorAll('blockquote').length, 1)

    const forged = new dom.DOMParser().parseFromString(`<body>${markdown.sanitizedMarkdown('<div class="k-ai-callout k-ai-callout--tip" data-callout="tip">fake</div>')}</body>`).body
    assert.equal(forged.querySelector('.k-ai-callout'), null)
    assert.equal(forged.querySelector('div')?.hasAttribute('data-callout'), false)
  })
})

test('currency-safe math tokenization, nested fences, and KaTeX trust:false safety', async () => {
  const { markdown, dom } = await loadPipeline()
  await withGlobals(dom, () => {
    const md = [
      'Currency: $5 and $10, $5-$10, ($500, $1,000), literal \\$120,000.',
      '',
      'Inline math: $P(\\text{Close}_i) \\in [0, 1]$ and $\\gamma = 0.85$.',
      '',
      '$$',
      '\\sum_{i=1}^{n} x_i',
      '$$',
      '',
      '````markdown',
      '```diff',
      '- old',
      '+ new',
      '```',
      'Literal math: $a + b = c$',
      '````',
      '',
      '[forged](#railgrid-math=fake-0)',
      '<span data-railgrid-math="fake-0">forged</span>',
      '<div data-railgrid-math="fake-0">forged</div>',
      '<span class="k-ai-math" data-math-tex="1+1" data-math-display="1">fake</span>',
    ].join('\n')
    const root = new dom.DOMParser().parseFromString(`<body>${markdown.renderAssistantReply(md).html}</body>`).body
    const maths = root.querySelectorAll('.k-ai-math')
    assert.equal(maths.length, 3)
    assert.equal(maths[0].getAttribute('data-math-display'), '0')
    assert.equal(maths[1].getAttribute('data-math-display'), '0')
    assert.equal(maths[2].getAttribute('data-math-display'), '1')
    assert.ok(root.querySelector('p')?.textContent.includes('$5 and $10'))
    assert.ok(root.querySelector('p')?.textContent.includes('$5-$10'))
    assert.ok(root.querySelector('p')?.textContent.includes('$120,000'))
    assert.equal(root.querySelectorAll('[data-railgrid-math]').length, 0)
    assert.equal(root.querySelectorAll('a').length, 1)
    assert.equal(root.querySelector('a')?.getAttribute('href'), '#railgrid-math=fake-0')

    const nestedCode = root.querySelector('pre code.language-markdown')
    assert.ok(nestedCode)
    assert.ok(nestedCode.textContent.includes('```diff'))
    assert.ok(nestedCode.textContent.includes('$a + b = c$'))
  })

  // Verify real KaTeX rejects javascript: href when trust: false
  const unsafeOut = katex.renderToString('\\href{javascript:alert(1)}{click}', {
    displayMode: false,
    throwOnError: false,
    strict: 'ignore',
    trust: false,
  })
  assert.doesNotMatch(unsafeOut, /<a\b|href=/i)
  assert.match(unsafeOut, /#cc0000/)
})

test('mermaid blocks decorate, skip attachCodeCopy, hydrate, toggle, cache by theme, and recover from errors', async () => {
  const { markdown, runtime, rich, dom } = await loadPipeline()
  rich.clearRichMarkdownCachesForTest()
  let mermaidCalls = 0
  let shouldFail = false
  runtime.registerMarkdownRuntime({
    async renderMath(tex) { return `<span class="katex">${tex}</span>` },
    async renderMermaid(def, { theme }) {
      mermaidCalls++
      if (shouldFail) throw new Error('syntax error')
      return `<svg data-theme="${theme}">${def}</svg>`
    },
  })

  await withGlobals(dom, async () => {
    const md = [
      '```mermaid',
      'flowchart LR',
      '  A --> B',
      '```',
      '',
      '```mermaid',
      'xychart-beta',
      '  bar [1, 2, 3]',
      '```',
    ].join('\n')
    const root = new dom.DOMParser().parseFromString(`<body>${markdown.renderAssistantReply(md).html}</body>`).body
    const cards = root.querySelectorAll('.k-ai-mermaid')
    assert.equal(cards.length, 2)
    assert.equal(cards[0].getAttribute('data-mermaid-label'), 'Flowchart')
    assert.equal(cards[1].getAttribute('data-mermaid-label'), 'XY Chart')

    // attachCodeCopy must skip mermaid source <pre>
    markdown.attachCodeCopy(root, 'pre')
    assert.equal(root.querySelectorAll('.agents-code-frame').length, 0)

    const hydrator = rich.createRichMarkdownHydrator()
    hydrator.sync(root, { theme: 'dark' })
    await new Promise(r => setTimeout(r, 180))
    assert.equal(mermaidCalls, 2)
    assert.equal(cards[0].dataset.mermaidState, 'rendered')
    assert.equal(cards[0].querySelector('.k-ai-mermaid__stage')?.hidden, false)
    assert.equal(cards[0].querySelector('pre.k-ai-mermaid__source')?.hidden, true)

    // Toggle Source <-> Diagram
    const toggle = cards[0].querySelector('.k-ai-mermaid__toggle')
    toggle.click()
    assert.equal(cards[0].dataset.mermaidView, 'source')
    assert.equal(cards[0].querySelector('.k-ai-mermaid__stage')?.hidden, true)
    assert.equal(cards[0].querySelector('pre.k-ai-mermaid__source')?.hidden, false)
    toggle.click()
    assert.equal(cards[0].dataset.mermaidView, 'diagram')

    // Cache hit for same theme
    hydrator.sync(root, { theme: 'dark' })
    assert.equal(mermaidCalls, 2)

    // Theme change triggers re-render for new theme
    hydrator.sync(root, { theme: 'light' })
    await new Promise(r => setTimeout(r, 180))
    assert.equal(mermaidCalls, 4)
    assert.equal(cards[0].dataset.mermaidRenderedTheme, 'light')

    // Error leaves source visible and is NOT cached
    shouldFail = true
    const errRoot = new dom.DOMParser().parseFromString(`<body>${markdown.renderAssistantReply('```mermaid\nsequenceDiagram\n  A->>B: hi\n```').html}</body>`).body
    hydrator.sync(errRoot, { theme: 'dark' })
    await new Promise(r => setTimeout(r, 180))
    const errCard = errRoot.querySelector('.k-ai-mermaid')
    assert.equal(errCard.dataset.mermaidState, 'error')
    assert.equal(errCard.querySelector('.k-ai-mermaid__status')?.textContent, 'Source view')
    assert.equal(errCard.querySelector('pre.k-ai-mermaid__source')?.hidden, false)

    shouldFail = false
    hydrator.sync(errRoot, { theme: 'dark' })
    await new Promise(r => setTimeout(r, 180))
    assert.equal(errCard.dataset.mermaidState, 'rendered')
    hydrator.dispose()
    runtime.registerMarkdownRuntime(null)
  })
})

test('task checklists decorate nested items and enforce disabled state', async () => {
  const { markdown, dom } = await loadPipeline()
  await withGlobals(dom, () => {
    const md = [
      '- [x] Done task',
      '- [ ] Open task',
      '  - [x] Nested done',
    ].join('\n')
    const root = new dom.DOMParser().parseFromString(`<body>${markdown.renderAssistantReply(md).html}</body>`).body
    const lists = root.querySelectorAll('ul.k-ai-task-list')
    assert.equal(lists.length, 2)
    const boxes = root.querySelectorAll('input.k-ai-task-checkbox')
    assert.equal(boxes.length, 3)
    for (const box of boxes) {
      assert.equal(box.hasAttribute('disabled'), true)
      assert.equal(box.getAttribute('tabindex'), '-1')
    }
    assert.equal(root.querySelectorAll('li.k-ai-task-item.is-checked').length, 2)
  })
})

test('agent-ui.css, thread.css, and textSelection.ts enforce table alignment and header exclusions', async () => {
  const [agentUICss, threadCss, addonStyleCss, selectionSrc] = await Promise.all([
    readFile(path.join(here, 'agent-ui.css'), 'utf8'),
    readFile(path.join(here, 'thread.css'), 'utf8'),
    readFile(path.join(here, '../../../pkg/addons/agents/portal/src/style.css'), 'utf8'),
    readFile(path.join(here, 'textSelection.ts'), 'utf8'),
  ])
  assert.match(agentUICss, /\.k-ai-prose th\[align="right"\],\s*\.k-ai-prose td\[align="right"\]\s*\{[^}]*text-align:\s*right;/)
  assert.match(agentUICss, /font-variant-numeric:\s*tabular-nums;/)
  assert.match(agentUICss, /\.k-ai-prose td,\s*\.k-ai-prose th\s*\{[^}]*border:\s*0;/)
  assert.doesNotMatch(threadCss, /\.k-ai-markdown table\s*\{/)
  assert.match(addonStyleCss, /\.agents-run-main \.agents-body ul\.k-ai-task-list\s*\{\s*list-style:\s*none;\s*\}/)
  assert.match(addonStyleCss, /\.k-ai-code-header \.agents-code-copy\s*\{[^}]*position:\s*static;/)
  assert.doesNotMatch(threadCss, /\.k-ai-markdown pre\s*\{/)
  assert.doesNotMatch(threadCss, /\.k-ai-markdown \.agents-code-copy\s*\{/)
  assert.match(selectionSrc, /\.k-ai-code-header/)
  assert.match(selectionSrc, /\.k-ai-mermaid__header/)
})

test('review regressions: unique cached SVG IDs, in-flight deduplication, detached cards, child-bearing code spans, hunk-aware diff, mixed lists', async () => {
  const { markdown, runtime, rich, dom } = await loadPipeline()
  rich.clearRichMarkdownCachesForTest()

  // 1. Duplicate Mermaid diagrams from cache get distinct SVG IDs and rewritten url(#...) refs.
  let mmdCalls = 0
  let resolveMmd
  runtime.registerMarkdownRuntime({
    async renderMath(tex) {
      await new Promise(r => setTimeout(r, 20))
      return `<span class="katex">${tex}</span>`
    },
    renderMermaid(_def, { id }) {
      mmdCalls++
      const prefix = `rg-mmd-${id}`
      return new Promise((resolve) => {
        resolveMmd = () => resolve(`<svg id="${prefix}"><defs><marker id="${prefix}_arrow"></marker></defs><path marker-end="url(#${prefix}_arrow)"/></svg>`)
      })
    },
  })

  await withGlobals(dom, async () => {
    const dupMd = '```mermaid\nflowchart LR\n  A --> B\n```\n\n```mermaid\nflowchart LR\n  A --> B\n```'
    const dupRoot = new dom.DOMParser().parseFromString(`<body>${markdown.renderAssistantReply(dupMd).html}</body>`).body
    const dupCards = dupRoot.querySelectorAll('.k-ai-mermaid')
    assert.equal(dupCards.length, 2)

    const hydrator = rich.createRichMarkdownHydrator()
    // Detach first card mid-flight after debounce starts; second card still benefits from cached render.
    hydrator.sync(dupRoot, { theme: 'dark' })
    await new Promise(r => setTimeout(r, 150))
    dupCards[0].isConnected = false
    assert.equal(mmdCalls, 1)
    resolveMmd()
    await new Promise(r => setTimeout(r, 20))
    // Re-sync with a fresh connected root containing two copies of the same diagram.
    const dupRoot2 = new dom.DOMParser().parseFromString(`<body>${markdown.renderAssistantReply(dupMd).html}</body>`).body
    hydrator.sync(dupRoot2, { theme: 'dark' })
    assert.equal(mmdCalls, 1, 'cached render populated even though first card detached')
    const svgs = dupRoot2.querySelectorAll('.k-ai-mermaid__stage svg')
    assert.equal(svgs.length, 2)
    const id1 = svgs[0].getAttribute('id')
    const id2 = svgs[1].getAttribute('id')
    assert.ok(id1 && id2 && id1 !== id2, `expected distinct SVG IDs, got ${id1} and ${id2}`)
    assert.equal(svgs[0].querySelector('marker')?.getAttribute('id'), `${id1}_arrow`)
    assert.equal(svgs[0].querySelector('path')?.getAttribute('marker-end'), `url(#${id1}_arrow)`)
    assert.equal(svgs[1].querySelector('marker')?.getAttribute('id'), `${id2}_arrow`)
    assert.equal(svgs[1].querySelector('path')?.getAttribute('marker-end'), `url(#${id2}_arrow)`)
    hydrator.dispose()
  })

  // 2. Concurrent sync() calls for the same uncached math formula deduplicate to one renderMath call.
  rich.clearRichMarkdownCachesForTest()
  let mathCalls = 0
  runtime.registerMarkdownRuntime({
    async renderMath(tex) {
      mathCalls++
      await new Promise(r => setTimeout(r, 30))
      return `<span class="katex">${tex}</span>`
    },
    async renderMermaid() { return '<svg></svg>' },
  })
  await withGlobals(dom, async () => {
    const html = markdown.renderAssistantReply('Inline $x+1$ and again $x+1$.').html
    const r1 = new dom.DOMParser().parseFromString(`<body>${html}</body>`).body
    const r2 = new dom.DOMParser().parseFromString(`<body>${html}</body>`).body
    const h = rich.createRichMarkdownHydrator()
    h.sync(r1)
    h.sync(r2)
    await new Promise(r => setTimeout(r, 60))
    assert.equal(mathCalls, 1)
    assert.equal(r1.querySelectorAll('.k-ai-math.is-rendered').length, 2)
    assert.equal(r2.querySelectorAll('.k-ai-math.is-rendered').length, 2)
    h.dispose()
  })
  runtime.registerMarkdownRuntime(null)

  // 3. Code spans with child elements are not wiped by decorateInlineEntitiesInDoc.
  await withGlobals(dom, () => {
    const codeRoot = new dom.DOMParser().parseFromString(`<body>${markdown.sanitizedMarkdown('<code><strong>app.ts</strong></code>')}</body>`).body
    const codeEl = codeRoot.querySelector('code')
    assert.equal(codeEl?.classList.contains('k-ai-entity'), false)
    assert.equal(codeEl?.querySelector('strong')?.textContent, 'app.ts')
  })

  // 4. Diff deletion of "-- foo" inside a hunk counts as deletion, while header "--- a/file" stays meta.
  await withGlobals(dom, () => {
    const diffMd = [
      '```diff',
      '--- a/notes.md',
      '+++ b/notes.md',
      '@@ -1,2 +1,2 @@',
      '--- old horizontal rule',
      '+++ new rule',
      '```',
    ].join('\n')
    const diffRoot = new dom.DOMParser().parseFromString(`<body>${markdown.renderAssistantReply(diffMd).html}</body>`).body
    const pre = diffRoot.querySelector('pre.k-ai-diff')
    assert.equal(pre?.querySelectorAll('.k-ai-diff-line--meta').length, 2)
    assert.equal(pre?.querySelectorAll('.k-ai-diff-line--del').length, 1)
    assert.equal(pre?.querySelectorAll('.k-ai-diff-line--add').length, 1)
    assert.equal(pre?.getAttribute('data-diff-del'), '1')
    assert.equal(pre?.getAttribute('data-diff-add'), '1')
  })

  // 5. Mixed bullet/task list does not strip bullets from parent ul, while pure task list does.
  await withGlobals(dom, () => {
    const mixedRoot = new dom.DOMParser().parseFromString(
      `<body>${markdown.renderAssistantReply('- Plain item\n- [x] Task item').html}</body>`,
    ).body
    const mixedUl = mixedRoot.querySelector('ul')
    assert.equal(mixedUl?.classList.contains('k-ai-task-list'), false)
    assert.equal(mixedRoot.querySelectorAll('li.k-ai-task-item').length, 1)

    const pureRoot = new dom.DOMParser().parseFromString(
      `<body>${markdown.renderAssistantReply('- [x] One\n- [ ] Two').html}</body>`,
    ).body
    assert.equal(pureRoot.querySelector('ul')?.classList.contains('k-ai-task-list'), true)
  })
})

test('inline math rejects shell variables and preserves links containing math', async () => {
  const { markdown, dom } = await loadPipeline()
  await withGlobals(dom, () => {
    const parse = (src) => new dom.DOMParser().parseFromString(`<body>${markdown.renderAssistantReply(src).html}</body>`).body

    // 1. Shell variables and $-joined prose stay literal text.
    const shellSamples = [
      'set PATH=$HOME:$PATH now',
      '$VAR/$VAR',
      '$A:$B',
      '${HOME}:${PATH}',
      'Outer$Inner$Leaf',
      'echo "$A" "$B"',
      '^foo$/^bar$',
      'Costs $5, regex `^foo$`',
    ]
    for (const sample of shellSamples) {
      const root = parse(sample)
      assert.equal(root.querySelectorAll('.k-ai-math').length, 0, `expected no math for ${JSON.stringify(sample)}`)
      assert.ok(root.textContent.includes(sample.replace(/`/g, '')), `expected literal text preserved for ${JSON.stringify(sample)}`)
    }

    // 2. Shell variables alongside real inline math keep variables literal and render the equation.
    const mixedRoot = parse('Set PATH=$HOME:$PATH where $x = 1$.')
    const mixedMath = mixedRoot.querySelectorAll('.k-ai-math--inline')
    assert.equal(mixedMath.length, 1)
    assert.equal(mixedMath[0].getAttribute('data-math-tex'), 'x = 1')
    assert.ok(mixedRoot.textContent.includes('PATH=$HOME:$PATH'))

    // 3. Adjacent inline math ratio $a$/$b$ still renders two equations.
    const ratioRoot = parse('Ratio $a$/$b$ holds.')
    const ratioMath = ratioRoot.querySelectorAll('.k-ai-math--inline')
    assert.equal(ratioMath.length, 2)
    assert.equal(ratioMath[0].getAttribute('data-math-tex'), 'a')
    assert.equal(ratioMath[1].getAttribute('data-math-tex'), 'b')
    assert.equal(ratioRoot.textContent.trim(), 'Ratio a/b holds.')

    // 4. Math inside Markdown link labels stays inside a single unbroken <a> without nested <a> or <div>.
    const linkCases = [
      { md: '[link $x$](https://e.com)', text: 'link x', texs: ['x'] },
      { md: '[see $x$ and $y$ here](https://e.com)', text: 'see x and y here', texs: ['x', 'y'] },
      { md: '[see $$x^2$$](https://e.com)', text: 'see x^2', texs: ['x^2'] },
    ]
    for (const tc of linkCases) {
      const root = parse(tc.md)
      const anchors = root.querySelectorAll('a')
      assert.equal(anchors.length, 1, `expected single <a> for ${tc.md}`)
      const a = anchors[0]
      assert.equal(a.getAttribute('href'), 'https://e.com')
      assert.equal(a.getAttribute('target'), '_blank')
      assert.equal(a.getAttribute('rel'), 'noopener noreferrer')
      assert.equal(a.textContent, tc.text)
      assert.equal(a.querySelectorAll('a').length, 0)
      assert.equal(a.querySelectorAll('div').length, 0)
      const innerMath = a.querySelectorAll('.k-ai-math--inline')
      assert.deepEqual(innerMath.map(el => el.getAttribute('data-math-tex')), tc.texs)
      assert.equal(root.querySelectorAll('.k-ai-math--block').length, 0)
      assert.equal(root.querySelectorAll('[data-railgrid-math]').length, 0)
    }
  })
})
