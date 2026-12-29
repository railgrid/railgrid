import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.dirname(new URL(import.meta.url).pathname)

async function transpileDataURL(filePath, replacements = {}) {
  let source = await readFile(filePath, 'utf8')
  for (const [from, to] of Object.entries(replacements)) {
    source = source.replaceAll(from, to)
  }
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2020 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

async function loadGalleryModules() {
  const imageGalleryURL = await transpileDataURL(path.join(here, '../portalkit/imageGallery.ts'))
  const resourceCitationsURL = await transpileDataURL(path.join(here, 'resourceCitations.ts'), {
    "'../addons/addonLinks'": "'data:text/javascript,export const addonTargetHref=()=>\"\"'",
    "'../portalkit/navigation'": "'data:text/javascript,export const AGENT_THREAD_ORIGIN_QUERY=\"\";export const agentThreadReturnPath=()=>\"\"'",
  })
  const fileLinksStubURL = `data:text/javascript;base64,${Buffer.from(
    'export const FILE_LINK_HASH_PREFIX="#railgrid-file=";export const FILE_LINK_UNRESOLVED_SENTINEL="#railgrid-file=unresolved";export const buildDisambiguatedDisplayNames=()=>new Map();export const createFileLinkElement=()=>{};export const isPlausibleCodespanFileRef=()=>false;export const parseFileReference=()=>null;export const resolvedFileIdentity=f=>f.path;export const stripFileLinks=s=>s;export const stripForgedFileLinkAttributes=()=>{};',
  ).toString('base64')}`
  const markdownURL = await transpileDataURL(path.join(here, 'markdown.ts'), {
    "'dompurify'": "'data:text/javascript,export default {addHook(){},sanitize(h){return h}}'",
    "'marked'": "'data:text/javascript,export class Marked { constructor(){} lexer(){return []} walkTokens(){} parser(){return \"\"} }'",
    "'./resourceCitations'": `'${resourceCitationsURL}'`,
    "'./fileLinks'": `'${fileLinksStubURL}'`,
    "'../portalkit/clipboard'": "'data:text/javascript,export async function copyTextToClipboard(){return true}'",
    "'../portalkit/imageGallery'": `'${imageGalleryURL}'`,
  })
  const transcriptGalleryURL = await transpileDataURL(path.join(here, 'transcriptGallery.ts'), {
    "'../portalkit/imageGallery'": `'${imageGalleryURL}'`,
    "'./markdown'": `'${markdownURL}'`,
  })
  const [imageGallery, markdown, transcriptGallery] = await Promise.all([
    import(imageGalleryURL),
    import(markdownURL),
    import(transcriptGalleryURL),
  ])
  return { imageGallery, markdown, transcriptGallery }
}

function createFakeDOM() {
  class FakeElement {
    constructor(tagName) {
      this.tagName = tagName.toUpperCase()
      this.children = []
      this.parent = null
      this.attributes = new Map()
      this.dataset = {}
      this.listeners = new Map()
      this.className = ''
      this.title = ''
      this.type = ''
      this.alt = ''
      this.disabled = false
      this.complete = false
      this.naturalWidth = 0
      this.currentSrc = ''
      this.id = ''
    }
    setAttribute(name, value) {
      const str = String(value)
      this.attributes.set(name, str)
      if (name === 'class') this.className = str
      if (name === 'id') this.id = str
      if (name === 'alt') this.alt = str
      if (name === 'title') this.title = str
      if (name.startsWith('data-')) {
        const camel = name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase())
        this.dataset[camel] = str
      }
    }
    getAttribute(name) {
      if (name === 'id' && this.id) return this.id
      if (name === 'class' && this.className) return this.className
      return this.attributes.has(name) ? this.attributes.get(name) : null
    }
    appendChild(child) {
      if (child.parent) {
        child.parent.children = child.parent.children.filter((c) => c !== child)
      }
      child.parent = this
      this.children.push(child)
      return child
    }
    replaceWith(next) {
      if (!this.parent) return
      const idx = this.parent.children.indexOf(this)
      if (idx >= 0) {
        next.parent = this.parent
        this.parent.children[idx] = next
        this.parent = null
      }
    }
    addEventListener(type, fn) {
      const list = this.listeners.get(type) ?? []
      list.push(fn)
      this.listeners.set(type, list)
    }
    dispatchEvent(type) {
      for (const fn of this.listeners.get(type) ?? []) fn({ type, target: this })
    }
    matches(selector) {
      return selector.split(',').map((s) => s.trim()).some((part) => {
        if (part === 'a[href]') return this.tagName === 'A' && this.attributes.has('href')
        if (part === '[data-message-id]') return Boolean(this.dataset.messageId)
        if (part === '.k-ai-conversation-turn[id]') return this.classListContains('k-ai-conversation-turn') && Boolean(this.id)
        if (part === '[data-gallery-state="error"]') return this.dataset.galleryState === 'error'
        if (part === '.k-ai-attachment-receipt[data-k-gallery-ready="true"]') {
          return this.classListContains('k-ai-attachment-receipt') && this.dataset.kGalleryReady === 'true'
        }
        if (part === '.k-ai-markdown-image-frame:not([data-gallery-state="error"])') {
          return this.classListContains('k-ai-markdown-image-frame') && this.dataset.galleryState !== 'error'
        }
        if (part.startsWith('.')) return this.classListContains(part.slice(1))
        return this.tagName === part.toUpperCase()
      })
    }
    classListContains(cls) {
      return this.className.split(/\s+/).filter(Boolean).includes(cls)
    }
    closest(selector) {
      let cur = this
      while (cur) {
        if (cur.matches(selector)) return cur
        cur = cur.parent
      }
      return null
    }
    querySelectorAll(selector) {
      const out = []
      const wantImg = selector.includes('img')
      const wantGalleryImg = selector.includes('data-k-gallery-image')
      const walk = (node) => {
        for (const child of node.children) {
          if (wantGalleryImg) {
            if (child.tagName === 'IMG' && child.dataset.kGalleryImage) out.push(child)
          } else if (wantImg && child.tagName === 'IMG') {
            out.push(child)
          }
          walk(child)
        }
      }
      walk(this)
      return out
    }
  }

  return {
    FakeElement,
    document: {
      createElement: (tag) => new FakeElement(tag),
      createElementNS: (_ns, tag) => new FakeElement(tag),
    },
  }
}

