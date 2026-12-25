import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'

const here = path.dirname(fileURLToPath(import.meta.url))

test('AppLayout drawer overlay shadow uses a real dark shadow instead of --color-surface', async () => {
  const src = await readFile(path.join(here, 'AppLayout.vue'), 'utf8')
  const overlayBlock = src.match(/\.shell-sidebar-overlay--left\s*\{[^}]+\}/)?.[0] ?? ''
  const overlayRightBlock = src.match(/\.shell-sidebar-overlay--right\s*\{[^}]+\}/)?.[0] ?? ''

  assert.ok(overlayBlock, 'Expected .shell-sidebar-overlay--left rule')
  assert.ok(overlayRightBlock, 'Expected .shell-sidebar-overlay--right rule')
  assert.doesNotMatch(overlayBlock, /var\(--color-surface\)/)
  assert.doesNotMatch(overlayRightBlock, /var\(--color-surface\)/)
  assert.match(src, /html\.light\s+\.shell-sidebar-overlay--left\s*\{[^}]*rgba\(10,\s*11,\s*18,\s*0\.22\)/)
  assert.match(src, /html\.light\s+\.shell-sidebar-overlay--right\s*\{[^}]*rgba\(10,\s*11,\s*18,\s*0\.22\)/)
})

test('AppLayout suppresses zero-offset active-nav violet glow in light mode', async () => {
  const src = await readFile(path.join(here, 'AppLayout.vue'), 'utf8')
  assert.doesNotMatch(src, /shadow-\[0_0_14px_var\(--color-accent-glow\)\]/)
  assert.match(src, /\.shell-nav-active\s*\{[^}]*box-shadow:\s*0 0 14px var\(--color-accent-glow\);/)
  assert.match(src, /html\.light\s+\.shell-nav-active\s*\{[^}]*box-shadow:\s*none;/)
})

test('ManagementPage uses dark overlay shadow and suppresses active-nav glow in light mode', async () => {
  const src = await readFile(path.join(here, '../pages/management/ManagementPage.vue'), 'utf8')
  const overlayBlock = src.match(/\.shell-sidebar-overlay--left\s*\{[^}]+\}/)?.[0] ?? ''

  assert.ok(overlayBlock, 'Expected .shell-sidebar-overlay--left rule')
  assert.doesNotMatch(overlayBlock, /var\(--color-(?:surface|text-primary)\)/)
  assert.match(src, /:global\(html\.light\)\s+\.shell-sidebar-overlay--left\s*\{[^}]*rgba\(10,\s*11,\s*18,\s*0\.22\)/)
  assert.doesNotMatch(src, /shadow-\[0_0_14px_var\(--color-accent-glow\)\]/)
  assert.match(src, /\.shell-nav-active\s*\{[^}]*box-shadow:\s*0 0 14px var\(--color-accent-glow\);/)
  assert.match(src, /:global\(html\.light\)\s+\.shell-nav-active\s*\{[^}]*box-shadow:\s*none;/)
})

test('WorkspaceOverflowMenu suppresses active-nav violet glow in light mode', async () => {
  const src = await readFile(path.join(here, 'WorkspaceOverflowMenu.vue'), 'utf8')
  assert.doesNotMatch(src, /shadow-\[0_0_14px_var\(--color-accent-glow\)\]/)
  assert.match(src, /\.shell-nav-active\s*\{[^}]*box-shadow:\s*0 0 14px var\(--color-accent-glow\);/)
  assert.match(src, /:global\(html\.light\)\s+\.shell-nav-active\s*\{[^}]*box-shadow:\s*none;/)
})
