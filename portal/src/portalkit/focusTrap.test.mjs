import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'

const src = readFileSync(new URL('./focusTrap.ts', import.meta.url), 'utf8')
const compiled = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText

const mod = { exports: {} }
new Function('module', 'exports', compiled)(mod, mod.exports)
const {
  focusableInContainer,
  focusFirstInContainer,
  trapTabInContainer,
  restoreFocusTarget,
  acquireShellMainInert,
  subscribeShellMainInert,
  acquireInertSiblings,
} = mod.exports

function makeEl({ visible = true, hidden = false, inertAncestor = false } = {}) {
  let focused = 0
  return {
    isConnected: true,
    offsetParent: visible ? {} : null,
    getClientRects: () => (visible ? [{}] : []),
    getAttribute: (name) => (name === 'aria-hidden' && hidden ? 'true' : null),
    closest: (sel) => (sel.includes('[inert]') && inertAncestor ? {} : null),
    focus: () => { focused += 1 },
    get focusCount() { return focused },
  }
}

function makeEvent({ key = 'Tab', shiftKey = false } = {}) {
  let prevented = false
  return {
    key,
    shiftKey,
    preventDefault: () => { prevented = true },
    get defaultPrevented() { return prevented },
  }
}

test('focusableInContainer filters out hidden and inert elements and preserves visible ones', () => {
  const first = makeEl()
  const hidden = makeEl({ hidden: true })
  const inert = makeEl({ inertAncestor: true })
  const invisible = makeEl({ visible: false })
  const last = makeEl()
  const root = { querySelectorAll: () => [first, hidden, inert, invisible, last] }

  const prevDoc = globalThis.document
  globalThis.document = { activeElement: null }
  try {
    assert.deepEqual(focusableInContainer(root), [first, last])
    focusFirstInContainer(root)
    assert.equal(first.focusCount, 1)
  } finally {
    globalThis.document = prevDoc
  }
})

test('trapTabInContainer wraps forward and backward Tab and falls back to root when empty', () => {
  const first = makeEl()
  const last = makeEl()
  let rootFocused = 0
  const root = {
    querySelectorAll: () => [first, last],
    contains: (el) => el === first || el === last,
    focus: () => { rootFocused += 1 },
  }
  const prevDoc = globalThis.document
  try {
    globalThis.document = { activeElement: last }
    const fwd = makeEvent({ key: 'Tab', shiftKey: false })
    trapTabInContainer(fwd, root)
    assert.equal(fwd.defaultPrevented, true)
    assert.equal(first.focusCount, 1)

    globalThis.document = { activeElement: first }
    const back = makeEvent({ key: 'Tab', shiftKey: true })
    trapTabInContainer(back, root)
    assert.equal(back.defaultPrevented, true)
    assert.equal(last.focusCount, 1)

    globalThis.document = { activeElement: first }
    const nonTab = makeEvent({ key: 'Escape' })
    trapTabInContainer(nonTab, root)
    assert.equal(nonTab.defaultPrevented, false)

    const emptyRoot = {
      querySelectorAll: () => [],
      contains: () => false,
      focus: () => { rootFocused += 1 },
    }
    const emptyEv = makeEvent({ key: 'Tab' })
    trapTabInContainer(emptyEv, emptyRoot)
    assert.equal(emptyEv.defaultPrevented, true)
    assert.equal(rootFocused, 1)
  } finally {
    globalThis.document = prevDoc
  }
})

test('restoreFocusTarget skips disconnected nodes and focuses connected ones', () => {
  let a = 0
  let b = 0
  restoreFocusTarget({ isConnected: false, focus: () => { a += 1 } })
  restoreFocusTarget({ isConnected: true, focus: () => { b += 1 } })
  restoreFocusTarget(null)
  assert.equal(a, 0)
  assert.equal(b, 1)
})

function makeDomNode(attrs = {}) {
  const map = new Map(Object.entries(attrs))
  return {
    isConnected: true,
    children: [],
    parentElement: null,
    hasAttribute: (name) => map.has(name),
    setAttribute: (name, value) => { map.set(name, String(value)) },
    removeAttribute: (name) => { map.delete(name) },
    closest: () => null,
  }
}

