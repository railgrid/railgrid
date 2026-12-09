import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'

import { COLOR_TOKENS, DARK_FALLBACKS, RULES, scan } from './verify-ui-conformance.mjs'

const BASE_CONFIG = {
  version: 1,
  canonicalRoots: ['provider-sdk/portalkit'],
  providerRoots: ['providers/fixture/portal/src'],
  vendoredSegments: ['portalkit', 'portalkit-vue'],
  canonicalConsumerPaths: [],
  tokenAuthorityPaths: [],
  includeTests: false,
  exceptions: { version: 1, exceptions: [] },
}

function fixtureRepo(entries, config = {}) {
  const repoRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'railgrid-ui-conformance-'))
  fs.mkdirSync(path.join(repoRoot, 'provider-sdk/portalkit'), { recursive: true })
  fs.mkdirSync(path.join(repoRoot, 'docs/design/quality'), { recursive: true })
  fs.writeFileSync(path.join(repoRoot, 'docs/design/quality/exceptions.md'), `---
{
  "schema": 1,
  "id": "design.quality.exceptions",
  "title": "Conformance exceptions",
  "kind": "policy",
  "status": "active",
  "authority": { "design": "normative", "implementation": "none" },
  "implementation": { "state": "not-applicable" },
  "appliesTo": ["portal"],
  "owner": "design-system",
  "canonicalSource": [{ "path": "docs/design/quality/exceptions.md#conformance-exceptions", "role": "design" }],
  "verification": { "state": "unverified", "checks": [] },
  "relatedDocuments": []
}
---

# Conformance exceptions
`)
  for (const [relative, content] of Object.entries(entries)) {
    const absolute = path.join(repoRoot, relative)
    fs.mkdirSync(path.dirname(absolute), { recursive: true })
    fs.writeFileSync(absolute, content)
  }
  return {
    repoRoot,
    run(overrides = {}) {
      return scan({ repoRoot, config: { ...BASE_CONFIG, ...config, ...overrides } })
    },
  }
}

function rules(result) {
  return new Set(result.diagnostics.map((diagnostic) => diagnostic.rule))
}

function writeDesignEntry(repoRoot, id) {
  const relativePath = `docs/design/quality/${id.replaceAll('.', '-')}.md`
  const absolutePath = path.join(repoRoot, relativePath)
  fs.writeFileSync(absolutePath, `---
{
  "schema": 1,
  "id": "${id}",
  "title": "Fixture design entry",
  "kind": "policy",
  "status": "active",
  "authority": { "design": "normative", "implementation": "none" },
  "implementation": { "state": "not-applicable" },
  "appliesTo": ["portal"],
  "owner": "design-system",
  "canonicalSource": [{ "path": "${relativePath}#fixture-design-entry", "role": "design" }],
  "verification": { "state": "unverified", "checks": [] },
  "relatedDocuments": []
}
---

# Fixture design entry
`)
}

test('accepts k-* recipes, known tokens, and true circles', () => {
  const fixture = fixtureRepo({
    'providers/fixture/portal/src/App.vue': `<template><section class="k-card"><span class="k-badge">Ready</span><i class="k-dot" /><button class="h-6 w-0 rounded-full" :class="'group-hover:w-6'" /></section></template>\n<style>\n.railgrid-provider-fixture .feature { color: var(--color-accent); border-radius: 6px; }\n.railgrid-provider-fixture .dot { width: 6px; height: 6px; border-radius: 50%; background: var(--color-success); }\n</style>\n`,
    'providers/fixture/portal/src/portalkit/legacy.ts': `document.body.className = 'pk-old';\n`,
    'providers/fixture/portal/src/comments.ts': `// pk-old data-pk ⚙ →\n/* old .k-card */\n`,
    'providers/fixture/portal/dist/bundle.js': `window.alert('dist is not application source')\n`,
    'providers/fixture/portal/.vite/deps/optimized.js': `window.alert('optimized dependency')\n`,
    'providers/fixture/portal/.vite-cache/dev/deps/optimized.js': `window.confirm('optimized dependency')\n`,
    'providers/fixture/portal/node_modules/fake/index.js': `window.confirm('dependency')\n`,
    'providers/fixture/portal/src/ignored.test.ts': `const emoji = '😀';\n`,
  })
  const result = fixture.run()
  assert.deepEqual(result.diagnostics, [])
  assert.ok(result.files.includes('providers/fixture/portal/src/App.vue'))
  assert.ok(!result.files.some((file) => file.includes('/portalkit/')))
  assert.ok(!result.files.some((file) => file.includes('/dist/')))
  assert.ok(!result.files.some((file) => file.includes('/.vite/')))
  assert.ok(!result.files.some((file) => file.includes('/.vite-cache/')))
  assert.ok(!result.files.some((file) => file.includes('/node_modules/')))
  assert.ok(!result.files.some((file) => file.endsWith('.test.ts')))
})

