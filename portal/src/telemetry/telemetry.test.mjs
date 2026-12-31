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
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)
const source = await readFile(path.join(here, 'telemetry.ts'), 'utf8')
const { outputText } = ts.transpileModule(source, { compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS } })
const mod = { exports: {} }
new Function('module', 'exports', outputText)(mod, mod.exports)
const { routePattern, pageEvent, repeatsPage, allowedBeforeSignIn, addonOfTag, addonEvent, trackProps, externalOrigin, createTracker, chunkEvents, MAX_BATCH, MAX_PUBLIC_BATCH } = mod.exports

const UUID = '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})'
const WORKSPACE = `/:orgID${UUID}/:workspaceID${UUID}`

test('a page is reported by its route pattern, never by the IDs in the address bar', () => {
  const route = {
    name: 'settings-workspaces',
    params: { orgID: '0b9c6a1e-1111-4222-8333-444455556666', workspaceID: '7d1f0c2a-aaaa-4bbb-8ccc-ddddeeeeffff' },
    matched: [{ path: `${WORKSPACE}/settings/workspaces` }],
  }
  assert.deepEqual(pageEvent(route), { type: 'page', name: 'settings-workspaces', route: '/:orgID/:workspaceID/settings/workspaces' })
  assert.doesNotMatch(JSON.stringify(pageEvent(route)), /0b9c6a1e|7d1f0c2a/)
})

test('a core add-on page names the add-on and drops the subPath inside it', () => {
  const route = {
    name: 'addon',
    params: { addon: 'data-warehouse', subPath: ['tables', 'secret-table'] },
    matched: [{ path: `${WORKSPACE}/addons/:addon([a-z0-9-]+)/:subPath(.*)*` }],
  }
  assert.equal(routePattern(route, () => 'core'), '/:orgID/:workspaceID/addons/data-warehouse')
  assert.doesNotMatch(routePattern(route, () => 'core'), /secret-table/)
})

test("an organization's own add-on is not named, and neither is one the catalog does not know", () => {
  const route = { name: 'addon', params: { addon: 'addon-internal-billing' }, matched: [{ path: `${WORKSPACE}/addons/:addon([a-z0-9-]+)/:subPath(.*)*` }] }
  assert.equal(routePattern(route, () => 'org'), '/:orgID/:workspaceID/addons/org-addon')
  assert.equal(routePattern(route), '/:orgID/:workspaceID/addons/:addon')
})

test('an add-on name that is not a plain name stays a placeholder', () => {
  const route = { name: 'addon', params: { addon: 'Not A Name?x=1' }, matched: [{ path: `${WORKSPACE}/addons/:addon([a-z0-9-]+)/:subPath(.*)*` }] }
  assert.equal(routePattern(route, () => 'core'), '/:orgID/:workspaceID/addons/:addon')
})

test('moving around inside an add-on is one page view, moving between add-ons is not', () => {
  const edges = { type: 'page', name: 'addon', route: '/:orgID/:workspaceID/addons/edges' }
  const agents = { type: 'page', name: 'addon', route: '/:orgID/:workspaceID/addons/agents' }
  const mcp = { type: 'page', name: 'mcp', route: '/:orgID/:workspaceID/mcp' }
  assert.equal(repeatsPage(undefined, edges), false)
  assert.equal(repeatsPage(edges, { ...edges }), true)
  assert.equal(repeatsPage(edges, agents), false)
  assert.equal(repeatsPage(mcp, { ...mcp }), false)
})

test('the catch-all and unnamed routes still produce a valid event', () => {
  assert.deepEqual(pageEvent({ name: 'not-found', matched: [{ path: '/:pathMatch(.*)*' }] }), { type: 'page', name: 'not-found', route: '/:pathMatch' })
  assert.deepEqual(pageEvent({ name: Symbol('x'), matched: [] }), { type: 'page', name: 'unnamed', route: '/' })
})

test('pageEvent honors meta.telemetryName and falls back to route.name', () => {
  assert.deepEqual(
    pageEvent({
      name: 'settings-workspace-mcp',
      meta: { telemetryName: 'mcp' },
      matched: [{ path: `${WORKSPACE}/settings/workspaces/mcp` }],
    }),
    { type: 'page', name: 'mcp', route: '/:orgID/:workspaceID/settings/workspaces/mcp' },
  )
  assert.deepEqual(
    pageEvent({
      name: 'settings-workspace-mcp',
      meta: { telemetryName: '' },
      matched: [{ path: `${WORKSPACE}/settings/workspaces/mcp` }],
    }),
    { type: 'page', name: 'settings-workspace-mcp', route: '/:orgID/:workspaceID/settings/workspaces/mcp' },
  )
  assert.deepEqual(
    pageEvent({
      name: 'settings-workspace-mcp',
      meta: { telemetryName: 123 },
      matched: [{ path: `${WORKSPACE}/settings/workspaces/mcp` }],
    }),
    { type: 'page', name: 'settings-workspace-mcp', route: '/:orgID/:workspaceID/settings/workspaces/mcp' },
  )
})

