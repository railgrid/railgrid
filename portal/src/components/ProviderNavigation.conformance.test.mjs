import assert from 'node:assert/strict'
import fs from 'node:fs'
import test from 'node:test'

const frame = fs.readFileSync(new URL('../pages/ProviderFrame.vue', import.meta.url), 'utf8')
const tile = fs.readFileSync(new URL('./DashboardTile.vue', import.meta.url), 'utf8')
const overlay = fs.readFileSync(new URL('./AgentOverlay.vue', import.meta.url), 'utf8')

test('provider hosts share destination validation and acknowledge only accepted navigation', () => {
  for (const source of [frame, tile, overlay]) {
    assert.match(source, /CustomEvent<RailgridNavigateDetail>/)
    assert.match(source, /providerNavigatePath\(detail, providers[^)]*\)\n\s*if \(!detail \|\| path === null\) return\n[\s\S]*?\.preventDefault\(\)/)
    assert.match(source, /if \(detail\.replace === true\) void router\.replace\(target\)/)
    assert.match(source, /else void router\.push\(target\)/)
  }
})

test('provider page and dashboard consumers coordinate versioned bootstrap reloads', () => {
  for (const source of [frame, tile]) {
    assert.match(source, /loadProviderScript,[\s\S]*from '@\/providers\/providerScriptLoader'/)
    // Both consumers resolve the bundle (URL + SRI pin; a grant for an
    // org-owned provider) through the shared resolver as the user, then hand
    // it to the shared loader — neither builds the script URL itself.
    assert.match(source, /import \{ resolveProviderBundle \} from '@\/providers\/providerBundle'/)
    assert.match(source, /await resolveProviderBundle\((?:entry\.value|props\.provider), authFetch\)/)
    // Plus the refreshIntegrity hook: one pinned retry when a bundle rebuilt
    // at an unchanged version leaves this page's pin describing bytes the hub
    // no longer serves.
    assert.match(source, /await loadProviderScript\(name, version, document, undefined, \{\s*\.\.\.bundle,\s*refreshIntegrity: \(\) => providers\.refreshWorkspaceMainJSIntegrity\(name\),\s*(?:acceptLoadedVersion: true,\s*)?\}\)/)
    assert.doesNotMatch(source, /document\.createElement\('script'\)/)
  }
  assert.match(frame, /invalidateProviderScript\(name, version\)/)
  assert.match(frame, /<InlineNotification\b[^>]*@action="retryProviderBundle"/)
})

test('provider hosts recover a retained wrapper after its lazy chunk is retired', () => {
  for (const source of [frame, tile]) {
    assert.match(source, /addEventListener\('railgrid-provider-bootstrap-retry', onProviderBootstrapRetry\)/)
    assert.match(source, /function onProviderBootstrapRetry\(event: Event\)[\s\S]*event\.preventDefault\(\)/)
    assert.match(source, /removeEventListener\('railgrid-provider-bootstrap-retry', onProviderBootstrapRetry\)/)
  }
  assert.match(frame, /function onProviderBootstrapRetry\(event: Event\)[\s\S]*retryProviderBundle\(\)/)
  assert.match(tile, /function onProviderBootstrapRetry\(event: Event\)[\s\S]*invalidateProviderScript\(props\.provider\.name, props\.provider\.version\)[\s\S]*retryLoad\(\)/)
})

test('direct-registration provider failures require a page reload', () => {
  assert.match(frame, /if \(!canReloadProviderScriptInDocument\(provider\.name\)\)[\s\S]*window\.location\.reload\(\)/)
  assert.match(frame, /canRetryProviderBundleInDocument \? 'Retry' : 'Reload page'/)
  assert.match(tile, /if \(!canRetryInDocument\.value\)[\s\S]*window\.location\.reload\(\)/)
  assert.match(tile, /canRetryInDocument \? 'Retry' : 'Reload page'/)
})

// Hash- and query-based providers retain their element on host navigation;
// every fullPath transition must publish current page context.
test('provider context follows host query and hash navigation', () => {
  const callback = frame.match(/props\.subPath, router\.currentRoute\.value\.fullPath\] as const,\s*\(\) => \{([\s\S]*?)\n  \},/)
  assert.ok(callback, 'query- and hash-only navigation must trigger the context watcher')
  assert.match(callback[1], /routeFocus\.before\(elementRef\.value, props\.subPath \|\| ''\)/)
  assert.match(callback[1], /\n\s*pushContext\(\)\s*$/)
})