test('reports every migration rule with actionable locations', () => {
  const fixture = fixtureRepo({
    'providers/fixture/portal/src/Legacy.vue': `<template>\n  <div class="pk-card rounded-full" id="pk-node" data-pk="legacy">⚙</div>\n</template>\n<style>\n.k-card { color: var(--color-accent); }\n.card { color: var(--color-unknown); border-radius: 999px; }\n</style>\n`,
    'providers/fixture/portal/src/native.ts': `window.confirm('delete?');\nalert('done');\nglobalThis['alert']('again');\n`,
    'providers/fixture/portal/src/colors.css': `.bad { color: #abc; background: rgb(1, 2, 3); border-color: red; }\n`,
  })
  const result = fixture.run()
  const found = rules(result)
  for (const rule of [
    RULES.LEGACY_PK,
    RULES.PROVIDER_K_SELECTOR,
    RULES.NATIVE_DIALOG,
    RULES.FORBIDDEN_GLYPH,
    RULES.UNKNOWN_COLOR_TOKEN,
    RULES.RAW_COLOR,
    RULES.PILL_RADIUS,
    RULES.COMMON_WIDGET_SELECTOR,
  ]) assert.ok(found.has(rule), `expected ${rule} in ${JSON.stringify(result.counts)}`)
  for (const diagnostic of result.diagnostics) {
    assert.match(diagnostic.path, /^providers\/fixture\/portal\/src\//)
    assert.ok(diagnostic.line >= 1)
    assert.ok(diagnostic.column >= 1)
    assert.ok(diagnostic.message)
  }
})

test('allows prose arrows and page layout names but catches icon content and restyled widgets', () => {
  const fixture = fixtureRepo({
    'providers/fixture/portal/src/semantics.vue': `<template>
  <p>Move A → B, then use ↑↓ to navigate.</p>
  <button class="link"><span class="icon">⚙</span> Settings</button>
</template>
<style>
.header { display: flex; gap: 8px; }
.form { display: flex; flex-direction: column; gap: 8px; }
.list { display: grid; gap: 8px; }
.panel { background: var(--color-surface-raised); border: 1px solid var(--color-border-subtle); border-radius: 6px; padding: 12px; }
</style>
`,
  })
  const result = fixture.run()
  assert.equal(result.counts[RULES.FORBIDDEN_GLYPH] ?? 0, 1)
  assert.equal(result.counts[RULES.COMMON_WIDGET_SELECTOR] ?? 0, 1)
  assert.ok(result.diagnostics.some((diagnostic) => diagnostic.match === '⚙'))
  assert.ok(result.diagnostics.some((diagnostic) => diagnostic.match === '.panel'))
  assert.ok(!result.diagnostics.some((diagnostic) => diagnostic.match === '→' || diagnostic.match === '↑' || diagnostic.match === '↓'))
  assert.ok(!result.diagnostics.some((diagnostic) => /\.(?:header|form|list)/.test(diagnostic.match)))
})

test('scans canonical CSS and multiline control glyph context', () => {
  const fixture = fixtureRepo({
    'provider-sdk/portalkit/railgrid-ui.css': `.k-icon::before {\n  content:\n    "⚙";\n}\n`,
    'providers/fixture/portal/src/multiline.vue': `<template>
  <p>Move A
    →
    B.</p>
  <button
    class="icon"
  >
    ⚙
  </button>
  <button
    type="button"
  >
    View ↗
  </button>
</template>
`,
  })
  const result = fixture.run()
  const glyphs = result.diagnostics.filter((diagnostic) => diagnostic.rule === RULES.FORBIDDEN_GLYPH)
  assert.equal(glyphs.length, 3)
  assert.equal(glyphs.filter((diagnostic) => diagnostic.path.endsWith('railgrid-ui.css')).length, 1)
  assert.equal(glyphs.filter((diagnostic) => diagnostic.path.endsWith('multiline.vue')).length, 2)
  assert.ok(!glyphs.some((diagnostic) => diagnostic.match === '→'))
  assert.ok(glyphs.some((diagnostic) => diagnostic.match === '⚙'))
  assert.ok(glyphs.some((diagnostic) => diagnostic.match === '↗'))
})

test('keeps the canonical stylesheet handoff and native table-row contract', () => {
  const styles = fs.readFileSync(new URL('../provider-sdk/portalkit/styles.ts', import.meta.url), 'utf8')
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')
  const hostCss = fs.readFileSync(new URL('../portal/src/assets/main.css', import.meta.url), 'utf8')
  const table = fs.readFileSync(new URL('../provider-sdk/portalkit-vue/ResourceTable.vue', import.meta.url), 'utf8')

  assert.match(styles, /import railgridUIStyles from '\.\/railgrid-ui\.css\?inline'/)
  assert.match(css, /--railgrid-ui-canonical:\s*1/)
  assert.match(hostCss, /@import "\.\/railgrid-ui\.css" layer\(components\);/)
  assert.match(styles, /Never mutate an existing style element/)
  assert.doesNotMatch(styles, /style\.textContent !== railgridUIStyles/)
  assert.match(table, /:tabindex="isRowInteractive\(row\) \? 0 : undefined"/)
  assert.match(table, /@keydown="onRowKeydown\(row, \$event\)"/)
  assert.match(table, /isExplicitControlTarget/)
  assert.doesNotMatch(table, /:role="interactive \? 'button' : undefined"/)
})

test('keeps the responsive ResourcePage title canonical across provider detail views', () => {
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')
  const codeStyle = fs.readFileSync(new URL('../providers/code/portal/src/style.css', import.meta.url), 'utf8')
  const edgesStyle = fs.readFileSync(new URL('../providers/edges/portal/src/style.css', import.meta.url), 'utf8')
  const resourcePage = css.match(/\.k-resource-page\s*\{([^}]*)\}/s)?.[1] ?? ''
  const title = css.match(/\.k-resource-page__title\s*\{([^}]*)\}/s)?.[1] ?? ''
  const subtitle = css.match(/\.k-resource-page__subtitle\s*\{([^}]*)\}/s)?.[1] ?? ''
  const status = css.match(/\.k-resource-page__status\s*\{([^}]*)\}/s)?.[1] ?? ''
  const sectionTitle = css.match(/\.k-resource-section-card__title\s*\{([^}]*)\}/s)?.[1] ?? ''

  assert.match(resourcePage, /container-name:\s*resource-page;/)
  assert.match(resourcePage, /container-type:\s*inline-size;/)
  assert.match(title, /font-size:\s*18px;/)
  assert.match(title, /letter-spacing:\s*-\.02em/)
  assert.match(title, /line-height:\s*1\.25;/)
  assert.match(title, /overflow-wrap:\s*anywhere/)
  assert.match(title, /word-break:\s*break-word/)
  assert.match(subtitle, /overflow-wrap:\s*anywhere/)
  assert.match(subtitle, /text-align:\s*start/)
  assert.match(status, /min-width:\s*0/)
  assert.match(status, /overflow-wrap:\s*anywhere/)
  assert.match(sectionTitle, /overflow-wrap:\s*anywhere/)

  for (const width of [620, 520, 420]) {
    assert.match(css, new RegExp(`@container resource-page \\(max-width: ${width}px\\)`))
    assert.match(css, new RegExp(`@media \\(max-width: ${width}px\\)`), `${width}px fallback remains available`)
  }
  assert.match(css, /@container resource-page \(max-width: 620px\)[\s\S]*\.k-resource-page__header[\s\S]*flex-direction:\s*column;[\s\S]*\.k-resource-stat-cards[\s\S]*repeat\(2/)
  assert.match(css, /@container resource-page \(max-width: 520px\)[\s\S]*\.k-resource-section-card__header[\s\S]*flex-direction:\s*column;[\s\S]*\.k-resource-section-card__actions[\s\S]*justify-content:\s*flex-start;/)
  assert.match(css, /@container resource-page \(max-width: 420px\)[\s\S]*\.k-resource-stat-cards[\s\S]*minmax\(0, 1fr\)[\s\S]*\.k-resource-page__read-error,[\s\S]*\.k-resource-page__stale[\s\S]*align-items:\s*flex-start;/)
  assert.match(css, /@supports not \(container-type: inline-size\)[\s\S]*@media \(max-width: 620px\)[\s\S]*@media \(max-width: 520px\)[\s\S]*@media \(max-width: 420px\)/)
  assert.doesNotMatch(css, /@media\s*\(max-width:\s*859px\)/)

  const resourceCoarsePointer = css.slice(css.indexOf('@media (pointer: coarse)', css.indexOf('.k-resource-page')))
  assert.match(resourceCoarsePointer, /\.k-resource-page__actions :where\(button, a\)/)
  assert.match(resourceCoarsePointer, /\.k-resource-section-card__actions :where\(button, a\)/)
  assert.match(resourceCoarsePointer, /\.k-resource-page__retry[\s\S]*min-height:\s*44px;[\s\S]*min-width:\s*44px;/)

  for (const relative of [
    '../providers/code/portal/src/views/ConnectionDetailView.vue',
    '../providers/code/portal/src/views/RepoDetailView.vue',
    '../providers/edges/portal/src/Detail.vue',
    '../providers/edges/portal/src/ServiceEdit.vue',
    '../providers/infrastructure/portal/src/views/InstanceDetailPage.vue',
    '../portal/src/pages/MCPPage.vue',
  ]) {
    assert.match(fs.readFileSync(new URL(relative, import.meta.url), 'utf8'), /<ResourcePage\b/)
  }

  assert.doesNotMatch(codeStyle, /(?:repo|connection)-detail__resource\s*>\s*section\s*>\s*header\s+h1/)
  assert.doesNotMatch(edgesStyle, /(?:edge|service)-detail__resource\s*>\s*section\s*>\s*header\s+h1/)
})

test('keeps the ResourcePage title-first metadata and actions contract canonical', () => {
  const page = fs.readFileSync(new URL('../provider-sdk/portalkit-vue/ResourcePage.vue', import.meta.url), 'utf8')
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')
  const title = page.search(/<h1\b[^>]*class="k-resource-page__title"[^>]*>/)
  const meta = page.indexOf('class="k-resource-page__meta"')
  const subtitle = page.indexOf('class="k-resource-page__subtitle"')
  const headerSide = page.indexOf('class="k-resource-page__header-side"')
  const headerEnd = page.indexOf('</header>', headerSide)
  const metadataSource = page.slice(meta, subtitle)
  const headerSideSource = page.slice(headerSide, headerEnd)

  assert.match(page, /kind\?: string/)
  assert.doesNotMatch(page, /\beyebrow\b/)
  assert.ok(title >= 0 && title < meta && meta < subtitle, 'title, metadata, and subtitle must be ordered')
  assert.match(metadataSource, /class="k-resource-page__kind"[^>]*>\{\{ kind \}\}/)
  assert.match(metadataSource, /slot name="meta"/)
  assert.match(metadataSource, /class="k-resource-page__status"[^>]*><slot name="status" \/>/)
  assert.match(metadataSource, /class="k-resource-page__separator"[^>]*aria-hidden="true">·<\/span>/)
  assert.doesNotMatch(page, /k-resource-page__eyebrow/)
  assert.doesNotMatch(headerSideSource, /\$slots\.status|k-resource-page__status/)
  assert.match(headerSideSource, /\$slots\.actions/)
  const kindRule = css.match(/\.k-resource-page__kind\s*\{([^}]*)\}/s)?.[1] ?? ''
  assert.match(kindRule, /display:\s*inline-flex;/)
  assert.match(kindRule, /flex:\s*0 0 auto;/)
  assert.match(kindRule, /align-items:\s*center;/)
  assert.doesNotMatch(kindRule, /(?:color|font-family|font-size|font-weight|letter-spacing|text-transform):/)
  assert.match(css, /\.k-resource-page__separator\s*\{[\s\S]*flex:\s*0 0 auto;/)
  assert.match(css, /\.k-resource-page__status\s*\{[^}]*display:\s*inline-flex;/)

  for (const relative of [
    '../providers/code/portal/src/views/ConnectionDetailView.vue',
    '../providers/code/portal/src/views/RepoDetailView.vue',
    '../providers/edges/portal/src/Detail.vue',
    '../providers/edges/portal/src/ServiceEdit.vue',
    '../providers/infrastructure/portal/src/views/InstanceDetailPage.vue',
    '../portal/src/pages/MCPPage.vue',
  ]) {
    const source = fs.readFileSync(new URL(relative, import.meta.url), 'utf8')
    for (const match of source.matchAll(/<ResourcePage\b[^>]*>/g)) {
      assert.doesNotMatch(match[0], /\beyebrow\s*=/, `${relative} ResourcePage uses kind instead of eyebrow`)
    }
  }
})

