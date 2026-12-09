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
const { toastBottomOffsetPx, MINIMIZED_TERMINAL_HEIGHT_PX, TOAST_EDGE_GAP_PX } = mod.exports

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
