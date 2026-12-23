// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import test from 'node:test'

const page = await readFile(new URL('../../pages/AddonCatalogPage.vue', import.meta.url), 'utf8')
const hero = await readFile(new URL('./AddonsFeaturedHero.vue', import.meta.url), 'utf8')
const detail = await readFile(new URL('./AddonDetailView.vue', import.meta.url), 'utf8')
const enabled = await readFile(new URL('./AddonsEnabledView.vue', import.meta.url), 'utf8')
const catalog = await readFile(new URL('../AddonCatalog.vue', import.meta.url), 'utf8')
const logo = await readFile(new URL('../AddonLogo.vue', import.meta.url), 'utf8')

test('v2 add-on views use canonical PortalKit and AddonLogo primitives with Violet Circuit tokens', () => {
  assert.match(page, /class="mx-auto w-full max-w-\[900px\] space-y-5"/)

  assert.match(hero, /import AddonLogo from '@\/components\/AddonLogo\.vue'/)
  assert.match(hero, /import StatusBadge from '@\/portalkit\/StatusBadge\.vue'/)
  assert.match(hero, /:aria-roledescription="hasMultiple \? 'carousel' : undefined"/)
  assert.match(hero, /:role="hasMultiple \? 'tabpanel' : undefined"/)
  assert.match(hero, /:aria-roledescription="hasMultiple \? 'slide' : undefined"/)
  assert.match(hero, /:aria-controls="slidePanelId"/)
  assert.match(hero, /useId/)
  assert.match(hero, /:focus-visible/)
  assert.match(hero, /Pause automatic rotation/)
  assert.match(hero, /Start automatic rotation/)
  assert.match(hero, /text-accent-ink/)
  assert.match(hero, /html\.light \.addons-carousel/)
  assert.doesNotMatch(hero, /:global\(html\.light\)/)
  assert.match(hero, /@media \(pointer: coarse\)/)
  assert.match(hero, /syncFocusState/)
  assert.match(hero, /@after-leave="syncFocusState"/)
  assert.match(hero, /min-height:\s*24px;\s*\n\s*min-width:\s*24px;/)
  assert.match(hero, /color-mix\(/)
  assert.match(hero, /var\(--addon-tint-/)
  assert.match(hero, /prefers-reduced-motion/)
  assert.match(hero, /data-track="bind_addon"/)
  assert.match(hero, /data-track-placement="spotlight"/)
  assert.doesNotMatch(hero, /contour-grid/)
  assert.doesNotMatch(hero, /addons-hero-tile/)
  assert.doesNotMatch(hero, /--addon-hero-wash-start/)
  assert.match(hero, /<AddonLogo[\s\S]*size="lg"[\s\S]*:tint="addonTint\(active\)"/)

  assert.match(detail, /import AddonLogo from '@\/components\/AddonLogo\.vue'/)
  assert.match(detail, /import ResourceBackLink from '@\/portalkit\/ResourceBackLink\.vue'/)
  assert.match(detail, /import StatusBadge from '@\/portalkit\/StatusBadge\.vue'/)
  assert.match(detail, /import Tabs, \{ type PortalTabItem \} from '@\/portalkit\/Tabs\.vue'/)
  assert.match(detail, /import InlineNotification from '@\/portalkit\/InlineNotification\.vue'/)
  assert.match(detail, /<AddonLogo[\s\S]*size="xs"[\s\S]*frameless[\s\S]*:tint="addonTint\(addon\)"/)

  assert.match(enabled, /import AddonLogo from '@\/components\/AddonLogo\.vue'/)
  assert.match(enabled, /import ActionMenu, \{ type ActionMenuItem \} from '@\/portalkit\/ActionMenu\.vue'/)
  assert.match(enabled, /import InlineNotification from '@\/portalkit\/InlineNotification\.vue'/)
  assert.match(enabled, /import StatusBadge from '@\/portalkit\/StatusBadge\.vue'/)
  assert.match(enabled, /<AddonLogo[\s\S]*size="md"[\s\S]*:tint="addonTint\(addon\)"/)
  assert.match(enabled, /<ActionMenu[\s\S]*orientation="vertical"[\s\S]*quiet/)

  assert.match(catalog, /import ActionMenu from '@\/portalkit\/ActionMenu\.vue'/)
  assert.match(catalog, /<ActionMenu[\s\S]*orientation="vertical"[\s\S]*quiet/)

  for (const source of [page, hero, detail, enabled, catalog, logo]) {
    assert.doesNotMatch(source, /#[0-9a-fA-F]{3,8}\b/)
    assert.doesNotMatch(source, /\brounded-full\b/)
    assert.doesNotMatch(source, /k-badge--muted font-mono/)
    assert.doesNotMatch(source, /role="button"/)
  }

  for (const source of [detail, enabled]) {
    assert.match(source, /rounded-lg[^"]*font-sans[^"]*tabular-nums/)
  }
  assert.match(catalog, /<Tabs[\s\S]*mode="tablist"/)
  assert.doesNotMatch(detail, /variant="secondary"/)
})

test('AddonDetailView renders Examples, synthesized Overview, Tools, and Dependencies tabs without duplicating MCP Tools accordion', () => {
  assert.match(detail, /addonExamples\(props\.addon\)/)
  assert.match(detail, /addonOverviewSummary\(props\.addon, props\.tools\.length\)/)
  assert.doesNotMatch(detail, /<span>MCP Tools<\/span>/)
  assert.match(detail, /Workspace Pages/)
  assert.match(detail, /API Export/)
  assert.match(detail, /activeTab === 'overview'/)
  assert.match(detail, /activeTab === 'tools'/)
  assert.match(detail, /activeTab === 'dependencies'/)
})

test('AddonsEnabledView fences workspace MCP token reads and exposes loading, error, retry, and empty states', () => {
  assert.match(enabled, /let tokensRequestID = 0/)
  assert.match(enabled, /if \(!props\.orgUUID \|\| !props\.workspaceUUID\) \{\s*tokensRequestID \+= 1/)
  assert.match(enabled, /function tenantIdentity\(\): string/)
  assert.match(enabled, /tokensURL\(props\.orgUUID, props\.workspaceUUID\)/)
  assert.match(enabled, /if \(requestID !== tokensRequestID \|\| identity !== tenantIdentity\(\)\) return/)
  assert.match(enabled, /\.enabled-search-input::-webkit-search-cancel-button[\s\S]*appearance:\s*none/)
  assert.match(enabled, /<InlineNotification[\s\S]*title="Could not load MCP tokens"[\s\S]*@action="loadTokens"/)
  assert.match(enabled, /Discovering workspace MCP tools/)
  assert.match(enabled, /No MCP tools exposed by enabled add-ons yet\./)
})