test('keeps ResourcePage read-state announcements centralized and resilient', () => {
  const page = fs.readFileSync(new URL('../provider-sdk/portalkit-vue/ResourcePage.vue', import.meta.url), 'utf8')
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')

  assert.match(page, /props\.loaded === false && !props\.error/)
  assert.match(page, /const showInitialLoading = useDelayedLoading\(initialReadPending\)/)
  assert.match(page, /<Teleport[^>]*>\s*<span[^>]*class="k-resource-page__live"[^>]*role="status"[^>]*>[\s\S]*?showInitialLoading && initialReadPending/)
  const loadingPlaceholder = page.match(/<div[^>]*class="k-resource-page__loading k-delayed-loading"[^>]*>/)?.[0] ?? ''
  assert.match(loadingPlaceholder, /aria-hidden="true"/)
  assert.match(page, /props\.refreshMode === 'foreground'[\s\S]*Refreshing \$\{props\.title\}[\s\S]*Updating \$\{props\.title\}/)
  assert.match(page, /const staleMessageRole = computed\([\s\S]*'background' \? 'status' : 'alert'/)
  assert.match(page, /function requestRetry\(\)[\s\S]*if \(retrying\.value\) return[\s\S]*retryRequested\.value = true[\s\S]*emit\('retry'\)/)
  assert.match(css, /\.k-resource-page__meta\s*\{[^}]*color:\s*var\(--color-text-secondary/s)
  assert.match(css, /\.k-resource-page__read-message\s*\{[^}]*color:\s*var\(--color-text-primary/s)
  assert.match(css, /@media\s*\(pointer:\s*coarse\)[\s\S]*\.k-resource-page__retry\s*\{[^}]*min-height:\s*44px;[^}]*min-width:\s*44px;/)

  for (const relative of [
    '../providers/code/portal/src/views/ConnectionDetailView.vue',
  ]) {
    const source = fs.readFileSync(new URL(relative, import.meta.url), 'utf8')
    assert.doesNotMatch(source, /class="sr-only"[^>]*role="status"[^>]*aria-live="polite"[^>]*>Updating(?: connection)?…<\/span>/)
  }
})

test('keeps ResourceBackLink browser affordances and disabled state canonical', () => {
  const back = fs.readFileSync(new URL('../provider-sdk/portalkit-vue/ResourceBackLink.vue', import.meta.url), 'utf8')
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')

  assert.match(back, /if \(props\.disabled\) \{[\s\S]*event\.preventDefault\(\)[\s\S]*return/)
  assert.match(back, /event\.button !== 0/)
  assert.match(back, /event\.metaKey[\s\S]*event\.ctrlKey[\s\S]*event\.shiftKey[\s\S]*event\.altKey/)
  assert.match(back, /event\.preventDefault\(\)[\s\S]*emit\('back', event\)/)
  assert.match(back, /:aria-disabled="disabled \? 'true' : undefined"/)
  assert.match(back, /:tabindex="disabled \? -1 : undefined"/)
  assert.match(back, /iconOnly\?: boolean/)
  assert.match(back, /iconOnly: false/)
  assert.match(back, /<slot v-if="!iconOnly">Back<\/slot>/)
  assert.match(css, /\.k-back-action\[aria-disabled="true"\][\s\S]*opacity:\s*0\.4/)
  assert.match(css, /@media\s*\(pointer:\s*coarse\),\s*\(any-pointer:\s*coarse\)[\s\S]*\.k-back-action\s*\{[^}]*min-height:\s*44px;[^}]*min-width:\s*44px;/)
})

test('keeps sidebar child toggles on the borderless text-button recipe', () => {
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')
  const layout = fs.readFileSync(new URL('../portal/src/components/AppLayout.vue', import.meta.url), 'utf8')

  assert.match(css, /\.k-btn--text\s*\{[^}]*background:\s*transparent;[^}]*border-color:\s*transparent;/s)
  assert.equal((layout.match(/shell-nav-group-toggle k-btn k-btn--text flex h-5 w-5/g) ?? []).length, 2)
})

test('keeps page-level back navigation intrinsic-width on the shared recipe', () => {
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')
  const provision = fs.readFileSync(new URL('../providers/infrastructure/portal/src/views/ProvisionPage.vue', import.meta.url), 'utf8')

  assert.match(css, /\.k-back-action\s*\{[^}]*align-self:\s*flex-start;[^}]*inline-size:\s*fit-content;/s)
  const backlink = fs.readFileSync(new URL('../provider-sdk/portalkit-vue/ResourceBackLink.vue', import.meta.url), 'utf8')
  assert.match(backlink, /k-btn k-btn--ghost k-back-action/)
  assert.equal((provision.match(/<ResourceBackLink\b/g) || []).length, 1)
})

