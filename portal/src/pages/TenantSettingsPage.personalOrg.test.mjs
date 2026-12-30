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

const originalLocalStorage = globalThis.localStorage
const originalFetch = globalThis.fetch
const originalDocument = globalThis.document
const fetchURLs = []
const values = new Map()
globalThis.localStorage = {
  getItem: (key) => values.get(key) ?? null,
  setItem: (key, value) => values.set(key, String(value)),
  removeItem: (key) => values.delete(key),
  clear: () => values.clear(),
}
globalThis.fetch = async (input) => {
  fetchURLs.push(String(input))
  return new Response(JSON.stringify({ items: [] }), {
    status: 200,
    headers: { 'content-type': 'application/json' },
  })
}
globalThis.document = {
  activeElement: null,
  body: null,
  documentElement: {
    classList: { toggle() {}, add() {}, remove() {} },
    style: { colorScheme: 'light' },
  },
  querySelector: () => null,
  getElementById: () => null,
  addEventListener() {},
  removeEventListener() {},
}

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-tenant-settings-personal'),
  configFile: false,
  logLevel: 'error',
  optimizeDeps: { noDiscovery: true },
  plugins: [vue()],
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})
test.after(async () => {
  await vite.close()
  if (originalLocalStorage === undefined) delete globalThis.localStorage
  else globalThis.localStorage = originalLocalStorage
  if (originalFetch === undefined) delete globalThis.fetch
  else globalThis.fetch = originalFetch
  if (originalDocument === undefined) delete globalThis.document
  else globalThis.document = originalDocument
})

const TenantSettingsPage = (await vite.ssrLoadModule('/src/pages/TenantSettingsPage.vue')).default
const { useTenantStore } = await vite.ssrLoadModule('/src/stores/tenant.ts')

const personalOrg = {
  uuid: 'org-personal',
  displayName: "Alice's personal",
  personal: true,
  role: 'admin',
  createdAt: '2026-10-14T00:00:00Z',
}
const sharedOrg = {
  uuid: 'org-shared',
  displayName: 'Acme Engineering',
  personal: false,
  role: 'admin',
  createdAt: '2026-11-02T00:00:00Z',
}

async function renderSettings({ orgs, activeOrg, section }) {
  values.clear()
  fetchURLs.length = 0
  const pinia = createPinia()
  setActivePinia(pinia)
  const tenant = useTenantStore()
  const ws = {
    uuid: 'ws-default',
    orgUUID: activeOrg.uuid,
    displayName: 'default',
    clusterName: 'c-default',
    role: 'admin',
  }
  tenant.orgs = orgs
  tenant.orgListLoaded = true
  tenant.orgLoadState = 'ready'
  tenant.orgUUID = activeOrg.uuid
  tenant.workspaceMode = section === 'workspaces' ? 'workspace' : 'organization'
  tenant.workspaceUUID = section === 'workspaces' ? ws.uuid : null
  tenant.workspacesByOrg = { [activeOrg.uuid]: [ws] }
  tenant.workspaceLoadStateByOrg = { [activeOrg.uuid]: 'ready' }

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/:orgID/settings/organizations', name: 'settings-organizations', component: TenantSettingsPage },
      { path: '/:orgID/settings/organizations/members', name: 'settings-organization-members-org', component: TenantSettingsPage },
      { path: '/:orgID/:wsID/settings/workspaces', name: 'settings-workspaces', component: TenantSettingsPage },
      { path: '/:orgID/:wsID/settings/workspaces/members', name: 'settings-workspace-members', component: TenantSettingsPage },
      { path: '/:pathMatch(.*)*', component: { render: () => null } },
    ],
  })
  const path = section === 'workspaces'
    ? `/${activeOrg.uuid}/${ws.uuid}/settings/workspaces/members`
    : `/${activeOrg.uuid}/settings/organizations/members`
  await router.push(path)
  await router.isReady()

  const app = createSSRApp(TenantSettingsPage)
  app.use(pinia)
  app.use(router)
  app.mixin({
    created() {
      if (this.$.parent === null && this.$.setupState) {
        this.$.setupState.scopedOrgUUID = activeOrg.uuid
        this.$.setupState.workspaceListLoading = false
        this.$.setupState.workspaceListError = null
      }
    },
  })
  return renderToString(app)
}

function sectionHtml(html, id) {
  const start = html.indexOf(`id="${id}"`)
  assert.ok(start >= 0, `expected section #${id}`)
  const end = html.indexOf('</section>', start)
  assert.ok(end > start, `expected closing </section> for #${id}`)
  return html.slice(start, end)
}

test('personal org without shared orgs hides Add member and MemberList and shows Create org only', async () => {
  for (const [section, id, from, title] of [
    ['organizations', 'organization-members', '/org-personal/settings/organizations/members', 'Personal organizations are for one person'],
    ['workspaces', 'workspace-members', '/org-personal/ws-default/settings/workspaces/members', 'This workspace is private to you'],
  ]) {
    const html = await renderSettings({ orgs: [personalOrg], activeOrg: personalOrg, section })
    const members = sectionHtml(html, id)
    assert.match(members, new RegExp(title))
    assert.doesNotMatch(members, /Add member/)
    assert.doesNotMatch(members, /data-resource-table/)
    assert.match(members, new RegExp(`href="/organizations/new\\?from=${from}"[^>]*>[\\s\\S]*?Create organization`))
    assert.doesNotMatch(members, /Switch organization/)
    assert.deepEqual(fetchURLs.filter((url) => url.includes('/memberships')), [])
  }
})

test('personal org with shared orgs shows both Create and Switch organization CTAs', async () => {
  for (const [section, id, from] of [
    ['organizations', 'organization-members', '/org-personal/settings/organizations/members'],
    ['workspaces', 'workspace-members', '/org-personal/ws-default/settings/workspaces/members'],
  ]) {
    const html = await renderSettings({ orgs: [personalOrg, sharedOrg], activeOrg: personalOrg, section })
    const members = sectionHtml(html, id)
    assert.doesNotMatch(members, /Add member/)
    assert.doesNotMatch(members, /data-resource-table/)
    assert.match(members, new RegExp(`href="/organizations/new\\?from=${from}"[^>]*>[\\s\\S]*?Create organization`))
    assert.match(members, new RegExp(`href="/organizations\\?from=${from}"[^>]*>[\\s\\S]*?Switch organization`))
    assert.deepEqual(fetchURLs.filter((url) => url.includes('/memberships')), [])
  }
})

test('shared org keeps Add member and MemberList without personal org notice', async () => {
  for (const [section, id] of [
    ['organizations', 'organization-members'],
    ['workspaces', 'workspace-members'],
  ]) {
    const html = await renderSettings({ orgs: [personalOrg, sharedOrg], activeOrg: sharedOrg, section })
    const members = sectionHtml(html, id)
    assert.match(members, /Add member/)
    assert.match(members, /data-resource-table/)
    assert.doesNotMatch(members, /Personal organizations are for one person/)
    assert.doesNotMatch(members, /This workspace is private to you/)
  }
})
