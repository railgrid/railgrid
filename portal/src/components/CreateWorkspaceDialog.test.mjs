import assert from 'node:assert/strict'
import test from 'node:test'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import { computed, reactive, ref } from 'vue'

const source = readFileSync(new URL('./CreateWorkspaceDialog.vue', import.meta.url), 'utf8')
const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)[1]
const code = ts.transpileModule(script.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

// The real tenancy API module, so the requests and the object-to-row
// conversion under test are the ones the component ships with.
const tenancySource = readFileSync(new URL('../lib/tenancyApi.ts', import.meta.url), 'utf8')
const tenancyModule = { exports: {} }
new Function('module', 'exports', 'TENANCY_API', ts.transpileModule(tenancySource.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2020, module: ts.ModuleKind.CommonJS },
}).outputText)(tenancyModule, tenancyModule.exports, '/services/tenancy')
const tenancyApi = tenancyModule.exports
const WORKSPACES = '/services/tenancy/clusters/org-a/apis/tenants.railgrid.ai/v1alpha1/workspaces'

// The Workspace object the hub serves for a row.
function workspaceObject(row) {
  return {
    apiVersion: 'tenants.railgrid.ai/v1alpha1', kind: 'Workspace',
    metadata: { name: row.uuid },
    spec: { displayName: row.displayName },
    status: row.clusterName ? { phase: 'Ready', clusterName: row.clusterName } : { phase: 'Provisioning' },
  }
}

function setup() {
  let dispose, orgChange
  let now = 0
  const timers = new Map()
  const navigations = []
  const route = ref({ fullPath: '/org-a/old/' })
  const auth = reactive({ token: 'test-session', user: { userId: 'alice' } })
  const state = { creates: 0, reads: [], rows: [], status: 'ready', creation: null, closed: 0, fetch: null }
  const created = { uuid: 'new', orgUUID: 'org-a', displayName: 'New workspace' }
  const tenant = reactive({
    orgUUID: 'org-a', workspaceUUID: 'old', orgLoadState: 'ready', orgError: null,
    activeOrg: { uuid: 'org-a', displayName: 'Team', role: 'admin' },
    workspacesByOrg: {}, workspaceLoadStateByOrg: {},
    async fetchWorkspaces(org, options) {
      assert.equal(options.selectDefault, false)
      if (state.fetch) await state.fetch()
      this.workspacesByOrg[org] = state.rows
      this.workspaceLoadStateByOrg[org] = state.status
    },
    beginWorkspaceTransition: () => 1, endWorkspaceTransition() {},
  })
  const api = runInNewContext(`${code}\n({ submit, checkReady, close, name, busy, created, error, timedOut, canCreate, planLimitReached, reviewPlans })`, {
    ...tenancyApi,
    billingSettingsLocation: (org, meter) => ({ path: `/${org}/settings/organizations`, query: { panel: 'billing', review: '1', meter } }),
    authFetch: async (url, options = {}) => {
      // Scope is the URL alone: the operating workspace is deliberately still
      // "old" during preparation, and no tenant header may select another.
      const headers = new Headers(options.headers)
      assert.equal(headers.get('X-Railgrid-Org'), null)
      assert.equal(headers.get('X-Railgrid-Workspace'), null)
      if (options.method === 'POST') {
        assert.equal(url, WORKSPACES)
        assert.equal(headers.get('Content-Type'), 'application/json')
        const body = JSON.parse(options.body)
        assert.equal(body.apiVersion, 'tenants.railgrid.ai/v1alpha1')
        assert.equal(body.kind, 'Workspace')
        assert.equal(body.metadata.name, undefined)
        state.creates++
        state.createArgs = { name: body.spec.displayName }
        const result = state.creation ? await state.creation() : workspaceObject(created)
        return new Response(JSON.stringify(result), { status: state.createStatus || 201 })
      }
      assert.equal(options.method, undefined)
      assert.equal(url, `${WORKSPACES}/new`)
      state.reads.push(url)
      if (state.fetch) await state.fetch()
      const row = state.rows.find(row => row.uuid === 'new') || created
      return new Response(JSON.stringify(state.readError || workspaceObject(row)), { status: state.readStatus || (state.status === 'ready' ? 200 : 503) })
    },
    computed, ref, Error, useAuthStore: () => auth, useId: () => 'dialog', useTenantStore: () => tenant,
    useRouter: () => ({ currentRoute: route, async push(to) { navigations.push(to); if (to.params) tenant.workspaceUUID = to.params.workspaceID } }),
    defineEmits: () => () => { state.closed++ }, defineProps: () => ({}),
    isWorkspaceUsable: row => !!row?.clusterName,
    watch: (_source, callback) => { orgChange = callback },
    onMounted() {}, onBeforeUnmount: callback => { dispose = callback },
    setTimeout: callback => { const id = Symbol(); timers.set(id, callback); return id },
    clearTimeout: id => timers.delete(id), Date: { now: () => now },
  })
  api.name.value = '  Development  '
  return { api, state, tenant, created, navigations, timers, route, auth, dispose: () => dispose(), changeOrg: () => orgChange(), advance: ms => { now += ms } }
}

