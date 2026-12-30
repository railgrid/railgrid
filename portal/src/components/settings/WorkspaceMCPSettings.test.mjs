import assert from 'node:assert/strict'
import fs from 'node:fs'
import test from 'node:test'

const read = (rel) => fs.readFileSync(new URL(rel, import.meta.url), 'utf8')

test('AccountAccessMenu no longer exposes MCP Access', () => {
  const source = read('../AccountAccessMenu.vue')
  assert.doesNotMatch(source, /MCP Access/)
  assert.doesNotMatch(source, /scopePath\('\/mcp'\)/)
  assert.doesNotMatch(source, /\bPlug\b/)
})

test('routes redirect legacy /mcp to settings-workspace-mcp and define all settings sub-sections', () => {
  const routes = read('../../router/routes.ts')
  assert.match(routes, /name:\s*'mcp'[\s\S]*?redirect:[\s\S]*?name:\s*'settings-workspace-mcp'/)
  for (const name of [
    'settings-workspaces',
    'settings-workspace-members',
    'settings-workspace-mcp',
    'settings-organizations',
    'settings-organization-workspaces',
    'settings-organization-members',
    'settings-organization-billing',
    'settings-organization-overview',
    'settings-organization-workspaces-org',
    'settings-organization-members-org',
    'settings-organization-billing-org',
  ]) {
    assert.match(routes, new RegExp(`name:\\s*'${name}'`), `expected route ${name}`)
  }
  assert.doesNotMatch(routes, /MCPAccessPage/)
})

test('AppLayout settingsMode renders a fixed text-driven sidebar without competing pickers', () => {
  const layout = read('../AppLayout.vue')
  assert.match(layout, /settingsMode\?:\s*boolean/)
  assert.match(layout, /settingsNavGroups\?:\s*readonly SettingsNavGroup\[\]/)
  assert.match(layout, /aria-label="Settings navigation"/)
  const settingsBlock = layout.slice(layout.indexOf('v-if="isSettingsMode"'), layout.indexOf('v-else>'))
  assert.ok(settingsBlock.length > 0)
  assert.doesNotMatch(settingsBlock, /WorkspaceSwitcher/)
  assert.doesNotMatch(settingsBlock, /NavigationCustomizer/)
  assert.match(settingsBlock, /AccountAccessMenu/)
})

test('WorkspaceMCPSettings uses modal token creation, quiet tools disclosure, and no card eyebrows', () => {
  const source = read('./WorkspaceMCPSettings.vue')
  assert.match(source, /<ModalDialog/)
  assert.match(source, /Create token/)
  assert.match(source, /Copy with my session/)
  assert.match(source, /Exposed tools/)
  assert.match(source, /emit\('unreachableCount'/)
  assert.match(source, /function toggleAddon\(/)
  assert.match(source, /:aria-expanded="isAddonOpen\(row\.addon\.name\)"/)
  assert.match(source, /Expand all/)
  assert.doesNotMatch(source, /\beyebrow=/)
})
