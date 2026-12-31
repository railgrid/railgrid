import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import { computed, nextTick, ref, watch } from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)

function loadWorkbenchChrome(source) {
  const provided = new Map()
  const agentThreadReturnCalls = []
  const stripped = source
    .replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
    .replace(/\bexport\s+(?=(?:interface|type)\b)/g, '')
    .replace(/\bexport\s+(?=(?:function|const)\b)/g, '')
  const { outputText } = ts.transpileModule(stripped, {
    compilerOptions: { target: ts.ScriptTarget.ES2022 },
  })
  const exports = new Function(
    'computed', 'inject', 'provide', 'toValue', 'provideAgentThreadReturn',
    `${outputText}
    return { mountedDocks, openDockForPage, dockButtons, provideDockButtons, useDockButtons, provideShellNavigation, useShellNavigation, provideWorkbenchChrome }`,
  )(
    computed,
    (key, fallback = null) => (provided.has(key) ? provided.get(key) : fallback),
    (key, value) => provided.set(key, value),
    (value) => (typeof value === 'function' ? value() : value && typeof value === 'object' && 'value' in value ? value.value : value),
    (getter) => { agentThreadReturnCalls.push(getter) },
  )
  return { ...exports, agentThreadReturnCalls }
}

function mountWorkbenchHeader(source, {
  props = {},
  slots = {},
  threadReturn = undefined,
  docks = [],
  injectedOpenNav = undefined,
} = {}) {
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const stripped = script
    .replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
    .replace(/defineExpose\([\s\S]*?\)\n?/, '')
  const { outputText } = ts.transpileModule(stripped, {
    compilerOptions: { target: ts.ScriptTarget.ES2022 },
  })
  const fullProps = {
    title: '',
    backLabel: '',
    backHref: '#',
    backDisabled: false,
    beforeThreadReturn: undefined,
    editableTitle: false,
    titleEditMode: 'inline',
    titleLabel: undefined,
    titlePlaceholder: undefined,
    primaryLabel: '',
    primaryIcon: undefined,
    primaryDisabled: false,
    primaryExpanded: undefined,
    primaryAriaLabel: undefined,
    overflowItems: [],
    overflowLabel: 'More actions',
    dockSubject: 'item',
    mobileNav: 'auto',
    openNavigation: undefined,
    compact: undefined,
    focusMode: false,
    ariaLabel: undefined,
    ...props,
  }
  const threadReturnRef = ref(threadReturn)
  const docksRef = ref(docks)
  const injectedNavRef = ref(injectedOpenNav)
  const emitted = []
  const focused = []
  const mountedHooks = []
  const unmountHooks = []

  const bindings = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'useSlots', 'watch',
    'PanelLeftOpen', 'ActionMenu', 'useProvidedAgentThreadReturn', 'ResourceBackLink', 'useDockButtons', 'useShellNavigation',
    'withDefaults', 'defineProps', 'defineEmits',
    `${outputText}
    return {
      editing, draftTitle, observedCompact, titleInput, titleButton,
      showBackLink, showMobileNav, effectiveCompact, showStartDivider, hasTitleSection, resolvedOpenNav,
      startEditing, commitTitle, cancelTitle, handleTitleKeydown,
    }`,
  )(
    computed,
    nextTick,
    (fn) => unmountHooks.push(fn),
    (fn) => mountedHooks.push(fn),
    ref,
    () => slots,
    watch,
    {},
    {},
    () => threadReturnRef,
    {},
    () => docksRef,
    () => injectedNavRef,
    () => fullProps,
    () => fullProps,
    () => (event, ...args) => emitted.push({ event, args }),
  )

  bindings.titleInput.value = { focus: () => focused.push('input'), select: () => focused.push('select') }
  bindings.titleButton.value = { focus: () => focused.push('button') }
  return { ...bindings, emitted, focused, threadReturnRef, docksRef, injectedNavRef, mountedHooks, unmountHooks }
}

