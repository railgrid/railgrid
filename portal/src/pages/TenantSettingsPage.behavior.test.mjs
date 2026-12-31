import assert from 'node:assert/strict'
import fs from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'

const source = fs.readFileSync(new URL('./TenantSettingsPage.vue', import.meta.url), 'utf8')
const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)[1]
const parsed = ts.createSourceFile('TenantSettingsPage.ts', script, ts.ScriptTarget.Latest, true)

function loadFunction(name, context) {
  const declaration = parsed.statements.find((node) => ts.isFunctionDeclaration(node) && node.name?.text === name)
  assert.ok(declaration, `${name} exists in the production component`)
  const code = ts.transpileModule(declaration.getText(parsed), {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.None },
  }).outputText
  return runInNewContext(`${code}\n${name}`, context)
}

function deferred() {
  let resolve
  const promise = new Promise((done) => { resolve = done })
  return { promise, resolve }
}

function workspaceFixture() {
  const confirmation = deferred()
  const deletion = deferred()
  const deletionStarted = deferred()
  const calls = { confirm: [], delete: [], push: [], toast: [] }
  const target = { org: 'org-a', ws: 'workspace-a' }
  const context = {
    selectedTarget: () => target,
    isCurrentTarget: (candidate) => candidate.org === context.tenant.orgUUID && candidate.ws === context.tenant.workspaceUUID,
    canManageWs: { value: true },
    selWs: { value: { displayName: 'Production' } },
    wsBusy: { value: false },
    route: { fullPath: '/org-a/workspace-a/settings/workspaces' },
    pageDisposed: false,
    confirmDialog: (options) => { calls.confirm.push(options); return confirmation.promise },
    tenant: {
      orgUUID: 'org-a',
      workspaceUUID: 'workspace-a',
      deleteWorkspace: (...args) => { calls.delete.push(args); deletionStarted.resolve(); return deletion.promise },
    },
    router: { push: async (path) => { calls.push.push(path) } },
    toast: (...args) => calls.toast.push(args),
  }
  return { context, calls, confirmation, deletion, deletionStarted, remove: loadFunction('onDeleteWorkspace', context) }
}

test('deleting the current workspace is confirmed as permanent and lands on the workspace chooser', async () => {
  const fixture = workspaceFixture()
  const pending = fixture.remove()
  assert.match(fixture.calls.confirm[0].message, /deleted permanently\. This cannot be undone\./)
  assert.equal(fixture.calls.confirm[0].danger, true)
  fixture.confirmation.resolve(true)
  await fixture.deletionStarted.promise
  assert.deepEqual(fixture.calls.delete, [['org-a', 'workspace-a']])
  assert.equal(fixture.context.wsBusy.value, true)
  fixture.deletion.resolve(true)
  await pending
  assert.deepEqual(fixture.calls.push, ['/org-a/workspaces'])
  assert.equal(fixture.context.wsBusy.value, false)
  assert.deepEqual(fixture.calls.toast, [['ok', 'Workspace deleted.']])
})

for (const [name, change] of [
  ['route changed', (context) => { context.route.fullPath = '/org-a/workspace-a/' }],
  ['workspace changed', (context) => { context.tenant.workspaceUUID = 'workspace-b' }],
  ['admin access lost', (context) => { context.canManageWs.value = false }],
]) {
  test(`workspace confirmation does not delete after ${name}`, async () => {
    const fixture = workspaceFixture()
    const pending = fixture.remove()
    change(fixture.context)
    fixture.confirmation.resolve(true)
    await pending
    assert.deepEqual(fixture.calls.delete, [])
    assert.deepEqual(fixture.calls.push, [])
  })
}

for (const [name, change, toasts] of [
  ['workspace change', (context) => { context.tenant.workspaceUUID = 'workspace-b' }, [['ok', 'Workspace deleted.']]],
  ['organization change', (context) => { context.tenant.orgUUID = 'org-b' }, []],
  ['page unmount', (context) => { context.pageDisposed = true }, [['ok', 'Workspace deleted.']]],
]) {
  test(`late workspace delete success does not redirect after a newer ${name}`, async () => {
    const fixture = workspaceFixture()
    const pending = fixture.remove()
    fixture.confirmation.resolve(true)
    await fixture.deletionStarted.promise
    change(fixture.context)
    fixture.deletion.resolve(true)
    await pending
    assert.equal(fixture.calls.delete.length, 1)
    assert.deepEqual(fixture.calls.push, [])
    assert.deepEqual(fixture.calls.toast, toasts)
    assert.equal(fixture.context.wsBusy.value, false)
  })
}

test('workspace delete still leaves the deleted workspace after moving to another of its pages', async () => {
  const fixture = workspaceFixture()
  const pending = fixture.remove()
  fixture.confirmation.resolve(true)
  await fixture.deletionStarted.promise
  fixture.context.route.fullPath = '/org-a/workspace-a/'
  fixture.deletion.resolve(true)
  await pending
  assert.deepEqual(fixture.calls.push, ['/org-a/workspaces'])
})

