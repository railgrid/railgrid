import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'

function load(file, modules = {}) {
  const js = ts.transpileModule(readFileSync(new URL(file, import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText
  const mod = { exports: {} }
  new Function('module', 'exports', 'require', js)(mod, mod.exports, name => modules[name])
  return mod.exports
}

const overlayResize = load('./overlayResize.ts')
const { dockInsets, sanitizeEdges, sumEdges, clampReservation, pageMargins } = load('./dockLayout.ts', { './overlayResize': overlayResize })
const { AGENTS_LAUNCHER_RESERVE_PX, MIN_PAGE_WIDTH_PX } = overlayResize

const NO_NAV = { top: 0, right: 0, bottom: 0, left: 0 }

function insetsFor(overrides = {}) {
  return dockInsets({
    viewportWidth: 1440,
    navigation: NO_NAV,
    terminalBottom: 0,
    agentsPanelWidth: 0,
    agentsFullscreen: false,
    launcherVisible: false,
    ...overrides,
  })
}

const NONE = { top: 0, right: 0, bottom: 0, left: 0, bottomRight: 0 }

test('insets follow the navigation at whichever edge it is docked', () => {
  assert.deepEqual(insetsFor(), NONE)
  // Rail on the left, collapsed and pinned open.
  assert.deepEqual(insetsFor({ navigation: { ...NO_NAV, left: 56 } }), { ...NONE, left: 56 })
  assert.deepEqual(insetsFor({ navigation: { ...NO_NAV, left: 240 } }), { ...NONE, left: 240 })
  // Rail on the right, bar at the top, bar at the bottom.
  assert.deepEqual(insetsFor({ navigation: { ...NO_NAV, right: 56 } }), { ...NONE, right: 56 })
  assert.deepEqual(insetsFor({ navigation: { ...NO_NAV, top: 44 } }), { ...NONE, top: 44 })
  assert.deepEqual(insetsFor({ navigation: { ...NO_NAV, bottom: 44 }, terminalBottom: 280 }), { ...NONE, bottom: 324 })
})

test('the right inset is the Agents panel beside a right rail, never the launcher', () => {
  const nav = { ...NO_NAV, right: 56 }
  assert.equal(insetsFor({ navigation: nav, agentsPanelWidth: 420 }).right, 56 + 420)
  assert.equal(insetsFor({ navigation: nav, agentsPanelWidth: 420, agentsFullscreen: true }).right, 56 + 1440)
  // The launcher is a corner button, not a column: the right inset stays
  // the rail, and the corner is bottomRight.
  assert.deepEqual(insetsFor({ navigation: nav, launcherVisible: true }), { ...NONE, right: 56, bottomRight: AGENTS_LAUNCHER_RESERVE_PX })
  assert.deepEqual(insetsFor({ launcherVisible: true }), { ...NONE, bottomRight: AGENTS_LAUNCHER_RESERVE_PX })
})

test('bottomRight is 0 without the Agents launcher, as when the Agents add-on is not bound', () => {
  assert.equal(insetsFor({ launcherVisible: false }).bottomRight, 0)
  // The open panel replaces the launcher.
  assert.equal(insetsFor({ launcherVisible: false, agentsPanelWidth: 420 }).bottomRight, 0)
})

test('insets are whole, non-negative pixels', () => {
  assert.deepEqual(insetsFor({ navigation: { top: 43.6, right: Number.NaN, bottom: -5, left: 55.5 } }), { ...NONE, top: 44, left: 56 })
})

test('edges from a dock are sanitised and summed', () => {
  assert.deepEqual(sanitizeEdges({ left: 12.4, right: 300.6 }), { left: 12, right: 301 })
  assert.deepEqual(sanitizeEdges({ left: -1, right: Infinity }), { left: 0, right: 0 })
  assert.deepEqual(sanitizeEdges({ left: '200', right: null }), { left: 0, right: 0 })
  assert.deepEqual(sanitizeEdges(undefined), { left: 0, right: 0 })
  assert.deepEqual(sumEdges([{ left: 1, right: 2 }, { left: 10, right: 20 }]), { left: 11, right: 22 })
  assert.deepEqual(sumEdges([]), { left: 0, right: 0 })
})

test('a reservation is clamped so the page keeps its minimum width', () => {
  const insets = { left: 240, right: 64 }
  // 1440 - 240 - 64 = 1136 between the insets; 1136 - 360 = 776 can be given.
  assert.deepEqual(clampReservation({ left: 300, right: 400 }, insets, 1440), { left: 300, right: 400 })
  // Too much: both sides shrink in proportion.
  assert.deepEqual(clampReservation({ left: 400, right: 1200 }, insets, 1440), { left: 194, right: 582 })
  // No room at all (a full-screen Agents panel): nothing is given.
  assert.deepEqual(clampReservation({ left: 300, right: 300 }, { left: 0, right: 1440 }, 1440), { left: 0, right: 0 })
  assert.equal(MIN_PAGE_WIDTH_PX, 360)
})

test('the page sits beside the reserved panels, and without one keeps the old margins', () => {
  const base = { insets: insetsFor({ navigation: { ...NO_NAV, left: 240 }, launcherVisible: true }), navigation: { left: 240, right: 0 }, agentsPanelWidth: 0, viewportWidth: 1440 }
  // Nothing reserved: no left margin, nothing on the right for the launcher
  // (the page's bottom padding keeps clear of it, AppLayout.vue).
  assert.deepEqual(pageMargins({ ...base, reserved: { left: 0, right: 0 } }), { left: 0, right: 0 })
  // A left panel: the page (already beside the rail) moves right by it.
  assert.deepEqual(pageMargins({ ...base, reserved: { left: 320, right: 0 } }), { left: 320, right: 0 })
  // A right panel ends at the viewport's edge, launcher shown or not: the
  // page gives up exactly the panel, no strip for the launcher.
  assert.deepEqual(pageMargins({ ...base, reserved: { left: 0, right: 360 } }), { left: 0, right: 360 })
  assert.deepEqual(pageMargins({ ...base, insets: insetsFor({ navigation: { ...NO_NAV, left: 240 } }), reserved: { left: 0, right: 360 } }), { left: 0, right: 360 })
})

test('beside a right rail a right panel ends at the rail', () => {
  const insets = insetsFor({ navigation: { ...NO_NAV, right: 56 }, launcherVisible: true })
  assert.equal(insets.right, 56)
  // The page already sits beside the rail; it gives up the panel only.
  assert.deepEqual(pageMargins({ insets, navigation: { left: 0, right: 56 }, agentsPanelWidth: 0, viewportWidth: 1440, reserved: { left: 0, right: 360 } }), { left: 0, right: 360 })
})

test('the clamped reservation is what the launcher moves by, and the right margin matches it', () => {
  const insets = insetsFor({ launcherVisible: true })
  // 1440 - 360 = 1080 can be given; 1200 asked for is clamped to it.
  assert.deepEqual(clampReservation({ left: 0, right: 1200 }, insets, 1440), { left: 0, right: 1080 })
  assert.deepEqual(pageMargins({ insets, navigation: { left: 0, right: 0 }, agentsPanelWidth: 0, viewportWidth: 1440, reserved: { left: 0, right: 1200 } }), { left: 0, right: 1080 })
})

test('with the Agents panel open the page gives up the panel and the reservation beside it', () => {
  const insets = insetsFor({ navigation: { ...NO_NAV, right: 56 }, agentsPanelWidth: 420 })
  const input = { insets, navigation: { left: 0, right: 56 }, agentsPanelWidth: 420, viewportWidth: 1440 }
  assert.deepEqual(pageMargins({ ...input, reserved: { left: 0, right: 0 } }), { left: 0, right: 420 })
  assert.deepEqual(pageMargins({ ...input, reserved: { left: 0, right: 300 } }), { left: 0, right: 720 })
  // Full screen leaves no room: the reservation is dropped, the panel kept.
  const full = insetsFor({ agentsPanelWidth: 420, agentsFullscreen: true })
  assert.deepEqual(pageMargins({ insets: full, navigation: { left: 0, right: 0 }, agentsPanelWidth: 420, viewportWidth: 1440, reserved: { left: 200, right: 200 } }), { left: 0, right: 420 })
})