test('workbenchChrome lists other mounted docks and provides threadReturn, docks, and mobile nav', async () => {
  const source = await readFile(path.join(here, 'workbenchChrome.ts'), 'utf8')
  const chrome = loadWorkbenchChrome(source)

  const opened = []
  const ctx = {
    addon: 'studio',
    docks: () => [
      { addon: 'studio', displayName: 'Studio' },
      { addon: 'agents', displayName: 'Chat' },
      { addon: 'notes', displayName: '' },
    ],
    openDock: (addon, payload) => opened.push({ addon, payload }),
    openNavigation: () => 'opened',
    agentThreadReturn: { href: '/t', navigate: () => {}, claim: () => {} },
  }

  const buttons = chrome.dockButtons(ctx)
  assert.deepEqual(buttons.map(b => ({ addon: b.addon, displayName: b.displayName })), [
    { addon: 'agents', displayName: 'Chat' },
    { addon: 'notes', displayName: 'notes' },
  ])
  buttons[0].open()
  assert.deepEqual(opened, [{ addon: 'agents', payload: {} }])

  assert.deepEqual(chrome.dockButtons(null), [])
  assert.deepEqual(chrome.dockButtons({ addon: 'studio' }), [])

  chrome.provideWorkbenchChrome(() => ctx)
  assert.equal(chrome.useDockButtons().value.length, 2)
  assert.equal(chrome.useShellNavigation().value(), 'opened')
  assert.equal(chrome.agentThreadReturnCalls.length, 1)
  assert.equal(chrome.agentThreadReturnCalls[0](), ctx.agentThreadReturn)
})

test('WorkbenchHeader emits back with no event payload and handles mobileNav, threadReturn, title editing, and focusMode', async () => {
  const source = await readFile(path.join(here, 'WorkbenchHeader.vue'), 'utf8')

  // Guard the ResourceBackLink @back contract: zero arguments emitted.
  assert.match(source, /back:\s*\[\]/)
  assert.match(source, /@back="emit\('back'\)"/)
  assert.match(source, /'k-workbench-header-wrap--focus':\s*focusMode/)
  assert.match(source, /:inert="focusMode \|\| undefined"/)
  assert.match(source, /:aria-hidden="focusMode \? 'true' : undefined"/)

  // Top-level workbench (no backLabel): mobileNav auto shows drawer button,
  // and back link stays hidden until agentThreadReturn arrives.
  const openNav = () => {}
  const studio = mountWorkbenchHeader(source, {
    props: { title: 'Launch Reel', editableTitle: true },
    injectedOpenNav: openNav,
  })
  assert.equal(studio.showMobileNav.value, true)
  assert.equal(studio.showBackLink.value, false)
  assert.equal(studio.resolvedOpenNav.value, openNav)

  studio.threadReturnRef.value = { href: '/threads/1', navigate: () => {}, claim: () => {} }
  assert.equal(studio.showBackLink.value, true)
  assert.equal(studio.showStartDivider.value, true)

  // Sub-route editor (with backLabel): auto hides mobileNav; always shows it; never hides it.
  const editor = mountWorkbenchHeader(source, {
    props: { title: 'Spec', backLabel: 'Documents', mobileNav: 'auto' },
    injectedOpenNav: openNav,
  })
  assert.equal(editor.showMobileNav.value, false)
  assert.equal(editor.showBackLink.value, true)

  const editorAlways = mountWorkbenchHeader(source, {
    props: { title: 'Spec', backLabel: 'Documents', mobileNav: 'always' },
    injectedOpenNav: openNav,
  })
  assert.equal(editorAlways.showMobileNav.value, true)

  const studioNever = mountWorkbenchHeader(source, {
    props: { title: 'Studio', mobileNav: 'never' },
    injectedOpenNav: openNav,
  })
  assert.equal(studioNever.showMobileNav.value, false)

  // Inline title edit commits trimmed rename on Enter and reverts on Escape.
  studio.startEditing()
  assert.equal(studio.editing.value, true)
  await nextTick()
  assert.deepEqual(studio.focused, ['input', 'select'])

  studio.draftTitle.value = '  Launch Reel v2  '
  studio.handleTitleKeydown({ key: 'Enter', preventDefault: () => {} })
  assert.equal(studio.editing.value, false)
  assert.deepEqual(studio.emitted, [{ event: 'rename', args: ['Launch Reel v2'] }])

  studio.startEditing()
  studio.draftTitle.value = 'Canceled'
  studio.handleTitleKeydown({ key: 'Escape', preventDefault: () => {} })
  assert.equal(studio.editing.value, false)
  assert.equal(studio.draftTitle.value, 'Launch Reel')
  assert.equal(studio.emitted.length, 1)

  // External title edit mode delegates to editTitle event.
  const ext = mountWorkbenchHeader(source, {
    props: { title: 'Doc', editableTitle: true, titleEditMode: 'external' },
  })
  ext.startEditing()
  assert.equal(ext.editing.value, false)
  assert.deepEqual(ext.emitted, [{ event: 'editTitle', args: [] }])
})

