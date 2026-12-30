import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadTS(file) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  const require = (name) => {
    if (name === './composer') return composer
    throw new Error(`unexpected import ${name}`)
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, require)
  return mod.exports
}

const composer = await loadTS('composer.ts')
const textSelection = await loadTS('textSelection.ts')
const selectionMenuSource = await readFile(path.join(here, 'AITextSelectionMenu.vue'), 'utf8')
const composerSource = await readFile(path.join(here, 'AIConversationComposer.vue'), 'utf8')
const cssSource = await readFile(path.join(here, 'agent-ui.css'), 'utf8')

function fakeElement({
  closestMap = {},
  intersects = [],
} = {}) {
  const el = {
    nodeType: 1,
    closest(selector) {
      return Object.prototype.hasOwnProperty.call(closestMap, selector) ? closestMap[selector] : null
    },
    contains(other) {
      return this === other || Boolean(other?.parentElement && this.contains(other.parentElement))
    },
    querySelectorAll() {
      return intersects
    },
  }
  return el
}

test('formatAgentKitQuoteLabel collapses whitespace and truncates cleanly by code points', () => {
  assert.equal(composer.formatAgentKitQuoteLabel('   hello\n\tworld  '), 'hello world')
  assert.equal(composer.formatAgentKitQuoteLabel('   '), '')
  assert.equal(composer.formatAgentKitQuoteLabel('abcdef', 6), 'abcdef')
  assert.equal(composer.formatAgentKitQuoteLabel('abcdefg', 6), 'abcde…')
})

test('isMacPlatform and selectionShortcutLabel return OS-appropriate shortcut labels', () => {
  assert.equal(textSelection.isMacPlatform({ platform: 'MacIntel' }), true)
  assert.equal(textSelection.isMacPlatform({ platform: 'Linux x86_64' }), false)
  assert.equal(textSelection.isMacPlatform({ userAgentData: { platform: 'macOS' } }), true)
  assert.equal(textSelection.selectionShortcutLabel('L', true), '⌘L')
  assert.equal(textSelection.selectionShortcutLabel('E', true), '⌘E')
  assert.equal(textSelection.selectionShortcutLabel('L', false), 'Ctrl+L')
  assert.equal(textSelection.selectionShortcutLabel('E', false), 'Ctrl+E')
})

test('extractSelectedQuoteText accepts selection within single assistant quote source and strips code-copy buttons', () => {
  const sourceEl = fakeElement({
    closestMap: {},
  })
  sourceEl.closest = (selector) => (selector === '[data-quote-source="assistant"]' ? sourceEl : null)

  const textNode = {
    nodeType: 3,
    parentElement: fakeElement({
      closestMap: { '[data-quote-source="assistant"]': sourceEl },
    }),
  }
  const container = {
    contains(node) {
      return node === textNode.parentElement || node === sourceEl
    },
  }
  const range = {
    startContainer: textNode,
    endContainer: textNode,
    intersectsNode: () => false,
    getClientRects: () => [{ left: 120, top: 200, right: 320, bottom: 220, width: 200, height: 20 }],
  }
  const selection = {
    isCollapsed: false,
    rangeCount: 1,
    getRangeAt: () => range,
    toString: () => '  Host-managed Antigravity auth  ',
  }

  assert.deepEqual(textSelection.extractSelectedQuoteText(selection, container), {
    text: 'Host-managed Antigravity auth',
    rect: { left: 120, top: 200, right: 320, bottom: 220, width: 200, height: 20 },
  })

  // Clone-and-strip path when selection intersects a code-copy button.
  const copyBtn = {
    parentNode: { removeChild(child) { this.removed = child } },
  }
  sourceEl.querySelectorAll = () => [copyBtn]
  const fragment = {
    textContent: 'echo hello',
    querySelectorAll: () => [copyBtn],
  }
  const rangeWithCopy = {
    ...range,
    intersectsNode: (node) => node === copyBtn,
    cloneContents: () => fragment,
  }
  assert.equal(
    textSelection.extractSelectedQuoteText({ ...selection, getRangeAt: () => rangeWithCopy }, container)?.text,
    'echo hello',
  )
  assert.equal(copyBtn.parentNode.removed, copyBtn)
})

test('extractSelectedQuoteText rejects collapsed, cross-message, outside-container, and interactive selections', () => {
  const sourceA = fakeElement()
  const sourceB = fakeElement()
  const nodeA = fakeElement({ closestMap: { '[data-quote-source="assistant"]': sourceA } })
  const nodeB = fakeElement({ closestMap: { '[data-quote-source="assistant"]': sourceB } })
  const container = { contains: () => true }
  const validRect = () => [{ left: 20, top: 30, right: 80, bottom: 50, width: 60, height: 20 }]

  // Collapsed
  assert.equal(textSelection.extractSelectedQuoteText({ isCollapsed: true, rangeCount: 1 }, container), null)

  // Cross-message selection
  assert.equal(
    textSelection.extractSelectedQuoteText({
      isCollapsed: false,
      rangeCount: 1,
      getRangeAt: () => ({ startContainer: nodeA, endContainer: nodeB, getClientRects: validRect }),
      toString: () => 'crossed',
    }, container),
    null,
  )

  // Interactive button selection
  const insideButton = fakeElement({
    closestMap: {
      'button, input, textarea, select, [contenteditable="true"], .agents-code-copy, .k-ai-code-header, .k-ai-mermaid__header': {},
      '[data-quote-source="assistant"]': sourceA,
    },
  })
  assert.equal(
    textSelection.extractSelectedQuoteText({
      isCollapsed: false,
      rangeCount: 1,
      getRangeAt: () => ({ startContainer: insideButton, endContainer: insideButton, getClientRects: validRect }),
      toString: () => 'Copy',
    }, container),
    null,
  )
})

