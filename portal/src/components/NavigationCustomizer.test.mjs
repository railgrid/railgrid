import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const source = readFileSync(new URL('./NavigationCustomizer.vue', import.meta.url), 'utf8')

test('NavigationCustomizer supports keyboard and drag-and-drop section/item editing, reset, and save/cancel', () => {
  assert.match(source, /onSectionHandleKeydown/)
  assert.match(source, /onItemHandleKeydown/)
  assert.match(source, /dragArmedSectionId/)
  assert.match(source, /@dragstart\.stop\.prevent/)
  assert.match(source, /onAddSection/)
  assert.match(source, /onDeleteSection/)
  assert.match(source, /onReset/)
  assert.match(source, /emit\('save', null\)/)
  assert.match(source, /emit\('cancel'\)/)
  assert.match(source, /role="status" aria-live="polite"/)
  assert.match(source, /role="alert"/)
  assert.match(source, /:data-nav-section-handle="section\.id"/)
  assert.match(source, /:data-nav-item-handle="itemId"/)
  assert.match(source, /restoreHandleFocus\('data-nav-section-handle', sectionId\)/)
  assert.match(source, /restoreHandleFocus\('data-nav-item-handle', itemId\)/)
})

test('NavigationCustomizer follows PortalKit/design guardrails', () => {
  assert.doesNotMatch(source, /<select\b/i)
  assert.doesNotMatch(source, /backdrop-blur\b/)
  assert.match(source, /Home and Threads stay pinned at top\./)
  assert.match(source, /Applies to everyone in this workspace\./)
})