test('failed workspace deletion leaves settings available to retry', async () => {
  const fixture = workspaceFixture()
  fixture.confirmation.resolve(true)
  fixture.deletion.resolve(false)
  await fixture.remove()
  assert.deepEqual(fixture.calls.push, [])
  assert.deepEqual(fixture.calls.toast, [])
  assert.equal(fixture.context.wsBusy.value, false)
})

function organizationFixture({ personal = false, bulkBusy = false } = {}) {
  const confirmation = deferred()
  const calls = []
  const confirmations = []
  const toasts = []
  const pushes = []
  const context = {
    activeOrg: { value: { uuid: 'org-a', displayName: 'Team A', personal } },
    organizationTargetUUID: { value: 'org-a' },
    canManageOrg: { value: true },
    route: { fullPath: '/org-a/workspace-a/settings/organizations' },
    pageDisposed: false,
    confirmDialog: (options) => { confirmations.push(options); return confirmation.promise },
    tenant: { orgUUID: 'org-a', deleteOrg: async (target) => { calls.push(target); return true } },
    router: { push: async (to) => { pushes.push(to) } },
    orgBusy: { value: false },
    orgMemberBulkLocked: { value: bulkBusy },
    toast: (...args) => toasts.push(args),
  }
  return { context, calls, confirmations, toasts, pushes, confirmation, remove: loadFunction('onDeleteOrg', context) }
}

for (const [name, change] of [
  ['organization target changed', (context) => { context.organizationTargetUUID.value = 'org-b' }],
  ['route changed', (context) => { context.route.fullPath = '/org-a/workspace-a/settings/workspaces' }],
  ['admin access lost', (context) => { context.canManageOrg.value = false }],
]) {
  test(`organization confirmation does not delete after ${name}`, async () => {
    const fixture = organizationFixture()
    const pending = fixture.remove()
    change(fixture.context)
    fixture.confirmation.resolve(true)
    await pending
    assert.deepEqual(fixture.calls, [])
    assert.deepEqual(fixture.pushes, [])
  })
}

test('confirmed organization deletion is permanent and lands on the organization chooser', async () => {
  const fixture = organizationFixture()
  fixture.confirmation.resolve(true)
  await fixture.remove()
  assert.match(fixture.confirmations[0].message, /deleted permanently\. This cannot be undone\./)
  assert.equal(fixture.confirmations[0].danger, true)
  assert.deepEqual(fixture.calls, ['org-a'])
  assert.deepEqual(fixture.toasts, [['ok', 'Organization deleted.']])
  assert.deepEqual(fixture.pushes.map((to) => to.name), ['organizations'])
  assert.equal(fixture.context.orgBusy.value, false)
})

test('late organization delete success does not redirect a newer organization', async () => {
  const fixture = organizationFixture()
  fixture.context.tenant.deleteOrg = async () => { fixture.context.tenant.orgUUID = 'org-b'; return true }
  fixture.confirmation.resolve(true)
  await fixture.remove()
  assert.deepEqual(fixture.pushes, [])
})

test('failed organization deletion stays on settings', async () => {
  const fixture = organizationFixture()
  fixture.context.tenant.deleteOrg = async () => false
  fixture.confirmation.resolve(true)
  await fixture.remove()
  assert.deepEqual(fixture.toasts, [])
  assert.deepEqual(fixture.pushes, [])
  assert.equal(fixture.context.orgBusy.value, false)
})

test('organization deletion cannot overlap a bulk member removal', async () => {
  const fixture = organizationFixture({ bulkBusy: true })
  await fixture.remove()
  assert.deepEqual(fixture.calls, [])
  assert.deepEqual(fixture.confirmations, [])
  assert.equal(fixture.context.orgBusy.value, false)
})

test('personal organizations stay protected from deletion', async () => {
  const fixture = organizationFixture({ personal: true })
  await fixture.remove()
  assert.deepEqual(fixture.calls, [])
  assert.deepEqual(fixture.confirmations, [])
  assert.deepEqual(fixture.toasts, [['error', 'Personal organizations cannot be deleted.']])
})

