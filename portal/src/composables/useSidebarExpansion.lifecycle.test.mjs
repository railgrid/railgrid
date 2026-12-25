/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import test from 'node:test'
import * as ts from 'typescript'

const dir = dirname(fileURLToPath(import.meta.url))
const vueURL = pathToFileURL(join(dir, '../../node_modules/vue/dist/vue.runtime.esm-bundler.js')).href
const { computed, createRenderer, h, nextTick, ref } = await import(vueURL)
const script = ts.transpileModule(readFileSync(join(dir, 'useSidebarExpansion.ts'), 'utf8'), { compilerOptions: { module: ts.ModuleKind.ESNext } }).outputText.replace("from 'vue'", `from '${vueURL}'`)
const { MOBILE_VIEWPORT_QUERY, useMobileViewport, useMobileDrawer, useSidebarExpansion, useSidebarHoverOverlay, requestOpenShellNavigation, useShellNavigationOpenRequest } = await import(`data:text/javascript;charset=utf-8,${encodeURIComponent(script)}`)
const noop = () => {}
const { createApp } = createRenderer({ createElement: () => ({}), createText: () => ({}), createComment: () => ({}), setText: noop, setElementText: noop, patchProp: noop, insert: noop, remove: noop, parentNode: () => null, nextSibling: () => null })

test('narrow navigation uses the unified 767px breakpoint and does not overwrite the desktop preference', () => {
  let preference = '1'
  let listener
  let query
  const media = { matches: false, addEventListener: (_type, fn) => { listener = fn }, removeEventListener: (_type, fn) => { if (listener === fn) listener = undefined } }
  globalThis.window = { matchMedia: (q) => { query = q; return media }, localStorage: { getItem: () => preference, setItem: (_key, value) => { preference = value } } }
  let state
  const app = createApp({ setup() { state = useSidebarExpansion(); return () => h('div') } })
  app.mount({})
  assert.equal(query, '(max-width: 767px)')
  assert.equal(state.sidebarExpanded.value, true)
  listener({ matches: true })
  assert.equal(state.sidebarExpanded.value, false)
  state.toggleSidebar()
  assert.equal(state.sidebarExpanded.value, true)
  assert.equal(preference, '1')
  state.closeNarrowSidebar()
  assert.equal(state.sidebarExpanded.value, false)
  listener({ matches: false })
  assert.equal(state.sidebarExpanded.value, true)
  assert.equal(preference, '1')
  app.unmount()
  assert.equal(listener, undefined)
  delete globalThis.window
})

test('sidebarHovered stays true across overlapping shell swaps and resets when the last shell unmounts', () => {
  const media = { matches: false, addEventListener: () => {}, removeEventListener: () => {} }
  globalThis.window = { matchMedia: () => media, localStorage: { getItem: () => '0', setItem: () => {} } }
  let first
  let second
  const firstApp = createApp({ setup() { first = useSidebarExpansion(); return () => h('div') } })
  firstApp.mount({})
  first.sidebarHovered.value = true

  // Simulate router-view swap: incoming shell mounts before outgoing shell unmounts.
  const secondApp = createApp({ setup() { second = useSidebarExpansion(); return () => h('div') } })
  secondApp.mount({})
  assert.equal(second.sidebarHovered.value, true)

  firstApp.unmount()
  assert.equal(second.sidebarHovered.value, true)

  // Unmounting the last shell (e.g., Login) clears shared hover state.
  secondApp.unmount()
  let third
  const thirdApp = createApp({ setup() { third = useSidebarExpansion(); return () => h('div') } })
  thirdApp.mount({})
  assert.equal(third.sidebarHovered.value, false)
  thirdApp.unmount()
  delete globalThis.window
})

