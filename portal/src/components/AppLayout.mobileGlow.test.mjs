import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import { compileStyle, parse } from '@vue/compiler-sfc'

const here = path.dirname(fileURLToPath(import.meta.url))
const railgridUICssPath = path.join(here, '../assets/railgrid-ui.css')

const shellComponents = [
  { name: 'AppLayout.vue', rel: 'AppLayout.vue' },
  { name: 'ManagementPage.vue', rel: '../pages/management/ManagementPage.vue' },
  { name: 'WorkspaceOverflowMenu.vue', rel: 'WorkspaceOverflowMenu.vue' },
]

test('railgrid-ui.css centralizes dark overlay shadows and light-mode active-nav glow suppression', async () => {
  const css = await readFile(railgridUICssPath, 'utf8')
  const overlayLeft = css.match(/(?<!html\.light\s)\.shell-sidebar-overlay--left\s*\{[^}]+\}/)?.[0] ?? ''
  const overlayRight = css.match(/(?<!html\.light\s)\.shell-sidebar-overlay--right\s*\{[^}]+\}/)?.[0] ?? ''

  assert.ok(overlayLeft, 'Expected .shell-sidebar-overlay--left in railgrid-ui.css')
  assert.ok(overlayRight, 'Expected .shell-sidebar-overlay--right in railgrid-ui.css')
  assert.doesNotMatch(overlayLeft, /var\(--color-(?:surface|text-primary)\)/)
  assert.doesNotMatch(overlayRight, /var\(--color-(?:surface|text-primary)\)/)
  assert.match(overlayLeft, /rgba\(10,\s*11,\s*18,\s*0\.55\)/)
  assert.match(overlayRight, /rgba\(10,\s*11,\s*18,\s*0\.55\)/)
  assert.match(css, /html\.light\s+\.shell-sidebar-overlay--left\s*\{[^}]*rgba\(10,\s*11,\s*18,\s*0\.22\)/)
  assert.match(css, /html\.light\s+\.shell-sidebar-overlay--right\s*\{[^}]*rgba\(10,\s*11,\s*18,\s*0\.22\)/)
  assert.match(css, /(?<!html\.light\s)\.shell-nav-active\s*\{[^}]*box-shadow:\s*0 0 14px var\(--color-accent-glow\);/)
  assert.match(css, /html\.light\s+\.shell-nav-active\s*\{[^}]*box-shadow:\s*none;/)
})

test('shell components use shared .shell-nav-active without duplicated or broken scoped :global rules', async () => {
  for (const comp of shellComponents) {
    const filePath = path.join(here, comp.rel)
    const src = await readFile(filePath, 'utf8')

    assert.match(src, /\bshell-nav-active\b/, `${comp.name} must apply shared .shell-nav-active class`)
    assert.doesNotMatch(
      src,
      /shadow-\[0_0_14px_var\(--color-accent-glow\)\]/,
      `${comp.name} must not inline zero-offset accent glow utility`,
    )

    const { descriptor, errors } = parse(src, { filename: comp.name })
    assert.deepEqual(errors, [], `${comp.name} failed SFC parse`)

    for (const styleBlock of descriptor.styles) {
      assert.doesNotMatch(
        styleBlock.content,
        /\.shell-sidebar-overlay--(?:left|right)\b/,
        `${comp.name} must rely on railgrid-ui.css for .shell-sidebar-overlay--*`,
      )
      assert.doesNotMatch(
        styleBlock.content,
        /\.shell-nav-active\b/,
        `${comp.name} must rely on railgrid-ui.css for .shell-nav-active`,
      )
      assert.doesNotMatch(
        styleBlock.content,
        /:global\([^)]+\)\s+[.#a-zA-Z]/,
        `${comp.name} must not use :global(X) .y which Vue compiles to bare X`,
      )

      if (styleBlock.scoped) {
        const compiled = compileStyle({
          source: styleBlock.content,
          filename: comp.name,
          id: 'data-v-test',
          scoped: true,
        })
        assert.deepEqual(compiled.errors, [], `${comp.name} failed scoped style compile`)
        assert.doesNotMatch(
          compiled.code,
          /(^|\})\s*html\.light\s*\{/m,
          `${comp.name} must not emit a bare html.light rule from scoped styles`,
        )
      }
    }
  }
})