test('computeSelectionMenuPosition centers below, flips above near bottom, and hides when scrolled out of bounds', () => {
  const menu = { width: 220, height: 34 }
  const viewport = { width: 1000, height: 700 }
  const bounds = { left: 100, top: 80, right: 900, bottom: 650, width: 800, height: 570 }

  assert.deepEqual(
    textSelection.computeSelectionMenuPosition(
      { left: 300, top: 200, right: 400, bottom: 220, width: 100, height: 20 },
      menu,
      viewport,
      bounds,
    ),
    { left: 240, top: 228, visible: true },
  )

  // Near bottom -> flip above selection.
  assert.deepEqual(
    textSelection.computeSelectionMenuPosition(
      { left: 300, top: 615, right: 400, bottom: 635, width: 100, height: 20 },
      menu,
      viewport,
      bounds,
    ),
    { left: 240, top: 573, visible: true },
  )

  // Scrolled above container -> hidden.
  assert.deepEqual(
    textSelection.computeSelectionMenuPosition(
      { left: 300, top: 20, right: 400, bottom: 40, width: 100, height: 20 },
      menu,
      viewport,
      bounds,
    ),
    { left: 0, top: 0, visible: false },
  )
})

test('selectionMenuShortcutAction and shouldRefreshSelectionOnKeyUp enforce active selection and modifier rules', () => {
  const opts = { active: true, canQuote: true, canSideQuestion: true }

  assert.equal(textSelection.selectionMenuShortcutAction({ key: 'Escape' }, { ...opts, active: false }), null)
  assert.equal(textSelection.selectionMenuShortcutAction({ key: 'l', metaKey: true }, { ...opts, active: false }), null)
  assert.equal(textSelection.selectionMenuShortcutAction({ key: 'e', ctrlKey: true }, { ...opts, active: false }), null)

  assert.equal(textSelection.selectionMenuShortcutAction({ key: 'Escape' }, opts), 'dismiss')
  assert.equal(textSelection.selectionMenuShortcutAction({ key: 'l', metaKey: true }, opts), 'quote')
  assert.equal(textSelection.selectionMenuShortcutAction({ key: 'L', ctrlKey: true }, opts), 'quote')
  assert.equal(textSelection.selectionMenuShortcutAction({ key: 'l', metaKey: true }, { ...opts, canQuote: false }), null)

  assert.equal(textSelection.selectionMenuShortcutAction({ key: 'e', metaKey: true }, opts), 'side-question')
  assert.equal(textSelection.selectionMenuShortcutAction({ key: 'E', ctrlKey: true }, opts), 'side-question')
  assert.equal(textSelection.selectionMenuShortcutAction({ key: 'e', ctrlKey: true }, { ...opts, canSideQuestion: false }), null)

  assert.equal(textSelection.selectionMenuShortcutAction({ key: 'l', metaKey: true, shiftKey: true }, opts), null)
  assert.equal(textSelection.selectionMenuShortcutAction({ key: 'e', ctrlKey: true, altKey: true }, opts), null)
  assert.equal(textSelection.selectionMenuShortcutAction({ key: 'l' }, opts), null)

  assert.equal(textSelection.shouldRefreshSelectionOnKeyUp({ key: 'Escape', shiftKey: true }), false)
  assert.equal(textSelection.shouldRefreshSelectionOnKeyUp({ key: 'Shift' }), true)
  assert.equal(textSelection.shouldRefreshSelectionOnKeyUp({ key: 'ArrowRight', shiftKey: true }), true)
  assert.equal(textSelection.shouldRefreshSelectionOnKeyUp({ key: 'a', metaKey: true }), true)
  assert.equal(textSelection.shouldRefreshSelectionOnKeyUp({ key: 'A', ctrlKey: true }), true)
  assert.equal(textSelection.shouldRefreshSelectionOnKeyUp({ key: 'a', ctrlKey: true, altKey: true }), false)
  assert.equal(textSelection.shouldRefreshSelectionOnKeyUp({ key: 'a' }), false)
})

test('AITextSelectionMenu and AIConversationComposer wire Quote and Side Question contracts', () => {
  assert.match(selectionMenuSource, /@mousedown\.prevent/)
  assert.match(selectionMenuSource, /data-testid="text-selection-menu"/)
  assert.match(selectionMenuSource, /data-testid="selection-quote-btn"/)
  assert.match(selectionMenuSource, /data-testid="selection-side-question-btn"/)
  assert.match(selectionMenuSource, /selectionMenuShortcutAction\(/)
  assert.match(selectionMenuSource, /shouldRefreshSelectionOnKeyUp\(/)
  assert.match(selectionMenuSource, /onMounted\(\(\) =>/)
  assert.match(selectionMenuSource, /cancelAnimationFrame/)

  assert.match(composerSource, /function insertQuote\(rawQuote: string \| AgentKitQuoteInput\): boolean/)
  assert.match(composerSource, /const preservedRange = savedSelection\.value\?\.cloneRange\(\) \?\? null/)
  assert.match(composerSource, /assistant-composer-chip assistant-composer-chip--quote/)
  assert.match(composerSource, /insertQuote,/)
  assert.match(composerSource, /isSameAgentKitQuote/)
  assert.match(composerSource, /sanitizeAgentKitQuotePart/)

  assert.match(cssSource, /\.assistant-composer-chip--quote\s*\{/)
  assert.match(cssSource, /\.k-ai-selection-menu\s*\{/)
})