test('attachMarkdownImages wraps eligible images, excludes trace/linked/unsafe images, and assigns stable IDs', async () => {
  const { markdown } = await loadGalleryModules()
  const { FakeElement, document: fakeDoc } = createFakeDOM()
  const prevDoc = globalThis.document
  globalThis.document = fakeDoc
  try {
    const buildTree = () => {
      const root = new FakeElement('div')
      root.className = 'k-ai-transcript'

      const msg1 = root.appendChild(new FakeElement('div'))
      msg1.dataset.messageId = 'msg-1'
      const body1 = msg1.appendChild(new FakeElement('div'))
      body1.className = 'agents-body'

      const imgA = body1.appendChild(new FakeElement('img'))
      imgA.setAttribute('src', 'https://example.com/chart.png')
      imgA.alt = 'Pool saturation'
      imgA.currentSrc = 'https://example.com/chart.png'
      imgA.complete = true
      imgA.naturalWidth = 800

      // Duplicate src in the same message must get a distinct deterministic ID.
      const imgADup = body1.appendChild(new FakeElement('img'))
      imgADup.setAttribute('src', 'https://example.com/chart.png')
      imgADup.alt = 'Pool saturation duplicate'
      imgADup.currentSrc = 'https://example.com/chart.png'
      imgADup.complete = true
      imgADup.naturalWidth = 800

      // Linked image must be skipped.
      const link = body1.appendChild(new FakeElement('a'))
      link.setAttribute('href', 'https://example.com/report')
      const linkedImg = link.appendChild(new FakeElement('img'))
      linkedImg.setAttribute('src', 'https://example.com/badge.png')

      // Trace commentary image must be skipped.
      const trace = msg1.appendChild(new FakeElement('div'))
      trace.className = 'agents-body agents-trace-commentary'
      const traceImg = trace.appendChild(new FakeElement('img'))
      traceImg.setAttribute('src', 'https://example.com/trace.png')

      // Unsafe URLs must be skipped.
      const unsafe1 = body1.appendChild(new FakeElement('img'))
      unsafe1.setAttribute('src', 'javascript:alert(1)')
      const unsafe2 = body1.appendChild(new FakeElement('img'))
      unsafe2.setAttribute('src', 'data:image/svg+xml;base64,PHN2Zz4=')

      // Same src in a different message gets a distinct scope ID.
      const msg2 = root.appendChild(new FakeElement('div'))
      msg2.dataset.messageId = 'msg-2'
      const body2 = msg2.appendChild(new FakeElement('div'))
      body2.className = 'agents-body'
      const imgMsg2 = body2.appendChild(new FakeElement('img'))
      imgMsg2.setAttribute('src', 'https://example.com/chart.png')
      imgMsg2.alt = 'Second turn chart'
      imgMsg2.currentSrc = 'https://example.com/chart.png'
      imgMsg2.complete = true
      imgMsg2.naturalWidth = 800

      return { root, imgA, imgADup, linkedImg, traceImg, unsafe1, unsafe2, imgMsg2 }
    }

    const first = buildTree()
    markdown.attachMarkdownImages(first.root)

    // Eligible images wrapped in plain <span> frame with native <button> expand control (no nested role="button").
    assert.equal(first.imgA.parent.className, 'k-ai-markdown-image-frame')
    assert.equal(first.imgA.parent.getAttribute('role'), null)
    assert.equal(first.imgA.parent.title, 'Pool saturation · Click to view')
    assert.doesNotMatch(first.imgA.parent.title, /Double-click/)
    const expandBtn = first.imgA.parent.children.find((c) => c.className === 'k-ai-image-expand')
    assert.ok(expandBtn)
    assert.equal(expandBtn.tagName, 'BUTTON')
    assert.equal(expandBtn.children[0].tagName, 'SVG')

    // Excluded images stay untouched.
    assert.equal(first.linkedImg.dataset.galleryWired, undefined)
    assert.equal(first.traceImg.dataset.galleryWired, undefined)
    assert.equal(first.unsafe1.dataset.galleryWired, undefined)
    assert.equal(first.unsafe2.dataset.galleryWired, undefined)

    // Idempotent when called repeatedly.
    markdown.attachMarkdownImages(first.root)
    assert.equal(first.imgA.parent.className, 'k-ai-markdown-image-frame')
    assert.equal(first.imgA.parent.parent.className, 'agents-body')

    // Error & load events toggle galleryState and button disabled state.
    first.imgA.dispatchEvent('error')
    assert.equal(first.imgA.parent.dataset.galleryState, 'error')
    assert.equal(first.imgA.parent.title, 'Pool saturation (image unavailable)')
    assert.equal(expandBtn.disabled, true)
    first.imgA.dispatchEvent('load')
    assert.equal(first.imgA.parent.dataset.galleryState, undefined)
    assert.equal(first.imgA.parent.title, 'Pool saturation · Click to view')
    assert.equal(expandBtn.disabled, false)

    // Unhydrated railgrid-attachment images are skipped; hydrated ones use stable attachment IDs across blob URLs.
    const pendingAtt = first.root.appendChild(new FakeElement('img'))
    pendingAtt.setAttribute('src', 'blob:https://example.com/temp-1')
    pendingAtt.dataset.railgridAttachment = 'out-abc123'
    pendingAtt.dataset.railgridAttachmentState = 'loading'
    markdown.attachMarkdownImages(first.root)
    assert.equal(pendingAtt.dataset.galleryWired, undefined)

    pendingAtt.dataset.railgridAttachmentState = 'ready'
    markdown.attachMarkdownImages(first.root)
    assert.equal(pendingAtt.dataset.galleryWired, '1')
    const idWithBlob1 = pendingAtt.dataset.kGalleryId

    const rehydrated = new FakeElement('div')
    const readyAtt2 = rehydrated.appendChild(new FakeElement('img'))
    readyAtt2.setAttribute('src', 'blob:https://example.com/temp-2')
    readyAtt2.dataset.railgridAttachment = 'out-abc123'
    readyAtt2.dataset.railgridAttachmentState = 'ready'
    markdown.attachMarkdownImages(rehydrated)
    assert.equal(readyAtt2.dataset.kGalleryId, idWithBlob1)

    // Simulated v-html streaming re-render produces identical deterministic IDs.
    const second = buildTree()
    markdown.attachMarkdownImages(second.root)
    assert.equal(first.imgA.dataset.kGalleryId, second.imgA.dataset.kGalleryId)
    assert.equal(first.imgADup.dataset.kGalleryId, second.imgADup.dataset.kGalleryId)
    assert.equal(first.imgMsg2.dataset.kGalleryId, second.imgMsg2.dataset.kGalleryId)
    assert.notEqual(first.imgA.dataset.kGalleryId, first.imgADup.dataset.kGalleryId)
    assert.notEqual(first.imgA.dataset.kGalleryId, first.imgMsg2.dataset.kGalleryId)
  } finally {
    globalThis.document = prevDoc
  }
})

