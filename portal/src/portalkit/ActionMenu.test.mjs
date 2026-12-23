import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const actionMenuSrc = readFileSync(new URL('./ActionMenu.vue', import.meta.url), 'utf8')
const uiCSS = readFileSync(new URL('../assets/railgrid-ui.css', import.meta.url), 'utf8')

test('ActionMenu supports nested children, flyouts, narrow drilldown, and extended props cleanly', () => {
  assert.match(actionMenuSrc, /\bchildren\?:\s*readonly ActionMenuItem\[\]/)
  assert.match(actionMenuSrc, /\bhint\?:\s*string/)
  assert.match(actionMenuSrc, /\bcloseOnSelect\?:\s*boolean/)
  assert.match(actionMenuSrc, /\balign\?:\s*'start' \| 'end'/)
  assert.match(actionMenuSrc, /\bsubmenuDirection\?:\s*'left' \| 'right'/)
  assert.match(actionMenuSrc, /\bwide\?:\s*number/)
  assert.match(actionMenuSrc, /\bsize\?:\s*'md' \| 'sm'/)
  assert.match(actionMenuSrc, /\bbordered\?:\s*boolean/)
  assert.match(actionMenuSrc, /\bopenChange:\s*\[open:\s*boolean\]/)
  assert.match(actionMenuSrc, /\bpanelClass\?:/)
  assert.match(actionMenuSrc, /\bpaneSelector\?:\s*string/)
  assert.match(actionMenuSrc, /data-action-menu-panel/)
  assert.match(actionMenuSrc, /data-action-menu-control="true"/)
  assert.match(actionMenuSrc, /:data-theme="portalTheme"/)
  assert.match(actionMenuSrc, /data-action-menu-flyout/)
  assert.match(actionMenuSrc, /k-action-menu__submenu/)
  assert.match(actionMenuSrc, /k-action-menu__back/)
  assert.match(actionMenuSrc, /item\.closeOnSelect === false/)
  // Zero Worksuite-specific leakage or forbidden aliases
  assert.doesNotMatch(actionMenuSrc, /worksuite|@compat|@portalkit|@\//i)
  assert.doesNotMatch(actionMenuSrc, /<style\b/i)
})

test('railgrid-ui.css defines canonical ActionMenu submenu and badge accent recipes', () => {
  assert.match(uiCSS, /\.k-badge--accent\b/)
  assert.match(uiCSS, /\.k-action-menu__submenu\b/)
  assert.match(uiCSS, /\.k-action-menu__trigger--sm\b/)
  assert.match(uiCSS, /\.k-action-menu__back\b/)
  assert.match(uiCSS, /\.k-action-menu__chevron\b/)
  assert.match(uiCSS, /\.k-action-menu__inline-desc\b/)
  assert.doesNotMatch(uiCSS, /\.fp-backdrop\b/)
  assert.match(uiCSS, /\.k-modal\.k-folder-picker\b/)
})

test('ActionMenu exposes root element and restores flyout focus on item state mutations', () => {
  assert.match(actionMenuSrc, /defineExpose\(\{\s*focus:\s*focusTrigger,\s*root\s*\}\)/)
  assert.match(actionMenuSrc, /inFlyout && currentFocusedFlyoutLevel < flyoutChain\.value\.length/)
  assert.match(actionMenuSrc, /const fallbackLevel = flyoutChain\.value\.length - 1/)
  assert.match(actionMenuSrc, /panelControls\(flyoutPanel\(targetLevel\)\)\[targetIdx\]\?\.focus/)
})
