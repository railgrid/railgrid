import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import * as vue from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)
const source = await readFile(path.join(here, 'useDisclosureScroll.ts'), 'utf8')
const { outputText } = ts.transpileModule(source, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
const mod = { exports: {} }
const requireStub = name => {
  if (name === 'vue') return { nextTick: vue.nextTick, onBeforeUnmount: () => {} }
  throw new Error(`unexpected import ${name}`)
}
new Function('module', 'exports', 'require', outputText)(mod, mod.exports, requireStub)
const { useDisclosureScroll } = mod.exports

class FakeElement {
  constructor(opts = {}) {
    this.dataset = opts.dataset ?? {}
    this.attrs = { ...(opts.attrs ?? {}) }
    this.isConnected = true
    this.clientTop = opts.clientTop ?? 0
    this.clientHeight = opts.clientHeight ?? 400
    this.scrollTop = opts.scrollTop ?? 0
    this._rect = opts.rect ?? { top: 0, bottom: 24 }
    this._closest = opts.closest ?? {}
    this._comparePosition = opts.comparePosition ?? 4 // DOCUMENT_POSITION_FOLLOWING
    this.ownerDocument = opts.ownerDocument ?? null
    this.listeners = new Map()
  }
  closest(selector) {
    return this._closest[selector] ?? null
  }
  getAttribute(name) {
    return this.attrs[name] ?? null
  }
  getBoundingClientRect() {
    return this._rect
  }
  querySelector() {
    return null
  }
  compareDocumentPosition() {
    return this._comparePosition
  }
  addEventListener(type, fn) {
    this.listeners.set(type, fn)
  }
  removeEventListener(type) {
    this.listeners.delete(type)
  }
}

function withFakeDOM(fn) {
  const prevElement = globalThis.Element
  const prevNode = globalThis.Node
  const prevRAF = globalThis.requestAnimationFrame
  const prevCancelRAF = globalThis.cancelAnimationFrame
  const queuedFrames = []
  let nextFrameId = 1

  globalThis.Element = FakeElement
  globalThis.Node = { DOCUMENT_POSITION_PRECEDING: 2, DOCUMENT_POSITION_FOLLOWING: 4 }
  globalThis.requestAnimationFrame = cb => {
    const id = nextFrameId++
    queuedFrames.push({ id, cb })
    return id
  }
  globalThis.cancelAnimationFrame = id => {
    const idx = queuedFrames.findIndex(item => item.id === id)
    if (idx >= 0) queuedFrames.splice(idx, 1)
  }

  const flushFrame = () => {
    const next = queuedFrames.shift()
    if (next) next.cb(0)
  }

  return Promise.resolve()
    .then(() => fn({ queuedFrames, flushFrame }))
    .finally(() => {
      if (prevElement === undefined) delete globalThis.Element
      else globalThis.Element = prevElement
      if (prevNode === undefined) delete globalThis.Node
      else globalThis.Node = prevNode
      if (prevRAF === undefined) delete globalThis.requestAnimationFrame
      else globalThis.requestAnimationFrame = prevRAF
      if (prevCancelRAF === undefined) delete globalThis.cancelAnimationFrame
      else globalThis.cancelAnimationFrame = prevCancelRAF
    })
}

function setupScenario(buttonOpts = {}, panelOpts = {}) {
  const scroller = new FakeElement({
    rect: { top: 0, bottom: 400 },
    clientHeight: 400,
    scrollTop: 100,
  })
  const panel = new FakeElement({
    rect: { top: 100, bottom: 520 },
    ...panelOpts,
  })
  const ownerDocument = {
    getElementById: id => (id === 'panel-1' ? panel : null),
  }
  const button = new FakeElement({
    attrs: { 'aria-controls': 'panel-1', 'aria-expanded': 'false' },
    rect: { top: 200, bottom: 228 },
    ownerDocument,
    ...buttonOpts,
  })
  button._closest = {
    'button[aria-controls][aria-expanded]': button,
    '.k-ai-transcript-scroll': scroller,
  }
  return { scroller, panel, button }
}

test('useDisclosureScroll ignores buttons with data-disclosure-scroll="none"', async () => {
  await withFakeDOM(async ({ queuedFrames, flushFrame }) => {
    const { scroller, button } = setupScenario({ dataset: { disclosureScroll: 'none' } })
    const handler = useDisclosureScroll()

    handler({ target: button })
    button.attrs['aria-expanded'] = 'true'
    await vue.nextTick()
    flushFrame()

    assert.equal(queuedFrames.length, 0)
    assert.equal(scroller.listeners.size, 0)
    assert.equal(scroller.scrollTop, 100)
  })
})

test('useDisclosureScroll stops without scrolling when the controlled panel precedes the button', async () => {
  await withFakeDOM(async ({ flushFrame }) => {
    const { scroller, button } = setupScenario({
      comparePosition: 2, // Node.DOCUMENT_POSITION_PRECEDING
    })
    const handler = useDisclosureScroll()

    handler({ target: button })
    button.attrs['aria-expanded'] = 'true'
    await vue.nextTick()
    flushFrame()

    assert.equal(scroller.scrollTop, 100)
    assert.equal(scroller.listeners.size, 0)
  })
})

test('useDisclosureScroll still compensates normal disclosures where the panel follows the button', async () => {
  await withFakeDOM(async ({ flushFrame }) => {
    const { scroller, button } = setupScenario({
      comparePosition: 4, // Node.DOCUMENT_POSITION_FOLLOWING
    })
    const handler = useDisclosureScroll()

    handler({ target: button })
    button.attrs['aria-expanded'] = 'true'
    await vue.nextTick()
    flushFrame()

    // panel bottom (520) - viewportBottom (392) = 128; capped by button top (200) - viewportTop (8) = 192
    assert.equal(scroller.scrollTop, 228)
  })
})
