import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const source = await readFile(path.join(path.resolve(new URL('.', import.meta.url).pathname), 'addonFetch.ts'), 'utf8')
const { outputText } = ts.transpileModule(source, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
const mod = { exports: {} }
// The API origin the console learned from the hub: the one place this module imports.
const apiOrigin = 'https://api.example'
const require = name => {
  const clean = name.replace(/\.ts$/, '')
  if (clean.endsWith('/lib/apiOrigin')) return { apiOrigin: () => apiOrigin }
  throw new Error(`unexpected import ${name}`)
}
new Function('module', 'exports', 'require', outputText)(mod, mod.exports, require)
const { createAddonFetch, isAddonFetchAllowed, AddonFetchDeniedError, addonFetchPrefixes, skillCatalogPath, workspaceDirectoryPath } = mod.exports

const origin = 'https://portal.example'
const allowed = (url, addon = 'edges', cluster = 'c1') => isAddonFetchAllowed(new URL(url, origin), origin, addon, cluster)

test('an add-on reaches its workspace in kcp and its own files', () => {
  assert.equal(allowed('/clusters/c1/apis/edges.railgrid.ai/v1alpha1/linuxservers'), true)
  assert.equal(allowed('/clusters/c1/apis/edges.railgrid.ai/v1alpha1/linuxservers/a/ssh?x=1'), true)
  assert.equal(allowed('/addons/edges/assets/a.png'), true)
})

test('the workspace is on the API origin and the files on the console\'s, not the other way round', () => {
  const origins = { api: apiOrigin, console: origin }
  const allowedOn = url => isAddonFetchAllowed(new URL(url), origins, 'edges', 'c1')
  assert.equal(allowedOn(`${apiOrigin}/clusters/c1/apis/edges.railgrid.ai/v1alpha1/linuxservers`), true)
  assert.equal(allowedOn(`${origin}/addons/edges/assets/a.png`), true)
  assert.equal(allowedOn(`${origin}/clusters/c1/apis/edges.railgrid.ai/v1alpha1/linuxservers`), false)
  assert.equal(allowedOn(`${apiOrigin}/addons/edges/assets/a.png`), false)
  assert.deepEqual(addonFetchPrefixes('edges', 'c1'), ['/clusters/c1/', '/addons/edges/'])
})

test('an add-on reads its workspace\'s skill catalog on the API origin, and nothing else of the MCP service', () => {
  assert.equal(skillCatalogPath('c1'), '/services/mcp/clusters/c1/skills')
  assert.equal(allowed('/services/mcp/clusters/c1/skills'), true)
  assert.equal(allowed('/services/mcp/clusters/c1/skills?id=system%3Abuild-app'), true)
  const origins = { api: apiOrigin, console: origin }
  assert.equal(isAddonFetchAllowed(new URL(`${apiOrigin}/services/mcp/clusters/c1/skills`), origins, 'ai', 'c1'), true)
  assert.equal(isAddonFetchAllowed(new URL(`${origin}/services/mcp/clusters/c1/skills`), origins, 'ai', 'c1'), false)
  for (const url of [
    '/services/mcp/clusters/c2/skills',
    '/services/mcp/clusters/c1/mcp',
    '/services/mcp/clusters/c1/skills/x',
    '/services/mcp/clusters/c1/skills/',
    '/services/mcp/clusters/c1/../c2/skills',
    '/services/mcp/clusters/c1%2Fx/skills',
  ]) {
    assert.equal(allowed(url), false, url)
  }
})

test('an add-on reads its workspace\'s member directory strictly with GET on the API origin', async () => {
  const dirPath = workspaceDirectoryPath('c1')
  assert.equal(dirPath, '/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/c1/directory')
  const origins = { api: apiOrigin, console: origin }
  assert.equal(isAddonFetchAllowed(new URL(`${apiOrigin}${dirPath}`), origins, 'worksuite', 'c1', '', 'GET'), true)
  assert.equal(isAddonFetchAllowed(new URL(`${apiOrigin}${dirPath}`), origins, 'worksuite', 'c1', '', 'get'), true)
  assert.equal(isAddonFetchAllowed(new URL(`${origin}${dirPath}`), origins, 'worksuite', 'c1', '', 'GET'), false)
  for (const method of ['POST', 'PUT', 'PATCH', 'DELETE', 'HEAD']) {
    assert.equal(isAddonFetchAllowed(new URL(`${apiOrigin}${dirPath}`), origins, 'worksuite', 'c1', '', method), false, method)
  }
  for (const url of [
    '/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/c2/directory',
    '/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/c1/directory/',
    '/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/c1/directory/extra',
    '/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/c1/../c2/directory',
    '/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/c1%2Fx/directory',
    '/services/tenancy/clusters/o/apis/tenants.railgrid.ai/v1alpha1/memberships',
  ]) {
    assert.equal(allowed(url), false, url)
  }

  const sent = []
  const fetchImpl = async (url, init) => {
    sent.push({ url, method: init?.method })
    return new Response('{"members":[]}', { headers: { 'Content-Type': 'application/json' } })
  }
  const fetch = createAddonFetch({ addon: 'worksuite', cluster: 'c1', origins, fetchImpl, getToken: async () => 'tok' })
  await fetch(dirPath)
  assert.equal(sent.length, 1)
  assert.equal(sent[0].url, `${apiOrigin}${dirPath}`)

  for (const method of ['POST', 'PUT', 'PATCH', 'DELETE', 'HEAD']) {
    await assert.rejects(() => fetch(dirPath, { method }), AddonFetchDeniedError)
    await assert.rejects(() => fetch(new Request(`${apiOrigin}${dirPath}`, { method })), AddonFetchDeniedError)
  }
  assert.equal(sent.length, 1, 'denied directory mutations and HEAD must never be sent')
})

test('and nothing else', () => {
  for (const url of [
    '/clusters/c2/api/v1/secrets',
    '/clusters/c1',
    '/clusters/c10/api',
    '/clusters/c1/../c2/api',
    '/clusters/c1/%2e%2e/c2/api',
    '/clusters/c1//api',
    '/clusters/c1%2Fx/api',
    '/addons/other/main.js',
    '/addons/edges-evil/main.js',
    '/services/tenancy/clusters/o/apis',
    '/services/authentication/config',
    'https://elsewhere.example/clusters/c1/api',
  ]) {
    assert.equal(allowed(url), false, url)
  }
  assert.equal(allowed('/clusters//api', 'edges', ''), false, 'no workspace, no reach')
})

test('a relative path is resolved against the origin its place is on', async () => {
  const seen = []
  const fetchImpl = async input => {
    seen.push(String(input))
    return new Response('{}', { headers: { 'Content-Type': 'application/json' } })
  }
  const fetch = createAddonFetch({ addon: 'code', cluster: 'c1', origins: { api: apiOrigin, console: origin }, fetchImpl, getToken: async () => 'host-token' })
  await fetch('/addons/code/oauth-config')
  await fetch('/addons/code/oauth-config?x=1')
  await fetch('/clusters/c1/apis/code.railgrid.ai/v1alpha1/connections')
  assert.deepEqual(seen, [
    `${origin}/addons/code/oauth-config`,
    `${origin}/addons/code/oauth-config?x=1`,
    `${apiOrigin}/clusters/c1/apis/code.railgrid.ai/v1alpha1/connections`,
  ])
  // A path that is neither place is denied, whichever origin it would be on.
  await assert.rejects(fetch('/addons-evil/code/x'), AddonFetchDeniedError)
  await assert.rejects(fetch('/organization-addons/o/code/x'), AddonFetchDeniedError)
})

test('the host sets the credentials, and the bundle cannot', async () => {
  const sent = []
  const fetchImpl = async (url, init) => {
    sent.push({ url, init })
    return new Response('ok')
  }
  let current = true
  const fetch = createAddonFetch({
    addon: 'edges', cluster: 'c1', origins: { api: origin, console: origin }, fetchImpl, getToken: async () => 'host-token', isCurrent: () => current,
  })

  await fetch('/clusters/c1/api', { headers: { Authorization: 'Bearer forged', 'X-Mine': '1' }, credentials: 'include' })
  assert.equal(sent[0].url, `${origin}/clusters/c1/api`)
  assert.equal(sent[0].init.headers.get('Authorization'), 'Bearer host-token')
  assert.equal(sent[0].init.headers.get('X-Mine'), '1')
  assert.equal(sent[0].init.credentials, 'same-origin')

  await assert.rejects(() => fetch('/clusters/c2/api'), AddonFetchDeniedError)
  assert.equal(sent.length, 1, 'a refused request is never sent')

  // A context the page has moved on from no longer fetches.
  current = false
  await assert.rejects(() => fetch('/clusters/c1/api'), { name: 'AbortError' })
  assert.equal(sent.length, 1)
})

test('a watch is an ordinary request in the workspace, and nothing wider', () => {
  const watch = '/clusters/c1/apis/ai.railgrid.ai/v1alpha1/skills?watch=1&resourceVersion=42&allowWatchBookmarks=true'
  assert.equal(allowed(watch, 'ai'), true)
  assert.equal(allowed('/clusters/c1/apis/ai.railgrid.ai/v1alpha1/skills?fieldSelector=metadata.name%3Dx&watch=1', 'ai'), true)
  assert.equal(allowed('/clusters/c1/api/v1/namespaces/default/secrets?labelSelector=a%3Db&watch=1', 'ai'), true)
  for (const url of [
    '/clusters/c2/apis/ai.railgrid.ai/v1alpha1/skills?watch=1',
    '/clusters/c1/../c2/apis/ai.railgrid.ai/v1alpha1/skills?watch=1',
    '/services/extensions/clusters/o:w/apis/extensions.railgrid.ai/v1alpha1/addons?watch=1',
    'https://elsewhere.example/clusters/c1/apis/ai.railgrid.ai/v1alpha1/skills?watch=1',
  ]) {
    assert.equal(allowed(url, 'ai'), false, url)
  }
})

test('a streamed body comes back untouched, with the bearer, and the bundle can abort it', async () => {
  const sent = []
  const fetchImpl = async (url, init) => {
    sent.push({ url, init })
    const body = new ReadableStream({
      start(controller) {
        controller.enqueue(new TextEncoder().encode('{"type":"ADDED","object":{"metadata":{"name":"a"}}}\n'))
        init.signal?.addEventListener('abort', () => controller.error(new DOMException('aborted', 'AbortError')))
      },
    })
    return new Response(body)
  }
  const fetch = createAddonFetch({ addon: 'ai', cluster: 'c1', origins: { api: origin, console: origin }, fetchImpl, getToken: async () => 'host-token' })
  const mine = new AbortController()
  const response = await fetch('/clusters/c1/apis/ai.railgrid.ai/v1alpha1/skills?watch=1&resourceVersion=1', { signal: mine.signal })
  assert.equal(sent[0].init.headers.get('Authorization'), 'Bearer host-token')
  assert.equal(sent[0].url, `${origin}/clusters/c1/apis/ai.railgrid.ai/v1alpha1/skills?watch=1&resourceVersion=1`)
  const reader = response.body.getReader()
  const first = await reader.read()
  assert.match(new TextDecoder().decode(first.value), /"ADDED"/)
  mine.abort()
  await assert.rejects(() => reader.read(), { name: 'AbortError' })
})

test('the context ending cuts the requests still open, a watch included', async () => {
  const sent = []
  const fetchImpl = async (url, init) => {
    sent.push({ url, init })
    const body = new ReadableStream({
      start(controller) {
        init.signal?.addEventListener('abort', () => controller.error(new DOMException('The workspace has changed', 'AbortError')))
      },
    })
    return new Response(body)
  }
  const ended = new AbortController()
  let current = true
  const fetch = createAddonFetch({ addon: 'ai', cluster: 'c1', origins: { api: origin, console: origin }, fetchImpl, getToken: async () => null, isCurrent: () => current, ended: ended.signal })
  const response = await fetch('/clusters/c1/apis/ai.railgrid.ai/v1alpha1/skills?watch=1')
  assert.equal(sent[0].init.headers.has('Authorization'), false, 'no token, no header')
  const reading = response.body.getReader().read()
  current = false
  ended.abort(new DOMException('The workspace has changed', 'AbortError'))
  await assert.rejects(() => reading, { name: 'AbortError' })
  await assert.rejects(() => fetch('/clusters/c1/api'), { name: 'AbortError' })
  assert.equal(sent.length, 1)
})

test('onUnauthorized fires on HTTP 401 for a current request only', async () => {
  let unauthorizedCount = 0
  let status = 200
  let current = true
  const fetchImpl = async () => new Response('', { status })
  const fetch = createAddonFetch({
    addon: 'agents',
    cluster: 'c1',
    origins: { api: origin, console: origin },
    fetchImpl,
    getToken: async () => 'host-token',
    onUnauthorized: () => { unauthorizedCount++ },
    isCurrent: () => current,
  })

  for (const okish of [200, 403, 404]) {
    status = okish
    await fetch('/clusters/c1/api')
  }
  assert.equal(unauthorizedCount, 0)

  status = 401
  const res = await fetch('/clusters/c1/api')
  assert.equal(res.status, 401)
  assert.equal(unauthorizedCount, 1)

  const staleFetch = createAddonFetch({
    addon: 'agents',
    cluster: 'c1',
    origins: { api: origin, console: origin },
    fetchImpl: async () => {
      current = false
      return new Response('', { status: 401 })
    },
    getToken: async () => 'host-token',
    onUnauthorized: () => { unauthorizedCount++ },
    isCurrent: () => current,
  })
  await assert.rejects(() => staleFetch('/clusters/c1/api'), { name: 'AbortError' })
  assert.equal(unauthorizedCount, 1)
})
