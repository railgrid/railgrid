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
import test from 'node:test'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { createServer } from 'vite'

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-addons-catalog-v2'),
  configFile: false,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  optimizeDeps: { noDiscovery: true },
  root: new URL('../../', import.meta.url).pathname,
  server: { middlewareMode: true, hmr: false },
})
const {
  categoryForAddon,
  groupAddonsByCategory,
  selectFeaturedAddons,
  addonExamples,
  addonTint,
  addonOverviewSummary,
  buildAddonMenuItems,
} = await vite.ssrLoadModule('/src/lib/addonsCatalog.ts')
test.after(() => vite.close())

function makeAddon(overrides) {
  return {
    name: 'custom',
    displayName: 'Custom',
    description: '',
    logo: '',
    docsURL: '',
    exportName: '',
    bound: false,
    hasUI: true,
    requires: [],
    api: { group: '', version: '' },
    resourceRoutes: [],
    pages: [],
    ...overrides,
  }
}

test('categoryForAddon and groupAddonsByCategory organize known and custom add-ons', () => {
  const addons = [
    makeAddon({ name: 'zeta', displayName: 'Zeta Custom' }),
    makeAddon({ name: 'code', displayName: 'Code' }),
    makeAddon({ name: 'agents', displayName: 'Agents' }),
    makeAddon({ name: 'ai', displayName: 'AI' }),
    makeAddon({ name: 'edges', displayName: 'Edges' }),
    makeAddon({ name: 'worksuite', displayName: 'Worksuite' }),
  ]

  assert.equal(categoryForAddon(addons[0]).id, 'other')
  assert.equal(categoryForAddon(addons[2]).id, 'ai')

  const shelves = groupAddonsByCategory(addons)
  assert.deepEqual(
    shelves.map((s) => s.id),
    ['ai', 'edges-infra', 'developer', 'data-workspace', 'other'],
  )
  assert.deepEqual(
    shelves[0].items.map((i) => i.name),
    ['agents', 'ai'],
  )
})

test('selectFeaturedAddons prioritizes canonical order and falls back to bound/UI add-ons', () => {
  const addons = [
    makeAddon({ name: 'zeta', displayName: 'Zeta', bound: false, hasUI: false }),
    makeAddon({ name: 'alpha', displayName: 'Alpha', bound: true, hasUI: true }),
    makeAddon({ name: 'code', displayName: 'Code' }),
    makeAddon({ name: 'agents', displayName: 'Agents' }),
    makeAddon({ name: 'edges', displayName: 'Edges' }),
  ]
  const featured = selectFeaturedAddons(addons, 4)
  assert.deepEqual(featured.map((a) => a.name), ['agents', 'edges', 'code', 'alpha'])
  assert.deepEqual(selectFeaturedAddons([], 6), [])
})

test('addonExamples returns curated examples and derives fallback examples for custom add-ons', () => {
  assert.equal(addonExamples(makeAddon({ name: 'agents', displayName: 'Agents' })).length, 3)

  const custom = makeAddon({
    name: 'acme-ops',
    displayName: 'ACME Ops',
    description: 'Automate incident workflows.',
    pages: [{ displayName: 'Incidents', path: 'incidents' }],
    resourceRoutes: [{ resource: 'alerts', pathTemplate: 'alerts/{name}' }],
  })
  const derived = addonExamples(custom)
  assert.equal(derived.length, 3)
  assert.match(derived[0], /Open Incidents directly from the ACME Ops/)
  assert.match(derived[1], /Inspect alerts objects directly/)
  assert.equal(derived[2], 'Automate incident workflows.')

  const minimal = makeAddon({ name: 'bare', displayName: 'Bare' })
  assert.deepEqual(addonExamples(minimal), ['Enable Bare to bind its APIs and tools in this workspace'])
})