test('before sign-in only the sign-in page reports, and only as itself', () => {
  assert.equal(allowedBeforeSignIn({ type: 'page', name: 'login', route: '/login' }), true)
  assert.equal(allowedBeforeSignIn({ type: 'page', name: 'auth-callback', route: '/auth/callback' }), true)
  assert.equal(allowedBeforeSignIn({ type: 'event', name: 'sign_in', route: '/login' }), true)
  assert.equal(allowedBeforeSignIn({ type: 'page', name: 'dashboard', route: '/:orgID/:workspaceID' }), false)
  assert.equal(allowedBeforeSignIn({ type: 'page', name: 'login', route: '/:orgID/:workspaceID' }), false)
  assert.equal(allowedBeforeSignIn({ type: 'event', name: 'create_workspace', route: '/login' }), false)
})

test("a core add-on's events carry its name; an organization's own add-on reports nothing", () => {
  assert.equal(addonOfTag('RAILGRID-ADDON-DATA-WAREHOUSE'), 'data-warehouse')
  assert.equal(addonOfTag('RAILGRID-ADDON-ADDON-1234-ABCDEF123456'), 'addon-1234-abcdef123456')
  assert.equal(addonOfTag('DIV'), '')
  assert.equal(addonOfTag('railgrid-addon-'), '')
  assert.deepEqual(addonEvent('edges', 'core', { placement: 'header' }), { placement: 'header', addon: 'edges' })
  // The addon label is the host's, not the bundle's.
  assert.deepEqual(addonEvent('edges', 'core', { addon: 'spoofed' }), { addon: 'edges' })
  assert.equal(addonEvent('addon-1234', 'org', { customer: 'Initech' }), null)
  assert.equal(addonEvent('not-in-catalog', 'unknown'), null)
})

test('data-track-* attributes become event properties', () => {
  assert.deepEqual(trackProps({ track: 'bind_addon', trackPlacement: 'catalog', trackMethod: 'oidc', other: 'x', trackEmpty: '', tracked: '1', tracker: 'yes' }),
    { placement: 'catalog', method: 'oidc' })
})

test('only another site counts as a referrer, and only its origin is kept', () => {
  const own = 'https://console.example.com'
  assert.equal(externalOrigin('https://railgrid.ai/pricing/?utm_source=x', own), 'https://railgrid.ai')
  assert.equal(externalOrigin('https://console.example.com/ui/0b9c6a1e/settings', own), '')
  assert.equal(externalOrigin('', own), '')
  assert.equal(externalOrigin('not a url', own), '')
})

test('nothing is recorded or sent while telemetry is off', () => {
  const sent = []
  const scheduled = []
  const tracker = createTracker({ enabled: () => false, send: batch => sent.push(batch), schedule: flush => scheduled.push(flush) })
  tracker.record({ type: 'page', name: 'dashboard', route: '/' })
  tracker.flush()
  assert.deepEqual(sent, [])
  assert.deepEqual(scheduled, [])
})

test('a burst leaves as one request, split at the relay limit', () => {
  const sent = []
  const scheduled = []
  const tracker = createTracker({ enabled: () => true, send: batch => sent.push(batch), schedule: flush => scheduled.push(flush) })
  for (let i = 0; i < MAX_BATCH + 3; i++) tracker.record({ type: 'event', name: `e${i}`, route: '/' })
  assert.equal(scheduled.length, 1)
  scheduled[0]()
  assert.deepEqual(sent.map(batch => batch.length), [MAX_BATCH, 3])
  tracker.record({ type: 'event', name: 'later', route: '/' })
  assert.equal(scheduled.length, 2)
})

test('a failing or unreachable relay never throws into the app and never grows a backlog', () => {
  const scheduled = []
  const tracker = createTracker({ enabled: () => true, send: () => { throw new Error('offline') }, schedule: flush => scheduled.push(flush) })
  tracker.record({ type: 'page', name: 'dashboard', route: '/' })
  assert.doesNotThrow(() => scheduled[0]())

  let delivered = 0
  const stuck = createTracker({ enabled: () => true, send: batch => { delivered += batch.length }, schedule: () => {} })
  for (let i = 0; i < MAX_BATCH * 10; i++) stuck.record({ type: 'event', name: 'e', route: '/' })
  stuck.flush()
  assert.equal(delivered, MAX_BATCH * 5)
})

test('chunkEvents splits public batches at MAX_PUBLIC_BATCH', () => {
  assert.equal(MAX_PUBLIC_BATCH, 4)
  assert.deepEqual(chunkEvents([], MAX_PUBLIC_BATCH), [])
  const make = n => Array.from({ length: n }, (_, i) => ({ type: 'event', name: `e${i}`, route: '/login' }))
  assert.deepEqual(chunkEvents(make(4), MAX_PUBLIC_BATCH).map(c => c.length), [4])
  assert.deepEqual(chunkEvents(make(5), MAX_PUBLIC_BATCH).map(c => c.length), [4, 1])
  assert.deepEqual(chunkEvents(make(9), MAX_PUBLIC_BATCH).map(c => c.length), [4, 4, 1])
})
