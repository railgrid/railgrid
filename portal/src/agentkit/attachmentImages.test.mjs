import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadModules() {
  const transpile = async (relPath, requireMap) => {
    const src = await readFile(path.resolve(here, relPath), 'utf8')
    const { outputText } = ts.transpileModule(src, {
      compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
    })
    const mod = { exports: {} }
    new Function('module', 'exports', 'require', outputText)(mod, mod.exports, (id) => {
      if (!(id in requireMap)) throw new Error(`unexpected import ${id} in ${relPath}`)
      return requireMap[id]
    })
    return mod.exports
  }

  const imageGallery = await transpile('../portalkit/imageGallery.ts', {})
  const markdown = await transpile('./markdown.ts', {
    dompurify: { __esModule: true, default: { addHook: () => {}, sanitize: (html) => html } },
    marked: {
      Marked: class {
        lexer(src) {
          const out = []
          const re = /!\[([^\]]*)\]\(([^)\s]+)\)/g
          let m
          while ((m = re.exec(src)) !== null) {
            out.push({ type: 'image', text: m[1], href: m[2] })
          }
          return out
        }
        walkTokens(tokens, cb) {
          for (const tok of tokens) cb(tok)
        }
        parser(tokens) {
          return tokens.map((tok) => `<img src="${tok.href}" alt="${tok.text}">`).join('')
        }
      },
    },
    '../portalkit/clipboard': { copyTextToClipboard: async () => true },
    './resourceCitations': {
      renderResourceCitations: (html) => ({ html, references: [] }),
      stripForgedResourceCitationAttributes: () => {},
    },
    './fileLinks': {
      FILE_LINK_HASH_PREFIX: '#railgrid-file=',
      FILE_LINK_UNRESOLVED_SENTINEL: '#railgrid-file=unresolved',
      buildDisambiguatedDisplayNames: () => new Map(),
      createFileLinkElement: () => { throw new Error('unused') },
      isPlausibleCodespanFileRef: () => false,
      parseFileReference: () => null,
      resolvedFileIdentity: (f) => f.path,
      stripFileLinks: (s) => s,
      stripForgedFileLinkAttributes: () => {},
    },
    '../portalkit/imageGallery': imageGallery,
  })
  const attachmentImages = await transpile('./attachmentImages.ts', {
    './markdown': markdown,
  })
  return { imageGallery, markdown, attachmentImages }
}

function createFakeDOM() {
  class FakeElement {
    constructor(tagName) {
      this.tagName = tagName.toUpperCase()
      this.className = ''
      this.textContent = ''
      this.alt = ''
      this.title = ''
      this.disabled = false
      this.dataset = {}
      this.attributes = new Map()
      this.children = []
      this.parent = null
      this.listeners = new Map()
      this.ownerDocument = fakeDoc
    }
    get parentElement() { return this.parent }
    get nextElementSibling() {
      if (!this.parent) return null
      const idx = this.parent.children.indexOf(this)
      return idx >= 0 && idx + 1 < this.parent.children.length ? this.parent.children[idx + 1] : null
    }
    setAttribute(name, value) {
      const str = String(value)
      this.attributes.set(name, str)
      if (name === 'class') this.className = str
      if (name === 'alt') this.alt = str
      if (name === 'title') this.title = str
      if (name.startsWith('data-')) {
        const key = name.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase())
        this.dataset[key] = str
      }
    }
    getAttribute(name) {
      if (name === 'class') return this.className || null
      if (name === 'alt') return this.alt || null
      return this.attributes.has(name) ? this.attributes.get(name) : null
    }
    removeAttribute(name) {
      this.attributes.delete(name)
      if (name.startsWith('data-')) {
        const key = name.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase())
        delete this.dataset[key]
      }
    }
    appendChild(child) {
      child.parent = this
      this.children.push(child)
      return child
    }
    after(node) {
      if (!this.parent) return
      const idx = this.parent.children.indexOf(this)
      node.parent = this.parent
      this.parent.children.splice(idx + 1, 0, node)
    }
    replaceWith(node) {
      if (!this.parent) return
      const idx = this.parent.children.indexOf(this)
      if (idx >= 0) {
        node.parent = this.parent
        this.parent.children[idx] = node
        this.parent = null
      }
    }
    remove() {
      if (!this.parent) return
      const idx = this.parent.children.indexOf(this)
      if (idx >= 0) this.parent.children.splice(idx, 1)
      this.parent = null
    }
    closest(selector) {
      let cur = this
      while (cur) {
        if (selector === '.k-ai-markdown-image-frame' && cur.className === 'k-ai-markdown-image-frame') return cur
        cur = cur.parent
      }
      return null
    }
    addEventListener(type, fn) {
      const list = this.listeners.get(type) ?? []
      list.push(fn)
      this.listeners.set(type, list)
    }
    dispatchEvent(type) {
      const ev = { preventDefault() {}, stopPropagation() {} }
      for (const fn of this.listeners.get(type) ?? []) fn(ev)
    }
    querySelectorAll(selector) {
      const out = []
      const walk = (node) => {
        for (const child of node.children) {
          if (selector === 'img[data-railgrid-attachment]' && child.tagName === 'IMG' && child.getAttribute('data-railgrid-attachment') !== null) {
            out.push(child)
          }
          walk(child)
        }
      }
      walk(this)
      return out
    }
  }
  const fakeDoc = {
    createElement: (tag) => new FakeElement(tag),
  }
  return { FakeElement, fakeDoc }
}

