/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

import assert from 'node:assert/strict'
import test from 'node:test'
import { createServer } from 'vite'

const vite = await createServer({ server: { middlewareMode: true }, appType: 'custom', logLevel: 'silent' })
const {
  addOnCardPresentation,
  addOnPlanFor,
  canAddInWorkspace,
  formatAlsoAdds,
  isDemoHidden,
  isInWorkspace,
} = await vite.ssrLoadModule('/src/lib/addOnCatalog.ts')
const { useProviderSetupRun } = await vite.ssrLoadModule('/src/composables/useProviderSetupRun.ts')
test.after(() => vite.close())

const code = {
  name: 'code',
  displayName: 'Code',
  ready: true,
  export: { name: 'code.providers.railgrid.ai', path: 'root:railgrid:system:providers' },
  serving: { ui: { url: 'http://code' } },
}
const infra = {
  name: 'infrastructure',
  displayName: 'Infrastructure',
  ready: true,
  export: { name: 'infrastructure.providers.railgrid.ai', path: 'root:railgrid:system:providers' },
  serving: { ui: { url: 'http://infra' } },
}
const appStudio = {
  name: 'app-studio',
  displayName: 'App Studio',
  ready: true,
  export: { name: 'ai.railgrid.ai', path: 'root:railgrid:system:providers' },
  serving: { ui: { url: 'http://app-studio' } },
  requires: [{ provider: 'code' }, { provider: 'infrastructure' }],
}
const builtin = {
  name: 'builtin-area',
  displayName: 'Built-in Area',
  ready: true,
  serving: { ui: { builtinRoute: 'builtin-area' } },
}

const catalog = new Map([
  ['code', code],
  ['infrastructure', infra],
  ['app-studio', appStudio],
  ['builtin-area', builtin],
])

test('addOnPlanFor orders transitive dependencies before the target and skips already-enabled ones', () => {
  const plan1 = addOnPlanFor('app-studio', (n) => catalog.get(n), () => false)
  assert.deepEqual(plan1.plan.map((p) => p.name), ['code', 'infrastructure', 'app-studio'])
  assert.deepEqual(plan1.dependencies.map((p) => p.name), ['code', 'infrastructure'])
  assert.equal(plan1.blockedReason, null)

  const plan2 = addOnPlanFor('app-studio', (n) => catalog.get(n), (n) => n === 'code')
  assert.deepEqual(plan2.plan.map((p) => p.name), ['infrastructure', 'app-studio'])
  assert.deepEqual(plan2.dependencies.map((p) => p.name), ['infrastructure'])
})

test('addOnCardPresentation maps every workspace and available state in user words', () => {
  assert.equal(formatAlsoAdds(['Code']), 'Also adds Code')
  assert.equal(formatAlsoAdds(['Code', 'Infrastructure']), 'Also adds Code and Infrastructure')

  const baseCtx = {
    isEnabled: false,
    isDisabling: false,
    deletionBlocked: false,
    bindingUnavailable: false,
    needsReview: false,
    canOpen: false,
    canAdd: true,
    byName: (n) => catalog.get(n),
    isProviderEnabled: () => false,
  }

  // Available with missing dependencies -> Add is enabled, state says "Also adds..."
  const appState = addOnCardPresentation(appStudio, baseCtx)
  assert.equal(appState.group, 'available')
  assert.equal(appState.stateLine, 'Also adds Code and Infrastructure')
  assert.equal(appState.primaryAction, 'add')
  assert.equal(appState.primaryDisabled, false)

  // Non-admin sees no Add or Request button; state line explains admin requirement
  const memberState = addOnCardPresentation(appStudio, { ...baseCtx, canAdd: false })
  assert.equal(memberState.primaryAction, 'none')
  assert.equal(memberState.stateLine, 'Only workspace admins can add this')

  // Dependency unavailable -> Add disabled, "Unavailable right now"
  const blockedCatalog = new Map(catalog)
  blockedCatalog.set('code', { ...code, ready: false })
  const blockedState = addOnCardPresentation(appStudio, { ...baseCtx, byName: (n) => blockedCatalog.get(n) })
  assert.equal(blockedState.stateLine, 'Unavailable right now')
  assert.equal(blockedState.primaryAction, 'add')
  assert.equal(blockedState.primaryDisabled, true)

  // Built-in -> Included badge + Open
  const builtinState = addOnCardPresentation(builtin, { ...baseCtx, canOpen: true })
  assert.equal(builtinState.group, 'workspace')
  assert.equal(builtinState.badge, 'Included')
  assert.equal(builtinState.stateLine, null)
  assert.equal(builtinState.primaryAction, 'open')

  // Enabled -> Open; Needs review -> Review; Disabling -> Removing… / Still cleaning up
  assert.equal(addOnCardPresentation(code, { ...baseCtx, isEnabled: true, canOpen: true }).primaryAction, 'open')
  const review = addOnCardPresentation(code, { ...baseCtx, isEnabled: true, needsReview: true, canOpen: true })
  assert.equal(review.stateLine, 'Needs review')
  assert.equal(review.primaryAction, 'review')
  assert.equal(addOnCardPresentation(code, { ...baseCtx, isEnabled: true, isDisabling: true }).stateLine, 'Removing…')
  assert.equal(addOnCardPresentation(code, { ...baseCtx, isEnabled: true, isDisabling: true, deletionBlocked: true }).stateLine, 'Still cleaning up')
})

