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

const railgridUI = await readFile(new URL('./railgrid-ui.css', import.meta.url), 'utf8')
const agentUI = await readFile(new URL('../agentkit/agent-ui.css', import.meta.url), 'utf8')
const appLayout = await readFile(new URL('../components/AppLayout.vue', import.meta.url), 'utf8')
const managementPage = await readFile(new URL('../pages/management/ManagementPage.vue', import.meta.url), 'utf8')
const accountMenu = await readFile(new URL('../components/AccountAccessMenu.vue', import.meta.url), 'utf8')

function ruleBlock(css, selector) {
  const escaped = selector
    .replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
    .replace(/\s+/g, '\\s+')
  const match = css.match(new RegExp(`${escaped}\\s*\\{([^}]*)\\}`))
  assert.ok(match, `Missing CSS rule for ${selector}`)
  return match[1]
}

test('agent-ui.css does not bypass var(--font-mono) with bare OS monospace', () => {
  assert.doesNotMatch(agentUI, /font-family:\s*ui-monospace\b/, 'agent-ui.css must not bypass var(--font-mono)')
})

test('core PortalKit UI chrome uses sans font instead of monospace', () => {
  const chromeSelectors = [
    '.k-badge',
    '.k-avatar',
    '.k-tab__count',
    '.k-resource-section-card__eyebrow',
    '.k-wizard-steps > li',
    '.k-table__range, .k-table__page-indicator',
  ]
  for (const selector of chromeSelectors) {
    const body = ruleBlock(railgridUI, selector)
    assert.doesNotMatch(body, /--font-mono/, `${selector} should not use --font-mono`)
  }
  assert.match(ruleBlock(railgridUI, '.k-badge'), /--font-sans/)
  assert.match(ruleBlock(railgridUI, '.k-badge.k-cell-mono'), /--font-mono/)
})

test('navigation chrome, emails, and org labels do not use font-mono', () => {
  assert.doesNotMatch(appLayout, /font-mono[^>]*>\s*\{\{\s*group\.label\s*\}\}/)
  assert.doesNotMatch(appLayout, /font-mono[^>]*>\s*\{\{\s*agentsOverlay\.agents\.length\s*\}\}/)
  assert.doesNotMatch(managementPage, /font-mono[^>]*>Platform</)
  assert.doesNotMatch(accountMenu, /font-mono[^>]*>\s*\{\{\s*email\s*\}\}/)
  assert.doesNotMatch(accountMenu, /font-mono[^>]*>\s*\{\{\s*orgLabel\s*\}\}/)
})