test('acquireShellMainInert coordinates via document-scoped subscriber and falls back to DOM inert', () => {
  const shellMain = makeDomNode()
  const prevDoc = globalThis.document
  const prevHTMLElement = globalThis.HTMLElement
  globalThis.HTMLElement = class {}
  globalThis.document = {
    querySelectorAll: (sel) => (sel === '.railgrid-shell-main' ? [shellMain] : []),
  }
  try {
    // Fallback mode (no subscriber): mutates DOM directly and ref-counts.
    const r1 = acquireShellMainInert()
    const r2 = acquireShellMainInert()
    assert.equal(shellMain.hasAttribute('inert'), true)
    r1()
    r1() // idempotent double release must not drop r2's hold
    assert.equal(shellMain.hasAttribute('inert'), true)
    r2()
    assert.equal(shellMain.hasAttribute('inert'), false)

    // Subscriber mode: AppLayout owns the attribute; fallback DOM stays untouched.
    const events = []
    const unsub = subscribeShellMainInert((active) => events.push(active))
    assert.deepEqual(events, [false])
    const r3 = acquireShellMainInert()
    assert.equal(shellMain.hasAttribute('inert'), false)
    assert.deepEqual(events, [false, true])
    const r4 = acquireShellMainInert()
    r3()
    assert.deepEqual(events, [false, true, true])
    r4()
    assert.deepEqual(events, [false, true, true, false])

    // Unsubscribing while active applies fallback DOM inert until released.
    const r5 = acquireShellMainInert()
    unsub()
    assert.equal(shellMain.hasAttribute('inert'), true)
    r5()
    assert.equal(shellMain.hasAttribute('inert'), false)
  } finally {
    globalThis.document = prevDoc
    globalThis.HTMLElement = prevHTMLElement
  }
})

test('acquireInertSiblings marks siblings along ancestor chain without inerting container', () => {
  const prevDoc = globalThis.document
  const prevHTMLElement = globalThis.HTMLElement
  class FakeHTMLElement {
    constructor(attrs = {}) {
      this._attrs = new Map(Object.entries(attrs))
      this.isConnected = true
      this.children = []
      this.parentElement = null
    }
    hasAttribute(name) { return this._attrs.has(name) }
    setAttribute(name, val) { this._attrs.set(name, String(val)) }
    removeAttribute(name) { this._attrs.delete(name) }
    closest() { return shellMain }
  }
  const shellMain = new FakeHTMLElement()
  const topBar = new FakeHTMLElement()
  const pane = new FakeHTMLElement()
  const editor = new FakeHTMLElement({ inert: '' })
  const backdrop = new FakeHTMLElement()
  shellMain.children = [topBar, pane]
  topBar.parentElement = shellMain
  pane.parentElement = shellMain
  pane.children = [editor, backdrop]
  editor.parentElement = pane
  backdrop.parentElement = pane

  globalThis.HTMLElement = FakeHTMLElement
  globalThis.document = { body: new FakeHTMLElement() }
  try {
    const release = acquireInertSiblings(backdrop)
    assert.equal(backdrop.hasAttribute('inert'), false)
    assert.equal(pane.hasAttribute('inert'), false)
    assert.equal(shellMain.hasAttribute('inert'), false)
    assert.equal(topBar.hasAttribute('inert'), true)
    assert.equal(editor.hasAttribute('inert'), true)
    release()
    release()
    assert.equal(topBar.hasAttribute('inert'), false)
    // Pre-existing inert attribute must be preserved on release.
    assert.equal(editor.hasAttribute('inert'), true)

    // stopAt + exclude keeps excluded siblings (e.g. backdrops) and outer siblings interactive.
    const railBackdrop = new FakeHTMLElement()
    pane.children = [editor, railBackdrop, backdrop]
    railBackdrop.parentElement = pane
    const releaseScoped = acquireInertSiblings(backdrop, {
      stopAt: pane,
      exclude: (el) => el === railBackdrop,
    })
    assert.equal(topBar.hasAttribute('inert'), false)
    assert.equal(railBackdrop.hasAttribute('inert'), false)
    assert.equal(backdrop.hasAttribute('inert'), false)
    assert.equal(editor.hasAttribute('inert'), true)
    releaseScoped()
    assert.equal(editor.hasAttribute('inert'), true)
  } finally {
    globalThis.document = prevDoc
    globalThis.HTMLElement = prevHTMLElement
  }
})