test('createTranscriptGallerySync coalesces burst mutations, waits for unwired streaming images, and skips unchanged signatures', async () => {
  const { imageGallery, markdown, transcriptGallery } = await loadGalleryModules()
  const { FakeElement, document: fakeDoc } = createFakeDOM()
  const prevDoc = globalThis.document
  globalThis.document = fakeDoc
  try {
    const queue = []
    let nextHandle = 1
    const cancelled = []
    const updates = []
    let empties = 0

    const root = new FakeElement('div')
    const msg = root.appendChild(new FakeElement('div'))
    msg.dataset.messageId = 'stream-msg'
    const body = msg.appendChild(new FakeElement('div'))
    body.className = 'agents-body'

    const makeImg = (src, alt) => {
      const img = body.appendChild(new FakeElement('img'))
      img.setAttribute('src', src)
      img.alt = alt
      img.currentSrc = src
      img.complete = true
      img.naturalWidth = 640
      return img
    }

    makeImg('https://example.com/one.png', 'One')
    markdown.attachMarkdownImages(root)

    let open = true
    const sync = transcriptGallery.createTranscriptGallerySync({
      getRoot: () => root,
      isOpen: () => open,
      onUpdate: (items) => updates.push(items),
      onEmpty: () => { empties += 1 },
      schedule: (cb) => {
        const id = nextHandle++
        queue.push({ id, cb })
        return id
      },
      cancel: (id) => cancelled.push(id),
    })

    sync.setSignature(imageGallery.galleryItemsSignature(imageGallery.collectTranscriptGalleryItems(root).map((e) => e.item)))

    // Simulate a streaming v-html replacement: fresh unwired image node in DOM.
    body.children = []
    makeImg('https://example.com/one.png', 'One')

    // Burst of 5 mutations schedules only ONE frame.
    for (let i = 0; i < 5; i += 1) sync.notifyMutation()
    assert.equal(queue.length, 1)

    // First frame runs while image is still unwired -> defers instead of calling onEmpty!
    queue.shift().cb()
    assert.equal(empties, 0)
    assert.equal(updates.length, 0)
    assert.equal(queue.length, 1)

    // Now nextTick(attachMarkdownImages) wires the fresh node; next frame sees identical signature -> no update, no close!
    markdown.attachMarkdownImages(root)
    queue.shift().cb()
    assert.equal(empties, 0)
    assert.equal(updates.length, 0)

    // Second image added and wired -> triggers a single update with 2 items.
    makeImg('https://example.com/two.png', 'Two')
    markdown.attachMarkdownImages(root)
    sync.notifyMutation()
    queue.shift().cb()
    assert.equal(empties, 0)
    assert.equal(updates.length, 1)
    assert.equal(updates[0].length, 2)

    // All images genuinely removed (e.g. thread switch) -> calls onEmpty().
    body.children = []
    sync.notifyMutation()
    queue.shift().cb()
    assert.equal(empties, 1)

    // stop() cancels any pending scheduled frame.
    sync.notifyMutation()
    assert.equal(queue.length, 1)
    sync.stop()
    assert.equal(cancelled.length, 1)
    open = false
  } finally {
    globalThis.document = prevDoc
  }
})

