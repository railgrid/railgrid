import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)
const srcDir = path.resolve(here, '..')

function loadTS(absPath, requireMap) {
  return readFile(absPath, 'utf8').then((source) => {
    const { outputText } = ts.transpileModule(source, {
      compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
    })
    const mod = { exports: {} }
    new Function('module', 'exports', 'require', outputText)(mod, mod.exports, (name) => {
      if (name in requireMap) return requireMap[name]
      for (const [suffix, value] of Object.entries(requireMap)) {
        if (name.endsWith(suffix)) return value
      }
      throw new Error(`unexpected import ${name}`)
    })
    return mod.exports
  })
}

let currentOrigin = 'https://api.example'
const constantsMod = { TENANCY_API: '/services/tenancy', EXTENSIONS_API: '/services/extensions' }
const apiOriginMod = {
  setApiOrigin: (url) => { currentOrigin = url || 'https://api.example' },
  apiUrl: (p) => `${currentOrigin}${p.startsWith('/') ? '' : '/'}${p}`,
}
const tenancyMod = await loadTS(path.join(srcDir, 'lib/tenancyApi.ts'), { './constants': constantsMod })
const extensionsMod = await loadTS(path.join(srcDir, 'lib/extensionsApi.ts'), { './constants': constantsMod })

const resolveMod = await loadTS(path.join(here, 'publicShareResolve.ts'), {
  '@/auth/token': {
    loadAuth: () => null,
    isExpired: () => false,
    refreshToken: async () => null,
  },
  '@/lib/apiOrigin': apiOriginMod,
  '@/lib/api': { loadConsoleConfig: async () => ({ apiUrl: 'https://api.example' }) },
  '@/lib/extensionsApi': extensionsMod,
  '@/lib/tenancyApi': tenancyMod,
})

const { isSafeAddonSubPath, buildPublicShareAuthUrls, getPassiveSession, resolveMemberShareTarget } = resolveMod

test('isSafeAddonSubPath accepts valid relative add-on paths and rejects unsafe targets', () => {
  assert.equal(isSafeAddonSubPath('documents/documents/doc-1'), true)
  assert.equal(isSafeAddonSubPath('sheets/workbooks/wb-alpha'), true)
  assert.equal(isSafeAddonSubPath('slides/decks/deck.v2'), true)
  assert.equal(isSafeAddonSubPath(''), false)
  assert.equal(isSafeAddonSubPath('/documents/documents/doc-1'), false)
  assert.equal(isSafeAddonSubPath('../secret'), false)
  assert.equal(isSafeAddonSubPath('documents/../secret'), false)
  assert.equal(isSafeAddonSubPath('./doc-1'), false)
  assert.equal(isSafeAddonSubPath('https://evil.example/x'), false)
  assert.equal(isSafeAddonSubPath('documents/doc-1?x=1'), false)
  assert.equal(isSafeAddonSubPath('documents/doc-1#hash'), false)
  assert.equal(isSafeAddonSubPath('documents\\doc-1'), false)
})

test('buildPublicShareAuthUrls preserves /s returnTo and validates custom signupUrl', () => {
  const defaultUrls = buildPublicShareAuthUrls('/s/worksuite/abc123?slide=2')
  assert.equal(defaultUrls.consoleUrl, '/')
  assert.equal(defaultUrls.loginUrl, '/login?returnTo=%2Fs%2Fworksuite%2Fabc123%3Fslide%3D2')
  assert.equal(defaultUrls.signupUrl, defaultUrls.loginUrl)

  const customHttps = buildPublicShareAuthUrls('/s/worksuite/abc123', 'https://auth.example/signup')
  assert.equal(customHttps.signupUrl, 'https://auth.example/signup')

  const customRel = buildPublicShareAuthUrls('/s/worksuite/abc123', '/signup')
  assert.equal(customRel.signupUrl, '/signup')

  const unsafeJs = buildPublicShareAuthUrls('/s/worksuite/abc123', 'javascript:alert(1)')
  assert.equal(unsafeJs.signupUrl, unsafeJs.loginUrl)

  const unsafeProtoRel = buildPublicShareAuthUrls('/s/worksuite/abc123', '//evil.example/signup')
  assert.equal(unsafeProtoRel.signupUrl, unsafeProtoRel.loginUrl)
})

test('getPassiveSession handles anonymous, valid, expired+refreshed, and failed refresh quietly', async () => {
  assert.equal(await getPassiveSession({ loadAuth: () => null }), null)

  const valid = { idToken: 'tok-ok', email: 'a@example.com', userId: 'u1', clusterName: 'c1', expiresAt: 9999999999 }
  assert.deepEqual(await getPassiveSession({ loadAuth: () => valid, isExpired: () => false }), valid)

  const refreshed = { ...valid, idToken: 'tok-new' }
  assert.deepEqual(await getPassiveSession({
    loadAuth: () => valid,
    isExpired: () => true,
    refreshToken: async () => refreshed,
  }), refreshed)

  assert.equal(await getPassiveSession({
    loadAuth: () => valid,
    isExpired: () => true,
    refreshToken: async () => { throw new Error('network down') },
  }), null)
})

test('resolveMemberShareTarget performs zero fetches for anonymous visitors', async () => {
  let fetched = 0
  const result = await resolveMemberShareTarget({
    addon: 'worksuite',
    token: 'tok-1234567890abcdef',
    getSession: async () => null,
    fetchImpl: async () => { fetched++; return new Response('{}') },
  })
  assert.equal(fetched, 0)
  assert.deepEqual(result, { redirectPath: null, viewer: { signedIn: false } })
})

