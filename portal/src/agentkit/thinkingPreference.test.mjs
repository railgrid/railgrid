import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import * as Vue from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)
const portalkitDir = path.resolve(here, '../portalkit')

async function loadTS(filePath, deps = {}) {
  const source = await readFile(filePath, 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, name => {
    if (name in deps) return deps[name]
    throw new Error(`unexpected import ${name}`)
  })
  return mod.exports
}

async function createThinkingModule() {
  const preferenceStorage = await loadTS(path.join(portalkitDir, 'preferenceStorage.ts'))
  return loadTS(path.join(here, 'thinkingPreference.ts'), {
    vue: Vue,
    '../portalkit/preferenceStorage': preferenceStorage,
  })
}

function memoryStorage() {
  const map = new Map()
  return {
    getItem: key => map.get(key) ?? null,
    setItem: (key, value) => { map.set(key, String(value)) },
    removeItem: key => { map.delete(key) },
  }
}

function installMockWindow(storage) {
  const previousWindow = Object.getOwnPropertyDescriptor(globalThis, 'window')
  const previousCustomEvent = Object.getOwnPropertyDescriptor(globalThis, 'CustomEvent')
  const listeners = new Map()
  let addCount = 0
  let removeCount = 0

  class MockCustomEvent {
    constructor(type, init = {}) {
      this.type = type
      this.detail = init.detail
    }
  }

  const win = {
    localStorage: storage,
    addEventListener(type, fn) {
      addCount += 1
      let set = listeners.get(type)
      if (!set) {
        set = new Set()
        listeners.set(type, set)
      }
      set.add(fn)
    },
    removeEventListener(type, fn) {
      removeCount += 1
      const set = listeners.get(type)
      if (set) {
        set.delete(fn)
        if (set.size === 0) listeners.delete(type)
      }
    },
    dispatchEvent(event) {
      const set = listeners.get(event.type)
      if (!set) return true
      for (const fn of [...set]) fn(event)
      return true
    },
  }

  Object.defineProperty(globalThis, 'window', { configurable: true, value: win })
  Object.defineProperty(globalThis, 'CustomEvent', { configurable: true, value: MockCustomEvent })

  return {
    win,
    listeners,
    get addCount() { return addCount },
    get removeCount() { return removeCount },
    restore() {
      if (previousWindow === undefined) delete globalThis.window
      else Object.defineProperty(globalThis, 'window', previousWindow)
      if (previousCustomEvent === undefined) delete globalThis.CustomEvent
      else Object.defineProperty(globalThis, 'CustomEvent', previousCustomEvent)
    },
  }
}

test('defaults to false on empty, missing, corrupt, and throwing storage', async () => {
  const mod = await createThinkingModule()
  const storage = memoryStorage()

  assert.equal(mod.DEFAULT_SHOW_THINKING, false)
  assert.equal(mod.readShowThinking(storage), false)
  assert.equal(mod.readShowThinking(null), false)

  for (const raw of ['', '0', 'false', 'yes', 'TRUE', '{bad', null]) {
    if (raw === null) storage.removeItem(mod.THINKING_VISIBILITY_STORAGE_KEY)
    else storage.setItem(mod.THINKING_VISIBILITY_STORAGE_KEY, raw)
    assert.equal(mod.readShowThinking(storage), false, `expected false for ${String(raw)}`)
  }

  const throwing = {
    getItem: () => { throw new Error('SecurityError') },
    setItem: () => { throw new Error('QuotaExceededError') },
    removeItem: () => { throw new Error('SecurityError') },
  }
  assert.equal(mod.readShowThinking(throwing), false)
  assert.doesNotThrow(() => mod.writeShowThinking(true, throwing))
})

test('round-trips writeShowThinking and readShowThinking and accepts legacy true', async () => {
  const mod = await createThinkingModule()
  const storage = memoryStorage()

  mod.writeShowThinking(true, storage)
  assert.equal(storage.getItem(mod.THINKING_VISIBILITY_STORAGE_KEY), '1')
  assert.equal(mod.readShowThinking(storage), true)

  mod.writeShowThinking(false, storage)
  assert.equal(storage.getItem(mod.THINKING_VISIBILITY_STORAGE_KEY), '0')
  assert.equal(mod.readShowThinking(storage), false)

  storage.setItem(mod.THINKING_VISIBILITY_STORAGE_KEY, 'true')
  assert.equal(mod.readShowThinking(storage), true)
})