function workspaceBulkDeleteFixture() {
  const confirmations = []
  const deletePlans = []
  const calls = { deletes: [], reloads: [] }
  const organization = { uuid: 'org-a', displayName: 'Team A' }
  const rows = [
    { uuid: 'workspace-a', orgUUID: 'org-a', displayName: 'Production', role: 'admin' },
    { uuid: 'workspace-b', orgUUID: 'org-a', displayName: 'Staging', role: 'admin' },
  ]
  const context = {
    selectedWorkspaceKeys: { value: ['workspace-a', 'workspace-b'] },
    workspaceDeleteBatchBusy: { value: false },
    workspaceDeleteProgress: { value: null },
    workspaceDeleteSummary: { value: null },
    workspaceDeleteAnnouncement: { value: '' },
    workspaceDeleteAnnouncementTimer: undefined,
    setTimeout, clearTimeout,
    workspaceDeleteScopeGeneration: 1,
    workspaceSelectionRevision: 0,
    workspaceDeleteRunSequence: 0,
    activeWorkspaceDeleteRun: 0,
    workspaceInventoryVerified: { value: true },
    workspaceListLoading: { value: false },
    deletingWorkspaceUUID: { value: null },
    activeSection: { value: 'org-workspaces' },
    organizationTargetUUID: { value: 'org-a' },
    activeOrg: { value: organization },
    workspaces: { value: rows },
    pageDisposed: false,
    route: { fullPath: '/org-a/settings/organizations' },
    tenant: {
      orgUUID: 'org-a',
      workspaceMode: 'organization',
      workspaceUUID: null,
      deleteWorkspaces: async (orgUUID, ids, options) => {
        calls.deletes.push({ orgUUID, ids: [...ids] })
        const outcomes = deletePlans.shift() ?? []
        outcomes.forEach((outcome, index) => options.onProgress(outcome, index + 1, ids.length))
        return outcomes
      },
    },
    confirmDialog: (options) => {
      const decision = deferred()
      confirmations.push({ ...decision, options })
      return decision.promise
    },
    reloadScopedWorkspaces: async (orgUUID) => { calls.reloads.push(orgUUID) },
    retryableWorkspaceDeleteIDs: { value: [] },
  }

  for (const name of [
    'clearWorkspaceDeleteAnnouncement',
    'scheduleWorkspaceDeleteAnnouncement',
    'finishWorkspaceDeleteAnnouncement',
    'workspaceBulkDeleteDisabledReason',
    'workspaceDeleteContextIsCurrent',
    'workspaceDeleteDispatchIsAllowed',
    'workspaceDeleteTargetIsEligible',
    'sameWorkspaceIDs',
    'recordWorkspaceDeleteOutcomes',
    'requestWorkspaceDeletions',
    'onRetryFailedWorkspaceDeletions',
  ]) context[name] = loadFunction(name, context)

  return { context, calls, confirmations, deletePlans }
}

test('bulk deletion coalesces progress announcements and final results cancel pending updates', () => {
  const { context } = workspaceBulkDeleteFixture()
  const timers = new Map()
  let nextTimer = 0
  context.setTimeout = (callback, delay) => { assert.equal(delay, 1000); const id = ++nextTimer; timers.set(id, callback); return id }
  context.clearTimeout = id => timers.delete(id)
  context.workspaceDeleteProgress.value = { completed: 1, total: 4, succeeded: 1, failed: 0 }
  context.scheduleWorkspaceDeleteAnnouncement()
  context.workspaceDeleteProgress.value = { completed: 2, total: 4, succeeded: 1, failed: 1 }
  context.scheduleWorkspaceDeleteAnnouncement()
  assert.equal(timers.size, 1)
  const [id, callback] = [...timers][0]
  timers.delete(id)
  callback()
  assert.equal(context.workspaceDeleteAnnouncement.value, '2 of 4 workspace deletions finished. 1 deleted; 1 failed.')
  context.scheduleWorkspaceDeleteAnnouncement()
  context.finishWorkspaceDeleteAnnouncement([{ ok: true }, { ok: false }])
  assert.equal(timers.size, 0)
  assert.equal(context.workspaceDeleteAnnouncement.value, 'Workspace deletion results: 1 deleted; 1 failed.')
  context.scheduleWorkspaceDeleteAnnouncement()
  context.clearWorkspaceDeleteAnnouncement()
  assert.equal(timers.size, 0)
  assert.equal(context.workspaceDeleteAnnouncement.value, '')
})

test('bulk delete confirmation includes names and IDs and cancels queued work after leaving and returning', async () => {
  const fixture = workspaceBulkDeleteFixture()
  const pending = fixture.context.requestWorkspaceDeletions(['workspace-a', 'workspace-b'], false)
  assert.equal(fixture.confirmations.length, 1)
  assert.equal(fixture.confirmations[0].options.title, 'Delete 2 workspaces?')
  assert.match(fixture.confirmations[0].options.message, /These 2 workspaces in "Team A" and everything in them will be deleted permanently\. This cannot be undone\./)
  assert.match(fixture.confirmations[0].options.message, /Production \(UUID workspace-a\)/)
  assert.match(fixture.confirmations[0].options.message, /Staging \(UUID workspace-b\)/)

  fixture.context.route.fullPath = '/org-a/settings/workspaces'
  fixture.context.workspaceDeleteScopeGeneration++
  fixture.context.route.fullPath = '/org-a/settings/organizations'
  fixture.context.workspaceDeleteScopeGeneration++
  fixture.confirmations[0].resolve(true)
  await pending

  assert.equal(fixture.calls.deletes.length, 0)
  assert.equal(fixture.context.workspaceDeleteBatchBusy.value, false)
})