test('railgrid-ui.css hides mobile nav trigger on desktop above .k-tool-btn and aligns primary CTA to 32px', async () => {
  const css = await readFile(path.resolve(here, '../assets/railgrid-ui.css'), 'utf8')
  assert.match(
    css,
    /@media\s*\(min-width:\s*768px\)\s*\{[^}]*\.k-workbench-header__nav\.k-tool-btn\s*\{[^}]*display:\s*none;/s,
    'expected @media (min-width: 768px) to hide .k-workbench-header__nav.k-tool-btn so .k-tool-btn cannot override it',
  )
  assert.match(
    css,
    /\.k-workbench-header__primary[\s\S]*?block-size:\s*32px;/,
    'expected .k-workbench-header__primary to align to block-size: 32px for a 48px workbench header',
  )
  assert.doesNotMatch(
    css,
    /\.k-save-status--accent\b/,
    'expected unused .k-save-status--accent rule to be removed',
  )
})

test('WorkbenchHeader hides mobileNav=auto when threadReturn shows back link and falls back for empty editableTitle', async () => {
  const source = await readFile(path.join(here, 'WorkbenchHeader.vue'), 'utf8')
  const openNav = () => {}

  const autoWithThreadReturn = mountWorkbenchHeader(source, {
    props: { title: 'Studio', mobileNav: 'auto', editableTitle: true },
    threadReturn: '/org/ws/addons/agents/threads/1',
    injectedOpenNav: openNav,
  })
  assert.equal(autoWithThreadReturn.showBackLink.value, true)
  assert.equal(autoWithThreadReturn.showMobileNav.value, false)

  const alwaysWithThreadReturn = mountWorkbenchHeader(source, {
    props: { title: 'Studio', mobileNav: 'always' },
    threadReturn: '/org/ws/addons/agents/threads/1',
    injectedOpenNav: openNav,
  })
  assert.equal(alwaysWithThreadReturn.showMobileNav.value, true)

  const untitledEditable = mountWorkbenchHeader(source, {
    props: { title: '', editableTitle: true, titlePlaceholder: 'Untitled doc' },
  })
  assert.equal(untitledEditable.hasTitleSection.value, true)
  assert.match(source, /\{\{\s*title\s*\|\|\s*titlePlaceholder\s*\|\|\s*'Untitled'\s*\}\}/)
  assert.match(source, /k-workbench-header__title--placeholder/)
})

test('workbenchChrome exports shared mountedDocks and openDockForPage helpers', async () => {
  const source = await readFile(path.join(here, 'workbenchChrome.ts'), 'utf8')
  const chrome = loadWorkbenchChrome(source)
  const opened = []
  const docks = chrome.mountedDocks({
    addon: 'agents',
    docks: () => [
      { addon: 'agents', displayName: 'Agents' },
      { addon: '', displayName: 'Ignored' },
      { addon: 'notes', displayName: '' },
    ],
  })
  assert.deepEqual(docks, [{ addon: 'notes', displayName: 'notes' }])
  chrome.openDockForPage({ openDock: (a, p) => opened.push({ a, p }) }, 'notes')
  assert.deepEqual(opened, [{ a: 'notes', p: {} }])
})