test('addonTint maps known add-ons and category fallbacks to theme-safe tints', () => {
  assert.equal(addonTint(makeAddon({ name: 'agents' })), 'violet')
  assert.equal(addonTint(makeAddon({ name: 'edges' })), 'sky')
  assert.equal(addonTint(makeAddon({ name: 'code' })), 'emerald')
  assert.equal(addonTint(makeAddon({ name: 'data-warehouse' })), 'amber')
  assert.equal(addonTint(makeAddon({ name: 'semantic-ai' })), 'rose')
  assert.equal(addonTint(makeAddon({ name: 'unknown-org-addon' })), 'violet')
})

test('addonOverviewSummary synthesizes capability copy without repeating description verbatim', () => {
  const unbound = makeAddon({
    name: 'agents',
    displayName: 'Agents',
    description: 'Long-running workspace agents.',
    bound: false,
    hasUI: true,
    exportName: 'agents.railgrid.ai',
    requires: ['edges', 'ai'],
    pages: [
      { displayName: 'Agents', path: 'agents' },
      { displayName: 'Activity', path: 'activity' },
    ],
  })
  const unboundText = addonOverviewSummary(unbound, 0)
  assert.match(unboundText, /Enabling Agents adds 2 workspace pages \(Agents, Activity\)/)
  assert.match(unboundText, /agents\.railgrid\.ai API export/)
  assert.match(unboundText, /discoverable on the workspace endpoint once enabled/)
  assert.match(unboundText, /Requires edges, ai to be enabled first\./)
  assert.ok(!unboundText.includes('Long-running workspace agents.'))

  const bound = makeAddon({
    name: 'code',
    displayName: 'Code',
    bound: true,
    hasUI: false,
    exportName: 'code.railgrid.ai',
  })
  const boundText = addonOverviewSummary(bound, 4)
  assert.match(boundText, /exposes 4 live MCP tools on the workspace endpoint/)

  const twoClauseBound = makeAddon({
    name: 'agents',
    displayName: 'Agents',
    bound: true,
    hasUI: true,
    exportName: 'agents.railgrid.ai',
    pages: [
      { displayName: 'Agents', path: 'agents' },
      { displayName: 'Activity', path: 'activity' },
    ],
  })
  assert.equal(
    addonOverviewSummary(twoClauseBound, 0),
    'Enabling Agents adds 2 workspace pages (Agents, Activity) and binds the agents.railgrid.ai API export.',
  )
})

test('buildAddonMenuItems covers UI/docs options, admin disable gating, busy, and blocked reasons', () => {
  const full = makeAddon({
    name: 'agents',
    displayName: 'Agents',
    hasUI: true,
    docsURL: 'https://docs.railgrid.ai/agents',
  })
  assert.deepEqual(
    buildAddonMenuItems(full, { canBind: true, busy: '' }),
    [
      { id: 'open', label: 'Open Agents' },
      { id: 'details', label: 'Details' },
      { id: 'docs', label: 'Documentation' },
      {
        id: 'disable',
        label: 'Disable',
        tone: 'danger',
        separatorBefore: true,
        disabled: false,
        busy: false,
        description: undefined,
      },
    ],
  )

  const bare = makeAddon({ name: 'ai', displayName: 'AI', hasUI: false, docsURL: '' })
  assert.deepEqual(
    buildAddonMenuItems(bare, { canBind: false, busy: '' }),
    [{ id: 'details', label: 'Details' }],
  )

  assert.deepEqual(
    buildAddonMenuItems(bare, { canBind: true, busy: 'ai', unbindBlockedReason: 'Unbind Agents first' }),
    [
      { id: 'details', label: 'Details' },
      {
        id: 'disable',
        label: 'Disabling…',
        tone: 'danger',
        separatorBefore: true,
        disabled: true,
        busy: true,
        description: 'Unbind Agents first',
      },
    ],
  )

  assert.deepEqual(
    buildAddonMenuItems(bare, { canBind: true, busy: '', unbindBlockedReason: 'Unbind Agents first' }),
    [
      { id: 'details', label: 'Details' },
      {
        id: 'disable',
        label: 'Disable',
        tone: 'danger',
        separatorBefore: true,
        disabled: true,
        busy: false,
        description: 'Unbind Agents first',
      },
    ],
  )
})
