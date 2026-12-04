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
new Function('module', 'exports', outputText)(mod, mod.exports)
const { createAddonFetch, isAddonFetchAllowed, AddonFetchDeniedError } = mod.exports

const origin = 'https://portal.example'
const allowed = (url, addon = 'edges', cluster = 'c1') => isAddonFetchAllowed(new URL(url, origin), origin, addon, cluster)

test('an add-on reaches its workspace in kcp and its own files', () => {
  assert.equal(allowed('/clusters/c1/apis/edges.railgrid.ai/v1alpha1/linuxservers'), true)
  assert.equal(allowed('/clusters/c1/apis/edges.railgrid.ai/v1alpha1/linuxservers/a/ssh?x=1'), true)
  assert.equal(allowed('/services/portal/addons/edges/assets/a.png'), true)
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
    '/services/portal/addons/other/main.js',
    '/services/portal/addons/edges-evil/main.js',
    '/services/tenancy/clusters/o/apis',
    '/services/authentication/config',
    'https://elsewhere.example/clusters/c1/api',
  ]) {
    assert.equal(allowed(url), false, url)
  }
  assert.equal(allowed('/clusters//api', 'edges', ''), false, 'no workspace, no reach')
})

test('the host sets the credentials, and the bundle cannot', async () => {
  const sent = []
  const fetchImpl = async (url, init) => {
    sent.push({ url, init })
    return new Response('ok')
  }
  let current = true
  const fetch = createAddonFetch({
    addon: 'edges', cluster: 'c1', origin, fetchImpl, getToken: async () => 'host-token', isCurrent: () => current,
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