test('bulk delete keeps partial failures selected and a confirmed retry clears them', async () => {
  const fixture = workspaceBulkDeleteFixture()
  fixture.deletePlans.push(
    [
      { uuid: 'workspace-a', ok: true },
      { uuid: 'workspace-b', ok: false, error: 'failed to delete workspace: 503' },
    ],
    [{ uuid: 'workspace-b', ok: true }],
  )

  const first = fixture.context.requestWorkspaceDeletions(['workspace-a', 'workspace-b'], false)
  fixture.confirmations[0].resolve(true)
  await first
  assert.deepEqual(fixture.context.selectedWorkspaceKeys.value, ['workspace-b'])
  assert.equal(fixture.context.workspaceDeleteSummary.value.items.find((item) => item.uuid === 'workspace-b').status, 'failed')
  assert.equal(fixture.context.workspaceDeleteSummary.value.items.find((item) => item.uuid === 'workspace-b').error, 'failed to delete workspace: 503')

  fixture.context.retryableWorkspaceDeleteIDs.value = ['workspace-b']
  const retry = fixture.context.onRetryFailedWorkspaceDeletions()
  assert.equal(fixture.confirmations.length, 2)
  fixture.confirmations[1].resolve(true)
  await retry

  assert.equal(fixture.calls.deletes.length, 2)
  assert.deepEqual(fixture.calls.deletes[1], { orgUUID: 'org-a', ids: ['workspace-b'] })
  assert.deepEqual(fixture.context.selectedWorkspaceKeys.value, [])
  const retried = fixture.context.workspaceDeleteSummary.value.items.find((item) => item.uuid === 'workspace-b')
  assert.equal(retried.status, 'deleted')
  assert.equal(retried.attempts, 2)
  assert.equal(fixture.context.workspaceDeleteBatchBusy.value, false)
  assert.deepEqual(fixture.calls.reloads, ['org-a', 'org-a'])
})

test('bulk delete confirmation aborts when query-driven selection changes before submit', async () => {
  const fixture = workspaceBulkDeleteFixture()
  const pending = fixture.context.requestWorkspaceDeletions(['workspace-a', 'workspace-b'], false)
  fixture.context.selectedWorkspaceKeys.value = []
  fixture.context.workspaceSelectionRevision++
  fixture.confirmations[0].resolve(true)
  await pending

  assert.equal(fixture.calls.deletes.length, 0)
  assert.deepEqual(fixture.context.selectedWorkspaceKeys.value, [])
})

test('bulk delete settles through an inventory failure without reviving cleared selection or awaiting refresh', async () => {
  const fixture = workspaceBulkDeleteFixture()
  const mutation = deferred()
  const refresh = deferred()
  fixture.context.tenant.deleteWorkspaces = () => mutation.promise
  fixture.context.reloadScopedWorkspaces = () => refresh.promise
  const pending = fixture.context.requestWorkspaceDeletions(['workspace-a', 'workspace-b'], false)
  fixture.confirmations[0].resolve(true)
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(fixture.context.workspaceDeleteBatchBusy.value, true)

  // A failed concurrent list read is not a scope change. A query change can
  // still clear the selection while already-confirmed requests settle.
  fixture.context.workspaceInventoryVerified.value = false
  fixture.context.selectedWorkspaceKeys.value = []
  fixture.context.workspaceSelectionRevision++
  mutation.resolve([
    { uuid: 'workspace-a', ok: true },
    { uuid: 'workspace-b', ok: false, error: 'Permission denied' },
  ])
  await pending
  assert.equal(fixture.context.workspaceDeleteBatchBusy.value, false)
  assert.equal(fixture.context.workspaceDeleteProgress.value, null)
  assert.deepEqual(fixture.context.selectedWorkspaceKeys.value, [])
  assert.equal(fixture.context.workspaceDeleteSummary.value.items.length, 2)
  assert.equal(fixture.context.workspaceDeleteSummary.value.items[1].error, 'Permission denied')
  refresh.resolve()
})

function workspaceRowDeleteFixture({ current = false } = {}) {
  const confirmations = []
  const calls = { delete: [], toast: [] }
  const organization = { uuid: 'org-a', displayName: 'Team A' }
  const workspace = { uuid: 'workspace-a', orgUUID: 'org-a', displayName: 'Production', role: 'admin' }
  const context = {
    workspaceInventoryVerified: { value: true },
    organizationTargetUUID: { value: 'org-a' },
    activeOrg: { value: organization },
    deletingWorkspaceUUID: { value: null },
    workspaceDeleteBatchBusy: { value: false },
    workspaces: { value: [workspace] },
    pageDisposed: false,
    workspaceDeleteScopeGeneration: 0,
    route: { fullPath: '/org-a/settings/organizations' },
    tenant: {
      orgUUID: 'org-a',
      workspaceMode: current ? 'workspace' : 'organization',
      workspaceUUID: current ? 'workspace-a' : null,
      deleteWorkspace: async (orgUUID, uuid) => { calls.delete.push([orgUUID, uuid]); return true },
    },
    confirmDialog: (options) => {
      const decision = deferred()
      confirmations.push({ ...decision, options })
      return decision.promise
    },
    toast: (...args) => calls.toast.push(args),
  }
  for (const name of ['workspaceRowDeleteDisabledReason', 'deleteWorkspaceRow']) context[name] = loadFunction(name, context)
  return { context, workspace, calls, confirmations }
}