test('resolveTranscriptGalleryClickTarget handles single-click delegation, expand button, modifiers, links, and active text selection', async () => {
  const { transcriptGallery } = await loadGalleryModules()
  const { FakeElement } = createFakeDOM()

  const makeEvent = (target, overrides = {}) => ({
    target,
    defaultPrevented: false,
    metaKey: false,
    ctrlKey: false,
    shiftKey: false,
    altKey: false,
    ...overrides,
  })

  // Ready user receipt.
  const readyReceipt = new FakeElement('div')
  readyReceipt.className = 'k-ai-attachment-receipt k-ai-attachment-receipt--interactive'
  readyReceipt.dataset.kGalleryReady = 'true'
  const receiptImg = readyReceipt.appendChild(new FakeElement('img'))
  const receiptExpand = readyReceipt.appendChild(new FakeElement('button'))
  receiptExpand.className = 'k-ai-image-expand'
  const receiptExpandIcon = receiptExpand.appendChild(new FakeElement('svg'))
  assert.equal(transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(receiptImg)), readyReceipt)

  // Unready user receipt.
  const unreadyReceipt = new FakeElement('div')
  unreadyReceipt.className = 'k-ai-attachment-receipt'
  const unreadyImg = unreadyReceipt.appendChild(new FakeElement('img'))
  const retryBtn = unreadyReceipt.appendChild(new FakeElement('button'))
  retryBtn.className = 'k-ai-attachment-receipt__retry'
  assert.equal(transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(unreadyImg)), null)
  assert.equal(transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(retryBtn)), null)

  // Retry button inside a ready receipt still does not open the gallery.
  const readyRetryBtn = readyReceipt.appendChild(new FakeElement('button'))
  readyRetryBtn.className = 'k-ai-attachment-receipt__retry'
  assert.equal(transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(readyRetryBtn)), null)

  // Markdown image frame (ready vs errored).
  const mdFrame = new FakeElement('span')
  mdFrame.className = 'k-ai-markdown-image-frame'
  const mdImg = mdFrame.appendChild(new FakeElement('img'))
  const mdExpand = mdFrame.appendChild(new FakeElement('button'))
  mdExpand.className = 'k-ai-image-expand'
  assert.equal(transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(mdImg)), mdFrame)

  const errFrame = new FakeElement('span')
  errFrame.className = 'k-ai-markdown-image-frame'
  errFrame.dataset.galleryState = 'error'
  const errImg = errFrame.appendChild(new FakeElement('img'))
  const errExpand = errFrame.appendChild(new FakeElement('button'))
  errExpand.className = 'k-ai-image-expand'
  assert.equal(transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(errImg)), null)
  assert.equal(transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(errExpand)), null)

  // Linked image must not open the gallery.
  const linkInsideFrame = mdFrame.appendChild(new FakeElement('a'))
  linkInsideFrame.setAttribute('href', 'https://example.com')
  const linkedImg = linkInsideFrame.appendChild(new FakeElement('img'))
  assert.equal(transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(linkedImg)), null)

  // Expand button (or its SVG child) opens enclosing container even with modifiers or active text selection.
  const activeSelection = {
    isCollapsed: false,
    toString: () => 'selected text',
    containsNode: () => true,
  }
  assert.equal(
    transcriptGallery.resolveTranscriptGalleryClickTarget(
      makeEvent(receiptExpand, { metaKey: true, ctrlKey: true }),
      activeSelection,
    ),
    readyReceipt,
  )
  assert.equal(
    transcriptGallery.resolveTranscriptGalleryClickTarget(
      makeEvent(receiptExpandIcon, { shiftKey: true, altKey: true }),
      activeSelection,
    ),
    readyReceipt,
  )
  assert.equal(
    transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(mdExpand), activeSelection),
    mdFrame,
  )

  // Modifier clicks and defaultPrevented skip opening on image surface.
  for (const mod of ['metaKey', 'ctrlKey', 'shiftKey', 'altKey']) {
    assert.equal(transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(mdImg, { [mod]: true })), null)
    assert.equal(transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(receiptImg, { [mod]: true })), null)
  }
  assert.equal(
    transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(mdImg, { defaultPrevented: true })),
    null,
  )

  // Non-collapsed selection overlapping container suppresses opening; unrelated selection still opens.
  assert.equal(transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(mdImg), activeSelection), null)
  const unrelatedSelection = {
    isCollapsed: false,
    toString: () => 'selected elsewhere',
    containsNode: () => false,
  }
  assert.equal(transcriptGallery.resolveTranscriptGalleryClickTarget(makeEvent(mdImg), unrelatedSelection), mdFrame)
})

