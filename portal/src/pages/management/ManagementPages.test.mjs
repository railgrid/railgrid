// Renders the three management pages with their real scripts, templates,
// store and portalkit table, against a stubbed hub.
import assert from 'node:assert/strict'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { createServer } from 'vite'
import vue from '@vitejs/plugin-vue'
import { createSSRApp } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createMemoryHistory, createRouter } from 'vue-router'
import { createPinia, setActivePinia } from 'pinia'

const values = new Map()
globalThis.localStorage = {
  getItem: (key) => values.get(key) ?? null,
  setItem: (key, value) => values.set(key, String(value)),
  removeItem: (key) => values.delete(key),
  clear: () => values.clear(),
}
if (typeof globalThis.HTMLElement === 'undefined') globalThis.HTMLElement = class {}

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-management-pages'),
  configFile: false,
  logLevel: 'error',
  optimizeDeps: { noDiscovery: true },
  plugins: [vue()],
  root: new URL('../../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})
test.after(() => vite.close())
const load = async path => (await vite.ssrLoadModule(path)).default
const OrganizationsPage = await load('/src/pages/management/ManagementOrganizationsPage.vue')
const UsersPage = await load('/src/pages/management/ManagementUsersPage.vue')
const AddonsPage = await load('/src/pages/management/ManagementAddonsPage.vue')
const { useManagementResourcesStore } = await vite.ssrLoadModule('/src/stores/managementResources.ts')
const { confirmState, resolveConfirm } = await vite.ssrLoadModule('/src/portalkit/confirm.ts')
const { subscribeToasts, clearToasts } = await vite.ssrLoadModule('/src/portalkit/toast.ts')

const BASE = '/services/management'
const ORGS = `${BASE}/apis/tenants.railgrid.ai/v1alpha1/organizations`
const USERS = `${BASE}/apis/tenants.railgrid.ai/v1alpha1/users`
const ADDONS = `${BASE}/apis/extensions.railgrid.ai/v1alpha1/addons`
const workspacesOf = org => `${BASE}/clusters/${org}/apis/tenants.railgrid.ai/v1alpha1/workspaces`

const organizations = [
  {
    metadata: { name: 'org-acme', creationTimestamp: '2026-11-01T00:00:00Z' },
    spec: { displayName: 'Acme', workspaceCreation: 'admin' },
    status: { defaultWorkspace: 'ws-default', conditions: [{ type: 'Ready', status: 'True' }] },
  },
  {
    metadata: { name: 'org-alice' },
    spec: { displayName: 'Alice personal', personal: true },
    status: { conditions: [{ type: 'Ready', status: 'False', message: 'provisioning' }] },
  },
]

function list(kind, items) {
  return new Response(JSON.stringify({ kind, items }), { status: 200 })
}

// hub answers by URL (or "METHOD URL") and records every call.
function hub(routes) {
  const calls = []
  globalThis.fetch = async (url, init) => {
    const method = (init?.method ?? 'GET').toUpperCase()
    calls.push(method === 'GET' ? String(url) : `${method} ${String(url)}`)
    const handler = routes[`${method} ${String(url)}`] ?? routes[String(url)]
    return handler ? handler(init) : new Response('', { status: 404 })
  }
  return calls
}

function signIn() {
  values.clear()
  values.set('railgrid-auth', JSON.stringify({ idToken: 'bearer-1', expiresAt: 0, email: 'm@example.test', userId: 'm', clusterName: '' }))
  const pinia = createPinia()
  setActivePinia(pinia)
  return { pinia, store: useManagementResourcesStore() }
}

// render server-renders a page. created runs against the page's own setup
// state before it renders, the way a user's earlier interaction would have.
async function render(page, pinia, { url = '/management/x', created } = {}) {
  const app = createSSRApp(page)
  app.use(pinia)
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:p(.*)*', component: { render: () => null } }] })
  app.use(router)
  await router.push(url)
  await router.isReady()
  // The root component is the page under test.
  if (created) app.mixin({ created() { if (this.$.parent === null) created(this.$.setupState) } })
  const context = {}
  const html = await renderToString(app, context)
  return { html, teleports: Object.values(context.teleports ?? {}).join('') }
}

const count = html => /data-management-count[^>]*>([^<]*)</.exec(html)?.[1]

test('organizations: loaded rows show type, policy, readiness, UUID and a count', async () => {
  const { pinia, store } = signIn()
  hub({ [ORGS]: () => list('OrganizationList', organizations) })
  await store.loadOrganizations()
  const { html } = await render(OrganizationsPage, pinia)
  assert.match(html, /<h1 id="management-organizations-title"[^>]*>Organizations<\/h1>/)
  assert.equal(count(html), '2 organizations')
  assert.match(html, /Acme/)
  assert.match(html, /Alice personal/)
  assert.match(html, />Personal</)
  assert.match(html, />Shared</)
  assert.match(html, /Admins only/)
  assert.match(html, /All members/)
  assert.match(html, /Ready/)
  assert.match(html, /Not ready/)
  assert.match(html, /title="provisioning"/, 'why it is not ready is disclosed')
  assert.match(html, /<code class="k-copy-value__text[^"]*">org-acme<\/code>/, 'UUID is copyable')
  assert.match(html, /aria-label="Copy the UUID of Acme"/)
  assert.match(html, /<button[^>]*>\s*<svg[^>]*>[\s\S]*?Refresh/, 'a Refresh control in the header')
  assert.doesNotMatch(html, /\b(Delete|Create|Edit|Remove)\b/, 'read-only')
})

test('organizations: loading, empty and error states', async () => {
  let { pinia, store } = signIn()
  store.organizations.loading = true
  let page = await render(OrganizationsPage, pinia)
  assert.match(page.html, /data-loading-visual/)
  assert.doesNotMatch(page.html, /data-pending-hidden/, 'server output shows the loading state immediately')
  assert.match(page.teleports, /Loading organizations/)
  assert.equal(count(page.html), '', 'no count before the list is read')
  assert.match(page.html, /Refreshing…/)

  ;({ pinia, store } = signIn())
  hub({ [ORGS]: () => list('OrganizationList', []) })
  await store.loadOrganizations()
  page = await render(OrganizationsPage, pinia)
  assert.match(page.html, /No organizations on this platform yet\./)
  assert.equal(count(page.html), '0 organizations')

  ;({ pinia, store } = signIn())
  hub({ [ORGS]: () => new Response(JSON.stringify({ message: 'tenancy is down' }), { status: 500 }) })
  await store.loadOrganizations()
  page = await render(OrganizationsPage, pinia)
  assert.match(page.html, /class="k-table__error" role="alert"[\s\S]*tenancy is down[\s\S]*>Retry</)
})

test('organizations: a search in the URL narrows the rows and the count', async () => {
  const { pinia, store } = signIn()
  hub({ [ORGS]: () => list('OrganizationList', organizations) })
  await store.loadOrganizations()
  const { html } = await render(OrganizationsPage, pinia, { url: '/management/organizations?q=org-alice' })
  assert.equal(count(html), '1 of 2 organizations')
  assert.match(html, /Alice personal/)
  assert.doesNotMatch(html, />Acme</)
  assert.match(html, /value="org-alice"/, 'the search box shows the query')
})

test('organizations: workspaces are read only when a row is expanded', async () => {
  const { pinia, store } = signIn()
  const calls = hub({
    [ORGS]: () => list('OrganizationList', organizations),
    [workspacesOf('org-acme')]: () => list('WorkspaceList', [
      { metadata: { name: 'ws-default' }, spec: { displayName: 'default', type: 'Team' }, status: { phase: 'Ready', clusterName: 'c-123' } },
      { metadata: { name: 'ws-new' }, spec: { displayName: 'fresh' }, status: { phase: 'Provisioning' } },
    ]),
  })
  await store.loadOrganizations()
  let page = await render(OrganizationsPage, pinia)
  assert.deepEqual(calls, [ORGS], 'collapsed rows read nothing')
  assert.doesNotMatch(page.html, /k-table__detail-row/)
  assert.match(page.html, /<button class="k-table-action k-table-action--expand" type="button" aria-label="Show workspaces of Acme" aria-expanded="false"/)

  page = await render(OrganizationsPage, pinia, { created: state => state.toggle({ uuid: 'org-acme' }) })
  assert.deepEqual(calls, [ORGS, workspacesOf('org-acme')])
  assert.match(page.html, /aria-label="Hide workspaces of Acme" aria-expanded="true" aria-controls="[^"]*-org-acme"/)
  assert.match(page.html, /k-table__detail-row/)

  await store.loadWorkspaces('org-acme')
  page = await render(OrganizationsPage, pinia, { created: state => state.toggle({ uuid: 'org-acme' }) })
  assert.equal(calls.length, 2, 'expanding again reuses what was read')
  const detail = page.html.slice(page.html.indexOf('k-table__detail-row'))
  assert.match(detail, /aria-label="Workspaces of Acme"/)
  assert.match(detail, /default[\s\S]*Default/, 'the default workspace is marked')
  assert.match(detail, /ws-new/)
  assert.match(detail, /c-123/)
  assert.match(detail, /Provisioning/)
})

const users = [
  {
    metadata: { name: 'user-alice', creationTimestamp: '2026-11-01T00:00:00Z' },
    spec: { email: 'alice@example.test', name: 'Alice', rbacIdentity: 'oidc:alice', quota: { organizations: 5 } },
    status: { active: true, lastLogin: '2026-12-01T00:00:00Z', personalOrg: 'org-alice' },
  },
  { metadata: { name: 'static-admin' }, spec: { rbacIdentity: 'static:admin' }, status: {} },
  {
    metadata: { name: 'user-mgr', annotations: { 'management.railgrid.ai/manager': 'true' } },
    spec: { email: 'mgr@example.test', name: 'Manager', rbacIdentity: 'oidc:mgr' },
    status: { active: true },
  },
  {
    metadata: { name: 'user-going', deletionTimestamp: '2026-12-27T00:00:00Z' },
    spec: { email: 'going@example.test', name: 'Going', rbacIdentity: 'oidc:going' },
    status: { active: true },
  },
]

test('users: rows show email or a dash, quota or default, personal org link, deleting badge, and delete button gating', async () => {
  const { pinia, store } = signIn()
  hub({ [USERS]: () => list('UserList', users), [ORGS]: () => list('OrganizationList', organizations) })
  await Promise.all([store.loadUsers(), store.loadOrganizations()])
  const { html } = await render(UsersPage, pinia)
  assert.match(html, /<h1 id="management-users-title"[^>]*>Users<\/h1>/)
  assert.equal(count(html), '4 users')
  assert.match(html, /alice@example\.test/)
  assert.match(html, /—<span class="sr-only">No email<\/span>/, 'a static-token user has no email')
  assert.match(html, /oidc:alice/)
  assert.match(html, />\s*Active</)
  assert.match(html, />\s*Inactive</)
  assert.match(html, />\s*Deleting</)
  assert.match(html, />Never</)
  assert.match(html, /class="k-cell-mono">5</)
  assert.match(html, />Default</)
  assert.match(html, /href="\/management\/organizations\?q=org-alice"[^>]*>[\s\S]*?Alice personal/, 'personal organization by name, linked to its row')

  // Regular and static-token users have enabled Delete buttons.
  assert.match(html, /<button[^>]*aria-label="Delete alice@example\.test"[^>]*>/)
  assert.doesNotMatch(html, /<button[^>]*aria-label="Delete alice@example\.test"[^>]*disabled/)
  assert.match(html, /<button[^>]*aria-label="Delete static-admin"[^>]*>/)
  assert.doesNotMatch(html, /<button[^>]*aria-label="Delete static-admin"[^>]*disabled/)

  // Platform managers and already-deleting users have disabled Delete buttons with aria-label and title.
  assert.match(html, /<button[^>]*aria-label="Platform manager mgr@example\.test cannot be deleted here"[^>]*disabled[^>]*title="Platform manager mgr@example\.test cannot be deleted here"/)
  assert.match(html, /<button[^>]*aria-label="going@example\.test is already being deleted"[^>]*disabled[^>]*title="going@example\.test is already being deleted"/)
})

test('users: deleting a user confirms with typed verification, handles 403/409 errors, and refreshes on success', async () => {
  const { pinia, store } = signIn()
  const toasts = []
  const unsub = subscribeToasts(commands => {
    for (const c of commands) {
      if (!toasts.some(t => t.id === c.id)) toasts.push({ id: c.id, kind: c.kind, message: c.message })
    }
  })
  test.after(() => { unsub(); clearToasts('default') })

  let deleteResponder = () => new Response(JSON.stringify({ kind: 'Status', status: 'Success' }), { status: 200 })
  const calls = hub({
    [USERS]: () => list('UserList', users),
    [ORGS]: () => list('OrganizationList', organizations),
    [`DELETE ${USERS}/user-alice`]: () => deleteResponder(),
    [`DELETE ${USERS}/static-admin`]: () => deleteResponder(),
  })
  await Promise.all([store.loadUsers(), store.loadOrganizations()])

  let state
  await render(UsersPage, pinia, { created: s => { state = s } })
  const aliceRow = state.rows.find(r => r.name === 'user-alice')
  const staticRow = state.rows.find(r => r.name === 'static-admin')
  const mgrRow = state.rows.find(r => r.name === 'user-mgr')

  // Guard prevents deleting a manager row directly.
  await state.remove(mgrRow)
  assert.equal(confirmState.open, false)

  // Typed confirmation uses email when present and warns about permanent removal.
  calls.length = 0
  const cancelPending = state.remove(aliceRow)
  assert.equal(confirmState.open, true)
  assert.equal(confirmState.verificationText, 'alice@example.test')
  assert.equal(confirmState.danger, true)
  assert.equal(confirmState.confirmLabel, 'Delete')
  assert.match(confirmState.irreversibleMessage, /personal organization[\s\S]*workspaces[\s\S]*memberships/i)
  resolveConfirm(false)
  await cancelPending
  assert.deepEqual(calls, [], 'cancelling sends no DELETE')

  // Static-token user without email uses user name as verificationText.
  const staticPending = state.remove(staticRow)
  assert.equal(confirmState.verificationText, 'static-admin')
  resolveConfirm(false)
  await staticPending

  // 409 Conflict surfaces server message as error toast without refreshing lists.
  deleteResponder = () => new Response(JSON.stringify({
    kind: 'Status',
    message: 'user is the sole admin of organization "Acme"; add another admin or delete the organization first',
  }), { status: 409 })
  calls.length = 0
  const conflictPending = state.remove(aliceRow)
  resolveConfirm(true)
  await conflictPending
  assert.deepEqual(calls, [`DELETE ${USERS}/user-alice`])
  assert.equal(toasts.at(-1).kind, 'error')
  assert.match(toasts.at(-1).message, /sole admin of organization "Acme"/)

  // 403 Forbidden surfaces server message as error toast.
  deleteResponder = () => new Response(JSON.stringify({
    kind: 'Status',
    message: 'platform manager accounts cannot be deleted here',
  }), { status: 403 })
  calls.length = 0
  const forbiddenPending = state.remove(aliceRow)
  resolveConfirm(true)
  await forbiddenPending
  assert.deepEqual(calls, [`DELETE ${USERS}/user-alice`])
  assert.equal(toasts.at(-1).kind, 'error')
  assert.match(toasts.at(-1).message, /platform manager accounts cannot be deleted here/)

  // 200 OK shows confirmation toast and refreshes both users and organizations.
  deleteResponder = () => new Response(JSON.stringify({ kind: 'Status', status: 'Success' }), { status: 200 })
  calls.length = 0
  const okPending = state.remove(aliceRow)
  resolveConfirm(true)
  await okPending
  assert.equal(calls[0], `DELETE ${USERS}/user-alice`)
  assert.ok(calls.includes(USERS), 'refreshes users list')
  assert.ok(calls.includes(ORGS), 'refreshes organizations list')
  assert.equal(toasts.at(-1).kind, 'ok')
  assert.equal(toasts.at(-1).message, 'alice@example.test is being deleted.')
})

test('users: the search narrows rows and count; empty and error states', async () => {
  let { pinia, store } = signIn()
  hub({ [USERS]: () => list('UserList', users) })
  await store.loadUsers()
  let page = await render(UsersPage, pinia, { created: state => { state.query = 'static' } })
  assert.equal(count(page.html), '1 of 4 users')
  assert.match(page.html, /static:admin/)
  assert.doesNotMatch(page.html, /alice@example\.test/)

  page = await render(UsersPage, pinia, { created: state => { state.query = 'nobody' } })
  assert.equal(count(page.html), '0 of 4 users')
  assert.match(page.html, /No users match your search\./)

  ;({ pinia, store } = signIn())
  hub({ [USERS]: () => list('UserList', []) })
  await store.loadUsers()
  page = await render(UsersPage, pinia)
  assert.match(page.html, /No users on this platform yet\./)

  ;({ pinia, store } = signIn())
  hub({ [USERS]: () => new Response('', { status: 403 }) })
  await store.loadUsers()
  page = await render(UsersPage, pinia)
  assert.match(page.html, /role="alert"[\s\S]*Only platform managers[\s\S]*>Retry</)
})

const addons = [
  {
    metadata: { name: 'reports', annotations: { 'management.railgrid.ai/organization': 'org-acme', 'management.railgrid.ai/workspace': 'ws-1', 'management.railgrid.ai/bindings': '4' } },
    spec: { displayName: 'Reports', description: 'Weekly reports', export: { name: 'reports.example.test' } },
  },
  {
    metadata: { name: 'reports', annotations: { 'management.railgrid.ai/organization': 'org-gone', 'management.railgrid.ai/workspace': 'ws-2' } },
    spec: { displayName: 'Reports fork' },
  },
  { metadata: { name: 'edges', annotations: { 'management.railgrid.ai/bindings': '0' } }, spec: { displayName: 'Edges' } },
]

test('add-ons: owner resolves to a name, a UUID or Platform, and bindings show only when counted', async () => {
  const { pinia, store } = signIn()
  hub({ [ADDONS]: () => list('AddonList', addons), [ORGS]: () => list('OrganizationList', organizations) })
  await Promise.all([store.loadAddons(), store.loadOrganizations()])
  const { html } = await render(AddonsPage, pinia)
  assert.match(html, /<h1 id="management-addons-title"[^>]*>Add-ons<\/h1>/)
  assert.equal(count(html), '3 add-ons', 'repeated names are separate rows')
  assert.match(html, /title="org-acme">Acme</)
  assert.match(html, /class="k-cell-mono">org-gone</, 'an unknown organization shows its UUID')
  assert.match(html, />Platform</)
  assert.match(html, /class="k-cell-mono">4</)
  assert.match(html, /class="k-cell-mono">0</, 'a served zero is a count')
  assert.match(html, /—<span class="sr-only">Not reported<\/span>/, 'an absent count is not zero')
  assert.match(html, /reports\.example\.test/)
  assert.match(html, /Weekly reports/)
  assert.doesNotMatch(html, /provider/i, 'add-ons are never called providers')
})

test('add-ons: owner before organizations load, search, empty and error', async () => {
  let { pinia, store } = signIn()
  hub({ [ADDONS]: () => list('AddonList', addons) })
  await store.loadAddons()
  let page = await render(AddonsPage, pinia)
  assert.match(page.html, /class="k-cell-mono">org-acme</, 'the UUID until organizations are known')

  page = await render(AddonsPage, pinia, { created: state => { state.query = 'platform' } })
  assert.equal(count(page.html), '1 of 3 add-ons')
  assert.match(page.html, />Edges</)

  ;({ pinia, store } = signIn())
  hub({ [ADDONS]: () => list('AddonList', []) })
  await store.loadAddons()
  page = await render(AddonsPage, pinia)
  assert.match(page.html, /No add-ons on this platform yet\./)

  ;({ pinia, store } = signIn())
  globalThis.fetch = async () => { throw new TypeError('offline') }
  await store.loadAddons()
  page = await render(AddonsPage, pinia)
  assert.match(page.html, /role="alert"[\s\S]*Could not reach the hub[\s\S]*>Retry</)
})

test('routes: every section has its page', async () => {
  const { routes } = await vite.ssrLoadModule('/src/router/routes.ts')
  const management = routes.find(route => route.path === '/management')
  const pageOf = async path => (await management.children.find(child => child.path === path).component()).default
  assert.equal(await pageOf('addons'), AddonsPage)
  assert.equal(await pageOf('organizations'), OrganizationsPage)
  assert.equal(await pageOf('users'), UsersPage)
  assert.equal(await pageOf('services'), await load('/src/pages/management/ManagementServicesPage.vue'))
  assert.equal(await pageOf('seeds'), await load('/src/pages/management/ManagementSeedsPage.vue'))
  assert.equal(await pageOf('metering'), await load('/src/pages/management/ManagementMeteringPage.vue'))
  for (const child of management.children.filter(child => child.path)) {
    assert.equal(child.meta.managementSection.path, child.path, 'metadata still comes from managementSections')
  }
})
