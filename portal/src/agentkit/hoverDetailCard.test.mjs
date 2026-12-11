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
  const require = name => {
    throw new Error(`unexpected import ${name}`)
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, require)
  return mod.exports
}

const { computeHoverDetailCardStyle } = await loadTS('hoverDetailCard.ts')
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
  })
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

test('AIHoverDetailCard and AIConversationComposer wire hover detail card for skill chips', () => {
  assert.match(cardSource, /class="k-ai-hover-detail-card"/)
  assert.match(cardSource, /data-testid="hover-detail-action"/)
  assert.match(cardSource, /<ExternalLink/)
  assert.match(composerSource, /<AIHoverDetailCard/)
  assert.match(composerSource, /test-id="composer-skill-hover-card"/)
  assert.match(composerSource, /@mouseover="handleEditorMouseOver"/)
  assert.match(composerSource, /openSkill: \[skillID: string\]/)
})