test('creation preserves current context until the exact new workspace is usable', async () => {
  const { api, state, tenant, created, navigations } = setup()
  state.rows = [{ uuid: 'old', clusterName: 'old-cluster' }, created]
  await api.submit()
  assert.equal(tenant.workspaceUUID, 'old')
  assert.equal(navigations.length, 0)
  assert.equal(state.createArgs.name, 'Development')
  assert.equal(tenant.workspaceLoadStateByOrg['org-a'], undefined)
  state.rows = [...state.rows, { ...created, uuid: 'other', clusterName: 'other-cluster' }]
  await api.checkReady()
  assert.equal(navigations.length, 0)
  state.rows = [{ ...created, clusterName: 'new-cluster' }]
  await api.checkReady()
  assert.equal(navigations[0].params.workspaceID, 'new')
  assert.equal(state.closed, 1)
})

test('readiness addresses the new workspace while preserving the current operating context', async () => {
  const { api, state, tenant, created, navigations } = setup()
  state.rows = [{ ...created, clusterName: 'new-cluster' }]
  state.fetch = () => { assert.equal(tenant.workspaceUUID, 'old') }
  await api.submit()
  assert.equal(api.error.value, '')
  assert.deepEqual(state.reads, [`${WORKSPACES}/new`])
  assert.equal(navigations.length, 1)
  assert.equal(navigations[0].params.workspaceID, 'new')
  assert.equal(tenant.workspaceUUID, 'new')
  assert.equal(state.closed, 1)
})

test('duplicate submits do not create twice and readiness retries never repeat creation', async () => {
  const { api, state, advance } = setup()
  let resolve
  state.creation = () => new Promise(done => { resolve = done })
  const first = api.submit()
  await api.submit()
  assert.equal(state.creates, 1)
  resolve(workspaceObject({ uuid: 'new' }))
  await first
  advance(60_000)
  await api.checkReady()
  assert.equal(api.timedOut.value, true)
  assert.equal(api.busy.value, false)
  await api.submit()
  assert.equal(state.creates, 1)
})

test('readiness failures retain the created workspace and provide a safe retry', async () => {
  const { api, state, created, navigations } = setup()
  state.status = 'error'
  await api.submit()
  assert.match(api.error.value, /created.*readiness/)
  assert.equal(api.busy.value, false)
  state.status = 'ready'
  state.rows = [{ ...created, clusterName: 'ready' }]
  await api.submit()
  assert.equal(state.creates, 1)
  assert.equal(navigations.length, 1)
})

test('readiness contract errors show the server reason without retrying or creating again', async () => {
  const { api, state, tenant, timers } = setup()
  state.readStatus = 400
  state.readError = { kind: 'Status', status: 'Failure', reason: 'BadRequest', code: 400, message: 'The workspace name is not valid.' }
  await api.submit()
  assert.match(api.error.value, /HTTP 400/)
  assert.match(api.error.value, /The workspace name is not valid/)
  assert.equal(api.created.value.uuid, 'new')
  assert.equal(tenant.workspaceUUID, 'old')
  assert.equal(tenant.error, undefined)
  assert.equal(state.creates, 1)
  assert.equal(state.reads.length, 1)
  assert.equal(timers.size, 0)
  assert.equal(api.busy.value, false)
})

