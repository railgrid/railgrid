import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'

const src = readFileSync(new URL('./toast.ts', import.meta.url), 'utf8')
const compiled = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText

const mod = { exports: {} }
new Function('module', 'exports', compiled)(mod, mod.exports)
const { toast, clearToasts, subscribeToasts } = mod.exports

function captureToast(fn) {
  const hadHTMLElement = 'HTMLElement' in globalThis
  const prevHTMLElement = globalThis.HTMLElement
  if (!hadHTMLElement) globalThis.HTMLElement = class HTMLElement {}
  let latest = []
  const unsubscribe = subscribeToasts((commands) => {
    latest = commands
  })
  try {
    const id = fn()
    return latest.find((cmd) => cmd.id === id)
  } finally {
    unsubscribe()
    if (hadHTMLElement) globalThis.HTMLElement = prevHTMLElement
    else delete globalThis.HTMLElement
  }
}

test('toast with action and explicit finite duration auto-dismisses after clamped duration', () => {
  const scope = 'toast-test-action-duration'
  try {
    const timed = captureToast(() =>
      toast('ok', 'Thread archived.', {
        scope,
        duration: 6000,
        action: { label: 'Undo', run: () => {} },
      }),
    )
    assert.equal(timed.hasAction, true)
    assert.equal(timed.persistent, false)
    assert.equal(timed.duration, 6000)

    const clamped = captureToast(() =>
      toast('ok', 'Short undo.', {
        scope,
        duration: 1000,
        action: { label: 'Undo', run: () => {} },
      }),
    )
    assert.equal(clamped.hasAction, true)
    assert.equal(clamped.persistent, false)
    assert.equal(clamped.duration, 5000)
  } finally {
    clearToasts(scope)
  }
})

test('toast with action without duration or with duration persistent stays persistent', () => {
  const scope = 'toast-test-action-persistent'
  try {
    const defaultPersistent = captureToast(() =>
      toast('ok', 'Action required.', {
        scope,
        action: { label: 'Retry', run: () => {} },
      }),
    )
    assert.equal(defaultPersistent.hasAction, true)
    assert.equal(defaultPersistent.persistent, true)
    assert.equal(defaultPersistent.duration, null)

    const explicitPersistent = captureToast(() =>
      toast('info', 'Pinned action.', {
        scope,
        duration: 'persistent',
        action: { label: 'Inspect', run: () => {} },
      }),
    )
    assert.equal(explicitPersistent.hasAction, true)
    assert.equal(explicitPersistent.persistent, true)
    assert.equal(explicitPersistent.duration, null)
  } finally {
    clearToasts(scope)
  }
})

test('toast with link honors default persistence and explicit finite duration', () => {
  const scope = 'toast-test-link'
  try {
    const persistentLink = captureToast(() =>
      toast('ok', 'Created.', {
        scope,
        link: { label: 'Open', href: '/threads/1' },
      }),
    )
    assert.equal(persistentLink.persistent, true)
    assert.equal(persistentLink.duration, null)
    assert.deepEqual(persistentLink.link, { label: 'Open', href: '/threads/1' })

    const timedLink = captureToast(() =>
      toast('ok', 'Created.', {
        scope,
        duration: 7000,
        link: { label: 'Open', href: '/threads/2' },
      }),
    )
    assert.equal(timedLink.persistent, false)
    assert.equal(timedLink.duration, 7000)
    assert.deepEqual(timedLink.link, { label: 'Open', href: '/threads/2' })
  } finally {
    clearToasts(scope)
  }
})