test('entering narrow viewport clears shared sidebarHovered', () => {
  let listener
  const media = { matches: false, addEventListener: (_type, fn) => { listener = fn }, removeEventListener: () => {} }
  globalThis.window = { matchMedia: () => media, localStorage: { getItem: () => '0', setItem: () => {} } }
  let state
  const app = createApp({ setup() { state = useSidebarExpansion(); return () => h('div') } })
  app.mount({})
  state.sidebarHovered.value = true
  listener({ matches: true })
  assert.equal(state.sidebarHovered.value, false)
  app.unmount()
  delete globalThis.window
})

test('useSidebarHoverOverlay manages enter/leave timers, blockers, and unmount cleanup', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  let hovered = false
  let blocked = false
  const asideEl = {
    querySelector: () => null,
    contains: () => false,
    matches: (sel) => sel === ':hover' && hovered,
  }
  const media = { matches: false, addEventListener: () => {}, removeEventListener: () => {} }
  globalThis.window = { matchMedia: () => media, localStorage: { getItem: () => '0', setItem: () => {} } }

  let overlay
  let expansion
  const app = createApp({
    setup() {
      expansion = useSidebarExpansion()
      overlay = useSidebarHoverOverlay({
        asideRef: () => asideEl,
        sidebarExpanded: expansion.sidebarExpanded,
        sidebarHovered: expansion.sidebarHovered,
        narrow: expansion.narrow,
        isBlocked: () => blocked,
      })
      return () => h('div')
    },
  })
  app.mount({})

  hovered = true
  overlay.onSidebarMouseEnter()
  assert.equal(expansion.sidebarHovered.value, false)
  t.mock.timers.tick(90)
  assert.equal(expansion.sidebarHovered.value, true)

  blocked = true
  hovered = false
  overlay.onSidebarMouseLeave()
  t.mock.timers.tick(150)
  assert.equal(expansion.sidebarHovered.value, true)

  blocked = false
  overlay.onSidebarMouseLeave()
  t.mock.timers.tick(150)
  assert.equal(expansion.sidebarHovered.value, false)

  // Unmounting cancels pending hover enter timer cleanly.
  hovered = true
  overlay.onSidebarMouseEnter()
  app.unmount()
  t.mock.timers.tick(90)
  assert.equal(expansion.sidebarHovered.value, false)
  delete globalThis.window
})

test('useMobileViewport tracks MOBILE_VIEWPORT_QUERY changes and removes listener on unmount', () => {
  let listener
  let query
  const media = {
    matches: false,
    addEventListener: (_type, fn) => { listener = fn },
    removeEventListener: (_type, fn) => { if (listener === fn) listener = undefined },
  }
  globalThis.window = { matchMedia: (q) => { query = q; return media } }
  let isMobile
  const app = createApp({ setup() { isMobile = useMobileViewport(); return () => h('div') } })
  app.mount({})
  assert.equal(query, MOBILE_VIEWPORT_QUERY)
  assert.equal(isMobile.value, false)
  listener({ matches: true })
  assert.equal(isMobile.value, true)
  listener({ matches: false })
  assert.equal(isMobile.value, false)
  app.unmount()
  assert.equal(listener, undefined)
  delete globalThis.window
})

test('useMobileDrawer does not steal focus from quick search on narrow Cmd/Ctrl+K', async () => {
  const focusOrder = []
  const searchInput = { id: 'search', focus: () => { focusOrder.push('search'); doc.activeElement = searchInput } }
  const closeButton = { id: 'close', focus: () => { focusOrder.push('close'); doc.activeElement = closeButton } }
  const triggerButton = { id: 'trigger', focus: () => { focusOrder.push('trigger'); doc.activeElement = triggerButton } }
  const aside = { contains: (node) => node === searchInput || node === closeButton }
  const doc = {
    activeElement: triggerButton,
    addEventListener: () => {},
    removeEventListener: () => {},
  }
  globalThis.document = doc
  const narrow = ref(true)
  const narrowExpanded = ref(false)
  const sidebarExpanded = computed(() => narrowExpanded.value)
  const app = createApp({
    setup() {
      useMobileDrawer({
        asideRef: () => aside,
        triggerRef: ref(triggerButton),
        closeButtonRef: ref(closeButton),
        narrow,
        sidebarExpanded,
        closeNarrowSidebar: () => { narrowExpanded.value = false },
      })
      return () => h('div')
    },
  })
  app.mount({})

  // Mirrors AppLayout's openSidebarQuickSearch: open drawer, await nextTick, focus input.
  narrowExpanded.value = true
  await nextTick()
  searchInput.focus()
  await nextTick()
  await nextTick()

  assert.deepEqual(focusOrder, ['search'])
  assert.equal(doc.activeElement, searchInput)
  app.unmount()
  delete globalThis.document
})

