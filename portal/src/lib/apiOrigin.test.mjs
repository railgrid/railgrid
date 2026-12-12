import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const source = await readFile(path.join(path.resolve(new URL('.', import.meta.url).pathname), 'apiOrigin.ts'), 'utf8')
const { outputText } = ts.transpileModule(source, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
const mod = { exports: {} }
new Function('module', 'exports', outputText)(mod, mod.exports)
const { setApiOrigin, apiOrigin, apiUrl, requestUrl, isApiPath, apiWebSocketUrl } = mod.exports

// The console's own origin, as the browser would have it.
globalThis.window = { location: { origin: 'https://console.example' } }

test('without a configured API origin the API is on the console\'s own origin', () => {
  setApiOrigin(undefined)
  assert.equal(apiOrigin(), 'https://console.example')
  assert.equal(apiUrl('/clusters/c1/api'), 'https://console.example/clusters/c1/api')
})

test('the hub names the API origin; every API path goes there, the sign-in API does not', () => {
  setApiOrigin('https://api.example/')
  assert.equal(apiOrigin(), 'https://api.example')
  assert.equal(apiUrl('/clusters/c1/apis/x/v1/things?watch=1'), 'https://api.example/clusters/c1/apis/x/v1/things?watch=1')
  assert.equal(apiUrl('services/tenancy/apis'), 'https://api.example/services/tenancy/apis')
  assert.equal(requestUrl('/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/organizations'), 'https://api.example/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/organizations')
  assert.equal(requestUrl('/services/extensions/clusters/o/apis'), 'https://api.example/services/extensions/clusters/o/apis')
  assert.equal(requestUrl('/services/management/apis'), 'https://api.example/services/management/apis')
  assert.equal(requestUrl('/services/authentication/config'), '/services/authentication/config')
  assert.equal(requestUrl('/services/authentication'), '/services/authentication')
  assert.equal(isApiPath('/services/authentication/apps/grant'), false)
  assert.equal(isApiPath('/services/authenticationx'), true)
  // What the hub serves on the console's origin stays there.
  for (const p of ['/services/mcp/clusters/c/mcp', '/services/billing/webhook', '/addons/code/oauth-config?x=1', '/organization-addons/o/a/g/main.js', '/mcp-app-sandbox.html']) {
    assert.equal(isApiPath(p), false, p)
    assert.equal(requestUrl(p), p)
  }
})

test('an absolute URL is left alone, and a WebSocket follows the API origin\'s scheme', () => {
  setApiOrigin('https://api.example:8443')
  assert.equal(apiUrl('https://elsewhere.example/x'), 'https://elsewhere.example/x')
  assert.equal(apiWebSocketUrl('/clusters/c1/apis/edges.railgrid.ai/v1alpha1/linuxservers/a/ssh'), 'wss://api.example:8443/clusters/c1/apis/edges.railgrid.ai/v1alpha1/linuxservers/a/ssh')
  setApiOrigin('http://localhost:6443')
  assert.equal(apiWebSocketUrl('/clusters/c1/x'), 'ws://localhost:6443/clusters/c1/x')
})

test('a malformed origin is ignored', () => {
  setApiOrigin('not a url')
  assert.equal(apiOrigin(), 'https://console.example')
  setApiOrigin('')
  assert.equal(apiOrigin(), 'https://console.example')
})
