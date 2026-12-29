import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import { computed, effectScope, getCurrentScope, nextTick, onScopeDispose, ref, watch } from 'vue'

const dir = path.dirname(new URL(import.meta.url).pathname)
const addonFetchSrc = await readFile(path.join(dir, '../addons/addonFetch.ts'), 'utf8')
const workspaceDirSrc = await readFile(path.join(dir, 'workspaceDirectory.ts'), 'utf8')

function transpile(src) {
  return ts.transpileModule(src, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  }).outputText
}

const addonFetchMod = { exports: {} }
new Function('module', 'exports', 'require', transpile(addonFetchSrc))(
  addonFetchMod,
  addonFetchMod.exports,
  name => {
    const clean = name.replace(/\.ts$/, '')
    if (clean.endsWith('/lib/apiOrigin')) return { apiOrigin: () => 'https://api.example' }
    throw new Error(`unexpected import ${name}`)
  },
)

const mod = { exports: {} }
new Function('module', 'exports', 'require', transpile(workspaceDirSrc))(
  mod,
  mod.exports,
  name => {
    const clean = name.replace(/\.ts$/, '')
    if (clean === 'vue') return { computed, getCurrentScope, onScopeDispose, ref, watch }
    if (clean.endsWith('/addons/addonFetch')) return addonFetchMod.exports
    throw new Error(`unexpected import ${name}`)
  },
)

const {
  clearWorkspaceDirectoryCache,
  fetchWorkspaceDirectory,
  useWorkspaceDirectory,
  resolveWorkspaceMember,
  formatActorFallback,
} = mod.exports

const sampleMembers = [
  { userId: 'user-alice', email: 'alice@example.com', displayName: 'Alice Admin', role: 'admin', rbacIdentity: 'railgrid:alice@example.com' },
  { userId: 'user-invite', email: 'invitee@example.com', role: 'member', rbacIdentity: 'railgrid:invitee@example.com' },
  { userId: 'static-user-1234', displayName: 'CI Bot', role: 'member', rbacIdentity: 'railgrid:static:1234' },
]

test('fetchWorkspaceDirectory caches per cluster, deduplicates in-flight calls, and honors forceRefresh', async () => {
  clearWorkspaceDirectoryCache()
  let hits = 0
  let release
  const gate = new Promise(resolve => { release = resolve })
  const ctx = {
    cluster: 'c-1',
    fetch: async url => {
      hits += 1
      assert.equal(url, '/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/c-1/directory')
      if (hits === 1) await gate
      return new Response(JSON.stringify({ members: sampleMembers }), { status: 200 })
    },
  }

  const p1 = fetchWorkspaceDirectory(ctx)
  const p2 = fetchWorkspaceDirectory(ctx)
  release()
  const [r1, r2] = await Promise.all([p1, p2])
  assert.equal(hits, 1)
  assert.equal(r1.available, true)
  assert.equal(r1.members.length, 3)
  assert.deepEqual(r2.members, r1.members)

  // Immediate warm cache hit after fetch resolves.
  const r3 = await fetchWorkspaceDirectory(ctx)
  assert.equal(hits, 1)
  assert.equal(r3.members.length, 3)

  // Mutating returned array/member does not poison the cache.
  r3.members[0].displayName = 'Mutated'
  const r4 = await fetchWorkspaceDirectory(ctx)
  assert.equal(r4.members[0].displayName, 'Alice Admin')

  // forceRefresh triggers a fresh fetch.
  await fetchWorkspaceDirectory(ctx, { forceRefresh: true })
  assert.equal(hits, 2)
})

test('fetchWorkspaceDirectory short-circuits on publicShare or empty cluster', async () => {
  clearWorkspaceDirectoryCache()
  let called = false
  const fetch = async () => {
    called = true
    return new Response('{}')
  }
  assert.deepEqual(await fetchWorkspaceDirectory({ cluster: '', fetch }), { members: [], available: false })
  assert.deepEqual(await fetchWorkspaceDirectory({ cluster: 'c-1', publicShare: { token: 't' }, fetch }), { members: [], available: false })
  assert.equal(called, false)
})

