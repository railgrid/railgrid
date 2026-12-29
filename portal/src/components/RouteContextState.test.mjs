import assert from 'node:assert/strict'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { compileStyle, parse } from '@vue/compiler-sfc'
import { join } from 'node:path'
import test from 'node:test'

const routeContextSource = readFileSync(new URL('./RouteContextState.vue', import.meta.url), 'utf8')

function collectVueFiles(dir) {
  const results = []
  for (const entry of readdirSync(dir)) {
    const fullPath = join(dir, entry)
    const stat = statSync(fullPath)
    if (stat.isDirectory()) {
      results.push(...collectVueFiles(fullPath))
    } else if (entry.endsWith('.vue')) {
      results.push(fullPath)
    }
  }
  return results
}

test('RouteContextState omits ambient violet haze and mark glow', () => {
  assert.doesNotMatch(routeContextSource, /\bambient-haze\b/)
  assert.doesNotMatch(routeContextSource, /\bambient-haze__mark\b/)
  assert.doesNotMatch(routeContextSource, /--rg-haze-/)
})

test('RouteContextState renders flat surface with animated hexagon trace and shimmering label', () => {
  assert.match(routeContextSource, /class="route-context-screen fixed inset-0 z-\(--k-layer-modal\) bg-surface text-text-primary"/)
  assert.match(routeContextSource, /class="route-context-screen__mark"/)
  assert.match(routeContextSource, /class="route-context-screen__track"/)
  assert.match(routeContextSource, /class="route-context-screen__trace"/)
  assert.match(routeContextSource, /pathLength="100"/)
  assert.match(routeContextSource, /class="route-context-screen__label"/)
  assert.match(routeContextSource, /@keyframes rg-route-mark-breathe\b/)
  assert.match(routeContextSource, /@keyframes rg-route-mark-trace\s*\{\s*from\s*\{\s*stroke-dashoffset:\s*0;\s*\}\s*to\s*\{\s*stroke-dashoffset:\s*100;\s*\}\s*\}/)
  assert.match(routeContextSource, /@keyframes rg-route-label-shimmer\b/)
  assert.match(routeContextSource, /@supports \(\(-webkit-background-clip: text\) or \(background-clip: text\)\)/)
})

test('RouteContextState disables animations safely for reduced motion and forced colors', () => {
  const forcedColorsBlock = routeContextSource.match(/@media \(forced-colors: active\) \{([\s\S]*?)\n\}/)?.[1] ?? ''
  assert.ok(forcedColorsBlock, 'Expected forced-colors block')
  assert.match(forcedColorsBlock, /\.route-context-screen__label\s*\{[\s\S]*?animation:\s*none;[\s\S]*?background-image:\s*none;[\s\S]*?-webkit-text-fill-color:\s*currentColor;/)

  const reducedBlock = routeContextSource.match(/@media \(prefers-reduced-motion: reduce\) \{([\s\S]*?)\n\}/)?.[1] ?? ''
  assert.ok(reducedBlock, 'Expected prefers-reduced-motion block')
  assert.match(reducedBlock, /\.route-context-screen__mark\s*\{[\s\S]*?animation:\s*none !important;/)
  assert.match(reducedBlock, /\.route-context-screen__trace\s*\{[\s\S]*?animation:\s*none !important;[\s\S]*?stroke-dasharray:\s*none;/)
  assert.match(reducedBlock, /\.route-context-screen__label\s*\{[\s\S]*?animation:\s*none !important;[\s\S]*?background-image:\s*none;[\s\S]*?-webkit-text-fill-color:\s*currentColor;/)
})

test('RouteContextState pauses mark, trace, and label animations when tab is hidden', () => {
  assert.match(
    routeContextSource,
    /:global\(html\.is-tab-hidden \.route-context-screen__mark\),\s*:global\(html\.is-tab-hidden \.route-context-screen__trace\),\s*:global\(html\.is-tab-hidden \.route-context-screen__label\)\s*\{[\s\S]*?animation-play-state:\s*paused;/,
  )
  const { descriptor } = parse(routeContextSource)
  const styleBlock = descriptor.styles[0]
  assert.ok(styleBlock, 'Expected <style scoped> block')
  const compiled = compileStyle({
    source: styleBlock.content,
    filename: 'RouteContextState.vue',
    id: 'data-v-test',
    scoped: Boolean(styleBlock.scoped),
  })
  assert.deepEqual(compiled.errors, [])
  assert.match(compiled.code, /html\.is-tab-hidden \.route-context-screen__mark/)
  assert.match(compiled.code, /html\.is-tab-hidden \.route-context-screen__trace/)
  assert.match(compiled.code, /html\.is-tab-hidden \.route-context-screen__label/)
  assert.doesNotMatch(compiled.code, /html\.is-tab-hidden\s*,/)
})

test('RouteContextState uses custom loadingLabel when set and delegates retry to context store', () => {
  assert.match(routeContextSource, /const busyLabel = computed\(\(\) =>\s*context\.loadingLabel \|\| \(activeScope\.value\?\.workspaceUUID \? 'Loading workspace…' : 'Opening destination…'\),?\s*\)/)
  assert.match(routeContextSource, /function retry\(\)\s*\{\s*context\.retry\(\)\s*\}/)
})

test('ambient-haze is restricted to Workspace Home components across portal/src', () => {
  const allowed = new Set(['DashboardAgentComposer.vue', 'DashboardHomeEmptyState.vue'])
  const portalSrc = new URL('../', import.meta.url).pathname
  const vueFiles = collectVueFiles(portalSrc)
  const unexpected = vueFiles.filter((filePath) => {
    const fileName = filePath.split('/').pop()
    if (allowed.has(fileName)) return false
    return /\bambient-haze\b/.test(readFileSync(filePath, 'utf8'))
  })
  assert.deepEqual(unexpected, [])
})
