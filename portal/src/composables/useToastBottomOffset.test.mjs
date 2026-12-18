import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'

const source = readFileSync(new URL('./useToastBottomOffset.ts', import.meta.url), 'utf8')
const js = ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText
const mod = { exports: {} }
new Function('module', 'exports', js)(mod, mod.exports)
const {
  toastBottomOffsetPx,
  toastTopOffsetPx,
  toastRightOffsetCss,
  MINIMIZED_TERMINAL_HEIGHT_PX,
  TOAST_EDGE_GAP_PX,
} = mod.exports

test('toastBottomOffsetPx accounts for bottom nav and terminal dock states', () => {
  assert.equal(toastBottomOffsetPx('44px'), 44 + TOAST_EDGE_GAP_PX)

  assert.equal(toastBottomOffsetPx({
    navigationBottom: '44px',
    terminalVisible: true,
    terminalSessionCount: 1,
    terminalHeight: 280,
    terminalMinimized: false,
    terminalFullscreen: false,
  }), 44 + 280 + TOAST_EDGE_GAP_PX)

  assert.equal(toastBottomOffsetPx({
    navigationBottom: '0px',
    terminalVisible: true,
    terminalSessionCount: 1,
    terminalHeight: 280,
    terminalMinimized: true,
    terminalFullscreen: false,
  }), MINIMIZED_TERMINAL_HEIGHT_PX + TOAST_EDGE_GAP_PX)

  assert.equal(toastBottomOffsetPx({
    navigationBottom: '0px',
    terminalVisible: true,
    terminalSessionCount: 1,
    terminalHeight: 280,
    terminalMinimized: false,
    terminalFullscreen: true,
  }), TOAST_EDGE_GAP_PX)

  assert.equal(toastBottomOffsetPx({
    navigationBottom: '0px',
    terminalVisible: true,
    terminalSessionCount: 0,
    terminalHeight: 280,
    terminalMinimized: false,
    terminalFullscreen: false,
  }), TOAST_EDGE_GAP_PX)
})

test('toastTopOffsetPx accounts for top navigation inset and ignores invalid values', () => {
  assert.equal(toastTopOffsetPx('0px'), TOAST_EDGE_GAP_PX)
  assert.equal(toastTopOffsetPx('44px'), 44 + TOAST_EDGE_GAP_PX)
  assert.equal(toastTopOffsetPx('-12px'), TOAST_EDGE_GAP_PX)
  assert.equal(toastTopOffsetPx('not-a-length'), TOAST_EDGE_GAP_PX)
})

test('toastRightOffsetCss handles px, rem, calc sums, and fails closed', () => {
  assert.equal(toastRightOffsetCss('0px'), `${TOAST_EDGE_GAP_PX}px`)
  assert.equal(toastRightOffsetCss('0rem'), `${TOAST_EDGE_GAP_PX}px`)
  assert.equal(toastRightOffsetCss('3.5rem'), `calc(${TOAST_EDGE_GAP_PX}px + 3.5rem)`)
  assert.equal(toastRightOffsetCss('15rem'), `calc(${TOAST_EDGE_GAP_PX}px + 15rem)`)
  assert.equal(toastRightOffsetCss('56px'), `${56 + TOAST_EDGE_GAP_PX}px`)
  assert.equal(toastRightOffsetCss('calc(0px + 440px)'), `${TOAST_EDGE_GAP_PX + 440}px`)
  assert.equal(toastRightOffsetCss('calc(3.5rem + 440px)'), `calc(${TOAST_EDGE_GAP_PX + 440}px + 3.5rem)`)
  assert.equal(toastRightOffsetCss('calc(15rem + 440px)'), `calc(${TOAST_EDGE_GAP_PX + 440}px + 15rem)`)
  assert.equal(toastRightOffsetCss('calc(0px + 0px)'), `${TOAST_EDGE_GAP_PX}px`)
  assert.equal(toastRightOffsetCss('-10px'), `${TOAST_EDGE_GAP_PX}px`)
  assert.equal(toastRightOffsetCss('-2rem'), `${TOAST_EDGE_GAP_PX}px`)
  assert.equal(toastRightOffsetCss('auto'), `${TOAST_EDGE_GAP_PX}px`)
  assert.equal(toastRightOffsetCss('calc(-5px + 440px)'), `${TOAST_EDGE_GAP_PX}px`)
  assert.equal(toastRightOffsetCss('calc(100% + 10px)'), `${TOAST_EDGE_GAP_PX}px`)
})

test('railgrid-ui.css anchors toast hosts to top-right and animates downward', () => {
  const css = readFileSync(new URL('../assets/railgrid-ui.css', import.meta.url), 'utf8')
  const hostRule = css.match(/\.k-toast-host\s*\{[\s\S]*?\}/)?.[0] ?? ''
  const legacyRule = css.match(/#k-toasts\s*\{[\s\S]*?\}/)?.[0] ?? ''

  assert.match(hostRule, /inset-block-start:\s*calc\(var\(--k-toast-top-offset,\s*16px\)\s*\+\s*env\(safe-area-inset-top,\s*0px\)\)/)
  assert.match(hostRule, /inset-inline-end:\s*calc\(var\(--k-toast-right-offset,\s*16px\)\s*\+\s*env\(safe-area-inset-right,\s*0px\)\)/)
  assert.match(hostRule, /inline-size:\s*min\(420px,\s*calc\(100vw - var\(--k-toast-right-offset,\s*16px\) - 16px - env\(safe-area-inset-right,\s*0px\) - env\(safe-area-inset-left,\s*0px\)\)\)/)
  assert.doesNotMatch(hostRule, /inset-block-end:/)

  assert.match(legacyRule, /top:\s*calc\(var\(--k-toast-top-offset,\s*16px\)\s*\+\s*env\(safe-area-inset-top,\s*0px\)\)/)
  assert.match(legacyRule, /right:\s*calc\(var\(--k-toast-right-offset,\s*16px\)\s*\+\s*env\(safe-area-inset-right,\s*0px\)\)/)
  assert.doesNotMatch(legacyRule, /\bbottom:/)

  assert.match(css, /@keyframes k-toast-in\s*\{\s*from\s*\{\s*opacity:\s*0;\s*transform:\s*translateY\(-8px\);\s*\}\s*\}/)
  assert.match(css, /\.k-toast-enter-from,\s*\.k-toast-leave-to\s*\{\s*opacity:\s*0;\s*transform:\s*translateY\(-8px\);\s*\}/)
})
