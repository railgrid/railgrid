import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'

const source = readFileSync(new URL('./overlayResize.ts', import.meta.url), 'utf8')
const js = ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText
const mod = { exports: {} }
new Function('module', 'exports', js)(mod, mod.exports)
const { maxSidePanelWidth, resizeSidePanel } = mod.exports

test('maxSidePanelWidth respects desktop margins and narrow viewports', () => {
  assert.equal(maxSidePanelWidth(1440, 240), 720)
  assert.equal(maxSidePanelWidth(960, 56), 542.4)
  assert.equal(maxSidePanelWidth(640, 56), 584)
})

test('resizeSidePanel clamps desktop width between 320px and 60% / available-360px', () => {
  // 1440px viewport with 240px nav -> available = 1200 -> max = min(720, 840) = 720
  assert.equal(resizeSidePanel(440, 0, 1440, 240), 440)
  assert.equal(resizeSidePanel(440, 200, 1440, 240), 320)
  assert.equal(resizeSidePanel(440, -500, 1440, 240), 720)
})

test('resizeSidePanel fills remaining width on narrow (<768px) viewports', () => {
  assert.equal(resizeSidePanel(440, 0, 640, 56), 584)
  assert.equal(resizeSidePanel(440, 100, 390, 0), 390)
})
