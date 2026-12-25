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
const { focusableInContainer, focusFirstInContainer, trapTabInContainer, restoreFocusTarget } = mod.exports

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