test('keeps resource-table controls and wide-table scrolling in the canonical recipe', () => {
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')
  const table = fs.readFileSync(new URL('../provider-sdk/portalkit-vue/ResourceTable.vue', import.meta.url), 'utf8')
  const sync = fs.readFileSync(new URL('./sync-portalkit.sh', import.meta.url), 'utf8')

  assert.match(table, /class="k-table--resource"/)
  assert.match(table, /'k-table': !showEmptyGuide/)
  assert.match(table, /class="k-table__controls"/)
  assert.match(table, /ariaLabel\?: string/)
  const scrollRegion = table.match(/<div\s+ref="tableScrollRegion"[\s\S]*?>/)?.[0] || ''
  assert.match(scrollRegion, /class="k-table__scroll"/)
  assert.match(scrollRegion, /role="region"/)
  assert.match(scrollRegion, /:aria-label="`\$\{tableAriaLabel\} scroll area`"/)
  assert.match(scrollRegion, /tabindex="0"/)
  assert.match(scrollRegion, /:aria-describedby="tableHasHorizontalOverflow \? tableScrollHintID : undefined"/)
  assert.match(table, /<table class="k-table__table" :aria-label="tableAriaLabel">/)
  assert.doesNotMatch(table, /Scrollable table/)
  assert.match(table, /<slot name="after-row" :row="row" :column-count="renderedColumnCount" \/>/)
  assert.match(table, /class="k-table__pagination"/)
  assert.doesNotMatch(table, /ResourceTable\.css/)

  assert.match(css, /\.k-table\.k-table--resource\s*\{[^}]*overflow:\s*hidden;/s)
  assert.match(css, /\.k-table__scroll\s*\{[^}]*overflow-x:\s*auto;/s)
  assert.match(css, /\.k-table__cell svg\s*\{[^}]*display:\s*inline-block;[^}]*vertical-align:\s*middle;/s)
  assert.match(css, /\.k-table__loading-control--search\s*\{[^}]*flex:\s*0 1 32rem;[^}]*max-width:\s*32rem;[^}]*width:\s*100%;/s)
  assert.match(css, /\.k-table__search\s*\{[^}]*flex:\s*0 1 32rem;[^}]*max-width:\s*32rem;[^}]*width:\s*100%;/s)
  assert.doesNotMatch(css, /\.k-table__search-input\s*\{[^}]*max-width:/s)
  assert.match(css, /@media \(max-width: 600px\)\s*\{[\s\S]*?\.k-table__search,\s*\.k-table__loading-control--search\s*\{[^}]*flex-basis:\s*100%;[^}]*max-width:\s*none;/)
  assert.match(table, /v-if="hasConfiguredControls" class="k-table__loading-controls" aria-hidden="true"/)
  assert.match(table, /v-for="filter in filters"[^>]*k-table__loading-control--filter/)
  assert.match(table, /const staleMessageRole = computed\(\(\) => props\.refreshMode === 'background' \? 'status' : 'alert'\)/)
  assert.match(table, /const staleMessageLive = computed\(\(\) => props\.refreshMode === 'background' \? 'polite' : 'assertive'\)/)
  assert.match(table, /class="k-table__stale" :role="staleMessageRole" :aria-live="staleMessageLive"/)
  assert.match(table, /const hasQuery = computed\(\(\) => !!currentQuery\.value\.trim\(\)\)/)
  assert.match(table, /const hasFacetFilters = computed\(\(\) => Object\.values\(currentFilters\.value\)\.some\(Boolean\)\)/)
  assert.match(table, /const clearActionLabel = computed\(\(\) => hasQuery\.value && hasFacetFilters\.value \? 'Clear all' : 'Clear filters'\)/)
  assert.match(table, /const noMatchText = computed\(\(\) => \{[\s\S]*props\.combinedFilterEmptyText[\s\S]*props\.searchEmptyText[\s\S]*props\.filterEmptyText/)
  assert.match(table, /<button v-if="hasFacetFilters" class="k-table__clear-filters"[^>]*>\{\{ clearActionLabel \}\}<\/button>/)
  assert.match(table, /<div v-if="hasFacetFilters" class="k-loading-shimmer k-table__loading-control k-table__loading-control--clear" \/>/)
  assert.match(table, /:aria-label="`Search \$\{tableAriaLabel\}`"/)
  assert.match(table, /const MAX_SKELETON_COLUMNS = 6/)
  assert.match(table, /visibleColumns\.value\.slice\(0, MAX_SKELETON_COLUMNS\)/)
  assert.match(table, /--k-table-loading-columns/)
  assert.match(table, /variant\?: 'queryable' \| 'simple'/)
  assert.match(table, /variant: 'queryable'/)
  assert.match(table, /:class="\[`k-table--\$\{variant\}`,/)
  assert.match(css, /\.k-table__scroll:focus-visible\s*\{[^}]*box-shadow:\s*inset/s)
  assert.match(css, /\.k-table__pending-cell\s*\{[^}]*text-align:\s*center;/s)
  assert.match(css, /\.k-table__page-size\s*\{[^}]*margin-inline-start:\s*auto;/s)
  assert.match(css, /\.k-table__search-input::\-webkit-search-cancel-button\s*\{[^}]*appearance:\s*none;/s)
  assert.match(css, /\.k-table th\s*\{[^}]*font-family:\s*var\(--font-mono/s)
  assert.match(css, /\.k-table__heading\s*\{[^}]*font-family:\s*var\(--font-mono/s)
  assert.match(table, /primary\?: boolean/)
  assert.match(table, /ariaLabel\?: string/)
  assert.match(table, /fullValue\?: \(row: Record<string, unknown>\) => string/)
  assert.match(table, /align\?: 'start' \| 'center' \| 'end'/)
  assert.match(table, /col\.ariaLabel \|\| col\.label \|\| col\.key/)
  assert.match(table, /k-table__heading--\$\{col\.align \?\? 'start'\}/)
  assert.match(table, /k-table__cell--\$\{col\.align \?\? 'start'\}/)
  assert.match(table, /function primaryValue\(row: Record<string, unknown>\): string/)
  assert.match(table, /column\?\.fullValue\?\.\(row\)/)
  assert.match(table, /data-full-value="primaryValue\(row\)"/)
  assert.doesNotMatch(table, /data-full-value="primaryValue\(row\)"[^>]*title=/)
  assert.doesNotMatch(table, /class="k-table__primary-value"[^>]*aria-label=/)
  assert.match(table, /columns\.find\(column => column\.primary\)\?\.key[\s\S]*columns\.find\(column => column\.key === 'name'\)\?\.key[\s\S]*columns\[0\]\?\.key/)
  assert.match(table, /v-for="col in visibleColumns"/)
  assert.match(table, /class="k-table__primary-actions"/)
  assert.match(table, /<slot :name="actionsColumn\.key"/)
  assert.doesNotMatch(table, /v-for="col in columns"/)
  assert.match(css, /\.k-table__heading--primary\s*\{\s*width:\s*100%;\s*\}/)
  assert.match(css, /\.k-table__cell--primary\s*\{\s*max-width:\s*0;\s*min-width:\s*14rem;\s*width:\s*100%;\s*\}/)
  assert.match(css, /\.k-table__row:hover \.k-table__primary-actions,[\s\S]*\.k-table__row:focus-within \.k-table__primary-actions/)
  assert.match(css, /@media \(hover: none\)[\s\S]*\.k-table__primary-actions,[\s\S]*\.k-table__primary-actions \.k-table-action\s*\{[^}]*opacity:\s*1;/)
  assert.match(css, /--k-table-readable-muted:\s*color-mix\(in srgb, var\(--color-text-secondary, #8a8ca6\) 90%, var\(--color-surface-raised, #111320\)\);/)
  assert.match(css, /--k-table-control-border:\s*color-mix\(in srgb, var\(--color-text-secondary, #8a8ca6\) 70%, var\(--color-surface-overlay, #171927\)\);/)
  assert.match(css, /--k-table-action-idle:\s*color-mix\(in srgb, var\(--color-text-secondary, #8a8ca6\) 80%, var\(--color-surface-raised, #111320\)\);/)
  assert.match(css, /\.k-table__search-input,[\s\S]*\.k-table__page-size-select\s*\{[^}]*border:\s*1px solid var\(--k-table-control-border/s)
  assert.match(css, /\.k-table__heading\s*\{[^}]*color:\s*var\(--k-table-readable-muted/s)
  assert.match(css, /grid-template-columns:\s*repeat\(var\(--k-table-loading-columns, 3\), minmax\(0, 1fr\)\)/)
  assert.match(css, /\.k-table\.k-table--resource \.k-table__heading--start,\s*\.k-table\.k-table--resource \.k-table__cell--start\s*\{\s*text-align:\s*start;/)
  assert.match(css, /\.k-table\.k-table--resource \.k-table__heading--center,\s*\.k-table\.k-table--resource \.k-table__cell--center\s*\{\s*text-align:\s*center;/)
  assert.match(css, /\.k-table\.k-table--resource \.k-table__heading--end,\s*\.k-table\.k-table--resource \.k-table__cell--end\s*\{\s*text-align:\s*end;/)
  const genericTableRuleIndex = css.indexOf('.k-table th')
  assert.ok(genericTableRuleIndex >= 0, 'generic table header rule must remain present')
  for (const align of ['start', 'center', 'end']) {
    const alignedSelectorIndex = css.indexOf(`.k-table.k-table--resource .k-table__heading--${align}`)
    assert.ok(alignedSelectorIndex > genericTableRuleIndex, `${align} alignment override must follow generic table rules`)
  }
  assert.match(table, /<Teleport to="body">[\s\S]*class="k-table__primary-tooltip"/)
  assert.match(css, /\.k-table__primary-tooltip\s*\{[^}]*position:\s*fixed;[^}]*visibility:\s*hidden;/s)
  assert.match(css, /\.k-table__primary-tooltip--positioned\s*\{\s*visibility:\s*visible;/)
  assert.match(css, /\.k-table-action\s*\{[^}]*color:\s*var\(--k-table-action-idle/s)
  assert.match(css, /@media \(pointer: coarse\)[\s\S]*\.k-table__page-button,[\s\S]*\.k-table-action\s*\{[^}]*height:\s*44px;[^}]*min-height:\s*44px;[^}]*min-width:\s*44px;[\s\S]*opacity:\s*1;[\s\S]*pointer-events:\s*auto;[\s\S]*width:\s*44px;/)
  assert.match(css, /@media \(pointer: coarse\)[\s\S]*\.k-table__search-clear\s*\{[^}]*min-height:\s*44px;[^}]*min-width:\s*44px;/)
  assert.match(css, /@media \(pointer: coarse\)[\s\S]*\.k-table__primary-actions\s*\{[^}]*opacity:\s*1;[^}]*pointer-events:\s*auto;/)

  assert.match(sync, /VUE_FILES=\([^\n]*ResourceTable\.vue/)
  assert.match(sync, /VUE_FILES=\([^\n]*table\.ts/)
  assert.match(sync, /OBSOLETE_FILES=\([^\n]*ResourceTable\.css/)
})

test('keeps ResourceTable quiet color roles above their contrast floors in both themes', () => {
  const host = fs.readFileSync(new URL('../portal/src/assets/main.css', import.meta.url), 'utf8')
  const dark = host.match(/@theme\s*\{([\s\S]*?)\n\}/)?.[1] ?? ''
  const light = host.match(/html\.light\s*\{([\s\S]*?)\n\}/)?.[1] ?? ''

  const token = (block, name) => {
    const value = block.match(new RegExp(`--${name}:\\s*(#[0-9a-fA-F]{6});`))?.[1]
    assert.ok(value, `${name} must be an opaque hex token for contrast verification`)
    return value
  }
  const channels = value => [1, 3, 5].map(offset => Number.parseInt(value.slice(offset, offset + 2), 16))
  const mix = (foreground, background, amount) => channels(foreground)
    .map((value, index) => Math.round(value * amount + channels(background)[index] * (1 - amount)))
  const luminance = color => color
    .map(value => value / 255)
    .map(value => value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4)
    .reduce((sum, value, index) => sum + value * [0.2126, 0.7152, 0.0722][index], 0)
  const contrast = (left, right) => {
    const [lighter, darker] = [luminance(left), luminance(right)].sort((a, b) => b - a)
    return (lighter + 0.05) / (darker + 0.05)
  }

  for (const theme of [dark, light]) {
    const secondary = token(theme, 'color-text-secondary')
    const raised = token(theme, 'color-surface-raised')
    const overlay = token(theme, 'color-surface-overlay')
    assert.ok(contrast(mix(secondary, raised, 0.9), channels(raised)) >= 4.5, 'table tertiary text must meet WCAG AA')
    assert.ok(contrast(mix(secondary, raised, 0.8), channels(raised)) >= 3, 'idle action icons must meet non-text contrast')
    assert.ok(contrast(mix(secondary, overlay, 0.7), channels(overlay)) >= 3, 'table control borders must remain identifiable')
  }
})

test('keeps inactive ResourceTable filter values above WCAG AA on their raised surface in both themes', () => {
  const host = fs.readFileSync(new URL('../portal/src/assets/main.css', import.meta.url), 'utf8')
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')
  const themes = [
    host.match(/@theme\s*\{([\s\S]*?)\n\}/)?.[1] ?? '',
    host.match(/html\.light\s*\{([\s\S]*?)\n\}/)?.[1] ?? '',
  ]
  const token = (block, name) => {
    const value = block.match(new RegExp('--' + name + ':\\s*(#[0-9a-fA-F]{6});'))?.[1]
    assert.ok(value, name + ' must be an opaque hex token for contrast verification')
    return value
  }
  const channels = value => [1, 3, 5].map(offset => Number.parseInt(value.slice(offset, offset + 2), 16))
  const luminance = color => color
    .map(value => value / 255)
    .map(value => value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4)
    .reduce((sum, value, index) => sum + value * [0.2126, 0.7152, 0.0722][index], 0)
  const contrast = (left, right) => {
    const [lighter, darker] = [luminance(left), luminance(right)].sort((a, b) => b - a)
    return (lighter + 0.05) / (darker + 0.05)
  }
  const rule = selector => {
    const start = css.indexOf(selector + ' {')
    assert.ok(start >= 0, 'canonical stylesheet contains ' + selector)
    const end = css.indexOf('}', start)
    assert.ok(end > start, selector + ' has a complete rule')
    return css.slice(start, end)
  }

  assert.match(rule('.k-table__filter'), /background:\s*var\(--color-surface-raised[,)]/)
  assert.match(
    rule('.k-table__filter:not(.is-active) .k-table__filter-trigger'),
    /color:\s*var\(--k-table-readable-muted,\s*var\(--color-text-secondary,[^;]+;/,
    'the inactive filter value uses the table’s readable muted text',
  )
  const mutedMix = css.match(/--k-table-readable-muted:\s*color-mix\(in srgb, var\(--color-text-secondary,[^)]+\)\s*(\d+)%, var\(--color-surface-raised,[^)]+\)\);/)
  assert.ok(mutedMix, 'the muted token mixes secondary text with the raised surface')
  const secondaryWeight = Number(mutedMix[1]) / 100
  for (const theme of themes) {
    const raised = channels(token(theme, 'color-surface-raised'))
    const secondary = channels(token(theme, 'color-text-secondary'))
    const muted = secondary.map((channel, index) => channel * secondaryWeight + raised[index] * (1 - secondaryWeight))
    const ratio = contrast(muted, raised)
    assert.ok(ratio >= 4.5, 'inactive filter text must meet WCAG AA on its raised surface (' + ratio.toFixed(2) + ':1)')
  }
})

test('keeps selected and tinted PortalKit controls readable in both themes', () => {
  const host = fs.readFileSync(new URL('../portal/src/assets/main.css', import.meta.url), 'utf8')
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')
  const dark = host.match(/@theme\s*\{([\s\S]*?)\n\}/)?.[1] ?? ''
  const light = host.match(/html\.light\s*\{([\s\S]*?)\n\}/)?.[1] ?? ''

  const token = (block, name) => {
    const value = block.match(new RegExp(`--${name}:\\s*(#[0-9a-fA-F]{6});`))?.[1]
    assert.ok(value, `${name} must be an opaque hex token for contrast verification`)
    return value
  }
  const rgbaToken = block => {
    const match = block.match(/--color-accent-subtle:\s*rgba\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*,\s*([\d.]+)\s*\);/)
    assert.ok(match, 'accent-subtle must expose an rgba token for contrast verification')
    return {
      color: [Number(match[1]), Number(match[2]), Number(match[3])],
      alpha: Number(match[4]),
    }
  }
  const channels = value => [1, 3, 5].map(offset => Number.parseInt(value.slice(offset, offset + 2), 16))
  const mix = (foreground, background, amount) => foreground
    .map((value, index) => Math.round(value * amount + background[index] * (1 - amount)))
  const luminance = color => color
    .map(value => value / 255)
    .map(value => value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4)
    .reduce((sum, value, index) => sum + value * [0.2126, 0.7152, 0.0722][index], 0)
  const contrast = (left, right) => {
    const [lighter, darker] = [luminance(left), luminance(right)].sort((a, b) => b - a)
    return (lighter + 0.05) / (darker + 0.05)
  }
  const rule = (selector, fromEnd = false) => {
    const start = fromEnd ? css.lastIndexOf(selector) : css.indexOf(selector)
    assert.ok(start >= 0, `canonical stylesheet contains ${selector}`)
    const end = css.indexOf('}', start)
    assert.ok(end > start, `${selector} has a complete rule`)
    return css.slice(start, end)
  }

  assert.match(rule('.k-menu-item.is-selected'), /color:\s*var\(--color-accent-hover/)
  assert.match(rule('.k-layout-selector__item.is-selected', true), /color:\s*var\(--color-text-primary/)
  assert.match(rule('.k-tab--active'), /color:\s*var\(--color-accent-hover/)
  assert.match(rule('.k-table__filter.is-active .k-table__filter-label'), /color:\s*var\(--color-accent-hover/)
  assert.match(rule('.k-table__filter-option[aria-selected="true"]'), /color:\s*var\(--color-accent-hover/)
  assert.match(rule('.k-toast__action'), /color:\s*var\(--color-accent-hover/)
  assert.match(rule('.k-inline-notification__action {'), /color:\s*var\(--color-accent-hover/)
  assert.match(rule('.k-btn--primary'), /background:\s*var\(--color-accent[\s\S]*?color:\s*var\(--color-on-accent/)
  assert.match(css, /\.k-tab__count[\s\S]*?background:\s*var\(--color-accent,[\s\S]*?color:\s*var\(--color-on-accent/)

  for (const theme of [dark, light]) {
    const accent = channels(token(theme, 'color-accent'))
    const accentHover = channels(token(theme, 'color-accent-hover'))
    const raised = channels(token(theme, 'color-surface-raised'))
    assert.ok(contrast(channels(token(theme, 'color-text-primary')), raised) >= 4.5)
    const overlay = channels(token(theme, 'color-surface-overlay'))
    const subtle = rgbaToken(theme)
    const selectedSurface = mix(subtle.color, raised, subtle.alpha)
    const actionHoverSurface = mix(accent, raised, 0.22)
    const activeFilterLabelSurface = mix(raised, overlay, 0.78)
    for (const surface of [selectedSurface, actionHoverSurface, activeFilterLabelSurface]) {
      assert.ok(contrast(accentHover, surface) >= 4.5, `accent-hover must meet WCAG AA on tinted surface (${contrast(accentHover, surface).toFixed(2)}:1)`)
    }
  }
})

test('keeps PortalKit confirmations scoped, safe, and geometry-compatible', () => {
  const vue = fs.readFileSync(new URL('../provider-sdk/portalkit-vue/ConfirmDialog.vue', import.meta.url), 'utf8')
  const vanilla = fs.readFileSync(new URL('../provider-sdk/portalkit/modal.ts', import.meta.url), 'utf8')
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')

  assert.match(vue, /@keydown="onKeydown"/)
  assert.doesNotMatch(vue, /window\.addEventListener\('keydown'/)
  assert.match(vue, /confirmState\.danger \? cancelBtn\.value : confirmBtn\.value/)
  assert.match(vue, /target instanceof Node\).*modalRef\.value\?\.contains\(target\)/)
  assert.match(vue, /if \(e\.key === 'Tab'\)/)
  assert.match(vue, /<dialog\b[^>]*ref="dialogRef"[^>]*role="alertdialog"/)
  assert.match(vue, /dialogRef\.value\?\.showModal\(\)/)
  assert.match(vue, /if \(!open\) dialogRef\.value\?\.close\(\)/)
  assert.match(vue, /class="k-modal k-modal--confirm"/)
  assert.match(vanilla, /k-modal k-modal--confirm k-modal--vanilla/)
  assert.match(vanilla, /opts\.danger && showCancel \? '\[data-k-modal-cancel\]' : '\[data-k-modal-confirm\]'/)
  assert.match(vanilla, /overlay\.addEventListener\('keydown', onKey\)/)
  assert.match(vanilla, /const overlay = document\.createElement\('dialog'\)/)
  assert.match(vanilla, /overlay\.showModal\(\)/)
  assert.match(vanilla, /overlay\.close\(\)\s*overlay\.remove\(\)/)
  const confirmRule = css.match(/\.k-modal--confirm\s*\{([\s\S]*?)\n\}/)?.[1] ?? ''
  assert.match(confirmRule, /max-height:\s*min\(640px, calc\(100vh - 48px\)\)/)
  assert.match(confirmRule, /max-height:\s*min\(640px, calc\(100dvh - 48px\)\)/)
  assert.match(css, /\.k-modal--confirm \.k-modal__body\s*\{[\s\S]*?overflow-y: auto;/)
})

test('gives every ResourceTable caller a descriptive table and scroll-region name', () => {
  const sourceRoots = [
    path.resolve(new URL('../portal/', import.meta.url).pathname),
    path.resolve(new URL('../providers/', import.meta.url).pathname),
  ]
  const vueFiles = []
  const visit = (directory) => {
    for (const entry of fs.readdirSync(directory, { withFileTypes: true })) {
      if (['.git', 'dist', 'node_modules'].includes(entry.name)) continue
      const absolute = path.join(directory, entry.name)
      if (entry.isDirectory()) visit(absolute)
      else if (entry.isFile() && entry.name.endsWith('.vue')) vueFiles.push(absolute)
    }
  }
  sourceRoots.forEach(visit)

  let callers = 0
  for (const file of vueFiles) {
    const source = fs.readFileSync(file, 'utf8')
    for (const opening of source.matchAll(/<ResourceTable\b[^>]*>/g)) {
      callers += 1
      assert.match(opening[0], /(?:aria-label|:aria-label)=\s*(?:"[^"]+"|'[^']+')/, file)
      assert.doesNotMatch(opening[0], /Scrollable table/, file)
    }
  }
  assert.ok(callers > 0, 'ResourceTable callers should be discovered')

  const workloads = fs.readFileSync(new URL('../providers/edges/portal/src/Workloads.vue', import.meta.url), 'utf8')
  assert.match(workloads, /<template #after-row="\{ row, columnCount \}">/)
  assert.match(workloads, /<td\b[^>]*:colspan="columnCount"[^>]*>/)
  assert.doesNotMatch(workloads, /:colspan="workloadColumns\.length"/)
})

test('keeps generic resource-table icon actions accessible, toned, and vendored', () => {
  const action = fs.readFileSync(new URL('../provider-sdk/portalkit-vue/ResourceTableActionButton.vue', import.meta.url), 'utf8')
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')
  const sync = fs.readFileSync(new URL('./sync-portalkit.sh', import.meta.url), 'utf8')

  assert.match(action, /icon: Component/)
  assert.match(action, /label: string/)
  assert.match(action, /busyLabel\?: string/)
  assert.match(action, /busy\?: boolean/)
  assert.match(action, /disabled\?: boolean/)
  assert.match(action, /type ResourceTableActionTone = 'neutral' \| 'accent' \| 'warning' \| 'danger'/)
  assert.match(action, /class="k-table-action"/)
  assert.match(action, /:class="\[`k-table-action--\$\{tone\}`/)
  assert.match(action, /<ResourceTableActionTooltip :anchor="button" :label="accessibleLabel" \/>/)
  assert.doesNotMatch(action, /data-k-tip/)
  assert.doesNotMatch(action, /:title="accessibleLabel"/)
  assert.match(action, /:aria-label="accessibleLabel"/)
  assert.match(action, /:aria-busy="busy \|\| undefined"/)
  assert.match(action, /:aria-disabled="busy \? 'true' : undefined"/)
  assert.match(action, /:disabled="disabled && !busy"/)
  assert.match(action, /@click\.stop="onClick"/)
  assert.match(action, /if \(props\.busy \|\| props\.disabled\) return\s+emit\('click', event\)/)
  assert.match(action, /<Loader2 v-if="busy"[^>]*k-table-action__icon--spinning/)
  assert.match(action, /<component[\s\S]*:is="icon"[\s\S]*v-else/)

  for (const tone of ['neutral', 'accent', 'warning', 'danger']) {
    assert.match(css, new RegExp(`\\.k-table-action--${tone}:hover,`))
    assert.match(css, new RegExp(`\\.k-table-action--busy\\.k-table-action--${tone}\\s*\\{`))
  }
  assert.match(css, /\.k-table-action--busy\.k-table-action--accent\s*\{[^}]*color:\s*var\(--color-accent/s)
  assert.match(css, /\.k-table-action--busy\.k-table-action--warning\s*\{[^}]*color:\s*var\(--color-warning/s)
  assert.match(sync, /VUE_FILES=\([^)]*ResourceTableActionButton\.vue/)
})

test('keeps resource section cards bounded and supports headerless sections', () => {
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')
  const sectionCard = fs.readFileSync(new URL('../provider-sdk/portalkit-vue/ResourceSectionCard.vue', import.meta.url), 'utf8')
  const card = css.match(/\.k-resource-section-card\s*\{([^}]*)\}/s)?.[1] ?? ''

  assert.match(card, /box-sizing:\s*border-box/)
  assert.match(sectionCard, /title\?:\s*string/)
  assert.match(sectionCard, /v-if="props\.title"[\s\S]*class="k-resource-section-card__title"/)
  assert.match(sectionCard, /v-if="props\.eyebrow \|\| props\.title \|\| props\.description \|\| \$slots\.actions"/)
  assert.match(sectionCard, /:aria-labelledby="props\.title && headingId \? headingId : undefined"/)
})

test('keeps platform-admin flat lists and navigation on shared host patterns', () => {
  const root = new URL('../portal/src/pages/bonkers/', import.meta.url)
  for (const file of ['OrgsSection.vue', 'ProvidersSection.vue', 'UsersSection.vue']) {
    const source = fs.readFileSync(new URL(file, root), 'utf8')
    assert.match(source, /import ResourceTable from '@\/portalkit\/ResourceTable\.vue'/)
    assert.match(source, /<ResourceTable/)
    assert.match(source, file === 'UsersSection.vue' ? /:interactive="false"/ : /:interactive="true"/)
    if (file !== 'UsersSection.vue') {
      assert.match(source, /import ResourcePage from '@\/portalkit\/ResourcePage\.vue'/)
      assert.match(source, /import ResourceBackLink from '@\/portalkit\/ResourceBackLink\.vue'/)
    }
    assert.match(source, /:loaded="admin\.loaded"/)
    assert.doesNotMatch(source, /<table\b/)
  }

  const providers = fs.readFileSync(new URL('ProvidersSection.vue', root), 'utf8')
  assert.match(providers, /provider\.registered \? \(provider\.ready \? 'ready' : 'not ready'\) : ''/)
  assert.match(providers, /<StatusBadge :status="providerStatus\(row\).label" :tone="providerStatus\(row\).tone"/)
  assert.match(providers, /if \(providerFlag\(row, 'registered'\)\) return providerFlag\(row, 'ready'\)/)
  assert.match(providers, /label: 'Ready', tone: 'success'/)
  assert.match(providers, /label: 'Not ready', tone: 'danger'/)

  const store = fs.readFileSync(new URL('../portal/src/stores/admin.ts', import.meta.url), 'utf8')
  const shell = fs.readFileSync(new URL('../portal/src/pages/BonkersPage.vue', import.meta.url), 'utf8')
  const appLayout = fs.readFileSync(new URL('../portal/src/components/AppLayout.vue', import.meta.url), 'utf8')
  const navigationDock = fs.readFileSync(new URL('../portal/src/composables/useNavigationDock.ts', import.meta.url), 'utf8')
  assert.match(store, /const loaded = ref\(false\)/)
  assert.match(store, /seeds\.value = sd\s+loaded\.value = true/)
  assert.match(shell, /import \{ useSidebarExpansion \} from '@\/composables\/useSidebarExpansion'/)
  assert.match(shell, /:class="\[sidebarExpanded \? 'w-48' : 'w-14', narrow && sidebarExpanded \?/)
  assert.match(appLayout, /const \{ sidebarExpanded, narrow, toggleSidebar, closeNarrowSidebar \} = useSidebarExpansion\(\)/)
  assert.match(appLayout, /import \{ useNavigationDock \} from '@\/composables\/useNavigationDock'/)
  assert.match(appLayout, /\} = useNavigationDock\(computed\(\(\) => !narrow\.value && sidebarExpanded\.value\), computed\(/)
  assert.match(shell, /shadow-\[0_0_14px_var\(--color-accent-glow\)\]/)
  assert.match(shell, /:aria-current="\$route\.path === s\.to \? 'page' : undefined"/)
  assert.match(shell, /auth\.logout\(\)\s+void router\.replace\('\/login'\)/)
  assert.match(navigationDock, /const layoutInsets = claimLayoutInsets\(\)/)
  assert.match(navigationDock, /onUnmounted\(\(\) => \{[\s\S]*layoutInsets\.release\(\)/)
})

test('keeps dense checkboxes compact without decorative focus glow', () => {
  const css = fs.readFileSync(new URL('../provider-sdk/portalkit/railgrid-ui.css', import.meta.url), 'utf8')
  const checkbox = css.match(/\.k-checkbox\s*\{([^}]*)\}/)?.[1] ?? ''
  const focus = css.match(/\.k-checkbox:focus\s*\{([^}]*)\}/)?.[1] ?? ''
  const focusVisible = css.match(/\.k-checkbox:focus-visible\s*\{([^}]*)\}/)?.[1] ?? ''

  assert.match(checkbox, /width:\s*14px/)
  assert.match(checkbox, /height:\s*14px/)
  assert.match(checkbox, /min-width:\s*0/)
  assert.match(checkbox, /min-height:\s*0/)
  assert.match(checkbox, /padding:\s*0/)
  assert.match(checkbox, /accent-color:\s*var\(--color-accent/)
  assert.match(focus, /box-shadow:\s*none/)
  assert.match(focusVisible, /outline:\s*2px solid var\(--color-accent/)
  assert.match(focusVisible, /box-shadow:\s*none/)
  assert.doesNotMatch(`${checkbox}\n${focus}\n${focusVisible}`, /accent-glow/)
})

test('supports an exact, design-referenced exception and rejects stale locators', () => {
  const source = 'railgrid-provider-fixture .bubble {\n  border-radius: 14px;\n}\n'
  const valid = fixtureRepo({ 'providers/fixture/portal/src/style.css': source })
  const validResult = valid.run({
    exceptions: {
      version: 1,
      exceptions: [{
        rule: RULES.PILL_RADIUS,
        path: 'providers/fixture/portal/src/style.css',
        line: 2,
        column: 3,
        match: 'border-radius: 14px',
        reference: 'design.quality.exceptions',
        reason: 'App Studio conversational bubble geometry is explicitly sanctioned.',
      }],
    },
  })
  assert.deepEqual(validResult.diagnostics, [])

  const stale = valid.run({
    exceptions: {
      version: 1,
      exceptions: [{
        rule: RULES.PILL_RADIUS,
        path: 'providers/fixture/portal/src/style.css',
        line: 2,
        column: 4,
        match: 'border-radius: 14px',
        reference: 'design.quality.exceptions',
        reason: 'App Studio conversational bubble geometry is explicitly sanctioned.',
      }],
    },
  })
  assert.equal(stale.diagnostics.length, 1)
  assert.equal(stale.diagnostics[0].rule, RULES.EXCEPTION_REGISTRY)
  assert.match(stale.diagnostics[0].message, /locator/)
})

test('rejects malformed or debt-like exception registries', () => {
  const fixture = fixtureRepo({ 'providers/fixture/portal/src/style.css': '.x { color: var(--color-accent); }\n' })
  const malformed = fixture.run({
    exceptions: {
      version: 1,
      exceptions: [{
        rule: RULES.RAW_COLOR,
        path: 'providers/fixture/portal/src/style.css',
        line: 1,
        column: 1,
        match: 'color',
        reference: 'design.quality.exceptions',
        reason: 'temporary debt baseline',
      }],
    },
  })
  assert.equal(malformed.diagnostics.length, 1)
  assert.equal(malformed.diagnostics[0].rule, RULES.EXCEPTION_REGISTRY)
  assert.match(malformed.diagnostics[0].message, /debt|temporary|baseline/i)

  const unknownKey = fixture.run({
    exceptions: {
      version: 1,
      exceptions: [{
        rule: RULES.RAW_COLOR,
        path: 'providers/fixture/portal/src/style.css',
        line: 1,
        column: 1,
        match: 'color',
        reference: 'design.quality.exceptions',
        reason: 'A precise sanctioned exception.',
        expires: '2099-01-01',
      }],
    },
  })
  assert.equal(unknownKey.diagnostics.length, 1)
  assert.equal(unknownKey.diagnostics[0].rule, RULES.EXCEPTION_REGISTRY)
  assert.match(unknownKey.diagnostics[0].message, /unknown key/)
})

test('rejects an exception whose stable design ID is not in the design catalog', () => {
  const fixture = fixtureRepo({ 'providers/fixture/portal/src/style.css': '.x { color: var(--color-accent); }\n' })
  const result = fixture.run({
    exceptions: {
      version: 1,
      exceptions: [{
        rule: RULES.RAW_COLOR,
        path: 'providers/fixture/portal/src/style.css',
        line: 1,
        column: 1,
        match: 'color',
        reference: 'design.quality.missing',
        reason: 'A precise sanctioned exception.',
      }],
    },
  })
  assert.equal(result.diagnostics.length, 1)
  assert.equal(result.diagnostics[0].rule, RULES.EXCEPTION_REGISTRY)
  assert.match(result.diagnostics[0].message, /does not resolve/i)
})

test('accepts a direct schema-valid designId outside the design namespace', () => {
  const fixture = fixtureRepo({ 'providers/fixture/portal/src/style.css': 'color: var(--color-accent);\n' })
  writeDesignEntry(fixture.repoRoot, 'fixture.exceptions')
  const result = fixture.run({
    exceptions: {
      version: 1,
      exceptions: [{
        rule: RULES.RAW_COLOR,
        path: 'providers/fixture/portal/src/style.css',
        line: 1,
        column: 1,
        match: 'color',
        designId: 'fixture.exceptions',
        reason: 'A precise sanctioned exception.',
      }],
    },
  })

  assert.deepEqual(result.diagnostics, [])
})

test('rejects conflicting direct designId and legacy reference values', () => {
  const fixture = fixtureRepo({ 'providers/fixture/portal/src/style.css': 'color: var(--color-accent);\n' })
  writeDesignEntry(fixture.repoRoot, 'fixture.exceptions')
  const result = fixture.run({
    exceptions: {
      version: 1,
      exceptions: [{
        rule: RULES.RAW_COLOR,
        path: 'providers/fixture/portal/src/style.css',
        line: 1,
        column: 1,
        match: 'color',
        designId: 'fixture.exceptions',
        reference: 'design.quality.exceptions',
        reason: 'A precise sanctioned exception.',
      }],
    },
  })

  assert.equal(result.diagnostics.length, 1)
  assert.equal(result.diagnostics[0].rule, RULES.EXCEPTION_REGISTRY)
  assert.match(result.diagnostics[0].message, /designId and reference.*same design document/i)
})

test('canonical roots are replaceable without weakening provider scanning', () => {
  const fixture = fixtureRepo({
    'custom/canonical.ts': `const className = 'pk-canonical';\n`,
    'providers/fixture/portal/src/App.vue': `<template><div class="k-card">ok</div></template>\n`,
  })
  const result = fixture.run({ canonicalRoots: ['custom'] })
  assert.ok(result.diagnostics.some((diagnostic) => diagnostic.rule === RULES.LEGACY_PK && diagnostic.path === 'custom/canonical.ts'))
})

test('scans host and standalone surfaces while recognizing exact authorities', () => {
  const fixture = fixtureRepo({
    'portal/src/assets/railgrid-ui.css': '.k-card { color: var(--color-text-primary); }\n',
    'portal/src/assets/main.css': ':root { --color-surface: #0a0b12; }\n.bad { color: #abc; }\n',
    'providers/fixture/portal/public/index.html': '<style>:root { --color-surface: #0a0b12; } body { color: #abc; }</style>\n',
  }, {
    providerRoots: ['portal', 'providers/*/portal'],
    canonicalConsumerPaths: ['portal/src/assets/railgrid-ui.css'],
    tokenAuthorityPaths: ['portal/src/assets/main.css', 'providers/fixture/portal/public/index.html'],
  })
  const result = fixture.run()
  assert.ok(result.files.includes('portal/src/assets/railgrid-ui.css'))
  assert.ok(result.files.includes('providers/fixture/portal/public/index.html'))
  assert.ok(!result.diagnostics.some((diagnostic) => diagnostic.rule === RULES.PROVIDER_K_SELECTOR))
  assert.equal(result.diagnostics.filter((diagnostic) => diagnostic.rule === RULES.RAW_COLOR).length, 2)
  assert.ok(result.diagnostics.some((diagnostic) => diagnostic.path === 'portal/src/assets/main.css' && diagnostic.match === '#abc'))
  assert.ok(result.diagnostics.some((diagnostic) => diagnostic.path.endsWith('/public/index.html') && diagnostic.match === '#abc'))
})

test('accepts both theme-correct on-accent fallbacks without allowing raw foreground colors', () => {
  const fixture = fixtureRepo({
    'providers/fixture/portal/src/style.css': [
      '.dark-action { color: var(--color-on-accent, #0a0b12); }',
      '.light-action { color: var(--color-on-accent, #ffffff); }',
      '.bad { color: #0a0b12; }',
      '',
    ].join('\n'),
  })
  const result = fixture.run()
  const rawColors = result.diagnostics.filter((diagnostic) => diagnostic.rule === RULES.RAW_COLOR)
  assert.equal(rawColors.length, 1)
  assert.equal(rawColors[0].match, '#0a0b12')
  assert.match(rawColors[0].path, /providers\/fixture\/portal\/src\/style\.css$/)
})

test('accepts theme-scoped content color fallbacks only at their documented values', () => {
  const fixture = fixtureRepo({
    'providers/fixture/portal/src/style.css': [
      '.light { --block-blue: var(--color-content-blue-text, rgb(56 125 201)); }',
      'html.dark .light { --block-blue: var(--color-content-blue-text, rgb(94, 135, 201)); }',
      '.wash { background: var(--color-content-blue-bg, rgb(20 58 78)); }',
      '.swapped { color: var(--color-content-blue-text, rgb(20 58 78)); }',
      '.raw { color: rgb(56 125 201); }',
      '.unknown { color: var(--color-content-teal-text, rgb(56 125 201)); }',
      '',
    ].join('\n'),
  })
  const diagnostics = fixture.run().diagnostics
  const rawColors = diagnostics.filter((diagnostic) => diagnostic.rule === RULES.RAW_COLOR)
  assert.deepEqual(rawColors.map((diagnostic) => diagnostic.line), [4, 5, 6])
  assert.ok(diagnostics.some((diagnostic) => diagnostic.rule === RULES.UNKNOWN_COLOR_TOKEN && diagnostic.match === '--color-content-teal-text'))
})

test('declares every content color token in both host themes at its accepted fallback values', () => {
  const host = fs.readFileSync(new URL('../portal/src/assets/main.css', import.meta.url), 'utf8')
  // `static`: Tailwind drops unreferenced @theme variables, and no host
  // source references a content color.
  const dark = host.match(/@theme static\s*\{([\s\S]*?)\n\}/)?.[1] ?? ''
  const light = host.match(/html\.light\s*\{([\s\S]*?)\n\}/)?.[1] ?? ''
  const compact = (value) => value.replace(/\s+/g, '')
  const content = [...COLOR_TOKENS].filter((token) => token.startsWith('content-'))
  assert.equal(content.length, 19)
  for (const token of content) {
    const [darkValue, lightValue] = DARK_FALLBACKS[token] ?? []
    const declared = (block) => block.match(new RegExp(`--color-${token}:\\s*([^;]+);`))?.[1]
    assert.equal(compact(declared(dark) ?? ''), darkValue, `${token} dark base`)
    assert.equal(compact(declared(light) ?? ''), lightValue, `${token} light override`)
  }
})

test('accepts current and standalone-compatible muted token fallbacks', () => {
  const fixture = fixtureRepo({
    'providers/fixture/portal/src/style.css': [
      '.current { color: var(--color-text-muted, #8587a1); }',
      '.standalone { color: var(--color-text-muted, #5d5f78); }',
      '.raw { color: #5d5f78; }',
      '',
    ].join('\n'),
  })
  const rawColors = fixture.run().diagnostics.filter((diagnostic) => diagnostic.rule === RULES.RAW_COLOR)
  assert.equal(rawColors.length, 1)
  assert.equal(rawColors[0].match, '#5d5f78')
})

test('rejects unknown color token declarations in authority stylesheets', () => {
  const fixture = fixtureRepo({
    'providers/fixture/portal/src/style.css': ':root { --color-surafce: #0a0b12; }\n',
  }, {
    tokenAuthorityPaths: ['providers/fixture/portal/src/style.css'],
  })
  const result = fixture.run()
  assert.ok(result.diagnostics.some((diagnostic) => diagnostic.rule === RULES.UNKNOWN_COLOR_TOKEN && diagnostic.match === '--color-surafce'))
})


test('checks canonical AgentKit while excluding its verifier-owned distribution copies', () => {
  const fixture = fixtureRepo({
    'provider-sdk/agentkit/agent-ui.css': '.k-ai-fixture { color: #ff0000; }',
    'providers/fixture/portal/src/agentkit/agent-ui.css': '.k-ai-fixture { color: #ff0000; }',
    'providers/fixture/portal/src/feature.css': '.k-ai-fixture { padding: 1px; }',
  })
  const result = fixture.run({
    canonicalRoots: ['provider-sdk/portalkit', 'provider-sdk/agentkit'],
    vendoredSegments: ['portalkit', 'agentkit'],
  })
  assert.ok(result.files.includes('provider-sdk/agentkit/agent-ui.css'))
  assert.ok(!result.files.some(file => file.includes('/src/agentkit/')))
  assert.ok(result.diagnostics.some(d => d.path === 'provider-sdk/agentkit/agent-ui.css'))
  assert.ok(result.diagnostics.some(d => d.path === 'providers/fixture/portal/src/feature.css' && d.rule === RULES.PROVIDER_K_SELECTOR))
})

test('rejects unbalanced raw CSS and SFC style blocks with exact source positions', () => {
  const fixture = fixtureRepo({
    'providers/fixture/portal/src/raw.css': '.valid { display: flex; }\n  color: inherit;\n}\n.open { display: grid;\n',
    'providers/fixture/portal/src/View.vue': '<template><div /></template>\n<style>\n.good { display: flex; }\n}\n</style>',
  })
  const errors = fixture.run().diagnostics.filter(d => d.rule === RULES.CSS_BLOCK_BALANCE)
  assert.deepEqual(errors.map(d => [d.path.split('/').at(-1), d.line, d.column]), [
    ['View.vue', 4, 1], ['raw.css', 3, 1], ['raw.css', 4, 7],
  ])
})

test('CSS balance accepts nested rules, strings, comments, escaped braces, and URL payloads', () => {
  const fixture = fixtureRepo({
    'providers/fixture/portal/src/raw.css': String.raw`/* } */
@media (min-width: 800px) { .content::after { content: "}\\\"{"; } }
.escaped\{name { background-image: url(https://example.test/image{opaque); }
.svg { background-image: url('data:image/svg+xml,<svg>{</svg>'); }
`,
    'providers/fixture/portal/src/View.vue': '<template><div>{{ { value: 1 } }}</div></template><script>const sample = "}"</script><style>.ok { content: "}"; }</style><style scoped>.also-ok { display: grid; }</style>',
    'providers/fixture/portal/src/Indented.vue': '<template><div /></template><style lang="sass">.ok\n  content: "}"\n</style>',
  })
  assert.deepEqual(fixture.run().diagnostics.filter(d => d.rule === RULES.CSS_BLOCK_BALANCE), [])
})

test('Vue section navigation uses shared Tabs while native non-section and vanilla patterns remain valid', () => {
  const fixture = fixtureRepo({
    'providers/fixture/portal/src/Bad.vue': '<template>\n<nav class="compact k-tabs"><button class="k-tab">Models</button></nav>\n</template>',
    'providers/fixture/portal/src/Conditional.vue': '<template><nav v-if="tabs.length > 1" class="k-tabs" /></template>',
    'providers/fixture/portal/src/AttributeText.vue': `<template><nav title='example class="k-tabs"' class="breadcrumbs" /></template>`,
    'providers/fixture/portal/src/Good.vue': `<template><Tabs :tabs="tabs" :active="active" /><nav class="breadcrumbs" /></template><script>const example = '<nav class="k-tabs">'</script>`,
    'provider-sdk/portalkit/Tabs.vue': '<template><nav class="k-tabs"><slot /></nav></template>',
    'providers/fixture/portal/src/vanilla.ts': 'const html = `<nav class="k-tabs"></nav>`',
  })
  const errors = fixture.run().diagnostics.filter(d => d.rule === RULES.SHARED_TABS)
  assert.equal(errors.length, 2)
  assert.equal(errors[0].line, 2)
  assert.ok(errors[0].path.endsWith('/Bad.vue'))
  assert.ok(errors[1].path.endsWith('/Conditional.vue'))
})

test('local spin animation recipes reuse k-spin without restricting unrelated motion or layout', () => {
  const fixture = fixtureRepo({
    'providers/fixture/portal/src/motion.css': '.spin { animation: local-spin 1s linear infinite; }\n.spinner { animation-name: local-spin; }\n.chart-pulse { animation: chart-pulse 2s ease; }\n.spinner { width: 12px; }\n',
    'providers/fixture/portal/src/Busy.vue': '<template><button class="k-btn"><i class="k-spin" />Loading</button></template>',
  })
  const errors = fixture.run().diagnostics.filter(d => d.rule === RULES.COMMON_WIDGET_SELECTOR)
  assert.deepEqual(errors.map(d => d.match), ['.spin', '.spinner'])
})

test('shared Tabs guard also covers host consumers through configured application roots', () => {
  const fixture = fixtureRepo({
    'portal/src/pages/Catalog.vue': '<template><nav class="k-tabs" aria-label="Catalog"><button class="k-tab">All</button></nav></template>',
  }, { providerRoots: ['portal'] })
  const errors = fixture.run().diagnostics.filter(d => d.rule === RULES.SHARED_TABS)
  assert.equal(errors.length, 1)
  assert.equal(errors[0].path, 'portal/src/pages/Catalog.vue')
})

test('catches non-shared class="spin" loaders and provider-prefixed alert/banner recipes', () => {
  const fixture = fixtureRepo({
    'providers/fixture/portal/src/View.vue': '<template><i class="spin" /><i class="k-spin" /></template>',
    'providers/fixture/portal/src/style.css': '.sheets-banner--warning { padding: 8px; background: var(--color-warning-subtle); }\n.documents-alert { border: 1px solid var(--color-danger); color: var(--color-danger); }\n.sheets-banner__row { display: flex; }\n',
  })
  const diagnostics = fixture.run().diagnostics
  const spinErrors = diagnostics.filter(d => d.rule === RULES.NON_SHARED_SPIN)
  const bannerErrors = diagnostics.filter(d => d.rule === RULES.PROVIDER_ALERT_BANNER)
  assert.equal(spinErrors.length, 1)
  assert.match(spinErrors[0].match, /class="spin"/)
  assert.deepEqual(bannerErrors.map(d => d.match), ['.sheets-banner--warning', '.documents-alert'])
})
