import assert from 'node:assert/strict'
import test from 'node:test'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import { computed, nextTick, reactive, ref } from 'vue'

// Execute the component's setup and async actions, with controlled API replies
// and timers. This exercises polling, error handling and teardown rather than
// asserting the presence of source strings.
const source = readFileSync(new URL('./WorkspaceChooserPage.vue', import.meta.url), 'utf8')
const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)[1]
const code = ts.transpileModule(script.replace(/^import\s+(?:type\s+)?[\s\S]*?from\s+['"][^'"]+['"]\s*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText
const selectionSource = readFileSync(new URL('../router/workspaceEntry.ts', import.meta.url), 'utf8')
const selectionCode = ts.transpileModule(
  selectionSource.replace(/^import .*$/gm, '').replace(/^\s*export /gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText
const usable = row => !!row?.clusterName
// The real tenancy API module, so the request and the object-to-row
// conversion under test are the ones the page ships with.
const tenancySource = readFileSync(new URL('../lib/tenancyApi.ts', import.meta.url), 'utf8')
const tenancyModule = { exports: {} }
new Function('module', 'exports', 'TENANCY_API', ts.transpileModule(tenancySource.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2020, module: ts.ModuleKind.CommonJS },
}).outputText)(tenancyModule, tenancyModule.exports, '/services/tenancy')
const tenancyApi = tenancyModule.exports

// The Organization object the hub serves for a row.
function organizationObject(row) {
  return new Response(JSON.stringify({
    apiVersion: 'tenants.railgrid.ai/v1alpha1', kind: 'Organization',
    metadata: {
      name: row.uuid,
      annotations: {
        'tenants.railgrid.ai/role': row.role,
        ...(row.initialWorkspacePending ? { 'tenants.railgrid.ai/initial-workspace-pending': 'true' } : {}),
      },
    },
    spec: { displayName: row.displayName, personal: false },
  }), { status: 200 })
}
const workspaceEntry = runInNewContext(
  `${selectionCode}\n({ preferredWorkspace, selectWorkspaceEntry, isOrgProvisioning, WORKSPACE_PROVISIONING_POLL_MS, WORKSPACE_PROVISIONING_TIMEOUT_MS })`,
  { isWorkspaceUsable: usable },
)

function setup(historyState = {}) {
  let onDispose
  let onOrgChange
  let now = 0
  const timers = new Map()
  const navigations = []
  const reloads = []
  const org = { uuid: 'org-a', displayName: 'Team', role: 'admin', initialWorkspacePending: true }
  const route = { params: { orgID: 'org-a' }, query: {}, fullPath: '/org-a/workspaces' }
  const history = { state: historyState, replace: (_path, state) => { history.state = state } }
  const state = {
    org, rows: [], orgStatus: 200, workspaceStatus: 'ready',
    orgRead: null, createResult: null, createCalls: 0, navigate: null, create: null,
  }
  const tenant = reactive({
    activeOrg: org, workspacesByOrg: {}, workspaceLoadStateByOrg: {},
    async fetchWorkspaces(id) {
      this.workspacesByOrg[id] = state.rows
      this.workspaceLoadStateByOrg[id] = state.workspaceStatus
    },
    async createWorkspace() { state.createCalls++; return state.create ? state.create() : state.createResult },
  })
  const api = runInNewContext(`${code}\n({ load, retry, retryNavigation, enter, create, onNameInput, clearSearch, openCreateDrawer, closeCreateDrawer, workspaceLabel, duplicateSuffixById, pageHeading, visible, search, createDrawerOpen, loading, error, createError, navigationError, opening, hasSnapshot, waiting, timedOut, creating, name, org })`, {
    ...tenancyApi,
    ref, computed, nextTick, useRoute: () => route,
    useRouter: () => ({
      options: { history },
      replace: async to => { navigations.push(to); return state.navigate?.(to) },
    }),
    window: { location: { reload: () => reloads.push(route.fullPath) } },
    useTenantStore: () => tenant, useAuthStore: () => ({ user: { userId: 'alice' } }),
    useRouteContextStore: () => ({ blocksRoute: () => false }),
    authFetch: async (url, options = {}) => {
      assert.equal(url, `/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/organizations/${route.params.orgID}`)
      assert.equal(options.headers, undefined)
      if (state.orgRead) return state.orgRead()
      return state.orgStatus === 200 ? organizationObject(state.org) : new Response('{}', { status: state.orgStatus })
    },
    isWorkspaceUsable: usable, ...workspaceEntry,
    requestIdV7: () => '01900000-0000-7000-8000-000000000000',
    readOrganizationWorkspace: () => null,
    watch: (source, callback) => { if (!Array.isArray(source)) onOrgChange = callback },
    onBeforeUnmount: callback => { onDispose = callback },
    setTimeout: callback => { const key = Symbol(); timers.set(key, callback); return key },
    clearTimeout: key => timers.delete(key),
    Date: { now: () => now }, Error,
  })
  return { api, state, tenant, timers, navigations, reloads, history, route, dispose: () => onDispose(), changeOrg: () => onOrgChange(), advance: ms => { now += ms } }
}

test('direct org entry polls an empty pending bootstrap without a preparing query and enters when ready', async () => {
  const { api, state, timers, navigations } = setup()
  await api.retry()
  assert.equal(api.waiting.value, true)
  assert.equal(timers.size, 1)
  assert.equal(navigations.length, 0)
  state.org = { ...state.org, initialWorkspacePending: false }
  state.rows = [{ uuid: 'ws-a', orgUUID: 'org-a', clusterName: 'cluster-a' }]
  await api.load()
  assert.equal(navigations.length, 1)
  assert.equal(navigations[0].params.workspaceID, 'ws-a')
})

test('completed empty orgs stop waiting and do not poll based on a stale preparing query', async () => {
  const { api, state, timers, route } = setup()
  route.query.preparing = '1'
  state.org = { ...state.org, initialWorkspacePending: false }
  await api.retry()
  assert.equal(api.waiting.value, false)
  assert.equal(timers.size, 0)
})

test('a ready workspace stops showing preparation even when automatic navigation fails', async () => {
  const { api, state, timers, advance } = setup()
  await api.retry()
  timers.clear()
  advance(60_001)
  await api.load()
  assert.equal(api.timedOut.value, true)
  state.org.initialWorkspacePending = false
  state.rows = [{ uuid: 'ws-a', clusterName: 'cluster-a' }]
  state.navigate = async () => { throw new Error('Navigation unavailable') }
  await api.load()
  assert.equal(api.waiting.value, false)
  assert.equal(api.timedOut.value, false)
  assert.equal(api.navigationError.value.workspace.uuid, 'ws-a')
  assert.equal(timers.size, 0)
})

test('organization and workspace failures stop polling instead of displaying stale readiness', async () => {
  for (const failure of ['organization', 'workspace']) {
    const { api, state, timers } = setup()
    if (failure === 'organization') state.orgStatus = 503
    else state.workspaceStatus = 'error'
    await api.retry()
    assert.ok(api.error.value)
    assert.equal(api.waiting.value, false)
    assert.equal(timers.size, 0)
  }
})

test('late readiness results cannot navigate after leaving the chooser', async () => {
  const { api, state, dispose, timers, navigations } = setup()
  let resolve
  state.orgRead = () => new Promise(done => { resolve = done })
  state.rows = [{ uuid: 'ws-a', orgUUID: 'org-a', clusterName: 'cluster-a' }]
  const pending = api.retry()
  dispose()
  resolve(organizationObject({ ...state.org, initialWorkspacePending: false }))
  await pending
  assert.equal(navigations.length, 0)
  assert.equal(timers.size, 0)
})

test('pending initial creation respects the timeout and retry restarts polling', async () => {
  const { api, timers, advance } = setup()
  await api.retry()
  timers.clear()
  advance(60_001)
  await api.load()
  assert.equal(api.timedOut.value, true)
  assert.equal(timers.size, 0)
  await api.retry()
  assert.equal(api.timedOut.value, false)
  assert.equal(timers.size, 1)
})

test('successful creation releases its submit state even if the subsequent refresh fails', async () => {
  const { api, state } = setup()
  state.createResult = { uuid: 'ws-a', orgUUID: 'org-a' }
  state.orgStatus = 503
  api.name.value = 'Development'
  await api.create()
  assert.equal(state.createCalls, 1)
  assert.equal(api.creating.value, false)
  assert.ok(api.error.value)
})

test('reads completed organization readiness before taking the workspace snapshot', async () => {
  const { api, state, tenant, navigations } = setup()
  let resolve
  state.orgRead = () => new Promise(done => { resolve = done })
  const pending = api.retry()
  assert.equal(tenant.workspaceLoadStateByOrg['org-a'], undefined)
  // Bootstrap finishes while the organization response is in flight. Reading
  // workspaces in parallel would have captured the earlier empty list.
  state.rows = [{ uuid: 'ws-a', orgUUID: 'org-a', clusterName: 'cluster-a' }]
  resolve(organizationObject({ ...state.org, initialWorkspacePending: false }))
  await pending
  assert.equal(navigations.length, 1)
})

test('read retry retains its failure and snapshot while preventing duplicate reads', async () => {
  const { api, state } = setup()
  state.org.initialWorkspacePending = false
  await api.retry()
  state.orgStatus = 503
  await api.retry()
  const failure = api.error.value
  let resolve, calls = 0
  state.orgRead = () => { calls++; return new Promise(done => { resolve = done }) }
  const retry = api.retry()
  await api.retry()
  assert.equal(calls, 1)
  assert.equal(api.error.value, failure)
  assert.equal(api.hasSnapshot.value, true)
  resolve(organizationObject(state.org))
  await retry
  assert.equal(api.error.value, '')
  assert.equal(api.loading.value, false)
})

test('failed creation preserves its draft and read state through a guarded explicit resubmit', async () => {
  const { api, state } = setup()
  state.org.initialWorkspacePending = false
  await api.retry()
  api.name.value = 'Development'
  state.create = async () => { throw new Error('Create unavailable') }
  await api.create()
  assert.equal(api.createError.value, 'Create unavailable')
  assert.equal(api.error.value, '')
  assert.equal(api.name.value, 'Development')
  let resolve
  state.create = () => new Promise(done => { resolve = done })
  const pending = api.create()
  await api.create()
  assert.equal(state.createCalls, 2)
  assert.equal(api.createError.value, 'Create unavailable')
  resolve({ uuid: 'ws-new' })
  await pending
  assert.equal(api.createError.value, '')
  assert.equal(api.name.value, '')
})

test('WorkspaceChooserPage omits the legacy Loading workspaces spinner and skips redundant fetch when pre-hydrated empty', async () => {
  assert.doesNotMatch(source, /Loading workspaces…/)
  assert.match(source, /<template v-if="hasSnapshot">/)
  assert.doesNotMatch(source, /<template v-if="hasSnapshot \|\| !error">/)
  const { api, tenant, changeOrg } = setup()
  let orgReads = 0
  const preHydratedOrg = { uuid: 'org-a', displayName: 'Team', role: 'admin', initialWorkspacePending: false }
  const customTenant = reactive({
    activeOrg: preHydratedOrg,
    workspacesByOrg: { 'org-a': [] },
    workspaceLoadStateByOrg: { 'org-a': 'ready' },
    async fetchWorkspaces() { throw new Error('should not refetch pre-hydrated empty org') },
    async createWorkspace() { return null },
  })
  const customApi = runInNewContext(`${code}\n({ hasSnapshot, loading, loadedOrg, error })`, {
    ...tenancyApi,
    ref, computed, nextTick,
    useRoute: () => ({ params: { orgID: 'org-a' }, query: {}, fullPath: '/org-a/workspaces' }),
    useRouter: () => ({ options: { history: { state: {}, replace() {} } }, replace: async () => undefined }),
    window: { location: { reload() {} } },
    useTenantStore: () => customTenant,
    useAuthStore: () => ({ user: { userId: 'alice' } }),
    useRouteContextStore: () => ({ blocksRoute: () => false }),
    authFetch: async () => { orgReads++; return organizationObject(preHydratedOrg) },
    isWorkspaceUsable: usable, ...workspaceEntry,
    requestIdV7: () => '01900000-0000-7000-8000-000000000000',
    readOrganizationWorkspace: () => null,
    watch: (src, cb) => { if (!Array.isArray(src)) cb() },
    onBeforeUnmount: () => {},
    setTimeout, clearTimeout, Date, Error,
  })
  assert.equal(orgReads, 0)
  assert.equal(customApi.hasSnapshot.value, true)
  assert.equal(customApi.loading.value, false)
  assert.equal(customApi.loadedOrg.value.uuid, 'org-a')
  assert.equal(customApi.error.value, '')
  assert.ok(api && tenant && changeOrg)
})

test('WorkspaceChooserPage accepts a pre-hydrated populated list without refetching or silently redirecting', async () => {
  let orgReads = 0
  let navigations = 0
  const preHydratedOrg = { uuid: 'org-a', displayName: 'Team', role: 'admin', initialWorkspacePending: false }
  const customTenant = reactive({
    activeOrg: preHydratedOrg,
    workspacesByOrg: { 'org-a': [{ uuid: 'ws-a', orgUUID: 'org-a', clusterName: 'cluster-a' }] },
    workspaceLoadStateByOrg: { 'org-a': 'ready' },
    async fetchWorkspaces() { throw new Error('should not refetch pre-hydrated list') },
    async createWorkspace() { return null },
  })
  const customApi = runInNewContext(`${code}\n({ hasSnapshot, loading, loadedOrg, error })`, {
    ...tenancyApi,
    ref, computed, nextTick,
    useRoute: () => ({ params: { orgID: 'org-a' }, query: {}, fullPath: '/org-a/workspaces' }),
    useRouter: () => ({
      options: { history: { state: {}, replace() {} } },
      replace: async () => { navigations++; return undefined },
    }),
    window: { location: { reload() {} } },
    useTenantStore: () => customTenant,
    useAuthStore: () => ({ user: { userId: 'alice' } }),
    useRouteContextStore: () => ({ blocksRoute: () => false }),
    authFetch: async () => { orgReads++; return organizationObject(preHydratedOrg) },
    isWorkspaceUsable: usable, ...workspaceEntry,
    requestIdV7: () => '01900000-0000-7000-8000-000000000000',
    readOrganizationWorkspace: () => null,
    watch: (src, cb) => { if (!Array.isArray(src)) cb() },
    onBeforeUnmount: () => {},
    setTimeout, clearTimeout, Date, Error,
  })
  assert.equal(orgReads, 0)
  assert.equal(navigations, 0)
  assert.equal(customApi.hasSnapshot.value, true)
  assert.equal(customApi.loading.value, false)
  assert.equal(customApi.loadedOrg.value.uuid, 'org-a')
  assert.equal(customApi.error.value, '')
})

test('navigation retry opens the failed target rather than refreshing or creating', async () => {
  const { api, state, tenant, navigations } = setup()
  state.org.initialWorkspacePending = false
  state.rows = ['a', 'b'].map(id => ({ uuid: `ws-${id}`, clusterName: `cluster-${id}` }))
  tenant.workspacesByOrg['org-a'] = state.rows
  state.navigate = async () => new Error('Navigation aborted')
  await api.enter(state.rows[1])
  assert.equal(api.navigationError.value.workspace.uuid, 'ws-b')
  assert.equal(api.error.value, '')
  let resolve
  state.navigate = () => new Promise(done => { resolve = done })
  const retry = api.retryNavigation()
  api.retryNavigation()
  assert.equal(navigations.length, 2)
  assert.equal(navigations[1].params.workspaceID, 'ws-b')
  assert.equal(state.createCalls, 0)
  assert.ok(api.navigationError.value)
  resolve()
  await retry
  assert.equal(api.navigationError.value, null)
})

test('a rejected workspace load waits for Retry, then reloads and rechecks the same workspace once', async () => {
  const rows = ['a', 'b'].map(id => ({ uuid: `ws-${id}`, clusterName: `cluster-${id}` }))
  const fixture = setup()
  fixture.state.org.initialWorkspacePending = false
  fixture.state.rows = rows
  fixture.tenant.workspacesByOrg['org-a'] = rows
  fixture.state.navigate = async () => { throw new TypeError('Failed to fetch dynamically imported module') }
  await fixture.api.enter(rows[1])
  assert.equal(fixture.api.navigationError.value.workspace.uuid, 'ws-b')
  assert.equal(fixture.navigations.length, 1)
  assert.deepEqual(fixture.reloads, [])

  fixture.api.retryNavigation()
  fixture.api.retryNavigation()
  assert.deepEqual(fixture.reloads, [fixture.route.fullPath])

  for (const available of [true, false]) {
    const afterReload = setup(fixture.history.state)
    afterReload.state.org.initialWorkspacePending = false
    afterReload.state.rows = available ? rows : [rows[0]]
    afterReload.changeOrg()
    await new Promise(resolve => setImmediate(resolve))
    assert.equal(afterReload.history.state.retryWorkspace, null)
    // Explicit retryWorkspace must not silently open a different workspace when unavailable.
    assert.deepEqual(afterReload.navigations.map(to => to.params.workspaceID), available ? ['ws-b'] : [])
  }
})

test('a previous organization cannot publish late creation or navigation failures', async () => {
  for (const action of ['create', 'navigation']) {
    const { api, state, route, changeOrg } = setup()
    state.org.initialWorkspacePending = false
    await api.retry()
    let reject
    const pending = new Promise((_resolve, no) => { reject = no })
    state.create = () => pending
    state.navigate = () => pending
    api.name.value = 'Old draft'
    const request = action === 'create' ? api.create() : api.enter({ uuid: 'old-workspace', clusterName: 'old-cluster' })
    route.params.orgID = 'org-b'
    state.org = { ...state.org, uuid: 'org-b' }
    changeOrg()
    reject(new Error('Old failure'))
    await request
    assert.equal(api.createError.value, '')
    assert.equal(api.navigationError.value, null)
    assert.equal(api.name.value, '')
  }
})

test('refresh clears navigation failures for removed or unusable workspaces', async () => {
  for (const unavailable of [null, { uuid: 'ws-b' }]) {
    const { api, state, tenant, navigations } = setup()
    state.org.initialWorkspacePending = false
    state.rows = [{ uuid: 'ws-a', clusterName: 'cluster-a' }, { uuid: 'ws-b', clusterName: 'cluster-b' }]
    tenant.workspacesByOrg['org-a'] = state.rows
    state.navigate = async () => { throw new Error('Navigation unavailable') }
    await api.enter(state.rows[1])
    assert.equal(api.navigationError.value.workspace.uuid, 'ws-b')
    state.rows = unavailable ? [unavailable] : []
    await api.retry()
    assert.equal(api.navigationError.value, null)
    await api.retryNavigation()
    assert.equal(navigations.length, 1)
  }
})

test('disambiguates duplicate workspace names case-insensitively with unique UUIDv7 trailing suffixes', async () => {
  const { api, state, tenant } = setup()
  state.org.initialWorkspacePending = false
  state.rows = [
    { uuid: '0194e1a3-4a19-7d50-8400-11223344a104', displayName: 'Sandbox', clusterName: 'cluster-1' },
    { uuid: '0194e1a3-6c04-7e60-8500-11223344b205', displayName: '  sandbox  ', clusterName: 'cluster-2' },
    { uuid: '0194e1a3-8e72-7f70-8600-112233445506', displayName: 'Production', clusterName: 'cluster-3' },
  ]
  tenant.workspacesByOrg['org-a'] = state.rows

  assert.equal(api.duplicateSuffixById.value.get('0194e1a3-4a19-7d50-8400-11223344a104'), '…44a104')
  assert.equal(api.duplicateSuffixById.value.get('0194e1a3-6c04-7e60-8500-11223344b205'), '…44b205')
  assert.equal(api.duplicateSuffixById.value.get('0194e1a3-8e72-7f70-8600-112233445506'), undefined)

  // When two duplicate names also collide on their last 6 characters, expand
  // the trailing suffix until every entry in the group is unique.
  state.rows = [
    { uuid: '0194e1a3-4a19-7d50-8400-1122aa445501', displayName: 'Staging', clusterName: 'cluster-1' },
    { uuid: '0194e1a3-6c04-7e60-8500-1122bb445501', displayName: 'STAGING', clusterName: 'cluster-2' },
  ]
  tenant.workspacesByOrg['org-a'] = state.rows
  assert.equal(api.duplicateSuffixById.value.get('0194e1a3-4a19-7d50-8400-1122aa445501'), '…aa445501')
  assert.equal(api.duplicateSuffixById.value.get('0194e1a3-6c04-7e60-8500-1122bb445501'), '…bb445501')
})

test('editing the workspace name clears createError without losing the draft', async () => {
  const { api, state } = setup()
  state.org.initialWorkspacePending = false
  await api.retry()
  api.name.value = 'Development'
  state.create = async () => { throw new Error('Workspace limit reached') }
  await api.create()
  assert.equal(api.createError.value, 'Workspace limit reached')

  api.name.value = 'Development 2'
  api.onNameInput()
  assert.equal(api.createError.value, '')
  assert.equal(api.name.value, 'Development 2')
})

test('derives context-aware headings for provisioning, empty admin, empty member, and populated states', async () => {
  const { api, state, tenant } = setup()
  await api.retry()
  assert.equal(api.pageHeading.value, 'Preparing your workspace')

  state.org = { ...state.org, initialWorkspacePending: false, role: 'admin' }
  await api.retry()
  assert.equal(api.pageHeading.value, 'Create a workspace')

  state.org = { ...state.org, role: 'member', workspaceCreation: 'admins' }
  await api.retry()
  assert.equal(api.pageHeading.value, 'No workspaces available')

  state.rows = [{ uuid: 'ws-a', displayName: 'Dev', clusterName: 'cluster-a' }]
  tenant.workspacesByOrg['org-a'] = state.rows
  assert.equal(api.pageHeading.value, 'Choose a workspace')
})

test('creating a workspace from a populated chooser pins polling to the created workspace until ready', async () => {
  const { api, state, tenant, timers, navigations } = setup()
  state.org = { ...state.org, initialWorkspacePending: false }
  const existing = { uuid: 'ws-existing', orgUUID: 'org-a', displayName: 'Existing', clusterName: 'cluster-existing' }
  const freshPreparing = { uuid: 'ws-fresh', orgUUID: 'org-a', displayName: 'Fresh' }
  state.rows = [existing]
  tenant.workspacesByOrg['org-a'] = state.rows

  state.create = async () => {
    state.rows = [existing, freshPreparing]
    return freshPreparing
  }
  api.name.value = 'Fresh'
  await api.create()

  // Poll 1: ws-fresh is still preparing — must wait and must not redirect to ws-existing.
  assert.deepEqual(navigations, [])
  assert.equal(api.waiting.value, true)
  assert.equal(timers.size, 1)

  // Poll 2: ws-fresh is still preparing — must keep pinning ws-fresh across polls.
  const [poll2] = [...timers.values()]
  timers.clear()
  poll2()
  await new Promise(resolve => setImmediate(resolve))
  assert.deepEqual(navigations, [])
  assert.equal(api.waiting.value, true)
  assert.equal(timers.size, 1)

  // Poll 3: ws-fresh becomes usable — must navigate specifically to ws-fresh.
  state.rows = [existing, { ...freshPreparing, clusterName: 'cluster-fresh' }]
  const [poll3] = [...timers.values()]
  timers.clear()
  poll3()
  await new Promise(resolve => setImmediate(resolve))
  assert.deepEqual(navigations.map(to => to.params.workspaceID), ['ws-fresh'])
  assert.equal(api.waiting.value, false)
  assert.equal(timers.size, 0)
})

test('creating a workspace does not silently redirect to an existing workspace if the refresh omits the new workspace', async () => {
  const { api, state, tenant, navigations } = setup()
  state.org = { ...state.org, initialWorkspacePending: false }
  const existing = { uuid: 'ws-existing', orgUUID: 'org-a', displayName: 'Existing', clusterName: 'cluster-existing' }
  state.rows = [existing]
  tenant.workspacesByOrg['org-a'] = state.rows

  state.create = async () => ({ uuid: 'ws-fresh', orgUUID: 'org-a', displayName: 'Fresh' })
  api.name.value = 'Fresh'
  await api.create()

  assert.deepEqual(navigations, [])
})
