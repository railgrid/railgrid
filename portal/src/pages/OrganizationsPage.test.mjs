// Renders OrganizationsPage and ResourceTimestamp through Vite SSR to verify
// inline non-interactive timestamp rendering and nested-button avoidance.
import assert from 'node:assert/strict'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { createServer } from 'vite'
import vue from '@vitejs/plugin-vue'
import { createSSRApp, h } from 'vue'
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

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-organizations-page'),
  configFile: false,
  logLevel: 'error',
  optimizeDeps: { noDiscovery: true },
  plugins: [vue()],
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})
test.after(() => vite.close())

const OrganizationsPage = (await vite.ssrLoadModule('/src/pages/OrganizationsPage.vue')).default
const ResourceTimestamp = (await vite.ssrLoadModule('/src/portalkit/ResourceTimestamp.vue')).default
const { useTenantStore } = await vite.ssrLoadModule('/src/stores/tenant.ts')

function setupPinia(orgs) {
  values.clear()
  const pinia = createPinia()
  setActivePinia(pinia)
  const tenant = useTenantStore()
  tenant.orgs = orgs
  return pinia
}

async function renderPage(orgs) {
  const pinia = setupPinia(orgs)
  const app = createSSRApp(OrganizationsPage)
  app.use(pinia)
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:p(.*)*', component: { render: () => null } }],
  })
  app.use(router)
  await router.push('/organizations')
  await router.isReady()
  app.mixin({
    created() {
      if (this.$.parent === null && this.$.setupState) {
        this.$.setupState.loaded = true
        this.$.setupState.loading = false
      }
    },
  })
  return renderToString(app)
}

function extractOrgListButtons(html) {
  const listMatch = html.match(/<ul[^>]*aria-label="Organizations"[^>]*>([\s\S]*?)<\/ul>/)
  assert.ok(listMatch, 'expected Organizations list')
  const listHtml = listMatch[1]
  // Split at each <li and inspect button tag balance inside it.
  const items = listHtml.split('<li').slice(1)
  return items.map((item) => {
    const opens = (item.match(/<button\b/g) ?? []).length
    const closes = (item.match(/<\/button>/g) ?? []).length
    return { item, opens, closes }
  })
}

test('OrganizationsPage renders static non-mono created timestamp without nested button', async () => {
  const createdAt = new Date(Date.now() - 6 * 24 * 60 * 60 * 1000).toISOString()
  const html = await renderPage([
    {
      uuid: 'org-personal',
      displayName: "Craig D Wilhite's personal",
      personal: true,
      role: 'admin',
      createdAt,
    },
    {
      uuid: 'org-shared',
      displayName: 'Railgrid',
      personal: false,
      role: 'member',
      createdAt,
    },
  ])

  const items = extractOrgListButtons(html)
  assert.equal(items.length, 2)
  for (const { item, opens, closes } of items) {
    assert.equal(opens, 1, 'org row must contain exactly one <button> (no nested button)')
    assert.equal(closes, 1, 'org row must close exactly one <button>')
    assert.match(
      item,
      /Created <time class="k-resource-timestamp k-resource-timestamp--static" datetime="[^"]+" title="Organization created: [^"]+">[^<]+<\/time>/,
    )
    assert.doesNotMatch(item, /k-cell-mono/, 'org row metadata timestamp must not use k-cell-mono')
  }
})

test('OrganizationsPage omits Created segment when createdAt is empty or invalid', async () => {
  const html = await renderPage([
    { uuid: 'org-empty', displayName: 'No Date Org', personal: true, role: 'admin', createdAt: '' },
    { uuid: 'org-missing', displayName: 'Missing Date Org', personal: false, role: 'member' },
    { uuid: 'org-invalid', displayName: 'Invalid Date Org', personal: false, role: 'admin', createdAt: 'not-a-date' },
  ])

  const items = extractOrgListButtons(html)
  assert.equal(items.length, 3)
  for (const { item, opens, closes } of items) {
    assert.equal(opens, 1)
    assert.equal(closes, 1)
    assert.doesNotMatch(item, /Created\b/)
    assert.doesNotMatch(item, /k-resource-timestamp/)
  }
})

test('ResourceTimestamp defaults to interactive mono button and supports static non-mono mode', async () => {
  const value = '2026-12-12T12:00:00Z'

  const defaultHtml = await renderToString(createSSRApp({
    render: () => h(ResourceTimestamp, { value, label: 'Created' }),
  }))
  assert.match(defaultHtml, /<button[^>]*class="k-resource-timestamp__button"/)
  const defaultTime = defaultHtml.match(/<time\b([^>]*)>/)
  assert.ok(defaultTime, 'expected <time> element')
  assert.match(defaultTime[1], /\bdatetime="2026-12-12T12:00:00\.000Z"/)
  assert.match(defaultTime[1], /\bclass="[^"]*\bk-resource-timestamp__time\b[^"]*"/)
  assert.match(defaultTime[1], /\bclass="[^"]*\bk-cell-mono\b[^"]*"/)

  const staticHtml = await renderToString(createSSRApp({
    render: () => h(ResourceTimestamp, { value, label: 'Organization created', interactive: false, mono: false }),
  }))
  assert.doesNotMatch(staticHtml, /<button\b/)
  assert.doesNotMatch(staticHtml, /k-cell-mono/)
  assert.match(
    staticHtml,
    /^<time class="k-resource-timestamp k-resource-timestamp--static" datetime="2026-12-12T12:00:00\.000Z" title="Organization created: [^"]+">[^<]+<\/time>$/,
  )

  const staticMonoHtml = await renderToString(createSSRApp({
    render: () => h(ResourceTimestamp, { value, label: 'Organization created', interactive: false }),
  }))
  assert.doesNotMatch(staticMonoHtml, /<button\b/)
  const staticMonoTime = staticMonoHtml.match(/^<time\b([^>]*)>[^<]+<\/time>$/)
  assert.ok(staticMonoTime, 'expected standalone <time> element for static mono mode')
  assert.match(staticMonoTime[1], /\bdatetime="2026-12-12T12:00:00\.000Z"/)
  assert.match(staticMonoTime[1], /\btitle="Organization created: [^"]+"/)
  assert.match(staticMonoTime[1], /\bclass="[^"]*\bk-resource-timestamp\b[^"]*"/)
  assert.match(staticMonoTime[1], /\bclass="[^"]*\bk-resource-timestamp--static\b[^"]*"/)
  assert.match(staticMonoTime[1], /\bclass="[^"]*\bk-cell-mono\b[^"]*"/)
})