test('markdown attachment ID validation and host-local path detection', async () => {
  const { markdown } = await loadModules()

  assert.equal(markdown.isValidAssistantAttachmentID('out-0123456789abcdef01234567'), true)
  assert.equal(markdown.isValidAssistantAttachmentID('att-user123'), false)
  assert.equal(markdown.isValidAssistantAttachmentID('out-../escape'), false)
  assert.equal(markdown.isValidAssistantAttachmentID(''), false)

  assert.equal(markdown.isHostLocalImagePath('/home/tarkin/.railgrid/cat.jpg'), true)
  assert.equal(markdown.isHostLocalImagePath('/Users/alice/Desktop/cat.png'), true)
  assert.equal(markdown.isHostLocalImagePath('/tmp/cat.webp'), true)
  assert.equal(markdown.isHostLocalImagePath('/var/folders/xx/cat.png'), true)
  assert.equal(markdown.isHostLocalImagePath('file:///home/tarkin/cat.jpg'), true)
  assert.equal(markdown.isHostLocalImagePath('C:\\Users\\alice\\cat.png'), true)

  assert.equal(markdown.isHostLocalImagePath('/assets/logo.png'), false)
  assert.equal(markdown.isHostLocalImagePath('https://example.com/cat.png'), false)
  assert.equal(markdown.isHostLocalImagePath('railgrid-attachment://out-abc'), false)
})