test('closing or changing organization fences late creation and readiness responses', async () => {
  for (const stage of ['creation', 'readiness']) {
    for (const action of ['close', 'dispose', 'changeOrg', 'changeRoute', 'changeSession']) {
      const env = setup()
      let resolve
      if (stage === 'creation') env.state.creation = () => new Promise(done => { resolve = done })
      else env.state.fetch = () => new Promise(done => { resolve = done })
      env.state.rows = [{ ...env.created, clusterName: 'ready' }]
      const pending = env.api.submit()
      for (let turn = 0; !resolve && turn < 100; turn++) await Promise.resolve()
      assert.equal(typeof resolve, 'function', `${stage}/${action}: request did not reach the deferred response`)
      if (action === 'close') env.api.close()
      else if (action === 'dispose') env.dispose()
      else if (action === 'changeOrg') { env.tenant.orgUUID = 'org-b'; env.changeOrg() }
      else if (action === 'changeRoute') { env.route.value.fullPath = '/org-a/another/'; env.changeOrg() }
      else { env.auth.token = 'another-session'; env.changeOrg() }
      resolve(workspaceObject(env.created))
      await pending
      assert.equal(env.navigations.length, 0, `${stage}/${action}`)
      assert.equal(env.timers.size, 0, `${stage}/${action}`)
    }
  }
})

test('permissions and empty names guard submission', async () => {
  const { api, tenant, state } = setup()
  tenant.activeOrg.role = 'member'
  await api.submit()
  assert.equal(state.creates, 0)
  tenant.activeOrg.workspaceCreation = 'members'
  api.name.value = '  '
  await api.submit()
  assert.equal(state.creates, 0)
})

const modalDialogSource = readFileSync(new URL('../portalkit/ModalDialog.vue', import.meta.url), 'utf8')

test('native modal provides protected focus, label, cancel and an announced error', () => {
  assert.match(source, /<ModalDialog/)
  assert.match(modalDialogSource, /<dialog/)
  assert.match(modalDialogSource, /dialogRef\.value\.showModal\(\)/)
  assert.match(modalDialogSource, /@cancel="onCancel"/)
  assert.match(modalDialogSource, /:aria-labelledby=/)
  assert.match(source, /autofocus/)
  assert.match(source, /role="alert"/)
})

test('POST failures stay local and preserve the draft for retry', async () => {
  const { api, state, tenant } = setup()
  state.createStatus = 403
  state.creation = () => ({ kind: 'Status', status: 'Failure', reason: 'Forbidden', code: 403, message: 'Only organization admins can create workspaces.' })
  await api.submit()
  assert.match(api.error.value, /Only organization admins/)
  assert.equal(api.name.value, '  Development  ')
  assert.equal(api.busy.value, false)
  assert.equal(tenant.error, undefined)
  api.close()
  assert.equal(tenant.error, undefined)
})

test('closing during creation keeps the returned workspace in the picker without switching', async () => {
  const { api, state, tenant, created, navigations } = setup()
  let resolve
  state.creation = () => new Promise(done => { resolve = done })
  const pending = api.submit()
  api.close()
  resolve(workspaceObject(created))
  await pending
  assert.equal(tenant.workspacesByOrg['org-a'][0].uuid, 'new')
  assert.equal(tenant.workspaceUUID, 'old')
  assert.equal(navigations.length, 0)
})

test('a create refused by the plan shows the hub\'s sentence and leads to the plans; other refusals do not', async () => {
  const { api, state, navigations } = setup()
  state.createStatus = 409
  state.creation = () => ({
    kind: 'Status', status: 'Failure', code: 409, reason: 'QuotaExceeded', details: { kind: 'workspaces' },
    message: 'this organization has reached the workspaces limit of its plan (3); delete one, or move the organization to a larger plan',
  })
  await api.submit()
  assert.match(api.error.value, /reached the workspaces limit of its plan \(3\)/)
  assert.equal(api.planLimitReached.value, true)
  assert.equal(api.busy.value, false)
  api.reviewPlans()
  assert.deepEqual(navigations[0], { path: '/org-a/settings/organizations', query: { panel: 'billing', review: '1', meter: 'workspaces' } })

  state.creation = () => ({ kind: 'Status', status: 'Failure', code: 409, reason: 'AlreadyExists', message: 'a workspace of that name exists' })
  await api.submit()
  assert.equal(api.error.value, 'a workspace of that name exists')
  assert.equal(api.planLimitReached.value, false, 'a retry that fails differently withdraws the offer')
})

test('only an organization admin is offered the plans', () => {
  assert.match(source, /<button v-if="orgAdmin"[^>]*@click="reviewPlans">/)
  assert.match(source, /<p v-else[^>]*>An organization admin can move/)
})