test('composer image previews stay clean, avoid nested ARIA controls, and only open gallery when ready', async () => {
  const previewSrc = await readFile(path.join(here, 'AgentKitAttachmentPreview.vue'), 'utf8')
  const composerSrc = await readFile(path.join(here, 'AIConversationComposer.vue'), 'utf8')

  assert.match(previewSrc, /canOpenGallery = computed\(\(\) => props\.status === 'ready' && Boolean\(previewURL\.value\) && !previewLoadError\.value\)/)
  assert.match(previewSrc, /role="group"/)
  assert.match(previewSrc, /k-agentkit-attachment-preview__frame--interactive/)
  assert.match(previewSrc, /@error="previewLoadError = true"/)
  assert.match(previewSrc, /@click="onClick"/)
  assert.match(previewSrc, /Click to view/)
  assert.match(previewSrc, /@keydown="onKeydown"/)
  assert.doesNotMatch(previewSrc, /@dblclick/)
  assert.doesNotMatch(previewSrc, /Double-click/)
  assert.doesNotMatch(previewSrc, /isCoarsePointer/)
  assert.doesNotMatch(previewSrc, /k-ai-image-expand/, '48x48 composer tile must stay visually clean')

  assert.match(composerSrc, /import ImageGalleryViewer from '\.\.\/portalkit\/ImageGalleryViewer\.vue'/)
  assert.match(composerSrc, /readyComposerGalleryImages/)
  assert.match(composerSrc, /chip\.status === 'ready' && chip\.file !== undefined && assistantAttachmentIsImage\(chip\.file\)/)
  assert.doesNotMatch(composerSrc, /sourceLabel\s*:/)
  assert.match(composerSrc, /function openComposerGallery\([^)]*\): void \{\s*if \(chip\.status !== 'ready' \|\| composerGalleryOpen\.value\) return/)
  assert.match(composerSrc, /watch\(\(\) => props\.draftScopeKey/)
  assert.match(composerSrc, /watch\(\(\) => props\.submitting/)
  assert.match(composerSrc, /@open="openComposerGallery\(chip\)"/)
  assert.match(composerSrc, /<ImageGalleryViewer/)
})

test('whole-thread gallery wires receipts, markdown images, and coalesced AITranscript sync', async () => {
  const receiptsSrc = await readFile(path.join(here, 'AIAttachmentReceipts.vue'), 'utf8')
  const agentMarkdownSrc = await readFile(path.join(here, 'AgentMarkdown.vue'), 'utf8')
  const transcriptSrc = await readFile(path.join(here, 'AITranscript.vue'), 'utf8')
  const agentUICss = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
  const stylesTs = await readFile(path.join(here, 'styles.ts'), 'utf8')

  assert.match(receiptsSrc, /data-k-gallery-ready/)
  assert.match(receiptsSrc, /:data-k-gallery-image="gallerySource"/)
  assert.match(receiptsSrc, /gallerySource:\s*'user'/)
  assert.match(receiptsSrc, /variant\?:\s*'compact'\s*\|\s*'inline'/)
  assert.match(receiptsSrc, /k-ai-image-expand/)
  assert.match(receiptsSrc, /Click to view/)
  assert.doesNotMatch(receiptsSrc, /Double-click/)
  assert.match(receiptsSrc, /@error="markPreviewError\(attachment\)"/)
  assert.doesNotMatch(receiptsSrc, /:role="[^"]*\?\s*'button'/, 'receipt wrapper must remain role="group"')

  assert.match(agentMarkdownSrc, /attachMarkdownImages\(wrapRef\.value, '\.k-ai-markdown img'\)/)

  assert.match(transcriptSrc, /createTranscriptGallerySync/)
  assert.match(transcriptSrc, /resolveTranscriptGalleryClickTarget/)
  assert.match(transcriptSrc, /MutationObserver/)
  assert.match(transcriptSrc, /sync\.notifyMutation\(\)/)
  assert.match(transcriptSrc, /sync\.setSignature\(/)
  assert.doesNotMatch(transcriptSrc, /@dblclick/)
  assert.match(transcriptSrc, /@click="onClick"/)
  assert.doesNotMatch(transcriptSrc, /@keydown="onKeydown"/, 'expand button provides native keyboard activation')
  assert.match(transcriptSrc, /<ImageGalleryViewer/)

  assert.match(agentUICss, /--railgrid-agent-ui-version:\s*105;/)
  assert.match(stylesTs, /export const AGENT_UI_VERSION = 105\b/)
  assert.match(agentUICss, /\.k-agentkit-attachment-preview--interactive\b/)
  assert.match(agentUICss, /\.k-agentkit-attachment-preview__frame--interactive\b/)
  assert.match(agentUICss, /\.k-ai-attachment-receipt--interactive\b/)
  assert.match(agentUICss, /\.k-ai-markdown-image-frame\b/)
  assert.match(agentUICss, /\.k-ai-image-expand\b/)
})