test('row delete says in plain words that deletion is permanent and names the target', async () => {
  const fixture = workspaceRowDeleteFixture()
  const pending = fixture.context.deleteWorkspaceRow(fixture.workspace)
  assert.equal(fixture.confirmations.length, 1)
  assert.equal(fixture.confirmations[0].options.title, 'Delete workspace "Production"?')
  assert.equal(fixture.confirmations[0].options.confirmLabel, 'Delete')
  assert.equal(fixture.confirmations[0].options.danger, true)
  assert.match(fixture.confirmations[0].options.message, /deleted permanently\. This cannot be undone\./)
  assert.match(fixture.confirmations[0].options.message, /Production \(UUID workspace-a\)/)
  fixture.confirmations[0].resolve(true)
  await pending
  assert.deepEqual(fixture.calls.delete, [['org-a', 'workspace-a']])
  assert.equal(fixture.context.deletingWorkspaceUUID.value, null)
  assert.deepEqual(fixture.calls.toast, [['ok', 'Workspace "Production" deleted.']])
})

test('row delete does nothing when the confirmation is declined', async () => {
  const fixture = workspaceRowDeleteFixture()
  const pending = fixture.context.deleteWorkspaceRow(fixture.workspace)
  fixture.confirmations[0].resolve(false)
  await pending
  assert.deepEqual(fixture.calls.delete, [])
  assert.deepEqual(fixture.calls.toast, [])
})

for (const [name, change] of [
  ['route changed', (context) => { context.route.fullPath = '/org-a/settings/workspaces' }],
  ['organization changed', (context) => { context.tenant.orgUUID = 'org-b' }],
  ['inventory unverified', (context) => { context.workspaceInventoryVerified.value = false }],
  ['row became the operating workspace', (context) => { context.tenant.workspaceMode = 'workspace'; context.tenant.workspaceUUID = 'workspace-a' }],
  ['row left the inventory', (context) => { context.workspaces.value = [] }],
  // The confirmation is mounted globally and outlives this page: a user who
  // leaves and comes back to the same URL must not have a disposed page's
  // inventory authorise the delete.
  ['page disposed', (context) => { context.pageDisposed = true }],
  // Left and came back to the same URL: the route reads the same, but the
  // scope generation moved on, as it does for the bulk delete.
  ['scope generation moved on', (context) => { context.workspaceDeleteScopeGeneration += 1 }],
]) {
  test(`row delete confirmation does not send after ${name}`, async () => {
    const fixture = workspaceRowDeleteFixture()
    const pending = fixture.context.deleteWorkspaceRow(fixture.workspace)
    assert.equal(fixture.confirmations.length, 1)
    change(fixture.context)
    fixture.confirmations[0].resolve(true)
    await pending
    assert.deepEqual(fixture.calls.delete, [])
    assert.deepEqual(fixture.calls.toast, [])
  })
}

test('row delete is unavailable for the operating workspace, non-admins, and while another delete runs', () => {
  const current = workspaceRowDeleteFixture({ current: true })
  assert.match(current.context.workspaceRowDeleteDisabledReason(current.workspace), /Switch to another operating workspace/)
  const member = workspaceRowDeleteFixture()
  assert.match(member.context.workspaceRowDeleteDisabledReason({ ...member.workspace, role: 'member' }), /admin access/)
  assert.equal(member.context.workspaceRowDeleteDisabledReason(member.workspace), null)
  member.context.workspaceDeleteBatchBusy.value = true
  assert.match(member.context.workspaceRowDeleteDisabledReason(member.workspace), /running workspace action/)
})

test('a rejected row delete releases the row without announcing success', async () => {
  const fixture = workspaceRowDeleteFixture()
  fixture.context.tenant.deleteWorkspace = async () => false
  const pending = fixture.context.deleteWorkspaceRow(fixture.workspace)
  fixture.confirmations[0].resolve(true)
  await pending
  assert.deepEqual(fixture.calls.toast, [])
  assert.equal(fixture.context.deletingWorkspaceUUID.value, null)
})

test('bulk selection waits for a running row delete', () => {
  const fixture = workspaceBulkDeleteFixture()
  assert.equal(fixture.context.workspaceBulkDeleteDisabledReason(fixture.context.workspaces.value[0]), null)
  fixture.context.deletingWorkspaceUUID.value = 'workspace-b'
  assert.match(fixture.context.workspaceBulkDeleteDisabledReason(fixture.context.workspaces.value[0]), /running deletion/)
})

for (const scenario of ['removed action', 'user moved focus', 'scope changed']) {
  test(`row delete focus respects ${scenario}`, async () => {
    class Element { constructor() { this.isConnected = true } }
    const fixture = workspaceRowDeleteFixture()
    const source = new Element()
    const body = new Element()
    const other = new Element()
    const action = deferred()
    const focusCalls = []
    Object.assign(fixture.context, {
      HTMLElement: Element, document: { activeElement: source, body },
      workspaceInventoryHeading: { value: { focus: () => focusCalls.push('heading') } },
      nextTick: async () => {},
    })
    fixture.context.tenant.deleteWorkspace = () => action.promise
    const pending = fixture.context.deleteWorkspaceRow(fixture.workspace, { currentTarget: source })
    fixture.confirmations[0].resolve(true)
    await Promise.resolve()
    source.isConnected = false
    fixture.context.document.activeElement = scenario === 'user moved focus' ? other : body
    if (scenario === 'scope changed') fixture.context.workspaceDeleteScopeGeneration++
    action.resolve(true)
    await pending
    assert.deepEqual(focusCalls, scenario === 'removed action' ? ['heading'] : [])
  })
}