test('useMobileDrawer focuses close button on open, respects defaultPrevented Escape, and restores trigger focus', async () => {
  const listeners = new Map()
  const focusOrder = []
  const closeButton = { id: 'close', focus: () => { focusOrder.push('close'); doc.activeElement = closeButton } }
  const triggerButton = { id: 'trigger', focus: () => { focusOrder.push('trigger'); doc.activeElement = triggerButton } }
  const aside = { contains: (node) => node === closeButton }
  const doc = {
    activeElement: triggerButton,
    addEventListener: (type, fn) => { listeners.set(type, fn) },
    removeEventListener: (type, fn) => { if (listeners.get(type) === fn) listeners.delete(type) },
  }
  globalThis.document = doc
  const narrow = ref(true)
  const narrowExpanded = ref(false)
  const sidebarExpanded = computed(() => narrowExpanded.value)
  const app = createApp({
    setup() {
      useMobileDrawer({
        asideRef: () => aside,
        triggerRef: ref(triggerButton),
        closeButtonRef: ref(closeButton),
        narrow,
        sidebarExpanded,
        closeNarrowSidebar: () => { narrowExpanded.value = false },
      })
      return () => h('div')
    },
  })
  app.mount({})

  narrowExpanded.value = true
  await nextTick()
  await nextTick()
  assert.deepEqual(focusOrder, ['close'])

  // Already-prevented Escape (e.g. consumed by an open bottom sheet) leaves drawer open.
  const keydown = listeners.get('keydown')
  keydown({ key: 'Escape', defaultPrevented: true, preventDefault() {} })
  assert.equal(narrowExpanded.value, true)

  // Non-prevented Escape closes drawer and restores focus to trigger.
  let prevented = false
  keydown({ key: 'Escape', defaultPrevented: false, preventDefault() { prevented = true } })
  await nextTick()
  assert.equal(prevented, true)
  assert.equal(narrowExpanded.value, false)
  assert.equal(doc.activeElement, triggerButton)
  assert.deepEqual(focusOrder, ['close', 'trigger'])

  app.unmount()
  assert.equal(listeners.size, 0)
  delete globalThis.document
})

test('narrow breakpoint uses 767px and openNarrowSidebar / requestOpenShellNavigation coordinate open state', () => {
  const queries = []
  const media = { matches: true, addEventListener: () => {}, removeEventListener: () => {} }
  globalThis.window = {
    matchMedia: (q) => { queries.push(q); return media },
    localStorage: { getItem: () => '0', setItem: () => {} },
  }
  let state
  let navReq
  const app = createApp({
    setup() {
      state = useSidebarExpansion()
      navReq = useShellNavigationOpenRequest()
      return () => h('div')
    },
  })
  app.mount({})
  assert.ok(queries.includes('(max-width: 767px)'))
  assert.equal(state.sidebarExpanded.value, false)
  state.openNarrowSidebar()
  assert.equal(state.sidebarExpanded.value, true)
  state.closeNarrowSidebar()
  assert.equal(state.sidebarExpanded.value, false)
  const before = navReq.value
  requestOpenShellNavigation()
  assert.equal(navReq.value, before + 1)
  app.unmount()
  delete globalThis.window
})