test('resolveMemberShareTarget treats 401/403 from organizations as anonymous', async () => {
  const result = await resolveMemberShareTarget({
    addon: 'worksuite',
    token: 'tok-1234567890abcdef',
    getSession: async () => ({ idToken: 'expired-tok', email: 'u@example.com', userId: 'u1', clusterName: '', expiresAt: 0 }),
    getConsoleConfig: async () => ({ apiUrl: 'https://api.example' }),
    fetchImpl: async (url) => {
      if (url.endsWith('/users/me')) return new Response('{}', { status: 401 })
      if (url.endsWith('/organizations')) return new Response('{}', { status: 401 })
      return new Response('{}', { status: 404 })
    },
  })
  assert.deepEqual(result, { redirectPath: null, viewer: { signedIn: false } })
})

test('resolveMemberShareTarget redirects workspace members with suffix preserved', async () => {
  const result = await resolveMemberShareTarget({
    addon: 'worksuite',
    token: 'tok-1234567890abcdef',
    suffix: '?slide=2',
    getSession: async () => ({ idToken: 'live-tok', email: 'craig@example.com', userId: 'u1', clusterName: '', expiresAt: 0 }),
    getConsoleConfig: async () => ({ apiUrl: 'https://api.example' }),
    fetchImpl: async (url, init) => {
      assert.equal(init.headers.Authorization, 'Bearer live-tok')
      if (url.endsWith('/users/me')) {
        return new Response(JSON.stringify({ spec: { name: 'Craig Wilhite', email: 'craig@example.com' } }), { status: 200 })
      }
      if (url.endsWith('/organizations')) {
        return new Response(JSON.stringify({ items: [{ metadata: { name: 'org-1' }, spec: { displayName: 'Acme' } }] }), { status: 200 })
      }
      if (url.endsWith('/clusters/org-1/apis/tenants.railgrid.ai/v1alpha1/workspaces')) {
        return new Response(JSON.stringify({
          items: [{ metadata: { name: 'ws-1' }, status: { clusterName: 'cluster-abc' } }],
        }), { status: 200 })
      }
      if (url.endsWith('/clusters/org-1:ws-1/apis/extensions.railgrid.ai/v1alpha1/addons')) {
        return new Response(JSON.stringify({
          items: [{
            metadata: { name: 'worksuite', annotations: { 'extensions.railgrid.ai/bound': 'true' } },
            spec: { ui: { group: 'worksuite.railgrid.ai', version: 'v1alpha1' } },
          }],
        }), { status: 200 })
      }
      if (url.endsWith('/clusters/cluster-abc/apis/worksuite.railgrid.ai/v1alpha1/public-share-resolve')) {
        assert.equal(init.method, 'POST')
        assert.deepEqual(JSON.parse(init.body), { input: { token: 'tok-1234567890abcdef' } })
        return new Response(JSON.stringify({ result: { path: 'slides/decks/deck-alpha' } }), { status: 200 })
      }
      return new Response('{}', { status: 404 })
    },
  })
  assert.deepEqual(result, {
    redirectPath: '/org-1/ws-1/addons/worksuite/slides/decks/deck-alpha?slide=2',
    viewer: { signedIn: true, displayName: 'Craig Wilhite', email: 'craig@example.com' },
  })
})

test('resolveMemberShareTarget keeps signed-in non-members on public viewer and rejects unsafe paths', async () => {
  const mkFetch = (resolveBody, status = 200) => async (url) => {
    if (url.endsWith('/users/me')) {
      return new Response(JSON.stringify({ spec: { name: 'Guest User', email: 'guest@example.com' } }), { status: 200 })
    }
    if (url.endsWith('/organizations')) {
      return new Response(JSON.stringify({ items: [{ metadata: { name: 'org-2' } }] }), { status: 200 })
    }
    if (url.includes('/workspaces')) {
      return new Response(JSON.stringify({ items: [{ metadata: { name: 'ws-2' }, status: { clusterName: 'cluster-xyz' } }] }), { status: 200 })
    }
    if (url.includes('/extensions.railgrid.ai/v1alpha1/addons')) {
      return new Response(JSON.stringify({
        items: [{
          metadata: { name: 'worksuite', annotations: { 'extensions.railgrid.ai/bound': 'true' } },
          spec: { ui: { group: 'worksuite.railgrid.ai', version: 'v1alpha1' } },
        }],
      }), { status: 200 })
    }
    if (url.endsWith('/public-share-resolve')) {
      return new Response(JSON.stringify(resolveBody), { status })
    }
    return new Response('{}', { status: 404 })
  }

  const nonMember = await resolveMemberShareTarget({
    addon: 'worksuite',
    token: 'tok-1234567890abcdef',
    getSession: async () => ({ idToken: 'live-tok', email: 'guest@example.com', userId: 'u2', clusterName: '', expiresAt: 0 }),
    getConsoleConfig: async () => ({ apiUrl: 'https://api.example' }),
    fetchImpl: mkFetch({}, 404),
  })
  assert.deepEqual(nonMember, {
    redirectPath: null,
    viewer: { signedIn: true, displayName: 'Guest User', email: 'guest@example.com' },
  })

  const unsafe = await resolveMemberShareTarget({
    addon: 'worksuite',
    token: 'tok-1234567890abcdef',
    getSession: async () => ({ idToken: 'live-tok', email: 'guest@example.com', userId: 'u2', clusterName: '', expiresAt: 0 }),
    getConsoleConfig: async () => ({ apiUrl: 'https://api.example' }),
    fetchImpl: mkFetch({ result: { path: '../escape/secret' } }, 200),
  })
  assert.equal(unsafe.redirectPath, null)
  assert.equal(unsafe.viewer.signedIn, true)
})