for (const moveFocus of [false, true]) {
  test(`workspace rename locks duplicate saves and ${moveFocus ? 'preserves focus outside the editor' : 'restores lost editor focus'} on failure`, async () => {
    const result = deferred()
    const calls = []
    let focus = 0
    class Node {}
    const body = new Node(), input = new Node(), other = new Node()
    let onFocus
    const document = {
      body, activeElement: input,
      addEventListener: (_name, listener) => { onFocus = listener },
      removeEventListener: (_name, listener) => { assert.equal(onFocus, listener); onFocus = undefined },
    }
    const context = {
      selectedTarget: () => ({ org: 'org-a', ws: 'workspace-a' }),
      canManageWs: { value: true }, wsNameDraft: { value: 'Draft' }, wsRenameGeneration: { value: 1 }, wsRenamePending: { value: false },
      isCurrentTarget: () => true,
      wsBusy: { value: false }, editingWsName: { value: true },
      wsNameInput: { value: { focus: () => focus++ } },
      wsRenameButton: { value: { focus: () => {} } },
      wsRenameEditor: { value: { contains: (target) => target === input } },
      document,
      trackRenameFocus: loadFunction('trackRenameFocus', { document, Node }),
      nextTick: (fn) => fn(), toast: () => {},
      tenant: { patchWorkspaceDisplayName: (...args) => { calls.push(args); return result.promise } },
    }
    const save = loadFunction('saveWsName', context)
    const pending = save()
    await save()
    assert.equal(calls.length, 1)
    assert.equal(context.wsBusy.value, true)
    document.activeElement = moveFocus ? other : body
    if (moveFocus) onFocus({ target: other })
    result.resolve(false)
    await pending
    assert.equal(context.wsNameDraft.value, 'Draft')
    assert.equal(context.editingWsName.value, true)
    assert.equal(context.wsBusy.value, false)
    assert.equal(focus, moveFocus ? 0 : 1)
    assert.equal(onFocus, undefined)
  })
}

for (const success of [true, false]) {
  for (const scope of ['workspace', 'organization']) {
    test(`late ${scope} rename ${success ? 'success' : 'failure'} leaves a newer editor untouched`, async () => {
      const result = deferred()
      let focused = 0
      let toasts = 0
      const generation = { value: 1 }, draft = { value: 'Old' }, busy = { value: false }, editing = { value: true }
      const input = { value: { focus: () => focused++ } }
      const context = {
        selectedTarget: () => ({ org: 'org-a', ws: 'workspace-a' }), isCurrentTarget: () => true,
        canManageWs: { value: true }, wsNameDraft: draft, wsRenameGeneration: generation, wsRenamePending: { value: false }, wsBusy: busy, editingWsName: editing,
        wsNameInput: input, wsRenameButton: input,
        wsRenameEditor: { value: null }, orgRenameEditor: { value: null },
        trackRenameFocus: () => () => false,
        organizationTargetUUID: { value: 'org-a' }, canManageOrg: { value: true }, orgMemberBulkLocked: { value: false },
        orgNameDraft: draft, orgRenameGeneration: generation, orgRenamePending: { value: false }, orgBusy: busy, editingOrgName: editing,
        orgNameInput: input, orgRenameButton: input,
        nextTick: (fn) => fn(), toast: () => toasts++,
        tenant: { patchWorkspaceDisplayName: () => result.promise, patchOrgDisplayName: () => result.promise },
      }
      const pending = loadFunction(scope === 'workspace' ? 'saveWsName' : 'saveOrgName', context)()
      generation.value++
      draft.value = 'New draft'
      busy.value = true
      result.resolve(success)
      await pending
      assert.equal(editing.value, true)
      assert.equal(draft.value, 'New draft')
      assert.equal(busy.value, true)
      assert.equal(focused, 0)
      assert.equal(toasts, 0)
    })
  }
}

test('personal organizations block opening the add-member dialog and adding members', async () => {
  const clears = []
  const adds = []
  const memberDialog = { value: null }
  const openMemberDialog = loadFunction('openMemberDialog', {
    isPersonalOrg: { value: true },
    anySettingsAccessMutationBusy: { value: false },
    orgMemberBulkLocked: { value: false },
    orgBusy: { value: false },
    tenant: { clearError: () => clears.push(true) },
    memberDialog,
  })
  openMemberDialog('organization')
  openMemberDialog('workspace')
  assert.equal(memberDialog.value, null)
  assert.deepEqual(clears, [])

  const onAddOrgMember = loadFunction('onAddOrgMember', {
    organizationTargetUUID: { value: 'org-personal' },
    canAddOrgMembers: { value: false },
    orgMemberBulkLocked: { value: false },
    orgBusy: { value: false },
    tenant: { addOrgMember: async (...args) => { adds.push(['org', ...args]); return { user: 'bob', role: 'member' } } },
  })
  assert.equal(await onAddOrgMember('bob@example.com', 'member'), false)

  const onAddWsMember = loadFunction('onAddWsMember', {
    anySettingsAccessMutationBusy: { value: false },
    selectedTarget: () => ({ org: 'org-personal', ws: 'ws-default' }),
    canAddWsMembers: { value: false },
    tenant: { addWorkspaceMember: async (...args) => { adds.push(['ws', ...args]); return { user: 'bob', role: 'member' } } },
  })
  assert.equal(await onAddWsMember('bob@example.com', 'member'), false)
  assert.deepEqual(adds, [])
})

