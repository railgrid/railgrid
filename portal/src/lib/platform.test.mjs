import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.dirname(new URL(import.meta.url).pathname)

async function loadPlatform() {
  const source = await readFile(path.join(here, 'platform.ts'), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  new Function('module', 'exports', outputText)(mod, mod.exports)
  return mod.exports
}

test('isWindowsPlatform detects Windows from UA-CH, platform, or userAgent', async () => {
  const { isWindowsPlatform } = await loadPlatform()

  assert.equal(isWindowsPlatform({ userAgentData: { platform: 'Windows' }, platform: 'Win32' }), true)
  assert.equal(isWindowsPlatform({ platform: 'Win32' }), true)
  assert.equal(isWindowsPlatform({ userAgent: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) Edg/159.0' }), true)
  assert.equal(isWindowsPlatform({ userAgentData: { platform: 'macOS' }, platform: 'MacIntel' }), false)
  assert.equal(isWindowsPlatform({ platform: 'Linux x86_64', userAgent: 'Mozilla/5.0 (X11; Linux x86_64)' }), false)
  assert.equal(isWindowsPlatform({}), false)
})

test('Windows styling drift guardrails remain wired across portal and agents stylesheets', async () => {
  const [mainCss, uiCss, agentCss, appLayout, hero, agentsCss, workspaceActions] = await Promise.all([
    readFile(path.join(here, '../assets/main.css'), 'utf8'),
    readFile(path.join(here, '../assets/railgrid-ui.css'), 'utf8'),
    readFile(path.join(here, '../agentkit/agent-ui.css'), 'utf8'),
    readFile(path.join(here, '../components/AppLayout.vue'), 'utf8'),
    readFile(path.join(here, '../components/addons/AddonsFeaturedHero.vue'), 'utf8'),
    readFile(path.join(here, '../../../pkg/addons/agents/portal/src/style.css'), 'utf8'),
    readFile(path.join(here, '../agentkit/workspaceActions.ts'), 'utf8'),
  ])

  // Inter-only stylistic sets removed; low-DPI Windows optical weight calibration present.
  assert.doesNotMatch(mainCss, /font-feature-settings:\s*"cv02"/)
  assert.match(mainCss, /@media \(max-resolution: 1\.25dppx\)\s*\{\s*html\.platform-windows body\s*\{\s*font-weight:\s*430;/)

  // Haze layers cover full column height (aligned with dynamic Y vars), mask dither grain radially, and use feTurbulence.
  assert.match(mainCss, /\.ambient-haze::before,\s*\.ambient-haze::after\s*\{[\s\S]*?inset:\s*0;/)
  assert.match(mainCss, /mask-image:\s*radial-gradient\(/)
  assert.match(mainCss, /feTurbulence/)
  assert.match(agentsCss, /railgrid-addon-agents \.agents-conversation-column--welcome-haze::before,[\s\S]*?inset:\s*0;/)
  assert.match(agentsCss, /mask-image:\s*radial-gradient\(/)
  assert.match(agentsCss, /feTurbulence/)

  // Scrollbar-width: thin rules stay guarded behind @supports not selector(::-webkit-scrollbar) without crossing braces.
  for (const [label, css] of [['railgrid-ui.css', uiCss], ['agent-ui.css', agentCss], ['AppLayout.vue', appLayout]]) {
    const thinCount = (css.match(/scrollbar-width:\s*thin;/g) || []).length
    const guardedCount = (css.match(/@supports not selector\(::-webkit-scrollbar\)\s*\{\s*[^{}]*\{[^{}]*scrollbar-width:\s*thin;/g) || []).length
    assert.ok(thinCount > 0, `${label} should retain thin scrollbar fallback for Firefox`)
    assert.equal(guardedCount, thinCount, `${label} must guard every scrollbar-width: thin declaration`)
  }

  // Unlayered agents input rules must not override .k-checkbox square geometry.
  assert.doesNotMatch(agentsCss, /\binput\s*\{[^}]*\bwidth:\s*auto\b/)

  // Cross-platform .k-checkbox supports both checkbox and radio plus forced-colors fallback.
  assert.match(uiCss, /\.k-checkbox\s*\{[\s\S]*?appearance:\s*none;/)
  assert.match(uiCss, /\.k-checkbox\[type="radio"\]/)
  assert.match(uiCss, /\.k-checkbox:not\(\[type="radio"\]\):indeterminate\s*\{/)
  assert.doesNotMatch(uiCss, /\.k-checkbox:indeterminate\b/)
  assert.match(uiCss, /@media \(forced-colors: active\)\s*\{\s*\.k-checkbox\s*\{[\s\S]*?appearance:\s*auto;/)

  // Rotated hero tiles carry anti-aliasing hints for 1x displays.
  assert.match(hero, /\.addons-hero-tile\s*\{[\s\S]*?outline:\s*1px solid transparent;[\s\S]*?backface-visibility:\s*hidden;/)

  // Edge quick-action copy mentions Macs and Windows hosts.
  assert.match(workspaceActions, /Connect a cluster, Linux server, Mac, or Windows host/)
})
