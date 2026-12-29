import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const menuSource = readFileSync(new URL('./WorkspaceOverflowMenu.vue', import.meta.url), 'utf8')
const layoutSource = readFileSync(new URL('./AppLayout.vue', import.meta.url), 'utf8')

test('WorkspaceOverflowMenu supports hover, click, Escape, customize action, and accessible menu semantics without per-item move controls', () => {
  assert.match(menuSource, /aria-haspopup="menu"/)
  assert.match(menuSource, /:aria-expanded="isOpen \? 'true' : 'false'"/)
  assert.match(menuSource, /@mouseenter="onTriggerMouseEnter"/)
  assert.match(menuSource, /@mouseleave="onScheduleClose"/)
  assert.match(menuSource, /@click="toggleOpen"/)
  assert.match(menuSource, /<Teleport to="body">/)
  assert.doesNotMatch(menuSource, /moveToSection|workspace-overflow-pin|Move to:/)
  assert.match(menuSource, /customize:\s*\[\]/)
  assert.match(menuSource, /v-if="canCustomize"[\s\S]*v-if="items\.length"[\s\S]*Customize navigation…/)
  assert.match(menuSource, /isEscapeDismissEvent\(event\)/)
  assert.match(menuSource, /:role="isMobileSheet \? 'dialog' : 'menu'"/)
  assert.match(menuSource, /:tabindex="isMobileSheet \? -1 : undefined"/)
  assert.match(menuSource, /focusFirstInContainer\(panelRef\.value\)/)
  assert.match(menuSource, /if \(!props\.expanded \|\| isOpen\.value \|\| hoverOpenTimer !== undefined\) return/)
  assert.match(menuSource, /if \(!props\.expanded \|\| !triggerRef\.value\?\.matches\(':hover'\)\) return/)
})

test('AppLayout uses shared workspace navigation, NavigationCustomizer, and WorkspaceOverflowMenu without localStorage pins or sidebar footer customize icon', () => {
  assert.doesNotMatch(layoutSource, /WORKSPACE_PINS_KEY|railgrid\.sidebar\.workspacePins/)
  assert.match(layoutSource, /import NavigationCustomizer from '@\/components\/NavigationCustomizer\.vue'/)
  assert.match(layoutSource, /import WorkspaceOverflowMenu from '@\/components\/WorkspaceOverflowMenu\.vue'/)
  assert.match(layoutSource, /resolveWorkspaceNavigation/)
  assert.match(layoutSource, /canCustomizeNav/)
  assert.match(layoutSource, /tenantStore\.patchWorkspaceNavigation/)
  assert.match(layoutSource, /workspaceOverflowOpen\.value \|\| customizingNav\.value/)
  assert.match(layoutSource, /resolvedNav\.overflowItems\.length \|\| canCustomizeNav/)
  assert.match(layoutSource, /<WorkspaceOverflowMenu/)
  assert.doesNotMatch(layoutSource, /@move-to-section|quickMoveOverflowItem/)
  assert.match(layoutSource, /@customize="openCustomizer"/)
  assert.match(layoutSource, /<NavigationCustomizer[\s\S]*variant="sidebar"/)
  assert.match(layoutSource, /<NavigationCustomizer[\s\S]*variant="modal"/)

  const asideMatch = layoutSource.match(/<aside[\s\S]*?<\/aside>/)
  assert.ok(asideMatch, 'Expected vertical sidebar <aside> block')
  assert.doesNotMatch(asideMatch[0], /shell-nav-customize-btn/)
  assert.match(layoutSource.replace(asideMatch[0], ''), /shell-nav-customize-btn/)
})