test('createAttachmentImageHydrator loads raster blobs, rejects non-raster, retries, and revokes on dispose', async () => {
  const { attachmentImages } = await loadModules()
  const { FakeElement } = createFakeDOM()

  const createdURLs = []
  const revokedURLs = []
  const prevCreate = URL.createObjectURL
  const prevRevoke = URL.revokeObjectURL
  let urlCounter = 0
  URL.createObjectURL = () => {
    const u = `blob:https://console.test/${++urlCounter}`
    createdURLs.push(u)
    return u
  }
  URL.revokeObjectURL = (u) => { revokedURLs.push(u) }

  try {
    const root = new FakeElement('div')
    const imgOk = root.appendChild(new FakeElement('img'))
    imgOk.setAttribute('data-railgrid-attachment', 'out-good1')
    imgOk.setAttribute('data-railgrid-attachment-state', 'pending')
    imgOk.setAttribute('alt', 'Generated cat')

    const imgSvg = root.appendChild(new FakeElement('img'))
    imgSvg.setAttribute('data-railgrid-attachment', 'out-badsvg')
    imgSvg.setAttribute('data-railgrid-attachment-state', 'pending')
    imgSvg.setAttribute('alt', 'Vector')

    let failOnce = true
    const imgRetry = root.appendChild(new FakeElement('img'))
    imgRetry.setAttribute('data-railgrid-attachment', 'out-retry1')
    imgRetry.setAttribute('data-railgrid-attachment-state', 'pending')
    imgRetry.setAttribute('alt', 'Flaky')

    const readyRoots = []
    const hydrator = attachmentImages.createAttachmentImageHydrator({
      onImageReady: (r) => readyRoots.push(r),
    })

    const loader = async (id) => {
      if (id === 'out-good1') return new Blob([new Uint8Array([1, 2])], { type: 'image/jpeg' })
      if (id === 'out-badsvg') return new Blob(['<svg/>'], { type: 'image/svg+xml' })
      if (id === 'out-retry1' && failOnce) {
        failOnce = false
        throw new Error('transient 503')
      }
      return new Blob([new Uint8Array([3, 4])], { type: 'image/png' })
    }

    hydrator.sync(root, loader)
    await new Promise((r) => setTimeout(r, 20))

    assert.equal(imgOk.getAttribute('src'), 'blob:https://console.test/1')
    assert.equal(imgOk.getAttribute('data-railgrid-attachment-state'), 'ready')
    assert.equal(imgOk.dataset.kGalleryFilename, 'Generated cat')
    assert.ok(readyRoots.length >= 1)

    assert.equal(imgSvg.getAttribute('src'), null)
    assert.equal(imgSvg.getAttribute('data-railgrid-attachment-state'), 'error')
    assert.match(imgSvg.nextElementSibling.children[0].textContent, /Unsupported image format/)

    assert.equal(imgRetry.getAttribute('src'), null)
    assert.equal(imgRetry.getAttribute('data-railgrid-attachment-state'), 'error')
    const retryBtn = imgRetry.nextElementSibling.children.find((c) => c.className === 'k-ai-markdown-image-retry')
    assert.ok(retryBtn)
    retryBtn.dispatchEvent('click')
    await new Promise((r) => setTimeout(r, 20))

    assert.equal(imgRetry.getAttribute('src'), 'blob:https://console.test/2')
    assert.equal(imgRetry.getAttribute('data-railgrid-attachment-state'), 'ready')

    hydrator.dispose()
    assert.deepEqual(revokedURLs.sort(), createdURLs.sort())
  } finally {
    URL.createObjectURL = prevCreate
    URL.revokeObjectURL = prevRevoke
  }
})

test('createAttachmentImageHydrator caches natural dimensions and restores src/width/height synchronously after v-html replacement', async () => {
  const { attachmentImages } = await loadModules()
  const { FakeElement } = createFakeDOM()
  const prevCreate = URL.createObjectURL
  const prevRevoke = URL.revokeObjectURL
  URL.createObjectURL = () => 'blob:https://console.test/dims-1'
  URL.revokeObjectURL = () => {}

  try {
    const root = new FakeElement('div')
    const img1 = root.appendChild(new FakeElement('img'))
    img1.setAttribute('data-railgrid-attachment', 'out-dims1')
    img1.setAttribute('data-railgrid-attachment-state', 'pending')
    img1.setAttribute('alt', 'Chart')
    img1.naturalWidth = 0
    img1.naturalHeight = 0

    const hydrator = attachmentImages.createAttachmentImageHydrator()
    const loader = async () => new Blob([new Uint8Array([1, 2])], { type: 'image/png' })
    hydrator.sync(root, loader)
    await new Promise((r) => setTimeout(r, 20))

    assert.equal(img1.getAttribute('src'), 'blob:https://console.test/dims-1')
    assert.equal(img1.getAttribute('data-railgrid-attachment-state'), 'ready')

    // Simulate image finish decoding and firing load
    img1.naturalWidth = 800
    img1.naturalHeight = 450
    img1.dispatchEvent('load')

    // Simulate v-html replacement creating a fresh pending <img>
    const root2 = new FakeElement('div')
    const img2 = root2.appendChild(new FakeElement('img'))
    img2.setAttribute('data-railgrid-attachment', 'out-dims1')
    img2.setAttribute('data-railgrid-attachment-state', 'pending')
    img2.setAttribute('alt', 'Chart')

    hydrator.sync(root2, loader)

    assert.equal(img2.getAttribute('src'), 'blob:https://console.test/dims-1')
    assert.equal(img2.getAttribute('data-railgrid-attachment-state'), 'ready')
    assert.equal(img2.getAttribute('width'), '800')
    assert.equal(img2.getAttribute('height'), '450')

    hydrator.dispose()
  } finally {
    URL.createObjectURL = prevCreate
    URL.revokeObjectURL = prevRevoke
  }
})