test('cross-bundle ADDON_FETCH_DENIED and 404 degrade gracefully to legacy ctx.members or empty', async () => {
  clearWorkspaceDirectoryCache()
  const deniedErr = new Error('denied by older console host')
  deniedErr.code = 'ADDON_FETCH_DENIED'
  deniedErr.name = 'AddonFetchDeniedError'

  const legacyResult = await fetchWorkspaceDirectory({
    cluster: 'c-legacy-1',
    fetch: async () => { throw deniedErr },
    members: async () => [{ user: 'ada', email: 'ada@example.com', displayName: 'Ada', rbacIdentity: 'railgrid:ada@example.com' }],
  })
  assert.equal(legacyResult.available, true)
  assert.deepEqual(legacyResult.members, [
    { userId: 'ada', email: 'ada@example.com', displayName: 'Ada', role: 'member', rbacIdentity: 'railgrid:ada@example.com' },
  ])

  const emptyDenied = await fetchWorkspaceDirectory({
    cluster: 'c-legacy-2',
    fetch: async () => { throw deniedErr },
  })
  assert.deepEqual(emptyDenied, { members: [], available: false })

  const empty404 = await fetchWorkspaceDirectory({
    cluster: 'c-legacy-3',
    fetch: async () => new Response('{}', { status: 404 }),
  })
  assert.deepEqual(empty404, { members: [], available: false })
})

test('resolveWorkspaceMember and formatActorFallback handle all principal forms', () => {
  assert.equal(resolveWorkspaceMember(sampleMembers, 'user-alice')?.displayName, 'Alice Admin')
  assert.equal(resolveWorkspaceMember(sampleMembers, 'ALICE@EXAMPLE.COM')?.userId, 'user-alice')
  assert.equal(resolveWorkspaceMember(sampleMembers, 'railgrid:alice@example.com')?.userId, 'user-alice')
  assert.equal(resolveWorkspaceMember(sampleMembers, 'railgrid:static:1234')?.displayName, 'CI Bot')
  assert.equal(formatActorFallback('railgrid:ghost@example.com'), 'ghost@example.com')
  assert.equal(formatActorFallback('railgrid:static:9999'), 'railgrid:static:9999')
})

