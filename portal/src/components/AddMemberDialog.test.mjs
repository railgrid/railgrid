import assert from 'node:assert/strict'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { createServer } from 'vite'
import vue from '@vitejs/plugin-vue'
import { createSSRApp } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createMemoryHistory, createRouter } from 'vue-router'
import { createPinia } from 'pinia'

const originalDocument = globalThis.document
const originalLocalStorage = globalThis.localStorage
const originalFetch = globalThis.fetch
const originalHTMLElement = globalThis.HTMLElement
const values = new Map()
globalThis.HTMLElement = class HTMLElement {}
globalThis.localStorage = {
  getItem: (key) => values.get(key) ?? null,
  setItem: (key, value) => values.set(key, String(value)),
  removeItem: (key) => values.delete(key),
  clear: () => values.clear(),
}
globalThis.fetch = async () => new Response(JSON.stringify({ items: [] }), {
  status: 200,
  headers: { 'content-type': 'application/json' },
})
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
  cacheDir: join(tmpdir(), 'railgrid-vite-add-member-dialog'),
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
  if (originalHTMLElement === undefined) delete globalThis.HTMLElement
  else globalThis.HTMLElement = originalHTMLElement
})

const AddMemberDialog = (await vite.ssrLoadModule('/src/components/AddMemberDialog.vue')).default

async function renderDialog(props) {
  values.clear()
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:pathMatch(.*)*', component: { render: () => null } }],
  })
  await router.push('/org-a/settings/organizations')
  await router.isReady()
  const app = createSSRApp(AddMemberDialog, {
    members: [],
    scope: 'organization',
    scopeName: 'Acme',
    organizationName: 'Acme',
    add: async () => false,
    ...props,
  })
  app.use(createPinia())
  app.use(router)
  const ctx = {}
  const html = await renderToString(app, ctx)
  return `${html}\n${ctx.teleports?.body ?? ''}`
}

test('AddMemberDialog renders Review plans link for org admins when planLimitReached is true', async () => {
  const html = await renderDialog({
    canManageOrganization: true,
    planLimitReached: true,
    reviewPlansPath: { path: '/org-a/settings/organizations', query: { panel: 'billing', review: '1' } },
  })
  assert.match(html, /href="\/org-a\/settings\/organizations\?panel=billing&amp;review=1"[^>]*>[\s\S]*?Review plans/)
  assert.doesNotMatch(html, /An organization admin can move/)
})

test('AddMemberDialog renders admin hint for non-admins when planLimitReached is true', async () => {
  const html = await renderDialog({
    canManageOrganization: false,
    planLimitReached: true,
    reviewPlansPath: { path: '/org-a/settings/organizations', query: { panel: 'billing', review: '1' } },
  })
  assert.match(html, /An organization admin can move Acme to a larger plan\./)
  assert.doesNotMatch(html, /Review plans/)
})

test('AddMemberDialog omits plan-limit upgrade prompt when planLimitReached is false', async () => {
  const html = await renderDialog({
    canManageOrganization: true,
    planLimitReached: false,
    reviewPlansPath: { path: '/org-a/settings/organizations', query: { panel: 'billing', review: '1' } },
  })
  assert.doesNotMatch(html, /Review plans/)
  assert.doesNotMatch(html, /An organization admin can move/)
})

test('AddMemberDialog never shows the non-admin hint to an org admin without reviewPlansPath', async () => {
  const html = await renderDialog({
    canManageOrganization: true,
    planLimitReached: true,
  })
  assert.doesNotMatch(html, /Review plans/)
  assert.doesNotMatch(html, /An organization admin can move/)
})
