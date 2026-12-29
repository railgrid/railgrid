import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import * as vue from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadTS(file) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  const require = name => {
    if (name === 'vue') return vue
    throw new Error(`unexpected import ${name}`)
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, require)
  return mod.exports
}

const { computeHoverDetailCardStyle, parseHoverDetailTable } = await loadTS('hoverDetailCard.ts')
const { useHoverDetailCard } = await loadTS('useHoverDetailCard.ts')
const cardSource = await readFile(path.join(here, 'AIHoverDetailCard.vue'), 'utf8')
const composerSource = await readFile(path.join(here, 'AIConversationComposer.vue'), 'utf8')

test('computeHoverDetailCardStyle anchors above trigger when room exists and flips below near top edge', () => {
  const above = computeHoverDetailCardStyle(
    { top: 420, bottom: 444, left: 160, right: 240 },
    { width: 1200, height: 800 },
  )
  assert.deepEqual(above, {
    left: '160px',
    bottom: '388px',
    width: '340px',
    maxWidth: 'calc(100vw - 20px)',
    maxHeight: '320px',
  })

  const flipped = computeHoverDetailCardStyle(
    { top: 32, bottom: 56, left: 160, right: 240 },
    { width: 1200, height: 800 },
  )
  assert.deepEqual(flipped, {
    left: '160px',
    top: '64px',
    width: '340px',
    maxWidth: 'calc(100vw - 20px)',
    maxHeight: '320px',
  })
})

test('computeHoverDetailCardStyle clamps maxHeight to available space above or below', () => {
  const tightAbove = computeHoverDetailCardStyle(
    { top: 200, bottom: 720, left: 120, right: 240 },
    { width: 1200, height: 800 },
  )
  assert.equal(tightAbove.bottom, '608px')
  assert.equal(tightAbove.maxHeight, '182px')

  const tightBelow = computeHoverDetailCardStyle(
    { top: 40, bottom: 580, left: 120, right: 240 },
    { width: 1200, height: 800 },
  )
  assert.equal(tightBelow.top, '588px')
  assert.equal(tightBelow.maxHeight, '202px')
})

test('computeHoverDetailCardStyle clamps horizontal position and width on narrow viewports', () => {
  const rightClamped = computeHoverDetailCardStyle(
    { top: 420, bottom: 444, left: 1080, right: 1180 },
    { width: 1200, height: 800 },
  )
  assert.equal(rightClamped.left, '850px')
  assert.equal(rightClamped.width, '340px')

  const narrowViewport = computeHoverDetailCardStyle(
    { top: 300, bottom: 320, left: 40, right: 120 },
    { width: 320, height: 640 },
  )
  assert.equal(narrowViewport.left, '10px')
  assert.equal(narrowViewport.width, '300px')
})

test('useHoverDetailCard handles delayed open, focus open, cancelClose, disconnected anchors, and disabled gating', async () => {
  const enabled = { value: true }
  const hover = useHoverDetailCard({ openDelayMs: 15, closeDelayMs: 15, isEnabled: () => enabled.value })
  const rect = { top: 100, bottom: 120, left: 50, right: 140 }
  const anchor = { isConnected: true, getBoundingClientRect: () => rect }

  hover.scheduleOpen('skill-a', anchor)
  assert.equal(hover.state.value, null)
  await new Promise(resolve => setTimeout(resolve, 25))
  assert.deepEqual(hover.state.value, { payload: 'skill-a', rect })

  hover.scheduleClose()
  await new Promise(resolve => setTimeout(resolve, 5))
  hover.cancelClose()
  await new Promise(resolve => setTimeout(resolve, 20))
  assert.deepEqual(hover.state.value, { payload: 'skill-a', rect })

  hover.scheduleClose()
  await new Promise(resolve => setTimeout(resolve, 25))
  assert.equal(hover.state.value, null)

  hover.scheduleOpen('skill-b', { isConnected: false, getBoundingClientRect: () => rect })
  await new Promise(resolve => setTimeout(resolve, 25))
  assert.equal(hover.state.value, null)

  hover.openNow('skill-c', anchor)
  assert.deepEqual(hover.state.value, { payload: 'skill-c', rect })
  hover.close()
  assert.equal(hover.state.value, null)

  enabled.value = false
  hover.openNow('skill-d', anchor)
  assert.equal(hover.state.value, null)
})

test('AIHoverDetailCard and AIConversationComposer wire hover detail card for skill chips', () => {
  assert.match(cardSource, /class="k-ai-hover-detail-card"/)
  assert.match(cardSource, /role="region"/)
  assert.match(cardSource, /addEventListener\('resize', onWindowResize\)/)
  assert.match(cardSource, /@focusin="emit\('focusin'\)"/)
  assert.match(cardSource, /@focusout="onPanelFocusOut"/)
  assert.match(cardSource, /data-testid="hover-detail-action"/)
  assert.match(cardSource, /<ExternalLink/)
  assert.match(composerSource, /useHoverDetailCard/)
  assert.match(composerSource, /function removeChip\([^)]*\) \{\s*skillHover\.close\(\)/)
  assert.match(composerSource, /function renderParts\([\s\S]*?\) \{\s*skillHover\.close\(\)/)
  assert.match(composerSource, /<AIHoverDetailCard/)
  assert.match(composerSource, /test-id="composer-skill-hover-card"/)
  assert.match(composerSource, /@mouseover="handleEditorMouseOver"/)
  assert.match(composerSource, /openSkill: \[skillID: string\]/)
})

test('parseHoverDetailTable parses bounded TSV matrices and rejects prose, indented code, or single-column text', () => {
  assert.equal(parseHoverDetailTable(''), null)
  assert.equal(parseHoverDetailTable('Plain quoted paragraph\nSecond line'), null)
  assert.equal(parseHoverDetailTable('Single\nColumn'), null)
  assert.equal(parseHoverDetailTable('\tconst x = 1'), null)
  assert.equal(parseHoverDetailTable('\tconst x = 1\n\treturn x'), null)
  assert.equal(parseHoverDetailTable('Line one\nLine two\nLine\twith stray tab\nLine four'), null)

  assert.deepEqual(
    parseHoverDetailTable('Q1\tQ2\tQ3\n$10\t$20\n\n$30\t$40\t$50'),
    [
      ['Q1', 'Q2', 'Q3'],
      ['$10', '$20', ''],
      ['$30', '$40', '$50'],
    ],
  )

  // Empty top-left corner cell stays aligned.
  assert.deepEqual(
    parseHoverDetailTable('\tQ1\tQ2\nNew ARR\t$10\t$20'),
    [
      ['', 'Q1', 'Q2'],
      ['New ARR', '$10', '$20'],
    ],
  )

  // Single-row TSV selection parses cleanly.
  assert.deepEqual(parseHoverDetailTable('108%\t112%\t116%'), [['108%', '112%', '116%']])

  const huge = Array.from({ length: 30 }, (_, r) =>
    Array.from({ length: 15 }, (_, c) => `R${r}C${c}`).join('\t'),
  ).join('\n')
  const parsedHuge = parseHoverDetailTable(huge)
  assert.equal(parsedHuge.length, 25)
  assert.equal(parsedHuge[0].length, 12)
  assert.match(cardSource, /data-testid="hover-detail-table"/)
  assert.match(cardSource, /parseHoverDetailTable/)
})