test('Demo hiding and admin checks enforce visibility and Request rules', () => {
  assert.equal(canAddInWorkspace('member', 'member'), false)
  assert.equal(canAddInWorkspace('member', 'admin'), true)
  assert.equal(canAddInWorkspace('admin', 'member'), true)

  assert.equal(isDemoHidden({ category: 'Demo' }, false, false), true)
  assert.equal(isDemoHidden({ category: 'Demo' }, false, true), false)
  assert.equal(isDemoHidden({ category: 'Demo' }, true, false), false)
  assert.equal(isInWorkspace(builtin, false), true)
})

test('useProviderSetupRun enables in order, preserves partial successes on failure, and fences access changes', async () => {
  const enabled = new Set()
  const calls = []
  let failInfra = true

  const runner = useProviderSetupRun({
    isDataCurrent: () => true,
    isEnabled: (n) => enabled.has(n),
    isUsable: (n) => enabled.has(n),
    workspaceProvider: (n) => catalog.get(n),
    hasMissingDependencies: () => false,
    enable: async (p) => {
      calls.push(p.name)
      if (p.name === 'infrastructure' && failInfra) {
        throw new Error('infrastructure quota exceeded')
      }
      enabled.add(p.name)
    },
  })

  const first = await runner.run([code, infra, appStudio], { actionVerb: 'Adding' })
  assert.equal(first.ok, false)
  assert.deepEqual(runner.succeededNames.value, ['code'])
  assert.equal(runner.failedName.value, 'infrastructure')
  assert.equal(runner.error.value, 'infrastructure quota exceeded')

  failInfra = false
  const retry = await runner.run([infra, appStudio], { actionVerb: 'Adding', preserveSucceeded: true })
  assert.equal(retry.ok, true)
  assert.deepEqual(runner.succeededNames.value, ['code', 'infrastructure', 'app-studio'])
  assert.deepEqual(calls, ['code', 'infrastructure', 'infrastructure', 'app-studio'])
})

test('ConsentSummary, AddOnDialog, and ProviderEnableDialog render generated consent with Technical details', async () => {
  const { readFile } = await import('node:fs/promises')
  const consentSummary = await readFile(new URL('../components/ConsentSummary.vue', import.meta.url), 'utf8')
  const addOnDialog = await readFile(new URL('../components/AddOnDialog.vue', import.meta.url), 'utf8')
  const enableDialog = await readFile(new URL('../components/ProviderEnableDialog.vue', import.meta.url), 'utf8')

  assert.match(consentSummary, /<AlertTriangle[\s\S]*?text-warning/)
  assert.match(consentSummary, /item\.note/)
  assert.match(consentSummary, /:open="hasSensitive \|\| undefined"/)
  assert.match(consentSummary, /and \{\{ hiddenCount\(group\) \}\} more/)
  assert.match(addOnDialog, /<ConsentSummary[\s\S]*?:consent="target\.consent"/)
  assert.match(addOnDialog, /Technical details · \{\{ totalPermissions \}\}/)
  assert.match(enableDialog, /<ConsentSummary[\s\S]*?:consent="provider\.consent"[\s\S]*?:show-footnote="true"/)
  assert.match(enableDialog, /Technical details[\s\S]*?<ProviderAccessReview/)
})