test('onAddOrgMember invites selected workspaces with the email address and handles partial failures and stale invite banners', async () => {
  const orgCalls = []
  const wsCalls = []
  const mintCalls = []
  const toasts = []
  const reloads = []
  const recentOrgInvite = { value: null }
  const orgMemberBusy = { value: {} }
  let addOrgResult = { user: 'invited-deadbeef', email: 'new@example.com', role: 'member', pending: true }
  const wsResults = { 'ws-1': { user: 'invited-deadbeef', role: 'member', pending: true }, 'ws-2': null }

  const context = {
    organizationTargetUUID: { value: 'org-a' },
    canAddOrgMembers: { value: true },
    orgMemberBulkLocked: { value: false },
    orgBusy: { value: false },
    orgMemberContextGeneration: 1,
    creationFeedbackGeneration: 1,
    currentOrgMemberContext: () => true,
    isCurrentCreationFeedback: () => true,
    invalidateUserSuggestionsCache: () => {},
    orgMemberBusy,
    recentOrgInvite,
    orgMemberList: { value: { reveal() {} } },
    buildSignInLink: (org, ws) => ws ? `https://console.example/${org}/${ws}` : `https://console.example/${org}/workspaces`,
    reloadOrgMembers: (org) => reloads.push(org),
    toast: (...args) => toasts.push(args),
    tenant: {
      workspacesByOrg: {
        'org-a': [
          { uuid: 'ws-1', displayName: 'staging' },
          { uuid: 'ws-2', displayName: 'dev' },
        ],
      },
      addOrgMember: async (...args) => { orgCalls.push(JSON.parse(JSON.stringify(args))); return addOrgResult },
      addWorkspaceMember: async (org, ws, user, role, options) => {
        wsCalls.push({ org, ws, user, role, options: JSON.parse(JSON.stringify(options)) })
        return wsResults[ws] ?? null
      },
      mintOrgInviteLink: async (org, user, options) => {
        mintCalls.push({ org, user, options: JSON.parse(JSON.stringify(options)) })
        return { joinUrl: 'https://console.example/join/tok-123', expiresAt: '2027-01-07T00:00:00Z', emailQueued: true }
      },
    },
  }
  const onAddOrgMember = loadFunction('onAddOrgMember', context)

  assert.equal(await onAddOrgMember('new@example.com', 'member', { invite: true, workspaces: ['ws-1', 'ws-2'] }), true)
  assert.deepEqual(orgCalls, [['org-a', 'new@example.com', 'member', { invite: true, notify: false }]])
  assert.deepEqual(wsCalls, [
    { org: 'org-a', ws: 'ws-1', user: 'new@example.com', role: 'member', options: { invite: true, notify: false } },
    { org: 'org-a', ws: 'ws-2', user: 'new@example.com', role: 'member', options: { invite: true, notify: false } },
  ])
  assert.deepEqual(mintCalls, [
    { org: 'org-a', user: 'invited-deadbeef', options: { notify: true, workspace: 'ws-1' } },
  ])
  assert.deepEqual(JSON.parse(JSON.stringify(recentOrgInvite.value)), {
    orgUUID: 'org-a',
    user: 'invited-deadbeef',
    email: 'new@example.com',
    signInUrl: 'https://console.example/join/tok-123',
    emailQueued: true,
    failedWorkspaceNames: ['dev'],
  })
  assert.equal(toasts[0][0], 'warning')
  assert.match(toasts[0][1], /Invited new@example\.com.*dev/)

  // A subsequent non-pending add whose workspace grant fails must still clear the stale invite banner.
  wsCalls.length = 0
  toasts.length = 0
  addOrgResult = { user: 'bob', email: 'bob@example.com', role: 'member', pending: false }
  assert.equal(await onAddOrgMember('bob@example.com', 'member', { invite: true, workspaces: ['ws-2'] }), true)
  assert.deepEqual(wsCalls, [
    { org: 'org-a', ws: 'ws-2', user: 'bob', role: 'member', options: { invite: true, notify: false } },
  ])
  assert.equal(recentOrgInvite.value, null)
  assert.equal(toasts[0][0], 'warning')
  assert.match(toasts[0][1], /Added bob@example\.com.*dev/)
  assert.deepEqual(reloads, ['org-a', 'org-a'])

  const inviteHandoffMessage = loadFunction('inviteHandoffMessage', {})
  assert.match(inviteHandoffMessage('a@b.c', [], true, true), /Invite email queued for a@b\.c/)
  assert.match(inviteHandoffMessage('a@b.c', [], false, true), /was not queued for a@b\.c/)
  assert.match(inviteHandoffMessage('a@b.c', [], false, false), /Railgrid doesn't send email automatically/)
  assert.doesNotMatch(inviteHandoffMessage('a@b.c', [], false, false), /https:\/\/c\/join\/t/)
})

test('handleCopyInviteLink toasts only when clipboard copy sets an error', async () => {
  const toasts = []
  const errors = { value: {} }
  let copyOk = false
  const handleCopyInviteLink = loadFunction('handleCopyInviteLink', {
    copyInviteUrl: async () => copyOk,
    inviteCopyErrors: errors,
    toast: (...args) => toasts.push(args),
  })

  await handleCopyInviteLink('https://console.example/org-a/workspaces', 'org')
  assert.deepEqual(toasts, [])

  errors.value = { org: 'Could not copy invite link.' }
  await handleCopyInviteLink('https://console.example/org-a/workspaces', 'org')
  assert.deepEqual(toasts, [['error', 'Could not copy invite link.']])
})

test('onRemoveOrgMember uses email and revoke copy for pending invites and clears only the matching invite banner', async () => {
  const confirms = []
  const toasts = []
  const reloads = []
  const cleared = []
  const recentOrgInvite = {
    value: {
      orgUUID: 'org-a',
      user: 'invited-deadbeef',
      email: 'new@example.com',
      signInUrl: 'https://console.example/org-a/workspaces',
      failedWorkspaceNames: [],
    },
  }
  const onRemoveOrgMember = loadFunction('onRemoveOrgMember', {
    organizationTargetUUID: { value: 'org-a' },
    canManageOrg: { value: true },
    orgMemberBulkLocked: { value: false },
    orgBusy: { value: false },
    orgMemberContextGeneration: 1,
    currentOrgMemberContext: () => true,
    orgMembers: {
      value: [
        { user: 'invited-deadbeef', email: 'new@example.com', pending: true, role: 'member' },
        { user: 'invited-other', email: 'other@example.com', pending: true, role: 'member' },
      ],
    },
    orgMemberBusy: { value: {} },
    recentOrgInvite,
    confirmDialog: async (options) => { confirms.push(JSON.parse(JSON.stringify(options))); return true },
    clearFailedOrgMemberRemoval: (...args) => cleared.push(args),
    reloadOrgMembers: async (org) => reloads.push(org),
    toast: (...args) => toasts.push(args),
    tenant: { removeOrgMember: async () => true },
  })

  // Revoking a different pending invite uses its email and leaves recentOrgInvite visible.
  await onRemoveOrgMember('invited-other')
  assert.equal(confirms[0].title, 'Revoke invite for other@example.com?')
  assert.equal(confirms[0].confirmLabel, 'Revoke invite')
  assert.deepEqual(toasts[0], ['ok', 'Revoked invite for other@example.com.'])
  assert.equal(recentOrgInvite.value?.user, 'invited-deadbeef')

  // Revoking the recently invited user clears recentOrgInvite.
  await onRemoveOrgMember('invited-deadbeef')
  assert.equal(confirms[1].title, 'Revoke invite for new@example.com?')
  assert.equal(confirms[1].confirmLabel, 'Revoke invite')
  assert.deepEqual(toasts[1], ['ok', 'Revoked invite for new@example.com.'])
  assert.equal(recentOrgInvite.value, null)
  assert.deepEqual(cleared, [['org-a', 'invited-other'], ['org-a', 'invited-deadbeef']])
  assert.deepEqual(reloads, ['org-a', 'org-a'])
})

test('onResendWsInvite clears wsResendBusy across concurrent member mutations but not across scope changes', async () => {
  const first = deferred()
  const second = deferred()
  const toasts = []
  const wsResendBusy = { value: {} }
  let scopeGen = 1
  let contextGen = 1
  let calls = 0

  const resendInvite = loadFunction('resendInvite', {
    tenant: { clearError() {} },
    toast: (...args) => toasts.push(args),
  })
  const onResendWsInvite = loadFunction('onResendWsInvite', {
    selectedTarget: () => ({ org: 'org-a', ws: 'ws-1' }),
    canManageWs: { value: true },
    anySettingsAccessMutationBusy: { value: false },
    wsResendBusy,
    wsMembersScopeGeneration: 1,
    wsMembers: { value: [{ user: 'invited-1', email: 'a@example.com', pending: true }] },
    isCurrentWsMembersScope: (ctx) => ctx.generation === scopeGen,
    resendInvite,
    tenant: {
      mintWorkspaceInviteLink: () => (++calls === 1 ? first.promise : second.promise),
    },
  })

  const run1 = onResendWsInvite('invited-1')
  assert.equal(wsResendBusy.value['invited-1'], true)
  // Simulate sibling member mutation bumping wsMembersContextGeneration only.
  contextGen++
  assert.equal(contextGen, 2)
  first.resolve({ joinUrl: 'https://c/join/t', expiresAt: '2027-01-07T00:00:00Z', emailQueued: true })
  await run1
  assert.equal(wsResendBusy.value['invited-1'], undefined)
  assert.deepEqual(toasts, [['ok', 'Invite resent to a@example.com.']])

  // Simulate scope switch bumping wsMembersScopeGeneration -> stale result ignored.
  const run2 = onResendWsInvite('invited-1')
  scopeGen++
  second.resolve({ joinUrl: 'https://c/join/t2', expiresAt: '2027-01-07T00:00:00Z', emailQueued: true })
  await run2
  assert.equal(toasts.length, 1)
})
