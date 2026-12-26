import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'

const here = path.dirname(fileURLToPath(import.meta.url))

test('ActionMenu extends item contract with icon, shortcut, section, and checkable state', async () => {
  const source = await readFile(path.join(here, 'ActionMenu.vue'), 'utf8')
  assert.match(source, /icon\?:\s*Component/)
  assert.match(source, /shortcut\?:\s*string/)
  assert.match(source, /section\?:\s*string/)
  assert.match(source, /checked\?:\s*boolean/)
  assert.match(source, /props\.wide\s*\?\?\s*\(props\.primaryMenu\s*\?\s*288\s*:\s*216\)/)
  assert.match(source, /role="menuitemcheckbox"|'menuitemcheckbox'/)
  assert.match(source, /\[role="menuitem"\],\s*\[role="menuitemcheckbox"\]/)
  assert.match(source, /k-action-menu__section/)
  assert.match(source, /k-action-menu__shortcut/)
  assert.match(source, /k-action-menu__check/)
  assert.match(source, /k-action-menu__busy k-spin/)
})

test('ResourceTableFilter adds inline clear control for active values', async () => {
  const source = await readFile(path.join(here, 'ResourceTableFilter.vue'), 'utf8')
  assert.match(source, /function clearFilter\(\)/)
  assert.match(source, /emit\('update:modelValue', ''\)/)
  assert.match(source, /class="k-table__filter-clear"/)
  assert.match(source, /:aria-label="`Clear \$\{definition\.label\} filter`"/)
})

test('ResourceTable renders instantly with docked toolbar slot, density prop, trailing actions column, and filter reset', async () => {
  const source = await readFile(path.join(here, 'ResourceTable.vue'), 'utf8')
  assert.doesNotMatch(source, /stagger-item/)
  assert.doesNotMatch(source, /animationDelay/)
  assert.match(source, /density\?:\s*'comfortable'\s*\|\s*'compact'/)
  assert.match(source, /'k-table--compact':\s*density === 'compact'/)
  assert.match(source, /class="k-table__controls-start"/)
  assert.match(source, /class="k-table__controls-end"/)
  assert.match(source, /<slot name="toolbar-end"/)
  assert.match(source, /k-table__loading-controls[\s\S]*?k-table__controls-start/)
  assert.match(source, /k-table__heading--actions/)
  assert.match(source, /k-table__cell--actions/)
  assert.match(source, /k-table__row-actions k-table__primary-actions/)
  assert.match(source, /\(actionsColumn\.value \? 1 : 0\)/)
  assert.match(source, /k-table__empty-reset/)
  assert.match(source, /Reset filters/)
})

test('Violet Circuit tokens and railgrid-ui.css v81 craft styles are aligned', async () => {
  const [mainCSS, uiCSS, tableSrc] = await Promise.all([
    readFile(path.join(here, '../assets/main.css'), 'utf8'),
    readFile(path.join(here, '../assets/railgrid-ui.css'), 'utf8'),
    readFile(path.join(here, 'ResourceTable.vue'), 'utf8'),
  ])
  assert.match(mainCSS, /--color-text-secondary:\s*#a7a9c2;/)
  assert.match(mainCSS, /--color-text-secondary:\s*#454866;/)
  assert.match(uiCSS, /--railgrid-ui-core-version:\s*81;/)
  assert.match(uiCSS, /\.k-table__controls-start/)
  assert.match(uiCSS, /\.k-table__selection-count\s*\{[\s\S]*?font-size:\s*12px;/)
  assert.match(uiCSS, /\.k-table__row--selected\s*>\s*td:first-child\s*\{[^}]*inset 2px 0 0/)
  assert.match(uiCSS, /\.k-action-menu__shortcut\s*\{/)
  assert.match(uiCSS, /\.k-status-badge,[\s\S]*?font-size:\s*12px;/)
  assert.match(uiCSS, /\.k-table__pagination\s*\{[\s\S]*?min-height:\s*44px;/)
  assert.match(uiCSS, /\.k-layout-selector\s*\{[\s\S]*?height:\s*30px;/)
  assert.match(uiCSS, /html\.light \.k-menu\s*\{[^}]*background:\s*var\(--color-surface-raised/)
  assert.match(uiCSS, /\.k-table__sort-button:focus-visible \.k-table__sort-icon/)
  assert.match(uiCSS, /html\.light \.k-table:not\(\.k-table--workbench\)/)
  assert.match(uiCSS, /\.k-table--resource \.k-table__cell--actions/)
  assert.match(uiCSS, /\.k-resource-page--collection > \.k-resource-page__body\s*\{[\s\S]*?display:\s*flex;[\s\S]*?flex-direction:\s*column;[\s\S]*?gap:\s*16px;/)

  // Multi-selection refinement (v81)
  assert.doesNotMatch(
    uiCSS,
    /\.k-table__selection-cell\s*\{\s*opacity:\s*0;/,
    'desktop idle selection checkboxes must remain visible instead of hidden with opacity: 0',
  )
  assert.match(uiCSS, /\.k-table__checkbox\s*\{[\s\S]*?appearance:\s*none;[\s\S]*?height:\s*15px;[\s\S]*?width:\s*15px;/)
  assert.match(uiCSS, /\.k-table__checkbox:disabled\s*\{[\s\S]*?border:\s*1\.5px dashed/)
  assert.match(uiCSS, /\.k-table__selection-bar \.k-btn--danger\s*\{[\s\S]*?color-mix\(in srgb, var\(--color-danger/)
  assert.match(uiCSS, /\.k-table__selection-summary\s*\{[\s\S]*?display:\s*flex;[\s\S]*?flex-wrap:\s*wrap;/)
  assert.match(uiCSS, /\.k-table__progress-track\s*\{[\s\S]*?height:\s*2px;/)
  assert.match(uiCSS, /\.k-table__progress-fill\s*\{/)
  assert.match(uiCSS, /\.k-table\.k-table--resource\.k-table--selection-help-external \.k-table__selection-cell\s*\{[\s\S]*?width:\s*32px;/)
  assert.match(uiCSS, /\.k-table\.k-table--resource td\.k-table__selection-cell \+ td\s*\{[\s\S]*?padding-inline-start:\s*6px;/)

  assert.match(tableSrc, /selectionHelpMode\?:\s*'inline'\s*\|\s*'external'/)
  assert.match(tableSrc, /'k-table--selection-help-external':\s*selectionHelpMode === 'external'/)
  assert.match(tableSrc, /v-if="selectionHelpMode !== 'external' && rowSelectionState\(row\)\.reason"/)
  assert.match(tableSrc, /selectionProgress\?:\s*\{\s*done:\s*number;\s*total:\s*number\s*\}\s*\|\s*null/)
  assert.match(tableSrc, /k-table__progress-track/)
  assert.match(tableSrc, /Select all \{\{\s*eligibleFilteredKeys\.length\s*\}\}/)
  assert.match(tableSrc, /!isServerPagination\.value[\s\S]*?eligibleFilteredKeys/)
  assert.match(tableSrc, /selectRangeKeys/)
})