test('syncs across separate module bundles via THINKING_VISIBILITY_EVENT', async () => {
  const storage = memoryStorage()
  const env = installMockWindow(storage)
  const bundleA = await createThinkingModule()
  const bundleB = await createThinkingModule()
  const scopeA = Vue.effectScope()
  const scopeB = Vue.effectScope()

  try {
    const a = scopeA.run(() => bundleA.useShowThinking())
    const b = scopeB.run(() => bundleB.useShowThinking())
    assert.equal(a.showThinking.value, false)
    assert.equal(b.showThinking.value, false)

    assert.equal(a.toggleShowThinking(), true)
    assert.equal(storage.getItem(bundleA.THINKING_VISIBILITY_STORAGE_KEY), '1')
    assert.equal(a.showThinking.value, true)
    assert.equal(b.showThinking.value, true)

    b.setShowThinking(false)
    assert.equal(storage.getItem(bundleB.THINKING_VISIBILITY_STORAGE_KEY), '0')
    assert.equal(a.showThinking.value, false)
    assert.equal(b.showThinking.value, false)
  } finally {
    scopeA.stop()
    scopeB.stop()
    bundleA.resetShowThinkingForTest()
    bundleB.resetShowThinkingForTest()
    env.restore()
  }
})

test('syncs across browser tabs via window storage events and ignores non-localStorage areas', async () => {
  const storage = memoryStorage()
  const otherArea = memoryStorage()
  const env = installMockWindow(storage)
  const mod = await createThinkingModule()
  const scope = Vue.effectScope()

  try {
    const state = scope.run(() => mod.useShowThinking())
    assert.equal(state.showThinking.value, false)

    env.win.dispatchEvent({
      type: 'storage',
      storageArea: otherArea,
      key: mod.THINKING_VISIBILITY_STORAGE_KEY,
      newValue: '1',
    })
    assert.equal(state.showThinking.value, false, 'ignores events from non-localStorage areas')

    env.win.dispatchEvent({
      type: 'storage',
      storageArea: storage,
      key: mod.THINKING_VISIBILITY_STORAGE_KEY,
      newValue: '1',
    })
    assert.equal(state.showThinking.value, true)

    env.win.dispatchEvent({
      type: 'storage',
      storageArea: storage,
      key: 'other-key',
      newValue: '0',
    })
    assert.equal(state.showThinking.value, true)

    env.win.dispatchEvent({
      type: 'storage',
      storageArea: storage,
      key: mod.THINKING_VISIBILITY_STORAGE_KEY,
      newValue: '0',
    })
    assert.equal(state.showThinking.value, false)

    storage.setItem(mod.THINKING_VISIBILITY_STORAGE_KEY, '1')
    env.win.dispatchEvent({
      type: 'storage',
      key: null,
      newValue: null,
    })
    assert.equal(state.showThinking.value, true)
  } finally {
    scope.stop()
    mod.resetShowThinkingForTest()
    env.restore()
  }
})

test('attaches window listeners once for multiple scopes and removes them on dispose', async () => {
  const storage = memoryStorage()
  const env = installMockWindow(storage)
  const mod = await createThinkingModule()
  const scope1 = Vue.effectScope()
  const scope2 = Vue.effectScope()

  try {
    scope1.run(() => mod.useShowThinking())
    assert.equal(env.addCount, 2)
    assert.equal(env.listeners.get(mod.THINKING_VISIBILITY_EVENT)?.size, 1)
    assert.equal(env.listeners.get('storage')?.size, 1)

    scope2.run(() => mod.useShowThinking())
    assert.equal(env.addCount, 2, 'second subscriber reuses existing listeners')

    scope1.stop()
    assert.equal(env.removeCount, 0, 'listeners remain active while one subscriber exists')

    scope2.stop()
    assert.equal(env.removeCount, 2, 'listeners detach once all subscribers dispose')
    assert.equal(env.listeners.size, 0)
  } finally {
    scope1.stop()
    scope2.stop()
    mod.resetShowThinkingForTest()
    env.restore()
  }
})