test('useWorkspaceDirectory resets and refetches on cluster changes and skips publicShare', async () => {
  clearWorkspaceDirectoryCache()
  const calls = []
  const ctxRef = ref({
    cluster: 'c-1',
    fetch: async url => {
      calls.push(url)
      return new Response(JSON.stringify({ members: sampleMembers }), { status: 200 })
    },
  })

  const scope = effectScope()
  let dirState
  scope.run(() => {
    dirState = useWorkspaceDirectory(() => ctxRef.value)
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(calls.length, 1)
  assert.equal(dirState.loaded.value, true)
  assert.equal(dirState.available.value, true)
  assert.equal(dirState.displayNameFor('railgrid:alice@example.com'), 'Alice Admin')
  assert.equal(dirState.displayNameFor('user-invite'), 'invitee@example.com')
  assert.equal(dirState.displayNameFor('railgrid:static:1234'), 'CI Bot')
  assert.equal(dirState.displayNameFor('unknown', 'Stored Name'), 'Stored Name')

  // Switching to publicShare clears state and makes zero calls.
  ctxRef.value = { cluster: 'c-2', publicShare: { token: 'pub' }, fetch: ctxRef.value.fetch }
  await nextTick()
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(calls.length, 1)
  assert.equal(dirState.members.value.length, 0)
  assert.equal(dirState.available.value, false)

  // Switching back to a real cluster fetches that cluster.
  ctxRef.value = { cluster: 'c-2', fetch: ctxRef.value.fetch }
  await nextTick()
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(calls.length, 2)
  assert.equal(calls[1], '/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/c-2/directory')

  // Replacing ctx.fetch (e.g. session swap) refetches even on the same cluster.
  const calls2 = []
  ctxRef.value = {
    cluster: 'c-2',
    fetch: async url => {
      calls2.push(url)
      return new Response(JSON.stringify({ members: [{ userId: 'u-bob', displayName: 'Bob New', role: 'member' }] }), { status: 200 })
    },
  }
  await nextTick()
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(calls2.length, 1)
  assert.equal(dirState.displayNameFor('u-bob'), 'Bob New')

  // Late-attached ctx.fetch triggers a fetch when previously absent without flickering loading.
  const calls3 = []
  ctxRef.value = { cluster: 'c-3' }
  await nextTick()
  assert.equal(dirState.loading.value, false)
  assert.equal(dirState.available.value, false)
  assert.equal(dirState.isFormerMember('railgrid:ghost@example.com'), false)
  ctxRef.value = {
    cluster: 'c-3',
    fetch: async url => {
      calls3.push(url)
      return new Response(JSON.stringify({ members: sampleMembers }), { status: 200 })
    },
  }
  await nextTick()
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(calls3.length, 1)
  assert.equal(dirState.available.value, true)
  assert.equal(dirState.lookupMember('user-alice')?.displayName, 'Alice Admin')
  assert.equal(dirState.lookupDisplayName('railgrid:alice@example.com'), 'Alice Admin')
  assert.equal(dirState.lookupDisplayName('railgrid:ghost@example.com'), undefined)
  assert.equal(dirState.isFormerMember('railgrid:alice@example.com'), false)
  assert.equal(dirState.isFormerMember('system:serviceaccount:default:bot'), false)
  assert.equal(dirState.isFormerMember(''), false)
  assert.equal(dirState.isFormerMember('railgrid:ghost@example.com'), true)

  // publicShare mode never classifies anyone as a former member.
  ctxRef.value = { cluster: 'c-3', publicShare: { token: 'pub' }, fetch: ctxRef.value.fetch }
  await nextTick()
  assert.equal(dirState.isFormerMember('railgrid:ghost@example.com'), false)
  scope.stop()
})

test('fetchWorkspaceDirectory isolates caches per transport and does not negatively cache transient ctx.members errors', async () => {
  clearWorkspaceDirectoryCache()
  let hitsA = 0
  let hitsB = 0
  const fetchA = async () => {
    hitsA += 1
    return new Response(JSON.stringify({ members: [{ userId: 'u-a', displayName: 'User A', role: 'admin' }] }), { status: 200 })
  }
  const fetchB = async () => {
    hitsB += 1
    return new Response(JSON.stringify({ members: [{ userId: 'u-b', displayName: 'User B', role: 'member' }] }), { status: 200 })
  }
  const rA = await fetchWorkspaceDirectory({ cluster: 'shared-cluster', fetch: fetchA })
  const rB = await fetchWorkspaceDirectory({ cluster: 'shared-cluster', fetch: fetchB })
  assert.equal(hitsA, 1)
  assert.equal(hitsB, 1)
  assert.equal(rA.members[0].userId, 'u-a')
  assert.equal(rB.members[0].userId, 'u-b')

  // Transient ctx.members() error must not be cached for 30s.
  let shouldFail = true
  let memberCalls = 0
  const ctx = {
    cluster: 'legacy-cluster',
    fetch: async () => new Response('{}', { status: 404 }),
    members: async () => {
      memberCalls += 1
      if (shouldFail) throw new Error('temporary network hiccup')
      return [{ user: 'ada', displayName: 'Ada' }]
    },
  }
  const first = await fetchWorkspaceDirectory(ctx)
  assert.deepEqual(first, { members: [], available: false })
  shouldFail = false
  const second = await fetchWorkspaceDirectory(ctx)
  assert.equal(memberCalls, 2)
  assert.equal(second.available, true)
  assert.equal(second.members[0].userId, 'ada')

  // clearWorkspaceDirectoryCache(cluster) invalidates even within the same transport bucket.
  await fetchWorkspaceDirectory({ cluster: 'shared-cluster', fetch: fetchA })
  assert.equal(hitsA, 1)
  clearWorkspaceDirectoryCache('shared-cluster')
  await fetchWorkspaceDirectory({ cluster: 'shared-cluster', fetch: fetchA })
  assert.equal(hitsA, 2)
})
