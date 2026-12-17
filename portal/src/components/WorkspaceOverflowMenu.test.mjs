import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const menuSource = readFileSync(new URL('./WorkspaceOverflowMenu.vue', import.meta.url), 'utf8')
const layoutSource = readFileSync(new URL('./AppLayout.vue', import.meta.url), 'utf8')

test('WorkspaceOverflowMenu supports hover, click, Escape, pin toggles, and accessible menu semantics', () => {
  assert.match(menuSource, /aria-haspopup="menu"/)
  assert.match(menuSource, /:aria-expanded="isOpen \? 'true' : 'false'"/)
  assert.match(menuSource, /@mouseenter="onTriggerMouseEnter"/)
  assert.match(menuSource, /@mouseleave="onScheduleClose"/)
  assert.match(menuSource, /@click="toggleOpen"/)
  assert.match(menuSource, /<Teleport to="body">/)
  assert.match(menuSource, /emit\('togglePin', item\.addonName\)/)
  assert.match(menuSource, /event\.key === 'Escape'/)
  assert.match(menuSource, /@click\.stop\.prevent="emit\('togglePin', item\.addonName\)"/)
  assert.match(menuSource, /if \(!props\.expanded \|\| isOpen\.value \|\| hoverOpenTimer !== undefined\) return/)
  assert.match(menuSource, /if \(!props\.expanded \|\| !triggerRef\.value\?\.matches\(':hover'\)\) return/)
})

test('AppLayout partitions WORKSPACE add-ons into pinned rows and WorkspaceOverflowMenu unless searching', () => {
  assert.match(layoutSource, /import WorkspaceOverflowMenu from '@\/components\/WorkspaceOverflowMenu\.vue'/)
  assert.match(layoutSource, /partitionWorkspaceItems/)
  assert.match(layoutSource, /workspaceOverflowOpen\.value/)
  assert.match(layoutSource, /if \(activeNavFilterQuery\.value \|\| group\.key !== 'workspace'\) return group\.items/)
  assert.match(layoutSource, /<WorkspaceOverflowMenu/)
  assert.match(layoutSource, /@toggle-pin="toggleWorkspacePin"/)
  assert.match(layoutSource, /@open-change="onWorkspaceOverflowOpenChange"/)
})
