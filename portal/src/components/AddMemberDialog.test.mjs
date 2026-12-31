import assert from 'node:assert/strict'
import fs from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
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

test('AddMemberDialog shows optional workspace checkboxes only for organization member role', async () => {
  const workspaces = [
    { uuid: 'ws-1', orgUUID: 'org-a', displayName: 'staging', type: 'Team', role: 'admin' },
    { uuid: 'ws-2', orgUUID: 'org-a', displayName: 'prod', type: 'Team', role: 'member' },
    { uuid: 'ws-3', orgUUID: 'org-a', displayName: 'addon-ws', type: 'Addon', role: 'admin' },
  ]
  const orgHtml = await renderDialog({ scope: 'organization', workspaces })
  assert.match(orgHtml, /Workspaces/)
  assert.match(orgHtml, /staging/)
  assert.doesNotMatch(orgHtml, /prod/)
  assert.doesNotMatch(orgHtml, /addon-ws/)
  assert.doesNotMatch(orgHtml, /checked/)

  const wsHtml = await renderDialog({ scope: 'workspace', workspaces })
  assert.doesNotMatch(wsHtml, /<fieldset/)
})

test('AddMemberDialog submit filters selected workspaces to currently eligible workspaces and distinguishes pending vs active members', async () => {
  const source = fs.readFileSync(new URL('./AddMemberDialog.vue', import.meta.url), 'utf8')
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)[1]
  const parsed = ts.createSourceFile('AddMemberDialog.ts', script, ts.ScriptTarget.Latest, true)

  const submitDecl = parsed.statements.find((node) => ts.isFunctionDeclaration(node) && node.name?.text === 'submit')
  assert.ok(submitDecl, 'submit exists in AddMemberDialog.vue')
  const submitCode = ts.transpileModule(submitDecl.getText(parsed), {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.None },
  }).outputText

  const addCalls = []
  const submit = runInNewContext(`${submitCode}\nsubmit`, {
    trimmedUser: { value: 'new@example.com' },
    alreadyMember: { value: false },
    busy: { value: false },
    submittingAsInvite: { value: false },
    isInviteAction: { value: true },
    disposed: false,
    suggestionsOpen: { value: true },
    error: { value: '' },
    props: {
      scope: 'organization',
      add: async (user, role, options) => { addCalls.push({ user, role, options: JSON.parse(JSON.stringify(options)) }); return true },
      errorMessage: null,
    },
    newRole: { value: 'member' },
    isEmailInput: { value: true },
    eligibleWorkspaces: { value: [{ uuid: 'ws-1' }] },
    selectedWorkspaces: { value: ['ws-1', 'ws-removed'] },
    nextTick: async () => {},
    close: () => {},
  })
  await submit()
  assert.deepEqual(addCalls, [
    { user: 'new@example.com', role: 'member', options: { invite: true, workspaces: ['ws-1'] } },
  ])

  const helpDecl = parsed.statements.find((node) =>
    ts.isVariableStatement(node) &&
    node.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === 'userHelpText'))
  assert.ok(helpDecl, 'userHelpText exists in AddMemberDialog.vue')
  const helpCode = ts.transpileModule(helpDecl.getText(parsed), {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.None },
  }).outputText

  const evalHelp = (ctx) => runInNewContext(`${helpCode}\nuserHelpText`, {
    computed: (fn) => fn(),
    props: { scope: 'organization' },
    matchedActiveSuggestion: { value: null },
    matchedPendingSuggestion: { value: null },
    isConfirmedNewInvite: { value: false },
    isEmailInput: { value: true },
    ...ctx,
  })
  assert.equal(evalHelp({ matchingMember: { value: { pending: true } } }), 'Already invited to this organization.')
  assert.equal(evalHelp({ matchingMember: { value: { pending: false } } }), 'Already a member of this organization.')
  assert.equal(evalHelp({ matchingMember: { value: null }, matchedPendingSuggestion: { value: { pending: true } } }), "Already invited to Railgrid — we'll grant access here and activate it on first SSO sign-in.")
  assert.equal(evalHelp({ matchingMember: { value: null }, matchedActiveSuggestion: { value: { user: 'u1' } } }), 'Existing account — will be added immediately.')
  assert.equal(evalHelp({ matchingMember: { value: null }, isConfirmedNewInvite: { value: true } }), "No account yet — we'll reserve their spot and activate access on first SSO sign-in.")
})
