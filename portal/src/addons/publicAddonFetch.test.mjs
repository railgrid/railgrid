import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

function loadTS(filename, requireMap) {
  return readFile(path.join(here, filename), 'utf8').then((source) => {
    const { outputText } = ts.transpileModule(source, {
      compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
    })
    const mod = { exports: {} }
    new Function('module', 'exports', 'require', outputText)(mod, mod.exports, (name) => {
      const clean = name.replace(/\.ts$/, '')
      for (const [suffix, value] of Object.entries(requireMap)) {
        if (clean.endsWith(suffix)) return value
      }
      throw new Error(`unexpected import ${name}`)
    })
    return mod.exports
  })
}

const addonFetchMod = await loadTS('addonFetch.ts', {
  '/lib/apiOrigin': { apiOrigin: () => 'https://api.example' },
})
const { createPublicAddonFetch, SHARE_TOKEN_HEADER } = await loadTS('publicAddonFetch.ts', {
  './addonFetch': addonFetchMod,
})

test('createPublicAddonFetch only permits GET/HEAD under /addons/<addon>/, strips auth, omits credentials, and injects token header', async () => {
  const calls = []
  const fakeFetch = async (url, init) => {
    calls.push({ url, init })
    return new Response(JSON.stringify({ ok: true }), { status: 200 })
  }
  const pubFetch = createPublicAddonFetch({
    addon: 'worksuite',
    token: 'tok-secret-1234567890',
    origin: 'https://console.example',
    fetchImpl: fakeFetch,
  })

  const res = await pubFetch('/addons/worksuite/public-share', {
    headers: {
      Authorization: 'Bearer leaked-user-token',
      Cookie: 'session=leaked',
      Accept: 'application/json',
    },
  })
  assert.equal(res.status, 200)
  assert.equal(calls.length, 1)
  assert.equal(calls[0].url, 'https://console.example/addons/worksuite/public-share')
  assert.equal(calls[0].init.credentials, 'omit')
  assert.equal(calls[0].init.headers.get(SHARE_TOKEN_HEADER), 'tok-secret-1234567890')
  assert.equal(calls[0].init.headers.get('Authorization'), null)
  assert.equal(calls[0].init.headers.get('Cookie'), null)
  assert.equal(calls[0].init.headers.get('Accept'), 'application/json')
})

test('createPublicAddonFetch rejects mutations, cross-origin URLs, and paths outside /addons/<addon>/', async () => {
  const pubFetch = createPublicAddonFetch({
    addon: 'worksuite',
    token: 'tok-secret-1234567890',
    origin: 'https://console.example',
    fetchImpl: async () => new Response('ok'),
  })

  await assert.rejects(() => pubFetch('/addons/worksuite/public-share', { method: 'POST' }), /not allowed/)
  await assert.rejects(() => pubFetch('/addons/worksuite/public-share', { method: 'PUT' }), /not allowed/)
  await assert.rejects(() => pubFetch('/addons/worksuite/public-share', { method: 'DELETE' }), /not allowed/)
  await assert.rejects(() => pubFetch('/addons/agents/public-share'), /outside/)
  await assert.rejects(() => pubFetch('/clusters/ws-1/apis/worksuite.railgrid.ai/v1alpha1/documents'), /outside/)
  await assert.rejects(() => pubFetch('https://api.example/addons/worksuite/public-share'), /outside/)
  await assert.rejects(() => pubFetch('/addons/worksuite/../agents/main.js'), /outside/)
  await assert.rejects(() => pubFetch('/addons/worksuite/%2e%2e/agents/public-share'), /outside/)
  await assert.rejects(() => pubFetch('/addons/worksuite/a%2fb'), /outside/)
  await assert.rejects(() => pubFetch('/addons/worksuite/a%5cb'), /outside/)

  // Empty origin still enforces same-origin check against default base.
  const noOriginFetch = createPublicAddonFetch({
    addon: 'worksuite',
    token: 'tok-secret-1234567890',
    origin: '',
    fetchImpl: async () => new Response('ok'),
  })
  await assert.rejects(() => noOriginFetch('https://evil.example/addons/worksuite/public-share'), /outside/)

  // HEAD requests and ended AbortSignal work as expected.
  const ac = new AbortController()
  const okHead = createPublicAddonFetch({
    addon: 'worksuite',
    token: 'tok-secret-1234567890',
    origin: 'https://console.example',
    ended: ac.signal,
    fetchImpl: async () => new Response(null, { status: 200 }),
  })
  assert.equal((await okHead('/addons/worksuite/public-share', { method: 'HEAD' })).status, 200)
  ac.abort()
  await assert.rejects(() => okHead('/addons/worksuite/public-share'), /AbortError|ended/)

  // Empty addon or token fails closed.
  const emptyAddon = createPublicAddonFetch({ addon: '', token: 'tok', origin: 'https://console.example', fetchImpl: async () => new Response('ok') })
  await assert.rejects(() => emptyAddon('/addons//public-share'), /missing addon or token/)
  const emptyToken = createPublicAddonFetch({ addon: 'worksuite', token: '', origin: 'https://console.example', fetchImpl: async () => new Response('ok') })
  await assert.rejects(() => emptyToken('/addons/worksuite/public-share'), /missing addon or token/)

  // Request.signal is preserved when init.signal is omitted.
  const reqAbort = new AbortController()
  let seenSignalAborted = false
  const sigFetch = createPublicAddonFetch({
    addon: 'worksuite',
    token: 'tok-secret-1234567890',
    origin: 'https://console.example',
    fetchImpl: async (_url, init) => {
      seenSignalAborted = Boolean(init?.signal?.aborted)
      return new Response('ok')
    },
  })
  reqAbort.abort()
  await sigFetch(new Request('https://console.example/addons/worksuite/public-share', { signal: reqAbort.signal }))
  assert.equal(seenSignalAborted, true)
})
